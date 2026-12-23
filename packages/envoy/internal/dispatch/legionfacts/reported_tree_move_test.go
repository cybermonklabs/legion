package legionfacts

import (
	"slices"
	"testing"
)

// TestATreeObservationMovesAChildAndRecomputesBothRoots: a pass over a `tree` observation that
// moves a child from one root to another computes both roots' rows again, and leaves each one
// holding what a computation of the whole project answers for it.
//
// Dispatch's parent link and the daemon's `tree` move an issue between trees in the same way:
// the rule that places an issue in a tree reads the `tree` first and the parent link only where
// no daemon reported one (legion.TreeChain). A move therefore states two trees. The tree the
// issue joined is the tree the links now give, and the tree it left is the tree the moved
// issue's stored root_key still records, which is the only record of where the issue was
// (leftTrees).
//
// The root an issue leaves goes on holding the hours it waited while that issue worked
// (legion/metrics/segments.go), so its stored row is wrong from the move on. No pass computes a
// row its feeds did not name, and both roots here are closed, so a pass that stated the new tree
// alone would leave the old root's row wrong until a whole-project pass computed it again.
//
// The history is the rig's, with one `tree` observation written over it. The first pass computes
// the project whole, so every stored row is right before the observation.
func TestATreeObservationMovesAChildAndRecomputesBothRoots(t *testing.T) {
	run := newConsumer(t, 8)

	child, joined := run.fixture.Open[0], run.fixture.Roots[6]
	_, _, parents := issueRows(t, run.history)
	left := parents[child]
	if left != run.fixture.Roots[0] || joined == left {
		t.Fatalf("%s has the parent %q and is reported under %s, want a child of %s reported under a root outside its parent chain",
			child, left, joined, run.fixture.Roots[0])
	}

	run.exec(t, "close the seventh tree's open child", `
		update issues set status = 'done',
			closed_at = (select max(observed_at) from legion_observations where issue_key = issues.key)
		where key = $1
	`, run.fixture.Open[6])

	run.pass(t)
	before := run.rows(t)
	for _, root := range []string{left, joined} {
		if before[root].Issue == "" {
			t.Fatalf("%s has no stored row after the first pass, so this check has nothing to compare", root)
		}
		if before[root].ClosedAt == nil {
			t.Fatalf("%s is open, and this check needs both roots closed", root)
		}
	}
	if before[child].Tree != left {
		t.Fatalf("%s stands under %q before the observation, want %s", child, before[child].Tree, left)
	}

	seedTree(t, run.history, child, joined)

	moves := map[string]bool{child: true}
	stated := statedSet(t, run, []string{child}, moves)
	above := projectLinks(t, run.database.Pool, run.fixture.Project)
	leaving, err := leftTrees(t.Context(), run.database.Pool, run.fixture.Project, []string{child}, moves, above)
	if err != nil {
		t.Fatalf("read the rows of the tree %s leaves: %v", child, err)
	}

	changed := run.pass(t)
	stored := run.rows(t)
	strayed := outside(changed, stated)

	whole, _, err := ComputeProject(t.Context(), run.database.Pool, run.fixture.Project, run.at)
	if err != nil {
		t.Fatalf("compute the project whole: %v", err)
	}
	want := map[string]Row{}
	for _, row := range whole {
		want[row.Issue] = row
	}
	if stored[child].Tree != joined {
		t.Fatalf("%s reports the tree %s and its stored root is %q, so this test never moved it between trees",
			child, joined, stored[child].Tree)
	}
	for _, root := range []string{left, joined} {
		if want[root].Issue == "" {
			t.Fatalf("the project computed whole answered no row for %s, so this check has nothing to compare", root)
		}
		if sameRow(before[root], want[root]) {
			t.Fatalf("%s holds one row before the observation and after it (%s), so this check cannot tell a recomputed row from a stale one",
				root, show(want[root]))
		}
	}

	for _, root := range []struct{ key, moved string }{{left, "left"}, {joined, "joined"}} {
		fresh := want[root.key]
		fresh.UpdatedAt = stored[root.key].UpdatedAt
		if difference := rowDifference(stored[root.key], fresh); difference != "" {
			t.Errorf("%s is the root %s %s, and its stored row is not the row the computation answers for it: %s",
				root.key, child, root.moved, difference)
		}
		if !stored[root.key].UpdatedAt.After(before[root.key].UpdatedAt) {
			t.Errorf("%s is the root %s %s, and its row was rewritten at %s, no later than the row before it, written at %s",
				root.key, child, root.moved, stored[root.key].UpdatedAt.UTC(), before[root.key].UpdatedAt.UTC())
		}
		if !slices.Contains(changed, root.key) {
			t.Errorf("%s is the root %s %s and the pass left its row alone; it changed %v",
				root.key, child, root.moved, changed)
		}
	}
	if !slices.Contains(stated, left) {
		t.Errorf("the set the pass stated is %v, which does not hold the root %s left", stated, left)
	}
	if len(strayed) > 0 {
		t.Errorf("the pass changed %d rows outside the set it stated: %v", len(strayed), strayed)
	}
	t.Logf("%s moved from %s to %s on one `tree` observation, both roots closed: the move stated %d keys (%v), %d of them the rows of the tree it left (%v); the pass changed %d rows (%v), %d of them outside the stated set; the root it left holds %v against the %v a computation of the whole project answers, and the root it joined %v against %v",
		child, left, joined, len(stated), stated, len(leaving), leaving, len(changed), changed, len(strayed),
		stored[left].PhaseHours, want[left].PhaseHours,
		stored[joined].PhaseHours, want[joined].PhaseHours)
}
