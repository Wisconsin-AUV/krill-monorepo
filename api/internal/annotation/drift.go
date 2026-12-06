package annotation

import (
	"math"

	"github.com/jackc/pgx/v5/pgtype"
)

// A tracked box that overlaps the track's previous box less than this, or
// grows or shrinks by more than this factor, has likely slid off its object.
const (
	minDriftIoU       = 0.5
	maxDriftAreaRatio = 1.5
	minDriftOKS       = 0.5
)

// Tracking in a stereo video's two eyes disagrees when their masks overlap
// less than minEyeMasks, or they put a keypoint further apart than
// maxEyeKeypoints of the frame's width, about 50 px in 1920. On the ZED tracks
// scripts/keypoints scores, the masks overlapped 0.77 or more on every frame,
// though none lost its object, and the keypoints were at most 32 px apart on
// boxes within 30 px of the posed ones but 78 px or more on boxes 60 px off.
const (
	minEyeMasks     = 0.7
	maxEyeKeypoints = 0.026
)

// DuplicateIoU is the overlap above which two boxes of a frame are taken to
// be the same object.
const DuplicateIoU = 0.5

type Rect struct {
	X, Y, W, H float64
}

func (r Rect) area() float64 { return r.W * r.H }

func iou(a, b Rect) float64 {
	w := math.Min(a.X+a.W, b.X+b.W) - math.Max(a.X, b.X)
	h := math.Min(a.Y+a.H, b.Y+b.H) - math.Max(a.Y, b.Y)
	if w <= 0 || h <= 0 {
		return 0
	}
	overlap := w * h
	return overlap / (a.area() + b.area() - overlap)
}

// Drifted reports whether next jumped too far from prev, the track's box on
// the frame before it.
func Drifted(prev, next Rect) bool {
	ratio := next.area() / prev.area()
	return iou(prev, next) < minDriftIoU || ratio > maxDriftAreaRatio || ratio < 1/maxDriftAreaRatio
}

// KeypointsDrifted reports whether next's keypoints moved too far from the
// ones labeled on prev, the track's box on the frame before it.
func KeypointsDrifted(prevKeypoints, nextKeypoints []float64, prev Rect, frameW, frameH float64) bool {
	oks, ok := OKS(prevKeypoints, nextKeypoints, prev, frameW, frameH)
	return ok && oks < minDriftOKS
}

// EyesDisagree reports whether tracking in a stereo video's right eye
// disagrees with its left eye's box enough that the box likely slid off.
func EyesDisagree(masks, keypoints pgtype.Float4) bool {
	return masks.Valid && masks.Float32 < minEyeMasks || keypoints.Valid && keypoints.Float32 > maxEyeKeypoints
}
