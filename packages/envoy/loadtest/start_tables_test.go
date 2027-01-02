//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	searchUnwrittenMade = `-- replaces: 20261230080000_search_items_unwritten.up.sql sha256:1af389aec8c233972fba23dc157218eba0856b0cb5f36d4164937b49ddf2d45a
		create table public.search_items_unwritten (kind text not null, id text not null, written xid8 not null, primary key (kind, id));
		create sequence public.search_items_moved;
`
	searchUnwrittenMoved = searchUnwrittenMade + `select nextval('public.search_items_moved');
`
	startTablesUnmadeSQL = `drop function if exists public.note_search_items_unwritten() cascade;
		drop sequence if exists public.search_items_moved;
		drop table if exists public.search_items_unwritten, public.document_scope_questions;
		delete from schema_migrations where version in (20261230080000, 20261231114028)`
	scopeQuestionsDDL = `create table public.document_scope_questions (artifact_id uuid primary key references public.artifacts (id) on delete cascade, version integer not null, questions jsonb not null)`
)

var startTablesAt = time.Date(2027, 1, 6, 12, 0, 0, 0, time.UTC)

type startTablesRig struct {
	t     *testing.T
	store *store.Store
	pool  *store.Pool
	dir   string
	dsn   string
	clk   *clocktest.Fake
}

func newStartTablesRig(t *testing.T, statements ...string) *startTablesRig {
	t.Helper()
	s := storetest.Open(t)
	pool := s.Pool
	r := &startTablesRig{t: t, store: s, pool: pool, dir: t.TempDir(), clk: clocktest.New(startTablesAt)}
	r.dsn = filepath.Join(r.dir, "dsn")
	if err := os.WriteFile(r.dsn, []byte(pool.Config().ConnString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.exec(startTablesUnmadeSQL)
	r.exec(statements...)
	return r
}

func newUnwrittenRig(t *testing.T, migration string, statements ...string) *startTablesRig {
	t.Helper()
	r := newStartTablesRig(t)
	files := fstest.MapFS{"20261230080000_search_items_unwritten.up.sql": {Data: []byte(migration)}}
	if ran, err := r.store.MigrateVersions(context.Background(), files, []int{searchUnwrittenMigration}); err != nil || len(ran) != 1 {
		t.Fatalf("the migration of search_items_unwritten ran as %v: %v", ran, err)
	}
	r.exec(statements...)
	return r
}

func (r *startTablesRig) exec(statements ...string) {
	r.t.Helper()
	for _, s := range statements {
		if _, err := r.pool.Exec(context.Background(), s); err != nil {
			r.t.Fatalf("%s: %v", s, err)
		}
	}
}

func (r *startTablesRig) run(clk clock.Clock, args ...string) error {
	return startTablesCommand(append([]string{"-dsn-file", r.dsn, "-out", filepath.Join(r.dir, startTablesFile)}, args...), clk)
}

func (r *startTablesRig) start(args ...string) <-chan error {
	ended := make(chan error, 1)
	go func() { ended <- r.run(r.clk, args...) }()
	return ended
}

func (r *startTablesRig) record() startTables {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, startTablesFile))
	if err != nil {
		r.t.Fatal(err)
	}
	var rec startTables
	if err := json.Unmarshal(b, &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func (r *startTablesRig) answer(variable string) string {
	r.t.Helper()
	statement, err := exec.Command("bash", "-c", `source cluster/cluster.sh && printf %s "${!1}"`, "bash", variable).Output()
	if err != nil || len(statement) == 0 {
		r.t.Fatalf("cluster.sh gives %s as %q (%v)", variable, statement, err)
	}
	var said string
	if err := r.pool.QueryRow(context.Background(), string(statement)).Scan(&said); err != nil {
		r.t.Fatalf("%s: %v", variable, err)
	}
	return said
}

func unwrittenRowsSQL(rows string) string {
	return `insert into search_items_unwritten (kind, id, written) select 'issue', 'NEW-' || n, pg_current_xact_id() from generate_series(1, ` + rows + `) n`
}

func TestStartTablesHoldUntilTheWorkerHasClearedAllButFiveHundredRows(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("501"))
	ended := r.start("-limit", "30m", "-worker-started-at", startTablesAt.Add(-30*time.Second).Format(time.RFC3339))
	r.clk.AwaitArmed(t, "the wait for the next count of 501 rows", 1)
	r.exec(`delete from search_items_unwritten where id = 'NEW-1'`)
	r.clk.Advance(startTablesPoll)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	u := r.record().Unwritten
	if !u.Table || u.FirstRows != 501 || u.Rows != 500 || u.ReachedAt == nil || !u.ReachedAt.Equal(startTablesAt.Add(startTablesPoll)) {
		t.Errorf("the record of a wait from 501 rows to 500 is %+v", u)
	}
	if u.SinceWorkerStartS == nil || *u.SinceWorkerStartS != 35 {
		t.Errorf("the time since the worker's start is %v, want 35 s: 30 before the command and one read's wait of 5", u.SinceWorkerStartS)
	}
}

func TestStartTablesLetALoadStartAtFiveHundredRowsWithoutAWait(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("500"))
	if err := r.run(r.clk, "-limit", "30m"); err != nil {
		t.Fatal(err)
	}
	if u := r.record().Unwritten; r.clk.Arms() != 0 || u.Rows != 500 || u.FirstRows != 500 || u.ReachedAt == nil || u.SinceWorkerStartS != nil {
		t.Errorf("500 rows took %d waits and left the record %+v, want no wait and the count", r.clk.Arms(), u)
	}
}

func TestStartTablesEndWithTheUnclearedTableNamedOncePastTheLimit(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("501"))
	r.clk.MoveAtEachArm(t)
	err := r.run(r.clk, "-limit", "12s")
	if !errors.Is(err, errSearchUnwritten) {
		t.Fatalf("501 rows past the limit ended with %v, want %v", err, errSearchUnwritten)
	}
	for _, want := range []string{"search_items_unwritten", "501", "12s", "500"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure %q names no %s", err, want)
		}
	}
	if u := r.record().Unwritten; !u.Table || u.Rows != 501 || u.ReachedAt != nil || u.LimitS != 12 {
		t.Errorf("the record past the limit is %+v, want its 501 rows, its limit and no time reached", u)
	}
	if now := r.clk.Now(); !now.Equal(startTablesAt.Add(12 * time.Second)) {
		t.Errorf("the wait ended at %s, want it at its limit", now)
	}
}

func TestStartTablesSayThatADatabaseHasNeitherTable(t *testing.T) {
	r := newStartTablesRig(t)
	if err := r.run(r.clk, "-limit", "30m", "-scope-questions"); err != nil {
		t.Fatal(err)
	}
	rec := r.record()
	if r.clk.Arms() != 0 || rec.Unwritten.Table || rec.ScopeQuestions == nil || rec.ScopeQuestions.Table || rec.ScopeQuestions.Unread != "" {
		t.Errorf("a database without the tables took %d waits and left %+v with %+v", r.clk.Arms(), rec.Unwritten, rec.ScopeQuestions)
	}
	lines := strings.Join(startTablesText(r.dir), "\n")
	if !strings.Contains(lines, "no search_items_unwritten") || !strings.Contains(lines, "no document_scope_questions") {
		t.Errorf("the report does not say that the tables are absent:\n%s", lines)
	}
}

func TestStartTablesCountButDoNotHoldAServerThatCannotClearTheTable(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("501"))
	if err := r.run(r.clk, "-no-wait", "the base's build has no such job"); err != nil {
		t.Fatal(err)
	}
	if u := r.record().Unwritten; r.clk.Arms() != 0 || u.Rows != 501 || u.NotWaited == "" || u.ReachedAt != nil {
		t.Errorf("-no-wait took %d waits and left %+v, want one count of 501 and its reason", r.clk.Arms(), u)
	}
}

func TestStartTablesRefuseADatabaseThatRanAnotherTextOfTheMigration(t *testing.T) {
	for name, text := range map[string]struct{ migration, says string }{
		"the first release's text": {searchUnwrittenMade, "v79.2.0 to v79.5.0"},
		"a text of no release":     {strings.Join(strings.SplitAfter(searchUnwrittenMoved, "\n")[1:], ""), "no release"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnwrittenRig(t, text.migration, unwrittenRowsSQL("501"))
			for _, mode := range [][]string{{"-before-worker"}, {"-limit", "30m"}} {
				if err := r.run(r.clk, mode...); !errors.Is(err, errUnwrittenText) || !strings.Contains(err.Error(), text.says) {
					t.Errorf("%v ended with %v, want %v that says %q", mode, err, errUnwrittenText, text.says)
				}
				if u := r.record().Unwritten; r.clk.Arms() != 0 || u.FirstRows != 501 || u.Rows != 501 {
					t.Errorf("%v waited %d times and left %+v, want the table's 501 rows in the record of a refusal", mode, r.clk.Arms(), u)
				}
			}
			if err := r.run(r.clk, "-no-wait", "the base's build has no such job"); err != nil {
				t.Errorf("it held a build that reads no such table: %v", err)
			}
		})
	}
}

func TestStartTablesRefuseAnotherServersRowsBeforeTheWorkerStarts(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("600"))
	before := filepath.Join(r.dir, "before.json")
	if err := startTablesCommand([]string{"-dsn-file", r.dsn, "-out", before, "-before-worker"}, r.clk); err != nil || r.clk.Arms() != 0 {
		t.Fatalf("600 rows that the worker can clear held its start: %d waits, %v", r.clk.Arms(), err)
	}
	r.exec(`insert into search_items_unwritten (kind, id, written) values ('issue', 'OLD-1', (pg_current_xact_id()::text::bigint + 1000000)::text::xid8)`)
	if err := r.run(r.clk, "-before-worker"); !errors.Is(err, errUnwrittenForeign) || !strings.Contains(err.Error(), "1 of its 601 rows") {
		t.Errorf("a row above every transaction of this server ended with %v, want %v with its count", err, errUnwrittenForeign)
	}
	r.exec(`delete from search_items_unwritten`)
	if err := r.run(r.clk, "-limit", "30m", "-worker-started-at", startTablesAt.Format(time.RFC3339), "-read-before-worker", before); err != nil {
		t.Fatal(err)
	}
	if u := r.record().Unwritten; u.RowsBeforeWorker == nil || *u.RowsBeforeWorker != 600 || u.Rows != 0 {
		t.Errorf("the record of the worker's start is %+v, want the 600 rows before it and none after", u)
	}
	if text := r.record().Unwritten.text(); !strings.Contains(text, "600") {
		t.Errorf("the report %q does not give the rows before the worker's start", text)
	}
}

const scopeDocumentsSQL = `with p as (insert into projects (key, name, next_number, default_assignee) values ('DOC', 'Documents', 1, 'alice'))
	insert into artifacts (id, project_key, slug, name, kind, created_by)
	select gen_random_uuid(), 'DOC', 'a' || n, 'a' || n, case when n = 4 then 'file' else 'doc' end, '{"kind":"user","id":"alice"}'::jsonb from generate_series(1, 4) n`

const scopeRowsSQL = `insert into document_scope_questions (artifact_id, version, questions) select id, 1, '{"b1": "a question"}' from artifacts where slug in ('a1', 'a2', 'a4')`

func TestStartTablesCountTheDocumentsWithoutTheirScopesQuestionsAndHoldNoRun(t *testing.T) {
	r := newStartTablesRig(t, scopeQuestionsDDL, scopeDocumentsSQL, scopeRowsSQL)
	if err := r.run(r.clk, "-limit", "30m", "-scope-questions"); err != nil {
		t.Fatalf("an incomplete fill held the run: %v", err)
	}
	if q := r.record().ScopeQuestions; q == nil || !q.Table || q.Documents != 3 || q.WithRow != 2 {
		t.Fatalf("2 of 3 documents with a row, and one file with one, read as %+v", q)
	}
	if lines := strings.Join(startTablesText(r.dir), "\n"); !strings.Contains(lines, "2 of 3") {
		t.Errorf("the report does not give the incomplete fill:\n%s", lines)
	}
	r.exec(`insert into document_scope_questions (artifact_id, version, questions) select id, 1, '{}' from artifacts where slug = 'a3'`)
	if err := r.run(r.clk, "-limit", "30m", "-scope-questions"); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Join(startTablesText(r.dir), "\n"); strings.Contains(lines, "of 3 documents") || !strings.Contains(lines, "3 documents has a row") {
		t.Errorf("the report does not give the whole fill:\n%s", lines)
	}
}

func TestStartTablesCarryTheWorkersStartIntoTheRunsRecord(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("20"))
	before := filepath.Join(r.dir, "worker.json")
	if err := startTablesCommand([]string{"-dsn-file", r.dsn, "-out", before, "-limit", "30m", "-worker-started-at", startTablesAt.Add(-41 * time.Second).Format(time.RFC3339)}, r.clk); err != nil {
		t.Fatal(err)
	}
	r.exec(`delete from search_items_unwritten where id <> 'NEW-1'`)
	if err := r.run(r.clk, "-limit", "30m", "-worker-start", before); err != nil {
		t.Fatal(err)
	}
	rec := r.record()
	if w := rec.WorkerStart; w == nil || w.Rows != 20 || w.SinceWorkerStartS == nil || *w.SinceWorkerStartS != 41 || rec.Unwritten.Rows != 1 {
		t.Errorf("the run's record holds %+v of the worker's start and %+v before the load", rec.WorkerStart, rec.Unwritten)
	}
	if lines := strings.Join(startTablesText(r.dir), "\n"); !strings.Contains(lines, "41 s") {
		t.Errorf("the report does not give the time since the worker's start:\n%s", lines)
	}
}

func TestARunsRecordNamesTheSettingsThatItsServersAndItsDatabaseHold(t *testing.T) {
	r := newStartTablesRig(t)
	var threshold string
	if err := r.pool.QueryRow(t.Context(), `select current_setting('pg_textsearch.memtable_pages_threshold')`).Scan(&threshold); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(r.dir, "server-settings.json")
	if err := os.WriteFile(settings, []byte(`{"deployments": [
		{"name": "dispatch", "settings": {"DISPATCH_SEARCH_INDEX_JOINS": "steps", "DISPATCH_SEARCH_PAGES_WARM_BYTES": "69793218560"}},
		{"name": "dispatch-worker", "settings": {"DISPATCH_SEARCH_INDEX_JOINS": "not set", "DISPATCH_SEARCH_PAGES_WARM_BYTES": "not set"}},
		{"name": "dispatch-wake", "settings": null}],
		"listener": {"name": "listener", "settings": {"ENVOY_GITHUB_CI_COPIES": "on"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.run(r.clk, "-limit", "30m", "-server-settings", settings); err != nil {
		t.Fatal(err)
	}
	if s := r.record().Settings; s == nil || len(s.Deployments) != 3 || s.Database["pg_textsearch.memtable_pages_threshold"] != threshold {
		t.Errorf("the run's record holds the settings %+v, want three Deployments and the %s that the database answers", s, threshold)
	}
	lines := strings.Join(startTablesText(r.dir), "\n")
	for _, want := range []string{
		"Deployment dispatch ran with DISPATCH_SEARCH_INDEX_JOINS: steps, DISPATCH_SEARCH_PAGES_WARM_BYTES: 69793218560",
		"Deployment dispatch-worker ran with DISPATCH_SEARCH_INDEX_JOINS: not set, DISPATCH_SEARCH_PAGES_WARM_BYTES: not set",
		"Deployment dispatch-wake ran with settings that were not read",
		"Deployment listener ran with ENVOY_GITHUB_CI_COPIES: on",
		"pg_textsearch.memtable_pages_threshold: " + threshold,
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("the report does not say %q:\n%s", want, lines)
		}
	}
}

func TestARunsRecordHoldsTheSecondsOfTheDecisionsStepAndItsRestartSaysSo(t *testing.T) {
	r := newStartTablesRig(t)
	if err := writeIndentedJSON(filepath.Join(r.dir, afterHourFile), afterHourRecord{BoundS: 1200, Before: afterHourCounts{At: startTablesAt}, Times: afterHourTimes{RestartS: new(150.0)}}); err != nil {
		t.Fatal(err)
	}
	step := filepath.Join(r.dir, "step.json")
	for _, runs := range []bool{true, false} {
		server := decisionsStepServer{Pod: "dispatch-worker-1", StartedAt: &startTablesAt, RunsStep: runs}
		if runs {
			server.FinishedAt = new(startTablesAt.Add(47500 * time.Millisecond))
		}
		if err := writeIndentedJSON(step, decisionsStep{LimitS: 1800, Servers: []decisionsStepServer{{Pod: "dispatch-api-1", StartedAt: &startTablesAt}, server}}); err != nil {
			t.Fatal(err)
		}
		if err := r.run(r.clk, "-limit", "30m", "-decisions-step", step); err != nil {
			t.Fatal(err)
		}
		if s := r.record().DecisionsStep; s == nil || len(s.Servers) != 2 || (s.Servers[1].SinceStartS != nil) != runs || (runs && *s.Servers[1].SinceStartS != 47.5) {
			t.Errorf("with a worker that runs the step %t, the run's record holds %+v", runs, s)
		}
		if lines := strings.Join(startTablesText(r.dir), "\n"); strings.Contains(lines, "dispatch-worker-1 47.5 s") != runs || strings.Contains(lines, "dispatch-api-1") {
			t.Errorf("with a worker that runs the step %t, the report's lines are:\n%s", runs, lines)
		}
		restarts := 0
		for _, line := range new(campaign).readingsAfterHourText(&campaignJob{Dir: r.dir, Kind: shapeKindFirst}) {
			if strings.Contains(line, decisionsStepRestart) {
				restarts++
				if !strings.HasPrefix(line, "item 2: before the restart ") {
					t.Errorf("the sentence on the restart stands in the line %q", line)
				}
			}
		}
		if (restarts == 1) != runs || restarts > 1 {
			t.Errorf("with a worker that runs the step %t, %d lines say what the restart's times hold", runs, restarts)
		}
	}
}

func TestARunsRecordHoldsTheReadOfSearchItemsBeforeTheLoadAndAfterEachRestart(t *testing.T) {
	r := newStartTablesRig(t)
	var out strings.Builder
	if err := printDatabaseStart(t.Context(), &out, r.dsn); err != nil {
		t.Fatal(err)
	}
	var started time.Time
	if err := r.pool.QueryRow(t.Context(), `select pg_postmaster_start_time()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	if said, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(out.String())); err != nil || !said.Equal(started) {
		t.Fatalf("the database's start was printed as %q (%v), want %s", out.String(), err, started)
	}
	step := filepath.Join(r.dir, "step.json")
	if err := writeIndentedJSON(step, searchRead{Expected: true, LimitS: 1200, DatabaseStartedAt: &startTablesAt, ReadAt: new(startTablesAt.Add(312 * time.Second)), Pod: "dispatch-worker-1",
		Said: `time=2027-01-06T12:05:12Z level=INFO msg="dispatch: read the pages" relations=2 bytes=7340032 seconds=288.4 unread=search_items_bm25`}); err != nil {
		t.Fatal(err)
	}
	if err := r.run(r.clk, "-limit", "30m", "-search-read", step); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]*time.Time{"restart": new(startTablesAt.Add(288 * time.Second)), "restart-2": nil} {
		if err := writeIndentedJSON(filepath.Join(r.dir, "prewarm-"+name+".json"), map[string]any{
			"search_read":      searchRead{Expected: true, DatabaseStartedAt: &startTablesAt, ReadAt: read},
			"searches_by_read": json.RawMessage(`{"limit_s":15,"until_read":{"count":340,"over_limit":12},"after_read":{"count":2900,"over_limit":3}}`),
		}); err != nil {
			t.Fatal(err)
		}
	}
	lines := startTablesText(r.dir)
	for _, want := range [][2]string{{"before the load ", "312 s after the database's start"}, {"before the load ", "bytes=7340032 relations=2 seconds=288.4 unread=search_items_bm25"}, {"after the restart of prewarm-restart ", "12 of the 340 searches that ended until then took over 15 s, and 3 of the 2900 after it"}, {"after the restart of prewarm-restart ", "288 s after the database's start"}, {"after the restart of prewarm-restart-2 ", "no server"}} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, want[0]) && strings.Contains(l, want[1]) }) {
			t.Errorf("no line begins %q and holds %q:\n%s", want[0], want[1], strings.Join(lines, "\n"))
		}
	}
}

type checkedSearchRead struct {
	Bytes         int64  `json:"bytes"`
	ExpectedBytes int64  `json:"expected_bytes"`
	LeftOut       string `json:"left_out"`
	Refused       string `json:"refused"`
}

func newSearchReadRig(t *testing.T) (r *startTablesRig, whole, longTexts int64) {
	t.Helper()
	r = newStartTablesRig(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, default_assignee) values ('LNG', 'Long texts', 'alice')`,
		`insert into search_items (kind, id, project_key, author, written_at, node_kind, node_id, name, text, search)
			select 'message', 'LONG-' || n, 'LNG', '{}', now(), 'message', 'LONG-' || n, '', (select string_agg(md5(n::text || i), '') from generate_series(1, 2000) i), ''
			from generate_series(1, 20) n`)
	if err := r.pool.QueryRow(t.Context(), `select pg_relation_size(c.oid) + pg_relation_size('search_items_search') + pg_relation_size(c.reltoastrelid)
		+ (select pg_relation_size(indexrelid) from pg_index where indrelid = c.reltoastrelid), pg_relation_size(c.reltoastrelid)
		from pg_class c where c.oid = 'search_items'::regclass`).Scan(&whole, &longTexts); err != nil {
		t.Fatal(err)
	}
	return r, whole, longTexts
}

func (r *startTablesRig) checkSearchRead(file, fields string) checkedSearchRead {
	r.t.Helper()
	said := startTablesAt.Add(time.Minute)
	if err := writeIndentedJSON(file, searchRead{Expected: true, DatabaseStartedAt: &startTablesAt, ReadAt: &said, Pod: "dispatch-worker-1",
		Said: `time=2027-01-06T12:01:00Z level=INFO msg="dispatch: read the pages" ` + fields}); err != nil {
		r.t.Fatal(err)
	}
	if err := startTablesCommand([]string{"-dsn-file", r.dsn, "-search-read-check", file, "-out", file}, r.clk); err != nil {
		r.t.Fatal(err)
	}
	checked, _, err := readStepFile[checkedSearchRead](file, "read of search_items", "its check's output", false)
	if err != nil {
		r.t.Fatal(err)
	}
	return checked
}

func TestAReadOfSearchItemsWithTooFewBytesDoesNotCount(t *testing.T) {
	r, whole, longTexts := newSearchReadRig(t)
	file := filepath.Join(r.dir, "read.json")
	short := fmt.Sprintf("bytes=%d", whole-longTexts)
	got := r.checkSearchRead(file, short)
	if !strings.Contains(got.Refused, strconv.FormatInt(whole-longTexts, 10)) || !strings.Contains(got.Refused, strconv.FormatInt(whole, 10)) || got.Bytes != whole-longTexts || got.ExpectedBytes != whole || got.LeftOut != "" {
		t.Errorf("a read without the long texts, %d of %d bytes, on a machine with room for them gives %+v", whole-longTexts, whole, got)
	}
	if got := r.checkSearchRead(file, fmt.Sprintf("bytes=%d", whole)); got.Refused != "" || got.LeftOut != "" {
		t.Errorf("a read of all %d bytes gives %+v", whole, got)
	}
	if got := r.checkSearchRead(file, short+" complete=true"); got.Refused != "" {
		t.Errorf("a read that the server calls complete is judged by its bytes: %+v", got)
	}
	const late = `complete=false left_out="long texts: 8192 of 24576 bytes, out of time; long texts: 16384 of 24576 bytes, no room in memory"`
	if got := r.checkSearchRead(file, fmt.Sprintf("bytes=%d %s", whole, late)); !strings.Contains(got.Refused, late) {
		t.Errorf("a read that ran out of time is not refused with the line's own text: %+v", got)
	}
}

func TestAReadOfSearchItemsMayLeaveOutWhatTheMachineHasNoRoomFor(t *testing.T) {
	r, whole, longTexts := newSearchReadRig(t)
	r.exec(fmt.Sprintf(`do $$ begin execute format('alter database %%I set effective_cache_size = %%L', current_database(), '%dkB'); end $$`, (whole-longTexts)/1024))
	file := filepath.Join(r.dir, "read.json")
	const left = "long texts: 16384 of 24576 bytes, no room in memory; index by words: 8192 of 8192 bytes, no room in memory"
	if got := r.checkSearchRead(file, fmt.Sprintf("bytes=8192 complete=false left_out=%q", left)); got.Refused != "" || got.LeftOut != left {
		t.Errorf("a read that left out only what has no room in memory gives %+v", got)
	}
	if got := r.checkSearchRead(file, fmt.Sprintf("bytes=%d", whole-longTexts)); got.Refused != "" || got.ExpectedBytes != whole-longTexts || got.LeftOut != "long texts" {
		t.Errorf("with room for all but the long texts, a read without them gives %+v", got)
	}
	if err := r.run(r.clk, "-limit", "30m", "-search-read", file); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Join(startTablesText(r.dir), "\n"); !strings.Contains(lines, "not read whole: long texts") {
		t.Errorf("the report does not say what the read left out:\n%s", lines)
	}
}

func TestStartTablesRefuseAWaitWithoutALimit(t *testing.T) {
	for _, args := range [][]string{{}, {"-limit", "30m", "-no-wait", "why"}, {"-limit", "30m", "-before-worker"}, {"-before-worker", "-no-wait", "why"}, {"-limit", "30m", "-read-before-worker", "absent.json"}, {"-limit", "-1s"}, {"-limit", "30m", "-worker-started-at", "noon"}, {"-limit", "30m", "-worker-start", "absent.json"}, {"-limit", "30m", "-decisions-step", "absent.json"}, {"-limit", "30m", "more"}} {
		dir := t.TempDir()
		if err := startTablesCommand(append([]string{"-dsn-file", "absent", "-out", filepath.Join(dir, startTablesFile)}, args...), clock.Real()); err == nil || strings.Contains(err.Error(), "-dsn-file") {
			t.Errorf("%v ended with %v, want a refusal of these arguments", args, err)
		}
	}
}

func TestPrepareReadsAFinishedCopysTablesByItsScriptsStatements(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, scopeQuestionsDDL, scopeDocumentsSQL, scopeRowsSQL)
	if said := r.answer("PREPARE_UNWRITTEN_SQL"); said != "ready" {
		t.Errorf("a copy with an empty search_items_unwritten reads %q, want ready", said)
	}
	r.exec(unwrittenRowsSQL("3"))
	if said := r.answer("PREPARE_UNWRITTEN_SQL"); !strings.HasPrefix(said, "pending:") || !strings.Contains(said, " 3 rows") {
		t.Errorf("a copy with 3 rows in search_items_unwritten reads %q, want it pending with the count", said)
	}
	if said := r.answer("PREPARE_SCOPE_COUNTS_SQL"); said != "3 3 2" {
		t.Errorf("3 rows, one of them a file's, for 3 documents read %q, want the rows, the documents and the 2 documents with one", said)
	}
}

const longSearchItemSQL = `insert into search_items (kind, id, project_key, author, written_at, node_kind, node_id, name, text, search)
	select 'message', 'LONG', 'KWL', '{}', now(), 'message', 'LONG', '', repeat('kiwi ', 1000), to_tsvector('simple', 'kiwi')`

func newKeywordListRig(t *testing.T) *startTablesRig {
	t.Helper()
	r := newUnwrittenRig(t, searchUnwrittenMoved, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, default_assignee) values ('KWL', 'Keyword list', 'alice')`, longSearchItemSQL)
	if _, err := r.store.BuildSearchIndexes(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStartTablesRefuseTheOneListUntilItsStoredWordsAreFilled(t *testing.T) {
	r := newKeywordListRig(t)
	r.exec(`update search_items_bm25_terms_fill set done = false`)
	if err := r.run(r.clk, "-limit", "30m"); !errors.Is(err, errKeywordListLacks) || !strings.Contains(err.Error(), "search_items_bm25_terms_fill") || strings.Contains(err.Error(), "every kind") {
		t.Errorf("an unfinished fill of the stored words ended with %v, want %v naming it alone", err, errKeywordListLacks)
	}
	r.exec(`update search_items_bm25_terms_fill set done = true`)
	if err := r.run(r.clk, "-limit", "30m"); err != nil {
		t.Errorf("a database with its stored words and its index ended with %v", err)
	}
}

func TestStartTablesRefuseTheOneListWithoutTheIndexOverEveryKind(t *testing.T) {
	r := newKeywordListRig(t)
	r.exec(`drop index search_items_bm25`)
	if err := r.run(r.clk, "-limit", "30m"); !errors.Is(err, errKeywordListLacks) || !strings.Contains(err.Error(), "search_items_bm25, the index over every kind") || strings.Contains(err.Error(), "_fill") {
		t.Errorf("a database without search_items_bm25 ended with %v, want %v naming it alone", err, errKeywordListLacks)
	}
}

func TestPrepareCountsAFinishedCopysLongTextsWithoutStoredWords(t *testing.T) {
	r := newKeywordListRig(t)
	if said := r.answer("PREPARE_STORED_WORDS_SQL"); said != "ready" {
		t.Errorf("a copy whose long text has its stored words reads %q, want ready", said)
	}
	r.exec(`delete from search_items_bm25_terms`)
	if said := r.answer("PREPARE_STORED_WORDS_SQL"); !strings.HasPrefix(said, "pending:1 rows") {
		t.Errorf("a copy whose long text lacks its stored words reads %q, want it pending with the count", said)
	}
}
