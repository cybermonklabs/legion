package evals

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// TestAPrecommitFoldKeepsEveryFirstPaintInOneState: a write that marks cuts of the stored figures
// folds their first paints and stages them in its own publishing transaction, whose commit points
// each mark at the staging (precommit.go), so every first paint of a marked cut is wholly the state
// before the write or wholly the state after it. For one rule change (newSettingsRig's production
// job renamed to its staging gate's, which a settings rewrite publishes) and one move of a default
// repository (PIER's to acme/quay over seedPierAndQuay's history, which a page's commit publishes,
// marking at least three cuts), each page alone (pageAlone), the first paint of every cut a commit
// can mark (every project's own and its cut of each repository the rows or the defaults name) is
// read in one snapshot, as the eval list reads (readListStateIn: the stored figures where they
// answer, the fold of the day rows otherwise), over the first paints of 84 days to today against
// the 84 before, of 28 days and of 7 days, and one with a week's compare range (oneStateReads):
// before the write; at the hook inside the write's publishing
// transaction just before its commit (firstPaintHook); right after its commit, before the merge of
// its staging after its drain; and after that merge. Of every eval of every cut the commit marked,
// over every read: the read inside the write states what the read before it stated, every value;
// the reads after the commit, before and after the merge, state the fold of the day rows that
// stand (SeriesValuesOf over DayWindowIn), each eval the cut's mark names from the stored figures,
// whose mark records its first paint as folded already; and the write moved some value, so neither
// check holds of nothing. It logs how many writes, marked cuts and reads it compared, and fails
// where it compared none. Red where the marked cuts' first paints are folded after the publishing
// commit: the read right after the commit states the figures from before the write over rows or a
// selection that moved.
func TestAPrecommitFoldKeepsEveryFirstPaintInOneState(t *testing.T) {
	t.Cleanup(func() { firstPaintHook = nil })
	writes, cuts, reads := 0, 0, 0
	t.Run("a rule change", func(t *testing.T) {
		r, deliveries := newSettingsRig(t, walkBatch)
		r.expectBuilt(t, "the first whole build", refresherToday)
		settings := deliveries.Settings
		if settings.StagingE2EJobName == nil {
			t.Fatal("the history's settings name no staging gate, and the check renames the production job to it")
		}
		settings.ProductionJobNames = []string{*settings.StagingE2EJobName}
		marked, read := r.expectOneState(t, "the production job renamed to the staging gate's", func() { r.putSettings(t, settings, alice) })
		writes, cuts, reads = writes+1, cuts+marked, reads+read
	})
	t.Run("a move of the default repository", func(t *testing.T) {
		r := newRefresherRig(t)
		seedPierAndQuay(t, r)
		r.settle(t)
		r.expectBuilt(t, "the first whole build", refresherToday)
		marked, read := r.expectOneState(t, "PIER's default moved to "+quayRepo, func() {
			r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
		})
		if marked < 3 {
			t.Errorf("the move marked %d cuts, and the check needs at least three", marked)
		}
		writes, cuts, reads = writes+1, cuts+marked, reads+read
	})
	t.Logf("compared %d writes, %d marked cuts and %d reads of their first paints", writes, cuts, reads)
	if writes == 0 || cuts == 0 || reads == 0 {
		t.Errorf("compared %d writes, %d marked cuts and %d reads, and the check needs some of each", writes, cuts, reads)
	}
}

// paintAnswer is what one first paint of one cut states of one eval, as JSON: the values the eval
// list states (the stored figures' where they answer the read, the fold of the day rows otherwise),
// whether they are the stored figures', and the fold of the day rows that stand (listState.values).
type paintAnswer struct {
	stated, stand string
	fromFigures   bool
}

// paintKey is one eval of one read of one cut.
type paintKey struct {
	cut        staleCut
	read, eval string
}

// paintState is one snapshot's first paints of a set of cuts (readPaints), and every mark.
type paintState struct {
	answers map[paintKey]paintAnswer
	marks   map[staleCut]cutMark
}

// oneStateReads is the first paints the check reads of each cut: 84 days to today against the 84
// before, 28 days and 7 days, and 7 days against the 7 before.
func oneStateReads() []paintRead {
	c84, c7 := rangeOf(84, refresherToday.AddDate(0, 0, -84)), rangeOf(7, refresherToday.AddDate(0, 0, -7))
	return []paintRead{
		{name: "84 days against the 84 before", window: rangeOf(84, refresherToday), compare: &c84},
		{name: "28 days", window: rangeOf(28, refresherToday)},
		{name: "7 days", window: rangeOf(7, refresherToday)},
		{name: "7 days against the 7 before", window: rangeOf(7, refresherToday), compare: &c7},
	}
}

// paintCuts is every cut a commit can mark, in key order: each project's own rows and its cut of
// each repository a listed day row is stored under or a project names as its default, published or
// not.
func (r *refresherRig) paintCuts(t *testing.T) []staleCut {
	t.Helper()
	projects, err := r.registry.Projects(t.Context())
	if err != nil {
		t.Fatalf("read the projects: %v", err)
	}
	rows, err := r.database.Pool.Query(t.Context(), `
		select repo from eval_days where listed and repo <> '' and repo <> $1
		union select repo from eval_days_defaults
		union select default_repo from projects where default_repo is not null
	`, legionfacts.DefaultRepo)
	if err != nil {
		t.Fatalf("read the repositories the cuts are of: %v", err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the repositories the cuts are of: %v", err)
	}
	var cuts []staleCut
	for _, project := range projects {
		cuts = append(cuts, staleCut{project: project})
		for _, repo := range repos {
			cuts = append(cuts, staleCut{project: project, repo: repo})
		}
	}
	slices.SortFunc(cuts, compareStaleCuts)
	return slices.Compact(cuts)
}

// entriesOf is the evals of each project of cuts, by project, as the eval list reads them.
func (r *refresherRig) entriesOf(t *testing.T, cuts []staleCut) map[string][]Entry {
	t.Helper()
	entries := map[string][]Entry{}
	for _, cut := range cuts {
		if _, read := entries[cut.project]; read {
			continue
		}
		page, err := r.registry.Current(t.Context(), []string{cut.project}, "", 200, 0)
		if err != nil {
			t.Fatalf("read %s's evals: %v", cut.project, err)
		}
		entries[cut.project] = page.Items
	}
	return entries
}

// readPaints reads, in one snapshot (BeginSnapshot), every read of reads of each of cuts, of the
// evals of each cut's project (entries), as the eval list's read of the cut answers it
// (readListStateIn, listState.values), and every mark.
func (r *refresherRig) readPaints(t *testing.T, what string, cuts []staleCut, reads []paintRead, entries map[string][]Entry) paintState {
	t.Helper()
	ctx := t.Context()
	tx, err := r.registry.BeginSnapshot(ctx)
	if err != nil {
		t.Fatalf("%s: begin the read of the first paints: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ranges []Range
	for _, read := range reads {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	state := paintState{answers: map[paintKey]paintAnswer{}, marks: map[staleCut]cutMark{}}
	for _, cut := range cuts {
		var repos []string
		if cut.repo != "" {
			repos = []string{cut.repo}
		}
		list := readListStateIn(t, tx, cut.project, repos, entries[cut.project], ranges...)
		for _, read := range reads {
			stated, folded, fromFigures := list.values(t, read.window, read.compare)
			for id, stand := range folded {
				state.answers[paintKey{cut: cut, read: read.name, eval: id}] = paintAnswer{stated: stated[id], stand: stand, fromFigures: fromFigures[id]}
			}
		}
	}
	rows, err := tx.Query(ctx, `select project_key, repo, generation, ready_through, next_day, evals from eval_figure_cuts_stale`)
	if err != nil {
		t.Fatalf("%s: read the marks: %v", what, err)
	}
	var cut staleCut
	var mark cutMark
	if _, err := pgx.ForEachRow(rows, []any{&cut.project, &cut.repo, &mark.generation, &mark.ready, &mark.next, &mark.evals}, func() error {
		state.marks[cut], mark = mark, cutMark{}
		return nil
	}); err != nil {
		t.Fatalf("%s: read the marks: %v", what, err)
	}
	return state
}

// stateName names the state stated is: the state before the write (before), the fold of the rows
// that stand (stand), both where those agree, or neither.
func stateName(stated, before, stand string) string {
	switch {
	case stated == before && stated == stand:
		return "both"
	case stated == before:
		return "before"
	case stated == stand:
		return "stand"
	}
	return "neither"
}

// expectOneState makes write and a page alone (pageAlone) that publishes it, and checks that every
// first paint of every cut its publishing commit marked is wholly one state in each of four reads
// (TestAPrecommitFoldKeepsEveryFirstPaintInOneState): before the write, inside its publishing
// transaction just before its commit, right after its commit, before the merge of its staging,
// and after that merge. It answers how many cuts the commit marked and how many reads it compared.
func (r *refresherRig) expectOneState(t *testing.T, what string, write func()) (int, int) {
	t.Helper()
	cuts, reads := r.paintCuts(t), oneStateReads()
	entries := r.entriesOf(t, cuts)
	before := r.readPaints(t, what+", before the write", cuts, reads, entries)
	type hooked struct {
		cuts  []staleCut
		state paintState
	}
	var inside, after []hooked
	firstPaintHook = func(marked []staleCut, committed bool) {
		if len(marked) == 0 {
			return
		}
		if committed {
			after = append(after, hooked{cuts: slices.Clone(marked), state: r.readPaints(t, what+", right after the commit", cuts, reads, entries)})
			return
		}
		inside = append(inside, hooked{cuts: slices.Clone(marked), state: r.readPaints(t, what+", inside the write before its commit", cuts, reads, entries)})
	}
	write()
	r.pageAlone(t)
	firstPaintHook = nil
	if len(inside) != 1 || len(after) != 1 || !slices.Equal(inside[0].cuts, after[0].cuts) {
		t.Fatalf("%s: %d publishing transactions marked cuts before their commits and %d after, and the check needs one write's one commit that marks some",
			what, len(inside), len(after))
	}
	if staged := r.count(t, `select count(*) from eval_figure_cuts_stale where painted is not null`); staged != 0 {
		t.Errorf("%s: %d marks still point at a staging once the page has merged it", what, staged)
	}
	merged := r.readPaints(t, what+", after the merge", cuts, reads, entries)
	marked := inside[0].cuts
	for _, cut := range marked {
		if !slices.Contains(cuts, cut) {
			t.Fatalf("%s: the commit marked %s's cut %q, which the reads before it did not read", what, cut.project, cut.repo)
		}
	}
	var failures []string
	fail := func(when string, cut staleCut, read string, states map[string]bool) {
		failures = append(failures, fmt.Sprintf("%s %s's cut %q over %s states %v", when, cut.project, cut.repo, read, slices.Sorted(maps.Keys(states))))
	}
	moved, checked, fromFigures, owed := 0, 0, 0, 0
	for _, cut := range marked {
		mark, held := after[0].state.marks[cut]
		if !held {
			t.Fatalf("%s: right after the commit no mark holds %s's cut %q, which it marked", what, cut.project, cut.repo)
		}
		folded := mark.ready != nil
		computed := !slices.ContainsFunc(entries[cut.project], func(entry Entry) bool {
			return (mark.evals == nil || slices.Contains(mark.evals, entry.Definition.EvalID)) && !entry.Definition.Computed()
		})
		if computed && !folded {
			failures = append(failures, fmt.Sprintf("right after the commit %s's cut %q is marked at %s, its first paint not folded in the commit", cut.project, cut.repo, mark))
		}
		if !folded {
			owed++
		}
		for _, read := range reads {
			inStates, thenStates, lastStates := map[string]bool{}, map[string]bool{}, map[string]bool{}
			for _, entry := range entries[cut.project] {
				id := entry.Definition.EvalID
				key := paintKey{cut: cut, read: read.name, eval: id}
				was, in, then, last := before.answers[key], inside[0].state.answers[key], after[0].state.answers[key], merged.answers[key]
				checked++
				if was.stated != then.stand {
					moved++
				}
				inStates[stateName(in.stated, was.stated, then.stand)] = true
				thenStates[stateName(then.stated, was.stated, then.stand)] = true
				lastStates[stateName(last.stated, was.stated, last.stand)] = true
				if last.stated != then.stated && folded {
					lastStates["other than right after the commit"] = true
				}
				if folded && (mark.evals == nil || slices.Contains(mark.evals, id)) {
					if then.fromFigures && last.fromFigures {
						fromFigures++
					} else {
						failures = append(failures, fmt.Sprintf("after the commit %s's cut %q over %s states %s, which its folded mark names, from the day rows", cut.project, cut.repo, read.name, id))
					}
				}
			}
			if inStates["neither"] || inStates["stand"] {
				fail("inside the write", cut, read.name, inStates)
			}
			if thenStates["neither"] || (thenStates["before"] && (thenStates["stand"] || folded)) {
				fail("right after the commit", cut, read.name, thenStates)
			}
			if lastStates["neither"] || lastStates["other than right after the commit"] || (lastStates["before"] && (lastStates["stand"] || folded)) {
				fail("after the merge", cut, read.name, lastStates)
			}
			t.Logf("%s: %s's cut %q (marked at %s) over %s: inside the write %v, right after its commit %v, after the merge %v",
				what, cut.project, cut.repo, mark, read.name, slices.Sorted(maps.Keys(inStates)), slices.Sorted(maps.Keys(thenStates)), slices.Sorted(maps.Keys(lastStates)))
		}
	}
	if moved == 0 {
		failures = append(failures, "the write moved no value of the marked cuts' first paints, so the reads hold one state whatever the fold does")
	}
	if fromFigures == 0 {
		failures = append(failures, "after the commit no eval a folded mark names is stated from the stored figures, so the check reads no first paint the commit folded")
	}
	t.Logf("%s: the commit marked %d cuts (%d left owed, which name a logged eval): %d evals over %d reads of them checked, %d moved by the write, %d of the evals the folded marks name stated from the stored figures",
		what, len(marked), owed, checked, len(reads), moved, fromFigures)
	if len(failures) > 0 {
		t.Fatalf("%s: %d first paints hold another state than the one the read should:\n\t%s", what, len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	return len(marked), checked
}

// The checks of the rule every staging of first paints a publishing transaction makes keeps between
// its commit and its merge (precommit.go, commitStaging, paintMergeStatements): a read lays a
// staged figure, and the merge writes it, only where the stored figure stands as it was staged
// against (was_*), or none stands for one to make. Each staging below is a register write's
// (markMovedKey), the one staging of first paints that a write that is no pass of the refresher's
// can leave unmerged while another writer moves its cuts' figures.

// mergeCutsRead is the first statement of the merge of a staging's first paints into the stored
// figures (mergeStagedPaint): its read of the cuts whose marks point at the staging.
const mergeCutsRead = `select project_key, repo from eval_figure_cuts_stale where painted = $1 order by`

// stagingCuts is the cuts EVAL's review-latency holds rows of (seedLoggedQuantile), in key order:
// the project's own rows and acme/web's.
func (r *refresherRig) stagingCuts() []staleCut {
	return []staleCut{{project: r.project}, {project: r.project, repo: "acme/web"}}
}

// stagingReads is the first paints of a cut whose figures are built through through that the
// checks of a register write's staging read of each cut (oneStateReads and flipPaintReads), every
// one of them a read of rows its staging holds (paintReached).
func stagingReads(through time.Time) []paintRead {
	return append(oneStateReads(), flipPaintReads(through)...)
}

// registerHeldAtMerge makes a register write of EVAL's review-latency (seedLoggedQuantile) that
// folds its minutes by their largest value, which moves its fold key: its transaction folds the
// first paint of each cut it marks into a staging and points the marks at it (markMovedKey), and
// it merges the staging into the stored figures once it has committed and drained (Store.Register,
// mergeStagedPaint). The write runs on a store whose tracer calls between once, on the test's
// goroutine, at the merge's first statement (beforeStatement at mergeCutsRead): the write has
// committed, its marks point at its staging, and the merge has sent nothing yet, so whatever
// between writes lands between the staging's commit and its merge. It fails the test where
// between was not called or the write answers an error.
func (r *refresherRig) registerHeldAtMerge(t *testing.T, between func()) {
	t.Helper()
	called := false
	traced := r.tracedStore(t, &beforeStatement{marker: mergeCutsRead, do: func() {
		called = true
		between()
	}})
	registered, err := traced.Register(t.Context(), Registration{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
		Series: []SeriesChange{{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Agg: Set(AggMax)}}}})
	if err != nil || !registered.Wrote {
		t.Fatalf("fold review-latency's minutes by their largest value: %+v (%v)", registered, err)
	}
	if !called {
		t.Fatal("the register write merged no staging after its commit, and the check needs a write between its commit and its merge")
	}
}

// expectStagingMarks fails the test unless each of cuts is marked at generation, naming each of
// evalIDs, its first paint owed where owed is set and folded where it is not, and answers how many
// marks of r's project point at a staging (painted) and at how many stagings.
func (r *refresherRig) expectStagingMarks(t *testing.T, what string, cuts []staleCut, evalIDs []string, generation int64, owed bool) (int, int) {
	t.Helper()
	marks := r.staleMarks(t)
	for _, cut := range cuts {
		mark, held := marks[cut]
		if !held || mark.generation != generation || (mark.ready == nil) != owed ||
			slices.ContainsFunc(evalIDs, func(id string) bool { return !slices.Contains(mark.evals, id) }) {
			t.Fatalf("%s: %s's cut %q is marked %t at %s, and the check needs generation %d naming %v, its first paint owed %t",
				what, cut.project, cut.repo, held, mark, generation, evalIDs, owed)
		}
	}
	var painted, stagings int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(painted), count(distinct painted) from eval_figure_cuts_stale where project_key = $1`,
		r.project).Scan(&painted, &stagings); err != nil {
		t.Fatalf("%s: read the stagings the marks point at: %v", what, err)
	}
	return painted, stagings
}

// figuresWritten is each stored row of evalID a transaction wrote, made or deleted between before
// and after (writtenFigures), as after holds it, nil where it deleted it.
func figuresWritten(before, after map[string]figureRow, evalID string) map[string]*figureRow {
	written := map[string]*figureRow{}
	for _, line := range writtenFigures(before, after) {
		if !strings.HasSuffix(line, " "+evalID) {
			continue
		}
		written[line] = nil
		if row, held := after[line]; held {
			written[line] = &row
		}
	}
	return written
}

// movedAnswers is how many answers of evalID now states other than was does.
func movedAnswers(now, was paintStates, evalID string) int {
	moved := 0
	for key, stated := range now.stated {
		if strings.HasSuffix(key, ": "+evalID) && stated != was.stated[key] {
			moved++
		}
	}
	return moved
}

// afterMerge checks a register write's staging once its merge has run (registerHeldAtMerge): no
// mark points at a staging; every read of the first paint of cuts states, bit for bit, what was
// states of it, the read made just before the merge; the merge left each stored row of wrote, a
// write's between the staging's commit and the merge (figuresWritten), as that write left it, the
// newer figure; and every stored row of the first paint of evalID in cuts is the fold of the rows
// that stand (expectPaintTruth). It answers its failures and the read.
func (r *refresherRig) afterMerge(t *testing.T, plain *Store, through time.Time, cuts []staleCut, reads []paintRead, entries map[string][]Entry,
	evalID string, wrote map[string]*figureRow, was paintStates) ([]string, paintStates) {
	t.Helper()
	var failures []string
	if painted := r.count(t, `select count(painted) from eval_figure_cuts_stale where project_key = $1`, r.project); painted != 0 {
		failures = append(failures, fmt.Sprintf("after the merge %d marks still point at a staging", painted))
	}
	merged := snapshotPaints(t, "after the merge", plain, cuts, reads, entries)
	failures = append(failures, paintFailures("after the merge, against the read just before it", merged, &was)...)
	stored := r.storedFigures(t)
	if len(wrote) == 0 {
		failures = append(failures, "the write before the merge wrote no stored figure of "+evalID+", so nothing shows the merge leaves the newer one")
	}
	for _, line := range slices.Sorted(maps.Keys(wrote)) {
		row, held := stored[line]
		switch left := wrote[line]; {
		case left == nil && held:
			failures = append(failures, "the merge made "+line+", which the write before it deleted")
		case left != nil && !held:
			failures = append(failures, "the merge deleted "+line+", which the write before it wrote")
		case left != nil && !row.same(*left):
			failures = append(failures, "the merge wrote over "+line+", which the write before it wrote")
		}
	}
	marked := map[staleCut][]string{}
	for _, cut := range cuts {
		marked[cut] = []string{evalID}
	}
	expectPaintTruth(t, "after the merge", through, marked, stored, r.truthFigures(t))
	return failures, merged
}

// TestAReadingsWriteBeforeAStagingsMergeIsReadAtOnceAndTheMergeLeavesItsFigures (the was_* rule of
// every staging of first paints, and the guarded merge): over EVAL's logged review-latency
// (seedLoggedQuantile), settled, a register write folds its minutes by their largest value, which
// stages the first paint of its two cuts, the project's own and acme/web's, in its transaction and
// points their marks at the staging (registerHeldAtMerge). Between its commit and the merge of the
// staging, a readings write of review-latency within the bound a write folds in its own
// transaction (inlineFoldDaySeries), a reading of yesterday larger than every one before, of the
// project and of acme/web, folds the stored figures of the day it moved in both cuts
// (refoldFigures) and marks neither again. Every read of the first paint of both cuts
// (stagingReads), each in one snapshot as the eval list reads (snapshotPaints), states every eval
// from the stored figures, none from the day rows, bit for bit as the fold of the day rows that
// stand: right after the register write's commit, the staging laid over the stored figures
// (commitStaging); once the readings write has committed, the staging laid only where the stored
// figure stands as it was staged against, so the readings write's figures are read where it wrote
// them; and after the merge, bit for bit as just before it. The merge writes over none of the
// stored figures the readings write wrote (afterMerge), every stored row of the first paint of
// review-latency in both cuts is the fold of the rows that stand, and once the refresher settles
// every stored figure is. It logs the writes, marked cuts and reads it compared, and fails where
// any is none. Red where the overlay and the merge ignore was_*: the read before the merge states
// the staged figures, folded before the readings write, where the readings write wrote, and the
// merge writes them over the readings write's.
func TestAReadingsWriteBeforeAStagingsMergeIsReadAtOnceAndTheMergeLeavesItsFigures(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	evalID, through := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	before := snapshotPaints(t, "before the register write", plain, cuts, reads, r.entriesOf(t, cuts))
	expectPaints(t, "before the register write", before, nil)
	var entries map[string][]Entry
	var staged, written paintStates
	var wrote map[string]*figureRow
	var failures []string
	r.registerHeldAtMerge(t, func() {
		entries = r.entriesOf(t, cuts)
		if painted, stagings := r.expectStagingMarks(t, "right after the register write's commit", cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("right after the register write's commit %d marks point at %d stagings, and the check needs each of its %d cuts' marks at its one staging", painted, stagings, len(cuts))
		}
		staged = snapshotPaints(t, "right after the register write's commit", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("right after the register write's commit", staged, nil)...)
		stored := r.storedFigures(t)
		yesterday := refresherToday.AddDate(0, 0, -1).Add(20 * time.Hour)
		r.write(t, "review-latency", alice,
			row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "later", "value": 500.0, "measured_at": yesterday}),
			row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "later-web", "value": 400.0, "measured_at": yesterday,
				"attributes": map[string]any{"repo": "acme/web"}}))
		if painted, stagings := r.expectStagingMarks(t, "once the readings write committed", cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("once the readings write committed %d marks point at %d stagings, and the check needs the staging unmerged", painted, stagings)
		}
		wrote = figuresWritten(stored, r.storedFigures(t), evalID)
		written = snapshotPaints(t, "once the readings write committed, before the merge", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("once the readings write committed, before the merge", written, nil)...)
	})
	merged, read := r.afterMerge(t, plain, through, cuts, reads, entries, evalID, wrote, written)
	failures = append(failures, merged...)
	registered, readings := movedAnswers(staged, before, evalID), movedAnswers(written, staged, evalID)
	if registered == 0 || readings == 0 {
		failures = append(failures, fmt.Sprintf("the register write moved %d answers of %s's first paints and the readings write %d, and the check needs each to move some",
			registered, evalID, readings))
	}
	t.Logf("compared 2 writes (the register write and the readings write between its commit and its merge), %d cuts the register write marked and %d answers of their first paints; the register write moved %d answers of %s, the readings write %d and %d of its stored rows",
		len(cuts), len(staged.stated)+len(written.stated)+len(read.stated), registered, evalID, readings, len(wrote))
	if len(failures) > 0 {
		t.Fatalf("%d first paints or stored figures of the staging hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	r.settle(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the passes after the merge left the cuts %v marked, want their refolds done", marks)
	}
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// TestARefoldBatchBeforeAStagingsMergeIsReadAtOnceAndTheMergeLeavesItsFigures (the was_* rule of
// every staging of first paints, and the guarded merge with the refresher's refold batch in the
// readings write's place): over EVAL's logged review-latency (seedLoggedQuantile), settled, a
// register write folds its minutes by their largest value, which stages the first paint of its
// two cuts, the project's own and acme/web's, in its transaction and points their marks at the
// staging (registerHeldAtMerge). Between its commit and the merge of the staging, yesterday's row
// of review-latency in the project's own cut moves, as a write of a build that folds no figures
// leaves it (the previous release's during a roll), and a batch of the own cut's refold
// (refoldStaleBatch, three end days from the last, which hold every range over yesterday) folds
// the stored figures of those end days, and of the days before them, from the rows that stand,
// leaving the mark standing and pointing at the staging. Every read of the first paint of both
// cuts (stagingReads), each in one snapshot as the eval list reads (snapshotPaints), states every
// eval from the stored figures, none from the day rows, bit for bit as the fold of the day rows
// that stand: right after the register write's commit; once the batch has committed, the staging
// laid only where the stored figure stands as it was staged against, so the batch's figures are
// read where it wrote them; and after the merge, bit for bit as just before it. The merge writes
// over none of the stored figures the batch wrote (afterMerge), every stored row of the first
// paint of review-latency in both cuts is the fold of the rows that stand, and once the refresher
// settles every stored figure is. It logs the writes, marked cuts and reads it compared, and fails
// where any is none. Red where the overlay and the merge ignore was_*: the read before the merge
// states the staged figures, folded from yesterday's row before it moved, where the batch wrote,
// and the merge writes them over the batch's.
func TestARefoldBatchBeforeAStagingsMergeIsReadAtOnceAndTheMergeLeavesItsFigures(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	r.settle(t)
	evalID, through := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	own := cuts[0]
	var entries map[string][]Entry
	var staged, written paintStates
	var wrote map[string]*figureRow
	var failures []string
	r.registerHeldAtMerge(t, func() {
		entries = r.entriesOf(t, cuts)
		if painted, stagings := r.expectStagingMarks(t, "right after the register write's commit", cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("right after the register write's commit %d marks point at %d stagings, and the check needs each of its %d cuts' marks at its one staging", painted, stagings, len(cuts))
		}
		staged = snapshotPaints(t, "right after the register write's commit", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("right after the register write's commit", staged, nil)...)
		yesterday := refresherToday.AddDate(0, 0, -1)
		tag, err := r.database.Pool.Exec(ctx, `
			update eval_days set n = 1, sum = 99, num = 99, den = 1, max = 99, samples = '{99}', last_value = 99,
				last_at = $2::timestamptz + interval '10 hours', updated_at = now()
			where eval_id = $1 and series = 'minutes' and repo = '' and day = $2`, evalID, yesterday)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move yesterday's row of %s as a build that folds no figures writes it: %d rows (%v), and the check needs the one", evalID, tag.RowsAffected(), err)
		}
		stored := r.storedFigures(t)
		batch, err := r.registry.newRefresh(r.build, r.now, r.batch).refoldStaleBatch(ctx, own, 3, 1)
		if err != nil {
			t.Fatalf("a batch of the refold of %s's own cut: %v", own.project, err)
		}
		if batch.done || batch.painted {
			t.Fatalf("the batch of the refold of %s's own cut left it done %t and folded its first paint %t, and the check needs a batch of end days that leaves its mark", own.project, batch.done, batch.painted)
		}
		if painted, stagings := r.expectStagingMarks(t, "once the refold's batch committed", cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("once the refold's batch committed %d marks point at %d stagings, and the check needs the staging unmerged", painted, stagings)
		}
		if mark := r.staleMarks(t)[own]; mark.next == nil {
			t.Fatalf("the batch of the refold of %s's own cut left its mark at %s, no end day of its refold folded", own.project, mark)
		}
		wrote = figuresWritten(stored, r.storedFigures(t), evalID)
		written = snapshotPaints(t, "once the refold's batch committed, before the merge", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("once the refold's batch committed, before the merge", written, nil)...)
	})
	merged, read := r.afterMerge(t, plain, through, cuts, reads, entries, evalID, wrote, written)
	failures = append(failures, merged...)
	batched := movedAnswers(written, staged, evalID)
	if batched == 0 {
		failures = append(failures, fmt.Sprintf("the row's move and the refold's batch moved %d answers of %s's first paints, and the check needs some moved", batched, evalID))
	}
	t.Logf("compared 3 writes (the register write, the move of yesterday's row and the refold's batch between its commit and its merge), %d cuts the register write marked and %d answers of their first paints; the batch moved %d answers of %s and wrote %d of its stored rows",
		len(cuts), len(staged.stated)+len(written.stated)+len(read.stated), batched, evalID, len(wrote))
	if len(failures) > 0 {
		t.Fatalf("%d first paints or stored figures of the staging hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	r.settle(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the passes after the merge left the cuts %v marked, want their refolds done", marks)
	}
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// pastBoundDays is how many days before today the readings write past its bound of
// TestAReadingsWritePastItsBoundBeforeAStagingsMergeLeavesTheFirstPaintInOneStateUntilItsBatch
// writes a reading on: with backfill's 30 series (writeBackfill), 5,400 day and series pairs, past
// what a write folds in its own transaction (inlineFoldDaySeries), and none before the series'
// first day, so no series' first day moves.
const pastBoundDays = 180

// TestAReadingsWritePastItsBoundBeforeAStagingsMergeLeavesTheFirstPaintInOneStateUntilItsBatch (the
// was_* rule of every staging of first paints): over EVAL's logged review-latency
// (seedLoggedQuantile) and a logged eval backfill of 30 series (writeBackfill), settled, a register
// write folds review-latency's minutes by their largest value, which stages the first paint of its
// two cuts, the project's own and acme/web's, and points their marks at the staging
// (registerHeldAtMerge). Between its commit and the merge of the staging, a readings write of
// backfill past the bound a write folds in its own transaction (inlineFoldDaySeries: a reading of
// its series s00 on each of the pastBoundDays days before today, every other one of acme/web)
// moves day rows of both cuts, whose marks name review-latency, another eval: it folds neither
// cut's first paint and marks both again (foldWrittenPaints), naming both evals at generation 2,
// their first paints owed, the marks still pointing at the staging. Every read of the first paint
// of both cuts (stagingReads), each in one snapshot as the eval list reads (snapshotPaints),
// states every eval from the stored figures, none from the day rows, in one state at each moment:
// right after the register write's commit, the fold of the day rows that stand then (the staging's
// state); once the readings write has committed and until the merge, bit for bit that state, the
// staging laid over the stored figures, though the fold of the rows that stand moved some of
// backfill's answers; after the merge, which points the marks at nothing, the same values, from
// the stored figures, until the refold's first-paint batch of each cut (FoldFirstPaint), held open
// at its commit, commits (foldFirstPaintsHeld); and the fold of the rows that stand once that
// batch has committed, which logs its first_paint change of the cut. Once the refresher settles,
// the stored figures are the fold of the rows that stand. It logs the writes, marked cuts and
// reads it compared, and fails where any is none. Red where a mark made again points at no
// staging (store.StaleCutMerge clearing painted): from the readings write's commit, review-latency
// is read by its definition before the register write.
func TestAReadingsWritePastItsBoundBeforeAStagingsMergeLeavesTheFirstPaintInOneStateUntilItsBatch(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	backfill := r.writeBackfill(t, refresherToday)
	r.settle(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Fatalf("the refresher settled with the cuts %v marked, and the check needs none before the register write", marks)
	}
	latency, through := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	var entries map[string][]Entry
	var staged, between paintStates
	var failures []string
	r.registerHeldAtMerge(t, func() {
		entries = r.entriesOf(t, cuts)
		if painted, stagings := r.expectStagingMarks(t, "right after the register write's commit", cuts, []string{latency}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("right after the register write's commit %d marks point at %d stagings, and the check needs each of its %d cuts' marks at its one staging", painted, stagings, len(cuts))
		}
		staged = snapshotPaints(t, "right after the register write's commit", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("right after the register write's commit", staged, nil)...)
		rows := make([]json.RawMessage, 0, pastBoundDays)
		for back := 1; back <= pastBoundDays; back++ {
			fields := map[string]any{"series": "s00", "row_kind": "run", "row_key": fmt.Sprintf("late-%d", back), "value": float64(back%9) + 0.25,
				"measured_at": refresherToday.AddDate(0, 0, -back).Add(9 * time.Hour)}
			if back%2 == 0 {
				fields["attributes"] = map[string]any{"repo": "acme/web"}
			}
			rows = append(rows, row(t, fields))
		}
		spans := daySpans{backfill: {{first: refresherToday.AddDate(0, 0, -pastBoundDays), last: refresherToday.AddDate(0, 0, -1)}}}
		if size := daySeries(spans, r.entries(t, backfill)[0], through); size <= inlineFoldDaySeries {
			t.Fatalf("the readings write's days and series are %d, and the check needs more than the %d a write folds itself", size, inlineFoldDaySeries)
		}
		r.write(t, "backfill", alice, rows...)
		if painted, stagings := r.expectStagingMarks(t, "once the readings write past its bound committed", cuts, []string{latency, backfill}, 2, true); painted != len(cuts) || stagings != 1 {
			failures = append(failures, fmt.Sprintf("once the readings write past its bound committed %d marks point at %d stagings, and its marks keep the staging", painted, stagings))
		}
		between = snapshotPaints(t, "once the readings write past its bound committed, before the merge", plain, cuts, reads, entries)
		failures = append(failures, paintFailures("once the readings write past its bound committed, before the merge (the staging's state)", between, &staged)...)
	})
	moved := 0
	for key, fold := range between.folded {
		if fold != staged.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		failures = append(failures, "the readings write past its bound moved no answer of a first paint, so the staging's state is told from the rows that stand nowhere")
	}
	if painted := r.count(t, `select count(painted) from eval_figure_cuts_stale where project_key = $1`, r.project); painted != 0 {
		failures = append(failures, fmt.Sprintf("after the merge %d marks still point at a staging", painted))
	}
	r.expectStagingMarks(t, "after the merge", cuts, []string{latency, backfill}, 2, true)
	merged := snapshotPaints(t, "after the merge", plain, cuts, reads, entries)
	failures = append(failures, paintFailures("after the merge, until the first-paint batch (the staging's values from the stored figures)", merged, &staged)...)
	batched, compared := r.foldFirstPaintsHeld(t, plain, cuts, reads, entries, &staged)
	failures = append(failures, batched...)
	compared += len(staged.stated) + len(between.stated) + len(merged.stated)
	t.Logf("compared 2 writes (the register write and the readings write past its bound between its commit and its merge) and %d first-paint batches, %d cuts both marked and %d answers of their first paints; the readings write moved %d answers of the rows that stand",
		len(cuts), len(cuts), compared, moved)
	if len(failures) > 0 {
		t.Fatalf("%d first paints of the cuts the staging and the readings write marked hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	r.settle(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the passes after the first-paint batches left the cuts %v marked, want their refolds done", marks)
	}
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// TestAMoveWhoseFirstPaintsStageNoRowBeginsNoStaging: a publishing write begins its staging of first
// paints, a row of eval_rebuilds, only once a fold has rows to stage (stagingFor), so a write whose
// folds stage nothing writes no row there. Over buildPierAndQuay's history, PIER's move to
// acme/quay is published by a page (pageAlone) that marks its cuts, once with both projects'
// figures folded nowhere, as before their figures walk's first pass, so each cut's first paint is
// left owed, and once with them folded through a day before every row, so each cut's first paint
// folds no row and is recorded as folded, its mark pointing at no staging. Each time eval_rebuilds
// holds the rows it held before the move, and no mark points at a staging. Red where the page's
// folds begin their staging before they fold: each move then writes a staging that holds no row.
func TestAMoveWhoseFirstPaintsStageNoRowBeginsNoStaging(t *testing.T) {
	t.Parallel()
	before := refresherToday.AddDate(0, 0, -400)
	for _, figures := range []struct {
		name   string
		leave  func(t *testing.T, r *refresherRig)
		folded bool
	}{
		{"folded nowhere", func(t *testing.T, r *refresherRig) {
			r.exec(t, "leave the projects' figures built nowhere", `delete from eval_figures_built`)
			r.exec(t, "leave the projects' figures walks unbegun", `delete from eval_days_walks where family = $1`, walkFigures)
		}, false},
		{"folded through a day before every row", func(t *testing.T, r *refresherRig) {
			r.exec(t, "leave the projects' figures built through a day before every row", `update eval_figures_built set through = $1`, before)
			r.exec(t, "leave the projects' figures walks unbegun", `delete from eval_days_walks where family = $1`, walkFigures)
		}, true},
	} {
		t.Run(figures.name, func(t *testing.T) {
			r := newRefresherRig(t)
			buildPierAndQuay(t, r)
			figures.leave(t, r)
			rebuilds := r.count(t, `select count(*) from eval_rebuilds`)
			r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
			r.pageAlone(t)
			var marks, folded, painted int
			if err := r.database.Pool.QueryRow(t.Context(), `select count(*), count(ready_through), count(painted) from eval_figure_cuts_stale`).Scan(&marks, &folded, &painted); err != nil {
				t.Fatalf("read the marks of PIER's move: %v", err)
			}
			if marks == 0 {
				t.Fatal("the page that published PIER's move marked no cut, and the check needs the folds of its marks")
			}
			if began := r.count(t, `select count(*) from eval_rebuilds`) - rebuilds; began != 0 {
				t.Errorf("the page that published PIER's move wrote %d rows of eval_rebuilds, want none: its folds staged no row", began)
			}
			if painted != 0 {
				t.Errorf("%d of the %d marks of PIER's move point at a staging, want none", painted, marks)
			}
			want := 0
			if figures.folded {
				want = marks
			}
			if folded != want {
				t.Errorf("of the %d marks of PIER's move %d record their first paint as folded, want %d", marks, folded, want)
			}
			t.Logf("PIER's move marked %d cuts, %d of them with their first paint folded", marks, folded)
		})
	}
}
