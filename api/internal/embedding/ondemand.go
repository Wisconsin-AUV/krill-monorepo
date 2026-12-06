package embedding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/ingest"
)

// OnDemand embeds clips as people start working on them, so storage holds
// embeddings only for clips someone labels.
type OnDemand struct {
	conn    db.DBTX
	jobs    *river.Client[pgx.Tx]
	enabled func() bool
	models  func() ([]string, error)
}

// NewOnDemand queues embed jobs on jobs while enabled reports that a GPU
// worker could take them. models returns the current models, as
// CurrentModels does.
func NewOnDemand(conn db.DBTX, jobs *river.Client[pgx.Tx], enabled func() bool, models func() ([]string, error)) *OnDemand {
	return &OnDemand{conn: conn, jobs: jobs, enabled: enabled, models: models}
}

// Want queues an embed job for the clip unless it is embedded with a current
// model or already has one queued or running, and reports whether one is
// queued or running afterwards. A clip it leaves embedded counts as used, so
// cleanup spares the embeddings of a clip someone just opened.
//
// With no GPU worker online there is no telling whether a clip's embeddings
// are stale, so an embedded clip is left as it is, while one with none is
// queued to wait for a worker as embedding at ingest does.
func (o *OnDemand) Want(ctx context.Context, clipID int64) (bool, error) {
	if !o.enabled() {
		return false, nil
	}
	q := db.New(o.conn)
	clip, err := q.GetClip(ctx, clipID)
	if err != nil {
		return false, err
	}
	busy, err := hurryEmbed(ctx, o.conn, clipID)
	if err != nil || busy {
		return busy, err
	}
	if clip.EmbeddedAt.Valid {
		keep, err := o.models()
		if err != nil && !errors.Is(err, ErrNoModel) {
			return false, err
		}
		if err != nil || slices.Contains(keep, clip.EmbedModel) {
			if _, err := q.MarkClipEmbeddingsUsed(ctx, clipID); err != nil {
				slog.Warn("record embeddings used", "clip_id", clipID, "err", err)
			}
			return false, nil
		}
	}
	if _, err := o.jobs.Insert(ctx, ingest.EmbedArgs{ClipID: clipID}, &river.InsertOpts{Priority: ingest.EmbedPriorityOpened}); err != nil {
		return false, fmt.Errorf("queue embedding: %w", err)
	}
	slog.Info("queued embedding of an opened clip", "clip_id", clipID)
	return true, nil
}

// hurryEmbed moves an embed job queued for the clip, as by Regenerate, ahead
// of the others, and reports whether one is queued or running.
func hurryEmbed(ctx context.Context, conn db.DBTX, clipID int64) (bool, error) {
	if _, err := conn.Exec(ctx, `
		UPDATE river_job SET priority = $3
		WHERE kind = $1 AND args @> jsonb_build_object('clip_id', $2::bigint)
			AND state IN ('available', 'pending', 'retryable', 'scheduled') AND priority > $3`,
		ingest.EmbedArgs{}.Kind(), clipID, ingest.EmbedPriorityOpened,
	); err != nil {
		return false, fmt.Errorf("move embed job of clip %d ahead: %w", clipID, err)
	}
	return embedQueued(ctx, conn, clipID)
}
