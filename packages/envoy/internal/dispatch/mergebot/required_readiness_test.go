package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A stacked layer is held to the ruleset's checks as a main-based head is: the bot keeps no
// exemption of its own for it.
func TestReadyHoldsAStackedLayerToTheRulesetsChecks(t *testing.T) {
	bottom, top := readyPull(1, 1), readyPull(2, 1)
	bottom.SuccessfulChecks = []string{"ci-ok", "pr-title", "private-names"}
	top.BaseRef = bottom.HeadRef
	top.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	in := botInput([]mergewindow.PullRequest{bottom, top}, 4)
	in.Snapshot.RequiredChecks = []string{"ci-ok", "pr-title", "private-names"}
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Number != 2 || got.LeftOut[0].Check != "private-names" {
		t.Fatalf("stacked head without the ruleset's private-names: %+v", got)
	}
	// The control: the same head with the check passed is a member of the chain.
	in.Snapshot.PullRequests[1].SuccessfulChecks = []string{"ci-ok", "pr-title", "private-names"}
	got = mergebot.Build(in)
	if len(got.Members) != 2 || got.Members[1].Number != 2 || got.Members[1].Lower != 1 {
		t.Fatalf("stacked head with every ruleset check: %+v", got)
	}
}

// The bot requires the ruleset's checks alone, without its own merge-bot check: a ruleset that
// requires no ci-ok and no private-names asks neither of a head.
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

// No repository adds a check of its own: under a ruleset of ci-ok, a head with ci-ok alone is
// ready in cybermonklabs/legion as in any other repository.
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
