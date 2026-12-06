package boxsize

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
)

// fakeDepth is every frame of a 200 by 100 video showing a 0.3 m sign, 30
// px wide at (80, 30), 1 m in front of a wall 5 m away.
type fakeDepth struct{}

func (fakeDepth) Info(context.Context, int64) (depth.Info, error) {
	return depth.Info{FrameWidth: 200, FrameHeight: 100, Scale: 1, FocalLength: 100}, nil
}

func (fakeDepth) Frame(context.Context, int64, int32, float64) (*depth.Map, error) {
	return scene(5000, [5]int{80, 30, 110, 60, 1000}), nil
}

func TestCheck(t *testing.T) {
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
	name := "size_check_" + uuid.NewString()[:8]
	profileID := scalar(`INSERT INTO camera_profile_versions (serial, version, conf, rectify, snell) VALUES ($1, 1, '', true, false) RETURNING id`, name)
	typeID := scalar(`INSERT INTO label_types (name, color, position, size) VALUES ($1, '#ffffff', 1000, 0.3) RETURNING id`, name)
	videoID := scalar(`INSERT INTO videos (name, filename, status, depth_profile_version_id) VALUES ('v', 'v.mp4', 'ready', $1) RETURNING id`, profileID)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM tracks WHERE label_type_id = $1`, typeID)
		_, _ = pool.Exec(ctx, `DELETE FROM videos WHERE id = $1`, videoID)
		_, _ = pool.Exec(ctx, `DELETE FROM label_types WHERE id = $1`, typeID)
		_, _ = pool.Exec(ctx, `DELETE FROM camera_profile_versions WHERE id = $1`, profileID)
	})
	clipID := scalar(`INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, 0, 0, 4) RETURNING id`, videoID)
	trackID := scalar(`INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, clipID, typeID)
	frame := func(idx int, status string, x, y, w, h float64) (int64, int64) {
		f := scalar(`INSERT INTO frames (video_id, clip_id, idx, phash, status) VALUES ($1, $2, $3, 0, $4) RETURNING id`, videoID, clipID, idx, status)
		a := scalar(`INSERT INTO annotations (track_id, frame_id, x, y, width, height) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			trackID, f, x/200, y/100, w/200, h/100)
		return f, a
	}
	fits, _ := frame(0, "labeled", 80, 30, 30, 30)
	large, largeBox := frame(1, "labeled", 70, 20, 50, 50)
	small, _ := frame(2, "labeled", 90, 40, 10, 10)
	frame(3, "unlabeled", 70, 20, 50, 50)

	q := db.New(pool)
	if n, err := Check(ctx, q, fakeDepth{}, videoID, []int64{fits}); err != nil || n != 0 {
		t.Fatalf("checking the box that fits: %d frames flagged, %v", n, err)
	}
	if n, err := Check(ctx, q, fakeDepth{}, videoID, nil); err != nil || n != 2 {
		t.Fatalf("%d frames flagged, %v; want 2", n, err)
	}
	details := map[int64]string{}
	rows, err := pool.Query(ctx, `SELECT frame_id, detail FROM reviews WHERE reason = 'size' AND resolved_at IS NULL AND frame_id IN (SELECT id FROM frames WHERE video_id = $1)`, videoID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var f int64
		var d string
		if err := rows.Scan(&f, &d); err != nil {
			t.Fatal(err)
		}
		details[f] = d
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := name + " measures 0.50 m or more, expected 0.20 to 0.45 m"; details[large] != want {
		t.Errorf("oversized box's review says %q, want %q", details[large], want)
	}
	if want := name + " measures 0.10 m or less, expected 0.20 to 0.45 m"; details[small] != want {
		t.Errorf("undersized box's review says %q, want %q", details[small], want)
	}
	if len(details) != 2 {
		t.Errorf("reviews on frames %v, want only %d and %d", details, large, small)
	}

	exec(`UPDATE reviews SET resolved_at = now(), resolution = 'accepted' WHERE frame_id IN ($1, $2)`, large, small)
	if n, err := Check(ctx, q, fakeDepth{}, videoID, nil); err != nil || n != 0 {
		t.Fatalf("after review: %d frames flagged, %v; want 0", n, err)
	}
	exec(`UPDATE annotations SET width = width * 1.1, updated_at = now() WHERE id = $1`, largeBox)
	if n, err := Check(ctx, q, fakeDepth{}, videoID, nil); err != nil || n != 1 {
		t.Fatalf("after editing the box: %d frames flagged, %v; want 1", n, err)
	}

	exec(`UPDATE label_types SET size = NULL, size_min = 0.05, size_max = 0.6 WHERE id = $1`, typeID)
	exec(`UPDATE reviews SET resolved_at = now(), resolution = 'accepted' WHERE frame_id = $1`, large)
	exec(`UPDATE annotations SET updated_at = now() WHERE frame_id IN ($1, $2)`, large, small)
	if n, err := Check(ctx, q, fakeDepth{}, videoID, nil); err != nil || n != 0 {
		t.Errorf("with the range widened: %d frames flagged, %v; want 0", n, err)
	}

	exec(`UPDATE videos SET depth_profile_version_id = NULL WHERE id = $1`, videoID)
	exec(`UPDATE label_types SET size = 0.3, size_min = NULL, size_max = NULL WHERE id = $1`, typeID)
	exec(`UPDATE annotations SET updated_at = now() WHERE frame_id IN ($1, $2)`, large, small)
	if n, err := Check(ctx, q, fakeDepth{}, videoID, nil); err != nil || n != 0 {
		t.Errorf("without depth: %d frames flagged, %v; want 0", n, err)
	}
}
