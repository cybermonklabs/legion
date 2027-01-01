package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// TestMergeBotStagesPastAStackMergeThatMayStillLand: a staging can end while GitHub may still run
// its stack merge of #2 and #3, on the main that #1's merge made. That call holds no group and no
// staging: the bot records the group of #2, #3 and #4 on that main and starts a staging with #4
// there, as it does with no call pending. The landing of that staging first finds out how the call
// ended.
//
// It fails where a merge call that may still land keeps the other pull requests of its repository
// out of every group or staging.
func TestMergeBotStagesPastAStackMergeThatMayStillLand(t *testing.T) {
	r, g := pendingStack(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	first := r.first(t)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, stagingRepo, first.ID); err != nil {
		t.Fatal(err)
	}
	squash := g.main
	r.readMain(squash, 1)
	requireGroupOn(t, r, squash, []int{2, 3, 4})
	r.step(t)
	if !slices.ContainsFunc(r.all(t), func(s mergebot.Staging) bool {
		return s.ID != first.ID && s.BaseSHA == squash && slices.Contains(stagedNumbers(s), 4)
	}) {
		t.Fatalf("with the stack merge of #2 and #3 pending, the bot started no staging with #4 on %s: stagings=%+v logs=%s", squash, r.all(t), r.logs.String())
	}
	if requestStatus(g, "request-1") != mergebot.StackMergePending {
		t.Fatalf("control: GitHub's stack merge is no longer pending: %s", requestStatus(g, "request-1"))
	}
}
