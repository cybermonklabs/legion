package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runStartsMalformed  = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
	runStartsMarkerless = ":::unknown\nHistorical content.\n:::\n"

	runStartsSelection  = "join public.task_run_starts_fill_unreadable u on u.version_id = p.id"
	runStartsTextRead   = "with ordinality as t (artifact_id, number, at)"
	runStartsValueWrite = "insert into public.artifact_version_forms (version_id, task_run_starts)"

	runStartsSelectionCost = 10 * time.Millisecond

	runStartsRecordedLine = "record a version whose task run starts cannot be read"
	runStartsSlowLine     = "a task run starts pass ended while it read one version alone"
)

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

func seedRunStartsHistory(t *testing.T, db *store.Store, artifactID string, history []runStartsVersion) {
	t.Helper()
	if runStartsRead[int](t, db, `select count(*) from issues where key = 'RUN-1'`) == 0 {
		runStartsExec(t, db, `insert into projects (key, name, default_assignee) values ('RUN', 'RUN', 'alice@d.example')`)
		runStartsExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('RUN-1', 'RUN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'U')`)
	}
	runStartsExec(t, db, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'RUN-1', 'RUN', $1::text, $1::text || '.md', 'doc', false, '{"kind":"user","id":"alice"}')`, artifactID)
	for i, version := range history {
		addRunStartsVersion(t, db, artifactID, i+1, version)
	}
	for i, version := range history {
		storeRunStartsForm(t, db, artifactID, i+1, version)
	}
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
		runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
			select id, $3::jsonb from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number, version.stored)
	}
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
		case version.kind == runStartsUnparsed || version.kind == runStartsCorrupt:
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
	onStart    func(pgx.TraceQueryStartData)
}

func (r *runStartsTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.statements = append(r.statements, data)
	onStart := r.onStart
	r.mu.Unlock()
	if onStart != nil {
		onStart(data)
	}
	return ctx
}

func (r *runStartsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *runStartsTrace) watch(onStart func(pgx.TraceQueryStartData)) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onStart = onStart
	return len(r.statements)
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
		if strings.Contains(data.SQL, runStartsTextRead) {
			numbers := data.Args[1].([]int)
			for i, artifactID := range data.Args[0].([]string) {
				read = append(read, runStartsPosition{artifactID, numbers[i]})
			}
		}
	}
	return read
}

func runStartsSelections(statements []pgx.TraceQueryStartData) []int {
	var limits []int
	for _, data := range statements {
		if strings.Contains(data.SQL, runStartsSelection) {
			limits = append(limits, data.Args[4].(int))
		}
	}
	return limits
}

func tracedRunStarts(t *testing.T, db *store.Store) (*store.Store, *runStartsTrace) {
	t.Helper()
	trace := &runStartsTrace{}
	return store.TracedTestStoreForTest(t, db, trace), trace
}

func fillRunStarts(t *testing.T, ctx context.Context, filler *store.TaskRunStartsFiller, db *store.Store) (store.TaskRunStartsFill, error) {
	t.Helper()
	return filler.Fill(ctx, db.Pool, time.Now, time.Time{})
}

type runStartsClock struct {
	fake  *clocktest.Fake
	bound time.Duration
	cost  func(position runStartsPosition) time.Duration
}

func newRunStartsClock(bound time.Duration, cost func(runStartsPosition) time.Duration) runStartsClock {
	return runStartsClock{fake: clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)), bound: bound, cost: cost}
}

func (c runStartsClock) charge(data pgx.TraceQueryStartData) {
	switch {
	case strings.Contains(data.SQL, runStartsSelection):
		c.fake.Advance(runStartsSelectionCost)
	case strings.Contains(data.SQL, runStartsTextRead):
		var took time.Duration
		for _, position := range runStartsTextReads([]pgx.TraceQueryStartData{data}) {
			took += c.cost(position)
		}
		c.fake.Advance(took)
	}
}

func (c runStartsClock) pass(t *testing.T, filler *store.TaskRunStartsFiller, traced *store.Store, trace *runStartsTrace, also func(pgx.TraceQueryStartData)) (store.TaskRunStartsFill, []pgx.TraceQueryStartData, error) {
	t.Helper()
	deadline := c.fake.Now().Add(c.bound)
	ctx, cancel := c.fake.WithTimeout(testwait.Context(t), c.bound)
	defer cancel()
	mark := trace.watch(func(data pgx.TraceQueryStartData) {
		c.charge(data)
		if also != nil {
			also(data)
		}
	})
	fill, err := filler.Fill(ctx, traced.Pool, c.fake.Now, deadline)
	trace.watch(nil)
	return fill, trace.since(mark), err
}

func runStartsHeld(t *testing.T, db *store.Store) map[runStartsPosition]bool {
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `
		select v.artifact_id::text, v.number from artifact_versions v
		left join artifact_version_forms f on f.version_id = v.id
		where f.task_run_starts is not null
		   or exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[runStartsPosition]bool{}
	positions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runStartsPosition, error) {
		var position runStartsPosition
		err := row.Scan(&position.artifactID, &position.number)
		return position, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, position := range positions {
		held[position] = true
	}
	return held
}

func repeatRunStarts(count int, version runStartsVersion) []runStartsVersion {
	history := make([]runStartsVersion, count)
	for i := range history {
		history[i] = version
	}
	return history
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

func TestTheTaskRunStartsFillStoresWhatASaveStoresOverGeneratedHistories(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 8; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(seed, 7368))
			histories := map[string][]runStartsVersion{
				runStartsDoc(1): {
					{kind: runStartsUnparsed}, runStartsTask("review"),
					{kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review"),
					{kind: runStartsUnparsed}, {kind: runStartsNoTask},
				},
				runStartsDoc(2): {runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review"), runStartsTask("review")},
			}
			for document, documents := 3, 6+random.IntN(4); document < documents; document++ {
				histories[runStartsDoc(document)] = generateRunStartsHistory(random)
			}
			grown := runStartsDoc(90)
			histories[grown] = []runStartsVersion{
				{kind: runStartsCorrupt, tasks: []string{"review"}}, {kind: runStartsNoTask},
				runStartsTask("review").holding(`{"review": 3}`), runStartsTask("review"),
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				history := histories[artifactID]
				if artifactID == grown {
					history = history[:2]
				}
				seedRunStartsHistory(t, db, artifactID, history)
			}
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			trace.watch(func(data pgx.TraceQueryStartData) {
				if strings.Contains(data.SQL, runStartsValueWrite) {
					cancel()
				}
			})
			_, err := fillRunStarts(t, ctx, filler, traced)
			trace.watch(nil)
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("seed %d: the first pass, cut at its first value write, returned %v, want the cancel", seed, err)
			}
			for number := 3; number <= 4; number++ {
				addRunStartsVersion(t, db, grown, number, histories[grown][number-1])
				storeRunStartsForm(t, db, grown, number, histories[grown][number-1])
			}
			for pass := 1; ; pass++ {
				if pass > 20 {
					t.Fatalf("seed %d: the fill neither ended nor stalled after %d passes", seed, pass-1)
				}
				fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
				if err != nil {
					t.Fatalf("seed %d: pass %d: %v", seed, pass, err)
				}
				if fill.Ended || fill.Batches == 0 {
					break
				}
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				about := fmt.Sprintf("seed %d", seed)
				if artifactID == grown {
					about += ": a document with no plan task when the fill first read it, given a version with a plan task and its value and one with the same task and no value before the fill stored its values"
				}
				requireRunStarts(t, db, artifactID, histories[artifactID], nil, about)
			}
		})
	}
}

func TestAVersionAfterANewerSchemaVersionWithNoValueStaysOwedAndAPassThatStoresNothingIsNoProgress(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	behind := []runStartsVersion{runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")}
	other := repeatRunStarts(2, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(1), behind)
	seedRunStartsHistory(t, db, runStartsDoc(2), other)
	filler := &store.TaskRunStartsFiller{}
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Filled != 3 || fill.Batches == 0 {
		t.Fatalf("the first pass returned %+v, %v; want three versions filled and no end", fill, err)
	}
	requireRunStarts(t, db, runStartsDoc(1), behind, nil, "after the first pass")
	requireRunStarts(t, db, runStartsDoc(2), other, nil, "after the first pass: the pass's key moved on past the version it could not compute")
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false with version 3, after a newer-schema version with no value, holding no value")
	}
	fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
	if err != nil || fill.Ended || fill.Batches != 0 || fill.Filled != 0 || fill.Unreadable != 0 {
		t.Fatalf("the next pass returned %+v, %v; want no batch counted, nothing stored or recorded, and no end", fill, err)
	}
}

func TestATaskRunStartsPassStoresEveryOwedVersionItsTimeCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		seed     uint64
		versions int
		lowest   time.Duration
		spread   time.Duration
	}{
		{"reads of 3 s to 7.9 s, one version each", 11, 12, 3 * time.Second, 4900 * time.Millisecond},
		{"reads of 3 s to 7.9 s, another draw", 12, 12, 3 * time.Second, 4900 * time.Millisecond},
		{"reads of 10 ms to 300 ms, growing to 16 versions", 13, 30, 10 * time.Millisecond, 290 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(row.seed, 7368))
			costs := map[runStartsPosition]time.Duration{}
			var order []runStartsPosition
			for document := 1; document <= 2; document++ {
				seedRunStartsHistory(t, db, runStartsDoc(document), repeatRunStarts(row.versions, runStartsTask("review")))
				for number := 1; number <= row.versions; number++ {
					position := runStartsPosition{runStartsDoc(document), number}
					costs[position] = row.lowest + time.Duration(random.Int64N(int64(row.spread)))
					order = append(order, position)
				}
			}
			traced, trace := tracedRunStarts(t, db)
			clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration { return costs[position] })
			filler := &store.TaskRunStartsFiller{}
			for pass := 1; ; pass++ {
				if pass > 20 {
					t.Fatalf("seed %d: the fill had not ended after %d passes", row.seed, pass-1)
				}
				held := runStartsHeld(t, db)
				var covered []runStartsPosition
				var elapsed time.Duration
				for _, position := range order {
					if held[position] {
						continue
					}
					if elapsed += runStartsSelectionCost + costs[position]; elapsed >= clock.bound {
						break
					}
					covered = append(covered, position)
				}
				fill, statements, _ := clock.pass(t, filler, traced, trace, nil)
				after := runStartsHeld(t, db)
				for _, position := range covered {
					if !after[position] {
						t.Fatalf("seed %d: pass %d left version %d of %s owed, though its read ends within the pass after %v; costs %v",
							row.seed, pass, position.number, position.artifactID, covered, costs)
					}
				}
				if len(after) == len(held) && len(held) < len(order) {
					t.Fatalf("seed %d: pass %d stored nothing while versions were owed", row.seed, pass)
				}
				for _, limit := range runStartsSelections(statements) {
					if limit > 16 {
						t.Errorf("seed %d: pass %d selected %d versions for one read, want at most 16", row.seed, pass, limit)
					}
				}
				if pass == 1 && row.lowest < time.Second {
					if limits := runStartsSelections(statements); len(limits) < 5 || !slices.Equal(limits[:5], []int{1, 2, 4, 8, 16}) {
						t.Errorf("seed %d: the first pass's reads selected %v versions, want 1, 2, 4, 8 and 16 first", row.seed, limits)
					}
				}
				if fill.Ended {
					break
				}
			}
			for document := 1; document <= 2; document++ {
				requireRunStarts(t, db, runStartsDoc(document), repeatRunStarts(row.versions, runStartsTask("review")), nil, fmt.Sprintf("seed %d", row.seed))
			}
		})
	}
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

func TestATaskRunStartsPassWhoseSecondReadOutlastsItStillStoresItsFirst(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	history := repeatRunStarts(6, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(1), history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number%2 == 1 {
			return 10 * time.Second
		}
		return 21 * time.Second
	})
	requireEveryPassMoves(t, db, clock, &store.TaskRunStartsFiller{}, 8)
	requireRunStarts(t, db, runStartsDoc(1), history, nil, "after the 10 s and 21 s reads")
}

func TestATaskRunStartsPassThatRunsOutOfTimeInABatchRollsItBackAndTheProcessStoresItLater(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	history := repeatRunStarts(8, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(1), history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number <= 4 {
			return 100 * time.Millisecond
		}
		return 20 * time.Second
	})
	reads := requireEveryPassMoves(t, db, clock, &store.TaskRunStartsFiller{}, 12)
	firstPass := reads[0]
	if !slices.Contains(firstPass, runStartsPosition{runStartsDoc(1), 3}) {
		t.Fatalf("the first pass read %v, want versions 2 and 3 read in a batch after version 1's", firstPass)
	}
	requireRunStarts(t, db, runStartsDoc(1), history, nil, "after the passes")
	if len(reads) < 3 {
		t.Errorf("the fill ended after %d passes, want the first pass's second batch rolled back and stored by later passes", len(reads))
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestAVersionWhoseReadAloneOutlastsAPassStaysOwedAndTheOtherDocumentsAreFilled(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	slow := runStartsDoc(1)
	seedRunStartsHistory(t, db, slow, []runStartsVersion{runStartsTask("review"), {kind: runStartsNoTask}})
	others := repeatRunStarts(3, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(2), others)
	seedRunStartsHistory(t, db, runStartsDoc(3), others)
	clock := newRunStartsClock(10*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == slow && position.number == 1 {
			return 40 * time.Second
		}
		return time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	for pass := 1; pass <= 5; pass++ {
		fill, _, _ := clock.pass(t, filler, traced, trace, nil)
		if fill.Ended {
			t.Fatalf("pass %d ended the fill with the slow version still owed: %+v", pass, fill)
		}
		if pass >= 3 && (fill.Batches != 0 || fill.Filled != 0) {
			t.Errorf("pass %d, which found only the slow document's versions owed, returned %+v, want no batch and nothing filled", pass, fill)
		}
	}
	requireRunStarts(t, db, runStartsDoc(2), others, nil, "after five short passes")
	requireRunStarts(t, db, runStartsDoc(3), others, nil, "after five short passes")
	if got := runStartsShown(runStartsOutcomes(t, db, slow)); !slices.Equal(got, []string{"none", "none"}) {
		t.Errorf("the slow document holds %v, want no value and no record for the version whose read outlasts a pass and for the later version with no plan task", got)
	}
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false with the slow version holding no value")
	}
	warned := logs.Lines(runStartsSlowLine)
	if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, "artifact="+slow) ||
		!strings.Contains(warned, "version=1") || !strings.Contains(warned, "took=") {
		t.Errorf("warnings of the slow version = %q, want one WARN naming version 1 of %s and the time spent", warned, slow)
	}
}

func TestAValueAnotherWriterStoresBetweenTheFillsSelectionAndItsCommitStaysAsDoEarlierBuildsValues(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review"), runStartsTask("review").holding(`{"review": 9}`), runStartsTask("review"), runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	third := runStartsVersionID(t, db, document, 3)
	traced, trace := tracedRunStarts(t, db)
	stored := false
	trace.watch(func(data pgx.TraceQueryStartData) {
		if stored || !strings.Contains(data.SQL, runStartsValueWrite) || !slices.Contains(data.Args[0].([]string), third) {
			return
		}
		stored = true
		if _, err := db.Pool.Exec(testwait.Context(t), `insert into artifact_version_forms (version_id, task_run_starts) values ($1, '{"review": 7}')`, third); err != nil {
			t.Errorf("store version 3's value as another writer: %v", err)
		}
	})
	fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
	if err != nil || !fill.Ended || fill.Filled != 2 {
		t.Fatalf("the fill returned %+v, %v; want its end with versions 1 and 4 filled", fill, err)
	}
	if !stored {
		t.Fatal("the fill sent no value write for version 3")
	}
	got := runStartsOutcomes(t, db, document)
	if want := []string{`{"review":1}`, `{"review":9}`, `{"review":7}`, `{"review":9}`}; !slices.Equal(runStartsShown(got), want) {
		t.Errorf("values %v, want %v: the earlier build's 9 and the other writer's 7 unchanged, version 4 from the fill's version 3", runStartsShown(got), want)
	}
}

func runStartsShown(outcomes []runStartsOutcome) []string {
	shown := make([]string, len(outcomes))
	for i, outcome := range outcomes {
		shown[i] = outcome.String()
	}
	return shown
}

func TestAnUnreadableVersionWithNoValueIsRecordedAndTheNextVersionStartsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		history  []runStartsVersion
		recorded []int
	}{
		{"a plan_task text that does not parse, the next version in its batch",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review"), {kind: runStartsUnparsed}, {kind: runStartsNoTask}}, nil},
		{"a plan_task text that does not parse, read in an earlier batch than the next version",
			[]runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")}, nil},
		{"a text the build cannot get",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review")}, nil},
		{"recorded by an earlier pass",
			[]runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), {kind: runStartsUnparsed}, runStartsTask("review")}, []int{2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			seedRunStartsHistory(t, db, document, row.history)
			for _, number := range row.recorded {
				runStartsExec(t, db, `insert into task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
					select id, artifact_id, number, 'unreadable' from artifact_versions where artifact_id = $1 and number = $2`, document, number)
			}
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended {
				t.Fatalf("the fill returned %+v, %v; want its end with the unreadable versions recorded and not counted", fill, err)
			}
			requireRunStarts(t, db, document, row.history, nil, row.name)
			if runStartsOwed(t, db) {
				t.Error("TaskRunStartsOwed reads true with only recorded unreadable versions holding no value")
			}
		})
	}
}

func TestAnOwedVersionAfterAnUnreadableVersionThatHoldsAValueContinuesFromThatValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unreadable runStartsVersion
		recorded   bool
	}{
		{"a text the build cannot get", runStartsVersion{kind: runStartsCorrupt, tasks: []string{"review"}, stored: `{"review": 7}`}, false},
		{"a plan_task text that does not parse", runStartsVersion{kind: runStartsUnparsed, stored: `{"review": 7}`}, false},
		{"a plan_task text that does not parse, recorded before its value was stored", runStartsVersion{kind: runStartsUnparsed, stored: `{"review": 7}`}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			history := []runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), row.unreadable, runStartsTask("review")}
			seedRunStartsHistory(t, db, document, history)
			if row.recorded {
				runStartsExec(t, db, `insert into task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
					select id, artifact_id, number, 'unreadable' from artifact_versions where artifact_id = $1 and number = 2`, document)
			}
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
				t.Fatalf("the fill returned %+v, %v; want its end with version 3 filled", fill, err)
			}
			if got := runStartsOutcomes(t, db, document)[2].String(); got != `{"review":7}` {
				t.Errorf("version 3 holds %s, want {\"review\":7}: it continues from the value version 2 holds, though version 2's text does not read", got)
			}
		})
	}
}

func TestAnEmptyVersionStoresAnEmptyValueAndTheNextVersionStartsAgain(t *testing.T) {
	t.Parallel()
	for _, history := range [][]runStartsVersion{
		{{kind: runStartsEmpty}, runStartsTask("review")},
		{runStartsTask("review"), {kind: runStartsEmpty}, runStartsTask("review")},
	} {
		t.Run(fmt.Sprint(history), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStartsHistory(t, db, runStartsDoc(1), history)
			if !runStartsOwed(t, db) {
				t.Fatal("TaskRunStartsOwed reads false with an empty version holding no value")
			}
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != int64(len(history)) {
				t.Fatalf("the fill returned %+v, %v; want its end with every version filled", fill, err)
			}
			requireRunStarts(t, db, runStartsDoc(1), history, nil, "an empty version")
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's process-wide schema manifest (pmdoc.UseManifestForTest) to act as a build that reads a newer schema.
func TestAVersionInANewerSchemaIsLeftUncountedAndABuildThatReadsItFillsIt(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}}
	seedRunStartsHistory(t, db, document, history)
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 0 {
		t.Fatalf("the fill returned %+v, %v; want its end with version 1 filled and nothing recorded", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, "none"}) {
		t.Fatalf("values %v, want version 1's and none for the newer-schema version 2, which is not recorded", got)
	}
	newer, err := pmdoc.ManifestAsOfForTest(pmdoc.SchemaVersion() + 1)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(newer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false in a build that reads version 2's schema")
	}
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the fill of a build that reads the newer schema returned %+v, %v; want its end with version 2 filled", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, `{"review":1}`}) {
		t.Errorf("values %v, want version 2 filled from version 1 by the build that reads its schema", got)
	}
}

func TestTheTaskRunStartsEndReadSaysOwedForVersionsWrittenBehindThePassAndAfterTheEnd(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	ctx := testwait.Context(t)
	first, second := runStartsDoc(1), runStartsDoc(2)
	task := runStartsTask("review").text()
	seedRunStartsHistory(t, db, first, repeatRunStarts(2, runStartsTask("review")))
	seedRunStartsHistory(t, db, second, repeatRunStarts(3, runStartsTask("review")))
	third := runStartsVersionID(t, db, second, 3)
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	var saved map[string]int
	wrote := false
	trace.watch(func(data pgx.TraceQueryStartData) {
		if wrote || !strings.Contains(data.SQL, runStartsValueWrite) || !slices.Contains(data.Args[0].([]string), third) {
			return
		}
		wrote = true
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if saved, err = versions.TaskRunStartsForWrite(ctx, tx, second, 4, task, nil); err != nil {
			t.Error(err)
			return
		}
		statement, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Args: []any{second, 4},
			Markdown: task, SchemaVersion: pmdoc.SchemaVersion(), TaskRunStarts: saved,
		})
		if err == nil {
			_, err = tx.Exec(ctx, statement, args...)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, first, task)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Errorf("save version 4 of the second document and write version 3 of the first: %v", err)
		}
	})
	fill, err := fillRunStarts(t, ctx, filler, traced)
	trace.watch(nil)
	if err != nil || fill.Ended || !wrote {
		t.Fatalf("the pass with versions written behind it returned %+v, %v (written %t); want no end", fill, err, wrote)
	}
	if saved != nil {
		t.Errorf("the save of version 4, before the fill committed version 3, stored %v, want none", saved)
	}
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with version 3 of the first document and version 4 of the second holding no value")
	}

	mark := trace.watch(nil)
	if fill, err := fillRunStarts(t, ctx, filler, traced); err != nil || !fill.Ended || fill.Filled != 2 {
		t.Fatalf("the next pass returned %+v, %v; want its end with the two versions filled", fill, err)
	}
	if got, want := runStartsTextReads(trace.since(mark)), []runStartsPosition{{first, 3}, {second, 4}}; !slices.Equal(got, want) {
		t.Errorf("the next pass read the text of %v, want only %v", got, want)
	}
	requireRunStarts(t, db, first, repeatRunStarts(3, runStartsTask("review")), nil, "a version written behind the pass")
	requireRunStarts(t, db, second, repeatRunStarts(4, runStartsTask("review")), nil, "a version saved between the fill's read and its commit")

	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 5, $2)`, second, task)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with a version written after the end holding no value")
	}
	mark = trace.watch(nil)
	if fill, err := fillRunStarts(t, ctx, filler, traced); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the pass after the end returned %+v, %v; want its end with the new version filled", fill, err)
	}
	if got, want := runStartsTextReads(trace.since(mark)), []runStartsPosition{{second, 5}}; !slices.Equal(got, want) {
		t.Errorf("the pass after the end read the text of %v, want only %v", got, want)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true once the version written after the end holds its value")
	}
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

func TestATaskRunStartsFillCancelledInABatchKeepsEveryCommittedValueAndReadsOnlyOwedText(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(seed, 14769))
			histories := map[string][]runStartsVersion{
				runStartsDoc(1): repeatRunStarts(40, runStartsTask("review")),
				runStartsDoc(2): repeatRunStarts(6, runStartsTask("review").holding(`{"review": 1}`)),
				runStartsDoc(3): generateRunStartsHistory(random),
				runStartsDoc(4): repeatRunStarts(30, runStartsTask("review", "merge")),
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				seedRunStartsHistory(t, db, artifactID, histories[artifactID])
			}
			ids := map[string]runStartsPosition{}
			for artifactID, history := range histories {
				for number := 1; number <= len(history); number++ {
					ids[runStartsVersionID(t, db, artifactID, number)] = runStartsPosition{artifactID, number}
				}
			}
			written := map[string]map[int]string{}
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			for run := 1; ; run++ {
				if run > 40 {
					t.Fatalf("seed %d: the fill had not ended after %d runs", seed, run-1)
				}
				before, owed := runStartsSnapshot(t, db), runStartsFirstOwed(t, db)
				shape, at := runStartsValueWrite, 2
				if run > 1 {
					shapes := []string{runStartsTextRead, runStartsValueWrite, runStartsSelection}
					shape, at = shapes[random.IntN(len(shapes))], 1+random.IntN(4)
				}
				ctx, cancel := context.WithCancel(testwait.Context(t))
				var cut []string
				seen := 0
				mark := trace.watch(func(data pgx.TraceQueryStartData) {
					if strings.Contains(data.SQL, shape) {
						if seen++; seen == at {
							if shape == runStartsValueWrite {
								cut = data.Args[0].([]string)
							}
							cancel()
						}
					}
				})
				_, err := fillRunStarts(t, ctx, filler, traced)
				trace.watch(nil)
				cancel()
				after := runStartsSnapshot(t, db)
				for position, value := range before {
					if got := after[position]; got != value {
						t.Errorf("seed %d: run %d changed version %d of %s from %s to %s", seed, run, position.number, position.artifactID, value, got)
					}
				}
				for _, position := range runStartsTextReads(trace.since(mark)) {
					if first, owes := owed[position.artifactID]; !owes || position.number < first {
						t.Errorf("seed %d: run %d read the text of version %d of %s, whose first owed version was %d (owes: %t)",
							seed, run, position.number, position.artifactID, first, owes)
					}
				}
				if err == nil {
					break
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d: run %d: %v", seed, run, err)
				}
				if len(cut) != 0 {
					position := ids[cut[0]]
					value := fmt.Sprintf(`{"review": %d}`, 900+run)
					runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts) values ($1, $2::jsonb)
						on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, cut[0], value)
					if written[position.artifactID] == nil {
						written[position.artifactID] = map[int]string{}
					}
					written[position.artifactID][position.number] = value
				}
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				requireRunStarts(t, db, artifactID, histories[artifactID], written[artifactID], fmt.Sprintf("seed %d", seed))
			}
		})
	}
}

func TestAOneVersionReadRecordsTheErrorOfItsFirstReconstruction(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{{kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number == 1 {
			return 20 * time.Second
		}
		return time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	fill, _, err := clock.pass(t, &store.TaskRunStartsFiller{}, traced, trace, nil)
	if err != nil || !fill.Ended || fill.Unreadable != 1 || fill.Filled != 1 {
		t.Fatalf("a 30 s pass whose first version takes 20 s to reconstruct returned %+v, %v; want its end with version 1 recorded and version 2 filled", fill, err)
	}
	requireRunStarts(t, db, document, history, nil, "after one pass")
}

func TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, repeatRunStarts(40, runStartsTask("review")))
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, document)
	traced, trace := tracedRunStarts(t, db)
	reached, release := make(chan struct{}), make(chan struct{})
	reads := 0
	trace.watch(func(data pgx.TraceQueryStartData) {
		if strings.Contains(data.SQL, runStartsTextRead) {
			if reads++; reads == 3 {
				close(reached)
				<-release
			}
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
		done <- err
	}()
	testwait.Receive(t, "the second batch's second read", reached)
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, lockErr := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 and v.number = 2 for update of f nowait`, document)
	_ = locker.Rollback(ctx)
	close(release)
	if err := testwait.Receive(t, "the fill to end", done); err != nil {
		t.Fatal(err)
	}
	if lockErr != nil {
		t.Errorf("the batch held version 2's form row, read in its first page, while it read its second: %v", lockErr)
	}
	requireRunStarts(t, db, document, repeatRunStarts(40, runStartsTask("review")), nil, "a run across the batch's pages")
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the report of the unreadable version.
func TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	broken, taskless := runStartsDoc(2), runStartsDoc(3)
	seedRunStartsHistory(t, db, runStartsDoc(1), repeatRunStarts(3, runStartsTask("review")))
	seedRunStartsHistory(t, db, broken, []runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review")})
	seedRunStartsHistory(t, db, taskless, []runStartsVersion{{kind: runStartsWithoutMarker}, {kind: runStartsNoTask}})
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	filler := &store.TaskRunStartsFiller{}
	fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
	if err != nil || !fill.Ended || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want its end with one unreadable version recorded", fill, err)
	}
	reported := logs.Lines(runStartsRecordedLine)
	if strings.Count(reported, "\n") != 1 || !strings.Contains(reported, "artifact="+broken) || !strings.Contains(reported, "version=2") {
		t.Fatalf("reports of the unreadable version = %q, want one naming version 2 of %s", reported, broken)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, taskless)); !slices.Equal(got, []string{"{}", "{}"}) {
		t.Errorf("the history with no plan_task text, one that does not parse among it, holds %v, want an empty value for each version", got)
	}
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only the recorded unreadable version lacking its value")
	}

	traced, trace := tracedRunStarts(t, db)
	fill, err = fillRunStarts(t, testwait.Context(t), filler, traced)
	if err != nil || !fill.Ended || fill.Batches != 0 {
		t.Fatalf("a later start returned %+v, %v; want its end with no batch", fill, err)
	}
	if read := runStartsTextReads(trace.since(0)); len(read) != 0 {
		t.Errorf("a later start read the text of %v", read)
	}
	if again := logs.Lines(runStartsRecordedLine); again != reported {
		t.Errorf("a later start reported the unreadable version again: %q", again)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the unreadable version's report.
func TestAnUnreadableVersionsRecordAndReportHoldNoDocumentText(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	const marker = "MARKER-4417"
	seedRunStartsHistory(t, db, runStartsDoc(1), []runStartsVersion{runStartsTask("review")})
	addRunStartsVersion(t, db, runStartsDoc(1), 2, runStartsVersion{kind: runStartsNoTask})
	runStartsExec(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`,
		runStartsDoc(1), ":::plan_task{#review steps=\"tester\" merges=\""+marker+"\"}\nReview the change.\n:::\n")
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want one unreadable version", fill, err)
	}
	stored := runStartsRead[string](t, db, `select error from task_run_starts_fill_unreadable`)
	if strings.Contains(stored, marker) || strings.Contains(logs.String(), marker) {
		t.Errorf("the unreadable version's record %q or the log carries its text:\n%s", stored, logs.String())
	}
}

func TestTaskRunStartsOwedCountsAVersionWithATextThisBuildReadsAndNoValue(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, {kind: runStartsBinary}, {kind: runStartsNewer, tasks: []string{"review"}}})
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false over versions that hold no value")
	}
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}' from artifact_versions where artifact_id = $1 and number = 1`, document)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with an unreadable version not yet recorded")
	}
	runStartsExec(t, db, `insert into task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select id, artifact_id, number, 'unreadable' from artifact_versions where artifact_id = $1 and number = 2`, document)
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only a recorded unreadable version, a version with no text and a newer-schema version holding no value")
	}
	addRunStartsVersion(t, db, document, 5, runStartsVersion{kind: runStartsEmpty})
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false for an empty version with no value")
	}
}
