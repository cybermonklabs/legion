package mergebot_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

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
