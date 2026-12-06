package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/foxglove/mcap/go/mcap"

	"github.com/wauv/krill/api/internal/camera"
)

func TestParseSideBySide(t *testing.T) {
	au := []byte{0, 0, 0, 1, 9, 0xf0}
	want := sideBySideFooter{Width: 3840, Height: 1080, TimestampNs: 1795214412353792000, FrameType: zedKeyframe, FrameIndex: 41}
	payload, got, err := parseSideBySide(sideBySideMessage(au, want))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(payload, au) || got != want {
		t.Fatalf("got %x %+v, want %x %+v", payload, got, au, want)
	}

	msg := sideBySideMessage(au, want)
	binary.LittleEndian.PutUint32(msg[4:], uint32(len(au)+1)) //nolint:gosec // test sizes are small
	if _, _, err := parseSideBySide(msg); err == nil {
		t.Fatal("a payload size that leaves no room for the footer parsed")
	}
	if _, _, err := parseSideBySide(msg[:20]); err == nil {
		t.Fatal("a truncated message parsed")
	}
}

func TestSelectFrames(t *testing.T) {
	ts := make([]int64, 15)
	for i := range ts {
		ts[i] = 1_000_000_000 + int64(i)*66_666_667
	}
	for _, c := range []struct {
		fps  float64
		want []int
	}{
		{5, []int{0, 3, 6, 9, 12}},
		{10, []int{0, 2, 3, 5, 6, 8, 9, 11, 12, 14}},
		{15, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}},
	} {
		if got := selectFrames(ts, c.fps); !slices.Equal(got, c.want) {
			t.Errorf("fps %g: got %v, want %v", c.fps, got, c.want)
		}
	}
}

func TestSVO2(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	aus := encodeStereo(t, dir, 6)

	const serial = "59343135"
	const t0 = int64(1795214412353792000)
	const period = int64(66_712_000)
	var msgs []testMessage
	// A P-frame before the first keyframe, as a recording started mid-GOP
	// would have, is skipped.
	msgs = append(msgs, testMessage{"side_by_side", t0 - period, sideBySideMessage(aus[1], sideBySideFooter{
		Width: 64, Height: 16, TimestampNs: uint64(t0 - period), FrameType: 0, FrameIndex: 0,
	})})
	for i, au := range aus {
		ts := t0 + int64(i)*period
		ft := uint32(0)
		if i%3 == 0 {
			ft = zedKeyframe
		}
		msgs = append(msgs,
			testMessage{"image_metadata", ts, []byte{byte(i), 1, 2, 3}},
			testMessage{"side_by_side", ts, sideBySideMessage(au, sideBySideFooter{
				Width: 64, Height: 16, TimestampNs: uint64(ts), FrameType: ft, FrameIndex: uint32(i + 1),
			})},
			testMessage{"sensors", ts + 1000, sensorsMessage(t, [3]float32{0.5, -1, 2}, [3]float32{-0.17, -9.83, -0.09})},
		)
	}
	src := writeMCAP(t, dir, serial, msgs)

	rec, err := scanSVO2(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Serial != serial || rec.Width != 32 || rec.Height != 16 {
		t.Errorf("serial %q, eyes %dx%d", rec.Serial, rec.Width, rec.Height)
	}
	if len(rec.Timestamps) != len(aus) {
		t.Fatalf("%d timestamps for %d frames", len(rec.Timestamps), len(aus))
	}
	for i, ts := range rec.Timestamps {
		if want := t0 + int64(i)*period; ts != want {
			t.Errorf("frame %d timestamp %d, want %d", i, ts, want)
		}
	}
	if got, want := rec.fps(), 1e9/float64(period); math.Abs(got-want) > 1e-9 {
		t.Errorf("fps %g, want %g", got, want)
	}
	if len(rec.IMU) != len(aus) || rec.IMU[0].Gyro != [3]float32{0.5, -1, 2} || rec.IMU[0].Accel[1] != -9.83 {
		t.Errorf("IMU %+v", rec.IMU)
	}
	if rec.IMU[2].TimestampNs != t0+2*period+1000 {
		t.Errorf("IMU sample 2 at %d", rec.IMU[2].TimestampNs)
	}
	if len(rec.ImageMetadata) != len(aus) || !bytes.Equal(rec.ImageMetadata[4].Data, []byte{4, 1, 2, 3}) {
		t.Errorf("image metadata %+v", rec.ImageMetadata)
	}

	correction := testCorrection(t, 32, 16)
	var progress float64
	ext, err := extractSVO2(context.Background(), src, t.TempDir(), 0, rec, correction, func(f float64) { progress = f })
	if err != nil {
		t.Fatal(err)
	}
	if progress != 1 {
		t.Errorf("progress ended at %g", progress)
	}
	if len(ext.files) != len(aus) || len(ext.right) != len(aus) || !slices.Equal(ext.timestamps, rec.Timestamps) {
		t.Fatalf("extracted %d left and %d right frames at %v", len(ext.files), len(ext.right), ext.timestamps)
	}
	// The left half of the stereo test pattern is red and the right half
	// blue, at full range.
	for _, c := range []struct {
		path string
		red  bool
	}{{ext.files[0], true}, {ext.right[0], false}, {ext.files[5], true}, {ext.right[5], false}} {
		f, err := os.Open(c.path)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds().Dx() != 32 || img.Bounds().Dy() != 16 {
			t.Errorf("%s is %v", c.path, img.Bounds())
		}
		r, _, b, _ := img.At(16, 8).RGBA()
		if (r > b) != c.red || max(r, b)>>8 < 245 {
			t.Errorf("%s centre has red %d blue %d", c.path, r>>8, b>>8)
		}
	}

	ext, err = extractSVO2(context.Background(), src, t.TempDir(), 5, rec, correction, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{rec.Timestamps[0], rec.Timestamps[3]}; ext.fps != 5 || len(ext.files) != 2 || len(ext.right) != 2 || !slices.Equal(ext.timestamps, want) {
		t.Errorf("at 5 fps: %g fps, %d left and %d right frames at %v, want %v", ext.fps, len(ext.files), len(ext.right), ext.timestamps, want)
	}

	left, right := t.TempDir(), t.TempDir()
	recFrames, err := extractZEDFrames(context.Background(), src, rec, correction, 5, []int{1}, left, right)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recFrames, []int{3}) {
		t.Errorf("frame 1 at 5 fps is recording frame %v, want 3", recFrames)
	}
	for _, c := range []struct{ got, want string }{
		{filepath.Join(left, "000001.jpg"), ext.files[1]},
		{filepath.Join(right, "000001.jpg"), ext.right[1]},
	} {
		got, err := os.ReadFile(c.got)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(c.want)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the import's %s", c.got, c.want)
		}
	}
	if _, err := extractZEDFrames(context.Background(), src, rec, correction, 5, []int{2}, left, right); err == nil {
		t.Error("extracted frame 2 of a 2-frame video")
	}

	var side zedSidecar
	raw, err := json.Marshal(rec.sidecar())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatal(err)
	}
	if side.Serial != serial || len(side.IMU.TimestampNs) != len(aus) || side.IMU.GyroDegS[3] != [3]float32{0.5, -1, 2} {
		t.Errorf("sidecar %s", raw)
	}
}

func TestScanSVO2WithoutSideBySide(t *testing.T) {
	dir := t.TempDir()
	src := writeMCAP(t, dir, "1", []testMessage{
		{"sensors", 1, sensorsMessage(t, [3]float32{}, [3]float32{})},
	})
	_, err := scanSVO2(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "no Camera_SN<serial>/side_by_side topic") {
		t.Fatalf("err %v", err)
	}
}

func TestIsMCAP(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		data []byte
		want bool
	}{
		"svo2":  {append(slices.Clone(mcapMagic), 1, 2, 3), true},
		"mp4":   {[]byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00"), false},
		"short": {[]byte{0x89, 'M'}, false},
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, c.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := isMCAP(path); err != nil || got != c.want {
			t.Errorf("%s: got %v %v", name, got, err)
		}
	}
}

// testCorrection rectifies an ideal pair of w by h pinholes, which leaves
// their frames nearly as they are.
func testCorrection(t *testing.T, w, h int) *camera.Correction {
	t.Helper()
	lens := camera.Lens{Fx: 20, Fy: 20, Cx: float64(w-1) / 2, Cy: float64(h-1) / 2}
	rig := &camera.Rig{Resolution: "test", Width: w, Height: h, Left: lens, Right: lens, Translation: [3]float64{-0.05, 0, 0}}
	c, err := camera.New(rig, camera.Settings{Rectify: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// encodeStereo encodes n frames of a 64x16 side-by-side picture, red on the
// left and blue on the right, as H.264 access units with a keyframe every 3.
func encodeStereo(t *testing.T, dir string, n int) [][]byte {
	t.Helper()
	out := filepath.Join(dir, "stereo.h264")
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", //nolint:gosec // args are built here
		"-filter_complex", "color=c=red:s=32x16:r=15[l];color=c=blue:s=32x16:r=15[r];[l][r]hstack",
		"-frames:v", strconv.Itoa(n),
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-bf", "0", "-g", "3", "-x264-params", "aud=1",
		"-f", "h264", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg can't encode H.264: %v: %s", err, b)
	}
	data, err := os.ReadFile(out) //nolint:gosec // our own temp file
	if err != nil {
		t.Fatal(err)
	}
	aud := []byte{0, 0, 0, 1, 9}
	var aus [][]byte
	for len(data) > 0 {
		next := bytes.Index(data[len(aud):], aud)
		if next < 0 {
			aus = append(aus, data)
			break
		}
		aus = append(aus, data[:next+len(aud)])
		data = data[next+len(aud):]
	}
	if len(aus) != n {
		t.Fatalf("split %d access units, want %d", len(aus), n)
	}
	return aus
}

func sideBySideMessage(au []byte, f sideBySideFooter) []byte {
	b := make([]byte, 8+len(au)+sideBySideFooterSize)
	binary.LittleEndian.PutUint32(b[0:], uint32(len(b)-4)) //nolint:gosec // test sizes are small
	binary.LittleEndian.PutUint32(b[4:], uint32(len(au)))  //nolint:gosec // test sizes are small
	copy(b[8:], au)
	ft := b[8+len(au):]
	binary.LittleEndian.PutUint32(ft[0:], f.Width)
	binary.LittleEndian.PutUint32(ft[4:], f.Height)
	binary.LittleEndian.PutUint32(ft[16:], 2)
	binary.LittleEndian.PutUint64(ft[24:], f.TimestampNs)
	binary.LittleEndian.PutUint32(ft[32:], uint32(len(au))) //nolint:gosec // test sizes are small
	binary.LittleEndian.PutUint32(ft[36:], f.FrameType)
	binary.LittleEndian.PutUint32(ft[44:], f.FrameIndex)
	return b
}

func sensorsMessage(t *testing.T, gyro, accel [3]float32) []byte {
	t.Helper()
	raw := make([]byte, 360)
	for i := range 3 {
		binary.LittleEndian.PutUint32(raw[sensorsGyroOffset+4*i:], math.Float32bits(gyro[i]))
		binary.LittleEndian.PutUint32(raw[sensorsAccelOffset+4*i:], math.Float32bits(accel[i]))
	}
	b, err := json.Marshal(map[string]string{"__title__": "sensors", "data": base64.StdEncoding.EncodeToString(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type testMessage struct {
	kind    string
	logTime int64
	data    []byte
}

// writeMCAP writes msgs under the camera's topics, LZ4-chunked like the ZED
// SDK writes them.
func writeMCAP(t *testing.T, dir, serial string, msgs []testMessage) string {
	t.Helper()
	path := filepath.Join(dir, "rec.svo2")
	f, err := os.Create(path) //nolint:gosec // our own temp file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	w, err := mcap.NewWriter(f, &mcap.WriterOptions{Chunked: true, ChunkSize: 1024, Compression: mcap.CompressionLZ4})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "libmcap stereolabs"}))
	must(w.WriteSchema(&mcap.Schema{ID: 1, Name: "sensors", Encoding: "jsonschema", Data: []byte("{}")}))
	channels := map[string]uint16{}
	for _, m := range msgs {
		if _, ok := channels[m.kind]; ok {
			continue
		}
		id := uint16(len(channels) + 1) //nolint:gosec // a handful of channels
		channels[m.kind] = id
		must(w.WriteChannel(&mcap.Channel{ID: id, SchemaID: 1, Topic: "Camera_SN" + serial + "/" + m.kind, MessageEncoding: "zed_sdk_encoded"}))
	}
	for i, m := range msgs {
		must(w.WriteMessage(&mcap.Message{
			ChannelID: channels[m.kind], Sequence: uint32(i), //nolint:gosec // a handful of messages
			LogTime: uint64(m.logTime), PublishTime: uint64(m.logTime), Data: m.data, //nolint:gosec // positive test times
		}))
	}
	must(w.Close())
	return path
}
