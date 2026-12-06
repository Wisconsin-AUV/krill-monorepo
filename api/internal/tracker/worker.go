package tracker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/annotation"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/taxonomy"
)

const (
	// pickupTimeout is how long a task waits for a GPU worker to poll.
	pickupTimeout = 2 * time.Minute
	// idleTimeout fails a task whose worker stopped reporting, for example
	// because it crashed.
	idleTimeout    = 2 * time.Minute
	frameURLExpiry = time.Hour
)

var errNoWorker = errors.New("no GPU worker picked up the task")

type Worker struct {
	river.WorkerDefaults[annotation.TrackArgs]
	pool       *pgxpool.Pool
	store      *storage.Store
	dispatcher *Dispatcher
}

func NewWorker(pool *pgxpool.Pool, store *storage.Store, dispatcher *Dispatcher) *Worker {
	return &Worker{pool: pool, store: store, dispatcher: dispatcher}
}

func (w *Worker) Timeout(*river.Job[annotation.TrackArgs]) time.Duration { return 30 * time.Minute }

func (w *Worker) Work(ctx context.Context, job *river.Job[annotation.TrackArgs]) error {
	args := job.Args
	err := w.track(ctx, w.dispatcher.nextID(), job.ID, args)
	if err != nil {
		slog.Error("tracking failed", "track_id", args.TrackID, "frame_id", args.FrameID, "err", err)
	}
	// A new track whose object was never found has no boxes to show.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, cerr := db.New(w.pool).DeleteTrackIfEmpty(cleanupCtx, args.TrackID); cerr != nil {
		err = errors.Join(err, fmt.Errorf("delete empty track: %w", cerr))
	}
	return err
}

func (w *Worker) track(ctx context.Context, id, jobID int64, args annotation.TrackArgs) error {
	q := db.New(w.pool)
	frame, err := q.GetFrame(ctx, args.FrameID)
	if err != nil {
		return fmt.Errorf("load frame: %w", err)
	}
	clip, err := q.GetClip(ctx, frame.ClipID)
	if err != nil {
		return fmt.Errorf("load clip: %w", err)
	}
	frames, err := q.ListFramesFrom(ctx, db.ListFramesFromParams{ClipID: frame.ClipID, Idx: frame.Idx})
	if err != nil {
		return fmt.Errorf("list frames: %w", err)
	}
	if err := q.DeleteTrackProposalsFrom(ctx, db.DeleteTrackProposalsFromParams{TrackID: args.TrackID, FromIdx: frame.Idx}); err != nil {
		return fmt.Errorf("clear old proposals: %w", err)
	}

	track, err := q.GetTrack(ctx, args.TrackID)
	if err != nil {
		return fmt.Errorf("load track: %w", err)
	}
	lt, err := q.GetLabelType(ctx, track.LabelTypeID)
	if err != nil {
		return fmt.Errorf("load label type: %w", err)
	}

	pose, err := taxonomy.ParsePose(lt)
	if err != nil {
		return err
	}
	msg := &krillv1.TrackTask{
		Id:            id,
		Oriented:      lt.Oriented,
		KeypointCount: int32(pose.Count()), //nolint:gosec // keypoints per type are capped
		Quads:         pose.QuadsProto(),
	}
	if lt.Oriented || pose.HasReference() {
		if msg.ReferenceUrl, err = referenceURL(ctx, w.store, lt); err != nil {
			return err
		}
	}
	if clip.EmbeddedAt.Valid {
		msg.EmbeddingModel = clip.EmbedModel
	}
	labeled := map[int64][]float64{}
	if pose.Count() > 0 && args.TrackID != 0 {
		rows, err := q.ListVerifiedKeypoints(ctx, args.TrackID)
		if err != nil {
			return fmt.Errorf("load labeled keypoints: %w", err)
		}
		for _, r := range rows {
			labeled[r.FrameID] = r.Keypoints
			if len(frames) > 0 && r.Idx < frames[0].Idx {
				msg.LabeledBefore = append(msg.LabeledBefore, &krillv1.KeypointSet{
					Keypoints: annotation.Keypoints(annotation.PadKeypoints(r.Keypoints, pose.Count())),
				})
			}
		}
	}
	if msg.Frames, err = taskFrames(ctx, q, w.store, clip, frames, newCameraTurns(w.store)); err != nil {
		return err
	}
	if err := addStereo(ctx, q, w.store, clip, frames, msg); err != nil {
		return err
	}
	// The prompt frame's keypoints come with the prompt.
	for i := 1; i < len(frames); i++ {
		msg.Frames[i].Keypoints = annotation.Keypoints(annotation.PadKeypoints(labeled[frames[i].ID], pose.Count()))
	}
	switch {
	case args.Point != nil:
		msg.Prompt = &krillv1.TrackTask_Point{Point: &krillv1.Point{X: args.Point.X, Y: args.Point.Y}}
	case args.Box != nil:
		b := args.Box
		msg.Prompt = &krillv1.TrackTask_Box{Box: &krillv1.Box{
			X: b.X, Y: b.Y, Width: b.Width, Height: b.Height,
			Keypoints: annotation.Keypoints(annotation.PadKeypoints(args.Keypoints, pose.Count())),
		}}
		if f := args.Fill; f != nil {
			msg.Fill = &krillv1.QuadPrompt{Quad: f.Quad, Point: &krillv1.Point{X: f.Point.X, Y: f.Point.Y}}
		}
	default:
		return errors.New("job has no prompt")
	}

	t := newTask(id, args.TrackID, msg)
	t.jobID = jobID
	return run(ctx, w.dispatcher, t, pickupTimeout)
}

// taskFrames presigns frames of clip for the worker, with their embeddings
// when the clip has them, their depth when the video has depth of its
// frames, and how the camera turned since the frame before when its video has
// a gyro, and records that the embeddings were used.
func taskFrames(ctx context.Context, q *db.Queries, store *storage.Store, clip db.Clip, frames []db.Frame, turns *cameraTurns) ([]*krillv1.TaskFrame, error) {
	if clip.EmbeddedAt.Valid {
		markEmbeddingsUsed(ctx, q, clip.ID)
	}
	video, err := q.GetVideoDepth(ctx, clip.VideoID)
	if err != nil {
		return nil, fmt.Errorf("load video depth: %w", err)
	}
	// Re-correcting replaces the frames, so depth from another profile
	// version may not line up with them.
	withDepth := video.DepthProfileVersionID.Valid && video.DepthProfileVersionID == video.CameraProfileVersionID
	out := make([]*krillv1.TaskFrame, len(frames))
	for i, f := range frames {
		url, err := store.PresignGetInternal(ctx, storage.FrameKey(clip.VideoID, f.Idx), frameURLExpiry)
		if err != nil {
			return nil, err
		}
		out[i] = &krillv1.TaskFrame{Id: f.ID, Url: url}
		if i > 0 {
			if out[i].Turn, err = turns.between(ctx, clip.VideoID, frames[i-1].TimestampNs, f.TimestampNs); err != nil {
				return nil, err
			}
		}
		if clip.EmbeddedAt.Valid {
			if out[i].EmbeddingUrl, err = store.PresignGetInternal(ctx, storage.EmbeddingKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
				return nil, err
			}
		}
		if withDepth {
			if out[i].DepthUrl, err = store.PresignGetInternal(ctx, storage.DepthKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
				return nil, err
			}
			if out[i].DepthMaskUrl, err = store.PresignGetInternal(ctx, storage.DepthMaskKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// markEmbeddingsUsed keeps the clip's embeddings from looking unused to
// cleanup. Tracking still works if the write fails, so it only logs.
func markEmbeddingsUsed(ctx context.Context, q *db.Queries, clipID int64) {
	if _, err := q.MarkClipEmbeddingsUsed(ctx, clipID); err != nil {
		slog.Warn("record embeddings used", "clip_id", clipID, "err", err)
	}
}

// referenceURL presigns the label type's reference design, or returns "" when
// it has none.
func referenceURL(ctx context.Context, store *storage.Store, lt db.LabelType) (string, error) {
	if !lt.ReferenceKey.Valid {
		return "", nil
	}
	return store.PresignGetInternal(ctx, lt.ReferenceKey.String, frameURLExpiry)
}

// run hands t to the GPU worker and waits for it to finish.
func run(ctx context.Context, d *Dispatcher, t *task, pickup time.Duration) error {
	d.add(t)
	defer d.remove(t.id)
	if err := d.offer(ctx, t, pickup); err != nil {
		return err
	}

	limit := idleTimeout
	if t.idle > 0 {
		limit = t.idle
	}
	idle := time.NewTimer(limit)
	defer idle.Stop()
	for {
		select {
		case err := <-t.done:
			return err
		case <-t.progress:
			idle.Reset(limit)
		case <-idle.C:
			return errors.New("GPU worker stopped reporting")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
