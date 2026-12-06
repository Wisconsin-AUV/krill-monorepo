package content

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/annotation"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/export"
	"github.com/wauv/krill/api/internal/ingest"
	"github.com/wauv/krill/api/internal/pipeline"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/taxonomy"
	"github.com/wauv/krill/api/internal/video"
)

const kindRecorrect = "recorrect"

// recorrection is what re-correcting one video would do.
type recorrection struct {
	impact *krillv1.RecorrectImpact
	to     db.CameraProfileVersion
}

// busyKinds are the jobs that write boxes onto a video's frames or read them
// with its frames. One running while frames are replaced would place boxes
// for the old frames on the new ones, or the reverse, so each blocks
// re-correcting. Jobs that work on every video block every one.
var busyKinds = map[string]string{
	annotation.TrackArgs{}.Kind():    "Being tracked",
	annotation.ExemplarArgs{}.Kind(): "Being tracked",
	ingest.EmbedArgs{}.Kind():        "Being embedded",
	pipeline.ModelTrialArgs{}.Kind(): "Model trial running",
	pipeline.PrelabelArgs{}.Kind():   "Pre-labeling running",
	taxonomy.OrientArgs{}.Kind():     "Fitting boxes",
	export.Args{}.Kind():             "Export building",
}

func (s *Service) recorrections(ctx context.Context, q *db.Queries, ids []int64) ([]recorrection, error) {
	if err := checkSelection(len(ids)); err != nil {
		return nil, err
	}
	rows, err := q.ListRecorrectStats(ctx, db.ListRecorrectStatsParams{Ids: ids, ActiveSince: video.StaleBefore(time.Now())})
	if err != nil {
		return nil, rpc.Internal(err, "count labels")
	}
	if len(rows) != len(ids) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("video not found"))
	}
	out := make([]recorrection, len(rows))
	for i, r := range rows {
		out[i].impact = &krillv1.RecorrectImpact{
			VideoId:          r.ID,
			Name:             r.Name,
			Status:           video.StatusProto(r.Status),
			CameraSerial:     r.CameraSerial.String,
			FromVersion:      r.CurrentVersion,
			BoxCount:         r.BoxCount,
			KeypointBoxCount: r.KeypointBoxCount,
			GoldFrameCount:   r.GoldFrameCount,
		}
		if err := s.checkRecorrect(ctx, q, r, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkRecorrect finds the profile version re-correcting would apply, and
// sets why the video can't be re-corrected now, if anything stops it.
func (s *Service) checkRecorrect(ctx context.Context, q *db.Queries, r db.ListRecorrectStatsRow, out *recorrection) error {
	block := func(reason string) error {
		out.impact.Blocked = reason
		return nil
	}
	// A re-correction that stopped after replacing frames is finished by
	// re-correcting again.
	unfinished := r.Status == "failed" && r.RecorrectReplaced
	switch {
	case r.Status == "uploading":
		return block("Not uploaded")
	case r.RecorrectVersionID.Valid && (r.Status == "queued" || r.Status == "processing"):
		return block("Already re-correcting")
	case r.Status == "queued" || r.Status == "processing":
		return block("Extracting frames")
	case r.Status == "failed" && !unfinished:
		return block("Import failed")
	case !r.CameraSerial.Valid:
		return block("Not a ZED recording")
	}
	to, err := q.GetCameraProfile(ctx, r.CameraSerial.String)
	if errors.Is(err, pgx.ErrNoRows) {
		return block("No camera profile")
	}
	if err != nil {
		return rpc.Internal(err, "load camera profile")
	}
	out.to = to
	out.impact.ToVersion = to.Version
	if to.Version == r.CurrentVersion && !unfinished {
		return block(fmt.Sprintf("Already on version %d", to.Version))
	}
	if _, err := camera.Load(to, int(r.Width), int(r.Height)); err != nil {
		return block(err.Error())
	}
	if r.Labelers != "" {
		return block("Being labeled by " + r.Labelers)
	}
	busy, err := s.busyJob(ctx, q, r.ID)
	if err != nil {
		return rpc.Internal(err, "list jobs")
	}
	return block(busy)
}

// busyJob says which job working on the video's frames stops re-correcting
// it, or "" when none does.
func (s *Service) busyJob(ctx context.Context, q *db.Queries, videoID int64) (string, error) {
	tracks, err := q.ListVideoTrackIDs(ctx, videoID)
	if err != nil {
		return "", err
	}
	clips, err := q.ListAllVideoClipIDs(ctx, videoID)
	if err != nil {
		return "", err
	}
	trials, err := q.ListVideoTrialIDs(ctx, videoID)
	if err != nil {
		return "", err
	}
	kinds := slices.Collect(maps.Keys(busyKinds))
	// Jobs on tracks, clips, and trials name them in their args. The others
	// work on every video.
	params := river.NewJobListParams().
		States(rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
			rivertype.JobStateRunning, rivertype.JobStateScheduled).
		Kinds(kinds...).
		Where(`CASE
			WHEN args->>'track_id' IS NOT NULL THEN (args->>'track_id')::bigint = ANY(@tracks::bigint[])
			WHEN args->>'clip_id' IS NOT NULL THEN (args->>'clip_id')::bigint = ANY(@clips::bigint[])
			WHEN args->>'trial_id' IS NOT NULL THEN (args->>'trial_id')::bigint = ANY(@trials::bigint[])
			ELSE true
		END`, river.NamedArgs{"tracks": tracks, "clips": clips, "trials": trials}).
		First(1)
	res, err := s.jobs.JobList(ctx, params)
	if err != nil {
		return "", err
	}
	if len(res.Jobs) == 0 {
		return "", nil
	}
	return busyKinds[res.Jobs[0].Kind], nil
}

func (s *Service) PreviewRecorrect(ctx context.Context, req *krillv1.PreviewRecorrectRequest) (*krillv1.PreviewRecorrectResponse, error) {
	rs, err := s.recorrections(ctx, s.q, unique(req.GetVideoIds()))
	if err != nil {
		return nil, err
	}
	out := &krillv1.PreviewRecorrectResponse{Videos: make([]*krillv1.RecorrectImpact, len(rs))}
	for i, r := range rs {
		out.Videos[i] = r.impact
	}
	return out, nil
}

func (s *Service) RecorrectVideos(ctx context.Context, req *krillv1.RecorrectVideosRequest) (*krillv1.RecorrectVideosResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	rs, err := s.recorrections(ctx, q, unique(req.GetVideoIds()))
	if err != nil {
		return nil, err
	}
	jobs := make([]river.InsertManyParams, len(rs))
	videoNames := make([]string, len(rs))
	for i, r := range rs {
		v := r.impact
		if v.GetBlocked() != "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s: %s", v.GetName(), v.GetBlocked()))
		}
		_, err := q.QueueRecorrect(ctx, db.QueueRecorrectParams{ID: v.GetVideoId(), VersionID: r.to.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s changed; try again", v.GetName()))
		}
		if err != nil {
			return nil, rpc.Internal(err, "queue video")
		}
		var from any
		if v.GetFromVersion() != 0 {
			from = v.GetFromVersion()
		}
		err = audit.Record(ctx, q, audit.Entry{
			Action:     audit.VideoRecorrect,
			TargetType: audit.TargetVideo,
			TargetID:   strconv.FormatInt(v.GetVideoId(), 10),
			TargetName: v.GetName(),
			Details: map[string]any{
				"from":           from,
				"to":             v.GetToVersion(),
				"camera":         v.GetCameraSerial(),
				"boxes":          v.GetBoxCount(),
				"keypoint_boxes": v.GetKeypointBoxCount(),
				"gold_frames":    v.GetGoldFrameCount(),
			},
		})
		if err != nil {
			return nil, rpc.Internal(err, "record audit entry")
		}
		jobs[i] = river.InsertManyParams{Args: ingest.RecorrectArgs{VideoID: v.GetVideoId(), ProfileVersionID: r.to.ID}}
		videoNames[i] = v.GetName()
	}
	res, err := s.jobs.InsertManyTx(ctx, tx, jobs)
	if err != nil {
		return nil, rpc.Internal(err, "queue re-correct")
	}
	job, err := s.createJob(ctx, q, kindRecorrect, names(videoNames, "videos"), jobIDs(res))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	return &krillv1.RecorrectVideosResponse{Job: job}, nil
}
