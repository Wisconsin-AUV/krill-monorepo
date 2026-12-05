package embedding

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wauv/krill/api/internal/db"
)

// UnusedClips lists the embedded clips whose embeddings were last used
// before usedBefore, least recently used first, including those in the trash, and
// leaving out those EmbedQueued returns. Embedding a clip counts as using it.
func UnusedClips(ctx context.Context, conn db.DBTX, usedBefore time.Time) ([]db.ListUnusedClipsRow, error) {
	rows, _, err := unusedClips(ctx, conn, usedBefore)
	return rows, err
}

// unusedClips is UnusedClips, also counting the clips it left out.
func unusedClips(ctx context.Context, conn db.DBTX, usedBefore time.Time) ([]db.ListUnusedClipsRow, int, error) {
	rows, err := db.New(conn).ListUnusedClips(ctx, pgtype.Timestamptz{Time: usedBefore, Valid: true})
	if err != nil {
		return nil, 0, fmt.Errorf("list unused clips: %w", err)
	}
	return notQueued(ctx, conn, rows, func(r db.ListUnusedClipsRow) int64 { return r.ID })
}

// ClearUnused is Clear for a clip whose embeddings were last used before
// usedBefore and with no embed job queued or running, checked as it clears. It
// leaves any other clip alone, returning cleared false, so a clip used since
// it was listed keeps its embeddings.
func ClearUnused(ctx context.Context, conn Beginner, store Objects, clipID int64, usedBefore time.Time) (freed int64, cleared bool, err error) {
	return clearClip(ctx, conn, store, clipID, only{usedBefore: usedBefore})
}

// ClearAllUnused deletes the embeddings of every clip last used before
// usedBefore, one clip at a time with ClearUnused, so clips with an embed job
// queued or running keep theirs. It logs each clip it clears and returns
// what it freed before any error. Call it outside a transaction.
func ClearAllUnused(ctx context.Context, conn Conn, store Objects, usedBefore time.Time) (Freed, error) {
	clips, skipped, err := unusedClips(ctx, conn, usedBefore)
	out := Freed{Skipped: skipped}
	if err != nil {
		return out, err
	}
	for _, c := range clips {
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
		slog.InfoContext(ctx, "deleted unused clip embeddings", "clip_id", c.ID, "bytes", freed, "last_used", c.EmbeddingsUsedAt.Time)
	}
	return out, nil
}
