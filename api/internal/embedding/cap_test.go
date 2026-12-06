package embedding_test

import (
	"sync"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
)

func (f *fixture) recordedBytes(clip int64) (int64, bool) {
	f.t.Helper()
	var n *int64
	if err := f.pool.QueryRow(f.ctx, `SELECT embedding_bytes FROM clips WHERE id = $1`, clip).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	if n == nil {
		return 0, false
	}
	return *n, true
}

func (f *fixture) embedded(clip int64) bool {
	f.t.Helper()
	embedded, _, _ := f.state(clip)
	return embedded
}

func TestMeasureUsageRecordsEachClipOnce(t *testing.T) {
	f := setup(t, 2)
	objects := newObjects(f.videoID, 2*framesPerClip)
	f.embed(f.clips[0])

	before, err := embedding.MeasureUsage(f.ctx, f.pool, objects)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := f.recordedBytes(f.clips[0]); !ok || got != clipBytes(0) {
		t.Errorf("recorded %d (%v), want %d", got, ok, clipBytes(0))
	}
	if _, ok := f.recordedBytes(f.clips[1]); ok {
		t.Error("a clip that isn't embedded got a size")
	}
	if before.Unmeasured != 0 {
		t.Errorf("%d clips left unmeasured", before.Unmeasured)
	}

	// A recorded size is kept, not measured again.
	objects.sizes = map[string]int64{}
	after, err := embedding.MeasureUsage(f.ctx, f.pool, objects)
	if err != nil {
		t.Fatal(err)
	}
	if after.Bytes != before.Bytes {
		t.Errorf("total went from %d to %d with nothing embedded or cleared", before.Bytes, after.Bytes)
	}

	if _, err := embedding.Clear(f.ctx, f.pool, objects, f.clips[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.recordedBytes(f.clips[0]); ok {
		t.Error("a cleared clip kept its size")
	}
	cleared, err := embedding.MeasureUsage(f.ctx, f.pool, objects)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Bytes != before.Bytes-clipBytes(0) || cleared.Clips != before.Clips-1 {
		t.Errorf("after clearing: %+v, want %d bytes in %d clips", cleared, before.Bytes-clipBytes(0), before.Clips-1)
	}
}

func TestCapClearsLeastRecentlyUsedClipsUntilUnder(t *testing.T) {
	f := setup(t, 6)
	jobs := riverClient(t, f)
	objects := newObjects(f.videoID, 6*framesPerClip)
	justEmbedded, queued, oldest, older, old, recent := f.clips[0], f.clips[1], f.clips[2], f.clips[3], f.clips[4], f.clips[5]
	for _, c := range f.clips {
		f.embed(c)
	}
	f.usedAgo(justEmbedded, "30 days")
	f.usedAgo(queued, "20 days")
	f.usedAgo(oldest, "10 days")
	f.usedAgo(older, "5 days")
	f.usedAgo(old, "3 days")
	f.usedAgo(recent, "2 hours")
	embedJob, err := jobs.Insert(f.ctx, ingest.EmbedArgs{ClipID: queued}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(t.Context(), `DELETE FROM river_job WHERE id = $1`, embedJob.Job.ID) })

	u, err := embedding.MeasureUsage(f.ctx, f.pool, objects)
	if err != nil {
		t.Fatal(err)
	}
	total := u.Bytes
	limit := total - clipBytes(2) - 1

	w := embedding.NewCapWorker(f.pool, objects, func() int64 { return 0 })
	if err := w.Work(f.ctx, &river.Job[embedding.CapArgs]{JobRow: &rivertype.JobRow{}, Args: embedding.CapArgs{ClipID: justEmbedded}}); err != nil {
		t.Fatal(err)
	}
	if !f.embedded(oldest) {
		t.Fatal("a cap of 0 cleared a clip")
	}

	c, err := embedding.Cap(f.ctx, f.pool, objects, limit, justEmbedded)
	if err != nil {
		t.Fatal(err)
	}
	if want := clipBytes(2) + clipBytes(3); c.Clips != 2 || c.Bytes != want || c.Before != total || c.After != total-want {
		t.Errorf("capped %+v, want 2 clips and %d bytes, from %d to %d", c, want, total, total-want)
	}
	if c.Skipped < 1 {
		t.Errorf("skipped %d, want the clip being embedded", c.Skipped)
	}
	for _, clip := range []int64{oldest, older} {
		if f.embedded(clip) {
			t.Errorf("clip %d kept its embeddings over the cap", clip)
		}
	}
	for _, clip := range []int64{justEmbedded, queued, old, recent} {
		if !f.embedded(clip) {
			t.Errorf("clip %d lost its embeddings", clip)
		}
	}

	// Under the cap, nothing more goes.
	if c, err := embedding.Cap(f.ctx, f.pool, objects, limit, justEmbedded); err != nil || c.Clips != 0 {
		t.Errorf("capping again cleared %d clips, %v", c.Clips, err)
	}

	// With a tiny cap, only clips used in the last 24 hours, being embedded
	// or just embedded are left, and it stays over.
	c, err = embedding.Cap(f.ctx, f.pool, objects, 1, justEmbedded)
	if err != nil {
		t.Fatal(err)
	}
	if c.Clips != 1 || f.embedded(old) || c.After <= 1 {
		t.Errorf("tiny cap: %+v, the 3-day-old clip embedded %v", c, f.embedded(old))
	}
	for _, clip := range []int64{justEmbedded, queued, recent} {
		if !f.embedded(clip) {
			t.Errorf("clip %d lost its embeddings to a tiny cap", clip)
		}
	}
}

func TestCapsFinishingTogetherFreeOnce(t *testing.T) {
	f := setup(t, 4)
	riverClient(t, f)
	objects := newObjects(f.videoID, 4*framesPerClip)
	for i, c := range f.clips {
		f.embed(c)
		f.usedAgo(c, []string{"9 days", "8 days", "7 days", "6 days"}[i])
	}
	u, err := embedding.MeasureUsage(f.ctx, f.pool, objects)
	if err != nil {
		t.Fatal(err)
	}
	limit := u.Bytes - clipBytes(0) - 1

	var wg sync.WaitGroup
	got := make([]embedding.Capped, 2)
	for i := range got {
		wg.Go(func() {
			c, err := embedding.Cap(f.ctx, f.pool, objects, limit, 0)
			if err != nil {
				t.Error(err)
			}
			got[i] = c
		})
	}
	wg.Wait()
	if n := got[0].Clips + got[1].Clips; n != 2 {
		t.Errorf("two caps at once cleared %d clips, want 2: %+v", n, got)
	}
	if f.embedded(f.clips[0]) || f.embedded(f.clips[1]) || !f.embedded(f.clips[2]) || !f.embedded(f.clips[3]) {
		t.Error("the caps cleared other clips than the two least recently used")
	}
}
