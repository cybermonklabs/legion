package mergebot_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The bot hands the gate a pull request's checks as the window's snapshot holds them at
// ChecksHead: the failed, running and strictly successful names the gate answers a check CI proves
// from, and the contexts of the commit statuses there, which the gate reads to fail closed on a
// name a status shares; the window's passed list is no evidence of the gate's. The pull request's
// head moved past ChecksHead here, so a copy that names the head row's head as the evidence's head
// fails, as does one that drops the statuses. A running name whose run completed with no
// conclusion yet is Unconcluded, not Running, and a failed name with a run still running beside it
// is Running too.
func TestSnapshotChecksOfCopiesTheChecksAtTheHead(t *testing.T) {
	t.Parallel()
	pr := mergewindow.PullRequest{Number: 7, Head: "head-new", ChecksHead: "head-old",
		FailedChecks: []string{"lint"}, PassedChecks: []string{"ci-ok", "optional"}, RunningChecks: []string{"slow", "stalled"},
		SuccessfulChecks: []string{"ci-ok"}, Statuses: []mergewindow.CommitStatus{{Context: "deploy/preview", State: "success"}},
		CheckRuns: []mergewindow.CheckRun{{Name: "lint", App: 2, Running: true}, {Name: "lint", App: 1, Conclusion: "failure", Failed: true},
			{Name: "stalled", App: 1, Conclusion: "pending"}}}
	want := mergebot.SnapshotChecks{Head: "head-old", Failed: []string{"lint"}, Running: []string{"slow", "lint"},
		Successful: []string{"ci-ok"}, Unconcluded: []string{"stalled"}, Statuses: []string{"deploy/preview"}}
	if got := mergebot.SnapshotChecksOf(pr); !reflect.DeepEqual(got, want) {
		t.Fatalf("SnapshotChecksOf = %+v, want %+v", got, want)
	}
}
