package mergebot_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A discarded follower's member gets one comment on its Dispatch issue that names the group ahead
// and its run, and says it is not at fault (spec "Red groups and discarded results"). The control:
// while the group ahead runs, the live follower's member is told nothing.
func TestMergeBotTellsTheIssueOfADiscardedFollowersMemberTheGroupAheadAndItsRun(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	wireIssueTeller(t, r)
	r.b.ChainDepths = mergebot.ChainDepths{stagingRepo: 2}
	holdChainRuns(r)
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}
	r.recordGroup(t)
	r.step(t)
	told := mergebot.Member{Number: 3, Head: "head-3"}
	told.Rank.IssueKey = "TEST-1"
	r.group.Members = []mergebot.Member{told, {Number: 4, Head: "head-4"}}
	r.recordGroup(t)
	r.step(t)
	a, b := chainPair(t, r)
	r.step(t)
	if bodies := issueCommentBodies(t, r); len(bodies) != 0 {
		t.Fatalf("a live follower's member was told: %q", bodies)
	}
	// #2's own test fails: A ends leaves, and its follower is discarded.
	run := runOf(t, r, a, 1)
	r.g.jobs[run] = pushRedJobs()
	r.g.failures[run] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.step(t)
	r.step(t)
	if follower := stagingOf(t, r, b.ID); follower.DiscardedAt.IsZero() {
		t.Fatalf("the follower of a red group ahead was kept: %+v", follower)
	}
	bodies := issueCommentBodies(t, r)
	if len(bodies) != 1 {
		t.Fatalf("comments = %q; want exactly one; logs %s", bodies, r.logs.String())
	}
	for _, text := range []string{
		"#3 at head-3 left merge bot staging " + b.ID.String() + " on acme/widgets.",
		"Reason: its group ahead can no longer merge as this staging tested it. This pull request is not at fault and goes into the next group.",
		fmt.Sprintf("Run of the group ahead: https://github.com/acme/widgets/actions/runs/%d", run),
		fmt.Sprintf("Discard: the group ahead, staging %s, ended leaves after run %d.", a.ID, run),
	} {
		if !strings.Contains(bodies[0], text) {
			t.Errorf("comment does not contain %q:\n%s", text, bodies[0])
		}
	}
}
