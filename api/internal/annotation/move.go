package annotation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/ingest"
	"github.com/wauv/krill/api/internal/taxonomy"
)

// MoveLabels moves every box and keypoint on a video's frames with m, in the
// caller's transaction: labels, gold frames and attempts, rejected
// pre-labels, and model trial boxes. Each box is refit to its shape where it
// lands: an axis-aligned box around its moved outline, a rotated box to the
// smallest rectangle around it, and a quad's center keypoint to its moved
// corners. Boxes that land outside the frame are deleted, and keypoints whose
// spot moves nowhere become unlabeled.
func MoveLabels(ctx context.Context, q *db.Queries, videoID int64, m *camera.Mover) (ingest.MovedLabels, error) {
	var out ingest.MovedLabels
	poses := map[int64]*taxonomy.Pose{}
	pose := func(labelTypeID int64) (*taxonomy.Pose, error) {
		if p, ok := poses[labelTypeID]; ok {
			return p, nil
		}
		lt, err := q.GetLabelType(ctx, labelTypeID)
		// Gold boxes outlive their label type. Their keypoints still move,
		// without a pose to refit centers by.
		if errors.Is(err, pgx.ErrNoRows) {
			poses[labelTypeID] = nil
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load label type %d: %w", labelTypeID, err)
		}
		p, err := taxonomy.ParsePose(lt)
		if err != nil {
			return nil, fmt.Errorf("decode label type %d: %w", labelTypeID, err)
		}
		poses[labelTypeID] = &p
		return &p, nil
	}

	boxes, err := q.ListAnnotationsToMove(ctx, videoID)
	if err != nil {
		return out, fmt.Errorf("list boxes: %w", err)
	}
	var emptied []int64
	for _, a := range boxes {
		p, err := pose(a.LabelTypeID)
		if err != nil {
			return out, err
		}
		b, ok := moveBox(m, a.X, a.Y, a.Width, a.Height, a.Corners)
		if !ok {
			if err := q.DeleteAnnotationByID(ctx, a.ID); err != nil {
				return out, fmt.Errorf("delete box %d: %w", a.ID, err)
			}
			emptied = append(emptied, a.TrackID)
			out.Dropped++
			continue
		}
		b.keypoints = moveKeypoints(m, a.Keypoints, p)
		if err := q.MoveAnnotation(ctx, db.MoveAnnotationParams{
			ID: a.ID, X: b.x, Y: b.y, Width: b.w, Height: b.h, Corners: b.corners, Keypoints: b.keypoints,
		}); err != nil {
			return out, fmt.Errorf("move box %d: %w", a.ID, err)
		}
		out.Boxes++
		if b.keypoints != nil {
			out.Keypoints++
		}
	}
	for _, id := range slices.Compact(slices.Sorted(slices.Values(emptied))) {
		if _, err := q.DeleteTrackIfEmpty(ctx, id); err != nil {
			return out, fmt.Errorf("delete emptied track %d: %w", id, err)
		}
	}

	golds, err := q.ListGoldFramesToMove(ctx, videoID)
	if err != nil {
		return out, fmt.Errorf("list gold frames: %w", err)
	}
	for _, g := range golds {
		moved, err := moveGoldBoxes(m, g.Boxes, pose, &out)
		if err != nil {
			return out, fmt.Errorf("gold frame %d: %w", g.FrameID, err)
		}
		if err := q.SetGoldFrameBoxes(ctx, db.SetGoldFrameBoxesParams{FrameID: g.FrameID, Boxes: moved}); err != nil {
			return out, fmt.Errorf("move gold frame %d: %w", g.FrameID, err)
		}
	}
	attempts, err := q.ListGoldAttemptsToMove(ctx, videoID)
	if err != nil {
		return out, fmt.Errorf("list gold attempts: %w", err)
	}
	for _, g := range attempts {
		moved, err := moveGoldBoxes(m, g.Boxes, pose, &out)
		if err != nil {
			return out, fmt.Errorf("gold attempt on frame %d: %w", g.FrameID, err)
		}
		if err := q.SetGoldAttemptBoxes(ctx, db.SetGoldAttemptBoxesParams{FrameID: g.FrameID, UserID: g.UserID, Boxes: moved}); err != nil {
			return out, fmt.Errorf("move gold attempt on frame %d: %w", g.FrameID, err)
		}
	}

	rejected, err := q.ListRejectedPrelabelsToMove(ctx, videoID)
	if err != nil {
		return out, fmt.Errorf("list rejected pre-labels: %w", err)
	}
	for _, r := range rejected {
		b, ok := moveBox(m, r.X, r.Y, r.Width, r.Height, nil)
		if !ok {
			if err := q.DeleteRejectedPrelabel(ctx, r.ID); err != nil {
				return out, fmt.Errorf("delete rejected pre-label %d: %w", r.ID, err)
			}
			out.Dropped++
			continue
		}
		if err := q.MoveRejectedPrelabel(ctx, db.MoveRejectedPrelabelParams{ID: r.ID, X: b.x, Y: b.y, Width: b.w, Height: b.h}); err != nil {
			return out, fmt.Errorf("move rejected pre-label %d: %w", r.ID, err)
		}
		out.RejectedPrelabels++
	}

	trial, err := q.ListTrialBoxesToMove(ctx, videoID)
	if err != nil {
		return out, fmt.Errorf("list model trial boxes: %w", err)
	}
	for _, t := range trial {
		b, ok := moveBox(m, t.X, t.Y, t.Width, t.Height, t.Corners)
		if !ok {
			if err := q.DeleteTrialBox(ctx, t.ID); err != nil {
				return out, fmt.Errorf("delete model trial box %d: %w", t.ID, err)
			}
			out.Dropped++
			continue
		}
		// A model's keypoints are its own guesses, so a quad's center is
		// moved like the rest rather than refit.
		b.keypoints = moveKeypoints(m, t.Keypoints, nil)
		if err := q.MoveTrialBox(ctx, db.MoveTrialBoxParams{
			ID: t.ID, X: b.x, Y: b.y, Width: b.w, Height: b.h, Corners: b.corners, Keypoints: b.keypoints,
		}); err != nil {
			return out, fmt.Errorf("move model trial box %d: %w", t.ID, err)
		}
		out.TrialBoxes++
	}
	return out, nil
}

type movedBox struct {
	x, y, w, h         float64
	corners, keypoints []float64
}

// moveBox moves a box, rotated when it has corners, and clips it to the
// frame as saving one does. ok is false when it lands outside the frame.
func moveBox(m *camera.Mover, x, y, w, h float64, corners []float64) (movedBox, bool) {
	var b movedBox
	var err error
	if len(corners) == 8 {
		moved, ok := m.Rect(corners)
		if !ok {
			return b, false
		}
		b.x, b.y, b.w, b.h, b.corners, err = ClampCorners(&krillv1.Box{Corners: Corners(moved)}, true)
		return b, err == nil
	}
	bx, by, bw, bh, ok := m.Bounds(x, y, w, h)
	if !ok {
		return b, false
	}
	b.x, b.y, b.w, b.h, err = ClampBox(&krillv1.Box{X: bx, Y: by, Width: bw, Height: bh})
	return b, err == nil
}

// moveKeypoints moves each labeled keypoint and, with the box's pose,
// refits its quads' centers to their moved corners. It returns nil when none
// is left labeled.
func moveKeypoints(m *camera.Mover, kps []float64, pose *taxonomy.Pose) []float64 {
	if len(kps) == 0 {
		return nil
	}
	out := slices.Clone(kps)
	if pose != nil && len(out) < 3*pose.Count() {
		out = PadKeypoints(out, pose.Count())
	}
	for i := 0; i+2 < len(out); i += 3 {
		if out[i+2] == taxonomy.Unlabeled {
			continue
		}
		x, y, ok := m.Point(out[i], out[i+1])
		if !ok {
			out[i], out[i+1], out[i+2] = 0, 0, taxonomy.Unlabeled
			continue
		}
		out[i] = min(max(x, taxonomy.MinKeypoint), taxonomy.MaxKeypoint)
		out[i+1] = min(max(y, taxonomy.MinKeypoint), taxonomy.MaxKeypoint)
	}
	if pose != nil && len(out) == 3*pose.Count() {
		pose.SetCenters(out)
	}
	if !AnyLabeled(out) {
		return nil
	}
	return out
}

// moveGoldBoxes moves the boxes of a gold frame or attempt, keeping whatever
// else each box records.
func moveGoldBoxes(m *camera.Mover, raw []byte, pose func(int64) (*taxonomy.Pose, error), out *ingest.MovedLabels) ([]byte, error) {
	var fields []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("decode boxes: %w", err)
	}
	var boxes []struct {
		LabelTypeID int64     `json:"label_type_id"`
		X           float64   `json:"x"`
		Y           float64   `json:"y"`
		Width       float64   `json:"width"`
		Height      float64   `json:"height"`
		Keypoints   []float64 `json:"keypoints"`
	}
	if err := json.Unmarshal(raw, &boxes); err != nil {
		return nil, fmt.Errorf("decode boxes: %w", err)
	}
	kept := make([]map[string]json.RawMessage, 0, len(boxes))
	for i, g := range boxes {
		moved, ok := moveBox(m, g.X, g.Y, g.Width, g.Height, nil)
		if !ok {
			out.Dropped++
			continue
		}
		p, err := pose(g.LabelTypeID)
		if err != nil {
			return nil, err
		}
		values := map[string]any{"x": moved.x, "y": moved.y, "width": moved.w, "height": moved.h}
		box := fields[i]
		if kps := moveKeypoints(m, g.Keypoints, p); kps != nil {
			values["keypoints"] = kps
		} else {
			delete(box, "keypoints")
		}
		for key, v := range values {
			if box[key], err = json.Marshal(v); err != nil {
				return nil, err
			}
		}
		kept = append(kept, box)
		out.GoldBoxes++
	}
	return json.Marshal(kept)
}
