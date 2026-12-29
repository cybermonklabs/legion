package mergebotgithub_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestUnreadableArtifactReturnsAReadFailureInsteadOfFinalUnknown(t *testing.T) {
	t.Parallel()
	reads, gh := newReads(t)
	good := gh.zipped
	gh.zipped = []byte("not a zip file")
	run := mergebot.GroupRun{ID: 31, Attempt: 1, Completed: true, Conclusion: "failure"}
	if failures, err := reads.FailedTargets(t.Context(), repo, run); err == nil {
		t.Fatalf("unreadable artifact became a final unexplained job: %+v", failures)
	}
	gh.zipped = good
	failures, err := reads.FailedTargets(t.Context(), repo, run)
	if err != nil || len(failures.Jobs) != 1 || !reflect.DeepEqual(failures.Jobs[0].Evidence.File, &mergebot.FailedTargetsFile{Version: 1}) {
		t.Fatalf("restored artifact did not read: %+v, %v", failures, err)
	}
}

func TestMalformedLegacyFailureArtifactIsUnknownNotAReadError(t *testing.T) {
	t.Parallel()
	reads, gh := newReads(t)
	gh.zipped = stagingZip(t, mergebot.FailedTargetsName, []byte("{"))
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 31, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil {
		t.Fatalf("a downloaded malformed artifact caused a read error: %v", err)
	}
	cause := mergebot.FindCause(failures.Jobs, nil)
	if verdict, named := cause.Verdict(); verdict != mergebot.CauseSplits || len(named) != 0 || !strings.Contains(cause.Unknown, "unexpected end of JSON input") {
		t.Fatalf("malformed artifact cause = %+v, %s, %v; want an unknown split from a JSON decode error", cause, verdict, named)
	}
}
