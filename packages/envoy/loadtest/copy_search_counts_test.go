package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCopySearchSourceSnapshotSurvivesAStoppedCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SNAP", 2)
	applyCopyBehaviorMigration(t, database)
	installSupportedCopyLedger(t, database, 0)
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	opts.CopyID = "search-snapshot"
	opts.Multiple = 2
	opts.AfterCopyFills = []string{"search_items"}
	opts.StopAfterSteps = 1
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("first multiply: %v", err)
	}
	read := func() map[string]int64 {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(opts.OutDir, copyRecordFile))
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			Source map[string]int64 `json:"search_sources"`
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		if len(record.Source) != 5 || record.Source["issue"] != 2 {
			t.Fatalf("source snapshot = %v, want all five kinds and two issues", record.Source)
		}
		return record.Source
	}
	read()
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('SNAP-99', 'SNAP', 99, 'An added issue', 'triage', '{"kind":"user","id":"alice"}', 'z')`); err != nil {
		t.Fatal(err)
	}
	_, _ = copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	read()
}
