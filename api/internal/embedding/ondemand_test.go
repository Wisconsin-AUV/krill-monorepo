package embedding_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
)

// embedJobs returns the priority of each unfinished embed job of the clip.
func (f *fixture) embedJobs(clip int64) []int16 {
	f.t.Helper()
	rows, err := f.pool.Query(f.ctx, `
		SELECT priority FROM river_job
		WHERE kind = 'embed' AND (args->>'clip_id')::bigint = $1
			AND state IN ('available', 'pending', 'running', 'retryable', 'scheduled')`, clip)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[int16])
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestOnDemandEmbedsOpenedClipsOnlyWhenStaleOrMissing(t *testing.T) {
	f := setup(t, 6)
	jobs := riverClient(t, f)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `
			DELETE FROM river_job WHERE kind = 'embed' AND (args->>'clip_id')::bigint = ANY($1)`, f.clips)
	})
	fresh, current, old, unknown, regenerating, trashed := f.clips[0], f.clips[1], f.clips[2], f.clips[3], f.clips[4], f.clips[5]
	f.embedWith(current, "small")
	f.usedAgo(current, "2 days")
	f.embedWith(old, "large")
	f.embedWith(unknown, "large")
	f.usedAgo(unknown, "2 days")
	if _, err := f.pool.Exec(f.ctx, `UPDATE clips SET deleted_at = now() WHERE id = $1`, trashed); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Insert(f.ctx, ingest.EmbedArgs{ClipID: regenerating}, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.embedJobs(regenerating); len(got) != 1 || got[0] != ingest.EmbedPriorityOpened+1 {
		t.Fatalf("a Regenerate job has priority %v, want %d", got, ingest.EmbedPriorityOpened+1)
	}

	enabled := true
	var models []string
	var modelsErr error
	o := embedding.NewOnDemand(f.pool, jobs, func() bool { return enabled }, func() ([]string, error) { return models, modelsErr })
	want := func(clip int64) bool {
		t.Helper()
		busy, err := o.Want(f.ctx, clip)
		if err != nil {
			t.Fatalf("clip %d: %v", clip, err)
		}
		return busy
	}

	enabled = false
	if want(fresh) || len(f.embedJobs(fresh)) != 0 {
		t.Fatal("queued a clip with no GPU worker able to connect")
	}
	enabled = true

	models, modelsErr = nil, embedding.ErrNoModel
	if !want(fresh) {
		t.Error("a clip with no embeddings was not queued while no worker is online")
	}
	if want(unknown) || len(f.embedJobs(unknown)) != 0 {
		t.Error("an embedded clip was queued again with no worker saying which model is current")
	}
	if !f.usedRecently(unknown) {
		t.Error("opening an embedded clip did not count as using its embeddings")
	}

	models, modelsErr = []string{"small"}, nil
	if !want(fresh) {
		t.Error("a clip being embedded did not report so")
	}
	if got := f.embedJobs(fresh); len(got) != 1 || got[0] != ingest.EmbedPriorityOpened {
		t.Errorf("opening twice left jobs with priorities %v, want one at %d", got, ingest.EmbedPriorityOpened)
	}
	if want(current) || len(f.embedJobs(current)) != 0 {
		t.Error("a clip embedded with the current model was queued")
	}
	if !f.usedRecently(current) {
		t.Error("opening a clip embedded with the current model did not count as using its embeddings")
	}
	if !want(old) {
		t.Error("a clip embedded with an old model was not queued")
	}
	if !want(regenerating) {
		t.Error("a clip with a Regenerate job queued did not report it")
	}
	if got := f.embedJobs(regenerating); len(got) != 1 || got[0] != ingest.EmbedPriorityOpened {
		t.Errorf("opening a clip queued by Regenerate left jobs with priorities %v, want one moved to %d", got, ingest.EmbedPriorityOpened)
	}

	if _, err := o.Want(f.ctx, trashed); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a trashed clip: %v, want no rows", err)
	}
	modelsErr = errors.New("registry down")
	if _, err := o.Want(f.ctx, unknown); err == nil {
		t.Error("no error when the current models can't be read")
	}
}

func (f *fixture) usedRecently(clip int64) bool {
	f.t.Helper()
	var recent bool
	if err := f.pool.QueryRow(f.ctx, `
		SELECT embeddings_used_at > now() - interval '1 minute' FROM clips WHERE id = $1`, clip).Scan(&recent); err != nil {
		f.t.Fatal(err)
	}
	return recent
}
