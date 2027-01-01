package mergebot_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestReadyHoldsAStackedLayerToTheRulesetsChecks(t *testing.T) {
	bottom := stackBottom(readyPull(1, 1))
	top := stackedOn(readyPull(2, 1), bottom)
	bottom.SuccessfulChecks = []string{"ci-ok", "pr-title", "check-metadata"}
	top.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	bottom.PassedChecks = bottom.SuccessfulChecks
	top.PassedChecks = bottom.PassedChecks
	in := botInput([]mergewindow.PullRequest{bottom, top}, 4)
	in.Snapshot.RequiredChecks = []string{"ci-ok", "pr-title", "check-metadata"}
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Number != 2 || got.LeftOut[0].Check != "check-metadata" {
		t.Fatalf("stacked head without a required check: %+v", got)
	}
	in.Snapshot.PullRequests[1].SuccessfulChecks = []string{"ci-ok", "pr-title", "check-metadata"}
	got = mergebot.Build(in)
	if len(got.Members) != 2 || got.Members[1].Number != 2 || got.Members[1].Lower != 1 {
		t.Fatalf("stacked head with every ruleset check: %+v", got)
	}
}

func TestReadyRequiresTheRulesetsChecksAlone(t *testing.T) {
	pull := readyPull(1, 1)
	pull.SuccessfulChecks = []string{"pr-title"}
	pull.PassedChecks = []string{"pr-title", "legion-verdict"}
	in := botInput([]mergewindow.PullRequest{pull}, 4)
	in.Snapshot.RequiredChecks = []string{"pr-title", "legion-verdict", "merge-bot"}
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "legion-verdict" {
		t.Fatalf("missing legion-verdict: %+v", got)
	}
	in.Snapshot.PullRequests[0].SuccessfulChecks = append(in.Snapshot.PullRequests[0].SuccessfulChecks, "legion-verdict")
	got = mergebot.Build(in)
	if len(got.Members) != 1 {
		t.Fatalf("every ruleset check passed, and no check of the bot's own asked: %+v", got)
	}
}

func TestReadyAddsNoRepositoryList(t *testing.T) {
	for _, repo := range []string{"cybermonklabs/legion", "example-org/other-repo"} {
		t.Run(repo, func(t *testing.T) {
			pull := readyPull(1, 1)
			pull.SuccessfulChecks = []string{"ci-ok"}
			in := botInput([]mergewindow.PullRequest{pull}, 4)
			in.Snapshot.RequiredChecks = []string{"ci-ok"}
			in.Repo, in.Snapshot.Repo = repo, repo
			if got := mergebot.Build(in); len(got.Members) != 1 {
				t.Fatalf("a head with the ruleset's one check: %+v", got.LeftOut)
			}
			in.Snapshot.PullRequests[0].SuccessfulChecks = nil
			if got := mergebot.Build(in); len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutCIOKNotPassed {
				t.Fatalf("a head without ci-ok: %+v", got.LeftOut)
			}
		})
	}
}
