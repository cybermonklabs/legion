package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// githubStack is a GitHub stack of n ready layers numbered from first, read now as stack first
// with trunk main: its bottom is based on main and each layer above on the head branch of the
// layer below. Every layer has one priority, so their board ranks order them by number.
func githubStack(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		p := readyPull(first+i, 1)
		p.Stack, p.StackKnown = &mergewindow.StackPlace{Number: first, Trunk: botBranch}, true
		if i > 0 {
			p.BaseRef = prs[i-1].HeadRef
			setStagingGitHubInputs(&p, prs[i-1].Head)
			p.GitHubReadiness.Rules.Ref = botBranch
		}
		prs[i] = p
	}
	return prs
}

// plainPulls is n ready pull requests numbered from first, based on main and read in no stack.
func plainPulls(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		prs[i] = readyPull(first+i, 1)
		prs[i].StackKnown = true
	}
	return prs
}

// numbers is first to last, ascending.
func numbers(first, last int) []int {
	var out []int
	for n := first; n <= last; n++ {
		out = append(out, n)
	}
	return out
}

// windowRead is one pass of the window over prs as the bot reads it, at N = 8: the window
// evaluates the snapshot with each conflict question answered clean but those between the heads
// of a pair of conflicting numbers, which conflict, and every issue's results pass.
func windowRead(prs []mergewindow.PullRequest, conflicting ...[2]int) mergebot.Input {
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired, PullRequests: prs}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		verdict, files := conflicts.VerdictClean, []string(nil)
		for _, pair := range conflicting {
			a, b := botHead(pair[0]), botHead(pair[1])
			if q.Head == a && q.Protected == b || q.Head == b && q.Protected == a {
				verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
			}
		}
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModeStage, Snapshot: s, Evaluation: mergewindow.Evaluate(s, answers),
		Results: map[int]mergebot.IssueResults{}, Size: 8}
	for _, p := range prs {
		in.Results[p.Number] = mergebot.IssueResults{Read: true}
	}
	return in
}

// windowPass is windowRead with no conflict, and fails t unless the window frees each pull
// request, so a case judges the bot's group and not the window's verdicts.
func windowPass(t *testing.T, prs []mergewindow.PullRequest) mergebot.Input {
	t.Helper()
	in := windowRead(prs)
	for _, p := range prs {
		if !slices.ContainsFunc(in.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == p.Number && a.Kind == mergewindow.Free }) {
			t.Fatalf("the window does not free #%d: %+v", p.Number, in.Evaluation.Admissions)
		}
	}
	return in
}

// requireGroup fails t unless g applies members in that order and leaves out exactly want.
func requireGroup(t *testing.T, g mergebot.Group, members []int, want []mergebot.LeftOut) {
	t.Helper()
	if !slices.Equal(botMembers(g), members) || !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group applies %v and leaves out\n%v\nwant %v and\n%v", botMembers(g), leftOutText(g.LeftOut), members, leftOutText(want))
	}
}

// rows is a left-out row with reason for each of numbers, in that order, at its head and rank
// in prs.
func rows(prs []mergewindow.PullRequest, reason mergebot.LeftOutReason, numbers ...int) []mergebot.LeftOut {
	var out []mergebot.LeftOut
	for _, n := range numbers {
		i := slices.IndexFunc(prs, func(p mergewindow.PullRequest) bool { return p.Number == n })
		out = append(out, mergebot.LeftOut{Number: n, Head: prs[i].Head, Rank: prs[i].Rank, Reason: reason})
	}
	return out
}

// stackCase is one pass of the window over plain pull requests and GitHub stacks, in rank order,
// and the group the bot builds of it.
type stackCase struct {
	name    string
	prs     []mergewindow.PullRequest
	members []int
	beyond  []int
}

func runStackCases(t *testing.T, cases []stackCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := mergebot.Build(windowPass(t, c.prs))
			requireGroup(t, g, c.members, rows(c.prs, mergebot.LeftOutBeyondSize, c.beyond...))
		})
	}
}

// A stack's unit, its layers from the lowest unmerged one up to the highest ready one, goes into
// one group whole: at N = 8 a unit goes in while the group then holds at most 12, so no group
// boundary splits a unit of 2, 5 or 9 layers, and a unit of 14 is a group of its own. A bot that
// splits a unit at N, its lower layers in and its upper layers waiting, fails each case.
func TestMergeBotStackKeepsEachUnitWholeAtN(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "a unit of 5 after 6 plain pull requests", prs: append(plainPulls(1, 6), githubStack(7, 5)...), members: numbers(1, 11)},
		{name: "a unit of 2 after 8 plain pull requests", prs: append(plainPulls(1, 8), githubStack(9, 2)...), members: numbers(1, 10)},
		{name: "a unit of 9 alone", prs: githubStack(1, 9), members: numbers(1, 9)},
		{name: "a unit of 14 as a group of its own", prs: append(githubStack(1, 14), plainPulls(15, 1)...), members: numbers(1, 14), beyond: []int{15}},
	})
}

// A plain pull request goes into a group only while the group then holds at most N = 8, also
// after a unit took the group past 8. A bot that gives a plain pull request a unit's room of 12
// fails.
func TestMergeBotStackTakesAPlainPullRequestOnlyWithinN(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "plain pull requests after a unit of 2", prs: append(githubStack(1, 2), plainPulls(3, 10)...), members: numbers(1, 8), beyond: numbers(9, 12)},
		{name: "a plain pull request after a unit past N", prs: slices.Concat(plainPulls(1, 7), githubStack(8, 2), plainPulls(10, 1)), members: numbers(1, 9), beyond: []int{10}},
	})
}

// A group holds more than 12 pull requests at N = 8 only as one unit: a unit that would take a
// group of other pull requests past 12 closes it and starts the next. A bot that builds a group of
// more than 12 that is not one unit fails.
func TestMergeBotStackHoldsMoreThanTwelveOnlyAsOneUnit(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "a unit of 9 after a unit of 5", prs: append(githubStack(1, 5), githubStack(6, 9)...), members: numbers(1, 5), beyond: numbers(6, 14)},
		{name: "a unit of 14 after a plain pull request", prs: append(plainPulls(1, 1), githubStack(2, 14)...), members: []int{1}, beyond: numbers(2, 15)},
		{name: "a unit of 5 after 8 plain pull requests", prs: append(plainPulls(1, 8), githubStack(9, 5)...), members: numbers(1, 8), beyond: numbers(9, 13)},
		{name: "a unit of 5 after 7 plain pull requests", prs: append(plainPulls(1, 7), githubStack(8, 5)...), members: numbers(1, 12)},
		{name: "a unit of 9 after 2 plain pull requests", prs: append(plainPulls(1, 2), githubStack(3, 9)...), members: numbers(1, 11)},
		{name: "a unit of 9 after 4 plain pull requests", prs: append(plainPulls(1, 4), githubStack(5, 9)...), members: numbers(1, 4), beyond: numbers(5, 13)},
	})
}

// The first unit that does not go in closes the group and starts the next one: no lower-ranked
// pull request or unit fills the room the closed group leaves. A bot that fills it with the plain
// pull request or the unit of 2 after the unit of 9 fails.
func TestMergeBotStackLeavesNoRoomForALowerRankedUnit(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "after a unit of 9 that does not go in", prs: slices.Concat(plainPulls(1, 7), githubStack(8, 9), plainPulls(17, 1), githubStack(18, 2)),
			members: numbers(1, 7), beyond: numbers(8, 19)},
	})
}

// A unit ends below the first layer that is not ready: that layer is left out by its own reason,
// each layer above it waits for the layer below it, and the layers below it go in. A bot that
// takes a layer above a layer that is not ready fails.
func TestMergeBotStackTakesNoLayerAboveALayerThatIsNotReady(t *testing.T) {
	t.Parallel()
	prs := append(githubStack(1, 5), plainPulls(6, 1)...)
	prs[2].SuccessfulChecks = slices.DeleteFunc(slices.Clone(prs[2].SuccessfulChecks), func(c string) bool { return c == mergebot.CIOKCheck })
	in := windowPass(t, prs)
	want := slices.Concat(rows(prs, mergebot.LeftOutCIOKNotPassed, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
	want[1].Behind, want[2].Behind = 3, 4
	requireGroup(t, mergebot.Build(in), []int{1, 2, 6}, want)
}

// A layer that leaves takes every layer above it out of the group, and the layers below it stay,
// whatever it leaves for: its own failure, a conflict or a stale stack (a head the staging
// excluded), a fact that no longer holds, an explicit hold by the window, or a return to draft. The
// next group holds the layers below it and leaves each layer above it waiting for the layer below
// it, and the staging that runs once more from the last group's members holds the layers below
// it. A bot that keeps a layer above the departed one, or drops a layer below it, fails.
func TestMergeBotStackALayerThatLeavesTakesEveryLayerAboveIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name   string
		leave  func(*mergebot.Input)
		reason mergebot.LeftOutReason
	}{
		{"its own failure, a conflict or a stale stack", func(in *mergebot.Input) { in.Excluded = map[int][]string{3: {botHead(3)}} }, mergebot.LeftOutLeftStaging},
		{"not ready", func(in *mergebot.Input) {
			in.Snapshot.PullRequests[2].SuccessfulChecks = []string{"pr-title", "legion-verdict"}
		}, mergebot.LeftOutCIOKNotPassed},
		{"held", func(in *mergebot.Input) { setKind(in, 3, mergewindow.Held) }, mergebot.LeftOutHeld},
		{"a draft", func(in *mergebot.Input) { in.Snapshot.PullRequests[2].Draft = true }, mergebot.LeftOutDraft},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			prs := append(githubStack(1, 5), plainPulls(6, 1)...)
			in := windowPass(t, prs)
			path.leave(&in)
			want := slices.Concat(rows(prs, path.reason, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
			want[1].Behind, want[2].Behind = 3, 4
			requireGroup(t, mergebot.Build(in), []int{1, 2, 6}, want)
		})
	}
	t.Run("the staging that runs once more", func(t *testing.T) {
		t.Parallel()
		prs := append(githubStack(1, 5), plainPulls(6, 1)...)
		last := mergebot.Build(windowPass(t, prs))
		requireGroup(t, last, numbers(1, 6), nil)
		selected := mergebot.SelectStagingCandidates(last.Members, last, map[int][]string{3: {botHead(3)}}, nil)
		var got []int
		for _, m := range selected.Members {
			got = append(got, m.Number)
		}
		if !slices.Equal(got, []int{1, 2, 6}) {
			t.Fatalf("the staging that runs once more holds %v, want [1 2 6]: the layers below #3 stay and the layers above it leave", got)
		}
	})
	// Through the real window: a layer the window holds by a higher-ranked conflict has no
	// admission, and neither have the layers above it, so none of the three goes in and none has a
	// row; a draft layer has no admission either, and the layers above it wait for it. Either way
	// the layers below go in and the layers above do not.
	for _, real := range []struct {
		name    string
		read    func() mergebot.Input
		members []int
		waits   bool
	}{
		{"held by a higher-ranked conflicting pull request, in the window", func() mergebot.Input {
			higher := readyPull(9, 0)
			higher.StackKnown = true
			return windowRead(slices.Concat(githubStack(1, 5), plainPulls(6, 1), []mergewindow.PullRequest{higher}), [2]int{3, 9})
		}, []int{9, 1, 2, 6}, false},
		{"a draft, in the window", func() mergebot.Input {
			prs := append(githubStack(1, 5), plainPulls(6, 1)...)
			prs[2].Draft = true
			return windowRead(prs)
		}, []int{1, 2, 6}, true},
	} {
		t.Run(real.name, func(t *testing.T) {
			t.Parallel()
			in := real.read()
			var want []mergebot.LeftOut
			if real.waits {
				want = rows(in.Snapshot.PullRequests, mergebot.LeftOutWaitsForLayer, 4, 5)
				want[0].Behind, want[1].Behind = 3, 4
			}
			requireGroup(t, mergebot.Build(in), real.members, want)
		})
	}
}

// setKind makes the window's admission of number one of kind.
func setKind(in *mergebot.Input, number int, kind mergewindow.VerdictKind) {
	for i := range in.Evaluation.Admissions {
		if in.Evaluation.Admissions[i].Number == number {
			in.Evaluation.Admissions[i].Kind = kind
		}
	}
}

// A pull request whose trunk is another branch is not the bot's: one based on another pull
// request's head branch that GitHub reads in no stack, which the window gives a verdict as it
// gives every open pull request one, gets no place and no row; and a layer whose stack, as read
// now, gives it no run down to main (its lower layer read now in another GitHub stack) is left out
// with its stack not read. A bot that takes either as a layer of the pull request below it fails.
func TestMergeBotStackTakesNoPullRequestWhoseTrunkIsAnotherBranch(t *testing.T) {
	t.Parallel()
	t.Run("based on another pull request's branch, in no stack", func(t *testing.T) {
		t.Parallel()
		prs := plainPulls(1, 2)
		prs[1].BaseRef = prs[0].HeadRef
		in := windowPass(t, prs[:1])
		in.Snapshot.PullRequests = prs
		in.Evaluation.Admissions = append(in.Evaluation.Admissions, freeAdmission(prs[1]))
		in.Results[2] = mergebot.IssueResults{Read: true}
		requireGroup(t, mergebot.Build(in), []int{1}, nil)
	})
	// The window gives that pull request no admission (it lands on no trunk the window frees), so
	// the case above hands Build one to show that Build refuses it by its own trunk read too.
	t.Run("based on another pull request's branch, in no stack, in the window", func(t *testing.T) {
		t.Parallel()
		prs := plainPulls(1, 2)
		prs[1].BaseRef = prs[0].HeadRef
		requireGroup(t, mergebot.Build(windowRead(prs)), []int{1}, nil)
	})
	t.Run("a layer whose lower layer is read now in another stack", func(t *testing.T) {
		t.Parallel()
		prs := githubStack(1, 2)
		prs[0].Stack = &mergewindow.StackPlace{Number: 9, Trunk: botBranch}
		in := windowPass(t, prs)
		want := rows(prs, mergebot.LeftOutFactNotRead, 2)
		want[0].Fact = mergebot.LeftOutFactStack
		requireGroup(t, mergebot.Build(in), []int{1}, want)
	})
}
