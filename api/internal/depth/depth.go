// Package depth stores and reads stereo depth for ZED videos, whose corrected
// eyes are a rectified pair.
//
// The GPU worker computes depth with SGBM and a WLS filter (krill_worker.depth)
// and stores each frame's as two PNGs at Settings.Scale times the frame's size:
//
//   - storage.DepthKey: 16-bit grayscale, depth Z along the left eye's axis in
//     millimetres, 0 where invalid.
//   - storage.DepthMaskKey: 8-bit grayscale, 0 where depth is valid, otherwise
//     the Invalid* bits saying why.
//
// storage.DepthInfoKey holds the video's Info. Depth computed with an older
// version of the camera's profile than its latest is stale.
package depth

import (
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
)

// The bits of a mask pixel.
const (
	// The left strip the right eye never sees: NumDisparities depth pixels.
	InvalidStrip = 1 << iota
	// The camera housing covers the left eye there, or where the right eye
	// would see the point.
	InvalidHousing
	// The WLS filter's confidence is under MinConfidence, as across
	// featureless water and surface reflections.
	InvalidLowConfidence
	// No disparity, or one too small for 16-bit millimetres.
	InvalidNoMatch
)

// Settings are the stereo matcher's and filter's, as in
// ~/svo-tools/scripts/depth.py, plus the confidence cut.
type Settings struct {
	// Frames are matched, and depth stored, at this fraction of their size.
	Scale float64 `json:"scale"`
	// At the matched scale.
	NumDisparities int32   `json:"num_disparities"`
	BlockSize      int32   `json:"block_size"`
	WLSLambda      float64 `json:"wls_lambda"`
	WLSSigma       float64 `json:"wls_sigma"`
	// Of the WLS confidence map, 0 to 255.
	MinConfidence float64 `json:"min_confidence"`
}

// Defaults match at half size, which gives each block more texture and
// roughly halves the holes on smooth surfaces. The confidence map is close to
// 0 or 255 almost everywhere, so any cut between them keeps about the same
// pixels.
var Defaults = Settings{
	Scale: 0.5, NumDisparities: 96, BlockSize: 7, WLSLambda: 8000, WLSSigma: 1.2, MinConfidence: 128,
}

func (s Settings) Proto() *krillv1.DepthSettings {
	return &krillv1.DepthSettings{
		Scale: s.Scale, NumDisparities: s.NumDisparities, BlockSize: s.BlockSize,
		WlsLambda: s.WLSLambda, WlsSigma: s.WLSSigma, MinConfidence: s.MinConfidence,
	}
}

// Size is the depth images' size for frames of width x height.
func (s Settings) Size(width, height int) (int, int) {
	return int(float64(width) * s.Scale), int(float64(height) * s.Scale)
}

// Info is stored at storage.DepthInfoKey once every frame of a video has
// depth.
type Info struct {
	Serial string `json:"serial"`
	// The camera profile version the depth was computed with, which also gave
	// the housing mask. The frames were corrected with
	// FramesProfileVersion.
	ProfileVersion       int32 `json:"profile_version"`
	FramesProfileVersion int32 `json:"frames_profile_version"`
	FrameWidth           int   `json:"frame_width"`
	FrameHeight          int   `json:"frame_height"`
	// The depth and mask PNGs' size. Frame pixel (x, y) reads depth pixel
	// (floor(x·scale), floor(y·scale)).
	Width  int     `json:"width"`
	Height int     `json:"height"`
	Scale  float64 `json:"scale"`
	// Depth Z in metres is FocalLength·BaselineM/disparity, with the
	// disparity in frame pixels.
	FocalLength float64 `json:"focal_length"`
	BaselineM   float64 `json:"baseline_m"`
	// Always "mm".
	Units    string   `json:"units"`
	Settings Settings `json:"settings"`
	// The profile had a housing mask for frames of this size.
	HousingMask bool `json:"housing_mask"`
	// The mask's bits by name.
	Invalid map[string]int `json:"invalid"`
	Frames  int            `json:"frames"`
}

// InvalidNames are the mask's bits by name, for Info.
func InvalidNames() map[string]int {
	return map[string]int{
		"strip": InvalidStrip, "housing": InvalidHousing, "low_confidence": InvalidLowConfidence, "no_match": InvalidNoMatch,
	}
}

// Queue is apart from embedding so a long video's depth doesn't hold up a
// clip's embeddings, though both wait on the same GPU worker.
const Queue = "depth"

// Args computes depth for every frame of a video.
type Args struct {
	VideoID int64 `json:"video_id"`
}

func (Args) Kind() string { return "depth" }

// A video waiting for depth is not queued twice.
func (Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       Queue,
		MaxAttempts: 5,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable,
				rivertype.JobStatePending,
				rivertype.JobStateRetryable,
				rivertype.JobStateRunning,
				rivertype.JobStateScheduled,
			},
		},
	}
}
