package annotation

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
)

// testRig is a ZED X Mini's FHD factory calibration.
var testRig = camera.Rig{
	Resolution: "FHD", Width: 1920, Height: 1080,
	Left: camera.Lens{
		Fx: 734.538, Fy: 734.489, Cx: 965.315, Cy: 545.966,
		K1: -0.0138438, K2: -0.0320267, P1: -0.000237088, P2: 0.00014, K3: 0.00847017,
	},
	Right: camera.Lens{
		Fx: 733.473, Fy: 733.342, Cx: 961.377, Cy: 556.863,
		K1: -0.0172117, K2: -0.0273547, P1: -0.0001812, P2: -6.78945e-05, K3: 0.0068603,
	},
	Rotation:    [3]float64{-0.00108322, 0.00433684, 0.000349251},
	Translation: [3]float64{-0.0498822, 0.0000735819, -0.0000751974},
}

func mover(t *testing.T, from, to camera.Settings) *camera.Mover {
	t.Helper()
	rig := testRig
	a, err := camera.New(&rig, from)
	if err != nil {
		t.Fatal(err)
	}
	b, err := camera.New(&rig, to)
	if err != nil {
		t.Fatal(err)
	}
	m, err := camera.NewMover(a, b, camera.Left)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMoveLabels(t *testing.T) {
	url := os.Getenv("KRILL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KRILL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	q := db.New(pool)
	scalar := func(sql string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	videoID := scalar(`INSERT INTO videos (name, filename, status, width, height) VALUES ('v', 'v.svo2', 'ready', 1920, 1080) RETURNING id`)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, videoID) })
	clipID := scalar(`INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, 0, 0, 1) RETURNING id`, videoID)
	frameID := scalar(`INSERT INTO frames (video_id, clip_id, idx, phash, status) VALUES ($1, $2, 0, 0, 'labeled') RETURNING id`, videoID, clipID)
	newType := func(oriented bool, keypoints, quads string) int64 {
		id := scalar(`INSERT INTO label_types (name, color, position, oriented, keypoints, quads) VALUES ($1, '#fff', 0, $2, $3, $4) RETURNING id`,
			"move-test-"+uuid.NewString()[:8], oriented, keypoints, quads)
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM label_types WHERE id = $1`, id) })
		return id
	}
	plain := newType(false, `[]`, `[]`)
	rotated := newType(true, `[]`, `[]`)
	sheet := newType(false,
		`[{"name": "tl"}, {"name": "tr"}, {"name": "br"}, {"name": "bl"}, {"name": "center"}]`,
		`[{"corners": [0, 1, 2, 3], "center": 4}]`)
	box := func(labelType int64, x, y, w, h float64, corners, keypoints []float64) (trackID, id int64) {
		trackID = scalar(`INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, clipID, labelType)
		id = scalar(`INSERT INTO annotations (track_id, frame_id, x, y, width, height, corners, keypoints) VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			trackID, frameID, x, y, w, h, corners, keypoints)
		return trackID, id
	}
	_, plainBox := box(plain, 0.4, 0.3, 0.1, 0.2, nil, nil)
	// A 250 by 120 px box turned 20° clockwise, as the labeling page draws
	// rotated boxes.
	var r []float64
	sin, cos := math.Sincos(20 * math.Pi / 180)
	for _, d := range [][2]float64{{-125, -60}, {125, -60}, {125, 60}, {-125, 60}} {
		r = append(r, (600+d[0]*cos-d[1]*sin)/1920, (250+d[0]*sin+d[1]*cos)/1080)
	}
	_, rotatedBox := box(rotated, 0.27, 0.20, 0.13, 0.11, r, nil)
	kps := []float64{0.60, 0.60, 2, 0.70, 0.62, 2, 0.69, 0.70, 1, 0.59, 0.69, 2, 0, 0, 0}
	_, sheetBox := box(sheet, 0.58, 0.58, 0.14, 0.14, nil, kps)
	// Hugs the frame's left edge, which water's narrower view leaves behind.
	edgeTrack, edgeBox := box(plain, 0, 0.5, 0.002, 0.01, nil, nil)
	exec(`INSERT INTO gold_frames (frame_id, boxes) VALUES ($1, $2)`, frameID,
		`[{"label_type_id": `+strconv.FormatInt(sheet, 10)+`, "attributes": {"role": "a"}, "x": 0.58, "y": 0.58, "width": 0.14, "height": 0.14,
		   "keypoints": [0.60, 0.60, 2, 0.70, 0.62, 2, 0.69, 0.70, 1, 0.59, 0.69, 2, 0, 0, 0]}]`)
	rejected := scalar(`INSERT INTO rejected_prelabels (frame_id, label_type_id, x, y, width, height) VALUES ($1, $2, 0.1, 0.1, 0.2, 0.2) RETURNING id`, frameID, plain)

	type stored struct {
		x, y, w, h         float64
		corners, keypoints []float64
	}
	load := func(id int64) stored {
		var s stored
		err := pool.QueryRow(ctx, `SELECT x, y, width, height, corners, keypoints FROM annotations WHERE id = $1`, id).
			Scan(&s.x, &s.y, &s.w, &s.h, &s.corners, &s.keypoints)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	moveAll := func(m *camera.Mover) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := MoveLabels(ctx, q.WithTx(tx), videoID, m); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	nearAll := func(what string, got, want []float64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
		for i := range got {
			if math.Abs(got[i]-want[i])*1920 > 1e-6 {
				t.Errorf("%s[%d] = %.9g, want %.9g", what, i, got[i], want[i])
			}
		}
	}

	// Re-correcting with the same settings leaves every label where it was.
	snell := camera.Settings{Rectify: true, Snell: &camera.Snell{N: 1.333}}
	moveAll(mover(t, snell, snell))
	p := load(plainBox)
	nearAll("unmoved box", []float64{p.x, p.y, p.w, p.h}, []float64{0.4, 0.3, 0.1, 0.2})
	nearAll("unmoved rotated box", load(rotatedBox).corners, r)
	s := load(sheetBox)
	nearAll("unmoved keypoints", s.keypoints[:12], kps[:12])
	if s.keypoints[14] != 2 {
		t.Errorf("the sheet's center wasn't refit from its corners: %v", s.keypoints[12:])
	}

	m := mover(t, snell, camera.Settings{Rectify: true, Snell: &camera.Snell{N: 1.36}})
	before := load(sheetBox)
	moveAll(m)
	after := load(sheetBox)
	for i := 0; i < 12; i += 3 {
		x, y, ok := m.Point(before.keypoints[i], before.keypoints[i+1])
		if !ok {
			t.Fatal("keypoint didn't move")
		}
		nearAll("moved keypoint", after.keypoints[i:i+2], []float64{x, y})
		if after.keypoints[i+2] != before.keypoints[i+2] {
			t.Errorf("keypoint %d's visibility changed from %v to %v", i/3, before.keypoints[i+2], after.keypoints[i+2])
		}
	}
	bx, by, bw, bh, _ := m.Bounds(p.x, p.y, p.w, p.h)
	p = load(plainBox)
	nearAll("moved box", []float64{p.x, p.y, p.w, p.h}, []float64{bx, by, bw, bh})
	if c := load(rotatedBox).corners; len(c) != 8 {
		t.Errorf("rotated box lost its corners: %v", c)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM annotations WHERE id = $1`, edgeBox).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Error("the box that left the frame is still there")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tracks WHERE id = $1`, edgeTrack).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Error("the track the dropped box emptied is still there")
	}

	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT boxes FROM gold_frames WHERE frame_id = $1`, frameID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var gold []struct {
		Attributes map[string]string `json:"attributes"`
		X          float64           `json:"x"`
		Keypoints  []float64         `json:"keypoints"`
	}
	if err := json.Unmarshal(raw, &gold); err != nil {
		t.Fatal(err)
	}
	if len(gold) != 1 || gold[0].Attributes["role"] != "a" {
		t.Fatalf("gold boxes lost what they recorded: %s", raw)
	}
	nearAll("gold keypoints", gold[0].Keypoints[:12], after.keypoints[:12])
	var rx, ry, rw, rh float64
	err = pool.QueryRow(ctx, `SELECT x, y, width, height FROM rejected_prelabels WHERE id = $1`, rejected).Scan(&rx, &ry, &rw, &rh)
	if err != nil {
		t.Fatal(err)
	}
	bx, by, bw, bh, _ = m.Bounds(0.1, 0.1, 0.2, 0.2)
	nearAll("rejected pre-label", []float64{rx, ry, rw, rh}, []float64{bx, by, bw, bh})
}
