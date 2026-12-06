package tracker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/annotation"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/export"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/taxonomy"
)

const (
	// stereoChunk frames go to the worker at a time, so clicks wait for at
	// most one chunk.
	stereoChunk = 50
	// stereoPickupTimeout is long because stereo tasks wait behind every
	// click.
	stereoPickupTimeout = 10 * time.Minute
)

// stereoBox is a box a stereo task looks for in the right eye, with what its
// result is checked against and saved with.
type stereoBox struct {
	left      export.Box
	profileID int64
	pose      taxonomy.Pose
	oriented  bool
}

// Stereo finds the boxes of stereo videos' left eyes in their right eyes on
// the GPU worker, and stores them for exports.
type Stereo struct {
	pool       *pgxpool.Pool
	store      *storage.Store
	dispatcher *Dispatcher
}

func NewStereo(pool *pgxpool.Pool, store *storage.Store, dispatcher *Dispatcher) *Stereo {
	return &Stereo{pool: pool, store: store, dispatcher: dispatcher}
}

func (s *Stereo) MatchRightEye(ctx context.Context, frames []export.PendingFrame) error {
	rows, err := db.New(s.pool).ListAllLabelTypes(ctx)
	if err != nil {
		return fmt.Errorf("list label types: %w", err)
	}
	types := make(map[int64]db.LabelType, len(rows))
	for _, t := range rows {
		types[t.ID] = t
	}
	start := time.Now()
	for i := 0; i < len(frames); i += stereoChunk {
		if err := s.match(ctx, frames[i:min(i+stereoChunk, len(frames))], types); err != nil {
			return err
		}
	}
	slog.Info("right-eye boxes found", "frames", len(frames), "took", time.Since(start).Round(time.Second))
	return nil
}

func (s *Stereo) match(ctx context.Context, frames []export.PendingFrame, types map[int64]db.LabelType) error {
	id := s.dispatcher.nextID()
	msg := &krillv1.StereoTask{Id: id, Frames: make([]*krillv1.StereoFrame, len(frames))}
	boxes := map[int64]stereoBox{}
	for i, pf := range frames {
		f := pf.Frame
		left, err := s.store.PresignGetInternal(ctx, storage.FrameKey(f.VideoID, f.Idx), frameURLExpiry)
		if err != nil {
			return err
		}
		right, err := s.store.PresignGetInternal(ctx, storage.RightFrameKey(f.VideoID, f.Idx), frameURLExpiry)
		if err != nil {
			return err
		}
		sf := &krillv1.StereoFrame{FrameId: f.ID, LeftUrl: left, RightUrl: right}
		for _, b := range pf.Boxes {
			lt, ok := types[b.TypeID]
			if !ok {
				continue
			}
			pose, err := taxonomy.ParsePose(lt)
			if err != nil {
				return err
			}
			sf.Boxes = append(sf.Boxes, &krillv1.OrientBox{AnnotationId: b.ID, Box: &krillv1.Box{
				X: b.X, Y: b.Y, Width: b.W, Height: b.H,
				Corners: annotation.Corners(b.Corners), Keypoints: annotation.Keypoints(b.Keypoints),
			}})
			boxes[b.ID] = stereoBox{left: b, profileID: pf.ProfileID, pose: pose, oriented: lt.Oriented}
		}
		msg.Frames[i] = sf
	}
	t := newBareTask(id, background, &krillv1.NextTaskResponse{Task: &krillv1.NextTaskResponse_Stereo{Stereo: msg}})
	t.stereo = boxes
	if err := run(ctx, s.dispatcher, t, stereoPickupTimeout); err != nil {
		return fmt.Errorf("frames %d to %d: %w", frames[0].Frame.ID, frames[len(frames)-1].Frame.ID, err)
	}
	return nil
}

func (s *Service) ReportStereo(ctx context.Context, req *krillv1.ReportStereoRequest) (*krillv1.ReportStereoResponse, error) {
	t, ok := s.dispatcher.get(req.GetTaskId())
	if !ok {
		return nil, errUnknownTask
	}
	if t.msg.GetStereo() == nil {
		return nil, rpc.Invalid("task %d is not a stereo task", t.id)
	}
	rows := make([]db.SaveRightEyeBoxParams, 0, len(req.GetMatches()))
	for _, m := range req.GetMatches() {
		b, ok := t.stereo[m.GetAnnotationId()]
		if !ok {
			return nil, rpc.Invalid("box %d is not part of the task", m.GetAnnotationId())
		}
		p, err := rightEyeRow(b, m)
		if err != nil {
			return nil, rpc.Invalid("box %d: %s", m.GetAnnotationId(), err)
		}
		p.Model = req.GetModel()
		rows = append(rows, p)
	}
	if err := s.saveRightEye(ctx, rows); err != nil {
		t.finish(err)
		return nil, rpc.Internal(err, "save right-eye boxes")
	}
	if req.GetDone() {
		t.finish(nil)
	} else {
		t.touch()
	}
	return &krillv1.ReportStereoResponse{}, nil
}

// rightEyeRow checks what the worker found for b. A box it found entirely
// outside the right eye is dropped, since that eye can't show it.
func rightEyeRow(b stereoBox, m *krillv1.StereoMatch) (db.SaveRightEyeBoxParams, error) {
	p := db.SaveRightEyeBoxParams{
		AnnotationID:           b.left.ID,
		CameraProfileVersionID: b.profileID,
		LeftX:                  b.left.X,
		LeftY:                  b.left.Y,
		LeftWidth:              b.left.W,
		LeftHeight:             b.left.H,
		LeftCorners:            b.left.Corners,
		LeftKeypoints:          b.left.Keypoints,
		Disparity:              m.GetDisparity(),
		Dropped:                m.GetDropped(),
	}
	if p.Dropped != "" {
		return p, nil
	}
	if m.GetBox() == nil {
		return p, fmt.Errorf("found without a box")
	}
	x, y, w, h, corners, err := annotation.ClampCorners(m.GetBox(), b.oriented && b.left.Corners != nil)
	if err != nil {
		p.Dropped = "outside the right eye"
		return p, nil //nolint:nilerr // a box past the frame is a result, not a bad report
	}
	if b.left.Corners != nil && corners == nil {
		return p, fmt.Errorf("found without its corners")
	}
	var kps []float64
	if b.left.Keypoints != nil {
		if kps, err = annotation.ClampKeypoints(m.GetBox().GetKeypoints(), b.pose); err != nil {
			return p, err
		}
		if kps == nil {
			return p, fmt.Errorf("found without its keypoints")
		}
	}
	p.X = pgtype.Float8{Float64: x, Valid: true}
	p.Y = pgtype.Float8{Float64: y, Valid: true}
	p.Width = pgtype.Float8{Float64: w, Valid: true}
	p.Height = pgtype.Float8{Float64: h, Valid: true}
	p.Corners = corners
	p.Keypoints = kps
	return p, nil
}

func (s *Service) saveRightEye(ctx context.Context, rows []db.SaveRightEyeBoxParams) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	for _, r := range rows {
		if err := q.SaveRightEyeBox(ctx, r); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
