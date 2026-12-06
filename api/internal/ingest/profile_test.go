package ingest

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wauv/krill/api/internal/db"
)

func TestLoadCorrection(t *testing.T) {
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
	const serial = "ingest-test-1"
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM camera_profile_versions WHERE serial = $1`, serial)
	}
	cleanup()
	t.Cleanup(cleanup)
	q := db.New(pool)
	rec := &zedRecording{Serial: serial, Width: 32, Height: 16}

	_, _, err = loadCorrection(ctx, q, rec)
	if err == nil || !strings.Contains(err.Error(), "no camera profile for ZED serial "+serial) {
		t.Fatalf("a serial without a profile: %v", err)
	}

	conf := `[LEFT_CAM_FHD]
fx=700
fy=700
cx=960
cy=540
k1=0
k2=0
p1=0
p2=0
k3=0
[RIGHT_CAM_FHD]
fx=700
fy=700
cx=960
cy=540
k1=0
k2=0
p1=0
p2=0
k3=0
[STEREO]
Baseline=50
TY=0
TZ=0
RX_FHD=0
CV_FHD=0
RZ_FHD=0
`
	for v := 1; v <= 2; v++ {
		_, err := q.CreateCameraProfileVersion(ctx, db.CreateCameraProfileVersionParams{
			Serial: serial, Conf: conf, Rectify: true, Snell: v == 2, RefractiveIndex: 1.333,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = loadCorrection(ctx, q, rec)
	if err == nil || !strings.Contains(err.Error(), "no ZED resolution is 32x16") {
		t.Fatalf("a recording at a size the profile can't correct: %v", err)
	}
	rec.Width, rec.Height = 1920, 1080
	profile, c, err := loadCorrection(ctx, q, rec)
	if err != nil {
		t.Fatal(err)
	}
	if profile.Version != 2 || c.Settings.Snell == nil {
		t.Errorf("loaded version %d with Snell %v, want the latest", profile.Version, c.Settings.Snell)
	}
}
