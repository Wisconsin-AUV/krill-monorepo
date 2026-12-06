package export

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

func TestDepthCodes(t *testing.T) {
	for _, c := range []struct {
		z float64
		q uint8
	}{{0.1, 1}, {0.25, 1}, {1, 65}, {2, 97}, {4, 129}, {8, 161}, {61.3, 255}, {500, 255}} {
		if got := depthCode(c.z); got != c.q {
			t.Errorf("code of %v m = %d, want %d", c.z, got, c.q)
		}
	}
	// test_augment.py's depth_meters checks the same.
	for q, z := range map[uint8]float64{1: 0.25, 65: 1, 97: 2, 129: 4, 161: 8, 255: 61.28660996470872} {
		if got := codeMeters(q); got != z {
			t.Errorf("code %d = %v m, want %v", q, got, z)
		}
	}
	for z := 0.3; z < 60; z *= 1.07 {
		if got := codeMeters(depthCode(z)); math.Abs(got/z-1) > 0.011 {
			t.Errorf("%v m comes back as %v m", z, got)
		}
	}
}

// goldenCodes and goldenFrame are test_augment.py's, there in BGR order.
var goldenCodes = &depthCodes{Width: 3, Height: 2, Q: []uint8{1, 65, 97, 129, 161, 255}}

func goldenFrame() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 5, 4))
	for y := range 4 {
		for x := range 5 {
			img.SetRGBA(x, y, color.RGBA{uint8(60 + 40*x + 10*y), uint8(200 - 20*y), uint8(40 + 30*x), 255}) //nolint:gosec // at most 250
		}
	}
	return img
}

// TestWaterByDepthMatchesTheWorker checks the pixels test_augment.py checks.
// With k/s = 2 each pixel gets its own distance in water, within 5 m: 0.25,
// 1, and 2 m across the top half, 4 m and then 5 m across the bottom.
func TestWaterByDepthMatchesTheWorker(t *testing.T) {
	img := goldenFrame()
	throughWaterByDepth(img, goldenCodes, 2.5, 1.25, poolWater)
	want := [4][5][3]uint8{
		{{43, 198, 55}, {71, 198, 92}, {103, 192, 101}, {131, 192, 131}, {160, 185, 117}},
		{{43, 178, 64}, {71, 178, 101}, {103, 173, 109}, {131, 173, 138}, {160, 167, 122}},
		{{70, 138, 15}, {88, 138, 28}, {112, 134, 26}, {136, 134, 36}, {161, 134, 45}},
		{{70, 122, 18}, {88, 122, 31}, {112, 119, 29}, {136, 119, 38}, {161, 119, 47}},
	}
	for y := range 4 {
		for x := range 5 {
			c := img.RGBAAt(x, y)
			if got := [3]uint8{c.B, c.G, c.R}; got != want[y][x] {
				t.Errorf("pixel (%d, %d) = %v BGR, want %v", x, y, got, want[y][x])
			}
		}
	}
}

func TestWaterByDepthAtOneDistanceIsSizedWater(t *testing.T) {
	for _, z := range []float64{0.5, 1, 2.5, 4} {
		codes := &depthCodes{Width: 4, Height: 3, Q: slices.Repeat([]uint8{depthCode(z)}, 12)}
		img, want := goldenFrame(), goldenFrame()
		throughWaterByDepth(img, codes, 2.2, 0.9, poolWater)
		throughWater(want, poolWater.sizedDepth(codeMeters(depthCode(z)), 2.2, 0.9), poolWater)
		if !slices.Equal(img.Pix, want.Pix) {
			t.Errorf("a scene all %v m away differs from sizedDepth's water for it", z)
		}
	}
}

func TestWaterByDepthWithNothingFartherLeavesTheFrame(t *testing.T) {
	img := goldenFrame()
	throughWaterByDepth(img, goldenCodes, 1.3, 1.3, poolWater)
	if !slices.Equal(img.Pix, goldenFrame().Pix) {
		t.Error("k = s added water")
	}
}

func TestWaterByDepthFollowsAStretch(t *testing.T) {
	// A near left half and a far right half, read at any size.
	codes := &depthCodes{Width: 2, Height: 1, Q: []uint8{depthCode(0.5), depthCode(4)}}
	gray := color.RGBA{128, 128, 128, 255}
	for _, w := range []int{2, 7, 640} {
		img := solid(w, 3, gray)
		throughWaterByDepth(img, codes, 2, 1, poolWater)
		for x := range w {
			farther := x >= (w+1)/2
			if got := img.RGBAAt(x, 1).R; (got < 100) != farther {
				t.Errorf("width %d, x %d: red %d, farther %v", w, x, got, farther)
			}
		}
	}
}

// depthMap is a w by h depth of z meters, with invalid pixels where bad says.
func depthMap(w, h int, z func(x, y int) float64, bad func(x, y int) uint8) *depth.Map {
	m := &depth.Map{Width: w, Height: h, Scale: 0.5, MM: make([]uint16, w*h), Invalid: make([]uint8, w*h)}
	for y := range h {
		for x := range w {
			k := y*w + x
			m.MM[k] = uint16(z(x, y) * 1000)
			if m.Invalid[k] = bad(x, y); m.Invalid[k] != 0 {
				m.MM[k] = 0
			}
		}
	}
	return m
}

func TestHazeDepthFillsTheStripFromBesideIt(t *testing.T) {
	m := depthMap(96, 54, func(int, int) float64 { return 3 }, func(x, _ int) uint8 {
		if x < 10 {
			return depth.InvalidStrip
		}
		return 0
	})
	c := hazeDepth(m)
	if c == nil {
		t.Fatal("no depth")
	}
	for i, q := range c.Q {
		if q != depthCode(3) {
			t.Fatalf("pixel %d = %d, want %d everywhere", i, q, depthCode(3))
		}
	}
}

// A band of streaks across a floor that runs from 1 m at the bottom to 8 m
// at the top, with specks of wrong depth inside it, is filled by a smooth
// run between the floor's depth above and below it.
func TestHazeDepthFillsStreaksWithoutBands(t *testing.T) {
	const w, h = 120, 80
	floor := func(_, y int) float64 { return 8 * math.Pow(1.0/8, float64(y)/(h-1)) }
	m := depthMap(w, h, floor, func(x, y int) uint8 {
		if y >= 30 && y < 45 && (x%17 != 3 || y%5 != 2) {
			return depth.InvalidLowConfidence
		}
		return 0
	})
	for y := 30; y < 45; y++ {
		for x := 3; x < w; x += 17 {
			if y%5 == 2 {
				m.MM[y*w+x] = 40000
			}
		}
	}
	c := hazeDepth(m)
	if c == nil {
		t.Fatal("no depth")
	}
	for y := range h {
		for x := range w {
			if y >= 30 && y < 45 {
				continue
			}
			if got, want := c.Q[y*w+x], depthCode(float64(m.MM[y*w+x])/1000); got != want {
				t.Fatalf("valid pixel (%d, %d) = %d, want %d", x, y, got, want)
			}
		}
	}
	above, below := depthCode(float64(m.MM[29*w])/1000), depthCode(float64(m.MM[45*w])/1000)
	for x := range w {
		prev := above
		for y := 30; y < 45; y++ {
			q := c.Q[y*w+x]
			if q > prev || q < below {
				t.Fatalf("filled pixel (%d, %d) = %d, outside a run from %d down to %d", x, y, q, above, below)
			}
			prev = q
		}
	}
}

func TestHazeDepthNeedsEnoughValid(t *testing.T) {
	m := depthMap(100, 50, func(int, int) float64 { return 2 }, func(x, _ int) uint8 {
		if x >= 9 {
			return depth.InvalidNoMatch
		}
		return 0
	})
	if c := hazeDepth(m); c != nil {
		t.Error("filled a frame 9% valid")
	}
	m = depthMap(100, 50, func(int, int) float64 { return 2 }, func(x, _ int) uint8 {
		if x >= 11 {
			return depth.InvalidNoMatch
		}
		return 0
	})
	if c := hazeDepth(m); c == nil {
		t.Error("no depth for a frame 11% valid")
	}
}

func TestShrunkDepth(t *testing.T) {
	c := &depthCodes{Width: 5, Height: 2, Q: []uint8{10, 20, 30, 40, 50, 12, 22, 32, 42, 52}}
	got := c.shrunk(3)
	if got.Width != 3 || got.Height != 1 || !slices.Equal(got.Q, []uint8{16, 36, 51}) {
		t.Errorf("shrunk = %+v", got)
	}
	if c.shrunk(5) != c {
		t.Error("shrunk a map already small enough")
	}
}

func TestAugmentWaterByDepth(t *testing.T) {
	codes := &depthCodes{Width: 2, Height: 1, Q: []uint8{depthCode(0.5), depthCode(4)}}
	a := &krillv1.Augmentation{Aspect: 1, Underwater: 1}
	img, _ := Augment(goldenFrame(), nil, Sight{Depth: codes}, false, nil, a, testRand(), nil)

	r := testRand()
	r.Float64()
	r.Float64()
	want := goldenFrame()
	throughWaterByDepth(want, codes, uniform(r, 1, poolWater.farther), 1, poolWater)
	if !slices.Equal(img.Pix, want.Pix) {
		t.Error("a frame with depth didn't get water by it")
	}

	a.WaterByDepth = proto.Float64(0)
	img, _ = Augment(goldenFrame(), nil, Sight{Depth: codes}, false, nil, a, testRand(), nil)
	r = testRand()
	r.Float64()
	r.Float64()
	want = goldenFrame()
	throughWater(want, uniform(r, poolWater.distance[0], poolWater.distance[1]), poolWater)
	if !slices.Equal(img.Pix, want.Pix) {
		t.Error("water by depth 0 didn't draw one d for the frame")
	}
}

func TestHazeByDepth(t *testing.T) {
	for _, c := range []struct {
		a    *krillv1.Augmentation
		want bool
	}{
		{&krillv1.Augmentation{Underwater: 0.3}, true},
		{&krillv1.Augmentation{}, false},
		{&krillv1.Augmentation{Underwater: 0.3, WaterByDepth: proto.Float64(0)}, false},
		{&krillv1.Augmentation{Underwater: 0.3, WaterFartherMax: proto.Float64(0)}, false},
		{DefaultAugmentation(), true},
	} {
		if got := HazeByDepth(c.a); got != c.want {
			t.Errorf("HazeByDepth(%v) = %v, want %v", c.a, got, c.want)
		}
	}
}

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWriteDepthForTraining(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	mm := image.NewGray16(image.Rect(0, 0, 32, 24))
	for i := 0; i < len(mm.Pix); i += 2 {
		mm.Pix[i], mm.Pix[i+1] = 0x0b, 0xb8 // 3 m
	}
	files := map[string][]byte{
		storage.DepthInfoKey(1):    []byte(`{"frame_width": 64, "frame_height": 48, "width": 32, "height": 24, "scale": 0.5}`),
		storage.DepthKey(1, 7):     pngOf(t, mm),
		storage.DepthMaskKey(1, 7): pngOf(t, image.NewGray(mm.Rect)),
		storage.FrameKey(1, 7):     frame.Bytes(),
		storage.FrameKey(1, 8):     frame.Bytes(),
		storage.FrameKey(2, 3):     frame.Bytes(),
		storage.DepthKey(2, 3):     pngOf(t, mm),
		storage.DepthMaskKey(2, 3): pngOf(t, image.NewGray(mm.Rect)),
		storage.DepthInfoKey(2):    []byte(`{"frame_width": 64, "frame_height": 48, "width": 32, "height": 24, "scale": 0.5}`),
	}
	open := func(_ context.Context, key string) (io.ReadCloser, error) {
		b, ok := files[key]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	p := Plan{
		Classes: []string{"gate"},
		Videos:  []Video{{ID: 1}, {ID: 2}},
		Items: []Item{
			{Frame: Frame{VideoID: 1, Idx: 7}, Split: "train"},
			// Frame 8 has no depth stored.
			{Frame: Frame{VideoID: 1, Idx: 8}, Split: "train"},
			{Frame: Frame{VideoID: 2, Idx: 3}, Split: "val"},
		},
		Depth: true,
	}
	var buf bytes.Buffer
	if err := Write(context.Background(), &buf, p, Manifest{Name: "test"}, open, func(int, int) {}); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var depths []string
	var manifest Manifest
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		switch {
		case strings.HasPrefix(f.Name, "depth/"):
			depths = append(depths, f.Name)
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			g, ok := img.(*image.Gray)
			if !ok || g.Rect.Dx() != 32 || g.Rect.Dy() != 24 || g.Pix[0] != depthCode(3) {
				t.Errorf("%s isn't 32x24 8-bit codes of 3 m", f.Name)
			}
		case f.Name == "manifest.json":
			if err := json.Unmarshal(b, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(depths, []string{"depth/train/v1_f000007.png"}) {
		t.Errorf("depth files %v, want only the train frame with depth", depths)
	}
	if !manifest.Depth {
		t.Error("manifest doesn't say the export has depth")
	}
}
