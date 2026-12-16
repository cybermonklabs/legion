package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestReadyKeepsTheRepositoryChecksUnderTheCutoverRuleset(t *testing.T) {
	pull := readyPull(1, 1)
	pull.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	pull.PassedChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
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
	in.Snapshot.RequiredChecks = []string{"legion-verdict", "merge-bot"}
	in.Snapshot.PullRequests[0].SuccessfulChecks = []string{"ci-ok", "legion-verdict"}
	got = mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "pr-title" {
		t.Fatalf("a ruleset without pr-title cannot drop it: %+v", got)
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
