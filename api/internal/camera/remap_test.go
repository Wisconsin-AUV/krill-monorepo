package camera

import (
	"image"
	"math"
	"testing"
)

// sideBySide is a raw 4:2:0 frame of both eyes whose luma rises linearly
// across each eye, so bilinear sampling reproduces it exactly.
func sideBySide(w, h int) *image.YCbCr {
	f := image.NewYCbCr(image.Rect(0, 0, 2*w, h), image.YCbCrSubsampleRatio420)
	for y := range h {
		for x := range 2 * w {
			f.Y[y*f.YStride+x] = byte((x%w + 2*y) / 16) //nolint:gosec // under 256 for the sizes used
		}
	}
	for i := range f.Cb {
		f.Cb[i], f.Cr[i] = 90, 200
	}
	return f
}

func TestRemapperSamplesWhereToRawPoints(t *testing.T) {
	rig := testRig(t)
	// A focal length shorter than covering leaves the corners empty.
	c, err := New(rig, Settings{Rectify: true, Snell: &Snell{N: 1.333, FocalLength: 900}})
	if err != nil {
		t.Fatal(err)
	}
	m := c.Remapper()
	src := sideBySide(1920, 1080)
	for _, e := range []Eye{Left, Right} {
		dst := image.NewYCbCr(image.Rect(0, 0, 1920, 1080), image.YCbCrSubsampleRatio420)
		off := int(e) * 1920
		m.Correct(e, dst, src.Y[off:], src.YStride, src.Cb[off/2:], src.Cr[off/2:], src.CStride)
		for _, p := range [][2]int{{960, 540}, {300, 200}, {1700, 900}, {5, 1075}} {
			rx, ry, ok := c.ToRaw(e, float64(p[0]), float64(p[1]))
			got := dst.Y[p[1]*dst.YStride+p[0]]
			if !ok || rx < 0 || ry < 0 || rx > 1919 || ry > 1079 {
				if got != 0 {
					t.Errorf("eye %d %v has no raw pixel but is %d", e, p, got)
				}
				continue
			}
			if want := (rx + 2*ry) / 16; math.Abs(float64(got)-want) > 1 {
				t.Errorf("eye %d %v sampled (%.1f, %.1f): got %d, want %.1f", e, p, rx, ry, got, want)
			}
			if cb, cr := dst.Cb[dst.COffset(p[0], p[1])], dst.Cr[dst.COffset(p[0], p[1])]; cb != 90 || cr != 200 {
				t.Errorf("eye %d %v chroma %d %d", e, p, cb, cr)
			}
		}
		if y, cb := dst.Y[0], dst.Cb[0]; y != 0 || cb != 128 {
			t.Errorf("eye %d corner is %d %d, want black", e, y, cb)
		}
	}
}

func TestNewTapStaysInsideThePlane(t *testing.T) {
	for _, c := range []struct {
		x, y float64
		want tap
	}{
		{0, 0, tap{0, 0, 0, 0}},
		{9, 4, tap{8, 3, 256, 256}},
		{3.5, 2.25, tap{3, 2, 128, 64}},
		{9.01, 2, tap{x: -1}},
		{-0.01, 2, tap{x: -1}},
	} {
		if got := newTap(c.x, c.y, true, 10, 5); got != c.want {
			t.Errorf("(%g, %g): got %+v, want %+v", c.x, c.y, got, c.want)
		}
	}
}

func BenchmarkCorrect(b *testing.B) {
	conf, err := ParseConf(testConf)
	if err != nil {
		b.Fatal(err)
	}
	rig, err := conf.Rig(1920, 1080)
	if err != nil {
		b.Fatal(err)
	}
	c, err := New(rig, Settings{Rectify: true, Snell: &Snell{N: 1.333}})
	if err != nil {
		b.Fatal(err)
	}
	m := c.Remapper()
	src := sideBySide(1920, 1080)
	dst := image.NewYCbCr(image.Rect(0, 0, 1920, 1080), image.YCbCrSubsampleRatio420)
	b.ResetTimer()
	for b.Loop() {
		m.Correct(Left, dst, src.Y, src.YStride, src.Cb, src.Cr, src.CStride)
	}
}
