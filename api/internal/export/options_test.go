package export

import (
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

func TestNormalizeAugmentation(t *testing.T) {
	edges := &krillv1.Augmentation{Degrees: 180, Translate: 0.9, Scale: 0.9, Shear: 45, Perspective: 0.001, HsvH: 1, Fliplr: 1, Aspect: 2, Distractors: 1}
	if _, err := NormalizeAugmentation(edges); err != nil {
		t.Fatalf("limits themselves: %v", err)
	}
	unset, err := NormalizeAugmentation(&krillv1.Augmentation{})
	if err != nil || unset.GetAspect() != 1 {
		t.Fatalf("zero aspect: err %v, aspect %v", err, unset.GetAspect())
	}
	for _, a := range []*krillv1.Augmentation{
		{Degrees: -1, Aspect: 1},
		{Perspective: 0.01, Aspect: 1},
		{Mosaic: 1.5, Aspect: 1},
		{Distractors: 1.5, Aspect: 1},
		{Aspect: 0.5},
		{Aspect: 3},
	} {
		if _, err := NormalizeAugmentation(a); err == nil {
			t.Errorf("accepted %v", a)
		}
	}
}

func TestNormalizeAugmentedCopies(t *testing.T) {
	for copies, ok := range map[int32]bool{0: true, 10: true, -1: false, 11: false} {
		opts, err := Normalize(&krillv1.ExportOptions{AugmentedCopies: copies})
		if (err == nil) != ok {
			t.Errorf("copies %d: err = %v", copies, err)
		}
		if ok && opts.GetAugmentation().GetHsvS() == 0 {
			t.Errorf("copies %d: augmentation not defaulted", copies)
		}
	}
	if _, err := Normalize(&krillv1.ExportOptions{AugmentedCopies: 1, Augmentation: &krillv1.Augmentation{Fliplr: 2}}); err == nil {
		t.Error("accepted an out-of-range augmentation")
	}
}

func TestNormalizeAugmentationFillsOurPoolsWater(t *testing.T) {
	a, err := NormalizeAugmentation(&krillv1.Augmentation{Aspect: 1, WaterVeilingLightB: proto.Float64(0), WaterDistanceMax: proto.Float64(8)})
	if err != nil {
		t.Fatal(err)
	}
	want := poolWater
	want.veilingLight[2] = 0
	want.distance[1] = 8
	if got := waterOf(a); got != want {
		t.Errorf("water = %+v, want %+v", got, want)
	}
	for _, f := range waterFields {
		if *f.field(a) == nil {
			t.Errorf("%s left unset", f.name)
		}
	}
	if got := waterOf(DefaultAugmentation()); got != poolWater {
		t.Errorf("default water = %+v, want %+v", got, poolWater)
	}
	if got := waterOf(&krillv1.Augmentation{}); got != poolWater {
		t.Errorf("unset water = %+v, want %+v", got, poolWater)
	}
}

func TestNormalizeAugmentationRejectsImpossibleWater(t *testing.T) {
	edges := &krillv1.Augmentation{
		Aspect:             1,
		WaterAttenuationR:  proto.Float64(0),
		WaterBackscatterB:  proto.Float64(maxWaterCoefficient),
		WaterVeilingLightG: proto.Float64(1),
		WaterDistanceMin:   proto.Float64(3),
		WaterDistanceMax:   proto.Float64(3),
	}
	if _, err := NormalizeAugmentation(edges); err != nil {
		t.Fatalf("limits themselves: %v", err)
	}
	for _, a := range []*krillv1.Augmentation{
		{WaterAttenuationB: proto.Float64(-0.01)},
		{WaterBackscatterR: proto.Float64(-1)},
		{WaterAttenuationG: proto.Float64(math.NaN())},
		{WaterVeilingLightR: proto.Float64(1.5)},
		{WaterVeilingLightB: proto.Float64(-0.1)},
		{WaterDistanceMin: proto.Float64(-1)},
		{WaterDistanceMin: proto.Float64(4), WaterDistanceMax: proto.Float64(2)},
		{WaterDistanceMin: proto.Float64(6)},
		{WaterFartherMax: proto.Float64(0.5)},
		{WaterFartherMax: proto.Float64(maxWaterFarther + 1)},
		{WaterByDepth: proto.Float64(1.5)},
		{WaterByDepth: proto.Float64(-0.1)},
	} {
		if _, err := NormalizeAugmentation(a); err == nil {
			t.Errorf("accepted %v", a)
		}
	}
}

func TestNormalizeKeepsDropBlurry(t *testing.T) {
	opts, err := Normalize(&krillv1.ExportOptions{DropBlurry: true})
	if err != nil || !opts.GetDropBlurry() {
		t.Errorf("drop_blurry = %v, err %v", opts.GetDropBlurry(), err)
	}
}
