package camera

import (
	"math"
	"strings"
	"testing"
)

// testConf is a ZED X Mini's factory calibration, trimmed to the sections
// FHD frames use.
const testConf = `[LEFT_CAM_FHD]
fx=734.538
fy=734.489
cx=965.315
cy=545.966
k1=-0.0138438
k2=-0.0320267
p1=-0.000237088
p2=0.00014
k3=0.00847017

[RIGHT_CAM_FHD]
fx=733.473
fy=733.342
cx=961.377
cy=556.863
k1=-0.0172117
k2=-0.0273547
p1=-0.0001812
p2=-6.78945e-05
k3=0.0068603

[LEFT_DISTO]
k1=0.0247383

[STEREO]
Baseline=49.8822
TY=0.0735819
TZ=-0.0751974
CV_FHD=0.00433684
RX_FHD=-0.00108322
RZ_FHD=0.000349251

[MISC]
Sensor_ID=1
`

func testRig(t *testing.T) *Rig {
	t.Helper()
	c, err := ParseConf(testConf)
	if err != nil {
		t.Fatal(err)
	}
	rig, err := c.Rig(1920, 1080)
	if err != nil {
		t.Fatal(err)
	}
	return rig
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.9g, want %.9g ± %g", what, got, want, tol)
	}
}

func TestParseConf(t *testing.T) {
	c, err := ParseConf(testConf)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Resolutions(); len(got) != 1 || got[0] != "FHD" {
		t.Errorf("resolutions %v", got)
	}
	rig := testRig(t)
	if rig.Left.Fx != 734.538 || rig.Right.K3 != 0.0068603 || rig.Rotation != [3]float64{-0.00108322, 0.00433684, 0.000349251} {
		t.Errorf("rig %+v", rig)
	}
	for i, want := range []float64{-0.0498822, 0.0000735819, -0.0000751974} {
		near(t, "translation", rig.Translation[i], want, 1e-15)
	}
	if _, err := c.Rig(1920, 1200); err == nil || !strings.Contains(err.Error(), "no FHD1200 or HD1200 calibration") {
		t.Errorf("1920x1200: %v", err)
	}
	if _, err := c.Rig(100, 100); err == nil || !strings.Contains(err.Error(), "no ZED resolution") {
		t.Errorf("100x100: %v", err)
	}
	for _, bad := range []string{
		"",
		"fx=1",
		"[LEFT_CAM_FHD\nfx=1",
		strings.Replace(testConf, "fx=734.538", "fx=abc", 1),
		strings.Replace(testConf, "Baseline=49.8822\n", "", 1),
	} {
		if _, err := ParseConf(bad); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
}

// The references are OpenCV 4's stereoRectify (alpha 0) and
// initUndistortRectifyMap on the same calibration.
func TestRectifyMatchesOpenCV(t *testing.T) {
	c, err := New(testRig(t), Settings{Rectify: true})
	if err != nil {
		t.Fatal(err)
	}
	k := c.Intrinsics(Left)
	near(t, "f", k.Fx, 731.692044400684, 0.01)
	near(t, "cx", k.Cx, 955.4507141113281, 0.01)
	near(t, "cy", k.Cy, 552.2297515869141, 0.01)
	if c.Intrinsics(Right) != k {
		t.Errorf("right eye %+v differs from left %+v", c.Intrinsics(Right), k)
	}
	near(t, "baseline", c.Baseline*k.Fx, 36.498490078967734, 1e-3)
	r1 := c.Rotation(Left)
	for i, want := range []float64{0.9999812609575836, -0.0018283388534567596, 0.005842508940362166, 0.0018251656304832911} {
		near(t, "R1", r1[i], want, 1e-12)
	}
	r2 := c.Rotation(Right)
	for i, want := range []float64{0.9999977757500716, -0.0014751100860754247, 0.0015074963161720847, 0.001475928557192363} {
		near(t, "R2", r2[i], want, 1e-12)
	}

	for _, p := range []struct {
		eye        Eye
		x, y       float64
		rawX, rawY float64
	}{
		{Left, 0, 0, 89.47144317626953, 43.247596740722656},
		{Left, 960, 540, 965.5672607421875, 533.2862548828125},
		{Left, 1919, 1079, 1830.677490234375, 1018.218017578125},
		{Left, 100, 900, 159.32827758789062, 873.1052856445312},
		{Right, 0, 0, 96.04800415039062, 59.207305908203125},
		{Right, 1919, 1079, 1829.64501953125, 1030.4598388671875},
	} {
		rx, ry, ok := c.ToRaw(p.eye, p.x, p.y)
		if !ok {
			t.Fatalf("eye %d (%g, %g) has no raw pixel", p.eye, p.x, p.y)
		}
		// OpenCV's maps are float32, and its rectification iterates the
		// distortion's inverse a fixed five times.
		near(t, "raw x", rx, p.rawX, 0.02)
		near(t, "raw y", ry, p.rawY, 0.02)
	}
}

func TestUnprojectMatchesOpenCV(t *testing.T) {
	l := testRig(t).Left
	for _, p := range []struct{ u, v, x, y float64 }{
		{10, 20, -1.4522030999190614, -0.7986268294543648},
		{1900, 1000, 1.416751005598729, 0.689092377613573},
		{960, 540, -0.007235855974496126, -0.008122624407651501},
	} {
		x, y := l.unproject(p.u, p.v)
		near(t, "x", x, p.x, 1e-9)
		near(t, "y", y, p.y, 1e-9)
	}
}

func TestSnellRectifiedMatchesOpenCV(t *testing.T) {
	// The water pinholes are rectified like any stereo pair.
	c, err := New(testRig(t), Settings{Rectify: true, Snell: &Snell{N: 1.333, FocalLength: 1314}})
	if err != nil {
		t.Fatal(err)
	}
	k := c.Intrinsics(Left)
	// OpenCV finds the zoom from float32 points.
	near(t, "f", k.Fx, 1321.8471296347402, 0.01)
	near(t, "cx", k.Cx, 952.5951309204102, 1e-4)
	near(t, "cy", k.Cy, 539.9927825927734, 1e-4)
	near(t, "baseline", c.Baseline*k.Fx, 65.93678954976546, 1e-3)

	// The references are the maps ~/svo-tools/scripts/depth_compare.py
	// builds with OpenCV.
	for _, p := range []struct {
		eye        Eye
		x, y       float64
		rawX, rawY float64
	}{
		{Left, 0, 0, 15.83739701, 13.02707081},
		{Left, 960, 540, 965.07835971, 545.43484008},
		{Left, 1919, 1079, 1893.47667749, 1064.25328513},
		{Left, 100, 900, 198.80858988, 867.51074041},
		{Right, 0, 0, 37.02780291, 36.28285389},
		{Right, 1800, 50, 1722.67929023, 114.57095923},
	} {
		rx, ry, ok := c.ToRaw(p.eye, p.x, p.y)
		if !ok {
			t.Fatalf("eye %d (%g, %g) has no raw pixel", p.eye, p.x, p.y)
		}
		near(t, "raw x", rx, p.rawX, 0.02)
		near(t, "raw y", ry, p.rawY, 0.02)
	}
}

func TestRoundTrip(t *testing.T) {
	rig := testRig(t)
	for name, s := range map[string]Settings{
		"air":             {},
		"rectified":       {Rectify: true},
		"snell":           {Snell: &Snell{N: 1.333}},
		"snell rectified": {Rectify: true, Snell: &Snell{N: 1.333}},
		"snell centered":  {Rectify: true, Snell: &Snell{N: 1.34, FocalLength: 1400, Center: &Point{X: 970, Y: 550}}},
	} {
		c, err := New(rig, s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, e := range []Eye{Left, Right} {
			for _, p := range []Point{{0, 0}, {1919, 1079}, {960, 540}, {37.5, 1001.25}, {1800, 12}} {
				rx, ry, ok := c.ToRaw(e, p.X, p.Y)
				if !ok {
					t.Fatalf("%s eye %d %v: no raw pixel", name, e, p)
				}
				if rx < 0 || ry < 0 || rx > 1919 || ry > 1079 {
					t.Errorf("%s eye %d %v: raw pixel (%g, %g) is outside the frame", name, e, p, rx, ry)
				}
				x, y, ok := c.ToCorrected(e, rx, ry)
				if !ok || math.Abs(x-p.X) > 1e-6 || math.Abs(y-p.Y) > 1e-6 {
					t.Errorf("%s eye %d: %v went to (%g, %g) and back to (%g, %g)", name, e, p, rx, ry, x, y)
				}
			}
		}
	}
}

func TestSnellNarrowsTheView(t *testing.T) {
	rig := testRig(t)
	air, err := New(rig, Settings{Rectify: true})
	if err != nil {
		t.Fatal(err)
	}
	water, err := New(rig, Settings{Rectify: true, Snell: &Snell{N: 1.333}})
	if err != nil {
		t.Fatal(err)
	}
	// Water magnifies by about its refractive index.
	if r := water.Intrinsics(Left).Fx / air.Intrinsics(Left).Fx; r < 1.6 || r > 1.9 {
		t.Errorf("water focal length is %.3fx air's", r)
	}
	// Both eyes share the longer of their covering focal lengths.
	center := Point{960, 540}
	fl, fr := coveringFocal(rig.Left, 1.333, center, 1920, 1080), coveringFocal(rig.Right, 1.333, center, 1920, 1080)
	near(t, "covering focal", water.SnellFocalLength, max(fl, fr), 1e-9)
	// The raw frame's corner sits at the corrected frame's.
	c := &Correction{eyes: [2]eyeModel{{lens: rig.Left, rot: identity, out: Pinhole{fl, fl, 960, 540}, n: 1.333}}}
	tightest := math.Inf(1)
	for _, p := range []Point{{0, 0}, {1919, 0}, {0, 1079}, {1919, 1079}} {
		rx, ry, _ := c.ToRaw(Left, p.X, p.Y)
		tightest = min(tightest, rx, ry, 1919-rx, 1079-ry)
	}
	if tightest < -1e-6 || tightest > 0.5 {
		t.Errorf("the corner closest to the raw frame's edge is %g px inside it", tightest)
	}
}

func TestSettingsValidate(t *testing.T) {
	for _, s := range []Settings{
		{Snell: &Snell{N: 0.9}},
		{Snell: &Snell{N: 1.333, FocalLength: 10}},
		{Snell: &Snell{N: 1.333, Center: &Point{X: math.NaN()}}},
	} {
		if s.Validate() == nil {
			t.Errorf("%+v validated", *s.Snell)
		}
	}
	if _, err := New(testRig(t), Settings{Snell: &Snell{N: 1.333, Center: &Point{X: 2000, Y: 10}}}); err == nil {
		t.Error("a center outside the frame was accepted")
	}
}
