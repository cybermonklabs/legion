package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// held_through_test.go holds the checks of a cut whose mark owes its first paint across a walk of a
// new UTC day, which folds the new last end day of every cut, the marked ones among them, and moves
// its project's figures' through on (walkFigures) before the batch that folds that first paint
// (FoldFirstPaint): the cut answers the end day its mark holds it was last whole through
// (held_through, builtCut.answers), one state, until that batch commits.

// acrossWalkReads is the reads of a cut across a walk that moves its figures' through on from
// through to the day after it, next: each in the first paint of next (firstPaintOf), the end days
// next, through and the day before it, so a cut whose first paint of next is folded reads every one
// from the stored figures. The windows ending on through and on the day before it (end days of the
// first paint of through too) are the reads a cut answering through still serves; those ending on
// next are the ones the walk's new end day adds, which it does not. Each end day has a window of 84
// days against the 84 before, 28 days alone, and 7 days against the 7 before.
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
	return reads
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

// TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch: over the
// settled delivery and Legion histories, a pass of the next UTC day writes the new day's rows in its
// walks, and a person's write that waits holds its fold of the walked figures back (as
// TestTheFirstPaintOfACutMarkWalkedMarksIsTheFiguresBeforeTheWalkUntilItsBatchCommits has it), so
// markWalked marks stale each cut whose stored figures the walks' rows moved, each mark owing its
// first paint and held at the end day the figures stand built through (held_through), and the pass,
// yielded, leaves them built through it. The next whole pass runs its figures walk first
// (walkFigures), which folds the new last end day of every cut, the marked ones among them, and
// moves the figures' through on, and then its refold, each of whose first-paint batches
// (FoldFirstPaint) is held open at its commit (commitHold, at its log of the first_paint change),
// where a read of every marked stored cut begins (readWhileHeld). Each read of a marked cut
// (acrossWalkReads), each in one snapshot as the eval list reads, states one state, bit for bit,
// right after the yielded pass, across the walk and while its own batch is open: the end day its
// mark holds. A window and a compare range within the first paint of that end day are read from the
// stored figures, each eval the mark names as the fold of the day rows before the walks' rows and
// every other eval as the fold of the rows that stand; a window ending on the walk's new end day is
// read from the day rows, the fold of the rows that stand, as before the walk, which built no figure
// of that end day. Each read begun while a batch is open returns before it commits. Once a cut's
// batch has committed, and after the pass, every read of it states the fold of the rows that stand
// from the stored figures. It logs the cuts and answers it compared, and fails where either is none.
// Red where a read of an owed cut answers through the walk's new end day: a read of a window ending
// on it reads the stored figures, the walk's fold of that end day beside per-day rows and compare
// ranges from before the walks, two states in one answer.
func TestAnOwedCutAcrossANewDaysWalkAnswersTheDayItWasLastWholeUntilItsFirstPaintBatch(t *testing.T) {
	t.Parallel()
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
	next := through.AddDate(0, 0, 1)
	cuts, reads := r.storedCuts(t), acrossWalkReads(through)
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
	p := &paintsAcross{plain: plain, cuts: marked, reads: reads, entries: entries, done: map[staleCut]bool{},
		owed: wantsOf(marked, reads, entries, func(cut staleCut, read paintRead, key, id string) answerWant {
			switch {
			case !endsBy(read, through):
				return answerWant{}
			case named(cut, id):
				return answerWant{stated: before.stated[key], fromFigures: true}
			}
			return answerWant{fromFigures: true}
		})}
	moved := 0
	for key, want := range p.owed {
		if want.stated != "" && want.stated != stand.folded[key] {
			moved++
		}
	}
	failures, compared := stateFailures(yielded, stand, p.owed)
	if moved == 0 {
		failures = append(failures, "the walks moved no answer of an eval a mark names, so the state before them is told from the fold of the rows that stand nowhere")
	}

	var holding staleCut
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool {
		if !firstPaintLogged(data) {
			return false
		}
		holding.project, _ = data.Args[2].(string)
		holding.repo, _ = data.Args[3].(string)
		return true
	}}
	batches := 0
	hold.held = func(pid uint32) {
		if batches++; batches == 1 {
			for project, day := range r.figuresFolded(t) {
				if !day.Equal(next) {
					t.Errorf("at the first first-paint batch of the next pass %s's figures stand built through %s, and the check needs its figures walk to have moved them on to %s",
						project, day.Format(time.DateOnly), next.Format(time.DateOnly))
				}
			}
		}
		p.hold(t, fmt.Sprintf("while first-paint batch %d, of %s's cut %q, is open", batches, holding.project, holding.repo), pid)
		p.done[holding] = true
	}
	r.registry = r.tracedStore(t, hold)
	r.passOf(t, refresherPage, &gapBatch{})
	r.registry = plain
	for _, cut := range marked {
		if !p.done[cut] {
			failures = append(failures, fmt.Sprintf("no first-paint batch of the next pass folded %s's cut %q", cut.project, cut.repo))
		}
	}
	found, n := p.heldFailures(t)
	failures, compared = append(failures, found...), compared+n
	found, n = p.check(t, "after the next pass")
	failures, compared = append(failures, found...), compared+n
	failNoneCompared(t, len(marked), compared, fmt.Sprintf("%d stored cuts markWalked marked, of %d, %d first-paint batches held, %d reads of each; %d answers of evals the marks name the walks moved",
		len(marked), len(cuts), batches, len(reads), moved))
	failAll(t, failures, "of the cuts markWalked marked, across the next pass's walk,")
	r.expectRefoldedAfter(t, "the first-paint batches")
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
// window and a compare range within the first paint of the staging's end day are read from the
// stored figures, with the staged rows laid over them until the merge; a window ending on the walk's
// new end day is read from the day rows, as before the walk. Each read begun while a batch is open
// returns before it commits. Once a cut's batch has committed, every read of it states the fold of
// the rows that stand from the stored figures. It logs the cuts and answers it compared, and fails
// where either is none. Red where a read of a cut whose mark points at a staging answers through the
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
// commit (commitHold): a window and a compare range within the first paint of the staging's end day
// are read from the stored figures, the flip's staged figures laid over them (flipStaging); a window
// ending on the walk's new end day is read from the day rows, as before the walk. Each read begun
// while a batch is open returns before it commits. Once a cut's batch has committed, every read of it
// states the fold of the rows that stand from the stored figures. It logs the cuts and answers it
// compared, and fails where either is none. Red where a read of a cut in the flip's span answers
// through the walk's new end day: a read of a window ending on it reads the stored figures, the
// walk's fold of that end day beside the flip's staged figures, which no figure built through it
// answered before the walk.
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
