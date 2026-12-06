package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/annotation"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/gold"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
	"github.com/wauv/krill/api/internal/taxonomy"
	"github.com/wauv/krill/api/internal/tracker"
	"github.com/wauv/krill/api/internal/video"
)

const (
	// trialConfidence is the floor the worker drops boxes below. It is low so
	// the browser can try thresholds above it without running the model again.
	trialConfidence = 0.1
	// trialChunk frames go to the worker per task, so the trial shows
	// progress and a cancel stops it within a chunk.
	trialChunk = 64
)

var errTrialStopped = errors.New("model trial was cancelled")

type ModelTrialArgs struct {
	TrialID int64 `json:"trial_id"`
}

func (ModelTrialArgs) Kind() string { return "model_trial" }

func (ModelTrialArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: TrialQueue, MaxAttempts: 1}
}

func trialName(id int64) string {
	return fmt.Sprintf("Model trial %d", id)
}

type ModelTrialWorker struct {
	river.WorkerDefaults[ModelTrialArgs]
	p *Pipeline
}

func (w *ModelTrialWorker) Timeout(*river.Job[ModelTrialArgs]) time.Duration { return prelabelTimeout }

func (w *ModelTrialWorker) Work(ctx context.Context, job *river.Job[ModelTrialArgs]) error {
	id := job.Args.TrialID
	return w.p.workTrial(ctx, id, func(ctx context.Context) error { return w.p.trial(ctx, id) })
}

// workTrial runs a trial so that cancelling it stops run, and records why it
// failed unless it was cancelled.
func (p *Pipeline) workTrial(ctx context.Context, id int64, run func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer p.track("trial", id, cancel)()

	err := run(ctx)
	if err == nil {
		return nil
	}
	bg, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	if row, gerr := p.q.GetModelTrial(bg, id); gerr == nil && row.ModelTrial.Status == "cancelled" {
		return nil
	}
	slog.Error("model trial failed", "model_trial_id", id, "err", err)
	if ferr := p.q.FailModelTrial(bg, db.FailModelTrialParams{ID: id, Error: err.Error()}); ferr != nil {
		return errors.Join(err, fmt.Errorf("record failure: %w", ferr))
	}
	return err
}

func (p *Pipeline) trial(ctx context.Context, id int64) error {
	row, err := p.q.GetModelTrial(ctx, id)
	if err != nil {
		return fmt.Errorf("load trial: %w", err)
	}
	if row.ModelTrial.Status != "queued" {
		return nil
	}
	l, err := p.yoloLabeler(ctx, row.ModelTrial.TrainingRunID, trialConfidence)
	if err != nil {
		return err
	}
	frames, err := p.q.ListClipFrames(ctx, row.ModelTrial.ClipID)
	if err != nil {
		return fmt.Errorf("list frames: %w", err)
	}
	n, err := p.q.RunModelTrial(ctx, db.RunModelTrialParams{
		ID:              id,
		FramesTotal:     int32(len(frames)), //nolint:gosec // frame counts fit in int32
		ConfidenceFloor: trialConfidence,
	})
	if err != nil {
		return fmt.Errorf("mark running: %w", err)
	}
	if n == 0 {
		return nil
	}
	sign := func(ctx context.Context, idx int32) (string, error) {
		return p.Store.PresignGetInternal(ctx, storage.FrameKey(row.VideoID, idx), prelabelURLExpiry)
	}
	if err := p.runTrial(ctx, id, l, frames, sign); err != nil {
		return err
	}
	slog.Info("model trial finished", "model_trial_id", id, "training_run_id", row.ModelTrial.TrainingRunID, "frames", len(frames))
	return nil
}

// runTrial sends frames to the worker a chunk at a time, saving boxes as
// they are reported, then links them into tracks and marks the trial done.
func (p *Pipeline) runTrial(ctx context.Context, id int64, l *labeler, frames []db.Frame, sign func(context.Context, int32) (string, error)) error {
	for start := 0; start < len(frames); start += trialChunk {
		chunk := frames[start:min(start+trialChunk, len(frames))]
		if err := p.runTrialChunk(ctx, id, l, chunk, int32(start), sign); err != nil { //nolint:gosec // frame counts fit in int32
			return err
		}
		n, err := p.q.AdvanceModelTrial(ctx, db.AdvanceModelTrialParams{ID: id, FramesDone: int32(start + len(chunk))}) //nolint:gosec // frame counts fit in int32
		if err != nil {
			return fmt.Errorf("save progress: %w", err)
		}
		if n == 0 {
			return errTrialStopped
		}
	}
	if err := p.linkTrial(ctx, id); err != nil {
		return err
	}
	n, err := p.q.FinishModelTrial(ctx, id)
	if err != nil {
		return fmt.Errorf("finish trial: %w", err)
	}
	if n == 0 {
		return errTrialStopped
	}
	return nil
}

func (p *Pipeline) runTrialChunk(ctx context.Context, id int64, l *labeler, chunk []db.Frame, offset int32, sign func(context.Context, int32) (string, error)) error {
	tid := p.Dispatcher.NextID()
	msg := &krillv1.PrelabelTask{Id: tid, Frames: make([]*krillv1.PrelabelFrame, len(chunk))}
	col := &collector{frames: make(map[int64]bool, len(chunk))}
	for i, f := range chunk {
		url, err := sign(ctx, f.Idx)
		if err != nil {
			return err
		}
		msg.Frames[i] = &krillv1.PrelabelFrame{Id: f.ID, Url: url}
		col.frames[f.ID] = true
	}
	if err := l.task(ctx, msg); err != nil {
		return err
	}
	size := int32(len(chunk)) //nolint:gosec // at most trialChunk
	col.save = func(ctx context.Context, boxes []*krillv1.PrelabelBox, framesDone int32) error {
		if err := p.saveTrialBoxes(ctx, id, l, boxes); err != nil {
			return err
		}
		if framesDone <= 0 {
			return nil
		}
		_, err := p.q.AdvanceModelTrial(ctx, db.AdvanceModelTrialParams{ID: id, FramesDone: offset + min(framesDone, size)})
		return err
	}
	t := tracker.NewTask(tid, tracker.Background, &krillv1.NextTaskResponse{Task: &krillv1.NextTaskResponse_Prelabel{Prelabel: msg}}, 0)
	p.prelabels.Store(tid, col)
	defer p.prelabels.Delete(tid)
	return p.Dispatcher.Run(ctx, t, prelabelPickup)
}

func (p *Pipeline) saveTrialBoxes(ctx context.Context, id int64, l *labeler, boxes []*krillv1.PrelabelBox) error {
	ins := db.InsertModelTrialBoxesParams{TrialID: id}
	for _, b := range boxes {
		tg, ok := l.targets[b.GetLabel()]
		if !ok {
			continue
		}
		x, y, w, h, corners, err := annotation.ClampCorners(b.GetBox(), true)
		if err != nil {
			continue
		}
		ins.FrameIds = append(ins.FrameIds, b.GetFrameId())
		ins.Classes = append(ins.Classes, int32(tg.index)) //nolint:gosec // class counts fit in int32
		ins.Xs = append(ins.Xs, x)
		ins.Ys = append(ins.Ys, y)
		ins.Widths = append(ins.Widths, w)
		ins.Heights = append(ins.Heights, h)
		ins.HasCorners = append(ins.HasCorners, corners != nil)
		if corners == nil {
			corners = make([]float64, 8)
		}
		ins.Corners = append(ins.Corners, corners...)
		kps := b.GetBox().GetKeypoints()
		modelKeypoints, _ := annotation.ClampKeypoints(kps, taxonomy.Pose{Keypoints: make([]taxonomy.Keypoint, len(kps))})
		ins.Keypoints = append(ins.Keypoints, modelKeypoints...)
		ins.KeypointEnds = append(ins.KeypointEnds, int32(len(ins.Keypoints))) //nolint:gosec // a chunk's keypoints fit in int32
		ins.Confidences = append(ins.Confidences, min(max(b.GetConfidence(), 0), 1))
	}
	if len(ins.FrameIds) == 0 {
		return nil
	}
	if _, err := p.q.InsertModelTrialBoxes(ctx, ins); err != nil {
		return fmt.Errorf("save trial boxes: %w", err)
	}
	return nil
}

// linkTrial numbers the trial's boxes into tracks the way pre-labeling links
// its proposals.
func (p *Pipeline) linkTrial(ctx context.Context, id int64) error {
	rows, err := p.q.ListModelTrialBoxes(ctx, id)
	if err != nil {
		return fmt.Errorf("list trial boxes: %w", err)
	}
	dets := make([]detection, len(rows))
	for i, r := range rows {
		dets[i] = detection{
			frameID:  r.FrameID,
			frameIdx: r.FrameIdx,
			box:      annotation.Box{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height},
			conf:     r.Confidence,
			target:   int(r.Class),
		}
	}
	set := db.SetModelTrialTracksParams{TrialID: id}
	for n, group := range linkTracks(dets) {
		for _, i := range group {
			set.Ids = append(set.Ids, rows[i].ID)
			set.Tracks = append(set.Tracks, int32(n+1)) //nolint:gosec // track counts fit in int32
		}
	}
	if len(set.Ids) == 0 {
		return nil
	}
	if err := p.q.SetModelTrialTracks(ctx, set); err != nil {
		return fmt.Errorf("save tracks: %w", err)
	}
	return nil
}

var trialStatuses = map[string]krillv1.ModelTrialStatus{
	"queued":    krillv1.ModelTrialStatus_MODEL_TRIAL_STATUS_QUEUED,
	"running":   krillv1.ModelTrialStatus_MODEL_TRIAL_STATUS_RUNNING,
	"succeeded": krillv1.ModelTrialStatus_MODEL_TRIAL_STATUS_SUCCEEDED,
	"failed":    krillv1.ModelTrialStatus_MODEL_TRIAL_STATUS_FAILED,
	"cancelled": krillv1.ModelTrialStatus_MODEL_TRIAL_STATUS_CANCELLED,
}

func modelTrial(r db.GetModelTrialRow) *krillv1.ModelTrial {
	t := r.ModelTrial
	return &krillv1.ModelTrial{
		Id:              t.ID,
		TrainingRunId:   t.TrainingRunID,
		ClipId:          t.ClipID,
		VideoId:         r.VideoID,
		VideoName:       r.VideoName,
		ClipIndex:       r.ClipIdx,
		Status:          trialStatuses[t.Status],
		FramesTotal:     t.FramesTotal,
		FramesDone:      t.FramesDone,
		ConfidenceFloor: t.ConfidenceFloor,
		Error:           t.Error,
		CreatedBy:       r.CreatedByName,
		CreatedAt:       ts(t.CreatedAt),
		FinishedAt:      ts(t.FinishedAt),
	}
}

// trialReader loads what converting trials needs once per request.
type trialReader struct {
	p       *Pipeline
	q       *db.Queries
	classes map[int64][]classTarget
	names   map[int64]string
	order   []int64
}

func (p *Pipeline) trialReader(q *db.Queries) *trialReader {
	return &trialReader{p: p, q: q, classes: map[int64][]classTarget{}}
}

func (r *trialReader) runClasses(ctx context.Context, runID int64) ([]classTarget, error) {
	if c, ok := r.classes[runID]; ok {
		return c, nil
	}
	row, err := r.q.GetTrainingRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("load run: %w", err)
	}
	c, err := runClasses(row.TrainingRun)
	if err != nil {
		return nil, err
	}
	r.classes[runID] = c
	return c, nil
}

// trial converts row, with its summary once it has succeeded.
func (r *trialReader) trial(ctx context.Context, row db.GetModelTrialRow) (*krillv1.ModelTrial, error) {
	out := modelTrial(row)
	if row.ModelTrial.Status != "succeeded" {
		return out, nil
	}
	classes, err := r.runClasses(ctx, row.ModelTrial.TrainingRunID)
	if err != nil {
		return nil, err
	}
	out.Summary, err = r.summary(ctx, row.ModelTrial, classes)
	return out, err
}

type tally struct {
	matched, correct, missed, extra int
	// posed matches had keypoints labeled on the verified box, with oksSum
	// their keypoint similarity.
	posed  int
	oksSum float64
}

func (t *tally) add(o tally) {
	t.matched += o.matched
	t.correct += o.correct
	t.missed += o.missed
	t.extra += o.extra
	t.posed += o.posed
	t.oksSum += o.oksSum
}

func (t tally) class(labelTypeID int64, name string) *krillv1.ModelTrialClass {
	ratio := func(a, b int) float64 {
		if b == 0 {
			return 0
		}
		return float64(a) / float64(b)
	}
	out := &krillv1.ModelTrialClass{
		LabelTypeId: labelTypeID,
		Name:        name,
		Matched:     int32(t.matched), //nolint:gosec // box counts fit in int32
		Correct:     int32(t.correct), //nolint:gosec // box counts fit in int32
		Missed:      int32(t.missed),  //nolint:gosec // box counts fit in int32
		Extra:       int32(t.extra),   //nolint:gosec // box counts fit in int32
		Precision:   ratio(t.matched, t.matched+t.extra),
		Recall:      ratio(t.matched, t.matched+t.missed),
	}
	if t.posed > 0 {
		oks := t.oksSum / float64(t.posed)
		out.Oks = &oks
	}
	return out
}

func (t tally) wrong() int { return t.matched - t.correct }

func (t tally) errors() int { return t.missed + t.extra + t.wrong() }

type tallies map[int64]*tally

func (m tallies) get(id int64) *tally {
	if m[id] == nil {
		m[id] = &tally{}
	}
	return m[id]
}

// score adds one frame's model boxes, scored against its verified ones, to
// the counts of each box's label type.
func (m tallies) score(ref, ans []gold.Box, frame gold.Frame) {
	in := func(int) tallies { return m }
	scoreFrame(ref, ans, frame, in, in)
}

// scoreFrame scores one frame's model boxes against its verified ones. A
// match or a miss counts in the tallies refIn picks for the verified box, and
// an extra box in those ansIn picks for it.
func scoreFrame(ref, ans []gold.Box, frame gold.Frame, refIn, ansIn func(i int) tallies) {
	res := gold.ScoreSetAttributes(ref, ans, frame)
	matchedRef := make([]bool, len(ref))
	matchedAns := make([]bool, len(ans))
	for _, mt := range res.Matches {
		matchedRef[mt.Reference], matchedAns[mt.Answer] = true, true
		tl := refIn(mt.Reference).get(ref[mt.Reference].LabelTypeID)
		tl.matched++
		if mt.Correct {
			tl.correct++
		}
		if mt.OKS != nil {
			tl.posed++
			tl.oksSum += *mt.OKS
		}
	}
	for i, b := range ref {
		if !matchedRef[i] {
			refIn(i).get(b.LabelTypeID).missed++
		}
	}
	for i, b := range ans {
		if !matchedAns[i] {
			ansIn(i).get(b.LabelTypeID).extra++
		}
	}
}

// frameBoxes groups verified and model boxes by frame, keeping only
// labelType's when it is set, and returns the size of each frame with
// verified boxes.
func frameBoxes(refRows []db.ListDoneVerifiedBoxesRow, ansRows []db.ListDoneTrialBoxesRow, classes []classTarget, labelType int64) (refs, answers map[int64][]gold.Box, sizes map[int64]gold.Frame, err error) {
	refs, answers, sizes = map[int64][]gold.Box{}, map[int64][]gold.Box{}, map[int64]gold.Frame{}
	for _, b := range refRows {
		if labelType != 0 && b.LabelTypeID != labelType {
			continue
		}
		var attrs map[string]string
		if err := json.Unmarshal(b.Attributes, &attrs); err != nil {
			return nil, nil, nil, fmt.Errorf("decode attributes: %w", err)
		}
		refs[b.FrameID] = append(refs[b.FrameID], gold.Box{
			LabelTypeID: b.LabelTypeID, Attributes: attrs, X: b.X, Y: b.Y, Width: b.Width, Height: b.Height,
			Keypoints: b.Keypoints,
		})
		sizes[b.FrameID] = gold.Frame{Width: float64(b.FrameWidth), Height: float64(b.FrameHeight)}
	}
	for _, b := range ansRows {
		if int(b.Class) >= len(classes) || b.Class < 0 {
			continue
		}
		c := classes[b.Class]
		if labelType != 0 && c.LabelTypeID != labelType {
			continue
		}
		answers[b.FrameID] = append(answers[b.FrameID], gold.Box{
			LabelTypeID: c.LabelTypeID, Attributes: c.Attributes, X: b.X, Y: b.Y, Width: b.Width, Height: b.Height,
			Keypoints: b.Keypoints,
		})
	}
	return refs, answers, sizes, nil
}

// summary scores the trial's boxes at the live pre-label threshold against
// the verified boxes on the clip's done frames, or returns nil when none is
// done.
func (r *trialReader) summary(ctx context.Context, t db.ModelTrial, classes []classTarget) (*krillv1.ModelTrialSummary, error) {
	done, err := r.q.ListDoneClipFrames(ctx, t.ClipID)
	if err != nil {
		return nil, fmt.Errorf("list done frames: %w", err)
	}
	if len(done) == 0 {
		return nil, nil
	}
	minConf := float32(r.p.Config().PrelabelConfidence)
	refRows, err := r.q.ListDoneVerifiedBoxes(ctx, t.ClipID)
	if err != nil {
		return nil, fmt.Errorf("list verified boxes: %w", err)
	}
	ansRows, err := r.q.ListDoneTrialBoxes(ctx, db.ListDoneTrialBoxesParams{TrialID: t.ID, MinConfidence: minConf})
	if err != nil {
		return nil, fmt.Errorf("list trial boxes: %w", err)
	}
	refs, answers, sizes, err := frameBoxes(refRows, ansRows, classes, 0)
	if err != nil {
		return nil, err
	}
	byType := tallies{}
	for _, f := range done {
		byType.score(refs[f], answers[f], sizes[f])
	}
	out := &krillv1.ModelTrialSummary{MinConfidence: minConf, LabeledFrames: int32(len(done))} //nolint:gosec // frame counts fit in int32
	var all tally
	if out.Classes, all, err = r.classList(ctx, byType, nil); err != nil {
		return nil, err
	}
	out.All = all.class(0, "")
	return out, nil
}

// classList converts the types in byType that keep accepts, or all of them
// when keep is nil, in label type order, and sums every type into all.
func (r *trialReader) classList(ctx context.Context, byType tallies, keep func(tally) bool) (out []*krillv1.ModelTrialClass, all tally, err error) {
	if err := r.loadNames(ctx); err != nil {
		return nil, tally{}, err
	}
	add := func(id int64, name string) {
		tl := *byType[id]
		all.add(tl)
		if keep == nil || keep(tl) {
			out = append(out, tl.class(id, name))
		}
	}
	for _, id := range r.order {
		if byType[id] != nil {
			add(id, r.names[id])
		}
	}
	// Types deleted since keep their counts under no name.
	for _, id := range slices.Sorted(maps.Keys(byType)) {
		if _, ok := r.names[id]; !ok {
			add(id, "")
		}
	}
	return out, all, nil
}

func (r *trialReader) loadNames(ctx context.Context) error {
	if r.names != nil {
		return nil
	}
	types, err := r.q.ListAllLabelTypes(ctx)
	if err != nil {
		return fmt.Errorf("list label types: %w", err)
	}
	r.names = make(map[int64]string, len(types))
	for _, t := range types {
		r.names[t.ID] = t.Name
		r.order = append(r.order, t.ID)
	}
	return nil
}

func (s *Service) StartModelTrial(ctx context.Context, req *krillv1.StartModelTrialRequest) (*krillv1.StartModelTrialResponse, error) {
	runID, clipID, videoID := req.GetTrainingRunId(), req.GetClipId(), req.GetVideoId()
	if (clipID == 0) == (videoID == 0) {
		return nil, rpc.Invalid("give a clip or a video")
	}
	q := s.p.q
	run, err := q.GetTrainingRun(ctx, runID)
	if err != nil {
		return nil, rpc.DBError(err, "run")
	}
	if run.TrainingRun.Status != "succeeded" {
		return nil, failed("only a finished run's model can be tried")
	}
	var clips []int64
	var v db.Video
	if clipID != 0 {
		if _, err := q.GetClip(ctx, clipID); err != nil {
			return nil, rpc.DBError(err, "clip")
		}
		clips = []int64{clipID}
	} else {
		if v, err = q.GetVideo(ctx, videoID); err != nil {
			return nil, rpc.DBError(err, "video")
		}
		if clips, err = q.ListVideoClipIDs(ctx, videoID); err != nil {
			return nil, rpc.Internal(err, "list clips")
		}
	}

	tx, err := s.p.Pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q = q.WithTx(tx)
	// Queued in clip order, so the worker runs them in that order.
	ids := make([]int64, len(clips))
	queued := 0
	for i, c := range clips {
		var ok bool
		if ids[i], ok, err = s.queueTrial(ctx, tx, q, runID, c); err != nil {
			return nil, rpc.Internal(err, "queue trial")
		}
		if ok {
			queued++
		}
	}
	if queued > 0 {
		entry := audit.Entry{
			Action:     audit.ModelTrialStart,
			TargetType: audit.TargetModelTrial,
			TargetID:   strconv.FormatInt(ids[0], 10),
			TargetName: trialName(ids[0]),
			Details:    map[string]any{"model": runName(runID), "clip_id": clipID},
		}
		if videoID != 0 {
			entry.TargetType, entry.TargetID, entry.TargetName = audit.TargetVideo, strconv.FormatInt(videoID, 10), v.Name
			entry.Details = map[string]any{"model": runName(runID), "video_id": videoID, "clips": queued}
		}
		if err := audit.Record(ctx, q, entry); err != nil {
			return nil, rpc.Internal(err, "record audit entry")
		}
	}
	r := s.p.trialReader(q)
	out := &krillv1.StartModelTrialResponse{Trials: make([]*krillv1.ModelTrial, len(ids))}
	for i, id := range ids {
		row, err := q.GetModelTrial(ctx, id)
		if err != nil {
			return nil, rpc.Internal(err, "load trial")
		}
		if out.Trials[i], err = r.trial(ctx, row); err != nil {
			return nil, rpc.Internal(err, "load trial")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	if clipID != 0 {
		out.Trial = out.Trials[0]
	}
	return out, nil
}

// queueTrial queues the run's trial on clipID and its job, unless a trial
// there is queued, running, or done, and returns the trial's id either way.
func (s *Service) queueTrial(ctx context.Context, tx pgx.Tx, q *db.Queries, runID, clipID int64) (id int64, queued bool, err error) {
	id, err = q.QueueModelTrial(ctx, db.QueueModelTrialParams{TrainingRunID: runID, ClipID: clipID, CreatedBy: caller(ctx)})
	if errors.Is(err, pgx.ErrNoRows) {
		id, err = q.GetModelTrialID(ctx, db.GetModelTrialIDParams{TrainingRunID: runID, ClipID: clipID})
		return id, false, err
	}
	if err != nil {
		return 0, false, err
	}
	if err := q.DeleteModelTrialBoxes(ctx, id); err != nil {
		return 0, false, fmt.Errorf("clear old boxes: %w", err)
	}
	if _, err := s.p.jobs.InsertTx(ctx, tx, ModelTrialArgs{TrialID: id}, nil); err != nil {
		return 0, false, fmt.Errorf("insert job: %w", err)
	}
	return id, true, nil
}

func (s *Service) GetModelTrial(ctx context.Context, req *krillv1.GetModelTrialRequest) (*krillv1.GetModelTrialResponse, error) {
	q := s.p.q
	row, err := q.GetModelTrial(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "trial")
	}
	r := s.p.trialReader(q)
	trial, err := r.trial(ctx, row)
	if err != nil {
		return nil, rpc.Internal(err, "load trial")
	}
	classes, err := r.runClasses(ctx, row.ModelTrial.TrainingRunID)
	if err != nil {
		return nil, rpc.Internal(err, "load trial")
	}
	rows, err := q.ListModelTrialBoxes(ctx, row.ModelTrial.ID)
	if err != nil {
		return nil, rpc.Internal(err, "list trial boxes")
	}
	out := &krillv1.GetModelTrialResponse{Trial: trial, Boxes: make([]*krillv1.ModelTrialBox, 0, len(rows))}
	for _, b := range rows {
		if int(b.Class) >= len(classes) || b.Class < 0 {
			continue
		}
		c := classes[b.Class]
		out.Boxes = append(out.Boxes, &krillv1.ModelTrialBox{
			FrameId:     b.FrameID,
			LabelTypeId: c.LabelTypeID,
			Attributes:  c.Attributes,
			Box: &krillv1.Box{
				X: b.X, Y: b.Y, Width: b.Width, Height: b.Height, Corners: annotation.Corners(b.Corners),
				Keypoints: annotation.Keypoints(b.Keypoints),
			},
			Confidence: b.Confidence,
			Track:      b.Track,
		})
	}
	return out, nil
}

func (s *Service) ListModelTrials(ctx context.Context, req *krillv1.ListModelTrialsRequest) (*krillv1.ListModelTrialsResponse, error) {
	var params db.ListModelTrialsParams
	switch run, clip := req.GetTrainingRunId(), req.GetClipId(); {
	case run != 0 && clip == 0:
		params.TrainingRunID = pgtype.Int8{Int64: run, Valid: true}
	case clip != 0 && run == 0:
		params.ClipID = pgtype.Int8{Int64: clip, Valid: true}
	default:
		return nil, rpc.Invalid("give a run or a clip")
	}
	q := s.p.q
	rows, err := q.ListModelTrials(ctx, params)
	if err != nil {
		return nil, rpc.Internal(err, "list trials")
	}
	r := s.p.trialReader(q)
	out := &krillv1.ListModelTrialsResponse{Trials: make([]*krillv1.ModelTrial, len(rows))}
	for i, row := range rows {
		if out.Trials[i], err = r.trial(ctx, db.GetModelTrialRow(row)); err != nil {
			return nil, rpc.Internal(err, "list trials")
		}
	}
	return out, nil
}

func (s *Service) CancelModelTrial(ctx context.Context, req *krillv1.CancelModelTrialRequest) (*krillv1.CancelModelTrialResponse, error) {
	tx, err := s.p.Pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.p.q.WithTx(tx)
	n, err := q.CancelModelTrial(ctx, req.GetId())
	if err != nil {
		return nil, rpc.Internal(err, "cancel trial")
	}
	if n == 0 {
		return nil, failed("model trial %d is not queued or running", req.GetId())
	}
	err = audit.Record(ctx, q, audit.Entry{
		Action:     audit.ModelTrialCancel,
		TargetType: audit.TargetModelTrial,
		TargetID:   strconv.FormatInt(req.GetId(), 10),
		TargetName: trialName(req.GetId()),
	})
	if err != nil {
		return nil, rpc.Internal(err, "record audit entry")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	s.p.stop("trial", req.GetId())
	return &krillv1.CancelModelTrialResponse{}, nil
}

// runTrials is what a run's finished trials found on the labeled frames they
// cover, grouped by frame as frameBoxes does.
type runTrials struct {
	frames        []db.ListRunTrialFramesRow
	refs, answers map[int64][]gold.Box
	sizes         map[int64]gold.Frame
	minConfidence float32
}

// runTrialBoxes loads runID's finished trials on videoID, or on every video
// when it's 0, keeping only labelType's boxes when it's set.
func (s *Service) runTrialBoxes(ctx context.Context, runID, videoID, labelType int64) (*runTrials, error) {
	q := s.p.q
	run, err := q.GetTrainingRun(ctx, runID)
	if err != nil {
		return nil, rpc.DBError(err, "run")
	}
	classes, err := runClasses(run.TrainingRun)
	if err != nil {
		return nil, rpc.Internal(err, "load run")
	}
	video := pgtype.Int8{Int64: videoID, Valid: videoID != 0}
	out := &runTrials{minConfidence: float32(s.p.Config().PrelabelConfidence)}
	out.frames, err = q.ListRunTrialFrames(ctx, db.ListRunTrialFramesParams{TrainingRunID: runID, VideoID: video})
	if err != nil {
		return nil, rpc.Internal(err, "list frames")
	}
	refRows, err := q.ListRunTrialVerifiedBoxes(ctx, db.ListRunTrialVerifiedBoxesParams{TrainingRunID: runID, VideoID: video})
	if err != nil {
		return nil, rpc.Internal(err, "list verified boxes")
	}
	ansRows, err := q.ListRunTrialBoxes(ctx, db.ListRunTrialBoxesParams{TrainingRunID: runID, VideoID: video, MinConfidence: out.minConfidence})
	if err != nil {
		return nil, rpc.Internal(err, "list trial boxes")
	}
	refs := make([]db.ListDoneVerifiedBoxesRow, len(refRows))
	for i, b := range refRows {
		refs[i] = db.ListDoneVerifiedBoxesRow(b)
	}
	answers := make([]db.ListDoneTrialBoxesRow, len(ansRows))
	for i, b := range ansRows {
		answers[i] = db.ListDoneTrialBoxesRow(b)
	}
	if out.refs, out.answers, out.sizes, err = frameBoxes(refs, answers, classes, labelType); err != nil {
		return nil, rpc.Internal(err, "group boxes by frame")
	}
	return out, nil
}

func (s *Service) ListModelTrialErrors(ctx context.Context, req *krillv1.ListModelTrialErrorsRequest) (*krillv1.ListModelTrialErrorsResponse, error) {
	return s.listTrialErrors(ctx, req, video.NewPresenter(s.p.Store).FrameURL)
}

func (s *Service) listTrialErrors(ctx context.Context, req *krillv1.ListModelTrialErrorsRequest, sign func(context.Context, int64, int32) (string, error)) (*krillv1.ListModelTrialErrorsResponse, error) {
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	run, err := s.runTrialBoxes(ctx, req.GetTrainingRunId(), req.GetVideoId(), req.GetLabelTypeId())
	if err != nil {
		return nil, err
	}

	type scored struct {
		row    db.ListRunTrialFramesRow
		byType tallies
		errors int
	}
	var bad []scored
	for _, f := range run.frames {
		byType := tallies{}
		byType.score(run.refs[f.FrameID], run.answers[f.FrameID], run.sizes[f.FrameID])
		var all tally
		for _, tl := range byType {
			all.add(*tl)
		}
		if n := all.errors(); n > 0 {
			bad = append(bad, scored{row: f, byType: byType, errors: n})
		}
	}
	// Stable, so ties keep the video, clip, and frame order frames came in.
	slices.SortStableFunc(bad, func(a, b scored) int { return cmp.Compare(b.errors, a.errors) })

	out := &krillv1.ListModelTrialErrorsResponse{
		TotalFrames: int32(len(run.frames)), //nolint:gosec // frame counts fit in int32
		ErrorFrames: int32(len(bad)),        //nolint:gosec // frame counts fit in int32
	}
	r := s.p.trialReader(s.p.q)
	hasError := func(t tally) bool { return t.errors() > 0 }
	for _, f := range bad[:min(limit, len(bad))] {
		types, all, err := r.classList(ctx, f.byType, hasError)
		if err != nil {
			return nil, rpc.Internal(err, "list trial errors")
		}
		url, err := sign(ctx, f.row.VideoID, f.row.FrameIdx)
		if err != nil {
			return nil, rpc.Internal(err, "sign frame url")
		}
		out.Frames = append(out.Frames, &krillv1.ModelTrialFrame{
			TrialId:      f.row.TrialID,
			ClipId:       f.row.ClipID,
			VideoId:      f.row.VideoID,
			VideoName:    f.row.VideoName,
			ClipIndex:    f.row.ClipIdx,
			FrameId:      f.row.FrameID,
			FrameIndex:   f.row.FrameIdx,
			ThumbnailUrl: url,
			Matched:      int32(all.matched), //nolint:gosec // box counts fit in int32
			Wrong:        int32(all.wrong()), //nolint:gosec // box counts fit in int32
			Missed:       int32(all.missed),  //nolint:gosec // box counts fit in int32
			Extra:        int32(all.extra),   //nolint:gosec // box counts fit in int32
			Classes:      types,
		})
	}
	return out, nil
}
