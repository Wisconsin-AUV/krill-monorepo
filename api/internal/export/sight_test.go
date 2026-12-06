package export

import (
	"context"
	"errors"
	"image/color"
	"io"
	"io/fs"
	"math"
	"strings"
	"testing"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

// zedSight is a ZED camera's corrected full HD frames, fx 1329.25 px, with
// a 0.305 m class, one of unknown size, and a 0.61 m class.
var zedSight = Sight{Sizes: []float64{0.305, 0, 0.61}, Focal: 1329.25 / 1920}

// TestNearestMatchesTheWorker checks the distances test_augment.py checks.
func TestNearestMatchesTheWorker(t *testing.T) {
	sign := ItemBox{Class: 0, X: 0.4, Y: 0.3, W: 0.1, H: 0.15}
	unknown := ItemBox{Class: 1, X: 0, Y: 0, W: 1, H: 1}
	board := ItemBox{Class: 2, X: 0.7, Y: 0.2, W: 0.05, H: 0.3}
	closeBoard := ItemBox{Class: 2, X: 0.7, Y: 0.2, W: 0.05, H: 0.5}
	for _, c := range []struct {
		name  string
		sight Sight
		boxes []ItemBox
		want  float64
	}{
		{"sign", zedSight, []ItemBox{sign}, 2.1115690104166664},
		{"board by its height", zedSight, []ItemBox{board}, 2.5026003086419752},
		{"nearest of several", zedSight, []ItemBox{board, unknown, sign}, 2.1115690104166664},
		{"nearer board", zedSight, []ItemBox{sign, closeBoard}, 1.5015601851851852},
		{"unknown size", zedSight, []ItemBox{unknown}, 0},
		{"no boxes", zedSight, nil, 0},
		{"unknown focal length", Sight{Sizes: zedSight.Sizes}, []ItemBox{sign}, 0},
	} {
		got := c.sight.nearest(toAugBoxes(c.boxes, false), 1920, 1080)
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: nearest = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestSizedDepthMatchesTheWorker checks the depths test_augment.py checks.
func TestSizedDepthMatchesTheWorker(t *testing.T) {
	for _, c := range []struct {
		z, k, s, want float64
	}{
		{2, 1.5, 0.8, 1.75},
		{2, 1, 1, 0},
		// Zoomed out to half size, an object looks twice as far, so it
		// gets its own distance in water again.
		{3, 1, 0.5, 3},
		{4, 3, 0.5, 5},
		{2, 1, 1.4, 0},
	} {
		if got := poolWater.sizedDepth(c.z, c.k, c.s); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("sizedDepth(%v, %v, %v) = %v, want %v", c.z, c.k, c.s, got, c.want)
		}
	}
	w := poolWater
	w.distance = [2]float64{0.5, 2}
	if got := w.sizedDepth(2, 1, 1.4); got != 0.5 {
		t.Errorf("zoomed in = %v, want the range's least, 0.5", got)
	}
}

func TestDepthFallsBackToTheRange(t *testing.T) {
	r := testRand()
	for range 100 {
		if d := poolWater.depth(r, 0, 1); d < 0 || d > 5 {
			t.Fatalf("unknown distance drew d = %v, want 0 to 5", d)
		}
	}
	off := poolWater
	off.farther = 0
	saw := false
	for range 100 {
		d := off.depth(r, 0.5, 1)
		if d < 0 || d > 5 {
			t.Fatalf("farther 0 drew d = %v, want 0 to 5", d)
		}
		// Sized, d would be at most 1 m for an object 0.5 m away.
		saw = saw || d > 1
	}
	if !saw {
		t.Error("farther 0 still drew d from the object's distance")
	}
}

// A near object gets less water than a far one with the same draws.
func TestSizedWaterGrowsWithDistance(t *testing.T) {
	gray := color.RGBA{128, 128, 128, 255}
	a := &krillv1.Augmentation{Aspect: 1, Underwater: 1}
	fillWater(a)
	red := func(h float64) uint8 {
		box := ItemBox{Class: 0, X: 0.4, Y: 0.4, W: h * 1080 / 1920, H: h}
		img, _ := Augment(solid(1920, 1080, gray), []ItemBox{box}, zedSight, false, nil, a, testRand(), nil)
		return img.Pix[0]
	}
	// About 0.8 m and 4 m away.
	near, far := red(0.47), red(0.094)
	if near <= far {
		t.Errorf("red near = %d, far = %d, want the far object's faded more", near, far)
	}
	if near == gray.R {
		t.Error("the near object got no water")
	}
}

func TestFocalLengths(t *testing.T) {
	files := map[string]string{
		"videos/2/camera.json": `{"width": 1920, "height": 1080, "left": {"fx": 1329.25, "fy": 1329.25}}`,
		"videos/3/camera.json": `{"width": 1920, "left": {"fx": 1329.25}}`,
	}
	open := func(_ context.Context, key string) (io.ReadCloser, error) {
		if s, ok := files[key]; ok {
			return io.NopCloser(strings.NewReader(s)), nil
		}
		return nil, fs.ErrNotExist
	}
	videos := []Video{{ID: 1, FieldOfView: 72}, {ID: 2}, {ID: 3, FieldOfView: 90}, {ID: 4}}
	got, err := focalLengths(context.Background(), videos, open)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]float64{1: 0.6881909602355868, 2: 1329.25 / 1920, 3: 0.5}
	if len(got) != len(want) {
		t.Errorf("focal lengths = %v, want %v", got, want)
	}
	for id, f := range want {
		if math.Abs(got[id]-f) > 1e-12 {
			t.Errorf("video %d focal = %v, want %v", id, got[id], f)
		}
	}

	broken := func(context.Context, string) (io.ReadCloser, error) { return nil, errors.New("storage down") }
	if _, err := focalLengths(context.Background(), []Video{{ID: 2}}, broken); err == nil {
		t.Error("a failing read gave no error")
	}
}
