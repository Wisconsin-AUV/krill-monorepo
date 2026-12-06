package content

import (
	"context"
	"log/slog"

	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/trash"
)

func embeddingClips(ctx context.Context, q *db.Queries, videoIDs, clipIDs []int64) ([]db.ListEmbeddingDeleteClipsRow, error) {
	if err := checkSelection(len(videoIDs) + len(clipIDs)); err != nil {
		return nil, err
	}
	rows, err := q.ListEmbeddingDeleteClips(ctx, db.ListEmbeddingDeleteClipsParams{VideoIds: videoIDs, ClipIds: clipIDs})
	if err != nil {
		return nil, rpc.Internal(err, "list clips")
	}
	return rows, nil
}

func (s *Service) PreviewDeleteEmbeddings(ctx context.Context, req *krillv1.PreviewDeleteEmbeddingsRequest) (*krillv1.PreviewDeleteEmbeddingsResponse, error) {
	videoIDs, clipIDs := unique(req.GetVideoIds()), unique(req.GetClipIds())
	rows, err := embeddingClips(ctx, s.q, videoIDs, clipIDs)
	if err != nil {
		return nil, err
	}
	out := &krillv1.PreviewDeleteEmbeddingsResponse{Clips: int32(len(rows))} //nolint:gosec // bounded by the selected videos' clips

	whole := make(map[int64]bool, len(videoIDs))
	for _, id := range videoIDs {
		whole[id] = true
	}
	measured := make(map[int64]bool, len(videoIDs))
	var sizes []func(context.Context) (int64, error)
	for _, r := range rows {
		if r.Embedded {
			out.EmbeddedClips++
		}
		switch {
		case !whole[r.VideoID]:
			sizes = append(sizes, func(ctx context.Context) (int64, error) {
				return embedding.Size(ctx, s.store, r.VideoID, r.StartFrame, r.FrameCount)
			})
		case !measured[r.VideoID]:
			measured[r.VideoID] = true
			sizes = append(sizes, func(ctx context.Context) (int64, error) {
				return s.store.Size(ctx, storage.EmbeddingsPrefix(r.VideoID), "", "")
			})
		}
	}

	totals := make([]int64, len(sizes))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sizeWorkers)
	for i, size := range sizes {
		g.Go(func() error {
			n, err := size(gctx)
			totals[i] = n
			return err
		})
	}
	if err := g.Wait(); err != nil {
		slog.WarnContext(ctx, "measure embeddings", "err", err)
		out.SizeBytes = -1
		return out, nil
	}
	for _, n := range totals {
		out.SizeBytes += n
	}
	return out, nil
}

func (s *Service) DeleteEmbeddings(ctx context.Context, req *krillv1.DeleteEmbeddingsRequest) (*krillv1.DeleteEmbeddingsResponse, error) {
	videoIDs, clipIDs := unique(req.GetVideoIds()), unique(req.GetClipIds())
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	rows, err := embeddingClips(ctx, q, videoIDs, clipIDs)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return &krillv1.DeleteEmbeddingsResponse{}, nil
	}
	if len(rows) > riverListMax {
		return nil, rpc.Invalid("at most %d clips at once", riverListMax)
	}

	whole := make(map[int64]bool, len(videoIDs))
	for _, id := range videoIDs {
		whole[id] = true
	}
	var videoNames []string
	named := make(map[int64]bool, len(videoIDs))
	jobs := make([]river.InsertManyParams, len(rows))
	embedded, single := 0, 0
	for i, r := range rows {
		jobs[i] = river.InsertManyParams{Args: embedding.DeleteArgs{ClipID: r.ID}}
		if r.Embedded {
			embedded++
		}
		switch {
		case !whole[r.VideoID]:
			single++
		case !named[r.VideoID]:
			named[r.VideoID] = true
			videoNames = append(videoNames, r.VideoName)
		}
	}
	res, err := s.jobs.InsertManyTx(ctx, tx, jobs)
	if err != nil {
		return nil, rpc.Internal(err, "queue deletions")
	}
	err = audit.Record(ctx, q, audit.Entry{
		Action: audit.EmbedDelete,
		Details: map[string]any{
			"clips":          len(rows),
			"embedded_clips": embedded,
			"video_ids":      videoIDs,
			"clip_ids":       clipIDs,
		},
	})
	if err != nil {
		return nil, rpc.Internal(err, "record audit entry")
	}
	summary := trash.Count(len(videoNames), single)
	if single == 0 {
		summary = names(videoNames, "videos")
	}
	job, err := s.createJob(ctx, q, kindDeleteEmbeddings, summary, jobIDs(res))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	return &krillv1.DeleteEmbeddingsResponse{Clips: int32(len(rows)), Job: job}, nil //nolint:gosec // bounded by riverListMax
}
