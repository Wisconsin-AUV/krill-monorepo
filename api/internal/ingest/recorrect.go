package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

// RecorrectArgs corrects a ZED video's frames again from its SVO2 with a
// camera profile version, and moves its labels to match.
type RecorrectArgs struct {
	VideoID          int64 `json:"video_id"`
	ProfileVersionID int64 `json:"profile_version_id"`
}

func (RecorrectArgs) Kind() string { return "recorrect" }

// It shares ingest's queue, since both decode a whole recording. A failure
// is surfaced on the video like an ingest's.
func (RecorrectArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: Queue, MaxAttempts: 1}
}

// MovedLabels counts what re-correcting a video did to its labels.
type MovedLabels struct {
	Boxes int `json:"boxes"`
	// Keypoints counts the moved boxes with keypoints.
	Keypoints         int `json:"keypoints"`
	GoldBoxes         int `json:"gold_boxes"`
	RejectedPrelabels int `json:"rejected_prelabels"`
	TrialBoxes        int `json:"trial_boxes"`
	// Dropped counts boxes deleted because they landed outside the frame.
	Dropped int `json:"dropped"`
}

// LabelMover moves every label on a video's frames with m, in the caller's
// transaction.
type LabelMover func(ctx context.Context, q *db.Queries, videoID int64, m *camera.Mover) (MovedLabels, error)

type RecorrectWorker struct {
	river.WorkerDefaults[RecorrectArgs]
	ingest *Worker
	move   LabelMover
}

func NewRecorrectWorker(pool *pgxpool.Pool, store *storage.Store, embed, stereoDepth func() bool, move LabelMover) *RecorrectWorker {
	return &RecorrectWorker{ingest: NewWorker(pool, store, embed, stereoDepth), move: move}
}

func (w *RecorrectWorker) Timeout(*river.Job[RecorrectArgs]) time.Duration { return 2 * time.Hour }

// errSkipped stops a job whose video was changed or re-queued since.
var errSkipped = errors.New("video is not waiting to be re-corrected")

func (w *RecorrectWorker) Work(ctx context.Context, job *river.Job[RecorrectArgs]) error {
	a := job.Args
	moved, err := w.recorrect(ctx, a)
	if errors.Is(err, errSkipped) {
		slog.Info("re-correct skipped, video changed", "video_id", a.VideoID)
		return nil
	}
	if err == nil {
		return river.RecordOutput(ctx, moved)
	}
	slog.Error("re-correct failed", "video_id", a.VideoID, "err", err)
	// ctx may already be cancelled, and the failure still needs recording.
	failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if ferr := db.New(w.ingest.pool).StopRecorrect(failCtx, db.StopRecorrectParams{
		ID:    a.VideoID,
		Error: "Re-correcting failed: " + err.Error(),
		PartialError: fmt.Sprintf("Re-correcting stopped after replacing some of its frames, so they don't all match "+
			"its labels: %s. Re-correct it again to finish.", err),
	}); ferr != nil {
		return errors.Join(err, fmt.Errorf("record failure: %w", ferr))
	}
	return err
}

func (w *RecorrectWorker) recorrect(ctx context.Context, a RecorrectArgs) (MovedLabels, error) {
	var moved MovedLabels
	id := a.VideoID
	q := db.New(w.ingest.pool)
	n, err := q.StartRecorrect(ctx, db.StartRecorrectParams{ID: id, VersionID: a.ProfileVersionID})
	if err != nil {
		return moved, fmt.Errorf("mark processing: %w", err)
	}
	if n == 0 {
		return moved, errSkipped
	}
	video, err := q.GetVideoInTrash(ctx, id)
	if err != nil {
		return moved, fmt.Errorf("load video: %w", err)
	}
	to, err := q.GetCameraProfileVersion(ctx, a.ProfileVersionID)
	if err != nil {
		return moved, fmt.Errorf("load camera profile: %w", err)
	}
	var from *db.CameraProfileVersion
	if video.CameraProfileVersionID.Valid {
		v, err := q.GetCameraProfileVersion(ctx, video.CameraProfileVersionID.Int64)
		if err != nil {
			return moved, fmt.Errorf("load the frames' camera profile: %w", err)
		}
		from = &v
	}
	if !video.CameraSerial.Valid || video.CameraSerial.String != to.Serial {
		return moved, fmt.Errorf("the video isn't a recording from camera %s", to.Serial)
	}

	tmp, err := os.MkdirTemp("", fmt.Sprintf("krill-recorrect-%d-", id))
	if err != nil {
		return moved, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	src := filepath.Join(tmp, "source")
	if err := w.ingest.store.Download(ctx, storage.VideoSourceKey(id), src); err != nil {
		return moved, err
	}
	if svo2, err := isMCAP(src); err != nil {
		return moved, err
	} else if !svo2 {
		return moved, errors.New("the video's source isn't an SVO2")
	}

	progress := newProgressReporter(ctx, q, id)
	defer progress.stop()
	rec, err := scanSVO2(ctx, src)
	if err != nil {
		return moved, err
	}
	if rec.Serial != to.Serial {
		return moved, fmt.Errorf("the SVO2 is from camera %s, not %s", rec.Serial, to.Serial)
	}
	idxs, err := matchFrames(ctx, q, id, rec, video.ExtractFps)
	if err != nil {
		return moved, err
	}
	toC, err := camera.Load(to, rec.Width, rec.Height)
	if err != nil {
		return moved, err
	}
	var fromC *camera.Correction
	if from != nil {
		if fromC, err = camera.Load(*from, rec.Width, rec.Height); err != nil {
			return moved, err
		}
	}
	mover, err := camera.NewMover(fromC, toC, camera.Left)
	if err != nil {
		return moved, err
	}

	ext, err := extractSVO2(ctx, src, tmp, video.ExtractFps, rec, toC, func(f float64) { progress.set(extractFraction * min(f, 1)) })
	if err != nil {
		return moved, err
	}
	files, right := make([]string, len(idxs)), make([]string, len(idxs))
	for i, idx := range idxs {
		files[i], right[i] = ext.files[idx], ext.right[idx]
	}
	if err := q.MarkRecorrectReplacing(ctx, id); err != nil {
		return moved, fmt.Errorf("mark replacing: %w", err)
	}
	hashes, _, _, err := w.ingest.uploadFrames(ctx, id, idxs, files, right, func(done int) {
		progress.set(extractFraction + (1-extractFraction)*float64(done)/float64(len(files)))
	})
	if err != nil {
		return moved, err
	}
	if err := w.ingest.putJSON(ctx, storage.CameraKey(id), toC.Calibration(to.Serial, to.Version)); err != nil {
		return moved, err
	}
	progress.stop()

	tx, err := w.ingest.pool.Begin(ctx)
	if err != nil {
		return moved, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := q.WithTx(tx)
	if _, err := qtx.LockRecorrectingVideo(ctx, db.LockRecorrectingVideoParams{ID: id, VersionID: a.ProfileVersionID}); err != nil {
		return moved, fmt.Errorf("lock video: %w", err)
	}
	if moved, err = w.move(ctx, qtx, id, mover); err != nil {
		return moved, fmt.Errorf("move labels: %w", err)
	}
	phashes := make([]int64, len(hashes))
	for i, h := range hashes {
		phashes[i] = int64(h) //nolint:gosec // stored bit-for-bit in a bigint
	}
	if err := qtx.SetFramePhashes(ctx, db.SetFramePhashesParams{VideoID: id, Idxs: idxs, Phashes: phashes}); err != nil {
		return moved, fmt.Errorf("save frame hashes: %w", err)
	}
	// Embeddings were computed from the old frames.
	if err := qtx.ClearVideoEmbeddings(ctx, id); err != nil {
		return moved, fmt.Errorf("clear embeddings: %w", err)
	}
	if err := qtx.FinishRecorrect(ctx, id); err != nil {
		return moved, fmt.Errorf("finish: %w", err)
	}
	if w.ingest.embed() {
		clipIDs, err := qtx.ListVideoClipIDs(ctx, id)
		if err != nil {
			return moved, fmt.Errorf("list clips: %w", err)
		}
		jobs := make([]river.InsertManyParams, len(clipIDs))
		for i, clipID := range clipIDs {
			jobs[i] = river.InsertManyParams{Args: EmbedArgs{ClipID: clipID}}
		}
		if len(jobs) > 0 {
			if _, err := river.ClientFromContext[pgx.Tx](ctx).InsertManyTx(ctx, tx, jobs); err != nil {
				return moved, fmt.Errorf("queue embeddings: %w", err)
			}
		}
	}
	// The stored depth was worked out from the old frames.
	if to.Rectify && w.ingest.stereoDepth() {
		if _, err := river.ClientFromContext[pgx.Tx](ctx).InsertTx(ctx, tx, depth.Args{VideoID: id}, nil); err != nil {
			return moved, fmt.Errorf("queue depth: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return moved, fmt.Errorf("commit: %w", err)
	}
	if err := w.ingest.store.RemovePrefix(ctx, storage.EmbeddingsPrefix(id)); err != nil {
		slog.Warn("remove stale embeddings", "video_id", id, "err", err)
	}
	slog.Info("re-correct finished", "video_id", id, "frames", len(idxs), "profile_version", to.Version,
		"boxes", moved.Boxes, "keypoints", moved.Keypoints, "dropped", moved.Dropped)
	return moved, nil
}

// matchFrames finds which of rec's frames each of the video's frames was
// extracted from, which extracting at the same rate picks again, and fails
// unless every frame's capture time still matches. It returns the video's
// frame indexes.
func matchFrames(ctx context.Context, q *db.Queries, videoID int64, rec *zedRecording, extractFPS float64) ([]int32, error) {
	keep, _, err := svo2Frames(rec, extractFPS)
	if err != nil {
		return nil, err
	}
	frames, err := q.ListVideoFrameTimes(ctx, videoID)
	if err != nil {
		return nil, fmt.Errorf("list frames: %w", err)
	}
	idxs := make([]int32, len(frames))
	for i, f := range frames {
		if int(f.Idx) >= len(keep) {
			return nil, fmt.Errorf("frame %d is past the %d frames the SVO2 gives at this rate", f.Idx+1, len(keep))
		}
		if got := rec.Timestamps[keep[f.Idx]]; !f.TimestampNs.Valid || f.TimestampNs.Int64 != got {
			return nil, fmt.Errorf("frame %d was captured at %d ns, but the SVO2 gives one captured at %d ns there", f.Idx+1, f.TimestampNs.Int64, got)
		}
		idxs[i] = f.Idx
	}
	return idxs, nil
}
