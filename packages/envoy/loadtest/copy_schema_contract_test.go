package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCopyLedgerChecksEveryIdentity(t *testing.T) {
	t.Parallel()
	want := []copySchemaMigration{{Version: 1, Name: "one", Checksum: "a"}, {Version: 3, Name: "three", Checksum: "c"}}
	for name, got := range map[string][]copySchemaMigration{
		"missing migration 1":    {want[1]},
		"unexpected migration 2": {want[0], {Version: 2}, want[1]},
		"migration 1 records":    {{Version: 1, Name: "changed", Checksum: "a"}, want[1]},
		"migration 3 records":    {want[0], {Version: 3, Name: "three", Checksum: "wrong"}},
	} {
		t.Run(name, func(t *testing.T) {
			if failures := copyLedgerDifferences(want, got); len(failures) == 0 || !strings.Contains(failures[0], name) {
				t.Fatalf("ledger mismatch = %v, want %s", failures, name)
			}
		})
	}
	if failures := copyLedgerDifferences(want, want); len(failures) != 0 {
		t.Fatalf("exact ledger refused: %v", failures)
	}
}

func installSupportedCopyLedger(t *testing.T, database *store.Store, target int) {
	t.Helper()
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "truncate public.schema_migrations"); err != nil {
			return err
		}
		for _, migration := range ledgers[target].Migrations {
			if _, err := tx.Exec(ctx, `insert into public.schema_migrations (version, name, checksum) values ($1, $2, $3)`, migration.Version, migration.Name, migration.Checksum); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func applyCopyBehaviorMigration(t *testing.T, database *store.Store) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "newer-schema", "20261218171510_priority_members_event_hour.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), string(raw), pgx.QueryExecModeSimpleProtocol)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyImageLedgerAcceptsEachTargetAndNamesDrift(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	for i, ledger := range ledgers {
		installSupportedCopyLedger(t, database, i)
		if err := checkImageMigratedCopyLedger(ctx, database.Pool); err != nil {
			t.Fatalf("%s: %v", ledger.ServerCommit, err)
		}
		if _, err := database.Pool.Exec(ctx, `update public.schema_migrations set checksum = 'changed' where version = 1`); err != nil {
			t.Fatal(err)
		}
		err := checkImageMigratedCopyLedger(ctx, database.Pool)
		if err == nil || !strings.Contains(err.Error(), "migration 1 records") || !strings.Contains(err.Error(), ledger.ServerCommit) {
			t.Fatalf("ledger drift = %v", err)
		}
	}
}

func TestCopyRequiredBehaviorNamesMissingAndDisabledObjects(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	applyCopyBehaviorMigration(t, database)
	ctx := context.Background()
	if err := checkCopyRequiredBehavior(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.artifact_versions disable trigger artifact_versions_document_search;
		drop function public.ask_search_suffix(jsonb,jsonb) cascade`); err != nil {
		t.Fatal(err)
	}
	err := checkCopyRequiredBehavior(ctx, database.Pool)
	for _, object := range []string{"trigger artifact_versions.artifact_versions_document_search", "function ask_search_suffix(jsonb,jsonb)"} {
		if err == nil || !strings.Contains(err.Error(), object) {
			t.Errorf("dependency refusal = %v, want %s", err, object)
		}
	}
}

func TestCopyImageMigratedSkipsCompiledMigration(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "IMAGE", 2)
	applyCopyBehaviorMigration(t, database)
	installSupportedCopyLedger(t, database, 0)
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	opts.Multiple = 2
	opts.AfterCopyFills = []string{"search_items"}
	opts.StopAfterSteps = 1
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if !errors.Is(err, errCopyStopped) {
		t.Fatalf("image-migrated copy did not reach its copy step: %v", err)
	}
	if err := checkImageMigratedCopyLedger(ctx, database.Pool); err != nil {
		t.Fatalf("copy rewrote the target's ledger: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(opts.OutDir, copyRecordFile))
	if err != nil {
		t.Fatalf("read the source counts before the stopped multiply: %v", err)
	}
	var record struct {
		SearchSources map[string]int64 `json:"search_sources"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if len(record.SearchSources) != 5 || record.SearchSources["issue"] != 2 || record.SearchSources["comment"] != 2 {
		t.Fatalf("source eligible counts before multiplying = %v, want all five kinds with 2 issues and 2 comments", record.SearchSources)
	}
}

func TestCopyImageMigratedRequiresDeclaredSearchFill(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	applyCopyBehaviorMigration(t, database)
	ctx := context.Background()
	installSupportedCopyLedger(t, database, 0)
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil || !strings.Contains(err.Error(), "search_items") {
		t.Fatalf("undeclared search fill = %v", err)
	}
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("undeclared fill refusal wrote copy progress")
	}
}

func TestCopyImageMigratedReadyUsesSavedMode(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	applyCopyBehaviorMigration(t, database)
	ctx := context.Background()
	installSupportedCopyLedger(t, database, 0)
	out := t.TempDir()
	rec := &copyRecord{Schema: copySchema, CopyID: "image-ready", ImageMigrated: true}
	if err := writeCopyRecordFile(out, rec); err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: database.Pool, copyID: rec.CopyID}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	opts := copyOptions{OutDir: out, MarkReady: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "search_items") {
		t.Fatalf("mark-ready without fill = %v", err)
	}
	if err := progress.mark(ctx, database.Pool, "search-fill", "", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, copyRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	var ready copyRecord
	if err := json.Unmarshal(got, &ready); err != nil || ready.ReadyAt == nil || !ready.ImageMigrated {
		t.Fatalf("ready record = %s; error %v", got, err)
	}
	if _, err := database.Pool.Exec(ctx, `update schema_migrations set name = 'changed' where version = 1`); err != nil {
		t.Fatal(err)
	}
	opts.Rank, opts.RankSide, opts.MarkReady = true, "copy", time.Time{}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "migration 1 records") {
		t.Fatalf("ranking a changed ledger = %v", err)
	}
}

func TestCopyImageMigratedResumesOnlyItsOwnRecordedPause(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "PAUSE", 2)
	applyCopyBehaviorMigration(t, database)
	installSupportedCopyLedger(t, database, 0)
	baseline := storetest.Twin(t, database)
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	opts.CopyID, opts.Multiple, opts.StopAfterSteps = "own-pause", 2, 1
	opts.AfterCopyFills = []string{"search_items"}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("stop after one replica step: %v", err)
	}
	paused, err := storetestPauseNames(ctx, database.Pool)
	if err != nil || len(paused) == 0 {
		t.Fatalf("the stopped copy paused %v: %v", paused, err)
	}
	if err := checkCopyRequiredBehavior(ctx, database.Pool); err == nil {
		t.Fatal("the strict final check accepted the unfinished pause")
	}
	for name, change := range map[string]func(copyOptions) copyOptions{
		"foreign copy":     func(o copyOptions) copyOptions { o.CopyID = "other"; return o },
		"another multiple": func(o copyOptions) copyOptions { o.Multiple++; return o },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), change(opts)); err == nil || !strings.Contains(err.Error(), "disabled") {
				t.Fatalf("an unrelated resume accepted the pause: %v", err)
			}
		})
	}
	foreign := copyProgress{pool: database.Pool, copyID: "foreign-pause"}
	if err := foreign.mark(ctx, database.Pool, copyStepPause, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("another copy's unfinished pause was accepted: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = 'foreign-pause'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.search_items disable trigger search_items_word_counts_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "search_items_word_counts_update") {
		t.Fatalf("an arbitrary disabled trigger was accepted: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.search_items enable trigger search_items_word_counts_update`); err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		t.Fatal(err)
	}
	uninterrupted := copyProgress{pool: baseline.Pool, copyID: opts.CopyID}
	if err := uninterrupted.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := uninterrupted.mark(ctx, baseline.Pool, copyStepCensus, "", 0, rec); err != nil {
		t.Fatal(err)
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("resume the copy's own unfinished pause: %v", err)
	}
	for _, table := range []string{"text_trees", "text_tree_rebuild"} {
		if rows := countTable(t, ctx, database.Pool, table); rows != 0 {
			t.Errorf("image-migrated multiply wrote %d rows to %s, want the native server to fill it", rows, table)
		}
	}
	if done, err := progress.done(ctx, copyStepTrees, "", 0); err != nil || done {
		t.Errorf("image-migrated multiply recorded the load generator's tree fill: done=%t error=%v", done, err)
	}
	if err := checkCopyRequiredBehavior(ctx, database.Pool); err != nil {
		t.Fatalf("the completed copy did not restore its triggers: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, baseline), opts); err != nil {
		t.Fatalf("the uninterrupted copy: %v", err)
	}
	fingerprint := func(db *store.Store) map[string]string {
		t.Helper()
		meta, err := loadCopyTableMeta(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		const coverage = `select jsonb_agg(to_jsonb(s) order by key)::text from search_coverage_issues s`
		var before, after string
		if err := tx.QueryRow(ctx, coverage).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select search_coverage_issue_refresh(key) from issues order by key`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, coverage).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if before != after {
			t.Errorf("the server's coverage refresh changed the copy:\n%.1000s\nwant\n%.1000s", after, before)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		for table, m := range meta {
			if table == "loadtest_copy_progress" || copyRules[table].Table == copyRuleOmit {
				continue
			}
			times := []string{}
			for _, col := range m.Columns {
				if col.TimeTZ || col.UDT == "xid8" || table == "graph_tuples" && col.Name == "seq" || table == "search_coverage_issues" && col.Name == "inputs" {
					times = append(times, col.Name)
				}
			}
			statement := `select coalesce(jsonb_agg(row order by row)::text, '[]') from (select to_jsonb(t) - $1::text[] as row from public.` + quoteIdent(table) + ` t) rows`
			var rows string
			if err := db.Pool.QueryRow(ctx, statement, times).Scan(&rows); err != nil {
				t.Fatalf("read the rows of %s: %v", table, err)
			}
			out[table] = rows
		}
		const triggers = `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname) from pg_trigger where not tgisinternal`
		var fired string
		if err := db.Pool.QueryRow(ctx, triggers).Scan(&fired); err != nil {
			t.Fatal(err)
		}
		out["triggers"] = fired
		return out
	}
	want := fingerprint(baseline)
	for table, got := range fingerprint(database) {
		if got != want[table] {
			t.Errorf("the resumed copy's %s differs from the uninterrupted copy:\n%.1000s\nwant\n%.1000s", table, got, want[table])
		}
	}
	if err := progress.mark(ctx, database.Pool, "search-fill", "", 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
		t.Fatalf("completed image-migrated copy still requires a load-generator tree fill: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.artifact_versions disable trigger artifact_versions_document_search`); err != nil {
		t.Fatal(err)
	}
	opts = copyOptions{CheckComplete: true, CopyID: opts.CopyID}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "artifact_versions_document_search") {
		t.Fatalf("a completed copy accepted a disabled trigger: %v", err)
	}
}

func storetestPauseNames(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select table_name || '.' || name from loadtest_copy.paused_triggers order by 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
