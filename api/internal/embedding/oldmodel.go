package embedding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/wauv/krill/api/internal/compute"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/ingest"
)

// ErrNoModel means no online GPU worker has said which SAM model it runs, so
// there is no telling which embeddings are old.
var ErrNoModel = errors.New("no online GPU worker has reported its SAM model")

// CurrentModels returns the SAM models whose embeddings GPU workers read:
// the model of every online worker, and setting, the model the unpinned ones
// switch to between tasks. Offline workers don't count, so what a worker ran
// before it restarted with another model is old straight away. It returns
// ErrNoModel when no online worker has reported a model.
func CurrentModels(workers []compute.Worker, setting string) ([]string, error) {
	var out []string
	unpinned := false
	for _, w := range workers {
		if !w.Online || w.Model == "" {
			continue
		}
		out = append(out, w.Model)
		unpinned = unpinned || !w.Pinned
	}
	if len(out) == 0 {
		return nil, ErrNoModel
	}
	if unpinned && setting != "" {
		out = append(out, setting)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// unfinished matches an embed job that may still write embeddings.
const unfinished = `state IN ('available', 'pending', 'running', 'retryable', 'scheduled')`

// EmbedQueued returns the clips with an embed job queued or running. Their
// embeddings are about to be replaced, and clearing a clip while it is
// embedded throws the embed job's work away.
func EmbedQueued(ctx context.Context, conn db.DBTX) (map[int64]bool, error) {
	// River's table isn't in the schema sqlc reads.
	rows, err := conn.Query(ctx, `
		SELECT DISTINCT (args->>'clip_id')::bigint FROM river_job WHERE kind = $1 AND `+unfinished,
		ingest.EmbedArgs{}.Kind())
	if err != nil {
		return nil, fmt.Errorf("list embed jobs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list embed jobs: %w", err)
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func embedQueued(ctx context.Context, conn db.DBTX, clipID int64) (bool, error) {
	var busy bool
	err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM river_job
			WHERE kind = $1 AND args @> jsonb_build_object('clip_id', $2::bigint) AND `+unfinished+`
		)`,
		ingest.EmbedArgs{}.Kind(), clipID,
	).Scan(&busy)
	if err != nil {
		return false, fmt.Errorf("check embed jobs of clip %d: %w", clipID, err)
	}
	return busy, nil
}

// OldModelClips lists the clips embedded with none of the models in keep,
// including those in the trash, and leaving out those EmbedQueued returns.
func OldModelClips(ctx context.Context, conn db.DBTX, keep []string) ([]db.ListOldModelClipsRow, error) {
	rows, _, err := oldModelClips(ctx, conn, keep)
	return rows, err
}

// oldModelClips is OldModelClips, also counting the clips it left out.
func oldModelClips(ctx context.Context, conn db.DBTX, keep []string) ([]db.ListOldModelClipsRow, int, error) {
	if len(keep) == 0 {
		return nil, 0, ErrNoModel
	}
	rows, err := db.New(conn).ListOldModelClips(ctx, keep)
	if err != nil {
		return nil, 0, fmt.Errorf("list old-model clips: %w", err)
	}
	return notQueued(ctx, conn, rows, func(r db.ListOldModelClipsRow) int64 { return r.ID })
}

// notQueued leaves out the rows of clips EmbedQueued returns, counting them.
func notQueued[T any](ctx context.Context, conn db.DBTX, rows []T, clipID func(T) int64) ([]T, int, error) {
	busy, err := EmbedQueued(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	n := len(rows)
	rows = slices.DeleteFunc(rows, func(r T) bool { return busy[clipID(r)] })
	return rows, n - len(rows), nil
}

// ClearOldModel is Clear for a clip embedded with none of the models in keep
// and with no embed job queued or running. It leaves any other clip alone,
// returning cleared false.
func ClearOldModel(ctx context.Context, conn Beginner, store Objects, clipID int64, keep []string) (freed int64, cleared bool, err error) {
	if len(keep) == 0 {
		return 0, false, ErrNoModel
	}
	return clearClip(ctx, conn, store, clipID, only{keep: keep})
}

// Conn is a pool: *pgxpool.Pool.
type Conn interface {
	Beginner
	db.DBTX
}

// Freed is what a cleanup deleted.
type Freed struct {
	Clips int
	Bytes int64
	// Skipped counts the clips the cleanup would have cleared but left alone,
	// because an embed job was queued or running, or because they were used
	// or embedded again while it ran.
	Skipped int
}

// ClearOldModels deletes the embeddings of every clip embedded with none of
// the models in keep, one clip at a time with ClearOldModel, so clips with an
// embed job queued or running keep theirs. Pass keep from CurrentModels. It
// logs each clip it clears and returns what it freed before any error. Call
// it outside a transaction.
func ClearOldModels(ctx context.Context, conn Conn, store Objects, keep []string) (Freed, error) {
	clips, skipped, err := oldModelClips(ctx, conn, keep)
	out := Freed{Skipped: skipped}
	if err != nil {
		return out, err
	}
	for _, c := range clips {
		freed, cleared, err := ClearOldModel(ctx, conn, store, c.ID, keep)
		if err != nil {
			return out, err
		}
		if !cleared {
			out.Skipped++
			continue
		}
		out.Clips++
		out.Bytes += freed
		slog.InfoContext(ctx, "deleted old-model clip embeddings", "clip_id", c.ID, "bytes", freed, "model", c.EmbedModel)
	}
	return out, nil
}
