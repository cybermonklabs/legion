package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestConfiguredHeadCheckPriorityInWindowAndGroup(t *testing.T) {
	t.Parallel()
	const ordinary, ownJob, verdictJob = "Source review", "Branch validation", "Group result"
	rules := []string{ordinary, ownJob, verdictJob}
	priority := mergewindow.HeadCheckPriority{VerdictJob: verdictJob, OwnCIJob: ownJob}
	for _, tc := range []struct {
		name       string
		passed     []string
		successful []string
		failed     string
		want       mergebot.LeftOut
	}{
		{name: "aggregate and own job are both neutral", passed: rules, failed: verdictJob,
			want: mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{name: "own job precedes an ordinary neutral check", passed: rules, successful: []string{verdictJob}, failed: ownJob,
			want: mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: ownJob}},
		{name: "aggregate has no passing run before strict evaluation", passed: []string{ordinary, ownJob}, failed: verdictJob,
			want: mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{name: "ordinary check stays named", passed: rules, successful: []string{verdictJob, ownJob}, failed: ordinary,
			want: mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: ordinary}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := readyPull(7, 1)
			pr.PassedChecks, pr.SuccessfulChecks = tc.passed, tc.successful
			in := botInput([]mergewindow.PullRequest{pr}, 4)
			in.Snapshot.RequiredChecks = rules
			in.Snapshot.BotHeadChecks = true
			in.Snapshot.HeadCheckPriority = priority
			in.Evaluation = mergewindow.Evaluate(in.Snapshot, nil)
			if len(in.Evaluation.Admissions) != 1 || !strings.Contains(in.Evaluation.Admissions[0].Readiness, tc.failed) {
				t.Fatalf("window admissions = %+v; want refusal naming %q", in.Evaluation.Admissions, tc.failed)
			}
			want := tc.want
			want.Number, want.Head, want.Rank = pr.Number, pr.Head, pr.Rank
			requireLeftOut(t, mergebot.Build(in), want)
		})
	}
}

func TestUnprovenStackNamesItsConfiguredVerdict(t *testing.T) {
	t.Parallel()
	const verdictJob = "Group result"
	pr := stackBottom(readyPull(7, 1))
	pr.PassedChecks, pr.SuccessfulChecks = []string{verdictJob}, nil
	in := botInput([]mergewindow.PullRequest{pr}, 4)
	in.Mode = mergebot.ModeLand
	in.Snapshot.RequiredChecks = []string{verdictJob}
	in.Snapshot.HeadCheckPriority.VerdictJob = verdictJob
	requireLeftOut(t, mergebot.Build(in), mergebot.LeftOut{
		Number: pr.Number, Head: pr.Head, Rank: pr.Rank,
		Reason: mergebot.LeftOutStackNotProven, OwnReadiness: string(mergebot.LeftOutCIOKNotPassed), Check: verdictJob,
	})
}

func TestUnconfiguredLegacyNameIsAnOrdinaryCheck(t *testing.T) {
	t.Parallel()
	pr := readyPull(7, 1)
	pr.SuccessfulChecks = nil
	s := mergewindow.Snapshot{DefaultBranch: botBranch, RequiredChecks: []string{readinessVerdictJob}}
	got := mergebot.Ready(pr, freeAdmission(pr), mergebot.IssueResults{Read: true}, s)
	want := mergebot.Readiness{Reason: mergebot.LeftOutCheckNotPassed, Check: readinessVerdictJob, Copied: true}
	if got != want {
		t.Fatalf("unconfigured check readiness = %+v; want %+v", got, want)
	}
}

func TestMergeBotReadyTakesOnlyAHeadWhereEveryFactHolds(t *testing.T) {
	t.Parallel()
	const old = "head0000000000000000000000000000000old"
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest, *mergebot.Input)
		want   mergebot.LeftOut
	}{
		{"every fact holds at its head", func(*mergewindow.PullRequest, *mergebot.Input) {}, mergebot.LeftOut{}},
		{"a READY comment and no approval at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a standing approval of an older head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Approvals[0].Commit = old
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
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: "issue_results"}},
		{"a running ci-ok", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p)
			p.RunningChecks = []string{readinessVerdictJob}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a failed ci-ok at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p)
			p.FailedChecks = []string{readinessVerdictJob}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a missing ci-ok at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p)
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"only ci-ok (run <n> tests this head) passed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p, "ci-ok (run 8 tests this head)")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"only ci-ok (not tested: the merge window holds this pull request) passed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p, "ci-ok (not tested: the merge window holds this pull request)")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a neutral ci-ok and a successful ci-ok (run <n> tests this head) at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			replaceCIOK(p, "ci-ok (run 8 tests this head)")
			p.PassedChecks = append(p.PassedChecks, readinessVerdictJob)
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a failed ci-ok the repository does not require", func(p *mergewindow.PullRequest, in *mergebot.Input) {
			in.Snapshot.RequiredChecks = []string{"pr-title", "legion-verdict", checknames.MergeBotCheck}
			p.SuccessfulChecks, p.FailedChecks = []string{"pr-title", "legion-verdict"}, []string{readinessVerdictJob}
		}, mergebot.LeftOut{}},
		{"a required check that has not passed", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = []string{readinessVerdictJob, "pr-title", "private-names"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a failed required check", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{"legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a missing pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = []string{readinessVerdictJob, "private-names", "legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "pr-title"}},
		{"a failed pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{"pr-title"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "pr-title"}},
		{"a passed pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.SuccessfulChecks = []string{readinessVerdictJob, "pr-title", "private-names", "legion-verdict"}
		}, mergebot.LeftOut{}},
		{"the bot's own check failed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{checknames.MergeBotCheck}
		}, mergebot.LeftOut{}},
		{"the bot's own check failed at its head under the cutover's rules", func(p *mergewindow.PullRequest, in *mergebot.Input) {
			in.Snapshot.Rules = cutOverRules()
			p.FailedChecks = []string{checknames.MergeBotCheck}
			p.CheckRuns = append(p.CheckRuns, mergewindow.CheckRun{Name: checknames.MergeBotCheck, Conclusion: "failure", App: mergewindow.MergeBotApp, Failed: true})
		}, mergebot.LeftOut{}},
		{"merge-bot from another App failed at its head", func(p *mergewindow.PullRequest, in *mergebot.Input) {
			in.Snapshot.Rules = mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{checknames.MergeBotCheck: {actionsApp}}}
			p.FailedChecks = []string{checknames.MergeBotCheck}
			p.CheckRuns = append(p.CheckRuns, mergewindow.CheckRun{Name: checknames.MergeBotCheck, Conclusion: "failure", App: actionsApp, Failed: true})
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeBotCheck}},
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
		{"its code owners were not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.ReviewRules, p.Unread = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, []string{mergewindow.UnreadCodeOwners}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactCodeOwners}},
		{"an owner named by email that no approval meets", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			p.CodeOwners = []mergewindow.CodeOwnerSet{{Path: "docs/x.md", Owners: []string{"docs@example.com"}}}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactCodeOwners}},
		{"its base's rules turn on a review rule Ready does not enforce", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, LastPushApproval: true}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.RuleLastPushApproval}},
		{"no approval of the owner of a file it changes", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			p.CodeOwners = []mergewindow.CodeOwnerSet{{Path: "skills/x/SKILL.md", Owners: []string{"@sjawhar"}, Members: []string{"sjawhar"}}}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"its queue place was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Unread = []string{mergewindow.UnreadQueue}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactQueue}},
		{"its rank was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Rank = mergewindow.DeliveryRank{Unread: "the Dispatch issue of #7"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
			row.change(&in.Snapshot.PullRequests[0], &in)
			g := mergebot.Build(in)
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 and nothing left out", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Head, want.Rank = 7, in.Snapshot.PullRequests[0].Head, in.Snapshot.PullRequests[0].Rank
			requireLeftOut(t, g, want)
		})
	}
}

func replaceCIOK(p *mergewindow.PullRequest, names ...string) {
	for _, list := range []*[]string{&p.PassedChecks, &p.SuccessfulChecks} {
		*list = append(slices.DeleteFunc(slices.Clone(*list), func(name string) bool { return name == readinessVerdictJob }), names...)
	}
}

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
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50})
	if len(g.Members) != 0 || len(g.LeftOut) != 0 {
		t.Fatalf("the group holds %v and leaves out %+v, want neither: #7 is in the merge queue", botMembers(g), g.LeftOut)
	}
}

func TestMergeBotReadyTakesAHeadTheWindowAdmitsWithItsOwnCheckFailed(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.FailedChecks = []string{checknames.MergeBotCheck}
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{pull}}
	evaluation := mergewindow.Evaluate(s, nil)
	if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
		t.Fatalf("the window admits %+v, want #7 free with its merge-bot check failed", evaluation.Admissions)
	}
	in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50}
	g := mergebot.Build(in)
	if members := botMembers(g); len(members) != 1 || members[0] != 7 {
		t.Fatalf("the group holds %v, want #7; it left out %+v", members, g.LeftOut)
	}
}

// Merge-bot that the rules take from another App is no check of the bot's own (spec R1, "Required
// checks and conflict"): where it failed at a head whose other facts hold, the window reads the
// head not ready, by its own rule and by the strict rule of the bot's mode, and the head stays out
// of the group, unlike the bot's own failed merge-bot above.
func TestMergeBotReadyLeavesOutAHeadWhoseMergeBotFromAnotherAppFailed(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.FailedChecks = []string{checknames.MergeBotCheck}
	pull.CheckRuns = append(pull.CheckRuns, mergewindow.CheckRun{Name: checknames.MergeBotCheck, Conclusion: "failure", App: actionsApp, Failed: true})
	for _, strict := range []bool{false, true} {
		s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired, BotHeadChecks: strict,
			Rules: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{checknames.MergeBotCheck: {actionsApp}}}, PullRequests: []mergewindow.PullRequest{pull}}
		evaluation := mergewindow.Evaluate(s, nil)
		want := "not ready: the required check " + checknames.MergeBotCheck + " failed at " + pull.Head[:7]
		if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Readiness != want {
			t.Fatalf("strict=%t: the window admits %+v, want #7 read %q", strict, evaluation.Admissions, want)
		}
		g := mergebot.Build(mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
			Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50})
		requireLeftOut(t, g, mergebot.LeftOut{Number: 7, Head: pull.Head, Rank: pull.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeBotCheck})
	}
}

// TestMergeBotReadyRecordsEveryCodeOnce checks a fixed, test-owned set of exact omitted rows,
// including each row's reason, check, fact, dependency and delivery rank. Changing the reason
// enum does not add a test case to this fixture.
func TestMergeBotReadyRecordsEveryCodeOnce(t *testing.T) {
	t.Parallel()
	var prs []mergewindow.PullRequest
	for number := 1; number <= 11; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	broken := map[int]func(*mergewindow.PullRequest){
		21: func(p *mergewindow.PullRequest) { p.Approvals = nil },
		22: func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{"pr-title", "legion-verdict"} },
		23: func(p *mergewindow.PullRequest) {
			p.SuccessfulChecks = []string{readinessVerdictJob, "pr-title", "private-names"}
		},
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
	in := botInput(prs, 10)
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
		want[i].Rank, want[i].Head = rank(want[i].Number), botHead(want[i].Number)
	}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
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
			p.SuccessfulChecks = []string{readinessVerdictJob, "pr-title", "private-names", check.Name}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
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
			want.Number, want.Head, want.Rank = 7, p.Head, p.Rank
			requireLeftOut(t, g, want)
		})
	}
}

func TestReadyMainRequiredPrivateNamesIsCheckedByWindow(t *testing.T) {
	pull := readyPull(7, 1)
	pull.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	pull.PassedChecks = []string{"ci-ok", "pr-title"}
	pull.Mergeable = mergewindow.MergeableUnknown
	s := mergewindow.Snapshot{DefaultBranch: "main", RequiredChecks: []string{"ci-ok", "pr-title", "private-names"}}
	got := mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, s)
	if got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "private-names" {
		t.Fatalf("main-based missing private-names must be refused before mergeability: %+v", got)
	}
}

func TestMergeBotReadyRequiresEveryRulesetCheckAtTheHead(t *testing.T) {
	pull := readyPull(7, 1)
	pull.SuccessfulChecks = []string{"ci-ok"}
	s := mergewindow.Snapshot{DefaultBranch: "main", RequiredChecks: []string{"ci-ok", "pr-title"}}
	got := mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, s)
	if got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "pr-title" {
		t.Fatalf("missing pr-title: got %+v", got)
	}
	pull.SuccessfulChecks = append(pull.SuccessfulChecks, "pr-title")
	if got = mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, s); !got.Ready {
		t.Fatalf("every ruleset check passed: got %+v", got)
	}
	pull.SuccessfulChecks = nil
	s.RequiredChecks = nil
	if got = mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, s); !got.Ready {
		t.Fatalf("a ruleset of no checks asks none: got %+v", got)
	}
}

func TestReadyRefusesAnUnreadDefaultBranch(t *testing.T) {
	pull := readyPull(7, 1)
	pull.SuccessfulChecks = append(pull.SuccessfulChecks, "private-names")
	got := mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, mergewindow.Snapshot{})
	if got.Reason != mergebot.LeftOutFactNotRead || got.Fact != "default_branch" {
		t.Fatalf("unread default branch: got %+v", got)
	}
	if got = mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, mergewindow.Snapshot{DefaultBranch: "main"}); !got.Ready {
		t.Fatalf("known default branch: got %+v", got)
	}
}
