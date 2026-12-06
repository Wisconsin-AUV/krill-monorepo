package tracker

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wauv/krill/api/internal/db"
)

func TestTaskFramesRecordsEmbeddingsUsedHourly(t *testing.T) {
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
	q := db.New(pool)

	var clipID int64
	err = pool.QueryRow(ctx, `
		WITH v AS (
			INSERT INTO videos (name, filename, status, frame_count) VALUES ('v', 'v.mp4', 'ready', 10) RETURNING id
		)
		INSERT INTO clips (video_id, idx, start_frame, frame_count) SELECT id, 0, 0, 10 FROM v RETURNING id`,
	).Scan(&clipID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = (SELECT video_id FROM clips WHERE id = $1)`, clipID)
	})

	used := func() (embedded, used pgtype.Timestamptz) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT embedded_at, embeddings_used_at FROM clips WHERE id = $1`, clipID).Scan(&embedded, &used); err != nil {
			t.Fatal(err)
		}
		return embedded, used
	}
	send := func() {
		t.Helper()
		clip, err := q.GetClip(ctx, clipID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := taskFrames(ctx, q, nil, clip, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// age moves both timestamps back, as if the clip was embedded and last
	// used that long ago.
	age := func(embedded, used string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			UPDATE clips SET embedded_at = now() - $2::interval, embeddings_used_at = now() - $3::interval WHERE id = $1`,
			clipID, embedded, used); err != nil {
			t.Fatal(err)
		}
	}

	send()
	if _, u := used(); u.Valid {
		t.Fatalf("a clip without embeddings was marked used at %v", u.Time)
	}
	if n, err := q.MarkClipEmbeddingsUsed(ctx, clipID); err != nil || n != 0 {
		t.Fatalf("marking a clip without embeddings changed %d rows, err %v", n, err)
	}

	if n, err := q.SetClipEmbedded(ctx, db.SetClipEmbeddedParams{ID: clipID, EmbedModel: "sam"}); err != nil || n != 1 {
		t.Fatalf("marking the clip embedded changed %d rows, err %v", n, err)
	}
	if e, u := used(); !u.Valid || !u.Time.Equal(e.Time) {
		t.Fatalf("after embedding, used at %v, want the embed time %v", u, e.Time)
	}

	// The first use after embedding always counts, however recent the embed.
	age("10 minutes", "10 minutes")
	send()
	e, first := used()
	if !first.Time.After(e.Time) {
		t.Fatalf("first use after embedding left used at %v, embedded %v", first.Time, e.Time)
	}

	send()
	if _, u := used(); !u.Time.Equal(first.Time) {
		t.Fatalf("a second use right after the first moved used at from %v to %v", first.Time, u.Time)
	}

	age("2 hours", "59 minutes")
	_, before := used()
	send()
	if _, u := used(); !u.Time.Equal(before.Time) {
		t.Fatalf("a use 59 minutes after the last moved used at from %v to %v", before.Time, u.Time)
	}

	age("2 hours", "61 minutes")
	_, before = used()
	send()
	if _, u := used(); !u.Time.After(before.Time) {
		t.Fatalf("a use 61 minutes after the last left used at %v", u.Time)
	}
}
