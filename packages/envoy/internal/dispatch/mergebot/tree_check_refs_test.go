package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// failingRefDeletes is the staging worker with its branch deletes down.
type failingRefDeletes struct{ *treeWrites }

func (failingRefDeletes) DeleteStagingRefs(context.Context, conflicts.DeleteRefsRequest) error {
	return errors.New("staging worker unavailable")
}

// A tree check posts its result even while the staging worker cannot delete its CI branches: the
// delete is best effort after the post, so a worker outage holds back no merge group's result.
func TestMergeBotGroupCheckPostsItsResultWhileTheWorkerCannotDeleteItsBranches(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "other", "lands")
	h.bot.Builder = failingRefDeletes{h.w}
	h.group(treeQueue())
	h.step()
	if c := h.row(); c.State != mergebot.TreeDone || len(h.w.completions) != 1 || h.w.completions[0] != "success" {
		t.Fatalf("a branch-delete failure held back the result: row=%+v completions=%v", c, h.w.completions)
	}
}

// A check whose merge group went away mid-CI deletes the branches its CI pushes made when it stops
// reconciling.
func TestMergeBotGroupCheckDeletesItsBranchesWhenItsGroupGoesAway(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.staging(treeMembers(), "other", "lands")
	h.group(treeQueue())
	h.step()
	c := h.row()
	if c.State != mergebot.TreeCISending || len(h.w.pushes) != 1 {
		t.Fatalf("the untested tree was not pushed: row=%+v pushes=%v", c, h.w.pushes)
	}
	// GitHub's queue destroys the merge group mid-CI.
	h.exec(`update merge_window_merge_groups set destroyed_at=now() where repo=$1 and head_sha=$2`, treeRepo, groupCommit)
	for range 3 {
		h.step()
	}
	if !slices.Contains(h.w.deleted, h.w.pushes[0]) {
		t.Fatalf("the gone group's CI branch %s was not deleted: deleted=%v row=%+v", h.w.pushes[0], h.w.deleted, h.row())
	}
}
