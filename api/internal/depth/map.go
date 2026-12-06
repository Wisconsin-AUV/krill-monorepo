package depth

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"slices"

	"github.com/wauv/krill/api/internal/storage"
)

// Map is one frame's stored depth.
type Map struct {
	Width, Height int
	// Depth pixels per frame pixel.
	Scale float64
	// Row-major millimetres, 0 where invalid.
	MM []uint16
	// Row-major Invalid* bits, 0 where valid. Without a stored mask it only
	// marks pixels with no depth, as InvalidNoMatch.
	Invalid []uint8
}

// Decode reads a frame's depth PNG, and its mask PNG when mask isn't nil.
func Decode(depth, mask io.Reader, scale float64) (*Map, error) {
	img, err := png.Decode(depth)
	if err != nil {
		return nil, fmt.Errorf("decode depth: %w", err)
	}
	g, ok := img.(*image.Gray16)
	if !ok {
		return nil, errors.New("depth is not a 16-bit grayscale PNG")
	}
	b := g.Bounds()
	m := &Map{Width: b.Dx(), Height: b.Dy(), Scale: scale, MM: make([]uint16, b.Dx()*b.Dy()), Invalid: make([]uint8, b.Dx()*b.Dy())}
	for y := range m.Height {
		row := g.Pix[y*g.Stride:]
		for x := range m.Width {
			v := uint16(row[2*x])<<8 | uint16(row[2*x+1])
			m.MM[y*m.Width+x] = v
			if v == 0 {
				m.Invalid[y*m.Width+x] = InvalidNoMatch
			}
		}
	}
	if mask == nil {
		return m, nil
	}
	img, err = png.Decode(mask)
	if err != nil {
		return nil, fmt.Errorf("decode depth mask: %w", err)
	}
	k, ok := img.(*image.Gray)
	if !ok || k.Bounds().Dx() != m.Width || k.Bounds().Dy() != m.Height {
		return nil, errors.New("depth mask is not an 8-bit grayscale PNG the depth's size")
	}
	for y := range m.Height {
		copy(m.Invalid[y*m.Width:(y+1)*m.Width], k.Pix[y*k.Stride:])
	}
	return m, nil
}

// Read loads a frame's depth and mask from storage, with the scale from the
// video's Info.
func Read(ctx context.Context, store *storage.Store, videoID int64, idx int32, scale float64) (*Map, error) {
	d, err := store.Get(ctx, storage.DepthKey(videoID, idx))
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	k, err := store.Get(ctx, storage.DepthMaskKey(videoID, idx))
	if err != nil {
		return nil, err
	}
	defer func() { _ = k.Close() }()
	return Decode(d, k, scale)
}

// At is the depth in metres under frame pixel (x, y), and whether it's valid.
func (m *Map) At(x, y float64) (float64, bool) {
	i, j := int(x*m.Scale), int(y*m.Scale)
	if x < 0 || y < 0 || i >= m.Width || j >= m.Height {
		return 0, false
	}
	k := j*m.Width + i
	if m.Invalid[k] != 0 || m.MM[k] == 0 {
		return 0, false
	}
	return float64(m.MM[k]) / 1000, true
}

// Valid is the valid depths in millimetres inside a box in frame pixels,
// sorted, and how many depth pixels the box covers.
func (m *Map) Valid(x, y, w, h float64) ([]uint16, int) {
	x0, y0 := max(int(x*m.Scale), 0), max(int(y*m.Scale), 0)
	x1, y1 := min(int((x+w)*m.Scale+0.999), m.Width), min(int((y+h)*m.Scale+0.999), m.Height)
	var vals []uint16
	for j := y0; j < y1; j++ {
		for i := x0; i < x1; i++ {
			k := j*m.Width + i
			if m.Invalid[k] == 0 && m.MM[k] != 0 {
				vals = append(vals, m.MM[k])
			}
		}
	}
	slices.Sort(vals)
	return vals, max(x1-x0, 0) * max(y1-y0, 0)
}

// Median is the median valid depth in metres inside a box in frame pixels,
// and how many depth pixels it's over. It's 0, 0 when none is valid.
func (m *Map) Median(x, y, w, h float64) (float64, int) {
	vals, _ := m.Valid(x, y, w, h)
	if len(vals) == 0 {
		return 0, 0
	}
	n := len(vals)
	if n%2 == 1 {
		return float64(vals[n/2]) / 1000, n
	}
	return (float64(vals[n/2-1]) + float64(vals[n/2])) / 2000, n
}
