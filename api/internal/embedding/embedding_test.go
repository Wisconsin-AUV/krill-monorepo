package embedding_test

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/storage"
)

const framesPerClip = 10

type fixture struct {
	t       *testing.T
	ctx     context.Context
	pool    *pgxpool.Pool
	q       *db.Queries
	videoID int64
	clips   []int64
}

func setup(t *testing.T, clipCount int) *fixture {
	t.Helper()
	url := os.Getenv("KRILL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KRILL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: ctx, pool: pool, q: db.New(pool)}
	err = pool.QueryRow(ctx, `
		INSERT INTO videos (name, filename, status, frame_count) VALUES ('harbour', 'harbour.mp4', 'ready', $1) RETURNING id`,
		clipCount*framesPerClip,
	).Scan(&f.videoID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, f.videoID) })
	for i := range clipCount {
		var id int64
		err := pool.QueryRow(ctx, `
			INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, $2::int, $2::int * $3::int, $3::int) RETURNING id`,
			f.videoID, i, framesPerClip,
		).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		f.clips = append(f.clips, id)
	}
	return f
}

// embed marks the clip embedded the way an embed job that started now would.
func (f *fixture) embed(clip int64) {
	f.t.Helper()
	c, err := f.q.GetClip(f.ctx, clip)
	if err != nil {
		f.t.Fatal(err)
	}
	n, err := f.q.SetClipEmbedded(f.ctx, db.SetClipEmbeddedParams{ID: clip, EmbedModel: "sam", ClearedAt: c.EmbeddingsClearedAt})
	if err != nil || n != 1 {
		f.t.Fatalf("embedding clip %d: %d rows, %v", clip, n, err)
	}
}

func (f *fixture) state(clip int64) (embedded bool, model string, cleared bool) {
	f.t.Helper()
	err := f.pool.QueryRow(f.ctx, `
		SELECT embedded_at IS NOT NULL, embed_model, embeddings_cleared_at IS NOT NULL FROM clips WHERE id = $1`, clip,
	).Scan(&embedded, &model, &cleared)
	if err != nil {
		f.t.Fatal(err)
	}
	return embedded, model, cleared
}

// fakeObjects holds key sizes. RemoveKeys waits for release when it is set.
type fakeObjects struct {
	mu       sync.Mutex
	sizes    map[string]int64
	removing chan struct{}
	release  chan struct{}
}

func newObjects(videoID int64, frames int32) *fakeObjects {
	o := &fakeObjects{sizes: map[string]int64{}}
	for idx := range frames {
		o.sizes[storage.EmbeddingKey(videoID, idx)] = 100 + int64(idx)
		o.sizes[storage.FrameKey(videoID, idx)] = 1
	}
	return o
}

func (o *fakeObjects) Size(_ context.Context, prefix, startAfter, until string) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var n int64
	for k, size := range o.sizes {
		if strings.HasPrefix(k, prefix) && k > startAfter && (until == "" || k <= until) {
			n += size
		}
	}
	return n, nil
}

func (o *fakeObjects) RemoveKeys(_ context.Context, keys []string) error {
	if o.removing != nil {
		close(o.removing)
		<-o.release
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, k := range keys {
		delete(o.sizes, k)
	}
	return nil
}

func (o *fakeObjects) keys() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Sorted(maps.Keys(o.sizes))
}

func embeddingKeys(videoID int64, from, to int32) []string {
	var out []string
	for idx := from; idx < to; idx++ {
		out = append(out, storage.EmbeddingKey(videoID, idx))
	}
	return out
}

func TestClearDeletesOnlyTheClipsEmbeddings(t *testing.T) {
	f := setup(t, 3)
	objects := newObjects(f.videoID, 3*framesPerClip)
	for _, c := range f.clips {
		f.embed(c)
	}

	freed, err := embedding.Clear(f.ctx, f.pool, objects, f.clips[1])
	if err != nil {
		t.Fatal(err)
	}
	var want int64
	for idx := int64(framesPerClip); idx < 2*framesPerClip; idx++ {
		want += 100 + idx
	}
	if freed != want {
		t.Errorf("freed %d bytes, want %d", freed, want)
	}
	for _, k := range embeddingKeys(f.videoID, framesPerClip, 2*framesPerClip) {
		if slices.Contains(objects.keys(), k) {
			t.Errorf("%s is left", k)
		}
	}
	for _, k := range append(embeddingKeys(f.videoID, 0, framesPerClip), embeddingKeys(f.videoID, 2*framesPerClip, 3*framesPerClip)...) {
		if !slices.Contains(objects.keys(), k) {
			t.Errorf("%s of another clip was removed", k)
		}
	}
	if len(objects.keys()) != 3*framesPerClip+2*framesPerClip {
		t.Errorf("%d objects left, want every frame and the other clips' embeddings", len(objects.keys()))
	}
	if embedded, model, cleared := f.state(f.clips[1]); embedded || model != "" || !cleared {
		t.Errorf("cleared clip: embedded %v, model %q, cleared_at set %v", embedded, model, cleared)
	}
	if embedded, _, cleared := f.state(f.clips[0]); !embedded || cleared {
		t.Errorf("other clip: embedded %v, cleared_at set %v", embedded, cleared)
	}

	if freed, err := embedding.Clear(f.ctx, f.pool, objects, f.clips[1]); err != nil || freed != 0 {
		t.Errorf("clearing again freed %d bytes, %v", freed, err)
	}
	if freed, err := embedding.Clear(f.ctx, f.pool, objects, -1); err != nil || freed != 0 {
		t.Errorf("clearing a missing clip freed %d bytes, %v", freed, err)
	}

	// A clip in the trash keeps its embeddings in storage, so they go too.
	if _, err := f.pool.Exec(f.ctx, `UPDATE clips SET deleted_at = now() WHERE id = $1`, f.clips[2]); err != nil {
		t.Fatal(err)
	}
	w := embedding.NewDeleteWorker(f.pool, objects)
	job := &river.Job[embedding.DeleteArgs]{JobRow: &rivertype.JobRow{}, Args: embedding.DeleteArgs{ClipID: f.clips[2]}}
	if err := w.Work(f.ctx, job); err != nil {
		t.Fatal(err)
	}
	if embedded, _, _ := f.state(f.clips[2]); embedded {
		t.Error("the trashed clip is still embedded")
	}
	if got, want := objects.keys(), len(embeddingKeys(f.videoID, 0, framesPerClip))+3*framesPerClip; len(got) != want {
		t.Errorf("%d objects left, want %d", len(got), want)
	}
}

func TestEmbedJobThatStartedBeforeAClearKeepsNothing(t *testing.T) {
	f := setup(t, 1)
	clip := f.clips[0]
	objects := newObjects(f.videoID, framesPerClip)
	started, err := f.q.GetClip(f.ctx, clip)
	if err != nil {
		t.Fatal(err)
	}

	// The clear holds the clip while it removes objects, so an embed job
	// finishing then waits for it, and finds its embeddings were deleted.
	objects.removing, objects.release = make(chan struct{}), make(chan struct{})
	cleared := make(chan error, 1)
	go func() {
		_, err := embedding.Clear(f.ctx, f.pool, objects, clip)
		cleared <- err
	}()
	<-objects.removing
	marked := make(chan int64, 1)
	go func() {
		n, err := f.q.SetClipEmbedded(f.ctx, db.SetClipEmbeddedParams{ID: clip, EmbedModel: "sam", ClearedAt: started.EmbeddingsClearedAt})
		if err != nil {
			t.Error(err)
		}
		marked <- n
	}()
	select {
	case n := <-marked:
		t.Fatalf("the embed job marked %d clips while the clear was removing objects", n)
	case <-time.After(300 * time.Millisecond):
	}
	close(objects.release)
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
	if n := <-marked; n != 0 {
		t.Errorf("the embed job that started before the clear marked %d clips embedded", n)
	}
	if embedded, _, _ := f.state(clip); embedded {
		t.Error("the clip is marked embedded")
	}

	// One that started after the clear keeps its result.
	f.embed(clip)
	if embedded, _, _ := f.state(clip); !embedded {
		t.Error("an embed job after the clear did not mark the clip embedded")
	}

	// A clip embedded before this column existed has no clear to compare.
	if _, err := f.pool.Exec(f.ctx, `UPDATE clips SET embeddings_cleared_at = NULL, embedded_at = NULL WHERE id = $1`, clip); err != nil {
		t.Fatal(err)
	}
	n, err := f.q.SetClipEmbedded(f.ctx, db.SetClipEmbeddedParams{ID: clip, EmbedModel: "sam", ClearedAt: pgtype.Timestamptz{}})
	if err != nil || n != 1 {
		t.Errorf("embedding a never-cleared clip: %d rows, %v", n, err)
	}
}
