package tracker

import (
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wauv/krill/api/internal/camera"
)

// recording is a ZED held still at 200 Hz for two seconds, reading accel
// plus a shake that swings back and forth every 0.1 s.
func recording(accel [3]float64, shake float64) zedIMU {
	var imu zedIMU
	for i := range 400 {
		imu.IMU.TimestampNs = append(imu.IMU.TimestampNs, int64(i)*5_000_000)
		s := shake * math.Sin(2*math.Pi*float64(i)/20)
		imu.IMU.AccelMS2 = append(imu.IMU.AccelMS2, [3]float64{accel[0] + s, accel[1], accel[2] - s})
	}
	return imu
}

var identity = [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1}

func calibration(rotation [9]float64) camera.Calibration {
	return camera.Calibration{
		Width: 1920, Height: 1080,
		Left: camera.CalibrationEye{Fx: 1329.25, Fy: 1329.25, Cx: 952.58, Cy: 539.99, Rotation: rotation},
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestGravityPullsAgainstTheAccelerometer(t *testing.T) {
	g, err := newIMUGravity(recording([3]float64{0, -9.81, 0}, 0), calibration(identity))
	if err != nil {
		t.Fatal(err)
	}
	down := g.at(1_000_000_000)
	if down == nil {
		t.Fatal("no gravity for a camera held still")
	}
	if !near(down.X, 0) || !near(down.Y, 1) || !near(down.Z, 0) {
		t.Errorf("level camera: gravity %v, want straight down the frame", down)
	}
	if !near(down.Fx, 1329.25/1920) || !near(down.Fy, 1329.25/1080) || !near(down.Cx, 952.58/1920) || !near(down.Cy, 539.99/1080) {
		t.Errorf("intrinsics %v, want the left eye's as shares of the frame", down)
	}
}

func TestGravityAveragesOutShaking(t *testing.T) {
	// Rolled 30° clockwise, so gravity pulls toward the frame's bottom left.
	roll := 30 * math.Pi / 180
	accel := [3]float64{9.81 * math.Sin(roll), -9.81 * math.Cos(roll), 0}
	g, err := newIMUGravity(recording(accel, 4), calibration(identity))
	if err != nil {
		t.Fatal(err)
	}
	down := g.at(1_000_000_000)
	if down == nil {
		t.Fatal("no gravity while shaking")
	}
	if got := math.Atan2(-down.X, down.Y) * 180 / math.Pi; math.Abs(got-30) > 0.5 {
		t.Errorf("roll %.2f°, want 30°", got)
	}
}

func TestGravityTurnsIntoTheCorrectedFrame(t *testing.T) {
	// A rectification that turns the eye a quarter about its optical axis.
	quarter := [9]float64{0, -1, 0, 1, 0, 0, 0, 0, 1}
	g, err := newIMUGravity(recording([3]float64{0, -9.81, 0}, 0), calibration(quarter))
	if err != nil {
		t.Fatal(err)
	}
	down := g.at(1_000_000_000)
	if down == nil || !near(down.X, -1) || !near(down.Y, 0) {
		t.Errorf("gravity %v, want it turned with the frame", down)
	}
}

func TestGravityUnknownWithoutSteadyReadings(t *testing.T) {
	g, err := newIMUGravity(recording([3]float64{0, -9.81, 0}, 0), calibration(identity))
	if err != nil {
		t.Fatal(err)
	}
	if down := g.at(5_000_000_000); down != nil {
		t.Errorf("gravity %v for a frame after the IMU stopped", down)
	}
	pushed, err := newIMUGravity(recording([3]float64{0, -9.81, 5}, 0), calibration(identity))
	if err != nil {
		t.Fatal(err)
	}
	if down := pushed.at(1_000_000_000); down != nil {
		t.Errorf("gravity %v while the camera accelerated the whole time", down)
	}
}

func TestGravityRejectsMismatchedIMU(t *testing.T) {
	imu := recording([3]float64{0, -9.81, 0}, 0)
	imu.IMU.AccelMS2 = imu.IMU.AccelMS2[1:]
	if _, err := newIMUGravity(imu, calibration(identity)); err == nil {
		t.Error("accepted fewer accelerometer samples than timestamps")
	}
}

func TestFramesWithoutTimestampsGetNoGravity(t *testing.T) {
	// No store: a frame from a video without an IMU mustn't look for one.
	down, err := newGravities(nil).at(t.Context(), 1, pgtype.Int8{})
	if err != nil || down != nil {
		t.Errorf("gravity %v, err %v; want neither", down, err)
	}
}
