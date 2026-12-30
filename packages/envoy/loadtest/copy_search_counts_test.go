package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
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

func TestCopyRefusesADatabaseWhoseSearchItemsAreNotItsLiveItems(t *testing.T) {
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
	refused := func(what string, says ...string) {
		t.Helper()
		_, err := check()
		for _, want := range says {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s answered %v, want a refusal that says %q", what, err, want)
			}
		}
	}
	restore := `insert into search_items select * from held on conflict do nothing`

	whole, err := check()
	if err != nil || whole.Unjudged != "" || !maps.Equal(whole.Rows, whole.Eligible) || len(whole.Rows) != 5 || whole.Rows["issue"] != 4 {
		t.Fatalf("a drained database: %+v, %v, want equal counts of the five kinds, four issues and no refusal", whole, err)
	}
	for kind, n := range whole.Rows {
		if n < 2 || whole.Queued[kind] != 0 {
			t.Fatalf("the database holds %d rows of kind %s and %d queued, want two rows or more and none queued", n, kind, whole.Queued[kind])
		}
	}
	run(`create table held as select * from search_items`)

	run(`delete from search_items where kind = 'issue' and id = (select min(id) from held where kind = 'issue')`)
	run(`insert into search_items_queue (kind, item_id) select 'issue', min(id) from held where kind = 'issue'`)
	if before, err := check(); err != nil || before.Rows["issue"] != 3 || before.Queued["issue"] != 1 {
		t.Errorf("an issue whose row its queued write will make: %+v, %v, want it counted as queued and no refusal", before, err)
	}
	run(`delete from search_items_queue`)
	refused("the same rows with nothing queued", "issue: 3 rows of 4 items, 0 of them queued")

	run(restore)
	run(`delete from search_items s using (select kind, id, row_number() over (partition by kind order by id) n from held) r where r.kind = s.kind and r.id = s.id and r.n % 2 = 0`)
	refused("a database that lacks every second row of each kind", "ask: ", "comment: ", "document: ", "issue: 2 rows of 4 items, 0 of them queued", "message: ")
	run(`update search_items_fill set done = false`)
	if before, err := check(); err != nil || before.Unjudged == "" || before.Rows["issue"] != 2 {
		t.Errorf("the same rows while the fill is not done: %+v, %v, want the counts, why they are not judged and no refusal", before, err)
	}
	run(`update search_items_fill set done = true`)

	run(restore)
	if before, err := check(); err != nil || !maps.Equal(before.Rows, whole.Rows) {
		t.Fatalf("the rows put back: %+v, %v, want the whole database again", before, err)
	}
	run(`insert into search_items select (jsonb_populate_record(s, '{"id": "GONE-1"}')).* from search_items s where kind = 'issue' limit 1`)
	refused("a database with the row of an issue that is gone", "issue: 5 rows of 4 items, 0 of them queued")
	run(`delete from search_items where id = 'GONE-1'`)
	run(`alter table search_items drop constraint search_items_kind_check`)
	run(`insert into search_items select (jsonb_populate_record(s, '{"kind": "milestone"}')).* from search_items s where kind = 'issue' limit 1`)
	refused("a database whose server searches a kind that no copy fills", "milestone: 1 rows of 0 items")
	run(`drop table search_items cascade`)
	if before, err := check(); err != nil || !strings.Contains(before.Unjudged, "older than public.search_items") || before.Rows != nil {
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
