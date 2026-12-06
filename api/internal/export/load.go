package export

import (
	"context"
	"fmt"
	"math"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/config"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/taxonomy"
)

const (
	maxStride            = config.MaxExportStride
	maxDedupDistance     = config.MaxExportDedupDistance
	maxValFraction       = config.MaxExportValFraction
	defaultDedupDistance = 4
	defaultStillSeconds  = 5
	minStillSeconds      = 0.5
	maxStillSeconds      = 60
)

// Normalize fills defaults and rejects out-of-range options.
func Normalize(o *krillv1.ExportOptions) (*krillv1.ExportOptions, error) {
	out := &krillv1.ExportOptions{
		ValFraction:     o.GetValFraction(),
		Stride:          o.GetStride(),
		Dedup:           o.GetDedup(),
		DedupDistance:   o.GetDedupDistance(),
		ThinStill:       o.GetThinStill(),
		StillSeconds:    o.GetStillSeconds(),
		VideoIds:        o.GetVideoIds(),
		AugmentedCopies: o.GetAugmentedCopies(),
		RightEye:        o.GetRightEye(),
		DropBlurry:      o.GetDropBlurry(),
	}
	if out.GetStride() == 0 {
		out.Stride = 1
	}
	if out.GetDedup() && out.GetDedupDistance() == 0 {
		out.DedupDistance = defaultDedupDistance
	}
	if !out.GetThinStill() {
		out.StillSeconds = 0
	} else if out.GetStillSeconds() == 0 {
		out.StillSeconds = defaultStillSeconds
	}
	if out.GetValFraction() < 0 || out.GetValFraction() > maxValFraction {
		return nil, fmt.Errorf("val_fraction must be between 0 and %.1f", maxValFraction)
	}
	if out.GetStride() < 1 || out.GetStride() > maxStride {
		return nil, fmt.Errorf("stride must be between 1 and %d", maxStride)
	}
	if out.GetDedupDistance() < 0 || out.GetDedupDistance() > maxDedupDistance {
		return nil, fmt.Errorf("dedup_distance must be between 0 and %d", maxDedupDistance)
	}
	if s := out.GetStillSeconds(); out.GetThinStill() && (math.IsNaN(float64(s)) || s < minStillSeconds || s > maxStillSeconds) {
		return nil, fmt.Errorf("still_seconds must be between %g and %d", minStillSeconds, maxStillSeconds)
	}
	if out.GetAugmentedCopies() < 0 || out.GetAugmentedCopies() > maxAugmentedCopies {
		return nil, fmt.Errorf("augmented_copies must be between 0 and %d", maxAugmentedCopies)
	}
	var err error
	if out.Augmentation, err = NormalizeAugmentation(o.GetAugmentation()); err != nil {
		return nil, err
	}
	return out, nil
}

// Load plans the export from the database, reading IMU recordings through
// open when the options thin still runs.
func Load(ctx context.Context, q *db.Queries, open Opener, o *krillv1.ExportOptions) (Plan, error) {
	ids := o.GetVideoIds()
	if ids == nil {
		ids = []int64{}
	}

	typeRows, err := q.ListAllLabelTypes(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("list label types: %w", err)
	}
	types := make([]LabelType, len(typeRows))
	for i, t := range typeRows {
		attrs, err := taxonomy.ParseAttributes(t.Attributes)
		if err != nil {
			return Plan{}, fmt.Errorf("label type %d: %w", t.ID, err)
		}
		pose, err := taxonomy.ParsePose(t)
		if err != nil {
			return Plan{}, err
		}
		types[i] = LabelType{ID: t.ID, Name: t.Name, Color: t.Color, Attributes: attrs, Oriented: t.Oriented, Pose: pose, Size: t.Size.Float64}
	}

	videoRows, err := q.ListExportVideos(ctx, ids)
	if err != nil {
		return Plan{}, fmt.Errorf("list videos: %w", err)
	}
	videos := make([]Video, len(videoRows))
	for i, v := range videoRows {
		videos[i] = Video{ID: v.ID, Name: v.Name, Split: v.Split, FieldOfView: v.FieldOfView.Float64, Stereo: v.Stereo, ProfileID: v.CameraProfileVersionID.Int64}
	}

	frameRows, err := q.ListExportFrames(ctx, ids)
	if err != nil {
		return Plan{}, fmt.Errorf("list frames: %w", err)
	}
	frames := make([]Frame, len(frameRows))
	for i, f := range frameRows {
		frames[i] = Frame{
			ID: f.ID, VideoID: f.VideoID, ClipID: f.ClipID, Idx: f.Idx,
			PHash:  uint64(f.Phash), //nolint:gosec // stored bit-for-bit in a bigint
			Status: f.Status,
			Blurry: f.Blurry,
		}
	}
	if o.GetThinStill() {
		if err := markStill(ctx, q, open, ids, frames); err != nil {
			return Plan{}, err
		}
	}

	boxRows, err := q.ListExportAnnotations(ctx, ids)
	if err != nil {
		return Plan{}, fmt.Errorf("list boxes: %w", err)
	}
	var right map[int64]*RightBox
	if o.GetRightEye() {
		if right, err = loadRightEye(ctx, q, ids); err != nil {
			return Plan{}, err
		}
	}
	boxes := make([]Box, len(boxRows))
	for i, b := range boxRows {
		values, err := taxonomy.ParseValues(b.Attributes)
		if err != nil {
			return Plan{}, fmt.Errorf("box on frame %d: %w", b.FrameID, err)
		}
		boxes[i] = Box{
			ID: b.ID, Right: right[b.ID], FrameID: b.FrameID, X: b.X, Y: b.Y, W: b.Width, H: b.Height, Corners: b.Corners, Keypoints: b.Keypoints,
			Status: b.Status, TrackUnconfirmed: b.TrackUnconfirmed, TypeID: b.LabelTypeID, Attributes: values,
		}
	}

	plan := Build(Options{
		ValFraction:     float64(o.GetValFraction()),
		Stride:          int(o.GetStride()),
		Dedup:           o.GetDedup(),
		DedupDistance:   int(o.GetDedupDistance()),
		ThinStill:       o.GetThinStill(),
		StillSeconds:    float64(o.GetStillSeconds()),
		AugmentedCopies: int(o.GetAugmentedCopies()),
		RightEye:        o.GetRightEye(),
		DropBlurry:      o.GetDropBlurry(),
	}, types, videos, frames, boxes)
	if plan.Copies > 0 {
		plan.Augmentation = o.GetAugmentation()
		if plan.Augmentation == nil {
			plan.Augmentation = DefaultAugmentation()
		}
	}
	if plan.Copies > 0 && plan.Augmentation.GetDistractors() > 0 {
		ids, err := q.ListReadyDistractorIDs(ctx, maxDistractors)
		if err != nil {
			return Plan{}, fmt.Errorf("list distractors: %w", err)
		}
		for _, id := range ids {
			plan.Distractors = append(plan.Distractors, storage.DistractorKey(id))
		}
	}
	return plan, nil
}

func loadRightEye(ctx context.Context, q *db.Queries, videoIDs []int64) (map[int64]*RightBox, error) {
	rows, err := q.ListRightEyeBoxes(ctx, videoIDs)
	if err != nil {
		return nil, fmt.Errorf("list right-eye boxes: %w", err)
	}
	out := make(map[int64]*RightBox, len(rows))
	for _, r := range rows {
		out[r.AnnotationID] = &RightBox{
			X: r.X.Float64, Y: r.Y.Float64, W: r.Width.Float64, H: r.Height.Float64,
			Corners: r.Corners, Keypoints: r.Keypoints, Dropped: r.Dropped,
		}
	}
	return out, nil
}

// RightEyeMatcher looks for the boxes of frames' left eyes in their right
// eyes, and stores what it finds for Load to read.
type RightEyeMatcher interface {
	MatchRightEye(ctx context.Context, frames []PendingFrame) error
}

// Prepare is Load after the boxes not yet looked for in the right eye are
// looked for. The plan may still leave out right eyes of boxes that changed
// meanwhile.
func Prepare(ctx context.Context, q *db.Queries, open Opener, o *krillv1.ExportOptions, m RightEyeMatcher) (Plan, error) {
	plan, err := Load(ctx, q, open, o)
	if err != nil || len(plan.RightPending) == 0 {
		return plan, err
	}
	if err := m.MatchRightEye(ctx, plan.RightPending); err != nil {
		return Plan{}, fmt.Errorf("find boxes in the right eye: %w", err)
	}
	return Load(ctx, q, open, o)
}
