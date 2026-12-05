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
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/foxglove/mcap/go/mcap"
	"golang.org/x/sync/errgroup"

	"github.com/wauv/krill/api/internal/camera"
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

// zedRecording is what scanSVO2 found in a recording.
type zedRecording struct {
	Serial string
	// Width and Height are each eye's.
	Width, Height int
	// Timestamps[i] is when the camera captured decodable frame i.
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

// eachMessage calls fn with every message of a ZED camera's topics in file
// order, reporting the fraction of the file read.
func eachMessage(ctx context.Context, src string, onProgress func(float64), fn func(topic string, m *mcap.Message) error) error {
	f, err := os.Open(src) //nolint:gosec // path is a file in our own temp dir
	if err != nil {
		return fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}
	cr := &countingReader{r: bufio.NewReaderSize(f, 1<<20)}
	reader, err := mcap.NewReader(cr)
	if err != nil {
		return fmt.Errorf("read SVO2: %w", err)
	}
	defer reader.Close()
	// File order needs no index, so a recording cut off by a power loss and
	// repaired without its summary still reads.
	it, err := reader.Messages(mcap.UsingIndex(false))
	if err != nil {
		return fmt.Errorf("read SVO2: %w", err)
	}
	msg := &mcap.Message{}
	for n := 0; ; n++ {
		if n%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			onProgress(float64(cr.n.Load()) / float64(max(st.Size(), 1)))
		}
		_, ch, m, err := it.NextInto(msg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read SVO2 message: %w", err)
		}
		dir, _, ok := strings.Cut(ch.Topic, "/")
		if !ok || !strings.HasPrefix(dir, zedTopicPrefix) {
			continue
		}
		if err := fn(ch.Topic, m); err != nil {
			return err
		}
	}
	onProgress(1)
	return nil
}

// scanSVO2 reads everything a ZED SVO2 recording holds but its pictures.
func scanSVO2(ctx context.Context, src string) (*zedRecording, error) {
	rec := &zedRecording{}
	var sideBySide string
	var lastIndex uint32
	skipped := 0
	err := eachMessage(ctx, src, func(float64) {}, func(topic string, m *mcap.Message) error {
		dir, kind, _ := strings.Cut(topic, "/")
		switch kind {
		case "side_by_side":
			if sideBySide == "" {
				sideBySide = topic
				rec.Serial = strings.TrimPrefix(dir, zedTopicPrefix)
			} else if topic != sideBySide {
				return fmt.Errorf("SVO2 has more than one camera (%s and %s)", sideBySide, topic)
			}
			_, footer, err := parseSideBySide(m.Data)
			if err != nil {
				return err
			}
			// A P-frame before the first keyframe can't be decoded.
			if len(rec.Timestamps) == 0 && footer.FrameType != zedKeyframe {
				skipped++
				return nil
			}
			if len(rec.Timestamps) == 0 {
				if footer.Width%4 != 0 || footer.Height%2 != 0 || footer.Width == 0 || footer.Height == 0 {
					return fmt.Errorf("SVO2 frames are %dx%d, which doesn't split into two eyes", footer.Width, footer.Height)
				}
				rec.Width, rec.Height = int(footer.Width/2), int(footer.Height)
			} else {
				if footer.FrameIndex <= lastIndex {
					return fmt.Errorf("SVO2 frame %d comes after frame %d", footer.FrameIndex, lastIndex)
				}
				if int(footer.Width/2) != rec.Width || int(footer.Height) != rec.Height {
					return fmt.Errorf("SVO2 frame %d is %dx%d after %dx%d frames", footer.FrameIndex, footer.Width, footer.Height, 2*rec.Width, rec.Height)
				}
			}
			lastIndex = footer.FrameIndex
			rec.Timestamps = append(rec.Timestamps, int64(footer.TimestampNs)) //nolint:gosec // ns since 1970 fit in int64 until 2262
		case "sensors":
			s, err := parseSensors(m.Data, m.LogTime)
			if err != nil {
				return err
			}
			rec.IMU = append(rec.IMU, s)
		case "image_metadata":
			rec.ImageMetadata = append(rec.ImageMetadata, imageMetadata{
				TimestampNs: int64(m.LogTime), //nolint:gosec // ns since 1970 fit in int64 until 2262
				Data:        bytes.Clone(m.Data),
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sideBySide == "" {
		return nil, errors.New("not a ZED recording: the SVO2 has no Camera_SN<serial>/side_by_side topic")
	}
	if len(rec.Timestamps) == 0 {
		return nil, fmt.Errorf("SVO2 has no keyframe in its %d frames", skipped)
	}
	if skipped > 0 {
		slog.WarnContext(ctx, "skipping SVO2 frames before the first keyframe", "frames", skipped)
	}
	return rec, nil
}

// jpegQuality is a little under ffmpeg's -q:v 2, which other videos' frames
// are extracted at, for about 15% smaller frames.
const jpegQuality = 92

// decodeSVO2 decodes the frames scanSVO2 found in rec, corrects each eye of
// the ones at keep, which ascend, and writes them as JPEGs numbered from zero
// in leftDir and rightDir, reporting the fraction of the file read.
func decodeSVO2(ctx context.Context, src string, rec *zedRecording, keep []int, rm *camera.Remapper, leftDir, rightDir string, onProgress func(float64)) error {
	// stop kills ffmpeg when any part fails. The group's own context is
	// canceled once Wait returns, which would kill an ffmpeg still exiting.
	ffctx, stop := context.WithCancel(ctx)
	defer stop()
	g, gctx := errgroup.WithContext(ffctx)
	run := func(f func() error) {
		g.Go(func() error {
			err := f()
			if err != nil {
				stop()
			}
			return err
		})
	}
	// Rows of both eyes side by side, as full-range 4:2:0 planes.
	w, h := 2*rec.Width, rec.Height
	frameSize := w*h + 2*(w/2)*(h/2)
	//nolint:gosec // args are built here, not from user input
	cmd := exec.CommandContext(ffctx, "ffmpeg", "-v", "error", "-f", "h264", "-i", "pipe:0",
		"-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "yuvj420p", "pipe:1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	ffmpegErr := func(err error) error {
		return fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	workers := min(runtime.GOMAXPROCS(0), 8)
	free := make(chan []byte, workers+2)
	for range cap(free) {
		free <- make([]byte, frameSize)
	}
	type job struct {
		out int
		buf []byte
	}
	jobs := make(chan job)
	run(func() error {
		defer close(jobs)
		next, out := 0, 0
		for i := 0; ; i++ {
			var buf []byte
			select {
			case buf = <-free:
			case <-gctx.Done():
				return gctx.Err()
			}
			if _, err := io.ReadFull(stdout, buf); errors.Is(err, io.EOF) {
				if i != len(rec.Timestamps) {
					return fmt.Errorf("ffmpeg decoded %d of the SVO2's %d frames", i, len(rec.Timestamps))
				}
				return nil
			} else if err != nil {
				return fmt.Errorf("read decoded frame %d: %w", i, err)
			}
			if next >= len(keep) || keep[next] != i {
				free <- buf
				continue
			}
			select {
			case jobs <- job{out: out, buf: buf}:
			case <-gctx.Done():
				return gctx.Err()
			}
			next++
			out++
		}
	})
	for range workers {
		run(func() error {
			dst := image.NewYCbCr(image.Rect(0, 0, rec.Width, rec.Height), image.YCbCrSubsampleRatio420)
			for j := range jobs {
				y, cb := j.buf[:w*h], j.buf[w*h:w*h+(w/2)*(h/2)]
				cr := j.buf[w*h+(w/2)*(h/2):]
				for e, dir := range []string{leftDir, rightDir} {
					off := e * rec.Width
					rm.Correct(camera.Eye(e), dst, y[off:], w, cb[off/2:], cr[off/2:], w/2)
					if err := writeJPEG(filepath.Join(dir, fmt.Sprintf("%06d.jpg", j.out)), dst); err != nil {
						return err
					}
				}
				free <- j.buf
			}
			return nil
		})
	}

	started := false
	feedErr := eachMessage(gctx, src, onProgress, func(topic string, m *mcap.Message) error {
		if !strings.HasSuffix(topic, "/side_by_side") {
			return nil
		}
		payload, footer, err := parseSideBySide(m.Data)
		if err != nil {
			return err
		}
		if !started && footer.FrameType != zedKeyframe {
			return nil
		}
		started = true
		if _, err := stdin.Write(payload); err != nil {
			return fmt.Errorf("write to ffmpeg: %w", err)
		}
		return nil
	})
	_ = stdin.Close()
	if feedErr != nil {
		stop()
	}
	gErr := g.Wait()
	waitErr := cmd.Wait()
	switch {
	case feedErr != nil && !errors.Is(feedErr, context.Canceled):
		// A write fails when ffmpeg exits early, and its stderr says why.
		if waitErr != nil && stderr.Len() > 0 {
			return errors.Join(feedErr, ffmpegErr(waitErr))
		}
		return feedErr
	case gErr != nil:
		return gErr
	case feedErr != nil:
		return feedErr
	case waitErr != nil:
		return ffmpegErr(waitErr)
	}
	return nil
}

func writeJPEG(path string, img image.Image) error {
	f, err := os.Create(path) //nolint:gosec // path is in our own temp dir
	if err != nil {
		return fmt.Errorf("create frame: %w", err)
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	err = jpeg.Encode(bw, img, &jpeg.Options{Quality: jpegQuality})
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write frame: %w", err)
	}
	return nil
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
