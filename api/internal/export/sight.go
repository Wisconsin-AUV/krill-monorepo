package export

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/wauv/krill/api/internal/storage"
)

// Sight is what tells how far away a frame's objects are: each class's size
// in meters, 0 where unknown, and the frame's focal length as a share of its
// width, 0 when unknown.
type Sight struct {
	Sizes []float64
	Focal float64
}

// nearest is how many meters the nearest object of known size in bs is from
// the camera, in a frame w by h pixels, or 0 when there is none. An object
// whose longest side S spans p pixels is f·S/p away for a focal length of f
// pixels. A box's longer side is taken, since an object seen at a slant
// shrinks along one side only; a box the frame's edge cuts off reads as
// farther than it is. The worker's augment.py matches it.
func (s Sight) nearest(bs []augBox, w, h int) float64 {
	if s.Focal <= 0 {
		return 0
	}
	near := 0.0
	for _, b := range bs {
		if b.class >= len(s.Sizes) || s.Sizes[b.class] <= 0 {
			continue
		}
		x1, y1, x2, y2 := b.c.bounds()
		side := max((clamp01(x2)-clamp01(x1))*float64(w), (clamp01(y2)-clamp01(y1))*float64(h))
		if side <= 0 {
			continue
		}
		if z := s.Focal * float64(w) * s.Sizes[b.class] / side; near == 0 || z < near {
			near = z
		}
	}
	return near
}

// depth draws d, the meters of water added to a frame whose nearest object
// is z meters away, 0 when unknown, and which the warp after the water zooms
// by s.
func (w waterModel) depth(r *rand.Rand, z, s float64) float64 {
	if w.farther > 0 && z > 0 {
		return w.sizedDepth(z, uniform(r, 1, w.farther), s)
	}
	return uniform(r, w.distance[0], w.distance[1])
}

// sizedDepth shows an object z meters away as if it were k times as far,
// then zoomed by s, so k·z/s away, of which z is already water. Pool water
// is the same everywhere, so the water between the camera and an object
// grows with its distance: a near object gets little and a far one more.
// Water a zoom in would take away can't be, so d stops at the range's least.
func (w waterModel) sizedDepth(z, k, s float64) float64 {
	return min(max(k*z/s-z, w.distance[0]), w.distance[1])
}

// focalOfView is a pinhole's focal length as a share of the frame's width,
// for a horizontal field of view in degrees.
func focalOfView(degrees float64) float64 {
	return 0.5 / math.Tan(degrees*math.Pi/360)
}

// calibration is what the distance to objects needs of a ZED video's
// storage.CameraKey: its corrected frames' width and left eye's focal
// length, both in pixels.
type calibration struct {
	Width int `json:"width"`
	Left  struct {
		Fx float64 `json:"fx"`
	} `json:"left"`
}

// focalLengths are the focal lengths of videos' frames as a share of their
// width, from each one's field of view, or else its ZED calibration. Videos
// with neither are left out.
func focalLengths(ctx context.Context, videos []Video, open Opener) (map[int64]float64, error) {
	out := map[int64]float64{}
	for _, v := range videos {
		if v.FieldOfView > 0 {
			out[v.ID] = focalOfView(v.FieldOfView)
			continue
		}
		c, ok, err := readCalibration(ctx, open, v.ID)
		if err != nil {
			return nil, err
		}
		if ok && c.Width > 0 && c.Left.Fx > 0 {
			out[v.ID] = c.Left.Fx / float64(c.Width)
		}
	}
	return out, nil
}

func readCalibration(ctx context.Context, open Opener, videoID int64) (calibration, bool, error) {
	var c calibration
	src, err := open(ctx, storage.CameraKey(videoID))
	if storage.NotFound(err) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	defer func() { _ = src.Close() }()
	err = json.NewDecoder(src).Decode(&c)
	if storage.NotFound(err) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("read video %d's camera calibration: %w", videoID, err)
	}
	return c, true, nil
}
