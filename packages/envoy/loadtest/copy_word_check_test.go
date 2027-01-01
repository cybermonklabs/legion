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

// TestTheFillRefusesARowOfAProjectThatIsNotPublic fills one copy with its project on the list and one without.
func TestTheFillRefusesARowOfAProjectThatIsNotPublic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fill := func(key string) (*store.Store, string, error) {
		t.Helper()
		db, out := openWordCheckFixture(t), t.TempDir()
		list := filepath.Join(out, "public-projects.json")
		// The fill of a large copy begins more than a day after the list was read.
		raw := fmt.Sprintf(`{"read_at": %q, "public_projects": [%q]}`, time.Now().Add(-30*time.Hour).UTC().Format(time.RFC3339), key)
		if err := os.WriteFile(list, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		return db, out, runCopySearchFill(ctx, db, copyOptions{CopyID: "fixture", PublicProjects: list}, out)
	}
	db, out, err := fill("FILL")
	if err != nil {
		t.Fatalf("the fill of a copy whose project is public: %v", err)
	}
	var rows, without int64
	if err := db.Pool.QueryRow(ctx, `select count(project_key), count(*) - count(project_key) from public.search_items`).Scan(&rows, &without); err != nil || rows == 0 {
		t.Fatalf("the filled copy holds %d rows with a project, %v; want some", rows, err)
	}
	var record copySearchFillRecord
	if raw, err := os.ReadFile(filepath.Join(out, "copy-fills.json")); err != nil || json.Unmarshal(raw, &record) != nil || record.Projects == nil || *record.Projects != (copySearchProjects{Without: without}) {
		t.Errorf("copy-fills.json counts the rows by project as %+v, %v; want none outside and %d without one", record.Projects, err, without)
	}
	if got, err := countCopySearchProjects(ctx, db.Pool, []string{"ELSE"}, []string{"FILL"}); err != nil || got != (copySearchProjects{Replaced: rows, Without: without}) {
		t.Errorf("a project under a key that the scrub made up is counted as %+v, %v; want its %d rows apart", got, err, rows)
	}
	_, out, err = fill("ELSE")
	if want := fmt.Sprintf("rows of search_items whose project is not public in production: %d;", rows); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "FILL") {
		t.Errorf("the fill of a copy whose project is not on the list ended with %v, want %q and no key", err, want)
	}
	if _, err := os.Stat(filepath.Join(out, "copy-fills.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused fill left a copy-fills.json: %v", err)
	}
}
