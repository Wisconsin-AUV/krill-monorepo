// Command zedframes writes frames of a ZED SVO2 recording corrected exactly as
// Krill's import corrects them, and the camera.json the import stores beside
// them, so scripts can measure what Krill stores without running it:
//
//	go run ./cmd/zedframes -conf SN59343135.conf -fps 5 -out dir rec.svo2 800
//
// writes dir/left/000800.jpg, dir/right/000800.jpg and dir/camera.json, and
// prints each frame's index in the recording as JSON.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"

	"github.com/wauv/krill/api/internal/camera"
	"github.com/wauv/krill/api/internal/ingest"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "zedframes:", err)
		os.Exit(1)
	}
}

func run() error {
	confPath := flag.String("conf", "", "the camera's ZED calibration file (required)")
	rectify := flag.Bool("rectify", true, "rectify the pair, as depth needs")
	snell := flag.Bool("snell", true, "bend each eye's rays at a flat port into water")
	n := flag.Float64("n", 1.333, "water's refractive index relative to air")
	focal := flag.Float64("water-focal-length", 0, "the water pinhole's focal length in pixels, 0 for the shortest the raw frame covers")
	fps := flag.Float64("fps", 0, "index frames as a video imported at this rate, 0 for every frame")
	out := flag.String("out", ".", "directory for left/, right/ and camera.json")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "usage: zedframes -conf file.conf [flags] recording.svo2 frame...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *confPath == "" || flag.NArg() < 2 {
		flag.Usage()
		os.Exit(2)
	}
	conf, err := os.ReadFile(*confPath)
	if err != nil {
		return err
	}
	settings := camera.Settings{Rectify: *rectify}
	if *snell {
		settings.Snell = &camera.Snell{N: *n, FocalLength: *focal}
	}
	if err := settings.Validate(); err != nil {
		return err
	}
	var frames []int
	for _, a := range flag.Args()[1:] {
		f, err := strconv.Atoi(a)
		if err != nil {
			return fmt.Errorf("frame %q is not a number", a)
		}
		frames = append(frames, f)
	}
	left, right := filepath.Join(*out, "left"), filepath.Join(*out, "right")
	for _, dir := range []string{left, right} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cal, raw, err := ingest.ExtractZEDFrames(ctx, flag.Arg(0), string(conf), settings, *fps, frames, left, right)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(cal, "", "  ")
	if err != nil {
		return err
	}
	//nolint:gosec // out is the caller's own directory
	if err := os.WriteFile(filepath.Join(*out, "camera.json"), append(b, '\n'), 0o600); err != nil {
		return err
	}
	type frame struct {
		Frame          int `json:"frame"`
		RecordingFrame int `json:"recording_frame"`
	}
	list := make([]frame, len(frames))
	for i := range frames {
		list[i] = frame{frames[i], raw[i]}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"frames": list})
}
