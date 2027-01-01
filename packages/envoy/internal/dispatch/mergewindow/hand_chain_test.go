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
// reaches a branch no pull request heads, a layer whose stack is not read, a loop, or a branch that
// a second pull request is based on, a fork, lands nowhere the window names, so each layer stays on
// its own base branch, and a GitHub stack keeps the continuation GitHub shows. A HandTopology of the
// same pull requests gives each the trunk the window gives it.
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
		{"beside a GitHub stack's layer on the same branch",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10), layerOf(7, "main")), pull(2, issueAt("ACME", 10), layerOf(7, "b1")),
				pull(3, issueAt("ACME", 10), basedOn("b1")), pull(4, issueAt("ACME", 10), basedOn("b3"))},
			map[int]string{1: "", 2: "", 3: "", 4: ""},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: landsOn("main", 1, 2), 3: landsOn("b1", 3), 4: landsOn("b3", 4)}},
		{"beside another chain made by hand on the same branch",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1")), pull(3, issueAt("ACME", 10), basedOn("b1"))},
			map[int]string{1: "", 2: "", 3: ""},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: landsOn("b1", 2), 3: landsOn("b1", 3)}},
		{"beside a layer whose stack is not read on the same branch",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1"), stackUnknown), pull(3, issueAt("ACME", 10), basedOn("b1"))},
			map[int]string{1: "", 2: "", 3: ""},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: {}, 3: landsOn("b1", 3)}},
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
			topology := mergewindow.NewHandTopology(row.prs, "main")
			for _, p := range row.prs {
				if got := topology.TrunkOf(p); got != row.hand[p.Number] {
					t.Fatalf("the topology gives #%d the chain's trunk %q, want the window's %q", p.Number, got, row.hand[p.Number])
				}
			}
		})
	}
}

// TestAHandTopologyReadsAPullRequestWithTheFactsItIsGiven reads a pull request's chain with the
// base branch and stack a reader gives it, as delivery's readiness read gives those it reads from
// GitHub, in place of the ones the topology holds for its number, and reads one it does not hold
// beside the others.
func TestAHandTopologyReadsAPullRequestWithTheFactsItIsGiven(t *testing.T) {
	t.Parallel()
	held := []mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1")), pull(4, issueAt("ACME", 10), basedOn("feature"))}
	topology := mergewindow.NewHandTopology(held, "main")
	unreadStack := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }
	for _, row := range []struct {
		name string
		p    mergewindow.PullRequest
		want string
	}{
		{"as the topology holds it", held[1], "main"},
		{"in a GitHub stack", pull(2, issueAt("ACME", 10), layerOf(9, "b1")), ""},
		{"its stack not read", pull(2, issueAt("ACME", 10), basedOn("b1"), unreadStack), ""},
		{"based on another branch than the one held", pull(4, issueAt("ACME", 10), basedOn("b2")), "main"},
		{"based on a branch another is based on", pull(4, issueAt("ACME", 10), basedOn("b1")), ""},
		{"not held", pull(5, issueAt("ACME", 10), basedOn("b2")), "main"},
	} {
		if got := topology.TrunkOf(row.p); got != row.want {
			t.Errorf("%s: #%d lands on %q, want %q", row.name, row.p.Number, got, row.want)
		}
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

// TestAChainMadeByHandAboveAnUnreadStackIsJudgedAsEveryReadingOfItJudgesIt evaluates main <- #1 <-
// #2 <- #3 under a queue cap of 3, beside #10 below them in rank, where #2's stack is not read. #3,
// read in no GitHub stack, lands on #2's head branch until #2's stack reads, and was read under that
// branch's rules, which it does not meet. Each reading of #2's stack moves #3's chain off that
// branch: in no GitHub stack #2 and #3 are a chain made by hand on main, where #3's readiness under
// main's rules is not read, and in a GitHub stack whose trunk is #1's head branch both land there.
// #10 passes or waits for the cap by those readings, so it must be Not judged, and a replay that kept
// #3's readiness under the rules of the branch it left would pass it.
func TestAChainMadeByHandAboveAnUnreadStackIsJudgedAsEveryReadingOfItJudgesIt(t *testing.T) {
	t.Parallel()
	rulesOf := func(ref string, required ...string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			rules := *p.GitHubReadiness.Rules
			rules.Ref = ref
			rules.Required = append([]string{"ci-ok"}, required...)
			p.GitHubReadiness.Rules = &rules
		}
	}
	snapshot := func(two, three func(*mergewindow.PullRequest)) mergewindow.Snapshot {
		return capped(3, nil,
			pull(1, issueAt("ACME", 10)),
			pull(2, issueAt("ACME", 11), basedOn("b1"), two),
			pull(3, issueAt("ACME", 12), basedOn("b2"), three),
			pull(10, issueAt("ACME", 50)))
	}
	out := map[int]capOutcome{}
	var want capOutcome
	for _, two := range []struct {
		stack *mergewindow.StackPlace
		trunk string
	}{{nil, "main"}, {&mergewindow.StackPlace{Number: 8, Trunk: "b1"}, "b1"}} {
		for _, three := range []func(*mergewindow.PullRequest){rulesOf(two.trunk), func(p *mergewindow.PullRequest) {
			rulesOf(two.trunk)(p)
			changesRequested(p)
		}} {
			completed := snapshot(func(p *mergewindow.PullRequest) { p.Stack = two.stack }, three)
			outcome := capOutcomes(evaluate(completed), out)[10]
			if outcome == 0 || outcome == capUnread {
				t.Fatalf("UNKNOWN: a completion with #2 in stack %+v leaves #10 %03b; want it judged", two.stack, outcome)
			}
			want |= outcome
		}
	}
	if want != capPass|capWait {
		t.Fatalf("UNKNOWN: the readings of #2's stack give #10 %03b; want both a pass and a wait, or this cannot see the rule", want)
	}
	read := snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }, rulesOf("b2", "extra"))
	if got := capOutcomes(evaluate(read), out)[10]; got != capUnread {
		t.Fatalf("#10 = %03b with #2's stack not read; want Not judged (%03b), since its readings give %03b", got, capUnread, want)
	}
}
