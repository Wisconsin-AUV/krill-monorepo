package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/storage"
)

// Water by depth reads distance as one byte per pixel: code q from 1 to 255
// is 2^((q-depthCodeOne)/depthCodeOctave) meters, 0.25 m to 61 m in steps of
// 2.2%, finer than stereo resolves at any range. The water for each code is
// then one table, as throughWater's for the whole frame. The worker's
// augment.py reads the same codes.
const (
	depthCodeOne    = 65
	depthCodeOctave = 32
)

func depthCode(z float64) uint8 {
	return uint8(min(max(math.Round(depthCodeOctave*math.Log2(z))+depthCodeOne, 1), 255))
}

func codeMeters(q uint8) float64 {
	return math.Exp2(float64(int(q)-depthCodeOne) / depthCodeOctave)
}

// depthCodes are a frame's distances as codes, row-major, with no gaps. They
// cover the whole frame at any resolution: frame pixel (x, y) of a w by h
// frame reads code (x·Width/w, y·Height/h), rounded down, so they follow the
// frame through a stretch.
type depthCodes struct {
	Width, Height int
	Q             []uint8
}

const (
	// minDepthShare is how much of a frame's depth must be valid for water
	// by depth. Below it the fill would be guessing most of the frame, and
	// one d for the whole frame is no worse.
	minDepthShare = 0.1
	// minIslandShare is the smallest share of the frame a group of valid
	// depth pixels must cover to be kept.
	minIslandShare = 0.001
	// maxZipDepthSide is the longest side of the depth written beside a
	// training image. Training shrinks images to 640 on their long side by
	// default, so finer depth would be lost there.
	maxZipDepthSide = 512
)

// hazeDepth is m's valid depth as codes, with the invalid pixels filled from
// the valid ones around them, or nil when too little of it is valid. The
// stereo filter leaves streaks across water and the surface, the strip the
// right eye never sees, and holes on smooth surfaces invalid. Filling those
// with anything not drawn from their surroundings, such as one far distance
// for all, would put fog in the streaks' shapes.
func hazeDepth(m *depth.Map) *depthCodes {
	n := m.Width * m.Height
	if n == 0 {
		return nil
	}
	v := make([]float32, n)
	w := make([]float32, n)
	valid := 0
	for i := range n {
		if m.Invalid[i] == 0 && m.MM[i] != 0 {
			v[i], w[i] = float32(depthCode(float64(m.MM[i])/1000)), 1
			valid++
		}
	}
	valid -= dropIslands(w, m.Width, m.Height, int(minIslandShare*float64(n)))
	if float64(valid) < minDepthShare*float64(n) {
		return nil
	}
	pushPull(v, w, m.Width, m.Height)
	c := &depthCodes{Width: m.Width, Height: m.Height, Q: make([]uint8, n)}
	for i, x := range v {
		c.Q[i] = uint8(min(max(math.Round(float64(x)), 1), 255))
	}
	return c
}

// dropIslands unmarks the 4-connected groups of known pixels in w smaller
// than least, and returns how many pixels it unmarked. On rippled surfaces
// and bubbles the confidence cut leaves specks of wrong depth amid the
// invalid streaks, and with nothing else known around them the fill would
// spread each into a blob of fog.
func dropIslands(w []float32, width, height, least int) int {
	seen := make([]bool, len(w))
	var group, stack []int
	dropped := 0
	for start := range w {
		if w[start] == 0 || seen[start] {
			continue
		}
		group, stack = group[:0], append(stack[:0], start)
		seen[start] = true
		for len(stack) > 0 {
			k := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			group = append(group, k)
			x, y := k%width, k/width
			for _, n := range [4][3]int{{x - 1, y, k - 1}, {x + 1, y, k + 1}, {x, y - 1, k - width}, {x, y + 1, k + width}} {
				if n[0] >= 0 && n[0] < width && n[1] >= 0 && n[1] < height && w[n[2]] != 0 && !seen[n[2]] {
					seen[n[2]] = true
					stack = append(stack, n[2])
				}
			}
		}
		if len(group) < least {
			for _, k := range group {
				w[k] = 0
			}
			dropped += len(group)
		}
	}
	return dropped
}

// pushPull fills the pixels of v whose weight w is under 1 by push-pull:
// each coarser level averages the known pixels under it, and each pixel is
// then blended with the coarser level's value, bilinearly, by how little of
// it is known. A hole's fill so runs smoothly between the depths around it,
// at the hole's own scale, and a known pixel keeps its value.
func pushPull(v, w []float32, width, height int) {
	if width <= 1 && height <= 1 {
		return
	}
	cw, ch := (width+1)/2, (height+1)/2
	cv, cwt := make([]float32, cw*ch), make([]float32, cw*ch)
	for y := range ch {
		for x := range cw {
			var sv, sw float32
			for j := 2 * y; j < min(2*y+2, height); j++ {
				for i := 2 * x; i < min(2*x+2, width); i++ {
					sv += w[j*width+i] * v[j*width+i]
					sw += w[j*width+i]
				}
			}
			if sw > 0 {
				cv[y*cw+x], cwt[y*cw+x] = sv/sw, min(sw, 1)
			}
		}
	}
	pushPull(cv, cwt, cw, ch)
	for y := range height {
		fy := min(max((float32(y)+0.5)/2-0.5, 0), float32(ch-1))
		y0 := int(fy)
		y1 := min(y0+1, ch-1)
		ay := fy - float32(y0)
		for x := range width {
			k := y*width + x
			if w[k] >= 1 {
				continue
			}
			fx := min(max((float32(x)+0.5)/2-0.5, 0), float32(cw-1))
			x0 := int(fx)
			x1 := min(x0+1, cw-1)
			ax := fx - float32(x0)
			up := (cv[y0*cw+x0]*(1-ax)+cv[y0*cw+x1]*ax)*(1-ay) + (cv[y1*cw+x0]*(1-ax)+cv[y1*cw+x1]*ax)*ay
			v[k] = w[k]*v[k] + (1-w[k])*up
			w[k] = 1
		}
	}
}

// shrunk halves c until its long side is at most side, averaging codes.
func (c *depthCodes) shrunk(side int) *depthCodes {
	for max(c.Width, c.Height) > side {
		w, h := (c.Width+1)/2, (c.Height+1)/2
		out := &depthCodes{Width: w, Height: h, Q: make([]uint8, w*h)}
		for y := range h {
			for x := range w {
				sum, n := 0, 0
				for j := 2 * y; j < min(2*y+2, c.Height); j++ {
					for i := 2 * x; i < min(2*x+2, c.Width); i++ {
						sum += int(c.Q[j*c.Width+i])
						n++
					}
				}
				out.Q[y*w+x] = uint8((2*sum + n) / (2 * n)) //nolint:gosec // a mean of bytes
			}
		}
		c = out
	}
	return c
}

// png encodes c as an 8-bit grayscale PNG.
func (c *depthCodes) png() ([]byte, error) {
	img := &image.Gray{Pix: c.Q, Stride: c.Width, Rect: image.Rect(0, 0, c.Width, c.Height)}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode depth: %w", err)
	}
	return buf.Bytes(), nil
}

// throughWaterByDepth shows each pixel of img as if its scene point were k/s
// times as far, s being the zoom of the warp after the water: d =
// k·z/s - z for its own distance z, kept within the d range. This is
// sizedDepth for every pixel instead of the nearest object alone, so the
// water grows with each pixel's distance rather than being the same in
// front of near and far.
func throughWaterByDepth(img *image.RGBA, c *depthCodes, k, s float64, w waterModel) {
	width, height := img.Rect.Dx(), img.Rect.Dy()
	var luts [256]*[3][256]uint8
	byDepth := map[float64]*[3][256]uint8{}
	cols := make([]int, width)
	for x := range cols {
		cols[x] = x * c.Width / width
	}
	for y := range height {
		codes := c.Q[y*c.Height/height*c.Width:]
		row := img.Pix[y*img.Stride : y*img.Stride+width*4]
		for x := range width {
			q := codes[cols[x]]
			lut := luts[q]
			if lut == nil {
				d := w.sizedDepth(codeMeters(q), k, s)
				if lut = byDepth[d]; lut == nil {
					lut = waterLUT(d, w)
					byDepth[d] = lut
				}
				luts[q] = lut
			}
			i := x * 4
			row[i] = lut[0][row[i]]
			row[i+1] = lut[1][row[i+1]]
			row[i+2] = lut[2][row[i+2]]
		}
	}
}

// HazeByDepth reports whether a gives images with depth their water by
// depth, so a training dataset should carry depth beside its images.
func HazeByDepth(a *krillv1.Augmentation) bool {
	w := waterOf(a)
	return a.GetUnderwater() > 0 && w.farther > 0 && w.byDepth > 0
}

// depthInfos are the stored depth's descriptions of those videos that have
// depth for every frame.
func depthInfos(ctx context.Context, videos []Video, open Opener) (map[int64]depth.Info, error) {
	out := map[int64]depth.Info{}
	for _, v := range videos {
		src, err := open(ctx, storage.DepthInfoKey(v.ID))
		if storage.NotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var info depth.Info
		err = json.NewDecoder(src).Decode(&info)
		_ = src.Close()
		if storage.NotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read video %d's depth info: %w", v.ID, err)
		}
		out[v.ID] = info
	}
	return out, nil
}

// readHazeDepth is the item's frame's depth for water by depth, or nil when
// its video has none, too little of it is valid, or the item is a right eye,
// which the left eye's depth doesn't line up with.
func readHazeDepth(ctx context.Context, open Opener, infos map[int64]depth.Info, it Item) (*depthCodes, error) {
	info, ok := infos[it.Frame.VideoID]
	if !ok || it.Right {
		return nil, nil
	}
	d, err := open(ctx, storage.DepthKey(it.Frame.VideoID, it.Frame.Idx))
	if storage.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	k, err := open(ctx, storage.DepthMaskKey(it.Frame.VideoID, it.Frame.Idx))
	if storage.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = k.Close() }()
	m, err := depth.Decode(d, k, info.Scale)
	if err != nil {
		return nil, fmt.Errorf("depth of %s: %w", itemName(it), err)
	}
	return hazeDepth(m), nil
}
