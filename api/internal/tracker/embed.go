package tracker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	// embedChunk frames go to the worker at a time, so a click waits for at
	// most one chunk of embedding to finish.
	embedChunk = 16
	// embedPickupTimeout is long because embed tasks wait behind every click.
	embedPickupTimeout = 10 * time.Minute
)

type EmbedWorker struct {
	river.WorkerDefaults[ingest.EmbedArgs]
	pool       *pgxpool.Pool
	store      *storage.Store
	dispatcher *Dispatcher
}

func NewEmbedWorker(pool *pgxpool.Pool, store *storage.Store, dispatcher *Dispatcher) *EmbedWorker {
	return &EmbedWorker{pool: pool, store: store, dispatcher: dispatcher}
}

func (w *EmbedWorker) Timeout(*river.Job[ingest.EmbedArgs]) time.Duration { return time.Hour }

func (w *EmbedWorker) Work(ctx context.Context, job *river.Job[ingest.EmbedArgs]) error {
	q := db.New(w.pool)
	clipID := job.Args.ClipID
	clip, err := q.GetClip(ctx, clipID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load clip: %w", err)
	}
	frames, err := q.ListClipFrames(ctx, clipID)
	if err != nil {
		return fmt.Errorf("list frames: %w", err)
	}

	var model string
	for switches := 0; ; switches++ {
		model, err = w.embed(ctx, job.ID, clip.VideoID, frames)
		if !errors.Is(err, errModelSwitched) || switches == maxModelSwitches {
			break
		}
		// A clip's embeddings must all come from one model, so a change of
		// the SAM model setting mid-clip starts the clip over.
		slog.Info("embedding clip again after a model switch", "clip_id", clipID, "err", err)
	}
	if err != nil {
		return err
	}
	// An unknown size is measured later, which beats embedding again.
	size, sizeErr := embedding.Size(ctx, w.store, clip.VideoID, clip.StartFrame, clip.FrameCount)
	if sizeErr != nil {
		slog.Warn("measure clip embeddings", "clip_id", clipID, "err", sizeErr)
	}
	n, err := q.SetClipEmbedded(ctx, db.SetClipEmbeddedParams{
		ID:             clipID,
		EmbedModel:     model,
		EmbeddingBytes: pgtype.Int8{Int64: size, Valid: sizeErr == nil},
		ClearedAt:      clip.EmbeddingsClearedAt,
	})
	if err != nil {
		return fmt.Errorf("mark clip embedded: %w", err)
	}
	if n == 0 {
		// Their deletion may have run before some of these were written.
		freed, err := embedding.Remove(ctx, w.store, clip.VideoID, clip.StartFrame, clip.FrameCount)
		if err != nil {
			return fmt.Errorf("remove embeddings deleted while embedding: %w", err)
		}
		slog.Info("clip embeddings deleted while embedding it, removed the new ones too", "clip_id", clipID, "bytes", freed)
		return nil
	}
	slog.Info("clip embedded", "clip_id", clipID, "frames", len(frames), "model", model, "bytes", size)
	jobs, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err == nil {
		_, err = jobs.Insert(ctx, embedding.CapArgs{ClipID: clipID}, nil)
	}
	if err != nil {
		slog.Warn("queue the embedding cap", "clip_id", clipID, "err", err)
	}
	return nil
}

var errModelSwitched = errors.New("GPU worker switched models mid-clip")

// maxModelSwitches gives up on workers that disagree on the model, which
// happens when one pins its own.
const maxModelSwitches = 2

// embed embeds every frame in chunks and returns the model that did.
func (w *EmbedWorker) embed(ctx context.Context, jobID, videoID int64, frames []db.Frame) (string, error) {
	var model string
	for start := 0; start < len(frames); start += embedChunk {
		chunk := frames[start:min(start+embedChunk, len(frames))]
		msg := &krillv1.EmbedTask{Id: w.dispatcher.nextID(), Frames: make([]*krillv1.EmbedFrame, len(chunk))}
		for i, f := range chunk {
			get, err := w.store.PresignGetInternal(ctx, storage.FrameKey(videoID, f.Idx), frameURLExpiry)
			if err != nil {
				return "", err
			}
			put, err := w.store.PresignPutInternal(ctx, storage.EmbeddingKey(videoID, f.Idx), frameURLExpiry)
			if err != nil {
				return "", err
			}
			msg.Frames[i] = &krillv1.EmbedFrame{Id: f.ID, Url: get, UploadUrl: put}
		}
		t := newEmbedTask(msg.GetId(), msg)
		t.jobID = jobID
		if err := run(ctx, w.dispatcher, t, embedPickupTimeout); err != nil {
			return "", fmt.Errorf("embed frames %d to %d: %w", chunk[0].Idx, chunk[len(chunk)-1].Idx, err)
		}
		got := *t.model.Load()
		if model != "" && got != model {
			return "", fmt.Errorf("%w from %s to %s", errModelSwitched, model, got)
		}
		model = got
	}
	return model, nil
}
