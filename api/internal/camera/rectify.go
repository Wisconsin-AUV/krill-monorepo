package camera

import "math"

type rectification struct {
	r1, r2    mat3
	f, cx, cy float64
	// tx is the right eye's offset along the rectified x axis in metres.
	tx float64
}

// stereoRectify is OpenCV's cv::stereoRectify (Bouguet's method) with
// CALIB_ZERO_DISPARITY and alpha 0 for a side-by-side pair: both eyes turn
// halfway towards each other, then together until the baseline lies along x,
// and the shared focal length is scaled so every corrected pixel has a raw
// one behind it.
func stereoRectify(l, r Lens, w, h int, rvec, t vec3) rectification {
	rr := rodrigues(rvec.scale(-0.5))
	tt := rr.apply(t)
	idx := 1
	if math.Abs(tt[0]) > math.Abs(tt[1]) {
		idx = 0
	}
	c, nt := tt[idx], tt.norm()
	var uu vec3
	uu[idx] = 1
	if c <= 0 {
		uu[idx] = -1
	}
	ww := tt.cross(uu)
	if nw := ww.norm(); nw > 0 {
		ww = ww.scale(math.Acos(math.Abs(c)/nt) / nw)
	}
	wr := rodrigues(ww)
	var out rectification
	out.r1 = wr.mul(rr.transpose())
	out.r2 = wr.mul(rr)
	t2 := out.r2.apply(t)

	nx, ny := float64(w), float64(h)
	lenses := [2]Lens{l, r}
	rots := [2]mat3{out.r1, out.r2}
	f := (l.Fy + r.Fy) / 2
	if idx == 1 {
		f = (l.Fx + r.Fx) / 2
	}

	// The principal point that centers the raw corners, averaged over both
	// eyes for zero disparity at infinity.
	var cc [2]float64
	for k, ln := range lenses {
		var sx, sy float64
		for _, p := range [4][2]float64{{0, 0}, {nx - 1, 0}, {0, ny - 1}, {nx - 1, ny - 1}} {
			x, y := ln.unproject(p[0], p[1])
			q := rots[k].apply(vec3{x, y, 1})
			sx += f * q[0] / q[2]
			sy += f * q[1] / q[2]
		}
		cc[0] += ((nx-1)/2 - sx/4) / 2
		cc[1] += ((ny-1)/2 - sy/4) / 2
	}

	// Alpha 0: zoom in until the largest rectangle inside both eyes' valid
	// regions fills the frame.
	s := 0.0
	for k, ln := range lenses {
		in := innerRect(ln, rots[k], f, cc[0], cc[1], nx, ny)
		s = max(s,
			cc[0]/(cc[0]-in.x0),
			cc[1]/(cc[1]-in.y0),
			(nx-cc[0])/(in.x1-cc[0]),
			(ny-cc[1])/(in.y1-cc[1]))
	}
	out.f = f * s
	out.cx, out.cy = cc[0], cc[1]
	out.tx = t2[idx]
	return out
}

type rect struct{ x0, y0, x1, y1 float64 }

// innerRect is OpenCV's icvGetRectangles' inscribed rectangle: a 9x9 grid
// over the raw frame, rectified, and the tightest bounds its edge points give.
func innerRect(l Lens, rot mat3, f, cx, cy, w, h float64) rect {
	const n = 9
	in := rect{-math.MaxFloat64, -math.MaxFloat64, math.MaxFloat64, math.MaxFloat64}
	for y := range n {
		for x := range n {
			ux, uy := l.unproject(float64(x)*w/(n-1), float64(y)*h/(n-1))
			q := rot.apply(vec3{ux, uy, 1})
			px, py := f*q[0]/q[2]+cx, f*q[1]/q[2]+cy
			if x == 0 {
				in.x0 = max(in.x0, px)
			}
			if x == n-1 {
				in.x1 = min(in.x1, px)
			}
			if y == 0 {
				in.y0 = max(in.y0, py)
			}
			if y == n-1 {
				in.y1 = min(in.y1, py)
			}
		}
	}
	return in
}
