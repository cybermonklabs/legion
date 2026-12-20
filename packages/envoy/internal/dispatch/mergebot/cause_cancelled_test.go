package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A job cancelled while another job of the run failed (fail-fast) never ran its tests: it leaves
// the run explained, but the group never lands on it (Cause.Cancelled). With every failed job
// explained by its file (aTest, which reads a/a.go) and a job cancelled beside it, the one member
// the failure reaches leaves (#3), several the failure reaches split the group, and a failure
// that no member reaches runs the group again rather than landing it. The same files with no job
// cancelled land the group, so the third case is the cancellation's. A verdict that ignores the
// cancellation lands the third case; one that splits every run with a cancelled job fails the
// first and the third; one that runs again wherever no member leaves fails the second.
func TestMergeBotRedGroupACancelledJobForbidsLandingAndLeavesTheOtherVerdicts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		changes   []mergebot.MemberChange
		cancelled bool
		verdict   mergebot.CauseVerdict
		leaving   []int
	}{
		{"one member reaches the failure", []mergebot.MemberChange{change(2, "b/b.go"), change(3, "a/a.go")}, true, mergebot.CauseLeaves, []int{3}},
		{"several members reach the failure", []mergebot.MemberChange{change(2, "a/a.go"), change(3, "a/a.go")}, true, mergebot.CauseSplits, nil},
		{"no member reaches the failure", []mergebot.MemberChange{change(2, "b/b.go"), change(3, "c.go")}, true, mergebot.CauseRunsAgain, nil},
		{"no member reaches the failure and no job was cancelled", []mergebot.MemberChange{change(2, "b/b.go"), change(3, "c.go")}, false, mergebot.CauseLands, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cause := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), row.changes)
			cause.Cancelled = row.cancelled

			verdict, leaving := cause.Verdict()

			if verdict != row.verdict || !slices.Equal(leaving, row.leaving) {
				t.Fatalf("the verdict is %q leaving %v; want %q leaving %v", verdict, leaving, row.verdict, row.leaving)
			}
		})
	}
}
