package camera

import (
	"fmt"

	"github.com/wauv/krill/api/internal/db"
)

// SettingsOf reads a profile version's settings.
func SettingsOf(v db.CameraProfileVersion) Settings {
	s := Settings{Rectify: v.Rectify}
	if v.Snell {
		s.Snell = &Snell{N: v.RefractiveIndex, FocalLength: v.WaterFocalLength}
		if v.CenterX.Valid && v.CenterY.Valid {
			s.Snell.Center = &Point{X: v.CenterX.Float64, Y: v.CenterY.Float64}
		}
	}
	return s
}

// Load builds a profile version's correction for frames of the given size
// per eye.
func Load(v db.CameraProfileVersion, width, height int) (*Correction, error) {
	conf, err := ParseConf(v.Conf)
	if err != nil {
		return nil, fmt.Errorf("camera profile %s version %d: %w", v.Serial, v.Version, err)
	}
	rig, err := conf.Rig(width, height)
	if err != nil {
		return nil, fmt.Errorf("camera profile %s version %d: %w", v.Serial, v.Version, err)
	}
	c, err := New(rig, SettingsOf(v))
	if err != nil {
		return nil, fmt.Errorf("camera profile %s version %d: %w", v.Serial, v.Version, err)
	}
	return c, nil
}

// Calibration describes a video's corrected frames, stored beside them at
// storage.CameraKey for whatever needs the geometry: depth, matching along
// rows, focal lengths. It holds everything needed to map points between raw
// and corrected frames without the profile:
//
//	corrected pixel (u, v) → ray r = ((u-cx)/fx, (v-cy)/fy, 1)
//	→ ray in the raw eye's frame e = rotationᵀ·r, normalized to z = 1
//	→ with Snell, bent from water into air: tan θa = tan(asin(n·sin(atan tan θw)))
//	→ raw pixel through raw's lens with OpenCV's distortion model.
//
// Pixels have the origin at the top left pixel's center, as in OpenCV.
type Calibration struct {
	Serial         string `json:"serial"`
	ProfileVersion int32  `json:"profile_version"`
	Resolution     string `json:"resolution"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	// Rectified pairs put a point on the same row in both eyes. The right
	// eye's projection is then [K | (-fx·baseline, 0, 0)] in the left eye's
	// rectified frame, so depth is fx·baseline/disparity.
	Rectified bool           `json:"rectified"`
	BaselineM float64        `json:"baseline_m"`
	Snell     *SnellJSON     `json:"snell"`
	Left      CalibrationEye `json:"left"`
	Right     CalibrationEye `json:"right"`
}

type SnellJSON struct {
	N float64 `json:"n"`
	// The water pinhole's focal length and center before rectification.
	FocalLength float64 `json:"focal_length"`
	CenterX     float64 `json:"center_x"`
	CenterY     float64 `json:"center_y"`
}

type CalibrationEye struct {
	Fx float64 `json:"fx"`
	Fy float64 `json:"fy"`
	Cx float64 `json:"cx"`
	Cy float64 `json:"cy"`
	// Rotation turns a ray in the raw eye's frame into the corrected one's,
	// row-major.
	Rotation [9]float64 `json:"rotation"`
	Raw      LensJSON   `json:"raw"`
}

type LensJSON struct {
	Fx float64 `json:"fx"`
	Fy float64 `json:"fy"`
	Cx float64 `json:"cx"`
	Cy float64 `json:"cy"`
	K1 float64 `json:"k1"`
	K2 float64 `json:"k2"`
	P1 float64 `json:"p1"`
	P2 float64 `json:"p2"`
	K3 float64 `json:"k3"`
}

// Calibration describes c for a video corrected with the given profile
// version.
func (c *Correction) Calibration(serial string, version int32) Calibration {
	out := Calibration{
		Serial: serial, ProfileVersion: version, Resolution: c.Rig.Resolution,
		Width: c.Rig.Width, Height: c.Rig.Height,
		Rectified: c.Settings.Rectify, BaselineM: c.Baseline,
	}
	if s := c.Settings.Snell; s != nil {
		out.Snell = &SnellJSON{N: s.N, FocalLength: c.SnellFocalLength, CenterX: c.SnellCenter.X, CenterY: c.SnellCenter.Y}
	}
	for e, dst := range []*CalibrationEye{&out.Left, &out.Right} {
		m := c.eyes[e]
		*dst = CalibrationEye{Fx: m.out.Fx, Fy: m.out.Fy, Cx: m.out.Cx, Cy: m.out.Cy, Rotation: m.rot, Raw: LensJSON(m.lens)}
	}
	return out
}
