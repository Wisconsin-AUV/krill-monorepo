package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	Queue           = "ingest"
	uploadWorkers   = 8
	progressEvery   = time.Second
	extractFraction = 0.5
)

type Args struct {
	VideoID int64 `json:"video_id"`
}

func (Args) Kind() string { return "ingest" }

// A failed ingest is surfaced on the video so the user can retry it from the
// UI, instead of River retrying silently in the background.
func (Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: Queue, MaxAttempts: 1}
}

type Worker struct {
	river.WorkerDefaults[Args]
	pool  *pgxpool.Pool
	store *storage.Store
	// embed queues an EmbedArgs job for each clip once frames are ready.
	embed func() bool
	// stereoDepth queues a depth.Args job for a ZED video once its frames
	// are ready. Otherwise depth waits until something asks for it.
	stereoDepth func() bool
}

func NewWorker(pool *pgxpool.Pool, store *storage.Store, embed, stereoDepth func() bool) *Worker {
	return &Worker{pool: pool, store: store, embed: embed, stereoDepth: stereoDepth}
}

func (w *Worker) Timeout(*river.Job[Args]) time.Duration { return 2 * time.Hour }

func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	id := job.Args.VideoID
	err := w.ingest(ctx, id)
	if err == nil {
		return nil
	}
	slog.Error("ingest failed", "video_id", id, "err", err)
	// ctx may already be cancelled, and the failure still needs recording.
	failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if ferr := db.New(w.pool).FailIngest(failCtx, db.FailIngestParams{ID: id, Error: err.Error()}); ferr != nil {
		return errors.Join(err, fmt.Errorf("record failure: %w", ferr))
	}
	return err
}

func (w *Worker) ingest(ctx context.Context, id int64) error {
	q := db.New(w.pool)
	n, err := q.StartProcessing(ctx, id)
	if err != nil {
		return fmt.Errorf("mark processing: %w", err)
	}
	if n == 0 {
		slog.Info("ingest skipped, video was deleted", "video_id", id)
		return nil
	}
	video, err := q.GetVideoInTrash(ctx, id)
	if err != nil {
		return fmt.Errorf("load video: %w", err)
	}

	if err := q.DeleteClips(ctx, id); err != nil {
		return fmt.Errorf("clear old clips: %w", err)
	}
	if err := w.store.RemovePrefix(ctx, storage.FramesPrefix(id)); err != nil {
		return fmt.Errorf("clear old frames: %w", err)
	}
	if err := w.store.RemovePrefix(ctx, storage.EmbeddingsPrefix(id)); err != nil {
		return fmt.Errorf("clear old embeddings: %w", err)
	}
	if err := w.store.RemovePrefix(ctx, storage.RightFramesPrefix(id)); err != nil {
		return fmt.Errorf("clear old right-eye frames: %w", err)
	}
	if err := w.store.Remove(ctx, storage.ZEDKey(id)); err != nil {
		return fmt.Errorf("clear old ZED sensors: %w", err)
	}
	if err := w.store.Remove(ctx, storage.CameraKey(id)); err != nil {
		return fmt.Errorf("clear old camera calibration: %w", err)
	}
	for _, prefix := range []string{storage.DepthPrefix(id), storage.DepthMaskPrefix(id)} {
		if err := w.store.RemovePrefix(ctx, prefix); err != nil {
			return fmt.Errorf("clear old depth: %w", err)
		}
	}
	if err := w.store.Remove(ctx, storage.DepthInfoKey(id)); err != nil {
		return fmt.Errorf("clear old depth: %w", err)
	}

	tmp, err := os.MkdirTemp("", fmt.Sprintf("krill-ingest-%d-", id))
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	src := filepath.Join(tmp, "source")
	if err := w.store.Download(ctx, storage.VideoSourceKey(id), src); err != nil {
		return err
	}

	progress := newProgressReporter(ctx, q, id)
	defer progress.stop()
	onExtract := func(f float64) { progress.set(extractFraction * min(f, 1)) }
	svo2, err := isMCAP(src)
	if err != nil {
		return err
	}
	var ext *extraction
	var profile *db.CameraProfileVersion
	var correction *camera.Correction
	if svo2 {
		rec, err := scanSVO2(ctx, src)
		if err != nil {
			return err
		}
		if profile, correction, err = loadCorrection(ctx, q, rec); err != nil {
			return err
		}
		ext, err = extractSVO2(ctx, src, tmp, video.ExtractFps, rec, correction, onExtract)
		if err != nil {
			return err
		}
	} else if ext, err = extractVideo(ctx, src, tmp, video.ExtractFps, onExtract); err != nil {
		return err
	}

	hashes, width, height, err := w.uploadFrames(ctx, id, nil, ext.files, ext.right, func(done int) {
		progress.set(extractFraction + (1-extractFraction)*float64(done)/float64(len(ext.files)))
	})
	if err != nil {
		return err
	}
	var serial pgtype.Text
	var profileID pgtype.Int8
	var rates []pgtype.Float4
	if ext.zed != nil {
		zed := ext.zed.sidecar()
		if err := w.putJSON(ctx, storage.ZEDKey(id), zed); err != nil {
			return err
		}
		rates = angularRates(zed.IMU.TimestampNs, zed.IMU.GyroDegS, ext.timestamps, halfFrame(ext.zed.Timestamps))
		if err := w.putJSON(ctx, storage.CameraKey(id), correction.Calibration(profile.Serial, profile.Version)); err != nil {
			return err
		}
		serial = pgtype.Text{String: ext.zed.Serial, Valid: true}
		profileID = pgtype.Int8{Int64: profile.ID, Valid: true}
	}
	progress.stop()

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := q.WithTx(tx)

	if err := qtx.SetVideoProbe(ctx, db.SetVideoProbeParams{
		ID: id, Width: width, Height: height, Fps: ext.fps, DurationMs: ext.durationMs,
		CameraSerial: serial, CameraProfileVersionID: profileID,
	}); err != nil {
		return fmt.Errorf("save probe: %w", err)
	}
	clipIDs, err := insertClips(ctx, qtx, id, hashes, ext.timestamps, rates, ext.fps)
	if err != nil {
		return err
	}
	if err := qtx.FinishIngest(ctx, db.FinishIngestParams{ID: id, FrameCount: int32(len(ext.files))}); err != nil { //nolint:gosec // frame counts fit in int32
		return fmt.Errorf("finish ingest: %w", err)
	}
	if w.embed() {
		jobs := make([]river.InsertManyParams, len(clipIDs))
		for i, clipID := range clipIDs {
			jobs[i] = river.InsertManyParams{Args: EmbedArgs{ClipID: clipID}}
		}
		if _, err := river.ClientFromContext[pgx.Tx](ctx).InsertManyTx(ctx, tx, jobs); err != nil {
			return fmt.Errorf("queue embeddings: %w", err)
		}
	}
	if profile != nil && profile.Rectify && w.stereoDepth() {
		if _, err := river.ClientFromContext[pgx.Tx](ctx).InsertTx(ctx, tx, depth.Args{VideoID: id}, nil); err != nil {
			return fmt.Errorf("queue depth: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	slog.Info("ingest finished", "video_id", id, "frames", len(ext.files), "fps", ext.fps, "svo2", svo2)
	return nil
}

// timestamps holds each frame's capture time and rates how fast the camera
// turned during it, each nil when the source doesn't record them.
func insertClips(ctx context.Context, q *db.Queries, videoID int64, hashes []uint64, timestamps []int64, rates []pgtype.Float4, fps float64) ([]int64, error) {
	var ids []int64
	for i, c := range chunkClips(len(hashes), fps) {
		clipID, err := q.CreateClip(ctx, db.CreateClipParams{
			VideoID:    videoID,
			Idx:        int32(i),       //nolint:gosec // clip counts fit in int32
			StartFrame: int32(c.Start), //nolint:gosec // frame counts fit in int32
			FrameCount: int32(c.Count), //nolint:gosec // frame counts fit in int32
		})
		if err != nil {
			return nil, fmt.Errorf("create clip %d: %w", i, err)
		}
		rows := make([]db.InsertFramesParams, c.Count)
		for j := range rows {
			idx := c.Start + j
			rows[j] = db.InsertFramesParams{
				VideoID: videoID,
				ClipID:  clipID,
				Idx:     int32(idx),         //nolint:gosec // frame counts fit in int32
				Phash:   int64(hashes[idx]), //nolint:gosec // stored bit-for-bit in a bigint
			}
			if timestamps != nil {
				rows[j].TimestampNs = pgtype.Int8{Int64: timestamps[idx], Valid: true}
			}
			if rates != nil {
				rows[j].AngularRate, rows[j].Blurry = rates[idx], isBlurry(rates[idx])
			}
		}
		if _, err := q.InsertFrames(ctx, rows); err != nil {
			return nil, fmt.Errorf("insert frames for clip %d: %w", i, err)
		}
		ids = append(ids, clipID)
	}
	return ids, nil
}

// uploadFrames uploads files as the frames at idxs, or at their own indexes
// when idxs is nil, and right at the same indexes when it isn't nil,
// returning each of files' dHash and the first one's size.
func (w *Worker) uploadFrames(ctx context.Context, videoID int64, idxs []int32, files, right []string, onDone func(int)) ([]uint64, int32, int32, error) {
	hashes := make([]uint64, len(files))
	var width, height int32
	var done atomic.Int64

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(uploadWorkers)
	for i, path := range files {
		idx := int32(i) //nolint:gosec // i is bounded by the frame count
		if idxs != nil {
			idx = idxs[i]
		}
		g.Go(func() error {
			hash, w2, h2, err := hashFile(path)
			if err != nil {
				return err
			}
			hashes[i] = hash
			if i == 0 {
				width, height = w2, h2
			}
			if err := w.putFile(gctx, storage.FrameKey(videoID, idx), path); err != nil {
				return err
			}
			if right != nil {
				if err := w.putFile(gctx, storage.RightFrameKey(videoID, idx), right[i]); err != nil {
					return err
				}
			}
			onDone(int(done.Add(1)))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, 0, 0, err
	}
	return hashes, width, height, nil
}

func (w *Worker) putFile(ctx context.Context, key, path string) error {
	f, err := os.Open(path) //nolint:gosec // path comes from our own temp dir
	if err != nil {
		return fmt.Errorf("open frame: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat frame: %w", err)
	}
	return w.store.Put(ctx, key, f, st.Size(), "image/jpeg")
}

func (w *Worker) putJSON(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}
	return w.store.Put(ctx, key, bytes.NewReader(b), int64(len(b)), "application/json")
}

// loadCorrection builds the correction for rec's frames from its camera's
// current profile.
func loadCorrection(ctx context.Context, q *db.Queries, rec *zedRecording) (*db.CameraProfileVersion, *camera.Correction, error) {
	profile, err := q.GetCameraProfile(ctx, rec.Serial)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("no camera profile for ZED serial %s, so its frames can't be corrected. "+
			"An admin can add one under Admin > Cameras with the camera's calibration file, then retry", rec.Serial)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load camera profile: %w", err)
	}
	c, err := camera.Load(profile, rec.Width, rec.Height)
	if err != nil {
		return nil, nil, err
	}
	return &profile, c, nil
}

func hashFile(path string) (uint64, int32, int32, error) {
	f, err := os.Open(path) //nolint:gosec // path comes from our own temp dir
	if err != nil {
		return 0, 0, 0, fmt.Errorf("open frame: %w", err)
	}
	defer func() { _ = f.Close() }()
	img, err := jpeg.Decode(f)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	b := img.Bounds()
	return DHash(img), int32(b.Dx()), int32(b.Dy()), nil //nolint:gosec // image sizes fit in int32
}

// progressReporter throttles progress writes so frame callbacks do not hit
// the database for every frame.
type progressReporter struct {
	ctx     context.Context
	q       *db.Queries
	id      int64
	value   atomic.Uint64
	stopped chan struct{}
	done    chan struct{}
}

func newProgressReporter(ctx context.Context, q *db.Queries, id int64) *progressReporter {
	p := &progressReporter{ctx: ctx, q: q, id: id, stopped: make(chan struct{}), done: make(chan struct{})}
	go p.loop()
	return p
}

func (p *progressReporter) set(v float64) {
	p.value.Store(uint64(v * 1e6))
}

func (p *progressReporter) loop() {
	defer close(p.done)
	ticker := time.NewTicker(progressEvery)
	defer ticker.Stop()
	var last uint64
	for {
		select {
		case <-p.stopped:
			return
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			v := p.value.Load()
			if v == last {
				continue
			}
			last = v
			if err := p.q.SetIngestProgress(p.ctx, db.SetIngestProgressParams{ID: p.id, IngestProgress: float32(v) / 1e6}); err != nil {
				slog.Warn("save ingest progress", "video_id", p.id, "err", err)
			}
		}
	}
}

func (p *progressReporter) stop() {
	select {
	case <-p.stopped:
	default:
		close(p.stopped)
	}
	<-p.done
}
