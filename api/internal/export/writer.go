package export

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"image"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

// Manifest is written next to the dataset so a trained model can be traced
// back to the exact frames and settings that produced it.
type Manifest struct {
	Name       string          `json:"name"`
	Task       string          `json:"task"`
	CreatedAt  time.Time       `json:"created_at"`
	Version    string          `json:"krill_version"`
	Options    json.RawMessage `json:"options"`
	Stats      json.RawMessage `json:"stats"`
	Classes    []string        `json:"classes"`
	TrainFiles []string        `json:"train"`
	ValFiles   []string        `json:"val"`
	TestFiles  []string        `json:"test,omitempty"`
	TestVideos []int64         `json:"test_videos,omitempty"`
	// ClassSizes, in meters with 0 unknown, and the focal lengths of each
	// video's frames as a share of their width tell training how far away
	// objects are, as they do for augmented copies.
	ClassSizes   []float64         `json:"class_sizes,omitempty"`
	FocalLengths map[int64]float64 `json:"focal_lengths,omitempty"`
	// Depth is set when train images may have their depth beside them, at
	// depth/train/{name}.png, as 8-bit codes for the underwater augmentation
	// (depthCode) with invalid depth already filled in.
	Depth bool `json:"depth,omitempty"`
}

// jpegQuality is what augmented copies are encoded at.
const jpegQuality = 90

func itemName(it Item) string {
	if it.Right {
		return fmt.Sprintf("v%d_f%06d_r", it.Frame.VideoID, it.Frame.Idx)
	}
	return fmt.Sprintf("v%d_f%06d", it.Frame.VideoID, it.Frame.Idx)
}

func itemKey(it Item) string {
	if it.Right {
		return storage.RightFrameKey(it.Frame.VideoID, it.Frame.Idx)
	}
	return storage.FrameKey(it.Frame.VideoID, it.Frame.Idx)
}

func isTrain(it Item) bool {
	return it.Split != splitVal && it.Split != splitTest
}

func labelLines(boxes []ItemBox, oriented bool, keypoints int) string {
	var b strings.Builder
	for _, box := range boxes {
		if keypoints > 0 {
			cx := clamp01(box.X + box.W/2)
			cy := clamp01(box.Y + box.H/2)
			fmt.Fprintf(&b, "%d %.6f %.6f %.6f %.6f", box.Class, cx, cy, clamp01(box.W), clamp01(box.H))
			for i := range keypoints {
				x, y, v := 0.0, 0.0, 0
				if k := box.Keypoints; 3*i+2 < len(k) && k[3*i+2] != 0 && inFrame(k[3*i], k[3*i+1]) {
					x, y, v = k[3*i], k[3*i+1], int(k[3*i+2])
				}
				fmt.Fprintf(&b, " %.6f %.6f %d", x, y, v)
			}
			b.WriteByte('\n')
			continue
		}
		if oriented {
			c := box.Corners
			if len(c) != 8 {
				c = []float64{box.X, box.Y, box.X + box.W, box.Y, box.X + box.W, box.Y + box.H, box.X, box.Y + box.H}
			}
			fmt.Fprintf(&b, "%d", box.Class)
			for _, v := range c {
				fmt.Fprintf(&b, " %.6f", clamp01(v))
			}
			b.WriteByte('\n')
			continue
		}
		cx := clamp01(box.X + box.W/2)
		cy := clamp01(box.Y + box.H/2)
		fmt.Fprintf(&b, "%d %.6f %.6f %.6f %.6f\n", box.Class, cx, cy, clamp01(box.W), clamp01(box.H))
	}
	return b.String()
}

func clamp01(v float64) float64 {
	return min(max(v, 0), 1)
}

func inFrame(x, y float64) bool {
	return x >= 0 && x <= 1 && y >= 0 && y <= 1
}

func dataYAML(classes []string, test bool, flipIdx []int) string {
	var b strings.Builder
	b.WriteString("path: .\ntrain: images/train\nval: images/val\n")
	if test {
		b.WriteString("test: images/test\n")
	}
	if len(flipIdx) > 0 {
		idx := make([]string, len(flipIdx))
		for i, j := range flipIdx {
			idx[i] = strconv.Itoa(j)
		}
		fmt.Fprintf(&b, "kpt_shape: [%d, 3]\nflip_idx: [%s]\n", len(flipIdx), strings.Join(idx, ", "))
	}
	fmt.Fprintf(&b, "nc: %d\nnames:\n", len(classes))
	for i, c := range classes {
		fmt.Fprintf(&b, "  %d: %s\n", i, c)
	}
	return b.String()
}

// Write streams the dataset as a zip in the Ultralytics layout:
// images/{train,val,test}/*.jpg, labels/{train,val,test}/*.txt, data.yaml, and
// manifest.json. Each train image is followed by its augmented copies, and
// for a plan with Depth, by depth/train/*.png where it has depth.
func Write(ctx context.Context, w io.Writer, p Plan, m Manifest, open Opener, onProgress func(done, total int)) error {
	zw := zip.NewWriter(w)
	create := func(name string, method uint16) (io.Writer, error) {
		return zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: m.CreatedAt})
	}
	add := func(split, name string, jpg []byte, boxes []ItemBox) error {
		// JPEGs are already compressed, so store them as-is.
		img, err := create(fmt.Sprintf("images/%s/%s.jpg", split, name), zip.Store)
		if err != nil {
			return fmt.Errorf("add image %s: %w", name, err)
		}
		if _, err := img.Write(jpg); err != nil {
			return fmt.Errorf("write image %s: %w", name, err)
		}
		lbl, err := create(fmt.Sprintf("labels/%s/%s.txt", split, name), zip.Deflate)
		if err != nil {
			return fmt.Errorf("add labels %s: %w", name, err)
		}
		if _, err := io.WriteString(lbl, labelLines(boxes, p.Oriented, p.Keypoints)); err != nil {
			return fmt.Errorf("write labels %s: %w", name, err)
		}
		return nil
	}

	focal, err := focalLengths(ctx, p.Videos, open)
	if err != nil {
		return err
	}
	var infos map[int64]depth.Info
	if p.Depth || p.Copies > 0 && HazeByDepth(p.Augmentation) {
		if infos, err = depthInfos(ctx, p.Videos, open); err != nil {
			return err
		}
	}
	total := len(p.Items)
	var aug *augmenter
	if p.Copies > 0 {
		aug = newAugmenter(ctx, p, manifestRand(m), open, focal)
		for _, it := range p.Items {
			if isTrain(it) {
				total += p.Copies
			}
		}
	}
	done := 0
	for _, it := range p.Items {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := itemName(it)
		switch it.Split {
		case splitVal:
			m.ValFiles = append(m.ValFiles, name)
		case splitTest:
			m.TestFiles = append(m.TestFiles, name)
			if !slices.Contains(m.TestVideos, it.Frame.VideoID) {
				m.TestVideos = append(m.TestVideos, it.Frame.VideoID)
			}
		default:
			m.TrainFiles = append(m.TrainFiles, name)
		}

		jpg, err := readFrame(ctx, open, it)
		if err != nil {
			return err
		}
		if err := add(it.Split, name, jpg, it.Boxes); err != nil {
			return err
		}
		done++
		onProgress(done, total)

		if !isTrain(it) {
			continue
		}
		codes, err := readHazeDepth(ctx, open, infos, it)
		if err != nil {
			return err
		}
		if p.Depth && codes != nil {
			png, err := codes.shrunk(maxZipDepthSide).png()
			if err != nil {
				return err
			}
			dst, err := create(fmt.Sprintf("depth/%s/%s.png", it.Split, name), zip.Store)
			if err != nil {
				return fmt.Errorf("add depth %s: %w", name, err)
			}
			if _, err := dst.Write(png); err != nil {
				return fmt.Errorf("write depth %s: %w", name, err)
			}
		}
		if aug == nil {
			continue
		}
		copies, err := aug.copies(jpg, it, codes)
		if err != nil {
			return fmt.Errorf("augment image %s: %w", name, err)
		}
		for k, c := range copies {
			cname := fmt.Sprintf("%s_a%d", name, k+1)
			m.TrainFiles = append(m.TrainFiles, cname)
			if err := add(it.Split, cname, c.jpg, c.boxes); err != nil {
				return err
			}
			done++
			onProgress(done, total)
		}
	}

	yaml, err := create("data.yaml", zip.Deflate)
	if err != nil {
		return fmt.Errorf("add data.yaml: %w", err)
	}
	if _, err := io.WriteString(yaml, dataYAML(p.Classes, len(m.TestFiles) > 0, p.FlipIdx)); err != nil {
		return fmt.Errorf("write data.yaml: %w", err)
	}

	m.Classes, m.ClassSizes, m.FocalLengths, m.Depth = p.Classes, p.ClassSizes, focal, p.Depth
	switch {
	case p.Keypoints > 0:
		m.Task = "pose"
	case p.Oriented:
		m.Task = "obb"
	default:
		m.Task = "detect"
	}
	manifest, err := create("manifest.json", zip.Deflate)
	if err != nil {
		return fmt.Errorf("add manifest: %w", err)
	}
	enc := json.NewEncoder(manifest)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("finish zip: %w", err)
	}
	return nil
}

func readFrame(ctx context.Context, open Opener, it Item) ([]byte, error) {
	src, err := open(ctx, itemKey(it))
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	jpg, err := io.ReadAll(src)
	if err != nil {
		return nil, fmt.Errorf("read image %s: %w", itemName(it), err)
	}
	return jpg, nil
}

type augmented struct {
	jpg   []byte
	boxes []ItemBox
}

// augmenter makes the augmented copies of train images.
type augmenter struct {
	rng      *rand.Rand
	opts     *krillv1.Augmentation
	n        int
	oriented bool
	flipIdx  []int
	pick     func(*rand.Rand) *image.RGBA
	sizes    []float64
	// focal is each video's focal length as a share of its frames' width.
	focal map[int64]float64
}

// maxAugmentWorkers bounds how many copies are made at once, each holding a
// few decoded frames.
const maxAugmentWorkers = 4

// manifestRand is seeded by the export's name and creation time.
func manifestRand(m Manifest) *rand.Rand {
	h := fnv.New64a()
	_, _ = io.WriteString(h, m.Name)
	return rand.New(rand.NewPCG(h.Sum64(), uint64(m.CreatedAt.UnixNano()))) //nolint:gosec // variety, not secrecy
}

func newAugmenter(ctx context.Context, p Plan, rng *rand.Rand, open Opener, focal map[int64]float64) *augmenter {
	a := &augmenter{
		rng:      rng,
		opts:     p.Augmentation,
		n:        p.Copies,
		oriented: p.Oriented,
		flipIdx:  p.FlipIdx,
		sizes:    p.ClassSizes,
		focal:    focal,
	}
	if len(p.Distractors) > 0 && p.Augmentation.GetDistractors() > 0 {
		a.pick = newDistractorLibrary(ctx, p.Distractors, open).pick
	}
	return a
}

// fork returns a generator for one copy, drawn from a's in order so copies
// made at once still follow from the seed.
func (a *augmenter) fork() *rand.Rand {
	return rand.New(rand.NewPCG(a.rng.Uint64(), a.rng.Uint64())) //nolint:gosec // variety, not secrecy
}

func decodeFrame(jpg []byte) (*image.RGBA, error) {
	src, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return toRGBA(src), nil
}

// copies are a's augmented copies of the item's frame, jpg, whose depth is
// codes, nil when unknown.
func (a *augmenter) copies(jpg []byte, it Item, codes *depthCodes) ([]augmented, error) {
	base, err := decodeFrame(jpg)
	if err != nil {
		return nil, err
	}
	out := make([]augmented, a.n)
	var g errgroup.Group
	g.SetLimit(min(runtime.GOMAXPROCS(0), maxAugmentWorkers))
	for k := range out {
		r := a.fork()
		g.Go(func() error {
			var err error
			out[k], err = a.augment(base, it, codes, r)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// apply varies a copy of base, it's decoded frame, leaving base as it is.
// codes are the frame's depth, nil when unknown.
func (a *augmenter) apply(base *image.RGBA, it Item, codes *depthCodes, r *rand.Rand) (*image.RGBA, []ItemBox) {
	img := &image.RGBA{Pix: slices.Clone(base.Pix), Stride: base.Stride, Rect: base.Rect}
	sight := Sight{Sizes: a.sizes, Focal: a.focal[it.Frame.VideoID], Depth: codes}
	return Augment(img, it.Boxes, sight, a.oriented, a.flipIdx, a.opts, r, a.pick)
}

func (a *augmenter) augment(base *image.RGBA, it Item, codes *depthCodes, r *rand.Rand) (augmented, error) {
	img, bs := a.apply(base, it, codes, r)
	jpg, err := encodeJPEG(img)
	if err != nil {
		return augmented{}, err
	}
	return augmented{jpg: jpg, boxes: bs}, nil
}

func encodeJPEG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return buf.Bytes(), nil
}
