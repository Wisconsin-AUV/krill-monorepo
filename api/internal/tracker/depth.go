package tracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/boxsize"
	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	// depthChunk frames go to the worker at a time, at about a tenth of a
	// second each, so a click waits for at most a few seconds.
	depthChunk = 32
	// depthPickupTimeout is long because depth waits behind every click.
	depthPickupTimeout = 10 * time.Minute
)

type DepthWorker struct {
	river.WorkerDefaults[depth.Args]
	pool       *pgxpool.Pool
	store      *storage.Store
	dispatcher *Dispatcher
	settings   depth.Settings
}

func NewDepthWorker(pool *pgxpool.Pool, store *storage.Store, dispatcher *Dispatcher) *DepthWorker {
	return &DepthWorker{pool: pool, store: store, dispatcher: dispatcher, settings: depth.Defaults}
}

func (w *DepthWorker) Timeout(*river.Job[depth.Args]) time.Duration { return 3 * time.Hour }

func (w *DepthWorker) Work(ctx context.Context, job *river.Job[depth.Args]) error {
	q := db.New(w.pool)
	id := job.Args.VideoID
	v, err := q.GetVideoDepth(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load video: %w", err)
	}
	if v.DeletedAt.Valid || v.Status != "ready" || !v.CameraProfileVersionID.Valid {
		slog.Info("depth skipped", "video_id", id, "status", v.Status, "deleted", v.DeletedAt.Valid)
		return nil
	}
	frames, err := q.GetCameraProfileVersion(ctx, v.CameraProfileVersionID.Int64)
	if err != nil {
		return fmt.Errorf("load the frames' camera profile: %w", err)
	}
	latest, err := q.GetCameraProfile(ctx, frames.Serial)
	if err != nil {
		return fmt.Errorf("load camera profile: %w", err)
	}
	video, err := q.GetVideoInTrash(ctx, id)
	if err != nil {
		return fmt.Errorf("load video: %w", err)
	}
	width, height := int(video.Width), int(video.Height)
	c, err := camera.Load(frames, width, height)
	if err != nil {
		return river.JobCancel(err)
	}
	if !c.Settings.Rectify {
		return river.JobCancel(fmt.Errorf("video %d's frames aren't a rectified pair, so they have no depth", id))
	}
	focal := c.Intrinsics(camera.Left).Fx
	var housingLeft, housingRight []byte
	if latest.HousingMask != nil {
		left, right, ok, err := c.HousingMasks(latest.HousingMask)
		if err != nil {
			return river.JobCancel(err)
		}
		if ok {
			if housingLeft, err = encodePNG(left); err != nil {
				return err
			}
			if housingRight, err = encodePNG(right); err != nil {
				return err
			}
		} else {
			slog.Warn("housing mask is for frames of another size, so depth goes without", "video_id", id, "serial", latest.Serial)
		}
	}

	rows, err := q.ListVideoFrameIdx(ctx, id)
	if err != nil {
		return fmt.Errorf("list frames: %w", err)
	}
	start := time.Now()
	for i := 0; i < len(rows); i += depthChunk {
		chunk := rows[i:min(i+depthChunk, len(rows))]
		msg := &krillv1.DepthTask{
			Id: w.dispatcher.nextID(), Settings: w.settings.Proto(), FocalLength: focal, BaselineM: c.Baseline,
			HousingLeft: housingLeft, HousingRight: housingRight, Frames: make([]*krillv1.DepthFrame, len(chunk)),
		}
		for j, f := range chunk {
			if msg.Frames[j], err = w.frame(ctx, id, f); err != nil {
				return err
			}
		}
		t := newDepthTask(msg.GetId(), msg)
		t.jobID = job.ID
		if err := run(ctx, w.dispatcher, t, depthPickupTimeout); err != nil {
			return fmt.Errorf("depth of frames %d to %d: %w", chunk[0].Idx, chunk[len(chunk)-1].Idx, err)
		}
	}

	dw, dh := w.settings.Size(width, height)
	info := depth.Info{
		Serial: latest.Serial, ProfileVersion: latest.Version, FramesProfileVersion: frames.Version,
		FrameWidth: width, FrameHeight: height, Width: dw, Height: dh, Scale: w.settings.Scale,
		FocalLength: focal, BaselineM: c.Baseline, Units: "mm", Settings: w.settings,
		HousingMask: housingLeft != nil, Invalid: depth.InvalidNames(), Frames: len(rows),
	}
	b, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("encode depth info: %w", err)
	}
	if err := w.store.Put(ctx, storage.DepthInfoKey(id), bytes.NewReader(b), int64(len(b)), "application/json"); err != nil {
		return err
	}
	n, err := q.SetVideoDepth(ctx, db.SetVideoDepthParams{
		ID: id, DepthProfileVersionID: pgtype.Int8{Int64: latest.ID, Valid: true}, CameraProfileVersionID: v.CameraProfileVersionID,
	})
	if err != nil {
		return fmt.Errorf("mark video's depth: %w", err)
	}
	if n == 0 {
		slog.Warn("video changed while its depth was computed", "video_id", id)
		return nil
	}
	slog.Info("depth computed", "video_id", id, "frames", len(rows), "profile_version", latest.Version, "elapsed", time.Since(start).Round(time.Second))
	if _, err := river.ClientFromContext[pgx.Tx](ctx).Insert(ctx, boxsize.Args{VideoID: id}, nil); err != nil {
		slog.Warn("queue box size check", "video_id", id, "err", err)
	}
	return nil
}

func (w *DepthWorker) frame(ctx context.Context, videoID int64, f db.ListVideoFrameIdxRow) (*krillv1.DepthFrame, error) {
	out := &krillv1.DepthFrame{Id: f.ID}
	for _, u := range []struct {
		dst *string
		key string
		put bool
	}{
		{&out.LeftUrl, storage.FrameKey(videoID, f.Idx), false},
		{&out.RightUrl, storage.RightFrameKey(videoID, f.Idx), false},
		{&out.DepthUploadUrl, storage.DepthKey(videoID, f.Idx), true},
		{&out.MaskUploadUrl, storage.DepthMaskKey(videoID, f.Idx), true},
	} {
		var err error
		if u.put {
			*u.dst, err = w.store.PresignPutInternal(ctx, u.key, frameURLExpiry)
		} else {
			*u.dst, err = w.store.PresignGetInternal(ctx, u.key, frameURLExpiry)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, fmt.Errorf("encode housing mask: %w", err)
	}
	return b.Bytes(), nil
}
