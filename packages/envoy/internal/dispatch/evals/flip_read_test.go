package evals

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The rig tests of choice C across a release: no first paint folds day rows, before a release's
// rebuild flips, at its flip's first transaction (T0), or through the batches that apply what it
// staged; and each first paint is wholly one state (figures_read.go).

// retiredSeries is the series the previous release's definition of an eval listed and this one's
// does not, which TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState writes into that eval's stored
// range figures.
const retiredSeries = "retired"

// paintFailures checks got, a snapshot of first paints (readPaintStates): every answer read from
// the stored figures, none from the day rows, and each stating what want states of it, or, where
// want is nil, the fold of the day rows that stand. It answers the failures, at most a few of each
// kind.
func paintFailures(what string, got paintStates, want *paintStates) []string {
	var failures []string
	differ, folded := 0, 0
	for _, key := range slices.Sorted(maps.Keys(got.stated)) {
		expected := got.folded[key]
		if want != nil {
			was, held := want.stated[key]
			if !held {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states what the state it is checked against does not", what, key))
				continue
			}
			expected = was
		}
		if !got.fromFigures[key] {
			if folded++; folded <= 4 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states it from the day rows, and no first paint folds them", what, key))
			}
		}
		if stated := got.stated[key]; stated != expected {
			if differ++; differ <= 6 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states %d bytes that differ from the %d of the state it is checked against at byte %d",
					what, key, len(stated), len(expected), firstDiffering(stated, expected)))
			}
		}
	}
	if differ > 0 || folded > 0 {
		failures = append(failures, fmt.Sprintf("%s: %d of %d answers differ from the state they are checked against, and %d are folded from the day rows", what, differ, len(got.stated), folded))
	}
	return failures
}

// expectPaints fails t with paintFailures' failures.
func expectPaints(t *testing.T, what string, got paintStates, want *paintStates) {
	t.Helper()
	if failures := paintFailures(what, got, want); len(failures) > 0 {
		t.Fatalf("%s: %d first paints hold another state than the one they should:\n\t%s", what, len(failures), strings.Join(failures, "\n\t"))
	}
}

// answersSeries reports, of each answer of state of evalID, whether its values hold a series named
// series, by the answer's key (paintStateKey).
func answersSeries(t *testing.T, state paintStates, evalID, series string) map[string]bool {
	t.Helper()
	held := map[string]bool{}
	for key, stated := range state.stated {
		if !strings.HasSuffix(key, ": "+evalID) {
			continue
		}
		var values []SeriesValues
		if err := json.Unmarshal([]byte(stated), &values); err != nil {
			t.Fatalf("decode the values the read of %s states: %v", key, err)
		}
		held[key] = slices.ContainsFunc(values, func(one SeriesValues) bool { return one.Series.Series == series })
	}
	return held
}

// addStoredSeries writes series into each stored range figure of evalID, with one statistic, as
// the previous release's definition, which listed it, folded them.
func (r *refresherRig) addStoredSeries(t *testing.T, evalID, series string) {
	t.Helper()
	type stored struct {
		project, repo, deployRepo string
		days                      int32
		end                       string
		figures                   []byte
	}
	rows, err := r.database.Pool.Query(t.Context(), `select project_key, repo, days, end_day::text, deploy_repo, figures from eval_range_figures where eval_id = $1`, evalID)
	if err != nil {
		t.Fatalf("read %s's stored range figures: %v", evalID, err)
	}
	var held []stored
	for rows.Next() {
		var one stored
		if err := rows.Scan(&one.project, &one.repo, &one.days, &one.end, &one.deployRepo, &one.figures); err != nil {
			rows.Close()
			t.Fatalf("read %s's stored range figures: %v", evalID, err)
		}
		held = append(held, one)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's stored range figures: %v", evalID, err)
	}
	if len(held) == 0 {
		t.Fatalf("%s holds no stored range figure, and the check needs some", evalID)
	}
	one := 1.0
	for _, row := range held {
		folded, via, err := decodeFigures(row.figures)
		if err != nil {
			t.Fatalf("decode a stored range figure of %s: %v", evalID, err)
		}
		folded[series] = Statistics{"value": &one}
		r.exec(t, "write the retired series into a stored range figure", `
			update eval_range_figures set figures = $7
			where project_key = $1 and repo = $2 and days = $3 and end_day = $4::date and eval_id = $5 and deploy_repo = $6
		`, row.project, row.repo, row.days, row.end, evalID, row.deployRepo, encodeFigures(folded, via))
	}
}

// TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState: over the settled delivery and Legion
// histories (seedHistories), every stored figure is put under another fold key, as a release
// whose foldKeyOf differs from the build that folded them finds them, and the main delivery
// project's deploy-frequency's stored range figures hold a series its definition no longer lists
// (retiredSeries), as the previous release's definition folded them. The release's rebuild then
// stages every figure under its own key, and its batched flip lands it. Every first paint of every
// stored cut (flipPaintReads) is read from the stored figures, none from the day rows,
// throughout:
//   - before the release and through every pass before its flip, each states one answer, the
//     stored figures' own: deploy-frequency answers the retired series in every read whose stored
//     range figure holds it, by the definition that folded its rows (StoredFigures.storedListing),
//     and every other eval the fold of its day rows, which its stored figures hold under their
//     other key;
//   - the flip's first transaction logs one eval_days change, marked the rebuild's, of every eval
//     whose figures it staged, so the live hub recomputes an open page's evals view at once
//     (delivery.EvalDaysWrittenByRebuild);
//   - from its commit, each states the fold of the day rows that stand by this release's
//     definitions, the retired series answered nowhere, though no batch has written a staged
//     figure yet (flipStaging);
//   - and the same through each first-paint batch and each later batch of every marked cut
//     (applyAllStaged), after which every stored figure is the fold of the rows that stand
//     (expectTruth).
//
// Red where a first paint of rows of another key answers by the running build's listing: before
// the flip deploy-frequency answers no retired series, its window and compare range read from
// figures its definition did not fold.
func TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries, _ := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	retired := EvalID(main, SlugDeployFrequency)
	r.exec(t, "put every stored range under another fold key", `update eval_range_figures set fold_key = fold_key + 1`)
	r.exec(t, "put every stored day under another fold key", `update eval_day_figures set fold_key = fold_key + 1`)
	r.addStoredSeries(t, retired, retiredSeries)
	through := r.figuresFolded(t)[main]
	cuts := r.storedCuts(t)
	reads := flipPaintReads(through)
	before := r.readPaintStates(t, "the previous release's stored figures", cuts, reads)
	var failures []string
	retiredReads := 0
	for _, key := range slices.Sorted(maps.Keys(before.stated)) {
		switch {
		case !before.fromFigures[key]:
			failures = append(failures, fmt.Sprintf("the read of %s states it from the day rows", key))
		case strings.HasSuffix(key, ": "+retired):
		case before.stated[key] != before.folded[key]:
			failures = append(failures, fmt.Sprintf("the read of %s states it otherwise than the fold of its day rows, which its stored figures hold", key))
		}
	}
	for _, held := range answersSeries(t, before, retired, retiredSeries) {
		if held {
			retiredReads++
		}
	}
	if retiredReads == 0 {
		failures = append(failures, "no first paint states "+retired+" with the "+retiredSeries+" series its stored range figures hold")
	}
	if len(failures) > 0 {
		t.Fatalf("before the release, %d first paints of the previous release's figures are not its state:\n\t%s", len(failures), strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}

	r.release("fold-key-release")
	var seq int64
	r.flipRelease(t, func(passes int) {
		what := fmt.Sprintf("before the flip, after %d passes of the release", passes)
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &before)
		seq = r.latestSeq(t)
	})
	marks := r.staleMarks(t)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	logged := r.rebuildChanges(t, seq, "the flip's first transaction")
	for cut, mark := range marks {
		for _, evalID := range mark.evals {
			if logged[evalID] == 0 {
				t.Errorf("the flip's first transaction staged figures of %s in %s's cut of %q and logged no eval_days change of it", evalID, cut.project, cut.repo)
			}
		}
	}
	flipped := r.readPaintStates(t, "once the flip's first transaction committed", cuts, reads)
	expectPaints(t, "once the flip's first transaction committed", flipped, nil)
	for key, held := range answersSeries(t, flipped, retired, retiredSeries) {
		if held {
			t.Errorf("once the flip's first transaction committed the read of %s states the %s series, which its definition does not list", key, retiredSeries)
		}
	}
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &flipped)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the batches left %d cuts marked", len(left))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	t.Logf("%d marks, %d eval_days changes of the flip, %d batches of the apply, %d of them folded from the rows; %d reads of each of %d cuts after each",
		len(marks), len(logged), batches, fellBack, len(reads), len(cuts))
}

// TestABatchedFlipsSpanKeepsEveryFirstPaintInOneState: over the settled delivery and Legion
// histories, a day row of the main delivery project's deploy-frequency moved and its figures
// folded, as an earlier build whose rules differed leaves them, and every stored figure of LEGION
// under another fold key (seedFlipHistory), a release rebuilds both, and its batched flip lands
// it. Every first paint of every stored cut (flipPaintReads) is read from the stored figures, none
// from the day rows, throughout the span from the flip's first transaction (T0) to its last batch:
//   - before the flip, each states what it stated before the release, the fold of the day rows;
//   - from T0's commit, which writes no stored figure and moves the main project's row back, each
//     states the fold of the day rows that stand: the flip's staged figures lie over the stored
//     ones (flipStaging);
//   - a later write marks the main project's own cut again (generation 2, its first paint owed),
//     and each still states that answer: the staged figures lie over the stored ones until the
//     refold of the new generation has folded its first paint (flipLaid);
//   - a write moves the main project's day row as it was moved before the release, and writes no
//     stored figure, as a write whose fold answers the figures the rebuild staged against leaves
//     them: each states the fold of the day rows that stand, the write's row among them, at once,
//     since no staged figure that folds a day a statement moved since the rebuild began lies over
//     the stored ones (flipMoved), which stand as the fold of those rows; and the same once the
//     figures' read of the write's change (figureChanges) has read it;
//   - and the same through each first-paint batch (the own cut's folded from its rows at its new
//     generation, the others applied) and each later batch of every marked cut (applyAllStaged),
//     after which every stored figure is the fold of the rows that stand (expectTruth) and the
//     passes after it delete the staged rows.
//
// Red where no staged figure of the flip lies over the stored ones after T0's commit: from that
// commit the first paint of the main project's deploy-frequency states the figures folded from
// the moved row, which the flip moved back.
func TestABatchedFlipsSpanKeepsEveryFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	cuts, reads := h.cuts, h.paint
	before := r.readPaintStates(t, "before the release", cuts, reads)
	expectPaints(t, "before the release", before, nil)

	r.release("batched-flip-build")
	r.flipRelease(t, func(passes int) {
		what := fmt.Sprintf("before the flip, after %d passes of the release", passes)
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &before)
	})
	marks := r.staleMarks(t)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	own := staleCut{project: h.main}
	if _, held := marks[own]; !held {
		t.Fatalf("the flip's first transaction marked %v, and the check needs %s's own cut", slices.SortedFunc(maps.Keys(marks), compareStaleCuts), h.main)
	}
	flipped := r.readPaintStates(t, "once the flip's first transaction committed", cuts, reads)
	expectPaints(t, "once the flip's first transaction committed", flipped, nil)
	moved := 0
	for key, stated := range flipped.stated {
		if stated != before.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no first paint states other values once the flip's first transaction committed, and the check needs the moved row's")
	}

	// A later write marks the main project's own cut again, as a readings write past its bound or a
	// register write does, naming its deploy-frequency.
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the later write: %v", err)
	}
	written, err := markStaleCuts(t.Context(), tx, map[staleCut][]string{own: {EvalID(h.main, SlugDeployFrequency)}})
	if err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatalf("mark %s's own cut again: %v", h.main, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the later write: %v", err)
	}
	if mark := written[own]; mark.generation != 2 {
		t.Fatalf("the later write left %s's own cut marked at %s, and the check needs generation 2", h.main, mark)
	}
	expectPaints(t, "once a later write marked the own cut again", r.readPaintStates(t, "once the own cut is marked again", cuts, reads), &flipped)

	// A write that moves the row again as it stood before the release, and writes no stored figure:
	// the fold of the rows that stand is then the stored figures the rebuild staged against.
	r.moveNewestDeployFrequency(t, h.main)
	again := r.readPaintStates(t, "once the write moved the row again", cuts, reads)
	expectPaints(t, "once a write moved the row again, writing no figure", again, nil)
	if failures := paintFailures("the write's answers against the flip's", again, &flipped); len(failures) == 0 {
		t.Fatal("the write moved no first paint, and the check needs one it moved")
	}
	// The write's change, moved from the outbox into the change log, as the write's own drain or the
	// next pass moves it, is what the figures' read of the change log reads.
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := changes.load(t.Context(), r.seeds); err != nil {
		t.Fatalf("load the pass that reads the changes: %v", err)
	}
	if err := changes.figureChanges(t.Context(), refresherPage); err != nil {
		t.Fatalf("read the changes: %v", err)
	}
	folded := r.readPaintStates(t, "once the write's change is folded", cuts, reads)
	expectPaints(t, "once the figures' read of the write's change folded it", folded, &again)
	expectPaints(t, "once the figures' read of the write's change folded it", folded, nil)

	batches, fellBack := r.applyAllStaged(t, func(what string) {
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &folded)
	})
	if batches-len(marks) <= len(marks) {
		t.Errorf("the apply ran %d batches past the first paints of %d cuts, and the check needs a cut of several", batches-len(marks), len(marks))
	}
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the batches left %d cuts marked", len(left))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	r.settle(t)
	if staged := r.count(t, `select (select count(*) from eval_rebuild_range_figures) + (select count(*) from eval_rebuild_day_figures)`); staged != 0 {
		t.Errorf("the passes after the batches left %d staged figures", staged)
	}
	t.Logf("%d marks, %d first paints moved by the flip, %d batches of the apply, %d of them folded from the rows; %d reads of each of %d cuts after each",
		len(marks), moved, batches, fellBack, len(reads), len(cuts))
}
