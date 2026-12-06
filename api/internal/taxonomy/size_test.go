package taxonomy

import (
	"context"
	"math"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
)

func TestLabelTypeSize(t *testing.T) {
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
	s := NewService(pool, nil, nil)
	name := "size_test_" + uuid.NewString()[:8]
	created, err := s.CreateLabelType(ctx, &krillv1.CreateLabelTypeRequest{Name: name, Color: "#ffffff", Size: 0.305})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetLabelType().GetId()
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM label_types WHERE id = $1`, id) })
	if got := created.GetLabelType().GetSize(); got != 0.305 {
		t.Errorf("created size = %v, want 0.305", got)
	}

	for _, bad := range []float64{-0.1, maxSize + 1, math.NaN()} {
		if _, err := s.UpdateLabelType(ctx, &krillv1.UpdateLabelTypeRequest{Id: id, Name: name, Color: "#ffffff", Size: bad}); err == nil {
			t.Errorf("accepted size %v", bad)
		}
	}
	if _, err := s.UpdateLabelType(ctx, &krillv1.UpdateLabelTypeRequest{Id: id, Name: name, Color: "#ffffff", Size: 0.61}); err != nil {
		t.Fatal(err)
	}
	size := func() *float64 {
		t.Helper()
		var v *float64
		if err := pool.QueryRow(ctx, `SELECT size FROM label_types WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := size(); v == nil || *v != 0.61 {
		t.Errorf("updated size = %v, want 0.61", v)
	}
	if _, err := s.UpdateLabelType(ctx, &krillv1.UpdateLabelTypeRequest{Id: id, Name: name, Color: "#ffffff"}); err != nil {
		t.Fatal(err)
	}
	if v := size(); v != nil {
		t.Errorf("size after clearing = %v, want NULL", *v)
	}

	for _, bad := range []struct{ size, lo, hi float64 }{
		{0, -0.1, 0},
		{0, 0, maxSize + 1},
		{0, math.NaN(), 0},
		{0, 0.5, 0.4},
		// Above size·1.5, the bound it leaves unset.
		{0.3, 0.5, 0},
		{0.3, 0, 0.19},
	} {
		req := &krillv1.UpdateLabelTypeRequest{Id: id, Name: name, Color: "#ffffff", Size: bad.size, SizeMin: bad.lo, SizeMax: bad.hi}
		if _, err := s.UpdateLabelType(ctx, req); err == nil {
			t.Errorf("accepted size %v from %v to %v", bad.size, bad.lo, bad.hi)
		}
	}
	got, err := s.UpdateLabelType(ctx, &krillv1.UpdateLabelTypeRequest{Id: id, Name: name, Color: "#ffffff", Size: 0.3, SizeMin: 0.25, SizeMax: 0.6})
	if err != nil {
		t.Fatal(err)
	}
	if lt := got.GetLabelType(); lt.GetSizeMin() != 0.25 || lt.GetSizeMax() != 0.6 {
		t.Errorf("range = %v to %v, want 0.25 to 0.6", lt.GetSizeMin(), lt.GetSizeMax())
	}
}
