package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runStartsFirst    = "00000000-0000-0000-0000-00000000000a"
	runStartsPlan     = "00000000-0000-0000-0000-00000000000b"
	runStartsTaskless = "00000000-0000-0000-0000-00000000000c"
	runStartsBroken   = "00000000-0000-0000-0000-00000000000d"
	runStartsLate     = "00000000-0000-0000-0000-00000000000e"

	runStartsTask      = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	runStartsMalformed = ":::unknown\nHistorical content.\n:::\n"
	runStartsOne       = `{"review": 1}`

	runStartsWalkPage      = "text_selection"
	runStartsPlanPage      = "strpos(markdown, $3)"
	runStartsValueWrite    = "insert into public.artifact_version_forms (version_id, task_run_starts)"
	runStartsDocumentWrite = "insert into public.task_run_starts_fill_documents"
)

func seedRunStarts(t *testing.T, db *store.Store) {
	t.Helper()
	seedRunStartsDocument(t, db, runStartsFirst, 3, runStartsTask, nil)
	seedRunStartsDocument(t, db, runStartsPlan, 300, runStartsTask, nil)
	seedRunStartsDocument(t, db, runStartsTaskless, 2, "No tasks.", map[int]string{1: "A draft."})
	seedRunStartsDocument(t, db, runStartsBroken, 3, runStartsTask, map[int]string{2: runStartsMalformed})
}

func seedRunStartsDocument(t *testing.T, db *store.Store, artifactID string, versions int, markdown string, except map[int]string) {
	t.Helper()
	if runStartsRead[int](t, db, `select count(*) from issues where key = 'RUN-1'`) == 0 {
		runStartsExec(t, db, `insert into projects (key, name, default_assignee) values ('RUN', 'RUN', 'alice@d.example')`)
		runStartsExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('RUN-1', 'RUN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'U')`)
	}
	runStartsExec(t, db, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'RUN-1', 'RUN', $1::text, $1::text || '.md', 'doc', false, '{"kind":"user","id":"alice"}')`, artifactID)
	numbers, texts := make([]int, 0, len(except)), make([]string, 0, len(except))
	for number, text := range except {
		numbers, texts = append(numbers, number), append(texts, text)
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown)
		select $1::uuid, n, coalesce(e.markdown, $3::text) from generate_series(1, $2::integer) n
		left join unnest($4::integer[], $5::text[]) as e (number, markdown) on e.number = n`,
		artifactID, versions, markdown, numbers, texts)
}

func sweptRunStarts(t *testing.T, db *store.Store, plans ...string) {
	t.Helper()
	runStartsExec(t, db, `insert into task_run_starts_fill_documents (artifact_id, plan) select unnest($1::uuid[]), true`, plans)
	runStartsExec(t, db, `update task_run_starts_fill set swept = true`)
}

func runStartsExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func runStartsRead[T any](t *testing.T, db *store.Store, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := db.Pool.QueryRow(testwait.Context(t), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func runStartsOf(t *testing.T, db *store.Store, artifactID string) string {
	t.Helper()
	return runStartsRead[string](t, db, `
		select jsonb_agg(f.task_run_starts order by v.number)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, artifactID)
}

func runStartsEach(t *testing.T, db *store.Store, artifactID string, numbers ...int) string {
	t.Helper()
	return runStartsRead[string](t, db, `
		select jsonb_object_agg(v.number, f.task_run_starts -> 'review')::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = any($2::integer[])`, artifactID, numbers)
}

func runStartsHolding(t *testing.T, db *store.Store, artifactID, starts string) int {
	t.Helper()
	return runStartsRead[int](t, db, `
		select count(*) from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and f.task_run_starts = $2::jsonb`, artifactID, starts)
}

func runStartsFilled(t *testing.T, db *store.Store, artifactID string) int {
	t.Helper()
	return runStartsRead[int](t, db, `
		select count(*) from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and f.task_run_starts is not null`, artifactID)
}

func runStartsOwed(t *testing.T, db *store.Store) bool {
	t.Helper()
	owed, err := store.TaskRunStartsOwed(testwait.Context(t), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

type runStartsPosition struct {
	artifactID string
	number     int
}

func (p runStartsPosition) before(artifactID string, number int) bool {
	return artifactID < p.artifactID || artifactID == p.artifactID && number < p.number
}

func runStartsAt(t *testing.T, db *store.Store, prefix string) runStartsPosition {
	t.Helper()
	var position runStartsPosition
	if err := db.Pool.QueryRow(testwait.Context(t), `
		select coalesce(`+prefix+`artifact_id::text, ''), coalesce(`+prefix+`number, 0) from task_run_starts_fill`).Scan(&position.artifactID, &position.number); err != nil {
		t.Fatal(err)
	}
	return position
}

type runStartsTrace struct {
	mu         sync.Mutex
	statements []pgx.TraceQueryStartData
	marker     string
	killAt     int
	kill       context.CancelFunc
	marked     map[*pgx.Conn]bool
	commits    int
	onStart    func(pgx.TraceQueryStartData)
}

func (r *runStartsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.statements = append(r.statements, data)
	if r.marked == nil {
		r.marked = map[*pgx.Conn]bool{}
	}
	kill := false
	switch {
	case r.marker != "" && strings.Contains(data.SQL, r.marker):
		r.marked[conn] = true
	case data.SQL == "commit" && r.marked[conn]:
		r.marked[conn] = false
		r.commits++
		kill = r.commits == r.killAt
	case data.SQL == "begin" || data.SQL == "rollback":
		r.marked[conn] = false
	}
	onStart := r.onStart
	r.mu.Unlock()
	if onStart != nil {
		onStart(data)
	}
	if kill {
		r.kill()
	}
	return ctx
}

func (r *runStartsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *runStartsTrace) sent() []pgx.TraceQueryStartData {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]pgx.TraceQueryStartData(nil), r.statements...)
}

func readsText(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "artifact_version_text(") || strings.Contains(data.SQL, runStartsPlanPage)
}

func requireNoReadBefore(t *testing.T, statements []pgx.TraceQueryStartData, shape string, position runStartsPosition) int {
	t.Helper()
	pages := 0
	for _, data := range statements {
		if !strings.Contains(data.SQL, shape) {
			continue
		}
		pages++
		artifactID, number := data.Args[0].(string), data.Args[1].(int)
		if position.before(artifactID, number) {
			t.Errorf("a page read after version %d of %s, before the stored position %+v", number, artifactID, position)
		}
	}
	return pages
}

func pagesOf(statements []pgx.TraceQueryStartData, shape, artifactID string) []runStartsPosition {
	var pages []runStartsPosition
	for _, data := range statements {
		if strings.Contains(data.SQL, shape) && data.Args[0] == artifactID {
			pages = append(pages, runStartsPosition{artifactID, data.Args[1].(int)})
		}
	}
	return pages
}

func pagesOfBefore(statements []pgx.TraceQueryStartData, shape string, position runStartsPosition) []runStartsPosition {
	var before []runStartsPosition
	for _, page := range pagesOf(statements, shape, position.artifactID) {
		if page.number < position.number {
			before = append(before, page)
		}
	}
	return before
}

func runStartsSearchedThrough(t *testing.T, db *store.Store, artifactID string) int {
	t.Helper()
	return runStartsRead[int](t, db, `
		select coalesce((select searched from task_run_starts_fill_documents where artifact_id = $1), 0)`, artifactID)
}

func firstPage(statements []pgx.TraceQueryStartData, shape string) (runStartsPosition, bool) {
	for _, data := range statements {
		if strings.Contains(data.SQL, shape) {
			return runStartsPosition{data.Args[0].(string), data.Args[1].(int)}, true
		}
	}
	return runStartsPosition{}, false
}

func firstWalkPage(t *testing.T, statements []pgx.TraceQueryStartData) runStartsPosition {
	t.Helper()
	position, read := firstPage(statements, runStartsWalkPage)
	if !read {
		t.Fatal("the fill read no walk page")
	}
	return position
}

func requireOnlyDocumentRead(t *testing.T, statements []pgx.TraceQueryStartData, artifactID string) {
	t.Helper()
	for _, data := range statements {
		if readsText(data) && (!strings.Contains(data.SQL, runStartsWalkPage) || len(data.Args) != 5 || data.Args[4] != artifactID) {
			t.Errorf("the refill sent %q with %v, a read beyond document %s", data.SQL, data.Args, artifactID)
		}
	}
	if got, want := firstWalkPage(t, statements), (runStartsPosition{artifactID, 0}); got != want {
		t.Errorf("the refill's first page starts after %+v, want %+v: the document's first version", got, want)
	}
}

func fillRunStarts(t *testing.T, ctx context.Context, db *store.Store) (store.TaskRunStartsFill, error) {
	t.Helper()
	return store.FillTaskRunStartsBatches(ctx, db.Pool, time.Now, time.Time{})
}

func runStartsPartialSearch(t *testing.T, db *store.Store) runStartsPosition {
	t.Helper()
	var position runStartsPosition
	err := db.Pool.QueryRow(testwait.Context(t), `
		select d.artifact_id::text, d.searched from task_run_starts_fill_documents d
		where not d.plan and d.searched < (select max(v.number) from artifact_versions v where v.artifact_id = d.artifact_id)
		order by d.artifact_id limit 1`).Scan(&position.artifactID, &position.number)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return position
}

func killedAtSecondCommit(t *testing.T, db *store.Store, marker string) *runStartsTrace {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	trace := &runStartsTrace{marker: marker, killAt: 2, kill: cancel}
	if _, err := fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, trace)); !errors.Is(err, context.Canceled) {
		t.Fatalf("the fill killed at its second committed batch returned %v, want context.Canceled", err)
	}
	return trace
}

type runStartsCost func(artifactID string, after, limit int) time.Duration

func eachVersionTakes(took time.Duration) runStartsCost {
	return func(_ string, _, limit int) time.Duration { return took * time.Duration(limit) }
}

func eachPageTakes(took time.Duration) runStartsCost {
	return func(string, int, int) time.Duration { return took }
}

func unequalReads(_ string, after, limit int) time.Duration {
	var took time.Duration
	for number := after + 1; number <= after+limit; number++ {
		took += [...]time.Duration{4 * time.Second, 10 * time.Second, 21 * time.Second}[number%3]
	}
	return took
}

func passRunStarts(t *testing.T, db *store.Store, fake *clocktest.Fake, cost runStartsCost) (store.TaskRunStartsFill, *runStartsTrace) {
	t.Helper()
	const bound = 30 * time.Second
	deadline := fake.Now().Add(bound)
	ctx, cancel := fake.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	trace := &runStartsTrace{onStart: func(data pgx.TraceQueryStartData) {
		switch {
		case strings.Contains(data.SQL, runStartsWalkPage):
			fake.Advance(cost(data.Args[0].(string), data.Args[1].(int), data.Args[2].(int)))
		case strings.Contains(data.SQL, runStartsPlanPage):
			fake.Advance(cost(data.Args[0].(string), data.Args[1].(int), data.Args[3].(int)))
		}
	}}
	fill, _ := store.FillTaskRunStartsBatches(ctx, store.TracedTestStoreForTest(t, db, trace).Pool, fake.Now, deadline)
	return fill, trace
}

func TestATaskRunStartsFillKilledInABatchRedoesOnlyThatBatch(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)

	killedAtSecondCommit(t, db, runStartsDocumentWrite)
	plansAt := runStartsAt(t, db, "plans_")
	if want := (runStartsPosition{runStartsPlan, 125}); plansAt != want {
		t.Fatalf("plan search position after a kill in its second batch = %+v, want %+v, the end of its first batch", plansAt, want)
	}

	walked := killedAtSecondCommit(t, db, runStartsValueWrite)
	if pages := requireNoReadBefore(t, walked.sent(), runStartsPlanPage, plansAt); pages == 0 {
		t.Fatal("the second run read no plan search page")
	}
	walkAt := runStartsAt(t, db, "")
	if want := (runStartsPosition{runStartsPlan, 125}); walkAt != want {
		t.Fatalf("walk position after a kill in its second batch = %+v, want %+v, the end of its first batch", walkAt, want)
	}
	if first, plan := runStartsFilled(t, db, runStartsFirst), runStartsFilled(t, db, runStartsPlan); first != 3 || plan != 125 {
		t.Fatalf("after the kill %d and %d versions hold their value, want 3 and 125: the first batch's values and none of the killed batch's", first, plan)
	}

	trace := &runStartsTrace{}
	fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace))
	if err != nil || !fill.Ended {
		t.Fatalf("the fill after the kills returned %+v, %v; want its end", fill, err)
	}
	statements := trace.sent()
	if pages := requireNoReadBefore(t, statements, runStartsWalkPage, walkAt); pages == 0 {
		t.Fatal("the last run read no walk page")
	}
	if got := firstWalkPage(t, statements); got != walkAt {
		t.Errorf("the last run's first walk page starts after %+v, want the stored position %+v", got, walkAt)
	}
	if requireNoReadBefore(t, statements, runStartsPlanPage, runStartsPosition{}) != 0 {
		t.Error("the last run searched for plan documents again after the search had ended")
	}
	for _, document := range []struct{ id, want string }{
		{runStartsFirst, `[{"review": 1}, {"review": 1}, {"review": 1}]`},
		{runStartsTaskless, `[{}, {}]`},
		{runStartsBroken, `[{"review": 1}, null, {"review": 3}]`},
	} {
		if got := runStartsOf(t, db, document.id); got != document.want {
			t.Errorf("document %s holds %s, want %s", document.id, got, document.want)
		}
	}
	if got := runStartsHolding(t, db, runStartsPlan, runStartsOne); got != 300 {
		t.Errorf("%d of the long plan's 300 versions hold the run that began at version 1", got)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true after the fill's end")
	}
}

func TestTheTaskRunStartsFillRefillsAVersionWrittenBehindItsPosition(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)

	killedAtSecondCommit(t, db, runStartsValueWrite)
	if position := runStartsAt(t, db, ""); position.artifactID != runStartsPlan {
		t.Fatalf("walk position %+v, want one in %s, past the first document", position, runStartsPlan)
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 4, $2)`, runStartsFirst, runStartsTask)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	stopAtRefill := &runStartsTrace{kill: cancel}
	stopAtRefill.onStart = func(data pgx.TraceQueryStartData) {
		if strings.Contains(data.SQL, "group by v.artifact_id") {
			stopAtRefill.kill()
		}
	}
	_, _ = fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, stopAtRefill))
	cancel()
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with a version written behind the walk's position still without its value")
	}

	trace := &runStartsTrace{}
	fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace))
	if err != nil || !fill.Ended {
		t.Fatalf("the fill returned %+v, %v; want its end", fill, err)
	}
	if got := runStartsOf(t, db, runStartsFirst); got != `[{"review": 1}, {"review": 1}, {"review": 1}, {"review": 1}]` {
		t.Fatalf("the document whose version was written behind the position holds %s, want version 4 filled from version 3", got)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true once the version written behind the position holds its value")
	}
	requireOnlyDocumentRead(t, trace.sent(), runStartsFirst)
}

func TestTheTaskRunStartsFillFillsAVersionWrittenAfterItsEnd(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the first fill returned %+v, %v; want its end", fill, err)
	}

	idle := &runStartsTrace{}
	fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, idle))
	if err != nil || !fill.Ended || fill.Batches != 0 {
		t.Fatalf("a start after the end returned %+v, %v; want its end with no batch", fill, err)
	}
	for _, data := range idle.sent() {
		if readsText(data) || strings.Contains(data.SQL, "task_run_starts_fill_documents") || strings.Contains(data.SQL, "group by") {
			t.Errorf("a start after the end, with nothing owed, sent %q", data.SQL)
		}
	}

	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 301, $2)`, runStartsPlan, runStartsTask)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with a version written after the end without its value")
	}
	trace := &runStartsTrace{}
	fill, err = fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace))
	if err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the fill after the new version returned %+v, %v; want its end with one version filled", fill, err)
	}
	if got := runStartsEach(t, db, runStartsPlan, 301); got != `{"301": 1}` {
		t.Errorf("version 301 holds %s, want the run its predecessor holds", got)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true once the version written after the end holds its value")
	}
	requireOnlyDocumentRead(t, trace.sent(), runStartsPlan)
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the report of the unreadable version.
func TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	fill, err := fillRunStarts(t, testwait.Context(t), db)
	if err != nil || !fill.Ended || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want its end with one unreadable version recorded", fill, err)
	}
	reported := logs.Lines("defer task run starts for an unreadable version")
	if strings.Count(reported, "\n") != 1 || !strings.Contains(reported, "artifact="+runStartsBroken) || !strings.Contains(reported, "version=2") {
		t.Fatalf("reports of the unreadable version = %q, want one naming version 2 of %s", reported, runStartsBroken)
	}
	if got := runStartsRead[string](t, db, `select string_agg(artifact_id::text || '/' || number, ',') from task_run_starts_fill_unreadable`); got != runStartsBroken+"/2" {
		t.Fatalf("recorded unreadable versions = %s, want version 2 of %s", got, runStartsBroken)
	}
	if got := runStartsOf(t, db, runStartsTaskless); got != `[{}, {}]` {
		t.Errorf("the readable history with no plan task holds %s, want an empty value for each version", got)
	}
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only the recorded unreadable version lacking its value")
	}

	trace := &runStartsTrace{}
	fill, err = fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace))
	if err != nil || !fill.Ended || fill.Batches != 0 {
		t.Fatalf("a later start returned %+v, %v; want its end with no batch", fill, err)
	}
	for _, data := range trace.sent() {
		if readsText(data) {
			t.Errorf("a later start read stored text: %q with %v", data.SQL, data.Args)
		}
	}
	if again := logs.Lines("defer task run starts for an unreadable version"); again != reported {
		t.Errorf("a later start reported the unreadable version again: %q", again)
	}
}

func TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndSizesItsReadsToThePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		perVersion time.Duration
		readSize   int
		positions  []runStartsPosition
		readSizes  []int
	}{
		{"reads of 6 s each move the position at every pass", 375 * time.Millisecond, 16,
			[]runStartsPosition{{runStartsPlan, 61}, {runStartsPlan, 125}}, []int{16, 16}},
		{"a read too slow for a pass is halved until it fits", 2500 * time.Millisecond, 16,
			[]runStartsPosition{{}, {runStartsPlan, 5}}, []int{8, 8}},
		{"quick reads double a halved read size back to 16", 10 * time.Millisecond, 4,
			[]runStartsPosition{{}}, []int{16}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStarts(t, db)
			runStartsExec(t, db, `update task_run_starts_fill set plans_done = true, read_size = $1`, row.readSize)
			runStartsExec(t, db, `insert into task_run_starts_fill_documents (artifact_id, plan, searched) values ($1, true, 3), ($2, true, 300), ($3, false, 2), ($4, true, 3)`,
				runStartsFirst, runStartsPlan, runStartsTaskless, runStartsBroken)
			fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
			for pass, want := range row.positions {
				passRunStarts(t, db, fake, eachVersionTakes(row.perVersion))
				if got := runStartsAt(t, db, ""); got != want {
					t.Fatalf("position after pass %d = %+v, want %+v", pass+1, got, want)
				}
				if got := runStartsRead[int](t, db, `select read_size from task_run_starts_fill`); got != row.readSizes[pass] {
					t.Fatalf("read size after pass %d = %d, want %d", pass+1, got, row.readSizes[pass])
				}
			}
		})
	}
}

func TestATaskRunStartsBatchAtTheReadFloorStoresEachReadSoUnequalReadsStillMove(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		seed  func(*testing.T, *store.Store)
		check func(*testing.T, *store.Store)
	}{
		{"the walk, whose first two versions read in 10 s and 21 s", func(t *testing.T, db *store.Store) {
			seedRunStartsDocument(t, db, runStartsPlan, 6, runStartsTask, nil)
			runStartsExec(t, db, `insert into task_run_starts_fill_documents (artifact_id, plan, searched) values ($1, true, 6)`, runStartsPlan)
			runStartsExec(t, db, `update task_run_starts_fill set plans_done = true`)
		}, func(t *testing.T, db *store.Store) {
			if got := runStartsHolding(t, db, runStartsPlan, runStartsOne); got != 6 {
				t.Errorf("%d of the 6 versions hold the run that began at version 1", got)
			}
		}},
		{"the refill's search of a document with no plan task", func(t *testing.T, db *store.Store) {
			seedRunStartsDocument(t, db, runStartsTaskless, 6, "No tasks.", nil)
			sweptRunStarts(t, db)
		}, func(t *testing.T, db *store.Store) {
			if searched := runStartsRead[int](t, db, `select searched from task_run_starts_fill_documents where artifact_id = $1 and not plan`, runStartsTaskless); searched != 6 {
				t.Errorf("the search of the document with no plan task is recorded through version %d, want 6", searched)
			}
			if got := runStartsHolding(t, db, runStartsTaskless, `{}`); got != 6 {
				t.Errorf("%d of the 6 versions hold an empty value", got)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			row.seed(t, db)
			runStartsExec(t, db, `update task_run_starts_fill set read_size = 1`)
			fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
			for pass := 1; ; pass++ {
				if pass > 16 {
					t.Fatalf("the fill had not ended after %d passes", pass-1)
				}
				owed := runStartsOwed(t, db)
				fill, _ := passRunStarts(t, db, fake, unequalReads)
				if owed && fill.Batches == 0 {
					t.Fatalf("pass %d committed no batch, though each version can be read within a pass alone", pass)
				}
				if fill.Ended {
					break
				}
			}
			row.check(t, db)
		})
	}
}

func TestATaskRunStartsRefillGoesOnWithItsStoredPositionBeforeALowerDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		seed     func(*testing.T, *store.Store)
		shape    string
		position runStartsPosition
	}{
		{"the refill's position", func(t *testing.T, db *store.Store) {
			seedRunStartsDocument(t, db, runStartsPlan, 301, runStartsTask, nil)
			runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
				select id, $2::jsonb from artifact_versions where artifact_id = $1 and number <= 300`, runStartsPlan, runStartsOne)
			sweptRunStarts(t, db, runStartsPlan, runStartsFirst)
			runStartsExec(t, db, `update task_run_starts_fill set artifact_id = $1, number = 128`, runStartsPlan)
		}, runStartsWalkPage, runStartsPosition{runStartsPlan, 128}},
		{"the refill's recorded search", func(t *testing.T, db *store.Store) {
			seedRunStartsDocument(t, db, runStartsTaskless, 300, "No tasks.", nil)
			sweptRunStarts(t, db)
			runStartsExec(t, db, `insert into task_run_starts_fill_documents (artifact_id, plan, searched) values ($1, false, 128)`, runStartsTaskless)
		}, runStartsPlanPage, runStartsPosition{runStartsTaskless, 128}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			row.seed(t, db)
			seedRunStartsDocument(t, db, runStartsFirst, 300, runStartsTask, nil)
			fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
			var pages []runStartsPosition
			for pass := 1; runStartsOwed(t, db); pass++ {
				if pass > 24 {
					t.Fatalf("the fill had not ended after %d passes", pass-1)
				}
				_, trace := passRunStarts(t, db, fake, eachPageTakes(2*time.Second))
				pages = append(pages, pagesOf(trace.sent(), row.shape, row.position.artifactID)...)
			}
			if len(pages) == 0 || pages[0] != row.position {
				t.Errorf("the refill's pages of %s were %v, want them to begin at the stored position %+v, though the lower document %s owed versions",
					row.position.artifactID, pages, row.position, runStartsFirst)
			}
			read := map[runStartsPosition]bool{}
			for _, page := range pages {
				if page.number < row.position.number || read[page] {
					t.Errorf("the refill read %s again after %+v, before its stored position %+v or after a page it had already read: pages %v",
						row.position.artifactID, page, row.position, pages)
					break
				}
				read[page] = true
			}
		})
	}
}

func TestARefillSearchOfOneDocumentGoesOnWhileAnotherDocumentGainsAVersionEveryPass(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsFirst, 3, "No tasks.", nil)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}' from artifact_versions where artifact_id = $1`, runStartsFirst)
	runStartsExec(t, db, `insert into task_run_starts_fill_documents (artifact_id, plan, searched) values ($1, false, 3)`, runStartsFirst)
	seedRunStartsDocument(t, db, runStartsTaskless, 120, "No tasks.", nil)
	sweptRunStarts(t, db)
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	cost := func(artifactID string, _, limit int) time.Duration {
		if artifactID == runStartsTaskless {
			return 375 * time.Millisecond * time.Duration(limit)
		}
		return 500 * time.Millisecond
	}
	const edited = 10
	for pass := 1; ; pass++ {
		if pass > 30 {
			t.Fatalf("the fill had not ended after %d passes, with the search of %s recorded through version %d",
				pass-1, runStartsTaskless, runStartsSearchedThrough(t, db, runStartsTaskless))
		}
		if pass <= edited {
			runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, 'No tasks.')`, runStartsFirst, 3+pass)
		}
		through := runStartsSearchedThrough(t, db, runStartsTaskless)
		fill, trace := passRunStarts(t, db, fake, cost)
		if before := pagesOfBefore(trace.sent(), runStartsPlanPage, runStartsPosition{runStartsTaskless, through}); len(before) != 0 {
			t.Fatalf("pass %d searched %s again from before version %d, where its search was recorded: pages %v", pass, runStartsTaskless, through, before)
		}
		if fill.Ended && pass >= edited {
			break
		}
	}
	if plan, searched := runStartsRead[bool](t, db, `select plan from task_run_starts_fill_documents where artifact_id = $1`, runStartsTaskless),
		runStartsSearchedThrough(t, db, runStartsTaskless); plan || searched != 120 {
		t.Errorf("the search of %s is recorded with plan %t through version %d, want no plan task through version 120", runStartsTaskless, plan, searched)
	}
	if got := runStartsHolding(t, db, runStartsTaskless, `{}`); got != 120 {
		t.Errorf("%d of the 120 versions of %s hold an empty value", got, runStartsTaskless)
	}
	if got := runStartsHolding(t, db, runStartsFirst, `{}`); got != 3+edited {
		t.Errorf("only %d of the %d versions of %s hold an empty value", got, 3+edited, runStartsFirst)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true after the fill's end")
	}
}

func TestATaskRunStartsRefillSearchesTheVersionsADocumentWithNoPlanTaskGained(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 2, "No tasks.", map[int]string{2: runStartsMalformed})
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the first fill returned %+v, %v; want its end", fill, err)
	}
	if searched := runStartsRead[int](t, db, `select searched from task_run_starts_fill_documents where artifact_id = $1 and not plan`, runStartsPlan); searched != 2 {
		t.Fatalf("the search recorded the document with no plan task through version %d, want 2", searched)
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, runStartsPlan, runStartsTask)
	runStartsExec(t, db, `update artifact_version_forms f set task_run_starts = null from artifact_versions v
		where f.version_id = v.id and v.artifact_id = $1 and v.number = 2`, runStartsPlan)

	trace := &runStartsTrace{}
	if fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace)); err != nil || !fill.Ended || fill.Plans != 1 {
		t.Fatalf("the refill returned %+v, %v; want its end with the document recorded as a plan", fill, err)
	}
	if got := runStartsOf(t, db, runStartsPlan); got != `[{}, null, {"review": 3}]` {
		t.Errorf("the document that gained a plan task holds %s, want its markerless malformed version unread and recorded, as the walk gives a plan document", got)
	}
	if got := runStartsRead[int](t, db, `select count(*) from task_run_starts_fill_unreadable where artifact_id = $1 and number = 2`, runStartsPlan); got != 1 {
		t.Errorf("the markerless malformed version is recorded unreadable %d times, want once", got)
	}
	if pages := requireNoReadBefore(t, trace.sent(), runStartsPlanPage, runStartsPosition{runStartsPlan, 2}); pages == 0 {
		t.Error("the refill did not search the version the document gained")
	}
}

func TestTheTaskRunStartsFillMovesInEveryPassAndKeepsItsPositionsOverGeneratedPasses(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 24, runStartsTask, nil)
	seedRunStartsDocument(t, db, runStartsTaskless, 18, "No tasks.", nil)
	sweptRunStarts(t, db, runStartsPlan)
	runStartsExec(t, db, `update task_run_starts_fill set read_size = 1`)
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	var lower []string
	for pass := 1; ; pass++ {
		if pass > 200 {
			t.Fatalf("the fill had not ended after %d passes", pass-1)
		}
		at, searching := runStartsAt(t, db, ""), runStartsPartialSearch(t, db)
		if (at.artifactID != "" || searching.artifactID != "") && len(lower) < 4 {
			document := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(lower)+1)
			seedRunStartsDocument(t, db, document, 3, runStartsTask, nil)
			lower = append(lower, document)
		}
		resumes := at.artifactID != "" && runStartsRead[bool](t, db, `
			select exists (select from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			               where v.artifact_id = $1 and v.number >= $2 and f.task_run_starts is null)`, at.artifactID, at.number)
		owed := runStartsOwed(t, db)
		fill, trace := passRunStarts(t, db, fake, unequalReads)
		statements := trace.sent()
		if owed && fill.Batches == 0 {
			t.Fatalf("pass %d committed no batch, though each version can be read within a pass alone", pass)
		}
		if resumes {
			if got := firstWalkPage(t, statements); got != at {
				t.Fatalf("pass %d read first after %+v, want the stored position %+v", pass, got, at)
			}
		}
		if searching.artifactID != "" {
			if pages := pagesOf(statements, runStartsPlanPage, searching.artifactID); len(pages) != 0 && pages[0] != searching {
				t.Fatalf("pass %d searched %s first after %+v, want its recorded search %+v", pass, searching.artifactID, pages[0], searching)
			}
		}
		if fill.Ended {
			break
		}
	}
	if len(lower) != 4 {
		t.Errorf("%d lower documents were written between passes, want 4", len(lower))
	}
	for _, document := range append([]string{runStartsPlan}, lower...) {
		if got, want := runStartsHolding(t, db, document, runStartsOne), runStartsFilled(t, db, document); got != want || got == 0 {
			t.Errorf("%d of the %d filled versions of %s hold the run that began at version 1", got, want, document)
		}
	}
	if got := runStartsHolding(t, db, runStartsTaskless, `{}`); got != 18 {
		t.Errorf("%d of the 18 versions with no plan task hold an empty value", got)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true after the fill's end")
	}
}

func TestATaskRunStartsRefillReadsAnOwedDocumentFromItsFirstVersion(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 131, runStartsTask, map[int]string{128: runStartsMalformed})
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, $2::jsonb from artifact_versions where artifact_id = $1 and number <= 130`, runStartsPlan, runStartsOne)
	sweptRunStarts(t, db, runStartsPlan)
	trace := &runStartsTrace{}
	if fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace)); err != nil || !fill.Ended {
		t.Fatalf("the refill returned %+v, %v; want its end", fill, err)
	}
	if got, want := runStartsEach(t, db, runStartsPlan, 128, 129, 130, 131), `{"128": 1, "129": 1, "130": 1, "131": 129}`; got != want {
		t.Fatalf("the refill stored %s, want the walk's %s: the run begins again after the unreadable version 128, which holds a value", got, want)
	}
	if got := runStartsRead[int](t, db, `select count(*) from task_run_starts_fill_unreadable where artifact_id = $1 and number = 128`, runStartsPlan); got != 1 {
		t.Errorf("the unreadable version 128 is recorded %d times, want once", got)
	}
	requireOnlyDocumentRead(t, trace.sent(), runStartsPlan)

	runStartsExec(t, db, `update artifact_version_forms f set task_run_starts = null from artifact_versions v
		where f.version_id = v.id and v.artifact_id = $1 and v.number = 131`, runStartsPlan)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the second refill returned %+v, %v; want its end", fill, err)
	}
	if got := runStartsEach(t, db, runStartsPlan, 131); got != `{"131": 129}` {
		t.Errorf("a refill of version 131 after the unreadable version 128 was recorded stored %s, want the walk's 129", got)
	}
}

func TestATaskRunStartsRefillFindsAPlanDocumentTheSearchNeverSaw(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 1, runStartsTask, nil)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, $2::jsonb from artifact_versions where artifact_id = $1`, runStartsPlan, runStartsOne)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended || fill.Batches != 1 {
		t.Fatalf("the first start over a store that owes nothing returned %+v, %v; want its end after one batch", fill, err)
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2), ($1, 3, $3)`,
		runStartsPlan, runStartsMalformed, runStartsTask)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended || fill.Plans != 1 {
		t.Fatalf("the refill returned %+v, %v; want its end with the document recorded as a plan", fill, err)
	}
	if got := runStartsOf(t, db, runStartsPlan); got != `[{"review": 1}, null, {"review": 3}]` {
		t.Errorf("the plan document the search never saw holds %s, want the walk's values, its malformed version unread", got)
	}
	if got := runStartsRead[int](t, db, `select count(*) from task_run_starts_fill_unreadable where artifact_id = $1 and number = 2`, runStartsPlan); got != 1 {
		t.Errorf("the malformed version is recorded unreadable %d times, want once", got)
	}
}

func TestATaskRunStartsRefillSearchesALongDocumentWithNoPlanTaskInBoundedResumableBatches(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsTaskless, 200, "No tasks.", nil)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}' from artifact_versions where artifact_id = $1 and number < 200`, runStartsTaskless)
	sweptRunStarts(t, db)
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	var searched []int
	for pass := 1; ; pass++ {
		if pass > 12 {
			t.Fatalf("the fill had not ended after %d passes, with the search recorded through %v", pass-1, searched)
		}
		through := runStartsSearchedThrough(t, db, runStartsTaskless)
		fill, trace := passRunStarts(t, db, fake, eachVersionTakes(375*time.Millisecond))
		if before := pagesOfBefore(trace.sent(), runStartsPlanPage, runStartsPosition{runStartsTaskless, through}); len(before) != 0 {
			t.Errorf("pass %d searched the document again from before version %d, where its search was recorded: pages %v", pass, through, before)
		}
		if after := runStartsSearchedThrough(t, db, runStartsTaskless); after > through && after < 200 {
			searched = append(searched, after)
		}
		if fill.Ended {
			break
		}
	}
	if len(searched) < 2 {
		t.Errorf("the search was recorded through %v, want it cut and resumed over several passes", searched)
	}
	if plan := runStartsRead[bool](t, db, `select plan from task_run_starts_fill_documents where artifact_id = $1`, runStartsTaskless); plan {
		t.Error("the document with no plan task is recorded as a plan document")
	}
	if got := runStartsHolding(t, db, runStartsTaskless, `{}`); got != 200 {
		t.Errorf("%d of the 200 versions of the document with no plan task hold an empty value", got)
	}

	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 201, 'No tasks.')`, runStartsTaskless)
	trace := &runStartsTrace{}
	if fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace)); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the refill of a later version returned %+v, %v; want its end with that version filled", fill, err)
	}
	if pages := requireNoReadBefore(t, trace.sent(), runStartsPlanPage, runStartsPosition{runStartsTaskless, 200}); pages == 0 {
		t.Error("the later refill did not search the version the document gained")
	}
	if searched := runStartsRead[int](t, db, `select searched from task_run_starts_fill_documents where artifact_id = $1`, runStartsTaskless); searched != 201 {
		t.Errorf("the search of the document is recorded through version %d, want 201", searched)
	}
}

func TestTheTaskRunStartsWalkLeavesADocumentTheSearchDidNotReadToTheRefill(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)
	killedAtSecondCommit(t, db, runStartsValueWrite)
	if position := runStartsAt(t, db, ""); !(runStartsPosition{runStartsLate, 1}).before(position.artifactID, position.number) {
		t.Fatalf("walk position %+v, want one before %s", position, runStartsLate)
	}
	seedRunStartsDocument(t, db, runStartsLate, 2, runStartsTask, map[int]string{1: runStartsMalformed})

	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the fill returned %+v, %v; want its end", fill, err)
	}
	if got := runStartsOf(t, db, runStartsLate); got != `[null, {"review": 2}]` {
		t.Errorf("the plan document written after the search holds %s, want its malformed version unread and recorded, as the walk gives a plan document", got)
	}
	if got := runStartsRead[int](t, db, `select count(*) from task_run_starts_fill_unreadable where artifact_id = $1 and number = 1`, runStartsLate); got != 1 {
		t.Errorf("the malformed version is recorded unreadable %d times, want once", got)
	}
	if plan := runStartsRead[bool](t, db, `select plan from task_run_starts_fill_documents where artifact_id = $1`, runStartsLate); !plan {
		t.Error("the document written after the search is not recorded as a plan document")
	}
}

func TestATaskRunStartsRefillResumesFromItsStoredPositionInTheDocumentItIsFilling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		behind  int
		resumed runStartsPosition
	}{
		{"a refill stopped between batches goes on from its position", 0, runStartsPosition{runStartsPlan, 128}},
		{"a version made owed below the position starts the document again", 50, runStartsPosition{runStartsPlan, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStartsDocument(t, db, runStartsPlan, 300, runStartsTask, nil)
			runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
				select id, $2::jsonb from artifact_versions where artifact_id = $1 and number = 1`, runStartsPlan, runStartsOne)
			sweptRunStarts(t, db, runStartsPlan)
			killedAtSecondCommit(t, db, runStartsValueWrite)
			if got, want := runStartsAt(t, db, ""), (runStartsPosition{runStartsPlan, 128}); got != want {
				t.Fatalf("refill position after the kill = %+v, want %+v", got, want)
			}
			if row.behind != 0 {
				runStartsExec(t, db, `update artifact_version_forms f set task_run_starts = null from artifact_versions v
					where f.version_id = v.id and v.artifact_id = $1 and v.number = $2`, runStartsPlan, row.behind)
			}
			trace := &runStartsTrace{}
			if fill, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace)); err != nil || !fill.Ended {
				t.Fatalf("the refill after the kill returned %+v, %v; want its end", fill, err)
			}
			if got := firstWalkPage(t, trace.sent()); got != row.resumed {
				t.Errorf("the refill after the kill read first after %+v, want %+v", got, row.resumed)
			}
			if got := runStartsHolding(t, db, runStartsPlan, runStartsOne); got != 300 {
				t.Errorf("%d of the 300 versions hold the run that began at version 1", got)
			}
			if runStartsOwed(t, db) || runStartsAt(t, db, "") != (runStartsPosition{}) {
				t.Errorf("after the refill TaskRunStartsOwed = %t and the refill position is %+v, want false and none", runStartsOwed(t, db), runStartsAt(t, db, ""))
			}
		})
	}
}

func TestAStartThatFindsNothingOwedClearsAPositionLeftAtADocumentsLastVersion(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 128, runStartsTask, nil)
	sweptRunStarts(t, db, runStartsPlan)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	committed := false
	stopAfterCommit := &runStartsTrace{onStart: func(data pgx.TraceQueryStartData) {
		if data.SQL == "commit" {
			committed = true
		} else if committed {
			cancel()
		}
	}}
	_, _ = fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, stopAfterCommit))
	cancel()
	if got, want := runStartsAt(t, db, ""), (runStartsPosition{runStartsPlan, 128}); got != want {
		t.Fatalf("refill position after its one batch = %+v, want %+v, the document's last version", got, want)
	}
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended || fill.Batches != 0 {
		t.Fatalf("a start with nothing owed returned %+v, %v; want its end with no batch", fill, err)
	}
	if got := runStartsAt(t, db, ""); got != (runStartsPosition{}) {
		t.Errorf("the refill position is %+v after a start found nothing owed, want none", got)
	}
}

func TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 40, runStartsTask, nil)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, runStartsPlan)
	reached, release := make(chan struct{}), make(chan struct{})
	pages := 0
	trace := &runStartsTrace{onStart: func(data pgx.TraceQueryStartData) {
		if strings.Contains(data.SQL, runStartsWalkPage) {
			if pages++; pages == 2 {
				close(reached)
				<-release
			}
		}
	}}
	done := make(chan error, 1)
	go func() {
		_, err := fillRunStarts(t, testwait.Context(t), store.TracedTestStoreForTest(t, db, trace))
		done <- err
	}()
	testwait.Receive(t, "the batch's second page read", reached)
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, lockErr := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 and v.number = 1 for update of f nowait`, runStartsPlan)
	_ = locker.Rollback(ctx)
	close(release)
	if err := testwait.Receive(t, "the fill to end", done); err != nil {
		t.Fatal(err)
	}
	if lockErr != nil {
		t.Errorf("the batch held a form row of its first page while it read its second: %v", lockErr)
	}
	if got := runStartsEach(t, db, runStartsPlan, 16, 17, 32, 33, 40); got != `{"16": 1, "17": 1, "32": 1, "33": 1, "40": 1}` {
		t.Errorf("the run across the batch's pages = %s, want it to begin at version 1 throughout", got)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the unreadable version's report.
func TestAnUnreadableVersionsRecordAndReportHoldNoDocumentText(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	const marker = "MARKER-4417"
	seedRunStartsDocument(t, db, runStartsPlan, 2, runStartsTask, map[int]string{
		2: ":::plan_task{#review steps=\"tester\" merges=\"" + marker + "\"}\nReview the change.\n:::\n",
	})
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want one unreadable version", fill, err)
	}
	stored := runStartsRead[string](t, db, `select error from task_run_starts_fill_unreadable`)
	if strings.Contains(stored, marker) || strings.Contains(logs.String(), marker) {
		t.Errorf("the unreadable version's record %q or the log carries its text:\n%s", stored, logs.String())
	}
}

func TestTaskRunStartsOwedCountsAVersionWithTextAndNoValue(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false over versions that hold no value")
	}
	runStartsExec(t, db, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}' from artifact_versions where not (artifact_id = $1 and number = 2)`, runStartsBroken)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with an unreadable version not yet recorded")
	}
	runStartsExec(t, db, `
		insert into task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select id, artifact_id, number, 'unreadable' from artifact_versions where artifact_id = $1 and number = 2`, runStartsBroken)
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with every version but a recorded unreadable one holding a value, empty values among them")
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, '')`, runStartsTaskless)
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true for a version with no text")
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 4, 'More.')`, runStartsTaskless)
	if !runStartsOwed(t, db) {
		t.Errorf("TaskRunStartsOwed reads false for a new version of %s with text and no value", runStartsTaskless)
	}
}
