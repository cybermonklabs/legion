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
		if err := tx.QueryRow(ctx, `select count(*) from (select 1 from public.search_items order by (text || '') <@> to_bm25query('fixture', 'public.search_items_bm25') limit 5) s`).Scan(&n); err != nil {
			t.Fatalf("TRY the reader: %v", err)
		}
		t.Logf("TRY the reader got %d rows through the old index", n)
	}
	reader, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := reader.Exec(ctx, `set local enable_seqscan = off; set local enable_sort = off`); err != nil {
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
