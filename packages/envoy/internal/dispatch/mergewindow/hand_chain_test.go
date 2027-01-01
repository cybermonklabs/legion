package mergewindow_test

import (
	"fmt"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// basedOn makes a pull request based on branch base, in no GitHub stack.
func basedOn(base string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.BaseRef = base
		p.GitHubReadiness.BaseRef = base
		p.GitHubReadiness.Base = ""
	}
}

func stackUnknown(p *mergewindow.PullRequest) { p.StackKnown = false }

// landsOn is the trunk of a pull request the window reads as landing on branch through run.
func landsOn(branch string, run ...int) mergewindow.Trunk {
	return mergewindow.Trunk{Known: true, Branch: branch, Run: run}
}

// TestAChainMadeByHandLandsWhereItsLowestLayerDoes reads a chain of pull requests made by hand,
// each based on the head branch of the one below, as a stack that lands on the branch its lowest
// layer is based on: the default branch, or the trunk of the GitHub stack below it. A chain that
// reaches a branch no pull request heads, a layer whose stack is not read, or a loop lands nowhere
// the window names, so each layer stays on its own base branch.
func TestAChainMadeByHandLandsWhereItsLowestLayerDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		prs    []mergewindow.PullRequest
		hand   map[int]string
		trunks map[int]mergewindow.Trunk
	}{
		{"on the default branch",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1")), pull(3, issueAt("ACME", 10), basedOn("b2"))},
			map[int]string{1: "", 2: "main", 3: "main"},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: landsOn("main", 1, 2), 3: landsOn("main", 1, 2, 3)}},
		{"on a GitHub stack",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10), layerOf(7, "main")), pull(2, issueAt("ACME", 10), layerOf(7, "b1")), pull(3, issueAt("ACME", 10), basedOn("b2"))},
			map[int]string{1: "", 2: "", 3: "main"},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: landsOn("main", 1, 2), 3: landsOn("main", 1, 2, 3)}},
		{"on a branch no pull request heads",
			[]mergewindow.PullRequest{pull(2, issueAt("ACME", 10), basedOn("feature")), pull(3, issueAt("ACME", 10), basedOn("b2"))},
			map[int]string{2: "", 3: ""},
			map[int]mergewindow.Trunk{2: landsOn("feature", 2), 3: landsOn("b2", 3)}},
		{"on a layer whose stack is not read",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1"), stackUnknown), pull(3, issueAt("ACME", 10), basedOn("b2"))},
			map[int]string{1: "", 2: "", 3: ""},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: {}, 3: landsOn("b2", 3)}},
		{"in a loop",
			[]mergewindow.PullRequest{pull(2, issueAt("ACME", 10), basedOn("b3")), pull(3, issueAt("ACME", 10), basedOn("b2"))},
			map[int]string{2: "", 3: ""},
			map[int]mergewindow.Trunk{2: landsOn("b3", 2), 3: landsOn("b2", 3)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := mergewindow.HandChains(window(row.prs...))
			hand := map[int]string{}
			for _, p := range s.PullRequests {
				hand[p.Number] = p.HandTrunk
			}
			if !maps.Equal(hand, row.hand) {
				t.Fatalf("the chains made by hand land on %v, want %v", hand, row.hand)
			}
			if again := mergewindow.HandChains(s); fmt.Sprint(again.PullRequests) != fmt.Sprint(s.PullRequests) {
				t.Fatalf("a second read of the chains changed them: %+v, want %+v", again.PullRequests, s.PullRequests)
			}
			if got := mergewindow.Trunks(window(row.prs...)); fmt.Sprint(got) != fmt.Sprint(row.trunks) {
				t.Fatalf("trunks = %+v, want %+v", got, row.trunks)
			}
		})
	}
}

// TestAChainMadeByHandIsJudgedUnderItsTrunksRules judges a layer of a chain made by hand under the
// rules of the branch its chain lands on, the default branch's, and not under its own base branch's.
func TestAChainMadeByHandIsJudgedUnderItsTrunksRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ref   string
		ready bool
	}{
		{"the default branch's rules", "main", true},
		{"its base branch's rules", "b1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := mergewindow.HandChains(window(pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1"))))
			top := s.PullRequests[1]
			rules := *top.GitHubReadiness.Rules
			rules.Ref = row.ref
			readiness := *top.GitHubReadiness
			readiness.Rules, readiness.Base = &rules, headOf(1)
			top.GitHubReadiness = &readiness
			got := mergewindow.GitHubAdmission(top, headOf(1), mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready != row.ready || !row.ready && got.Fact != mergewindow.UnreadReviewRules {
				t.Fatalf("under rules of %s the layer is judged %+v, want ready=%t", row.ref, got, row.ready)
			}
		})
	}
}
