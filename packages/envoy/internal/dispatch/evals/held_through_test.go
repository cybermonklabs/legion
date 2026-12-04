package evals

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// held_through_test.go holds the checks of a cut whose mark owes its first paint across a walk of a
// new UTC day, which folds the new last end day of every cut, the marked ones among them, and moves
// its project's figures' through on (walkFigures) before the batch that folds that first paint
// (FoldFirstPaint): the cut answers the end day its mark holds it was last whole through
// (held_through, builtCut.answers), one state, until that batch commits. That end day is the one
// the live view's window ends on the UTC day of the walk, so every live read of the cut reads the
// stored figures from before the walk; only a window ending on the walk's new end day, which no
// live view reads until the next UTC midnight, folds the day rows, and a first paint that does
// logs a line at WARN (logPastHeld).

// liveViewReads is the live view's read of each preset of the Evals tab (7, 14, 28 and 84 days) on
// the UTC day before end, from its days before a moment of that day to the moment: L+1 days ending
// on end (api's evalDaysOf), against the range of its days before that, L+1 days whose last is the
// window's first (first_paint_test.go's "the live view's first paint"). On the UTC day of a walk
// that moves the figures on from through, the live view reads liveViewReads(through).
func liveViewReads(end time.Time) []paintRead {
	var reads []paintRead
	for _, preset := range []int{7, 14, 28, 84} {
		compare := rangeOf(preset+1, end.AddDate(0, 0, -preset))
		reads = append(reads, paintRead{name: fmt.Sprintf("the live view's %d days to %s against %s", preset, end.Format(time.DateOnly), daysText(compare)),
			window: rangeOf(preset+1, end), compare: &compare})
	}
	return reads
}

// acrossWalkReads is the reads of a cut across a walk that moves its figures' through on from
// through to the day after it, next: each in the first paint of next (firstPaintOf), the end days
// next, through and the day before it, so a cut whose first paint of next is folded reads every one
// from the stored figures. The windows ending on through and on the day before it (end days of the
// first paint of through too) are the reads a cut answering through still serves; those ending on
// next are the ones the walk's new end day adds, which it does not, and which no live view reads
// until the next UTC midnight. Each end day has a window of 84 days against the 84 before, 28 days
// alone, and 7 days against the 7 before; through, where the live view's window ends on the UTC day
// of the walk, has the live view's reads too (liveViewReads).
func acrossWalkReads(through time.Time) []paintRead {
	var reads []paintRead
	for back := range FigureLead + 1 {
		end := through.AddDate(0, 0, 1-back)
		c84, c7 := rangeOf(84, end.AddDate(0, 0, -84)), rangeOf(7, end.AddDate(0, 0, -7))
		reads = append(reads,
			paintRead{name: "84 days to " + end.Format(time.DateOnly) + " against " + daysText(c84), window: rangeOf(84, end), compare: &c84},
			paintRead{name: "28 days to " + end.Format(time.DateOnly), window: rangeOf(28, end)},
			paintRead{name: "7 days to " + end.Format(time.DateOnly) + " against " + daysText(c7), window: rangeOf(7, end), compare: &c7})
	}
	return append(reads, liveViewReads(through)...)
}

// endsBy reports whether read ends on or before through: its window, and its compare range, which
// ends before its window does, lie in what a cut that answers through answers.
func endsBy(read paintRead, through time.Time) bool {
	return !read.window.To.After(through)
}

// answerWant is what one answer of a read must be: its values, the eval list's JSON of them, bit for
// bit as stated, or, where stated is empty, as the fold of the day rows that stand which the read
// folds in its own snapshot (DayWindowIn, paintStates.folded), which no answer's JSON is; and whether
// the stored figures answer it (fromFigures) or the day rows do.
type answerWant struct {
	stated      string
	fromFigures bool
}

// wantsOf is what each of reads of each of cuts must state of each eval entries holds of the cut's
// project, by paintStateKey, as answer answers it.
func wantsOf(cuts []staleCut, reads []paintRead, entries map[string][]Entry, answer func(cut staleCut, read paintRead, key, id string) answerWant) map[string]answerWant {
	wants := map[string]answerWant{}
	for _, cut := range cuts {
		for _, read := range reads {
			for _, entry := range entries[cut.project] {
				id := entry.Definition.EvalID
				key := paintStateKey(cut, read.name, id)
				wants[key] = answer(cut, read, key, id)
			}
		}
	}
	return wants
}

// stateFailures checks got, a read of first paints (paintStatesIn), against want: it makes every
// answer want holds and no other, each stated bit for bit as want states it, from the stored figures
// where want's is and from the day rows where want's is not. It answers at most a few failures of
// each kind, and how many answers it compared.
func stateFailures(what string, got paintStates, want map[string]answerWant) ([]string, int) {
	var failures []string
	differ, source := 0, 0
	for _, key := range slices.Sorted(maps.Keys(want)) {
		stated, made := got.stated[key]
		if !made {
			failures = append(failures, fmt.Sprintf("%s: the read made no answer of %s", what, key))
			continue
		}
		expected := want[key].stated
		if expected == "" {
			expected = got.folded[key]
		}
		if stated != expected {
			if differ++; differ <= 6 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states %d bytes that differ from the %d of the state it must answer at byte %d",
					what, key, len(stated), len(expected), firstDiffering(stated, expected)))
			}
		}
		if got.fromFigures[key] != want[key].fromFigures {
			if source++; source <= 6 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states it from the stored figures %t, and the state it must answer from them %t",
					what, key, got.fromFigures[key], want[key].fromFigures))
			}
		}
	}
	if len(got.stated) != len(want) {
		failures = append(failures, fmt.Sprintf("%s: the read made %d answers, and the state it must answer holds %d", what, len(got.stated), len(want)))
	}
	if differ > 0 || source > 0 {
		failures = append(failures, fmt.Sprintf("%s: of %d answers %d state other values than the state they must answer and %d another source",
			what, len(want), differ, source))
	}
	return failures, len(want)
}

// paintsAcross is the reads of cuts a check makes across the first-paint batches of their marks:
// what each read of each cut must state before its batch commits (owed); the cuts whose batches have
// committed (done), each of whose reads must state the fold of the day rows that stand from the
// stored figures; and the reads begun while a batch was held open at its commit (held), each beside
// what it must state then.
type paintsAcross struct {
	plain   *Store
	cuts    []staleCut
	reads   []paintRead
	entries map[string][]Entry
	owed    map[string]answerWant
	done    map[staleCut]bool
	held    []heldAcross
}

// heldAcross is one read paintsAcross began while a batch was held open, and what it must state.
type heldAcross struct {
	read heldRead
	want map[string]answerWant
}

// want is what a read of p's cuts must state now: of each cut whose batch has committed (done), the
// fold of the day rows that stand, from the stored figures; of every other, owed.
func (p *paintsAcross) want() map[string]answerWant {
	return wantsOf(p.cuts, p.reads, p.entries, func(cut staleCut, _ paintRead, key, _ string) answerWant {
		if p.done[cut] {
			return answerWant{fromFigures: true}
		}
		return p.owed[key]
	})
}

// check reads p's cuts in one snapshot, as the eval list reads (snapshotPaints), and answers
// stateFailures' failures of the read against p.want, and how many answers it compared.
func (p *paintsAcross) check(t *testing.T, what string) ([]string, int) {
	t.Helper()
	return stateFailures(what, snapshotPaints(t, what, p.plain, p.cuts, p.reads, p.entries), p.want())
}

// hold begins a read of p's cuts while the transaction of the backend pid is held open at its
// commit (readWhileHeld), beside what it must state then (p.want): the held batch's cut is not done
// until the transaction commits, once hold returns.
func (p *paintsAcross) hold(t *testing.T, what string, pid uint32) {
	t.Helper()
	p.held = append(p.held, heldAcross{read: readWhileHeld(t, what, p.plain, pid, p.cuts, p.reads, p.entries), want: p.want()})
}

// heldFailures takes the answer of each read p began while a batch was held open, once the batches
// have committed, and answers the failures of each, a read that queued behind its held batch and
// every failure stateFailures finds of its answer against what it must state, and how many answers
// it compared.
func (p *paintsAcross) heldFailures(t *testing.T) ([]string, int) {
	t.Helper()
	var failures []string
	compared := 0
	for _, held := range p.held {
		got := testwait.Receive(t, held.read.what+": the answer of the read", held.read.answer)
		if got.err != nil {
			t.Fatalf("%s: %v", held.read.what, got.err)
		}
		if held.read.waited != "" {
			failures = append(failures, fmt.Sprintf("%s: the read did not return before the held batch committed: %s", held.read.what, held.read.waited))
		}
		found, n := stateFailures(held.read.what, got.states, held.want)
		failures, compared = append(failures, found...), compared+n
	}
	return failures, compared
}

// foldFirstPaintsAcross folds the first paint of each of p's cuts, in their order, as the refold's
// first-paint batch of its mark folds it (FoldFirstPaint), on a pool that holds open at its commit
// each transaction a statement arm matches (commitHold), where a read of every cut of p begins
// (paintsAcross.hold). Once each batch has committed, a read in one snapshot checks every cut too.
// It answers the failures and how many answers it compared, the held reads' among them.
func (r *refresherRig) foldFirstPaintsAcross(t *testing.T, p *paintsAcross, arm func(pgx.TraceQueryStartData) bool) ([]string, int) {
	t.Helper()
	var holding staleCut
	hold := &commitHold{arm: arm}
	hold.held = func(pid uint32) {
		p.hold(t, fmt.Sprintf("while the first-paint batch of %s's cut %q is open", holding.project, holding.repo), pid)
	}
	pool := r.tracedStore(t, hold).database.Pool
	var failures []string
	compared := 0
	for _, cut := range p.cuts {
		holding = cut
		heldBefore := len(p.held)
		paint, err := FoldFirstPaint(t.Context(), pool, r.build, cut.project, cut.repo)
		if err != nil {
			t.Fatalf("fold the first paint of %s's cut %q: %v", cut.project, cut.repo, err)
		}
		if !paint.Folded || len(p.held) == heldBefore {
			t.Fatalf("the first-paint batch of %s's cut %q folded %t and was held %d times at its commit, and the check needs it folded and held",
				cut.project, cut.repo, paint.Folded, len(p.held)-heldBefore)
		}
		p.done[cut] = true
		found, n := p.check(t, fmt.Sprintf("once the first-paint batch of %s's cut %q committed", cut.project, cut.repo))
		failures, compared = append(failures, found...), compared+n
	}
	found, n := p.heldFailures(t)
	return append(failures, found...), compared + n
}

// walkFiguresTo runs the figures walk of a pass as of r's clock alone (walkFigures), as the pass of
// a new UTC day runs it before its refold's first-paint batches (figuresPass, then refoldStaleCuts),
// and fails the test unless it leaves every project's figures folded through next.
func (r *refresherRig) walkFiguresTo(t *testing.T, next time.Time) {
	t.Helper()
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := pass.load(t.Context(), r.seeds); err != nil {
		t.Fatalf("load the pass of the new day: %v", err)
	}
	if _, err := pass.walkFigures(t.Context()); err != nil {
		t.Fatalf("walk the figures of the new day: %v", err)
	}
	for project, day := range r.figuresFolded(t) {
		if !day.Equal(next) {
			t.Fatalf("the figures walk of the new day left %s's figures folded through %s, and the check needs them moved on to %s",
				project, day.Format(time.DateOnly), next.Format(time.DateOnly))
		}
	}
}

// failNoneCompared fails the test where it compared no cut or no answer, and logs what it compared.
func failNoneCompared(t *testing.T, cuts, answers int, what string) {
	t.Helper()
	t.Logf("compared %d cuts and %d answers of their reads: %s", cuts, answers, what)
	if cuts == 0 || answers == 0 {
		t.Errorf("compared %d cuts and %d answers, and the check needs some of each", cuts, answers)
	}
}

// failAll fails the test with failures, the first few of them.
func failAll(t *testing.T, failures []string, what string) {
	t.Helper()
	if len(failures) > 0 {
		t.Fatalf("%d first paints %s hold another state than the one they must:\n\t%s", len(failures), what,
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}

// walkedOwed is the check TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch
// and TestTheLiveViewReadsEachOwedCutFromItsStoredFiguresInOneStateAcrossANewDaysWalk make across
// the next pass, over newWalkedFiguresRig's history (newWalkedOwed): the rig, its registry with no
// tracer (plain), the day after the end day the figures stand built through, which the next pass's
// figures walk moves them on to (next), how many cuts the stored figures hold, the stored cuts
// markWalked marked owing their first paints (marked) and their reads across the pass (p), the
// failures found and the answers compared so far, how many answers of evals the marks name the
// walks moved, and how many first-paint batches of the next pass were held open.
type walkedOwed struct {
	r        *refresherRig
	plain    *Store
	next     time.Time
	stored   int
	marked   []staleCut
	p        *paintsAcross
	failures []string
	compared int
	moved    int
	batches  int
}

// newWalkedOwed reads, over newWalkedFiguresRig's history, every stored cut by readsOf's reads of
// the end day the figures stand built through, in one snapshot, and then makes a pass of the next
// UTC day, which writes the new day's rows in its walks, while a person's write that waits holds
// its fold of the walked figures back (as
// TestTheFirstPaintOfACutMarkWalkedMarksIsTheFiguresBeforeTheWalkUntilItsBatchCommits has it): so
// markWalked marks stale each cut whose stored figures the walks' rows moved, each mark owing its
// first paint and held at the end day the figures stand built through (held_through), and the
// pass, yielded, leaves them built through it. It reads every marked stored cut again right after
// that pass and checks the read against what each read of it must state until its first-paint
// batch commits (paintsAcross.owed): a window and a compare range within the first paint of that
// end day from the stored figures, each eval the mark names bit for bit as the fold of the day rows
// before the walks' rows (DayWindowIn, in the read before the pass) and every other eval as the
// fold of the rows that stand; a window ending past it from the day rows, the fold of the rows that
// stand.
func newWalkedOwed(t *testing.T, readsOf func(through time.Time) []paintRead) *walkedOwed {
	t.Helper()
	r := newWalkedFiguresRig(t)
	plain := r.registry
	projects, err := plain.Projects(t.Context())
	if err != nil || len(projects) == 0 {
		t.Fatalf("read the projects: %v (%v)", err, projects)
	}
	built := r.figuresFolded(t)
	through := built[projects[0]]
	for project, day := range built {
		if !day.Equal(through) {
			t.Fatalf("%s's figures stand built through %s and %s's through %s, and the check walks them all on one day",
				project, day.Format(time.DateOnly), projects[0], through.Format(time.DateOnly))
		}
	}
	cuts, reads := r.storedCuts(t), readsOf(through)
	entries := r.entriesOf(t, cuts)
	before := snapshotPaints(t, "before the walks", plain, cuts, reads, entries)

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
	for project, day := range r.figuresFolded(t) {
		if !day.Equal(through) {
			t.Fatalf("the yielded pass moved %s's figures on to %s, and the check needs them built through %s until the next pass's walk",
				project, day.Format(time.DateOnly), through.Format(time.DateOnly))
		}
	}
	marks := r.staleMarks(t)
	var marked []staleCut
	for _, cut := range cuts {
		if mark, held := marks[cut]; held && mark.ready == nil {
			marked = append(marked, cut)
		}
	}
	if len(marked) == 0 {
		t.Fatalf("the pass whose fold of the walked figures a person's write held back marked %d cuts, none a stored cut owing its first paint, and the check needs some", len(marks))
	}
	named := func(cut staleCut, id string) bool {
		evals := marks[cut].evals
		return evals == nil || slices.Contains(evals, id)
	}
	const yielded = "right after the yielded pass, its fold of the walked figures held back"
	stand := snapshotPaints(t, yielded, plain, marked, reads, entries)
	w := &walkedOwed{r: r, plain: plain, next: through.AddDate(0, 0, 1), stored: len(cuts), marked: marked,
		p: &paintsAcross{plain: plain, cuts: marked, reads: reads, entries: entries, done: map[staleCut]bool{},
			owed: wantsOf(marked, reads, entries, func(cut staleCut, read paintRead, key, id string) answerWant {
				switch {
				case !endsBy(read, through):
					return answerWant{}
				case named(cut, id):
					return answerWant{stated: before.folded[key], fromFigures: true}
				}
				return answerWant{fromFigures: true}
			})}}
	for key, want := range w.p.owed {
		if want.stated != "" && want.stated != stand.folded[key] {
			w.moved++
		}
	}
	w.failures, w.compared = stateFailures(yielded, stand, w.p.owed)
	if w.moved == 0 {
		w.failures = append(w.failures, "the walks moved no answer of an eval a mark names, so the state before them is told from the fold of the rows that stand nowhere")
	}
	return w
}

// armsFirstPaint is an arm of commitHold: it matches a first-paint batch's log of its first_paint
// change (firstPaintLogged), its last statement before its commit, and records the batch's cut in
// cut.
func armsFirstPaint(data pgx.TraceQueryStartData, cut *staleCut) bool {
	if !firstPaintLogged(data) {
		return false
	}
	cut.project, _ = data.Args[2].(string)
	cut.repo, _ = data.Args[3].(string)
	return true
}

// passHeld makes the next pass, its figures walk of the next UTC day and then the first-paint
// batches of the marks (figuresPass, then refoldStaleCuts), on a pool that holds open at its commit
// each transaction hold's arm matches (commitHold).
func (w *walkedOwed) passHeld(t *testing.T, hold *commitHold) {
	t.Helper()
	w.r.registry = w.r.tracedStore(t, hold)
	w.r.passOf(t, refresherPage, &gapBatch{})
	w.r.registry = w.plain
}

// firstPaintHeld begins a read of every marked cut while the first-paint batch of cut is held open
// at its commit on backend pid (paintsAcross.hold), the cut done once it commits; at the pass's
// first batch it checks that the pass's figures walk has moved every project's figures on to next.
func (w *walkedOwed) firstPaintHeld(t *testing.T, cut staleCut, pid uint32) {
	t.Helper()
	if w.batches++; w.batches == 1 {
		for project, day := range w.r.figuresFolded(t) {
			if !day.Equal(w.next) {
				t.Errorf("at the first first-paint batch of the next pass %s's figures stand built through %s, and the check needs its figures walk to have moved them on to %s",
					project, day.Format(time.DateOnly), w.next.Format(time.DateOnly))
			}
		}
	}
	w.p.hold(t, fmt.Sprintf("while first-paint batch %d, of %s's cut %q, is open", w.batches, cut.project, cut.repo), pid)
	w.p.done[cut] = true
}

// finish takes the answers of the reads begun while a transaction of the next pass was held open
// (paintsAcross.heldFailures) and reads every marked cut once more after the pass, and fails the
// test where a marked cut's first-paint batch did not run, where a read held another state than the
// one it must (what names them), or where it compared no cut or no answer (compared says what it
// compared); then a pass more must leave every project's stored figures the fold of their rows.
func (w *walkedOwed) finish(t *testing.T, what, compared string) {
	t.Helper()
	for _, cut := range w.marked {
		if !w.p.done[cut] {
			w.failures = append(w.failures, fmt.Sprintf("no first-paint batch of the next pass folded %s's cut %q", cut.project, cut.repo))
		}
	}
	found, n := w.p.heldFailures(t)
	w.failures, w.compared = append(w.failures, found...), w.compared+n
	found, n = w.p.check(t, "after the next pass")
	w.failures, w.compared = append(w.failures, found...), w.compared+n
	failNoneCompared(t, len(w.marked), w.compared, compared)
	failAll(t, w.failures, what)
	w.r.expectRefoldedAfter(t, "the first-paint batches")
}

// TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch: over the
// settled delivery and Legion histories, the cuts markWalked marks, each read by acrossWalkReads
// (newWalkedOwed), meet the next whole pass, which runs its figures walk first (walkFigures), which
// folds the new last end day of every cut, the marked ones among them, and moves the figures'
// through on, and then its refold, each of whose first-paint batches (FoldFirstPaint) is held open
// at its commit (commitHold, at its log of the first_paint change), where a read of every marked
// stored cut begins (readWhileHeld). Each read of a marked cut, each in one snapshot as the eval
// list reads, states one state, bit for bit, right after the yielded pass, across the walk and
// while its own batch is open: the end day its mark holds, through, the one the live view's window
// ends on that UTC day. A window and a compare range within the first paint of that end day, the
// live view's reads among them, are read from the stored figures, each eval the mark names as the
// fold of the day rows before the walks' rows (DayWindowIn) and every other eval as the fold of the
// rows that stand; a window ending on the walk's new end day, which no live view reads until the
// next UTC midnight, is read from the day rows, the fold of the rows that stand. Each read begun
// while a batch is open returns before it commits. Once a cut's batch has committed, and after the
// pass, every read of it states the fold of the rows that stand from the stored figures. It logs the
// cuts and answers it compared, and fails where either is none. Red where a read of an owed cut
// answers through the walk's new end day: a read of a window ending on it reads the stored figures,
// the walk's fold of that end day beside per-day rows and compare ranges from before the walks, two
// states in one answer.
func TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch(t *testing.T) {
	t.Parallel()
	w := newWalkedOwed(t, acrossWalkReads)
	var holding staleCut
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool { return armsFirstPaint(data, &holding) }}
	hold.held = func(pid uint32) { w.firstPaintHeld(t, holding, pid) }
	w.passHeld(t, hold)
	w.finish(t, "of the cuts markWalked marked, across the next pass's walk,",
		fmt.Sprintf("%d stored cuts markWalked marked, of %d, %d first-paint batches held, %d reads of each; %d answers of evals the marks name the walks moved",
			len(w.marked), w.stored, w.batches, len(w.p.reads), w.moved))
}

// TestTheLiveViewReadsEachOwedCutFromItsStoredFiguresInOneStateAcrossANewDaysWalk: over the settled
// delivery and Legion histories, the cuts markWalked marks (newWalkedOwed), each owing its first
// paint and held at the end day the figures stand built through, are read by the live view of the
// UTC day of the next pass's figures walk (liveViewReads of that end day, whose windows end on it),
// each read in one snapshot as the eval list reads: before the pass whose fold of the walked
// figures a person's write held back, right after it, while the figures walk of each project's new
// end day is held open at its commit (commitHold, at its record of the figures built,
// markFiguresBuilt), the figures of the projects walked before it moved on, while each first-paint
// batch of the marks is held open at its commit, and after the pass. Every read of an owed cut
// across the walk is served from the stored figures and folds no day row, and states one state,
// the one from before the walk: each eval the mark names bit for bit as the fold of the day rows
// before the walks' rows (DayWindowIn, in the read before the pass), every other eval as the fold
// of the rows that stand. Once a cut's batch has committed, every read of it states the fold of the
// rows that stand from the stored figures. Each read begun while a transaction is open returns
// before it commits. It logs the cuts, walks held and answers it compared, and fails where any is
// none. Red where an owed cut's read takes no held_through (an owed cut answers no end day): the
// live view's reads of it fold the day rows, so held_through is what serves them from the stored
// figures. A read that answers the built through instead leaves it green: the walk writes no row a
// window ending on the old end day reads, and the first paint of the new end day holds the live
// view's windows, so that read differs only on windows ending on the new end day, which
// TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch reads.
func TestTheLiveViewReadsEachOwedCutFromItsStoredFiguresInOneStateAcrossANewDaysWalk(t *testing.T) {
	t.Parallel()
	w := newWalkedOwed(t, liveViewReads)
	var holding staleCut
	walking := ""
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool {
		if strings.Contains(data.SQL, "insert into eval_figures_built") && len(data.Args) > 0 {
			walking, _ = data.Args[0].(string)
			return true
		}
		if armsFirstPaint(data, &holding) {
			walking = ""
			return true
		}
		return false
	}}
	walks := 0
	hold.held = func(pid uint32) {
		if walking == "" {
			w.firstPaintHeld(t, holding, pid)
			return
		}
		walks++
		w.p.hold(t, fmt.Sprintf("while the figures walk of %s's new end day is open at its commit", walking), pid)
		walking = ""
	}
	w.passHeld(t, hold)
	if walks == 0 {
		w.failures = append(w.failures, "the next pass's figures walk committed no project's new end day, and the check needs to read across it")
	}
	w.finish(t, "of the cuts markWalked marked, read by the live view across the next pass's walk,",
		fmt.Sprintf("%d stored cuts markWalked marked, of %d, %d project walks and %d first-paint batches held, %d live reads of each; %d answers of evals the marks name the walks moved",
			len(w.marked), w.stored, walks, w.batches, len(w.p.reads), w.moved))
}

// TestAStagedCutAcrossAWalkBeforeItsMergeAnswersItsStagingsDayUntilItsFirstPaintBatch: over EVAL's
// logged review-latency (seedLoggedQuantile), settled, a register write folds its minutes by their
// largest value, which stages the first paint of its two cuts, the project's own and acme/web's, in
// its transaction (form 3) and points their marks at the staging, the first paint folded and held
// through the end day the figures stand built through (ready_through, held_through); the write is
// paused before its merge (registerHeldAtMerge). There a walk of the next UTC day (walkFigures)
// folds the new last end day of both cuts and moves the figures' through on, the staging unmerged.
// Every read of both cuts (acrossWalkReads), each in one snapshot as the eval list reads, states one
// state, bit for bit as the fold of the day rows that stand under the register write's definition,
// right after the register write's commit, across the walk, after the merge and while the
// first-paint batch of the walk's new end day of each cut is held open at its commit (commitHold): a
// window and a compare range within the first paint of the staging's end day, the live view's reads
// of the walk's UTC day among them, are read from the stored figures, with the staged rows laid over
// them until the merge; a window ending on the walk's new end day, which no live view reads until
// the next UTC midnight, is read from the day rows. Each read begun while a batch is open returns
// before it commits. Once a cut's batch has committed, every read of it states the fold of the rows
// that stand from the stored figures. It logs the cuts and answers it compared, and fails where
// either is none. Red where a read of a cut whose mark points at a staging answers through the
// walk's new end day: a read of a window ending on it reads the walk's fold of that end day beside a
// compare range the staging does not hold, which the stored figures answer by the definition before
// the register write, two states in one answer.
func TestAStagedCutAcrossAWalkBeforeItsMergeAnswersItsStagingsDayUntilItsFirstPaintBatch(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	evalID, through := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project]
	next := through.AddDate(0, 0, 1)
	cuts, reads, plain := r.stagingCuts(), acrossWalkReads(through), r.registry
	before := snapshotPaints(t, "before the register write", plain, cuts, reads, r.entriesOf(t, cuts))
	var p *paintsAcross
	var failures []string
	compared, registered := 0, 0
	r.registerHeldAtMerge(t, func() {
		const committed = "right after the register write's commit"
		if painted, stagings := r.expectStagingMarks(t, committed, cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("%s %d marks point at %d stagings, and the check needs each of its %d cuts' marks at its one staging", committed, painted, stagings, len(cuts))
		}
		entries := r.entriesOf(t, cuts)
		staged := snapshotPaints(t, committed, plain, cuts, reads, entries)
		p = &paintsAcross{plain: plain, cuts: cuts, reads: reads, entries: entries, done: map[staleCut]bool{},
			owed: wantsOf(cuts, reads, entries, func(_ staleCut, read paintRead, _, _ string) answerWant {
				return answerWant{fromFigures: endsBy(read, through)}
			})}
		found, n := stateFailures(committed, staged, p.owed)
		failures, compared = append(failures, found...), compared+n
		registered = movedAnswers(staged, before, evalID)

		r.now = r.now.AddDate(0, 0, 1)
		r.walkFiguresTo(t, next)
		const walked = "across the walk of the next UTC day, before the merge"
		if painted, stagings := r.expectStagingMarks(t, walked, cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("%s %d marks point at %d stagings, and the check needs the staging unmerged", walked, painted, stagings)
		}
		found, n = p.check(t, walked)
		failures, compared = append(failures, found...), compared+n
	})
	if painted := r.count(t, `select count(painted) from eval_figure_cuts_stale where project_key = $1`, r.project); painted != 0 {
		failures = append(failures, fmt.Sprintf("after the merge %d marks still point at a staging", painted))
	}
	found, n := p.check(t, "after the merge, before the first paints of the walk's new end day")
	failures, compared = append(failures, found...), compared+n
	found, n = r.foldFirstPaintsAcross(t, p, firstPaintLogged)
	failures, compared = append(failures, found...), compared+n
	if registered == 0 {
		failures = append(failures, fmt.Sprintf("the register write moved no answer of %s's first paints, so its staging is told from the state before it nowhere", evalID))
	}
	failNoneCompared(t, len(cuts), compared, fmt.Sprintf("the register write's %d cuts, %d reads of each; the register write moved %d answers of %s",
		len(cuts), len(reads), registered, evalID))
	failAll(t, failures, "of the register write's staged cuts, across a walk before its merge,")
	r.expectRefoldedAfter(t, "the first-paint batches")
}

// TestACutInTheFlipsSpanAcrossAWalkBeforeItsBatchAnswersItsStagingsDayUntilItsFirstPaintBatch: over
// the batched flip's history (seedFlipHistory), a release rebuilds both projects, and its flip's
// first transaction (T0) marks every cut whose figures its rebuild staged, each mark owing its first
// paint, laying the staged figures over the stored ones (flipLaid) and held at the end day the
// figures stand built through (held_through). Before any batch applies them, a walk of the next UTC
// day (walkFigures) folds the new last end day of every cut and moves the figures' through on. Every
// read of each marked stored cut (acrossWalkReads), each in one snapshot as the eval list reads,
// states one state, bit for bit as the fold of the day rows that stand by the release's definitions,
// once T0 committed, across the walk and while the first-paint batch of the walk's new end day of
// each cut (FoldFirstPaint: the apply of its staged figures, applyStagedPaint) is held open at its
// commit (commitHold): a window and a compare range within the first paint of the staging's end day,
// the live view's reads of the walk's UTC day among them, are read from the stored figures, the
// flip's staged figures laid over them (flipStaging); a window ending on the walk's new end day,
// which no live view reads until the next UTC midnight, is read from the day rows. Each read begun
// while a batch is open returns before it commits. Once a cut's batch has committed, every read of it
// states the fold of the rows that stand from the stored figures. It logs the cuts and answers it
// compared, and fails where either is none. Red where a read of a cut in the flip's span answers
// through the walk's new end day: a read of a window ending on it reads the stored figures, the
// walk's fold of that end day beside the flip's staged figures, two states in one answer.
func TestACutInTheFlipsSpanAcrossAWalkBeforeItsBatchAnswersItsStagingsDayUntilItsFirstPaintBatch(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	through, plain := h.through, r.registry
	next := through.AddDate(0, 0, 1)
	reads := acrossWalkReads(through)
	before := snapshotPaints(t, "before the release", plain, h.cuts, reads, r.entriesOf(t, h.cuts))

	r.release("walked-flip-build")
	r.flipRelease(t, func(int) {})
	marks := r.staleMarks(t)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	var marked []staleCut
	for _, cut := range h.cuts {
		if mark, held := marks[cut]; held && mark.ready == nil {
			marked = append(marked, cut)
		}
	}
	if len(marked) == 0 {
		t.Fatalf("the flip's first transaction marked %v, no stored cut owing its first paint, and the check needs some", slices.SortedFunc(maps.Keys(marks), compareStaleCuts))
	}
	entries := r.entriesOf(t, marked)
	const committed = "once the flip's first transaction committed"
	flipped := snapshotPaints(t, committed, plain, marked, reads, entries)
	p := &paintsAcross{plain: plain, cuts: marked, reads: reads, entries: entries, done: map[staleCut]bool{},
		owed: wantsOf(marked, reads, entries, func(_ staleCut, read paintRead, _, _ string) answerWant {
			return answerWant{fromFigures: endsBy(read, through)}
		})}
	failures, compared := stateFailures(committed, flipped, p.owed)
	moved := 0
	for key, stated := range flipped.stated {
		if stated != before.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		failures = append(failures, "no read of a marked cut states other values once the flip's first transaction committed, so its staging is told from the state before it nowhere")
	}

	r.now = r.now.AddDate(0, 0, 1)
	r.walkFiguresTo(t, next)
	const walked = "across the walk of the next UTC day, before the first-paint batches"
	if left := r.staleMarks(t); len(left) != len(marks) {
		t.Fatalf("%s %d cuts are marked, and the check needs the flip's %d marks standing", walked, len(left), len(marks))
	}
	found, n := p.check(t, walked)
	failures, compared = append(failures, found...), compared+n
	found, n = r.foldFirstPaintsAcross(t, p, func(data pgx.TraceQueryStartData) bool {
		return data.SQL == figuresLockTaken
	})
	failures, compared = append(failures, found...), compared+n
	failNoneCompared(t, len(marked), compared, fmt.Sprintf("%d stored cuts the flip marked, of %d marks, %d reads of each; %d answers moved by the flip",
		len(marked), len(marks), len(reads), moved))
	failAll(t, failures, "of the cuts in the flip's span, across a walk before their batches,")
	r.expectRefoldedAfter(t, "the first-paint batches")
}

// TestAFirstPaintPastItsCutsHeldThroughFoldsTheDayRowsAndLogsOneWarning: over the settled delivery
// and Legion histories (newWalkedFiguresRig), a mark of the first project's own cut naming every
// eval, its first paint owed and held at the end day the figures stand built through
// (held_through), as markStaleCuts makes one, made 26 hours before (marked_at), stands across the
// walk of the UTC day (walkFigures), which moves the figures on a day, and on to the next UTC
// midnight: the one case left, a mark owed until the midnight after the walk (builtCut.answers).
// The live view's reads of the walk's UTC day (liveViewReads of the end day the mark holds) state
// every eval from the stored figures; a window and a compare range of the past, which no first
// paint holds, and a window ending on the walk's new end day against a compare range no first
// paint names, each fold the day rows by design; none of those logs a line. The live view's read
// of 84 days on the UTC day after the walk's, whose window ends on the walk's new end day, a first
// paint of it, folds the day rows of every eval, each the fold of its day rows, and logs one line at
// WARN (logPastHeld), which names the project, its own cut (repo ""), held_through, the end day the
// figures stand built through, marked_at as the mark holds it and owed_ms, 26 hours or more. Red
// where the read logs no line, where a read that is no first paint logs one too, and where the read
// logs one for each eval of the cut.
func TestAFirstPaintPastItsCutsHeldThroughFoldsTheDayRowsAndLogsOneWarning(t *testing.T) {
	// Not parallel: it reads the default logger's records.
	r := newWalkedFiguresRig(t)
	projects, err := r.registry.Projects(t.Context())
	if err != nil || len(projects) == 0 {
		t.Fatalf("read the projects: %v (%v)", err, projects)
	}
	project := projects[0]
	through := r.figuresFolded(t)[project]
	next := through.AddDate(0, 0, 1)
	r.exec(t, "mark the project's own cut stale for every eval, its first paint owed and held at the end day its figures stand built through, made 26 hours ago", `
		insert into eval_figure_cuts_stale (project_key, repo, generation, evals, held_through, marked_at)
		select project_key, '', 1, null, through, now() - interval '26 hours' from eval_figures_built where project_key = $1`, project)
	var marked time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select marked_at from eval_figure_cuts_stale where project_key = $1 and repo = ''`, project).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s's own cut: %v", project, err)
	}
	r.walkFiguresTo(t, next)

	live := liveViewReads(through)
	pastCompare, newCompare := rangeOf(7, through.AddDate(0, 0, -47)), rangeOf(28, next.AddDate(0, 0, -40))
	past := paintRead{name: "7 days to 40 days before the end day the mark holds against the 7 before", window: rangeOf(7, through.AddDate(0, 0, -40)), compare: &pastCompare}
	newEnd := paintRead{name: "28 days to the walk's new end day against 28 days to 40 days before it", window: rangeOf(28, next), compare: &newCompare}
	nextDay := liveViewReads(next)[3]
	var ranges []Range
	for _, read := range append(slices.Clone(live), past, newEnd, nextDay) {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	state := r.readListState(t, project, nil, ranges...)
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	warnings := func() []slog.Record {
		var lines []slog.Record
		for _, record := range recorder.Records() {
			if record.Message == pastHeldMessage {
				lines = append(lines, record)
			}
		}
		return lines
	}
	expect := func(read paintRead, fromStored bool) int {
		t.Helper()
		stated, folded, fromFigures := state.values(t, read.window, read.compare)
		for _, id := range slices.Sorted(maps.Keys(folded)) {
			if fromFigures[id] != fromStored {
				t.Errorf("the read of %s's own cut over %s states %s from the stored figures %t, want %t", project, read.name, id, fromFigures[id], fromStored)
			}
			if stated[id] != folded[id] {
				t.Errorf("the read of %s's own cut over %s states %s's values in %d bytes that differ from the fold of its day rows' %d at byte %d",
					project, read.name, id, len(stated[id]), len(folded[id]), firstDiffering(stated[id], folded[id]))
			}
		}
		return len(folded)
	}
	for _, read := range live {
		expect(read, true)
	}
	expect(past, false)
	expect(newEnd, false)
	if lines := warnings(); len(lines) != 0 {
		t.Errorf("the live view's reads of the walk's day, a read of the past and one against a compare range no first paint names logged %d lines %q, want none",
			len(lines), pastHeldMessage)
	}
	evals := expect(nextDay, false)
	if evals < 2 {
		t.Fatalf("the read of %s's own cut over %s states %d evals, and the check needs two or more", project, nextDay.name, evals)
	}
	lines := warnings()
	if len(lines) != 1 {
		t.Fatalf("the live view's read of the day after the walk's, %s, of %d evals, logged %d lines %q, want one", nextDay.name, evals, len(lines), pastHeldMessage)
	}
	line := lines[0]
	fields := map[string]slog.Value{}
	line.Attrs(func(attr slog.Attr) bool {
		fields[attr.Key] = attr.Value
		return true
	})
	if line.Level != slog.LevelWarn {
		t.Errorf("the line %q is at %s, want WARN", pastHeldMessage, line.Level)
	}
	for key, want := range map[string]string{"project": project, "repo": "", "held_through": through.Format(time.DateOnly), "through": next.Format(time.DateOnly),
		"marked_at": marked.UTC().Format(time.RFC3339)} {
		if got, held := fields[key]; !held || got.Kind() != slog.KindString || got.String() != want {
			t.Errorf("the line %q names %s %v (held %t), want %q", pastHeldMessage, key, got, held, want)
		}
	}
	owed, held := fields["owed_ms"]
	if !held || owed.Kind() != slog.KindInt64 || owed.Int64() < (26*time.Hour).Milliseconds() || owed.Int64() >= (27*time.Hour).Milliseconds() {
		t.Errorf("the line %q names owed_ms %v (held %t), want the milliseconds since marked_at, 26 hours or more and less than 27", pastHeldMessage, owed, held)
	}
	t.Logf("%s's own cut held through %s, its figures built through %s: the read of %s, %d evals, logged one line with %d fields",
		project, through.Format(time.DateOnly), next.Format(time.DateOnly), nextDay.name, evals, len(fields))
}
