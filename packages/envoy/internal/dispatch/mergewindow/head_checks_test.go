package mergewindow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// RequiredHeadChecks keeps merge-bot, which the rules that judge a head's checks take only from an
// App other than the bot's own (TestOnlyTheBotsOwnMergeBotHoldsNoReadiness), and drops the
// window's check by either name.
func TestRequiredHeadChecksAreTheRulesetsChecks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rules, want []string
	}{
		{"ruleset", []string{"pr-title", "merge-bot", "ci-ok", "merge-window", "pr-title"}, []string{"ci-ok", "pr-title", "merge-bot"}},
		{"one-job ruleset", []string{"private-names", "merge-bot", "ci", "merge-window"}, []string{"ci", "private-names", "merge-bot"}},
		{"no ci-ok", []string{"custom", "merge-window"}, []string{"custom"}},
		{"the window's check by its other name", []string{"Legion merge order", "ci-ok"}, []string{"ci-ok"}},
		{"none", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergewindow.RequiredHeadChecks(tc.rules)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("checks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequiredHeadChecksKeepsDispatchVerification(t *testing.T) {
	t.Parallel()
	rules := []string{"Dispatch verification", "ci", "merge-bot"}
	want := []string{"ci", "Dispatch verification", "merge-bot"}
	if got := mergewindow.RequiredHeadChecks(rules); !slices.Equal(got, want) {
		t.Fatalf("RequiredHeadChecks(%v) = %v, want %v", rules, got, want)
	}
}

func TestTheWindowHoldsAPullRequestUntilDispatchVerificationPasses(t *testing.T) {
	t.Parallel()
	const (
		number       = 70
		verification = "Dispatch verification"
		dispatchApp  = 5341305
	)
	snapshot := func() mergewindow.Snapshot {
		s := window(pull(number, issueAt("ACME", 30)))
		s.RequiredChecks = []string{"ci", verification, "merge-bot"}
		s.PullRequests[0].PassedChecks = []string{"ci"}
		s.PullRequests[0].SuccessfulChecks = []string{"ci"}
		s.Bot = &mergewindow.BotFacts{}
		return s
	}
	readiness := func(t *testing.T, s mergewindow.Snapshot) string {
		t.Helper()
		for _, a := range mergewindow.Evaluate(s, answer(s)).Admissions {
			if a.Number == number {
				return a.Readiness
			}
		}
		t.Fatalf("no admission entry for #%d", number)
		return ""
	}
	requireReadiness := func(t *testing.T, s mergewindow.Snapshot, want string) {
		t.Helper()
		if got := readiness(t, s); got != want {
			t.Errorf("#%d readiness = %q, want %q", number, got, want)
		}
	}

	for _, mode := range []struct {
		name          string
		botHeadChecks bool
	}{
		{"bot head checks", true},
		{"review mode", false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			s := snapshot()
			s.BotHeadChecks = mode.botHeadChecks
			const missing = "not ready: the required check Dispatch verification"
			if mode.botHeadChecks {
				if got := readiness(t, s); !strings.HasPrefix(got, missing) {
					t.Errorf("#%d readiness = %q, want prefix %q", number, got, missing)
				}
			} else {
				requireReadiness(t, s, missing+" has no passing run at h70")
			}

			p := &s.PullRequests[0]
			p.PassedChecks = append(p.PassedChecks, verification)
			if mode.botHeadChecks {
				requireReadiness(t, s, missing+" has no successful run at h70")
			}
			p.SuccessfulChecks = append(p.SuccessfulChecks, verification)
			requireReadiness(t, s, "approved at h70")
		})
		t.Run(mode.name+" with a pinned producer", func(t *testing.T) {
			s := snapshot()
			s.BotHeadChecks = mode.botHeadChecks
			s.Rules = mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{verification: {dispatchApp}}}
			p := &s.PullRequests[0]
			const missing = "not ready: the required check Dispatch verification"
			p.PassedChecks = append(p.PassedChecks, verification)
			p.SuccessfulChecks = append(p.SuccessfulChecks, verification)
			p.StatusContexts = []string{verification}
			assertRefused := func(t *testing.T) {
				t.Helper()
				if got := readiness(t, s); !strings.HasPrefix(got, missing) {
					t.Errorf("#%d readiness = %q, want refusal naming %q", number, got, verification)
				}
			}
			t.Run("status is not a run", assertRefused)
			p.StatusContexts = nil
			p.CheckRuns = []mergewindow.CheckRun{{Name: verification, Conclusion: "success", App: dispatchApp + 1}}
			t.Run("wrong app", assertRefused)
			p.CheckRuns[0].App = dispatchApp
			requireReadiness(t, s, "approved at h70")
		})
	}

	t.Run("check mode", func(t *testing.T) {
		s := snapshot()
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: verification, AppID: dispatchApp}
		p := &s.PullRequests[0]
		if got := readiness(t, s); !strings.HasPrefix(got, "not ready:") || !strings.Contains(got, verification) {
			t.Errorf("#%d readiness = %q, want refusal naming Dispatch verification", number, got)
		}

		p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: dispatchApp, ID: 41, Conclusion: "success"}
		requireReadiness(t, s, "approval check Dispatch verification passed at h70")
	})
}

func TestFirstUnsuccessfulCheckNamesTheFirstRequiredCheckWithoutStrictSuccess(t *testing.T) {
	required := []string{"ci-ok", "pr-title", "private-names"}
	for _, tc := range []struct {
		name       string
		successful []string
		want       string
	}{
		{"all", []string{"private-names", "pr-title", "ci-ok", "other"}, ""},
		{"first", []string{"pr-title", "private-names"}, "ci-ok"},
		{"later", []string{"ci-ok"}, "pr-title"},
		{"none", nil, "ci-ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{SuccessfulChecks: tc.successful, PassedChecks: required}, required, nil)
			if name != tc.want || failed != (tc.want != "") {
				t.Fatalf("first unsuccessful = %q %t, want %q", name, failed, tc.want)
			}
		})
	}
}
