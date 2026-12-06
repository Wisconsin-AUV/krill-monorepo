package tracker

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
)

func eyes(masks, keypoints float32) *krillv1.EyeCheck {
	return &krillv1.EyeCheck{Masks: &masks, Keypoints: &keypoints}
}

func TestEyeReviewsStartEachStretchTheEyesDisagree(t *testing.T) {
	box := func(frame int64, masks float32, status string) db.ListTrackBoxesRow {
		return db.ListTrackBoxesRow{FrameID: frame, Status: status, EyeMasks: pgtype.Float4{Float32: masks, Valid: true}}
	}
	boxes := []db.ListTrackBoxesRow{
		box(1, 0.9, "verified"),
		box(2, 0.3, "proposed"),
		box(3, 0.3, "proposed"),
		box(4, 0.9, "proposed"),
		box(5, 0.3, "proposed"),
		box(6, 0.3, "verified"),
		box(7, 0.3, "proposed"),
	}
	if got := eyeReviews(boxes, []int64{1, 2, 3, 4, 5, 6, 7}); !slices.Equal(got, []int64{2, 5}) {
		t.Errorf("reviews = %v, want [2 5]", got)
	}
	// A later report carrying on a stretch doesn't queue it again.
	if got := eyeReviews(boxes, []int64{3, 4}); len(got) != 0 {
		t.Errorf("reviews of a continued stretch = %v, want none", got)
	}
}

func TestReportTrackFlagsWhereTheEyesDisagree(t *testing.T) {
	f := newKeypointFixture(t)
	ctx := t.Context()
	track := f.scalar(t, `INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, f.clip, f.labelType)
	d := NewDispatcher()
	s := &Service{pool: f.pool, dispatcher: d, q: f.q}
	frames := make([]*krillv1.TaskFrame, len(f.frames))
	for i, id := range f.frames {
		frames[i] = &krillv1.TaskFrame{Id: id}
	}
	task := newTask(11, track, &krillv1.TrackTask{Id: 11, Frames: frames, KeypointCount: 4})
	d.add(task)
	box := &krillv1.Box{X: 0.1, Y: 0.1, Width: 0.3, Height: 0.3, Keypoints: quad(0.1, 0.1)}
	boxes := []*krillv1.TrackedBox{
		{FrameId: f.frames[0], Box: box, Eyes: eyes(0.95, 0.01)},
		// The right eye's keypoints are 100 px away in a 1000 px frame.
		{FrameId: f.frames[1], Box: box, Eyes: eyes(0.9, 0.1)},
		{FrameId: f.frames[2], Box: box, Eyes: eyes(0.4, 0.1)},
	}
	if _, err := s.ReportTrack(ctx, &krillv1.ReportTrackRequest{TaskId: 11, Model: "sam", Done: true, Boxes: boxes}); err != nil {
		t.Fatal(err)
	}
	if err := <-task.done; err != nil {
		t.Fatal(err)
	}

	rows, err := f.pool.Query(ctx, `SELECT a.drift, a.eye_masks, a.eye_keypoints FROM annotations a
		JOIN frames fr ON fr.id = a.frame_id WHERE a.track_id = $1 ORDER BY fr.idx`, track)
	if err != nil {
		t.Fatal(err)
	}
	var drift []string
	var masks []float32
	for rows.Next() {
		var dr pgtype.Text
		var m, k pgtype.Float4
		if err := rows.Scan(&dr, &m, &k); err != nil {
			t.Fatal(err)
		}
		drift = append(drift, dr.String)
		masks = append(masks, m.Float32)
	}
	if want := []string{"ok", "flagged", "flagged"}; !slices.Equal(drift, want) {
		t.Errorf("drift = %v, want %v", drift, want)
	}
	if want := []float32{0.95, 0.9, 0.4}; !slices.Equal(masks, want) {
		t.Errorf("eye masks = %v, want %v", masks, want)
	}
	var reviewed []int64
	reviews, err := f.pool.Query(ctx, `SELECT frame_id FROM reviews WHERE frame_id = ANY($1) AND reason = 'drift' AND resolved_at IS NULL ORDER BY frame_id`, f.frames)
	if err != nil {
		t.Fatal(err)
	}
	for reviews.Next() {
		var id int64
		if err := reviews.Scan(&id); err != nil {
			t.Fatal(err)
		}
		reviewed = append(reviewed, id)
	}
	if want := []int64{f.frames[1]}; !slices.Equal(reviewed, want) {
		t.Errorf("frames queued for review = %v, want only where the eyes start disagreeing, %v", reviewed, want)
	}
}

func TestReportTrackWithoutEyesStoresNone(t *testing.T) {
	m, k := eyeCheck(nil)
	if m != -1 || k != -1 {
		t.Errorf("eyeCheck(nil) = %v, %v, want -1, -1", m, k)
	}
	only := float32(1.4)
	m, k = eyeCheck(&krillv1.EyeCheck{Masks: &only})
	if m != 1 || k != -1 {
		t.Errorf("eyeCheck(masks 1.4) = %v, %v, want 1, -1", m, k)
	}
}
