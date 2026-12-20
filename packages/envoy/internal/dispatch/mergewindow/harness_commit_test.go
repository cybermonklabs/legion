package mergewindow_test

import (
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A commit the harness makes before it has a worktree is on the origin, so the worktree Work makes
// after it holds it; a commit the harness makes once the worktree exists is in that worktree. A
// clone of the origin made after both holds both.
func TestEachHarnessCommitIsOnTheOriginAndInTheWorktreeWhicheverCameFirst(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	before := h.Commit(h.Origin.SHA("main"), "before the worktree", map[string]string{"before.txt": "before\n"})
	work := h.Work()
	requireHolds(t, h.Origin, work, "the worktree Work made after the commit", before)
	after := h.Commit(before, "after the worktree", map[string]string{"after.txt": "after\n"})
	requireHolds(t, h.Origin, work, "the worktree that existed before the commit", after)
	fresh := h.Origin.Clone(t)
	requireHolds(t, h.Origin, fresh, "a clone of the origin made after both commits", before)
	requireHolds(t, h.Origin, fresh, "a clone of the origin made after both commits", after)
}

// requireHolds fails the test where dir, a clone of o's that where names, lacks commit sha.
func requireHolds(t *testing.T, o *mergewindowtest.Origin, dir, where, sha string) {
	t.Helper()
	cmd := exec.Command("git", "cat-file", "-e", sha+"^{commit}")
	cmd.Dir = dir
	cmd.Env = o.Environment()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s lacks commit %s: %v\n%s", where, sha, err, out)
	}
}
