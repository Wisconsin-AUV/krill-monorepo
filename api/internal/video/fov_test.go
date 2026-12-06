package video

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
)

func TestUpdateVideoFieldOfView(t *testing.T) {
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
	s := NewService(pool, nil, nil, func() bool { return false })
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO videos (name, filename, status) VALUES ('fov', 'v.mp4', 'processing') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM videos WHERE id = $1`, id) })

	update := func(req *krillv1.UpdateVideoRequest) (float64, error) {
		req.Id = id
		res, err := s.UpdateVideo(ctx, req)
		return res.GetVideo().GetFieldOfView(), err
	}
	if got, err := update(&krillv1.UpdateVideoRequest{FieldOfView: proto.Float64(72)}); err != nil || got != 72 {
		t.Fatalf("set 72°: got %v, %v", got, err)
	}
	if got, err := update(&krillv1.UpdateVideoRequest{Notes: proto.String("pool")}); err != nil || got != 72 {
		t.Errorf("editing notes left field of view %v, %v, want 72", got, err)
	}
	for _, bad := range []float64{-1, 180, 200} {
		if _, err := update(&krillv1.UpdateVideoRequest{FieldOfView: proto.Float64(bad)}); err == nil {
			t.Errorf("accepted %v°", bad)
		}
	}
	if got, err := update(&krillv1.UpdateVideoRequest{FieldOfView: proto.Float64(0)}); err != nil || got != 0 {
		t.Errorf("clearing: got %v, %v", got, err)
	}
	var stored *float64
	if err := pool.QueryRow(ctx, `SELECT field_of_view FROM videos WHERE id = $1`, id).Scan(&stored); err != nil || stored != nil {
		t.Errorf("cleared field of view stored as %v, %v, want NULL", stored, err)
	}
}
