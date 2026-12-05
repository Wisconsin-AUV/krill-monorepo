package embedding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/riverqueue/river"
)

// CleanupArgs deletes the embeddings of clips unused for the retention
// setting's days, then those from SAM models no online GPU worker runs.
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "clean_up_embeddings" }

func (CleanupArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

// CleanupHour is when the daily cleanup runs, in the API's time zone.
const CleanupHour = 4

type daily struct{ hour int }

func (d daily) Next(t time.Time) time.Time {
	next := time.Date(t.Year(), t.Month(), t.Day(), d.hour, 0, 0, 0, t.Location())
	if !next.After(t) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// CleanupJob runs the cleanup once a day at CleanupHour. It doesn't run on
// start, when no GPU worker has reported its model yet.
func CleanupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		daily{CleanupHour},
		func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil },
		&river.PeriodicJobOpts{ID: "clean_up_embeddings"},
	)
}

type CleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	conn  Conn
	store Objects
	// days is the live retention setting. 0 keeps embeddings however long
	// they go unused.
	days func() int
	// models is CurrentModels on the live workers and setting.
	models func() ([]string, error)
}

func NewCleanupWorker(conn Conn, store Objects, days func() int, models func() ([]string, error)) *CleanupWorker {
	return &CleanupWorker{conn: conn, store: store, days: days, models: models}
}

func (w *CleanupWorker) Timeout(*river.Job[CleanupArgs]) time.Duration { return time.Hour }

func (w *CleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	days := w.days()
	var unused Freed
	if days > 0 {
		var err error
		unused, err = ClearAllUnused(ctx, w.conn, w.store, time.Now().AddDate(0, 0, -days))
		if err != nil {
			return fmt.Errorf("delete unused embeddings: %w", err)
		}
	}
	var old Freed
	keep, err := w.models()
	switch {
	case errors.Is(err, ErrNoModel):
		slog.InfoContext(ctx, "skipped deleting old-model embeddings", "reason", err.Error())
	case err != nil:
		return err
	default:
		old, err = ClearOldModels(ctx, w.conn, w.store, keep)
		if err != nil {
			return fmt.Errorf("delete old-model embeddings: %w", err)
		}
	}
	slog.InfoContext(ctx, "cleaned up embeddings",
		"freed", humanize.IBytes(uint64(max(unused.Bytes+old.Bytes, 0))),
		"retention_days", days,
		"unused_clips", unused.Clips,
		"unused_bytes", unused.Bytes,
		"unused_skipped", unused.Skipped,
		"old_model_clips", old.Clips,
		"old_model_bytes", old.Bytes,
		"old_model_skipped", old.Skipped,
		"current_models", keep,
	)
	return nil
}
