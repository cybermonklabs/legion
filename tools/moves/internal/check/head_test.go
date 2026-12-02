package check_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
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

func TestMergedRangeChecksEachMoveAtItsOwnCommit(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())

	changed := edit(t, x, move+"^{tree}", map[string]string{"README.md": "unrelated edit\n"})
	mixed := commitOn(t, x, changed, x.main)
	bad, err := check.MergedRange(ctx, x.r, mixed, x.main)
	if err != nil || len(bad.Problems) != 1 || !strings.Contains(bad.Problems[0].Error(), "README.md") {
		t.Fatalf("mixed move was not refused for the unrelated edit: %+v, %v", bad, err)
	}

	tip := commitOn(t, x, changed, move)
	good, err := check.MergedRange(ctx, x.r, tip, x.main)
	if err != nil || !slices.Equal(good.Moves, []string{moveID}) || len(good.Problems) != 0 {
		t.Fatalf("the same edit after the move must not count against the map: %+v, %v", good, err)
	}
}
