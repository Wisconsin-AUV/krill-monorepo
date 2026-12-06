package export

import (
	"slices"
	"testing"

	"github.com/wauv/krill/api/internal/taxonomy"
)

func frames(videoID, clipID int64, n int, status string, hash func(int) uint64) []Frame {
	out := make([]Frame, n)
	for i := range out {
		out[i] = Frame{
			ID:      videoID*1000 + int64(i),
			VideoID: videoID,
			ClipID:  clipID,
			Idx:     int32(i), //nolint:gosec // test sizes are small
			PHash:   hash(i),
			Status:  status,
		}
	}
	return out
}

func distinct(i int) uint64 { return uint64(i) * 0x5555_5555_5555_5555 } //nolint:gosec // test indexes are non-negative

func TestBuildFiltersFrames(t *testing.T) {
	types := []LabelType{
		{ID: 1, Name: "gate", Size: 3},
		{ID: 2, Name: "hole", Size: 0.2, Attributes: []taxonomy.Attribute{{Name: "size", Options: []string{"big", "small"}}}},
	}
	videos := []Video{{ID: 1, Name: "a", Split: "train", FieldOfView: 72}, {ID: 2, Name: "empty"}}
	fs := frames(1, 10, 7, "labeled", distinct)
	fs[5].Status = "unlabeled"
	boxes := []Box{
		{FrameID: fs[0].ID, TypeID: 1, X: 0.1, Y: 0.1, W: 0.2, H: 0.2, Status: "verified"},
		{FrameID: fs[1].ID, TypeID: 2, Attributes: map[string]string{"size": "small"}, W: 0.1, H: 0.1, Status: "verified"},
		{FrameID: fs[2].ID, TypeID: 2, Attributes: map[string]string{}, W: 0.1, H: 0.1, Status: "verified"},
		{FrameID: fs[3].ID, TypeID: 1, W: 0.1, H: 0.1, Status: "proposed"},
		{FrameID: fs[6].ID, TypeID: 1, W: 0.1, H: 0.1, Status: "verified", TrackUnconfirmed: true},
	}

	p := Build(Options{Stride: 1}, types, videos, fs, boxes)

	if got, want := p.Classes, []string{"gate", "hole-big", "hole-small"}; len(got) != len(want) || got[2] != want[2] {
		t.Fatalf("classes = %v, want %v", got, want)
	}
	if want := []float64{3, 0.2, 0.2}; !slices.Equal(p.ClassSizes, want) {
		t.Errorf("class sizes = %v, want %v", p.ClassSizes, want)
	}
	if len(p.Videos) != 1 || p.Videos[0].FieldOfView != 72 {
		t.Errorf("videos = %+v, want only the one with frames", p.Videos)
	}
	s := p.Stats
	if s.TrainImages != 3 || s.UnlabeledFrames != 1 || s.IncompleteFrames != 1 || s.UnverifiedFrames != 2 {
		t.Errorf("stats = %+v", s)
	}
	if s.NegativeImages != 1 {
		t.Errorf("negatives = %d, want 1", s.NegativeImages)
	}
	if p.Items[1].Boxes[0].Class != 2 {
		t.Errorf("hole-small class id = %d, want 2", p.Items[1].Boxes[0].Class)
	}
	if s.Classes[0].Clips != 1 || s.Classes[0].Videos != 1 || s.Classes[1].TrainBoxes != 0 {
		t.Errorf("class stats = %+v", s.Classes)
	}
}

func TestBuildStrideAndDedup(t *testing.T) {
	videos := []Video{{ID: 1, Split: "train"}}

	p := Build(Options{Stride: 3}, nil, videos, frames(1, 1, 10, "empty", distinct), nil)
	if p.Stats.TrainImages != 4 || p.Stats.StrideSkipped != 6 {
		t.Errorf("stride: images %d skipped %d, want 4 and 6", p.Stats.TrainImages, p.Stats.StrideSkipped)
	}

	same := func(i int) uint64 {
		if i < 5 {
			return 0
		}
		return ^uint64(0)
	}
	p = Build(Options{Stride: 1, Dedup: true, DedupDistance: 4}, nil, videos, frames(1, 1, 10, "empty", same), nil)
	if p.Stats.TrainImages != 2 || p.Stats.DuplicateSkipped != 8 {
		t.Errorf("dedup: images %d skipped %d, want 2 and 8", p.Stats.TrainImages, p.Stats.DuplicateSkipped)
	}
}

func TestBuildDropsBlurryFrames(t *testing.T) {
	videos := []Video{{ID: 1, Split: "train"}}
	fs := frames(1, 1, 10, "empty", distinct)
	for _, i := range []int{1, 2, 7} {
		fs[i].Blurry = true
	}

	p := Build(Options{Stride: 1}, nil, videos, fs, nil)
	if p.Stats.TrainImages != 10 || p.Stats.BlurrySkipped != 0 {
		t.Errorf("kept: images %d skipped %d, want 10 and 0", p.Stats.TrainImages, p.Stats.BlurrySkipped)
	}

	p = Build(Options{Stride: 2, DropBlurry: true}, nil, videos, fs, nil)
	var kept []int32
	for _, it := range p.Items {
		kept = append(kept, it.Frame.Idx)
	}
	// The stride counts only the frames left after the blurry ones.
	if want := []int32{0, 4, 6, 9}; !slices.Equal(kept, want) || p.Stats.BlurrySkipped != 3 || p.Stats.StrideSkipped != 3 {
		t.Errorf("dropped: kept %v, blurry %d, stride %d; want %v, 3, 3", kept, p.Stats.BlurrySkipped, p.Stats.StrideSkipped, want)
	}
}

func TestBuildTestSplit(t *testing.T) {
	types := []LabelType{{ID: 1, Name: "gate"}}
	videos := []Video{{ID: 1, Split: "auto"}, {ID: 2, Split: "auto"}, {ID: 3, Split: "test"}}
	fs := append(frames(1, 1, 6, "empty", distinct), frames(2, 2, 4, "empty", distinct)...)
	fs = append(fs, frames(3, 3, 6, "labeled", func(int) uint64 { return 0 })...)
	var boxes []Box
	for _, f := range fs[10:] {
		boxes = append(boxes, Box{FrameID: f.ID, TypeID: 1, W: 0.1, H: 0.1, Status: "verified"})
	}

	p := Build(Options{ValFraction: 0.5, Stride: 2, Dedup: true, DedupDistance: 4}, types, videos, fs, boxes)

	s := p.Stats
	if s.TestImages != 1 || s.TestBoxes != 1 || s.Classes[0].TestBoxes != 1 || s.Classes[0].TrainBoxes != 0 {
		t.Errorf("test split: %+v", s)
	}
	if s.StrideSkipped != 3+2+3 || s.DuplicateSkipped != 2 {
		t.Errorf("stride %d dedup %d, want 8 and 2", s.StrideSkipped, s.DuplicateSkipped)
	}
	if s.TrainImages != 3 || s.ValImages != 2 {
		t.Errorf("train %d val %d, want 3 and 2", s.TrainImages, s.ValImages)
	}
	for _, it := range p.Items {
		if (it.Frame.VideoID == 3) != (it.Split == "test") {
			t.Errorf("video %d frame %d in %s", it.Frame.VideoID, it.Frame.Idx, it.Split)
		}
	}
}

func TestAssignSplits(t *testing.T) {
	plan := func(id int64, split string, n int) videoPlan {
		return videoPlan{video: Video{ID: id, Split: split}, items: make([]Item, n)}
	}
	tests := []struct {
		name  string
		plans []videoPlan
		frac  float64
		want  map[int64]string
	}{
		{
			"balances toward target",
			[]videoPlan{plan(1, "auto", 50), plan(2, "auto", 30), plan(3, "auto", 20)},
			0.2,
			map[int64]string{1: "train", 2: "train", 3: "val"},
		},
		{
			"pinned val counts toward target",
			[]videoPlan{plan(1, "val", 20), plan(2, "auto", 50), plan(3, "auto", 30)},
			0.2,
			map[int64]string{1: "val", 2: "train", 3: "train"},
		},
		{
			"zero fraction keeps everything in train",
			[]videoPlan{plan(1, "auto", 10), plan(2, "auto", 10)},
			0,
			map[int64]string{1: "train", 2: "train"},
		},
		{
			"every video larger than target still fills val",
			[]videoPlan{plan(1, "auto", 60), plan(2, "auto", 40)},
			0.2,
			map[int64]string{1: "train", 2: "val"},
		},
		{
			"test video is left out of the val share",
			[]videoPlan{plan(1, "test", 80), plan(2, "auto", 50), plan(3, "auto", 30), plan(4, "auto", 20)},
			0.2,
			map[int64]string{1: "test", 2: "train", 3: "train", 4: "val"},
		},
		{
			"test video does not count toward the val fallback",
			[]videoPlan{plan(1, "test", 10), plan(2, "auto", 100)},
			0.2,
			map[int64]string{1: "test", 2: "train"},
		},
		{
			"single video goes to train",
			[]videoPlan{plan(1, "auto", 100)},
			0.2,
			map[int64]string{1: "train"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := assignSplits(tt.plans, tt.frac)
			for id, want := range tt.want {
				if got[id] != want {
					t.Errorf("video %d = %s, want %s (all %v)", id, got[id], want, got)
				}
			}
		})
	}
}

func TestBuildPose(t *testing.T) {
	mirror := func(i int32) *int32 { return &i }
	types := []LabelType{
		{ID: 1, Name: "gate", Oriented: true},
		{ID: 2, Name: "bin", Pose: taxonomy.Pose{Keypoints: []taxonomy.Keypoint{{Name: "l", Mirror: mirror(1)}, {Name: "r", Mirror: mirror(0)}}}},
		{ID: 3, Name: "torpedo", Pose: taxonomy.Pose{Keypoints: []taxonomy.Keypoint{{Name: "a"}, {Name: "b"}, {Name: "c"}}}},
	}
	videos := []Video{{ID: 1, Name: "a", Split: "train"}}
	fs := frames(1, 10, 1, "labeled", distinct)
	boxes := []Box{
		{FrameID: fs[0].ID, TypeID: 1, X: 0.1, Y: 0.1, W: 0.2, H: 0.2, Corners: []float64{0.2, 0.1, 0.3, 0.2, 0.2, 0.3, 0.1, 0.2}, Status: "verified"},
		// Labeled before the type had its second keypoint.
		{FrameID: fs[0].ID, TypeID: 2, X: 0.5, Y: 0.5, W: 0.2, H: 0.2, Keypoints: []float64{0.55, 0.6, 2}, Status: "verified"},
	}

	p := Build(Options{Stride: 1}, types, videos, fs, boxes)

	if p.Oriented || p.Stats.Oriented || p.Keypoints != 3 || p.Stats.Keypoints != 3 {
		t.Fatalf("oriented %v, keypoints %d, want a pose plan with 3", p.Oriented, p.Keypoints)
	}
	got := p.Items[0].Boxes
	if got[0].Corners != nil || !slices.Equal(got[0].Keypoints, make([]float64, 9)) {
		t.Errorf("oriented box = %+v, want its bounds and unlabeled keypoints", got[0])
	}
	if want := []float64{0.55, 0.6, 2, 0, 0, 0, 0, 0, 0}; !slices.Equal(got[1].Keypoints, want) {
		t.Errorf("keypoints = %v, want %v", got[1].Keypoints, want)
	}
	if want := []int{1, 0, 2}; !slices.Equal(p.FlipIdx, want) {
		t.Errorf("flip_idx = %v, want %v", p.FlipIdx, want)
	}
}

func TestBuildRightEye(t *testing.T) {
	mirror := func(i int32) *int32 { return &i }
	types := []LabelType{{ID: 1, Name: "bin", Pose: taxonomy.Pose{Keypoints: []taxonomy.Keypoint{{Name: "l", Mirror: mirror(1)}, {Name: "r", Mirror: mirror(0)}}}}}
	// Two stereo videos, so one goes to val, and a mono one held out.
	videos := []Video{
		{ID: 1, Split: "auto", Stereo: true, ProfileID: 5},
		{ID: 2, Split: "auto", Stereo: true, ProfileID: 5},
		{ID: 3, Split: "test"},
	}
	fs := frames(1, 1, 6, "labeled", distinct)
	fs = append(fs, frames(2, 2, 2, "labeled", distinct)...)
	fs = append(fs, frames(3, 3, 2, "labeled", distinct)...)
	found := &RightBox{X: 0.05, Y: 0.1, W: 0.2, H: 0.2, Keypoints: []float64{0.1, 0.2, 2, 0.15, 0.2, 1}}
	box := func(id int64, f Frame, right *RightBox) Box {
		return Box{
			ID: id, FrameID: f.ID, TypeID: 1, X: 0.1, Y: 0.1, W: 0.2, H: 0.2, Status: "verified",
			Keypoints: []float64{0.15, 0.2, 2, 0.2, 0.2, 1}, Right: right,
		}
	}
	boxes := []Box{
		box(1, fs[0], found),
		// One box found and one dropped leaves the right eye out.
		box(2, fs[1], found),
		box(3, fs[1], &RightBox{Dropped: "rows differ"}),
		// Not looked for yet.
		box(4, fs[2], nil),
		box(5, fs[3], found),
		box(6, fs[3], nil),
		// fs[4] and fs[5] are negatives, whose right eyes need no boxes.
		box(7, fs[6], found),
		box(8, fs[8], found),
	}

	p := Build(Options{Stride: 1, ValFraction: 0.2, RightEye: true}, types, videos, fs, boxes)

	s := p.Stats
	if s.RightImages != 5 || s.RightBoxes != 2 || s.RightDropped != 1 || s.RightPending != 2 {
		t.Errorf("right images %d boxes %d dropped %d pending %d, want 5, 2, 1, 2", s.RightImages, s.RightBoxes, s.RightDropped, s.RightPending)
	}
	if s.TrainImages != 6+3 || s.ValImages != 2+2 || s.TestImages != 2 || s.NegativeImages != 4+3 {
		t.Errorf("train %d val %d test %d negatives %d, want 9, 4, 2, 7", s.TrainImages, s.ValImages, s.TestImages, s.NegativeImages)
	}
	if len(p.RightPending) != 2 || p.RightPending[0].Frame.ID != fs[2].ID || p.RightPending[1].Boxes[0].ID != 6 || p.RightPending[1].ProfileID != 5 {
		t.Errorf("pending = %+v, want frames 2 and 3 with only their boxes not looked for", p.RightPending)
	}

	left := map[int64]string{}
	for _, it := range p.Items {
		if !it.Right {
			left[it.Frame.ID] = it.Split
		}
	}
	rights := 0
	for i, it := range p.Items {
		if !it.Right {
			continue
		}
		rights++
		if it.Frame.VideoID == 3 {
			t.Errorf("mono video %d got a right eye", it.Frame.VideoID)
		}
		if split, ok := left[it.Frame.ID]; !ok || split != it.Split {
			t.Errorf("right eye of frame %d is in %q, its left eye in %q", it.Frame.ID, it.Split, split)
		}
		if prev := p.Items[i-1]; prev.Right || prev.Frame.ID != it.Frame.ID {
			t.Errorf("right eye of frame %d doesn't follow its left eye", it.Frame.ID)
		}
	}
	if rights != 5 {
		t.Errorf("%d right items, want 5", rights)
	}
	first := p.Items[1]
	if !first.Right || len(first.Boxes) != 1 {
		t.Fatalf("second item = %+v, want the first frame's right eye", first)
	}
	if b := first.Boxes[0]; b.X != 0.05 || !slices.Equal(b.Keypoints, found.Keypoints) {
		t.Errorf("right box = %+v, want the one found there", b)
	}

	p = Build(Options{Stride: 1, ValFraction: 0.2}, types, videos, fs, boxes)
	for _, it := range p.Items {
		if it.Right {
			t.Fatalf("right eye of frame %d exported without the option", it.Frame.ID)
		}
	}
	if p.Stats.RightPending != 0 || p.RightPending != nil {
		t.Errorf("pending without the option: %d", p.Stats.RightPending)
	}
}
