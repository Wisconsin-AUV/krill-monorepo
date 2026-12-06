package content

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/compute"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
	"github.com/wauv/krill/api/internal/ingest"
)

func TestDeleteOldEmbeddingsQueuesOnlyOldModelClips(t *testing.T) {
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
	nodes := compute.NewRegistry()
	s := NewService(pool, nil, jobs, nodes, func() int { return 0 }).WithModel(func() string { return "sam-new" })

	var video int64
	err = pool.QueryRow(ctx, `INSERT INTO videos (name, filename, status) VALUES ('harbour.mp4', 'harbour.mp4', 'ready') RETURNING id`).Scan(&video)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, video) })
	var clips []int64
	for i, model := range []string{"sam-old", "sam-new", "sam-old", "sam-old", ""} {
		var c int64
		err := pool.QueryRow(ctx, `
			INSERT INTO clips (video_id, idx, start_frame, frame_count, embedded_at, embed_model)
			VALUES ($1, $2::int, $2::int * 5, 5, CASE WHEN $3 <> '' THEN now() END, $3)
			RETURNING id`, video, i, model,
		).Scan(&c)
		if err != nil {
			t.Fatal(err)
		}
		clips = append(clips, c)
	}
	embedJob, err := jobs.Insert(ctx, ingest.EmbedArgs{ClipID: clips[3]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM river_job WHERE id = $1`, embedJob.Job.ID) })

	// With no worker there is no telling which model is current.
	if _, err := s.PreviewDeleteOldEmbeddings(ctx, &krillv1.PreviewDeleteOldEmbeddingsRequest{}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("preview with no worker: %v, want failed precondition", err)
	}
	if _, err := s.DeleteOldEmbeddings(ctx, &krillv1.DeleteOldEmbeddingsRequest{}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("delete with no worker: %v, want failed precondition", err)
	}
	var queued int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM river_job WHERE kind = $1 AND (args->>'clip_id')::bigint = ANY($2)`,
		embedding.DeleteArgs{}.Kind(), clips,
	).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("%d deletions queued with no worker", queued)
	}

	nodes.RecordWorker("gpu", compute.Report{Model: "sam-new", Sam: compute.Sam{Pinned: true}})
	_, err = s.DeleteOldEmbeddings(ctx, &krillv1.DeleteOldEmbeddingsRequest{CurrentModels: []string{"sam-old"}})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("delete naming other current models: %v, want failed precondition", err)
	}

	res, err := s.DeleteOldEmbeddings(ctx, &krillv1.DeleteOldEmbeddingsRequest{CurrentModels: []string{"sam-new"}})
	if err != nil {
		t.Fatal(err)
	}
	// Not the current clip, the one being embedded, or the one never
	// embedded. Other tests' clips in the database may be old too.
	want := []int64{clips[0], clips[2]}
	if k := res.GetJob().GetKind(); k != krillv1.ContentJobKind_CONTENT_JOB_KIND_DELETE_EMBEDDINGS {
		t.Errorf("job kind %v", k)
	}

	var stored []int64
	if err := pool.QueryRow(ctx, `SELECT river_job_ids FROM content_jobs WHERE id = $1`, res.GetJob().GetId()).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if int(res.GetClips()) != len(stored) || int(res.GetJob().GetTotal()) != len(stored) {
		t.Errorf("queued %d clips in a job of %d, with %d River jobs", res.GetClips(), res.GetJob().GetTotal(), len(stored))
	}
	queuedClips := func(ids []int64) []int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT args FROM river_job WHERE id = ANY($1) AND kind = $2 ORDER BY id`, ids, embedding.DeleteArgs{}.Kind())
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
			if slices.Contains(clips, a.ClipID) {
				got = append(got, a.ClipID)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := queuedClips(stored); !slices.Equal(got, want) {
		t.Errorf("queued deletions for clips %v, want %v", got, want)
	}
	var keep []byte
	if err := pool.QueryRow(ctx, `SELECT args->'keep' FROM river_job WHERE id = $1`, stored[0]).Scan(&keep); err != nil {
		t.Fatal(err)
	}
	if string(keep) != `["sam-new"]` {
		t.Errorf("deletions keep %s", keep)
	}

	var details []byte
	err = pool.QueryRow(ctx, `SELECT details FROM audit_log WHERE action = $1 ORDER BY id DESC LIMIT 1`, audit.EmbedDeleteOld).Scan(&details)
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Clips   int      `json:"clips"`
		Old     []string `json:"old_models"`
		Current []string `json:"current_models"`
	}
	if err := json.Unmarshal(details, &d); err != nil {
		t.Fatal(err)
	}
	if d.Clips != len(stored) || !slices.Contains(d.Old, "sam-old") || slices.Contains(d.Old, "sam-new") || !slices.Equal(d.Current, []string{"sam-new"}) {
		t.Errorf("audit entry %+v", d)
	}

	// An unpinned worker switches to the setting, so both stay.
	nodes.RecordWorker("gpu", compute.Report{Model: "sam-old"})
	_, err = s.DeleteOldEmbeddings(ctx, &krillv1.DeleteOldEmbeddingsRequest{CurrentModels: []string{"sam-new"}})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("delete while the worker switches models: %v, want failed precondition", err)
	}
	res, err = s.DeleteOldEmbeddings(ctx, &krillv1.DeleteOldEmbeddingsRequest{CurrentModels: []string{"sam-old", "sam-new"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetJob() != nil {
		if err := pool.QueryRow(ctx, `SELECT river_job_ids FROM content_jobs WHERE id = $1`, res.GetJob().GetId()).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if got := queuedClips(stored); len(got) > 0 {
			t.Errorf("queued deletions for clips %v with sam-old current", got)
		}
	}
}

func TestOldSummary(t *testing.T) {
	for _, tt := range []struct {
		clips  int
		models []string
		want   string
	}{
		{1, []string{"facebook/sam2.1-hiera-tiny"}, "1 clip from facebook/sam2.1-hiera-tiny"},
		{4, []string{"a", "b"}, "4 clips from a and b"},
		{9, []string{"a", "b", "c"}, "9 clips from 3 old models"},
		{2, []string{""}, "2 clips from an unrecorded model"},
	} {
		if got := oldSummary(tt.clips, tt.models); got != tt.want {
			t.Errorf("oldSummary(%d, %q) = %q, want %q", tt.clips, tt.models, got, tt.want)
		}
	}
}
