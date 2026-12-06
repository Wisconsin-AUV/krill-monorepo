package depth

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/gen/krill/v1/krillv1connect"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	urlExpiry = 12 * time.Hour
	// A clip's frames fit with room to spare.
	maxFrames = 5000
)

type Service struct {
	krillv1connect.UnimplementedDepthServiceHandler
	q     *db.Queries
	store *storage.Store
	jobs  *river.Client[pgx.Tx]
}

func NewService(pool *pgxpool.Pool, store *storage.Store, jobs *river.Client[pgx.Tx]) *Service {
	return &Service{q: db.New(pool), store: store, jobs: jobs}
}

func (s *Service) GetDepth(ctx context.Context, req *krillv1.GetDepthRequest) (*krillv1.GetDepthResponse, error) {
	if len(req.GetFrameIndexes()) > maxFrames {
		return nil, rpc.Invalid("ask for at most %d frames at a time", maxFrames)
	}
	v, err := s.q.GetVideoDepth(ctx, req.GetVideoId())
	if err == nil && v.DeletedAt.Valid {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return nil, rpc.DBError(err, "video")
	}
	out := &krillv1.GetDepthResponse{}
	switch {
	case !v.CameraProfileVersionID.Valid:
		out.Unavailable = "Only ZED recordings have depth."
		return out, nil
	case v.Status != "ready":
		out.Unavailable = "The video hasn't finished importing."
		return out, nil
	}
	frames, err := s.q.GetCameraProfileVersion(ctx, v.CameraProfileVersionID.Int64)
	if err != nil {
		return nil, rpc.Internal(err, "load camera profile")
	}
	if !frames.Rectify {
		out.Unavailable = fmt.Sprintf("Camera %s's profile version %d doesn't rectify the eyes into a pair, so they can't give depth.", frames.Serial, frames.Version)
		return out, nil
	}
	latest, err := s.q.GetCameraProfile(ctx, frames.Serial)
	if err != nil {
		return nil, rpc.Internal(err, "load camera profile")
	}
	out.Ready = v.DepthProfileVersionID.Valid
	out.Stale = out.Ready && v.DepthVersion.Int32 < latest.Version
	if out.Computing, err = Queued(ctx, s.jobs, v.ID); err != nil {
		return nil, rpc.Internal(err, "list depth jobs")
	}
	if (!out.Ready || out.Stale) && !out.Computing {
		if _, err := s.jobs.Insert(ctx, Args{VideoID: v.ID}, nil); err != nil {
			return nil, rpc.Internal(err, "queue depth")
		}
		out.Computing = true
	}
	if !out.Ready {
		return out, nil
	}

	info, err := ReadInfo(ctx, s.store, v.ID)
	if err != nil {
		return nil, rpc.Internal(err, "load depth info")
	}
	out.Geometry = &krillv1.DepthGeometry{
		Width: int32(info.Width), Height: int32(info.Height), Scale: info.Scale, //nolint:gosec // frame sizes
		FocalLength: info.FocalLength, BaselineM: info.BaselineM,
		ProfileVersion: info.ProfileVersion, CurrentProfileVersion: latest.Version,
	}
	for _, idx := range req.GetFrameIndexes() {
		if idx < 0 || idx >= v.FrameCount {
			continue
		}
		f := &krillv1.FrameDepth{Index: idx}
		if f.DepthUrl, err = s.store.PresignGet(ctx, storage.DepthKey(v.ID, idx), urlExpiry, ""); err != nil {
			return nil, rpc.Internal(err, "presign depth")
		}
		if f.MaskUrl, err = s.store.PresignGet(ctx, storage.DepthMaskKey(v.ID, idx), urlExpiry, ""); err != nil {
			return nil, rpc.Internal(err, "presign depth mask")
		}
		out.Frames = append(out.Frames, f)
	}
	return out, nil
}

// ReadInfo reads what the video's stored depth is, from its depth.json.
func ReadInfo(ctx context.Context, store *storage.Store, videoID int64) (Info, error) {
	r, err := store.Get(ctx, storage.DepthInfoKey(videoID))
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = r.Close() }()
	var info Info
	if err := json.NewDecoder(r).Decode(&info); err != nil {
		return Info{}, fmt.Errorf("decode %s: %w", storage.DepthInfoKey(videoID), err)
	}
	return info, nil
}

// Queued reports whether the video has a depth job that hasn't finished.
func Queued(ctx context.Context, jobs *river.Client[pgx.Tx], videoID int64) (bool, error) {
	params := river.NewJobListParams().
		Kinds(Args{}.Kind()).
		States(rivertype.JobStateAvailable, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled, rivertype.JobStatePending).
		First(1000)
	res, err := jobs.JobList(ctx, params)
	if err != nil {
		return false, err
	}
	for _, job := range res.Jobs {
		var args Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			return false, fmt.Errorf("decode job %d: %w", job.ID, err)
		}
		if args.VideoID == videoID {
			return true, nil
		}
	}
	return false, nil
}
