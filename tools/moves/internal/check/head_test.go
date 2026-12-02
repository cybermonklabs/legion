package check_test

import (
	"context"
	"errors"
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
