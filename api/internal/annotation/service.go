package annotation

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/gen/krill/v1/krillv1connect"
	"github.com/wauv/krill/api/internal/auth"
	"github.com/wauv/krill/api/internal/boxsize"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/review"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/taxonomy"
	"github.com/wauv/krill/api/internal/video"
)

type Service struct {
	krillv1connect.UnimplementedAnnotationServiceHandler
	pool    *pgxpool.Pool
	q       *db.Queries
	present *video.Presenter
	jobs    *river.Client[pgx.Tx]
	gold    func() review.GoldRouting
}

func NewService(pool *pgxpool.Pool, store *storage.Store, jobs *river.Client[pgx.Tx], gold func() review.GoldRouting) *Service {
	return &Service{pool: pool, q: db.New(pool), present: video.NewPresenter(store), jobs: jobs, gold: gold}
}

// claim marks the caller as working on the clip. A failed claim should not
// fail the edit that triggered it. Reviewers fixing labels only keep their own
// claims alive, so a fix does not take the clip from the queue.
func (s *Service) claim(ctx context.Context, clipID int64) {
	ctx = context.WithoutCancel(ctx)
	me := auth.CallerID(ctx)
	var err error
	if auth.CallerCan(ctx, krillv1.Permission_PERMISSION_REVIEW_LABELS) {
		err = s.q.RefreshClipClaim(ctx, db.RefreshClipClaimParams{ClipID: clipID, UserID: me})
	} else {
		_, err = s.q.ClaimClip(ctx, db.ClaimClipParams{
			ClipID: clipID, UserID: me, StaleBefore: video.StaleBefore(time.Now()),
		})
	}
	if err != nil {
		slog.Warn("claim clip", "clip_id", clipID, "err", err)
	}
}

var errWrongClip = connect.NewError(connect.CodeInvalidArgument, errors.New("frame is not in the track's clip"))

func (s *Service) typeAttributes(ctx context.Context, q *db.Queries, labelTypeID int64) ([]taxonomy.Attribute, error) {
	lt, err := q.GetLabelType(ctx, labelTypeID)
	if err != nil {
		return nil, rpc.DBError(err, "label type")
	}
	attrs, err := taxonomy.ParseAttributes(lt.Attributes)
	if err != nil {
		return nil, rpc.Internal(err, "decode label type")
	}
	return attrs, nil
}

// shape is what a label type's boxes carry besides their bounds.
type shape struct {
	oriented bool
	pose     taxonomy.Pose
}

func (s *Service) shape(ctx context.Context, labelTypeID int64) (shape, error) {
	lt, err := s.q.GetLabelType(ctx, labelTypeID)
	if err != nil {
		return shape{}, rpc.DBError(err, "label type")
	}
	pose, err := taxonomy.ParsePose(lt)
	if err != nil {
		return shape{}, rpc.Internal(err, "decode label type")
	}
	return shape{oriented: lt.Oriented, pose: pose}, nil
}

// clamp is ClampCorners and ClampKeypoints for a box of the type.
func (sh shape) clamp(b *krillv1.Box) (x, y, w, h float64, corners, keypoints []float64, err error) {
	x, y, w, h, corners, err = ClampCorners(b, sh.oriented)
	if err != nil {
		return 0, 0, 0, 0, nil, nil, err
	}
	if keypoints, err = ClampKeypoints(b.GetKeypoints(), sh.pose); err != nil {
		return 0, 0, 0, 0, nil, nil, err
	}
	return x, y, w, h, corners, keypoints, nil
}

// newTrackAttributes checks and encodes the attributes for a new track.
func (s *Service) newTrackAttributes(ctx context.Context, labelTypeID int64, values map[string]string) ([]byte, error) {
	defs, err := s.typeAttributes(ctx, s.q, labelTypeID)
	if err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]string{}
	}
	if err := taxonomy.CheckValues(defs, values); err != nil {
		return nil, rpc.Invalid("%s", err)
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, rpc.Internal(err, "encode attributes")
	}
	return raw, nil
}

func (s *Service) CreateTrack(ctx context.Context, req *krillv1.CreateTrackRequest) (*krillv1.CreateTrackResponse, error) {
	sh, err := s.shape(ctx, req.GetLabelTypeId())
	if err != nil {
		return nil, err
	}
	x, y, w, h, corners, keypoints, err := sh.clamp(req.GetBox())
	if err != nil {
		return nil, rpc.Invalid("%s", err)
	}
	frame, err := s.q.GetFrame(ctx, req.GetFrameId())
	if err != nil {
		return nil, rpc.DBError(err, "frame")
	}
	if frame.ClipID != req.GetClipId() {
		return nil, errWrongClip
	}
	raw, err := s.newTrackAttributes(ctx, req.GetLabelTypeId(), req.GetAttributes())
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)

	track, err := q.CreateTrack(ctx, db.CreateTrackParams{ClipID: frame.ClipID, LabelTypeID: req.GetLabelTypeId(), Attributes: raw})
	if err != nil {
		return nil, rpc.Internal(err, "create track")
	}
	if err := recordBoxEvents(ctx, q, auth.CallerID(ctx), track.ID, &frame.ID, opSet, rect{x, y, w, h}); err != nil {
		return nil, rpc.Internal(err, "create box")
	}
	ann, err := q.UpsertAnnotation(ctx, db.UpsertAnnotationParams{
		TrackID: track.ID, FrameID: frame.ID, X: x, Y: y, Width: w, Height: h, Corners: corners, Keypoints: keypoints,
		UserID: auth.CallerID(ctx),
	})
	if err != nil {
		return nil, rpc.Internal(err, "create box")
	}
	if err := q.ClearEmptyFrame(ctx, frame.ID); err != nil {
		return nil, rpc.Internal(err, "update frame status")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, frame.ClipID)

	out, err := Track(track)
	if err != nil {
		return nil, rpc.Internal(err, "decode track")
	}
	return &krillv1.CreateTrackResponse{Track: out, Annotation: Annotation(ann)}, nil
}

func (s *Service) UpdateTrack(ctx context.Context, req *krillv1.UpdateTrackRequest) (*krillv1.UpdateTrackResponse, error) {
	track, err := s.q.GetTrack(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "track")
	}
	values, err := taxonomy.ParseValues(track.Attributes)
	if err != nil {
		return nil, rpc.Internal(err, "decode track")
	}

	old := values
	labelTypeID := track.LabelTypeID
	if req.LabelTypeId != nil {
		labelTypeID = req.GetLabelTypeId()
	}
	defs, err := s.typeAttributes(ctx, s.q, labelTypeID)
	if err != nil {
		return nil, err
	}
	if req.GetSetAttributes() {
		values = req.GetAttributes()
		if values == nil {
			values = map[string]string{}
		}
		if err := taxonomy.CheckValues(defs, values); err != nil {
			return nil, rpc.Invalid("%s", err)
		}
	} else {
		values = taxonomy.KeepValid(defs, values)
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, rpc.Internal(err, "encode attributes")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	if labelTypeID != track.LabelTypeID {
		if err := recordBoxEvents(ctx, q, auth.CallerID(ctx), track.ID, nil, opRelabel, rect{}); err != nil {
			return nil, rpc.Internal(err, "update track")
		}
		same, err := s.sameKeypoints(ctx, track.LabelTypeID, labelTypeID)
		if err != nil {
			return nil, err
		}
		if !same {
			if err := q.ClearTrackKeypoints(ctx, track.ID); err != nil {
				return nil, rpc.Internal(err, "update track")
			}
		}
	}
	updated, err := q.UpdateTrack(ctx, db.UpdateTrackParams{
		ID: track.ID, LabelTypeID: labelTypeID, Attributes: raw,
		ClassEdited: labelTypeID != track.LabelTypeID || !maps.Equal(old, values),
	})
	if err != nil {
		return nil, rpc.DBError(err, "track")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, updated.ClipID)
	out, err := Track(updated)
	if err != nil {
		return nil, rpc.Internal(err, "decode track")
	}
	return &krillv1.UpdateTrackResponse{Track: out}, nil
}

func (s *Service) DeleteTrack(ctx context.Context, req *krillv1.DeleteTrackRequest) (*krillv1.DeleteTrackResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	if err := recordBoxEvents(ctx, q, auth.CallerID(ctx), req.GetId(), nil, opDelete, rect{}); err != nil {
		return nil, rpc.Internal(err, "delete track")
	}
	clipID, err := q.DeleteTrack(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "track")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, clipID)
	return &krillv1.DeleteTrackResponse{}, nil
}

// sameKeypoints reports whether two label types' keypoints are the same, so
// a box's keypoints mean the same on either.
func (s *Service) sameKeypoints(ctx context.Context, a, b int64) (bool, error) {
	from, err := s.shape(ctx, a)
	if err != nil {
		return false, err
	}
	to, err := s.shape(ctx, b)
	if err != nil {
		return false, err
	}
	return slices.Equal(from.pose.Names(), to.pose.Names()), nil
}

// sameClip returns the track after checking the frame is in its clip.
func (s *Service) sameClip(ctx context.Context, trackID, frameID int64) (db.Track, error) {
	track, err := s.q.GetTrack(ctx, trackID)
	if err != nil {
		return db.Track{}, rpc.DBError(err, "track")
	}
	frame, err := s.q.GetFrame(ctx, frameID)
	if err != nil {
		return db.Track{}, rpc.DBError(err, "frame")
	}
	if frame.ClipID != track.ClipID {
		return db.Track{}, errWrongClip
	}
	return track, nil
}

func (s *Service) SetBox(ctx context.Context, req *krillv1.SetBoxRequest) (*krillv1.SetBoxResponse, error) {
	track, err := s.sameClip(ctx, req.GetTrackId(), req.GetFrameId())
	if err != nil {
		return nil, err
	}
	sh, err := s.shape(ctx, track.LabelTypeID)
	if err != nil {
		return nil, err
	}
	x, y, w, h, corners, keypoints, err := sh.clamp(req.GetBox())
	if err != nil {
		return nil, rpc.Invalid("%s", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	frameID := req.GetFrameId()
	if err := recordBoxEvents(ctx, q, auth.CallerID(ctx), req.GetTrackId(), &frameID, opSet, rect{x, y, w, h}); err != nil {
		return nil, rpc.Internal(err, "save box")
	}
	ann, err := q.UpsertAnnotation(ctx, db.UpsertAnnotationParams{
		TrackID: req.GetTrackId(), FrameID: frameID, X: x, Y: y, Width: w, Height: h, Corners: corners,
		Keypoints: keypoints, UserID: auth.CallerID(ctx),
	})
	if err != nil {
		return nil, rpc.Internal(err, "save box")
	}
	// A frame marked empty that now has a box needs to be confirmed again.
	if err := q.ClearEmptyFrame(ctx, frameID); err != nil {
		return nil, rpc.Internal(err, "update frame status")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, track.ClipID)
	return &krillv1.SetBoxResponse{Annotation: Annotation(ann)}, nil
}

func (s *Service) DeleteBox(ctx context.Context, req *krillv1.DeleteBoxRequest) (*krillv1.DeleteBoxResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)

	frameID := req.GetFrameId()
	if err := recordBoxEvents(ctx, q, auth.CallerID(ctx), req.GetTrackId(), &frameID, opDelete, rect{}); err != nil {
		return nil, rpc.Internal(err, "delete box")
	}
	clipID, err := q.DeleteAnnotation(ctx, db.DeleteAnnotationParams{TrackID: req.GetTrackId(), FrameID: frameID})
	if err != nil {
		return nil, rpc.DBError(err, "box")
	}
	left, err := q.CountTrackAnnotations(ctx, req.GetTrackId())
	if err != nil {
		return nil, rpc.Internal(err, "count boxes")
	}
	if left == 0 {
		if _, err := q.DeleteTrack(ctx, req.GetTrackId()); err != nil {
			return nil, rpc.Internal(err, "delete empty track")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, clipID)
	return &krillv1.DeleteBoxResponse{TrackDeleted: left == 0}, nil
}

func (s *Service) CopyBoxes(ctx context.Context, req *krillv1.CopyBoxesRequest) (*krillv1.CopyBoxesResponse, error) {
	from, err := s.q.GetFrame(ctx, req.GetFromFrameId())
	if err != nil {
		return nil, rpc.DBError(err, "source frame")
	}
	to, err := s.q.GetFrame(ctx, req.GetToFrameId())
	if err != nil {
		return nil, rpc.DBError(err, "target frame")
	}
	if from.ClipID != to.ClipID {
		return nil, rpc.Invalid("frames are in different clips")
	}
	trackIDs := req.GetTrackIds()
	if trackIDs == nil {
		trackIDs = []int64{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	rows, err := q.CopyAnnotations(ctx, db.CopyAnnotationsParams{
		FromFrameID: from.ID, ToFrameID: to.ID, TrackIds: trackIDs, UserID: auth.CallerID(ctx),
	})
	if err != nil {
		return nil, rpc.Internal(err, "copy boxes")
	}
	if len(rows) > 0 {
		if err := recordCopies(ctx, q, auth.CallerID(ctx), to, rows); err != nil {
			return nil, rpc.Internal(err, "copy boxes")
		}
		if err := q.ClearEmptyFrame(ctx, to.ID); err != nil {
			return nil, rpc.Internal(err, "update frame status")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, to.ClipID)
	out := make([]*krillv1.Annotation, len(rows))
	for i, a := range rows {
		out[i] = Annotation(a)
	}
	return &krillv1.CopyBoxesResponse{Annotations: out}, nil
}

func (s *Service) SetFrameStatus(ctx context.Context, req *krillv1.SetFrameStatusRequest) (*krillv1.SetFrameStatusResponse, error) {
	status, ok := frameStatusFromProto(req.GetStatus())
	if !ok {
		return nil, rpc.Invalid("unknown frame status %v", req.GetStatus())
	}
	if status == "empty" {
		boxes, err := s.q.CountFrameAnnotations(ctx, req.GetFrameId())
		if err != nil {
			return nil, rpc.Internal(err, "count boxes")
		}
		if boxes > 0 {
			return nil, connect.NewError(connect.CodeFailedPrecondition,
				errors.New("frame has boxes; delete them before marking it empty"))
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	saved, err := q.SetFrameStatus(ctx, db.SetFrameStatusParams{
		ID: req.GetFrameId(), Status: status, UserID: auth.CallerID(ctx),
	})
	if err != nil {
		return nil, rpc.DBError(err, "frame")
	}
	if status == "labeled" {
		err := q.RecordAcceptedProposals(ctx, db.RecordAcceptedProposalsParams{FrameID: req.GetFrameId(), UserID: auth.CallerID(ctx)})
		if err != nil {
			return nil, rpc.Internal(err, "accept proposals")
		}
		err = q.AcceptFrameProposals(ctx, db.AcceptFrameProposalsParams{FrameID: req.GetFrameId(), UserID: auth.CallerID(ctx)})
		if err != nil {
			return nil, rpc.Internal(err, "accept proposals")
		}
		v, err := q.GetVideoDepth(ctx, saved.VideoID)
		if err != nil {
			return nil, rpc.Internal(err, "load video")
		}
		if v.DepthProfileVersionID.Valid {
			args := boxsize.Args{VideoID: saved.VideoID, FrameIDs: []int64{req.GetFrameId()}}
			if _, err := s.jobs.InsertTx(ctx, tx, args, nil); err != nil {
				return nil, rpc.Internal(err, "queue box size check")
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.claim(ctx, saved.ClipID)
	if status != "unlabeled" {
		if err := s.gold().FrameDone(ctx, s.q, req.GetFrameId(), auth.CallerID(ctx)); err != nil {
			slog.Warn("route frame to review", "frame_id", req.GetFrameId(), "err", err)
		}
	}
	return &krillv1.SetFrameStatusResponse{Status: FrameStatus(saved.Status)}, nil
}
