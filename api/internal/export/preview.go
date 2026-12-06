package export

import (
	"context"
	"math"
	"math/rand/v2"
	"runtime"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/sync/errgroup"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
)

// MaxPreviewFrames bounds how many frames one augmentation preview makes,
// since each is sent back whole.
const MaxPreviewFrames = 12

// previewSide is the long side preview frames are shrunk to once augmented.
// Full-size GoPro frames would make a preview tens of megabytes, sent as
// base64, to show at a few hundred pixels.
const previewSide = 1280

// Sample is one train frame augmented as an export's copy of it would be.
type Sample struct {
	Item Item
	// JPEG is shrunk to previewSide.
	JPEG  []byte
	Boxes []ItemBox
}

// Preview augments up to n train frames of p the way Write makes their
// augmented copies, with p.Augmentation and p.Distractors. It takes the
// frames in keep that are still in train first, then random ones, those
// with boxes before negatives.
func Preview(ctx context.Context, p Plan, keep []int64, n int, open Opener, r *rand.Rand) ([]Sample, error) {
	items := pickTrain(p.Items, keep, n, r)
	focal, err := focalLengths(ctx, p.Videos, open)
	if err != nil {
		return nil, err
	}
	var infos map[int64]depth.Info
	if HazeByDepth(p.Augmentation) {
		if infos, err = depthInfos(ctx, p.Videos, open); err != nil {
			return nil, err
		}
	}
	aug := newAugmenter(ctx, p, r, open, focal)
	out := make([]Sample, len(items))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), maxAugmentWorkers))
	for i, it := range items {
		fr := aug.fork()
		g.Go(func() error {
			jpg, err := readFrame(gctx, open, it)
			if err != nil {
				return err
			}
			base, err := decodeFrame(jpg)
			if err != nil {
				return err
			}
			codes, err := readHazeDepth(gctx, open, infos, it)
			if err != nil {
				return err
			}
			img, boxes := aug.apply(base, it, codes, fr)
			w, h := img.Rect.Dx(), img.Rect.Dy()
			if k := previewSide / float64(max(w, h)); k < 1 {
				img = resize(img, max(1, int(math.Round(float64(w)*k))), max(1, int(math.Round(float64(h)*k))), xdraw.BiLinear)
			}
			jpg, err = encodeJPEG(img)
			if err != nil {
				return err
			}
			out[i] = Sample{Item: it, JPEG: jpg, Boxes: boxes}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func pickTrain(items []Item, keep []int64, n int, r *rand.Rand) []Item {
	train := map[int64]Item{}
	for _, it := range items {
		if isTrain(it) {
			train[it.Frame.ID] = it
		}
	}
	out := make([]Item, 0, min(n, len(train)))
	taken := map[int64]bool{}
	for _, id := range keep {
		if it, ok := train[id]; ok && !taken[id] && len(out) < n {
			out = append(out, it)
			taken[id] = true
		}
	}
	var boxed, empty []Item
	for _, it := range items {
		switch {
		case !isTrain(it) || taken[it.Frame.ID]:
		case len(it.Boxes) > 0:
			boxed = append(boxed, it)
		default:
			empty = append(empty, it)
		}
	}
	for _, pool := range [][]Item{boxed, empty} {
		r.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
		out = append(out, pool[:min(len(pool), n-len(out))]...)
	}
	return out
}

// PreviewBox is b as the export's label file gives it: corners only for an
// oriented export, and keypoints outside the frame unlabeled.
func PreviewBox(p Plan, b ItemBox) *krillv1.AugmentedBox {
	box := &krillv1.Box{X: clamp01(b.X), Y: clamp01(b.Y), Width: clamp01(b.W), Height: clamp01(b.H)}
	if p.Oriented && len(b.Corners) == 8 {
		for k := range 4 {
			box.Corners = append(box.Corners, &krillv1.Point{X: clamp01(b.Corners[2*k]), Y: clamp01(b.Corners[2*k+1])})
		}
	}
	if p.Keypoints > 0 {
		box.Keypoints = make([]*krillv1.Keypoint, p.Keypoints)
		for i := range box.Keypoints {
			kp := &krillv1.Keypoint{}
			if k := b.Keypoints; 3*i+2 < len(k) && k[3*i+2] != 0 && inFrame(k[3*i], k[3*i+1]) {
				kp.X, kp.Y, kp.Visibility = k[3*i], k[3*i+1], krillv1.KeypointVisibility(int32(k[3*i+2]))
			}
			box.Keypoints[i] = kp
		}
	}
	out := &krillv1.AugmentedBox{Box: box}
	if b.Class < len(p.Classes) {
		out.ClassName = p.Classes[b.Class]
	}
	if b.Class < len(p.ClassColors) {
		out.Color = p.ClassColors[b.Class]
	}
	return out
}
