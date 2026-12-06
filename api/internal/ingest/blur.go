package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/storage"
)

// BlurryRate is the angular rate, in degrees per second, above which a frame
// is flagged blurry. It was picked by eye on pool recordings: few frames
// below it look smeared, and the ones that do are mostly smeared by
// something other than the camera turning.
const BlurryRate = 65

// angularRates is how fast the camera turned while it captured each frame
// at ts: the mean magnitude of the gyro over halfWindow ns either side of
// it. imuTs and gyro, in degrees per second, are the gyro's samples. A frame
// with no sample in its window gets no rate.
func angularRates(imuTs []int64, gyro [][3]float32, ts []int64, halfWindow int64) []pgtype.Float4 {
	order := make([]int, len(imuTs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return imuTs[order[a]] < imuTs[order[b]] })
	sorted := make([]int64, len(order))
	// sums[i] is the sum of the first i samples' magnitudes.
	sums := make([]float64, len(order)+1)
	for i, j := range order {
		g := gyro[j]
		sorted[i] = imuTs[j]
		sums[i+1] = sums[i] + math.Sqrt(float64(g[0])*float64(g[0])+float64(g[1])*float64(g[1])+float64(g[2])*float64(g[2]))
	}
	rates := make([]pgtype.Float4, len(ts))
	for i, t := range ts {
		lo, _ := slices.BinarySearch(sorted, t-halfWindow)
		hi, _ := slices.BinarySearch(sorted, t+halfWindow+1)
		if hi > lo {
			rates[i] = pgtype.Float4{Float32: float32((sums[hi] - sums[lo]) / float64(hi-lo)), Valid: true}
		}
	}
	return rates
}

// halfFrame is half the typical gap between ts, which are a recording's
// frames' capture times in order.
func halfFrame(ts []int64) int64 {
	var gaps []int64
	for i := 1; i < len(ts); i++ {
		if d := ts[i] - ts[i-1]; d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) == 0 {
		return 0
	}
	slices.Sort(gaps)
	return gaps[len(gaps)/2] / 2
}

func isBlurry(rate pgtype.Float4) bool {
	return rate.Valid && rate.Float32 > BlurryRate
}

// BlurArgs measures the angular rate of frames of ZED videos imported before
// rates were, and re-flags every frame when BlurryRate changes.
type BlurArgs struct{}

func (BlurArgs) Kind() string { return "flag_blurry_frames" }

// BlurJob runs on start, which is when BlurryRate or the videos needing
// rates can have changed, and daily after that.
func BlurJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return BlurArgs{}, nil },
		&river.PeriodicJobOpts{ID: "flag_blurry_frames", RunOnStart: true},
	)
}

type BlurWorker struct {
	river.WorkerDefaults[BlurArgs]
	pool  *pgxpool.Pool
	store *storage.Store
}

func NewBlurWorker(pool *pgxpool.Pool, store *storage.Store) *BlurWorker {
	return &BlurWorker{pool: pool, store: store}
}

func (w *BlurWorker) Work(ctx context.Context, _ *river.Job[BlurArgs]) error {
	q := db.New(w.pool)
	ids, err := q.ListVideosWithoutAngularRates(ctx)
	if err != nil {
		return fmt.Errorf("list videos without angular rates: %w", err)
	}
	for _, id := range ids {
		// One video's missing or broken sidecar shouldn't hold up the rest.
		if err := measureVideo(ctx, q, w.store, id); err != nil {
			slog.WarnContext(ctx, "measure angular rates", "video_id", id, "err", err)
		}
	}
	n, err := q.FlagBlurryFrames(ctx, BlurryRate)
	if err != nil {
		return fmt.Errorf("flag blurry frames: %w", err)
	}
	slog.InfoContext(ctx, "flagged blurry frames", "videos_measured", len(ids), "frames_changed", n)
	return nil
}

// measureVideo sets the angular rate and flag of a ZED video's frames from
// the gyro in its sidecar.
func measureVideo(ctx context.Context, q *db.Queries, store *storage.Store, id int64) error {
	r, err := store.Get(ctx, storage.ZEDKey(id))
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	var zed zedSidecar
	if err := json.NewDecoder(r).Decode(&zed); err != nil {
		return fmt.Errorf("decode ZED sidecar: %w", err)
	}
	return saveAngularRates(ctx, q, id, zed)
}

func saveAngularRates(ctx context.Context, q *db.Queries, id int64, zed zedSidecar) error {
	frames, err := q.ListFrameTimestamps(ctx, id)
	if err != nil {
		return fmt.Errorf("list frames: %w", err)
	}
	if len(zed.IMU.TimestampNs) != len(zed.IMU.GyroDegS) {
		return fmt.Errorf("ZED sidecar has %d IMU timestamps for %d gyro samples", len(zed.IMU.TimestampNs), len(zed.IMU.GyroDegS))
	}
	// Every recorded frame has metadata, while the video may keep only some
	// of them, so the metadata gives the recording's own frame interval.
	native := make([]int64, len(zed.ImageMetadata))
	for i, m := range zed.ImageMetadata {
		native[i] = m.TimestampNs
	}
	ts := make([]int64, len(frames))
	for i, f := range frames {
		ts[i] = f.TimestampNs
	}
	half := halfFrame(native)
	if half == 0 {
		half = halfFrame(ts)
	}
	p := db.SetAngularRatesParams{BlurryRate: BlurryRate}
	for i, rate := range angularRates(zed.IMU.TimestampNs, zed.IMU.GyroDegS, ts, half) {
		if rate.Valid {
			p.Ids = append(p.Ids, frames[i].ID)
			p.Rates = append(p.Rates, rate.Float32)
		}
	}
	if len(p.Ids) == 0 {
		return nil
	}
	if err := q.SetAngularRates(ctx, p); err != nil {
		return fmt.Errorf("save angular rates: %w", err)
	}
	return nil
}
