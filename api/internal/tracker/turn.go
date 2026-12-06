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

// gyroMaxGapNs is the longest gap between gyro samples a turn is integrated
// across. The ZED samples at about 190 Hz, so a longer gap is lost data, and
// holding one rate over it could miss a whole turn.
const gyroMaxGapNs = 50_000_000

// zedGyro is the part of storage.ZEDKey a turn needs. Rates are in the ZED's
// IMU axes, which are its left camera's: x right, y down, and z out through
// the lens. Turns integrated from them predict how features move between
// frames of a real recording to a median of 2.5 px on 1024 px frames, against
// 11.7 px for no motion, and any other axes or signs do worse.
type zedGyro struct {
	IMU struct {
		TimestampNs []int64      `json:"timestamp_ns"`
		GyroDegS    [][3]float64 `json:"gyro_deg_s"`
	} `json:"imu"`
}

// quat is a unit quaternion w, x, y, z.
type quat [4]float64

func (a quat) mul(b quat) quat {
	return quat{
		a[0]*b[0] - a[1]*b[1] - a[2]*b[2] - a[3]*b[3],
		a[0]*b[1] + a[1]*b[0] + a[2]*b[3] - a[3]*b[2],
		a[0]*b[2] - a[1]*b[3] + a[2]*b[0] + a[3]*b[1],
		a[0]*b[3] + a[1]*b[2] - a[2]*b[1] + a[3]*b[0],
	}
}

func (a quat) conj() quat { return quat{a[0], -a[1], -a[2], -a[3]} }

// rotationQuat is the quaternion of a row-major rotation matrix.
func rotationQuat(m [9]float64) quat {
	var q quat
	switch tr := m[0] + m[4] + m[8]; {
	case tr > 0:
		s := 2 * math.Sqrt(1+tr)
		q = quat{s / 4, (m[7] - m[5]) / s, (m[2] - m[6]) / s, (m[3] - m[1]) / s}
	case m[0] > m[4] && m[0] > m[8]:
		s := 2 * math.Sqrt(1+m[0]-m[4]-m[8])
		q = quat{(m[7] - m[5]) / s, s / 4, (m[1] + m[3]) / s, (m[2] + m[6]) / s}
	case m[4] > m[8]:
		s := 2 * math.Sqrt(1+m[4]-m[0]-m[8])
		q = quat{(m[2] - m[6]) / s, (m[1] + m[3]) / s, s / 4, (m[5] + m[7]) / s}
	default:
		s := 2 * math.Sqrt(1+m[8]-m[0]-m[4])
		q = quat{(m[3] - m[1]) / s, (m[2] + m[6]) / s, (m[5] + m[7]) / s, s / 4}
	}
	return q.unit()
}

func (a quat) unit() quat {
	n := math.Sqrt(a[0]*a[0] + a[1]*a[1] + a[2]*a[2] + a[3]*a[3])
	return quat{a[0] / n, a[1] / n, a[2] / n, a[3] / n}
}

// rotationBy is the quaternion turning by angle radians about the unit
// vector along v, where v's length is the angle.
func rotationBy(v [3]float64) quat {
	angle := math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2])
	if angle == 0 {
		return quat{1, 0, 0, 0}
	}
	s := math.Sin(angle/2) / angle
	return quat{math.Cos(angle / 2), v[0] * s, v[1] * s, v[2] * s}
}

// gyroTurns finds how a ZED video's corrected left camera turned between
// frames.
type gyroTurns struct {
	ts []int64
	// rates are in radians a second.
	rates [][3]float64
	// rect turns the IMU's axes into the corrected left eye's.
	rect quat
	// fx, fy, cx and cy are the corrected left eye's, as shares of its width
	// and height.
	fx, fy, cx, cy float64
}

func newGyroTurns(imu zedGyro, cal camera.Calibration) (*gyroTurns, error) {
	ts, gyro := imu.IMU.TimestampNs, imu.IMU.GyroDegS
	if len(ts) != len(gyro) {
		return nil, fmt.Errorf("%d IMU timestamps for %d gyro samples", len(ts), len(gyro))
	}
	if cal.Width <= 0 || cal.Height <= 0 {
		return nil, fmt.Errorf("camera calibration has frame size %dx%d", cal.Width, cal.Height)
	}
	if !sort.SliceIsSorted(ts, func(i, j int) bool { return ts[i] < ts[j] }) {
		return nil, fmt.Errorf("IMU timestamps are out of order")
	}
	g := &gyroTurns{
		ts: ts, rates: make([][3]float64, len(gyro)), rect: rotationQuat(cal.Left.Rotation),
		fx: cal.Left.Fx / float64(cal.Width), fy: cal.Left.Fy / float64(cal.Height),
		cx: cal.Left.Cx / float64(cal.Width), cy: cal.Left.Cy / float64(cal.Height),
	}
	for i, r := range gyro {
		for k := range 3 {
			g.rates[i][k] = r[k] * math.Pi / 180
		}
	}
	return g, nil
}

// between is how the corrected camera turned from the frame captured at t0 to
// the one at t1, or nil when the gyro didn't record all of it.
func (g *gyroTurns) between(t0, t1 int64) *krillv1.CameraTurn {
	if t1 <= t0 {
		return nil
	}
	// The sample at or before t0, whose rate holds until the next one.
	i := sort.Search(len(g.ts), func(i int) bool { return g.ts[i] > t0 }) - 1
	if i < 0 || i+1 >= len(g.ts) || g.ts[len(g.ts)-1] < t1 {
		return nil
	}
	// The camera's attitude at t1 relative to t0, composed from the rates it
	// measured in its own axes.
	body := quat{1, 0, 0, 0}
	for t := t0; t < t1; i++ {
		if g.ts[i+1]-g.ts[i] > gyroMaxGapNs {
			return nil
		}
		end := min(g.ts[i+1], t1)
		dt := float64(end-t) / 1e9
		r := g.rates[i]
		body = body.mul(rotationBy([3]float64{r[0] * dt, r[1] * dt, r[2] * dt}))
		t = end
	}
	// A still point is seen turned the opposite way, in the corrected axes.
	q := g.rect.mul(body.conj()).mul(g.rect.conj()).unit()
	if q[0] < 0 {
		q = quat{-q[0], -q[1], -q[2], -q[3]}
	}
	return &krillv1.CameraTurn{W: q[0], X: q[1], Y: q[2], Z: q[3], Fx: g.fx, Fy: g.fy, Cx: g.cx, Cy: g.cy}
}

// cameraTurns loads each video's gyro once for a job. Videos without one, or
// whose frames weren't corrected, get none.
type cameraTurns struct {
	store  *storage.Store
	videos map[int64]*gyroTurns
}

func newCameraTurns(store *storage.Store) *cameraTurns {
	return &cameraTurns{store: store, videos: map[int64]*gyroTurns{}}
}

// between is how the camera turned from a video's frame captured at t0 to its
// frame at t1, or nil when that isn't known.
func (c *cameraTurns) between(ctx context.Context, videoID int64, t0, t1 pgtype.Int8) (*krillv1.CameraTurn, error) {
	if !t0.Valid || !t1.Valid {
		return nil, nil
	}
	v, ok := c.videos[videoID]
	if !ok {
		var err error
		if v, err = c.load(ctx, videoID); err != nil {
			return nil, err
		}
		c.videos[videoID] = v
	}
	if v == nil {
		return nil, nil
	}
	return v.between(t0.Int64, t1.Int64), nil
}

func (c *cameraTurns) load(ctx context.Context, videoID int64) (*gyroTurns, error) {
	var cal camera.Calibration
	if ok, err := readJSON(ctx, c.store, storage.CameraKey(videoID), &cal); !ok || err != nil {
		return nil, err
	}
	var imu zedGyro
	if ok, err := readJSON(ctx, c.store, storage.ZEDKey(videoID), &imu); !ok || err != nil {
		return nil, err
	}
	v, err := newGyroTurns(imu, cal)
	if err != nil {
		return nil, fmt.Errorf("video %d: %w", videoID, err)
	}
	return v, nil
}

// readJSON decodes key into v, and reports false when there is no such key.
func readJSON(ctx context.Context, store *storage.Store, key string, v any) (bool, error) {
	ok, err := store.Exists(ctx, key)
	if !ok || err != nil {
		return false, err
	}
	r, err := store.Get(ctx, key)
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	if err := json.NewDecoder(r).Decode(v); err != nil {
		return false, fmt.Errorf("decode %s: %w", key, err)
	}
	return true, nil
}
