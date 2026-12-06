package embedding_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/compute"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
)

func TestCurrentModels(t *testing.T) {
	worker := func(model string, pinned bool) compute.Worker {
		return compute.Worker{Model: model, Pinned: pinned, Online: true}
	}
	offline := worker("tiny", false)
	offline.Online = false
	tests := []struct {
		name    string
		workers []compute.Worker
		want    []string
	}{
		{"no worker", nil, nil},
		{"no model reported", []compute.Worker{worker("", false)}, nil},
		{"offline", []compute.Worker{offline}, nil},
		{"switching to the setting", []compute.Worker{worker("tiny", false)}, []string{"small", "tiny"}},
		{"on the setting", []compute.Worker{worker("small", false)}, []string{"small"}},
		{"pinned", []compute.Worker{worker("large", true)}, []string{"large"}},
		{"pinned and not", []compute.Worker{worker("large", true), worker("tiny", false)}, []string{"large", "small", "tiny"}},
		{"restarted pinned to another model", []compute.Worker{worker("large", true), offline}, []string{"large"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := embedding.CurrentModels(tt.workers, "small")
			if tt.want == nil {
				if !errors.Is(err, embedding.ErrNoModel) {
					t.Errorf("got %v, %v, want ErrNoModel", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("got %v, %v, want %v", got, err, tt.want)
			}
		})
	}

	// What the registry reports from heartbeats.
	nodes := compute.NewRegistry()
	nodes.RecordWorker("a", compute.Report{Model: "large", Sam: compute.Sam{Pinned: true}})
	if got, err := embedding.CurrentModels(nodes.Workers(), "small"); err != nil || !slices.Equal(got, []string{"large"}) {
		t.Errorf("pinned worker in the registry: %v, %v", got, err)
	}
	nodes.RecordWorker("b", compute.Report{Model: "tiny", Sam: compute.Sam{State: krillv1.ModelLoadState_MODEL_LOAD_STATE_READY}})
	if got, err := embedding.CurrentModels(nodes.Workers(), "small"); err != nil || !slices.Equal(got, []string{"large", "small", "tiny"}) {
		t.Errorf("two workers in the registry: %v, %v", got, err)
	}
}

func (f *fixture) embedWith(clip int64, model string) {
	f.t.Helper()
	c, err := f.q.GetClip(f.ctx, clip)
	if err != nil {
		f.t.Fatal(err)
	}
	n, err := f.q.SetClipEmbedded(f.ctx, db.SetClipEmbeddedParams{ID: clip, EmbedModel: model, ClearedAt: c.EmbeddingsClearedAt})
	if err != nil || n != 1 {
		f.t.Fatalf("embedding clip %d: %d rows, %v", clip, n, err)
	}
}

func TestClearOldModelsKeepsCurrentModelsAndClipsBeingEmbedded(t *testing.T) {
	f := setup(t, 5)
	migrator, err := rivermigrate.New(riverpgxv5.New(f.pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(f.ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := river.NewClient(riverpgxv5.New(f.pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	objects := newObjects(f.videoID, 5*framesPerClip)
	old, current, queued, never, trashed := f.clips[0], f.clips[1], f.clips[2], f.clips[3], f.clips[4]
	f.embedWith(old, "sam-old")
	f.embedWith(current, "sam-new")
	f.embedWith(queued, "sam-old")
	f.embedWith(trashed, "")
	if _, err := f.pool.Exec(f.ctx, `UPDATE clips SET deleted_at = now() WHERE id = $1`, trashed); err != nil {
		t.Fatal(err)
	}
	embedJob, err := jobs.Insert(f.ctx, ingest.EmbedArgs{ClipID: queued}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(t.Context(), `DELETE FROM river_job WHERE id = $1`, embedJob.Job.ID) })

	keep := []string{"sam-new"}
	if _, err := embedding.ClearOldModels(f.ctx, f.pool, objects, nil); !errors.Is(err, embedding.ErrNoModel) {
		t.Errorf("clearing with no current model: %v, want ErrNoModel", err)
	}
	if _, _, err := embedding.ClearOldModel(f.ctx, f.pool, objects, old, []string{}); !errors.Is(err, embedding.ErrNoModel) {
		t.Errorf("clearing a clip with no current model: %v, want ErrNoModel", err)
	}
	if embedded, _, _ := f.state(old); !embedded {
		t.Fatal("a cleanup with no current model cleared a clip")
	}

	clips, err := embedding.OldModelClips(f.ctx, f.pool, keep)
	if err != nil {
		t.Fatal(err)
	}
	var listed []int64
	for _, c := range clips {
		if c.VideoID == f.videoID {
			listed = append(listed, c.ID)
		}
	}
	if want := []int64{old, trashed}; !slices.Equal(listed, want) {
		t.Errorf("old-model clips %v, want %v", listed, want)
	}

	freed, err := embedding.ClearOldModels(f.ctx, f.pool, objects, keep)
	if err != nil {
		t.Fatal(err)
	}
	var want int64
	for idx := range int64(framesPerClip) {
		want += 100 + idx + 100 + 4*framesPerClip + idx
	}
	if freed.Clips < 2 || freed.Bytes != want {
		t.Errorf("freed %+v, want 2 clips and %d bytes", freed, want)
	}
	for _, c := range []int64{old, trashed} {
		if embedded, model, cleared := f.state(c); embedded || model != "" || !cleared {
			t.Errorf("old clip %d: embedded %v, model %q, cleared_at set %v", c, embedded, model, cleared)
		}
	}
	if embedded, model, _ := f.state(current); !embedded || model != "sam-new" {
		t.Errorf("current clip: embedded %v, model %q", embedded, model)
	}
	if embedded, _, _ := f.state(queued); !embedded {
		t.Error("the clip with an embed job queued lost its embeddings")
	}
	if _, _, cleared := f.state(never); cleared {
		t.Error("a clip that was never embedded was cleared")
	}
	left := objects.keys()
	for _, k := range append(embeddingKeys(f.videoID, 0, framesPerClip), embeddingKeys(f.videoID, 4*framesPerClip, 5*framesPerClip)...) {
		if slices.Contains(left, k) {
			t.Errorf("%s of an old-model clip is left", k)
		}
	}
	for _, k := range embeddingKeys(f.videoID, framesPerClip, 4*framesPerClip) {
		if !slices.Contains(left, k) {
			t.Errorf("%s was removed", k)
		}
	}

	if _, cleared, err := embedding.ClearOldModel(f.ctx, f.pool, objects, current, keep); err != nil || cleared {
		t.Errorf("clearing a current-model clip: cleared %v, %v", cleared, err)
	}

	// Once its embed job is gone, the clip is old like any other, and the
	// content job's worker clears it.
	if _, err := jobs.JobDelete(f.ctx, embedJob.Job.ID); err != nil {
		t.Fatal(err)
	}
	w := embedding.NewDeleteWorker(f.pool, objects)
	job := &river.Job[embedding.DeleteArgs]{JobRow: &rivertype.JobRow{}, Args: embedding.DeleteArgs{ClipID: queued, Keep: keep}}
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	if embedded, _, _ := f.state(queued); embedded {
		t.Error("the delete job left an old-model clip embedded")
	}
	job.Args.ClipID = current
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	if embedded, _, _ := f.state(current); !embedded {
		t.Error("the delete job cleared a clip embedded with a model it keeps")
	}
	if got := len(objects.keys()); got != 5*framesPerClip+2*framesPerClip {
		t.Errorf("%d objects left, want the frames and the current and never-embedded clips' embeddings", got)
	}
}
