package mergewindow_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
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

// Where the rules require Dispatch verification, the window reads it as an ordinary required
// check (spec R32): RequiredHeadChecks keeps it, as it keeps merge-bot, and drops only the
// window's own check.
func TestRequiredHeadChecksKeepsDispatchVerification(t *testing.T) {
	t.Parallel()
	rules := []string{"pr-title", checknames.DispatchVerificationCheck, "ci-ok", checknames.MergeBotCheck}
	want := []string{"ci-ok", "pr-title", checknames.DispatchVerificationCheck, checknames.MergeBotCheck}
	if got := mergewindow.RequiredHeadChecks(rules); !slices.Equal(got, want) {
		t.Fatalf("RequiredHeadChecks(%v) = %v, want %v", rules, got, want)
	}
}

// The window holds #70 until a required Dispatch verification passes at its head, on each of its
// readiness paths through Evaluate: (a) with BotHeadChecks, the required list RequiredHeadChecks
// gives and FirstUnsuccessfulCheck over SuccessfulChecks; (b) in review mode, the rules' list
// through requiredChecksRefusal; (c) in check mode, with Dispatch verification as the approval
// check, checkApproval's read of its run. The pinned rows also hold a pin of the check to
// Dispatch's App: a run of another App does not pass it. The rows assert #70's admission
// readiness, since a pull request that is not ready can still read free.
func TestTheWindowHoldsAPullRequestUntilDispatchVerificationPasses(t *testing.T) {
	t.Parallel()
	const (
		number       = 70
		verification = checknames.DispatchVerificationCheck
		dispatchApp  = 5341305
		missing      = "not ready: the required check " + verification
	)
	snapshot := func(botHeadChecks bool) mergewindow.Snapshot {
		s := window(pull(number, issueAt("ACME", 30)))
		s.RequiredChecks = []string{"ci-ok", verification, checknames.MergeBotCheck}
		s.BotHeadChecks = botHeadChecks
		s.Bot = &mergewindow.BotFacts{}
		p := &s.PullRequests[0]
		p.PassedChecks, p.SuccessfulChecks = []string{"ci-ok"}, []string{"ci-ok"}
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
	// approved is the readiness line of a pull request the window holds ready on its approval.
	const approved = "approved at h70"
	passes := func(p *mergewindow.PullRequest) {
		p.PassedChecks = append(p.PassedChecks, verification)
		p.SuccessfulChecks = append(p.SuccessfulChecks, verification)
	}

	t.Run("a: bot head checks", func(t *testing.T) {
		t.Parallel()
		s := snapshot(true)
		if got := readiness(t, s); !strings.HasPrefix(got, missing) {
			t.Errorf("readiness = %q, want prefix %q", got, missing)
		}
		passes(&s.PullRequests[0])
		if got := readiness(t, s); got != approved {
			t.Errorf("readiness with a passing %s = %q, want %q", verification, got, approved)
		}
	})
	t.Run("b: review mode", func(t *testing.T) {
		t.Parallel()
		s := snapshot(false)
		if got, want := readiness(t, s), missing+" has no passing run at h70"; got != want {
			t.Errorf("readiness = %q, want %q", got, want)
		}
		passes(&s.PullRequests[0])
		if got := readiness(t, s); got != approved {
			t.Errorf("readiness with a passing %s = %q, want %q", verification, got, approved)
		}
	})
	for _, botHeadChecks := range []bool{true, false} {
		t.Run(fmt.Sprintf("pinned to Dispatch's App, bot head checks %t", botHeadChecks), func(t *testing.T) {
			t.Parallel()
			s := snapshot(botHeadChecks)
			s.Rules = mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{verification: {dispatchApp}}}
			p := &s.PullRequests[0]
			passes(p)
			p.CheckRuns = []mergewindow.CheckRun{{Name: verification, Conclusion: "success", App: dispatchApp + 1}}
			if got := readiness(t, s); !strings.HasPrefix(got, missing) {
				t.Errorf("readiness with a run of another App = %q, want prefix %q", got, missing)
			}
			p.CheckRuns[0].App = dispatchApp
			if got := readiness(t, s); got != approved {
				t.Errorf("readiness with a passing run of Dispatch's App = %q, want %q", got, approved)
			}
		})
	}
	t.Run("c: check mode", func(t *testing.T) {
		t.Parallel()
		s := snapshot(false)
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: verification, AppID: dispatchApp}
		if got := readiness(t, s); !strings.HasPrefix(got, "not ready:") || !strings.Contains(got, verification) {
			t.Errorf("readiness with no approval-check run = %q, want a refusal naming %s", got, verification)
		}
		p := &s.PullRequests[0]
		p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: dispatchApp, ID: 41, Conclusion: "success"}
		if got, want := readiness(t, s), "approval check "+verification+" passed at h70"; got != want {
			t.Errorf("readiness with a passing approval-check run = %q, want %q", got, want)
		}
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
