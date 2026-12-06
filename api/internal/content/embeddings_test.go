package content

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/compute"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
)

func TestDeleteEmbeddingsQueuesEveryClipOfAVideo(t *testing.T) {
	url := os.Getenv("KRILL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KRILL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(pool, nil, jobs, compute.NewRegistry(), func() int { return 0 })

	// video makes a video with a clip per entry of trashed, embedded ones
	// at even indexes.
	video := func(name string, trashed ...bool) (int64, []int64) {
		var id int64
		err := pool.QueryRow(ctx, `INSERT INTO videos (name, filename, status) VALUES ($1, $1, 'ready') RETURNING id`, name).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, id) })
		var clips []int64
		for i, gone := range trashed {
			var c int64
			err := pool.QueryRow(ctx, `
				INSERT INTO clips (video_id, idx, start_frame, frame_count, deleted_at, embedded_at, embed_model)
				VALUES ($1, $2::int, $2::int * 5, 5, CASE WHEN $3 THEN now() END, CASE WHEN $2::int % 2 = 0 THEN now() END, 'sam')
				RETURNING id`, id, i, gone,
			).Scan(&c)
			if err != nil {
				t.Fatal(err)
			}
			clips = append(clips, c)
		}
		return id, clips
	}
	harbour, harbourClips := video("harbour.mp4", false, false, true)
	_, poolClips := video("pool.mp4", false, true)

	res, err := s.DeleteEmbeddings(ctx, &krillv1.DeleteEmbeddingsRequest{
		VideoIds: []int64{harbour},
		ClipIds:  []int64{poolClips[0], poolClips[1], harbourClips[0]},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Every harbour clip, the trashed one too, and the live pool clip.
	want := append(slices.Clone(harbourClips), poolClips[0])
	if int(res.GetClips()) != len(want) || int(res.GetJob().GetTotal()) != len(want) {
		t.Errorf("queued %d clips in a job of %d, want %d", res.GetClips(), res.GetJob().GetTotal(), len(want))
	}
	if k := res.GetJob().GetKind(); k != krillv1.ContentJobKind_CONTENT_JOB_KIND_DELETE_EMBEDDINGS {
		t.Errorf("job kind %v", k)
	}
	if got := res.GetJob().GetSummary(); got != "1 video, 1 clip" {
		t.Errorf("summary %q", got)
	}

	var stored []int64
	if err := pool.QueryRow(ctx, `SELECT river_job_ids FROM content_jobs WHERE id = $1`, res.GetJob().GetId()).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT args FROM river_job WHERE id = ANY($1) AND kind = $2`, stored, embedding.DeleteArgs{}.Kind())
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var a embedding.DeleteArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}
		got = append(got, a.ClipID)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("queued deletions for clips %v, want %v", got, want)
	}

	var details []byte
	err = pool.QueryRow(ctx, `SELECT details FROM audit_log WHERE action = $1 ORDER BY id DESC LIMIT 1`, audit.EmbedDelete).Scan(&details)
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Clips    int `json:"clips"`
		Embedded int `json:"embedded_clips"`
	}
	if err := json.Unmarshal(details, &d); err != nil {
		t.Fatal(err)
	}
	if d.Clips != 4 || d.Embedded != 3 {
		t.Errorf("audit entry counts %d clips, %d embedded, want 4 and 3", d.Clips, d.Embedded)
	}

	// The jobs clear each clip when they run, not the request.
	var embedded int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM clips WHERE id = ANY($1) AND embedded_at IS NOT NULL`, want).Scan(&embedded); err != nil {
		t.Fatal(err)
	}
	if embedded != 3 {
		t.Errorf("%d clips embedded before the jobs ran, want 3", embedded)
	}

	if _, err := s.DeleteEmbeddings(ctx, &krillv1.DeleteEmbeddingsRequest{}); err == nil {
		t.Error("deleting the embeddings of nothing succeeded")
	}
}
