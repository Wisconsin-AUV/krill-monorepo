package taxonomy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	krillv1 "github.com/wauv/krill/api/gen/krill/v1"
	"github.com/wauv/krill/api/gen/krill/v1/krillv1connect"
	"github.com/wauv/krill/api/internal/audit"
	"github.com/wauv/krill/api/internal/boxsize"
	"github.com/wauv/krill/api/internal/db"
	"github.com/wauv/krill/api/internal/rpc"
	"github.com/wauv/krill/api/internal/storage"
)

const (
	maxTitleLen       = 60
	maxDescriptionLen = 500
	maxGuidelineLen   = 4000
	maxCaptionLen     = 200
	uploadExpiry      = 15 * time.Minute
	// Matches the clip page's frame URLs so a long session keeps working.
	urlExpiry = 12 * time.Hour
	// maxSize is in meters, longer than any prop a sub would need to find.
	maxSize = 100
)

var exampleName = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Service struct {
	krillv1connect.UnimplementedLabelServiceHandler
	pool  *pgxpool.Pool
	q     *db.Queries
	store *storage.Store
	jobs  *river.Client[pgx.Tx]
}

func NewService(pool *pgxpool.Pool, store *storage.Store, jobs *river.Client[pgx.Tx]) *Service {
	return &Service{pool: pool, q: db.New(pool), store: store, jobs: jobs}
}

func toProto(lt db.LabelType, tracks, boxes int32) (*krillv1.LabelType, error) {
	attrs, err := ParseAttributes(lt.Attributes)
	if err != nil {
		return nil, err
	}
	out := &krillv1.LabelType{
		Id:          lt.ID,
		Name:        lt.Name,
		Title:       lt.Title,
		Color:       lt.Color,
		Description: lt.Description,
		Guideline:   lt.Guideline,
		Position:    lt.Position,
		TrackCount:  tracks,
		BoxCount:    boxes,
		Oriented:    lt.Oriented,
		Size:        lt.Size.Float64,
		SizeMin:     lt.SizeMin.Float64,
		SizeMax:     lt.SizeMax.Float64,
	}
	pose, err := ParsePose(lt)
	if err != nil {
		return nil, err
	}
	out.Keypoints, out.Quads, out.Edges = pose.Proto()
	for _, a := range attrs {
		out.Attributes = append(out.Attributes, &krillv1.LabelAttribute{Name: a.Name, Options: a.Options})
	}
	return out, nil
}

func fromProto(attrs []*krillv1.LabelAttribute) []Attribute {
	out := make([]Attribute, len(attrs))
	for i, a := range attrs {
		out[i] = Attribute{Name: a.GetName(), Options: a.GetOptions()}
	}
	return out
}

type typeInput struct {
	name, title, color, description, guideline string
	attrs                                      []byte
	oriented                                   bool
	size, sizeMin, sizeMax                     pgtype.Float8
	pose                                       Pose
	keypoints, quads, edges                    []byte
}

type typeRequest interface {
	GetName() string
	GetTitle() string
	GetColor() string
	GetDescription() string
	GetGuideline() string
	GetAttributes() []*krillv1.LabelAttribute
	GetOriented() bool
	GetSize() float64
	GetSizeMin() float64
	GetSizeMax() float64
	poseRequest
}

func validate(req typeRequest) (typeInput, error) {
	name, color, clean, err := NormalizeType(req.GetName(), req.GetColor(), fromProto(req.GetAttributes()))
	if err != nil {
		return typeInput{}, rpc.Invalid("%s", err)
	}
	in := typeInput{
		name:        name,
		title:       strings.TrimSpace(req.GetTitle()),
		color:       color,
		description: strings.TrimSpace(req.GetDescription()),
		guideline:   strings.TrimSpace(req.GetGuideline()),
		oriented:    req.GetOriented(),
	}
	for _, f := range []struct {
		field, value string
		max          int
	}{
		{"title", in.title, maxTitleLen},
		{"description", in.description, maxDescriptionLen},
		{"guideline", in.guideline, maxGuidelineLen},
	} {
		if len(f.value) > f.max {
			return typeInput{}, rpc.Invalid("%s must be at most %d characters", f.field, f.max)
		}
	}
	for _, f := range []struct {
		field string
		value float64
		dst   *pgtype.Float8
	}{
		{"size", req.GetSize(), &in.size},
		{"least size", req.GetSizeMin(), &in.sizeMin},
		{"most size", req.GetSizeMax(), &in.sizeMax},
	} {
		if f.value == 0 {
			continue
		}
		if math.IsNaN(f.value) || f.value < 0 || f.value > maxSize {
			return typeInput{}, rpc.Invalid("%s must be between 0 and %d meters", f.field, maxSize)
		}
		*f.dst = pgtype.Float8{Float64: f.value, Valid: true}
	}
	if r, _ := boxsize.RangeOf(in.size.Float64, in.sizeMin.Float64, in.sizeMax.Float64); r.Min > 0 && r.Max > 0 && r.Min > r.Max {
		return typeInput{}, rpc.Invalid("the least size, %.2f m, is more than the most, %.2f m", r.Min, r.Max)
	}
	if in.attrs, err = json.Marshal(clean); err != nil {
		return typeInput{}, rpc.Internal(err, "encode attributes")
	}
	in.pose = poseFromProto(req)
	if err := in.pose.validate(in.oriented); err != nil {
		return typeInput{}, rpc.Invalid("%s", err)
	}
	if in.keypoints, in.quads, in.edges, err = in.pose.Encode(); err != nil {
		return typeInput{}, rpc.Internal(err, "encode keypoints")
	}
	return in, nil
}

func duplicateName(err error, name string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("a label type named %q already exists", name))
	}
	return nil
}

func (s *Service) ListLabelTypes(ctx context.Context, _ *krillv1.ListLabelTypesRequest) (*krillv1.ListLabelTypesResponse, error) {
	types, err := s.list(ctx, s.q)
	if err != nil {
		return nil, err
	}
	return &krillv1.ListLabelTypesResponse{LabelTypes: types}, nil
}

func (s *Service) list(ctx context.Context, q *db.Queries) ([]*krillv1.LabelType, error) {
	rows, err := q.ListLabelTypes(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "list label types")
	}
	examples, err := q.ListLabelExamples(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "list label examples")
	}
	byType := map[int64][]*krillv1.LabelExample{}
	for _, e := range examples {
		byType[e.LabelTypeID] = append(byType[e.LabelTypeID], s.exampleProto(ctx, e))
	}
	out := make([]*krillv1.LabelType, len(rows))
	for i, r := range rows {
		if out[i], err = toProto(r.LabelType, r.TrackCount, r.BoxCount); err != nil {
			return nil, rpc.Internal(err, "decode label type")
		}
		out[i].Examples = byType[r.LabelType.ID]
		out[i].UnrotatedBoxCount = r.UnrotatedBoxCount
		out[i].UnposedBoxCount = r.UnposedBoxCount
		out[i].PosedBoxCount = r.PosedBoxCount
		if k := r.LabelType.ReferenceKey; k.Valid {
			if out[i].ReferenceUrl, err = s.store.PresignGet(ctx, k.String, urlExpiry, ""); err != nil {
				slog.WarnContext(ctx, "presign label reference", "label_type_id", r.LabelType.ID, "err", err)
			}
		}
	}
	return out, nil
}

func (s *Service) exampleProto(ctx context.Context, e db.LabelExample) *krillv1.LabelExample {
	url, err := s.store.PresignGet(ctx, e.ObjectKey, urlExpiry, "")
	if err != nil {
		slog.WarnContext(ctx, "presign label example", "id", e.ID, "err", err)
	}
	return &krillv1.LabelExample{Id: e.ID, Url: url, Caption: e.Caption}
}

func (s *Service) CreateLabelType(ctx context.Context, req *krillv1.CreateLabelTypeRequest) (*krillv1.CreateLabelTypeResponse, error) {
	in, err := validate(req)
	if err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	lt, err := q.CreateLabelType(ctx, db.CreateLabelTypeParams{
		Name: in.name, Title: in.title, Color: in.color, Description: in.description,
		Guideline: in.guideline, Attributes: in.attrs, Oriented: in.oriented,
		Keypoints: in.keypoints, Quads: in.quads, KeypointEdges: in.edges, Size: in.size, SizeMin: in.sizeMin, SizeMax: in.sizeMax,
	})
	if err != nil {
		if dup := duplicateName(err, in.name); dup != nil {
			return nil, dup
		}
		return nil, rpc.Internal(err, "create label type")
	}
	if err := record(ctx, q, audit.LabelTypeCreate, lt, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	out, err := toProto(lt, 0, 0)
	if err != nil {
		return nil, rpc.Internal(err, "decode label type")
	}
	return &krillv1.CreateLabelTypeResponse{LabelType: out}, nil
}

func (s *Service) UpdateLabelType(ctx context.Context, req *krillv1.UpdateLabelTypeRequest) (*krillv1.UpdateLabelTypeResponse, error) {
	in, err := validate(req)
	if err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	before, err := q.GetLabelType(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "label type")
	}
	oldPose, err := ParsePose(before)
	if err != nil {
		return nil, rpc.Internal(err, "decode label type")
	}
	origins, err := in.pose.Origins(oldPose, req.GetKeypointOrigins())
	if err != nil {
		return nil, rpc.Invalid("%s", err)
	}
	var remapped int64
	if origins != nil {
		if remapped, err = q.RemapBoxKeypoints(ctx, db.RemapBoxKeypointsParams{LabelTypeID: before.ID, Origins: origins}); err != nil {
			return nil, rpc.Internal(err, "remap keypoints")
		}
		if err := q.RemapGoldFrameKeypoints(ctx, db.RemapGoldFrameKeypointsParams{LabelTypeID: before.ID, Origins: origins}); err != nil {
			return nil, rpc.Internal(err, "remap gold frame keypoints")
		}
		if err := q.RemapGoldAttemptKeypoints(ctx, db.RemapGoldAttemptKeypointsParams{LabelTypeID: before.ID, Origins: origins}); err != nil {
			return nil, rpc.Internal(err, "remap gold attempt keypoints")
		}
	}
	lt, err := q.UpdateLabelType(ctx, db.UpdateLabelTypeParams{
		ID: req.GetId(), Name: in.name, Title: in.title, Color: in.color, Description: in.description,
		Guideline: in.guideline, Attributes: in.attrs, Oriented: in.oriented,
		Keypoints: in.keypoints, Quads: in.quads, KeypointEdges: in.edges, Size: in.size, SizeMin: in.sizeMin, SizeMax: in.sizeMax,
	})
	if err != nil {
		if dup := duplicateName(err, in.name); dup != nil {
			return nil, dup
		}
		return nil, rpc.DBError(err, "label type")
	}
	changed := changedFields(before, lt)
	if len(changed) > 0 {
		details := map[string]any{"changed": changed}
		if before.Name != lt.Name {
			details["from"], details["to"] = before.Name, lt.Name
		}
		if remapped > 0 {
			details["remapped_boxes"] = remapped
		}
		if err := record(ctx, q, audit.LabelTypeUpdate, lt, details); err != nil {
			return nil, err
		}
	}
	if slices.Contains(changed, "size") {
		if err := s.checkSizes(ctx, tx, q, lt.ID); err != nil {
			return nil, err
		}
	}
	types, err := s.list(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	for _, t := range types {
		if t.GetId() == lt.ID {
			return &krillv1.UpdateLabelTypeResponse{LabelType: t}, nil
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, errors.New("label type not found"))
}

// checkSizes measures again the done boxes of the label type on videos with
// depth, after its size range changed.
func (s *Service) checkSizes(ctx context.Context, tx pgx.Tx, q *db.Queries, labelTypeID int64) error {
	videos, err := q.ListSizeCheckVideos(ctx, labelTypeID)
	if err != nil {
		return rpc.Internal(err, "list videos to check sizes on")
	}
	if len(videos) == 0 {
		return nil
	}
	jobs := make([]river.InsertManyParams, len(videos))
	for i, id := range videos {
		jobs[i] = river.InsertManyParams{Args: boxsize.Args{VideoID: id}}
	}
	if _, err := s.jobs.InsertManyTx(ctx, tx, jobs); err != nil {
		return rpc.Internal(err, "queue box size checks")
	}
	return nil
}

func (s *Service) DeleteLabelType(ctx context.Context, req *krillv1.DeleteLabelTypeRequest) (*krillv1.DeleteLabelTypeResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	lt, err := q.GetLabelType(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "label type")
	}
	tracks, err := q.CountTracksForLabelType(ctx, req.GetId())
	if err != nil {
		return nil, rpc.Internal(err, "count tracks")
	}
	switch {
	case tracks.Live > 0:
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%d tracks use this label type; delete or relabel them first", tracks.Live))
	case tracks.Trashed > 0:
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%d tracks in the trash use this label type; delete them from the trash or merge this type into another", tracks.Trashed))
	}
	if _, err := q.DeleteLabelType(ctx, req.GetId()); err != nil {
		return nil, rpc.Internal(err, "delete label type")
	}
	if err := record(ctx, q, audit.LabelTypeDelete, lt, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	if err := s.store.RemovePrefix(ctx, storage.LabelExamplesPrefix(req.GetId())); err != nil {
		slog.WarnContext(ctx, "remove label examples", "label_type_id", req.GetId(), "err", err)
	}
	return &krillv1.DeleteLabelTypeResponse{}, nil
}

func record(ctx context.Context, q *db.Queries, action string, lt db.LabelType, details any) error {
	err := audit.Record(ctx, q, audit.Entry{
		Action:     action,
		TargetType: audit.TargetLabelType,
		TargetID:   strconv.FormatInt(lt.ID, 10),
		TargetName: lt.Name,
		Details:    details,
	})
	if err != nil {
		return rpc.Internal(err, "record audit entry")
	}
	return nil
}

func changedFields(a, b db.LabelType) []string {
	var out []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"name", a.Name != b.Name},
		{"title", a.Title != b.Title},
		{"color", a.Color != b.Color},
		{"description", a.Description != b.Description},
		{"guideline", a.Guideline != b.Guideline},
		{"attributes", !bytes.Equal(a.Attributes, b.Attributes)},
		{"oriented", a.Oriented != b.Oriented},
		{"size", a.Size != b.Size || a.SizeMin != b.SizeMin || a.SizeMax != b.SizeMax},
		{"keypoints", !bytes.Equal(a.Keypoints, b.Keypoints) || !bytes.Equal(a.Quads, b.Quads) || !bytes.Equal(a.KeypointEdges, b.KeypointEdges)},
	} {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

func (s *Service) ReorderLabelTypes(ctx context.Context, req *krillv1.ReorderLabelTypesRequest) (*krillv1.ReorderLabelTypesResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, rpc.Internal(err, "begin")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	for i, id := range req.GetIds() {
		//nolint:gosec // the number of label types fits in int32
		if err := q.SetLabelTypePosition(ctx, db.SetLabelTypePositionParams{ID: id, Position: int32(i)}); err != nil {
			return nil, rpc.Internal(err, "set position")
		}
	}
	types, err := s.list(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, rpc.Internal(err, "commit")
	}
	return &krillv1.ReorderLabelTypesResponse{LabelTypes: types}, nil
}

func (s *Service) CreateLabelExampleUpload(ctx context.Context, req *krillv1.CreateLabelExampleUploadRequest) (*krillv1.CreateLabelExampleUploadResponse, error) {
	if _, err := s.q.GetLabelType(ctx, req.GetLabelTypeId()); err != nil {
		return nil, rpc.DBError(err, "label type")
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, rpc.Internal(err, "generate key")
	}
	key := storage.LabelExamplesPrefix(req.GetLabelTypeId()) + hex.EncodeToString(b)
	url, err := s.store.PresignPut(ctx, key, uploadExpiry)
	if err != nil {
		return nil, rpc.Internal(err, "presign upload")
	}
	return &krillv1.CreateLabelExampleUploadResponse{Key: key, UploadUrl: url}, nil
}

// ValidExampleKey reports whether key is one CreateLabelExampleUpload could
// have issued for the type. Every labeler gets a read URL for the key, so
// accepting any key would expose videos and datasets.
func ValidExampleKey(labelTypeID int64, key string) bool {
	name, ok := strings.CutPrefix(key, storage.LabelExamplesPrefix(labelTypeID))
	return ok && exampleName.MatchString(name)
}

func (s *Service) AddLabelExample(ctx context.Context, req *krillv1.AddLabelExampleRequest) (*krillv1.AddLabelExampleResponse, error) {
	if !ValidExampleKey(req.GetLabelTypeId(), req.GetKey()) {
		return nil, rpc.Invalid("key was not issued for this label type")
	}
	caption := strings.TrimSpace(req.GetCaption())
	if len(caption) > maxCaptionLen {
		return nil, rpc.Invalid("caption must be at most %d characters", maxCaptionLen)
	}
	exists, err := s.store.Exists(ctx, req.GetKey())
	if err != nil {
		return nil, rpc.Internal(err, "check upload")
	}
	if !exists {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("example image has not been uploaded"))
	}
	e, err := s.q.CreateLabelExample(ctx, db.CreateLabelExampleParams{
		LabelTypeID: req.GetLabelTypeId(), ObjectKey: req.GetKey(), Caption: caption,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("example was already added"))
		}
		return nil, rpc.Internal(err, "add label example")
	}
	return &krillv1.AddLabelExampleResponse{Example: s.exampleProto(ctx, e)}, nil
}

func (s *Service) DeleteLabelExample(ctx context.Context, req *krillv1.DeleteLabelExampleRequest) (*krillv1.DeleteLabelExampleResponse, error) {
	e, err := s.q.DeleteLabelExample(ctx, req.GetId())
	if err != nil {
		return nil, rpc.DBError(err, "label example")
	}
	if err := s.store.Remove(ctx, e.ObjectKey); err != nil {
		slog.WarnContext(ctx, "remove label example", "id", e.ID, "err", err)
	}
	return &krillv1.DeleteLabelExampleResponse{}, nil
}
