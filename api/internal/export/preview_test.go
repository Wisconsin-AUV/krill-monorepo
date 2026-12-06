package export

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"io"
	"testing"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

func TestPickTrain(t *testing.T) {
	box := []ItemBox{{X: 0.1, Y: 0.1, W: 0.2, H: 0.2}}
	items := []Item{
		{Frame: Frame{ID: 1}, Split: splitTrain, Boxes: box},
		{Frame: Frame{ID: 2}, Split: splitVal, Boxes: box},
		{Frame: Frame{ID: 3}, Split: splitTrain},
		{Frame: Frame{ID: 4}, Split: splitTrain, Boxes: box},
		{Frame: Frame{ID: 5}, Split: splitTest, Boxes: box},
		{Frame: Frame{ID: 6}, Split: splitTrain, Boxes: box},
	}
	ids := func(its []Item) []int64 {
		out := make([]int64, len(its))
		for i, it := range its {
			out[i] = it.Frame.ID
		}
		return out
	}

	got := ids(pickTrain(items, []int64{3, 2, 3}, 3, testRand()))
	if len(got) != 3 || got[0] != 3 {
		t.Fatalf("picked %v, want kept train frame 3 first, then two others", got)
	}
	for _, id := range got[1:] {
		if id != 1 && id != 4 && id != 6 {
			t.Errorf("picked %d after the kept frame, want train frames with boxes", id)
		}
	}

	got = ids(pickTrain(items, nil, 10, testRand()))
	if len(got) != 4 {
		t.Fatalf("picked %v, want all 4 train frames", got)
	}
	if got[3] != 3 {
		t.Errorf("picked %v, want the negative frame last", got)
	}
}

func TestPreviewAugmentsAsTheExportDoes(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 2560, 1280)), nil); err != nil {
		t.Fatal(err)
	}
	p := Plan{
		Classes:     []string{"gate"},
		ClassColors: []string{"#0ea5e9"},
		Items: []Item{
			{Frame: Frame{ID: 9, VideoID: 1, Idx: 7}, Split: splitTrain, Boxes: []ItemBox{{Class: 0, X: 0.1, Y: 0.2, W: 0.4, H: 0.2}}},
			{Frame: Frame{ID: 10, VideoID: 2, Idx: 3}, Split: splitVal},
		},
		Copies:       1,
		Augmentation: &krillv1.Augmentation{Fliplr: 1, Aspect: 1},
	}
	var opened []string
	open := func(_ context.Context, key string) (io.ReadCloser, error) {
		opened = append(opened, key)
		return io.NopCloser(bytes.NewReader(frame.Bytes())), nil
	}
	samples, err := Preview(context.Background(), p, nil, 4, open, testRand())
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].Item.Frame.ID != 9 {
		t.Fatalf("got %d samples, want only the train frame", len(samples))
	}
	if len(opened) != 1 || opened[0] != "videos/1/frames/000007.jpg" {
		t.Errorf("opened %v", opened)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(samples[0].JPEG)); err != nil {
		t.Errorf("sample isn't a JPEG: %v", err)
	} else if cfg.Width != 1280 || cfg.Height != 640 {
		t.Errorf("sample is %dx%d, want shrunk to 1280x640", cfg.Width, cfg.Height)
	}
	b := PreviewBox(p, samples[0].Boxes[0])
	if b.GetClassName() != "gate" || b.GetColor() != "#0ea5e9" {
		t.Errorf("box class %q color %q", b.GetClassName(), b.GetColor())
	}
	got := []float64{b.GetBox().GetX(), b.GetBox().GetY(), b.GetBox().GetWidth(), b.GetBox().GetHeight()}
	if !near(got, []float64{0.5, 0.2, 0.4, 0.2}) {
		t.Errorf("box = %v, want it mirrored", got)
	}
}

func TestPreviewBoxMatchesLabelLines(t *testing.T) {
	p := Plan{Classes: []string{"bin"}, Keypoints: 3}
	b := PreviewBox(p, ItemBox{
		X: 0.2, Y: 0.3, W: 0.9, H: 0.1,
		Corners:   []float64{0.2, 0.3, 1.1, 0.3, 1.1, 0.4, 0.2, 0.4},
		Keypoints: []float64{0.5, 0.35, 2, 1.2, 0.35, 2},
	})
	if len(b.GetBox().GetCorners()) != 0 {
		t.Error("corners on a box of a pose export")
	}
	kps := b.GetBox().GetKeypoints()
	if len(kps) != 3 {
		t.Fatalf("got %d keypoints, want the export's 3", len(kps))
	}
	if kps[0].GetVisibility() != krillv1.KeypointVisibility_KEYPOINT_VISIBILITY_VISIBLE || kps[0].GetX() != 0.5 {
		t.Errorf("keypoint 0 = %v", kps[0])
	}
	for _, k := range kps[1:] {
		if k.GetVisibility() != krillv1.KeypointVisibility_KEYPOINT_VISIBILITY_UNSPECIFIED {
			t.Errorf("keypoint outside the frame or missing is labeled: %v", k)
		}
	}

	p = Plan{Classes: []string{"bin"}, Oriented: true}
	b = PreviewBox(p, ItemBox{X: 0.2, Y: 0.3, W: 0.8, H: 0.1, Corners: []float64{0.2, 0.3, 1.1, 0.3, 1.1, 0.4, 0.2, 0.4}})
	if c := b.GetBox().GetCorners(); len(c) != 4 || c[1].GetX() != 1 {
		t.Errorf("corners = %v, want 4 clamped to the frame", c)
	}
}
