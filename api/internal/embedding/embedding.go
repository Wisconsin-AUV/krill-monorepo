// Package embedding deletes clips' SAM image embeddings from storage. They
// are only a cache: tracking a clip without them encodes each frame on the
// GPU worker instead.
package embedding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/storage"
)

// Objects is the part of storage deleting embeddings needs.
type Objects interface {
	Size(ctx context.Context, prefix, startAfter, until string) (int64, error)
	RemoveKeys(ctx context.Context, keys []string) error
}

// Beginner is a pool, or a transaction to run in a savepoint of.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Clear deletes a clip's embeddings and marks it not embedded, returning the
// bytes it freed. A clip that no longer exists is skipped.
//
// It is safe while the clip is being tracked, since the worker encodes the
// frames whose embedding is gone, and while it is being embedded: the clip
// stays locked until its objects are gone, and an embed job that started
// before the clear throws its result away. Call it outside a transaction, or
// a rollback leaves the clip marked embedded without its embeddings.
func Clear(ctx context.Context, conn Beginner, store Objects, clipID int64) (int64, error) {
	freed, _, err := clearClip(ctx, conn, store, clipID, only{})
	return freed, err
}

// only limits clearClip to a clip embedded with none of keep's models, or
// to one whose embeddings were last used before usedBefore. Either limit
// also spares a clip with an embed job queued or running.
type only struct {
	keep       []string
	usedBefore time.Time
}

// clearClip is Clear limited by o. cleared is false when it left the clip
// alone.
func clearClip(ctx context.Context, conn Beginner, store Objects, clipID int64, o only) (freed int64, cleared bool, err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if o.keep != nil || !o.usedBefore.IsZero() {
		busy, err := embedQueued(ctx, tx, clipID)
		if err != nil || busy {
			return 0, false, err
		}
	}
	c, err := db.New(tx).ClearClipEmbeddings(ctx, db.ClearClipEmbeddingsParams{
		ID:         clipID,
		Keep:       o.keep,
		UsedBefore: pgtype.Timestamptz{Time: o.usedBefore, Valid: !o.usedBefore.IsZero()},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("clear clip %d: %w", clipID, err)
	}
	freed, err = Remove(ctx, store, c.VideoID, c.StartFrame, c.FrameCount)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit: %w", err)
	}
	return freed, true, nil
}

// Remove deletes the embeddings of count frames from start, leaving the
// clip's state alone, and returns the bytes it freed.
func Remove(ctx context.Context, store Objects, videoID int64, start, count int32) (int64, error) {
	if count <= 0 {
		return 0, nil
	}
	size, err := Size(ctx, store, videoID, start, count)
	if err != nil {
		return 0, err
	}
	keys := make([]string, count)
	for i := range count {
		keys[i] = storage.EmbeddingKey(videoID, start+i)
	}
	if err := store.RemoveKeys(ctx, keys); err != nil {
		return 0, fmt.Errorf("remove embeddings of video %d: %w", videoID, err)
	}
	return size, nil
}

// Size totals the embeddings of count frames from start, whose keys sort by
// frame index.
func Size(ctx context.Context, store Objects, videoID int64, start, count int32) (int64, error) {
	if count <= 0 {
		return 0, nil
	}
	after := ""
	if start > 0 {
		after = storage.EmbeddingKey(videoID, start-1)
	}
	return store.Size(ctx, storage.EmbeddingsPrefix(videoID), after, storage.EmbeddingKey(videoID, start+count-1))
}

// DeleteArgs clears a clip's embeddings. With Keep set, it only clears them
// if they come from none of those models, like ClearOldModel.
type DeleteArgs struct {
	ClipID int64    `json:"clip_id"`
	Keep   []string `json:"keep,omitempty"`
}

func (DeleteArgs) Kind() string { return "delete_embeddings" }

type DeleteWorker struct {
	river.WorkerDefaults[DeleteArgs]
	conn  Beginner
	store Objects
}

func NewDeleteWorker(conn Beginner, store Objects) *DeleteWorker {
	return &DeleteWorker{conn: conn, store: store}
}

func (w *DeleteWorker) Work(ctx context.Context, job *river.Job[DeleteArgs]) error {
	if keep := job.Args.Keep; keep != nil {
		freed, cleared, err := ClearOldModel(ctx, w.conn, w.store, job.Args.ClipID, keep)
		if err != nil {
			return err
		}
		if cleared {
			slog.InfoContext(ctx, "deleted old-model clip embeddings", "clip_id", job.Args.ClipID, "bytes", freed, "kept_models", keep)
		}
		return nil
	}
	freed, err := Clear(ctx, w.conn, w.store, job.Args.ClipID)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "deleted clip embeddings", "clip_id", job.Args.ClipID, "bytes", freed)
	return nil
}
