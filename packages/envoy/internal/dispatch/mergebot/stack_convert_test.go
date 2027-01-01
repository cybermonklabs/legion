//go:build testhooks

package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func awaitingChain(first, n int) []mergewindow.PullRequest {
	prs := handChain(first, n)
	for i := 1; i < n; i++ {
		prs[i].GitHubReadiness.Review = "NONE"
		underHandTrunk(&prs[i], mergewindow.ReviewRules{Approvals: 1})
	}
	return prs
}

func newEarlyConversionRig(t *testing.T, mode string) (*stagingRig, *landingGitHub) {
	t.Helper()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:3]
	r.group.Members[1].Lower, r.group.Members[2].Lower = 1, 2
	r.group.Size, r.group.Mode = 3, mode
	s := &r.readiness.Snapshot
	s.PullRequests, r.readiness.Evaluation.Admissions = nil, nil
	for i, m := range r.group.Members {
		p := readyPull(m.Number, 1)
		p.Head, p.StackKnown, p.Rank.HasIssue = m.Head, true, false
		s.PullRequests = append(s.PullRequests, p)
		r.readiness.Evaluation.Admissions = append(r.readiness.Evaluation.Admissions, mergewindow.Admission{Number: m.Number, Head: m.Head, Kind: mergewindow.Free})
		if i > 0 {
			awaitLayer(r, m.Number, m.Head)
		} else {
			setStagingGitHubInputs(&s.PullRequests[i], s.BaseSHA)
		}
	}
	r.b.Modes[stagingRepo], r.b.GroupSizes = mode, mergebot.GroupSizes{stagingRepo: 3}
	r.b.Intervals.Staging = time.Microsecond
	r.finish = useBuildTesterForLanding(t, r)
	return r, wireLandingGitHub(r)
}

func awaitLayer(r *stagingRig, number int, head string) {
	s := &r.readiness.Snapshot
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == number })
	p := &s.PullRequests[i]
	p.Head, p.Stack, p.BaseRef = head, nil, fmt.Sprintf("branch-%d", number-1)
	setStagingGitHubInputs(p, s.PullRequests[i-1].Head)
	p.GitHubReadiness.Review = "NONE"
	underHandTrunk(p, mergewindow.ReviewRules{Approvals: 1})
	e := &r.readiness.Evaluation
	e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number })
	e.Heads = slices.DeleteFunc(e.Heads, func(h mergewindow.HeadVerdict) bool {
		return slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool { return v.Number == number })
	})
	e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: head, Conclusion: "action_required", PullRequests: []mergewindow.PullRequestVerdict{{
		Number: number, Kind: mergewindow.NotJudged,
		Line: fmt.Sprintf("Not judged: #%d waits for its review decision under %s's rules, which GitHub gives once #%d is a layer of a GitHub stack", number, botBranch, number)}}})
}

func admitLayer(r *stagingRig, number int, head string) {
	e := &r.readiness.Evaluation
	e.Heads = slices.DeleteFunc(e.Heads, func(h mergewindow.HeadVerdict) bool {
		return slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool { return v.Number == number })
	})
	e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number })
	e.Admissions = append(e.Admissions, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free})
}

func (r *stagingRig) judge(t *testing.T) {
	t.Helper()
	r.evaluate(t, r.b)
	deliverStagingPass(t, r)
	r.b.Step(t.Context())
}

func readConvertedStack(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	if !g.readStacks(&r.readiness.Snapshot) {
		t.Fatalf("the window reads no GitHub stack of the chain: stacks=%v calls=%v", g.stacks, g.calls)
	}
	for i := 1; i < len(r.readiness.Snapshot.PullRequests); i++ {
		p := &r.readiness.Snapshot.PullRequests[i]
		p.GitHubReadiness.Review = "APPROVED"
		admitLayer(r, p.Number, p.Head)
	}
}

func stackCalls(g *landingGitHub) []string {
	return slices.DeleteFunc(g.stackCalls(), func(c string) bool { return strings.HasPrefix(c, "read stack ") })
}

func lastBotGroup(t *testing.T, r *stagingRig) mergebot.Group {
	t.Helper()
	g, _, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func requireBotGroup(t *testing.T, r *stagingRig, members []int, awaiting ...int) {
	t.Helper()
	g := lastBotGroup(t, r)
	var got, want []string
	for _, l := range g.LeftOut {
		got = append(got, fmt.Sprintf("#%d %s %s", l.Number, l.Reason, l.Fact))
	}
	for _, n := range awaiting {
		want = append(want, fmt.Sprintf("#%d %s %s", n, mergebot.LeftOutFactNotRead, mergewindow.UnreadReviews))
	}
	if !slices.Equal(botMembers(g), members) || !slices.Equal(got, want) {
		t.Fatalf("the bot's group holds %v and leaves out %q; want %v and %q", botMembers(g), got, members, want)
	}
}

func restartedBot(r *stagingRig) *mergebot.Bot {
	b := r.b
	return &mergebot.Bot{Modes: b.Modes, GroupSizes: b.GroupSizes, Store: b.Store, Stagings: b.Stagings, StagingGitHub: b.StagingGitHub,
		Builder: b.Builder, Tokens: b.Tokens, Teller: b.Teller, Rules: b.Rules, Log: b.Log, Writes: b.Writes, WindowLease: b.WindowLease,
		Intervals: b.Intervals, BuildTester: b.BuildTester, NewStagingTester: b.NewStagingTester}
}

// TestMergeBotBuildNamesAChainToMakeAGitHubStackOfEarly: in land mode, Build names the ready unit
// below layers made by hand, whose trunk requires a review and whose other facts pass, together
// with those layers, as a chain the bot makes a GitHub stack of before any group holds the layers;
// the chain stops below a layer that fails another fact and at 30 layers, and no other mode names
// one. It also names the chain where the window holds that unit only for #20, whose verdict waits
// on the review decisions of the chain's layers, and names none where a pull request whose verdict
// does not wait on them holds the unit.
func TestMergeBotBuildNamesAChainToMakeAGitHubStackOfEarly(t *testing.T) {
	t.Parallel()
	chain := func(numbers ...int) []mergebot.Member {
		var out []mergebot.Member
		for _, n := range numbers {
			out = append(out, mergebot.Member{Number: n, Head: botHead(n)})
		}
		return out
	}
	heldChain := func(more int) []mergewindow.PullRequest { return append(awaitingChain(1, 3), plainPulls(20, more)...) }
	waitsOnChain := map[int]int{1: 40, 2: 5, 3: 6, 20: 20}
	for _, row := range []struct {
		name        string
		prs         []mergewindow.PullRequest
		mode        string
		change      func([]mergewindow.PullRequest)
		places      map[int]int
		conflicting [][2]int
		members     []int
		want        [][]mergebot.Member
	}{
		{name: "a chain of three in land mode", prs: awaitingChain(1, 3), mode: mergebot.ModeLand, members: []int{1}, want: [][]mergebot.Member{chain(1, 2, 3)}},
		{name: "after a plain pull request", prs: append(plainPulls(1, 1), awaitingChain(2, 2)...), mode: mergebot.ModeLand, members: []int{1, 2}, want: [][]mergebot.Member{chain(2, 3)}},
		{name: "below a layer whose ci-ok has not passed", prs: awaitingChain(1, 4), mode: mergebot.ModeLand, members: []int{1},
			change: func(prs []mergewindow.PullRequest) { removeObservedCheck(&prs[2], mergebot.CIOKCheck) }, want: [][]mergebot.Member{chain(1, 2)}},
		{name: "31 layers", prs: awaitingChain(1, 31), mode: mergebot.ModeLand, members: []int{1}, want: [][]mergebot.Member{chain(numbers(1, 30)...)}},
		{name: "in stage mode", prs: awaitingChain(1, 3), mode: mergebot.ModeStage, members: []int{1}},
		{name: "in print mode", prs: awaitingChain(1, 3), mode: mergebot.ModePrint, members: []int{1}},
		{name: "where the trunk requires no review", prs: handChain(1, 3), mode: mergebot.ModeLand, members: []int{1, 2, 3}},
		{name: "held only for a pull request whose verdict waits on the chain's layers", prs: heldChain(1), mode: mergebot.ModeLand,
			places: waitsOnChain, conflicting: [][2]int{{20, 1}}, want: [][]mergebot.Member{chain(1, 2, 3)}},
		{name: "held only for a pull request whose verdict waits on the chain's layers, in stage mode", prs: heldChain(1), mode: mergebot.ModeStage,
			places: waitsOnChain, conflicting: [][2]int{{20, 1}}},
		{name: "held by a pull request ranked above the chain's layers", prs: heldChain(1), mode: mergebot.ModeLand,
			places: map[int]int{1: 40, 2: 50, 3: 51, 20: 20}, conflicting: [][2]int{{20, 1}}, members: []int{20}},
		{name: "held also by a free pull request", prs: heldChain(2), mode: mergebot.ModeLand,
			places: map[int]int{1: 40, 2: 5, 3: 6, 20: 20, 21: 3}, conflicting: [][2]int{{20, 1}, {21, 1}}, members: []int{21}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.change != nil {
				row.change(row.prs)
			}
			for i := range row.prs {
				if place, set := row.places[row.prs[i].Number]; set {
					setBoardRank(&row.prs[i], "INFRA", fmt.Sprintf("r%03d-%03d", place, row.prs[i].Number))
				}
			}
			in := windowRead(row.prs, row.conflicting...)
			in.Mode, in.Snapshot.Rules = row.mode, cutOverRules()
			g := mergebot.Build(in)
			if got := mergebot.GroupConversionsForTest(g); !slices.Equal(botMembers(g), row.members) || fmt.Sprint(got) != fmt.Sprint(row.want) {
				t.Fatalf("the group holds %v and names the chains %v to make GitHub stacks of; want %v and %v\nleft out:\n%s\nverdicts:\n%s",
					botMembers(g), got, row.members, row.want, leftOutText(g.LeftOut), verdictKinds(in.Evaluation))
			}
		})
	}
}

func verdictKinds(e mergewindow.Evaluation) string {
	var out strings.Builder
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			fmt.Fprintf(&out, "#%d kind %d holders %v: %s\n", v.Number, v.Kind, v.Holders, v.Line)
		}
	}
	return out.String()
}

// TestMergeBotMakesAGitHubStackOfAChainThatWaitsOnlyForItsReviewDecision: in land mode the bot makes
// a GitHub stack of a chain whose layers made by hand wait only for the review decision GitHub
// gives a layer of a stack, as soon as the window's judgement says so, and starts no staging from
// that judgement; once the window reads the stack and GitHub's approval under the trunk's rules,
// the chain is one unit, staged whole, and lands with one merge call on its top layer.
func TestMergeBotMakesAGitHubStackOfAChainThatWaitsOnlyForItsReviewDecision(t *testing.T) {
	t.Parallel()
	r, g := newEarlyConversionRig(t, mergebot.ModeLand)
	r.judge(t)
	if got, want := g.stackCalls(), []string{"read stack #1", "create stack [1 2 3]"}; !slices.Equal(got, want) {
		t.Fatalf("the stack calls = %v, want %v; logs=%s", got, want, r.logs.String())
	}
	requireBotGroup(t, r, []int{1}, 2, 3)
	r.b.Step(t.Context())
	if all := r.all(t); len(all) != 0 || len(stackCalls(g)) != 1 {
		t.Fatalf("at the judgement that made the stack the bot staged %+v and wrote %v; want no staging until the window reads the stack", all, stackCalls(g))
	}
	readConvertedStack(t, r, g)
	r.judge(t)
	requireBotGroup(t, r, []int{1, 2, 3})
	if all := r.all(t); len(all) != 1 || !slices.Equal(stagedNumbers(all[0]), []int{1, 2, 3}) {
		t.Fatalf("once the window read the stack the bot staged %+v; want one staging of [1 2 3]", all)
	}
	r.finish(r.first(t), nil)
	landHandStack(t, r, g)
	if got, want := g.merges(), []string{"merge-async #3 head-3"}; !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("merges = %v, want %v; staging=%+v failure=%q", got, want, r.first(t), landingFailure(t, r))
	}
	if got := stackCalls(g); !slices.Equal(got, []string{"create stack [1 2 3]"}) {
		t.Fatalf("the stack writes = %v, want the one stack made before the staging", got)
	}
}

// TestMergeBotLandingStopsWhereAPersonUnstackedAChainTheBotMadeAStackOf: where a person unstacks a
// staged chain, which the bot made a GitHub stack of before the staging, before its merge, the
// landing makes no stack of it again, merges nothing and stops.
func TestMergeBotLandingStopsWhereAPersonUnstackedAChainTheBotMadeAStackOf(t *testing.T) {
	t.Parallel()
	r, g := newEarlyConversionRig(t, mergebot.ModeLand)
	r.judge(t)
	readConvertedStack(t, r, g)
	r.judge(t)
	r.finish(r.first(t), nil)
	g.mu.Lock()
	delete(g.stacks, 3)
	g.mu.Unlock()
	for _, n := range []int{2, 3} {
		awaitLayer(r, n, fmt.Sprintf("head-%d", n))
	}
	g.pending = 1
	r.landSteps(t, g, 6)
	if failure := landingFailure(t, r); landed(t, r) || !strings.Contains(failure, "a person unstacked [1 2 3]") || len(g.merges()) != 0 || len(stackCalls(g)) != 1 {
		t.Fatalf("after a person unstacked the staged chain: landed=%t failure=%q merges=%v stack writes=%v; want the landing stopped for that, no merge and no stack made again",
			landed(t, r), failure, g.merges(), stackCalls(g))
	}
}

// TestMergeBotMakesNoGitHubStackEarlyOutsideLandMode: in stage, print and drain mode the bot makes
// no GitHub stack of a chain whose layers made by hand wait for their review decision, and the group
// leaves those layers out for that decision not read.
func TestMergeBotMakesNoGitHubStackEarlyOutsideLandMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModePrint, mergebot.Drain("d1")} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, g := newEarlyConversionRig(t, mode)
			r.judge(t)
			r.b.Step(t.Context())
			if calls := g.stackCalls(); len(calls) != 0 {
				t.Fatalf("in %s mode the bot made the stack calls %v", mode, calls)
			}
			if mode == mergebot.ModeStage || mode == mergebot.ModePrint {
				requireBotGroup(t, r, []int{1}, 2, 3)
			}
		})
	}
}

// TestMergeBotAChainItMadeAGitHubStackOfStaysOneThatDoesNotMerge: a chain the bot made a GitHub stack
// of, which then does not land, stays a GitHub stack: its layers read ready under GitHub's approval
// and their checks, and the group holds it as one unit. A person can unstack it, and its layers wait
// for their review decision again, or merge it, and the bot writes nothing to GitHub for it.
func TestMergeBotAChainItMadeAGitHubStackOfStaysOneThatDoesNotMerge(t *testing.T) {
	t.Parallel()
	converted := func(t *testing.T) (*stagingRig, *landingGitHub) {
		t.Helper()
		r, g := newEarlyConversionRig(t, mergebot.ModeLand)
		r.judge(t)
		r.b.Modes[stagingRepo], r.group.Mode = mergebot.ModeStage, mergebot.ModeStage
		readConvertedStack(t, r, g)
		r.judge(t)
		requireBotGroup(t, r, []int{1, 2, 3})
		for _, p := range r.readiness.Snapshot.PullRequests {
			if p.Stack == nil || p.Stack.Number != 1001 || p.GitHubReadiness.HeadChecks == nil || len(p.GitHubReadiness.HeadChecks.Contexts) == 0 {
				t.Fatalf("#%d reads the stack %+v and the checks %+v; want the stack 1001 and its checks", p.Number, p.Stack, p.GitHubReadiness.HeadChecks)
			}
		}
		return r, g
	}
	t.Run("unstacked", func(t *testing.T) {
		t.Parallel()
		r, g := converted(t)
		g.mu.Lock()
		delete(g.stacks, 3)
		g.stackTouched = true
		g.mu.Unlock()
		g.readStacks(&r.readiness.Snapshot)
		for _, n := range []int{2, 3} {
			awaitLayer(r, n, fmt.Sprintf("head-%d", n))
		}
		r.judge(t)
		requireBotGroup(t, r, []int{1}, 2, 3)
		if got := stackCalls(g); !slices.Equal(got, []string{"create stack [1 2 3]"}) || len(g.merges()) != 0 {
			t.Fatalf("after a person unstacked the chain the bot wrote the stack calls %v and merged %v", got, g.merges())
		}
	})
	t.Run("merged", func(t *testing.T) {
		t.Parallel()
		r, g := converted(t)
		g.mu.Lock()
		for _, n := range []int{1, 2, 3} {
			g.pulls[n].merged, g.pulls[n].closed = true, true
		}
		g.mu.Unlock()
		r.readiness.Snapshot.PullRequests, r.readiness.Evaluation.Admissions, r.readiness.Evaluation.Heads = nil, nil, nil
		before := len(g.calls)
		r.judge(t)
		r.b.Step(t.Context())
		if wrote := slices.DeleteFunc(slices.Clone(g.calls[before:]), func(c string) bool { return strings.HasPrefix(c, "read ") }); len(wrote) != 0 {
			t.Fatalf("after a person merged the stack the bot called GitHub with %v", wrote)
		}
	})
}

// TestMergeBotMakesNoGitHubStackAgainOfAChainAPersonUnstacked: after a person unstacks a chain the
// bot made a GitHub stack of, the bot makes no stack of that chain again, also after a restart and
// after a layer is added above it, until a head of the chain changes; then it makes one at the new
// heads.
func TestMergeBotMakesNoGitHubStackAgainOfAChainAPersonUnstacked(t *testing.T) {
	t.Parallel()
	r, g := newEarlyConversionRig(t, mergebot.ModeLand)
	r.tokens.err = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE")
	r.judge(t)
	g.mu.Lock()
	delete(g.stacks, 3)
	g.mu.Unlock()
	r.judge(t)
	r.b = restartedBot(r)
	r.judge(t)
	addAwaitingLayer(r, g, 4)
	r.judge(t)
	if got := stackCalls(g); !slices.Equal(got, []string{"create stack [1 2 3]"}) {
		t.Fatalf("after a person unstacked the chain at the same heads the bot wrote the stack calls %v; want only the first", got)
	}
	if !strings.Contains(r.logs.String(), "a person unstacked it") {
		t.Fatalf("the bot did not say why it makes no stack again: %s", r.logs.String())
	}
	g.mu.Lock()
	g.pulls[3].head = "head-3b"
	g.mu.Unlock()
	awaitLayer(r, 3, "head-3b")
	awaitLayer(r, 4, "head-4")
	r.judge(t)
	if got, want := stackCalls(g), []string{"create stack [1 2 3]", "create stack [1 2 3 4]"}; !slices.Equal(got, want) {
		t.Fatalf("after #3's head changed the bot wrote the stack calls %v, want %v; logs=%s", got, want, r.logs.String())
	}
}

func addAwaitingLayer(r *stagingRig, g *landingGitHub, number int) {
	head := fmt.Sprintf("head-%d", number)
	g.mu.Lock()
	g.pulls[number] = &landingPull{head: head, base: fmt.Sprintf("branch-%d", number-1)}
	g.mu.Unlock()
	p := readyPull(number, 1)
	p.Head, p.StackKnown, p.Rank.HasIssue = head, true, false
	r.readiness.Snapshot.PullRequests = append(r.readiness.Snapshot.PullRequests, p)
	awaitLayer(r, number, head)
}

// TestMergeBotMakesAGitHubStackOfAChainWhoseBottomTheWindowHoldsOnlyForItsLayers: #20 conflicts
// with #1, the ready bottom of main <- #1 <- #2 <- #3 made by hand, and the window judges them as it
// does. Where #2 and #3 rank above #20 and #20 above #1, the window holds #1 for #20 and cannot judge
// #20 until GitHub gives #2 and #3 their review decisions, which it gives only in a GitHub stack; in
// land mode the bot makes that stack, and after a person unstacks it, makes none again at the same
// heads. Where #20 ranks above every layer, its verdict waits on none of them, and the bot makes no
// stack of the chain the window holds for #20.
func TestMergeBotMakesAGitHubStackOfAChainWhoseBottomTheWindowHoldsOnlyForItsLayers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		places    map[int]int
		outside   mergewindow.VerdictKind
		want      []string
		unstacked bool
	}{
		{"held only for a pull request whose verdict waits on the chain's layers", map[int]int{1: 40, 2: 5, 3: 6, 20: 20}, mergewindow.NotJudged,
			[]string{"read stack #1", "create stack [1 2 3]"}, true},
		{"held by a pull request ranked above the chain's layers", map[int]int{1: 40, 2: 50, 3: 51, 20: 20}, mergewindow.Free, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newEarlyConversionRig(t, mergebot.ModeLand)
			s := &r.readiness.Snapshot
			p := readyPull(20, 1)
			p.Head, p.StackKnown = "head-20", true
			setStagingGitHubInputs(&p, s.BaseSHA)
			s.PullRequests = append(s.PullRequests, p)
			for i := range s.PullRequests {
				q := &s.PullRequests[i]
				setBoardRank(q, "INFRA", fmt.Sprintf("r%03d-%03d", row.places[q.Number], q.Number))
				q.Rank.HasIssue = true
			}
			r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
				return acceptedIssueResults(), nil
			}
			s.Producer = mergebot.CheckProducer()
			r.readiness.Evaluation = evaluateConflicting(*s, [2]string{"head-20", "head-1"})
			kinds := map[int]mergewindow.VerdictKind{}
			for _, h := range r.readiness.Evaluation.Heads {
				for _, v := range h.PullRequests {
					kinds[v.Number] = v.Kind
				}
			}
			if kinds[1] != mergewindow.Held || kinds[20] != row.outside {
				t.Fatalf("UNKNOWN: the window judges #1 kind %d and #20 kind %d; want #1 held (%d) and #20 kind %d, or this cannot see the rule: %q",
					kinds[1], kinds[20], mergewindow.Held, row.outside, verdictKinds(r.readiness.Evaluation))
			}
			r.judge(t)
			if got := g.stackCalls(); !slices.Equal(got, row.want) {
				t.Fatalf("the stack calls = %v, want %v; group=%+v logs=%s", got, row.want, lastBotGroup(t, r), r.logs.String())
			}
			if !row.unstacked {
				return
			}
			g.mu.Lock()
			delete(g.stacks, 3)
			g.mu.Unlock()
			r.judge(t)
			if got := stackCalls(g); !slices.Equal(got, []string{"create stack [1 2 3]"}) || !strings.Contains(r.logs.String(), "a person unstacked it") {
				t.Fatalf("after a person unstacked the chain at the same heads the bot wrote the stack calls %v; want only the first, and the reason logged: %s", got, r.logs.String())
			}
		})
	}
}

// TestMergeBotReadsAChainItMadeAStackOfAsUnstackedOnlyWhereGitHubNoLongerHoldsIt: a chain the bot
// recorded making a stack of counts as unstacked by a person where it shares at least its two lowest
// layers, at their heads, with the chain at hand, and GitHub's stack no longer starts with those
// layers. A record that a longer record extends at the same heads counts for nothing, so a head
// changed above it is a change of the chain.
func TestMergeBotReadsAChainItMadeAStackOfAsUnstackedOnlyWhereGitHubNoLongerHoldsIt(t *testing.T) {
	t.Parallel()
	chain := func(layers ...string) []mergebot.Member {
		var out []mergebot.Member
		for _, l := range layers {
			var m mergebot.Member
			if _, err := fmt.Sscanf(strings.Replace(l, "@", " ", 1), "%d %s", &m.Number, &m.Head); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		return out
	}
	made := [][]mergebot.Member{chain("1@a", "2@b", "3@c")}
	for _, row := range []struct {
		name      string
		recorded  [][]mergebot.Member
		chain     []mergebot.Member
		open      []int
		unstacked bool
	}{
		{"the same chain in no stack", made, chain("1@a", "2@b", "3@c"), nil, true},
		{"the same chain in its stack", made, chain("1@a", "2@b", "3@c"), []int{1, 2, 3}, false},
		{"a layer added above, in no stack", made, chain("1@a", "2@b", "3@c", "4@d"), nil, true},
		{"a layer added above the stack the bot made", made, chain("1@a", "2@b", "3@c", "4@d"), []int{1, 2, 3}, false},
		{"the top layer taken off, in no stack", made, chain("1@a", "2@b"), nil, true},
		{"a stack a person made of the two lowest layers", made, chain("1@a", "2@b", "3@c"), []int{1, 2}, true},
		{"the top layer's head changed", made, chain("1@a", "2@b", "3@x"), nil, false},
		{"the bottom layer's head changed", made, chain("1@x", "2@b", "3@c"), nil, false},
		{"one layer shared", [][]mergebot.Member{chain("1@a", "2@x")}, chain("1@a", "2@b", "3@c"), nil, false},
		{"a head changed above a record that a longer record extends", [][]mergebot.Member{chain("1@a", "2@b"), chain("1@a", "2@b", "3@c")},
			chain("1@a", "2@b", "3@x"), nil, false},
		{"the chain of the longer record, in no stack", [][]mergebot.Member{chain("1@a", "2@b"), chain("1@a", "2@b", "3@c")},
			chain("1@a", "2@b", "3@c"), nil, true},
		{"nothing recorded", nil, chain("1@a", "2@b", "3@c"), nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := mergebot.UnstackedChainForTest(row.recorded, row.chain, row.open); got != row.unstacked {
				t.Fatalf("recorded %v, chain %v, open %v: unstacked = %t, want %t", row.recorded, row.chain, row.open, got, row.unstacked)
			}
		})
	}
}

// TestMergeBotAsksGitHubForAStackGitHubRefusedOnlyAtOtherHeads: where GitHub refuses to make a stack
// of the chain, the bot asks again only once a head of the chain changes.
func TestMergeBotAsksGitHubForAStackGitHubRefusedOnlyAtOtherHeads(t *testing.T) {
	t.Parallel()
	r, g := newEarlyConversionRig(t, mergebot.ModeLand)
	r.tokens.err = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE")
	g.refuseStack = "Validation Failed"
	r.judge(t)
	r.judge(t)
	if got := stackCalls(g); !slices.Equal(got, []string{"create stack [1 2 3]"}) {
		t.Fatalf("after GitHub refused the stack the bot wrote the stack calls %v; want the one GitHub refused", got)
	}
	g.mu.Lock()
	g.refuseStack = ""
	g.pulls[2].head = "head-2b"
	g.mu.Unlock()
	awaitLayer(r, 2, "head-2b")
	awaitLayer(r, 3, "head-3")
	r.judge(t)
	if got, want := stackCalls(g), []string{"create stack [1 2 3]", "create stack [1 2 3]"}; !slices.Equal(got, want) {
		t.Fatalf("after #2's head changed the bot wrote the stack calls %v, want %v; logs=%s", got, want, r.logs.String())
	}
}

// TestMergeBotStartsNoStagingInAStepThatCouldNotMakeTheGitHubStackOfAChain: where another process
// holds the merge-window lease, or the window's input changed since its judgment, the bot makes no
// GitHub stack of a chain that waits only for its review decision, and starts no staging of the
// ready unit below it in that step; once it holds the lease at the judgment's input, it makes the
// stack.
func TestMergeBotStartsNoStagingInAStepThatCouldNotMakeTheGitHubStackOfAChain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		block func(*testing.T, *stagingRig) func()
	}{
		{"another process holds the lease", func(_ *testing.T, r *stagingRig) func() {
			lease := r.b.WindowLease
			r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
			return func() { r.b.WindowLease = lease }
		}},
		{"the window's input changed", func(t *testing.T, r *stagingRig) func() {
			if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='a newer pass' where repo=$1`, stagingRepo); err != nil {
				t.Fatal(err)
			}
			return func() {
				if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='' where repo=$1`, stagingRepo); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newEarlyConversionRig(t, mergebot.ModeLand)
			unblock := row.block(t, r)
			r.judge(t)
			r.b.Step(t.Context())
			if all, calls := r.all(t), stackCalls(g); len(all) != 0 || len(calls) != 0 {
				t.Fatalf("with the stack unmade the bot staged %+v and wrote %v; want no staging and no stack call in that step", all, calls)
			}
			unblock()
			r.b.Step(t.Context())
			if all, calls := r.all(t), stackCalls(g); len(all) != 0 || !slices.Equal(calls, []string{"create stack [1 2 3]"}) {
				t.Fatalf("once it could, the bot staged %+v and wrote %v; want the stack made and no staging", all, calls)
			}
		})
	}
}

// TestMergeBotRecordsAWholeGitHubStackOfTheChainItFindsAsOneItMade: where GitHub already holds the
// whole chain in a stack when the bot would make one, as after a stack call whose record was lost,
// the bot records the chain as one it made, so after a person unstacks it the bot makes no stack of
// it again at the same heads.
func TestMergeBotRecordsAWholeGitHubStackOfTheChainItFindsAsOneItMade(t *testing.T) {
	t.Parallel()
	r, g := newEarlyConversionRig(t, mergebot.ModeLand)
	r.tokens.err = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE")
	g.mu.Lock()
	g.stacks[3] = []int{1, 2, 3}
	g.mu.Unlock()
	r.judge(t)
	g.mu.Lock()
	delete(g.stacks, 3)
	g.mu.Unlock()
	r.judge(t)
	if got := stackCalls(g); len(got) != 0 || !strings.Contains(r.logs.String(), "a person unstacked it") {
		t.Fatalf("after a person unstacked the stack the bot found whole, the bot wrote the stack calls %v; want none, for a person unstacked it; logs=%s", got, r.logs.String())
	}
}
