package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// rebuild_apply_test.go holds the checks of a rebuild's flip, whose first transaction writes the
// day rows and marks the cuts whose figures it staged, and of the batches that apply those staged
// figures after it (rebuild_apply.go).

// paintStates is what the reads of a first paint state of every cut the stored figures hold: by
// cut, read and eval (paintStateKey), the values a read states (stated, the eval list's JSON of
// them), whether the stored figures answered it (fromFigures), and the fold of its day rows that
// stand (folded).
type paintStates struct {
	stated      map[string]string
	fromFigures map[string]bool
	folded      map[string]string
}

// paintStateKey is the key of paintStates of the read named read of eval id in cut.
func paintStateKey(cut staleCut, read, id string) string {
	return fmt.Sprintf("%s %q over %s: %s", cut.project, cut.repo, read, id)
}

// storedCuts is every cut a stored figures row holds, in the byte order of their keys.
func (r *refresherRig) storedCuts(t *testing.T) []staleCut {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select project_key, repo from (select distinct project_key, repo from eval_range_figures) cuts
		order by project_key collate "C", repo collate "C"`)
	if err != nil {
		t.Fatalf("read the cuts of the stored figures: %v", err)
	}
	cuts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staleCut, error) {
		var cut staleCut
		return cut, row.Scan(&cut.project, &cut.repo)
	})
	if err != nil {
		t.Fatalf("read the cuts of the stored figures: %v", err)
	}
	return cuts
}

// readFlipPaints is readPaintStates, and checks that every eval of each read states the fold of
// its day rows.
func (r *refresherRig) readFlipPaints(t *testing.T, what string, cuts []staleCut, reads []paintRead) paintStates {
	t.Helper()
	states := r.readPaintStates(t, what, cuts, reads)
	for _, key := range slices.Sorted(maps.Keys(states.stated)) {
		if stated, folded := states.stated[key], states.folded[key]; stated != folded {
			t.Errorf("%s: the read of %s states values in %d bytes that differ from the fold of its day rows' %d at byte %d",
				what, key, len(stated), len(folded), firstDiffering(stated, folded))
		}
	}
	return states
}

// readPaintStates makes each of reads of each of cuts, of its one repository or of none for the
// project's own rows, as the eval list makes one (readListState, listState.values), and answers
// what every eval of each states, whether the stored figures answered it, and the fold of its day
// rows.
func (r *refresherRig) readPaintStates(t *testing.T, what string, cuts []staleCut, reads []paintRead) paintStates {
	t.Helper()
	ranges := make([]Range, 0, 2*len(reads))
	for _, read := range reads {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	states := paintStates{stated: map[string]string{}, fromFigures: map[string]bool{}, folded: map[string]string{}}
	for _, cut := range cuts {
		var repos []string
		if cut.repo != "" {
			repos = []string{cut.repo}
		}
		state := r.readListState(t, cut.project, repos, ranges...)
		for _, read := range reads {
			stated, folded, fromFigures := state.values(t, read.window, read.compare)
			for _, id := range slices.Sorted(maps.Keys(folded)) {
				key := paintStateKey(cut, read.name, id)
				states.stated[key], states.fromFigures[key], states.folded[key] = stated[id], fromFigures[id], folded[id]
			}
		}
	}
	if len(states.stated) == 0 {
		t.Fatalf("%s: the reads of %v stated no eval, and the check needs some", what, cuts)
	}
	return states
}

// expectSameState fails the test unless got states every read of want byte for byte as want does.
func expectSameState(t *testing.T, what string, got, want paintStates) {
	t.Helper()
	changed := 0
	for _, key := range slices.Sorted(maps.Keys(want.stated)) {
		if stated, held := got.stated[key]; !held || stated != want.stated[key] {
			if changed < 6 {
				t.Errorf("%s: the read of %s states %d bytes that differ from the %d it stated before (held %t)",
					what, key, len(stated), len(want.stated[key]), held)
			}
			changed++
		}
	}
	if changed > 0 || len(got.stated) != len(want.stated) {
		t.Errorf("%s: %d of %d reads changed, and %d were made where %d were", what, changed, len(want.stated), len(got.stated), len(want.stated))
	}
}

// stagedMarksHeld is how many marks apply a flip's staged figures (stagedOf).
func (r *refresherRig) stagedMarksHeld(t *testing.T) int {
	t.Helper()
	return r.count(t, `select count(*) from eval_figure_cuts_stale where staged_rebuild is not null and generation = 1`)
}

// flipRelease runs passes of r's build, a release, until its rebuild has flipped, at most 100,
// calling before ahead of each, and answers the rebuild that flipped. It fails the test where a
// rebuild had flipped before.
func (r *refresherRig) flipRelease(t *testing.T, before func(passes int)) int64 {
	t.Helper()
	if flipped := r.count(t, rebuildsFlipped); flipped != 0 {
		t.Fatalf("%d rebuilds flipped before the release, and the check needs its own alone", flipped)
	}
	for passes := 0; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes == 100 {
			t.Fatal("100 passes of the release left its rebuild unflipped")
		}
		before(passes)
		r.pass(t)
	}
	var rb int64
	if err := r.database.Pool.QueryRow(t.Context(), `select id from eval_rebuilds where state = 'flipped'`).Scan(&rb); err != nil {
		t.Fatalf("read the flipped rebuild: %v", err)
	}
	return rb
}

// foldOtherwise puts every stored figure of project under another fold key, as an earlier build
// whose folds differed leaves them: a read of them folds the day rows, and a rebuild stages every
// one of them.
func (r *refresherRig) foldOtherwise(t *testing.T, project string) {
	t.Helper()
	r.exec(t, "put "+project+"'s stored ranges under another fold key", `update eval_range_figures set fold_key = fold_key + 1 where project_key = $1`, project)
	r.exec(t, "put "+project+"'s stored days under another fold key", `update eval_day_figures set fold_key = fold_key + 1 where project_key = $1`, project)
}

// flipHistory is the history the checks of a release's batched flip rebuild (seedFlipHistory):
// the main delivery project and the Legion project, how far the main project's figures are
// folded, every cut the stored figures hold, and the first paints the eval list reads of the last
// end day its windows end on and of the first: 84 days against the 84 before, and 28 days alone.
type flipHistory struct {
	main, legion string
	through      time.Time
	cuts         []staleCut
	paint        []paintRead
}

// seedFlipHistory writes and settles the delivery and Legion histories (seedHistories), then moves
// the newest all-repositories day row of the main delivery project's deploy-frequency and folds its
// figures, as an earlier build whose rules differed leaves them, and puts every stored figure of
// LEGION under another fold key (foldOtherwise): a release then rebuilds both, and stages the
// figures of both.
func (r *refresherRig) seedFlipHistory(t *testing.T) flipHistory {
	t.Helper()
	deliveries, legion := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	r.moveNewestDeployFrequency(t, main)
	r.pass(t)
	r.foldOtherwise(t, legion.Project)
	through := r.figuresFolded(t)[main]
	return flipHistory{main: main, legion: legion.Project, through: through, cuts: r.storedCuts(t), paint: flipPaintReads(through)}
}

// moveNewestDeployFrequency adds 3 to the newest all-repositories day row of project's
// deploy-frequency, as an earlier build whose rules differed leaves it, and writes no stored
// figure. The row's updated_at moves with its values, as every write that moves a row's value
// moves it, so the next pass finds the day moved (movedFigureDays) and folds its figures from the
// moved row. The row is the newest all-repositories row of a key the project reads
// (eval_project_owners): its own, or an owner key's.
func (r *refresherRig) moveNewestDeployFrequency(t *testing.T, project string) {
	t.Helper()
	tag, err := r.database.Pool.Exec(t.Context(), `
		update eval_days d set n = d.n + 3, sum = coalesce(d.sum, 0) + 3, updated_at = now()
		from (
			select x.project_key, x.eval_id, x.deploy_repo, x.series, x.day from eval_days x join eval_project_owners o on o.owner = x.project_key
			where o.project_key = $1 and x.writer = 'computation' and x.listed and x.n > 0 and x.repo = '' and x.eval_id = x.project_key || '/' || $2
			order by x.day desc, x.project_key collate "C", x.deploy_repo collate "C", x.series collate "C" limit 1
		) moved
		where d.project_key = moved.project_key and d.eval_id = moved.eval_id and d.writer = 'computation' and d.deploy_repo = moved.deploy_repo
			and d.series = moved.series and d.repo = '' and d.day = moved.day
	`, project, SlugDeployFrequency)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("move a day of %s's deploy-frequency: %d rows (%v), and the check needs some", project, tag.RowsAffected(), err)
	}
}

// flipPaintReads is the first paint the eval list reads of a cut whose figures are built through
// through, of the last end day its windows end on and of the first (firstPaintOf): 84 days against
// the 84 before, and 28 days alone.
func flipPaintReads(through time.Time) []paintRead {
	var reads []paintRead
	for _, end := range []time.Time{through.AddDate(0, 0, -FigureLead), through} {
		compare := rangeOf(84, end.AddDate(0, 0, -84))
		reads = append(reads,
			paintRead{name: "84 days to " + end.Format(time.DateOnly) + " against " + daysText(compare), window: rangeOf(84, end), compare: &compare},
			paintRead{name: "28 days to " + end.Format(time.DateOnly), window: rangeOf(28, end)})
	}
	return reads
}

// TestABatchedFlipKeepsAFirstPaintInOneState: over the settled delivery and Legion histories, a
// day row of the main delivery project's deploy-frequency moved and its figures folded, and every
// stored figure of LEGION under another fold key (seedFlipHistory), a release rebuilds both. Every
// read of a first paint of every stored cut, with and without a compare range, is the fold of its
// day rows throughout. Until the flip's first transaction commits, each states what it stated
// before the release. That transaction writes no stored figure, moves the main project's row
// back, and marks stale every cut whose figures the rebuild staged, naming the evals it staged,
// each mark applying the staged figures (stagedMarksHeld); the next pass's read of its change
// (figureChanges) folds none of the days it names, which the marks leave to their apply. From its
// commit every read states one answer, each eval a mark names read from the stored figures with
// the flip's staged figures laid over them (flipStaging), the fold of its day rows, as every first
// paint is read from the stored figures under choice C; through the first-paint batch of each
// marked cut (FoldFirstPaint, applied) and through every later batch of every cut
// (refoldStaleBatch), between two projects' batches among them, each applying a few end days,
// until no mark is left, every stored figure is the fold of the rows that stand (expectTruth), and
// the next pass deletes the staged rows. Red where the first transaction marks no cut: from its
// commit the read of the main project's deploy-frequency serves the stored figures folded from the
// moved row, which are not the fold of its day rows.
func TestABatchedFlipKeepsAFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	main, through, cuts, paint := h.main, h.through, h.cuts, h.paint
	before := r.readFlipPaints(t, "before the release", cuts, paint)

	r.release("batched-flip-build")
	stored := r.storedFigures(t)
	r.flipRelease(t, func(passes int) {
		expectSameState(t, fmt.Sprintf("before the flip, after %d passes of the release", passes), r.readFlipPaints(t, "before the flip", cuts, paint), before)
	})
	flipped := r.readFlipPaints(t, "once the flip's first transaction committed", cuts, paint)
	// The next pass reads the flip's change before its refold (figuresPass): every day of each eval
	// whose figures the rebuild staged, every one of them a day the marks leave to the refold's apply
	// (cutMark.refoldsFirst), so it folds none of them in a transaction of its own.
	changes := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := changes.load(t.Context(), r.seeds); err != nil {
		t.Fatalf("load the pass that reads the flip's change: %v", err)
	}
	if err := changes.figureChanges(t.Context(), refresherPage); err != nil {
		t.Fatalf("read the flip's change: %v", err)
	}
	after := r.storedFigures(t)
	for _, line := range slices.Sorted(maps.Keys(stored)) {
		if row, held := after[line]; !held || row.xmin != stored[line].xmin {
			t.Errorf("the flip's first transaction or the read of its change wrote the stored row %s (held %t), and they write none", line, held)
		}
	}
	if len(after) != len(stored) {
		t.Errorf("the flip's first transaction left %d stored rows where %d stood", len(after), len(stored))
	}
	marks := r.staleMarks(t)
	marked := markedEvals(marks)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	for cut, mark := range marks {
		if mark.generation != 1 || mark.ready != nil || mark.next != nil || len(mark.evals) == 0 {
			t.Errorf("the flip's first transaction left %s's cut of %q marked at %s, want generation 1 naming the evals it staged, its first paint owed", cut.project, cut.repo, mark)
		}
	}
	for _, project := range []string{main, h.legion} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(marks)), func(cut staleCut) bool { return cut.project == project }) {
			t.Fatalf("the flip's first transaction marked %v, and the check needs a cut of %s", slices.SortedFunc(maps.Keys(marks), compareStaleCuts), project)
		}
	}
	moved := 0
	for key, stated := range flipped.stated {
		if before.stated[key] != stated {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no read states other values once the flip's first transaction committed, and the check needs the moved row's")
	}
	expectSameState(t, "once the flip's change was read", r.readFlipPaints(t, "once the flip's change was read", cuts, paint), flipped)
	reads := firstPaintReads(through)
	r.expectReads(t, "once the flip's first transaction committed", marked, reads, func(staleCut) bool { return true })

	applied := 0
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		got, err := FoldFirstPaint(t.Context(), r.database.Pool, r.build, cut.project, cut.repo)
		if err != nil {
			t.Fatalf("apply the first paint of %s's cut of %q: %v", cut.project, cut.repo, err)
		}
		if !got.Folded || !got.Applied || !got.Through.Equal(through) {
			t.Fatalf("the first paint of %s's cut of %q was %+v, want the staged first paint through %s applied", cut.project, cut.repo, got, through.Format(time.DateOnly))
		}
		applied++
		expectSameState(t, fmt.Sprintf("after the first-paint batch of %s's cut of %q", cut.project, cut.repo), r.readFlipPaints(t, "after a first-paint batch", cuts, paint), flipped)
		r.expectReads(t, fmt.Sprintf("after the first-paint batch of %s's cut of %q", cut.project, cut.repo), map[staleCut][]string{cut: marked[cut]}, reads,
			func(staleCut) bool { return true })
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	most := 0
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		batches := 0
		for done := false; !done; {
			if batches++; batches > 200 {
				t.Fatalf("200 batches left %s's cut of %q marked", cut.project, cut.repo)
			}
			batch, err := pass.refoldStaleBatch(t.Context(), cut, 3, 1)
			if err != nil {
				t.Fatalf("apply a batch of %s's cut of %q: %v", cut.project, cut.repo, err)
			}
			if batch.fellBack {
				t.Errorf("batch %d of %s's cut of %q folded from the rows, and no day moved since the rebuild began", batches, cut.project, cut.repo)
			}
			done = batch.done
			applied++
			expectSameState(t, fmt.Sprintf("after batch %d of %s's cut of %q", batches, cut.project, cut.repo), r.readFlipPaints(t, "after a batch", cuts, paint), flipped)
		}
		most = max(most, batches)
	}
	if most < 2 {
		t.Errorf("each cut's staged figures past its first paint took %d batch at most, and the check needs a cut of several", most)
	}
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the batches left %d cuts marked", len(left))
	}
	expectSameState(t, "once every batch committed", r.readFlipPaints(t, "once every batch committed", cuts, paint), flipped)
	r.expectReads(t, "once every batch committed", marked, reads, func(staleCut) bool { return true })
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	r.settle(t)
	if staged := r.count(t, `select (select count(*) from eval_rebuild_range_figures) + (select count(*) from eval_rebuild_day_figures)`); staged != 0 {
		t.Errorf("the passes after the batches left %d staged figures", staged)
	}
	t.Logf("%d marks, %d batches, the most of one cut %d; %d reads of each of %d cuts after each", len(marks), applied, most, len(paint), len(cuts))
}

// applyAllStaged applies every staged figure each mark of r names, as the passes after a flip's
// first transaction apply them, and no other step of a pass: each marked cut's first paint
// (FoldFirstPaint), then each cut's batches of three end days (refoldStaleBatch, folding one end
// day where a batch falls back to the rows) until its mark is gone, each on the pool of r's
// registry, calling after, where it is set, once each batch has committed, with what names the
// batch. It answers how many batches it ran, and how many of them fell back to a fold of the rows.
func (r *refresherRig) applyAllStaged(t *testing.T, after func(what string)) (int, int) {
	t.Helper()
	if after == nil {
		after = func(string) {}
	}
	marked := markedEvals(r.staleMarks(t))
	batches, fellBack := 0, 0
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		paint, err := FoldFirstPaint(t.Context(), r.registry.database.Pool, r.build, cut.project, cut.repo)
		if err != nil {
			t.Fatalf("apply the first paint of %s's cut of %q: %v", cut.project, cut.repo, err)
		}
		batches++
		if paint.fellBack {
			fellBack++
		}
		after(fmt.Sprintf("after the first-paint batch of %s's cut of %q", cut.project, cut.repo))
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		for done, n := false, 0; !done; n++ {
			if n > 200 {
				t.Fatalf("200 batches left %s's cut of %q marked", cut.project, cut.repo)
			}
			batch, err := pass.refoldStaleBatch(t.Context(), cut, 3, 1)
			if err != nil {
				t.Fatalf("apply a batch of %s's cut of %q: %v", cut.project, cut.repo, err)
			}
			done = batch.done
			batches++
			if batch.fellBack {
				fellBack++
			}
			after(fmt.Sprintf("after batch %d of %s's cut of %q", n+1, cut.project, cut.repo))
		}
	}
	return batches, fellBack
}

// TestABatchedFlipsApplyLeavesTheFiguresOfAWriteAfterItsFirstTransaction: over the settled
// delivery and Legion histories, every stored figure of the main delivery project is put under
// another fold key, as an earlier build whose folds differed leaves them (foldOtherwise), and a
// release rebuilds it. Once the flip's first transaction has committed, a write of one
// all-repositories day row of its deploy-frequency moves its values and writes no stored figure, as
// a write of a build that folds none, or one whose fold answers the figures it stood against again,
// leaves them: every stored figure of the eval that folds the day in the project's own cut stands
// as the rebuild staged it against (was_*), and the write's day is recorded as moved since the
// rebuild began (eval_rebuild_moved). Every batch of the apply then runs (applyAllStaged), and none
// of those stored figures holds the staged one, folded from the row before the write: each batch
// that meets the day leaves its staged figures and folds its span from the rows instead
// (stagedSkipped). The passes after it read the write's change, and every stored figure is then the
// fold of the rows that stand (expectTruth). Red where a batch applies a staged figure wherever the
// stored one stands as it was staged against: the apply writes each of those figures with the
// staged one, which then no longer stands as it was staged against, so no batch falls back for it.
func TestABatchedFlipsApplyLeavesTheFiguresOfAWriteAfterItsFirstTransaction(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries, _ := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	r.foldOtherwise(t, main)
	r.release("batched-flip-build")
	rb := r.flipRelease(t, func(int) {})
	if marks := r.stagedMarksHeld(t); marks == 0 {
		t.Fatal("the flip's first transaction made no mark that applies staged figures, and the check needs some")
	}
	evalID := EvalID(main, SlugDeployFrequency)
	var key struct {
		project, evalID, deployRepo, series string
		day                                 time.Time
	}
	if err := r.database.Pool.QueryRow(t.Context(), `
		select d.project_key, d.eval_id, d.deploy_repo, d.series, d.day from eval_days d join eval_project_owners o on o.owner = d.project_key
		where o.project_key = $1 and d.writer = 'computation' and d.listed and d.n > 0 and d.repo = '' and d.eval_id = d.project_key || '/' || $2
			and d.day < $3
		order by d.day desc, d.project_key collate "C", d.deploy_repo collate "C", d.series collate "C" limit 1
	`, main, SlugDeployFrequency, refresherToday).Scan(&key.project, &key.evalID, &key.deployRepo, &key.series, &key.day); err != nil {
		t.Fatalf("read an all-repositories day row %s's deploy-frequency reads before %s: %v", main, refresherToday.Format(time.DateOnly), err)
	}
	day := key.day.UTC()
	r.exec(t, "move the row's values after the flip's first transaction, writing no stored figure", `
		update eval_days set n = n + 3, sum = coalesce(sum, 0) + 3, updated_at = now()
		where project_key = $1 and eval_id = $2 and writer = 'computation' and deploy_repo = $3 and series = $4 and repo = '' and day = $5`,
		key.project, key.evalID, key.deployRepo, key.series, day)
	if moved := r.count(t, `select count(*) from eval_rebuild_moved where rebuild_id = $1 and project_key = $2 and eval_id = $3 and day = $4`,
		rb, key.project, key.evalID, day); moved != 1 {
		t.Fatalf("the write's day is recorded moved %d times, want once", moved)
	}
	// Each staged range of the eval in the project's own cut that folds the day, the figure the
	// rebuild staged and the stored figure it staged it against (was_*), which still stands after
	// the write.
	rows, err := r.database.Pool.Query(t.Context(), `
		select s.deploy_repo, s.days, s.end_day, s.fold_key, s.figures, s.oldest_updated_at, s.was_fold_key, s.was_figures, s.was_oldest_updated_at
		from eval_rebuild_range_figures s
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = '' and s.eval_id = $3 and s.op = 'u' and s.held
			and s.end_day - s.days <= $4 and $4 < s.end_day
	`, rb, main, evalID, day)
	if err != nil {
		t.Fatalf("read the staged ranges holding the write's day: %v", err)
	}
	type stagedAgainst struct {
		line        string
		staged, was figureRow
	}
	against, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stagedAgainst, error) {
		var one stagedAgainst
		var deployRepo string
		var days int
		var end time.Time
		err := row.Scan(&deployRepo, &days, &end, &one.staged.foldKey, &one.staged.figures, &one.staged.oldest,
			&one.was.foldKey, &one.was.figures, &one.was.oldest)
		one.line = rangeLine(main, "", deployRepo, days, end.UTC(), evalID)
		one.staged.oldest, one.was.oldest = one.staged.oldest.UTC(), one.was.oldest.UTC()
		return one, err
	})
	if err != nil {
		t.Fatalf("read the staged ranges holding the write's day: %v", err)
	}
	if len(against) == 0 {
		t.Fatalf("the rebuild staged no range of %s holding the write's day, and the check needs some", evalID)
	}
	stored := r.storedFigures(t)
	for _, one := range against {
		if !stored[one.line].same(one.was) {
			t.Fatalf("the stored figure %s does not stand as it was staged against before the apply, and the check needs it to", one.line)
		}
	}
	batches, fellBack := r.applyAllStaged(t, nil)
	stored = r.storedFigures(t)
	overwritten := 0
	for _, one := range against {
		if figure, held := stored[one.line]; held && figure.same(one.staged) {
			if overwritten < 6 {
				t.Errorf("the apply wrote the staged figure of %s, folded from the row before a write after the flip's first transaction", one.line)
			}
			overwritten++
		}
	}
	if overwritten > 0 {
		t.Errorf("the apply wrote %d of the %d staged figures that hold the write's day", overwritten, len(against))
	}
	r.settle(t)
	expectTruth(t, "once the passes after the apply read the write's change", r.storedFigures(t), r.truthFigures(t))
	t.Logf("%d staged ranges of the project's own cut hold the write's day, %s; %d batches, %d of them fell back to the rows",
		len(against), day.Format(time.DateOnly), batches, fellBack)
}

// TestABatchThatMeetsAMovedDayFoldsItsSpanFromTheRowsInEveryCut: over EVAL's logged review-latency
// (seedLoggedQuantile), settled, every stored figure of EVAL is put under another fold key
// (foldOtherwise), and a release rebuilds them. Once the flip's first transaction has committed, a
// readings write of review-latency, of no repository, on a day before its first reading moves that
// day in the project's own cut alone: acme/web's cut holds no row of the eval that day, and holds
// ranges over it, each staged against its stored figure. The batches of the apply (FoldFirstPaint,
// refoldStaleBatch) leave every staged figure over the moved day, acme/web's among them, find that
// they left one (stagedSkipped), and fold those spans from the rows instead; once the passes after
// them have read the write's change, every stored figure is the fold of the rows that stand
// (expectTruth), in every cut. Red where a batch only leaves them: acme/web's ranges over the day
// keep the fold key before the release, since no read of the change log folds a day again in a cut
// that holds no row of it.
func TestABatchThatMeetsAMovedDayFoldsItsSpanFromTheRowsInEveryCut(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	const web = "acme/web"
	latency, day := EvalID(r.project, "review-latency"), refresherToday.AddDate(0, 0, -5)
	if held := r.count(t, `select count(*) from eval_days where project_key = $1 and eval_id = $2 and repo = $3 and day = $4`,
		r.project, latency, web, day); held != 0 {
		t.Fatalf("%s holds %d rows of review-latency on %s, and the check needs none", web, held, day.Format(time.DateOnly))
	}
	if over := r.count(t, `select count(*) from eval_range_figures where project_key = $1 and repo = $2 and eval_id = $3 and end_day - days <= $4 and $4 < end_day`,
		r.project, web, latency, day); over == 0 {
		t.Fatalf("%s holds no stored range of review-latency over %s, and the check needs some", web, day.Format(time.DateOnly))
	}
	r.foldOtherwise(t, r.project)
	r.release("batched-flip-build")
	rb := r.flipRelease(t, func(int) {})
	if marks := r.staleMarks(t); !slices.ContainsFunc(slices.Collect(maps.Keys(marks)), func(cut staleCut) bool { return cut.repo == web }) {
		t.Fatalf("the flip's first transaction marked %v, and the check needs %s's cut", slices.SortedFunc(maps.Keys(marks), compareStaleCuts), web)
	}
	r.write(t, "review-latency", alice, row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "after-the-flip", "value": 9,
		"measured_at": day.Add(10 * time.Hour)}))
	if moved := r.count(t, `select count(*) from eval_rebuild_moved where rebuild_id = $1 and eval_id = $2 and day = $3`, rb, latency, day); moved == 0 {
		t.Fatalf("the write's day %s is recorded moved nowhere, and the check needs it", day.Format(time.DateOnly))
	}
	if held := r.count(t, `select count(*) from eval_days where project_key = $1 and eval_id = $2 and repo = $3 and day = $4`,
		r.project, latency, web, day); held != 0 {
		t.Fatalf("the write left %d rows of review-latency in %s on %s, and the check needs none", held, web, day.Format(time.DateOnly))
	}
	batches, fellBack := r.applyAllStaged(t, nil)
	r.settle(t)
	expectTruth(t, "once the passes after the apply read the write's change", r.storedFigures(t), r.truthFigures(t))
	if fellBack == 0 {
		t.Errorf("no batch of the %d of the apply fell back to the rows, and the moved day needs some", batches)
	}
	t.Logf("%d batches, %d of them fell back to the rows", batches, fellBack)
}

// TestTheChangeLogsReadFoldsAWrittenDayTheApplyHasPassed: over the settled delivery and Legion
// histories, every stored figure of the main delivery project is put under another fold key
// (foldOtherwise), and a release rebuilds it. Once the flip's first transaction has committed, the
// first-paint batch of the project's own cut (FoldFirstPaint) and then batches of one end day each
// (refoldStaleBatch) apply the cut's staged figures, newest end day first, until the newest end day
// its refold has not applied is the newest day before today that holds an all-repositories row of
// the project's deploy-frequency: every staged range of the eval in the cut over that day is
// applied, so no batch left meets it, and one over the next such day back still stands as it was
// staged against, for a later batch. A write of one row of each of the two days then moves its
// values and writes no stored figure, as a write of a build that folds none leaves them, and each
// day is recorded as moved since the rebuild began (eval_rebuild_moved). The next pass reads the
// writes' changes (figureChanges) before its refold, the cut's mark still standing and applying
// the staged figures, whose refold folds every day again first (cutMark.refoldsFirst) but those
// the record names (movedSinceRebuilds): so the read leaves neither day to the refold
// (leaveToRefolds) and folds both from the rows that stand, over which no later batch writes a
// staged figure (stagedRangeApplies). Once the pass, whose refold applies every mark to its end,
// has ended, every stored figure is the fold of the rows that stand (expectTruth). Red where the
// read ignores the record: it leaves both days to the mark's apply, and the cut's stored figures
// over them that the batches applied before the writes keep the staged ones, folded from the rows
// before them, since no batch left meets them.
func TestTheChangeLogsReadFoldsAWrittenDayTheApplyHasPassed(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries, _ := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	r.foldOtherwise(t, main)
	r.release("batched-flip-build")
	rb := r.flipRelease(t, func(int) {})
	own, evalID := staleCut{project: main}, EvalID(main, SlugDeployFrequency)
	// Each day before today that holds an all-repositories row of the eval, of a key the project
	// reads (eval_project_owners), newest first, by the first such row of the day.
	type dayRow struct {
		project, evalID, deployRepo, series string
		day                                 time.Time
	}
	rows, err := r.database.Pool.Query(t.Context(), `
		select distinct on (d.day) d.project_key, d.eval_id, d.deploy_repo, d.series, d.day
		from eval_days d join eval_project_owners o on o.owner = d.project_key
		where o.project_key = $1 and d.writer = 'computation' and d.listed and d.n > 0 and d.repo = '' and d.eval_id = d.project_key || '/' || $2
			and d.day < $3
		order by d.day desc, d.project_key collate "C", d.deploy_repo collate "C", d.series collate "C"
	`, main, SlugDeployFrequency, refresherToday)
	if err != nil {
		t.Fatalf("read the all-repositories day rows %s's deploy-frequency reads: %v", main, err)
	}
	days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dayRow, error) {
		var one dayRow
		err := row.Scan(&one.project, &one.evalID, &one.deployRepo, &one.series, &one.day)
		one.day = one.day.UTC()
		return one, err
	})
	if err != nil {
		t.Fatalf("read the all-repositories day rows %s's deploy-frequency reads: %v", main, err)
	}
	if len(days) < 2 {
		t.Fatalf("%s's deploy-frequency reads all-repositories rows of %d days before %s, and the check needs two",
			main, len(days), refresherToday.Format(time.DateOnly))
	}
	passed, ahead := days[0], days[1]
	if paint, err := FoldFirstPaint(t.Context(), r.database.Pool, r.build, own.project, own.repo); err != nil || !paint.Folded || !paint.Applied {
		t.Fatalf("the first paint of %s's own cut was %+v (%v), want the staged first paint applied", main, paint, err)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	for batches := 0; ; batches++ {
		mark, held := r.staleMarks(t)[own]
		if !held {
			t.Fatalf("%d batches applied %s's own cut to its end before its refold came down to %s, and the check needs its mark",
				batches, main, passed.day.Format(time.DateOnly))
		}
		if mark.next != nil && !mark.next.After(passed.day) {
			break
		}
		if batches == 200 {
			t.Fatalf("200 batches left %s's own cut marked at %s", main, mark)
		}
		if _, err := pass.refoldStaleBatch(t.Context(), own, 1, 1); err != nil {
			t.Fatalf("apply a batch of %s's own cut: %v", main, err)
		}
	}
	if staged := r.count(t, `select count(*) from eval_figure_cuts_stale where project_key = $1 and repo = '' and generation = 1 and staged_rebuild = $2`,
		main, rb); staged != 1 {
		t.Fatalf("%s's own cut holds %d marks that apply the staged figures of rebuild %d, and the check needs one", main, staged, rb)
	}
	// unapplied is how many staged ranges of the eval in the project's own cut hold day, and how
	// many of them no batch has applied: their stored figure stands as it was staged against (was_*).
	unapplied := func(day time.Time) (int, int) {
		t.Helper()
		var staged, left int
		if err := r.database.Pool.QueryRow(t.Context(), `
			select count(*), count(*) filter (where (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at))
			from eval_rebuild_range_figures s
			left join eval_range_figures f on f.project_key = s.project_key and f.repo = s.repo and f.days = s.days and f.end_day = s.end_day
				and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			where s.rebuild_id = $1 and s.project_key = $2 and s.repo = '' and s.eval_id = $3 and s.op = 'u' and s.held
				and s.end_day - s.days <= $4 and $4 < s.end_day
		`, rb, main, evalID, day).Scan(&staged, &left); err != nil {
			t.Fatalf("read the staged ranges of %s over %s: %v", evalID, day.Format(time.DateOnly), err)
		}
		return staged, left
	}
	if staged, left := unapplied(passed.day); staged == 0 || left != 0 {
		t.Fatalf("%s's own cut holds %d staged ranges over %s, %d of them unapplied, and the check needs some, each applied",
			main, staged, passed.day.Format(time.DateOnly), left)
	}
	if staged, left := unapplied(ahead.day); left == 0 {
		t.Fatalf("each of the %d staged ranges of %s's own cut over %s is applied, and the check needs one a later batch applies",
			staged, main, ahead.day.Format(time.DateOnly))
	}
	for _, one := range []dayRow{passed, ahead} {
		r.exec(t, "move a row's values after the flip's first transaction, writing no stored figure", `
			update eval_days set n = n + 3, sum = coalesce(sum, 0) + 3, updated_at = now()
			where project_key = $1 and eval_id = $2 and writer = 'computation' and deploy_repo = $3 and series = $4 and repo = '' and day = $5`,
			one.project, one.evalID, one.deployRepo, one.series, one.day)
		if moved := r.count(t, `select count(*) from eval_rebuild_moved where rebuild_id = $1 and project_key = $2 and eval_id = $3 and day = $4`,
			rb, one.project, one.evalID, one.day); moved != 1 {
			t.Fatalf("the write's day %s is recorded moved %d times, want once", one.day.Format(time.DateOnly), moved)
		}
	}
	r.pass(t)
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the pass that read the writes' changes left %d cuts marked, and its refold applies every mark to its end", len(left))
	}
	expectTruth(t, "once the pass that read the writes' changes ended", r.storedFigures(t), r.truthFigures(t))
	t.Logf("the batches left the refold of %s's own cut at the end day %s; the writes moved %s and %s",
		main, passed.day.Format(time.DateOnly), passed.day.Format(time.DateOnly), ahead.day.Format(time.DateOnly))
}

// TestAnApplyBatchLooksUpEachStagedFiguresMovedDaysByIndex: a rebuild of EVAL that flipped holds
// 3,840 staged ranges of one cut and end day to make (40 evals, 12 deploy repositories, every
// length of FigureLengths), about what a first-paint batch of INFRA applies, and 16,425 days moved
// since it began building: a year of 40 other evals, and a year of 5 of the staged ones. Inside a
// transaction it rolls back, EXPLAIN (ANALYZE, BUFFERS) runs the batch's statement that makes
// stored ranges ("range figures made"). The statement leaves the 480 ranges of the 5 moved evals
// and makes the other 3,360, and its plan looks up each staged range's days in
// eval_rebuild_moved's primary key, by the eval and the range's days: a probe a staged figure,
// which keeps a batch's length to its own figures however many days moved. The plan is logged
// whole. Red where the probe reads a materialized set of the project's moved days: no index lookup
// names the day, and each staged range scans that whole set; and red where the probe joins the
// project's keys to eval_rebuild_moved: the planner merges the two, and its index lookup names the
// rebuild and the days alone, not the eval.
func TestAnApplyBatchLooksUpEachStagedFiguresMovedDaysByIndex(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	var rb int64
	if err := r.database.Pool.QueryRow(t.Context(),
		`insert into eval_rebuilds (reason, built_by, state) values ('release', 'explain-build', 'flipped') returning id`).Scan(&rb); err != nil {
		t.Fatalf("make a flipped rebuild: %v", err)
	}
	end := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	r.exec(t, "stage the cut's ranges", `
		insert into eval_rebuild_range_figures (rebuild_id, op, project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, held)
		select $1::bigint, 'u', $4::text, '', length.days, $2::date, format('%s/f%s', $4::text, lpad(e::text, 2, '0')), format('acme/d%s', lpad(d::text, 2, '0')), 1,
			'\x00'::bytea, $2::timestamptz, false
		from generate_series(1, 40) e cross join generate_series(1, 12) d cross join unnest($3::int[]) length(days)
	`, rb, end, FigureLengths, r.project)
	r.exec(t, "record a year of moved days of 40 other evals and 5 staged ones", `
		insert into eval_rebuild_moved (rebuild_id, project_key, eval_id, day)
		select $1::bigint, $3::text, eval_id, $2::date - back
		from (select format('%s/e%s', $3::text, lpad(e::text, 2, '0')) from generate_series(1, 40) e
			union all select format('%s/f%s', $3::text, lpad(e::text, 2, '0')) from generate_series(1, 5) e) evals(eval_id)
		cross join generate_series(1, 365) back
	`, rb, end, r.project)
	r.exec(t, "analyze the staged and moved rows", `analyze eval_rebuild_range_figures, eval_rebuild_moved`)
	if staged, moved := r.count(t, `select count(*) from eval_rebuild_range_figures`), r.count(t, `select count(*) from eval_rebuild_moved`); staged != 3840 || moved != 16425 {
		t.Fatalf("staged %d ranges and recorded %d moved days, and the check needs 3840 and 16425", staged, moved)
	}
	var made string
	for _, statement := range stagedRangeApplies {
		if statement.what == "range figures made" {
			made = statement.sql
		}
	}
	if made == "" {
		t.Fatal(`the apply has no statement "range figures made"`)
	}
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	rows, err := tx.Query(t.Context(), `explain (analyze, buffers) `+made, rb, r.project, "", FigureLengths, []time.Time{end})
	if err != nil {
		t.Fatalf("explain the batch's statement: %v", err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("explain the batch's statement: %v", err)
	}
	t.Logf("EXPLAIN (ANALYZE, BUFFERS) of %q:\n%s", "range figures made", strings.Join(plan, "\n"))
	var stored int
	if err := tx.QueryRow(t.Context(), `select count(*) from eval_range_figures where project_key = $1`, r.project).Scan(&stored); err != nil {
		t.Fatalf("count the ranges the statement made: %v", err)
	}
	if stored != 3360 {
		t.Errorf("the statement made %d stored ranges, want 3360: the staged ranges of the 35 evals no day moved of", stored)
	}
	probed := false
	for i, line := range plan[:len(plan)-1] {
		next := plan[i+1]
		if strings.Contains(line, "eval_rebuild_moved_pkey") && strings.Contains(next, "Index Cond:") && strings.Contains(next, "eval_id =") && strings.Contains(next, "day >=") {
			probed = true
		}
	}
	if !probed {
		t.Error("no step of the plan looks up a staged range's moved days in eval_rebuild_moved_pkey by its eval and days")
	}
}

// TestStagedFigureWritersLeaveAStagedFigureEqualToItsStoredOneUnwritten: a flipped rebuild
// ("new-build") holds staged range and day updates whose was_* columns match the stored rows
// ("older-build"): one cut holds a staged range and day row whose new fold_key, figures and stamp
// equal the stored ones, and another cut holds a staged range and day row whose figures move the
// stored ones. Both writers built from the shared staged-figure rule — a batch of a flip's apply
// (applyStagedFigures) and a merge of a commit's staged first paints (paintMergeStatements) —
// write 0 rows for the equal cut, leaving its stored range and day rows with built_by
// "older-build", and write 1 range and 1 day row for the moved cut, updating its stored rows'
// figures and built_by to "new-build". Red where the apply's update lacks `is distinct from` and
// rewrites the equal staged rows.
func TestStagedFigureWritersLeaveAStagedFigureEqualToItsStoredOneUnwritten(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	var rb int64
	if err := pool.QueryRow(ctx,
		`insert into eval_rebuilds (reason, built_by, state) values ('release', 'new-build', 'flipped') returning id`).Scan(&rb); err != nil {
		t.Fatalf("make a flipped rebuild: %v", err)
	}
	end := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	day := end.AddDate(0, 0, -1)
	sameEval, movedEval := EvalID(r.project, "same"), EvalID(r.project, "moved")
	sameCut, movedCut := staleCut{project: r.project, repo: ""}, staleCut{project: r.project, repo: "acme/moved"}
	for _, row := range []struct {
		cut    staleCut
		evalID string
		next   []byte
	}{
		{sameCut, sameEval, []byte{1}},
		{movedCut, movedEval, []byte{2}},
	} {
		r.exec(t, "store a range figure of an older build", `
			insert into eval_range_figures (project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, built_by)
			values ($1, $2, 7, $3, $4, '', 1, $5, $6, 'older-build')`,
			row.cut.project, row.cut.repo, end, row.evalID, []byte{1}, end)
		r.exec(t, "store a day figure of an older build", `
			insert into eval_day_figures (project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, built_by)
			values ($1, $2, $3, $4, '', 1, $5, 10, 'older-build')`,
			row.cut.project, row.cut.repo, day, row.evalID, []byte{1})
		r.exec(t, "stage a range figure update", `
			insert into eval_rebuild_range_figures (rebuild_id, op, project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures,
				oldest_updated_at, held, was_fold_key, was_figures, was_oldest_updated_at)
			values ($1, 'u', $2, $3, 7, $4, $5, '', 1, $6, $8, true, 1, $7, $8)`,
			rb, row.cut.project, row.cut.repo, end, row.evalID, row.next, []byte{1}, end)
		r.exec(t, "stage a day figure update", `
			insert into eval_rebuild_day_figures (rebuild_id, op, project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp,
				held, was_fold_key, was_figures, was_rows_stamp)
			values ($1, 'u', $2, $3, $4, $5, '', 1, $6, 10, true, 1, $7, 10)`,
			rb, row.cut.project, row.cut.repo, day, row.evalID, row.next, []byte{1})
	}

	type counts struct{ ranges, days int64 }
	writers := []struct {
		name string
		run  func(pgx.Tx, staleCut) (counts, error)
	}{
		{
			name: "apply",
			run: func(tx pgx.Tx, cut staleCut) (counts, error) {
				batch, err := applyStagedFigures(ctx, tx, rb, cut, endsThrough(end, end))
				if err != nil {
					return counts{}, err
				}
				if batch.skipped {
					t.Errorf("apply of %+v reported skipped with no moved days", cut)
				}
				got := map[string]int64{}
				for i := 0; i+1 < len(batch.written); i += 2 {
					got[batch.written[i].(string)] = batch.written[i+1].(int64)
				}
				return counts{ranges: got["range_figures_written"], days: got["day_figures_written"]}, nil
			},
		},
		{
			name: "merge",
			run: func(tx pgx.Tx, cut staleCut) (counts, error) {
				got := map[string]int64{}
				for _, statement := range paintMergeStatements {
					tag, err := tx.Exec(ctx, statement.sql, rb, []string{cut.project}, []string{cut.repo})
					if err != nil {
						return counts{}, err
					}
					got[strings.ReplaceAll(statement.what, " ", "_")] = tag.RowsAffected()
				}
				return counts{ranges: got["range_figures_written"], days: got["day_figures_written"]}, nil
			},
		},
	}

	for _, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()

			sameCounts, err := writer.run(tx, sameCut)
			if err != nil {
				t.Fatalf("%s on equal staged figures: %v", writer.name, err)
			}
			if sameCounts.ranges != 0 || sameCounts.days != 0 {
				t.Errorf("%s on equal staged figures wrote %d range and %d day rows, want 0 and 0",
					writer.name, sameCounts.ranges, sameCounts.days)
			}
			movedCounts, err := writer.run(tx, movedCut)
			if err != nil {
				t.Fatalf("%s on moved staged figures: %v", writer.name, err)
			}
			if movedCounts.ranges != 1 || movedCounts.days != 1 {
				t.Errorf("%s on moved staged figures wrote %d range and %d day rows, want 1 and 1",
					writer.name, movedCounts.ranges, movedCounts.days)
			}
			for _, check := range []struct {
				what       string
				cut        staleCut
				evalID     string
				wantBuild  string
				wantFigure byte
			}{
				{"equal", sameCut, sameEval, "older-build", 1},
				{"moved", movedCut, movedEval, "new-build", 2},
			} {
				var rangeBuild, dayBuild string
				var rangeFig, dayFig []byte
				if err := tx.QueryRow(ctx, `select built_by, figures from eval_range_figures where project_key = $1 and repo = $2 and days = 7 and end_day = $3 and eval_id = $4 and deploy_repo = ''`,
					check.cut.project, check.cut.repo, end, check.evalID).Scan(&rangeBuild, &rangeFig); err != nil {
					t.Fatalf("read stored range figure of %s: %v", check.what, err)
				}
				if err := tx.QueryRow(ctx, `select built_by, figures from eval_day_figures where project_key = $1 and repo = $2 and day = $3 and eval_id = $4 and deploy_repo = ''`,
					check.cut.project, check.cut.repo, day, check.evalID).Scan(&dayBuild, &dayFig); err != nil {
					t.Fatalf("read stored day figure of %s: %v", check.what, err)
				}
				if rangeBuild != check.wantBuild || len(rangeFig) != 1 || rangeFig[0] != check.wantFigure {
					t.Errorf("%s %s stored range figure has built_by=%q figures=%x, want built_by=%q figures=%02x",
						writer.name, check.what, rangeBuild, rangeFig, check.wantBuild, check.wantFigure)
				}
				if dayBuild != check.wantBuild || len(dayFig) != 1 || dayFig[0] != check.wantFigure {
					t.Errorf("%s %s stored day figure has built_by=%q figures=%x, want built_by=%q figures=%02x",
						writer.name, check.what, dayBuild, dayFig, check.wantBuild, check.wantFigure)
				}
			}
		})
	}
}

// TestAnApplyBatchFallsBackForAnEqualStagedFigureOverAMovedDay: over the settled delivery and
// Legion histories, the main delivery project's stored figures are put under another fold key and
// a release flips a rebuild (flipRelease). Every staged range and day update of deploy-frequency
// in the project's own cut is then made equal to the stored row it was staged against (was_*), as
// a rebuild whose fold answered the old figures leaves it. After the flip's first transaction, a
// write moves one of deploy-frequency's all-repositories day rows without folding the stored
// figures, so the stored figures still stand as was_* while eval_rebuild_moved records the day.
// applyStagedFigures reports skipped (stagedSkipped true) on the first paint, FoldFirstPaint falls
// back to the day rows (fellBack true), refoldStaleBatch falls back on the later batch that meets
// the moved day (fellBack true), and every stored figure of deploy-frequency in the project's own
// cut then equals the fold of the moved day rows before any pass reads the change log. Red where
// stagedLeft requires the staged figure to differ from the stored one (stagedKind.applies): the
// equal staged figure over the moved day goes unflagged, no batch falls back, and the stored
// figures stay stale.
func TestAnApplyBatchFallsBackForAnEqualStagedFigureOverAMovedDay(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	deliveries, _ := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	r.foldOtherwise(t, main)
	r.release("batched-flip-build")
	rb := r.flipRelease(t, func(int) {})
	evalID := EvalID(main, SlugDeployFrequency)
	own := staleCut{project: main, repo: ""}

	var key struct {
		project, evalID, deployRepo, series string
		day                                 time.Time
	}
	if err := pool.QueryRow(ctx, `
		select d.project_key, d.eval_id, d.deploy_repo, d.series, d.day from eval_days d join eval_project_owners o on o.owner = d.project_key
		where o.project_key = $1 and d.writer = 'computation' and d.listed and d.n > 0 and d.repo = '' and d.eval_id = d.project_key || '/' || $2
			and d.day < $3
		order by d.day asc, d.project_key collate "C", d.deploy_repo collate "C", d.series collate "C" limit 1
	`, main, SlugDeployFrequency, refresherToday).Scan(&key.project, &key.evalID, &key.deployRepo, &key.series, &key.day); err != nil {
		t.Fatalf("read an all-repositories day row %s's deploy-frequency reads before %s: %v", main, refresherToday.Format(time.DateOnly), err)
	}
	day := key.day.UTC()

	r.exec(t, "make staged range updates of deploy-frequency equal to their stored rows", `
		update eval_rebuild_range_figures
		set fold_key = was_fold_key, figures = was_figures, oldest_updated_at = was_oldest_updated_at
		where rebuild_id = $1 and project_key = $2 and repo = '' and eval_id = $3 and op = 'u' and held`,
		rb, main, evalID)
	r.exec(t, "make staged day updates of deploy-frequency equal to their stored rows", `
		update eval_rebuild_day_figures
		set fold_key = was_fold_key, figures = was_figures, rows_stamp = was_rows_stamp
		where rebuild_id = $1 and project_key = $2 and repo = '' and eval_id = $3 and op = 'u' and held`,
		rb, main, evalID)
	if other := r.count(t, `
		select (select count(*) from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2 and repo = '' and eval_id = $3 and not (op = 'u' and held))
			+ (select count(*) from eval_rebuild_day_figures where rebuild_id = $1 and project_key = $2 and repo = '' and eval_id = $3 and not (op = 'u' and held))`,
		rb, main, evalID); other != 0 {
		t.Fatalf("rebuild %d staged %d non-update or unheld figures of %s in %s's own cut, and the check needs only equal held updates", rb, other, evalID, main)
	}
	if held := r.count(t, `
		select count(*) from eval_rebuild_range_figures
		where rebuild_id = $1 and project_key = $2 and repo = '' and eval_id = $3 and op = 'u' and held
			and end_day - days <= $4 and $4 < end_day`, rb, main, evalID, day); held == 0 {
		t.Fatalf("rebuild %d staged no range of %s holding %s, and the check needs some", rb, evalID, day.Format(time.DateOnly))
	}

	r.exec(t, "move the day row after the flip's first transaction without folding the stored figures", `
		update eval_days set n = n + 3, sum = coalesce(sum, 0) + 3, updated_at = now()
		where project_key = $1 and eval_id = $2 and writer = 'computation' and deploy_repo = $3 and series = $4 and repo = '' and day = $5`,
		key.project, key.evalID, key.deployRepo, key.series, day)
	if moved := r.count(t, `select count(*) from eval_rebuild_moved where rebuild_id = $1 and project_key = $2 and eval_id = $3 and day = $4`,
		rb, key.project, key.evalID, day); moved != 1 {
		t.Fatalf("the write's day %s is recorded moved %d times, want once", day.Format(time.DateOnly), moved)
	}

	through := refresherToday.AddDate(0, 0, FigureLead)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin probe of stagedSkipped: %v", err)
	}
	probe, err := applyStagedFigures(ctx, tx, rb, own, firstPaintOf(through))
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("applyStagedFigures on %s's own cut: %v", main, err)
	}
	if !probe.skipped {
		t.Errorf("applyStagedFigures reported skipped=false for equal staged figures over moved day %s, want true", day.Format(time.DateOnly))
	}

	paint, err := FoldFirstPaint(ctx, pool, r.build, own.project, own.repo)
	if err != nil {
		t.Fatalf("FoldFirstPaint of %s's own cut: %v", main, err)
	}
	if !paint.Folded || !paint.fellBack {
		t.Errorf("FoldFirstPaint answered %+v, want Folded=true and fellBack=true for equal staged figures over moved day %s", paint, day.Format(time.DateOnly))
	}

	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	endFallbacks := 0
	for done, n := false, 0; !done; n++ {
		if n > 200 {
			t.Fatalf("200 batches left %s's own cut marked", main)
		}
		batch, err := pass.refoldStaleBatch(ctx, own, 3, 1)
		if err != nil {
			t.Fatalf("refoldStaleBatch %d of %s's own cut: %v", n+1, main, err)
		}
		if batch.fellBack {
			endFallbacks++
		}
		done = batch.done
	}
	if endFallbacks == 0 {
		t.Errorf("no end-days batch of %s's own cut fell back for equal staged figures over moved day %s, want at least one", main, day.Format(time.DateOnly))
	}

	stored, truth := r.storedFigures(t), r.truthFigures(t)
	prefixRange := fmt.Sprintf("range %s %q ", main, "")
	prefixDay := fmt.Sprintf("day %s %q ", main, "")
	suffix := " " + evalID
	checked := 0
	for line, want := range truth {
		if (strings.HasPrefix(line, prefixRange) || strings.HasPrefix(line, prefixDay)) && strings.HasSuffix(line, suffix) {
			checked++
			if got, ok := stored[line]; !ok || !got.same(want) {
				t.Errorf("after the apply batches (before any change-log pass), %s stands at %+v (held %t), want %+v", line, got, ok, want)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("found no truth figure of %s in %s's own cut", evalID, main)
	}
}
