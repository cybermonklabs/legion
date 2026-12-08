package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Check c-ready. Of pull requests that differ in one fact each, only the one where every fact of
// R1 holds at its current head goes into a group: a success at the current head for ci-ok and for
// each required check but the bot's own, GitHub's MERGEABLE answer, an approval at the head, the
// issue's acceptance and before_merge results passing, and no explicit hold. Each one the group
// leaves out is recorded with its rank and the code of the one fact that keeps it out, never words
// (mergebot.LeftOut).
//
// Nothing a tree writes reaches this rule: the bot reads the facts of the pull request, its
// issue's results and the window's admission, and no comment of any kind, so a READY line on an
// issue is no part of the question.
func TestMergeBotReadyTakesOnlyAHeadWhereEveryFactHolds(t *testing.T) {
	t.Parallel()
	const old = "head0000000000000000000000000000000old"
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest, *mergebot.Input)
		// want is the record of #7 left out, its number and rank aside; the zero value is #7
		// taken into the group.
		want mergebot.LeftOut
	}{
		{"every fact of R1 holds at its head", func(*mergewindow.PullRequest, *mergebot.Input) {}, mergebot.LeftOut{}},
		{"a READY comment and no approval at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"an approval of an older head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals[0].Commit = old
			p.Approvals[0].Proof = mergewindow.Readiness{}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"an approval of a commit the head carries by forward merges", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals[0].Commit = old
			p.Approvals[0].Proof = mergewindow.Readiness{Ready: true}
		}, mergebot.LeftOut{}},
		{"an explicit hold names it", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.Held
		}, mergebot.LeftOut{Reason: mergebot.LeftOutHeld}},
		{"its tree turned it back to a draft", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Draft = true
		}, mergebot.LeftOut{Reason: mergebot.LeftOutDraft}},
		{"it waits for the queue cap", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.WaitsForCap
		}, mergebot.LeftOut{Reason: mergebot.LeftOutWaitsForCap}},
		{"the window did not judge it", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.NotJudged
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotJudged}},
		{"a failed before_merge result of its issue", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{Read: true, Failing: []string{"c-ready"}}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueResultsNotPassed}},
		{"the results of its issue were not read", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueResultsNotPassed}},
		// A ci-ok still running at the head reports no conclusion, and a head whose settlement
		// holds no run at all reports no check: neither is a success there.
		{"a running ci-ok", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = []string{"pr-title", "legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a missing ci-ok", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a failed ci-ok the repository requires", func(p *mergewindow.PullRequest, in *mergebot.Input) {
			in.Snapshot.RequiredChecks = append([]string{mergebot.CIOKCheck}, botRequired...)
			p.SuccessfulChecks, p.FailedChecks = []string{"pr-title", "legion-verdict"}, []string{mergebot.CIOKCheck}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a required check that has not passed", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = []string{mergebot.CIOKCheck, "pr-title"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a failed required check", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{"legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"the bot's own check failed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{mergewindow.BotCheckRunName}
		}, mergebot.LeftOut{}},
		{"an UNKNOWN mergeable answer", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Mergeable = mergewindow.MergeableUnknown
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotMergeable}},
		{"a CONFLICTING mergeable answer", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Mergeable = mergewindow.MergeableConflicting
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotMergeable}},
		{"its checks were read at an older head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.ChecksHead = old
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"its checks were not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Unread = []string{mergewindow.UnreadChecks}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"its state was not read at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FactsHead = old
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactState}},
		{"its reviews were not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Unread = []string{mergewindow.UnreadReviews}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews}},
		{"the carry of its approval was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals[0].Proof = mergewindow.Readiness{Unread: "the approval carry of #7"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactApprovalCarry}},
		// A pull request whose queue place was not read may already be in the merge queue, and
		// the window frees it to keep its verdict (mergewindow, onItsWayIn): a group must not
		// hold a pull request GitHub may hold already.
		{"its queue place was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Unread = []string{mergewindow.UnreadQueue}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactQueue}},
		// With no queue cap the window frees a pull request whose rank was not read, which has no
		// place in the delivery order and no issue whose results the bot could read.
		{"its rank was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Rank = mergewindow.DeliveryRank{Unread: "the Dispatch issue of #7"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, landedOutcomes(100))
			row.change(&in.Snapshot.PullRequests[0], &in)
			g := mergebot.Build(in)
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 and nothing left out", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Rank = 7, in.Snapshot.PullRequests[0].Rank
			requireLeftOut(t, g, want)
		})
	}
}

// A queued pull request is no candidate for a group: the window answers it Queued, not Free, and
// leaves it off its admission list, and the bot reads the window's admission, not
// mergewindow.Ready, whose "queued" basis is ready whatever else is known. Nothing the bot does
// enters a pull request twice, and it records no reason for one the list does not name.
func TestMergeBotReadyLeavesAQueuedPullRequestToTheQueue(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.Queued, pull.QueueHead = true, pull.Head
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{pull}}
	evaluation := mergewindow.Evaluate(s, nil)
	if len(evaluation.Admissions) != 0 {
		t.Fatalf("the window admits %+v, want none: #7 is in the merge queue", evaluation.Admissions)
	}
	g := mergebot.Build(mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Outcomes: landedOutcomes(100)})
	if len(g.Members) != 0 || len(g.LeftOut) != 0 {
		t.Fatalf("the group holds %v and leaves out %+v, want neither: #7 is in the merge queue", botMembers(g), g.LeftOut)
	}
}

// The admission path, from the window's own evaluation to the bot (check c-ready's case that
// correction 1 adds): a head that is ready but for the bot's own check is admitted by the real
// mergewindow.Evaluate and goes into a group. The bot's check passes on a head only after that
// head's group passed, so a readiness read that counted it could never free the first group.
func TestMergeBotReadyTakesAHeadTheWindowAdmitsWithItsOwnCheckFailed(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.FailedChecks = []string{mergewindow.BotCheckRunName}
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{pull}}
	evaluation := mergewindow.Evaluate(s, nil)
	if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
		t.Fatalf("the window admits %+v, want #7 free with its merge-bot check failed", evaluation.Admissions)
	}
	in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Outcomes: landedOutcomes(100)}
	g := mergebot.Build(in)
	if members := botMembers(g); len(members) != 1 || members[0] != 7 {
		t.Fatalf("the group holds %v, want #7; it left out %+v", members, g.LeftOut)
	}
}

// One pass in which every code the record has leaves out a pull request: the group's LeftOut is
// exactly one row for each, in the order the bot judged them, each with its rank, its code and
// only the field its code names. A code no case produces would fail here, so a new code is a new
// row of this test.
func TestMergeBotReadyRecordsEveryCodeOnce(t *testing.T) {
	t.Parallel()
	// Ten ready pull requests fill a group of 10 (fewer than 100 ended heads), so the eleventh
	// is beyond its size. The others each fail one fact.
	var prs []mergewindow.PullRequest
	for number := 1; number <= 11; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	broken := map[int]func(*mergewindow.PullRequest){
		21: func(p *mergewindow.PullRequest) { p.Approvals = nil },
		22: func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{"pr-title", "legion-verdict"} },
		23: func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{mergebot.CIOKCheck, "pr-title"} },
		24: func(p *mergewindow.PullRequest) { p.Mergeable = mergewindow.MergeableUnknown },
		25: func(*mergewindow.PullRequest) {},
		26: func(p *mergewindow.PullRequest) { p.Draft = true },
		27: func(*mergewindow.PullRequest) {},
		28: func(*mergewindow.PullRequest) {},
		29: func(*mergewindow.PullRequest) {},
		30: func(*mergewindow.PullRequest) {},
		31: func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadReviews} },
	}
	for number := 21; number <= 31; number++ {
		p := readyPull(number, 2)
		broken[number](&p)
		prs = append(prs, p)
	}
	in := botInput(prs, landedOutcomes(50))
	kinds := map[int]mergewindow.VerdictKind{25: mergewindow.Held, 28: mergewindow.WaitsForLayer,
		29: mergewindow.WaitsForCap, 30: mergewindow.NotJudged}
	for i, a := range in.Evaluation.Admissions {
		if kind, ok := kinds[a.Number]; ok {
			in.Evaluation.Admissions[i].Kind = kind
		}
	}
	in.Results[27] = mergebot.IssueResults{Read: true, Failing: []string{"c-ready"}}
	in.Evaluation.Heads = append(in.Evaluation.Heads, mergewindow.HeadVerdict{Head: botHead(28),
		PullRequests: []mergewindow.PullRequestVerdict{{Number: 28, Kind: mergewindow.WaitsForLayer, LowerLayer: 41}}})
	g := mergebot.Build(in)
	rank := func(number int) mergewindow.DeliveryRank {
		for _, p := range in.Snapshot.PullRequests {
			if p.Number == number {
				return p.Rank
			}
		}
		t.Fatalf("no #%d", number)
		return mergewindow.DeliveryRank{}
	}
	// The order the bot judges them in: the window's free admissions first, by rank and then
	// number, and every other admission after them.
	want := []mergebot.LeftOut{
		{Number: 11, Reason: mergebot.LeftOutBeyondSize},
		{Number: 21, Reason: mergebot.LeftOutNotApproved},
		{Number: 22, Reason: mergebot.LeftOutCIOKNotPassed},
		{Number: 23, Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"},
		{Number: 24, Reason: mergebot.LeftOutNotMergeable},
		{Number: 26, Reason: mergebot.LeftOutDraft},
		{Number: 27, Reason: mergebot.LeftOutIssueResultsNotPassed},
		{Number: 31, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews},
		{Number: 25, Reason: mergebot.LeftOutHeld},
		{Number: 28, Reason: mergebot.LeftOutWaitsForLayer, Behind: 41},
		{Number: 29, Reason: mergebot.LeftOutWaitsForCap},
		{Number: 30, Reason: mergebot.LeftOutNotJudged},
	}
	for i := range want {
		want[i].Rank = rank(want[i].Number)
	}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
	}
	codes := map[mergebot.LeftOutReason]bool{}
	for _, out := range g.LeftOut {
		codes[out.Reason] = true
	}
	for _, code := range allLeftOutReasons {
		if !codes[code] {
			t.Errorf("no pull request of the pass was left out for %s", code)
		}
	}
}

func TestMergeBotUsesTheWindowsApprovalCheckAndStillRequiresStrictSuccesses(t *testing.T) {
	t.Parallel()
	check := mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest)
		want   mergebot.LeftOut
	}{
		{"trusted check at the head without reviews", func(*mergewindow.PullRequest) {}, mergebot.LeftOut{}},
		{"another App", func(p *mergewindow.PullRequest) { p.ApprovalCheck.AppID = 8 },
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"another head", func(p *mergewindow.PullRequest) { p.ApprovalCheck.Head = "old" },
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"approval check unread", func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadApprovalCheck} },
			mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactApprovalCheck}},
		{"approval check still running", func(p *mergewindow.PullRequest) { p.ApprovalCheck.Conclusion = "" },
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"neutral approval check", func(p *mergewindow.PullRequest) { p.ApprovalCheck.Conclusion = "neutral" },
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"window accepted a neutral ci-ok", func(p *mergewindow.PullRequest) {
			p.SuccessfulChecks = []string{"pr-title", "legion-verdict", check.Name}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"window accepted a skipped required check", func(p *mergewindow.PullRequest) {
			p.SuccessfulChecks = []string{mergebot.CIOKCheck, "pr-title", check.Name}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, landedOutcomes(100))
			in.Snapshot.ApprovalCheck = check
			in.Snapshot.RequiredChecks = append([]string{check.Name}, botRequired...)
			p := &in.Snapshot.PullRequests[0]
			p.Approvals = nil
			p.ApprovalCheck = &mergewindow.ApprovalCheckRun{
				Head: p.Head, AppID: check.AppID, ID: 41, Conclusion: "success", CompletedAt: botPassAt,
			}
			p.SuccessfulChecks = append(p.SuccessfulChecks, check.Name)
			row.change(p)
			g := mergebot.Build(in)
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 with no reviews", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Rank = 7, p.Rank
			requireLeftOut(t, g, want)
		})
	}
}
