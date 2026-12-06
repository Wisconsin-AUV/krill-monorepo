package tracker

import (
	"context"
	"os"
	"slices"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/export"
)

func TestReportStereoStoresRightEyeBoxesForExports(t *testing.T) {
	url := os.Getenv("KRILL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KRILL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so the cleanups below still have the pool.
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	scalar := func(sql string, args ...any) int64 {
		t.Helper()
		var v int64
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	gate := scalar(`INSERT INTO label_types (name, color, position, oriented) VALUES ($1, '#fff', 99, true) RETURNING id`,
		"stereo-test-"+uuid.NewString()[:8])
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM label_types WHERE id = $1`, gate) })
	serial := "stereo-" + uuid.NewString()[:8]
	profile := func(version int) int64 {
		return scalar(`INSERT INTO camera_profile_versions (serial, version, conf, rectify, snell) VALUES ($1, $2, '', true, true) RETURNING id`,
			serial, version)
	}
	v1 := profile(1)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM camera_profile_versions WHERE serial = $1`, serial)
	})
	videoID := scalar(`INSERT INTO videos (name, filename, status, split, camera_profile_version_id) VALUES ('zed', 'zed.svo2', 'ready', 'train', $1) RETURNING id`, v1)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, videoID) })
	clipID := scalar(`INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, 0, 0, 2) RETURNING id`, videoID)
	frame := func(idx int) int64 {
		return scalar(`INSERT INTO frames (video_id, clip_id, idx, phash, status) VALUES ($1, $2, $3, $4, 'labeled') RETURNING id`,
			videoID, clipID, idx, idx*0x0F0F0F0F)
	}
	f0, f1 := frame(0), frame(1)
	box := func(frameID int64, x float64, corners []float64) int64 {
		track := scalar(`INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, clipID, gate)
		return scalar(`INSERT INTO annotations (track_id, frame_id, x, y, width, height, corners) VALUES ($1, $2, $3, 0.1, 0.2, 0.2, $4) RETURNING id`,
			track, frameID, x, corners)
	}
	plain := box(f0, 0.4, nil)
	turned := box(f0, 0.6, []float64{0.7, 0.1, 0.8, 0.2, 0.7, 0.3, 0.6, 0.2})
	lost := box(f1, 0.4, nil)

	q := db.New(pool)
	opts := &krillv1.ExportOptions{VideoIds: []int64{videoID}, Stride: 1, RightEye: true}
	plan, err := export.Load(ctx, q, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Stats.GetRightPending() != 2 || len(plan.RightPending) != 2 || plan.RightPending[0].ProfileID != v1 {
		t.Fatalf("pending %d (%+v), want both frames with profile %d", plan.Stats.GetRightPending(), plan.RightPending, v1)
	}

	d := NewDispatcher()
	s := &Service{dispatcher: d, pool: pool, q: q}
	task := newBareTask(9, background, &krillv1.NextTaskResponse{Task: &krillv1.NextTaskResponse_Stereo{Stereo: &krillv1.StereoTask{Id: 9}}})
	task.stereo = map[int64]stereoBox{}
	for _, pf := range plan.RightPending {
		for _, b := range pf.Boxes {
			task.stereo[b.ID] = stereoBox{left: b, profileID: pf.ProfileID, oriented: true}
		}
	}
	d.add(task)

	_, err = s.ReportStereo(ctx, &krillv1.ReportStereoRequest{TaskId: 9, Matches: []*krillv1.StereoMatch{{AnnotationId: 99999999, Dropped: "x"}}})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("box outside the task: err = %v, want invalid argument", err)
	}
	_, err = s.ReportStereo(ctx, &krillv1.ReportStereoRequest{TaskId: 9, Matches: []*krillv1.StereoMatch{{AnnotationId: turned, Box: &krillv1.Box{X: 0.5, Y: 0.1, Width: 0.2, Height: 0.2}}}})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("rotated box found without corners: err = %v, want invalid argument", err)
	}
	_, err = s.ReportStereo(ctx, &krillv1.ReportStereoRequest{TaskId: 9, Model: "sam", Done: true, Matches: []*krillv1.StereoMatch{
		{AnnotationId: plain, Disparity: 96, Box: &krillv1.Box{X: 0.35, Y: 0.1, Width: 0.2, Height: 0.2}},
		{AnnotationId: turned, Disparity: 96, Box: &krillv1.Box{Corners: []*krillv1.Point{
			{X: 0.65, Y: 0.1}, {X: 0.75, Y: 0.2}, {X: 0.65, Y: 0.3}, {X: 0.55, Y: 0.2},
		}}},
		{AnnotationId: lost, Dropped: "rows differ"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-task.done; err != nil {
		t.Errorf("done = %v", err)
	}

	plan, err = export.Load(ctx, q, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	st := plan.Stats
	if st.GetRightImages() != 1 || st.GetRightBoxes() != 2 || st.GetRightDropped() != 1 || st.GetRightPending() != 0 {
		t.Fatalf("right images %d boxes %d dropped %d pending %d, want 1, 2, 1, 0",
			st.GetRightImages(), st.GetRightBoxes(), st.GetRightDropped(), st.GetRightPending())
	}
	right := plan.Items[1]
	if !right.Right || right.Frame.ID != f0 || right.Split != plan.Items[0].Split {
		t.Fatalf("second item = %+v, want frame %d's right eye in its split", right, f0)
	}
	if b := right.Boxes[0]; b.X != 0.35 || b.W < 0.2-1e-9 || b.W > 0.2+1e-9 {
		t.Errorf("right box = %+v, want the reported one", b)
	}
	want := []float64{0.65, 0.1, 0.75, 0.2, 0.65, 0.3, 0.55, 0.2}
	// Pose types left by other tests turn an export's corners off.
	if plan.Oriented && !slices.Equal(right.Boxes[1].Corners, want) {
		t.Errorf("right corners = %v, want %v", right.Boxes[1].Corners, want)
	}
	stored, err := q.ListRightEyeBoxes(ctx, []int64{videoID})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(stored, func(r db.ListRightEyeBoxesRow) bool { return r.AnnotationID == turned }); i < 0 || !slices.Equal(stored[i].Corners, want) {
		t.Errorf("stored right boxes = %+v, want corners %v for %d", stored, want, turned)
	}

	// Moving a box, or correcting the video again, looks for its boxes again.
	exec(`UPDATE annotations SET x = 0.41 WHERE id = $1`, plain)
	plan, err = export.Load(ctx, q, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.RightPending) != 1 || len(plan.RightPending[0].Boxes) != 1 || plan.RightPending[0].Boxes[0].ID != plain {
		t.Errorf("after the move pending = %+v, want only the moved box", plan.RightPending)
	}
	exec(`UPDATE videos SET camera_profile_version_id = $2 WHERE id = $1`, videoID, profile(2))
	plan, err = export.Load(ctx, q, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Stats.GetRightPending() != 2 || plan.Stats.GetRightDropped() != 0 {
		t.Errorf("after a new profile pending %d dropped %d, want 2 and 0", plan.Stats.GetRightPending(), plan.Stats.GetRightDropped())
	}
	exec(`UPDATE camera_profile_versions SET rectify = false WHERE serial = $1`, serial)
	plan, err = export.Load(ctx, q, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Stats.GetRightPending() != 0 || plan.Stats.GetRightImages() != 0 {
		t.Errorf("unrectified video: %+v, want no right eyes", plan.Stats)
	}
}

func TestStereoBoxPastTheFrameIsDropped(t *testing.T) {
	b := stereoBox{left: export.Box{ID: 1, X: 0.01, Y: 0.1, W: 0.05, H: 0.1}}
	p, err := rightEyeRow(b, &krillv1.StereoMatch{AnnotationId: 1, Box: &krillv1.Box{X: -0.2, Y: 0.1, Width: 0.05, Height: 0.1}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Dropped == "" || p.X.Valid {
		t.Errorf("row = %+v, want it dropped", p)
	}
}
