package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestEveryFailedJobMustNameAFailedTarget(t *testing.T) {
	t.Parallel()
	cause := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest), failedTargets(t, true, nil)), []mergebot.MemberChange{change(1, "a/a.go")})
	verdict, named := cause.Verdict()
	if cause.Unknown == "" || verdict != mergebot.CauseLeaves || !slices.Equal(named, []int{1}) || len(cause.Targets) != 1 {
		t.Fatalf("unexplained job hid its gap, blocked the proven member or lost known targets: %+v, %s, %v", cause, verdict, named)
	}
}
