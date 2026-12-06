package camera

import "math"

type vec3 [3]float64

// mat3 is row-major.
type mat3 [9]float64

var identity = mat3{1, 0, 0, 0, 1, 0, 0, 0, 1}

func (m mat3) mul(n mat3) mat3 {
	var out mat3
	for r := range 3 {
		for c := range 3 {
			out[3*r+c] = m[3*r]*n[c] + m[3*r+1]*n[3+c] + m[3*r+2]*n[6+c]
		}
	}
	return out
}

func (m mat3) apply(v vec3) vec3 {
	return vec3{
		m[0]*v[0] + m[1]*v[1] + m[2]*v[2],
		m[3]*v[0] + m[4]*v[1] + m[5]*v[2],
		m[6]*v[0] + m[7]*v[1] + m[8]*v[2],
	}
}

func (m mat3) transpose() mat3 {
	return mat3{m[0], m[3], m[6], m[1], m[4], m[7], m[2], m[5], m[8]}
}

func (v vec3) norm() float64 { return math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2]) }

func (v vec3) scale(k float64) vec3 { return vec3{v[0] * k, v[1] * k, v[2] * k} }

func (v vec3) cross(w vec3) vec3 {
	return vec3{v[1]*w[2] - v[2]*w[1], v[2]*w[0] - v[0]*w[2], v[0]*w[1] - v[1]*w[0]}
}

// rodrigues turns a rotation vector into its matrix.
func rodrigues(r vec3) mat3 {
	theta := r.norm()
	if theta < 1e-15 {
		return identity
	}
	k := r.scale(1 / theta)
	c, s := math.Cos(theta), math.Sin(theta)
	cc := 1 - c
	return mat3{
		c + cc*k[0]*k[0], cc*k[0]*k[1] - s*k[2], cc*k[0]*k[2] + s*k[1],
		cc*k[1]*k[0] + s*k[2], c + cc*k[1]*k[1], cc*k[1]*k[2] - s*k[0],
		cc*k[2]*k[0] - s*k[1], cc*k[2]*k[1] + s*k[0], c + cc*k[2]*k[2],
	}
}

// distort maps an ideal normalized image point through the lens's distortion,
// as OpenCV's projectPoints does.
func (l Lens) distort(x, y float64) (float64, float64) {
	r2 := x*x + y*y
	radial := 1 + r2*(l.K1+r2*(l.K2+r2*l.K3))
	return x*radial + 2*l.P1*x*y + l.P2*(r2+2*x*x),
		y*radial + l.P1*(r2+2*y*y) + 2*l.P2*x*y
}

// project maps a normalized ray to a raw pixel.
func (l Lens) project(x, y float64) (float64, float64) {
	xd, yd := l.distort(x, y)
	return l.Fx*xd + l.Cx, l.Fy*yd + l.Cy
}

// unproject maps a raw pixel to its normalized ray, inverting the
// distortion by fixed-point iteration as OpenCV's undistortPoints does, but
// run until it settles rather than for a fixed count.
func (l Lens) unproject(u, v float64) (float64, float64) {
	x0, y0 := (u-l.Cx)/l.Fx, (v-l.Cy)/l.Fy
	x, y := x0, y0
	for range 50 {
		r2 := x*x + y*y
		icdist := 1 / (1 + r2*(l.K1+r2*(l.K2+r2*l.K3)))
		dx := 2*l.P1*x*y + l.P2*(r2+2*x*x)
		dy := l.P1*(r2+2*y*y) + 2*l.P2*x*y
		nx, ny := (x0-dx)*icdist, (y0-dy)*icdist
		done := math.Abs(nx-x) < 1e-13 && math.Abs(ny-y) < 1e-13
		x, y = nx, ny
		if done {
			break
		}
	}
	return x, y
}

// waterToAir bends a normalized ray in water at a flat port facing the lens
// into the ray it travels in air, by Snell's law. ok is false when no ray in
// air reaches that direction in water.
func waterToAir(x, y, n float64) (float64, float64, bool) {
	rw := math.Hypot(x, y)
	if rw == 0 {
		return x, y, true
	}
	s := n * math.Sin(math.Atan(rw))
	if s >= 1 {
		return 0, 0, false
	}
	k := math.Tan(math.Asin(s)) / rw
	return x * k, y * k, true
}

func airToWater(x, y, n float64) (float64, float64) {
	ra := math.Hypot(x, y)
	if ra == 0 {
		return x, y
	}
	k := math.Tan(math.Asin(math.Sin(math.Atan(ra))/n)) / ra
	return x * k, y * k
}
