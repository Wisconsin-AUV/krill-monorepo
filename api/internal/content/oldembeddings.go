package content

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"connectrpc.com/connect"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/rpc"
)

func (s *Service) currentModels() ([]string, error) {
	setting := ""
	if s.samModel != nil {
		setting = s.samModel()
	}
	keep, err := embedding.CurrentModels(s.nodes.Workers(), setting)
	if errors.Is(err, embedding.ErrNoModel) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return keep, err
}

// oldModels counts clips by model, in the order the models first appear.
func oldModels(rows []db.ListOldModelClipsRow) []*krillv1.OldEmbeddingModel {
	var out []*krillv1.OldEmbeddingModel
	at := map[string]int{}
	for _, r := range rows {
		i, ok := at[r.EmbedModel]
		if !ok {
			i = len(out)
			at[r.EmbedModel] = i
			out = append(out, &krillv1.OldEmbeddingModel{Model: r.EmbedModel})
		}
		out[i].Clips++
	}
	return out
}

func (s *Service) PreviewDeleteOldEmbeddings(ctx context.Context, _ *krillv1.PreviewDeleteOldEmbeddingsRequest) (*krillv1.PreviewDeleteOldEmbeddingsResponse, error) {
	keep, err := s.currentModels()
	if err != nil {
		return nil, err
	}
	all, err := s.q.ListOldModelClips(ctx, keep)
	if err != nil {
		return nil, rpc.Internal(err, "list clips")
	}
	busy, err := embedding.EmbedQueued(ctx, s.pool)
	if err != nil {
		return nil, rpc.Internal(err, "list embed jobs")
	}
	rows := slices.DeleteFunc(all, func(r db.ListOldModelClipsRow) bool { return busy[r.ID] })
	out := &krillv1.PreviewDeleteOldEmbeddingsResponse{
		CurrentModels:  keep,
		OldModels:      oldModels(rows),
		Clips:          int32(len(rows)),            //nolint:gosec // bounded by the clips table
		EmbeddingClips: int32(len(all) - len(rows)), //nolint:gosec // bounded by the clips table
	}

	sizes := make([]int64, len(rows))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sizeWorkers)
	for i, r := range rows {
		g.Go(func() error {
			n, err := embedding.Size(gctx, s.store, r.VideoID, r.StartFrame, r.FrameCount)
			sizes[i] = n
			return err
		})
	}
	if err := g.Wait(); err != nil {
		slog.WarnContext(ctx, "measure old-model embeddings", "err", err)
		out.SizeBytes = -1
		return out, nil
	}
	for _, n := range sizes {
		out.SizeBytes += n
	}
	return out, nil
}

func (s *Service) DeleteOldEmbeddings(ctx context.Context, req *krillv1.DeleteOldEmbeddingsRequest) (*krillv1.DeleteOldEmbeddingsResponse, error) {
	keep, err := s.currentModels()
	if err != nil {
		return nil, err
	}
	shown := slices.Sorted(slices.Values(req.GetCurrentModels()))
	if !slices.Equal(slices.Compact(shown), keep) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("the GPU workers' SAM models changed, check again"))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	rows, err := embedding.OldModelClips(ctx, tx, keep)
	if err != nil {
		return nil, rpc.Internal(err, "list clips")
	}
	if len(rows) == 0 {
		return &krillv1.DeleteOldEmbeddingsResponse{}, nil
	}
	if len(rows) > riverListMax {
		return nil, rpc.Invalid("at most %d clips at once", riverListMax)
	}
	jobs := make([]river.InsertManyParams, len(rows))
	for i, r := range rows {
		jobs[i] = river.InsertManyParams{Args: embedding.DeleteArgs{ClipID: r.ID, Keep: keep}}
	}
	res, err := s.jobs.InsertManyTx(ctx, tx, jobs)
	if err != nil {
		return nil, rpc.Internal(err, "queue deletions")
	}
	models := oldModels(rows)
	names := make([]string, len(models))
	for i, m := range models {
		names[i] = m.GetModel()
	}
	err = audit.Record(ctx, q, audit.Entry{
		Action: audit.EmbedDeleteOld,
		Details: map[string]any{
			"clips":          len(rows),
			"old_models":     names,
			"current_models": keep,
		},
	})
	if err != nil {
		return nil, rpc.Internal(err, "record audit entry")
	}
	job, err := s.createJob(ctx, q, kindDeleteEmbeddings, oldSummary(len(rows), names), jobIDs(res))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	return &krillv1.DeleteOldEmbeddingsResponse{Clips: int32(len(rows)), Job: job}, nil //nolint:gosec // bounded by riverListMax
}

// oldSummary reads like "3 clips from facebook/sam2.1-hiera-tiny" or
// "5 clips from 3 old models".
func oldSummary(clips int, models []string) string {
	from := names(models, "old models")
	if len(models) == 1 && models[0] == "" {
		from = "an unrecorded model"
	}
	if clips == 1 {
		return "1 clip from " + from
	}
	return fmt.Sprintf("%d clips from %s", clips, from)
}
