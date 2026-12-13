package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestReadyAsksNoPrivateNamesOfAStackedLayer(t *testing.T) {
	bottom, top := readyPull(1, 1), readyPull(2, 1)
	bottom.SuccessfulChecks = []string{"ci-ok", "pr-title", "private-names"}
	top.BaseRef = bottom.HeadRef
	top.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	in := botInput([]mergewindow.PullRequest{bottom, top}, 4)
	in.Snapshot.RequiredChecks = []string{"ci-ok", "pr-title"}
	got := mergebot.Build(in)
	if len(got.Members) != 2 || got.Members[1].Number != 2 || got.Members[1].Lower != 1 {
		t.Fatalf("stacked head without private-names: %+v", got)
	}
	in.Snapshot.PullRequests[1].SuccessfulChecks = []string{"ci-ok"}
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "pr-title" {
		t.Fatalf("stacked head without pr-title: %+v", got.LeftOut)
	}
	in.Snapshot.PullRequests[1].BaseRef = "main"
	in.Snapshot.PullRequests[1].SuccessfulChecks = []string{"ci-ok", "pr-title"}
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "private-names" {
		t.Fatalf("main head without private-names: %+v", got.LeftOut)
	}
}

func TestReadyKeepsTheRepositoryChecksUnderTheCutoverRuleset(t *testing.T) {
	pull := readyPull(1, 1)
	pull.SuccessfulChecks = []string{"ci-ok", "pr-title", "private-names"}
	pull.PassedChecks = []string{"ci-ok", "pr-title", "private-names", "legion-verdict"}
	in := botInput([]mergewindow.PullRequest{pull}, 4)
	in.Snapshot.RequiredChecks = []string{"pr-title", "legion-verdict", "merge-bot"}
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "legion-verdict" {
		t.Fatalf("missing legion-verdict: %+v", got)
	}
	in.Snapshot.PullRequests[0].SuccessfulChecks = append(in.Snapshot.PullRequests[0].SuccessfulChecks, "legion-verdict")
	got = mergebot.Build(in)
	if len(got.Members) != 1 {
		t.Fatalf("all checks present: %+v", got)
	}
	in.Snapshot.PullRequests[0].SuccessfulChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "private-names" {
		t.Fatalf("cutover cannot drop private-names: %+v", got)
	}
}

func TestReadyAddsNoRepositoryListForAnotherRepository(t *testing.T) {
	pull := readyPull(1, 1)
	pull.SuccessfulChecks = []string{"ci-ok"}
	in := botInput([]mergewindow.PullRequest{pull}, 4)
	in.Snapshot.RequiredChecks = nil
	in.Repo = "example-org/other-repo"
	in.Snapshot.Repo = in.Repo
	got := mergebot.Build(in)
	if len(got.Members) != 1 {
		t.Fatalf("other repository with its required checks: %+v", got.LeftOut)
	}
	in.Snapshot.PullRequests[0].SuccessfulChecks = nil
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutCIOKNotPassed {
		t.Fatalf("other repository without ci-ok: %+v", got.LeftOut)
	}
	in.Snapshot.PullRequests[0].SuccessfulChecks = []string{"ci-ok"}
	in.Repo = "cybermonklabs/legion"
	in.Snapshot.Repo = in.Repo
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "pr-title" {
		t.Fatalf("legion without pr-title: %+v", got.LeftOut)
	}
	in.Repo = "CyberMonkLabs/LEGION"
	in.Snapshot.Repo = in.Repo
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "pr-title" {
		t.Fatalf("mixed-case legion without pr-title: %+v", got.LeftOut)
	}
}

func TestReadyKeepsOtherRepositoryPrivateNamesOnStackedHeads(t *testing.T) {
	pull := readyPull(1, 1)
	pull.BaseRef = "feature/lower"
	pull.SuccessfulChecks = []string{"ci-ok"}
	required := []string{"private-names"}
	for _, failed := range []bool{false, true} {
		if failed {
			pull.FailedChecks = []string{"private-names"}
		}
		got := mergebot.Ready("other/repo", pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, required, "main", mergewindow.ApprovalCheck{})
		if got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "private-names" {
			t.Fatalf("failed=%t: got %+v, want private-names refusal", failed, got)
		}
	}
	pull.FailedChecks = nil
	pull.SuccessfulChecks = append(pull.SuccessfulChecks, "private-names")
	pull.PassedChecks = append(pull.PassedChecks, "private-names")
	if got := mergebot.Ready("other/repo", pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, required, "main", mergewindow.ApprovalCheck{}); !got.Ready {
		t.Fatalf("passing private-names: %+v", got)
	}
}
