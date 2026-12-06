package camera

import (
	"errors"
	"fmt"
	"math"
)

// Eye picks one side of a stereo pair.
type Eye int

const (
	Left Eye = iota
	Right
)

// Settings is how a profile corrects frames on top of the factory
// calibration.
type Settings struct {
	// Rectify turns the pair so that a point lies on the same row in both
	// eyes, with one focal length and principal point between them.
	Rectify bool
	// Snell bends each eye's rays at a flat port into water. Nil leaves the
	// frames as the factory calibration sees them in air.
	Snell *Snell
}

// Snell models a flat port in front of each eye: the lens sees through air,
// refracts at the port, and the corrected eye is an ideal pinhole in water.
type Snell struct {
	// N is water's refractive index relative to air.
	N float64
	// FocalLength is the pinhole's in pixels of the recording's frames. Zero
	// picks the shortest one whose frame the raw frame still covers.
	FocalLength float64
	// Center is the pinhole's principal point in pixels, or nil for the
	// frame's center.
	Center *Point
}

type Point struct{ X, Y float64 }

// Pinhole is a corrected eye's intrinsics, in pixels with the origin at the
// top left pixel's center, as OpenCV has them.
type Pinhole struct {
	Fx, Fy, Cx, Cy float64
}

// Correction maps raw frames from one camera at one resolution to corrected
// frames and back.
type Correction struct {
	Rig      *Rig
	Settings Settings
	// Baseline is the distance between the eyes in metres. With Rectify, a
	// point at depth Z sits Fx·Baseline/Z pixels further left in the right
	// eye than in the left.
	Baseline float64
	// SnellFocalLength and SnellCenter are the water pinhole's before
	// rectification, resolved where Settings left them unset.
	SnellFocalLength float64
	SnellCenter      Point
	eyes             [2]eyeModel
}

type eyeModel struct {
	lens Lens
	// rot turns a ray in the eye's frame into the corrected frame's.
	rot mat3
	out Pinhole
	// n is water's refractive index, or 1 without Snell.
	n float64
}

const (
	minN, maxN         = 1, 2
	minFocal, maxFocal = 50, 50_000
)

// Validate checks settings without a calibration file to apply them to.
func (s Settings) Validate() error {
	if s.Snell == nil {
		return nil
	}
	if n := s.Snell.N; !(n >= minN && n <= maxN) {
		return fmt.Errorf("refractive index must be between %d and %d", minN, maxN)
	}
	if f := s.Snell.FocalLength; f != 0 && !(f >= minFocal && f <= maxFocal) {
		return fmt.Errorf("water focal length must be 0 for automatic, or between %d and %d pixels", minFocal, maxFocal)
	}
	if c := s.Snell.Center; c != nil && (math.IsNaN(c.X) || math.IsNaN(c.Y) || math.IsInf(c.X, 0) || math.IsInf(c.Y, 0)) {
		return errors.New("image center must be a number")
	}
	return nil
}

// New builds the correction for rig's frames.
func New(rig *Rig, s Settings) (*Correction, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	w, h := float64(rig.Width), float64(rig.Height)
	c := &Correction{Rig: rig, Settings: s}
	lenses := [2]Lens{rig.Left, rig.Right}
	n := 1.0
	// The lenses the pair is rectified as: the real ones in air, or the
	// water pinholes Snell makes of them.
	virtual := lenses
	if s.Snell != nil {
		n = s.Snell.N
		center := Point{X: w / 2, Y: h / 2}
		if s.Snell.Center != nil {
			center = *s.Snell.Center
			if center.X <= 0 || center.X >= w || center.Y <= 0 || center.Y >= h {
				return nil, fmt.Errorf("image center (%g, %g) is outside the %dx%d frame", center.X, center.Y, rig.Width, rig.Height)
			}
		}
		f := s.Snell.FocalLength
		if f == 0 {
			for _, l := range lenses {
				f = max(f, coveringFocal(l, n, center, rig.Width, rig.Height))
			}
		}
		c.SnellFocalLength, c.SnellCenter = f, center
		pin := Lens{Fx: f, Fy: f, Cx: center.X, Cy: center.Y}
		virtual = [2]Lens{pin, pin}
	}

	if s.Rectify {
		r := stereoRectify(virtual[0], virtual[1], rig.Width, rig.Height, rig.Rotation, rig.Translation)
		out := Pinhole{Fx: r.f, Fy: r.f, Cx: r.cx, Cy: r.cy}
		c.eyes[Left] = eyeModel{lens: lenses[0], rot: r.r1, out: out}
		c.eyes[Right] = eyeModel{lens: lenses[1], rot: r.r2, out: out}
		c.Baseline = math.Abs(r.tx)
	} else {
		for i, l := range lenses {
			out := Pinhole{Fx: virtual[i].Fx, Fy: virtual[i].Fy, Cx: virtual[i].Cx, Cy: virtual[i].Cy}
			if s.Snell == nil {
				f := coveringFocal(l, 1, Point{X: l.Cx, Y: l.Cy}, rig.Width, rig.Height)
				out = Pinhole{Fx: f, Fy: f, Cx: l.Cx, Cy: l.Cy}
			}
			c.eyes[i] = eyeModel{lens: l, rot: identity, out: out}
		}
		c.Baseline = vec3(rig.Translation).norm()
	}
	for e := range c.eyes {
		c.eyes[e].n = n
		cx, cy := c.eyes[e].out.Cx, c.eyes[e].out.Cy
		if _, _, ok := c.ToRaw(Eye(e), cx, cy); !ok {
			return nil, errors.New("the corrected frame's center maps to no raw pixel")
		}
	}
	return c, nil
}

// Intrinsics is a corrected eye's pinhole. The corrected frames have no
// distortion.
func (c *Correction) Intrinsics(e Eye) Pinhole { return c.eyes[e].out }

// RawLens is the eye's factory lens the raw frames were taken through.
func (c *Correction) RawLens(e Eye) Lens { return c.eyes[e].lens }

// Rotation turns a ray in the raw eye's frame into the corrected one's, as a
// row-major 3x3 matrix.
func (c *Correction) Rotation(e Eye) [9]float64 { return c.eyes[e].rot }

// ToRaw maps a pixel in a corrected frame to the raw frame it was sampled
// from. ok is false when no raw pixel looks that way. A raw point outside the
// frame is returned as is; callers check bounds.
func (c *Correction) ToRaw(e Eye, x, y float64) (rx, ry float64, ok bool) {
	nx, ny, ok := c.toLens(e, x, y)
	if !ok {
		return 0, 0, false
	}
	rx, ry = c.eyes[e].lens.project(nx, ny)
	return rx, ry, true
}

// ToCorrected maps a pixel in a raw frame to where the correction puts it.
func (c *Correction) ToCorrected(e Eye, x, y float64) (cx, cy float64, ok bool) {
	nx, ny := c.eyes[e].lens.unproject(x, y)
	return c.fromLens(e, nx, ny)
}

// toLens maps a pixel in a corrected frame to the ray in air, normalized to
// z = 1 in the raw eye's frame, that the lens bends onto its raw pixel.
func (c *Correction) toLens(e Eye, x, y float64) (nx, ny float64, ok bool) {
	m := &c.eyes[e]
	ray := m.rot.transpose().apply(vec3{(x - m.out.Cx) / m.out.Fx, (y - m.out.Cy) / m.out.Fy, 1})
	if ray[2] <= 0 {
		return 0, 0, false
	}
	nx, ny = ray[0]/ray[2], ray[1]/ray[2]
	if m.n != 1 {
		return waterToAir(nx, ny, m.n)
	}
	return nx, ny, true
}

// fromLens is toLens's inverse.
func (c *Correction) fromLens(e Eye, nx, ny float64) (x, y float64, ok bool) {
	m := &c.eyes[e]
	if m.n != 1 {
		nx, ny = airToWater(nx, ny, m.n)
	}
	ray := m.rot.apply(vec3{nx, ny, 1})
	if ray[2] <= 0 {
		return 0, 0, false
	}
	return m.out.Fx*ray[0]/ray[2] + m.out.Cx, m.out.Fy*ray[1]/ray[2] + m.out.Cy, true
}

// coveringFocal is the shortest focal length a pinhole at center can have
// while every pixel on its frame's border, refracted by n, lands inside the
// raw frame, so the corrected frame has no empty edges.
func coveringFocal(l Lens, n float64, center Point, w, h int) float64 {
	var border []Point
	for x := 0; x < w; x += 2 {
		border = append(border, Point{float64(x), 0}, Point{float64(x), float64(h - 1)})
	}
	for y := 0; y < h; y += 2 {
		border = append(border, Point{0, float64(y)}, Point{float64(w - 1), float64(y)})
	}
	border = append(border, Point{float64(w - 1), float64(h - 1)})
	covered := func(f float64) bool {
		for _, p := range border {
			nx, ny := (p.X-center.X)/f, (p.Y-center.Y)/f
			if n != 1 {
				var ok bool
				if nx, ny, ok = waterToAir(nx, ny, n); !ok {
					return false
				}
			}
			u, v := l.project(nx, ny)
			if u < 0 || v < 0 || u > float64(w-1) || v > float64(h-1) {
				return false
			}
		}
		return true
	}
	lo, hi := float64(minFocal), float64(maxFocal)
	for range 60 {
		mid := (lo + hi) / 2
		if covered(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}
