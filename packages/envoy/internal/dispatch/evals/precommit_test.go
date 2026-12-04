package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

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
// answer, the fold of the day rows otherwise), over the bench's k14 pages' first paints and one
// with a week's compare range: before the write; at the hook inside the write's publishing
// transaction just before its commit (firstPaintHook); right after its commit, before the merge of
// its staging after its drain; and after that merge. Of every eval of every cut the commit marked,
// over every read: the read inside the write states what the read before it stated, every value;
// the reads after the commit, before and after the merge, state the fold of the day rows that
// stand (SeriesValuesOf over DayWindowIn), each eval the cut's mark names from the stored figures,
// whose mark records its first paint as folded already; and the write moved some value, so neither
// check holds of nothing. It logs how many writes, marked cuts and reads it compared, and fails
// where it compared none. Red where the marked cuts' first paints are folded after the publishing
// commit (as at b54ec8d0): the read right after the commit states the figures from before the
// write over rows or a selection that moved.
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

// oneStateReads is the first paints the check reads of each cut: the bench's k14 pages', 84 days to
// today against the 84 before, 28 days and 7 days, and 7 days against the 7 before.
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
