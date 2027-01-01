package mergewindow_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func basedOn(base string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.BaseRef = base
		p.GitHubReadiness.BaseRef = base
		p.GitHubReadiness.Base = ""
	}
}

func stackUnknown(p *mergewindow.PullRequest) { p.StackKnown = false }

func fromFork(p *mergewindow.PullRequest) { p.CrossRepository, p.HeadRef = true, "" }

func reviewsRequired(r mergewindow.ReviewRules) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		rules := *p.GitHubReadiness.Rules
		rules.Reviews = r
		rules.Checks.Version = mergewindowtest.RulesVersion(rules)
		p.GitHubReadiness.Rules = &rules
	}
}

var noReview = reviewsRequired(mergewindow.ReviewRules{})

func landsOn(branch string, run ...int) mergewindow.Trunk {
	return mergewindow.Trunk{Known: true, Branch: branch, Run: run}
}

// TestAChainMadeByHandLandsWhereItsLowestLayerDoes reads a chain of pull requests made by hand,
// each based on the head branch of the one below, as a stack that lands on the branch its lowest
// layer is based on: the default branch, or the trunk of the GitHub stack below it. A chain that
// reaches a branch no pull request heads, a loop, or a branch that a second pull request from the
// repository is based on, a fork, lands nowhere the window names, so each layer stays on its own base
// branch, and a GitHub stack keeps the continuation GitHub shows. A pull request from another
// repository is never a layer, so it forks no chain. A layer whose stack is not read leaves the
// trunk of each layer above it unknown until it reads. A HandTopology of the same pull requests
// gives each the trunk the window gives it.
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
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: {}, 3: {}}},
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
		{"beside a pull request from another repository on the same branch",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1")), pull(3, issueAt("ACME", 10), basedOn("b1"), fromFork)},
			map[int]string{1: "", 2: "main", 3: ""},
			map[int]mergewindow.Trunk{1: landsOn("main", 1), 2: landsOn("main", 1, 2), 3: landsOn("b1", 3)}},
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
	held := []mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), basedOn("b1")), pull(4, issueAt("ACME", 10), basedOn("feature")),
		pull(6, issueAt("ACME", 10), basedOn("feature"), fromFork)}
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
		{"from another repository, which the topology holds, based on another branch than the one held", pull(6, issueAt("ACME", 10), basedOn("b2")), ""},
	} {
		if got := topology.TrunkOf(row.p); got != row.want {
			t.Errorf("%s: #%d lands on %q, want %q", row.name, row.p.Number, got, row.want)
		}
	}
}

// TestAChainMadeByHandIsJudgedUnderItsTrunksRules judges a layer of a chain made by hand under the
// rules of the branch its chain lands on, the default branch's, and not under its own base branch's.
// The default branch's rules require an approval, so the layer waits for its review decision under
// them, which GitHub gives once the layer is in a GitHub stack.
func TestAChainMadeByHandIsJudgedUnderItsTrunksRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ref  string
		fact string
	}{
		{"the default branch's rules", "main", mergewindow.UnreadReviews},
		{"its base branch's rules", "b1", mergewindow.UnreadReviewRules},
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
			if got.Ready || got.Fact != row.fact || got.AwaitsGitHubStack != (row.fact == mergewindow.UnreadReviews) {
				t.Fatalf("under rules of %s the layer is judged %+v, want unread %s", row.ref, got, row.fact)
			}
		})
	}
}

// TestAChainMadeByHandIsNotJudgedByTheReviewDecisionOfItsBaseBranch judges #2, a layer of main <- #1
// <- #2 made by hand, read under main's rules. GitHub answers #2's review decision under the rules
// of its own base branch, b1, so no decision it answers there counts. Where main's rules require a
// review, #2 waits for its decision under them, which GitHub gives once #2 is a layer of a GitHub
// stack (AwaitsGitHubStack), and only its other facts passing make that wait; where they require
// none, its checks decide. The same pull request in a GitHub stack on main is judged by the decision
// GitHub gives it.
func TestAChainMadeByHandIsNotJudgedByTheReviewDecisionOfItsBaseBranch(t *testing.T) {
	t.Parallel()
	const cause = "the read of a page of its reviews failed"
	awaits := mergewindow.Readiness{Unread: "the review decision of #2 under main's rules, which GitHub gives once #2 is a layer of a GitHub stack",
		Fact: mergewindow.UnreadReviews, Cause: cause, Copied: true, AwaitsGitHubStack: true}
	decision := func(review string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = review }
	}
	failing := func(p *mergewindow.PullRequest) {
		checks := *p.GitHubReadiness.HeadChecks
		checks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", Run: 1, App: mergewindowtest.RequiredCheckApp, State: "COMPLETED", Conclusion: "FAILURE"}}
		p.GitHubReadiness.HeadChecks = &checks
	}
	inStack := func(p *mergewindow.PullRequest) { p.Stack = &mergewindow.StackPlace{Number: 7, Trunk: "main"} }
	for _, row := range []struct {
		name   string
		change []func(*mergewindow.PullRequest)
		want   mergewindow.Readiness
	}{
		{"unanswered under its base branch's rules", []func(*mergewindow.PullRequest){decision("NONE")}, awaits},
		{"approved under its base branch's rules", []func(*mergewindow.PullRequest){decision("APPROVED")}, awaits},
		{"with a review required under its base branch's rules", []func(*mergewindow.PullRequest){decision("REVIEW_REQUIRED")}, awaits},
		{"with changes requested under its base branch's rules", []func(*mergewindow.PullRequest){decision("CHANGES_REQUESTED")}, awaits},
		{"approved, where main's rules require two approvals",
			[]func(*mergewindow.PullRequest){decision("APPROVED"), reviewsRequired(mergewindow.ReviewRules{Approvals: 2})}, awaits},
		{"approved, where main's rules require a code owner's review",
			[]func(*mergewindow.PullRequest){decision("APPROVED"), reviewsRequired(mergewindow.ReviewRules{CodeOwners: true})}, awaits},
		{"approved, where main's rules require a team's review",
			[]func(*mergewindow.PullRequest){decision("APPROVED"), reviewsRequired(mergewindow.ReviewRules{RequiredReviewers: true})}, awaits},
		{"approved, with a required check that failed", []func(*mergewindow.PullRequest){decision("APPROVED"), failing},
			mergewindow.Readiness{Failed: "ci-ok"}},
		{"unanswered, where main's rules require no review", []func(*mergewindow.PullRequest){decision("NONE"), noReview},
			mergewindow.Readiness{Ready: true, Basis: "no general review required"}},
		{"with changes requested, where main's rules require no review", []func(*mergewindow.PullRequest){decision("CHANGES_REQUESTED"), noReview},
			mergewindow.Readiness{Ready: true, Basis: "no general review required"}},
		{"with a required check that failed, where main's rules require no review", []func(*mergewindow.PullRequest){decision("NONE"), noReview, failing},
			mergewindow.Readiness{Failed: "ci-ok"}},
		{"approved in a GitHub stack on main", []func(*mergewindow.PullRequest){decision("APPROVED"), inStack},
			mergewindow.Readiness{Ready: true, Basis: "GitHub approved"}},
		{"unanswered in a GitHub stack on main", []func(*mergewindow.PullRequest){decision("NONE"), inStack},
			mergewindow.Readiness{Unread: "GitHub's review decision for #2", Fact: mergewindow.UnreadReviews, Cause: cause}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			change := append([]func(*mergewindow.PullRequest){basedOn("b1"), func(p *mergewindow.PullRequest) {
				p.UnreadCauses = map[string]string{mergewindow.UnreadReviews: cause}
			}}, row.change...)
			s := mergewindow.HandChains(window(pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10), change...)))
			top := s.PullRequests[1]
			if hand := top.HandTrunk != ""; hand == (top.Stack != nil) {
				t.Fatalf("UNKNOWN: #2 lands on %q by hand in stack %+v; want a layer made by hand or one of a GitHub stack", top.HandTrunk, top.Stack)
			}
			got := mergewindow.GitHubAdmission(top, headOf(1), mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if row.want.Failed != "" {
				got.Reason, got.Copied = "", false
			}
			if got != row.want {
				t.Fatalf("#2 is judged %+v, want %+v", got, row.want)
			}
		})
	}
}

// TestTheWindowJudgesALayerOfAChainMadeByHandWhateverItsBaseBranchsReviewDecision asks the conflict
// questions of #2, a layer of main <- #1 <- #2 made by hand, beside #5, ready on main at a higher
// rank, in a repository whose merge bot is off. GitHub's review decision of #2 under its base
// branch's rules never counts, so #2 is judged, and asks, whatever that decision is. #3 on main,
// whose decision GitHub gives under main's rules, is not judged while a review is required of it.
func TestTheWindowJudgesALayerOfAChainMadeByHandWhateverItsBaseBranchsReviewDecision(t *testing.T) {
	t.Parallel()
	for _, review := range []string{"APPROVED", "REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		t.Run(review, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 10)),
				pull(2, issueAt("ACME", 10), basedOn("b1"), func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = review }),
				pull(3, issueAt("ACME", 20), reviewRequired),
				pull(5, issueAt("ACME", 5)))
			if got := mergewindow.QuestionsOf(s, 3); len(got) != 0 {
				t.Fatalf("UNKNOWN: #3, with a review required under main's rules, asks %v; want no question", got)
			}
			if got := mergewindow.QuestionsOf(s, 2); len(got) == 0 {
				t.Fatalf("#2, read %s under its base branch's rules, asks no question; want it judged beside #5", review)
			}
		})
	}
}

// TestEveryLayerOfALongChainMadeByHandLandsOnItsTrunk reads main <- #1 <- ... <- #31, a chain made
// by hand of 31 layers. Each layer lands where the chain does, main, so the merge bot takes the 31st
// into the GitHub stack it makes of the chain; a landing run holds at most 30 layers, so the 31st
// has none until a layer below it lands, and the 30th has all 30.
func TestEveryLayerOfALongChainMadeByHandLandsOnItsTrunk(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 10))}
	var thirty []int
	for n := 1; n <= 31; n++ {
		if n > 1 {
			prs = append(prs, pull(n, issueAt("ACME", 10), basedOn(fmt.Sprintf("b%d", n-1))))
		}
		if n <= 30 {
			thirty = append(thirty, n)
		}
	}
	for _, p := range mergewindow.HandChains(window(prs...)).PullRequests[1:] {
		if p.HandTrunk != "main" {
			t.Fatalf("#%d lands on %q by hand, want main", p.Number, p.HandTrunk)
		}
	}
	if got := mergewindow.NewHandTopology(prs, "main").TrunkOf(prs[30]); got != "main" {
		t.Fatalf("the topology gives #31 the chain's trunk %q, want main", got)
	}
	trunks := mergewindow.Trunks(window(prs...))
	if got := trunks[30]; !slices.Equal(got.Run, thirty) {
		t.Fatalf("#30 lands with %+v, want the run of #1 to #30", got)
	}
	if got := trunks[31]; !got.Known || got.Branch != "main" || got.Run != nil {
		t.Fatalf("#31 lands with %+v, want main and no run", got)
	}
}

// TestAChainMadeByHandAboveAnUnreadStackIsJudgedAsEveryReadingOfItJudgesIt evaluates main <- #1 <-
// #2 <- #3 under a queue cap of 3, beside #10 below them in rank, where #2's stack is not read, and
// main's rules require no review. #3, read in no GitHub stack, was read under the rules of #2's head
// branch, which it does not meet, and no reading of #2's stack lands it there: in no GitHub stack #2
// and #3 are a chain made by hand on main, where #3's readiness under main's rules is not read, and
// in a GitHub stack whose trunk is #1's head branch both land there. #10 passes or waits for the cap
// by those readings, so it must be Not judged. A window that took #3 to land on #2's head branch
// while #2's stack is not read, a replay that kept #3's readiness under the rules of that branch, or
// one that took #3's readiness under main's rules, which is not read, as not ready, would pass it.
func TestAChainMadeByHandAboveAnUnreadStackIsJudgedAsEveryReadingOfItJudgesIt(t *testing.T) {
	t.Parallel()
	snapshot := func(two, three func(*mergewindow.PullRequest)) mergewindow.Snapshot {
		return capped(3, nil,
			pull(1, issueAt("ACME", 10), noReview),
			pull(2, issueAt("ACME", 11), basedOn("b1"), noReview, two),
			pull(3, issueAt("ACME", 12), basedOn("b2"), noReview, three),
			pull(10, issueAt("ACME", 50), noReview))
	}
	out := map[int]capOutcome{}
	var want capOutcome
	for _, two := range []struct {
		stack *mergewindow.StackPlace
		trunk string
	}{{nil, "main"}, {&mergewindow.StackPlace{Number: 8, Trunk: "b1"}, "b1"}} {
		for _, three := range []func(*mergewindow.PullRequest){rulesOf(two.trunk), rulesOf(two.trunk, "extra")} {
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

// TestAChainMadeByHandAboveAnUnreadStackMayLandOffTheDefaultBranch evaluates main <- #1 <- #2 <- #3
// under a queue cap of 3, beside #10 below them in rank, where #2's stack is not read and #3 was read
// under main's rules, which require no review and which it meets. In no GitHub stack, or in one
// whose trunk is main, #2 and #3 land on main and take the places #10 needs; in a GitHub stack whose
// trunk is #1's head branch they land there and leave #10 a place. #10 must be Not judged: a replay
// that tries #2 only in stacks on main makes it wait.
func TestAChainMadeByHandAboveAnUnreadStackMayLandOffTheDefaultBranch(t *testing.T) {
	t.Parallel()
	snapshot := func(two func(*mergewindow.PullRequest)) mergewindow.Snapshot {
		return capped(3, nil,
			pull(1, issueAt("ACME", 10), noReview),
			pull(2, issueAt("ACME", 11), basedOn("b1"), noReview, two),
			pull(3, issueAt("ACME", 12), basedOn("b2"), noReview),
			pull(10, issueAt("ACME", 50), noReview))
	}
	out := map[int]capOutcome{}
	var want capOutcome
	for _, stack := range []*mergewindow.StackPlace{nil, {Number: 8, Trunk: "main"}, {Number: 8, Trunk: "b1"}} {
		outcome := capOutcomes(evaluate(snapshot(func(p *mergewindow.PullRequest) { p.Stack = stack })), out)[10]
		if outcome == 0 || outcome == capUnread {
			t.Fatalf("UNKNOWN: a completion with #2 in stack %+v leaves #10 %03b; want it judged", stack, outcome)
		}
		want |= outcome
	}
	if want != capPass|capWait {
		t.Fatalf("UNKNOWN: the readings of #2's stack give #10 %03b; want both a pass and a wait, or this cannot see the rule", want)
	}
	read := snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} })
	if got := capOutcomes(evaluate(read), out)[10]; got != capUnread {
		t.Fatalf("#10 = %03b with #2's stack not read; want Not judged (%03b), since its readings give %03b", got, capUnread, want)
	}
}

func rulesOf(ref string, required ...string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		rules := *p.GitHubReadiness.Rules
		rules.Ref = ref
		rules.Required = append([]string{"ci-ok"}, required...)
		p.GitHubReadiness.Rules = &rules
	}
}

// TestALowerLayerOfAChainMadeByHandTakesNoRankItsLayersAwaitingAGitHubStackMayLend: a layer of a
// chain made by hand that waits for the review decision GitHub gives it only in a GitHub stack lends
// no rank to the verdict on the layers below it, since no read gives that decision before the merge
// bot makes the stack. So the ready unit below such layers, each ranked above it, is free below six
// of them and below 29, as below one, and each of those layers waits for its decision.
func TestALowerLayerOfAChainMadeByHandTakesNoRankItsLayersAwaitingAGitHubStackMayLend(t *testing.T) {
	t.Parallel()
	for _, layers := range []int{1, 6, 29} {
		t.Run(fmt.Sprintf("%d layers", layers), func(t *testing.T) {
			t.Parallel()
			prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 40))}
			for n := 2; n <= layers+1; n++ {
				prs = append(prs, pull(n, issueAt("ACME", n), basedOn(fmt.Sprintf("b%d", n-1))))
			}
			e := evaluate(window(prs...))
			requireKind(t, e.Heads, 1, mergewindow.Free, freeTitle(1))
			for n := 2; n <= layers+1; n++ {
				if _, v := verdictOf(t, e.Heads, n); v.Kind != mergewindow.NotJudged {
					t.Fatalf("#%d = kind %d %q; want Not judged, waiting for its review decision in a GitHub stack", n, v.Kind, v.Line)
				}
			}
		})
	}
}

// TestAPullRequestOutsideAChainMadeByHandIsJudgedWithTheRankItsLayerAwaitingAGitHubStackMayLend:
// #20, outside the chain main <- #1 <- #2 made by hand, conflicts with #1 and ranks above it. #2
// waits for the review decision GitHub gives it only in a GitHub stack. Where #2 ranks above #20,
// #2 may lend #1 a rank above #20 once GitHub gives that decision, so #20 is not judged free; where
// #2 ranks below #20, #20 is free. The verdict on #1 takes no rank #2 may lend, so #20 holds #1.
func TestAPullRequestOutsideAChainMadeByHandIsJudgedWithTheRankItsLayerAwaitingAGitHubStackMayLend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		place int
		want  mergewindow.VerdictKind
	}{
		{"the layer ranks above it", 5, mergewindow.NotJudged},
		{"the layer ranks below it", 50, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 40)), pull(2, issueAt("ACME", row.place), basedOn("b1")), pull(20, issueAt("ACME", 20)))
			e := evaluate(s, edge{headOf(20), headOf(1)}, edge{headOf(1), headOf(20)})
			_, outside := verdictOf(t, e.Heads, 20)
			_, lower := verdictOf(t, e.Heads, 1)
			if outside.Kind != row.want || lower.Kind != mergewindow.Held {
				t.Fatalf("#20 = kind %d %q and #1 = kind %d %q; want #20 kind %d and #1 held by #20", outside.Kind, outside.Line, lower.Kind, lower.Line, row.want)
			}
		})
	}
}
