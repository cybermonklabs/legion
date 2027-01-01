package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

type designGateReads struct {
	mergebot.StagingStore
	open *bool
	err  error
}

func (designGateReads) IsLegionPR(context.Context, string, string, int, string) (bool, error) {
	return true, nil
}

func (designGateReads) TaskDesignReady(context.Context, string) (bool, bool, error) {
	return false, false, nil
}

func (s designGateReads) DesignGate(context.Context, string) (*bool, bool, bool, error) {
	if s.err != nil {
		return nil, false, false, s.err
	}
	return s.open, true, true, nil
}

// In stage mode the bot reads a pull request's design gate before its issue's results, and a gate
// read that fails is no closed gate: whether the bot would take the pull request is not known, so
// WouldTake answers it unread, naming the pull request, and the window frees no lower pull request
// that conflicts with it. The controls are a gate that reads closed, which the bot would not take,
// and one that reads open, which it would.
func TestMergeBotWouldTakeAnswersUnreadWhereTheDesignGateReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		gate   designGateReads
		take   bool
		unread bool
	}{
		{"a gate read that fails", designGateReads{err: errors.New("the database did not answer")}, false, true},
		{"control: a gate that reads closed", designGateReads{open: new(false)}, false, false},
		{"control: a gate that reads open", designGateReads{open: new(true)}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, Stagings: row.gate,
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return acceptedIssueResults(), nil
				}}
			pr := readyPull(1, 1)
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
				PullRequests: []mergewindow.PullRequest{pr}}
			got := mergebot.View{Bot: bot}.WouldTake(t.Context(), s, pr, s.BaseSHA)
			if got.Take != row.take || (got.Unread != "") != row.unread || row.unread && !strings.Contains(got.Unread, "#1") {
				t.Fatalf("WouldTake answers %+v; want take %t, unread %t naming #1", got, row.take, row.unread)
			}
		})
	}
}

// Under the build tester a check of the issue that the staging run proves (IssueResults.GroupTargets)
// is due from that run, not failing at the head, so WouldTake takes a pull request whose only failing
// check is one, as the staging read does: a pull request the window may hold others behind. The
// controls are the GitHub tester, under which that check fails, a check the staging run does not
// prove beside it, which fails under either tester, and a build tester chosen and absent, under
// which the results are unread.
func TestMergeBotWouldTakeDefersStagingTargetChecksUnderTheBuildTester(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		tester  string
		absent  bool
		failing []string
		take    bool
		unread  bool
	}{
		{"a staging target check under the build tester", mergebot.TesterBuild, false, []string{"staging-test"}, true, false},
		{"control: a staging target check under the GitHub tester", mergebot.TesterGitHub, false, []string{"staging-test"}, false, false},
		{"control: a direct check beside it under the build tester", mergebot.TesterBuild, false, []string{"staging-test", "direct-check"}, false, false},
		{"control: the build tester chosen and absent", mergebot.TesterBuild, true, []string{"staging-test"}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, NewStagingTester: row.tester, BuildTester: &mergebot.BuildTester{},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true, Failing: slices.Clone(row.failing),
						GroupTargets: []mergebot.GroupTargetCheck{{ID: "staging-test", Target: "//pkg:test"}}}, nil
				}}
			if row.absent {
				bot.BuildTester = nil
			}
			pr := readyPull(1, 1)
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
				PullRequests: []mergewindow.PullRequest{pr}}
			got := mergebot.View{Bot: bot}.WouldTake(t.Context(), s, pr, s.BaseSHA)
			if got.Take != row.take || (got.Unread != "") != row.unread || got.ResultsUnread != row.unread {
				t.Fatalf("WouldTake answers %+v; want take %t, unread %t", got, row.take, row.unread)
			}
		})
	}
}
