package queue

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/auth"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/embedding"
)

func TestClaimNextClipEmbedsTheClip(t *testing.T) {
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
	s := NewService(pool, nil).WithEmbedding(embedding.NewOnDemand(pool, jobs,
		func() bool { return true },
		func() ([]string, error) { return []string{"small"}, nil }))

	var me db.User
	err = pool.QueryRow(ctx, `
		INSERT INTO users (name, username, email, role) VALUES ('Ada', $1, $1 || '@example.com', 'labeler')
		RETURNING id, name, username, role`, "embed-test-"+uuid.NewString()[:8],
	).Scan(&me.ID, &me.Name, &me.Username, &me.Role)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, me.ID) })
	var videoID, clipID int64
	err = pool.QueryRow(ctx, `INSERT INTO videos (name, filename, status) VALUES ('v', 'v.mp4', 'ready') RETURNING id`).Scan(&videoID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, videoID) })
	err = pool.QueryRow(ctx, `
		WITH c AS (
			INSERT INTO clips (video_id, idx, start_frame, frame_count) VALUES ($1, 0, 0, 1) RETURNING id
		), f AS (
			INSERT INTO frames (video_id, clip_id, idx, phash) SELECT $1, id, 0, 0 FROM c
		)
		SELECT id FROM c`, videoID,
	).Scan(&clipID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM river_job WHERE kind = 'embed' AND (args->>'clip_id')::bigint = $1`, clipID)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO clip_claims (clip_id, user_id) VALUES ($1, $2)`, clipID, me.ID); err != nil {
		t.Fatal(err)
	}

	res, err := s.ClaimNextClip(auth.WithUser(ctx, me), &krillv1.ClaimNextClipRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetClipId() != clipID {
		t.Fatalf("claimed clip %d, want the open clip %d", res.GetClipId(), clipID)
	}
	var n int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM river_job WHERE kind = 'embed' AND (args->>'clip_id')::bigint = $1 AND state = 'available'`,
		clipID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d embed jobs queued for the claimed clip, want 1", n)
	}
}
