package boxsize

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/review"
	"github.com/wauv/krill/api/internal/storage"
)

// Args checks the boxes on a video's done frames, or only on FrameIDs.
type Args struct {
	VideoID  int64   `json:"video_id"`
	FrameIDs []int64 `json:"frame_ids,omitempty"`
}

func (Args) Kind() string { return "box_size" }

// A check isn't unique: one queued while another runs may see a range or
// depth the running one missed, and a frame already sent to review isn't
// sent twice.
func (Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

// Source reads a video's stored depth.
type Source interface {
	Info(ctx context.Context, videoID int64) (depth.Info, error)
	Frame(ctx context.Context, videoID int64, idx int32, scale float64) (*depth.Map, error)
}

type stored struct{ store *storage.Store }

func (s stored) Info(ctx context.Context, videoID int64) (depth.Info, error) {
	return depth.ReadInfo(ctx, s.store, videoID)
}

func (s stored) Frame(ctx context.Context, videoID int64, idx int32, scale float64) (*depth.Map, error) {
	return depth.Read(ctx, s.store, videoID, idx, scale)
}

// Check measures the boxes on a video's done frames, or on frameIDs of them
// when it isn't empty, and sends each frame with a box outside its type's
// range to review. It returns how many frames had one. A video without
// depth is skipped; depth being stored checks it.
func Check(ctx context.Context, q *db.Queries, src Source, videoID int64, frameIDs []int64) (int, error) {
	v, err := q.GetVideoDepth(ctx, videoID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load video %d: %w", videoID, err)
	}
	if v.DeletedAt.Valid || !v.DepthProfileVersionID.Valid {
		return 0, nil
	}
	boxes, err := q.ListSizeCheckBoxes(ctx, db.ListSizeCheckBoxesParams{VideoID: videoID, FrameIds: frameIDs})
	if err != nil {
		return 0, fmt.Errorf("list boxes of video %d: %w", videoID, err)
	}
	if len(boxes) == 0 {
		return 0, nil
	}
	info, err := src.Info(ctx, videoID)
	if err != nil {
		return 0, fmt.Errorf("load video %d's depth info: %w", videoID, err)
	}
	fw, fh := float64(info.FrameWidth), float64(info.FrameHeight)
	flagged := 0
	for start := 0; start < len(boxes); {
		end := start
		for end < len(boxes) && boxes[end].FrameID == boxes[start].FrameID {
			end++
		}
		frame := boxes[start:end]
		start = end
		m, err := src.Frame(ctx, videoID, frame[0].FrameIdx, info.Scale)
		if storage.NotFound(err) {
			continue
		}
		if err != nil {
			return flagged, fmt.Errorf("read depth of video %d frame %d: %w", videoID, frame[0].FrameIdx, err)
		}
		var misfits []string
		for _, b := range frame {
			r, ok := RangeOf(b.Size.Float64, b.SizeMin.Float64, b.SizeMax.Float64)
			if !ok {
				continue
			}
			rd, ok := Measure(m, pixels(b, fw, fh), fw, fh, info.FocalLength)
			if !ok {
				continue
			}
			if misfit := r.Misfit(b.LabelType, rd); misfit != "" {
				misfits = append(misfits, misfit)
			}
		}
		if len(misfits) == 0 {
			continue
		}
		if _, err := review.EnqueueDetail(ctx, q, frame[0].FrameID, review.ReasonSize, strings.Join(misfits, "; ")); err != nil {
			return flagged, err
		}
		flagged++
	}
	return flagged, nil
}

func pixels(b db.ListSizeCheckBoxesRow, fw, fh float64) Box {
	out := Box{X: b.X * fw, Y: b.Y * fh, W: b.Width * fw, H: b.Height * fh}
	if len(b.Corners) == 8 {
		out.Corners = make([]float64, 8)
		for i := 0; i < 8; i += 2 {
			out.Corners[i], out.Corners[i+1] = b.Corners[i]*fw, b.Corners[i+1]*fh
		}
	}
	return out
}

type Worker struct {
	river.WorkerDefaults[Args]
	pool *pgxpool.Pool
	src  Source
}

func NewWorker(pool *pgxpool.Pool, store *storage.Store) *Worker {
	return &Worker{pool: pool, src: stored{store: store}}
}

func (w *Worker) Timeout(*river.Job[Args]) time.Duration { return 30 * time.Minute }

func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	n, err := Check(ctx, db.New(w.pool), w.src, job.Args.VideoID, job.Args.FrameIDs)
	if err != nil {
		return err
	}
	if n > 0 {
		slog.Info("boxes outside their size sent to review", "video_id", job.Args.VideoID, "frames", n)
	}
	return nil
}
