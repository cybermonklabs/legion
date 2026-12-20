package check_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// Head checks the head of the checkout it is run in: in a jj workspace that is not colocated,
// whose git store's HEAD names no commit of the branch, it reads jj's @- and finds the move there.
func TestHeadReadsTheCheckoutsHead(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	testrepo.Git(t, x.dir, "update-ref", "refs/heads/move", move)
	ws := filepath.Join(t.TempDir(), "ws")
	testrepo.JJ(t, filepath.Dir(ws), "git", "clone", "--no-colocate", x.dir, ws)
	testrepo.JJ(t, ws, "new", move)

	report, err := check.Head(ctx, ws, "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if report.Head != move || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) != 0 {
		t.Fatalf("Head = head %s, moves %v, problems %v; want the workspace's head %s with move %s and no problem", report.Head, report.Moves, report.Problems, move, moveID)
	}
}

// MergedRange checks an empty first-parent range unchanged, then each registry commit against
// its own parent: an unrelated commit before a map is part of the map's base, but one after it is
// not part of that map's write set.
func TestMergedRangeChecksEachMoveAtItsOwnCommit(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)

	empty, err := check.MergedRange(ctx, x.r, x.main, x.main)
	if err != nil || empty.Head != x.main || empty.Base != x.main || len(empty.Moves) != 0 || len(empty.Problems) != 0 {
		t.Fatalf("MergedRange over an empty range = %+v, %v; want the same endpoints and no maps or problems", empty, err)
	}

	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	changed := edit(t, x, move+"^{tree}", map[string]string{"README.md": "unrelated edit\n"})
	mixed := commitOn(t, x, changed, x.main)
	bad, err := check.MergedRange(ctx, x.r, mixed, x.main)
	if err != nil || len(bad.Problems) != 1 || !strings.Contains(bad.Problems[0].Error(), "README.md") {
		t.Fatalf("mixed move was not refused for the unrelated edit: %+v, %v", bad, err)
	}

	beforeMove := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{"README.md": "before the map\n"}), x.main)
	validMove := testrepo.MoveCommit(t, x.r, beforeMove, asksMap())
	tip := commitOn(t, x, edit(t, x, validMove+"^{tree}", map[string]string{"README.md": "after the map\n"}), validMove)
	good, err := check.MergedRange(ctx, x.r, tip, x.main)
	if err != nil || !slices.Equal(good.Moves, []string{moveID}) || len(good.Problems) != 0 {
		t.Fatalf("the map must be checked against its actual parent, not the range base or later tip: %+v, %v", good, err)
	}
}

// readmeMap renames README.md: a move beside asksMap that shares none of its paths.
func readmeMap() manifest.Manifest {
	return manifest.Manifest{
		ID: "20261201130000-readme", Kind: manifest.FileRename,
		Sources: []string{"README.md"}, Destinations: []string{"READ.md"},
		Writes: []string{"README.md", "READ.md"},
	}
}

// mergeTree is the tree git merges a and b to, under the git options config, and fails the test
// where they do not merge clean.
func mergeTree(t *testing.T, x repo, a, b string, config ...string) string {
	t.Helper()
	return testrepo.Git(t, x.dir, append(config, "merge-tree", "--write-tree", a, b)...)
}

// A merge that integrates several pull requests at once (`jj new main A B`) holds each to its own
// moves, as its own run does. Checked against the merge's first parent, pull request B's edit
// would be charged to pull request A's move, and two moves in one merge would have no order. A fix
// commit above the merge is checked as ever. A pull request stacked on another of the merge's
// parents is checked over that parent, not as the two together. A merge of one pull request at a
// time (the merge train's chain) is checked against its first parent as before.
func TestMergedRangeChecksEachPullRequestOfAnIntegrationMerge(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	other := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{"README.md": "another pull request\n"}), x.main)
	integration := commitOn(t, x, mergeTree(t, x, move, other), x.main, move, other)
	fix := commitOn(t, x, edit(t, x, integration+"^{tree}", map[string]string{"FIX.md": "a fix above the merge\n"}), integration)
	readme := testrepo.MoveCommit(t, x.r, x.main, readmeMap())
	twoMoves := commitOn(t, x, mergeTree(t, x, move, readme), x.main, move, readme)
	stacked := commitOn(t, x, edit(t, x, move+"^{tree}", map[string]string{"README.md": "stacked on the move\n"}), move)
	stack := commitOn(t, x, stacked+"^{tree}", x.main, move, stacked)
	first := commitOn(t, x, other+"^{tree}", x.main, other)
	chain := commitOn(t, x, mergeTree(t, x, first, move), first, move)

	for _, tc := range []struct {
		name, head string
		moves      []string
	}{
		{"pull request A's move and pull request B's edit", integration, []string{moveID}},
		{"the same with a fix commit above the merge", fix, []string{moveID}},
		{"two pull requests' moves", twoMoves, []string{moveID, readmeMap().ID}},
		{"a move and a pull request stacked on it", stack, []string{moveID}},
		{"the merge train's chain of pull request B's merge, then pull request A's", chain, []string{moveID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := check.MergedRange(ctx, x.r, tc.head, x.main)
			if err != nil || report.Head != tc.head || report.Base != x.main || !slices.Equal(report.Moves, tc.moves) || len(report.Problems) != 0 {
				t.Fatalf("MergedRange = %+v, %v; want head %s, base %s, moves %v and no problem", report, err, tc.head, x.main, tc.moves)
			}
		})
	}
}

// A pull request the check refuses on its own is refused inside a merge that integrates it with
// another, and for its own change alone: a move with an unrelated edit, and a move made before main
// added a file under its source, which merges onto main with the file in conflict.
func TestMergedRangeRefusesAPullRequestInsideAnIntegrationMerge(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	other := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{"OTHER.md": "another pull request\n"}), x.main)
	mixed := commitOn(t, x, edit(t, x, testrepo.MoveTree(t, x.r, x.main+"^{tree}", asksMap()), map[string]string{"README.md": "edited with the move\n"}), x.main)
	stale := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	newer := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{oldDir + "/new.go": "package asks\n\nfunc New() int { return 2 }\n"}), x.main)
	// An ordinary merge leaves main's new file under the move's source.
	staleMerged := mergeTree(t, x, newer, stale, "-c", "merge.directoryRenames=false")

	for _, tc := range []struct {
		name, base, head string
		says             string
	}{
		{"the move with an unrelated edit alone", x.main, commitOn(t, x, mixed+"^{tree}", x.main, mixed), "README.md"},
		{"the move with an unrelated edit beside another pull request", x.main, commitOn(t, x, mergeTree(t, x, mixed, other), x.main, mixed, other), "README.md"},
		{"the move made before main's new file alone", newer, commitOn(t, x, staleMerged, newer, stale), "new.go"},
		{"the move made before main's new file beside another pull request", newer,
			commitOn(t, x, edit(t, x, staleMerged, map[string]string{"OTHER.md": "another pull request\n"}), newer, stale, other), "new.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := check.MergedRange(ctx, x.r, tc.head, tc.base)
			if err != nil || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) == 0 {
				t.Fatalf("MergedRange = %+v, %v; want move %s refused", report, err, moveID)
			}
			for _, problem := range report.Problems {
				if !strings.Contains(problem.Error(), tc.says) || strings.Contains(problem.Error(), "OTHER.md") {
					t.Errorf("problem %q does not name %s alone: the other pull request's edit is charged to the move", problem, tc.says)
				}
			}
		})
	}
}

// A merge whose other parents are all in the range base's history, a merge of main into the line,
// integrates no pull request: it is held to its first parent as before, so a move it makes passes
// and an edit it makes beside that move is refused.
func TestMergedRangeHoldsAMergeOfMainToItsFirstParent(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	older := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{"OLDER.md": "older\n"}), x.main)
	base := commitOn(t, x, edit(t, x, older+"^{tree}", map[string]string{"BASE.md": "base\n"}), older)
	moved := testrepo.MoveTree(t, x.r, base+"^{tree}", asksMap())

	clean, err := check.MergedRange(ctx, x.r, commitOn(t, x, moved, base, x.main, older), base)
	if err != nil || !slices.Equal(clean.Moves, []string{moveID}) || len(clean.Problems) != 0 {
		t.Fatalf("MergedRange over a merge of main that makes the move = %+v, %v; want move %s and no problem", clean, err, moveID)
	}
	mixed, err := check.MergedRange(ctx, x.r, commitOn(t, x, edit(t, x, moved, map[string]string{"README.md": "edited in the merge\n"}), base, x.main, older), base)
	if err != nil || !slices.Equal(mixed.Moves, []string{moveID}) || len(mixed.Problems) != 1 || !strings.Contains(mixed.Problems[0].Error(), "README.md") {
		t.Fatalf("MergedRange over a merge of main that edits beside the move = %+v, %v; want move %s and one problem naming README.md", mixed, err, moveID)
	}
}

// MergedRange accepts a reference only on the tested head's first-parent line: an ordinary merge
// makes a side commit an ancestor too, but it is not a valid start for the committed registry
// sequence even where that line holds a nonempty registry.
func TestMergedRangeRefusesBaseOutsideFirstParentLine(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	side := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{"README.md": "side\n"}), x.main)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	head := commitOn(t, x, move+"^{tree}", move, side)

	if first := testrepo.Git(t, x.dir, "rev-parse", head+"^1"); first != move {
		t.Fatalf("merge first parent is %s, want the registry move %s", first, move)
	}
	if paths := strings.Join(testrepo.Paths(t, x.dir, head), "\n"); !strings.Contains(paths, manifest.RegistryDir+"/") {
		t.Fatalf("merge fixture has no registry path:\n%s", paths)
	}
	report, err := check.MergedRange(ctx, x.r, head, side)
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
		t.Fatalf("MergedRange over a second-parent base = %T %v, want base-not-first-parent refusal", err, err)
	}
	if report.Head != head || report.Base != side || !strings.Contains(refusal.Next, "first-parent") {
		t.Fatalf("first-parent refusal lost its endpoints or guidance: report %+v, next %q", report, refusal.Next)
	}
}

// The first-parent walk can end at a real root without reaching the base.
// A shallow boundary, unlike that root, needs more history.
func TestMergedRangeDistinguishesWrongFirstParentFromShallowBoundary(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()

	t.Run("first-parent root before reaching the base", func(t *testing.T) {
		x := newRepo(t)
		otherRoot := commitOn(t, x, x.main+"^{tree}")
		head := commitOn(t, x, x.main+"^{tree}", x.main, otherRoot)
		if got := testrepo.Git(t, x.dir, "rev-parse", "--is-shallow-repository"); got != "false" {
			t.Fatalf("fixture history is shallow: %s", got)
		}

		report, err := check.MergedRange(ctx, x.r, head, otherRoot)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
			t.Fatalf("MergedRange with a complete root outside the first-parent line = %T %v, want base-not-first-parent", err, err)
		}
		if report.Head != head || report.Base != otherRoot || !strings.Contains(refusal.Next, "first-parent") {
			t.Fatalf("complete-history refusal lost the range or recovery: report %+v, next %q", report, refusal.Next)
		}
	})

	t.Run("complete root with an unrelated shallow boundary", func(t *testing.T) {
		x := newRepo(t)
		otherRoot := commitOn(t, x, x.main+"^{tree}")
		head := commitOn(t, x, x.main+"^{tree}", x.main, otherRoot)
		unrelated := commitOn(t, x, x.main+"^{tree}", otherRoot)
		shallow := testrepo.Git(t, x.dir, "rev-parse", "--git-path", "shallow")
		if !filepath.IsAbs(shallow) {
			shallow = filepath.Join(x.dir, shallow)
		}
		if err := os.WriteFile(shallow, []byte(unrelated+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := check.MergedRange(ctx, x.r, head, otherRoot)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
			t.Fatalf("MergedRange with an unrelated shallow boundary = %T %v, want base-not-first-parent", err, err)
		}
	})

	t.Run("shallow first-parent boundary", func(t *testing.T) {
		x := newRepo(t)
		first := commitOn(t, x, x.main+"^{tree}", x.main)
		head := commitOn(t, x, first+"^{tree}", first, x.main)
		shallow := testrepo.Git(t, x.dir, "rev-parse", "--git-path", "shallow")
		if !filepath.IsAbs(shallow) {
			shallow = filepath.Join(x.dir, shallow)
		}
		if err := os.WriteFile(shallow, []byte(first+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := testrepo.Git(t, x.dir, "rev-parse", "--is-shallow-repository"); got != "true" {
			t.Fatalf("fixture history is not shallow: %s", got)
		}
		if ancestor, err := x.r.IsAncestor(ctx, x.main, head); err != nil || !ancestor {
			t.Fatalf("the base must remain an ancestor through the second parent: %t, %v", ancestor, err)
		}

		_, err := check.MergedRange(ctx, x.r, head, x.main)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "incomplete-history" {
			t.Fatalf("MergedRange with a shallow first-parent boundary = %T %v, want incomplete-history refusal", err, err)
		}
	})
}
