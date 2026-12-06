package tracker

import (
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/camera"
)

// spinning is a ZED gyro sampled at 200 Hz for two seconds, from t = 1 s,
// reading rate degrees a second the whole time.
func spinning(rate [3]float64) zedGyro {
	var imu zedGyro
	for i := range 400 {
		imu.IMU.TimestampNs = append(imu.IMU.TimestampNs, 1_000_000_000+int64(i)*5_000_000)
		imu.IMU.GyroDegS = append(imu.IMU.GyroDegS, rate)
	}
	return imu
}

func lens(rotation [9]float64) camera.Calibration {
	return camera.Calibration{
		Width: 1920, Height: 1080,
		Left: camera.CalibrationEye{Fx: 1329.25, Fy: 1329.25, Cx: 952.58, Cy: 539.99, Rotation: rotation},
	}
}

var noRotation = [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1}

// turned is where the turn takes a point in the camera's axes.
func turned(t *krillv1.CameraTurn, p [3]float64) [3]float64 {
	q := quat{t.W, t.X, t.Y, t.Z}
	r := q.mul(quat{0, p[0], p[1], p[2]}).mul(q.conj())
	return [3]float64{r[1], r[2], r[3]}
}

func close3(a, b [3]float64) bool {
	for i := range 3 {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return false
		}
	}
	return true
}

func TestTurnFollowsTheGyro(t *testing.T) {
	// Turning right at 30°/s, about the IMU's y axis, which points down.
	g, err := newGyroTurns(spinning([3]float64{0, 30, 0}), lens(noRotation))
	if err != nil {
		t.Fatal(err)
	}
	// Two frames at 15 fps, between samples.
	turn := g.between(1_501_000_000, 1_501_000_000+66_666_667)
	if turn == nil {
		t.Fatal("no turn while the gyro recorded")
	}
	angle := 2 * math.Acos(turn.W) * 180 / math.Pi
	if math.Abs(angle-2) > 1e-6 {
		t.Errorf("turned %.6f°, want 2°", angle)
	}
	// What was straight ahead slides to the left of the frame.
	a := 2 * math.Pi / 180
	if got := turned(turn, [3]float64{0, 0, 1}); !close3(got, [3]float64{-math.Sin(a), 0, math.Cos(a)}) {
		t.Errorf("a point straight ahead went to %v", got)
	}
	if !within(turn.Fx, 1329.25/1920) || !within(turn.Fy, 1329.25/1080) || !within(turn.Cx, 952.58/1920) || !within(turn.Cy, 539.99/1080) {
		t.Errorf("intrinsics %v, want the left eye's as shares of the frame", turn)
	}
}

func TestTurnComposesChangingRates(t *testing.T) {
	// A quarter turn right in 0.5 s, then a quarter turn down in the next, so
	// the order matters: down is about the camera's own turned x axis.
	imu := spinning([3]float64{0, 180, 0})
	for i := 200; i < 400; i++ {
		imu.IMU.GyroDegS[i] = [3]float64{-180, 0, 0}
	}
	g, err := newGyroTurns(imu, lens(noRotation))
	if err != nil {
		t.Fatal(err)
	}
	turn := g.between(1_500_000_000, 2_500_000_000)
	if turn == nil {
		t.Fatal("no turn")
	}
	// The camera first faces what was on its right, then tips down from
	// there to face what was below it. Composed the other way round, it
	// would face what was on its right.
	if got := turned(turn, [3]float64{0, 1, 0}); !close3(got, [3]float64{0, 0, 1}) {
		t.Errorf("a point below the camera went to %v, want straight ahead", got)
	}
}

func TestTurnIsInTheCorrectedFrame(t *testing.T) {
	// A rectification that turns the eye a quarter about its optical axis:
	// the IMU's y axis is the corrected camera's -x.
	quarter := [9]float64{0, -1, 0, 1, 0, 0, 0, 0, 1}
	g, err := newGyroTurns(spinning([3]float64{0, 30, 0}), lens(quarter))
	if err != nil {
		t.Fatal(err)
	}
	turn := g.between(1_500_000_000, 1_600_000_000)
	if turn == nil {
		t.Fatal("no turn")
	}
	a := 3 * math.Pi / 180
	if got := turned(turn, [3]float64{0, 0, 1}); !close3(got, [3]float64{0, -math.Sin(a), math.Cos(a)}) {
		t.Errorf("a point straight ahead went to %v, want up the corrected frame", got)
	}
}

func TestTurnUnknownWhereTheGyroIsMissing(t *testing.T) {
	gappy := spinning([3]float64{0, 30, 0})
	for i := 200; i < 400; i++ {
		gappy.IMU.TimestampNs[i] += 100_000_000
	}
	g, err := newGyroTurns(gappy, lens(noRotation))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		t0, t1 int64
	}{
		{"before the first sample", 900_000_000, 1_100_000_000},
		{"after the last sample", 3_000_000_000, 3_200_000_000},
		{"across a gap in the samples", 1_950_000_000, 2_150_000_000},
		{"backwards", 1_200_000_000, 1_100_000_000},
	} {
		if turn := g.between(c.t0, c.t1); turn != nil {
			t.Errorf("%s: turn %v", c.name, turn)
		}
	}
	if g.between(1_100_000_000, 1_900_000_000) == nil {
		t.Error("no turn before the gap")
	}
}

func TestTurnRejectsMismatchedIMU(t *testing.T) {
	imu := spinning([3]float64{0, 30, 0})
	imu.IMU.GyroDegS = imu.IMU.GyroDegS[1:]
	if _, err := newGyroTurns(imu, lens(noRotation)); err == nil {
		t.Error("accepted fewer gyro samples than timestamps")
	}
}

func TestFramesWithoutTimestampsGetNoTurn(t *testing.T) {
	// No store: frames from a video without an IMU mustn't look for one.
	turn, err := newCameraTurns(nil).between(t.Context(), 1, pgtype.Int8{}, pgtype.Int8{})
	if err != nil || turn != nil {
		t.Errorf("turn %v, err %v; want neither", turn, err)
	}
}

func within(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
