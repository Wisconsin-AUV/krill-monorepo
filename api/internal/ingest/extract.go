package ingest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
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

// extractSVO2 decodes a ZED SVO2 recording, keeping the left eye as the
// video's frames as the robot sees them and the right eye beside it.
func extractSVO2(ctx context.Context, src, tmp string, extractFPS float64, onProgress func(float64)) (*extraction, error) {
	leftDir, err := mkdir(tmp, "left")
	if err != nil {
		return nil, err
	}
	rightDir, err := mkdir(tmp, "right")
	if err != nil {
		return nil, err
	}
	rec, err := readSVO2(ctx, src, leftDir, rightDir, onProgress)
	if err != nil {
		return nil, err
	}
	native := rec.fps()
	if native <= 0 {
		return nil, errors.New("SVO2 needs two or more frames with rising timestamps to measure its frame rate")
	}
	left, err := listFrames(leftDir)
	if err != nil {
		return nil, err
	}
	right, err := listFrames(rightDir)
	if err != nil {
		return nil, err
	}

	ts := rec.Timestamps
	span := float64(ts[len(ts)-1] - ts[0])
	e := &extraction{
		fps:        native,
		durationMs: int64(math.Round((span + 1e9/native) / 1e6)),
		zed:        rec,
	}
	if extractFPS <= 0 || extractFPS >= native {
		e.files, e.right, e.timestamps = left, right, ts
		return e, nil
	}
	e.fps = extractFPS
	for _, i := range selectFrames(ts, extractFPS) {
		e.files = append(e.files, left[i])
		e.right = append(e.right, right[i])
		e.timestamps = append(e.timestamps, ts[i])
	}
	return e, nil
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
