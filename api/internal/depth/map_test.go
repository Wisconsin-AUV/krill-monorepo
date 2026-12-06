package depth

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func encode(t *testing.T, img image.Image) *bytes.Reader {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(b.Bytes())
}

// A 4x2 depth image at half scale, so 8x4 frame pixels.
func testMap(t *testing.T) *Map {
	t.Helper()
	d := image.NewGray16(image.Rect(0, 0, 4, 2))
	k := image.NewGray(image.Rect(0, 0, 4, 2))
	mm := []uint16{0, 1500, 2000, 65535, 1000, 3000, 2500, 1200}
	for i, v := range mm {
		d.SetGray16(i%4, i/4, color.Gray16{Y: v})
	}
	k.Pix[0] = InvalidStrip | InvalidNoMatch
	k.Pix[4] = InvalidStrip
	// Low confidence over a depth the filter still gave.
	k.Pix[6] = InvalidLowConfidence
	m, err := Decode(encode(t, d), encode(t, k), 0.5)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAt(t *testing.T) {
	m := testMap(t)
	for _, c := range []struct {
		x, y float64
		want float64
		ok   bool
	}{
		{0, 0, 0, false},
		{2.5, 1.9, 1.5, true},
		{7.9, 0, 65.535, true},
		{0, 3, 0, false},
		{5, 2, 0, false},
		{6, 3, 1.2, true},
		{8, 0, 0, false},
		{-1, 0, 0, false},
	} {
		got, ok := m.At(c.x, c.y)
		if got != c.want || ok != c.ok {
			t.Errorf("At(%g, %g) = %g, %v, want %g, %v", c.x, c.y, got, ok, c.want, c.ok)
		}
	}
}

func TestMedianSkipsInvalid(t *testing.T) {
	m := testMap(t)
	// Every pixel: valid ones are 1500, 2000, 65535, 3000, 1200.
	if got, n := m.Median(0, 0, 8, 4); got != 2 || n != 5 {
		t.Errorf("whole frame = %g over %d, want 2 over 5", got, n)
	}
	// The bottom row's second and fourth pixels.
	if got, n := m.Median(2, 2, 6, 2); got != 2.1 || n != 2 {
		t.Errorf("bottom right = %g over %d, want 2.1 over 2", got, n)
	}
	if got, n := m.Median(0, 2, 1, 1); got != 0 || n != 0 {
		t.Errorf("strip = %g over %d, want 0 over 0", got, n)
	}
}

func TestDecodeWithoutMask(t *testing.T) {
	d := image.NewGray16(image.Rect(0, 0, 2, 1))
	d.Pix[2], d.Pix[3] = 0x03, 0xe8
	m, err := Decode(encode(t, d), nil, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if m.Invalid[0] != InvalidNoMatch || m.Invalid[1] != 0 {
		t.Errorf("invalid = %v, want [no match, valid]", m.Invalid)
	}
	if _, err := Decode(encode(t, image.NewGray(image.Rect(0, 0, 2, 1))), nil, 0.5); err == nil {
		t.Error("8-bit depth: err = nil")
	}
}

func TestSize(t *testing.T) {
	if w, h := Defaults.Size(1920, 1080); w != 960 || h != 540 {
		t.Errorf("size = %dx%d, want 960x540", w, h)
	}
}
