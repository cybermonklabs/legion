package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	runStartsMalformed  = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
	runStartsMarkerless = ":::unknown\nHistorical content.\n:::\n"

	runStartsReconstruction = "artifact_version_text("
	runStartsSelectionCost  = 10 * time.Millisecond

	runStartsRecordedLine = "record a version whose task run starts cannot be read"
	runStartsSlowLine     = "a task run starts pass ended before the batch of its first read"
)

type runStartsStatement int

const (
	runStartsSelection runStartsStatement = iota
	runStartsTextRead
	runStartsValueWrite
	runStartsRecordWrite
	runStartsHoldDelete
)

func (s runStartsStatement) sent(data pgx.TraceQueryStartData) bool {
	switch s {
	case runStartsSelection:
		return strings.HasPrefix(data.SQL, store.TaskRunStartsSelectionForTest)
	case runStartsTextRead:
		return data.SQL == store.TaskRunStartsTextReadForTest
	case runStartsValueWrite:
		return data.SQL == store.TaskRunStartsValueWriteForTest
	case runStartsRecordWrite:
		return data.SQL == store.TaskRunStartsRecordWriteForTest
	case runStartsHoldDelete:
		return data.SQL == store.TaskRunStartsHoldDeleteForTest
	}
	return false
}

type runStartsKind int

const (
	runStartsTasks runStartsKind = iota
	runStartsNoTask
	runStartsWithoutMarker
	runStartsEmpty
	runStartsUnparsed
	runStartsCorrupt
	runStartsBinary
	runStartsNewer
)

var runStartsKindNames = [...]string{"tasks", "no-task", "markerless", "empty", "unparsed", "corrupt", "binary", "newer"}

type runStartsVersion struct {
	kind   runStartsKind
	tasks  []string
	stored string
}

func runStartsTask(ids ...string) runStartsVersion {
	return runStartsVersion{kind: runStartsTasks, tasks: ids}
}

func (v runStartsVersion) holding(stored string) runStartsVersion {
	v.stored = stored
	return v
}

func (v runStartsVersion) text() string {
	switch v.kind {
	case runStartsTasks, runStartsCorrupt, runStartsNewer:
		var text strings.Builder
		for _, id := range v.tasks {
			fmt.Fprintf(&text, ":::plan_task{#%s steps=\"tester\"}\nReview %s.\n:::\n", id, id)
		}
		return text.String()
	case runStartsNoTask:
		return "No tasks.\n"
	case runStartsWithoutMarker:
		return runStartsMarkerless
	case runStartsUnparsed:
		return runStartsMalformed
	}
	return ""
}

func (v runStartsVersion) String() string {
	shown := runStartsKindNames[v.kind]
	if len(v.tasks) != 0 {
		shown += "(" + strings.Join(v.tasks, ",") + ")"
	}
	if v.stored != "" {
		shown += "=" + v.stored
	}
	return shown
}

func runStartsDoc(n int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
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

func runStartsOwed(t *testing.T, db *store.Store) bool {
	t.Helper()
	owed, err := store.TaskRunStartsOwed(testwait.Context(t), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func runStartsVersionID(t *testing.T, db *store.Store, artifactID string, number int) string {
	t.Helper()
	return runStartsRead[string](t, db, `select id::text from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number)
}

func recordRunStartsUnreadable(t *testing.T, db *store.Store, artifactID string, number int) {
	t.Helper()
	runStartsExec(t, db, `insert into task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select id, artifact_id, number, 'unreadable' from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number)
}

func seedRunStartsHistory(t *testing.T, db *store.Store, artifactID string, history []runStartsVersion) {
	t.Helper()
	seedRunStartsDocument(t, db, artifactID)
	for i, version := range history {
		addRunStartsVersion(t, db, artifactID, i+1, version)
	}
	for i, version := range history {
		storeRunStartsForm(t, db, artifactID, i+1, version)
	}
}

func seedRunStartsDocument(t *testing.T, db *store.Store, artifactID string) {
	t.Helper()
	if runStartsRead[int](t, db, `select count(*) from issues where key = 'RUN-1'`) == 0 {
		runStartsExec(t, db, `insert into projects (key, name, default_assignee) values ('RUN', 'RUN', 'alice@d.example')`)
		runStartsExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('RUN-1', 'RUN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'U')`)
	}
	runStartsExec(t, db, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'RUN-1', 'RUN', $1::text, $1::text || '.md', 'doc', false, '{"kind":"user","id":"alice"}')`, artifactID)
}

func addRunStartsVersion(t *testing.T, db *store.Store, artifactID string, number int, version runStartsVersion) {
	t.Helper()
	if version.kind == runStartsBinary {
		runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			values ($1, $2, '\x0102', 'application/octet-stream', 2, 'abcd', '[]')`, artifactID, number)
		return
	}
	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`, artifactID, number, version.text())
}

func storeRunStartsForm(t *testing.T, db *store.Store, artifactID string, number int, version runStartsVersion) {
	t.Helper()
	var stored any
	if version.stored != "" {
		stored = version.stored
	}
	switch {
	case version.kind == runStartsCorrupt:
		sum := sha256.Sum256([]byte(version.text()))
		runStartsExec(t, db, `
			with form as (
				insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, task_run_starts)
				select id, 2, $3, '{}'::jsonb, $4, $5, $6::jsonb from artifact_versions where artifact_id = $1 and number = $2
				returning version_id
			)
			update artifact_versions v set markdown = null from form where v.id = form.version_id`,
			artifactID, number, number+1, sum[:], len(version.text()), stored)
	case version.kind == runStartsNewer:
		runStartsExec(t, db, `insert into artifact_version_forms (version_id, schema_version, task_run_starts)
			select id, $3, $4::jsonb from artifact_versions where artifact_id = $1 and number = $2`,
			artifactID, number, pmdoc.SchemaVersion()+1, stored)
	case version.stored != "":
		storeRunStartsValue(t, db, artifactID, number, version.stored)
	}
}

func storeRunStartsValue(t *testing.T, db *store.Store, artifactID string, number int, value string) {
	t.Helper()
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, $3::jsonb from artifact_versions where artifact_id = $1 and number = $2
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, artifactID, number, value)
}

func runStartsFormsWithoutValue(t *testing.T, db *store.Store, artifactID string) string {
	t.Helper()
	return runStartsRead[string](t, db, `
		select coalesce(string_agg(v.number || ' ' || row(f.text_form, f.delta_base, f.delta, f.text_sha256, f.text_length, f.schema_version)::text, '; ' order by v.number), '')
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and f.task_run_starts is null`, artifactID)
}

type runStartsOutcome struct {
	starts     map[string]int
	unreadable bool
}

func (o runStartsOutcome) String() string {
	switch {
	case o.unreadable:
		return "unreadable"
	case o.starts == nil:
		return "none"
	}
	encoded, _ := json.Marshal(o.starts)
	return string(encoded)
}

func decodeRunStarts(text string) map[string]int {
	starts := map[string]int{}
	if err := json.Unmarshal([]byte(text), &starts); err != nil {
		panic(err)
	}
	return starts
}

func expectedRunStarts(history []runStartsVersion, written map[int]string) []runStartsOutcome {
	out := make([]runStartsOutcome, len(history))
	for i, version := range history {
		number := i + 1
		stored := version.stored
		if other, ok := written[number]; ok {
			stored = other
		}
		switch {
		case stored != "":
			out[i].starts = decodeRunStarts(stored)
		case version.kind == runStartsBinary || version.kind == runStartsNewer:
		case version.kind == runStartsUnparsed || version.kind == runStartsCorrupt || version.kind == runStartsWithoutMarker:
			out[i].unreadable = true
		case version.kind != runStartsTasks || len(version.tasks) == 0:
			out[i].starts = map[string]int{}
		default:
			var previous map[string]int
			switch {
			case number == 1:
				previous = map[string]int{}
			case out[i-1].starts != nil:
				previous = out[i-1].starts
			case out[i-1].unreadable || history[i-1].kind == runStartsBinary:
				previous = map[string]int{}
			default:
				continue
			}
			starts := map[string]int{}
			for _, id := range version.tasks {
				starts[id] = previous[id]
				if starts[id] == 0 {
					starts[id] = number
				}
			}
			out[i].starts = starts
		}
	}
	return out
}

func runStartsOutcomes(t *testing.T, db *store.Store, artifactID string) []runStartsOutcome {
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `
		select f.task_run_starts::text, u.version_id is not null
		from artifact_versions v
		left join artifact_version_forms f on f.version_id = v.id
		left join task_run_starts_fill_unreadable u on u.version_id = v.id
		where v.artifact_id = $1 order by v.number`, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runStartsOutcome, error) {
		var outcome runStartsOutcome
		var starts *string
		if err := row.Scan(&starts, &outcome.unreadable); err != nil {
			return outcome, err
		}
		if starts != nil {
			outcome.starts = decodeRunStarts(*starts)
		}
		return outcome, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return outcomes
}

func runStartsShown(outcomes []runStartsOutcome) []string {
	shown := make([]string, len(outcomes))
	for i, outcome := range outcomes {
		shown[i] = outcome.String()
	}
	return shown
}

func requireRunStarts(t *testing.T, db *store.Store, artifactID string, history []runStartsVersion, written map[int]string, about string) {
	t.Helper()
	want, got := expectedRunStarts(history, written), runStartsOutcomes(t, db, artifactID)
	equal := len(want) == len(got)
	for i := 0; equal && i < len(want); i++ {
		equal = want[i].unreadable == got[i].unreadable && (want[i].starts == nil) == (got[i].starts == nil) && maps.Equal(want[i].starts, got[i].starts)
	}
	if !equal {
		t.Errorf("%s: document %s holds %v, want %v (the oracle's): history %v, values others stored %v", about, artifactID, got, want, history, written)
	}
}

type runStartsTrace struct {
	mu         sync.Mutex
	statements []pgx.TraceQueryStartData
	onStart    func(data pgx.TraceQueryStartData, backend uint32)
	onEnd      func(data pgx.TraceQueryEndData, backend uint32)
}

func (r *runStartsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.statements = append(r.statements, data)
	onStart := r.onStart
	r.mu.Unlock()
	if onStart != nil {
		onStart(data, conn.PgConn().PID())
	}
	return ctx
}

func (r *runStartsTrace) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.mu.Lock()
	onEnd := r.onEnd
	r.mu.Unlock()
	if onEnd != nil {
		onEnd(data, conn.PgConn().PID())
	}
}

func (r *runStartsTrace) watch(onStart func(data pgx.TraceQueryStartData, backend uint32)) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onStart = onStart
	return len(r.statements)
}

func (r *runStartsTrace) watchEnds(onEnd func(data pgx.TraceQueryEndData, backend uint32)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onEnd = onEnd
}

func (r *runStartsTrace) since(mark int) []pgx.TraceQueryStartData {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements[mark:])
}

type runStartsPosition struct {
	artifactID string
	number     int
}

func runStartsTextReads(statements []pgx.TraceQueryStartData) []runStartsPosition {
	var read []runStartsPosition
	for _, data := range statements {
		if runStartsTextRead.sent(data) {
			read = append(read, runStartsPositions(data)...)
		}
	}
	return read
}

func runStartsPositions(data pgx.TraceQueryStartData) []runStartsPosition {
	return runStartsPositionsIn(data, 0)
}

func runStartsHeldPositions(data pgx.TraceQueryStartData) []runStartsPosition {
	return runStartsPositionsIn(data, 3)
}

func runStartsPositionsIn(data pgx.TraceQueryStartData, artifacts int) []runStartsPosition {
	numbers := data.Args[artifacts+1].([]int)
	positions := make([]runStartsPosition, len(numbers))
	for i, artifactID := range data.Args[artifacts].([]string) {
		positions[i] = runStartsPosition{artifactID, numbers[i]}
	}
	return positions
}

func runStartsValueWriteOf(data pgx.TraceQueryStartData, position runStartsPosition) bool {
	return runStartsValueWrite.sent(data) && slices.Contains(runStartsPositions(data), position)
}

func runStartsLimit(data pgx.TraceQueryStartData) int {
	return data.Args[3].(int)
}

func runStartsSelectedAfter(data pgx.TraceQueryStartData) runStartsPosition {
	return runStartsPosition{data.Args[1].(string), data.Args[2].(int)}
}

func runStartsSelections(statements []pgx.TraceQueryStartData) []int {
	var limits []int
	for _, data := range statements {
		if runStartsSelection.sent(data) {
			limits = append(limits, runStartsLimit(data))
		}
	}
	return limits
}

func tracedRunStarts(t *testing.T, db *store.Store) (*store.Store, *runStartsTrace) {
	t.Helper()
	trace := &runStartsTrace{}
	return storetest.TracedStore(t, db, trace), trace
}

func fillRunStarts(t *testing.T, ctx context.Context, filler *store.TaskRunStartsFiller, db *store.Store) (store.TaskRunStartsFill, error) {
	t.Helper()
	return filler.Fill(ctx, db.Pool, time.Now, time.Time{})
}

func fillRunStartsInOnePass(t *testing.T, filler *store.TaskRunStartsFiller, db *store.Store) (store.TaskRunStartsFill, error) {
	t.Helper()
	traced, trace := tracedRunStarts(t, db)
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	fill, _, err := clock.pass(t, filler, traced, trace, nil)
	return fill, err
}

type runStartsClock struct {
	fake      *clocktest.Fake
	bound     time.Duration
	selection time.Duration
	cost      func(position runStartsPosition) time.Duration
}

func newRunStartsClock(bound time.Duration, cost func(runStartsPosition) time.Duration) runStartsClock {
	return runStartsClock{fake: clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)), bound: bound, selection: runStartsSelectionCost, cost: cost}
}

func (c runStartsClock) charge(data pgx.TraceQueryStartData) {
	switch {
	case runStartsSelection.sent(data):
		c.fake.Advance(c.selection)
	case runStartsTextRead.sent(data):
		var took time.Duration
		for _, position := range runStartsPositions(data) {
			took += c.cost(position)
		}
		c.fake.Advance(took)
	case strings.Contains(data.SQL, runStartsReconstruction):
		c.fake.Advance(c.bound)
	}
}

func (c runStartsClock) pass(t *testing.T, filler *store.TaskRunStartsFiller, traced *store.Store, trace *runStartsTrace, also func(data pgx.TraceQueryStartData, backend uint32)) (store.TaskRunStartsFill, []pgx.TraceQueryStartData, error) {
	t.Helper()
	deadline := c.fake.Now().Add(c.bound)
	ctx, cancel := c.fake.WithTimeout(testwait.Context(t), c.bound)
	defer cancel()
	mark := trace.watch(func(data pgx.TraceQueryStartData, backend uint32) {
		c.charge(data)
		if also != nil {
			also(data, backend)
		}
	})
	fill, err := filler.Fill(ctx, traced.Pool, c.fake.Now, deadline)
	trace.watch(nil)
	return fill, trace.since(mark), err
}

func runStartsSnapshot(t *testing.T, db *store.Store) map[runStartsPosition]string {
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `
		select v.artifact_id::text, v.number, coalesce(f.task_run_starts::text, 'unreadable')
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where f.task_run_starts is not null or exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)`)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := map[runStartsPosition]string{}
	for rows.Next() {
		var position runStartsPosition
		var value string
		if err := rows.Scan(&position.artifactID, &position.number, &value); err != nil {
			t.Fatal(err)
		}
		snapshot[position] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func runStartsHeld(t *testing.T, db *store.Store) map[runStartsPosition]bool {
	t.Helper()
	held := map[runStartsPosition]bool{}
	for position := range runStartsSnapshot(t, db) {
		held[position] = true
	}
	return held
}

func runStartsFirstOwed(t *testing.T, db *store.Store) map[string]int {
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `
		select v.artifact_id::text, min(v.number) from artifact_versions v
		left join artifact_version_forms f on f.version_id = v.id
		where f.task_run_starts is null and (v.markdown is not null or f.text_form is not null)
		  and coalesce(f.schema_version, 0) <= $1
		  and not exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)
		group by v.artifact_id`, pmdoc.SchemaVersion())
	if err != nil {
		t.Fatal(err)
	}
	first := map[string]int{}
	for rows.Next() {
		var artifactID string
		var number int
		if err := rows.Scan(&artifactID, &number); err != nil {
			t.Fatal(err)
		}
		first[artifactID] = number
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return first
}

func repeatRunStarts(count int, version runStartsVersion) []runStartsVersion {
	history := make([]runStartsVersion, count)
	for i := range history {
		history[i] = version
	}
	return history
}

func seedRunStartsWaitingRun(t *testing.T, db *store.Store, artifactID string) *store.TaskRunStartsFiller {
	t.Helper()
	const versions = 1026
	first := runStartsVersion{kind: runStartsNewer, tasks: []string{"review"}}
	text := first.text()
	seedRunStartsDocument(t, db, artifactID)
	runStartsExec(t, db, `
		insert into artifact_versions (artifact_id, number, markdown)
		select $1::uuid, n, $2::text from generate_series(1, $3::integer) n order by n`,
		artifactID, text, versions)
	storeRunStartsForm(t, db, artifactID, 1, first)
	requireRunStartsWaitingFixture(t, db, artifactID, text, versions)
	filler := &store.TaskRunStartsFiller{}
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Batches != 0 {
		t.Fatalf("the first pass returned %+v, %v; want the 1,025 versions after the newer-schema version read, nothing stored and no end", fill, err)
	}
	return filler
}

func requireRunStartsWaitingFixture(t *testing.T, db *store.Store, artifactID, markdown string, versions int) {
	t.Helper()
	unexpected := runStartsRead[[]int](t, db, `
		with actual as (
			select id, number, markdown, content, mime
			from artifact_versions where artifact_id = $1
		)
		select coalesce(array_agg(coalesce(expected.number, v.number) order by coalesce(expected.number, v.number)), '{}')
		from generate_series(1, $4::integer) expected(number)
		full join actual v using (number)
		left join artifact_version_forms f on f.version_id = v.id
		left join task_run_starts_fill_unreadable u on u.version_id = v.id
		where v.id is null or expected.number is null
		   or v.markdown is distinct from $2
		   or v.content is not null or v.mime is not null
		   or (f.version_id is not null) <> (expected.number = 1)
		   or f.schema_version is distinct from case when expected.number = 1 then $3::integer end
		   or f.text_form is not null or f.task_run_starts is not null or u.version_id is not null`,
		artifactID, markdown, pmdoc.SchemaVersion()+1, versions)
	if len(unexpected) != 0 {
		t.Fatalf("waiting-run fixture differs at versions %v", unexpected)
	}
}

func holdRunStartsForms(t *testing.T, db *store.Store, artifactID string, numbers ...int) pgx.Tx {
	t.Helper()
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, artifactID)
	ctx := testwait.Context(t)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(ctx)) })
	if _, err := holder.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 and v.number = any($2::integer[]) for update of f`, artifactID, numbers); err != nil {
		t.Fatalf("hold the form rows of versions %v: %v", numbers, err)
	}
	return holder
}

const runStartsOlderReleaseFillWrite = `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts from unnest($1::uuid[], $2::jsonb[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`

type runStartsOlderBuild struct {
	conn *pgxpool.Conn
	pid  uint32
}

func acquireRunStartsOlderBuild(t *testing.T, db *store.Store) runStartsOlderBuild {
	t.Helper()
	conn, err := db.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	return runStartsOlderBuild{conn, conn.Conn().PgConn().PID()}
}

func (o runStartsOlderBuild) releaseFill(ctx context.Context, ids []string, starts ...string) chan error {
	values := make([][]byte, len(starts))
	for i, value := range starts {
		values[i] = []byte(value)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, o.conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, runStartsOlderReleaseFillWrite, ids, values)
			return err
		})
	}()
	return done
}

func generateRunStartsHistory(random *rand.Rand) []runStartsVersion {
	taskSets := [][]string{{"review"}, {"merge"}, {"review", "merge"}}
	history := make([]runStartsVersion, 1+random.IntN(24))
	for i := range history {
		var version runStartsVersion
		switch pick := random.IntN(100); {
		case pick < 40:
			version = runStartsTask(taskSets[random.IntN(len(taskSets))]...)
		case pick < 50:
			version.kind = runStartsNoTask
		case pick < 58:
			version.kind = runStartsWithoutMarker
		case pick < 65:
			version.kind = runStartsEmpty
		case pick < 75:
			version.kind = runStartsUnparsed
		case pick < 83:
			version = runStartsVersion{kind: runStartsCorrupt, tasks: taskSets[random.IntN(len(taskSets))]}
		case pick < 88:
			version.kind = runStartsBinary
		default:
			version = runStartsVersion{kind: runStartsNewer, tasks: taskSets[random.IntN(len(taskSets))]}
		}
		if random.IntN(100) < 15 {
			version.stored = [...]string{`{}`, fmt.Sprintf(`{"review": %d}`, 1+random.IntN(len(history))),
				fmt.Sprintf(`{"merge": %d, "review": %d}`, 1+random.IntN(len(history)), 1+random.IntN(len(history)))}[random.IntN(3)]
		}
		history[i] = version
	}
	for i, version := range history {
		if version.kind == runStartsCorrupt && (i == len(history)-1 || history[i+1].kind == runStartsBinary || history[i+1].kind == runStartsCorrupt) {
			history[i].kind = runStartsUnparsed
		}
	}
	return history
}

func requireEveryPassMoves(t *testing.T, db *store.Store, clock runStartsClock, filler *store.TaskRunStartsFiller, limit int) [][]runStartsPosition {
	t.Helper()
	traced, trace := tracedRunStarts(t, db)
	var reads [][]runStartsPosition
	for pass := 1; ; pass++ {
		if pass > limit {
			t.Fatalf("the fill had not ended after %d passes", limit)
		}
		held, owed := runStartsHeld(t, db), runStartsOwed(t, db)
		fill, statements, _ := clock.pass(t, filler, traced, trace, nil)
		reads = append(reads, runStartsTextReads(statements))
		after := runStartsHeld(t, db)
		if owed && len(after) == len(held) {
			t.Fatalf("pass %d, which started while a version was owed, stored and recorded no version that no earlier pass had (fill %+v)", pass, fill)
		}
		if fill.Ended {
			return reads
		}
	}
}
