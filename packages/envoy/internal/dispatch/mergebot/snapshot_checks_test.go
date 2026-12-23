package mergebot_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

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
