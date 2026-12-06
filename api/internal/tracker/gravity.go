package tracker

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"github.com/jackc/pgx/v5/pgtype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	// gravityWindowNs of accelerometer samples on each side of a frame are
	// averaged, which cancels most of a handheld or swimming camera's own
	// acceleration while it turns no more than a few degrees.
	gravityWindowNs = 250_000_000
	// gravityMinSamples is about a quarter of the ZED's 200 Hz over the
	// window, so a gap in the IMU stream doesn't pass for a reading.
	gravityMinSamples = 25
	// standardGravity is in m/s².
	standardGravity = 9.80665
	// gravityTolerance is how far the averaged reading may be from
	// standardGravity. Beyond it the camera was still accelerating over the
	// window, by enough to tip the reading several degrees.
	gravityTolerance = 1.0
)

// zedIMU is the part of storage.ZEDKey gravity needs. Samples are in the
// ZED's IMU axes, which are its left camera's: x right, y down, and z out
// through the lens. Vertical edges in its frames agree with the
// accelerometer to within 1.5°.
type zedIMU struct {
	IMU struct {
		TimestampNs []int64      `json:"timestamp_ns"`
		AccelMS2    [][3]float64 `json:"accel_m_s2"`
	} `json:"imu"`
}

// imuGravity finds the direction gravity pulls in a ZED video's corrected
// frames.
type imuGravity struct {
	ts []int64
	// sums[i] is the sum of the first i accelerometer samples.
	sums [][3]float64
	// rotation turns the IMU's axes into the corrected left eye's.
	rotation [9]float64
	// fx, fy, cx and cy are the corrected left eye's, as shares of its width
	// and height.
	fx, fy, cx, cy float64
}

func newIMUGravity(imu zedIMU, cal camera.Calibration) (*imuGravity, error) {
	ts, accel := imu.IMU.TimestampNs, imu.IMU.AccelMS2
	if len(ts) != len(accel) {
		return nil, fmt.Errorf("%d IMU timestamps for %d accelerometer samples", len(ts), len(accel))
	}
	if cal.Width <= 0 || cal.Height <= 0 {
		return nil, fmt.Errorf("camera calibration has frame size %dx%d", cal.Width, cal.Height)
	}
	if !sort.SliceIsSorted(ts, func(i, j int) bool { return ts[i] < ts[j] }) {
		return nil, fmt.Errorf("IMU timestamps are out of order")
	}
	g := &imuGravity{
		ts: ts, sums: make([][3]float64, len(accel)+1), rotation: cal.Left.Rotation,
		fx: cal.Left.Fx / float64(cal.Width), fy: cal.Left.Fy / float64(cal.Height),
		cx: cal.Left.Cx / float64(cal.Width), cy: cal.Left.Cy / float64(cal.Height),
	}
	for i, a := range accel {
		for k := range 3 {
			g.sums[i+1][k] = g.sums[i][k] + a[k]
		}
	}
	return g, nil
}

// at is the direction gravity pulls in the corrected frame captured at ts, or
// nil when the accelerometer can't tell.
func (g *imuGravity) at(ts int64) *krillv1.Gravity {
	lo := sort.Search(len(g.ts), func(i int) bool { return g.ts[i] >= ts-gravityWindowNs })
	hi := sort.Search(len(g.ts), func(i int) bool { return g.ts[i] > ts+gravityWindowNs })
	n := hi - lo
	if n < gravityMinSamples {
		return nil
	}
	var mean [3]float64
	for k := range 3 {
		mean[k] = (g.sums[hi][k] - g.sums[lo][k]) / float64(n)
	}
	norm := math.Sqrt(mean[0]*mean[0] + mean[1]*mean[1] + mean[2]*mean[2])
	if math.Abs(norm-standardGravity) > gravityTolerance {
		return nil
	}
	// The accelerometer feels the push holding the camera up against
	// gravity, so gravity pulls the opposite way.
	var down [3]float64
	r := g.rotation
	for i := range 3 {
		down[i] = -(r[3*i]*mean[0] + r[3*i+1]*mean[1] + r[3*i+2]*mean[2]) / norm
	}
	return &krillv1.Gravity{X: down[0], Y: down[1], Z: down[2], Fx: g.fx, Fy: g.fy, Cx: g.cx, Cy: g.cy}
}

// gravities loads each video's accelerometer once for a job. Videos without
// one, or whose frames weren't corrected, get none.
type gravities struct {
	store  *storage.Store
	videos map[int64]*imuGravity
}

func newGravities(store *storage.Store) *gravities {
	return &gravities{store: store, videos: map[int64]*imuGravity{}}
}

// at is the direction gravity pulls on a video's frame captured at ts, or
// nil when it isn't known.
func (g *gravities) at(ctx context.Context, videoID int64, ts pgtype.Int8) (*krillv1.Gravity, error) {
	if !ts.Valid {
		return nil, nil
	}
	v, ok := g.videos[videoID]
	if !ok {
		var err error
		if v, err = g.load(ctx, videoID); err != nil {
			return nil, err
		}
		g.videos[videoID] = v
	}
	if v == nil {
		return nil, nil
	}
	return v.at(ts.Int64), nil
}

func (g *gravities) load(ctx context.Context, videoID int64) (*imuGravity, error) {
	var cal camera.Calibration
	if ok, err := g.getJSON(ctx, storage.CameraKey(videoID), &cal); !ok || err != nil {
		return nil, err
	}
	var imu zedIMU
	if ok, err := g.getJSON(ctx, storage.ZEDKey(videoID), &imu); !ok || err != nil {
		return nil, err
	}
	v, err := newIMUGravity(imu, cal)
	if err != nil {
		return nil, fmt.Errorf("video %d: %w", videoID, err)
	}
	return v, nil
}

// getJSON decodes key into v, and reports false when there is no such key.
func (g *gravities) getJSON(ctx context.Context, key string, v any) (bool, error) {
	ok, err := g.store.Exists(ctx, key)
	if !ok || err != nil {
		return false, err
	}
	r, err := g.store.Get(ctx, key)
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	if err := json.NewDecoder(r).Decode(v); err != nil {
		return false, fmt.Errorf("decode %s: %w", key, err)
	}
	return true, nil
}
