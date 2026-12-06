package embedding

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/db"
)

// CapGrace is how recently a clip must have been used to keep its
// embeddings over the cap.
const CapGrace = 24 * time.Hour

// capLock serializes capping, so two embed jobs finishing together don't
// both free space for the same overage.
const capLock = 0x6b72696c6c636170

// Usage is what clips' embeddings take, as recorded when each was embedded.
type Usage struct {
	Bytes int64
	Clips int64
	// Unmeasured clips were embedded before sizes were recorded, and count
	// as 0 bytes.
	Unmeasured int64
}

// MeasureUsage records the size of every embedded clip whose size isn't
// known yet, then totals them. Each clip takes one listing of its range,
// once.
func MeasureUsage(ctx context.Context, conn db.DBTX, store Objects) (Usage, error) {
	q := db.New(conn)
	clips, err := q.ListUnmeasuredEmbeddedClips(ctx)
	if err != nil {
		return Usage{}, fmt.Errorf("list unmeasured clips: %w", err)
	}
	for _, c := range clips {
		size, err := Size(ctx, store, c.VideoID, c.StartFrame, c.FrameCount)
		if err != nil {
			return Usage{}, err
		}
		if err := q.RecordClipEmbeddingBytes(ctx, db.RecordClipEmbeddingBytesParams{ID: c.ID, EmbeddingBytes: pgtype.Int8{Int64: size, Valid: true}}); err != nil {
			return Usage{}, fmt.Errorf("record embedding size of clip %d: %w", c.ID, err)
		}
	}
	return usage(ctx, conn)
}

func usage(ctx context.Context, conn db.DBTX) (Usage, error) {
	u, err := db.New(conn).GetEmbeddingUsage(ctx)
	if err != nil {
		return Usage{}, fmt.Errorf("total embedding sizes: %w", err)
	}
	return Usage{Bytes: u.Bytes, Clips: u.Clips, Unmeasured: u.Unmeasured}, nil
}

// Capped is what one capping did.
type Capped struct {
	Freed
	Before, After int64
}

// Cap deletes the embeddings of the least recently used clips, one at a time
// with ClearUnused, while all clips' embeddings take more than capBytes. It
// never touches a clip used within CapGrace, one with an embed job queued or
// running, or keepClip. Only one Cap runs at a time. Call it outside a
// transaction.
func Cap(ctx context.Context, conn Conn, store Objects, capBytes, keepClip int64) (Capped, error) {
	lock, err := conn.Begin(ctx)
	if err != nil {
		return Capped{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(capLock)); err != nil {
		return Capped{}, fmt.Errorf("wait for the embedding cap lock: %w", err)
	}

	u, err := MeasureUsage(ctx, conn, store)
	if err != nil {
		return Capped{}, err
	}
	out := Capped{Before: u.Bytes, After: u.Bytes}
	if out.After <= capBytes {
		return out, nil
	}
	usedBefore := time.Now().Add(-CapGrace)
	clips, skipped, err := unusedClips(ctx, conn, usedBefore)
	out.Skipped = skipped
	if err != nil {
		return out, err
	}
	for _, c := range clips {
		if out.After <= capBytes {
			break
		}
		if c.ID == keepClip {
			continue
		}
		freed, cleared, err := ClearUnused(ctx, conn, store, c.ID, usedBefore)
		if err != nil {
			return out, err
		}
		if !cleared {
			out.Skipped++
			continue
		}
		out.Clips++
		out.Bytes += freed
		slog.InfoContext(ctx, "deleted clip embeddings over the cap", "clip_id", c.ID, "bytes", freed, "last_used", c.EmbeddingsUsedAt.Time)
		// Other clips may have been embedded meanwhile, so the total is
		// read again rather than counted down.
		u, err := usage(ctx, conn)
		if err != nil {
			return out, err
		}
		out.After = u.Bytes
	}
	return out, nil
}

// CapArgs caps the embeddings after an embed job finishes.
type CapArgs struct {
	// ClipID is the clip just embedded, which keeps its embeddings.
	ClipID int64 `json:"clip_id"`
}

func (CapArgs) Kind() string { return "cap_embeddings" }

func (CapArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

type CapWorker struct {
	river.WorkerDefaults[CapArgs]
	conn  Conn
	store Objects
	// capBytes is the live cap setting. 0 means no cap.
	capBytes func() int64
}

func NewCapWorker(conn Conn, store Objects, capBytes func() int64) *CapWorker {
	return &CapWorker{conn: conn, store: store, capBytes: capBytes}
}

func (w *CapWorker) Work(ctx context.Context, job *river.Job[CapArgs]) error {
	capBytes := w.capBytes()
	if capBytes <= 0 {
		return nil
	}
	c, err := Cap(ctx, w.conn, w.store, capBytes, job.Args.ClipID)
	if err != nil {
		return fmt.Errorf("cap embeddings: %w", err)
	}
	if c.Before <= capBytes {
		return nil
	}
	attrs := []any{
		"freed", humanize.IBytes(uint64(max(c.Bytes, 0))),
		"clips", c.Clips,
		"bytes", c.Bytes,
		"skipped", c.Skipped,
		"before", humanize.IBytes(uint64(max(c.Before, 0))),
		"after", humanize.IBytes(uint64(max(c.After, 0))),
		"cap", humanize.IBytes(uint64(capBytes)),
		"embedded_clip_id", job.Args.ClipID,
	}
	if c.After > capBytes {
		slog.WarnContext(ctx, "embeddings still over the cap, the rest were used in the last 24 hours or are being embedded", attrs...)
		return nil
	}
	slog.InfoContext(ctx, "capped embeddings", attrs...)
	return nil
}
