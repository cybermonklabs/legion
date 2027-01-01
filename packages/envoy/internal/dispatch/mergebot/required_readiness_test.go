package mergebot_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestReadyHoldsAStackedLayerToTheRulesetsChecks(t *testing.T) {
	bottom := stackBottom(readyPull(1, 1))
	top := stackedOn(readyPull(2, 1), bottom)
	for _, p := range []*mergewindow.PullRequest{&bottom, &top} {
		p.GitHubReadiness.Rules.Required = []string{"ci-ok", "pr-title", "check-metadata"}
	}
	control := *observedCheck(&top, "check-metadata")
	removeObservedCheck(&top, "check-metadata")
	in := botInput([]mergewindow.PullRequest{bottom, top}, 4)
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Number != 2 || got.LeftOut[0].Check != "check-metadata" {
		t.Fatalf("stacked head without a required check: %+v", got)
	}
	top.GitHubReadiness.HeadChecks.Contexts = append(top.GitHubReadiness.HeadChecks.Contexts, control)
	got = mergebot.Build(in)
	if len(got.Members) != 2 || got.Members[1].Number != 2 || got.Members[1].Lower != 1 {
		t.Fatalf("stacked head with every ruleset check: %+v", got)
	}
}

func TestReadyRequiresTheRulesetsChecksAlone(t *testing.T) {
	pull := readyPull(1, 1)
	o := pull.GitHubReadiness
	o.Rules.Required = []string{"pr-title", "legion-verdict", checknames.MergeBotCheck}
	o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp}
	control := *observedCheck(&pull, "legion-verdict")
	removeObservedCheck(&pull, "legion-verdict")
	in := botInput([]mergewindow.PullRequest{pull}, 4)
	got := mergebot.Build(in)
	if len(got.LeftOut) != 1 || got.LeftOut[0].Check != "legion-verdict" {
		t.Fatalf("missing legion-verdict: %+v", got)
	}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, control)
	got = mergebot.Build(in)
	if len(got.Members) != 1 {
		t.Fatalf("every ruleset check passed, and no check of the bot's own asked: %+v", got)
	}
}

func TestReadyAddsNoRepositoryList(t *testing.T) {
	for _, repo := range []string{"cybermonklabs/legion", "example-org/other-repo"} {
		t.Run(repo, func(t *testing.T) {
			pull := readyPull(1, 1)
			pull.GitHubReadiness.Rules.Required = []string{"ci-ok"}
			in := botInput([]mergewindow.PullRequest{pull}, 4)
			in.Repo, in.Snapshot.Repo = repo, repo
			if got := mergebot.Build(in); len(got.Members) != 1 {
				t.Fatalf("a head with the ruleset's one check: %+v", got.LeftOut)
			}
			removeObservedCheck(&pull, "ci-ok")
			if got := mergebot.Build(in); len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutCIOKNotPassed {
				t.Fatalf("a head without ci-ok: %+v", got.LeftOut)
			}
		})
	}
}
