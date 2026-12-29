package check_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/check"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

func TestHeadReadsTheCheckoutsHead(t *testing.T) {
	testrepo.RequireJJ(t)
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	x := newRepo(t)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	testrepo.Git(t, x.dir, "update-ref", "refs/heads/move", move)
	ws := filepath.Join(t.TempDir(), "ws")
	testrepo.JJ(t, filepath.Dir(ws), "git", "clone", "--no-colocate", x.dir, ws)
	testrepo.JJ(t, ws, "new", move)
	gitDir := testrepo.JJ(t, ws, "git", "root")
	testrepo.Git(t, ws, "--git-dir="+gitDir, "fetch", "-q", x.dir, "refs/heads/main:refs/remotes/origin/main")

	report, err := check.Head(ctx, ws, "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if report.Head != move || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) != 0 {
		t.Fatalf("Head = head %s, moves %v, problems %v; want the workspace's head %s with move %s and no problem", report.Head, report.Moves, report.Problems, move, moveID)
	}
}

func TestHeadRefusesAPatchesBaseOffMain(t *testing.T) {
	ctx := testrepo.Context(context.Background())
	x := newRepo(t)
	registry := manifest.RegistryDir + "/" + moveID
	mapFile := func(m manifest.Manifest) string {
		t.Helper()
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	kindOnly := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{registry + "/manifest.json": mapFile(asksMap())}), x.main)
	kindTree := testrepo.MoveTree(t, x.r, kindOnly+"^{tree}", asksMap())
	patched := edit(t, x, kindTree, map[string]string{"api/api.go": strings.Replace(testrepo.Show(t, x.dir, kindTree, "api/api.go")+"\n", "var N", "// Patched.\nvar N", 1)})
	diff := testrepo.Git(t, x.dir, "diff", "--full-index", "--no-ext-diff", kindTree, patched, "--", "api/api.go") + "\n"

	for _, tc := range []struct {
		name, patchesBase string
		refused           bool
	}{
		{"a commit of main", x.main, false},
		{"the commit of the branch's kind-only map", kindOnly, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := asksMap()
			m.Patches, m.PatchesBase = []string{"diffs/api.diff"}, tc.patchesBase
			mapAlone := commitOn(t, x, edit(t, x, kindOnly+"^{tree}", map[string]string{registry + "/manifest.json": mapFile(m), registry + "/diffs/api.diff": diff}), kindOnly)
			m.Registry = testrepo.Git(t, x.dir, "rev-parse", mapAlone+":"+registry)
			head := testrepo.MoveCommit(t, x.r, mapAlone, m)
			testrepo.Git(t, x.dir, "checkout", "-q", "--detach", head)

			report, err := check.Head(ctx, x.dir, x.main)
			if !tc.refused {
				if err != nil || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) != 0 {
					t.Fatalf("Head = %+v, %v; want %s checked with no problem", report, err, moveID)
				}
				return
			}
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(refusal.Reason, "patches_base "+kindOnly+" is not a commit of main") {
				t.Fatalf("Head = %+v, %v; want a bad-move-map refusal saying patches_base %s is not a commit of main", report, err, kindOnly)
			}
		})
	}
}

func TestMergedRangeChecksEachMoveAtItsOwnCommit(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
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

func TestMergedRangeRefusesBaseOutsideFirstParentLine(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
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

func TestMergedRangeDistinguishesWrongFirstParentFromShallowBoundary(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("first-parent root before reaching the base", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
