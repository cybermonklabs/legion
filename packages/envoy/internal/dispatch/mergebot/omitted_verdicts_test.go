package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestWithTheBotOnTheGroupKeepsTheWindowsLineForEachPullRequestItOmits: the bot builds its group
// from a window pass of a snapshot with bot facts, as the evaluator gives one whenever the bot is
// on (Snapshot.Bot). That pass judges every pull request of the snapshot, a draft and one that
// lands on another trunk among them, so the group's evidence (Group.Verdicts) for each pull
// request it is asked about (Input.EvidenceFor) and omits is the window's line at its head, with
// no snapshot fact, and the group keeps no evidence for its members or its rows left out. The
// control: without bot facts the window gives the pull request on another trunk no verdict.
func TestWithTheBotOnTheGroupKeepsTheWindowsLineForEachPullRequestItOmits(t *testing.T) {
	t.Parallel()
	const otherTrunk = 3
	prs := readyPulls(4)
	prs[1].Draft = true
	prs[otherTrunk-1].BaseRef, prs[otherTrunk-1].StackKnown = "release/#42", true
	in := botInput(prs, 4)
	judged := func(e mergewindow.Evaluation) map[int]mergewindow.PullRequestVerdict {
		verdicts := map[int]mergewindow.PullRequestVerdict{}
		for _, h := range e.Heads {
			for _, v := range h.PullRequests {
				if v.Kind != mergewindow.MergeGroup && v.Line != "" {
					verdicts[v.Number] = v
				}
			}
		}
		return verdicts
	}
	if _, found := judged(mergewindow.Evaluate(in.Snapshot, nil))[otherTrunk]; found {
		t.Fatalf("control: without bot facts the window judged #%d, which lands on another trunk", otherTrunk)
	}
	in.Snapshot.Bot = &mergewindow.BotFacts{}
	in.Evaluation = mergewindow.Evaluate(in.Snapshot, nil)
	verdicts := judged(in.Evaluation)
	for _, p := range prs {
		if _, found := verdicts[p.Number]; !found {
			t.Fatalf("with bot facts the window gave #%d (draft %t, base %s) no verdict with a line: %+v", p.Number, p.Draft, p.BaseRef, in.Evaluation.Heads)
		}
		in.EvidenceFor = append(in.EvidenceFor, p.Number)
	}
	g := mergebot.Build(in)
	kept := map[int]bool{}
	for _, m := range g.Members {
		kept[m.Number] = true
	}
	for _, l := range g.LeftOut {
		kept[l.Number] = true
	}
	var want []mergebot.WindowVerdict
	for _, p := range prs {
		if v := verdicts[p.Number]; !kept[p.Number] {
			want = append(want, mergebot.WindowVerdict{Number: p.Number, Head: p.Head, Line: v.Line, Named: v.Named})
		}
	}
	if !slices.ContainsFunc(want, func(v mergebot.WindowVerdict) bool { return v.Number == otherTrunk }) {
		t.Fatalf("control: the group holds #%d as a member or a row left out: %v, %+v", otherTrunk, botMembers(g), g.LeftOut)
	}
	if !slices.EqualFunc(g.Verdicts, want, func(x, y mergebot.WindowVerdict) bool {
		return x.Number == y.Number && x.Head == y.Head && x.Line == y.Line && x.Fact == y.Fact && x.Trunk == y.Trunk &&
			x.DefaultBranch == y.DefaultBranch && slices.Equal(x.Named, y.Named)
	}) {
		t.Fatalf("the group's evidence is\n%+v\nwant the window's line for each pull request it omits\n%+v", g.Verdicts, want)
	}
}
