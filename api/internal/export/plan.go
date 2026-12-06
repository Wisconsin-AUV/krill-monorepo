// Package export plans and writes YOLO datasets.
package export

import (
	"cmp"
	"math/bits"
	"slices"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/taxonomy"
	"github.com/wauv/krill/api/internal/video"
)

const (
	splitTrain = "train"
	splitVal   = "val"
	splitTest  = video.SplitTest
	splitAuto  = "auto"
)

type Options struct {
	ValFraction   float64
	Stride        int
	Dedup         bool
	DedupDistance int
	// ThinStill keeps a frame of a run of Still frames only every
	// StillSeconds, or sooner when its dHash differs from the run's last kept
	// frame by more than stillDistance bits.
	ThinStill    bool
	StillSeconds float64
	// AugmentedCopies are written of each train image.
	AugmentedCopies int
	// RightEye adds the right eye of each frame of a stereo video.
	RightEye   bool
	DropBlurry bool
}

type LabelType struct {
	ID         int64
	Name       string
	Color      string
	Attributes []taxonomy.Attribute
	Oriented   bool
	Pose       taxonomy.Pose
	// Size is the object's longest side in meters, 0 when unknown.
	Size float64
}

type Video struct {
	ID    int64
	Name  string
	Split string
	// FieldOfView is horizontal, underwater, in degrees, 0 when unknown.
	FieldOfView float64
	// Stereo videos have a right eye rectified to the left one, corrected
	// with ProfileID.
	Stereo    bool
	ProfileID int64
}

type Frame struct {
	ID      int64
	VideoID int64
	ClipID  int64
	Idx     int32
	Taken   int64 // capture time in ns, for cameras that record it
	Still   bool  // the camera's IMU says it was still around Taken
	PHash   uint64
	Status  string
	Blurry  bool
}

type Box struct {
	ID         int64
	FrameID    int64
	X, Y, W, H float64
	// Corners are x1, y1, ..., x4, y4, or nil for an unrotated box.
	Corners []float64
	// Keypoints are x, y, visibility triples, or nil when none is labeled.
	Keypoints []float64
	Status    string
	// TrackUnconfirmed is set when the last box of the box's track is still a
	// proposal.
	TrackUnconfirmed bool
	TypeID           int64
	Attributes       map[string]string
	// Right is the box in the right eye, or nil when it hasn't been looked
	// for there.
	Right *RightBox
}

// RightBox is a box as the GPU worker found it in the right eye.
type RightBox struct {
	X, Y, W, H float64
	Corners    []float64
	Keypoints  []float64
	// Dropped says why the box wasn't found, and is empty when it was.
	Dropped string
}

type ItemBox struct {
	Class      int
	X, Y, W, H float64
	// Corners are only kept for boxes of oriented types.
	Corners []float64
	// Keypoints are the plan's number of x, y, visibility triples, with
	// unlabeled ones for keypoints the box's type doesn't have.
	Keypoints []float64
}

type Item struct {
	Frame Frame
	Split string
	Boxes []ItemBox
	// Right items are the right eye of Frame.
	Right bool
}

// PendingFrame is a frame of a stereo video with boxes not yet looked for in
// its right eye.
type PendingFrame struct {
	Frame     Frame
	ProfileID int64
	Boxes     []Box
}

type Plan struct {
	Classes []string
	// ClassColors are the colors of each class's label type, and ClassSizes
	// their sizes.
	ClassColors []string
	ClassSizes  []float64
	Items       []Item
	Stats       *krillv1.ExportStats
	// Oriented plans are written as YOLO-OBB.
	Oriented bool
	// Keypoints plans are written as YOLO-pose with this many keypoints per
	// box, which FlipIdx says how to swap when an image is mirrored.
	Keypoints int
	FlipIdx   []int
	// Copies is how many augmented copies of each train item are written,
	// with Augmentation.
	Copies       int
	Augmentation *krillv1.Augmentation
	// Distractors are the object keys of distractor images to paste objects
	// onto.
	Distractors []string
	// Videos are those the items come from.
	Videos []Video
	// Depth writes each train image's depth beside it, where its video has
	// depth, for the underwater augmentation in training.
	Depth bool
	// RightPending are the frames whose right eye is left out until their
	// boxes are looked for there.
	RightPending []PendingFrame
}

type videoPlan struct {
	video Video
	items []Item
	boxes int
}

// Build decides which frames go into the dataset and in which split.
// Frames arrive ordered by video and index.
func Build(opts Options, types []LabelType, videos []Video, frames []Frame, boxes []Box) Plan {
	stats := &krillv1.ExportStats{}
	classIDs := map[string]int{}
	var classes, colors []string
	var sizes []float64
	typesByID := map[int64]LabelType{}
	oriented := false
	for _, t := range types {
		typesByID[t.ID] = t
		oriented = oriented || t.Oriented
		stats.Keypoints = max(stats.Keypoints, int32(t.Pose.Count())) //nolint:gosec // keypoints per type are capped
		for _, c := range taxonomy.Classes(t.Name, t.Attributes) {
			classIDs[c] = len(classes)
			classes = append(classes, c)
			colors = append(colors, t.Color)
			sizes = append(sizes, t.Size)
		}
	}

	// A pose export has no room for corners, so oriented types export their
	// bounds.
	stats.Oriented = oriented && stats.Keypoints == 0
	k := int(stats.Keypoints)

	boxesByFrame := map[int64][]Box{}
	for _, b := range boxes {
		boxesByFrame[b.FrameID] = append(boxesByFrame[b.FrameID], b)
	}
	framesByVideo := map[int64][]Frame{}
	for _, f := range frames {
		framesByVideo[f.VideoID] = append(framesByVideo[f.VideoID], f)
	}

	itemBox := func(b Box, t LabelType, x, y, w, h float64, corners, keypoints []float64) ItemBox {
		ib := ItemBox{
			Class: classIDs[taxonomy.ClassName(t.Name, t.Attributes, b.Attributes)],
			X:     x, Y: y, W: w, H: h,
		}
		if stats.Oriented && t.Oriented {
			ib.Corners = corners
		}
		if k > 0 {
			ib.Keypoints = make([]float64, 3*k)
			copy(ib.Keypoints, keypoints[:min(len(keypoints), 3*t.Pose.Count())])
		}
		return ib
	}

	var pending []PendingFrame
	stride := max(opts.Stride, 1)
	plans := make([]videoPlan, 0, len(videos))
	for _, v := range videos {
		vp := videoPlan{video: v}
		eligible := 0
		var lastHash uint64
		haveLast := false
		// run is the last frame kept from the still run the loop is in.
		var run *Frame

	frameLoop:
		for _, f := range framesByVideo[v.ID] {
			if f.Status == "unlabeled" {
				stats.UnlabeledFrames++
				continue
			}
			item := Item{Frame: f}
			right := Item{Frame: f, Right: true}
			var unmatched []Box
			dropped := false
			for _, b := range boxesByFrame[f.ID] {
				if b.Status == "proposed" || b.TrackUnconfirmed {
					stats.UnverifiedFrames++
					continue frameLoop
				}
				t, ok := typesByID[b.TypeID]
				if !ok || !taxonomy.Complete(t.Attributes, b.Attributes) {
					stats.IncompleteFrames++
					continue frameLoop
				}
				item.Boxes = append(item.Boxes, itemBox(b, t, b.X, b.Y, b.W, b.H, b.Corners, b.Keypoints))
				switch r := b.Right; {
				case r == nil:
					unmatched = append(unmatched, b)
				case r.Dropped != "":
					dropped = true
				default:
					right.Boxes = append(right.Boxes, itemBox(b, t, r.X, r.Y, r.W, r.H, r.Corners, r.Keypoints))
				}
			}

			if opts.DropBlurry && f.Blurry {
				stats.BlurrySkipped++
				continue
			}
			eligible++
			if !f.Still {
				run = nil
			}
			if (eligible-1)%stride != 0 {
				stats.StrideSkipped++
				continue
			}
			if opts.Dedup && haveLast && bits.OnesCount64(f.PHash^lastHash) <= opts.DedupDistance {
				stats.DuplicateSkipped++
				continue
			}
			lastHash, haveLast = f.PHash, true
			// Thinning drops frames only after dedup has seen them, so frames
			// while the camera moves are picked exactly as without it.
			if opts.ThinStill && f.Still {
				if run != nil && float64(f.Taken-run.Taken) < opts.StillSeconds*1e9 &&
					bits.OnesCount64(f.PHash^run.PHash) <= stillDistance {
					stats.StillSkipped++
					continue
				}
				run = &f
			}
			vp.items = append(vp.items, item)
			vp.boxes += len(item.Boxes)
			if !opts.RightEye || !v.Stereo {
				continue
			}
			switch {
			case dropped:
				stats.RightDropped++
			case len(unmatched) > 0:
				stats.RightPending++
				pending = append(pending, PendingFrame{Frame: f, ProfileID: v.ProfileID, Boxes: unmatched})
			default:
				stats.RightImages++
				stats.RightBoxes += int32(len(right.Boxes)) //nolint:gosec // box counts fit in int32
				vp.items = append(vp.items, right)
				vp.boxes += len(right.Boxes)
			}
		}
		plans = append(plans, vp)
	}

	splits := assignSplits(plans, opts.ValFraction)

	type coverage struct{ clips, videos map[int64]bool }
	cover := make([]coverage, len(classes))
	classStats := make([]*krillv1.ExportClassStats, len(classes))
	for i, name := range classes {
		classStats[i] = &krillv1.ExportClassStats{Id: int32(i), Name: name} //nolint:gosec // class counts are capped by taxonomy
		cover[i] = coverage{clips: map[int64]bool{}, videos: map[int64]bool{}}
	}

	var items []Item
	var planned []Video
	for _, vp := range plans {
		split := splits[vp.video.ID]
		stats.Videos = append(stats.Videos, &krillv1.ExportVideoStats{
			VideoId: vp.video.ID,
			Name:    vp.video.Name,
			Split:   split,
			Pinned:  vp.video.Split != splitAuto,
			Images:  int32(len(vp.items)), //nolint:gosec // frame counts fit in int32
			Boxes:   int32(vp.boxes),      //nolint:gosec // box counts fit in int32
		})
		if len(vp.items) > 0 {
			planned = append(planned, vp.video)
		}
		for _, it := range vp.items {
			it.Split = split
			items = append(items, it)
			if len(it.Boxes) == 0 {
				stats.NegativeImages++
			}
			switch split {
			case splitVal:
				stats.ValImages++
			case splitTest:
				stats.TestImages++
			default:
				stats.TrainImages++
			}
			for _, b := range it.Boxes {
				cs := classStats[b.Class]
				switch split {
				case splitVal:
					stats.ValBoxes++
					cs.ValBoxes++
				case splitTest:
					stats.TestBoxes++
					cs.TestBoxes++
				default:
					stats.TrainBoxes++
					cs.TrainBoxes++
				}
				cover[b.Class].clips[it.Frame.ClipID] = true
				cover[b.Class].videos[it.Frame.VideoID] = true
			}
		}
	}
	for i, cs := range classStats {
		cs.Clips = int32(len(cover[i].clips))   //nolint:gosec // clip counts fit in int32
		cs.Videos = int32(len(cover[i].videos)) //nolint:gosec // video counts fit in int32
	}
	stats.Classes = classStats
	copies := max(opts.AugmentedCopies, 0)
	stats.AugmentedImages = stats.TrainImages * int32(copies) //nolint:gosec // copies are at most maxAugmentedCopies

	return Plan{
		Classes: classes, ClassColors: colors, ClassSizes: sizes, Items: items, Stats: stats, Oriented: stats.Oriented,
		Keypoints: k, FlipIdx: flipIdx(types, k), Copies: copies, Videos: planned, RightPending: pending,
	}
}

// flipIdx maps each keypoint slot to the one it swaps with when an image is
// mirrored, by the first type with that slot. Types that disagree can make
// two slots swap with one, so a slot whose partner doesn't swap back keeps
// its place.
func flipIdx(types []LabelType, k int) []int {
	if k == 0 {
		return nil
	}
	out := make([]int, k)
	for i := range out {
		out[i] = i
		for _, t := range types {
			if i < t.Pose.Count() {
				out[i] = t.Pose.Mirror(i)
				break
			}
		}
	}
	for i, j := range slices.Clone(out) {
		if out[j] != i {
			out[i] = i
		}
	}
	return out
}

// assignSplits keeps pinned videos where they are, then fills val with
// unpinned videos, largest first, while they fit under the target share. If
// that leaves val empty, the smallest unpinned video goes to val so there is
// always something to validate on when there are at least two videos.
// Held-out test videos are left out of the share entirely.
func assignSplits(plans []videoPlan, valFraction float64) map[int64]string {
	out := map[int64]string{}
	total, val, withImages := 0, 0, 0
	var auto []videoPlan
	for _, vp := range plans {
		if video.HeldOut(vp.video.Split) {
			out[vp.video.ID] = splitTest
			continue
		}
		n := len(vp.items)
		total += n
		if n > 0 {
			withImages++
		}
		switch vp.video.Split {
		case splitVal:
			out[vp.video.ID] = splitVal
			val += n
		case splitTrain:
			out[vp.video.ID] = splitTrain
		default:
			out[vp.video.ID] = splitTrain
			auto = append(auto, vp)
		}
	}
	if valFraction <= 0 {
		return out
	}

	slices.SortStableFunc(auto, func(a, b videoPlan) int {
		if c := cmp.Compare(len(b.items), len(a.items)); c != 0 {
			return c
		}
		return cmp.Compare(a.video.ID, b.video.ID)
	})
	target := valFraction * float64(total)
	for _, vp := range auto {
		if n := len(vp.items); n > 0 && float64(val+n) <= target {
			out[vp.video.ID] = splitVal
			val += n
		}
	}
	if val == 0 && withImages >= 2 {
		for i := len(auto) - 1; i >= 0; i-- {
			if len(auto[i].items) > 0 {
				out[auto[i].video.ID] = splitVal
				break
			}
		}
	}
	return out
}
