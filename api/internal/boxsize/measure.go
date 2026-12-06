// Package boxsize tells how large a box's object really is from the depth
// stored for its frame, and sends frames whose boxes don't fit their label
// type's size to review.
package boxsize

import (
	"fmt"
	"math"

	"github.com/wauv/krill/api/internal/depth"
)

const (
	// Tolerance turns a label type's size into the range its boxes may
	// measure, size/Tolerance to size·Tolerance, for a bound the type doesn't
	// set. A box's longest side is a few pixels off where a labeler drew it,
	// and longer than the object's when the camera rolls or a hanging sign
	// sways; depth is a few percent off at the 1 to 5 m we film at.
	Tolerance = 1.5

	// A box holds its object and whatever is behind or in front of it. The
	// object's depth is taken to lie between these quantiles of the box's
	// valid depth, and a box is only flagged when both ends of that span
	// say so: the background behind a thin object makes it look larger, and
	// a swimmer or bubbles in front make it look smaller. A box drawn around
	// its object is at least a quarter that object, while a quantile nearer
	// the ends lets a swimmer in an oversized box hide it.
	nearQuantile = 0.25
	farQuantile  = 0.75

	// Too little valid depth in a box is mostly what stereo could match
	// around a textureless object, like the wall behind a pole.
	minValidShare = 0.2
	minValid      = 16

	// A box this close to the frame's edge may be cut off by it, in frame
	// pixels.
	edge = 2
)

// Range is the longest side, in meters, a label type's objects may measure.
// A zero bound is open.
type Range struct {
	Min, Max float64
}

// RangeOf is a label type's range from its own bounds, each one taken from
// its size with Tolerance when unset. Every value is 0 when unknown. ok is
// false when the range is open on both sides.
func RangeOf(size, lo, hi float64) (Range, bool) {
	r := Range{Min: lo, Max: hi}
	if r.Min <= 0 && size > 0 {
		r.Min = size / Tolerance
	}
	if r.Max <= 0 && size > 0 {
		r.Max = size * Tolerance
	}
	return r, r.Min > 0 || r.Max > 0
}

func (r Range) String() string {
	switch {
	case r.Min > 0 && r.Max > 0:
		return fmt.Sprintf("%.2f to %.2f m", r.Min, r.Max)
	case r.Max > 0:
		return fmt.Sprintf("at most %.2f m", r.Max)
	default:
		return fmt.Sprintf("at least %.2f m", r.Min)
	}
}

// Box is a box in frame pixels. Corners, for an oriented box, are its four
// corners clockwise as x1, y1, ..., x4, y4, and X, Y, W, H their bounds
// clipped to the frame.
type Box struct {
	X, Y, W, H float64
	Corners    []float64
}

// side is the box's longest side in pixels. An object seen at a slant
// shrinks along one side only, so the longest side is the one that keeps
// its real length.
func (b Box) side() float64 {
	if len(b.Corners) == 8 {
		c := b.Corners
		return max(math.Hypot(c[2]-c[0], c[3]-c[1]), math.Hypot(c[4]-c[2], c[5]-c[3]))
	}
	return max(b.W, b.H)
}

func (b Box) clipped(frameW, frameH float64) bool {
	if b.X <= edge || b.Y <= edge || b.X+b.W >= frameW-edge || b.Y+b.H >= frameH-edge {
		return true
	}
	for i := 0; i+1 < len(b.Corners); i += 2 {
		x, y := b.Corners[i], b.Corners[i+1]
		if x <= edge || y <= edge || x >= frameW-edge || y >= frameH-edge {
			return true
		}
	}
	return false
}

// Reading is what a box's depth says of its object's longest side.
type Reading struct {
	// In meters, were the object at the near or the far end of the depth in
	// its box.
	Near, Far float64
	// The box touches the frame's edge, so its object may run past it and be
	// larger than it measures.
	Clipped bool
}

// Measure reads a box's object's size from its frame's depth, for a frame
// frameW by frameH pixels with a focal length in pixels. ok is false when
// too little of the box has valid depth.
func Measure(m *depth.Map, b Box, frameW, frameH, focal float64) (Reading, bool) {
	vals, n := m.Valid(b.X, b.Y, b.W, b.H)
	if len(vals) < minValid || float64(len(vals)) < minValidShare*float64(n) || focal <= 0 {
		return Reading{}, false
	}
	side := b.side() / focal
	return Reading{
		Near:    side * quantile(vals, nearQuantile),
		Far:     side * quantile(vals, farQuantile),
		Clipped: b.clipped(frameW, frameH),
	}, true
}

// quantile is the q-th quantile in meters of sorted millimetres.
func quantile(sorted []uint16, q float64) float64 {
	return float64(sorted[int(q*float64(len(sorted)-1)+0.5)]) / 1000
}

// Misfit says how a reading of a box of type name falls outside r, or is
// empty when it fits. A box cut off by the frame's edge is never too small.
func (r Range) Misfit(name string, rd Reading) string {
	switch {
	case r.Max > 0 && rd.Near > r.Max:
		return fmt.Sprintf("%s measures %.2f m or more, expected %s", name, rd.Near, r)
	case r.Min > 0 && !rd.Clipped && rd.Far < r.Min:
		return fmt.Sprintf("%s measures %.2f m or less, expected %s", name, rd.Far, r)
	}
	return ""
}
