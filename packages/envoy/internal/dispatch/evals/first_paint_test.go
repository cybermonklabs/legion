package evals

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first paint of a stale cut (firstPaintOf, FoldFirstPaint, FoldFirstPaintsAtBoot): a move of
// a default repository marks the cuts it moves stale, and a read of a marked eval of such a cut
// folds its day rows until the stored rows the read reads are folded again; the first-paint batch
// folds those a first paint reads, before the rest of the refold, so from its commit a first paint
// reads the stored figures of every eval of the cut, each the fold of the rows that stand. The rest
// of the refold (refoldStaleCuts), the refold of a fold key a register write moved, and the figures
// walk (walkFigures) fold in transactions of a batch of end days each, which the tests below bound
// by the end days each transaction wrote (endsWritten).

// paintRead is one read of a cut: its name, its window and its compare range (nil for none).
type paintRead struct {
	name    string
	window  Range
	compare *Range
}

// firstPaintReads is every offered read of the current window a first paint of a cut whose figures
// are built through through names (firstPaintOf): a window of each of FigureLengths ending on each
// of the last FigureLead+1 end days, with no compare range and with a compare range ending each of
// FigureLengths days before the window's end, of each of FigureLengths in turn.
func firstPaintReads(through time.Time) []paintRead {
	var reads []paintRead
	for back := range FigureLead + 1 {
		end := through.AddDate(0, 0, -back)
		for index, n := range FigureLengths {
			window := rangeOf(n, end)
			reads = append(reads, paintRead{name: fmt.Sprintf("%d days to %s", n, end.Format(time.DateOnly)), window: window})
			for turn, m := range FigureLengths {
				compare := rangeOf(FigureLengths[(index+turn)%len(FigureLengths)], end.AddDate(0, 0, -m))
				reads = append(reads, paintRead{name: fmt.Sprintf("%d days to %s against %s", n, end.Format(time.DateOnly), daysText(compare)), window: window, compare: &compare})
			}
		}
	}
	return reads
}

// windowBackReads is every offered read one window back a first paint of a cut whose figures are
// built through through names (firstPaintOf): a window of 84 or 85 days, the 84-day preset and the
// live view's 85 days, that ends where a compare range of 84 or 85 days of a read of the current
// window ends, 84 or 85 days before one of the last FigureLead+1 end days, with no compare range and
// with a compare range of each of FigureLengths ending its window's length before it.
func windowBackReads(through time.Time) []paintRead {
	longest := []int{figureSpan - 1, figureSpan}
	var reads []paintRead
	named := map[string]bool{}
	add := func(read paintRead) {
		if !named[read.name] {
			named[read.name] = true
			reads = append(reads, read)
		}
	}
	for back := range FigureLead + 1 {
		for _, n := range longest {
			end := through.AddDate(0, 0, -back-n)
			for _, m := range longest {
				window := rangeOf(m, end)
				add(paintRead{name: fmt.Sprintf("%d days to %s", m, end.Format(time.DateOnly)), window: window})
				for _, length := range FigureLengths {
					compare := rangeOf(length, end.AddDate(0, 0, -m))
					add(paintRead{name: fmt.Sprintf("%d days to %s against %s", m, end.Format(time.DateOnly), daysText(compare)), window: window, compare: &compare})
				}
			}
		}
	}
	return reads
}

// readsOf is shapes as paintReads.
func readsOf(shapes []readShape) []paintRead {
	reads := make([]paintRead, len(shapes))
	for index, shape := range shapes {
		reads[index] = paintRead{name: shape.name, window: shape.window, compare: &shape.compare}
	}
	return reads
}

// buildPierAndQuay writes seedPierAndQuay's history with a logged eval of each project whose
// readings of acme/web are rows of its cut of it, and builds it whole.
func buildPierAndQuay(t *testing.T, r *refresherRig) {
	t.Helper()
	day := seedPierAndQuay(t, r)
	for _, project := range []string{"PIER", "QUAY"} {
		r.logReviews(t, project, day, webRepo)
	}
	r.settle(t)
	r.expectBuilt(t, "the first whole build", refresherToday)
}

// pierMoveCuts is the cuts PIER's move to acme/quay marks over buildPierAndQuay's history
// (movePierToQuay), in key order: PIER's and QUAY's own rows ("") and their cuts of acme/quay.
var pierMoveCuts = []staleCut{{project: "PIER"}, {project: "PIER", repo: quayRepo}, {project: "QUAY"}, {project: "QUAY", repo: quayRepo}}

// movePierToQuay writes buildPierAndQuay's history and publishes PIER's move to acme/quay over it
// (publishPierToQuay). It answers the evals each mark names, by cut.
func movePierToQuay(t *testing.T, r *refresherRig) map[staleCut][]string {
	t.Helper()
	buildPierAndQuay(t, r)
	return r.publishPierToQuay(t)
}

// publishPierToQuay moves PIER's default to acme/quay over buildPierAndQuay's history, which a page
// alone publishes (pageAlone): its commit marks PIER's and QUAY's own cuts ("") and their cuts of
// acme/quay stale (pierMoveCuts) and folds the first paint of each into a staging, which the merge
// after its commit and its drain writes into the stored figures, and leaves their refolds to begin
// (expectMarks). It answers the evals each mark names, by cut.
func (r *refresherRig) publishPierToQuay(t *testing.T) map[staleCut][]string {
	t.Helper()
	r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
	r.pageAlone(t)
	marked := markedEvals(r.staleMarks(t))
	if cuts := slices.SortedFunc(maps.Keys(marked), compareStaleCuts); !slices.Equal(cuts, pierMoveCuts) {
		t.Fatalf("PIER's move to %s marked the cuts %v, and the check needs PIER's and QUAY's own rows and %s alone", quayRepo, cuts, quayRepo)
	}
	r.expectMarks(t, "the page that published PIER's move to "+quayRepo, marked)
	return marked
}

// renameLegionDefault writes the delivery and Legion histories (seedHistories), gives the Legion
// project acme/legion as its default repository, builds it whole, calls before with the project's
// cuts of acme/legion and acme/legion-next, and renames acme/legion to acme/legion-next by the
// boot's rename pass (store.RewriteRenamedRepositories), which marks the project's cuts of the old
// and the new name stale, each naming the project's evals that hold a listed ':default' row
// (DefaultRowEvalsQuery), their first paints owed: the new name's stored figures hold none of the
// project's ':default' rows, which its day rows now hold, and the old name's hold them. It answers
// the marks, by cut, each naming those evals.
func renameLegionDefault(t *testing.T, r *refresherRig, before func(cuts []staleCut)) map[staleCut][]string {
	t.Helper()
	ctx, pool := t.Context(), r.database.Pool
	_, legion := r.seedHistories(t)
	project := legion.Project
	r.exec(t, "give the Legion project a default repository", `update projects set default_repo = $2 where key = $1`, project, "acme/legion")
	r.settle(t)
	r.expectBuilt(t, "the first whole build", refresherToday)
	before([]staleCut{{project: project, repo: "acme/legion"}, {project: project, repo: "acme/legion-next"}})
	r.exec(t, "declare the rename of acme/legion", `insert into repo_projects (repo, project, created_by, renamed_to)
		values ('acme/legion', $1, '{"kind":"user","id":"alice"}', 'acme/legion-next')`, project)
	pairs, err := store.ReadRepoRenames(ctx, pool)
	if err != nil {
		t.Fatalf("read the rename pairs: %v", err)
	}
	if pass := store.RewriteRenamedRepositories(ctx, pool, pairs); pass.Err() != nil || pass.Failures != 0 {
		t.Fatalf("the boot's rename pass = %+v (%v), want no failure", pass, pass.Err())
	}
	rows, err := pool.Query(ctx, DefaultRowEvalsQuery, []string{project})
	if err != nil {
		t.Fatalf("read the evals of %s that hold ':default' rows: %v", project, err)
	}
	var defaults []string
	var holder, evalID string
	if _, err := pgx.ForEachRow(rows, []any{&holder, &evalID}, func() error {
		defaults = append(defaults, evalID)
		return nil
	}); err != nil {
		t.Fatalf("read the evals of %s that hold ':default' rows: %v", project, err)
	}
	slices.Sort(defaults)
	if len(defaults) == 0 {
		t.Fatalf("no eval of %s holds a listed ':default' row, and the check needs some", project)
	}
	marked := map[staleCut][]string{}
	for cut, mark := range r.staleMarks(t) {
		if mark.ready != nil || !slices.Equal(mark.evals, defaults) {
			t.Fatalf("the rename pass left %s's cut of %s marked at %s, want %v named and its first paint owed", cut.project, cut.repo, mark, defaults)
		}
		marked[cut] = mark.evals
	}
	if want := []staleCut{{project: project, repo: "acme/legion"}, {project: project, repo: "acme/legion-next"}}; !slices.Equal(slices.SortedFunc(maps.Keys(marked), compareStaleCuts), want) {
		t.Fatalf("the rename pass marked the cuts %v, want %v", slices.SortedFunc(maps.Keys(marked), compareStaleCuts), want)
	}
	return marked
}

// readCutIn reads in q, the pool or a snapshot (snapshotNow), the state the eval list's read of cut
// folds for every read of reads, read once over every window and compare range of them
// (readListStateIn): of the cut's one repository, or of none for the project's own rows.
func (r *refresherRig) readCutIn(t *testing.T, q delivery.Querier, cut staleCut, reads []paintRead) listState {
	t.Helper()
	ranges := make([]Range, 0, 2*len(reads))
	for _, read := range reads {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	var repos []string
	if cut.repo != "" {
		repos = []string{cut.repo}
	}
	page, err := r.registry.Current(t.Context(), []string{cut.project}, "", 200, 0)
	if err != nil {
		t.Fatalf("read %s's evals: %v", cut.project, err)
	}
	return readListStateIn(t, q, cut.project, repos, page.Items, ranges...)
}

// expectReads makes each of reads of each cut of marked, of its one repository or of none for the
// project's own rows, and checks that each eval of the cut's mark is stated from the stored figures
// where stored answers true for the cut, and from its day rows where it answers false, every eval
// of each read the fold of its day rows. It reads each cut's state once, over every range of reads
// (readCutIn), and makes each read of it as listValues makes one (listState.values).
func (r *refresherRig) expectReads(t *testing.T, what string, marked map[staleCut][]string, reads []paintRead, stored func(staleCut) bool) {
	t.Helper()
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		fromStored := stored(cut)
		state := r.readCutIn(t, r.database.Pool, cut, reads)
		for _, read := range reads {
			stated, folded, fromFigures := state.values(t, read.window, read.compare)
			for _, id := range slices.Sorted(maps.Keys(folded)) {
				if (marked[cut] == nil || slices.Contains(marked[cut], id)) && fromFigures[id] != fromStored {
					t.Errorf("%s: the read of %s's %s over %s states %s, which its mark names, from the stored figures %t, want %t",
						what, cut.project, cut.repo, read.name, id, fromFigures[id], fromStored)
				}
				if stated[id] != folded[id] {
					t.Errorf("%s: the read of %s's %s over %s states %s's values in %d bytes that differ from the fold of its day rows' %d at byte %d",
						what, cut.project, cut.repo, read.name, id, len(stated[id]), len(folded[id]), firstDiffering(stated[id], folded[id]))
				}
			}
		}
	}
}

// expectHeldReads makes each of reads of each cut of marked, as expectReads makes them, of cuts
// whose marks owe their first paints: each eval of the cut's mark is stated from the stored
// figures, with the values held states of it (readPaintStates, read before the write that marked
// the cut), and every other eval as the fold of its day rows. No first paint folds day rows: one
// of a cut whose mark owes it reads one committed state, the stored figures as they stood before
// that write, until the refresher's first-paint batch of the mark commits (figures_read.go). It
// answers how many of the values it checked against held differ from the fold of the day rows that
// stand, the reads the write moved.
func (r *refresherRig) expectHeldReads(t *testing.T, what string, marked map[staleCut][]string, reads []paintRead, held paintStates) int {
	t.Helper()
	moved := 0
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		state := r.readCutIn(t, r.database.Pool, cut, reads)
		for _, read := range reads {
			stated, folded, fromFigures := state.values(t, read.window, read.compare)
			for _, id := range slices.Sorted(maps.Keys(folded)) {
				if marked[cut] != nil && !slices.Contains(marked[cut], id) {
					if stated[id] != folded[id] {
						t.Errorf("%s: the read of %s's %s over %s states %s's values in %d bytes that differ from the fold of its day rows' %d at byte %d",
							what, cut.project, cut.repo, read.name, id, len(stated[id]), len(folded[id]), firstDiffering(stated[id], folded[id]))
					}
					continue
				}
				if !fromFigures[id] {
					t.Errorf("%s: the read of %s's %s over %s states %s, which its mark names, from its day rows, and no first paint folds them",
						what, cut.project, cut.repo, read.name, id)
				}
				was, ok := held.stated[paintStateKey(cut, read.name, id)]
				switch {
				case !ok:
					t.Errorf("%s: the read of %s's %s over %s states %s, which no read before the write stated", what, cut.project, cut.repo, read.name, id)
				case stated[id] != was:
					t.Errorf("%s: the read of %s's %s over %s states %s's values in %d bytes that differ from the %d the stored figures stated before the write, at byte %d",
						what, cut.project, cut.repo, read.name, id, len(stated[id]), len(was), firstDiffering(stated[id], was))
				case was != folded[id]:
					moved++
				}
			}
		}
	}
	return moved
}

// figureLineKey is the cut, the eval and the day of the stored figures row line names (rangeLine,
// dayFigureLine): a range row's end day, or a day row's day, and whether it is a range row.
func figureLineKey(t *testing.T, line string) (staleCut, string, time.Time, bool) {
	t.Helper()
	var kind, project, repo, deployRepo, day, evalID string
	var days int
	fields, format := []any{&kind, &project, &repo, &deployRepo, &day, &evalID}, "%s %s %q %q %s %s"
	ranged := strings.HasPrefix(line, "range ")
	if ranged {
		fields, format = []any{&kind, &project, &repo, &deployRepo, &days, &day, &evalID}, "%s %s %q %q %d %s %s"
	}
	if _, err := fmt.Sscanf(line, format, fields...); err != nil {
		t.Fatalf("read the stored figures row %q: %v", line, err)
	}
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatalf("read the day of the stored figures row %q: %v", line, err)
	}
	return staleCut{project: project, repo: repo}, evalID, at, ranged
}

// expectPaintTruth checks that every stored row of the first paint of through (firstPaintOf) of
// each eval marked names, in its cut (every eval of it where it names none), holds truth's
// figures, and that truth holds each of them: the stored rows a first paint reads of the evals a
// mark names are the fold of the rows that stand. It fails where it finds no such row, which would
// make the check hold of nothing, and logs how many range rows and day rows it checked.
func expectPaintTruth(t *testing.T, what string, through time.Time, marked map[staleCut][]string, stored, truth map[string]figureRow) {
	t.Helper()
	paint := firstPaintOf(through)
	of := func(line string) bool {
		cut, evalID, day, ranged := figureLineKey(t, line)
		evals, held := marked[cut]
		switch {
		case !held || evals != nil && !slices.Contains(evals, evalID):
			return false
		case ranged:
			return paint.holds(day)
		}
		return dayIn(day, paint.days)
	}
	checked, ranged := 0, 0
	var wrong []string
	for _, line := range slices.Sorted(maps.Keys(truth)) {
		if !of(line) {
			continue
		}
		checked++
		if strings.HasPrefix(line, "range ") {
			ranged++
		}
		if row, held := stored[line]; !held {
			wrong = append(wrong, "missing "+line)
		} else if !row.same(truth[line]) {
			wrong = append(wrong, "stale "+line)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(stored)) {
		if _, held := truth[line]; !held && of(line) {
			wrong = append(wrong, "extra "+line)
		}
	}
	if checked == 0 {
		t.Fatalf("%s: the first paint through %s holds no row of the evals the marks %v name, and the check needs some", what, through.Format(time.DateOnly), marked)
	}
	if len(wrong) > 0 {
		t.Errorf("%s: %d of the %d rows of the first paint through %s are not the fold of the day rows that stand, first ones:\n\t%s",
			what, len(wrong), checked, through.Format(time.DateOnly), strings.Join(wrong[:min(len(wrong), 12)], "\n\t"))
	}
	t.Logf("%s: the first paint through %s holds %d rows of the evals the marks name, %d of ranges over %d end days and %d of days over %d days",
		what, through.Format(time.DateOnly), checked, ranged, len(paint.picked), checked-ranged, rangeDays(paint.days))
}

// foldFirstPaints folds the first paint of each cut of marked (FoldFirstPaint), as the boot and the
// refresher's first batches fold them, checks that each folded the first paint of through, and
// logs how many statements each sent and how many stored rows they wrote in all.
func (r *refresherRig) foldFirstPaints(t *testing.T, marked map[staleCut][]string, through time.Time) {
	t.Helper()
	sent := &statementTimes{on: true, total: map[string]time.Duration{}, count: map[string]int{}}
	traced := storetest.TracedStore(t, r.database, sent)
	before := r.storedFigures(t)
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		from := sent.statements()
		paint, err := FoldFirstPaint(t.Context(), traced.Pool, r.build, cut.project, cut.repo)
		if err != nil {
			t.Fatalf("fold the first paint of %s's cut of %s: %v", cut.project, cut.repo, err)
		}
		if !paint.Folded || !paint.Through.Equal(through) || paint.Evals == 0 {
			t.Fatalf("the first paint of %s's cut of %s folded %+v, want the first paint through %s of its evals", cut.project, cut.repo, paint, through.Format(time.DateOnly))
		}
		t.Logf("the first paint of %s's cut %q folded %d evals in %d statements", cut.project, cut.repo, paint.Evals, sent.statements()-from)
	}
	t.Logf("the first paints of %d cuts wrote %d stored rows", len(marked), len(writtenFigures(before, r.storedFigures(t))))
}

// TestAnOwedFirstPaintReadsTheStoredFiguresFromBeforeItsMarkUntilItsBatchCommits (choice C; it was
// TestAFirstPaintIsReadFromTheStoredFiguresOnceItsBatchCommits, whose reads before the batch
// folded the day rows): over the delivery and Legion histories, the boot's rename pass renames the
// Legion project's published default (renameLegionDefault), which marks its cuts of the old and
// the new name stale, each naming the project's evals that hold a listed ':default' row, their
// first paints owed, and leaves the new name's stored figures without the project's ':default'
// rows that its day rows now hold. Every read a first paint of either cut names (firstPaintReads:
// each window of FigureLengths ending on each of the last three end days, with no compare range
// and with one ending each of FigureLengths days before it), and every read one window back that a
// first paint names (windowBackReads: 84 or 85 days ending where a compare range of 84 or 85 days
// of the current window ends), states every eval the marks name from the stored figures as they
// stood before the rename, one committed state, until the first-paint batch of the cut commits
// (expectHeldReads), and some of those values differ from the fold of the rows that stand, so the
// check holds of a write that moved a first paint; once it has, with no later batch of the refold,
// every such read states them from the stored figures, each the fold of its day rows, and every
// stored row of the first paint is the fold of the rows that stand (expectPaintTruth). A read of a
// window ending a day before the earliest a first paint names, or of a first paint's window with a
// compare range no first paint names (pastShapes), still states them from their day rows, each the
// fold of those rows. Red where a first paint of a cut whose mark owes it folds its day rows, as
// choice A read it: the reads before the batch then state the fold of the rows that stand. Red too
// where the first paint leaves out a window end a first paint names, the bench's first paint
// ending today among them, or a compare range one window back of one, or the ranges and days of a
// read one window back, or folds too few of its days; and where a read serves the stored figures
// of a past window the first paint did not fold.
func TestAnOwedFirstPaintReadsTheStoredFiguresFromBeforeItsMarkUntilItsBatchCommits(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	through := refresherToday.AddDate(0, 0, FigureLead)
	reads := append(firstPaintReads(through), windowBackReads(through)...)
	var held paintStates
	marked := renameLegionDefault(t, r, func(cuts []staleCut) { held = r.readPaintStates(t, "before the rename", cuts, reads) })
	never := func(staleCut) bool { return false }
	if moved := r.expectHeldReads(t, "before the first-paint batch", marked, reads, held); moved == 0 {
		t.Errorf("no value the reads before the first-paint batch state differs from the fold of the rows that stand, and the check needs a rename that moved a first paint")
	}
	r.foldFirstPaints(t, marked, through)
	marks := r.staleMarks(t)
	if cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts); !slices.Equal(cuts, slices.SortedFunc(maps.Keys(marked), compareStaleCuts)) {
		t.Fatalf("the first-paint batches left the cuts %v marked, want the %d the rename marked", cuts, len(marked))
	}
	for cut, mark := range marks {
		if mark.generation != 1 || mark.ready == nil || !mark.ready.Equal(through) || mark.next != nil {
			t.Errorf("the first-paint batch left %s's cut of %s marked at %s, want generation 1 with its first paint folded through %s and its refold to begin",
				cut.project, cut.repo, mark, through.Format(time.DateOnly))
		}
	}
	expectPaintTruth(t, "after the first-paint batch", through, marked, r.storedFigures(t), r.truthFigures(t))
	r.expectReads(t, "after the first-paint batch", marked, reads, func(staleCut) bool { return true })
	r.expectReads(t, "after the first-paint batch, of the past", marked, readsOf(pastShapes()), never)
	t.Logf("%d reads of each of %d cuts of a first paint", len(reads), len(marked))
}

// TestAMovesPageStagesTheFirstPaintOfEveryCutItMarksInItsCommitAndMergesThemAfterIt (form 3; it
// was TestAMovesPageFoldsTheFirstPaintOfEveryCutItMarksAfterItsCommit): over buildPierAndQuay's
// history, PIER's default moves to acme/quay, and a page alone publishes it (publishPierToQuay),
// with no refresher pass after it. Its commit marks every cut the move moves rows of, PIER's and
// QUAY's own rows ("") among them, folds the first paint of each into a staging and points its
// mark at the staging (precommit.go), and writes PIER's published default and no stored figure;
// the merge of the staging after the commit (mergeStagedPaint) writes those first paints into the
// stored figures and points the marks at nothing, in one transaction of its own, so each stored
// figure the page wrote carries that transaction's id, which last wrote its cut's mark too
// (expectOneCommit). Each mark holds its first paint folded through the last end day
// (expectMarks), every stored row of each first paint is the fold of the rows that stand under the
// new defaults (expectPaintTruth), and every read a first paint of each cut names
// (firstPaintReads, and windowBackReads one window back) states every eval from the stored
// figures, each the fold of its day rows. Red where the commit writes the stored figures itself:
// its transaction then wrote them. Red too where the commit leaves the own rows unmarked, or stages
// no first paint: the reads then state, from the stored figures, the figures of the defaults
// before the move.
func TestAMovesPageStagesTheFirstPaintOfEveryCutItMarksInItsCommitAndMergesThemAfterIt(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	buildPierAndQuay(t, r)
	figures := r.xmins(t, figureXmins)
	marked := r.publishPierToQuay(t)
	if written := r.expectOneCommit(t, "the page that published PIER's move to "+quayRepo, "PIER", figures); written == 0 {
		t.Errorf("the page that published PIER's move to %s wrote no stored figure, and the check needs the first paints the merge after its commit writes", quayRepo)
	}
	through := refresherToday.AddDate(0, 0, FigureLead)
	expectPaintTruth(t, "right after the move's page", through, marked, r.storedFigures(t), r.truthFigures(t))
	r.expectReads(t, "right after the move's page", marked, append(firstPaintReads(through), windowBackReads(through)...), func(staleCut) bool { return true })
}

// TestAMovesCommitWritesNoStoredFigureAndItsStagedFirstPaintsMergeNoDayOutsideThem (form 3; it was
// TestAMovesCommitWritesNoFigureAndItsFirstPaintsFoldNoDayOutsideThem): over seedPierAndQuay's
// history, once it is built whole, a stored day row of PIER's pr-open-to-merge 400 days back, which
// no day row holds, is put in PIER's own cut and in its cut of acme/quay, as a write long past might
// have left one: a fold of the cut's history would find it and delete it. PIER's default then moves
// to acme/quay and a page alone publishes it (publishPierToQuay's move): its commit marks both
// cuts, naming pr-open-to-merge, folds their first paints into a staging and points the marks at
// it, and writes no stored row; the merge of the staging after the commit writes those first paints
// alone and leaves both rows standing. Every stored row written from the commit until the page
// returns carries the transaction id of the merge, which last wrote its cut's mark too
// (expectOneCommit), and every stored row written or deleted is one of the first paint of a cut
// the commit marked (firstPaintOf): no fold reads the cuts' history. Once the refresher settles,
// its refold has come down to the rows 400 days back and deleted them, and the stored figures are
// the fold of the rows that stand. Red where the commit writes the stored figures itself, and where
// a fold of a first paint folds again every day of the project's delivery evals, as a move's commit
// did before the first paints: the stamp read of every day finds the rows, which it deletes.
func TestAMovesCommitWritesNoStoredFigureAndItsStagedFirstPaintsMergeNoDayOutsideThem(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	seedPierAndQuay(t, r)
	r.settle(t)
	r.expectBuilt(t, "the first whole build", refresherToday)
	evalID, longPast := EvalID("PIER", SlugPROpenToMerge), refresherToday.AddDate(0, 0, -400)
	cuts := []staleCut{{project: "PIER"}, {project: "PIER", repo: quayRepo}}
	for _, cut := range cuts {
		r.exec(t, "put a stored day row long past", `insert into eval_day_figures (project_key, repo, day, eval_id, fold_key, figures, rows_stamp, built_by)
			values ($1, $2, $3, $4, 1, '\x00', 1, 'test')`, cut.project, cut.repo, longPast, evalID)
	}
	before, figures := r.storedFigures(t), r.xmins(t, figureXmins)
	r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
	r.pageAlone(t)
	r.expectOneCommit(t, "the page that published PIER's move to "+quayRepo, "PIER", figures)
	marks := r.staleMarks(t)
	through := refresherToday.AddDate(0, 0, FigureLead)
	for _, cut := range cuts {
		if mark, held := marks[cut]; !held || !slices.Contains(mark.evals, evalID) || mark.ready == nil || !mark.ready.Equal(through) {
			t.Fatalf("the move's page left %s's cut %q marked %t at %s, and the check needs it to name %s with its first paint folded", cut.project, cut.repo, held, mark, evalID)
		}
	}
	after := r.storedFigures(t)
	for _, cut := range cuts {
		if _, held := after[dayFigureLine(cut.project, cut.repo, "", longPast, evalID)]; !held {
			t.Errorf("the move's page deleted the stored day row of %s 400 days back in %s's cut %q: it read the cut's history", evalID, cut.project, cut.repo)
		}
	}
	paint := firstPaintOf(through)
	written := writtenFigures(before, after)
	if len(written) == 0 {
		t.Errorf("the move's page wrote no stored row, and the check of what it wrote needs its first paints' rows")
	}
	for _, line := range written {
		cut, _, day, ranged := figureLineKey(t, line)
		_, marked := marks[cut]
		if !marked || ranged && !paint.holds(day) || !ranged && (day.Before(paint.days.From) || !day.Before(paint.days.To)) {
			t.Errorf("the move's page wrote or deleted %s, no row of the first paint of a cut its commit marked", line)
		}
	}
	r.settle(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the passes after the move settled with the cuts %v stale", marks)
	}
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// TestAWriteAfterTheFirstPaintKeepsItsStoredFiguresTheFoldOfTheRows: over movePierToQuay's move,
// whose page folded the first paint of every cut it marked after its commit, and before any batch
// of their refold, acme/quay#1, a pull request whose rows the move moved into PIER's cut of
// acme/quay, is opened two hours earlier, and the page that reads the change writes its day rows
// (pageAlone): the write folds the figures of the days it moved in every cut its rows reach, the
// stale ones among them (foldFiguresInTx), so it rewrites stored rows of PIER's first paint, every
// stored row of every first paint is the fold of the rows that stand (expectPaintTruth), and a
// first paint of each cut states every eval from the stored figures, each the fold of its day
// rows. Red where a write folds the figures of its project's own rows alone, or leaves a stale cut
// to its refold: the first paint then states PIER's pr-open-to-merge from figures of the rows
// before the write.
func TestAWriteAfterTheFirstPaintKeepsItsStoredFiguresTheFoldOfTheRows(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	marked := movePierToQuay(t, r)
	through := refresherToday.AddDate(0, 0, FigureLead)
	painted := r.storedFigures(t)
	day := refresherToday.AddDate(0, 0, -1)
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: quayRepo, Number: 1, Title: "PIER-1: change the pier", URL: "https://github.com/" + quayRepo + "/pull/1", Author: "dev-ana",
		CreatedAt: new(day.Add(6 * time.Hour)), MergedAt: new(day.Add(9 * time.Hour)), Sessions: []string{},
		Attribution: &delivery.AttributionInputs{TitleKeys: []string{"PIER-1"}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{}},
	}); err != nil {
		t.Fatalf("open %s#1 two hours earlier: %v", quayRepo, err)
	}
	r.pageAlone(t)
	pier := staleCut{project: "PIER", repo: quayRepo}
	if mark := r.staleMarks(t)[pier]; mark.ready == nil || mark.next != nil {
		t.Fatalf("the page left PIER's cut of %s marked at %+v, and the check needs its first paint folded and its refold to begin", quayRepo, mark)
	}
	expectPaintTruth(t, "after the write", through, marked, r.storedFigures(t), r.truthFigures(t))
	r.expectReads(t, "after the write", marked, firstPaintReads(through), func(staleCut) bool { return true })
	written := 0
	for _, line := range writtenFigures(painted, r.storedFigures(t)) {
		if cut, evalID, _, _ := figureLineKey(t, line); cut == pier && slices.Contains(marked[pier], evalID) {
			written++
		}
	}
	if written == 0 {
		t.Errorf("the write of %s#1's day rows rewrote no stored row of the evals PIER's mark of %s names", quayRepo, quayRepo)
	}
	t.Logf("the write rewrote %d stored rows of the evals PIER's mark names in its stale cut of %s", written, quayRepo)
}

// TestANewDaysFirstPaintIsFoldedFirstAndReadFromTheStoredFiguresThroughout (choice C; it was
// TestANewDaysFirstPaintIsFoldedFirstAndReadOnceItIs, whose reads ended on the walk's new end day,
// which no live view reads on the new UTC day, and folded the day rows before the new day's first
// paint): over movePierToQuay's move, whose page folded in its commit the first paint of today's
// last end day of every cut it marked, a new UTC day comes and the figures walk folds the new last
// end day of every cut (walkFigures, alone of the pass), the marked ones among them. Each pass of
// the new day under an owed wake folds the new day's first paint of the next cut in the byte order
// of their keys, before any batch of a refold, and stops (the marks' ready_through and
// held_through). The live view's reads of each preset on the new day (liveViewReads), whose window
// ends on the end day the figures stood built through before the walk, state every eval each mark
// names from the stored figures on the new day before the walk, after it, and after each of those
// passes, each the fold of its day rows, and fold no day rows: a cut whose mark owes the new end
// day's first paint answers the end day it was last whole through (builtCut.answers), the live
// view's. Red where a mark whose first paint was folded on an earlier day owes none: no pass of the
// new day folds its first paint, and its mark stays folded through the old day.
func TestANewDaysFirstPaintIsFoldedFirstAndReadFromTheStoredFiguresThroughout(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	marked := movePierToQuay(t, r)
	through := refresherToday.AddDate(0, 0, FigureLead)
	r.now = r.now.AddDate(0, 0, 1)
	next := through.AddDate(0, 0, 1)
	reads := liveViewReads(through)
	stored := func(staleCut) bool { return true }
	r.expectReads(t, "on the new day, before its figures walk", marked, reads, stored)
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the refresher's pass of the new day: %v", err)
	}
	if _, err := pass.walkFigures(ctx); err != nil {
		t.Fatalf("walk the figures of the new day: %v", err)
	}
	r.expectBuilt(t, "the figures walk of the new day", refresherToday.AddDate(0, 0, 1))
	cuts := slices.SortedFunc(maps.Keys(marked), compareStaleCuts)
	r.expectReads(t, "before the new day's first paints", marked, reads, stored)
	for folded := range cuts {
		r.owedPass(t, &gapBatch{})
		marks := r.staleMarks(t)
		for index, cut := range cuts {
			want := through
			if index <= folded {
				want = next
			}
			if mark := marks[cut]; mark.ready == nil || !mark.ready.Equal(want) || mark.next != nil {
				t.Fatalf("pass %d of the new day left %s's cut %q marked at %s, want its first paint folded through %s, its refold to begin", folded+1, cut.project, cut.repo,
					mark, want.Format(time.DateOnly))
			}
		}
		r.expectReads(t, fmt.Sprintf("after pass %d of the new day", folded+1), marked, reads, stored)
	}
}

// TestTheBootFoldsTheFirstPaintOfEveryMarkBeforeItServes: over movePierToQuay's move, with each
// mark naming every eval (evals null), and its first paint owed, a read of a first paint of each
// cut states every eval from the stored figures as they stand, as no first paint folds day rows
// (choice C): those the move's merge wrote, each the fold of its day rows. The boot's fold
// (FoldFirstPaintsAtBoot), with no process holding the refresher's lease, takes it and folds the
// first paint of every mark, every eval of each, waiting for no one: no mark owes a first paint
// once it returns, every stored row of every first paint is the fold of the rows that stand, and a
// first paint of each cut states every eval from the stored figures, each the fold of its day rows.
// Red where the boot folds nothing, or skips a mark that names every eval.
func TestTheBootFoldsTheFirstPaintOfEveryMarkBeforeItServes(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	marked := movePierToQuay(t, r)
	r.exec(t, "name every eval of each mark and owe its first paint", `update eval_figure_cuts_stale set evals = null, ready_through = null`)
	every := map[staleCut][]string{}
	for cut := range marked {
		every[cut] = nil
	}
	through := refresherToday.AddDate(0, 0, FigureLead)
	r.expectReads(t, "before the boot", every, readsOf(moveShapes()), func(staleCut) bool { return true })
	folded, err := FoldFirstPaintsAtBoot(ctx, pool, storetest.Leases(t, pool), r.build)
	if err != nil || folded.Marks != len(every) || folded.Evals == 0 || folded.Waited {
		t.Fatalf("the boot's fold answered %+v (%v), want the first paints of %d marks folded with no wait", folded, err, len(every))
	}
	if owed, err := owedFirstPaints(ctx, pool); err != nil || len(owed) != 0 {
		t.Fatalf("after the boot's fold the marks %v owe a first paint (%v), want none", owed, err)
	}
	marks := r.staleMarks(t)
	if cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts); !slices.Equal(cuts, slices.SortedFunc(maps.Keys(every), compareStaleCuts)) {
		t.Fatalf("the boot left the cuts %v marked, want the %d the move marked", cuts, len(every))
	}
	for cut, mark := range marks {
		if mark.ready == nil || !mark.ready.Equal(through) || mark.evals != nil {
			t.Errorf("the boot left %s's cut of %s marked at %+v, want its first paint of every eval folded through %s", cut.project, cut.repo, mark, through.Format(time.DateOnly))
		}
	}
	expectPaintTruth(t, "after the boot", through, every, r.storedFigures(t), r.truthFigures(t))
	r.expectReads(t, "after the boot", every, firstPaintReads(through), func(staleCut) bool { return true })
}

// markReads is a tracer (storetest.TracedStore) that counts the reads of the stale marks a boot's
// fold makes on the pool it traces (owedFirstPaints, one at the start of each of its rounds), and
// closes the channel each after answered once that many more of them have begun.
type markReads struct {
	mu    sync.Mutex
	reads int
	waits []markWait
}

// markWait is one wait of markReads.after: the count of reads it waits for, and its channel.
type markWait struct {
	at      int
	reached chan struct{}
}

// after is a channel closed once n more reads of the marks than have begun so far have begun.
func (m *markReads) after(n int) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	reached := make(chan struct{})
	m.waits = append(m.waits, markWait{at: m.reads + n, reached: reached})
	return reached
}

func (m *markReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "from eval_figure_cuts_stale order by") {
		return ctx
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	m.waits = slices.DeleteFunc(m.waits, func(wait markWait) bool {
		if m.reads < wait.at {
			return false
		}
		close(wait.reached)
		return true
	})
	return ctx
}

func (m *markReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestABootWaitsForTheFirstPaintsTheProcessHoldingTheLeaseFolds: over movePierToQuay's move, its
// marks' first paints owed again, while another session holds the refresher's lease, as another
// process's refresher pass holds it, the boot's fold (FoldFirstPaintsAtBoot) neither folds nor
// skips: one the test cancels once it has read the marks a second time, a round of
// firstPaintBootWait after its first, answers the context's error, having waited, the first paints
// still owed; another, once it has read the marks a second time, has not answered, the first paints
// still owed, and once the holder folds them (FoldFirstPaint, as its pass folds them first) and
// gives the lease back, it answers, having waited and folded none itself, with no mark owing a
// first paint. Red where a boot that finds the lease held goes on at once: the server would then
// serve a first paint the fold of the day rows.
func TestABootWaitsForTheFirstPaintsTheProcessHoldingTheLeaseFolds(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	marked := movePierToQuay(t, r)
	r.exec(t, "owe each mark's first paint", `update eval_figure_cuts_stale set ready_through = null`)
	held, release, released := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	t.Cleanup(free)
	holder, waiter := storetest.Leases(t, pool), storetest.Leases(t, pool)
	go func() {
		var folded error
		duty.Exclusive(context.Background(), nil, holder, RefresherLease, time.Time{}, 0, func(ctx context.Context) {
			close(held)
			<-release
			for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
				if _, err := FoldFirstPaint(ctx, pool, r.build, cut.project, cut.repo); err != nil {
					folded = err
					return
				}
			}
		})
		released <- folded
	}()
	testwait.Receive(t, "the other session's take of the refresher's lease", held)
	owes := func(what string) {
		t.Helper()
		if owed, err := owedFirstPaints(ctx, pool); err != nil || len(owed) != len(marked) {
			t.Fatalf("%s: the marks %v owe a first paint (%v), want the %d marked", what, owed, err, len(marked))
		}
	}
	reads := &markReads{}
	booting := storetest.TracedStore(t, r.database, reads).Pool
	type answer struct {
		folded FirstPaintsAtBoot
		err    error
	}
	boot := func(ctx context.Context) <-chan answer {
		answered := make(chan answer, 1)
		go func() {
			folded, err := FoldFirstPaintsAtBoot(ctx, booting, waiter, r.build)
			answered <- answer{folded, err}
		}()
		return answered
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	second := reads.after(2)
	answered := boot(cancelled)
	testwait.Receive(t, "the second read of the marks by the boot the test then cancels", second)
	cancel()
	got := testwait.Receive(t, "the answer of the boot the test cancelled", answered)
	if !errors.Is(got.err, context.Canceled) || !got.folded.Waited || got.folded.Marks != 0 {
		t.Fatalf("the boot's fold the test cancelled while another session held the lease answered %+v (%v), want a wait and no fold, ended by the cancel", got.folded, got.err)
	}
	owes("after the cancelled boot")
	second = reads.after(2)
	answered = boot(ctx)
	testwait.Receive(t, "the boot's second read of the marks while another session holds the lease", second)
	select {
	case got := <-answered:
		t.Fatalf("the boot's fold answered %+v (%v) while another session held the lease and the first paints were owed, want it to wait", got.folded, got.err)
	default:
	}
	owes("while the boot waits")
	free()
	if err := testwait.Receive(t, "the lease holder's fold of the first paints", released); err != nil {
		t.Fatalf("the lease holder's fold of the first paints: %v", err)
	}
	got = testwait.Receive(t, "the boot's answer once the lease holder folded the first paints and gave the lease back", answered)
	if got.err != nil || !got.folded.Waited || got.folded.Marks != 0 {
		t.Fatalf("the boot's fold answered %+v (%v), want a wait and no fold of its own", got.folded, got.err)
	}
	if owed, err := owedFirstPaints(ctx, pool); err != nil || len(owed) != 0 {
		t.Fatalf("once the boot's fold answered the marks %v owe a first paint (%v), want none", owed, err)
	}
}

// TestAReadOfAStaleCutReadsOnlyTheStoredRowsItsGenerationFoldedAgain: of a cut whose figures are
// built through two days after today and whose mark names every eval, a read reads the stored
// figures (builtCut.serves) exactly where every stored row it reads is one the mark's generation
// has folded again: with the first paint of that day folded, the bench's first paint (84 days to
// today against the 84 before), the live view's 85 days to tomorrow against the 85 before, the
// same just after the next midnight, a day later against the compare range its page kept, 7 days
// to today against the week before, and one window back, where a compare range of 84 or 85 days of
// those reads ends, the bench's 84 days against the 84 before, the live view's 85 against the 85
// before, and 85 days with no compare range; with no first paint and no refold, none; with the
// first paint alone, no window ending a day before the earliest a first paint names, no compare
// range no first paint names, and no window two windows back; each of those once the refold,
// newest end day first, has come down past its compare range's end and its window's first day, and
// none of them before; a first paint of an earlier day none of the later day's windows; and an eval
// no mark names every read. Red where the first paint holds the windows ending through-1 and
// through alone, which leaves the bench's first paint to the fold of the day rows; where it holds
// no range or day of a read one window back, which leaves those reads to the fold of the day rows
// until the refold has come down past them; where a read of the past is served before the refold
// has folded its ranges and days; and where a first paint of an earlier day answers the windows of
// a later one.
func TestAReadOfAStaleCutReadsOnlyTheStoredRowsItsGenerationFoldedAgain(t *testing.T) {
	t.Parallel()
	today := refresherToday
	through := today.AddDate(0, 0, FigureLead)
	day := func(offset int) time.Time { return today.AddDate(0, 0, offset) }
	painted := func(at time.Time, next *time.Time) builtCut {
		paint := firstPaintOf(at)
		return builtCut{through: through, every: true, paint: &paint, next: next}
	}
	cases := []struct {
		what    string
		cut     builtCut
		eval    string
		window  Range
		compare *Range
		want    bool
	}{
		{"the bench's first paint", painted(through, nil), "", rangeOf(84, today), new(rangeOf(84, day(-84))), true},
		{"the live view's first paint", painted(through, nil), "", rangeOf(85, day(1)), new(rangeOf(85, day(1-84))), true},
		{"the live view just after a midnight", painted(through, nil), "", rangeOf(85, day(2)), new(rangeOf(85, day(1-84))), true},
		{"7 days to today", painted(through, nil), "", rangeOf(7, today), new(rangeOf(7, day(-7))), true},
		{"7 days to today with no compare range", painted(through, nil), "", rangeOf(7, today), nil, true},
		{"the bench's first paint with no first paint folded", builtCut{through: through, every: true}, "", rangeOf(84, today), new(rangeOf(84, day(-84))), false},
		{"7 days to yesterday", painted(through, nil), "", rangeOf(7, day(-1)), new(rangeOf(7, day(-8))), false},
		{"7 days to yesterday once the refold has folded yesterday", painted(through, new(day(-2))), "", rangeOf(7, day(-1)), new(rangeOf(7, day(-8))), true},
		{"7 days to yesterday before the refold has folded yesterday", painted(through, new(day(-1))), "", rangeOf(7, day(-1)), new(rangeOf(7, day(-8))), false},
		{"28 days to today against a week long past", painted(through, nil), "", rangeOf(28, today), new(rangeOf(7, day(-11))), false},
		{"28 days to today against a week the refold has passed", painted(through, new(day(-12))), "", rangeOf(28, today), new(rangeOf(7, day(-11))), true},
		{"84 days one window back", painted(through, nil), "", rangeOf(84, day(-83)), new(rangeOf(84, day(-167))), true},
		{"the bench's first paint one window back", painted(through, nil), "", rangeOf(84, day(-84)), new(rangeOf(84, day(-168))), true},
		{"the live view one window back", painted(through, nil), "", rangeOf(85, day(-84)), new(rangeOf(85, day(-169))), true},
		{"85 days ending on a first paint's compare end, with no compare range", painted(through, nil), "", rangeOf(85, day(-83)), nil, true},
		{"84 days one window back with no first paint folded", builtCut{through: through, every: true}, "", rangeOf(84, day(-83)), new(rangeOf(84, day(-167))), false},
		{"84 days one window back, the refold past both", painted(through, new(day(-168))), "", rangeOf(84, day(-83)), new(rangeOf(84, day(-167))), true},
		{"84 days two windows back", painted(through, nil), "", rangeOf(84, day(-167)), new(rangeOf(84, day(-251))), false},
		{"84 days two windows back, the refold past its window alone", painted(through, new(day(-184))), "", rangeOf(84, day(-167)), new(rangeOf(84, day(-251))), false},
		{"84 days two windows back, the refold past both", painted(through, new(day(-252))), "", rangeOf(84, day(-167)), new(rangeOf(84, day(-251))), true},
		{"85 days two windows back, with no compare range", painted(through, nil), "", rangeOf(85, day(-167)), nil, false},
		{"85 days two windows back, the refold past its first day", painted(through, new(day(-253))), "", rangeOf(85, day(-167)), nil, true},
		{"the live view's first paint with yesterday's first paint", painted(through.AddDate(0, 0, -1), nil), "", rangeOf(85, day(2)), new(rangeOf(85, day(2-85))), false},
		{"an eval no mark names", builtCut{through: through, stale: map[string]bool{"EVAL/marked": true}}, "EVAL/other", rangeOf(84, day(-83)), new(rangeOf(84, day(-167))), true},
		{"an eval a mark names", builtCut{through: through, stale: map[string]bool{"EVAL/marked": true}}, "EVAL/marked", rangeOf(84, today), new(rangeOf(84, day(-84))), false},
	}
	for _, tc := range cases {
		eval := cmp.Or(tc.eval, "EVAL/marked")
		if got := tc.cut.serves(eval, tc.window, tc.compare); got != tc.want {
			t.Errorf("%s: a read of %s against %s is served from the stored figures %t, want %t", tc.what, daysText(tc.window), comparedText(tc.compare), got, tc.want)
		}
	}
}

// endsWritten is, by the transaction that wrote them (the xmin of their rows), the end days of the
// stored range rows of each cut a transaction wrote between before and after: what each
// transaction of a refold or of a figures walk folded, where every row it folds moved since before.
// A deleted row names no transaction and is left out.
func endsWritten(t *testing.T, before, after map[string]figureRow) map[string]map[staleCut]map[time.Time]bool {
	t.Helper()
	written := map[string]map[staleCut]map[time.Time]bool{}
	for _, line := range writtenFigures(before, after) {
		row, held := after[line]
		if !held || !strings.HasPrefix(line, "range ") {
			continue
		}
		cut, _, end, _ := figureLineKey(t, line)
		if written[row.xmin] == nil {
			written[row.xmin] = map[staleCut]map[time.Time]bool{}
		}
		if written[row.xmin][cut] == nil {
			written[row.xmin][cut] = map[time.Time]bool{}
		}
		written[row.xmin][cut][end] = true
	}
	return written
}

// endDaysText is days, in order, as a message names them.
func endDaysText(days map[time.Time]bool) string {
	var named []string
	for _, day := range slices.SortedFunc(maps.Keys(days), time.Time.Compare) {
		named = append(named, day.Format(time.DateOnly))
	}
	return strings.Join(named, " ")
}

// TestAFoldKeyMoveIsFoldedAgainInBatchesNoneOfThemTheWholeHistory: over the logged history
// (seedLoggedQuantile: EVAL's review-latency, with readings on the three days before today, of
// EVAL's own cut and of acme/web's), built whole, a register write folds the eval by its largest
// value, which moves its fold key, and one pass with batches of two end days runs: each transaction
// that wrote stored ranges of a cut wrote those of its first paint alone or those of two end days
// at most, no mark is left, and the stored figures are the fold of the rows that stand under the
// new key. Red where the figures' read of the change log folds a key move again in a transaction of
// its own: that transaction writes the ranges of every end day of the eval's history, five in each
// cut, two of them outside the first paint.
func TestAFoldKeyMoveIsFoldedAgainInBatchesNoneOfThemTheWholeHistory(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	r.batch = 2
	before := r.storedFigures(t)
	if _, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
		Series: []SeriesChange{{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Agg: Set(AggMax)}}}}); err != nil {
		t.Fatalf("fold review-latency by its largest value: %v", err)
	}
	r.pass(t)
	paint := firstPaintOf(refresherToday.AddDate(0, 0, FigureLead))
	written := endsWritten(t, before, r.storedFigures(t))
	if len(written) == 0 {
		t.Fatal("the pass after the key move wrote no stored range, and the check needs the eval's ranges folded again")
	}
	for xmin, byCut := range written {
		for cut, days := range byCut {
			painted := true
			for day := range days {
				painted = painted && paint.holds(day)
			}
			if !painted && len(days) > r.batch {
				t.Errorf("the pass after the key move wrote, in transaction %s, the stored ranges of %s's cut %q ending on %d end days (%s), neither its first paint's nor a batch's %d at most",
					xmin, cut.project, cut.repo, len(days), endDaysText(days), r.batch)
			}
		}
	}
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the pass after the key move left the cuts %v marked, want its refold done", marks)
	}
	expectTruth(t, "after the pass after the key move", r.storedFigures(t), r.truthFigures(t))
}

// TestEachCutsRefoldBeginsWithABatchOfOneEndDay: over the logged history (seedLoggedQuantile),
// built whole, both of EVAL's cuts, its own rows and acme/web's, are marked stale for every eval
// with their first paints folded, and every stored range of the project is put a second older, so
// the refold rewrites each end day it folds; a pass's refold, in batches of two end days and with
// no budget, then folds both cuts, the own cut first: in each cut the first batch, the one that
// wrote its last end day, wrote that end day alone, and each later one two end days at most, no
// mark is left, and the stored figures are the fold of the rows that stand. Red where a cut's refold
// begins at the size the refold of the cut before it reached: acme/web's first batch then writes
// its last two end days.
func TestEachCutsRefoldBeginsWithABatchOfOneEndDay(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	r.settle(t)
	through := refresherToday.AddDate(0, 0, FigureLead)
	cuts := []staleCut{{project: r.project}, {project: r.project, repo: "acme/web"}}
	for _, cut := range cuts {
		r.exec(t, "mark a cut stale for every eval with its first paint folded", `insert into eval_figure_cuts_stale (project_key, repo, generation, ready_through, next_day, evals)
			values ($1, $2, 1, $3, null, null)`, cut.project, cut.repo, through)
	}
	r.exec(t, "put every stored range a second older", `update eval_range_figures set oldest_updated_at = oldest_updated_at - interval '1 second' where project_key = $1`, r.project)
	before := r.storedFigures(t)
	pass := r.registry.newRefresh(r.build, r.now, 2)
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the refresher's pass: %v", err)
	}
	if left, err := pass.refoldStaleCuts(ctx); err != nil || left {
		t.Fatalf("the refold answered a mark left %t (%v), want both cuts folded", left, err)
	}
	written := endsWritten(t, before, r.storedFigures(t))
	for _, cut := range cuts {
		batches := 0
		for xmin, byCut := range written {
			days := byCut[cut]
			if len(days) == 0 {
				continue
			}
			batches++
			if days[through] && len(days) != 1 {
				t.Errorf("the first batch of the refold of %s's cut %q, transaction %s, wrote the stored ranges ending on %s, want its last end day %s alone",
					cut.project, cut.repo, xmin, endDaysText(days), through.Format(time.DateOnly))
			}
			if len(days) > pass.batch {
				t.Errorf("a batch of the refold of %s's cut %q, transaction %s, wrote the stored ranges ending on %s, more than a batch's %d end days",
					cut.project, cut.repo, xmin, endDaysText(days), pass.batch)
			}
		}
		if batches < 2 {
			t.Errorf("the refold of %s's cut %q wrote stored ranges in %d transactions, and the check needs its end days in more than one batch", cut.project, cut.repo, batches)
		}
	}
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the refold left the cuts %v marked, want none", marks)
	}
	expectTruth(t, "once the refold is done", r.storedFigures(t), r.truthFigures(t))
}

// TestAFiguresWalkBatchFoldsWhatItsBudgetHolds: over the logged history (seedLoggedQuantile), built
// whole, EVAL's figures walk is set back to its first end day, two days before today, and every
// stored range of the project from it on is put a second older, so the walk rewrites each end day
// it folds again; the pass's figures walk, under a budget no end day fits, then folds them one end
// day a transaction, each of the five end days from it through the last, has none left, and leaves
// the stored figures the fold of the rows that stand. Red where a batch of the walk folds every end
// day the gap's batch leaves it, however long that takes: one transaction then writes all five.
func TestAFiguresWalkBatchFoldsWhatItsBudgetHolds(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	r.settle(t)
	first, through := refresherToday.AddDate(0, 0, -2), refresherToday.AddDate(0, 0, FigureLead)
	r.exec(t, "set EVAL's figures walk back to its first end day", `update eval_days_walks set next_day = $1 where family = $2 and project_key = $3`, first, walkFigures, r.project)
	r.exec(t, "put its stored ranges from that day on a second older", `update eval_range_figures set oldest_updated_at = oldest_updated_at - interval '1 second'
		where project_key = $1 and end_day >= $2`, r.project, first)
	before := r.storedFigures(t)
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	pass.refoldBudget = time.Nanosecond
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the refresher's pass: %v", err)
	}
	if left, err := pass.walkFigures(ctx); err != nil || left {
		t.Fatalf("the figures walk answered end days left %t (%v), want none", left, err)
	}
	ends := map[time.Time]bool{}
	for xmin, byCut := range endsWritten(t, before, r.storedFigures(t)) {
		days := map[time.Time]bool{}
		for _, of := range byCut {
			maps.Copy(days, of)
		}
		maps.Copy(ends, days)
		if len(days) > 1 {
			t.Errorf("a batch of the figures walk, transaction %s, wrote the stored ranges ending on %s, more than the one end day its budget holds", xmin, endDaysText(days))
		}
	}
	if want := rangeDays(Range{From: first, To: through}) + 1; len(ends) != want {
		t.Errorf("the figures walk wrote the stored ranges ending on %s, want the %d end days from %s through %s", endDaysText(ends), want, first.Format(time.DateOnly), through.Format(time.DateOnly))
	}
	expectTruth(t, "once the figures walk is done", r.storedFigures(t), r.truthFigures(t))
}

// TestAPassTakesItsRefoldBudgetFromItsSchedule: a pass sizes each batch of a stale cut's refold
// after its first by the budget of the schedule it runs under (refresherSchedule.refoldBudget),
// which refresh gives the pass. Over the logged history (seedLoggedQuantile), built whole, EVAL's
// own cut is marked stale for every eval with its first paint folded, and its stored ranges are put
// a second older, so the refold rewrites each end day it folds; a pass whose schedule has batches
// of two end days and a budget of a nanosecond, which no batch fits, then refolds the cut one end
// day a transaction, each end day the cut holds, and leaves no mark and the stored figures the fold
// of the rows that stand. The same mark refolded by a pass whose schedule has no budget folds one
// end day and then two in each later batch. Red where the pass leaves its schedule's budget out: it
// then folds two end days in each batch after the first, as a pass with no budget does.
func TestAPassTakesItsRefoldBudgetFromItsSchedule(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	r.settle(t)
	const batch = 2
	through := refresherToday.AddDate(0, 0, FigureLead)
	cut := staleCut{project: r.project}
	ends := map[time.Time]bool{}
	for line := range r.storedFigures(t) {
		if !strings.HasPrefix(line, "range ") {
			continue
		}
		if of, _, end, _ := figureLineKey(t, line); of == cut {
			ends[end] = true
		}
	}
	if len(ends) <= 1+batch {
		t.Fatalf("EVAL's own cut holds stored ranges ending on %s, and the check needs more end days than a batch of one and one of %d hold", endDaysText(ends), batch)
	}
	// refold marks the cut stale, puts its stored ranges a second older and runs one pass under
	// budget; it answers how many end days of the cut each transaction that wrote stored ranges of
	// it wrote, the transaction that wrote the newest end days first.
	refold := func(what string, budget time.Duration) []int {
		t.Helper()
		r.exec(t, what+": mark EVAL's own cut stale for every eval with its first paint folded", `insert into eval_figure_cuts_stale (project_key, repo, generation, ready_through, next_day, evals)
			values ($1, $2, 1, $3, null, null)`, cut.project, cut.repo, through)
		r.exec(t, what+": put the cut's stored ranges a second older", `update eval_range_figures set oldest_updated_at = oldest_updated_at - interval '1 second'
			where project_key = $1 and repo = $2`, cut.project, cut.repo)
		before := r.storedFigures(t)
		if _, err := r.horizon.Await(ctx); err != nil {
			t.Fatalf("%s: await the event log's safe horizon: %v", what, err)
		}
		if _, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build},
			refresherSchedule{gap: RefresherGap, page: refresherPage, batch: batch, refoldBudget: budget, now: func() time.Time { return r.now }}, r.seeds, &gapBatch{}); err != nil {
			t.Fatalf("%s: the refresher's pass failed: %v", what, err)
		}
		if marks := r.staleMarks(t); len(marks) != 0 {
			t.Errorf("%s: the pass left the cuts %v marked, want the refold done", what, marks)
		}
		after := r.storedFigures(t)
		expectTruth(t, what, after, r.truthFigures(t))
		var batches []map[time.Time]bool
		for _, byCut := range endsWritten(t, before, after) {
			if days := byCut[cut]; len(days) > 0 {
				batches = append(batches, days)
			}
		}
		newest := func(days map[time.Time]bool) time.Time {
			return slices.MaxFunc(slices.Collect(maps.Keys(days)), time.Time.Compare)
		}
		slices.SortFunc(batches, func(a, b map[time.Time]bool) int { return newest(b).Compare(newest(a)) })
		sizes := make([]int, len(batches))
		named := make([]string, len(batches))
		for index, days := range batches {
			sizes[index], named[index] = len(days), endDaysText(days)
		}
		t.Logf("%s refolded EVAL's own cut in the transactions of the end days %s", what, strings.Join(named, " | "))
		return sizes
	}
	want := slices.Repeat([]int{1}, len(ends))
	if got := refold("a pass under a budget no batch fits", time.Nanosecond); !slices.Equal(got, want) {
		t.Errorf("a pass under a budget no batch fits refolded EVAL's own cut in batches of %v end days, newest first, want %v: one end day each", got, want)
	}
	unbounded := []int{1}
	for left := len(ends) - 1; left > 0; left -= batch {
		unbounded = append(unbounded, min(batch, left))
	}
	if got := refold("a pass with no budget", 0); !slices.Equal(got, unbounded) {
		t.Errorf("a pass with no budget refolded EVAL's own cut in batches of %v end days, newest first, want %v: one, then %d in each later batch", got, unbounded, batch)
	}
}

// remarkAtDelete is a tracer (storetest.TracedStore) that, at the first delete of a stale cut's
// mark sent on the pool it traces, marks that cut again on database, at its next generation with
// its first paint owed, as the boot's rename pass of another process may mark it between the read
// of the mark by the last batch of the cut's refold and that batch's delete.
type remarkAtDelete struct {
	database *store.Store
	once     sync.Once
	cut      staleCut
	marked   bool
	err      error
}

func (m *remarkAtDelete) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(strings.TrimSpace(data.SQL), "delete from eval_figure_cuts_stale") || len(data.Args) < 2 {
		return ctx
	}
	m.once.Do(func() {
		project, _ := data.Args[0].(string)
		repo, _ := data.Args[1].(string)
		m.cut, m.marked = staleCut{project: project, repo: repo}, true
		_, m.err = m.database.Pool.Exec(ctx, `update eval_figure_cuts_stale set generation = generation + 1, ready_through = null, next_day = null
			where project_key = $1 and repo = $2`, project, repo)
	})
	return ctx
}

func (m *remarkAtDelete) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARefoldGoesOnWithACutMarkedAgainBeforeItsLastBatchCommits: over movePierToQuay's move, whose
// page folded after its commit the first paint of every cut it marked, a pass's refold reaches the
// first end day of a cut, and before its batch deletes the cut's mark the cut is marked again, at
// its next generation with its first paint owed, as the boot's rename pass of another process
// marks it (remarkAtDelete): the delete, of the generation the batch read, takes no row, and the
// refold goes on with the cut, its first paint and every end day again, so it answers no mark left
// with none standing, and the stored figures are the fold of the rows that stand. Red where a
// batch that reached the cut's first end day reports the cut done whatever its delete took: the
// refold then answers no mark left while the cut's new mark stands, and no pass is asked for it.
func TestARefoldGoesOnWithACutMarkedAgainBeforeItsLastBatchCommits(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	movePierToQuay(t, r)
	remark := &remarkAtDelete{database: r.database}
	traced := New(storetest.TracedStore(t, r.database, remark), r.documents, r.registry.events, r.registry.attributor)
	pass := traced.newRefresh(r.build, r.now, r.batch)
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the refresher's pass: %v", err)
	}
	left, err := pass.refoldStaleCuts(ctx)
	if err != nil || remark.err != nil {
		t.Fatalf("the refold failed (%v), or the second mark of a cut did (%v)", err, remark.err)
	}
	if !remark.marked {
		t.Fatal("no batch of the refold deleted a mark, and the check needs one to")
	}
	if marks := r.staleMarks(t); left || len(marks) != 0 {
		t.Errorf("the refold, %s's cut %q marked again before its last batch committed, answered a mark left %t with the marks %v standing, want none left and none standing",
			remark.cut.project, remark.cut.repo, left, marks)
	}
	expectTruth(t, "once the refold is done", r.storedFigures(t), r.truthFigures(t))
}

// markWrite is one write of a stale cut's mark (recordMarkWrites): the transaction that made it
// (its id as xmin and pg_stat_activity's backend_xid name it), the cut, whether it marked the cut
// (a new mark, or one at its next generation), and the mark it left, or gone where it deleted the
// mark.
type markWrite struct {
	xid    string
	cut    staleCut
	marked bool
	gone   bool
	mark   cutMark
}

// String is a write of a mark as a failure names it.
func (w markWrite) String() string {
	if w.gone {
		return fmt.Sprintf("transaction %s deleted the mark of %s's cut %q", w.xid, w.cut.project, w.cut.repo)
	}
	return fmt.Sprintf("transaction %s left %s's cut %q marked at %s", w.xid, w.cut.project, w.cut.repo, w.mark)
}

// recordMarkWrites makes every write of a stale cut's mark record itself: a row trigger on
// eval_figure_cuts_stale notes, for each row a statement inserts, updates or deletes, the id of
// the transaction that wrote it, the cut and the mark the write left, in the order the writes are
// made, and a transaction that rolls back takes its notes with it. It answers the writes noted
// since the last call, in that order. The table and the trigger are the test database's alone.
func recordMarkWrites(t *testing.T, r *refresherRig) func() []markWrite {
	t.Helper()
	for _, statement := range []string{
		`create table evals_test_mark_writes (at bigserial primary key, xid text not null, project_key text not null, repo text not null,
			marked boolean not null, gone boolean not null, generation bigint, ready_through date, next_day date, evals text[])`,
		`create function evals_test_mark_write() returns trigger language plpgsql as $$
		begin
			if tg_op = 'DELETE' then
				insert into evals_test_mark_writes (xid, project_key, repo, marked, gone)
				values (pg_current_xact_id()::xid::text, old.project_key, old.repo, false, true);
			else
				insert into evals_test_mark_writes (xid, project_key, repo, marked, gone, generation, ready_through, next_day, evals)
				values (pg_current_xact_id()::xid::text, new.project_key, new.repo, tg_op = 'INSERT' or old.generation <> new.generation, false,
					new.generation, new.ready_through, new.next_day, new.evals);
			end if;
			return null;
		end $$`,
		`create trigger evals_test_mark_write after insert or update or delete on eval_figure_cuts_stale
			for each row execute function evals_test_mark_write()`,
	} {
		r.exec(t, "record the writes of the stale marks", statement)
	}
	return func() []markWrite {
		t.Helper()
		rows, err := r.database.Pool.Query(t.Context(), `
			with taken as (delete from evals_test_mark_writes returning *)
			select xid, project_key, repo, marked, gone, coalesce(generation, 0), ready_through, next_day, evals from taken order by at`)
		if err != nil {
			t.Fatalf("read the writes of the stale marks: %v", err)
		}
		var writes []markWrite
		var write markWrite
		if _, err := pgx.ForEachRow(rows, []any{&write.xid, &write.cut.project, &write.cut.repo, &write.marked, &write.gone,
			&write.mark.generation, &write.mark.ready, &write.mark.next, &write.mark.evals}, func() error {
			kept := write
			if write.mark.ready != nil {
				kept.mark.ready = new(measures.Midnight(*write.mark.ready))
			}
			if write.mark.next != nil {
				kept.mark.next = new(measures.Midnight(*write.mark.next))
			}
			kept.mark.evals = slices.Clone(write.mark.evals)
			writes = append(writes, kept)
			return nil
		}); err != nil {
			t.Fatalf("read the writes of the stale marks: %v", err)
		}
		return writes
	}
}

// snapshotNow begins a snapshot of the stored rows as the list read begins one (BeginSnapshot) and
// takes it at once with a first read: a repeatable-read transaction reads as of its first
// statement, so every later read in it reads what a read begun now reads, whatever commits after.
// The test ends it.
func (r *refresherRig) snapshotNow(t *testing.T) pgx.Tx {
	t.Helper()
	snapshot, err := r.registry.BeginSnapshot(t.Context())
	if err != nil {
		t.Fatalf("begin a snapshot of the stored rows: %v", err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	var marks int
	if err := snapshot.QueryRow(t.Context(), `select count(*) from eval_figure_cuts_stale`).Scan(&marks); err != nil {
		t.Fatalf("take the snapshot of the stored rows: %v", err)
	}
	return snapshot
}

// markingWrite is one write holdMarkingWrites makes: its name, the write, the fewest cuts it
// marks, which change of the change log is its own, and a statement, with its arguments, that
// reads of the row the transaction that publishes the write writes whether it stands at the write
// and the transaction that last wrote it (its xmin).
type markingWrite struct {
	name      string
	least     int
	write     func(t *testing.T)
	own       func(delivery.Change) bool
	published string
	args      []any
}

// heldWrite is what holdMarkingWrites saw of one write: the write; the change log's head before
// it; the moment it committed; how long after that a read of the change log first saw its own
// change, seen false where none did by the time a write of a stored figure waited for the hold;
// the backend that waited and the transaction id it held then ("" for none); every write of a
// stale mark from the write on until the rig settled after it (recordMarkWrites); and two
// snapshots of the stored rows (snapshotNow), one taken before the write and one while the
// backend waited.
type heldWrite struct {
	markingWrite
	seq            int64
	committed      time.Time
	seen           bool
	seenAfter      time.Duration
	waiter         uint32
	waiterXid      string
	marks          []markWrite
	before, during pgx.Tx
}

// marked is, by cut, the evals each mark w's writes of the marks made names (markWrite.marked),
// nil for every eval.
func (w heldWrite) marked() map[staleCut][]string {
	marked := map[staleCut][]string{}
	for _, write := range w.marks {
		if write.marked {
			marked[write.cut] = write.mark.evals
		}
	}
	return marked
}

// holdMarkingWrites writes buildPierAndQuay's history and makes three writes in turn, each of
// which marks cuts and owes their first paints: PIER's default moved to acme/quay, then back to
// acme/pier, and a save of the delivery settings that renames the production job, which
// settings_rewrite.go rewrites and which moves the rows of yesterday's deploy, inside every first
// paint's windows. Before each write the rig settles, so the page that publishes it carries that
// write alone. For each write a second session holds eval_range_figures and eval_day_figures in
// share mode, which blocks every write of a stored figure and no read, from before the write; the
// write commits; a pass, as a wake runs it, publishes it on a goroutine of its own; and once a
// backend waits for the hold (pg_blocking_pids), polling the change log for the write's own
// change meanwhile, it takes a snapshot of that moment, lets go, waits for the pass, settles the
// rig and gives check what it saw.
func (r *refresherRig) holdMarkingWrites(t *testing.T, check func(held heldWrite)) {
	t.Helper()
	ctx, pool := t.Context(), r.database.Pool
	buildPierAndQuay(t, r)
	writes := recordMarkWrites(t, r)
	renamed, err := delivery.GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	renamed.ProductionJobNames = []string{"production / release"}
	move := func(repo string) markingWrite {
		return markingWrite{
			name: "PIER's default moved to " + repo, least: 3,
			write: func(t *testing.T) {
				t.Helper()
				r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, repo)
			},
			own: func(change delivery.Change) bool {
				return change.Kind == delivery.ChangeKindEvalDays && change.RunKind == delivery.EvalDaysWrittenByDefaults && change.Repo == "PIER"
			},
			published: `select repo = $1, xmin::text from eval_days_defaults where project_key = 'PIER'`, args: []any{repo},
		}
	}
	for _, write := range []markingWrite{move(quayRepo), move(pierRepo), {
		name: "the production job renamed " + renamed.ProductionJobNames[0], least: 1,
		write: func(t *testing.T) {
			t.Helper()
			r.putSettings(t, renamed, alice)
		},
		own:       delivery.SettingsRecorded,
		published: `select production_job_names = $1::text[], xmin::text from eval_days_settings where singleton`, args: []any{renamed.ProductionJobNames},
	}} {
		r.settle(t)
		if marks := r.staleMarks(t); len(marks) != 0 {
			t.Fatalf("%s: the rig settled with the cuts %v marked, and the check needs none before the write", write.name, marks)
		}
		writes()
		held := heldWrite{markingWrite: write, seq: r.latestSeq(t), before: r.snapshotNow(t)}
		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the hold of the stored figures: %v", write.name, err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, `lock table eval_range_figures, eval_day_figures in share mode`); err != nil {
			t.Fatalf("%s: hold the stored figures: %v", write.name, err)
		}
		write.write(t)
		held.committed = time.Now()
		if _, err := r.horizon.Await(ctx); err != nil {
			t.Fatalf("await the event log's safe horizon: %v", err)
		}
		passed := make(chan error, 1)
		go func() {
			_, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build},
				refresherSchedule{gap: RefresherGap, page: refresherPage, batch: r.batch, now: func() time.Time { return r.now }}, r.seeds, nil)
			passed <- err
		}()
		// The wait is read first and the change log after it, so the read that finds the waiter is
		// followed by one of the change log as it stands once the waiter waits.
		held.waiter = testwait.Until(t, write.name+": a write of a stored figure to wait for the hold", func() (uint32, bool) {
			select {
			case err := <-passed:
				t.Fatalf("%s: the pass answered (%v) with no write of a stored figure waiting for the hold, and the check needs the merge of the write's staged first paints held", write.name, err)
			default:
			}
			var waiter uint32
			if err := holder.QueryRow(ctx, `
				select coalesce((select pid from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)) limit 1), 0)
			`).Scan(&waiter); err != nil {
				t.Fatalf("%s: read the waits for the hold: %v", write.name, err)
			}
			if !held.seen {
				changes, err := delivery.ChangesSince(ctx, pool, held.seq, 100000)
				if err != nil {
					t.Fatalf("%s: read the change log after %d: %v", write.name, held.seq, err)
				}
				if slices.ContainsFunc(changes, write.own) {
					held.seen, held.seenAfter = true, time.Since(held.committed)
				}
			}
			return waiter, waiter != 0
		})
		// pg_stat_activity is read through the pool: a transaction's first read of it freezes the
		// view for the rest of it.
		if err := pool.QueryRow(ctx, `select coalesce(backend_xid::text, '') from pg_stat_activity where pid = $1`, held.waiter).Scan(&held.waiterXid); err != nil {
			t.Fatalf("%s: read the transaction id of backend %d: %v", write.name, held.waiter, err)
		}
		held.during = r.snapshotNow(t)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("%s: let go of the stored figures: %v", write.name, err)
		}
		if err := testwait.Receive(t, write.name+": the pass", passed); err != nil {
			t.Fatalf("%s: the pass: %v", write.name, err)
		}
		r.settle(t)
		held.marks = writes()
		marked := slices.SortedFunc(maps.Keys(held.marked()), compareStaleCuts)
		t.Logf("%s: backend %d waited for the hold holding transaction id %q; the write marked the cuts %v", write.name, held.waiter, held.waiterXid, marked)
		check(held)
		_ = held.before.Rollback(ctx)
		_ = held.during.Rollback(ctx)
	}
}

// TestAMarkingWriteIsPublishedBeforeTheMergeOfItsFirstPaints (form 3; it was
// TestAMarkingWriteIsPublishedBeforeTheFoldOfItsFirstPaints): over buildPierAndQuay's history,
// each of three writes that mark cuts and owe their first paints (holdMarkingWrites: PIER's
// default moved to acme/quay, moved back, and a save of the delivery settings that renames the
// production job, which settings_rewrite.go rewrites) is published before the merge of its first
// paints into the stored figures: while a second session holds the stored figures in share mode
// and the pass that publishes the write waits for it at its first write of a stored figure, the
// merge after the commit (mergeStagedPaint), the write's own change is in the change log (a move's
// eval_days change of PIER, delivery.EvalDaysWrittenByDefaults; the rewrite's
// delivery.SettingsRecorded), and, in a snapshot of that moment, the row the write publishes stands
// at the write (PIER's published default; the settings the rows stand built under), the
// transaction that wrote it marked at least three cuts for a move and one for the settings save
// (the marks whose xmin it is), pointed the marks whose first paints it folded (ready_through) at
// its staging (painted), one at least, and wrote no stored figure, and the backend that waits
// holds no transaction id that wrote a mark (its backend_xid is no mark's xmin then, and no
// transaction that marked a cut is it). It logs, for each write, how long after its commit a read
// of the change log first saw its change, and the counts of writes and marked cuts it compared, and
// fails where it compared none. Red where the first paints are written into the stored figures
// inside the publishing transaction (publishDefaults in the page's commit, rewriteSettings'
// transaction): the backend that waits is that transaction, holding the id that wrote the marks,
// and neither the row it publishes nor its change is there to read.
func TestAMarkingWriteIsPublishedBeforeTheMergeOfItsFirstPaints(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	writes, cuts := 0, 0
	r.holdMarkingWrites(t, func(held heldWrite) {
		writes++
		if held.seen {
			t.Logf("%s: a read of the change log saw the write's change %s after its commit", held.name, held.seenAfter)
		} else {
			t.Errorf("%s: no read of the change log saw the write's change before backend %d waited for the hold: its publication waits for the merge of its first paints",
				held.name, held.waiter)
		}
		var xmins []string
		if err := held.during.QueryRow(ctx, `select coalesce(array_agg(distinct xmin::text), '{}') from eval_figure_cuts_stale`).Scan(&xmins); err != nil {
			t.Fatalf("%s: read the transactions that wrote the marks: %v", held.name, err)
		}
		for _, write := range held.marks {
			if write.marked {
				xmins = append(xmins, write.xid)
			}
		}
		if held.waiterXid != "" && slices.Contains(xmins, held.waiterXid) {
			t.Errorf("%s: backend %d waits for the hold holding transaction id %s, which wrote marks of the write's cuts: the merge of their first paints runs in the transaction that publishes the write",
				held.name, held.waiter, held.waiterXid)
		}
		var stands bool
		var xmin string
		if err := held.during.QueryRow(ctx, held.published, held.args...).Scan(&stands, &xmin); err != nil {
			t.Fatalf("%s: read the row the write publishes: %v", held.name, err)
		}
		if !stands {
			t.Errorf("%s: while backend %d waited for the hold, the row the write publishes stood as before it: the transaction that publishes it waits for the merge of its first paints",
				held.name, held.waiter)
			return
		}
		var marks, figures, painted, unstaged int
		if err := held.during.QueryRow(ctx, `
			select (select count(*) from eval_figure_cuts_stale where xmin::text = $1), (`+figuresWrittenBy+`),
				(select count(*) from eval_figure_cuts_stale where xmin::text = $1 and painted is not null),
				(select count(*) from eval_figure_cuts_stale where xmin::text = $1 and ready_through is not null and painted is null)`,
			xmin).Scan(&marks, &figures, &painted, &unstaged); err != nil {
			t.Fatalf("%s: read what transaction %s wrote: %v", held.name, xmin, err)
		}
		if marks < held.least {
			t.Errorf("%s: the transaction that published the write, %s, marked %d cuts, and the check needs %d at least", held.name, xmin, marks, held.least)
		}
		if figures != 0 {
			t.Errorf("%s: the transaction that published the write, %s, wrote %d stored figures: its first paints were written into them in it", held.name, xmin, figures)
		}
		if painted == 0 || unstaged != 0 {
			t.Errorf("%s: the transaction that published the write, %s, pointed %d of its marks at a staging and recorded the first paint of %d with none: each first paint it folded is staged, and its mark points at the staging until the merge",
				held.name, xmin, painted, unstaged)
		}
		cuts += marks
		t.Logf("%s: transaction %s published it, marked %d cuts and pointed %d of their marks at its staging", held.name, xmin, marks, painted)
	})
	t.Logf("%d writes compared, and the %d cuts their publications marked", writes, cuts)
	if writes == 0 || cuts == 0 {
		t.Errorf("the check compared %d writes and %d cuts their publications marked, and needs some of each", writes, cuts)
	}
}

// TestAFirstPaintReadBetweenAWritesCommitAndItsMergeEqualsTheFoldOfTheDayRows (choice C; it was
// TestAFirstPaintReadBetweenAWritesCommitAndItsFoldEqualsTheFoldOfTheDayRows, whose reads folded
// the day rows until a fold after the commit): over the three writes of holdMarkingWrites, whose
// publishing transactions fold and stage the first paints of the cuts they mark (precommit.go),
// each read of a first paint (firstPaintReads, and windowBackReads one window back) of each cut a
// write marked (recordMarkWrites), made through the list read's path (readCutIn,
// listState.values) in a snapshot taken while the merge of the write's staged first paints into
// the stored figures waited for the hold, as a read begun at that moment reads, states each eval
// the mark names from the stored figures, the staging laid over them (commitStaging), and every
// eval, byte for byte, as the fold of the day rows states it once the pass has merged and the rig
// has settled. The reads are made in that snapshot once the pass has ended, when the marks the
// write made are known. At least one value of each write that a read before it states from the
// stored figures differs from that fold, so the check holds of a write that moved a first paint. It
// logs how many writes, marked cuts and reads it compared, and fails where any is 0. Red where a
// read lays no staging over the stored figures: the reads during the hold state the figures from
// before the write. Red too where a marked cut's first paint folds its day rows, as choice A read
// it until the fold after the commit.
func TestAFirstPaintReadBetweenAWritesCommitAndItsMergeEqualsTheFoldOfTheDayRows(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	through := refresherToday.AddDate(0, 0, FigureLead)
	reads := append(firstPaintReads(through), windowBackReads(through)...)
	writes, cuts, compared := 0, 0, 0
	r.holdMarkingWrites(t, func(held heldWrite) {
		marked := held.marked()
		if len(marked) == 0 {
			t.Errorf("%s: the write marked no cut, and the check needs the cuts it marked", held.name)
			return
		}
		writes++
		var wrong []string
		values, moved := 0, 0
		for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
			cuts++
			before, during, after := r.readCutIn(t, held.before, cut, reads), r.readCutIn(t, held.during, cut, reads), r.readCutIn(t, r.database.Pool, cut, reads)
			for _, read := range reads {
				compared++
				was, _, wasStored := before.values(t, read.window, read.compare)
				stated, _, fromFigures := during.values(t, read.window, read.compare)
				_, folded, _ := after.values(t, read.window, read.compare)
				for _, id := range slices.Sorted(maps.Keys(folded)) {
					values++
					switch {
					case (marked[cut] == nil || slices.Contains(marked[cut], id)) && !fromFigures[id]:
						wrong = append(wrong, fmt.Sprintf("%s's cut %q over %s states %s, which the write's mark names, from its day rows, and no first paint folds them", cut.project, cut.repo, read.name, id))
					case stated[id] != folded[id]:
						wrong = append(wrong, fmt.Sprintf("%s's cut %q over %s states %s's values in %d bytes that differ from the fold of its day rows' %d after the fold, at byte %d",
							cut.project, cut.repo, read.name, id, len(stated[id]), len(folded[id]), firstDiffering(stated[id], folded[id])))
					}
					if wasStored[id] && was[id] != folded[id] {
						moved++
					}
				}
			}
		}
		if len(wrong) > 0 {
			t.Errorf("%s: %d of the %d values read while the merge of the write's staged first paints waited are not the fold of the day rows that stands after it, first ones:\n\t%s",
				held.name, len(wrong), values, strings.Join(wrong[:min(len(wrong), 12)], "\n\t"))
		}
		if moved == 0 {
			t.Errorf("%s: no value read from the stored figures before the write differs from the fold of the day rows after it, and the check needs a write that moved a first paint", held.name)
		}
		t.Logf("%s: %d reads of %d marked cuts compared, %d values, %d of them moved by the write", held.name, len(reads)*len(marked), len(marked), values, moved)
	})
	t.Logf("%d writes, %d marked cuts and %d reads compared", writes, cuts, compared)
	if writes == 0 || cuts == 0 || compared == 0 {
		t.Errorf("the check compared %d writes, %d marked cuts and %d reads, and needs some of each", writes, cuts, compared)
	}
}

// TestAMovesPageUnderAnOwedWakeFoldsEveryFirstPaintInItsCommit (choice C; it was
// TestTheFoldAfterAMoveStopsForAnOwedWakeAndThePassFoldsTheRestFirst, whose page folded the first
// paints after its commit and stopped for the wake): over buildPierAndQuay's history, PIER's
// default moves to acme/quay and a page alone publishes it on a context that owes a wake
// (pageAloneIn, duty.WithWake, the wake sent before the page), as the move's own change, once
// drained, wakes the server's loop: the page's commit folds and stages the first paint of each of
// the four cuts the move marks (pierMoveCuts, precommit.go), which no wake stops, so right after
// the page each mark holds its first paint folded through the last end day, none owed and no
// refold begun, and every read of a first paint of each cut (firstPaintReads, and windowBackReads
// one window back) states its marked evals from the stored figures, each the fold of its rows
// (expectReads). A pass with no wake owed then refolds the marked cuts, and leaves no mark and the
// stored figures the fold of the rows that stand. Then the delivery walk is set back to yesterday,
// so the walks have a day to build, PIER's default moves back to acme/pier, and a gap pass on the
// same context publishes that move and still makes its walks' first write: its report holds days
// of the delivery walk, which no page of a move writes, those of yesterday alone, as yields' rule
// keeps (no wake stops the walks before their first write). Red where the owed wake leaves a first
// paint of the move owed: its mark holds no first paint right after the page. Red where the page's
// folds count in walkBuilt: the gap pass's walks stop before their first write.
func TestAMovesPageUnderAnOwedWakeFoldsEveryFirstPaintInItsCommit(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	buildPierAndQuay(t, r)
	through := refresherToday.AddDate(0, 0, FigureLead)
	owed := make(chan struct{}, 1)
	owed <- struct{}{}
	woken := duty.WithWake(ctx, owed)
	r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
	r.pageAloneIn(woken, t)
	marks := r.staleMarks(t)
	if cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts); !slices.Equal(cuts, pierMoveCuts) {
		t.Fatalf("PIER's move to %s marked the cuts %v, and the check needs %v", quayRepo, cuts, pierMoveCuts)
	}
	for _, cut := range pierMoveCuts {
		if mark := marks[cut]; mark.next != nil || mark.ready == nil || !mark.ready.Equal(through) {
			t.Fatalf("right after the page under an owed wake %s's cut %q is marked at %s, want its first paint folded through %s in the page's commit and its refold to begin",
				cut.project, cut.repo, mark, through.Format(time.DateOnly))
		}
	}
	r.expectReads(t, "right after the page under an owed wake", markedEvals(marks), append(firstPaintReads(through), windowBackReads(through)...),
		func(staleCut) bool { return true })
	r.wokenPass(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the pass with no wake owed left the cuts %v marked, want every marked cut folded to its end", marks)
	}
	expectTruth(t, "once the pass with no wake owed folded the marked cuts", r.storedFigures(t), r.truthFigures(t))

	yesterday := refresherToday.AddDate(0, 0, -1)
	r.exec(t, "set the delivery walk back to yesterday", `update eval_days_walks set next_day = $1 where family = $2 and project_key = ''`, yesterday, walkDelivery)
	r.exec(t, "move PIER's default repository back", `update projects set default_repo = $1 where key = 'PIER'`, pierRepo)
	report, _ := r.refreshIn(woken, t, &gapBatch{})
	if published, err := PublishedDefaultIn(ctx, r.database.Pool, "PIER"); err != nil || published != pierRepo {
		t.Fatalf("after the gap pass PIER publishes %q as its default (%v), and the check needs the pass to have published %s", published, err, pierRepo)
	}
	walked := 0
	for day := range report.days {
		if day.family != walkDelivery {
			continue
		}
		walked++
		if !day.day.Equal(yesterday) {
			t.Errorf("the gap pass under an owed wake wrote %s's delivery day %s, past the walk's first write, yesterday's", day.project, day.day.Format(time.DateOnly))
		}
	}
	if walked == 0 {
		t.Errorf("the gap pass that published PIER's move back to %s under an owed wake wrote the days %v, none of the delivery walk's: its walks stopped before their first write, as where its page's folds count as theirs",
			pierRepo, report.sorted())
	}
	if !report.yielded {
		t.Errorf("the gap pass under an owed wake wrote the days %v and did not stop for the wake", report.sorted())
	}
}

// daysText is r's days as a message names them.
func daysText(r Range) string {
	return r.From.Format(time.DateOnly) + ".." + r.To.Format(time.DateOnly)
}

// comparedText is a compare range as a message names it, "none" where there is none.
func comparedText(r *Range) string {
	if r == nil {
		return "none"
	}
	return daysText(*r)
}

// rewroteLine is the message of the line a settings rewrite logs (rewriteTimes.log).
const rewroteLine = "dispatch: the eval day-row refresher rewrote what a delivery settings change moved"

// TestARewriteWhoseFoldAfterItsCommitFailsLogsItsCommitAndDrain: over buildPierAndQuay's history,
// settled, a save of the delivery settings that renames the production job, which
// settings_rewrite.go rewrites and which marks cuts that owe their first paints, is published by a
// pass while a second session holds eval_range_figures and eval_day_figures in share mode; once the
// fold of the first paints after the rewrite's commit waits for the hold (pg_blocking_pids), the
// pass's context is cancelled, so that fold fails. The pass answers that error, the settings stand
// published (eval_days_settings), and the rewrite's own line is logged with its commit_ms and
// drain_ms: the rewrite committed and drained, as a move logs its line before the fold after its
// commit (commitPage). Not parallel: it reads the default logger's records. Red where the rewrite
// logs its line only once the fold after its commit has succeeded.
func TestARewriteWhoseFoldAfterItsCommitFailsLogsItsCommitAndDrain(t *testing.T) {
	r := newRefresherRig(t)
	pool := r.database.Pool
	buildPierAndQuay(t, r)
	r.settle(t)
	renamed, err := delivery.GetSettings(t.Context(), pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	renamed.ProductionJobNames = []string{"production / release"}
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the stored figures: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table eval_range_figures, eval_day_figures in share mode`); err != nil {
		t.Fatalf("hold the stored figures: %v", err)
	}
	r.putSettings(t, renamed, alice)
	if _, err := r.horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	passed := make(chan error, 1)
	go func() {
		_, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build},
			refresherSchedule{gap: RefresherGap, page: refresherPage, batch: r.batch, now: func() time.Time { return r.now }}, r.seeds, nil)
		passed <- err
	}()
	waiter := testwait.Until(t, "the fold after the rewrite's commit to wait for the hold", func() (uint32, bool) {
		select {
		case err := <-passed:
			t.Fatalf("the pass answered (%v) with no write of a stored figure waiting for the hold, and the check needs the fold after the rewrite's commit held", err)
		default:
		}
		var waiter uint32
		if err := holder.QueryRow(t.Context(), `
			select coalesce((select pid from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)) limit 1), 0)
		`).Scan(&waiter); err != nil {
			t.Fatalf("read the waits for the hold: %v", err)
		}
		return waiter, waiter != 0
	})
	cancel()
	passErr := testwait.Receive(t, "the pass", passed)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let go of the stored figures: %v", err)
	}
	if passErr == nil {
		t.Fatalf("the pass whose fold after the rewrite's commit was cancelled while backend %d waited answered no error, and the check needs that fold failed", waiter)
	}
	var stands bool
	if err := pool.QueryRow(t.Context(), `select production_job_names = $1::text[] from eval_days_settings where singleton`, renamed.ProductionJobNames).Scan(&stands); err != nil {
		t.Fatalf("read the settings the rows stand built under: %v", err)
	}
	if !stands {
		t.Fatalf("the fold after the rewrite's commit failed (%v), and the settings the rows stand built under are not the saved ones: the rewrite did not commit, so the check compares nothing", passErr)
	}
	var lines []slog.Record
	for _, record := range recorder.Records() {
		if record.Message == rewroteLine {
			lines = append(lines, record)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the rewrite committed and drained, the fold after its commit failed (%v), and it logged %d lines %q, want one: its commit and drain are logged whether the fold after them succeeds", passErr, len(lines), rewroteLine)
	}
	attrs := map[string]bool{}
	lines[0].Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = true
		return true
	})
	for _, key := range []string{"commit_ms", "drain_ms"} {
		if !attrs[key] {
			t.Errorf("the rewrite's line holds no %s", key)
		}
	}
	t.Logf("backend %d waited for the hold; the pass answered %v; the rewrite logged its line", waiter, passErr)
}

// TestBothFirstPaintBatchPathsUseTheSameDrainAfterCommit: over movePierToQuay's marked cuts with
// their first paints owed again, a trigger on delivery_changes makes every outbox drain fail after
// commit. One owed cut is folded through FoldFirstPaint and a second through refoldStaleBatch's
// owed-first-paint branch. Both commit their first paints and record ready_through, and both log
// firstPaintDrainWarning at WARN through the one post-commit drain path (firstPaintCommitted).
// Not parallel: it reads the default logger's records. Red where refoldStaleOnce drains through
// Store.drainChanges with its own warning instead of firstPaintCommitted.
func TestBothFirstPaintBatchPathsUseTheSameDrainAfterCommit(t *testing.T) {
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	marked := movePierToQuay(t, r)
	cuts := slices.SortedFunc(maps.Keys(marked), compareStaleCuts)
	if len(cuts) < 2 {
		t.Fatalf("movePierToQuay marked %d cuts, and the check needs two", len(cuts))
	}
	through := refresherToday.AddDate(0, 0, FigureLead)
	r.exec(t, "owe every marked cut's first paint", `update eval_figure_cuts_stale set ready_through = null`)
	r.exec(t, "make delivery_changes inserts fail so the post-commit outbox drain logs its warning", `
		create or replace function fail_delivery_changes_drain() returns trigger language plpgsql as $$
		begin
			raise exception 'forced drain failure';
		end $$;
		create trigger fail_delivery_changes_drain before insert on delivery_changes
		for each row execute function fail_delivery_changes_drain()`)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `drop trigger if exists fail_delivery_changes_drain on delivery_changes`)
	})

	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)

	paint, err := FoldFirstPaint(ctx, pool, r.build, cuts[0].project, cuts[0].repo)
	if err != nil || !paint.Folded {
		t.Fatalf("FoldFirstPaint of %+v answered %+v (%v), want Folded", cuts[0], paint, err)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	batch, err := pass.refoldStaleBatch(ctx, cuts[1], 1, 1)
	if err != nil || !batch.painted || batch.done {
		t.Fatalf("refoldStaleBatch of %+v answered %+v (%v), want painted and not done", cuts[1], batch, err)
	}

	marks := r.staleMarks(t)
	for _, cut := range cuts[:2] {
		if mark := marks[cut]; mark.ready == nil || !mark.ready.Equal(through) {
			t.Errorf("cut %+v stands marked at %s, want ready_through %s", cut, mark, through.Format(time.DateOnly))
		}
	}
	var warnings []string
	for _, record := range recorder.Records() {
		if record.Level == slog.LevelWarn {
			warnings = append(warnings, record.Message)
		}
	}
	if len(warnings) != 2 || warnings[0] != firstPaintDrainWarning || warnings[1] != firstPaintDrainWarning {
		t.Errorf("the two first-paint batch paths logged WARN messages %q, want two %q", warnings, firstPaintDrainWarning)
	}
}
