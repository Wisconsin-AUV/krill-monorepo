package export

import (
	"errors"
	"fmt"
	"math"

	"google.golang.org/protobuf/proto"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

const maxAugmentedCopies = 10

// DefaultAugmentation keeps Ultralytics' defaults except for mirroring, and
// varies saturation less so classes told apart by color stay apart. Its water
// is our pool's.
func DefaultAugmentation() *krillv1.Augmentation {
	a := &krillv1.Augmentation{
		Translate:   0.1,
		Scale:       0.5,
		HsvH:        0.015,
		HsvS:        0.4,
		HsvV:        0.4,
		Mosaic:      1,
		Aspect:      1.2,
		Underwater:  0.3,
		Shadows:     0.3,
		Noise:       0.2,
		Distractors: 0.2,
	}
	fillWater(a)
	return a
}

const (
	// Past these, a few centimeters of water leave only the veiling light,
	// or d runs past the length of a 50 m pool.
	maxWaterCoefficient = 10
	maxWaterDistance    = 100
	maxWaterFarther     = 10
)

// waterField ties an Augmentation field to its constant in a waterModel.
type waterField struct {
	name     string
	field    func(*krillv1.Augmentation) **float64
	model    func(*waterModel) *float64
	min, max float64
}

var waterFields = []waterField{
	{"water attenuation B", func(a *krillv1.Augmentation) **float64 { return &a.WaterAttenuationB }, func(w *waterModel) *float64 { return &w.attenuation[2] }, 0, maxWaterCoefficient},
	{"water attenuation G", func(a *krillv1.Augmentation) **float64 { return &a.WaterAttenuationG }, func(w *waterModel) *float64 { return &w.attenuation[1] }, 0, maxWaterCoefficient},
	{"water attenuation R", func(a *krillv1.Augmentation) **float64 { return &a.WaterAttenuationR }, func(w *waterModel) *float64 { return &w.attenuation[0] }, 0, maxWaterCoefficient},
	{"water backscatter B", func(a *krillv1.Augmentation) **float64 { return &a.WaterBackscatterB }, func(w *waterModel) *float64 { return &w.backscatter[2] }, 0, maxWaterCoefficient},
	{"water backscatter G", func(a *krillv1.Augmentation) **float64 { return &a.WaterBackscatterG }, func(w *waterModel) *float64 { return &w.backscatter[1] }, 0, maxWaterCoefficient},
	{"water backscatter R", func(a *krillv1.Augmentation) **float64 { return &a.WaterBackscatterR }, func(w *waterModel) *float64 { return &w.backscatter[0] }, 0, maxWaterCoefficient},
	{"water veiling light B", func(a *krillv1.Augmentation) **float64 { return &a.WaterVeilingLightB }, func(w *waterModel) *float64 { return &w.veilingLight[2] }, 0, 1},
	{"water veiling light G", func(a *krillv1.Augmentation) **float64 { return &a.WaterVeilingLightG }, func(w *waterModel) *float64 { return &w.veilingLight[1] }, 0, 1},
	{"water veiling light R", func(a *krillv1.Augmentation) **float64 { return &a.WaterVeilingLightR }, func(w *waterModel) *float64 { return &w.veilingLight[0] }, 0, 1},
	{"water distance min", func(a *krillv1.Augmentation) **float64 { return &a.WaterDistanceMin }, func(w *waterModel) *float64 { return &w.distance[0] }, 0, maxWaterDistance},
	{"water distance max", func(a *krillv1.Augmentation) **float64 { return &a.WaterDistanceMax }, func(w *waterModel) *float64 { return &w.distance[1] }, 0, maxWaterDistance},
	{"water farther max", func(a *krillv1.Augmentation) **float64 { return &a.WaterFartherMax }, func(w *waterModel) *float64 { return &w.farther }, 0, maxWaterFarther},
	{"water by depth", func(a *krillv1.Augmentation) **float64 { return &a.WaterByDepth }, func(w *waterModel) *float64 { return &w.byDepth }, 0, 1},
}

// fillWater sets each water field a leaves unset to our pool's constant.
func fillWater(a *krillv1.Augmentation) {
	for _, f := range waterFields {
		if p := f.field(a); *p == nil {
			v := *f.model(&poolWater)
			*p = &v
		}
	}
}

type augmentLimit struct {
	name     string
	get      func(*krillv1.Augmentation) float32
	min, max float32
}

var augmentLimits = []augmentLimit{
	{"degrees", (*krillv1.Augmentation).GetDegrees, 0, 180},
	{"translate", (*krillv1.Augmentation).GetTranslate, 0, 0.9},
	{"scale", (*krillv1.Augmentation).GetScale, 0, 0.9},
	{"shear", (*krillv1.Augmentation).GetShear, 0, 45},
	// Past 0.001 Ultralytics' perspective warps most objects out of the frame.
	{"perspective", (*krillv1.Augmentation).GetPerspective, 0, 0.001},
	{"hue", (*krillv1.Augmentation).GetHsvH, 0, 1},
	{"saturation", (*krillv1.Augmentation).GetHsvS, 0, 1},
	{"brightness", (*krillv1.Augmentation).GetHsvV, 0, 1},
	{"horizontal flip", (*krillv1.Augmentation).GetFliplr, 0, 1},
	{"vertical flip", (*krillv1.Augmentation).GetFlipud, 0, 1},
	{"mosaic", (*krillv1.Augmentation).GetMosaic, 0, 1},
	{"aspect", (*krillv1.Augmentation).GetAspect, 1, 2},
	{"underwater", (*krillv1.Augmentation).GetUnderwater, 0, 1},
	{"shadows", (*krillv1.Augmentation).GetShadows, 0, 1},
	{"noise", (*krillv1.Augmentation).GetNoise, 0, 1},
	{"distractors", (*krillv1.Augmentation).GetDistractors, 0, 1},
}

// NormalizeAugmentation returns the defaults for an unset augmentation, and
// otherwise a copy with our pool's water wherever it sets none, rejecting
// out-of-range values. An aspect of 0 means no stretch, since the field can't
// be told apart from unset.
func NormalizeAugmentation(in *krillv1.Augmentation) (*krillv1.Augmentation, error) {
	if in == nil {
		return DefaultAugmentation(), nil
	}
	a := proto.Clone(in).(*krillv1.Augmentation)
	if a.GetAspect() == 0 {
		a.Aspect = 1
	}
	fillWater(a)
	for _, l := range augmentLimits {
		v := l.get(a)
		if math.IsNaN(float64(v)) || v < l.min || v > l.max {
			return nil, fmt.Errorf("%s must be between %g and %g", l.name, l.min, l.max)
		}
	}
	for _, f := range waterFields {
		if v := **f.field(a); math.IsNaN(v) || v < f.min || v > f.max {
			return nil, fmt.Errorf("%s must be between %g and %g", f.name, f.min, f.max)
		}
	}
	if a.GetWaterDistanceMin() > a.GetWaterDistanceMax() {
		return nil, errors.New("water distance min must be at most water distance max")
	}
	if f := a.GetWaterFartherMax(); f > 0 && f < 1 {
		return nil, errors.New("water farther max must be 0, for d drawn over its range alone, or at least 1")
	}
	return a, nil
}
