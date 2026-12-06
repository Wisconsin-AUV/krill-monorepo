package camera

import (
	"image"
	"math"
)

// tap is where one corrected pixel samples the raw plane: the top left of
// the four pixels it blends, and the blend weights out of 256. x < 0 marks a
// pixel with nothing raw behind it.
type tap struct {
	x, y   int16
	wx, wy uint16
}

// Remapper applies a Correction to 8-bit YCbCr 4:2:0 frames.
type Remapper struct {
	w, h   int
	luma   [2][]tap
	chroma [2][]tap
}

// Remapper precomputes where every corrected pixel of both eyes samples.
func (c *Correction) Remapper() *Remapper {
	w, h := c.Rig.Width, c.Rig.Height
	m := &Remapper{w: w, h: h}
	cw, ch := (w+1)/2, (h+1)/2
	for e := range 2 {
		m.luma[e] = make([]tap, w*h)
		for y := range h {
			for x := range w {
				rx, ry, ok := c.ToRaw(Eye(e), float64(x), float64(y))
				m.luma[e][y*w+x] = newTap(rx, ry, ok, w, h)
			}
		}
		// A chroma sample covers a 2x2 block of luma, centered between them.
		m.chroma[e] = make([]tap, cw*ch)
		for y := range ch {
			for x := range cw {
				rx, ry, ok := c.ToRaw(Eye(e), 2*float64(x)+0.5, 2*float64(y)+0.5)
				m.chroma[e][y*cw+x] = newTap((rx-0.5)/2, (ry-0.5)/2, ok, cw, ch)
			}
		}
	}
	return m
}

func newTap(x, y float64, ok bool, w, h int) tap {
	if !ok || !(x >= 0 && y >= 0 && x <= float64(w-1) && y <= float64(h-1)) {
		return tap{x: -1}
	}
	x0, y0 := math.Floor(x), math.Floor(y)
	wx, wy := math.Round((x-x0)*256), math.Round((y-y0)*256)
	// The last row and column blend fully from the pixel before them, so a
	// tap never reads past the plane.
	if int(x0) >= w-1 {
		x0, wx = float64(w-2), 256
	}
	if int(y0) >= h-1 {
		y0, wy = float64(h-2), 256
	}
	return tap{x: int16(x0), y: int16(y0), wx: uint16(wx), wy: uint16(wy)}
}

// Correct writes eye e's corrected frame into dst, which must be w by h at
// 4:2:0, from the raw planes: y with stride yStride and cb and cr with
// cStride, each starting at the eye's top left pixel.
func (m *Remapper) Correct(e Eye, dst *image.YCbCr, y []byte, yStride int, cb, cr []byte, cStride int) {
	cw, ch := (m.w+1)/2, (m.h+1)/2
	remap(dst.Y, dst.YStride, m.w, m.h, y, yStride, m.luma[e], 0)
	remap(dst.Cb, dst.CStride, cw, ch, cb, cStride, m.chroma[e], 128)
	remap(dst.Cr, dst.CStride, cw, ch, cr, cStride, m.chroma[e], 128)
}

func remap(dst []byte, dstStride, w, h int, src []byte, srcStride int, taps []tap, fill byte) {
	for y := range h {
		row := dst[y*dstStride : y*dstStride+w]
		for x, t := range taps[y*w : (y+1)*w] {
			if t.x < 0 {
				row[x] = fill
				continue
			}
			i := int(t.y)*srcStride + int(t.x)
			wx, wy := uint32(t.wx), uint32(t.wy)
			top := uint32(src[i])*(256-wx) + uint32(src[i+1])*wx
			bot := uint32(src[i+srcStride])*(256-wx) + uint32(src[i+srcStride+1])*wx
			row[x] = byte((top*(256-wy) + bot*wy + 1<<15) >> 16) //nolint:gosec // a blend of bytes is a byte
		}
	}
}
