package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const copyStepsFile = "copy-steps.json"

type copyStepsRecord struct {
	CopyID        string         `json:"copy_id"`
	RestoreStages []restoreStage `json:"restore_stages"`
	Steps         []copyStepDone `json:"steps"`
	Unread        string         `json:"unread,omitempty"`
}

type copyStepDone struct {
	Step    string    `json:"step"`
	Table   string    `json:"table,omitempty"`
	Replica int       `json:"replica"`
	DoneAt  time.Time `json:"done_at"`
}

func readCopySteps(ctx context.Context, pool *store.Pool, copyID string) (copyStepsRecord, error) {
	out := copyStepsRecord{CopyID: copyID, RestoreStages: []restoreStage{}, Steps: []copyStepDone{}}
	restore, restored, err := readRestoreSource(ctx, pool)
	if err != nil {
		return out, err
	}
	if restored && restore.Stages != nil {
		out.RestoreStages = restore.Stages
	}
	rows, err := pool.Query(ctx, `select step, table_name, replica, done_at from public.loadtest_copy_progress
		where copy_id = $1 order by done_at, step, table_name, replica`, copyID)
	if err != nil {
		return out, fmt.Errorf("read public.loadtest_copy_progress: %w", err)
	}
	var s copyStepDone
	if _, err := pgx.ForEachRow(rows, []any{&s.Step, &s.Table, &s.Replica, &s.DoneAt}, func() error {
		out.Steps = append(out.Steps, s)
		return nil
	}); err != nil {
		return out, fmt.Errorf("read public.loadtest_copy_progress: %w", err)
	}
	return out, nil
}

func writeCopySteps(ctx context.Context, pool *store.Pool, outDir, copyID string, logger *log.Logger) error {
	if strings.TrimSpace(outDir) == "" {
		return nil
	}
	rec, err := readCopySteps(ctx, pool, copyID)
	if err != nil {
		rec = copyStepsRecord{CopyID: copyID, Unread: err.Error()}
		logger.Printf("the fill's steps are unread, so %s says why: %v", copyStepsFile, err)
	}
	encoded, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", copyStepsFile, err)
	}
	path := filepath.Join(outDir, copyStepsFile)
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	logger.Printf("wrote %s: %d restore stages and %d rows of the multiply's steps", path, len(rec.RestoreStages), len(rec.Steps))
	return nil
}
