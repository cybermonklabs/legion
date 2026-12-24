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
