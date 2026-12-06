package camera

import (
	"math"
	"testing"
)

const frameW, frameH = 1920.0, 1080.0

func newCorrection(t *testing.T, s Settings) *Correction {
	t.Helper()
	c, err := New(testRig(t), s)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newMover(t *testing.T, from, to *Correction) *Mover {
	t.Helper()
	m, err := NewMover(from, to, Left)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// nearPx checks normalized coordinates to within tol pixels.
func nearPx(t *testing.T, what string, got, want []float64, tol float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s has %d values, want %d", what, len(got), len(want))
	}
	for i := range got {
		size := frameW
		if i%2 == 1 {
			size = frameH
		}
		if d := math.Abs(got[i]-want[i]) * size; d > tol {
			t.Errorf("%s[%d] = %.9g, want %.9g (%.3g px off)", what, i, got[i], want[i], d)
		}
	}
}

// rotatedRect is a rectangle's normalized corners, clockwise on screen from
// its unrotated top left, rotated clockwise by deg about its center, as the
// labeling page draws oriented boxes.
func rotatedRect(cx, cy, w, h, deg float64) []float64 {
	c, s := math.Cos(deg*math.Pi/180), math.Sin(deg*math.Pi/180)
	out := make([]float64, 0, 8)
	for _, d := range [][2]float64{{-w / 2, -h / 2}, {w / 2, -h / 2}, {w / 2, h / 2}, {-w / 2, h / 2}} {
		out = append(out, (cx+d[0]*c-d[1]*s)/frameW, (cy+d[0]*s+d[1]*c)/frameH)
	}
	return out
}

func TestMoverKeepsLabelsBetweenEqualCorrections(t *testing.T) {
	for name, s := range map[string]Settings{
		"air":             {},
		"rectified":       {Rectify: true},
		"snell rectified": {Rectify: true, Snell: &Snell{N: 1.333}},
		"snell centered":  {Rectify: true, Snell: &Snell{N: 1.34, FocalLength: 1400, Center: &Point{X: 970, Y: 550}}},
	} {
		// Two corrections built alike, as two stored versions with the same
		// settings would be.
		m := newMover(t, newCorrection(t, s), newCorrection(t, s))
		for _, p := range [][2]float64{{0, 0}, {1, 1}, {0.5, 0.5}, {0.02, 0.93}, {0.97, 0.01}, {-0.1, 1.2}} {
			x, y, ok := m.Point(p[0], p[1])
			if !ok {
				t.Fatalf("%s: %v didn't move", name, p)
			}
			nearPx(t, name+" point", []float64{x, y}, p[:], 1e-6)
		}
		for _, b := range [][4]float64{{0, 0, 1, 1}, {0.1, 0.2, 0.3, 0.4}, {0.9, 0.85, 0.1, 0.15}} {
			x, y, w, h, ok := m.Bounds(b[0], b[1], b[2], b[3])
			if !ok {
				t.Fatalf("%s: box %v didn't move", name, b)
			}
			nearPx(t, name+" box", []float64{x, y, x + w, y + h}, []float64{b[0], b[1], b[0] + b[2], b[1] + b[3]}, 1e-6)
		}
		for _, deg := range []float64{0, 17, -40, 44.9} {
			r := rotatedRect(700, 400, 300, 120, deg)
			got, ok := m.Rect(r)
			if !ok {
				t.Fatalf("%s: rotated box didn't move", name)
			}
			nearPx(t, name+" rotated box", got, r, 1e-6)
		}
	}
}

func TestMoverFollowsAChangeOfRefractiveIndex(t *testing.T) {
	// Unrectified water pinholes with one focal length and center, so a
	// point's move depends only on Snell's law and not on the lens.
	const f, n1, n2 = 1300.0, 1.333, 1.34
	center := &Point{X: 960, Y: 540}
	old := newCorrection(t, Settings{Snell: &Snell{N: n1, FocalLength: f, Center: center}})
	m := newMover(t, old, newCorrection(t, Settings{Snell: &Snell{N: n2, FocalLength: f, Center: center}}))
	for _, d := range [][2]float64{{600, 0}, {-300, 400}, {0, -500}, {100, 50}} {
		// The ray leaves the lens at the same angle in air, which water bends
		// less when it is denser: sin θ₂ = n1/n2 · sin θ₁.
		r := math.Hypot(d[0], d[1])
		r2 := f * math.Tan(math.Asin(n1/n2*math.Sin(math.Atan(r/f))))
		want := []float64{(center.X + d[0]*r2/r + 0.5) / frameW, (center.Y + d[1]*r2/r + 0.5) / frameH}
		x, y, ok := m.Point((center.X+d[0]+0.5)/frameW, (center.Y+d[1]+0.5)/frameH)
		if !ok {
			t.Fatalf("%v didn't move", d)
		}
		nearPx(t, "point", []float64{x, y}, want, 1e-6)
		if d == [2]float64{600, 0} {
			// About 3.8 px toward the center at 600 px out.
			near(t, "move 600 px out", r-r2, 3.80, 0.01)
		}
	}
}

func TestMoverFollowsAChangeOfFocalLength(t *testing.T) {
	center := &Point{X: 960, Y: 540}
	m := newMover(t,
		newCorrection(t, Settings{Snell: &Snell{N: 1.333, FocalLength: 1300, Center: center}}),
		newCorrection(t, Settings{Snell: &Snell{N: 1.333, FocalLength: 1400, Center: center}}))
	x, y, ok := m.Point((960+600+0.5)/frameW, (540-260+0.5)/frameH)
	if !ok {
		t.Fatal("point didn't move")
	}
	k := 1400.0 / 1300
	nearPx(t, "point", []float64{x, y}, []float64{(960 + 600*k + 0.5) / frameW, (540 - 260*k + 0.5) / frameH}, 1e-6)
}

func TestMoverFromRawFrames(t *testing.T) {
	to := newCorrection(t, Settings{Rectify: true, Snell: &Snell{N: 1.333}})
	m := newMover(t, nil, to)
	cx, cy, ok := to.ToCorrected(Left, 300, 900)
	if !ok {
		t.Fatal("raw pixel has no corrected one")
	}
	x, y, ok := m.Point(300.5/frameW, 900.5/frameH)
	if !ok {
		t.Fatal("point didn't move")
	}
	nearPx(t, "point", []float64{x, y}, []float64{(cx + 0.5) / frameW, (cy + 0.5) / frameH}, 1e-9)
}

func TestMoverRefitsRotatedBoxes(t *testing.T) {
	m := newMover(t,
		newCorrection(t, Settings{Rectify: true}),
		newCorrection(t, Settings{Rectify: true, Snell: &Snell{N: 1.333}}))
	r := rotatedRect(1500, 250, 360, 140, 25)
	got, ok := m.Rect(r)
	if !ok {
		t.Fatal("rotated box didn't move")
	}
	px := make([]Point, 4)
	for i := range px {
		px[i] = Point{got[2*i]*frameW - 0.5, got[2*i+1]*frameH - 0.5}
	}
	// A rectangle: its sides meet square.
	for i := range 4 {
		a, b, c := px[i], px[(i+1)%4], px[(i+2)%4]
		dot := (b.X-a.X)*(c.X-b.X) + (b.Y-a.Y)*(c.Y-b.Y)
		if math.Abs(dot) > 1e-6*math.Hypot(b.X-a.X, b.Y-a.Y)*math.Hypot(c.X-b.X, c.Y-b.Y) {
			t.Errorf("corners %d to %d don't turn square", i, (i+2)%4)
		}
	}
	// Clockwise, and around every point of the moved outline.
	area := 0.0
	for i := range 4 {
		j := (i + 1) % 4
		area += px[i].X*px[j].Y - px[j].X*px[i].Y
	}
	if area <= 0 {
		t.Error("corners run counterclockwise")
	}
	for _, p := range m.outline(r) {
		for i := range 4 {
			a, b := px[i], px[(i+1)%4]
			if (b.X-a.X)*(p.Y-a.Y)-(b.Y-a.Y)*(p.X-a.X) < -1e-6 {
				t.Fatalf("moved outline point %v is outside the refit box", p)
			}
		}
	}
	// The first corner stays the one nearest where the first corner moved.
	x, y, _ := m.Point(r[0], r[1])
	first := math.Hypot(got[0]*frameW-x*frameW, got[1]*frameH-y*frameH)
	for i := 1; i < 4; i++ {
		if d := math.Hypot(got[2*i]*frameW-x*frameW, got[2*i+1]*frameH-y*frameH); d < first {
			t.Errorf("corner %d is nearer the moved first corner than the first", i)
		}
	}
	// Water magnifies, by less toward the edge, where the air pinhole
	// already stretches the view.
	w0 := math.Hypot((r[2]-r[0])*frameW, (r[3]-r[1])*frameH)
	w1 := math.Hypot((got[2]-got[0])*frameW, (got[3]-got[1])*frameH)
	if w1 < 1.1*w0 {
		t.Errorf("box side went from %.1f to %.1f px, want it longer", w0, w1)
	}
}
