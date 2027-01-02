package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// A group of one member, #1 at head-1, fails with an unknown cause, runs once alone on main (spec:
// a group of one unit with an unknown cause), and fails again: #1 departs as failed_alone. The
// next group pass at the same base, with #1 still at head-1, leaves #1 out as left_staging, and the
// staging commit the bot then pushes holds #2 to #4 and not #1: no later staging commit holds #1
// at head-1. The control moves #1's head: the next pass takes #1 again at its new head.
//
// Fails where the bot loses the exclusion of a failed_alone head (the failed_alone arm of
// mergebotstore's excludedHeadsQuery), so it tests #1 at head-1 again after its own failure.
func TestMergeBotAMemberThatLeftAloneDoesNotRetestThatStagingCommit(t *testing.T) {
	t.Parallel()
	r := redGroupRig(t, []mergebot.Member{{Number: 1, Head: "head-1"}}, false, zTest)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	r.step(t)
	requireUnknownStaging(t, r, 1)
	r.g.jobs[200], r.g.failures[200] = r.g.jobs[100], r.g.failures[100]
	r.step(t)
	requireFailedAloneStaging(t, r, 2)
	left := recoveryLeft(t, r)
	if len(left) != 1 || left[0].Number != 1 || left[0].Head != "head-1" || left[0].Reason != mergebot.LeftFailedAlone || left[0].Test != "//z:z_test" {
		t.Fatalf("departures %+v; want #1 to leave at head-1 as failed alone on //z:z_test; logs=%s", left, r.logs.String())
	}
	pushes := sentStagingPushes(r)
	if len(pushes) == 0 || slices.ContainsFunc(pushes, func(p conflicts.StageRequest) bool {
		return !slices.Equal(p.Members, []conflicts.StageMember{{Number: 1, Head: "head-1"}})
	}) {
		t.Fatalf("the staging commits pushed are %+v; want each of #1 alone at head-1", pushes)
	}
	n, base := len(pushes), pushes[len(pushes)-1].Base

	next := recordBotGroup(t, r, mergebot.ModeStage)
	stagingStep(t, r)
	pushes = sentStagingPushes(r)
	if len(pushes) != n+1 || pushes[n].Base != base ||
		!slices.Equal(pushes[n].Members, []conflicts.StageMember{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}) {
		t.Fatalf("after #1 failed alone at %s the staging commits pushed are %+v; want one more at %s of #2 to #4, without #1 at head-1; logs=%s",
			base, pushes, base, r.logs.String())
	}
	if !slices.Equal(botMembers(next), []int{2, 3, 4}) || !slices.ContainsFunc(next.LeftOut, func(l mergebot.LeftOut) bool {
		return l.Number == 1 && l.Head == "head-1" && l.Reason == mergebot.LeftOutLeftStaging
	}) {
		t.Fatalf("at the same base and head the group holds %v and leaves out\n%s\nwant #2 to #4, with #1 left out as left_staging at head-1",
			botMembers(next), leftOutText(next.LeftOut))
	}

	movePullRequestHead(r, 1, "head-1-new")
	again := recordBotGroup(t, r, mergebot.ModeStage)
	stagingStep(t, r)
	pushes = sentStagingPushes(r)
	if len(pushes) != n+2 || pushes[n+1].Base != base || !slices.Contains(pushes[n+1].Members, conflicts.StageMember{Number: 1, Head: "head-1-new"}) {
		t.Fatalf("control: after #1's head moved the staging commits pushed are %+v and the group holds %+v; want one more at %s that holds #1 at head-1-new; logs=%s",
			pushes, again.Members, base, r.logs.String())
	}
}

func sentStagingPushes(r *stagingRig) []conflicts.StageRequest {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	return slices.Clone(r.builder.sent)
}

func movePullRequestHead(r *stagingRig, number int, head string) {
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		if pr.Number != number {
			continue
		}
		pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
		readiness := *pr.GitHubReadiness
		checks := *readiness.HeadChecks
		checks.Commit = head
		readiness.Head, readiness.HeadChecks = head, &checks
		pr.GitHubReadiness = &readiness
	}
	for i := range r.readiness.Evaluation.Admissions {
		if r.readiness.Evaluation.Admissions[i].Number == number {
			r.readiness.Evaluation.Admissions[i].Head = head
		}
	}
}
