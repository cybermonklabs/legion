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
// fails, as does one that drops the statuses.
func TestSnapshotChecksOfCopiesTheChecksAtTheHead(t *testing.T) {
	t.Parallel()
	pr := mergewindow.PullRequest{Number: 7, Head: "head-new", ChecksHead: "head-old",
		FailedChecks: []string{"lint"}, PassedChecks: []string{"ci-ok", "optional"}, RunningChecks: []string{"slow"},
		SuccessfulChecks: []string{"ci-ok"}, StatusContexts: []string{"deploy/preview"}, SkippedRunIDs: map[string]uint64{"optional": 42}}
	want := mergebot.SnapshotChecks{Head: "head-old", Failed: []string{"lint"}, Running: []string{"slow"},
		Successful: []string{"ci-ok"}, Passed: []string{"ci-ok", "optional"}, Statuses: []string{"deploy/preview"},
		SkippedRunIDs: map[string]uint64{"optional": 42}}
	if got := mergebot.SnapshotChecksOf(pr); !reflect.DeepEqual(got, want) {
		t.Fatalf("SnapshotChecksOf = %+v, want %+v", got, want)
	}
}
