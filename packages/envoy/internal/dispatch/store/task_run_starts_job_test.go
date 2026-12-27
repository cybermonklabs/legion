package store_test

import (
	"context"
	"errors"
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

	runStartsTask      = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	runStartsMalformed = ":::unknown\nHistorical content.\n:::\n"

	runStartsWalkPage   = "text_selection"
	runStartsPlanPage   = "strpos(markdown, $3)"
	runStartsValueWrite = "insert into public.artifact_version_forms (version_id, task_run_starts)"
	runStartsPlanWrite  = "insert into public.task_run_starts_fill_plans"
)

func seedRunStarts(t *testing.T, db *store.Store) {
	t.Helper()
	runStartsExec(t, db, `insert into projects (key, name, default_assignee) values ('RUN', 'RUN', 'alice@d.example')`)
	runStartsExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RUN-1', 'RUN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'U')`)
	runStartsExec(t, db, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		select d.id::uuid, 'RUN-1', 'RUN', 'doc-' || d.n, 'doc-' || d.n || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
		from unnest($1::text[]) with ordinality as d (id, n)`,
		[]string{runStartsFirst, runStartsPlan, runStartsTaskless, runStartsBroken})
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown)
		select $1::uuid, n, $5 from generate_series(1, 3) n
		union all select $2::uuid, n, $5 from generate_series(1, 300) n
		union all select $3::uuid, n, case n when 1 then 'A draft.' else 'No tasks.' end from generate_series(1, 2) n
		union all select $4::uuid, n, case n when 2 then $6 else $5 end from generate_series(1, 3) n`,
		runStartsFirst, runStartsPlan, runStartsTaskless, runStartsBroken, runStartsTask, runStartsMalformed)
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

func fillRunStarts(t *testing.T, ctx context.Context, db *store.Store) (store.TaskRunStartsFill, error) {
	t.Helper()
	return store.FillTaskRunStartsBatches(ctx, db.Pool, time.Now, time.Time{})
}

func TestATaskRunStartsFillKilledInABatchRedoesOnlyThatBatch(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStarts(t, db)

	killed := func(marker string) *runStartsTrace {
		t.Helper()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		trace := &runStartsTrace{marker: marker, killAt: 2, kill: cancel}
		if _, err := fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, trace)); !errors.Is(err, context.Canceled) {
			t.Fatalf("the fill killed at its second committed batch returned %v, want context.Canceled", err)
		}
		return trace
	}

	killed(runStartsPlanWrite)
	plansAt := runStartsAt(t, db, "plans_")
	if want := (runStartsPosition{runStartsPlan, 125}); plansAt != want {
		t.Fatalf("plan search position after a kill in its second batch = %+v, want %+v, the end of its first batch", plansAt, want)
	}

	walked := killed(runStartsValueWrite)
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
	for _, data := range statements {
		if strings.Contains(data.SQL, runStartsWalkPage) {
			if got := (runStartsPosition{data.Args[0].(string), data.Args[1].(int)}); got != walkAt {
				t.Errorf("the last run's first walk page starts after %+v, want the stored position %+v", got, walkAt)
			}
			break
		}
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
	if got := runStartsRead[int](t, db, `
		select count(*) from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and f.task_run_starts = '{"review": 1}'`, runStartsPlan); got != 300 {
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

	ctx, cancel := context.WithCancel(testwait.Context(t))
	_, err := fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, &runStartsTrace{marker: runStartsValueWrite, killAt: 2, kill: cancel}))
	cancel()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the fill killed at its second committed batch returned %v, want context.Canceled", err)
	}
	if position := runStartsAt(t, db, ""); position.artifactID != runStartsPlan {
		t.Fatalf("walk position %+v, want one in %s, past the first document", position, runStartsPlan)
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 4, $2)`, runStartsFirst, runStartsTask)

	ctx, cancel = context.WithCancel(testwait.Context(t))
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
	requireOnlyDocumentRead(t, trace.sent(), runStartsFirst, 4)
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
		if readsText(data) || strings.Contains(data.SQL, "task_run_starts_fill_plans") || strings.Contains(data.SQL, "group by") {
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
	if got := runStartsRead[string](t, db, `
		select f.task_run_starts::text from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 301`, runStartsPlan); got != `{"review": 1}` {
		t.Errorf("version 301 holds %s, want the run its predecessor holds", got)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true once the version written after the end holds its value")
	}
	requireOnlyDocumentRead(t, trace.sent(), runStartsPlan, 301)
}

func requireOnlyDocumentRead(t *testing.T, statements []pgx.TraceQueryStartData, artifactID string, firstOwed int) {
	t.Helper()
	pages := 0
	for _, data := range statements {
		if !readsText(data) {
			continue
		}
		if !strings.Contains(data.SQL, runStartsWalkPage) || len(data.Args) != 5 || data.Args[4] != artifactID {
			t.Errorf("the refill sent %q with %v, a read beyond document %s", data.SQL, data.Args, artifactID)
			continue
		}
		pages++
		if position := (runStartsPosition{artifactID, max(firstOwed-3, 0)}); position.before(data.Args[0].(string), data.Args[1].(int)) {
			t.Errorf("the refill read %s after version %d, before the version two before its first owed version %d", artifactID, data.Args[1], firstOwed)
		}
	}
	if pages == 0 {
		t.Errorf("the refill read no page of %s", artifactID)
	}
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

func TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndShrinksAReadThatCannotFit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		perVersion time.Duration
		positions  []runStartsPosition
		readSizes  []int
	}{
		{"reads of 6 s each move the position at every pass", 375 * time.Millisecond,
			[]runStartsPosition{{runStartsPlan, 61}, {runStartsPlan, 125}}, []int{16, 16}},
		{"a read too slow for a pass is halved until it fits", 2500 * time.Millisecond,
			[]runStartsPosition{{}, {runStartsPlan, 5}}, []int{8, 8}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStarts(t, db)
			runStartsExec(t, db, `update task_run_starts_fill set plans_artifact_id = $1, plans_number = 3, plans_done = true`, runStartsBroken)
			runStartsExec(t, db, `insert into task_run_starts_fill_plans (artifact_id) values ($1), ($2), ($3)`, runStartsFirst, runStartsPlan, runStartsBroken)
			fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
			for pass, want := range row.positions {
				const bound = 30 * time.Second
				deadline := fake.Now().Add(bound)
				ctx, cancel := fake.WithTimeout(testwait.Context(t), bound)
				trace := &runStartsTrace{onStart: func(data pgx.TraceQueryStartData) {
					if strings.Contains(data.SQL, runStartsWalkPage) {
						fake.Advance(row.perVersion * time.Duration(data.Args[2].(int)))
					}
				}}
				_, _ = store.FillTaskRunStartsBatches(ctx, store.TracedTestStoreForTest(t, db, trace).Pool, fake.Now, deadline)
				cancel()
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

func seedRunStartsDocument(t *testing.T, db *store.Store, artifactID string, versions int, markdown func(int) string) {
	t.Helper()
	if runStartsRead[int](t, db, `select count(*) from issues where key = 'RUN-1'`) == 0 {
		runStartsExec(t, db, `insert into projects (key, name, default_assignee) values ('RUN', 'RUN', 'alice@d.example')`)
		runStartsExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('RUN-1', 'RUN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'U')`)
	}
	runStartsExec(t, db, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'RUN-1', 'RUN', $1::text, $1::text || '.md', 'doc', false, '{"kind":"user","id":"alice"}')`, artifactID)
	for number := 1; number <= versions; number++ {
		runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`, artifactID, number, markdown(number))
	}
}

func runStartsEach(t *testing.T, db *store.Store, artifactID string, numbers ...int) string {
	t.Helper()
	return runStartsRead[string](t, db, `
		select jsonb_object_agg(v.number, f.task_run_starts -> 'review')::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = any($2::integer[])`, artifactID, numbers)
}

func TestATaskRunStartsRefillGivesTheWalksValuesAfterAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 257, func(number int) string {
		if number == 128 {
			return ":::unknown"
		}
		return runStartsTask
	})
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 1}' from artifact_versions where artifact_id = $1 and number not in (130, 257)`, runStartsPlan)
	runStartsExec(t, db, `update task_run_starts_fill set swept = true`)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the refill returned %+v, %v; want its end", fill, err)
	}
	const want = `{"128": 1, "129": 1, "130": 129, "256": 1, "257": 129}`
	if got := runStartsEach(t, db, runStartsPlan, 128, 129, 130, 256, 257); got != want {
		t.Fatalf("the refill stored %s, want the walk's %s", got, want)
	}
	runStartsExec(t, db, `update artifact_version_forms f set task_run_starts = null from artifact_versions v
		where f.version_id = v.id and v.artifact_id = $1 and v.number = 257`, runStartsPlan)
	if fill, err := fillRunStarts(t, testwait.Context(t), db); err != nil || !fill.Ended {
		t.Fatalf("the second refill returned %+v, %v; want its end", fill, err)
	}
	if got := runStartsEach(t, db, runStartsPlan, 257); got != `{"257": 129}` {
		t.Errorf("a refill of version 257 after the unreadable version 128 was recorded stored %s, want the walk's 129", got)
	}
}

func TestATaskRunStartsRefillFindsAPlanDocumentTheSearchNeverSaw(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 1, func(int) string { return runStartsTask })
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 1}' from artifact_versions where artifact_id = $1`, runStartsPlan)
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

func TestATaskRunStartsRefillResumesFromItsStoredPositionInTheDocumentItIsFilling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		behind  int
		resumed runStartsPosition
	}{
		{"a refill stopped between batches goes on from its position", 0, runStartsPosition{runStartsPlan, 128}},
		{"a version made owed below the position is filled first", 50, runStartsPosition{runStartsPlan, 47}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStartsDocument(t, db, runStartsPlan, 300, func(int) string { return runStartsTask })
			runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
				select id, '{"review": 1}' from artifact_versions where artifact_id = $1 and number = 1`, runStartsPlan)
			runStartsExec(t, db, `insert into task_run_starts_fill_plans (artifact_id) values ($1)`, runStartsPlan)
			runStartsExec(t, db, `update task_run_starts_fill set swept = true`)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			_, err := fillRunStarts(t, ctx, store.TracedTestStoreForTest(t, db, &runStartsTrace{marker: runStartsValueWrite, killAt: 2, kill: cancel}))
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the refill killed at its second committed batch returned %v, want context.Canceled", err)
			}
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
			for _, data := range trace.sent() {
				if strings.Contains(data.SQL, runStartsWalkPage) {
					if got := (runStartsPosition{data.Args[0].(string), data.Args[1].(int)}); got != row.resumed {
						t.Errorf("the refill after the kill read first after %+v, want %+v", got, row.resumed)
					}
					break
				}
			}
			if got := runStartsRead[int](t, db, `
				select count(*) from artifact_versions v join artifact_version_forms f on f.version_id = v.id
				where v.artifact_id = $1 and f.task_run_starts = '{"review": 1}'`, runStartsPlan); got != 300 {
				t.Errorf("%d of the 300 versions hold the run that began at version 1", got)
			}
			if runStartsOwed(t, db) || runStartsAt(t, db, "") != (runStartsPosition{}) {
				t.Errorf("after the refill TaskRunStartsOwed = %t and the refill position is %+v, want false and none", runStartsOwed(t, db), runStartsAt(t, db, ""))
			}
		})
	}
}

func TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	seedRunStartsDocument(t, db, runStartsPlan, 40, func(int) string { return runStartsTask })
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
	seedRunStartsDocument(t, db, runStartsPlan, 2, func(number int) string {
		if number == 2 {
			return ":::plan_task{#review steps=\"tester\" merges=\"" + marker + "\"}\nReview the change.\n:::\n"
		}
		return runStartsTask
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
