package vcs

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

// threeWay builds a git history from base: upstream changes it as U, branch as H, and returns the
// store and the carry's one merge of H onto U over the base, U first, as an adapter receives it.
func threeWay(t *testing.T, base map[string]string, upstream, branch func(dir string)) (*gitx.Repo, Merge) {
	t.Helper()
	ctx := context.Background()
	dir := testrepo.Init(t, base)
	b := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream(dir)
	u := testrepo.Commit(t, dir, nil, nil, "upstream")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", b)
	branch(dir)
	h := testrepo.Commit(t, dir, nil, nil, "branch")
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.MergeTree(ctx, b, u, h)
	if err != nil {
		t.Fatal(err)
	}
	if result.Clean {
		t.Fatal("the history merges clean, so it gives no conflict")
	}
	return r, Merge{Tree: result.Tree, Head: h, Upstream: u, Target: "main", Stages: result.Stages}
}

// at is the object tree holds at p, or "" where it holds none.
func at(t *testing.T, r *gitx.Repo, tree, p string) string {
	t.Helper()
	oid, err := r.Line(context.Background(), "rev-parse", "--verify", "-q", tree+":"+p)
	if err != nil {
		return ""
	}
	return oid
}

// stageOID is the object m.Stages holds for p at stage, or "" where it holds none.
func stageOID(m Merge, p string, stage int) string {
	i := slices.IndexFunc(m.Stages, func(s gitx.Stage) bool { return s.Path == p && s.Number == stage })
	if i < 0 {
		return ""
	}
	return m.Stages[i].OID
}

// write returns a step of threeWay that writes files.
func write(t *testing.T, files map[string]string) func(string) {
	return func(dir string) { testrepo.Write(t, dir, files) }
}

// Each conflicted path is at merge-tree's version of each side, the base at stage 1, the branch
// at stage 3 and the target at stage 2; every other path is as m.Tree holds it.
func TestConflictTreesThreeStages(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	r, m := threeWay(t, map[string]string{"f.txt": "l1\nl2\nl3\n", "g.txt": "g\n"},
		write(t, map[string]string{"f.txt": "l1\nU\nl3\n", "u.txt": "u\n"}),
		write(t, map[string]string{"f.txt": "l1\nH\nl3\n", "h.txt": "h\n"}))
	base, branch, target, err := conflictTrees(ctx, r, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []struct {
		name, tree string
		stage      int
	}{{"base", base, mergeTreeBaseStage}, {"branch", branch, mergeTreeBranchStage}, {"target", target, mergeTreeTargetStage}} {
		if got, want := at(t, r, side.tree, "f.txt"), stageOID(m, "f.txt", side.stage); got == "" || got != want {
			t.Fatalf("the %s tree holds f.txt at %q, want merge-tree's stage %d, %q", side.name, got, side.stage, want)
		}
		for _, p := range []string{"g.txt", "u.txt", "h.txt"} {
			if got, want := at(t, r, side.tree, p), at(t, r, m.Tree, p); got != want {
				t.Fatalf("the %s tree holds %s at %q, want m.Tree's %q", side.name, p, got, want)
			}
		}
	}
}

// A forced path's base is a sentinel blob, differing from both sides, also where a side holds the
// first sentinel's very bytes; the sides stay as merge-tree reported them.
func TestConflictTreesSentinelBase(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	first := "legion-carry: no common base for f.txt (0)\n"
	r, m := threeWay(t, map[string]string{"f.txt": "l1\nl2\nl3\n"},
		write(t, map[string]string{"f.txt": "l1\nU\nl3\n"}),
		write(t, map[string]string{"f.txt": first}))
	base, branch, target, err := conflictTrees(ctx, r, m, []string{"f.txt"})
	if err != nil {
		t.Fatal(err)
	}
	sentinel := at(t, r, base, "f.txt")
	if sentinel == "" || sentinel == stageOID(m, "f.txt", mergeTreeBranchStage) || sentinel == stageOID(m, "f.txt", mergeTreeTargetStage) {
		t.Fatalf("the forced base holds f.txt at %q, which is no sentinel apart from both sides", sentinel)
	}
	if content, err := r.Blob(ctx, sentinel); err != nil || string(content) != "legion-carry: no common base for f.txt (1)\n" {
		t.Fatalf("the sentinel is %q, %v; want the second sentinel, since the branch holds the first's bytes", content, err)
	}
	if at(t, r, branch, "f.txt") != stageOID(m, "f.txt", mergeTreeBranchStage) || at(t, r, target, "f.txt") != stageOID(m, "f.txt", mergeTreeTargetStage) {
		t.Fatal("forcing the base changed a side's tree")
	}
}

// A one-stage entry: the target renames old/ to new/ and the branch adds old/c.txt, which
// merge-tree reports at new/c.txt with the branch's version alone. Only the branch tree holds it,
// and a forced base holds a sentinel there.
func TestConflictTreesOneStageEntry(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	r, m := threeWay(t, map[string]string{"old/a.txt": "a\n", "old/b.txt": "b\n"},
		func(dir string) { testrepo.Git(t, dir, "mv", "old", "new") },
		write(t, map[string]string{"old/c.txt": "c by the branch\n"}))
	if len(m.Stages) != 1 || m.Stages[0].Path != "new/c.txt" || m.Stages[0].Number != mergeTreeBranchStage {
		t.Fatalf("merge-tree did not report new/c.txt at stage 3 alone, so this case shows nothing: %+v", m.Stages)
	}
	base, branch, target, err := conflictTrees(ctx, r, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if at(t, r, base, "new/c.txt") != "" || at(t, r, target, "new/c.txt") != "" || at(t, r, branch, "new/c.txt") != stageOID(m, "new/c.txt", mergeTreeBranchStage) {
		t.Fatalf("new/c.txt is %q, %q, %q in the base, branch and target trees; want only the branch's version, in the branch tree",
			at(t, r, base, "new/c.txt"), at(t, r, branch, "new/c.txt"), at(t, r, target, "new/c.txt"))
	}
	forced, _, _, err := conflictTrees(ctx, r, m, []string{"new/c.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if s := at(t, r, forced, "new/c.txt"); s == "" || s == stageOID(m, "new/c.txt", mergeTreeBranchStage) {
		t.Fatalf("the forced base holds new/c.txt at %q, want a sentinel apart from the branch's version", s)
	}
}

// A three-stage conflict where the branch empties the file: the branch tree holds the empty
// blob, and a forced base's sentinel differs from it.
func TestConflictTreesEmptySide(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	r, m := threeWay(t, map[string]string{"f.txt": "l1\nl2\nl3\n"},
		write(t, map[string]string{"f.txt": "l1\nU\nl3\n"}),
		write(t, map[string]string{"f.txt": ""}))
	empty, err := r.HashBlob(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stageOID(m, "f.txt", mergeTreeBranchStage) != empty {
		t.Fatalf("merge-tree's branch stage of f.txt is not the empty blob, so this case shows nothing: %+v", m.Stages)
	}
	base, branch, _, err := conflictTrees(ctx, r, m, []string{"f.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if at(t, r, branch, "f.txt") != empty {
		t.Fatalf("the branch tree holds f.txt at %q, want the empty blob %s", at(t, r, branch, "f.txt"), empty)
	}
	if s := at(t, r, base, "f.txt"); s == "" || s == empty || s == stageOID(m, "f.txt", mergeTreeTargetStage) {
		t.Fatalf("the forced base holds f.txt at %q, want a sentinel apart from the empty branch side and the target", s)
	}
}
