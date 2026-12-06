package tracker

import (
	"context"
	"fmt"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

// addStereo has the worker track msg's object in the right eye too, when the
// clip's video is a stereo pair with depth, by presigning each frame's right
// eye and depth. msg.Frames are frames, presigned. Videos without depth are
// left as they are.
func addStereo(ctx context.Context, q *db.Queries, store *storage.Store, clip db.Clip, frames []db.Frame, msg *krillv1.TrackTask) error {
	v, err := q.GetVideoDepth(ctx, clip.VideoID)
	if err != nil {
		return fmt.Errorf("load video depth: %w", err)
	}
	if !v.DepthProfileVersionID.Valid {
		return nil
	}
	info, err := depth.ReadInfo(ctx, store, clip.VideoID)
	if err != nil {
		return fmt.Errorf("load depth info: %w", err)
	}
	if info.FrameWidth <= 0 {
		return fmt.Errorf("video %d's depth.json has no frame width", clip.VideoID)
	}
	for i, f := range frames {
		out := msg.GetFrames()[i]
		if out.RightUrl, err = store.PresignGetInternal(ctx, storage.RightFrameKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
			return err
		}
		if out.DepthUrl, err = store.PresignGetInternal(ctx, storage.DepthKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
			return err
		}
		if out.DepthMaskUrl, err = store.PresignGetInternal(ctx, storage.DepthMaskKey(clip.VideoID, f.Idx), frameURLExpiry); err != nil {
			return err
		}
	}
	msg.Stereo = &krillv1.Stereo{FocalLength: info.FocalLength / float64(info.FrameWidth), BaselineM: info.BaselineM}
	return nil
}
