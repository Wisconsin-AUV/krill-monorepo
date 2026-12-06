// Package camera holds ZED camera profiles and the correction Krill applies
// to an SVO2 recording's raw frames so they match what the robot sees.
package camera

import (
	"bufio"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Lens is one eye's factory intrinsics at one resolution, in pixels, with
// OpenCV's five-coefficient distortion model.
type Lens struct {
	Fx, Fy, Cx, Cy     float64
	K1, K2, P1, P2, K3 float64
}

// Rig is a stereo pair at one resolution, as the factory measured it in air.
type Rig struct {
	Resolution    string
	Width, Height int
	Left, Right   Lens
	// Rotation (a Rodrigues vector) and Translation (in metres) take a point
	// from the left eye's frame to the right eye's: X_r = R·X_l + T. The right
	// eye sits a baseline to the left eye's right, so T's x is about minus the
	// baseline.
	Rotation, Translation [3]float64
}

// Conf is a ZED calibration file, as Stereolabs serves it per serial at
// calib.stereolabs.com.
type Conf struct {
	sections map[string]map[string]string
}

// The resolutions a ZED records at, named as the calibration file's sections
// are. Each eye is this size.
var resolutions = []struct {
	name          string
	width, height int
}{
	{"2K", 2208, 1242},
	{"FHD1200", 1920, 1200},
	{"FHD", 1920, 1080},
	{"HD1200", 1920, 1200},
	{"HD1080", 1920, 1080},
	{"HD", 1280, 720},
	{"SVGA", 960, 600},
	{"VGA", 672, 376},
}

// ParseConf reads a calibration file, requiring at least one resolution with
// both eyes and the stereo extrinsics for it.
func ParseConf(text string) (*Conf, error) {
	c := &Conf{sections: map[string]map[string]string{}}
	var cur map[string]string
	sc := bufio.NewScanner(strings.NewReader(text))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: unclosed section header", n)
			}
			name := strings.ToUpper(strings.TrimSpace(line[1 : len(line)-1]))
			cur = map[string]string{}
			c.sections[name] = cur
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || cur == nil {
			return nil, fmt.Errorf("line %d: expected key=value inside a section", n)
		}
		cur[strings.ToUpper(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(c.Resolutions()) == 0 {
		return nil, fmt.Errorf("no resolution has LEFT_CAM_, RIGHT_CAM_, and STEREO values")
	}
	return c, nil
}

// Resolutions lists the resolutions the file calibrates both eyes and the
// stereo pair at.
func (c *Conf) Resolutions() []string {
	var out []string
	for _, r := range resolutions {
		if _, err := c.rig(r.name, r.width, r.height); err == nil {
			out = append(out, r.name)
		}
	}
	return out
}

// Rig returns the calibration for eyes of the given size.
func (c *Conf) Rig(width, height int) (*Rig, error) {
	var tried []string
	for _, r := range resolutions {
		if r.width != width || r.height != height {
			continue
		}
		rig, err := c.rig(r.name, r.width, r.height)
		if err == nil {
			return rig, nil
		}
		tried = append(tried, r.name)
	}
	if len(tried) == 0 {
		return nil, fmt.Errorf("no ZED resolution is %dx%d per eye", width, height)
	}
	return nil, fmt.Errorf("the calibration file has no %s calibration, which %dx%d frames need", strings.Join(tried, " or "), width, height)
}

func (c *Conf) rig(name string, width, height int) (*Rig, error) {
	left, err := c.lens("LEFT_CAM_" + name)
	if err != nil {
		return nil, err
	}
	right, err := c.lens("RIGHT_CAM_" + name)
	if err != nil {
		return nil, err
	}
	st, ok := c.sections["STEREO"]
	if !ok {
		return nil, fmt.Errorf("no STEREO section")
	}
	// Older files suffix the translation with the resolution too.
	get := func(keys ...string) (float64, error) {
		for _, k := range keys {
			if v, ok := st[k]; ok {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return 0, fmt.Errorf("STEREO %s: %q is not a number", k, v)
				}
				return f, nil
			}
		}
		return 0, fmt.Errorf("STEREO has no %s", keys[0])
	}
	var vals [6]float64
	for i, keys := range [][]string{
		{"BASELINE"},
		{"TY_" + name, "TY"},
		{"TZ_" + name, "TZ"},
		{"RX_" + name},
		{"CV_" + name},
		{"RZ_" + name},
	} {
		if vals[i], err = get(keys...); err != nil {
			return nil, err
		}
	}
	if vals[0] <= 0 {
		return nil, fmt.Errorf("STEREO Baseline must be positive")
	}
	return &Rig{
		Resolution: name, Width: width, Height: height, Left: left, Right: right,
		// The file gives the baseline as a positive distance in millimetres.
		Translation: [3]float64{-vals[0] / 1000, vals[1] / 1000, vals[2] / 1000},
		Rotation:    [3]float64{vals[3], vals[4], vals[5]},
	}, nil
}

func (c *Conf) lens(section string) (Lens, error) {
	s, ok := c.sections[section]
	if !ok {
		return Lens{}, fmt.Errorf("no %s section", section)
	}
	var vals [9]float64
	for i, k := range []string{"FX", "FY", "CX", "CY", "K1", "K2", "P1", "P2", "K3"} {
		v, ok := s[k]
		if !ok {
			return Lens{}, fmt.Errorf("%s has no %s", section, strings.ToLower(k))
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return Lens{}, fmt.Errorf("%s %s: %q is not a number", section, strings.ToLower(k), v)
		}
		vals[i] = f
	}
	if vals[0] <= 0 || vals[1] <= 0 {
		return Lens{}, fmt.Errorf("%s focal lengths must be positive", section)
	}
	return Lens{
		Fx: vals[0], Fy: vals[1], Cx: vals[2], Cy: vals[3],
		K1: vals[4], K2: vals[5], P1: vals[6], P2: vals[7], K3: vals[8],
	}, nil
}
