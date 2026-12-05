package ingest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/wauv/krill/api/internal/camera"
)

// extraction is the frames an ingest decoded from its source, in order.
type extraction struct {
	files []string
	// right holds a stereo source's right eye at the same indexes as files,
	// which hold its left.
	right []string
	// timestamps holds each frame's capture time in ns since the Unix epoch,
	// for sources that record one.
	timestamps []int64
	fps        float64
	durationMs int64
	zed        *zedRecording
}

// extractVideo decodes any container ffmpeg reads, every frame or extractFPS
// frames per second when that is lower than the video's own rate.
func extractVideo(ctx context.Context, src, tmp string, extractFPS float64, onProgress func(float64)) (*extraction, error) {
	info, err := probe(ctx, src)
	if err != nil {
		return nil, err
	}
	fps, filterFPS := info.FPS, 0.0
	if extractFPS > 0 && extractFPS < info.FPS {
		fps, filterFPS = extractFPS, extractFPS
	}
	expected := max(float64(info.DurationMs)/1000*fps, 1)

	dir, err := mkdir(tmp, "frames")
	if err != nil {
		return nil, err
	}
	err = extractFrames(ctx, src, dir, filterFPS, func(n int) { onProgress(float64(n) / expected) })
	if err != nil {
		return nil, err
	}
	files, err := listFrames(dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("ffmpeg produced no frames")
	}
	return &extraction{files: files, fps: fps, durationMs: info.DurationMs}, nil
}

// extractSVO2 decodes the ZED SVO2 recording scanSVO2 found rec in,
// correcting both eyes with c, and keeps the left eye as the video's frames
// as the robot sees them and the right eye beside it.
func extractSVO2(ctx context.Context, src, tmp string, extractFPS float64, rec *zedRecording, c *camera.Correction, onProgress func(float64)) (*extraction, error) {
	native := rec.fps()
	if native <= 0 {
		return nil, errors.New("SVO2 needs two or more frames with rising timestamps to measure its frame rate")
	}
	leftDir, err := mkdir(tmp, "left")
	if err != nil {
		return nil, err
	}
	rightDir, err := mkdir(tmp, "right")
	if err != nil {
		return nil, err
	}

	ts := rec.Timestamps
	span := float64(ts[len(ts)-1] - ts[0])
	keep, fps := keepSVO2(ts, native, extractFPS)
	e := &extraction{
		fps:        fps,
		durationMs: int64(math.Round((span + 1e9/native) / 1e6)),
		zed:        rec,
	}
	if err := decodeSVO2(ctx, src, rec, keep, c.Remapper(), leftDir, rightDir, onProgress); err != nil {
		return nil, err
	}
	if e.files, err = listFrames(leftDir); err != nil {
		return nil, err
	}
	if e.right, err = listFrames(rightDir); err != nil {
		return nil, err
	}
	if len(e.files) != len(keep) || len(e.right) != len(keep) {
		return nil, fmt.Errorf("wrote %d left and %d right frames of %d", len(e.files), len(e.right), len(keep))
	}
	for _, i := range keep {
		e.timestamps = append(e.timestamps, ts[i])
	}
	return e, nil
}

// keepSVO2 picks the frames an import at extractFPS keeps of a recording
// with timestamps ts, and the video's frame rate.
func keepSVO2(ts []int64, native, extractFPS float64) ([]int, float64) {
	if extractFPS > 0 && extractFPS < native {
		return selectFrames(ts, extractFPS), extractFPS
	}
	keep := make([]int, len(ts))
	for i := range keep {
		keep[i] = i
	}
	return keep, native
}

// ExtractZEDFrames writes frames of the ZED SVO2 recording at src, both eyes
// corrected as an import with a camera profile of conf and settings corrects
// them, so tools can measure exactly what Krill stores. frames ascend and
// index the video an import at extractFPS makes (every frame when 0). Frame f
// is written as %06d.jpg named f in leftDir and rightDir. It returns the
// camera.json that import stores and the recording's frame index of each of
// frames.
func ExtractZEDFrames(ctx context.Context, src, conf string, settings camera.Settings, extractFPS float64, frames []int, leftDir, rightDir string) (camera.Calibration, []int, error) {
	rec, err := scanSVO2(ctx, src)
	if err != nil {
		return camera.Calibration{}, nil, err
	}
	parsed, err := camera.ParseConf(conf)
	if err != nil {
		return camera.Calibration{}, nil, err
	}
	rig, err := parsed.Rig(rec.Width, rec.Height)
	if err != nil {
		return camera.Calibration{}, nil, err
	}
	c, err := camera.New(rig, settings)
	if err != nil {
		return camera.Calibration{}, nil, err
	}
	raw, err := extractZEDFrames(ctx, src, rec, c, extractFPS, frames, leftDir, rightDir)
	if err != nil {
		return camera.Calibration{}, nil, err
	}
	return c.Calibration(rec.Serial, 0), raw, nil
}

func extractZEDFrames(ctx context.Context, src string, rec *zedRecording, c *camera.Correction, extractFPS float64, frames []int, leftDir, rightDir string) ([]int, error) {
	native := rec.fps()
	if native <= 0 {
		return nil, errors.New("SVO2 needs two or more frames with rising timestamps to measure its frame rate")
	}
	keep, _ := keepSVO2(rec.Timestamps, native, extractFPS)
	raw := make([]int, len(frames))
	prev := -1
	for i, f := range frames {
		switch {
		case f < 0 || f >= len(keep):
			return nil, fmt.Errorf("frame %d is outside the video's %d frames", f, len(keep))
		case f <= prev:
			return nil, fmt.Errorf("frame %d comes after frame %d", f, prev)
		}
		raw[i], prev = keep[f], f
	}
	if err := decodeSVO2(ctx, src, rec, raw, c.Remapper(), leftDir, rightDir, func(float64) {}); err != nil {
		return nil, err
	}
	// decodeSVO2 numbers frames from zero. Since frames[i] >= i, renaming
	// from the last down never overwrites a frame not yet renamed.
	for i := len(frames) - 1; i >= 0; i-- {
		for _, dir := range []string{leftDir, rightDir} {
			from, to := filepath.Join(dir, fmt.Sprintf("%06d.jpg", i)), filepath.Join(dir, fmt.Sprintf("%06d.jpg", frames[i]))
			if err := os.Rename(from, to); err != nil {
				return nil, fmt.Errorf("rename frame: %w", err)
			}
		}
	}
	return raw, nil
}

func mkdir(parent, name string) (string, error) {
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o750); err != nil {
		return "", fmt.Errorf("create %s dir: %w", name, err)
	}
	return dir, nil
}

func listFrames(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jpg"))
	if err != nil {
		return nil, fmt.Errorf("list frames: %w", err)
	}
	sort.Strings(files)
	return files, nil
}
