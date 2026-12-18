package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The next group of a chain takes the ready pull requests no group ahead holds: a group ahead's
// pull request, at any head, is left out as in_group_ahead, after its readiness, so one the window
// holds still reads held and the group that holds it can end on it.
func TestMergeBotStagingNextGroupLeavesOutWhatAGroupAheadHolds(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1), readyPull(4, 1)}
	in := botInput(prs, 2)
	in.Mode = mergebot.ModeStage
	if control := mergebot.Build(in); !slices.Equal(botMembers(control), []int{1, 2}) {
		t.Fatalf("control without a group ahead holds %v, want [1 2]", botMembers(control))
	}
	in.Ahead = map[int]bool{1: true, 2: true}
	in.Snapshot.PullRequests[1].Head, in.Snapshot.PullRequests[1].FactsHead = "moved", "moved"
	in.Snapshot.PullRequests[1].ChecksHead, in.Snapshot.PullRequests[1].Approvals[0].Commit = "moved", "moved"
	in.Evaluation.Admissions[1].Head = "moved"
	got := mergebot.Build(in)
	if !slices.Equal(botMembers(got), []int{3, 4}) || len(got.LeftOut) != 2 ||
		got.LeftOut[0].Number != 1 || got.LeftOut[0].Reason != mergebot.LeftOutInGroupAhead ||
		got.LeftOut[1].Number != 2 || got.LeftOut[1].Reason != mergebot.LeftOutInGroupAhead {
		t.Fatalf("the next group holds %v and leaves out\n%v\nwant [3 4], with #1 and #2 in the group ahead", botMembers(got), leftOutText(got.LeftOut))
	}
	in.Evaluation.Admissions[0].Kind = mergewindow.Held
	held := mergebot.Build(in)
	if i := slices.IndexFunc(held.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == 1 }); len(held.LeftOut) != 2 || i < 0 || held.LeftOut[i].Reason != mergebot.LeftOutHeld {
		t.Fatalf("a held pull request of the group ahead is left out as\n%v\nwant #1 held", leftOutText(held.LeftOut))
	}
}
