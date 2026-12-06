package boxsize

import (
	"math"
	"testing"

	"github.com/wauv/krill/api/internal/depth"
)

// scene is a depth map at scale 1 of a 200 by 100 frame that is all wall
// at wallMM, with rects of other depths drawn over it.
func scene(wallMM uint16, rects ...[5]int) *depth.Map {
	m := &depth.Map{Width: 200, Height: 100, Scale: 1, MM: make([]uint16, 200*100), Invalid: make([]uint8, 200*100)}
	for i := range m.MM {
		m.MM[i] = wallMM
	}
	for _, r := range rects {
		for y := r[1]; y < r[3]; y++ {
			for x := r[0]; x < r[2]; x++ {
				m.MM[y*m.Width+x] = uint16(r[4]) //nolint:gosec // test depths
			}
		}
	}
	return m
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestRangeOf(t *testing.T) {
	for _, c := range []struct {
		size, lo, hi float64
		want         Range
		ok           bool
	}{
		{0.3, 0, 0, Range{0.2, 0.45}, true},
		{0.3, 0.25, 0, Range{0.25, 0.45}, true},
		{0.3, 0, 0.35, Range{0.2, 0.35}, true},
		{0, 0.06, 0.1, Range{0.06, 0.1}, true},
		{0, 0, 0.1, Range{0, 0.1}, true},
		{0, 0, 0, Range{}, false},
	} {
		got, ok := RangeOf(c.size, c.lo, c.hi)
		if ok != c.ok || !near(got.Min, c.want.Min) || !near(got.Max, c.want.Max) {
			t.Errorf("RangeOf(%v, %v, %v) = %v, %v; want %v, %v", c.size, c.lo, c.hi, got, ok, c.want, c.ok)
		}
	}
}

func TestMeasure(t *testing.T) {
	const focal = 100
	// A 40 px sign 1 m away is 0.4 m. The wall is 5 m away.
	sign := [5]int{80, 30, 120, 70, 1000}
	for _, c := range []struct {
		name      string
		m         *depth.Map
		box       Box
		near, far float64
		clipped   bool
		ok        bool
	}{
		{"tight box", scene(5000, sign), Box{X: 80, Y: 30, W: 40, H: 40}, 0.4, 0.4, false, true},
		// A third of the box is the sign, and the near end still finds it.
		{"nearly twice the size", scene(5000, sign), Box{X: 65, Y: 15, W: 70, H: 70}, 0.7, 3.5, false, true},
		{"longest side", scene(5000, [5]int{80, 45, 120, 55, 1000}), Box{X: 80, Y: 45, W: 40, H: 10}, 0.4, 0.4, false, true},
		{
			"oriented box", scene(5000, sign),
			Box{X: 80, Y: 30, W: 40, H: 40, Corners: []float64{100, 30, 120, 50, 100, 70, 80, 50}},
			math.Hypot(20, 20) / 100, math.Hypot(20, 20) / 100, false, true,
		},
		{"at the frame's edge", scene(5000, [5]int{0, 30, 40, 70, 1000}), Box{X: 0, Y: 30, W: 40, H: 40}, 0.4, 0.4, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := Measure(c.m, c.box, 200, 100, focal)
			if ok != c.ok || !near(got.Near, c.near) || !near(got.Far, c.far) || got.Clipped != c.clipped {
				t.Errorf("Measure = %+v, %v; want near %v, far %v, clipped %v, %v", got, ok, c.near, c.far, c.clipped, c.ok)
			}
		})
	}
}

func TestMeasureNeedsValidDepth(t *testing.T) {
	m := scene(5000)
	for y := 30; y < 70; y++ {
		for x := 80; x < 120; x++ {
			if x >= 87 {
				m.Invalid[y*m.Width+x] = depth.InvalidLowConfidence
			}
		}
	}
	if r, ok := Measure(m, Box{X: 80, Y: 30, W: 40, H: 40}, 200, 100, 100); ok {
		t.Errorf("measured %+v from a box under 20%% valid", r)
	}
	if _, ok := Measure(m, Box{X: 80, Y: 30, W: 10, H: 40}, 200, 100, 100); !ok {
		t.Error("a box 70% valid wasn't measured")
	}
}

func TestMisfit(t *testing.T) {
	r := Range{Min: 0.2, Max: 0.45}
	for _, c := range []struct {
		name string
		rd   Reading
		want string
	}{
		{"fits", Reading{Near: 0.28, Far: 0.31}, ""},
		{"background behind", Reading{Near: 0.3, Far: 2.4}, ""},
		{"swimmer in front", Reading{Near: 0.05, Far: 0.3}, ""},
		{"too large", Reading{Near: 0.61, Far: 3}, "gate_sos measures 0.61 m or more, expected 0.20 to 0.45 m"},
		{"too small", Reading{Near: 0.09, Far: 0.11}, "gate_sos measures 0.11 m or less, expected 0.20 to 0.45 m"},
		{"cut off by the frame", Reading{Near: 0.09, Far: 0.11, Clipped: true}, ""},
	} {
		if got := r.Misfit("gate_sos", c.rd); got != c.want {
			t.Errorf("%s: Misfit = %q, want %q", c.name, got, c.want)
		}
	}
	if got := (Range{Max: 0.1}).Misfit("table_item", Reading{Near: 0.2, Far: 0.3}); got != "table_item measures 0.20 m or more, expected at most 0.10 m" {
		t.Errorf("open range: %q", got)
	}
}
