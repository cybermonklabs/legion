package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

func TestCopyRecordsSearchItemsByKindAndRefusesOnlyAKindThatItDoesNotFill(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeResumeCopySource(t, database)
	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	check := func() (copySearchBefore, error) {
		t.Helper()
		var out bytes.Buffer
		err := checkCopySearchBefore(ctx, database.Pool, &out)
		var before copySearchBefore
		if decodeErr := json.Unmarshal(out.Bytes(), &before); decodeErr != nil {
			t.Fatalf("the check printed %q: %v", &out, decodeErr)
		}
		return before, err
	}
	run := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	whole, err := check()
	if err != nil || whole.Uncounted != "" || !maps.Equal(whole.Rows, whole.Eligible) || len(whole.Rows) != 5 || whole.Rows["issue"] != 4 {
		t.Fatalf("a drained database: %+v, %v, want equal counts of the five kinds, four issues and no refusal", whole, err)
	}
	for kind, n := range whole.Rows {
		if n == 0 || whole.Queued[kind] != 0 {
			t.Fatalf("the database holds %d rows of kind %s and %d queued, want a row or more and none queued", n, kind, whole.Queued[kind])
		}
	}

	run(`insert into search_items select (jsonb_populate_record(s, '{"id": "GONE-1"}')).* from search_items s where kind = 'issue' limit 1`)
	run(`delete from search_items where kind in ('ask', 'message')`)
	run(`insert into search_items_queue (kind, item_id) select 'ask', min(id::text) from asks`)
	stale := copySearchBefore{Rows: maps.Clone(whole.Rows), Eligible: whole.Eligible, Queued: maps.Clone(whole.Queued)}
	stale.Rows["issue"], stale.Rows["ask"], stale.Rows["message"], stale.Queued["ask"] = 5, 0, 0, 1
	if before, err := check(); err != nil || !reflect.DeepEqual(before, stale) {
		t.Errorf("an index with a row too many and two kinds with none: %+v, %v, want %+v and no refusal", before, err, stale)
	}
	run(`drop table if exists search_items_fill`)
	if before, err := check(); err != nil || !reflect.DeepEqual(before, stale) {
		t.Errorf("the same index where the server has dropped its fill's record: %+v, %v, want %+v and no refusal", before, err, stale)
	}

	run(`alter table search_items drop constraint search_items_kind_check`)
	run(`insert into search_items select (jsonb_populate_record(s, '{"kind": "milestone"}')).* from search_items s where kind = 'issue' limit 1`)
	if before, err := check(); err == nil || !strings.Contains(err.Error(), "does not fill") || !strings.HasSuffix(err.Error(), ": milestone (1 rows)") || before.Rows["milestone"] != 1 {
		t.Errorf("a database whose server searches a kind that no copy fills: %+v, %v, want its row counted and a refusal that names milestone alone", before, err)
	}
	run(`drop table search_items cascade`)
	if before, err := check(); err != nil || !strings.Contains(before.Uncounted, "older than public.search_items") || before.Rows != nil {
		t.Errorf("a database with no search_items: %+v, %v, want the field to say so and no refusal", before, err)
	}
}

func TestCopyFillsCountsBeforeTheMultiplyAlone(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"-mark-serving": {"-mark-serving"}, "-copy-id": {"-copy-id", "a-copy"}, "-out": {"-out", "."},
	} {
		if err := runCopyFills(append([]string{"-before-multiply", "-dsn-file", "absent"}, args...)); err == nil || !strings.Contains(err.Error(), "-before-multiply") {
			t.Errorf("-before-multiply with %s answered %v, want it refused", name, err)
		}
	}
	if err := runCopyFills([]string{"-before-multiply"}); err == nil || !strings.Contains(err.Error(), "-dsn-file is required") {
		t.Errorf("-before-multiply with no database answered %v, want -dsn-file asked for", err)
	}
}
