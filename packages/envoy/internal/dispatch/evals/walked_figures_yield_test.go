package evals

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// walked_figures_yield_test.go holds the checks of the fold of the figures of the days a pass's
// walks wrote (foldWalked), each project's fold a batch that yields to a person's write
// (watchedBatch, flip_yield.go), and of the marks that leave to the refold what a yield left
// unfolded (markWalked).

// walkedMarked is the message of the line markWalked logs.
const walkedMarked = "dispatch: the eval day-row refresher marked stale the cuts of the walked figures a person's write left unfolded"

// walkedStatement is the step of a project's fold of its walked figures the line of its rollback
// names (foldFiguresOfDays).
const walkedStatement = "its fold's transaction"

// figureTables is what a fold of the walked figures a person's write rolled back leaves as the
// write found it.
var figureTables = []string{"eval_range_figures", "eval_day_figures"}

// logsFolded matches a statement of a project's fold of its walked figures that logs a change of
// an eval whose figures it folded again (foldFiguresOfDays), its transaction's last statements,
// after its writes: of project and of evalID, or of any where either is empty.
func logsFolded(project, evalID string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select eval_days_change_log($1, $2, $3::date, $4::date)") && len(data.Args) > 1 &&
			(project == "" || data.Args[0] == project) && (evalID == "" || data.Args[1] == evalID)
	}
}

// readsFigureScope matches the read of how far project's figures are folded (readFigureScope),
// with which a project's fold of its walked figures begins in its transaction (refoldProject).
func readsFigureScope(project string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select through from eval_figures_built where project_key = $2") && len(data.Args) > 1 &&
			data.Args[1] == project
	}
}

// newWalkedFiguresRig is a refresher over the delivery and Legion histories (seedHistories),
// settled, and its clock then moved a UTC day on: its next pass's walks write the new day's rows of
// the delivery walk and of the Legion walk, and its fold of the walked figures then folds them
// again into several projects' figures (foldWalked), each project in a transaction of its own.
func newWalkedFiguresRig(t *testing.T) *refresherRig {
	t.Helper()
	r := newRefresherRig(t)
	r.seedHistories(t)
	r.settle(t)
	r.now = r.now.Add(24 * time.Hour)
	return r
}

// walkedFold is what a fold of the walked figures logged (foldFiguresOfDays): the projects whose
// figures it folded again, in the order it folded them, and the last eval of each it logged a
// change of, its transaction's last statement.
type walkedFold struct {
	projects []string
	last     map[string]string
}

// foldLogs is a tracer (storetest.TracedStore) that records each change the fold of the walked
// figures logs (logsFolded).
type foldLogs struct {
	mu   sync.Mutex
	fold walkedFold
}

func (f *foldLogs) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !logsFolded("", "")(data) {
		return ctx
	}
	project, _ := data.Args[0].(string)
	evalID, _ := data.Args[1].(string)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.fold.projects, project) {
		f.fold.projects = append(f.fold.projects, project)
	}
	f.fold.last[project] = evalID
	return ctx
}

func (f *foldLogs) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// logged is what f recorded.
func (f *foldLogs) logged() walkedFold {
	f.mu.Lock()
	defer f.mu.Unlock()
	return walkedFold{projects: slices.Clone(f.fold.projects), last: maps.Clone(f.fold.last)}
}

// walkedFoldOf is the fold of the walked figures of the next pass of a rig of newWalkedFiguresRig
// that no write reaches: a rig of its own, which runs the same pass as each check's.
func walkedFoldOf(t *testing.T) walkedFold {
	t.Helper()
	r := newWalkedFiguresRig(t)
	logs := &foldLogs{fold: walkedFold{last: map[string]string{}}}
	r.registry = r.tracedStore(t, logs)
	r.passOf(t, refresherPage, &gapBatch{})
	fold := logs.logged()
	if len(fold.projects) < 2 {
		t.Fatalf("the fold of the walked figures folded the figures of %v, and the check needs two projects or more", fold.projects)
	}
	return fold
}

// figuresOf is the rows of figures (storedFigures, truthFigures) of project's own figures.
func figuresOf(figures map[string]figureRow, project string) map[string]figureRow {
	of := map[string]figureRow{}
	for line, row := range figures {
		if strings.HasPrefix(line, "range "+project+" ") || strings.HasPrefix(line, "day "+project+" ") {
			of[line] = row
		}
	}
	return of
}

// expectWalkedLine checks that line, of a fold of the walked figures held back or rolled back for
// a person's write, names the batch and project's fold, and no rebuild, and the write's channel
// and project.
func expectWalkedLine(t *testing.T, what string, line map[string]slog.Value, project string) {
	t.Helper()
	if line["batch"].String() != batchWalkedFigures || line["check_walk"].String() != project ||
		line["channel"].String() != delivery.SettingsChannel || line["project"].String() != "" {
		t.Errorf("%s names the batch %q of %q, the channel %q and project %q; want %q of %q, %q and none",
			what, line["batch"], line["check_walk"], line["channel"], line["project"], batchWalkedFigures, project, delivery.SettingsChannel)
	}
	if rebuild, ok := line["rebuild"]; ok {
		t.Errorf("%s names the rebuild %v, and a fold of the walked figures is of none", what, rebuild)
	}
}

// expectWalkedMarks checks that each cut of stale (staleFiguresOf), whose stored figures a fold of
// the walked figures left unfolded, holds a mark of marks that owes its first paint and names each
// eval stale there (markWalked), and that the line of the marks (walkedMarked) counts every mark
// of marks, which only markWalked wrote.
func expectWalkedMarks(t *testing.T, what string, marks map[staleCut]cutMark, stale map[staleCut]map[string]bool, line map[string]slog.Value) {
	t.Helper()
	if len(stale) == 0 {
		t.Errorf("%s: no cut's stored figures were left unfolded, and the check needs some", what)
	}
	for _, cut := range slices.SortedFunc(maps.Keys(stale), compareStaleCuts) {
		evals := slices.Sorted(maps.Keys(stale[cut]))
		mark, held := marks[cut]
		switch {
		case !held:
			t.Errorf("%s: the cut %q of %s, whose stored figures of %v were left unfolded, is not marked", what, cut.repo, cut.project, evals)
		case mark.ready != nil:
			t.Errorf("%s: the mark of the cut %q of %s owes no first paint (%s)", what, cut.repo, cut.project, mark)
		case mark.evals != nil && slices.ContainsFunc(evals, func(evalID string) bool { return !slices.Contains(mark.evals, evalID) }):
			t.Errorf("%s: the mark of the cut %q of %s (%s) does not name each of %v, whose stored figures were left unfolded", what, cut.repo, cut.project, mark, evals)
		}
	}
	if cuts := line["cuts"]; cuts.Kind() != slog.KindInt64 || cuts.Int64() != int64(len(marks)) {
		t.Errorf("%s: the line of the marks counts %v cuts, and %d are marked", what, cuts, len(marks))
	}
	if projects := line["projects"]; projects.Kind() != slog.KindInt64 || projects.Int64() < 1 {
		t.Errorf("%s: the line of the marks counts %v projects, want how many the fold left", what, projects)
	}
}

// expectRefoldedAfter makes the pass after one whose fold of the walked figures a person's write
// held back or rolled back, with no write waiting, and checks that it folds every mark again: no
// mark is left, and every project's stored figures are the fold of their rows.
func (r *refresherRig) expectRefoldedAfter(t *testing.T, what string) {
	t.Helper()
	r.passOf(t, refresherPage, &gapBatch{})
	expectTruth(t, "the pass after "+what, r.storedFigures(t), r.truthFigures(t))
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the pass after %s left the cuts %v marked, want its refold done", what, marks)
	}
}

// TestAPersonsWriteCancelsAFoldOfTheWalkedFiguresInFlight: over the settled delivery and Legion
// histories, a pass of the next UTC day writes the new day's rows in its walks and then folds them
// again into each project's figures, a project a transaction (foldWalked), and a person's write
// arrives in the second project's fold (walkedFoldOf, the same pass with no write), once the first
// has committed, a case for each step: its first read, of how far its figures are folded; a
// statement of its transaction once it has written them, the first change it logs; and, once the
// last statement of its transaction has answered, its check before the commit. The write cancels
// the fold: the pass ends yielded, the stored figures are as they were when the write arrived, the
// first project's the fold of its rows, one line logs the rollback, naming the second project, and
// none a fold held back; every cut whose stored figures the pass left unfolded, of the second
// project and of each after it, is marked stale naming the evals they moved, and no cut of the
// first project is. The pass after it, with no write, folds the marks again, and every project's
// stored figures are the fold of their rows. Red where the fold runs under no watch: the second
// project's fold commits, and the write holds the next project's fold back instead. Not parallel:
// it reads the default logger's records.
func TestAPersonsWriteCancelsAFoldOfTheWalkedFiguresInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	fold := walkedFoldOf(t)
	first, second := fold.projects[0], fold.projects[1]
	for _, point := range []struct {
		name    string
		arm, at func(pgx.TraceQueryStartData) bool
		after   bool
	}{
		{name: "the second project's first read", arm: logsFolded(first, ""), at: readsFigureScope(second)},
		{name: "the second project's transaction", at: logsFolded(second, "")},
		{name: "the second project's check before the commit", at: logsFolded(second, fold.last[second]), after: true},
	} {
		t.Run(point.name, func(t *testing.T) {
			r := newWalkedFiguresRig(t)
			r.writes = NewPersonWrites()
			var before map[string]string
			var beforeErr error
			arrival := &writeArrival{writes: r.writes, arm: point.arm, at: point.at, after: point.after, guard: testwait.Context(t),
				before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, figureTables) }}
			r.registry = r.tracedStore(t, arrival)
			seen := len(recorder.Records())
			report := r.passOf(t, refresherPage, &gapBatch{})
			if !arrival.fired() || beforeErr != nil || before == nil {
				t.Fatalf("the write arrived at %s %t, the stored figures read as it did: %v", point.name, arrival.fired(), beforeErr)
			}
			if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
				t.Errorf("at %s a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
					point.name, cancels, unwatched, stuck)
			}
			if !report.yielded || !report.walksLeft {
				t.Errorf("the pass whose fold a person's write arrived in at %s left yielded %t and work left %t; want both", point.name,
					report.yielded, report.walksLeft)
			}
			records := recorder.Records()[seen:]
			held, rolled, marked := logLines(records, batchHeld), logLines(records, batchRolledBack), logLines(records, walkedMarked)
			if len(held) != 0 || len(rolled) != 1 || len(marked) != 1 {
				t.Fatalf("the pass whose fold a person's write arrived in at %s logged %d lines of a batch held back, %d of one rolled back and %d of marks; want none, 1 and 1",
					point.name, len(held), len(rolled), len(marked))
			}
			expectWalkedLine(t, "the rollback's line", rolled[0], second)
			if statement := rolled[0]["statement"].String(); statement != walkedStatement {
				t.Errorf("the rollback's line names the statement %q, want %q", statement, walkedStatement)
			}
			expectRollbackTimes(t, "the fold's rollback", rolled[0])
			after, err := tablesText(t.Context(), r.database.Pool, figureTables)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tablesDiffer(after, before) {
				t.Errorf("the fold a person's write arrived in at %s ran on: %s", point.name, line)
			}
			stored, truth := r.storedFigures(t), r.truthFigures(t)
			expectTruth(t, "the stored figures of "+first+", folded before the write arrived", figuresOf(stored, first), figuresOf(truth, first))
			stale := staleFiguresOf(t, stored, truth)
			if !slices.ContainsFunc(slices.Collect(maps.Keys(stale)), func(cut staleCut) bool { return cut.project == second }) {
				t.Errorf("no stored figure of %s, whose fold the write rolled back at %s, was left unfolded", second, point.name)
			}
			marks := r.staleMarks(t)
			expectWalkedMarks(t, "after the cancel at "+point.name, marks, stale, marked[0])
			for cut, mark := range marks {
				if cut.project == first {
					t.Errorf("the cut %q of %s, whose fold committed before the write arrived, is marked (%s)", cut.repo, first, mark)
				}
			}
			if t.Failed() {
				return
			}

			r.expectRefoldedAfter(t, "the cancel at "+point.name)
			t.Logf("the rollback's line: %v; the marks' line: %v", rolled[0], marked[0])
		})
	}
}

// TestAPersonsWriteThatWaitsHoldsTheFoldOfTheWalkedFiguresBack: over the settled delivery and
// Legion histories, a pass of the next UTC day writes the new day's rows in its walks, and a
// person's write arrives once its last daily write, the last project's record of its unowned-p0
// row, has answered: a statement no watch runs, so the write waits on the pass's signal, and the
// fold of the walked figures is the pass's next work (foldWalked). Its first project's fold takes
// the write and begins nothing: the pass ends yielded, the stored figures as they were when the
// write arrived, and it logs one line that it held the fold back, naming the batch, the first
// project and how long the write had waited, and none that it rolled one back; every cut whose
// stored figures the walks' rows moved is marked stale naming the evals they moved, its first paint
// owed. The pass after it, with no write waiting, folds the marks again, and every project's stored
// figures are the fold of their rows. Red where the fold of the walked figures takes no write that
// waits as it would begin: its watch takes the write at once and rolls the first project's fold
// back. Not parallel: it reads the default logger's records.
func TestAPersonsWriteThatWaitsHoldsTheFoldOfTheWalkedFiguresBack(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newWalkedFiguresRig(t)
	projects, err := r.registry.Projects(t.Context())
	if err != nil || len(projects) == 0 {
		t.Fatalf("read the projects: %v (%v)", err, projects)
	}
	last, unowned := projects[len(projects)-1], recordsWalk(walkUnowned)
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	recordsLast := func(data pgx.TraceQueryStartData) bool {
		return unowned(data) && len(data.Args) > 1 && data.Args[1] == last
	}
	arrival := &writeArrival{writes: r.writes, at: recordsLast, after: true, guard: testwait.Context(t),
		before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, figureTables) }}
	r.registry = r.tracedStore(t, arrival)
	seen := len(recorder.Records())
	report := r.passOf(t, refresherPage, &gapBatch{})
	if !arrival.fired() || beforeErr != nil || before == nil {
		t.Fatalf("the write arrived at %s's record of its unowned-p0 row %t, the stored figures read as it did: %v", last, arrival.fired(), beforeErr)
	}
	if cancels, unwatched, _ := arrival.counts(); cancels != 0 || unwatched != 1 {
		t.Errorf("the write arrived at %d statements a watch cancelled and %d no watch ran; want none and 1, the record of the unowned-p0 row", cancels, unwatched)
	}
	if !report.yielded || !report.walksLeft {
		t.Errorf("the pass that held its fold of the walked figures back left yielded %t and work left %t; want both", report.yielded, report.walksLeft)
	}
	records := recorder.Records()[seen:]
	held, rolled, marked := logLines(records, batchHeld), logLines(records, batchRolledBack), logLines(records, walkedMarked)
	if len(held) != 1 || len(rolled) != 0 || len(marked) != 1 {
		t.Fatalf("the pass whose fold of the walked figures met a person's write waiting logged %d lines of a batch held back, %d of one rolled back and %d of marks; want 1, none and 1",
			len(held), len(rolled), len(marked))
	}
	after, err := tablesText(t.Context(), r.database.Pool, figureTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the pass that held its fold of the walked figures back wrote: %s", line)
	}
	marks := r.staleMarks(t)
	expectWalkedMarks(t, "after the fold held back", marks, staleFiguresOf(t, r.storedFigures(t), r.truthFigures(t)), marked[0])
	if len(marks) > 0 {
		expectWalkedLine(t, "the line of the fold held back", held[0], slices.MinFunc(slices.Collect(maps.Keys(marks)), compareStaleCuts).project)
	}
	if known, ok := held[0]["known_ms"]; !ok || known.Kind() != slog.KindFloat64 || known.Float64() < 0 {
		t.Errorf("the line of the fold held back states known_ms %v (held %t), want how long the write had waited", known, ok)
	}
	if t.Failed() {
		return
	}

	r.expectRefoldedAfter(t, "the fold held back")
	t.Logf("the line of the fold held back: %v; the marks' line: %v", held[0], marked[0])
}

// TestACancelledFoldOfAWalksWholeSpanLeavesItToTheRefold: over the settled delivery history, its
// rows standing under its two projects' own keys (newSettingsRigByIssue), every day of the delivery
// evals of both projects is moved away from what its input builds, as a build whose rules differ
// leaves them, and a pass folds their figures; the delivery walk is then begun again in the open,
// and one pass walks the whole history again, which moves every one of those days back, so its fold
// of the walked figures folds a span of the whole history for each project (foldWalked). A
// person's write arrives in the first project's fold, at the first change it logs, once it has
// written its figures: the fold rolls back, and every cut whose stored figures it left unfolded, of
// that project and of the project after it, which the cancel never reached, is marked stale naming
// the evals they moved. So the same pass's read of the change log, whose changes of the walk span
// the whole history, folds none of those days in a transaction of its own, as it would in one
// transaction of each project that watches for no write (refoldChanged): it leaves them to the
// refold's batches (leaveToRefolds). The pass after it, with no write, folds the marks again, and
// every cut's stored figures are the fold of its rows. Red where a cancel marks no cut: the read of
// the change log folds the whole span itself. Not parallel: it reads the default logger's records.
func TestACancelledFoldOfAWalksWholeSpanLeavesItToTheRefold(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r, deliveries := newSettingsRigByIssue(t, openWalkBatch)
	projects := []string{deliveries.Project, deliveries.SecondProject}
	var evalIDs []string
	for _, project := range projects {
		for _, slug := range deliveryDaySlugs {
			evalIDs = append(evalIDs, EvalID(project, slug))
		}
	}
	const counted = `project_key = any($1) and eval_id = any($2) and writer = 'computation' and n > 0`
	if n := r.count(t, `select count(distinct project_key) from eval_days where `+counted, projects, evalIDs); n != len(projects) {
		t.Fatalf("%d of the projects %v hold a delivery row with a count, and the check needs each to", n, projects)
	}
	days := r.count(t, `select count(distinct day) from eval_days where `+counted, []string{deliveries.Project}, evalIDs)
	if days < 2 {
		t.Fatalf("%s's delivery rows hold a count on %d days, and the check needs a span of several", deliveries.Project, days)
	}
	r.exec(t, "move every day of the delivery evals of both projects", `
		update eval_days set n = n + 5, sum = coalesce(sum, 0) + 5, updated_at = now() where `+counted, projects, evalIDs)
	r.pass(t)
	expectTruth(t, "once the moved days' figures are folded", r.storedFigures(t), r.truthFigures(t))
	r.exec(t, "begin the delivery walk again in the open", `update eval_days_walks set next_day = null where family = $1 and project_key = ''`, walkDelivery)

	r.writes = NewPersonWrites()
	var cancelled string
	logs := logsFolded("", "")
	arrival := &writeArrival{writes: r.writes, guard: testwait.Context(t), at: func(data pgx.TraceQueryStartData) bool {
		if !logs(data) {
			return false
		}
		cancelled, _ = data.Args[0].(string)
		return true
	}}
	trace := &figureTransactions{open: map[*pgx.Conn]int{}, atMove: func() {}}
	r.registry = r.tracedStore(t, multitracer.New(trace, arrival))
	seen := len(recorder.Records())
	report := r.passOf(t, refresherPage, &gapBatch{})
	if !arrival.fired() {
		t.Fatal("the pass's fold of the walked figures logged no change, and the check needs the write to arrive at one")
	}
	if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
		t.Errorf("a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none", cancels, unwatched, stuck)
	}
	walked := 0
	for day := range report.days {
		if day.family == walkDelivery && day.project == deliveries.Project {
			walked++
		}
	}
	if walked < days || !report.yielded {
		t.Fatalf("the pass walked %d days of %s's delivery rows and left yielded %t; the check needs every one of the %d days it moved walked, and the pass yielded",
			walked, deliveries.Project, report.yielded, days)
	}
	folds, rows := 0, 0
	for _, transaction := range trace.transactions() {
		wrote := false
		for _, statement := range transaction.statements {
			if project, _ := statement.args[0].(string); transaction.changes && slices.Contains(projects, project) {
				wrote, rows = true, rows+rowsIn(statement.args)
			}
		}
		if wrote {
			folds++
		}
	}
	if folds != 0 {
		t.Errorf("the read of the change log folded the walked days of %v in %d transactions of %d stored rows; want none, every day left to the refold", projects, folds, rows)
	}
	records := recorder.Records()[seen:]
	rolled, marked := logLines(records, batchRolledBack), logLines(records, walkedMarked)
	if len(rolled) != 1 || len(marked) != 1 {
		t.Fatalf("the pass logged %d lines of a batch rolled back and %d of marks; want 1 and 1", len(rolled), len(marked))
	}
	expectWalkedLine(t, "the rollback's line", rolled[0], cancelled)
	stale := staleFiguresOf(t, r.storedFigures(t), r.truthFigures(t))
	expectWalkedMarks(t, "after the cancel", r.staleMarks(t), stale, marked[0])
	if !slices.ContainsFunc(slices.Collect(maps.Keys(stale)), func(cut staleCut) bool { return cut.project != cancelled }) {
		t.Errorf("no stored figure of a project after %s, whose fold the write rolled back, was left unfolded, and the check needs one", cancelled)
	}
	if t.Failed() {
		return
	}

	r.expectRefoldedAfter(t, "the cancel")
	t.Logf("the pass walked %d days of %s; the rollback's line: %v; the marks' line: %v", walked, deliveries.Project, rolled[0], marked[0])
}

// TestTheFirstPaintOfACutMarkWalkedMarksIsTheFiguresBeforeTheWalkUntilItsBatchCommits (part 4 of
// choice C): over the settled delivery and Legion histories, a pass of the next UTC day writes the
// new day's rows in its walks, and a person's write that waits holds its fold of the walked
// figures back (as TestAPersonsWriteThatWaitsHoldsTheFoldOfTheWalkedFiguresBack has it), so
// markWalked marks stale each cut whose stored figures the walks' rows moved, each mark owing its
// first paint and pointing at no staging, and the pass, yielded, leaves the figures built through
// the day they stood built through before it. Every read of the first paint of every stored cut
// (flipPaintReads), each in one snapshot as the eval list reads (snapshotPaints), states every eval
// from the stored figures, none from the day rows: before the pass, the fold of the day rows that
// stood then; right after it, one committed state, the stored figures as they stand: each eval a
// cut's mark names bit for bit as before the walk, though the fold of the rows that stand moved
// some of those answers, and each other eval the fold of the rows that stand, since each write of
// its rows folds its figures in its own transaction (the pass's write of the new day's unowned-P0
// row among them, foldFiguresInTx) and no mark names it. Then the refold's first-paint batch of
// each marked cut (FoldFirstPaint) is held open at its commit (foldFirstPaintsHeld): a read of the
// cut begun then returns while the batch is open and states what it stated right after the pass;
// once the batch has committed, the read states the fold of the rows that stand, and the change log
// holds the batch's first_paint change of the cut, which has the cut's open pages read it again.
// The batches are folded as the refold folds them, outside a pass, on the day the figures stand
// built through: a pass of a later UTC day folds the new last end day of every cut, a marked one
// among them, before its first-paint batches (walkFigures before refoldStaleCuts), which this
// check does not cover. The pass after the batches folds the rest of each refold, and the stored
// figures are the fold of the rows that stand. It logs the writes, marked cuts and reads it
// compared, and fails where any is none. Red where a first paint of a cut whose mark owes it and
// points at no staging folds the day rows of the evals the mark names, as choice A read it: right
// after the pass, those answers are read from the day rows.
func TestTheFirstPaintOfACutMarkWalkedMarksIsTheFiguresBeforeTheWalkUntilItsBatchCommits(t *testing.T) {
	t.Parallel()
	r := newWalkedFiguresRig(t)
	plain := r.registry
	projects, err := plain.Projects(t.Context())
	if err != nil || len(projects) == 0 {
		t.Fatalf("read the projects: %v (%v)", err, projects)
	}
	built := r.figuresFolded(t)
	through := built[projects[0]]
	for _, project := range projects {
		if !built[project].Equal(through) {
			t.Fatalf("%s's figures stand built through %s and %s's through %s, and the check reads one first paint of every cut",
				project, built[project].Format(time.DateOnly), projects[0], through.Format(time.DateOnly))
		}
	}
	cuts, reads := r.storedCuts(t), flipPaintReads(through)
	entries := r.entriesOf(t, cuts)
	before := snapshotPaints(t, "before the walk", plain, cuts, reads, entries)
	expectPaints(t, "before the walk", before, nil)

	last, unowned := projects[len(projects)-1], recordsWalk(walkUnowned)
	r.writes = NewPersonWrites()
	arrival := &writeArrival{writes: r.writes, after: true, guard: testwait.Context(t), at: func(data pgx.TraceQueryStartData) bool {
		return unowned(data) && len(data.Args) > 1 && data.Args[1] == last
	}}
	r.registry = r.tracedStore(t, arrival)
	report := r.passOf(t, refresherPage, &gapBatch{})
	r.registry, r.writes = plain, nil
	if !arrival.fired() || !report.yielded {
		t.Fatalf("the write arrived at %s's record of its unowned-p0 row %t, and the pass left yielded %t; the check needs both", last, arrival.fired(), report.yielded)
	}
	marks := r.staleMarks(t)
	var marked []staleCut
	for _, cut := range slices.SortedFunc(maps.Keys(marks), compareStaleCuts) {
		if mark := marks[cut]; mark.ready != nil {
			t.Fatalf("markWalked marked %s's cut %q at %s, its first paint folded, and the check needs the mark to owe it", cut.project, cut.repo, mark)
		}
		if slices.Contains(cuts, cut) {
			marked = append(marked, cut)
		}
	}
	if len(marked) == 0 {
		t.Fatalf("the pass whose fold of the walked figures a person's write held back marked %d cuts, none a cut of the stored figures, and the check needs the stored cuts markWalked marks", len(marks))
	}
	if staged := r.count(t, `select count(*) from eval_figure_cuts_stale where painted is not null or staged_rebuild is not null`); staged != 0 {
		t.Fatalf("%d of markWalked's marks point at a staging, and it stages no first paint", staged)
	}
	for project, day := range r.figuresFolded(t) {
		if !day.Equal(through) {
			t.Fatalf("the yielded pass moved %s's figures on to %s, and the check needs them built through %s, the first paint read before the walk",
				project, day.Format(time.DateOnly), through.Format(time.DateOnly))
		}
	}
	walked := snapshotPaints(t, "right after the walk", plain, cuts, reads, entries)
	// owed is what each stored cut's first paint states until its first-paint batch commits: of each
	// eval its mark names, what it stated before the walk; of every other eval, the fold of the rows
	// that stand.
	owed := paintStates{stated: map[string]string{}}
	moved, named := 0, 0
	for _, cut := range cuts {
		mark, held := marks[cut]
		for _, read := range reads {
			for _, entry := range entries[cut.project] {
				id := entry.Definition.EvalID
				key := paintStateKey(cut, read.name, id)
				owed.stated[key] = walked.folded[key]
				if held && (mark.evals == nil || slices.Contains(mark.evals, id)) {
					owed.stated[key] = before.stated[key]
					named++
					if walked.folded[key] != before.stated[key] {
						moved++
					}
				}
			}
		}
	}
	failures := paintFailures("right after the walk, its fold held back", walked, &owed)
	if moved == 0 {
		failures = append(failures, "the walk moved no answer of an eval a mark names, so the stored figures from before it are told from the fold of its rows nowhere")
	}
	batched, compared := r.foldFirstPaintsHeld(t, plain, marked, reads, entries, &owed)
	failures = append(failures, batched...)
	compared += len(before.stated) + len(walked.stated)
	t.Logf("compared 1 write (the walks' rows, whose fold a person's write held back) and %d first-paint batches, %d cuts markWalked marked and %d answers of their reads, of %d cuts; %d answers of evals the marks name, %d of them moved by the walk",
		len(marked), len(marked), compared, len(cuts), named, moved)
	if len(failures) > 0 {
		t.Fatalf("%d first paints of the cuts markWalked marked hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	r.expectRefoldedAfter(t, "the first-paint batches")
}
