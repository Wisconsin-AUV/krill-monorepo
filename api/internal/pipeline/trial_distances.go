package pipeline

import (
	"context"
	"fmt"
	"sync"

	"golang.org/x/sync/errgroup"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
	"github.com/wauv/krill/api/internal/gold"
	"github.com/wauv/krill/api/internal/rpc"
)

// distanceBands are the lower edges of the distance bands in metres. Boxes
// with no valid depth go in a band after them.
var distanceBands = [...]float64{0, 1, 2, 3, 5}

// bandOf is the index of the band z metres falls in.
func bandOf(z float64) int {
	i := len(distanceBands) - 1
	for i > 0 && z < distanceBands[i] {
		i--
	}
	return i
}

// unknownBand holds boxes with no valid depth.
const unknownBand = len(distanceBands)

// frameDepth is one frame's depth, with the frame's size in pixels.
type frameDepth struct {
	m             *depth.Map
	width, height float64
}

// band is the band of a normalized box's median valid depth.
func (d frameDepth) band(b gold.Box) int {
	z, n := d.m.Median(b.X*d.width, b.Y*d.height, b.Width*d.width, b.Height*d.height)
	if n == 0 {
		return unknownBand
	}
	return bandOf(z)
}

func (d frameDepth) bands(boxes []gold.Box) []int {
	out := make([]int, len(boxes))
	for i, b := range boxes {
		out[i] = d.band(b)
	}
	return out
}

type depthSource interface {
	// ready reports whether every frame of the video has depth.
	ready(ctx context.Context, videoID int64) (bool, error)
	// read loads one frame's depth from a video that's ready.
	read(ctx context.Context, videoID int64, idx int32) (frameDepth, error)
}

// storedDepth reads depth the worker stored, remembering each video's Info.
type storedDepth struct {
	p     *Pipeline
	mu    sync.Mutex
	infos map[int64]*depth.Info
}

func (s *storedDepth) ready(ctx context.Context, videoID int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if info, ok := s.infos[videoID]; ok {
		return info != nil, nil
	}
	v, err := s.p.q.GetVideoDepth(ctx, videoID)
	if err != nil {
		return false, fmt.Errorf("load video %d: %w", videoID, err)
	}
	var info *depth.Info
	if v.DepthProfileVersionID.Valid {
		i, err := depth.ReadInfo(ctx, s.p.Store, videoID)
		if err != nil {
			return false, fmt.Errorf("load video %d's depth info: %w", videoID, err)
		}
		info = &i
	}
	s.infos[videoID] = info
	return info != nil, nil
}

func (s *storedDepth) read(ctx context.Context, videoID int64, idx int32) (frameDepth, error) {
	s.mu.Lock()
	info := s.infos[videoID]
	s.mu.Unlock()
	m, err := depth.Read(ctx, s.p.Store, videoID, idx, info.Scale)
	if err != nil {
		return frameDepth{}, fmt.Errorf("read video %d frame %d's depth: %w", videoID, idx, err)
	}
	return frameDepth{m: m, width: float64(info.FrameWidth), height: float64(info.FrameHeight)}, nil
}

// depthReads is how many frames' depth a request decodes at once.
const depthReads = 4

func (s *Service) ListModelTrialDistances(ctx context.Context, req *krillv1.ListModelTrialDistancesRequest) (*krillv1.ListModelTrialDistancesResponse, error) {
	return s.listTrialDistances(ctx, req, &storedDepth{p: s.p, infos: map[int64]*depth.Info{}})
}

func (s *Service) listTrialDistances(ctx context.Context, req *krillv1.ListModelTrialDistancesRequest, src depthSource) (*krillv1.ListModelTrialDistancesResponse, error) {
	run, err := s.runTrialBoxes(ctx, req.GetTrainingRunId(), req.GetVideoId(), 0)
	if err != nil {
		return nil, err
	}
	out := &krillv1.ListModelTrialDistancesResponse{
		MinConfidence: run.minConfidence,
		LabeledFrames: int32(len(run.frames)), //nolint:gosec // frame counts fit in int32
	}
	ready := map[int64]bool{}
	for _, f := range run.frames {
		if _, ok := ready[f.VideoID]; ok {
			continue
		}
		if ready[f.VideoID], err = src.ready(ctx, f.VideoID); err != nil {
			return nil, rpc.Internal(err, "check depth")
		}
	}

	// The band of each frame's verified and model boxes, decoding only the
	// depth of frames with a box.
	refBands := make([][]int, len(run.frames))
	ansBands := make([][]int, len(run.frames))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(depthReads)
	for i, f := range run.frames {
		refs, answers := run.refs[f.FrameID], run.answers[f.FrameID]
		if !ready[f.VideoID] {
			out.FramesWithoutDepth++
			refBands[i], ansBands[i] = unknownBands(len(refs)), unknownBands(len(answers))
			continue
		}
		if len(refs)+len(answers) == 0 {
			continue
		}
		g.Go(func() error {
			d, err := src.read(gctx, f.VideoID, f.FrameIdx)
			if err != nil {
				return err
			}
			refBands[i], ansBands[i] = d.bands(refs), d.bands(answers)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, rpc.Internal(err, "read depth")
	}

	byBand := make([]tallies, unknownBand+1)
	for i := range byBand {
		byBand[i] = tallies{}
	}
	for i, f := range run.frames {
		scoreFrame(run.refs[f.FrameID], run.answers[f.FrameID], run.sizes[f.FrameID],
			func(j int) tallies { return byBand[refBands[i][j]] },
			func(j int) tallies { return byBand[ansBands[i][j]] })
	}
	r := s.p.trialReader(s.p.q)
	for i, byType := range byBand {
		if len(byType) == 0 {
			continue
		}
		b := &krillv1.ModelTrialBand{}
		if i < unknownBand {
			lo := distanceBands[i]
			b.MinM = &lo
			if i+1 < unknownBand {
				hi := distanceBands[i+1]
				b.MaxM = &hi
			}
		}
		var all tally
		if b.Classes, all, err = r.classList(ctx, byType, nil); err != nil {
			return nil, rpc.Internal(err, "list trial distances")
		}
		b.All = all.class(0, "")
		out.Bands = append(out.Bands, b)
	}
	return out, nil
}

func unknownBands(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = unknownBand
	}
	return out
}
