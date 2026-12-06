package content

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/compute"
	"github.com/wauv/krill/api/internal/db"
)

// testConf is an FHD calibration with ideal lenses.
const testConf = `[LEFT_CAM_FHD]
fx=700
fy=700
cx=960
cy=540
k1=0
k2=0
p1=0
p2=0
k3=0
[RIGHT_CAM_FHD]
fx=700
fy=700
cx=960
cy=540
k1=0
k2=0
p1=0
p2=0
k3=0
[STEREO]
Baseline=50
TY=0
TZ=0
RX_FHD=0
CV_FHD=0
RZ_FHD=0
`

func TestRecorrectVideos(t *testing.T) {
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
	// Jobs go in a schema of their own, so other tests' jobs don't block
	// these videos.
	schema := "recorrect_test_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := pool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) })
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(pool, nil, jobs, compute.NewRegistry(), func() int { return 0 })
	q := db.New(pool)
	scalar := func(sql string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	serial := "recorrect-test-" + uuid.NewString()[:8]
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE camera_serial = $1`, serial)
		_, _ = pool.Exec(context.Background(), `DELETE FROM camera_profile_versions WHERE serial = $1`, serial)
	})
	profile := func(version int, n float64) int64 {
		return scalar(`INSERT INTO camera_profile_versions (serial, version, conf, rectify, snell, refractive_index)
			VALUES ($1, $2, $3, true, true, $4) RETURNING id`, serial, version, testConf, n)
	}
	v1, v2 := profile(1, 1.333), profile(2, 1.34)
	// video makes a ready video with one frame. A ZED recording has a profile
	// version.
	video := func(version int64) (id, frameID, clipID int64) {
		serialArg := any(nil)
		versionArg := any(nil)
		if version != 0 {
			serialArg, versionArg = serial, version
		}
		err := pool.QueryRow(ctx, `
			WITH v AS (
				INSERT INTO videos (name, filename, status, width, height, camera_serial, camera_profile_version_id)
				VALUES ('v', 'v.svo2', 'ready', 1920, 1080, $1, $2) RETURNING id
			), c AS (
				INSERT INTO clips (video_id, idx, start_frame, frame_count) SELECT id, 0, 0, 1 FROM v RETURNING id, video_id
			), f AS (
				INSERT INTO frames (video_id, clip_id, idx, phash, timestamp_ns) SELECT video_id, id, 0, 0, 1 FROM c RETURNING id
			)
			SELECT v.id, f.id, c.id FROM v, f, c`, serialArg, versionArg,
		).Scan(&id, &frameID, &clipID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, id) })
		return id, frameID, clipID
	}
	zed, zedFrame, _ := video(v1)
	mp4, _, _ := video(0)
	current, _, _ := video(v2)
	labeled, _, labeledClip := video(v1)
	var userID uuid.UUID
	err = pool.QueryRow(ctx, `INSERT INTO users (name, username, email, role) VALUES ('Ada', $1, $1 || '@example.com', 'labeler') RETURNING id`,
		"recorrect-test-"+uuid.NewString()[:8]).Scan(&userID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	if _, err := pool.Exec(ctx, `INSERT INTO clip_claims (clip_id, user_id) VALUES ($1, $2)`, labeledClip, userID); err != nil {
		t.Fatal(err)
	}
	tracked, _, trackedClip := video(v1)
	labelType := scalar(`INSERT INTO label_types (name, color, position) VALUES ($1, '#fff', 0) RETURNING id`, "recorrect-test-"+uuid.NewString()[:8])
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM label_types WHERE id = $1`, labelType) })
	track := scalar(`INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, trackedClip, labelType)
	scalar(`INSERT INTO `+schema+`.river_job (args, kind, max_attempts, queue, state) VALUES (jsonb_build_object('track_id', $1::bigint), 'track', 1, 'track', 'available') RETURNING id`, track)

	preview, err := s.PreviewRecorrect(ctx, &krillv1.PreviewRecorrectRequest{VideoIds: []int64{zed, mp4, current, labeled, tracked}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{zed: "", mp4: "Not a ZED recording", current: "Already on version 2", labeled: "Being labeled by Ada", tracked: "Being tracked"}
	for _, v := range preview.GetVideos() {
		if v.GetBlocked() != want[v.GetVideoId()] {
			t.Errorf("video %d is blocked by %q, want %q", v.GetVideoId(), v.GetBlocked(), want[v.GetVideoId()])
		}
		if v.GetVideoId() == zed && (v.GetFromVersion() != 1 || v.GetToVersion() != 2) {
			t.Errorf("re-correcting goes from version %d to %d, want 1 to 2", v.GetFromVersion(), v.GetToVersion())
		}
	}

	_, err = s.RecorrectVideos(ctx, &krillv1.RecorrectVideosRequest{VideoIds: []int64{zed, labeled}})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("re-correcting a video being labeled: err = %v, want failed precondition", err)
	}
	res, err := s.RecorrectVideos(ctx, &krillv1.RecorrectVideosRequest{VideoIds: []int64{zed}})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetJob().GetKind() != krillv1.ContentJobKind_CONTENT_JOB_KIND_RECORRECT || res.GetJob().GetTotal() != 1 {
		t.Errorf("job is %v", res.GetJob())
	}
	v, err := q.GetVideo(ctx, zed)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "queued" || v.RecorrectVersionID.Int64 != v2 || v.CameraProfileVersionID.Int64 != v1 {
		t.Errorf("queued video is %s, re-correcting to %v from %v", v.Status, v.RecorrectVersionID, v.CameraProfileVersionID)
	}
	var details string
	err = pool.QueryRow(ctx, `SELECT details::text FROM audit_log WHERE action = 'video.recorrect' AND target_id = $1`, strconv.FormatInt(zed, 10)).Scan(&details)
	if err != nil {
		t.Fatalf("no audit entry: %v", err)
	}
	if !strings.Contains(details, `"to": 2`) || !strings.Contains(details, `"from": 1`) {
		t.Errorf("audit entry is %s", details)
	}

	// Its frames can't be labeled until the job is done.
	if _, err := q.GetFrame(ctx, zedFrame); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a queued video's frame can be labeled: %v", err)
	}
	// Stopped after replacing frames, it waits to be re-corrected again, and
	// importing it again would delete its labels.
	if _, err := pool.Exec(ctx, `UPDATE videos SET status = 'failed', recorrect_replaced = true WHERE id = $1`, zed); err != nil {
		t.Fatal(err)
	}
	if _, err := q.QueueIngest(ctx, zed); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a partly re-corrected video can be imported again: %v", err)
	}
	reextract, err := s.PreviewReextract(ctx, &krillv1.PreviewReextractRequest{VideoIds: []int64{zed}})
	if err != nil {
		t.Fatal(err)
	}
	if got := reextract.GetVideos()[0].GetBlocked(); got != "Re-correcting" {
		t.Errorf("re-extracting a partly re-corrected video is blocked by %q", got)
	}
	preview, err = s.PreviewRecorrect(ctx, &krillv1.PreviewRecorrectRequest{VideoIds: []int64{zed}})
	if err != nil {
		t.Fatal(err)
	}
	if got := preview.GetVideos()[0].GetBlocked(); got != "" {
		t.Errorf("finishing a partly re-corrected video is blocked by %q", got)
	}
	// Stopping it before it replaced a frame puts it back as it was.
	if _, err := pool.Exec(ctx, `UPDATE videos SET status = 'processing', recorrect_replaced = false WHERE id = $1`, zed); err != nil {
		t.Fatal(err)
	}
	if err := q.StopRecorrect(ctx, db.StopRecorrectParams{ID: zed, Error: "stopped", PartialError: "partly"}); err != nil {
		t.Fatal(err)
	}
	if v, err = q.GetVideo(ctx, zed); err != nil {
		t.Fatal(err)
	}
	if v.Status != "ready" || v.RecorrectVersionID.Valid || v.Error != "stopped" {
		t.Errorf("video stopped before replacing frames is %s with %v: %q", v.Status, v.RecorrectVersionID, v.Error)
	}
}
