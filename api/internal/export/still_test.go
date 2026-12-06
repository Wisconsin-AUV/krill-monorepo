package export

import (
	"context"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

const imuPeriodNs = 5_000_000

// recording makes an IMU stream at the ZED's 200 Hz for secs seconds, with
// sensor noise like the ZED's on top of what sample returns at each time.
func recording(secs float64, sample func(t float64) (gyro, accel [3]float64)) zedIMU {
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // test noise
	var imu zedIMU
	for i := range int(secs * 1e9 / imuPeriodNs) {
		t := float64(i) * imuPeriodNs / 1e9
		g, a := sample(t)
		for k := range 3 {
			g[k] += 0.25 * rng.NormFloat64()
			a[k] += 0.04 * rng.NormFloat64()
		}
		imu.IMU.TimestampNs = append(imu.IMU.TimestampNs, int64(i)*imuPeriodNs)
		imu.IMU.GyroDegS = append(imu.IMU.GyroDegS, g)
		imu.IMU.AccelMS2 = append(imu.IMU.AccelMS2, a)
	}
	return imu
}

// atRest has the camera level, so the accelerometer feels gravity's push up
// its -y axis.
func atRest(float64) (gyro, accel [3]float64) {
	return [3]float64{}, [3]float64{0, -standardGravity, 0}
}

func TestMotionStill(t *testing.T) {
	// Four 4 s stretches: at rest, turning at 5°/s, bobbing at 0.5 m/s², and
	// pushed forward at a steady 0.5 m/s².
	m, err := newMotion(recording(16, func(t float64) (gyro, accel [3]float64) {
		gyro, accel = atRest(t)
		switch {
		case t >= 4 && t < 8:
			gyro[1] = 5
		case t >= 8 && t < 12:
			accel[1] += 0.5 * math.Sin(2*math.Pi*2*t)
		case t >= 12:
			accel[1] -= 0.5
		}
		return gyro, accel
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		secs float64
		want bool
	}{{2, true}, {6, false}, {10, false}, {14, false}, {-1, false}, {15.8, false}} {
		if got := m.still(int64(c.secs * 1e9)); got != c.want {
			t.Errorf("still at %gs = %v, want %v", c.secs, got, c.want)
		}
	}
}

func TestNewMotionRejectsMismatchedIMU(t *testing.T) {
	imu := recording(1, atRest)
	imu.IMU.GyroDegS = imu.IMU.GyroDegS[1:]
	if _, err := newMotion(imu); err == nil {
		t.Error("accepted fewer gyro samples than timestamps")
	}
	imu = recording(1, atRest)
	imu.IMU.TimestampNs[3], imu.IMU.TimestampNs[4] = imu.IMU.TimestampNs[4], imu.IMU.TimestampNs[3]
	if _, err := newMotion(imu); err == nil {
		t.Error("accepted out-of-order timestamps")
	}
}

func TestLoadMotionReadsTheZEDSidecar(t *testing.T) {
	sidecar := `{"serial":"59343135","imu":{"timestamp_ns":[0,5000000],"gyro_deg_s":[[1,2,3],[4,5,6]],"accel_m_s2":[[0,-9.8,0],[0,-9.7,0]]},"image_metadata":[]}`
	open := func(_ context.Context, key string) (io.ReadCloser, error) {
		if key != "videos/7/zed.json" {
			return nil, errors.New("no such key")
		}
		return io.NopCloser(strings.NewReader(sidecar)), nil
	}
	m, err := loadMotion(context.Background(), open, 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := math.Sqrt(14) + math.Sqrt(77); math.Abs(m.gyro[2]-want) > 1e-9 || m.accel[2][1] != -19.5 {
		t.Errorf("sums: gyro %v accel %v", m.gyro[2], m.accel[2])
	}
	if _, err := loadMotion(context.Background(), open, 8); err == nil {
		t.Error("read a video without a sidecar")
	}
}

// zedFrames makes n frames at 15 fps, still where still says.
func zedFrames(n int, hash func(int) uint64, still func(int) bool) []Frame {
	fs := frames(1, 1, n, "empty", hash)
	for i := range fs {
		fs[i].Taken = 1_700_000_000_000_000_000 + int64(i)*1e9/15
		fs[i].Still = still(i)
	}
	return fs
}

func keptIdx(p Plan) []int32 {
	var out []int32
	for _, it := range p.Items {
		out = append(out, it.Frame.Idx)
	}
	return out
}

func TestBuildThinsStillRuns(t *testing.T) {
	videos := []Video{{ID: 1, Split: "train"}}
	// 12 s hovering over a view that doesn't change, 4 s moving, then 6 s
	// hovering again, where something swims into view at frame 300.
	hash := func(i int) uint64 {
		switch {
		case i < 180:
			return 0
		case i < 240:
			return distinct(i)
		case i < 300:
			return 0xff
		}
		return 0xff_ffff_ffff
	}
	still := func(i int) bool { return i < 180 || i >= 240 }
	fs := zedFrames(330, hash, still)

	off := Build(Options{Stride: 1}, nil, videos, fs, nil)
	on := Build(Options{Stride: 1, ThinStill: true, StillSeconds: 5}, nil, videos, fs, nil)

	want := []int32{0, 75, 150}
	for i := int32(180); i < 240; i++ {
		want = append(want, i)
	}
	want = append(want, 240, 300)
	if got := keptIdx(on); !slices.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
	if n := len(want); int(on.Stats.StillSkipped) != 330-n || int(on.Stats.TrainImages) != n {
		t.Errorf("still skipped %d, images %d", on.Stats.StillSkipped, on.Stats.TrainImages)
	}
	if off.Stats.TrainImages != 330 || off.Stats.StillSkipped != 0 {
		t.Errorf("without thinning: images %d, still skipped %d", off.Stats.TrainImages, off.Stats.StillSkipped)
	}
}

func TestBuildThinningLeavesMovingFramesAsTheyWere(t *testing.T) {
	videos := []Video{{ID: 1, Split: "train"}}
	rng := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // test data
	hashes := make([]uint64, 600)
	stills := make([]bool, 600)
	for i := range hashes {
		// Slow drift with the odd jump, so dedup keeps some frames and drops
		// others, in still and moving runs that alternate every few seconds.
		hashes[i] = uint64(i/7) * 0x0101_0101
		if rng.IntN(10) == 0 {
			hashes[i] = rng.Uint64()
		}
		stills[i] = (i/45)%2 == 0
	}
	fs := zedFrames(600, func(i int) uint64 { return hashes[i] }, func(i int) bool { return stills[i] })

	for _, o := range []Options{{Stride: 1}, {Stride: 2, Dedup: true, DedupDistance: 4}, {Stride: 3, Dedup: true, DedupDistance: 8}} {
		off := Build(o, nil, videos, fs, nil)
		o.ThinStill, o.StillSeconds = true, 1
		on := Build(o, nil, videos, fs, nil)
		moving := func(p Plan) []int32 {
			return slices.DeleteFunc(keptIdx(p), func(i int32) bool { return stills[i] })
		}
		if a, b := moving(off), moving(on); !slices.Equal(a, b) {
			t.Errorf("%+v: moving frames kept %v with thinning, %v without", o, b, a)
		}
		if (o.Stride == 1 && on.Stats.StillSkipped == 0) || on.Stats.TrainImages+on.Stats.StillSkipped != off.Stats.TrainImages {
			t.Errorf("%+v: %d kept and %d thinned, of %d", o, on.Stats.TrainImages, on.Stats.StillSkipped, off.Stats.TrainImages)
		}
	}
}

func TestBuildThinningLeavesVideosWithoutIMU(t *testing.T) {
	videos := []Video{{ID: 1, Split: "train"}}
	fs := frames(1, 1, 50, "empty", func(int) uint64 { return 0 })
	o := Options{Stride: 2, Dedup: true, DedupDistance: 4}
	off := Build(o, nil, videos, fs, nil)
	o.ThinStill, o.StillSeconds = true, 5
	on := Build(o, nil, videos, fs, nil)
	if !slices.Equal(keptIdx(on), keptIdx(off)) || on.Stats.StillSkipped != 0 {
		t.Errorf("kept %v with thinning, %v without", keptIdx(on), keptIdx(off))
	}
}

func TestNormalizeStillSeconds(t *testing.T) {
	opts, err := Normalize(&krillv1.ExportOptions{ThinStill: true})
	if err != nil || opts.GetStillSeconds() != defaultStillSeconds {
		t.Errorf("default still_seconds = %v, err %v", opts.GetStillSeconds(), err)
	}
	opts, err = Normalize(&krillv1.ExportOptions{StillSeconds: 3})
	if err != nil || opts.GetStillSeconds() != 0 {
		t.Errorf("still_seconds without thinning = %v, err %v", opts.GetStillSeconds(), err)
	}
	for _, s := range []float32{0.1, 61, float32(math.NaN())} {
		if _, err := Normalize(&krillv1.ExportOptions{ThinStill: true, StillSeconds: s}); err == nil {
			t.Errorf("accepted still_seconds %v", s)
		}
	}
}
