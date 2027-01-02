package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fillFixtureExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func prepareFillFixture(t *testing.T, db *store.Store) {
	t.Helper()
	p := copyProgress{pool: db.Pool, copyID: "fixture"}
	if err := p.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.mark(t.Context(), db.Pool, copyStepRebuild, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	writeFillCompatibilityBaseline(t, db)
	fillFixtureExec(t, db, `update public.loadtest_copy_progress set record=record||'{"image_migrated":true}'::jsonb where copy_id='fixture' and step='census'`)
}

func fillRowVersions(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select kind||':'||id,xmin::text from public.search_items`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var key, version string
	if _, err := pgx.ForEachRow(rows, []any{&key, &version}, func() error { got[key] = version; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCopySearchFillResumesCommittedBatches(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `create function public.stop_loadtest_fill() returns trigger language plpgsql as $$ begin
		if new.kind='comment' and new.id='30000000-0000-4000-8000-000000000002' then raise exception using errcode='P0001'; end if; return new; end $$;
		create trigger stop_loadtest_fill before insert on public.search_items for each row execute function public.stop_loadtest_fill()`)
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("stop: %v", err)
	}
	held := fillRowVersions(t, db)
	if len(held) == 0 || len(held) >= 10 {
		t.Fatalf("stopped with %d rows", len(held))
	}
	if err := requireCopySearchFill(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("partial cursor passed the ready guard")
	}
	steps, err := readCopySteps(t.Context(), db.Pool, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps.Steps {
		if step.Step == copyStepSearchFill {
			t.Fatal("partial fill appears as completed")
		}
	}
	fillFixtureExec(t, db, `drop trigger stop_loadtest_fill on public.search_items`)
	fillFixtureExec(t, db, `create function public.refuse_old_fill_rows() returns trigger language plpgsql as $$ begin
		if new.kind='issue' then raise exception using errcode='P0002'; end if; return new; end $$;
		create trigger refuse_old_fill_rows before insert on public.search_items for each row execute function public.refuse_old_fill_rows()`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	after := fillRowVersions(t, db)
	for key, version := range held {
		if after[key] != version {
			t.Errorf("resumed fill rewrote %s", key)
		}
	}
	if len(after) != 10 {
		t.Fatalf("resumed with %d rows", len(after))
	}
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(after, fillRowVersions(t, db)) {
		t.Fatal("successful check rewrote rows")
	}
}

// TestCopySearchFillStoresNoKey fills search_items on this server's own schema, whose triggers fill the
// stored keys of an item as it is written. A fill that stops at a comment leaves those triggers off. The
// next one goes on, ends with no stored key in an item, and leaves each trigger in the mode it had.
func TestCopySearchFillStoresNoKey(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seed, err := os.ReadFile(filepath.Join("testdata", "fillcompat", "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	fillFixtureExec(t, db, string(seed), pgx.QueryExecModeSimpleProtocol)
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `create function public.stop_loadtest_fill() returns trigger language plpgsql as $$ begin raise exception using errcode='P0001'; end $$;
		create trigger stop_loadtest_fill before insert on public.search_items for each row when (new.kind='comment') execute function public.stop_loadtest_fill()`)
	read := func(query string) string {
		t.Helper()
		var text string
		if err := db.Pool.QueryRow(t.Context(), query).Scan(&text); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return text
	}
	const (
		modes = `select string_agg(tgrelid::regclass || ' ' || tgname || ' ' || tgenabled::text, ', ' order by tgrelid, tgname) from pg_trigger t where ` + copyKeyTriggers
		on    = `select count(*)::text from pg_trigger t where t.tgenabled <> 'D' and ` + copyKeyTriggers
		items = `select concat_ws(' ', count(*), count(subject_project), count(owner), count(parties), count(target_project_keys), count(copied_project_keys)) from search_items`
	)
	before := read(modes)
	err = runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("the fill to stop at a comment ended with %v", err)
	}
	if held := read(on); held != "0" {
		t.Errorf("the stopped fill has %s triggers on that fill stored keys, want none", held)
	}
	fillFixtureExec(t, db, `drop trigger stop_loadtest_fill on public.search_items`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if held := read(items); held != "10 0 0 0 0 0" {
		t.Errorf("search_items holds %s (rows, then those with each stored key), want 10 rows and no key", held)
	}
	if after := read(modes); after != before {
		t.Errorf("the fill left the triggers as %s, want %s", after, before)
	}
}

// openTextFileFillFixture is a copy at multiple 2 that records file_search all and holds two text files
// beside the ten items of the fixture's seed.
func openTextFileFillFixture(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	seed, err := os.ReadFile(filepath.Join("testdata", "fillcompat", "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	fillFixtureExec(t, db, string(seed), pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, 'FILL', 'survey-log', 'survey.log', 'file', '{"kind":"user","id":"fixture@example.invalid"}' from issues where project_key = 'FILL';
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, 'Kestrel survey.', 'text/plain', 15, encode(sha256('Kestrel survey.'), 'hex'), '[]' from artifacts where kind = 'file';
		update file_text set state = 'text', text = 'Kestrel survey.'`, pgx.QueryExecModeSimpleProtocol)
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `update public.loadtest_copy_progress
		set record = record || '{"file_search":"all","search_sources":{"issue":1,"document":2,"comment":1,"ask":1,"message":1}}'::jsonb
		where copy_id = 'fixture' and step = 'census'`)
	return db
}

// TestCopySearchFillWritesTheRowsOfTextFiles fills search_items on a copy that records file_search all.
// The queue also holds a comment that no longer exists. The fill clears the queue of its own items alone,
// so that row still waits when the files' turn comes, and the server's worker takes a file after every
// other row unless the batch asks for files first.
func TestCopySearchFillWritesTheRowsOfTextFiles(t *testing.T) {
	t.Parallel()
	db := openTextFileFillFixture(t)
	fillFixtureExec(t, db, `insert into search_items_queue (kind, item_id) values ('comment', gen_random_uuid()::text)`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if files, err := copyTextFiles(t.Context(), db.Pool, nil); err != nil || files.Texts != 2 || files.Unsearched != 0 {
		t.Errorf("the copy's text files: %+v, %v, want 2 and each with its row of search_items", files, err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 12 {
		t.Errorf("search_items holds %d rows, want 2 of each of the five kinds and 2 files", len(rows))
	}
}

// TestCopySearchFillLeavesOutATextFileThatPostgreSQLRefuses fills search_items on a copy with one file
// whose row ends as PostgreSQL's text parser ends a text that passes its stack. The fill records that
// file, writes every other row, and finds its own counts again when it runs a second time.
func TestCopySearchFillLeavesOutATextFileThatPostgreSQLRefuses(t *testing.T) {
	t.Parallel()
	db := openTextFileFillFixture(t)
	var refused string
	if err := db.Pool.QueryRow(t.Context(), `select min(id::text) from artifacts where kind = 'file'`).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	fillFixtureExec(t, db, `create function public.refuse_a_text() returns trigger language plpgsql as $$ begin
			raise exception 'stack depth limit exceeded' using errcode = '54001'; end $$;
		create trigger refuse_a_text before insert on public.search_items for each row when (new.id = '`+refused+`') execute function public.refuse_a_text()`,
		pgx.QueryExecModeSimpleProtocol)
	out := t.TempDir()
	for _, run := range []string{"first", "second"} {
		if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out); err != nil {
			t.Fatalf("the %s fill: %v", run, err)
		}
	}
	leftOut, err := copyFilesLeftOut(t.Context(), db.Pool, "fixture")
	if err != nil || !reflect.DeepEqual(leftOut, []string{refused}) {
		t.Errorf("the fill records %v as left out, %v, want %s alone", leftOut, err, refused)
	}
	if rows := fillRowVersions(t, db); len(rows) != 11 || rows["document:"+refused] != "" {
		t.Errorf("search_items holds %d rows, want 11, all but that of the refused file", len(rows))
	}
	raw, err := os.ReadFile(filepath.Join(out, "copy-fills.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record copySearchFillRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.FilesLeftOut != 1 || !maps.Equal(record.Expected, record.Actual) {
		t.Errorf("copy-fills.json: %s, want one file left out and the counts expected equal to the actual ones", raw)
	}
	if len(record.IndexWorkers) == 0 || record.IndexWorkers[0].Workers != "none" {
		t.Errorf("copy-fills.json gives the keyword indexes' parallel workers as %+v, want none for each, on a small table", record.IndexWorkers)
	}
}

// holdComments has each insert of a comment's row wait until release.
func holdComments(t *testing.T, db *store.Store) (release func()) {
	t.Helper()
	fillFixtureExec(t, db, `create function public.hold_a_comment() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(9502); return new; end $$;
		create trigger hold_a_comment before insert on public.search_items for each row when (new.kind = 'comment') execute function public.hold_a_comment()`, pgx.QueryExecModeSimpleProtocol)
	holder, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(9502)`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestACopyFillBuildsTheWalkGraphsBesideItsRows holds back the comments' rows until the first walk graph is being
// built, so the graphs do not wait for the fill. After both prepare's readiness finds every graph valid, and the
// server's own pass builds none.
func TestACopyFillBuildsTheWalkGraphsBesideItsRows(t *testing.T) {
	t.Parallel()
	db := openTextFileFillFixture(t)
	fillFixtureExec(t, db, `update projects set visibility = 'public'; update meaning_vectors_fill set done = true, paused = false`, pgx.QueryExecModeSimpleProtocol)
	if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	quiet, err := quietSearchWrites(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Pool.Close()
	release := holdComments(t, db)
	filled := make(chan error, 1)
	go func() {
		filled <- runCopySearchFill(t.Context(), quiet, copyOptions{CopyID: "fixture", FillWorkers: 2, FillGraphs: true}, t.TempDir())
	}()
	testwait.Until(t, "a walk graph beside the held fill", func() (int, bool) {
		var graphs int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from pg_inherits h join pg_index x on x.indrelid = h.inhrelid join pg_class i on i.oid = x.indexrelid
			join pg_am a on a.oid = i.relam where h.inhparent = 'public.meaning_vectors'::regclass and a.amname = 'hnsw'`).Scan(&graphs); err != nil {
			t.Fatal(err)
		}
		return graphs, graphs > 0
	})
	release()
	if err := testwait.Receive(t, "the fill and the walk graphs to end", filled); err != nil {
		t.Fatal(err)
	}
	query, err := os.ReadFile("cluster/readiness-graphs.sql")
	if err != nil {
		t.Fatal(err)
	}
	var reading string
	if err := db.Pool.QueryRow(t.Context(), string(query)).Scan(&reading); err != nil || reading != "ready" {
		t.Errorf("after the fill prepare reads the walk graphs as %q, %v; want ready", reading, err)
	}
	if built, err := db.BuildMeaningVectorIndexes(t.Context(), store.GraphBuildBudget{}); err != nil || len(built) > 0 {
		t.Errorf("the server's pass built %v after the fill, %v; want none", built, err)
	}
}

// TestCopySearchFillOfSeveralSessionsGoesOnWithTheRangesLeft holds back the range of the comments. The other
// session writes every other range meanwhile, and the fill is stopped there. The next fill writes the comments
// alone, and the tables then hold the rows of the server's own fill, each column of them.
func TestCopySearchFillOfSeveralSessionsGoesOnWithTheRangesLeft(t *testing.T) {
	t.Parallel()
	db, server := openServersFillFixture(t)
	release := holdComments(t, db)
	opts := copyOptions{CopyID: "fixture", FillWorkers: 2}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := make(chan error, 1)
	go func() { stopped <- runCopySearchFill(ctx, db, opts, t.TempDir()) }()
	testwait.Until(t, "every row but the comments' to be written", func() (int, bool) {
		rows := len(fillRowVersions(t, db))
		return rows, rows == 10
	})
	stop()
	if err := testwait.Receive(t, "the stopped fill to end", stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("the stopped fill ended with %v", err)
	}
	release()
	before := fillRowVersions(t, db)
	if err := runCopySearchFill(t.Context(), db, opts, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	after := fillRowVersions(t, db)
	for key, version := range before {
		if after[key] != version {
			t.Errorf("the fill that went on wrote %s again", key)
		}
	}
	wrote := searchFillTables(t, db)
	for _, table := range fillWordTables {
		if !reflect.DeepEqual(wrote[table], server[table]) {
			t.Errorf("the fill left %d rows in %s that are not the %d of the server's own fill", len(wrote[table]), table, len(server[table]))
		}
	}
}

func TestCopySearchFillCommitsRowsWithItsCursor(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, copySearchFillDDL, pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `create function loadtest_fills.stop_cursor() returns trigger language plpgsql as $$ begin raise exception using errcode='P0001'; end $$;
		create trigger stop_cursor before update on loadtest_fills.search_items_fill for each row execute function loadtest_fills.stop_cursor()`)
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("cursor failure: %v", err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 0 {
		t.Fatalf("failed cursor left %d rows", len(rows))
	}
	if err := requireCopySearchFill(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("failed cursor recorded success")
	}
	fillFixtureExec(t, db, `drop trigger stop_cursor on loadtest_fills.search_items_fill; drop function loadtest_fills.stop_cursor()`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestCopySearchFillMarksOnlyCompletedImageCopies(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	if err := markCopySearchServing(t.Context(), db.Pool); err != nil {
		t.Fatalf("source without a census: %v", err)
	}
	prepareFillFixture(t, db)
	if err := markCopySearchServing(t.Context(), db.Pool); err == nil || !strings.Contains(err.Error(), "fixture") {
		t.Fatalf("unfinished copy allowed a server start: %v", err)
	}
}

func TestCopySearchFillStateRowsAreNotCompletedSteps(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	p := copyProgress{pool: db.Pool, copyID: "fixture"}
	for _, step := range []string{copyStepSearchFill, copyStepSearchServing, copyStepSearchFillFailed} {
		if err := p.mark(t.Context(), db.Pool, step, "", 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	report, err := readCopySteps(t.Context(), db.Pool, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, step := range report.Steps {
		switch step.Step {
		case copyStepSearchServing, copyStepSearchFillFailed:
			t.Errorf("state row %q listed as a completed step", step.Step)
		case copyStepSearchFill:
			listed = true
		}
	}
	if !listed {
		t.Fatal("search-fill success missing from completed steps")
	}
}

func TestCopySearchFillKeepsSuccessAfterServing(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	out := t.TempDir()
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out); err != nil {
		t.Fatal(err)
	}
	if err := markCopySearchServing(t.Context(), db.Pool); err != nil {
		t.Fatal(err)
	}
	if err := markCopySearchServing(t.Context(), db.Pool); err != nil {
		t.Fatalf("repeated serving mark: %v", err)
	}
	fillFixtureExec(t, db, `insert into public.comments(issue_key,author,body) values ('FILL-1','{"kind":"user","id":"fixture@example.invalid"}','written after serving')`)
	repeatedOut := t.TempDir()
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, repeatedOut); err != nil {
		t.Fatalf("served copy rejected its existing success after a server write: %v", err)
	}
	first, err := os.ReadFile(filepath.Join(out, "copy-fills.json"))
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := os.ReadFile(filepath.Join(repeatedOut, "copy-fills.json"))
	if err != nil {
		t.Fatal(err)
	}
	var firstRecord, repeatedRecord copySearchFillRecord
	if err := json.Unmarshal(first, &firstRecord); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(repeated, &repeatedRecord); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(firstRecord, repeatedRecord) {
		t.Fatalf("served copy receipt changed: %s", repeated)
	}
	fillFixtureExec(t, db, `delete from public.loadtest_copy_progress where step='search-fill'`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out); err == nil || !strings.Contains(err.Error(), "fixture") {
		t.Fatalf("served copy without success: %v", err)
	}
}

func TestCopySearchFillCountFailureRequiresAFreshCopy(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `create function public.omit_fill_message() returns trigger language plpgsql as $$ begin
		if new.kind='message' then return null; end if; return new; end $$;
		create trigger omit_fill_message before insert on public.search_items for each row execute function public.omit_fill_message()`)
	out := t.TempDir()
	first := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out)
	if first == nil || !strings.Contains(first.Error(), "message") || !strings.Contains(first.Error(), "fresh copy") {
		t.Fatalf("count failure gives no fresh-copy remedy: %v", first)
	}
	fillFixtureExec(t, db, `drop trigger omit_fill_message on public.search_items`)
	again := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out)
	if again == nil || again.Error() != first.Error() {
		t.Fatalf("repeat failure: %v, want %v", again, first)
	}
}

func TestCopySearchFillQueueFailureRollsBackRowsAndCursor(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `create function public.stop_queue_delete() returns trigger language plpgsql as $$ begin raise exception using errcode='P0003'; end $$;
		create trigger stop_queue_delete before delete on public.search_items_queue for each row execute function public.stop_queue_delete()`)
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0003" {
		t.Fatalf("queue failure: %v", err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 0 {
		t.Fatalf("queue failure left %d committed rows", len(rows))
	}
	var advanced int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from loadtest_fills.search_items_kinds where id <> '' or taken > 0 or done`).Scan(&advanced); err != nil || advanced != 0 {
		t.Fatalf("queue failure advanced the cursors of %d kinds, %v", advanced, err)
	}
	if err := requireCopySearchFill(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("queue failure recorded success")
	}
}

func TestCopySearchFillRefusesAForeignCursor(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, copySearchFillDDL, pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `insert into loadtest_fills.search_items_fill(copy_id) values ('foreign')`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatalf("foreign cursor accepted: %v", err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 0 {
		t.Fatalf("foreign cursor took %d rows", len(rows))
	}
}

func TestCopySearchFillRefusesAFillOfOneKindAfterTheOther(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, copySearchFillDDL, pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `alter table loadtest_fills.search_items_fill add column kind text not null default 'comment', add column id text not null default ''`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "create a fresh copy") {
		t.Fatalf("a fill that an older loadgen began went on: %v", err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 0 {
		t.Fatalf("the refused fill wrote %d rows", len(rows))
	}
}

func TestCopySearchFillLeavesOtherQueuesForTheirWorkers(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	beforeTerms := fillCompatibilityRows(t, db, "search_term_queue", "id")
	beforeEmbeddings := fillCompatibilityRows(t, db, "embeddings", "kind,id")
	fillFixtureExec(t, db, `insert into public.search_items_queue(kind,item_id) values ('message','not-an-item'),('comment','not-an-item')`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := fillCompatibilityRows(t, db, "search_term_queue", "id"); !equalFillRows(got, beforeTerms) {
		t.Fatal("fill consumed the term worker's queue")
	}
	if got := fillCompatibilityRows(t, db, "embeddings", "kind,id"); !equalFillRows(got, beforeEmbeddings) {
		t.Fatal("fill changed embeddings")
	}
	var remaining int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue where item_id='not-an-item'`).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("unwritten queue entries: %d, %v", remaining, err)
	}
	var duplicates int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue q join public.search_items s on s.kind=q.kind and s.id=q.item_id`).Scan(&duplicates); err != nil || duplicates != 0 {
		t.Fatalf("server would repeat %d items: %v", duplicates, err)
	}
}

func equalFillRows(a, b []any) bool {
	return reflect.DeepEqual(a, b)
}

func TestCopySearchFillMatchesWorkerOnPrivateDeletedAndEmptyItems(t *testing.T) {
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, commit)
			edges, err := os.ReadFile("testdata/fillcompat/edges.sql")
			if err != nil {
				t.Fatal(err)
			}
			fillFixtureExec(t, db, string(edges), pgx.QueryExecModeSimpleProtocol)
			prepareFillFixture(t, db)
			if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"search_items", "search_word_counts", "search_word_projects", "search_items_bm25_terms"} {
				got := fillCompatibilityRows(t, db, table, "to_jsonb(t)::text")
				want := fillCompatibilityFilled(t, commit, "edge-"+table, table)
				if !equalFillRows(got, want) {
					t.Fatalf("%s edge rows differ: got %v, want %v", table, got, want)
				}
			}
		})
	}
}

var fillWordTables = []string{"search_items", "search_word_counts", "search_word_projects", "search_items_bm25_terms"}

func searchFillTables(t *testing.T, db *store.Store) map[string][]any {
	t.Helper()
	held := map[string][]any{}
	for _, table := range fillWordTables {
		if held[table] = fillCompatibilityRows(t, db, table, "to_jsonb(t)::text"); len(held[table]) == 0 {
			t.Fatalf("%s holds no row, so the comparison reads nothing", table)
		}
	}
	return held
}

func refuseInserts(t *testing.T, db *store.Store, table, when string) {
	t.Helper()
	fillFixtureExec(t, db, `create or replace function public.refuse_fill_insert() returns trigger language plpgsql as $$ begin raise exception using errcode='P0001'; end $$;
		create trigger refuse_fill_insert before insert on public.`+table+` for each row when (`+when+`) execute function public.refuse_fill_insert()`, pgx.QueryExecModeSimpleProtocol)
}

func openServersFillFixture(t *testing.T) (db *store.Store, server map[string][]any) {
	t.Helper()
	db = openTextFileFillFixture(t)
	fillFixtureExec(t, db, `update public.loadtest_copy_progress set record = record || '{"stored_keys":"carry"}'::jsonb where copy_id = 'fixture' and step = 'census'`)
	for _, source := range copySearchSources(versions.HeadForm, true) {
		fillFixtureExec(t, db, `insert into search_items_queue (kind, item_id) select $1, `+source.key+`::text from `+source.from, source.kind)
	}
	for {
		n, err := db.DrainSearchItemsQueue(t.Context(), versions.HeadForm)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	server = searchFillTables(t, db)
	fillFixtureExec(t, db, `truncate search_items, search_word_counts, search_word_projects, search_items_bm25_terms`)
	return db, server
}

func TestACopyFillWritesTheWordsOfTheServersFillInOneStatementEach(t *testing.T) {
	t.Parallel()
	db, server := openServersFillFixture(t)
	refuseInserts(t, db, "search_word_counts", "pg_trigger_depth() > 0")
	refuseInserts(t, db, "search_items_bm25_terms", "pg_trigger_depth() > 0")
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	wrote := searchFillTables(t, db)
	for _, table := range fillWordTables {
		if !reflect.DeepEqual(wrote[table], server[table]) {
			t.Errorf("the fill left %d rows in %s that are not the %d of the server's own fill", len(wrote[table]), table, len(server[table]))
		}
	}
}

func TestAStoppedCopyFillGoesOnAfterItsLastStepAndRestoresIndexesAndTriggers(t *testing.T) {
	t.Parallel()
	db, server := openServersFillFixture(t)
	read := func(query string) (held string) {
		t.Helper()
		if err := db.Pool.QueryRow(t.Context(), query).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	const (
		indexes  = `select coalesce(string_agg(pg_get_indexdef(indexrelid) || ' ' || indisvalid, e'\n' order by indexrelid::regclass::text), '') from pg_index where indrelid = 'public.search_items'::regclass and not indisprimary`
		triggers = `select string_agg(tgname || ' ' || tgenabled::text, ', ' order by tgname) from pg_trigger where tgrelid = 'public.search_items'::regclass and not tgisinternal and tgname <> 'refuse_fill_insert'`
	)
	indexesBefore, triggersBefore := read(indexes), read(triggers)
	if indexesBefore == "" {
		t.Fatal("search_items has no index beside its key, so the fill drops none")
	}
	refuseInserts(t, db, "search_items_bm25_terms", "pg_trigger_depth() = 0")
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("the fill that cannot store the long texts' words ended with %v", err)
	}
	if left := read(indexes); left != "" {
		t.Errorf("the stopped fill left search_items the indexes\n%s", left)
	}
	if err := checkCopyRequiredBehavior(t.Context(), db.Pool); err == nil {
		t.Error("the stopped fill left the word triggers on")
	}
	paused, err := (copyProgress{pool: db.Pool, copyID: "fixture"}).pausedSearchFillTriggers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCopyBehaviorWithPauses(t.Context(), db.Pool, paused); err != nil {
		t.Errorf("the stopped fill is refused when it goes on: %v", err)
	}
	fillFixtureExec(t, db, `drop trigger refuse_fill_insert on public.search_items_bm25_terms`)
	refuseInserts(t, db, "search_items", "true")
	refuseInserts(t, db, "search_word_counts", "true")
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if after := read(indexes); after != indexesBefore {
		t.Errorf("the fill ends with the indexes\n%s\nwant\n%s", after, indexesBefore)
	}
	if after := read(triggers); after != triggersBefore {
		t.Errorf("the fill ends with the triggers %s, want %s", after, triggersBefore)
	}
	wrote := searchFillTables(t, db)
	for _, table := range fillWordTables {
		if !reflect.DeepEqual(wrote[table], server[table]) {
			t.Errorf("the fill that went on left %s with other rows than the server's own fill", table)
		}
	}
}

// TestCopySearchFillResumesTheStoredWords stops a fill while it writes the stored words of two long texts. The ranges
// it has not written stay recorded, and the next fill leaves every long text with its words and no range behind.
func TestCopySearchFillResumesTheStoredWords(t *testing.T) {
	t.Parallel()
	db := openTextFileFillFixture(t)
	fillFixtureExec(t, db, `update file_text set text = repeat('Kestrel survey. ', 400)`)
	fillFixtureExec(t, db, `create function public.stop_loadtest_fill() returns trigger language plpgsql as $$ begin raise exception using errcode='P0001'; end $$;
		create trigger stop_loadtest_fill before insert on public.search_items_bm25_terms for each row execute function public.stop_loadtest_fill()`, pgx.QueryExecModeSimpleProtocol)
	read := func(query string) (n int) {
		t.Helper()
		if err := db.Pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("the fill to stop at the stored words ended with %v", err)
	}
	if left := read(`select count(*) from loadtest_fills.search_terms_ranges`); left == 0 {
		t.Error("the stopped fill records no range left to write")
	}
	fillFixtureExec(t, db, `drop trigger stop_loadtest_fill on public.search_items_bm25_terms`)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if stored := read(`select count(*) from search_items s cross join lateral search_items_bm25_terms_of(s.text) c
		join search_items_bm25_terms t on t.kind = s.kind and t.id = s.id and t.lexemes = c.lexemes and t.counts = c.counts and t.length = c.length
		where octet_length(s.text) > search_items_bm25_min_bytes()`); stored != 2 {
		t.Errorf("%d long texts have their stored words, want 2", stored)
	}
	if counted := read(`select count(*) from search_word_counts`); counted == 0 {
		t.Error("the resumed fill wrote no word count")
	}
	if left := read(`select count(*) from pg_namespace where nspname = 'loadtest_fills'`); left != 0 {
		t.Error("the finished fill leaves its own schema")
	}
}
