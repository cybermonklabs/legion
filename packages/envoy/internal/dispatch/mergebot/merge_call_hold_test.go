package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestMergeBotStartsNoLandWhileItsStackMergeMayStillLand: a staging can end while GitHub may still
// run its stack merge of #2 and #3 on the main that #1's merge made. While the request is pending,
// the bot starts no land staging: not the group of #2, #3 and #4, and not #4 alone, which the
// stack's merge would leave tested on a main it replaced. The bot says why it waits. The wait ends
// when GitHub settles the request: where the stack merged, the bot waits for the window to read the
// new main and stages #4 there; where it failed, it stages #4 on the main that #1's merge made.
//
// It fails where the bot starts a land staging while a merge call of its own may still move main,
// or where it still waits after GitHub settled the call.
func TestMergeBotStartsNoLandWhileItsStackMergeMayStillLand(t *testing.T) {
	for _, merges := range []bool{true, false} {
		name := "the stack fails"
		if merges {
			name = "the stack merges"
		}
		t.Run(name, func(t *testing.T) {
			r, g := pendingStack(t)
			first := r.first(t)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, stagingRepo, first.ID); err != nil {
				t.Fatal(err)
			}
			squash := g.main
			r.readMain(squash, 1)
			requireGroupOn(t, r, squash, []int{2, 3, 4})
			r.step(t)
			requireNoStagingAfter(t, r, first, "the group of #2, #3 and #4")
			e := &r.readiness.Evaluation
			e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 || a.Number == 3 })
			requireGroupOn(t, r, squash, []int{4})
			r.step(t)
			requireNoStagingAfter(t, r, first, "#4 alone")
			if !strings.Contains(r.logs.String(), "a merge call of the bot may still move main") {
				t.Fatalf("the bot did not say why it starts nothing: logs=%s", r.logs.String())
			}
			g.mu.Lock()
			if !merges {
				g.checks["head-3"] = "failure"
			}
			g.pending = 0
			g.mu.Unlock()
			if !merges {
				for i := 0; i < 4 && len(stagingsAfter(t, r, first)) == 0; i++ {
					r.step(t)
				}
				requireStagedOn(t, r, first, squash, []int{4})
				return
			}
			for range 3 {
				r.step(t)
			}
			if requestStatus(g, "request-1") != mergebot.StackMergeMerged || g.main == squash {
				t.Fatalf("setup: GitHub did not run the stack merge: status %s, main %s", requestStatus(g, "request-1"), g.main)
			}
			requireNoStagingAfter(t, r, first, "#4 alone on the main the stack replaced")
			r.readMain(g.main, 1, 2, 3)
			requireGroupOn(t, r, g.main, []int{4})
			r.step(t)
			requireStagedOn(t, r, first, g.main, []int{4})
		})
	}
}

func stagingsAfter(t *testing.T, r *stagingRig, first mergebot.Staging) []mergebot.Staging {
	t.Helper()
	return slices.DeleteFunc(r.all(t), func(s mergebot.Staging) bool { return s.ID == first.ID })
}

func requireNoStagingAfter(t *testing.T, r *stagingRig, first mergebot.Staging, judged string) {
	t.Helper()
	if later := stagingsAfter(t, r, first); len(later) > 0 {
		t.Fatalf("with %s judged, the bot started a staging of %v on %s; logs=%s", judged, stagedNumbers(later[0]), later[0].BaseSHA, r.logs.String())
	}
}
