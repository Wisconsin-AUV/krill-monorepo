package camera

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"strings"
	"testing"
)

func maskPNG(t *testing.T, w, h int, covered func(x, y int) bool) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if covered(x, y) {
				img.Pix[y*img.Stride+x] = 255
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestCheckHousingMask(t *testing.T) {
	conf, err := ParseConf(testConf)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHousingMask(conf, maskPNG(t, 3840, 1080, func(int, int) bool { return false })); err != nil {
		t.Errorf("FHD side by side: %v", err)
	}
	if err := CheckHousingMask(conf, maskPNG(t, 1920, 1080, func(int, int) bool { return false })); err == nil || !strings.Contains(err.Error(), "3840x1080") {
		t.Errorf("one eye's size: err = %v, want one naming 3840x1080", err)
	}
	if err := CheckHousingMask(conf, []byte("not a png")); err == nil {
		t.Error("not a PNG: err = nil")
	}
}

// The housing sits still relative to the raw sensor, so a corrected pixel is
// covered exactly when the raw pixel it samples is.
func TestHousingMasksFollowTheCorrection(t *testing.T) {
	c, err := New(testRig(t), Settings{Rectify: true, Snell: &Snell{N: 1.333}})
	if err != nil {
		t.Fatal(err)
	}
	// The right edge of the raw left eye, and the left edge of the raw right
	// eye.
	data := maskPNG(t, 3840, 1080, func(x, _ int) bool { return (x >= 1700 && x < 1920) || (x >= 1920 && x < 2020) })
	left, right, ok, err := c.HousingMasks(data)
	if err != nil || !ok {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
	for _, m := range []struct {
		eye  Eye
		img  *image.Gray
		edge func(rx float64) bool
	}{
		{Left, left, func(rx float64) bool { return math.Round(rx) >= 1700 }},
		{Right, right, func(rx float64) bool { return math.Round(rx) < 100 }},
	} {
		var covered, wrong int
		for y := 0; y < 1080; y += 7 {
			for x := 0; x < 1920; x += 7 {
				rx, ry, _ := c.ToRaw(m.eye, float64(x), float64(y))
				inside := math.Round(rx) >= 0 && math.Round(rx) < 1920 && math.Round(ry) >= 0 && math.Round(ry) < 1080
				want := inside && m.edge(rx)
				got := m.img.Pix[y*m.img.Stride+x] != 0
				if got != want {
					wrong++
				}
				if got {
					covered++
				}
			}
		}
		if wrong != 0 || covered == 0 {
			t.Errorf("eye %d: %d pixels covered, %d disagree with ToRaw", m.eye, covered, wrong)
		}
	}

	if _, _, ok, err := c.HousingMasks(maskPNG(t, 2560, 720, func(int, int) bool { return true })); ok || err != nil {
		t.Errorf("mask for another size: ok = %v, err = %v, want false, nil", ok, err)
	}
}
