package pipeline

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/depth"
)

func TestBandOf(t *testing.T) {
	for _, c := range []struct {
		z    float64
		want int
	}{{0.3, 0}, {1, 1}, {1.99, 1}, {2.5, 2}, {4.9, 3}, {5, 4}, {30, 4}} {
		if got := bandOf(c.z); got != c.want {
			t.Errorf("bandOf(%v) = %d, want %d", c.z, got, c.want)
		}
	}
}

// fakeDepth gives every frame of a ready video the same 100x100 map: 0.8 m
// on the left half, 2.5 m on the right, and invalid along the bottom.
type fakeDepth struct {
	isReady bool
	reads   atomic.Int32
}

func (d *fakeDepth) ready(context.Context, int64) (bool, error) { return d.isReady, nil }

func (d *fakeDepth) read(context.Context, int64, int32) (frameDepth, error) {
	d.reads.Add(1)
	m := &depth.Map{Width: 100, Height: 100, Scale: 1, MM: make([]uint16, 100*100), Invalid: make([]uint8, 100*100)}
	for y := range 100 {
		for x := range 100 {
			k := y*100 + x
			switch {
			case y >= 80:
				m.Invalid[k] = depth.InvalidLowConfidence
			case x < 50:
				m.MM[k] = 800
			default:
				m.MM[k] = 2500
			}
		}
	}
	return frameDepth{m: m, width: 100, height: 100}, nil
}

func TestListModelTrialDistances(t *testing.T) {
	f := newTrialFixture(t, 4)
	fr := f.frames
	for i, status := range []string{"labeled", "empty", "labeled"} {
		if _, err := f.pool.Exec(f.ctx, `UPDATE frames SET status = $2 WHERE id = $1`, fr[i].ID, status); err != nil {
			t.Fatal(err)
		}
	}
	verified := func(labelType int64, x, y float64) {
		t.Helper()
		track := scalar[int64](t, f.pool, `INSERT INTO tracks (clip_id, label_type_id) VALUES ($1, $2) RETURNING id`, f.clipID, labelType)
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO annotations (track_id, frame_id, x, y, width, height, status) VALUES ($1, $2, $3, $4, 0.2, 0.2, 'verified')`,
			track, fr[0].ID, x, y); err != nil {
			t.Fatal(err)
		}
	}
	verified(f.buoy, 0.1, 0.1) // near, matched
	verified(f.buoy, 0.6, 0.1) // 2.5 m, missed
	verified(f.gate, 0.1, 0.8) // no valid depth, matched
	id := f.trial(t, "succeeded")
	model := func(frame int, class int, x, y float64) {
		t.Helper()
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO model_trial_boxes (trial_id, frame_id, class, x, y, width, height, confidence) VALUES ($1, $2, $3, $4, $5, 0.2, 0.2, 0.9)`,
			id, fr[frame].ID, class, x, y); err != nil {
			t.Fatal(err)
		}
	}
	model(0, 0, 0.1, 0.1)  // on the near buoy
	model(0, 2, 0.1, 0.8)  // on the gate
	model(0, 0, 0.6, 0.45) // extra at 2.5 m
	model(1, 0, 0.1, 0.4)  // extra at 0.8 m on an empty frame
	model(3, 0, 0.6, 0.1)  // frame not done

	type counts struct{ matched, missed, extra int32 }
	type band struct {
		// -1 when unset.
		lo, hi float64
		all    counts
		buoys  counts
		gates  counts
	}
	edge := func(v *float64) float64 {
		if v == nil {
			return -1
		}
		return *v
	}
	list := func(src *fakeDepth) (*krillv1.ListModelTrialDistancesResponse, []band) {
		t.Helper()
		res, err := NewService(f.p).listTrialDistances(f.ctx, &krillv1.ListModelTrialDistancesRequest{TrainingRunId: f.runID}, src)
		if err != nil {
			t.Fatal(err)
		}
		of := func(c *krillv1.ModelTrialClass) counts {
			return counts{c.GetMatched(), c.GetMissed(), c.GetExtra()}
		}
		var out []band
		for _, b := range res.GetBands() {
			got := band{lo: edge(b.MinM), hi: edge(b.MaxM), all: of(b.GetAll())}
			for _, c := range b.GetClasses() {
				switch c.GetLabelTypeId() {
				case f.buoy:
					got.buoys = of(c)
				case f.gate:
					got.gates = of(c)
				}
			}
			out = append(out, got)
		}
		return res, out
	}

	src := &fakeDepth{isReady: true}
	res, got := list(src)
	want := []band{
		{lo: 0, hi: 1, all: counts{1, 0, 1}, buoys: counts{1, 0, 1}},
		{lo: 2, hi: 3, all: counts{0, 1, 1}, buoys: counts{0, 1, 1}},
		{lo: -1, hi: -1, all: counts{1, 0, 0}, gates: counts{1, 0, 0}},
	}
	if !slices.Equal(got, want) {
		t.Errorf("bands = %+v, want %+v", got, want)
	}
	if res.GetLabeledFrames() != 3 || res.GetFramesWithoutDepth() != 0 || res.GetMinConfidence() != 0.25 {
		t.Errorf("%d labeled frames, %d without depth, at %v, want 3, 0, 0.25", res.GetLabeledFrames(), res.GetFramesWithoutDepth(), res.GetMinConfidence())
	}
	if src.reads.Load() != 2 {
		t.Errorf("read %d frames' depth, want only the 2 with boxes", src.reads.Load())
	}

	// Without depth every box goes in the unknown band.
	src = &fakeDepth{}
	res, got = list(src)
	want = []band{{lo: -1, hi: -1, all: counts{2, 1, 2}, buoys: counts{1, 1, 2}, gates: counts{1, 0, 0}}}
	if !slices.Equal(got, want) || res.GetFramesWithoutDepth() != 3 || src.reads.Load() != 0 {
		t.Errorf("without depth: bands = %+v with %d frames without depth after %d reads, want %+v, 3, 0", got, res.GetFramesWithoutDepth(), src.reads.Load(), want)
	}
}
