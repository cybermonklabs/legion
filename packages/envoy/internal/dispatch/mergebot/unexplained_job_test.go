package mergebot_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestEveryFailedJobMustNameAFailedTarget(t *testing.T) {
	t.Parallel()
	cause := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest), failedTargets(t, true, nil)), []mergebot.MemberChange{change(1, "a/a.go")})
	verdict, named := cause.Verdict()
	if cause.Unknown == "" || verdict != mergebot.CauseSplits || len(named) != 0 || len(cause.Targets) != 1 {
		t.Fatalf("unexplained job became known blame or lost known targets: %+v, %s, %v", cause, verdict, named)
	}
}
