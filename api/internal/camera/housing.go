package camera

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
)

const maxHousingMask = 1 << 20

// A housing mask is drawn on a raw side-by-side frame as the camera records
// it, left eye then right, since the housing sits still relative to the
// sensors whatever the correction does. Any nonzero pixel is covered.

// CheckHousingMask reports whether data is a PNG housing mask the size of a
// side-by-side frame at one of conf's resolutions.
func CheckHousingMask(conf *Conf, data []byte) error {
	if len(data) > maxHousingMask {
		return fmt.Errorf("the housing mask must be at most %d KB", maxHousingMask>>10)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("the housing mask must be a PNG: %w", err)
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	var sizes []string
	for _, r := range resolutions {
		if _, err := conf.rig(r.name, r.width, r.height); err != nil {
			continue
		}
		if w == 2*r.width && h == r.height {
			return nil
		}
		sizes = append(sizes, fmt.Sprintf("%dx%d", 2*r.width, r.height))
	}
	if len(sizes) == 0 {
		return errors.New("the calibration file has no resolution for a housing mask to match")
	}
	return fmt.Errorf("the housing mask is %dx%d, but side-by-side frames the calibration file covers are %v", w, h, sizes)
}

// HousingMasks maps a housing mask into each corrected eye: a corrected pixel
// is covered when the raw pixel it's sampled from is. ok is false when the
// mask is for frames of another size than c's.
func (c *Correction) HousingMasks(data []byte) (left, right *image.Gray, ok bool, err error) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, false, fmt.Errorf("decode housing mask: %w", err)
	}
	w, h := c.Rig.Width, c.Rig.Height
	b := img.Bounds()
	if b.Dx() != 2*w || b.Dy() != h {
		return nil, nil, false, nil
	}
	raw := make([]bool, 2*w*h)
	for y := range h {
		for x := range 2 * w {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			raw[y*2*w+x] = r|g|bl != 0
		}
	}
	out := [2]*image.Gray{image.NewGray(image.Rect(0, 0, w, h)), image.NewGray(image.Rect(0, 0, w, h))}
	for e := range out {
		for y := range h {
			for x := range w {
				rx, ry, ok := c.ToRaw(Eye(e), float64(x), float64(y))
				if !ok {
					continue
				}
				ix, iy := int(math.Round(rx)), int(math.Round(ry))
				if ix < 0 || iy < 0 || ix >= w || iy >= h {
					continue
				}
				if raw[iy*2*w+e*w+ix] {
					out[e].Pix[y*out[e].Stride+x] = 255
				}
			}
		}
	}
	return out[0], out[1], true, nil
}
