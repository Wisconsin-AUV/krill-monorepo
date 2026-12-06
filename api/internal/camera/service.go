package camera

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"strings"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/gen/krill/v1/krillv1connect"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/auth"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/rpc"
)

const (
	maxConf     = 64 << 10
	maxFilename = 255
)

// The ZED SDK names an SVO2's topics after the serial, so it's kept to
// characters a topic name has.
var serialPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type Service struct {
	krillv1connect.UnimplementedCameraServiceHandler
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: db.New(pool)}
}

func (s *Service) ListCameraProfiles(ctx context.Context, _ *krillv1.ListCameraProfilesRequest) (*krillv1.ListCameraProfilesResponse, error) {
	rows, err := s.q.ListCameraProfiles(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "list camera profiles")
	}
	out := make([]*krillv1.CameraProfile, len(rows))
	for i, r := range rows {
		out[i] = toProto(db.CameraProfileVersion{
			ID: r.ID, Serial: r.Serial, Version: r.Version, Conf: r.Conf, ConfFilename: r.ConfFilename,
			Rectify: r.Rectify, Snell: r.Snell, RefractiveIndex: r.RefractiveIndex, WaterFocalLength: r.WaterFocalLength,
			CenterX: r.CenterX, CenterY: r.CenterY, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
			HousingMask: r.HousingMask,
		}, r.CreatedByName.String, r.VideoCount)
	}
	return &krillv1.ListCameraProfilesResponse{Profiles: out}, nil
}

func (s *Service) SaveCameraProfile(ctx context.Context, req *krillv1.SaveCameraProfileRequest) (*krillv1.SaveCameraProfileResponse, error) {
	serial := strings.TrimSpace(req.GetSerial())
	if !serialPattern.MatchString(serial) {
		return nil, rpc.Invalid("serial must be 1 to 64 letters, digits, dashes, or underscores")
	}
	settings, err := settingsFromProto(req.GetSettings())
	if err != nil {
		return nil, rpc.Invalid("%s", err.Error())
	}
	filename := strings.TrimSpace(path.Base(strings.ReplaceAll(req.GetConfFilename(), `\`, "/")))
	if filename == "." || filename == "/" {
		filename = ""
	}
	if len(filename) > maxFilename {
		return nil, rpc.Invalid("filename must be at most %d bytes", maxFilename)
	}
	if len(req.GetConf()) > maxConf {
		return nil, rpc.Invalid("the calibration file must be at most %d KB", maxConf>>10)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	current, err := q.GetCameraProfile(ctx, serial)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, rpc.DBError(err, "camera profile")
	}
	switch base := req.GetBaseVersion(); {
	case base == 0 && exists:
		return nil, failed("serial %s already has a profile", serial)
	case base != 0 && !exists:
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("serial %s has no profile", serial))
	case base != 0 && base != current.Version:
		return nil, failed("the profile was saved as version %d since you opened it; reload to see it", current.Version)
	}
	conf := req.GetConf()
	if conf == "" {
		if !exists {
			return nil, rpc.Invalid("a new profile needs the camera's calibration file")
		}
		conf, filename = current.Conf, current.ConfFilename
	}
	parsed, err := ParseConf(conf)
	if err != nil {
		return nil, rpc.Invalid("calibration file: %s", err.Error())
	}
	// Pixel settings fit one resolution, so others may not correct; the
	// profile lists those, and their recordings fail to import.
	usable := false
	var first *krillv1.CameraOutput
	for _, out := range outputs(parsed, settings) {
		usable = usable || out.Error == ""
		if first == nil {
			first = out
		}
	}
	if !usable {
		return nil, rpc.Invalid("%s: %s", first.GetResolution(), first.GetError())
	}
	var housing []byte
	switch {
	case req.GetRemoveHousingMask():
	case len(req.GetHousingMask()) > 0:
		housing = req.GetHousingMask()
	case exists:
		housing = current.HousingMask
	}
	if housing != nil {
		if err := CheckHousingMask(parsed, housing); err != nil {
			return nil, rpc.Invalid("%s", err.Error())
		}
	}

	params := db.CreateCameraProfileVersionParams{
		Serial: serial, Conf: conf, ConfFilename: filename, Rectify: settings.Rectify,
		Snell: settings.Snell != nil, RefractiveIndex: 1.333, HousingMask: housing,
	}
	if sn := settings.Snell; sn != nil {
		params.RefractiveIndex, params.WaterFocalLength = sn.N, sn.FocalLength
		if sn.Center != nil {
			params.CenterX = pgtype.Float8{Float64: sn.Center.X, Valid: true}
			params.CenterY = pgtype.Float8{Float64: sn.Center.Y, Valid: true}
		}
	}
	if id := auth.CallerID(ctx); id != uuid.Nil {
		params.CreatedBy = pgtype.UUID{Bytes: id, Valid: true}
	}
	v, err := q.CreateCameraProfileVersion(ctx, params)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, failed("someone else saved serial %s's profile at the same time; reload to see it", serial)
	}
	if err != nil {
		return nil, rpc.Internal(err, "save camera profile")
	}
	err = audit.Record(ctx, q, audit.Entry{
		Action:     audit.CameraProfileSave,
		TargetType: audit.TargetCameraProfile,
		TargetID:   serial,
		TargetName: serial,
		Details: map[string]any{
			"version": v.Version, "conf_changed": !exists || conf != current.Conf, "rectify": v.Rectify,
			"snell": v.Snell, "refractive_index": v.RefractiveIndex, "water_focal_length": v.WaterFocalLength,
			"housing_mask": v.HousingMask != nil, "housing_mask_changed": !bytes.Equal(v.HousingMask, current.HousingMask),
		},
	})
	if err != nil {
		return nil, rpc.Internal(err, "record audit entry")
	}
	count, err := q.CountCameraProfileVideos(ctx, serial)
	if err != nil {
		return nil, rpc.Internal(err, "count videos")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	sess, _ := auth.SessionFrom(ctx)
	return &krillv1.SaveCameraProfileResponse{Profile: toProto(v, sess.User.Name, count)}, nil
}

func settingsFromProto(p *krillv1.CameraProfileSettings) (Settings, error) {
	s := Settings{Rectify: p.GetRectify()}
	if sn := p.GetSnell(); sn != nil {
		s.Snell = &Snell{N: sn.GetRefractiveIndex(), FocalLength: sn.GetFocalLength()}
		if sn.CenterX != nil || sn.CenterY != nil {
			if sn.CenterX == nil || sn.CenterY == nil {
				return Settings{}, errors.New("image center needs both x and y")
			}
			s.Snell.Center = &Point{X: sn.GetCenterX(), Y: sn.GetCenterY()}
		}
	}
	return s, s.Validate()
}

func toProto(v db.CameraProfileVersion, by string, videos int32) *krillv1.CameraProfile {
	s := SettingsOf(v)
	settings := &krillv1.CameraProfileSettings{Rectify: s.Rectify}
	if sn := s.Snell; sn != nil {
		settings.Snell = &krillv1.SnellCorrection{RefractiveIndex: sn.N, FocalLength: sn.FocalLength}
		if sn.Center != nil {
			settings.Snell.CenterX, settings.Snell.CenterY = &sn.Center.X, &sn.Center.Y
		}
	}
	out := &krillv1.CameraProfile{
		Serial:       v.Serial,
		Version:      v.Version,
		Conf:         v.Conf,
		ConfFilename: v.ConfFilename,
		Settings:     settings,
		UpdatedBy:    by,
		UpdatedAt:    timestamppb.New(v.CreatedAt.Time),
		VideoCount:   videos,
		HousingMask:  v.HousingMask,
	}
	if conf, err := ParseConf(v.Conf); err == nil {
		out.Outputs = outputs(conf, s)
	}
	return out
}

// outputs describes what s makes of each resolution conf calibrates.
func outputs(conf *Conf, s Settings) []*krillv1.CameraOutput {
	var out []*krillv1.CameraOutput
	for _, r := range resolutions {
		rig, err := conf.rig(r.name, r.width, r.height)
		if err != nil {
			continue
		}
		o := &krillv1.CameraOutput{Resolution: r.name, Width: int32(r.width), Height: int32(r.height)} //nolint:gosec // ZED frame sizes
		c, err := New(rig, s)
		if err != nil {
			o.Error = err.Error()
			out = append(out, o)
			continue
		}
		k := c.Intrinsics(Left)
		o.FocalLength, o.CenterX, o.CenterY, o.BaselineM = k.Fx, k.Cx, k.Cy, c.Baseline
		deg := func(lo, hi, f float64) float64 { return (math.Atan(lo/f) + math.Atan(hi/f)) * 180 / math.Pi }
		o.HorizontalFovDeg = deg(k.Cx+0.5, float64(r.width)-0.5-k.Cx, k.Fx)
		o.VerticalFovDeg = deg(k.Cy+0.5, float64(r.height)-0.5-k.Cy, k.Fy)
		out = append(out, o)
	}
	return out
}

func failed(format string, args ...any) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(format, args...))
}
