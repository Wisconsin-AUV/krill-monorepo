package embedding_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"

	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
	"github.com/wauv/krill/api/internal/storage"
)

// usedAgo marks the clip embedded and last used that long ago.
func (f *fixture) usedAgo(clip int64, ago string) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `
		UPDATE clips SET embedded_at = now() - $2::interval, embeddings_used_at = now() - $2::interval WHERE id = $1`,
		clip, ago); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) usedSet(clip int64) bool {
	f.t.Helper()
	var set bool
	if err := f.pool.QueryRow(f.ctx, `SELECT embeddings_used_at IS NOT NULL FROM clips WHERE id = $1`, clip).Scan(&set); err != nil {
		f.t.Fatal(err)
	}
	return set
}

// clipBytes is what newObjects stores for the embeddings of clip i.
func clipBytes(i int) int64 {
	var n int64
	for idx := range int64(framesPerClip) {
		n += 100 + int64(i)*framesPerClip + idx
	}
	return n
}

func TestClearAllUnusedKeepsRecentClipsAndClipsBeingEmbedded(t *testing.T) {
	f := setup(t, 6)
	jobs := riverClient(t, f)
	objects := newObjects(f.videoID, 6*framesPerClip)
	stale, recent, queued, never, trashed, raced := f.clips[0], f.clips[1], f.clips[2], f.clips[3], f.clips[4], f.clips[5]
	for _, c := range []int64{stale, recent, queued, trashed, raced} {
		f.embed(c)
	}
	f.usedAgo(stale, "40 days")
	f.usedAgo(recent, "29 days")
	f.usedAgo(queued, "40 days")
	f.usedAgo(trashed, "40 days")
	f.usedAgo(raced, "40 days")
	if _, err := f.pool.Exec(f.ctx, `UPDATE clips SET deleted_at = now() WHERE id = $1`, trashed); err != nil {
		t.Fatal(err)
	}
	embedJob, err := jobs.Insert(f.ctx, ingest.EmbedArgs{ClipID: queued}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(t.Context(), `DELETE FROM river_job WHERE id = $1`, embedJob.Job.ID) })

	before := time.Now().AddDate(0, 0, -30)
	clips, err := embedding.UnusedClips(f.ctx, f.pool, before)
	if err != nil {
		t.Fatal(err)
	}
	var listed []int64
	for _, c := range clips {
		if c.VideoID == f.videoID {
			listed = append(listed, c.ID)
		}
	}
	if want := []int64{stale, trashed, raced}; !slices.Equal(slices.Sorted(slices.Values(listed)), want) {
		t.Errorf("unused clips %v, want %v", listed, want)
	}

	// A clip used after it was listed keeps its embeddings.
	f.usedAgo(raced, "1 minute")
	if _, cleared, err := embedding.ClearUnused(f.ctx, f.pool, objects, raced, before); err != nil || cleared {
		t.Errorf("clearing a clip used since it was listed: cleared %v, %v", cleared, err)
	}
	if _, cleared, err := embedding.ClearUnused(f.ctx, f.pool, objects, queued, before); err != nil || cleared {
		t.Errorf("clearing a clip with an embed job queued: cleared %v, %v", cleared, err)
	}

	freed, err := embedding.ClearAllUnused(f.ctx, f.pool, objects, before)
	if err != nil {
		t.Fatal(err)
	}
	if want := clipBytes(0) + clipBytes(4); freed.Clips < 2 || freed.Bytes < want || freed.Skipped < 1 {
		t.Errorf("freed %+v, want at least 2 clips, %d bytes and 1 skipped", freed, want)
	}
	for _, c := range []int64{stale, trashed} {
		if embedded, model, cleared := f.state(c); embedded || model != "" || !cleared || f.usedSet(c) {
			t.Errorf("unused clip %d: embedded %v, model %q, cleared_at set %v, used_at set %v", c, embedded, model, cleared, f.usedSet(c))
		}
	}
	for _, c := range []int64{recent, queued, raced} {
		if embedded, _, cleared := f.state(c); !embedded || cleared {
			t.Errorf("clip %d lost its embeddings", c)
		}
	}
	if _, _, cleared := f.state(never); cleared {
		t.Error("a clip that was never embedded was cleared")
	}
	left := objects.keys()
	for _, k := range append(embeddingKeys(f.videoID, 0, framesPerClip), embeddingKeys(f.videoID, 4*framesPerClip, 5*framesPerClip)...) {
		if slices.Contains(left, k) {
			t.Errorf("%s of an unused clip is left", k)
		}
	}
	for _, k := range append(embeddingKeys(f.videoID, framesPerClip, 4*framesPerClip), embeddingKeys(f.videoID, 5*framesPerClip, 6*framesPerClip)...) {
		if !slices.Contains(left, k) {
			t.Errorf("%s was removed", k)
		}
	}
}

func TestCleanupJobDeletesUnusedAndOldModelEmbeddings(t *testing.T) {
	f := setup(t, 3)
	riverClient(t, f)
	objects := newObjects(f.videoID, 3*framesPerClip)
	stale, oldModel, current := f.clips[0], f.clips[1], f.clips[2]
	f.embedWith(stale, "sam-new")
	f.embedWith(oldModel, "sam-old")
	f.embedWith(current, "sam-new")
	f.usedAgo(stale, "10 days")

	days := 0
	models := func() ([]string, error) { return nil, embedding.ErrNoModel }
	w := embedding.NewCleanupWorker(f.pool, objects, func() int { return days }, func() ([]string, error) { return models() })
	job := &river.Job[embedding.CleanupArgs]{JobRow: &rivertype.JobRow{}}

	// Retention 0 and no worker online: nothing to go by.
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.clips {
		if embedded, _, _ := f.state(c); !embedded {
			t.Fatalf("clip %d was cleared with retention 0 and no worker", c)
		}
	}

	days = 7
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	if embedded, _, _ := f.state(stale); embedded {
		t.Error("a clip unused for 10 days kept its embeddings with retention 7")
	}
	if embedded, _, _ := f.state(oldModel); !embedded {
		t.Error("an old-model clip was cleared with no worker online")
	}

	models = func() ([]string, error) { return []string{"sam-new"}, nil }
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	if embedded, _, _ := f.state(oldModel); embedded {
		t.Error("the old-model clip kept its embeddings")
	}
	if embedded, model, _ := f.state(current); !embedded || model != "sam-new" {
		t.Errorf("the current clip: embedded %v, model %q", embedded, model)
	}
	if got, want := objects.keys(), slices.Sorted(slices.Values(append(
		embeddingKeys(f.videoID, 2*framesPerClip, 3*framesPerClip), frameKeys(f.videoID, 3*framesPerClip)...,
	))); !slices.Equal(got, want) {
		t.Errorf("objects left %v, want %v", got, want)
	}

	models = func() ([]string, error) { return nil, errors.New("registry down") }
	if err := w.Work(f.ctx, job); err == nil {
		t.Error("the job succeeded without knowing the current models")
	}
}

func riverClient(t *testing.T, f *fixture) *river.Client[pgx.Tx] {
	t.Helper()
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
	return jobs
}

func frameKeys(videoID int64, frames int32) []string {
	var out []string
	for idx := range frames {
		out = append(out, storage.FrameKey(videoID, idx))
	}
	return out
}
