package export

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	// stillWindowNs of IMU samples on each side of a frame decide whether
	// the camera was still for it.
	stillWindowNs = 500_000_000
	// stillMinSamples is about half the ZED's 200 Hz over the window, so a
	// gap in the IMU stream doesn't pass for stillness.
	stillMinSamples = 100
	// stillGyroDegS is the most the gyro's mean magnitude may be over the
	// window. The ZED's gyro reads about 0.4°/s at rest from noise alone.
	stillGyroDegS = 1.0
	// stillShakeMS2 is the most the accelerometer's RMS deviation from its
	// window mean may be. At rest it reads about 0.08 m/s².
	stillShakeMS2 = 0.2
	// stillPullMS2 is how far the accelerometer's window mean may be from
	// standardGravity, beyond its own scale error of about 0.05 m/s².
	stillPullMS2 = 0.2
	// standardGravity is in m/s².
	standardGravity = 9.80665
	// stillDistance is how many bits a still frame's dHash may differ from
	// the last frame kept of its run before it is kept anyway, because
	// something in view moved.
	stillDistance = 10
)

// zedIMU is the part of storage.ZEDKey stillness needs.
type zedIMU struct {
	IMU struct {
		TimestampNs []int64      `json:"timestamp_ns"`
		GyroDegS    [][3]float64 `json:"gyro_deg_s"`
		AccelMS2    [][3]float64 `json:"accel_m_s2"`
	} `json:"imu"`
}

// motion holds prefix sums of a recording's IMU samples, so any window's
// means take two lookups.
type motion struct {
	ts []int64
	// gyro[i] is the sum of the first i gyro magnitudes, accel[i] of the
	// first i accelerometer samples, and accel2[i] of their squared norms.
	gyro   []float64
	accel  [][3]float64
	accel2 []float64
}

func newMotion(imu zedIMU) (*motion, error) {
	ts, gyro, accel := imu.IMU.TimestampNs, imu.IMU.GyroDegS, imu.IMU.AccelMS2
	if len(ts) != len(gyro) || len(ts) != len(accel) {
		return nil, fmt.Errorf("%d IMU timestamps for %d gyro and %d accelerometer samples", len(ts), len(gyro), len(accel))
	}
	if !sort.SliceIsSorted(ts, func(i, j int) bool { return ts[i] < ts[j] }) {
		return nil, fmt.Errorf("IMU timestamps are out of order")
	}
	m := &motion{ts: ts, gyro: make([]float64, len(ts)+1), accel: make([][3]float64, len(ts)+1), accel2: make([]float64, len(ts)+1)}
	for i := range ts {
		g, a := gyro[i], accel[i]
		m.gyro[i+1] = m.gyro[i] + math.Sqrt(g[0]*g[0]+g[1]*g[1]+g[2]*g[2])
		for k := range 3 {
			m.accel[i+1][k] = m.accel[i][k] + a[k]
		}
		m.accel2[i+1] = m.accel2[i] + a[0]*a[0] + a[1]*a[1] + a[2]*a[2]
	}
	return m, nil
}

// still reports whether the camera neither turned nor accelerated around
// ts: the gyro stayed near zero, and the accelerometer near a steady pull of
// gravity alone.
func (m *motion) still(ts int64) bool {
	lo := sort.Search(len(m.ts), func(i int) bool { return m.ts[i] >= ts-stillWindowNs })
	hi := sort.Search(len(m.ts), func(i int) bool { return m.ts[i] > ts+stillWindowNs })
	n := float64(hi - lo)
	if n < stillMinSamples {
		return false
	}
	if (m.gyro[hi]-m.gyro[lo])/n > stillGyroDegS {
		return false
	}
	var mean [3]float64
	for k := range 3 {
		mean[k] = (m.accel[hi][k] - m.accel[lo][k]) / n
	}
	pull2 := mean[0]*mean[0] + mean[1]*mean[1] + mean[2]*mean[2]
	shake2 := (m.accel2[hi]-m.accel2[lo])/n - pull2
	return shake2 <= stillShakeMS2*stillShakeMS2 && math.Abs(math.Sqrt(pull2)-standardGravity) <= stillPullMS2
}

// markStill sets Taken on frames whose camera recorded a capture time, and
// Still on those whose camera's IMU says it was still. A video whose IMU
// can't be read is left as if its camera had none.
func markStill(ctx context.Context, q *db.Queries, open Opener, videoIDs []int64, frames []Frame) error {
	rows, err := q.ListExportFrameTimes(ctx, videoIDs)
	if err != nil {
		return fmt.Errorf("list frame times: %w", err)
	}
	byID := make(map[int64]int, len(frames))
	for i, f := range frames {
		byID[f.ID] = i
	}
	motions := map[int64]*motion{}
	for _, r := range rows {
		i, ok := byID[r.ID]
		if !ok {
			continue
		}
		m, ok := motions[r.VideoID]
		if !ok {
			if m, err = loadMotion(ctx, open, r.VideoID); err != nil {
				slog.WarnContext(ctx, "read IMU for export", "video_id", r.VideoID, "err", err)
			}
			motions[r.VideoID] = m
		}
		frames[i].Taken = r.TimestampNs
		frames[i].Still = m != nil && m.still(r.TimestampNs)
	}
	return nil
}

func loadMotion(ctx context.Context, open Opener, videoID int64) (*motion, error) {
	r, err := open(ctx, storage.ZEDKey(videoID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	var imu zedIMU
	if err := json.NewDecoder(r).Decode(&imu); err != nil {
		return nil, fmt.Errorf("decode %s: %w", storage.ZEDKey(videoID), err)
	}
	return newMotion(imu)
}
