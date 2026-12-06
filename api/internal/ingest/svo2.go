package ingest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/foxglove/mcap/go/mcap"
)

// An SVO2 recording is an MCAP file, so the magic tells it apart from any
// container ffmpeg reads.
var mcapMagic = []byte("\x89MCAP0\r\n")

func isMCAP(path string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // path is a file in our own temp dir
	if err != nil {
		return false, fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(mcapMagic))
	if _, err := io.ReadFull(f, head); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, fmt.Errorf("read source: %w", err)
	}
	return bytes.Equal(head, mcapMagic), nil
}

// The ZED SDK writes each camera's topics under Camera_SN<serial>/.
const zedTopicPrefix = "Camera_SN"

// sideBySideFooterSize is the trailer the ZED SDK appends after each frame's
// H.264 access unit. Its width spans both eyes.
const sideBySideFooterSize = 56

// zedKeyframe is the footer's frame type for an IDR frame.
const zedKeyframe = 3

type sideBySideFooter struct {
	Width, Height uint32
	TimestampNs   uint64
	FrameType     uint32
	FrameIndex    uint32
}

// parseSideBySide splits a side_by_side message into its H.264 access unit
// and footer. The message starts with a u32 byte count of everything after it
// and a u32 payload size.
func parseSideBySide(data []byte) ([]byte, sideBySideFooter, error) {
	if len(data) < 8+sideBySideFooterSize {
		return nil, sideBySideFooter{}, fmt.Errorf("side_by_side message is %d bytes, too short for a frame", len(data))
	}
	total := binary.LittleEndian.Uint32(data[0:])
	size := binary.LittleEndian.Uint32(data[4:])
	if int(total) != len(data)-4 || int(size) != len(data)-8-sideBySideFooterSize {
		return nil, sideBySideFooter{}, fmt.Errorf("side_by_side message sizes %d and %d don't fit its %d bytes", total, size, len(data))
	}
	ft := data[8+size:]
	return data[8 : 8+size], sideBySideFooter{
		Width:       binary.LittleEndian.Uint32(ft[0:]),
		Height:      binary.LittleEndian.Uint32(ft[4:]),
		TimestampNs: binary.LittleEndian.Uint64(ft[24:]),
		FrameType:   binary.LittleEndian.Uint32(ft[36:]),
		FrameIndex:  binary.LittleEndian.Uint32(ft[44:]),
	}, nil
}

// Offsets into the ZED SDK's binary sensors record, base64 encoded in each
// /sensors message's "data". Gyro is in degrees per second and accelerometer
// in metres per second squared, both in the camera's IMU frame.
const (
	sensorsGyroOffset  = 0x58
	sensorsAccelOffset = 0x64
)

type imuSample struct {
	TimestampNs int64
	Gyro        [3]float32
	Accel       [3]float32
}

func parseSensors(data []byte, logTime uint64) (imuSample, error) {
	var msg struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return imuSample{}, fmt.Errorf("parse sensors message: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(msg.Data)
	if err != nil {
		return imuSample{}, fmt.Errorf("decode sensors data: %w", err)
	}
	if len(raw) < sensorsAccelOffset+12 {
		return imuSample{}, fmt.Errorf("sensors record is %d bytes, too short for the IMU", len(raw))
	}
	s := imuSample{TimestampNs: int64(logTime)} //nolint:gosec // ns since 1970 fit in int64 until 2262
	for i := range 3 {
		s.Gyro[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[sensorsGyroOffset+4*i:]))
		s.Accel[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[sensorsAccelOffset+4*i:]))
	}
	return s, nil
}

type imageMetadata struct {
	TimestampNs int64  `json:"timestamp_ns"`
	Data        []byte `json:"data"`
}

// zedRecording is what readSVO2 found beside the frames it decoded.
type zedRecording struct {
	Serial string
	// Timestamps[i] is when the camera captured decoded frame i.
	Timestamps    []int64
	IMU           []imuSample
	ImageMetadata []imageMetadata
}

// zedSidecar is the JSON stored at storage.ZEDKey. The IMU is columnar so a
// long recording's samples stay a few MB.
type zedSidecar struct {
	Serial string `json:"serial"`
	IMU    struct {
		TimestampNs []int64      `json:"timestamp_ns"`
		GyroDegS    [][3]float32 `json:"gyro_deg_s"`
		AccelMS2    [][3]float32 `json:"accel_m_s2"`
	} `json:"imu"`
	// The ZED SDK's undocumented per-frame record, kept raw for whoever
	// decodes it.
	ImageMetadata []imageMetadata `json:"image_metadata"`
}

func (r *zedRecording) sidecar() zedSidecar {
	s := zedSidecar{Serial: r.Serial, ImageMetadata: r.ImageMetadata}
	s.IMU.TimestampNs = make([]int64, len(r.IMU))
	s.IMU.GyroDegS = make([][3]float32, len(r.IMU))
	s.IMU.AccelMS2 = make([][3]float32, len(r.IMU))
	for i, m := range r.IMU {
		s.IMU.TimestampNs[i], s.IMU.GyroDegS[i], s.IMU.AccelMS2[i] = m.TimestampNs, m.Gyro, m.Accel
	}
	if s.ImageMetadata == nil {
		s.ImageMetadata = []imageMetadata{}
	}
	return s
}

// fps is the recording's mean frame rate. The ZED drops frames under load, so
// the nominal rate in its header can overstate it.
func (r *zedRecording) fps() float64 {
	n := len(r.Timestamps)
	if n < 2 || r.Timestamps[n-1] <= r.Timestamps[0] {
		return 0
	}
	return float64(n-1) * 1e9 / float64(r.Timestamps[n-1]-r.Timestamps[0])
}

// readSVO2 decodes a ZED SVO2 recording's side-by-side video into left- and
// right-eye JPEGs in leftDir and rightDir, numbered from zero like
// extractFrames, reporting the fraction of the file read.
func readSVO2(ctx context.Context, src, leftDir, rightDir string, onProgress func(float64)) (*zedRecording, error) {
	f, err := os.Open(src) //nolint:gosec // path is a file in our own temp dir
	if err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat source: %w", err)
	}
	cr := &countingReader{r: bufio.NewReaderSize(f, 1<<20)}
	reader, err := mcap.NewReader(cr)
	if err != nil {
		return nil, fmt.Errorf("read SVO2: %w", err)
	}
	defer reader.Close()
	// File order needs no index, so a recording cut off by a power loss and
	// repaired without its summary still reads.
	it, err := reader.Messages(mcap.UsingIndex(false))
	if err != nil {
		return nil, fmt.Errorf("read SVO2: %w", err)
	}

	rec := &zedRecording{}
	var dec *h264Decoder
	defer func() {
		if dec != nil {
			dec.kill()
		}
	}()
	var sideBySide string
	var lastIndex uint32
	skipped := 0
	msg := &mcap.Message{}
	for n := 0; ; n++ {
		if n%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			onProgress(float64(cr.n.Load()) / float64(max(st.Size(), 1)))
		}
		_, ch, m, err := it.NextInto(msg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read SVO2 message: %w", err)
		}
		dir, kind, ok := strings.Cut(ch.Topic, "/")
		if !ok || !strings.HasPrefix(dir, zedTopicPrefix) {
			continue
		}
		switch kind {
		case "side_by_side":
			if sideBySide == "" {
				sideBySide = ch.Topic
				rec.Serial = strings.TrimPrefix(dir, zedTopicPrefix)
			} else if ch.Topic != sideBySide {
				return nil, fmt.Errorf("SVO2 has more than one camera (%s and %s)", sideBySide, ch.Topic)
			}
			payload, footer, err := parseSideBySide(m.Data)
			if err != nil {
				return nil, err
			}
			// A P-frame before the first keyframe can't be decoded.
			if dec == nil && footer.FrameType != zedKeyframe {
				skipped++
				continue
			}
			if len(rec.Timestamps) > 0 && footer.FrameIndex <= lastIndex {
				return nil, fmt.Errorf("SVO2 frame %d comes after frame %d", footer.FrameIndex, lastIndex)
			}
			lastIndex = footer.FrameIndex
			if dec == nil {
				if dec, err = startH264Decoder(ctx, leftDir, rightDir); err != nil {
					return nil, err
				}
			}
			if err := dec.write(payload); err != nil {
				return nil, err
			}
			rec.Timestamps = append(rec.Timestamps, int64(footer.TimestampNs)) //nolint:gosec // ns since 1970 fit in int64 until 2262
		case "sensors":
			s, err := parseSensors(m.Data, m.LogTime)
			if err != nil {
				return nil, err
			}
			rec.IMU = append(rec.IMU, s)
		case "image_metadata":
			rec.ImageMetadata = append(rec.ImageMetadata, imageMetadata{
				TimestampNs: int64(m.LogTime), //nolint:gosec // ns since 1970 fit in int64 until 2262
				Data:        bytes.Clone(m.Data),
			})
		}
	}
	if sideBySide == "" {
		return nil, errors.New("not a ZED recording: the SVO2 has no Camera_SN<serial>/side_by_side topic")
	}
	if dec == nil {
		return nil, fmt.Errorf("SVO2 has no keyframe in its %d frames", skipped)
	}
	if skipped > 0 {
		slog.WarnContext(ctx, "skipped SVO2 frames before the first keyframe", "frames", skipped)
	}
	if err := dec.finish(); err != nil {
		return nil, err
	}
	dec = nil
	for _, dir := range []string{leftDir, rightDir} {
		files, err := filepath.Glob(filepath.Join(dir, "*.jpg"))
		if err != nil {
			return nil, fmt.Errorf("list frames: %w", err)
		}
		if len(files) != len(rec.Timestamps) {
			return nil, fmt.Errorf("ffmpeg decoded %d of the SVO2's %d frames", len(files), len(rec.Timestamps))
		}
	}
	onProgress(1)
	return rec, nil
}

type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// h264Decoder pipes a side-by-side H.264 stream through ffmpeg and writes each
// half of every frame as a JPEG.
type h264Decoder struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr bytes.Buffer
}

func startH264Decoder(ctx context.Context, leftDir, rightDir string) (*h264Decoder, error) {
	out := func(label, dir string) []string {
		return []string{"-map", label, "-fps_mode", "passthrough", "-q:v", "2", "-start_number", "0", filepath.Join(dir, "%06d.jpg")}
	}
	args := []string{
		"-v", "error", "-f", "h264", "-i", "pipe:0",
		"-filter_complex", "[0:v]split[a][b];[a]crop=iw/2:ih:0:0[l];[b]crop=iw/2:ih:iw/2:0[r]",
	}
	args = append(args, out("[l]", leftDir)...)
	args = append(args, out("[r]", rightDir)...)
	d := &h264Decoder{cmd: exec.CommandContext(ctx, "ffmpeg", args...)} //nolint:gosec // args are built here, not from user input
	d.cmd.Stderr = &d.stderr
	stdin, err := d.cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg stdin: %w", err)
	}
	d.stdin = stdin
	if err := d.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}
	return d, nil
}

func (d *h264Decoder) write(au []byte) error {
	if _, err := d.stdin.Write(au); err != nil {
		// ffmpeg exiting early closes the pipe; its stderr says why.
		_ = d.stdin.Close()
		if werr := d.cmd.Wait(); werr != nil {
			return fmt.Errorf("ffmpeg: %w: %s", werr, strings.TrimSpace(d.stderr.String()))
		}
		return fmt.Errorf("write to ffmpeg: %w", err)
	}
	return nil
}

func (d *h264Decoder) finish() error {
	_ = d.stdin.Close()
	if err := d.cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(d.stderr.String()))
	}
	return nil
}

func (d *h264Decoder) kill() {
	_ = d.stdin.Close()
	if d.cmd.ProcessState == nil {
		_ = d.cmd.Process.Kill()
		_ = d.cmd.Wait()
	}
}

// selectFrames picks the frames to keep from timestamps when extracting at
// fps: the first frame in each 1/fps interval since the first frame, like
// ffmpeg's fps filter.
func selectFrames(timestamps []int64, fps float64) []int {
	if len(timestamps) == 0 {
		return nil
	}
	keep := []int{0}
	last := int64(0)
	for i := 1; i < len(timestamps); i++ {
		slot := int64(math.Floor(float64(timestamps[i]-timestamps[0]) * fps / 1e9))
		if slot > last {
			keep = append(keep, i)
			last = slot
		}
	}
	return keep
}
