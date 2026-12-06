package camera

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// outlineSteps is how many points along each edge of a box are moved. A
// straight edge comes out curved when the two corrections bend it
// differently, so the corners alone can miss where it bulges.
const outlineSteps = 16

// Mover moves points on one eye's frames corrected by one correction onto the
// same spots in frames corrected by another from the same raw frames: back
// through the first to the raw pixel, then through the second. Points are
// normalized to the frame, from its top left corner at (0, 0) to its bottom
// right at (1, 1), as labels store them.
type Mover struct {
	// from is nil for frames that were never corrected.
	from, to *Correction
	eye      Eye
	w, h     float64
}

// NewMover moves points from frames corrected by from, or raw frames when
// from is nil, to frames corrected by to.
func NewMover(from, to *Correction, e Eye) (*Mover, error) {
	if from != nil && (from.Rig.Width != to.Rig.Width || from.Rig.Height != to.Rig.Height) {
		return nil, errors.New("the corrections are for frames of different sizes")
	}
	return &Mover{from: from, to: to, eye: e, w: float64(to.Rig.Width), h: float64(to.Rig.Height)}, nil
}

// Point moves a normalized point. ok is false when no raw pixel looks
// toward it, which only happens far outside the frame.
func (m *Mover) Point(x, y float64) (float64, float64, bool) {
	px, py, ok := m.pixel(x*m.w-0.5, y*m.h-0.5)
	return (px + 0.5) / m.w, (py + 0.5) / m.h, ok
}

// pixel moves a point in pixels, whose origin is the top left pixel's center
// as Correction's is. Normalized coordinates start at that pixel's corner.
func (m *Mover) pixel(x, y float64) (float64, float64, bool) {
	if m.from == nil {
		return m.to.ToCorrected(m.eye, x, y)
	}
	// Through one lens, the ray onto the raw pixel stands for it. Past the
	// raw frame's edge, where labels may reach, the lens's distortion can't
	// be undone reliably to get the ray back from the pixel.
	if m.from.eyes[m.eye].lens == m.to.eyes[m.eye].lens {
		nx, ny, ok := m.from.toLens(m.eye, x, y)
		if !ok {
			return 0, 0, false
		}
		return m.to.fromLens(m.eye, nx, ny)
	}
	rx, ry, ok := m.from.ToRaw(m.eye, x, y)
	if !ok {
		return 0, 0, false
	}
	return m.to.ToCorrected(m.eye, rx, ry)
}

// Bounds moves the outline of the axis-aligned box at x, y with width w and
// height h, and returns the axis-aligned box around where it lands. It is
// not clipped to the frame. ok is false when no point of the outline moves.
func (m *Mover) Bounds(x, y, w, h float64) (bx, by, bw, bh float64, ok bool) {
	pts := m.outline([]float64{x, y, x + w, y, x + w, y + h, x, y + h})
	if len(pts) == 0 {
		return 0, 0, 0, 0, false
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, p := range pts {
		minX, maxX = min(minX, p.X), max(maxX, p.X)
		minY, maxY = min(minY, p.Y), max(maxY, p.Y)
	}
	return (minX + 0.5) / m.w, (minY + 0.5) / m.h, (maxX - minX) / m.w, (maxY - minY) / m.h, true
}

// Rect moves a rotated box's four normalized corners, x1, y1, ..., x4, y4
// clockwise, and fits the smallest rotated rectangle around its moved
// outline, as labelers draw them. The corners come back clockwise, starting
// from the one nearest where the first corner moved. ok is false when no
// point of the outline moves.
func (m *Mover) Rect(corners []float64) ([]float64, bool) {
	if len(corners) != 8 {
		return nil, false
	}
	pts := m.outline(corners)
	if len(pts) < 3 {
		return nil, false
	}
	rect := minAreaRect(pts)
	// The rectangle's corners in the order nearest the moved ones, so the
	// first corner, which the labeler's rotation starts from, stays first.
	var moved [4]Point
	for i := range moved {
		x, y, ok := m.pixel(corners[2*i]*m.w-0.5, corners[2*i+1]*m.h-0.5)
		if !ok {
			x, y = rect[i].X, rect[i].Y
		}
		moved[i] = Point{x, y}
	}
	best, bestDist := 0, math.Inf(1)
	for k := range 4 {
		d := 0.0
		for i := range 4 {
			p := rect[(i+k)%4]
			d += (p.X-moved[i].X)*(p.X-moved[i].X) + (p.Y-moved[i].Y)*(p.Y-moved[i].Y)
		}
		if d < bestDist {
			best, bestDist = k, d
		}
	}
	out := make([]float64, 8)
	for i := range 4 {
		p := rect[(i+best)%4]
		out[2*i], out[2*i+1] = (p.X+0.5)/m.w, (p.Y+0.5)/m.h
	}
	return out, true
}

// outline moves points along each edge of the normalized polygon, in pixels.
// Points that don't move are left out.
func (m *Mover) outline(poly []float64) []Point {
	n := len(poly) / 2
	pts := make([]Point, 0, n*outlineSteps)
	for i := range n {
		x0, y0 := poly[2*i]*m.w-0.5, poly[2*i+1]*m.h-0.5
		j := (i + 1) % n
		x1, y1 := poly[2*j]*m.w-0.5, poly[2*j+1]*m.h-0.5
		for s := range outlineSteps {
			t := float64(s) / outlineSteps
			if x, y, ok := m.pixel(x0+t*(x1-x0), y0+t*(y1-y0)); ok {
				pts = append(pts, Point{x, y})
			}
		}
	}
	return pts
}

// minAreaRect is the smallest rectangle around pts, any rotation, with its
// corners clockwise on screen. One of its sides lies along an edge of the
// points' convex hull.
func minAreaRect(pts []Point) [4]Point {
	hull := convexHull(pts)
	var best [4]Point
	bestArea := math.Inf(1)
	for i := range hull {
		a, b := hull[i], hull[(i+1)%len(hull)]
		l := math.Hypot(b.X-a.X, b.Y-a.Y)
		if l == 0 {
			continue
		}
		// u runs along the edge and v a quarter turn clockwise from it on
		// screen, where y points down.
		ux, uy := (b.X-a.X)/l, (b.Y-a.Y)/l
		vx, vy := -uy, ux
		minU, maxU := math.Inf(1), math.Inf(-1)
		minV, maxV := math.Inf(1), math.Inf(-1)
		for _, p := range hull {
			u, v := p.X*ux+p.Y*uy, p.X*vx+p.Y*vy
			minU, maxU = min(minU, u), max(maxU, u)
			minV, maxV = min(minV, v), max(maxV, v)
		}
		if area := (maxU - minU) * (maxV - minV); area < bestArea {
			bestArea = area
			at := func(u, v float64) Point { return Point{u*ux + v*vx, u*uy + v*vy} }
			best = [4]Point{at(minU, minV), at(maxU, minV), at(maxU, maxV), at(minU, maxV)}
		}
	}
	return best
}

// convexHull is Andrew's monotone chain, without collinear points.
func convexHull(pts []Point) []Point {
	ps := slices.Clone(pts)
	slices.SortFunc(ps, func(a, b Point) int {
		return cmp.Or(cmp.Compare(a.X, b.X), cmp.Compare(a.Y, b.Y))
	})
	if len(ps) < 3 {
		return ps
	}
	cross := func(o, a, b Point) float64 { return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X) }
	hull := make([]Point, 0, 2*len(ps))
	for _, p := range ps {
		for len(hull) >= 2 && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}
	lower := len(hull) + 1
	for i := len(ps) - 2; i >= 0; i-- {
		for len(hull) >= lower && cross(hull[len(hull)-2], hull[len(hull)-1], ps[i]) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, ps[i])
	}
	return hull[:len(hull)-1]
}
