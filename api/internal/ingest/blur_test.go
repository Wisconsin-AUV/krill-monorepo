package ingest

import (
	"context"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wauv/krill/api/internal/db"
)

// turningGyro is 200 Hz of gyro samples from t0 for a second: still for the
// first half, then panning at 90°/s while rolling at 40°/s.
func turningGyro(t0 int64) ([]int64, [][3]float32) {
	var ts []int64
	var gyro [][3]float32
	for i := range 200 {
		ts = append(ts, t0+int64(i)*5_000_000)
		if i < 100 {
			gyro = append(gyro, [3]float32{0.2, -0.1, 0})
		} else {
			gyro = append(gyro, [3]float32{0, 90, 40})
		}
	}
	return ts, gyro
}

func TestAngularRates(t *testing.T) {
	const t0 = int64(1_795_214_412_000_000_000)
	imuTs, gyro := turningGyro(t0)
	frames := []int64{t0 + 100_000_000, t0 + 498_000_000, t0 + 800_000_000, t0 + 2_000_000_000}
	rates := angularRates(imuTs, gyro, frames, 33_333_333)

	still := math.Hypot(0.2, 0.1)
	turning := math.Hypot(90, 40)
	// The window around 498 ms holds 7 still samples and 7 turning ones.
	mixed := (still + turning) / 2
	for i, want := range []float64{still, mixed, turning} {
		if !rates[i].Valid || math.Abs(float64(rates[i].Float32)-want) > 1e-3 {
			t.Errorf("frame %d rate %+v, want %g", i, rates[i], want)
		}
	}
	if rates[3].Valid {
		t.Errorf("a frame after the gyro stopped got rate %g", rates[3].Float32)
	}
	if isBlurry(rates[0]) || !isBlurry(rates[2]) || isBlurry(rates[3]) {
		t.Errorf("blurry flags %v %v %v", isBlurry(rates[0]), isBlurry(rates[2]), isBlurry(rates[3]))
	}

	// Samples out of order give the same rates.
	rev := slices.Clone(imuTs)
	revGyro := slices.Clone(gyro)
	slices.Reverse(rev)
	slices.Reverse(revGyro)
	if got := angularRates(rev, revGyro, frames, 33_333_333); !slices.Equal(got, rates) {
		t.Errorf("reversed samples give %v, want %v", got, rates)
	}
}

func TestHalfFrame(t *testing.T) {
	ts := []int64{0, 66_000_000, 133_000_000, 133_000_000, 200_000_000, 400_000_000}
	if got := halfFrame(ts); got != 33_500_000 {
		t.Errorf("halfFrame = %d, want 33500000", got)
	}
	if got := halfFrame([]int64{5}); got != 0 {
		t.Errorf("one frame: %d", got)
	}
}

func TestSaveAngularRatesFlagsOldVideos(t *testing.T) {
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
		var v int64
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	const t0 = int64(1_795_214_412_000_000_000)
	videoID := scalar(`INSERT INTO videos (name, filename, status, width, height, camera_serial) VALUES ('v', 'v.svo2', 'ready', 64, 32, 'blur-test') RETURNING id`)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, videoID) })
	clipID := scalar(`INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, 0, 0, 15) RETURNING id`, videoID)
	// Frames kept at 5 fps of a 15 fps recording.
	var frames []int64
	for i := range 5 {
		frames = append(frames, scalar(`INSERT INTO frames (video_id, clip_id, idx, phash, timestamp_ns) VALUES ($1, $2, $3, 0, $4) RETURNING id`,
			videoID, clipID, i, t0+int64(i)*200_000_000))
	}

	waiting, err := q.ListVideosWithoutAngularRates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(waiting, videoID) {
		t.Fatalf("video %d isn't waiting for rates in %v", videoID, waiting)
	}

	var zed zedSidecar
	zed.IMU.TimestampNs, zed.IMU.GyroDegS = turningGyro(t0)
	for i := range 15 {
		zed.ImageMetadata = append(zed.ImageMetadata, imageMetadata{TimestampNs: t0 + int64(i)*66_666_666})
	}
	if err := saveAngularRates(ctx, q, videoID, zed); err != nil {
		t.Fatal(err)
	}
	type row struct {
		rate   pgtype.Float4
		blurry bool
	}
	read := func() []row {
		t.Helper()
		var out []row
		for _, id := range frames {
			var r row
			if err := pool.QueryRow(ctx, `SELECT angular_rate, blurry FROM frames WHERE id = $1`, id).Scan(&r.rate, &r.blurry); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	got := read()
	for i, want := range []bool{false, false, false, true, true} {
		if !got[i].rate.Valid || got[i].blurry != want {
			t.Errorf("frame %d: rate %+v blurry %v, want blurry %v", i, got[i].rate, got[i].blurry, want)
		}
	}
	// The window is half the recording's frame interval, not the video's,
	// which would reach the turn at 500 ms.
	if r := got[2].rate.Float32; math.Abs(float64(r)-math.Hypot(0.2, 0.1)) > 1e-3 {
		t.Errorf("frame 2 rate %g", r)
	}

	if waiting, err = q.ListVideosWithoutAngularRates(ctx); err != nil || slices.Contains(waiting, videoID) {
		t.Errorf("video still waiting for rates: %v %v", waiting, err)
	}

	// A threshold change reaches frames already measured.
	if _, err := pool.Exec(ctx, `UPDATE frames SET blurry = NOT blurry WHERE video_id = $1`, videoID); err != nil {
		t.Fatal(err)
	}
	if _, err := q.FlagBlurryFrames(ctx, BlurryRate); err != nil {
		t.Fatal(err)
	}
	for i, r := range read() {
		if r.blurry != got[i].blurry {
			t.Errorf("frame %d not re-flagged", i)
		}
	}
}
