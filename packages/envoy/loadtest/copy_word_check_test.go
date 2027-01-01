package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// openWordCheckFixture is a copy on this server's own schema, before its fill, with the server's keyword indexes.
func openWordCheckFixture(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	seed, err := os.ReadFile(filepath.Join("testdata", "fillcompat", "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	fillFixtureExec(t, db, string(seed), pgx.QueryExecModeSimpleProtocol)
	prepareFillFixture(t, db)
	if _, err := db.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

// wordCheckRows gives each item of search_items two more rows, which hold text.
func wordCheckRows(t *testing.T, db *store.Store, text string) {
	t.Helper()
	fillFixtureExec(t, db, `insert into public.search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
		select kind, id || '-' || g, project_key, issue_key, author, written_at, node_kind, node_id, name, $1, to_tsvector('pg_catalog.english', $1)
		from public.search_items, generate_series(1, 2) g`, text)
}

func TestCopyFillsBuildNoIndexOverARowUpdatedInPlace(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	fillFixtureExec(t, db, `create function public.touch_loadtest_row() returns trigger language plpgsql as $$ begin
		update public.search_items set name = name where kind = new.kind and id = new.id; return null; end $$;
		create trigger touch_loadtest_row after insert on public.search_items for each row when (new.kind = 'issue') execute function public.touch_loadtest_row()`)
	indexes := func() (n int) {
		t.Helper()
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from pg_index where indrelid = 'public.search_items'::regclass and not indisprimary`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	had := indexes()
	err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir())
	if err == nil || !strings.HasPrefix(err.Error(), "rows updated in place: search_items holds 2 of them") {
		t.Fatalf("a fill with two rows updated in place ended with %v", err)
	}
	if repair := (exitStatusError{}); !errors.As(err, &repair) || repair.status != copyRepairStatus {
		t.Errorf("the refusal ends loadgen with status %d, want %d, for which prepare waits", repair.status, copyRepairStatus)
	}
	if left := indexes(); left != 0 || had == 0 {
		t.Errorf("search_items has %d indexes after the refusal, of %d before the fill, want none", left, had)
	}

	fillFixtureExec(t, db, `drop trigger touch_loadtest_row on public.search_items`)
	fillFixtureExec(t, db, `vacuum full public.search_items`)
	out := t.TempDir()
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out); err != nil {
		t.Fatalf("the fill after the table was written anew: %v", err)
	}
	var record copySearchFillRecord
	raw, err := os.ReadFile(filepath.Join(out, "copy-fills.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	var rows int64
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	// VACUUM FULL keeps a dead row for as long as a transaction of another database of the server is older than it.
	if found := record.RowsInPlace; found == nil || found.UpdatedInPlace != 0 || found.Redirects != 0 || found.Rows < rows {
		t.Errorf("copy-fills.json says of the rows in place %+v, want none among at least the table's %d rows", found, rows)
	}
	var extensions int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from pg_extension where extname = 'pageinspect'`).Scan(&extensions); err != nil {
		t.Fatal(err)
	}
	if built := indexes(); built != had || extensions != 0 {
		t.Errorf("the fill left %d of %d indexes, and the extension that counts %d times", built, had, extensions)
	}
}

// A release can set the statistics of an index's column, which pg_get_indexdef leaves out.
func TestCopyFillsKeepTheStatisticsOfAnIndexColumn(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	fillFixtureExec(t, db, `create function public.loadtest_word_lengths(tsvector) returns integer[] language sql immutable strict parallel safe
			as $$ select array(select length(word) from unnest(tsvector_to_array($1)) word) $$;
		create index search_items_word_lengths on public.search_items using gin (project_key, kind, public.loadtest_word_lengths(search)) with (fastupdate = off);
		alter index public.search_items_word_lengths alter column 3 set statistics 0`)
	index := func() (id uint32, definition, statistics string) {
		t.Helper()
		if err := db.Pool.QueryRow(t.Context(), `select i.oid, pg_get_indexdef(i.oid), (select coalesce(string_agg(attnum || ':' || attstattarget, ',' order by attnum), 'none')
				from pg_attribute where attrelid = i.oid and attstattarget >= 0)
			from pg_class i where i.oid = 'public.search_items_word_lengths'::regclass`).Scan(&id, &definition, &statistics); err != nil {
			t.Fatal(err)
		}
		return id, definition, statistics
	}
	id, definition, _ := index()
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if built, is, statistics := index(); built == id || is != definition || statistics != "3:0" {
		t.Errorf("the fill left the index %d as %q with the statistics %s, want a new one than %d, as %q with 3:0", built, is, statistics, id, definition)
	}
}

// The loop and row-reach.sql are prepare's own, with psql on this server. The repair by hand comes where prepare
// sleeps, and nothing of prepare's may then hold search_items.
func TestPrepareWaitsForTheRepairOfAKeywordIndex(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// row-reach.sql asks an index for each row without this word, so it misses the row that holds it.
	const word = "zzqxzznone"
	fillFixtureExec(t, db, `update public.search_items set text = coalesce(text, '') || ' ' || $1::text
		where (kind, id) = (select kind, id from public.search_items where kind = 'issue' order by id limit 1)`, word)
	prepare := exec.Command("bash", "-c", `source cluster/cluster.sh
CMD=prepare RUN_DIR=$1 RESTORE_POD="" word=$2
mkdir -p "$RUN_DIR/logs"
sql_pod_up() { :; }
restore_delete() { :; }
kube() { cp -- "$2" "$RUN_DIR/${3##*/}"; }
sql_pod_psql() { shift 2; psql -X -v ON_ERROR_STOP=1 -At "${@/#\/work\//$RUN_DIR/}"; }
sleep() {
  psql -X -q -v ON_ERROR_STOP=1 -c "set lock_timeout = '5s'" -c "update public.search_items set text = replace(text, ' $word', '')" -c 'vacuum full public.search_items'
}
repair_wait $(($(now) + 3600)) "row-reach.sql, on the large copy" prepare_row_reach row-reach`, "bash", t.TempDir(), word)
	at := db.Pool.Config().ConnConfig
	prepare.Env = append(os.Environ(), "PGHOST="+at.Host, fmt.Sprintf("PGPORT=%d", at.Port), "PGUSER="+at.User, "PGPASSWORD="+at.Password, "PGDATABASE="+at.Database)
	out, err := prepare.CombinedOutput()
	if err != nil {
		t.Fatalf("prepare's wait for a repair: %v\n%s", err, out)
	}
	said := regexp.MustCompile(`PREPARE (?:WAITS FOR|GOES ON AFTER) A REPAIR: [^|\n]*[^ |\n]`).FindAllString(string(out), -1)
	const lost = "row-reach.sql, on the large copy, search_items_bm25 LOST ROWS 1; search_items_bm25_issue LOST ROWS 1"
	if want := []string{"PREPARE WAITS FOR A REPAIR: " + lost, "PREPARE GOES ON AFTER A REPAIR: " + lost}; !slices.Equal(said, want) {
		t.Errorf("prepare said %q, want %q:\n%s", said, want, out)
	}
	order := regexp.MustCompile(`keyword-index-start\.sql \(row-reach\), .*: search_items: [0-9]+ blocks\. .*: no((?:; search_items\w*bm25\w* undecided, too few rows)+)\n`).FindStringSubmatch(string(out))
	if order == nil || strings.Count(order[1], ";") != 9 {
		t.Errorf("prepare reports the order of the rows as %q, want the table's line and nine indexes with too few rows:\n%s", order, out)
	}
}

func TestASessionThatBuildsAWordIndexMayStartWorkersBesideAnotherBuild(t *testing.T) {
	t.Parallel()
	tx, err := storetest.Open(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	var allowed string
	if _, _, err := copySearchIndexSet(copyOptions{TupleIndexWorkers: 8}).useLimits(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `show max_parallel_workers`).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	if allowed != "24" {
		t.Errorf("the session that builds a word index runs with max_parallel_workers %s, want 24: two builds ask for 7 each", allowed)
	}
}

// The test holds the end of the first index's build. Another build that ends meanwhile ran beside it.
func TestTheTwoLargeWordIndexesAreBuiltSideBySide(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	holding, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holding.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holding.Exec(t.Context(), `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica) values ('fixture', $1, '', 0)`,
		copyStepBuildIndex+" search_items_bm25"); err != nil {
		t.Fatal(err)
	}
	out, filled := t.TempDir(), make(chan error, 1)
	go func() { filled <- runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, out) }()

	var built []string
	for deadline := time.Now().Add(30 * time.Second); len(built) == 0; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-filled:
			t.Fatalf("the fill ended while the end of a build was held: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("no index was built within 30 s beside search_items_bm25")
		}
		if err := db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(substr(step, length($1::text) + 2)), '{}') from public.loadtest_copy_progress
			where copy_id = 'fixture' and step like $1::text || ' %'`, copyStepBuildIndex).Scan(&built); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(built, []string{"search_items_bm25_document"}) {
		t.Errorf("beside search_items_bm25 the fill built %q, want search_items_bm25_document alone", built)
	}
	if err := holding.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-filled; err != nil {
		t.Errorf("the fill whose two large indexes were built side by side: %v", err)
	}
}

func TestTheWordCheckNamesAnIndexThatLacksARow(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	const words = "harbor lantern magnet pollen quartz ribbon tundra walnut kestrel falcon"
	wordCheckRows(t, db, words)
	fillFixtureExec(t, db, `delete from public.search_word_counts where word <> all (string_to_array($1, ' '))`, words)
	var said bytes.Buffer
	if err := checkCopyWordRows(t.Context(), db.Pool, newLogger("copy-fills", &said), 1); err != nil {
		t.Fatalf("whole indexes: %v", err)
	}
	if lines := strings.Count(said.String(), "\n"); lines != 2*copyCheckedWords {
		t.Errorf("the check says %d lines, want one for each of %d words and two indexes:\n%s", lines, copyCheckedWords, &said)
	}

	fillFixtureExec(t, db, `update pg_index set indisready = false where indexrelid = 'public.search_items_bm25_document'::regclass`)
	fillFixtureExec(t, db, `insert into public.search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select kind, 'lost', project_key, written_at, node_kind, node_id, 'walnut', to_tsvector('pg_catalog.english', 'walnut') from public.search_items where kind = 'document' limit 1`)
	fillFixtureExec(t, db, `update pg_index set indisready = true where indexrelid = 'public.search_items_bm25_document'::regclass`)
	err := checkCopyWordRows(t.Context(), db.Pool, newLogger("copy-fills", &said), 1)
	if err == nil || strings.Count(err.Error(), "search_items_bm25_document finds") != 1 || strings.Contains(err.Error(), "search_items_bm25 finds") {
		t.Errorf("an index that lacks one row of one word: %v", err)
	}
	for _, word := range strings.Fields(words) {
		if strings.Contains(said.String(), word) || err != nil && strings.Contains(err.Error(), word) {
			t.Errorf("the check names the word %q:\n%s\n%v", word, &said, err)
		}
	}
}

func TestTheScoreCheckWantsCleanLinesOfEachIndex(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	wordCheckRows(t, db, "repack hnsw tombstone lease gitleaks planted goroutine deadlock vacuum snapshot squash bookmark bazel shard partition graph")
	var said bytes.Buffer
	logger := newLogger("copy-fills", &said)
	if err := checkCopyWordScores(t.Context(), db.Pool, logger, copyWordScores); err != nil {
		t.Errorf("whole indexes: %v\n%s", err, &said)
	}
	lines := func(n, low int, looked string) string {
		return fmt.Sprintf(`select (array['all', 'document', 'comment', 'issue'])[g %% 4 + 1], 'two words', %s, -1.5, 0, (g = %d)::integer from generate_series(1, %d) g`, looked, low, n)
	}
	if err := checkCopyWordScores(t.Context(), db.Pool, logger, lines(16, 0, "(g > 4)::integer")); err != nil {
		t.Errorf("four lines that looked at no row, each of an index with other lines: %v", err)
	}
	if err := checkCopyWordScores(t.Context(), db.Pool, logger, lines(16, 3, "5")); err == nil || err.Error() != "line 3, the keyword index of issue: 0 missing and 1 too low of 5 rows" {
		t.Errorf("a row that stands too low on line 3: %v", err)
	}
	if err := checkCopyWordScores(t.Context(), db.Pool, logger, lines(16, 0, "(g % 4)")); err == nil || err.Error() != "no line of the check looked at a row of the keyword index of all" {
		t.Errorf("an index of which no line looked at a row: %v", err)
	}
	if err := checkCopyWordScores(t.Context(), db.Pool, logger, lines(4, 0, "5")); err == nil || err.Error() != "the check of the keyword indexes' scores printed 4 lines, not 16" {
		t.Errorf("a check that printed 4 lines: %v", err)
	}
	if strings.Contains(said.String(), "two words") {
		t.Errorf("the check logs its words:\n%s", &said)
	}
}

func TestTryTheRepairsFiles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	files := map[string]string{
		"count.sql": `-- Counts the rows of search_items that were updated in place, and the places that lead on to another row, as copy-fills does
-- before it builds. Both must be 0 for an index that is built with workers. The rollback takes the extension away again.
begin;
create extension if not exists pageinspect;
select count(*) filter (where (i.t_infomask2 & 32768) <> 0) as updated_in_place, count(*) filter (where i.lp_flags = 2) as redirects,
    count(*) filter (where i.lp_flags = 1) as rows
from generate_series(0, pg_relation_size('public.search_items') / current_setting('block_size')::bigint - 1) b,
    lateral (select t_infomask2, lp_flags from heap_page_items(get_raw_page('public.search_items', b))) i;
rollback;`,
		"analyze.sql": `analyze (verbose) public.search_items;`,
		"build-bm25.sql": `-- Builds search_items_bm25 anew beside the one that lost rows, under the name search_items_bm25_repair, with the
-- settings of copy-fills. swap.sql then puts it in the old one's place.
set synchronize_seqscans = off;
set maintenance_work_mem = '8GB';
set max_parallel_maintenance_workers = 7;
set max_parallel_workers = 24;
select replace(pg_get_indexdef('public.search_items_bm25'::regclass), 'INDEX search_items_bm25 ', 'INDEX search_items_bm25_repair ') \gexec`,
		"build-bm25-document.sql": `-- Builds search_items_bm25_document anew beside the one that lost rows, under the name search_items_bm25_document_repair, with the
-- settings of copy-fills. swap.sql then puts it in the old one's place.
set synchronize_seqscans = off;
set maintenance_work_mem = '8GB';
set max_parallel_maintenance_workers = 7;
set max_parallel_workers = 24;
select replace(pg_get_indexdef('public.search_items_bm25_document'::regclass), 'INDEX search_items_bm25_document ', 'INDEX search_items_bm25_document_repair ') \gexec`,
		"swap.sql": `-- Puts each index that build-bm25.sql or build-bm25-document.sql made in the place of the one that lost rows.
set lock_timeout = '60s';
begin;
select format('drop index public.%I', name), format('alter index public.%I rename to %I', name || '_repair', name)
from unnest(array['search_items_bm25', 'search_items_bm25_document']) name
where to_regclass('public.' || name || '_repair') is not null \gexec
commit;`,
		"vacuum-full.sql": `-- Writes search_items anew and builds all its indexes again, one after the other. It locks the table until its end.
set lock_timeout = '60s';
-- A keyword index that is built from the middle of its table can lose words.
set synchronize_seqscans = off;
set maintenance_work_mem = '8GB';
set max_parallel_maintenance_workers = 7;
vacuum (full, verbose) public.search_items;`,
	}
	db := openWordCheckFixture(t)
	fillFixtureExec(t, db, `create function public.loadtest_word_lengths(tsvector) returns bigint[] language sql immutable strict parallel safe
			as $$ select array(select length(word)::bigint from unnest(tsvector_to_array($1)) word) $$;
		create index search_items_word_lengths on public.search_items using gin (project_key, kind, public.loadtest_word_lengths(search)) with (fastupdate = off);
		alter index public.search_items_word_lengths alter column 3 set statistics 0`)
	if err := runCopySearchFill(ctx, db, copyOptions{CopyID: "fixture"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// Workers also on this small table.
	fillFixtureExec(t, db, `alter table public.search_items set (parallel_workers = 2)`)
	at := db.Pool.Config().ConnConfig
	env := append(os.Environ(), "PGHOST="+at.Host, fmt.Sprintf("PGPORT=%d", at.Port), "PGUSER="+at.User, "PGPASSWORD="+at.Password, "PGDATABASE="+at.Database, "PGOPTIONS=-c statement_timeout=0 -c idle_session_timeout=0")
	psql := func(name string) (string, error) {
		began := time.Now()
		cmd := exec.Command("sh", "-c", `printf "%s\n" "$REPAIR_SQL" | exec psql -X -e -v ON_ERROR_STOP=1`)
		cmd.Env = append(slices.Clone(env), "REPAIR_SQL="+files[name])
		out, err := cmd.CombinedOutput()
		t.Logf("TRY %s: %v after %s\n%s", name, err, time.Since(began).Round(time.Millisecond), out)
		return string(out), err
	}
	must := func(name string) string {
		t.Helper()
		out, err := psql(name)
		if err != nil {
			t.Fatalf("TRY %s: %v", name, err)
		}
		return out
	}
	reach := func(when string) {
		t.Helper()
		cmd := exec.Command("psql", "-X", "-v", "ON_ERROR_STOP=1", "-At", "-f", "cluster/row-reach.sql")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		t.Logf("TRY row-reach %s: %v\n%s", when, err, out)
		if err != nil || strings.Contains(string(out), "LOST") || strings.Contains(string(out), "WRONG") || !strings.Contains(string(out), "right") {
			t.Errorf("TRY row-reach %s is not right", when)
		}
	}
	indexes := func() map[string]string {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `select i.relname::text, pg_get_indexdef(i.oid) || ' ' || x.indisvalid || coalesce((select ' statistics ' || string_agg(attnum || ':' || attstattarget, ',') from pg_attribute where attrelid = i.oid and attstattarget >= 0), ''), i.oid from pg_index x join pg_class i on i.oid = x.indexrelid where x.indrelid = 'public.search_items'::regclass`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, definition string
		var id uint32
		if _, err := pgx.ForEachRow(rows, []any{&name, &definition, &id}, func() error { held[name] = definition; held["id "+name] = fmt.Sprint(id); return nil }); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := indexes()
	if !strings.HasSuffix(before["search_items_word_lengths"], "statistics 3:0") {
		t.Errorf("TRY the fill left %q", before["search_items_word_lengths"])
	}
	must("analyze.sql")
	must("count.sql")

	built := make(chan error, 2)
	for _, name := range []string{"build-bm25.sql", "build-bm25-document.sql"} {
		go func() { _, err := psql(name); built <- err }()
	}
	for range 2 {
		if err := <-built; err != nil {
			t.Fatalf("TRY a build beside the other: %v", err)
		}
	}
	if out, err := psql("build-bm25.sql"); err == nil || !strings.Contains(out, "already exists") {
		t.Errorf("TRY the same build again: %v", err)
	}

	read := func(tx pgx.Tx) {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from public.search_items where kind = 'issue'`).Scan(&n); err != nil {
			t.Fatalf("TRY the reader: %v", err)
		}
		t.Logf("TRY the reader got %d rows and holds every index that stood when it began", n)
	}
	reader, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := reader.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	read(reader)
	if out, err := psql("swap.sql"); err == nil || !strings.Contains(out, "lock timeout") {
		t.Errorf("TRY the swap beside a reader that does not end: %v", err)
	}
	if now := indexes(); now["id search_items_bm25"] != before["id search_items_bm25"] || now["search_items_bm25_repair"] == "" {
		t.Errorf("TRY the swap that gave up left %v", now)
	}
	swapped := make(chan error, 1)
	go func() { _, err := psql("swap.sql"); swapped <- err }()
	time.Sleep(3 * time.Second)
	read(reader)
	select {
	case err := <-swapped:
		t.Errorf("TRY the swap did not wait for the reader: %v", err)
	default:
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-swapped; err != nil {
		t.Fatalf("TRY the swap after the reader's end: %v", err)
	}
	after := indexes()
	for name, was := range before {
		changed := name == "id search_items_bm25" || name == "id search_items_bm25_document"
		if (after[name] == was) == changed {
			t.Errorf("TRY %s was %q and is %q after the swap", name, was, after[name])
		}
	}
	if len(after) != len(before) {
		t.Errorf("TRY %d entries before and %d after the swap: %v", len(before), len(after), after)
	}
	reach("after the swap")

	fillFixtureExec(t, db, `update public.search_items set name = name`)
	must("count.sql")
	must("vacuum-full.sql")
	must("count.sql")
	must("swap.sql")
	for name, was := range before {
		if is := indexes()[name]; is != was && !strings.HasPrefix(name, "id ") {
			t.Errorf("TRY %s was %q and is %q after vacuum full", name, was, is)
		}
	}
	reach("after vacuum full")
}

func TestTryTheWordPairsFile(t *testing.T) {
	t.Parallel()
	db := openWordCheckFixture(t)
	fillFixtureExec(t, db, `create function public.search_word_pairs(words tsvector) returns int4[]
  language sql immutable strict parallel safe as $$
  select coalesce(array_agg((((place & 4294967295) * 33
                  # case when next < 16383::int8 << 32 then next & 4294967295 else 1515870810 end) & 2147483647)::int4), '{}')
    from (select place, lead(place) over (order by place) as next
            from (select (unnest(w.positions)::int8 << 32) | (hashtext(w.lexeme)::int8 & 4294967295) as place
                    from unnest(words) w
                   where w.lexeme in (
                    '0', '00', '1', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '2', '20', '21', '22', '23', '24', '25', '26', '27',
                    '28', '29', '3', '30', '31', '32', '33', '34', '35', '36', '38', '4', '40', '42', '45', '48', '5', '50', '53', '55', '6', '60',
                    '64', '7', '72', '8', '80', '9', '90', 'abandon', 'abil', 'abl', 'abort', 'absenc', 'absent', 'absolut', 'abstract', 'accept',
                    'access', 'accord', 'account', 'accumul', 'acknowledg', 'acquir', 'across', 'act', 'action', 'activ', 'actor', 'actual', 'adapt',
                    'add', 'addit', 'address', 'admin', 'administr', 'admiss', 'admit', 'adopt', 'advanc', 'advertis', 'affect', 'afterward', 'age',
                    'agent', 'aggreg', 'ago', 'agre', 'ahead', 'ai', 'ain', 'air', 'alert', 'algorithm', 'alia', 'alias', 'alic', 'align', 'alik',
                    'alloc', 'allow', 'allowlist', 'almost', 'alon', 'along', 'alongsid', 'alreadi', 'also', 'alter', 'altern', 'although', 'alway',
                    'amazon', 'ambigu', 'among', 'amount', 'analysi', 'anchor', 'annot', 'announc', 'anoth', 'answer', 'anthrop', 'anyon', 'anyth',
                    'anyway', 'anywher', 'apach', 'apart', 'api', 'app', 'appear', 'append', 'appli', 'applic', 'approach', 'appropri', 'approv',
                    'arbitrari', 'architect', 'architectur', 'archiv', 'arg', 'argument', 'arhiv', 'aris', 'arm', 'arn', 'around', 'array', 'arriv',
                    'artifact', 'ascii', 'ask', 'assembl', 'assert', 'asset', 'assign', 'assigne', 'assist', 'associ', 'assum', 'asynchron', 'ate',
                    'atom', 'attach', 'attempt', 'attribut', 'audienc', 'audit', 'auth', 'authent', 'author', 'authorit', 'auto', 'autom', 'automat',
                    'avail', 'avoid', 'aw', 'await', 'awar', 'away', 'awsx', 'azur', 'back', 'backend', 'background', 'backlog', 'backward', 'bad',
                    'balanc', 'bar', 'bare', 'base', 'baselin', 'bash', 'basic', 'batch', 'baz', 'bazel', 'bear', 'bearer', 'becam', 'becom',
                    'bedrock', 'began', 'begin', 'behav', 'behavior', 'behaviour', 'behind', 'believ', 'belong', 'benchmark', 'besid', 'best', 'beta',
                    'better', 'beyond', 'bgcolor', 'big', 'bin', 'binari', 'bind', 'bit', 'black', 'blank', 'blob', 'block', 'blue', 'board', 'bodi',
                    'bold', 'book', 'bool', 'boolean', 'boot', 'bot', 'bottom', 'bound', 'boundari', 'box', 'boy', 'br', 'branch', 'break', 'bridg',
                    'bring', 'broad', 'broken', 'broker', 'brought', 'browser', 'bucket', 'budget', 'buffer', 'bug', 'build', 'builder', 'built',
                    'bump', 'bun', 'bundl', 'burst', 'bus', 'busi', 'byok', 'bypass', 'byte', 'ca', 'cach', 'calcul', 'call', 'callback', 'caller',
                    'came', 'cancel', 'candid', 'cannot', 'canon', 'cap', 'capabl', 'capac', 'captur', 'card', 'care', 'carri', 'case', 'cat',
                    'catalog', 'catch', 'categori', 'caus', 'cd', 'cell', 'centuri', 'certain', 'certif', 'cfnstacknam', 'chain', 'chanc', 'chang',
                    'changelog', 'channel', 'charact', 'charg', 'chat', 'check', 'checkout', 'child', 'children', 'choic', 'choos', 'chose', 'chosen',
                    'chunk', 'ci', 'cite', 'claim', 'clarifi', 'class', 'classif', 'classifi', 'claud', 'clean', 'cleanup', 'clear', 'cli', 'click',
                    'client', 'clock', 'clone', 'close', 'closur', 'cloud', 'cluster', 'cm', 'cmd', 'co', 'code', 'codec', 'codex', 'cold', 'collect',
                    'collector', 'color', 'colour', 'column', 'combin', 'come', 'comma', 'command', 'comment', 'commit', 'common', 'communic',
                    'communiti', 'compact', 'compar', 'comparison', 'compat', 'compil', 'complet', 'complex', 'compon', 'compos', 'composit',
                    'compress', 'comput', 'concept', 'concern', 'concret', 'concurr', 'condit', 'conduct', 'config', 'configur', 'confirm',
                    'conflict', 'conform', 'confus', 'connect', 'consequ', 'consid', 'consider', 'consist', 'consol', 'const', 'constant',
                    'constraint', 'construct', 'constructor', 'consum', 'consumpt', 'contact', 'contain', 'content', 'context', 'continu', 'contract',
                    'contribut', 'contributor', 'control', 'conveni', 'convent', 'convers', 'convert', 'coordin', 'copi', 'copyright', 'core',
                    'correct', 'correspond', 'cost', 'could', 'count', 'counter', 'coupl', 'cours', 'cover', 'coverag', 'cpu', 'crash', 'creat',
                    'creation', 'credenti', 'cri', 'critic', 'cross', 'ctrl', 'ctx', 'curl', 'current', 'cursor', 'custom', 'cut', 'cycl', 'daemon',
                    'damag', 'dark', 'dashboard', 'data', 'databas', 'date', 'day', 'db', 'de', 'dead', 'deadlin', 'deal', 'death', 'debug', 'decid',
                    'decis', 'declar', 'decod', 'dedic', 'deep', 'default', 'defect', 'defer', 'defin', 'definit', 'delay', 'deleg', 'delet',
                    'deliber', 'deliv', 'deliveri', 'delta', 'demand', 'demo', 'demonstr', 'deni', 'dep', 'depend', 'deploy', 'deprec', 'depth',
                    'deriv', 'describ', 'descript', 'design', 'desir', 'destin', 'destroy', 'detach', 'detail', 'detect', 'determin', 'determinist',
                    'dev', 'develop', 'devic', 'diagnost', 'dial', 'didn', 'die', 'diff', 'differ', 'digest', 'digit', 'dir', 'direct', 'directori',
                    'disabl', 'discard', 'disconnect', 'discov', 'discoveri', 'discrimin', 'discuss', 'disk', 'dispatch', 'display', 'distanc',
                    'distinct', 'distinguish', 'distribut', 'dns', 'doc', 'docker', 'dockerfil', 'document', 'doesn', 'dogener', 'domain', 'done',
                    'door', 'dostream', 'dot', 'doubl', 'doubt', 'download', 'downstream', 'draft', 'drain', 'draw', 'drawn', 'dri', 'drift', 'drive',
                    'driven', 'driver', 'drop', 'dsn', 'due', 'dump', 'duplic', 'durabl', 'durat', 'dynam', 'earli', 'earlier', 'earth', 'easi',
                    'easier', 'easili', 'echo', 'edg', 'edit', 'editor', 'effect', 'effici', 'effort', 'egress', 'eight', 'eip', 'either', 'ek',
                    'eksclustersecuritygroup', 'eksrol', 'element', 'elig', 'els', 'elsewher', 'email', 'emb', 'embed', 'emit', 'empti', 'enabl',
                    'encod', 'encount', 'encrypt', 'end', 'endpoint', 'enforc', 'engin', 'enhanc', 'enough', 'enrich', 'enrol', 'ensur', 'enter',
                    'entir', 'entri', 'entrypoint', 'enum', 'env', 'envelop', 'environ', 'envoy', 'eof', 'epoch', 'equal', 'equival', 'err', 'error',
                    'escap', 'especi', 'establish', 'etc', 'evalu', 'even', 'event', 'eventu', 'ever', 'everi', 'everyth', 'evict', 'evid', 'exact',
                    'exampl', 'exceed', 'except', 'exchang', 'exclud', 'exclus', 'exec', 'execut', 'exercis', 'exhaust', 'exist', 'exit', 'expand',
                    'expans', 'expect', 'experi', 'experiment', 'expir', 'expiri', 'explain', 'explicit', 'export', 'expos', 'express', 'extend',
                    'extens', 'extern', 'extra', 'extract', 'eye', 'face', 'fact', 'fail', 'failur', 'fair', 'fake', 'fall', 'fallback', 'fals',
                    'famili', 'far', 'fast', 'faster', 'fault', 'featur', 'feed', 'feedback', 'feel', 'feet', 'fell', 'felt', 'fenc', 'fetch',
                    'fewer', 'fg', 'field', 'figur', 'file', 'filenam', 'filesystem', 'fill', 'filter', 'final', 'find', 'fine', 'finish', 'fire',
                    'first', 'fit', 'five', 'fix', 'fixtur', 'flag', 'flat', 'fleet', 'flight', 'float', 'floor', 'flow', 'flush', 'fmt', 'focus',
                    'fold', 'folder', 'follow', 'foo', 'forbidden', 'forc', 'forget', 'fork', 'form', 'format', 'former', 'forward', 'found', 'four',
                    'fragment', 'frame', 'framework', 'free', 'fresh', 'friend', 'front', 'frontend', 'frozen', 'fs', 'full', 'fulli', 'func',
                    'function', 'futur', 'gain', 'gap', 'gate', 'gateway', 'gave', 'gcp', 'general', 'generat', 'generatetext', 'generic', 'get',
                    'gh', 'git', 'github', 'give', 'given', 'gke', 'glagolit', 'glass', 'global', 'go', 'goal', 'god', 'godoc', 'goe', 'golang',
                    'golden', 'gone', 'good', 'googl', 'goroutin', 'got', 'govern', 'grace', 'grafana', 'grammar', 'grant', 'graph', 'great',
                    'greater', 'green', 'grep', 'ground', 'group', 'grow', 'grpc', 'guarante', 'guard', 'guid', 'guidanc', 'guidelin', 'gvisor',
                    'half', 'hand', 'handl', 'handler', 'handoff', 'handshak', 'hang', 'happen', 'happi', 'har', 'hard', 'hash', 'hazu', 'head',
                    'header', 'health', 'hear', 'heard', 'heart', 'heartbeat', 'heaven', 'heavi', 'held', 'hello', 'help', 'helper', 'hex', 'hidden',
                    'hide', 'high', 'higher', 'highest', 'highlight', 'hint', 'histor', 'histori', 'hit', 'hold', 'holder', 'home', 'hook', 'hope',
                    'host', 'hostnam', 'hour', 'hous', 'howev', 'hr', 'href', 'html', 'http', 'https', 'hub', 'huck', 'human', 'iam', 'id', 'idea',
                    'idempot', 'ident', 'identifi', 'idl', 'ig', 'ignor', 'ii', 'imag', 'immedi', 'immut', 'impact', 'implement', 'impli', 'implicit',
                    'import', 'improv', 'inact', 'inbox', 'includ', 'incompat', 'incomplet', 'incorrect', 'increas', 'increment', 'indent',
                    'independ', 'index', 'indic', 'individu', 'infer', 'info', 'inform', 'infra', 'infrastructur', 'ingress', 'inherit', 'init',
                    'initi', 'inject', 'inlin', 'input', 'insensit', 'insert', 'insid', 'inspect', 'instal', 'instanc', 'instancerol', 'instant',
                    'instead', 'instruct', 'instrument', 'int', 'intak', 'integ', 'integr', 'intend', 'intent', 'interact', 'interest', 'interfac',
                    'intermedi', 'intern', 'internetgateway', 'interpret', 'interrupt', 'interv', 'introduc', 'introduct', 'invalid', 'invent',
                    'inventori', 'invoc', 'invok', 'involv', 'io', 'ip', 'isn', 'isol', 'issu', 'issuer', 'item', 'iter', 'iv', 'ivan', 'iz', 'java',
                    'jetstream', 'jj', 'job', 'joe', 'join', 'journal', 'jq', 'json', 'judg', 'jwt', 'keep', 'kept', 'kernel', 'key', 'keyword',
                    'kill', 'kind', 'kms', 'knew', 'know', 'knowledg', 'known', 'kubectl', 'kubernet', 'label', 'lack', 'land', 'lane', 'languag',
                    'laps', 'larg', 'larger', 'largest', 'last', 'late', 'latenc', 'later', 'latest', 'latin', 'launch', 'launcher', 'lay', 'layer',
                    'layout', 'lead', 'leader', 'leak', 'learn', 'leas', 'least', 'leav', 'left', 'legaci', 'legal', 'legion', 'len', 'length',
                    'less', 'let', 'letter', 'level', 'librari', 'licens', 'lie', 'life', 'lifecycl', 'lifetim', 'light', 'like', 'limit', 'line',
                    'link', 'lint', 'linux', 'list', 'listen', 'liter', 'littl', 'live', 'll', 'load', 'loader', 'local', 'localhost', 'locat',
                    'lock', 'log', 'logger', 'logic', 'login', 'long', 'longer', 'look', 'lookup', 'loop', 'loopback', 'lose', 'loss', 'lost', 'love',
                    'low', 'lower', 'lowercas', 'ls', 'machin', 'maco', 'made', 'mail', 'main', 'maintain', 'mainten', 'major', 'make', 'malform',
                    'man', 'manag', 'mani', 'manifest', 'manner', 'manual', 'manuscript', 'map', 'march', 'mark', 'markdown', 'marker', 'marshal',
                    'master', 'match', 'materi', 'matter', 'max', 'maximum', 'may', 'mayb', 'mb', 'mcp', 'mean', 'meant', 'meanwhil', 'measur',
                    'mechan', 'media', 'medium', 'meet', 'member', 'memori', 'men', 'mention', 'mere', 'merg', 'messag', 'met', 'metadata', 'method',
                    'metric', 'mib', 'microvm', 'mid', 'middl', 'middlewar', 'might', 'migrat', 'millisecond', 'min', 'mind', 'minim', 'minimum',
                    'minor', 'mint', 'minut', 'mirror', 'mise', 'mismatch', 'miss', 'mit', 'mix', 'mock', 'mod', 'mode', 'model', 'modif', 'modifi',
                    'modul', 'moment', 'monitor', 'morn', 'most', 'mount', 'move', 'ms', 'msg', 'much', 'multi', 'multipl', 'must', 'mutat', 'name',
                    'namespac', 'narrow', 'nat', 'natgateway', 'nation', 'nativ', 'natur', 'near', 'necessari', 'need', 'negat', 'neither', 'nest',
                    'net', 'network', 'never', 'new', 'newer', 'newest', 'newli', 'newlin', 'next', 'night', 'nil', 'nine', 'nobodi', 'node', 'non',
                    'none', 'nonempti', 'normal', 'note', 'noth', 'notic', 'notif', 'null', 'number', 'numer', 'oauth', 'object', 'observ', 'obtain',
                    'occur', 'off', 'offer', 'offici', 'offset', 'often', 'oh', 'oidc', 'ok', 'old', 'older', 'oldest', 'omit', 'omp', 'one', 'onto',
                    'op', 'opaqu', 'open', 'openai', 'openapi', 'openspec', 'opentelemetri', 'oper', 'opt', 'optim', 'option', 'orchestr', 'order',
                    'ordinari', 'org', 'organ', 'origin', 'os', 'otel', 'other', 'otherwis', 'outag', 'outbound', 'outbox', 'outcom', 'outer',
                    'output', 'outsid', 'overflow', 'overlap', 'overlay', 'overrid', 'overview', 'overwrit', 'owe', 'own', 'owner', 'ownership',
                    'pack', 'packag', 'page', 'pagin', 'pair', 'pane', 'panic', 'paper', 'paragraph', 'parallel', 'param', 'paramet', 'parent',
                    'pariti', 'park', 'pars', 'parser', 'part', 'parti', 'partial', 'particip', 'particular', 'partit', 'pass', 'password', 'past',
                    'patch', 'path', 'pattern', 'paus', 'payload', 'peer', 'pend', 'peopl', 'per', 'perfect', 'perform', 'perhap', 'period', 'perman',
                    'permiss', 'permit', 'persist', 'person', 'pg', 'phase', 'photograph', 'physic', 'pi', 'pick', 'pid', 'piec', 'pin', 'pipe',
                    'pipelin', 'pkga', 'place', 'placehold', 'placement', 'plain', 'plan', 'plane', 'platform', 'play', 'pleas', 'plugin', 'plus',
                    'pod', 'point', 'pointer', 'polici', 'poll', 'pool', 'poor', 'popul', 'port', 'posit', 'possibl', 'post', 'postgr', 'postgresql',
                    'potenti', 'power', 'pr', 'practic', 'pre', 'preced', 'precis', 'prefer', 'prefix', 'preflight', 'prepar', 'prerequisit',
                    'presenc', 'present', 'preserv', 'press', 'pretti', 'prevent', 'preview', 'previous', 'primari', 'princip', 'print', 'prior',
                    'prioriti', 'privaci', 'privat', 'privileg', 'probabl', 'probe', 'problem', 'proceed', 'process', 'processor', 'produc',
                    'product', 'profil', 'program', 'programmat', 'progress', 'project', 'prometheus', 'promis', 'promot', 'prompt', 'proof',
                    'propag', 'proper', 'properti', 'propos', 'protect', 'proto', 'protobuf', 'protocol', 'prova', 'prove', 'proven', 'provid',
                    'providermetadata', 'provideropt', 'providerwir', 'provis', 'proxi', 'prs', 'ps', 'public', 'publish', 'pull', 'pulumi', 'pure',
                    'purpos', 'push', 'put', 'python', 'qualiti', 'queri', 'question', 'queu', 'queue', 'quick', 'quiet', 'quit', 'quot', 'race',
                    'rais', 'ran', 'random', 'randomsuffix', 'rang', 'rank', 'rate', 'rather', 'raw', 'ray', 're', 'reach', 'reachabl', 'read',
                    'readabl', 'reader', 'readi', 'readm', 'real', 'realli', 'reason', 'rebuild', 'receipt', 'receiv', 'recent', 'recipi', 'recogn',
                    'recommend', 'reconcil', 'reconnect', 'record', 'recov', 'recoveri', 'recreat', 'recurs', 'red', 'redact', 'redi', 'redirect',
                    'reduc', 'ref', 'refactor', 'refer', 'referenc', 'reflect', 'refresh', 'refus', 'regard', 'regardless', 'regener', 'region',
                    'regist', 'registr', 'registri', 'regress', 'regular', 'reject', 'relat', 'relaunch', 'relay', 'releas', 'relev', 'reli',
                    'reload', 'remain', 'rememb', 'remot', 'remov', 'renam', 'render', 'renew', 'reopen', 'repair', 'repeat', 'replac', 'replay',
                    'repli', 'replic', 'replica', 'repo', 'report', 'repositori', 'repres', 'represent', 'reproduc', 'request', 'requir', 'resa',
                    'resb', 'resc', 'reserv', 'reset', 'resolut', 'resolv', 'resourc', 'respect', 'respond', 'respons', 'rest', 'restart', 'restor',
                    'restrict', 'result', 'resum', 'retain', 'retent', 'retir', 'retri', 'retriev', 'retryabl', 'return', 'reus', 'reusabl', 'revers',
                    'revert', 'review', 'revis', 'revok', 'rewrit', 'rfc', 'rig', 'right', 'rise', 'risk', 'rm', 'ro', 'role', 'rolepolicyattach',
                    'roll', 'rollback', 'rollout', 'room', 'root', 'rotat', 'round', 'rout', 'router', 'routet', 'routetableassoci', 'row', 'rpc',
                    'rule', 'run', 'runner', 'runtim', 'safe', 'safeti', 'sagemak', 'said', 'sampl', 'sandbox', 'sanit', 'sat', 'satisfi', 'save',
                    'saw', 'say', 'scalar', 'scale', 'scan', 'scenario', 'schedul', 'schema', 'scheme', 'school', 'scope', 'scratch', 'scribe',
                    'script', 'sdk', 'search', 'second', 'secondari', 'secret', 'section', 'secur', 'securitygroup', 'securitygrouprul', 'see',
                    'seed', 'seem', 'seen', 'segment', 'select', 'selector', 'self', 'semant', 'send', 'sender', 'sens', 'sensit', 'sent', 'sentenc',
                    'sentinel', 'separ', 'sequenc', 'seri', 'serial', 'serv', 'server', 'servic', 'serviceaccount', 'servicerol', 'session', 'set',
                    'settl', 'settlement', 'setup', 'seven', 'sever', 'sg', 'sh', 'sha', 'shall', 'shape', 'share', 'shell', 'shim', 'ship', 'short',
                    'shorter', 'show', 'shown', 'shut', 'shutdown', 'side', 'sign', 'signal', 'signatur', 'signific', 'silenc', 'silent', 'similar',
                    'simpl', 'simpli', 'simplifi', 'sinc', 'singl', 'sit', 'site', 'situat', 'six', 'size', 'skill', 'skip', 'slack', 'sleep',
                    'slice', 'slot', 'slow', 'small', 'smaller', 'smithi', 'smoke', 'snapshot', 'socket', 'soft', 'softwar', 'solut', 'someon',
                    'someth', 'sometim', 'son', 'soon', 'sort', 'sound', 'sourc', 'space', 'span', 'speak', 'spec', 'special', 'specif', 'specifi',
                    'speed', 'spell', 'spend', 'spirit', 'split', 'spread', 'sql', 'sse', 'st', 'stabil', 'stabl', 'stack', 'stage', 'stale', 'stall',
                    'stamp', 'stand', 'standalon', 'standard', 'star', 'start', 'startup', 'stat', 'state', 'statement', 'static', 'status', 'stay',
                    'stderr', 'stdin', 'stdout', 'step', 'still', 'stood', 'stop', 'storag', 'store', 'straight', 'strategi', 'stream', 'streamtext',
                    'strict', 'string', 'strip', 'strong', 'struct', 'structur', 'stub', 'style', 'sub', 'subag', 'subject', 'submit', 'subnet',
                    'subscrib', 'subscript', 'subsequ', 'subset', 'substitut', 'substrat', 'succeed', 'success', 'suffici', 'suffix', 'suggest',
                    'suit', 'sum', 'summari', 'sun', 'supersed', 'suppli', 'support', 'suppos', 'suppress', 'sure', 'surfac', 'surviv', 'suspend',
                    'sv', 'swap', 'swarm', 'sweep', 'switch', 'symbol', 'sync', 'synchron', 'syntax', 'synthet', 'system', 'tab', 'tabl', 'tag',
                    'tail', 'take', 'taken', 'talk', 'tar', 'target', 'task', 'tcp', 'team', 'teardown', 'telemetri', 'tell', 'templat', 'temporari',
                    'ten', 'tenant', 'term', 'termin', 'test', 'testcontain', 'tester', 'text', 'thank', 'therefor', 'thing', 'think', 'third',
                    'though', 'thought', 'thread', 'three', 'threshold', 'throw', 'thus', 'tick', 'tie', 'tier', 'till', 'time', 'timeout', 'timer',
                    'timestamp', 'tip', 'titl', 'tls', 'tmpdir', 'tmux', 'today', 'todo', 'togeth', 'token', 'told', 'tom', 'took', 'tool',
                    'toolchain', 'top', 'topic', 'topolog', 'total', 'touch', 'toward', 'town', 'trace', 'track', 'trade', 'traffic', 'trail',
                    'transact', 'transcript', 'transfer', 'transform', 'transit', 'translat', 'transport', 'treat', 'tree', 'tri', 'trigger', 'trim',
                    'trip', 'troubl', 'true', 'truncat', 'trust', 'truth', 'ts', 'tti', 'tupl', 'turn', 'twice', 'two', 'typa', 'typb', 'type',
                    'typescript', 'typic', 'ubuntu', 'ui', 'uid', 'unabl', 'unari', 'unavail', 'unbound', 'unchang', 'undefin', 'under', 'underlin',
                    'understand', 'unexpect', 'unicod', 'unifi', 'union', 'uniqu', 'unit', 'univers', 'unix', 'unknown', 'unless', 'unlik', 'unmarsh',
                    'unread', 'unrel', 'unsaf', 'unset', 'unsupport', 'unus', 'updat', 'upgrad', 'upload', 'upon', 'upper', 'upstream', 'uri', 'url',
                    'urn', 'us', 'usabl', 'usag', 'use', 'user', 'usernam', 'usual', 'utc', 'utf', 'util', 'valid', 'valu', 'var', 'vari', 'variabl',
                    'variad', 'variant', 'various', 've', 'vector', 'vendor', 'verbos', 'vercel', 'verdict', 'verif', 'verifi', 'version', 'vet',
                    'via', 'video', 'view', 'violat', 'virtual', 'visibl', 'visit', 'vm', 'voic', 'volum', 'vpc', 'vs', 'vulner', 'wait', 'wake',
                    'walk', 'wall', 'want', 'warm', 'warn', 'watch', 'water', 'way', 'web', 'webhook', 'websocket', 'week', 'weight', 'welcom',
                    'well', 'went', 'west', 'whatev', 'whenev', 'wherev', 'whether', 'whichev', 'white', 'whitespac', 'whoever', 'whole', 'whose',
                    'wide', 'width', 'win', 'window', 'wire', 'wish', 'wit', 'within', 'without', 'won', 'wonder', 'word', 'work', 'worker',
                    'workflow', 'workload', 'workspac', 'world', 'would', 'wrap', 'wrapper', 'write', 'writer', 'written', 'wrong', 'wrote', 'yaml',
                    'year', 'yes', 'yet', 'yield', 'za', 'zagreb', 'zero', 'zone')) words_at) pairs_at
   where next >> 32 = (place >> 32) + 1
$$;`, pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `insert into public.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		values (20270101200501, 'public', 'search_items', 'search_items_word_pairs', false, now())`)
	made := `-- Builds search_items_word_pairs on a copy before its multiply, which drops the index and builds it again after the fill.
-- The statement is that of 20270101200501_i.up.sql
-- (sha256 fe6b1fc2dd8436b2a3ca42048c915b76129dd4325254445c7cdcde009df4ec4d)
-- at 8fe43d3524af4db3d052f0abb5e2920ae9d7556c; no migration sets the statistics: 0 is what INFRA-7302 announced.
-- "if not exists" keeps an index or a function of the same name and another definition in silence, so both are compared first.
select to_regproc('public.search_word_pairs') is not null as known \gset
\if :known
create temp table word_pairs_asked (like public.search_items);
create index word_pairs_asked_index on pg_temp.word_pairs_asked using gin (project_key, kind, public.search_word_pairs(search))
  with (fastupdate = off) where (kind || '') is not null;
do $check$
declare
    here text := (select prosrc from pg_proc where oid = to_regproc('public.search_word_pairs'));
    asked text := $asked$
  select coalesce(array_agg((((place & 4294967295) * 33
                  # case when next < 16383::int8 << 32 then next & 4294967295 else 1515870810 end) & 2147483647)::int4), '{}')
    from (select place, lead(place) over (order by place) as next
            from (select (unnest(w.positions)::int8 << 32) | (hashtext(w.lexeme)::int8 & 4294967295) as place
                    from unnest(words) w
                   where w.lexeme in (
                    '0', '00', '1', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '2', '20', '21', '22', '23', '24', '25', '26', '27',
                    '28', '29', '3', '30', '31', '32', '33', '34', '35', '36', '38', '4', '40', '42', '45', '48', '5', '50', '53', '55', '6', '60',
                    '64', '7', '72', '8', '80', '9', '90', 'abandon', 'abil', 'abl', 'abort', 'absenc', 'absent', 'absolut', 'abstract', 'accept',
                    'access', 'accord', 'account', 'accumul', 'acknowledg', 'acquir', 'across', 'act', 'action', 'activ', 'actor', 'actual', 'adapt',
                    'add', 'addit', 'address', 'admin', 'administr', 'admiss', 'admit', 'adopt', 'advanc', 'advertis', 'affect', 'afterward', 'age',
                    'agent', 'aggreg', 'ago', 'agre', 'ahead', 'ai', 'ain', 'air', 'alert', 'algorithm', 'alia', 'alias', 'alic', 'align', 'alik',
                    'alloc', 'allow', 'allowlist', 'almost', 'alon', 'along', 'alongsid', 'alreadi', 'also', 'alter', 'altern', 'although', 'alway',
                    'amazon', 'ambigu', 'among', 'amount', 'analysi', 'anchor', 'annot', 'announc', 'anoth', 'answer', 'anthrop', 'anyon', 'anyth',
                    'anyway', 'anywher', 'apach', 'apart', 'api', 'app', 'appear', 'append', 'appli', 'applic', 'approach', 'appropri', 'approv',
                    'arbitrari', 'architect', 'architectur', 'archiv', 'arg', 'argument', 'arhiv', 'aris', 'arm', 'arn', 'around', 'array', 'arriv',
                    'artifact', 'ascii', 'ask', 'assembl', 'assert', 'asset', 'assign', 'assigne', 'assist', 'associ', 'assum', 'asynchron', 'ate',
                    'atom', 'attach', 'attempt', 'attribut', 'audienc', 'audit', 'auth', 'authent', 'author', 'authorit', 'auto', 'autom', 'automat',
                    'avail', 'avoid', 'aw', 'await', 'awar', 'away', 'awsx', 'azur', 'back', 'backend', 'background', 'backlog', 'backward', 'bad',
                    'balanc', 'bar', 'bare', 'base', 'baselin', 'bash', 'basic', 'batch', 'baz', 'bazel', 'bear', 'bearer', 'becam', 'becom',
                    'bedrock', 'began', 'begin', 'behav', 'behavior', 'behaviour', 'behind', 'believ', 'belong', 'benchmark', 'besid', 'best', 'beta',
                    'better', 'beyond', 'bgcolor', 'big', 'bin', 'binari', 'bind', 'bit', 'black', 'blank', 'blob', 'block', 'blue', 'board', 'bodi',
                    'bold', 'book', 'bool', 'boolean', 'boot', 'bot', 'bottom', 'bound', 'boundari', 'box', 'boy', 'br', 'branch', 'break', 'bridg',
                    'bring', 'broad', 'broken', 'broker', 'brought', 'browser', 'bucket', 'budget', 'buffer', 'bug', 'build', 'builder', 'built',
                    'bump', 'bun', 'bundl', 'burst', 'bus', 'busi', 'byok', 'bypass', 'byte', 'ca', 'cach', 'calcul', 'call', 'callback', 'caller',
                    'came', 'cancel', 'candid', 'cannot', 'canon', 'cap', 'capabl', 'capac', 'captur', 'card', 'care', 'carri', 'case', 'cat',
                    'catalog', 'catch', 'categori', 'caus', 'cd', 'cell', 'centuri', 'certain', 'certif', 'cfnstacknam', 'chain', 'chanc', 'chang',
                    'changelog', 'channel', 'charact', 'charg', 'chat', 'check', 'checkout', 'child', 'children', 'choic', 'choos', 'chose', 'chosen',
                    'chunk', 'ci', 'cite', 'claim', 'clarifi', 'class', 'classif', 'classifi', 'claud', 'clean', 'cleanup', 'clear', 'cli', 'click',
                    'client', 'clock', 'clone', 'close', 'closur', 'cloud', 'cluster', 'cm', 'cmd', 'co', 'code', 'codec', 'codex', 'cold', 'collect',
                    'collector', 'color', 'colour', 'column', 'combin', 'come', 'comma', 'command', 'comment', 'commit', 'common', 'communic',
                    'communiti', 'compact', 'compar', 'comparison', 'compat', 'compil', 'complet', 'complex', 'compon', 'compos', 'composit',
                    'compress', 'comput', 'concept', 'concern', 'concret', 'concurr', 'condit', 'conduct', 'config', 'configur', 'confirm',
                    'conflict', 'conform', 'confus', 'connect', 'consequ', 'consid', 'consider', 'consist', 'consol', 'const', 'constant',
                    'constraint', 'construct', 'constructor', 'consum', 'consumpt', 'contact', 'contain', 'content', 'context', 'continu', 'contract',
                    'contribut', 'contributor', 'control', 'conveni', 'convent', 'convers', 'convert', 'coordin', 'copi', 'copyright', 'core',
                    'correct', 'correspond', 'cost', 'could', 'count', 'counter', 'coupl', 'cours', 'cover', 'coverag', 'cpu', 'crash', 'creat',
                    'creation', 'credenti', 'cri', 'critic', 'cross', 'ctrl', 'ctx', 'curl', 'current', 'cursor', 'custom', 'cut', 'cycl', 'daemon',
                    'damag', 'dark', 'dashboard', 'data', 'databas', 'date', 'day', 'db', 'de', 'dead', 'deadlin', 'deal', 'death', 'debug', 'decid',
                    'decis', 'declar', 'decod', 'dedic', 'deep', 'default', 'defect', 'defer', 'defin', 'definit', 'delay', 'deleg', 'delet',
                    'deliber', 'deliv', 'deliveri', 'delta', 'demand', 'demo', 'demonstr', 'deni', 'dep', 'depend', 'deploy', 'deprec', 'depth',
                    'deriv', 'describ', 'descript', 'design', 'desir', 'destin', 'destroy', 'detach', 'detail', 'detect', 'determin', 'determinist',
                    'dev', 'develop', 'devic', 'diagnost', 'dial', 'didn', 'die', 'diff', 'differ', 'digest', 'digit', 'dir', 'direct', 'directori',
                    'disabl', 'discard', 'disconnect', 'discov', 'discoveri', 'discrimin', 'discuss', 'disk', 'dispatch', 'display', 'distanc',
                    'distinct', 'distinguish', 'distribut', 'dns', 'doc', 'docker', 'dockerfil', 'document', 'doesn', 'dogener', 'domain', 'done',
                    'door', 'dostream', 'dot', 'doubl', 'doubt', 'download', 'downstream', 'draft', 'drain', 'draw', 'drawn', 'dri', 'drift', 'drive',
                    'driven', 'driver', 'drop', 'dsn', 'due', 'dump', 'duplic', 'durabl', 'durat', 'dynam', 'earli', 'earlier', 'earth', 'easi',
                    'easier', 'easili', 'echo', 'edg', 'edit', 'editor', 'effect', 'effici', 'effort', 'egress', 'eight', 'eip', 'either', 'ek',
                    'eksclustersecuritygroup', 'eksrol', 'element', 'elig', 'els', 'elsewher', 'email', 'emb', 'embed', 'emit', 'empti', 'enabl',
                    'encod', 'encount', 'encrypt', 'end', 'endpoint', 'enforc', 'engin', 'enhanc', 'enough', 'enrich', 'enrol', 'ensur', 'enter',
                    'entir', 'entri', 'entrypoint', 'enum', 'env', 'envelop', 'environ', 'envoy', 'eof', 'epoch', 'equal', 'equival', 'err', 'error',
                    'escap', 'especi', 'establish', 'etc', 'evalu', 'even', 'event', 'eventu', 'ever', 'everi', 'everyth', 'evict', 'evid', 'exact',
                    'exampl', 'exceed', 'except', 'exchang', 'exclud', 'exclus', 'exec', 'execut', 'exercis', 'exhaust', 'exist', 'exit', 'expand',
                    'expans', 'expect', 'experi', 'experiment', 'expir', 'expiri', 'explain', 'explicit', 'export', 'expos', 'express', 'extend',
                    'extens', 'extern', 'extra', 'extract', 'eye', 'face', 'fact', 'fail', 'failur', 'fair', 'fake', 'fall', 'fallback', 'fals',
                    'famili', 'far', 'fast', 'faster', 'fault', 'featur', 'feed', 'feedback', 'feel', 'feet', 'fell', 'felt', 'fenc', 'fetch',
                    'fewer', 'fg', 'field', 'figur', 'file', 'filenam', 'filesystem', 'fill', 'filter', 'final', 'find', 'fine', 'finish', 'fire',
                    'first', 'fit', 'five', 'fix', 'fixtur', 'flag', 'flat', 'fleet', 'flight', 'float', 'floor', 'flow', 'flush', 'fmt', 'focus',
                    'fold', 'folder', 'follow', 'foo', 'forbidden', 'forc', 'forget', 'fork', 'form', 'format', 'former', 'forward', 'found', 'four',
                    'fragment', 'frame', 'framework', 'free', 'fresh', 'friend', 'front', 'frontend', 'frozen', 'fs', 'full', 'fulli', 'func',
                    'function', 'futur', 'gain', 'gap', 'gate', 'gateway', 'gave', 'gcp', 'general', 'generat', 'generatetext', 'generic', 'get',
                    'gh', 'git', 'github', 'give', 'given', 'gke', 'glagolit', 'glass', 'global', 'go', 'goal', 'god', 'godoc', 'goe', 'golang',
                    'golden', 'gone', 'good', 'googl', 'goroutin', 'got', 'govern', 'grace', 'grafana', 'grammar', 'grant', 'graph', 'great',
                    'greater', 'green', 'grep', 'ground', 'group', 'grow', 'grpc', 'guarante', 'guard', 'guid', 'guidanc', 'guidelin', 'gvisor',
                    'half', 'hand', 'handl', 'handler', 'handoff', 'handshak', 'hang', 'happen', 'happi', 'har', 'hard', 'hash', 'hazu', 'head',
                    'header', 'health', 'hear', 'heard', 'heart', 'heartbeat', 'heaven', 'heavi', 'held', 'hello', 'help', 'helper', 'hex', 'hidden',
                    'hide', 'high', 'higher', 'highest', 'highlight', 'hint', 'histor', 'histori', 'hit', 'hold', 'holder', 'home', 'hook', 'hope',
                    'host', 'hostnam', 'hour', 'hous', 'howev', 'hr', 'href', 'html', 'http', 'https', 'hub', 'huck', 'human', 'iam', 'id', 'idea',
                    'idempot', 'ident', 'identifi', 'idl', 'ig', 'ignor', 'ii', 'imag', 'immedi', 'immut', 'impact', 'implement', 'impli', 'implicit',
                    'import', 'improv', 'inact', 'inbox', 'includ', 'incompat', 'incomplet', 'incorrect', 'increas', 'increment', 'indent',
                    'independ', 'index', 'indic', 'individu', 'infer', 'info', 'inform', 'infra', 'infrastructur', 'ingress', 'inherit', 'init',
                    'initi', 'inject', 'inlin', 'input', 'insensit', 'insert', 'insid', 'inspect', 'instal', 'instanc', 'instancerol', 'instant',
                    'instead', 'instruct', 'instrument', 'int', 'intak', 'integ', 'integr', 'intend', 'intent', 'interact', 'interest', 'interfac',
                    'intermedi', 'intern', 'internetgateway', 'interpret', 'interrupt', 'interv', 'introduc', 'introduct', 'invalid', 'invent',
                    'inventori', 'invoc', 'invok', 'involv', 'io', 'ip', 'isn', 'isol', 'issu', 'issuer', 'item', 'iter', 'iv', 'ivan', 'iz', 'java',
                    'jetstream', 'jj', 'job', 'joe', 'join', 'journal', 'jq', 'json', 'judg', 'jwt', 'keep', 'kept', 'kernel', 'key', 'keyword',
                    'kill', 'kind', 'kms', 'knew', 'know', 'knowledg', 'known', 'kubectl', 'kubernet', 'label', 'lack', 'land', 'lane', 'languag',
                    'laps', 'larg', 'larger', 'largest', 'last', 'late', 'latenc', 'later', 'latest', 'latin', 'launch', 'launcher', 'lay', 'layer',
                    'layout', 'lead', 'leader', 'leak', 'learn', 'leas', 'least', 'leav', 'left', 'legaci', 'legal', 'legion', 'len', 'length',
                    'less', 'let', 'letter', 'level', 'librari', 'licens', 'lie', 'life', 'lifecycl', 'lifetim', 'light', 'like', 'limit', 'line',
                    'link', 'lint', 'linux', 'list', 'listen', 'liter', 'littl', 'live', 'll', 'load', 'loader', 'local', 'localhost', 'locat',
                    'lock', 'log', 'logger', 'logic', 'login', 'long', 'longer', 'look', 'lookup', 'loop', 'loopback', 'lose', 'loss', 'lost', 'love',
                    'low', 'lower', 'lowercas', 'ls', 'machin', 'maco', 'made', 'mail', 'main', 'maintain', 'mainten', 'major', 'make', 'malform',
                    'man', 'manag', 'mani', 'manifest', 'manner', 'manual', 'manuscript', 'map', 'march', 'mark', 'markdown', 'marker', 'marshal',
                    'master', 'match', 'materi', 'matter', 'max', 'maximum', 'may', 'mayb', 'mb', 'mcp', 'mean', 'meant', 'meanwhil', 'measur',
                    'mechan', 'media', 'medium', 'meet', 'member', 'memori', 'men', 'mention', 'mere', 'merg', 'messag', 'met', 'metadata', 'method',
                    'metric', 'mib', 'microvm', 'mid', 'middl', 'middlewar', 'might', 'migrat', 'millisecond', 'min', 'mind', 'minim', 'minimum',
                    'minor', 'mint', 'minut', 'mirror', 'mise', 'mismatch', 'miss', 'mit', 'mix', 'mock', 'mod', 'mode', 'model', 'modif', 'modifi',
                    'modul', 'moment', 'monitor', 'morn', 'most', 'mount', 'move', 'ms', 'msg', 'much', 'multi', 'multipl', 'must', 'mutat', 'name',
                    'namespac', 'narrow', 'nat', 'natgateway', 'nation', 'nativ', 'natur', 'near', 'necessari', 'need', 'negat', 'neither', 'nest',
                    'net', 'network', 'never', 'new', 'newer', 'newest', 'newli', 'newlin', 'next', 'night', 'nil', 'nine', 'nobodi', 'node', 'non',
                    'none', 'nonempti', 'normal', 'note', 'noth', 'notic', 'notif', 'null', 'number', 'numer', 'oauth', 'object', 'observ', 'obtain',
                    'occur', 'off', 'offer', 'offici', 'offset', 'often', 'oh', 'oidc', 'ok', 'old', 'older', 'oldest', 'omit', 'omp', 'one', 'onto',
                    'op', 'opaqu', 'open', 'openai', 'openapi', 'openspec', 'opentelemetri', 'oper', 'opt', 'optim', 'option', 'orchestr', 'order',
                    'ordinari', 'org', 'organ', 'origin', 'os', 'otel', 'other', 'otherwis', 'outag', 'outbound', 'outbox', 'outcom', 'outer',
                    'output', 'outsid', 'overflow', 'overlap', 'overlay', 'overrid', 'overview', 'overwrit', 'owe', 'own', 'owner', 'ownership',
                    'pack', 'packag', 'page', 'pagin', 'pair', 'pane', 'panic', 'paper', 'paragraph', 'parallel', 'param', 'paramet', 'parent',
                    'pariti', 'park', 'pars', 'parser', 'part', 'parti', 'partial', 'particip', 'particular', 'partit', 'pass', 'password', 'past',
                    'patch', 'path', 'pattern', 'paus', 'payload', 'peer', 'pend', 'peopl', 'per', 'perfect', 'perform', 'perhap', 'period', 'perman',
                    'permiss', 'permit', 'persist', 'person', 'pg', 'phase', 'photograph', 'physic', 'pi', 'pick', 'pid', 'piec', 'pin', 'pipe',
                    'pipelin', 'pkga', 'place', 'placehold', 'placement', 'plain', 'plan', 'plane', 'platform', 'play', 'pleas', 'plugin', 'plus',
                    'pod', 'point', 'pointer', 'polici', 'poll', 'pool', 'poor', 'popul', 'port', 'posit', 'possibl', 'post', 'postgr', 'postgresql',
                    'potenti', 'power', 'pr', 'practic', 'pre', 'preced', 'precis', 'prefer', 'prefix', 'preflight', 'prepar', 'prerequisit',
                    'presenc', 'present', 'preserv', 'press', 'pretti', 'prevent', 'preview', 'previous', 'primari', 'princip', 'print', 'prior',
                    'prioriti', 'privaci', 'privat', 'privileg', 'probabl', 'probe', 'problem', 'proceed', 'process', 'processor', 'produc',
                    'product', 'profil', 'program', 'programmat', 'progress', 'project', 'prometheus', 'promis', 'promot', 'prompt', 'proof',
                    'propag', 'proper', 'properti', 'propos', 'protect', 'proto', 'protobuf', 'protocol', 'prova', 'prove', 'proven', 'provid',
                    'providermetadata', 'provideropt', 'providerwir', 'provis', 'proxi', 'prs', 'ps', 'public', 'publish', 'pull', 'pulumi', 'pure',
                    'purpos', 'push', 'put', 'python', 'qualiti', 'queri', 'question', 'queu', 'queue', 'quick', 'quiet', 'quit', 'quot', 'race',
                    'rais', 'ran', 'random', 'randomsuffix', 'rang', 'rank', 'rate', 'rather', 'raw', 'ray', 're', 'reach', 'reachabl', 'read',
                    'readabl', 'reader', 'readi', 'readm', 'real', 'realli', 'reason', 'rebuild', 'receipt', 'receiv', 'recent', 'recipi', 'recogn',
                    'recommend', 'reconcil', 'reconnect', 'record', 'recov', 'recoveri', 'recreat', 'recurs', 'red', 'redact', 'redi', 'redirect',
                    'reduc', 'ref', 'refactor', 'refer', 'referenc', 'reflect', 'refresh', 'refus', 'regard', 'regardless', 'regener', 'region',
                    'regist', 'registr', 'registri', 'regress', 'regular', 'reject', 'relat', 'relaunch', 'relay', 'releas', 'relev', 'reli',
                    'reload', 'remain', 'rememb', 'remot', 'remov', 'renam', 'render', 'renew', 'reopen', 'repair', 'repeat', 'replac', 'replay',
                    'repli', 'replic', 'replica', 'repo', 'report', 'repositori', 'repres', 'represent', 'reproduc', 'request', 'requir', 'resa',
                    'resb', 'resc', 'reserv', 'reset', 'resolut', 'resolv', 'resourc', 'respect', 'respond', 'respons', 'rest', 'restart', 'restor',
                    'restrict', 'result', 'resum', 'retain', 'retent', 'retir', 'retri', 'retriev', 'retryabl', 'return', 'reus', 'reusabl', 'revers',
                    'revert', 'review', 'revis', 'revok', 'rewrit', 'rfc', 'rig', 'right', 'rise', 'risk', 'rm', 'ro', 'role', 'rolepolicyattach',
                    'roll', 'rollback', 'rollout', 'room', 'root', 'rotat', 'round', 'rout', 'router', 'routet', 'routetableassoci', 'row', 'rpc',
                    'rule', 'run', 'runner', 'runtim', 'safe', 'safeti', 'sagemak', 'said', 'sampl', 'sandbox', 'sanit', 'sat', 'satisfi', 'save',
                    'saw', 'say', 'scalar', 'scale', 'scan', 'scenario', 'schedul', 'schema', 'scheme', 'school', 'scope', 'scratch', 'scribe',
                    'script', 'sdk', 'search', 'second', 'secondari', 'secret', 'section', 'secur', 'securitygroup', 'securitygrouprul', 'see',
                    'seed', 'seem', 'seen', 'segment', 'select', 'selector', 'self', 'semant', 'send', 'sender', 'sens', 'sensit', 'sent', 'sentenc',
                    'sentinel', 'separ', 'sequenc', 'seri', 'serial', 'serv', 'server', 'servic', 'serviceaccount', 'servicerol', 'session', 'set',
                    'settl', 'settlement', 'setup', 'seven', 'sever', 'sg', 'sh', 'sha', 'shall', 'shape', 'share', 'shell', 'shim', 'ship', 'short',
                    'shorter', 'show', 'shown', 'shut', 'shutdown', 'side', 'sign', 'signal', 'signatur', 'signific', 'silenc', 'silent', 'similar',
                    'simpl', 'simpli', 'simplifi', 'sinc', 'singl', 'sit', 'site', 'situat', 'six', 'size', 'skill', 'skip', 'slack', 'sleep',
                    'slice', 'slot', 'slow', 'small', 'smaller', 'smithi', 'smoke', 'snapshot', 'socket', 'soft', 'softwar', 'solut', 'someon',
                    'someth', 'sometim', 'son', 'soon', 'sort', 'sound', 'sourc', 'space', 'span', 'speak', 'spec', 'special', 'specif', 'specifi',
                    'speed', 'spell', 'spend', 'spirit', 'split', 'spread', 'sql', 'sse', 'st', 'stabil', 'stabl', 'stack', 'stage', 'stale', 'stall',
                    'stamp', 'stand', 'standalon', 'standard', 'star', 'start', 'startup', 'stat', 'state', 'statement', 'static', 'status', 'stay',
                    'stderr', 'stdin', 'stdout', 'step', 'still', 'stood', 'stop', 'storag', 'store', 'straight', 'strategi', 'stream', 'streamtext',
                    'strict', 'string', 'strip', 'strong', 'struct', 'structur', 'stub', 'style', 'sub', 'subag', 'subject', 'submit', 'subnet',
                    'subscrib', 'subscript', 'subsequ', 'subset', 'substitut', 'substrat', 'succeed', 'success', 'suffici', 'suffix', 'suggest',
                    'suit', 'sum', 'summari', 'sun', 'supersed', 'suppli', 'support', 'suppos', 'suppress', 'sure', 'surfac', 'surviv', 'suspend',
                    'sv', 'swap', 'swarm', 'sweep', 'switch', 'symbol', 'sync', 'synchron', 'syntax', 'synthet', 'system', 'tab', 'tabl', 'tag',
                    'tail', 'take', 'taken', 'talk', 'tar', 'target', 'task', 'tcp', 'team', 'teardown', 'telemetri', 'tell', 'templat', 'temporari',
                    'ten', 'tenant', 'term', 'termin', 'test', 'testcontain', 'tester', 'text', 'thank', 'therefor', 'thing', 'think', 'third',
                    'though', 'thought', 'thread', 'three', 'threshold', 'throw', 'thus', 'tick', 'tie', 'tier', 'till', 'time', 'timeout', 'timer',
                    'timestamp', 'tip', 'titl', 'tls', 'tmpdir', 'tmux', 'today', 'todo', 'togeth', 'token', 'told', 'tom', 'took', 'tool',
                    'toolchain', 'top', 'topic', 'topolog', 'total', 'touch', 'toward', 'town', 'trace', 'track', 'trade', 'traffic', 'trail',
                    'transact', 'transcript', 'transfer', 'transform', 'transit', 'translat', 'transport', 'treat', 'tree', 'tri', 'trigger', 'trim',
                    'trip', 'troubl', 'true', 'truncat', 'trust', 'truth', 'ts', 'tti', 'tupl', 'turn', 'twice', 'two', 'typa', 'typb', 'type',
                    'typescript', 'typic', 'ubuntu', 'ui', 'uid', 'unabl', 'unari', 'unavail', 'unbound', 'unchang', 'undefin', 'under', 'underlin',
                    'understand', 'unexpect', 'unicod', 'unifi', 'union', 'uniqu', 'unit', 'univers', 'unix', 'unknown', 'unless', 'unlik', 'unmarsh',
                    'unread', 'unrel', 'unsaf', 'unset', 'unsupport', 'unus', 'updat', 'upgrad', 'upload', 'upon', 'upper', 'upstream', 'uri', 'url',
                    'urn', 'us', 'usabl', 'usag', 'use', 'user', 'usernam', 'usual', 'utc', 'utf', 'util', 'valid', 'valu', 'var', 'vari', 'variabl',
                    'variad', 'variant', 'various', 've', 'vector', 'vendor', 'verbos', 'vercel', 'verdict', 'verif', 'verifi', 'version', 'vet',
                    'via', 'video', 'view', 'violat', 'virtual', 'visibl', 'visit', 'vm', 'voic', 'volum', 'vpc', 'vs', 'vulner', 'wait', 'wake',
                    'walk', 'wall', 'want', 'warm', 'warn', 'watch', 'water', 'way', 'web', 'webhook', 'websocket', 'week', 'weight', 'welcom',
                    'well', 'went', 'west', 'whatev', 'whenev', 'wherev', 'whether', 'whichev', 'white', 'whitespac', 'whoever', 'whole', 'whose',
                    'wide', 'width', 'win', 'window', 'wire', 'wish', 'wit', 'within', 'without', 'won', 'wonder', 'word', 'work', 'worker',
                    'workflow', 'workload', 'workspac', 'world', 'would', 'wrap', 'wrapper', 'write', 'writer', 'written', 'wrong', 'wrote', 'yaml',
                    'year', 'yes', 'yet', 'yield', 'za', 'zagreb', 'zero', 'zone')) words_at) pairs_at
   where next >> 32 = (place >> 32) + 1
$asked$;
begin
    if here is distinct from asked then
        raise exception using message = 'the function public.search_word_pairs stands here with another text than in 20270101200500_f.up.sql, so the index is not built',
            detail = 'here: ' || here || E'\nasked for: ' || asked;
    end if;
    here := regexp_replace(pg_get_indexdef(to_regclass('public.search_items_word_pairs')), '^.*? USING ', 'USING ');
    asked := regexp_replace(pg_get_indexdef('pg_temp.word_pairs_asked_index'::regclass), '^.*? USING ', 'USING ');
    if here <> asked then
        raise exception using message = 'the index search_items_word_pairs stands here with another definition than in 20270101200501_i.up.sql',
            detail = 'here: ' || here || E'\nasked for: ' || asked;
    end if;
end $check$;
drop table pg_temp.word_pairs_asked;
\endif
select to_regproc('public.search_word_pairs') is not null and to_regclass('public.search_items_word_pairs') is null
    and exists (select from public.index_build_declarations where schema = 'public' and index_name = 'search_items_word_pairs') as owed \gset
\if :owed
set synchronize_seqscans = off;
set maintenance_work_mem = '8GB';
set max_parallel_maintenance_workers = 7;
create index concurrently if not exists search_items_word_pairs
  on public.search_items using gin (project_key, kind, public.search_word_pairs(search))
  with (fastupdate = off) where (kind || '') is not null;
alter index public.search_items_word_pairs alter column 3 set statistics 0;
\else
\echo no search_items_word_pairs is owed on this copy, so none is built
\endif
`
	at := db.Pool.Config().ConnConfig
	env := append(os.Environ(), "PGHOST="+at.Host, fmt.Sprintf("PGPORT=%d", at.Port), "PGUSER="+at.User, "PGPASSWORD="+at.Password, "PGDATABASE="+at.Database)
	run := func(state, want string, fails bool) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "pairs.sql")
		if err := os.WriteFile(file, []byte(made), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("psql", "-X", "-v", "ON_ERROR_STOP=1", "-At", "-f", file)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		var stands string
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select pg_get_indexdef(x.indexrelid) || ' valid ' || x.indisvalid || ' statistics ' || coalesce((select string_agg(attnum || ':' || attstattarget, ' ') from pg_attribute where attrelid = x.indexrelid and attstattarget is not null), 'none') from pg_index x where x.indexrelid = to_regclass('public.search_items_word_pairs')), 'none')`).Scan(&stands); err != nil {
			t.Fatal(err)
		}
		said := string(out)
		if len(said) > 1500 {
			said = said[:700] + " ... " + said[len(said)-700:]
		}
		t.Logf("TRY %s: %v; the index: %s\n%s", state, err, stands, said)
		if (err != nil) != fails || !strings.Contains(string(out), want) {
			t.Errorf("TRY %s: ended with %v, want failure %v and %q", state, err, fails, want)
		}
	}
	run("none stands", "ALTER INDEX", false)
	run("the same stands", "no search_items_word_pairs is owed on this copy", false)
	fillFixtureExec(t, db, `drop index public.search_items_word_pairs`)
	fillFixtureExec(t, db, `create index search_items_word_pairs on public.search_items using gin (project_key, kind, public.search_word_pairs(search)) with (fastupdate = off)`)
	run("the old form stands", "the index search_items_word_pairs stands here with another definition", true)
	fillFixtureExec(t, db, `drop index public.search_items_word_pairs`)
	fillFixtureExec(t, db, `create or replace function public.search_word_pairs(words tsvector) returns int4[] language sql immutable strict parallel safe as $$ select array[1] $$`)
	run("another function stands", "the function public.search_word_pairs stands here with another text", true)
}
