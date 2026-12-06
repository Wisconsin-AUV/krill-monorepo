package camera

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/internal/db"
)

func TestSaveCameraProfile(t *testing.T) {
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
	const serial = "test-59343135"
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM camera_profile_versions WHERE serial = $1`, serial)
	}
	cleanup()
	t.Cleanup(cleanup)
	s := NewService(pool)

	snell := &krillv1.CameraProfileSettings{Rectify: true, Snell: &krillv1.SnellCorrection{RefractiveIndex: 1.333}}
	_, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Settings: snell})
	if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "calibration file") {
		t.Fatalf("a new profile without a calibration file: %v", err)
	}
	_, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Conf: "[STEREO]\nBaseline=1\n", Settings: snell})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a calibration file with no cameras: %v", err)
	}

	res, err := s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{
		Serial: serial, Conf: testConf, ConfFilename: `C:\calib\SN59343135.conf`, Settings: snell,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := res.GetProfile()
	if p.GetVersion() != 1 || p.GetConfFilename() != "SN59343135.conf" || !proto.Equal(p.GetSettings(), snell) {
		t.Errorf("saved %v", p)
	}
	if len(p.GetOutputs()) != 1 || p.GetOutputs()[0].GetResolution() != "FHD" || p.GetOutputs()[0].GetHorizontalFovDeg() > 75 {
		t.Errorf("outputs %v", p.GetOutputs())
	}

	_, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Conf: testConf, Settings: snell})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("adding a profile the serial already has: %v", err)
	}

	// An edit that keeps the file adds a version with it.
	air := &krillv1.CameraProfileSettings{Rectify: true}
	res, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Settings: air, BaseVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.GetProfile(); p.GetVersion() != 2 || p.GetConf() != testConf || p.GetConfFilename() != "SN59343135.conf" || p.GetSettings().GetSnell() != nil {
		t.Errorf("edited %v", p)
	}
	_, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Settings: snell, BaseVersion: 1})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("an edit of an old version: %v", err)
	}

	list, err := s.ListCameraProfiles(ctx, &krillv1.ListCameraProfilesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range list.GetProfiles() {
		if p.GetSerial() == serial {
			found = true
			if p.GetVersion() != 2 {
				t.Errorf("listed version %d, want the latest", p.GetVersion())
			}
		}
	}
	if !found {
		t.Error("the profile isn't listed")
	}

	// The first version still corrects as it did.
	v1, err := db.New(pool).GetCameraProfileVersion(ctx, mustVersionID(t, pool, serial, 1))
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(v1, 1920, 1080)
	if err != nil {
		t.Fatal(err)
	}
	if c.Settings.Snell == nil || c.Intrinsics(Left).Fx < 1300 {
		t.Errorf("version 1 loads as %+v", c.Intrinsics(Left))
	}
	if _, err := Load(v1, 1920, 1200); err == nil || !strings.Contains(err.Error(), "no FHD1200") {
		t.Errorf("loading a resolution the file lacks: %v", err)
	}
}

func mustVersionID(t *testing.T, pool *pgxpool.Pool, serial string, version int) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(t.Context(), `SELECT id FROM camera_profile_versions WHERE serial = $1 AND version = $2`, serial, version).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSaveCameraProfileHousingMask(t *testing.T) {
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
	const serial = "test-housing"
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM camera_profile_versions WHERE serial = $1`, serial)
	}
	cleanup()
	t.Cleanup(cleanup)
	s := NewService(pool)
	settings := &krillv1.CameraProfileSettings{Rectify: true}
	mask := maskPNG(t, 3840, 1080, func(x, _ int) bool { return x > 3800 })

	_, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{
		Serial: serial, Conf: testConf, Settings: settings, HousingMask: maskPNG(t, 1920, 1080, func(int, int) bool { return true }),
	})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a mask of one eye: %v", err)
	}
	res, err := s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Conf: testConf, Settings: settings, HousingMask: mask})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(res.GetProfile().GetHousingMask(), mask) {
		t.Error("the mask wasn't saved")
	}
	// Editing other settings keeps the mask, as a new version.
	res, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Settings: settings, BaseVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.GetProfile(); p.GetVersion() != 2 || !bytes.Equal(p.GetHousingMask(), mask) {
		t.Errorf("version %d kept the mask: %v", p.GetVersion(), bytes.Equal(p.GetHousingMask(), mask))
	}
	res, err = s.SaveCameraProfile(ctx, &krillv1.SaveCameraProfileRequest{Serial: serial, Settings: settings, BaseVersion: 2, RemoveHousingMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.GetProfile(); p.GetVersion() != 3 || p.GetHousingMask() != nil {
		t.Errorf("version %d still has a mask", p.GetVersion())
	}
}
