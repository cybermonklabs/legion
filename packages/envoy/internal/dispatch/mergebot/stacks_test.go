package mergebot_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestMergeBotStackSettingParses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
		want               mergebot.Stacks
	}{
		{name: "blank"},
		{name: "spaces only", raw: "  "},
		{name: "normalized names", raw: " Acme/Widgets , acme/gadgets ", want: mergebot.Stacks{"acme/widgets": true, "acme/gadgets": true}},
		{name: "unknown repository", raw: "acme/other", refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "duplicate repository", raw: "acme/widgets,ACME/Widgets", refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "empty entry", raw: "acme/widgets,", refusal: `entry "": want owner/name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := mergebot.ParseStacks(row.raw, []string{"acme/widgets", "acme/gadgets"})
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("ParseStacks(%q) = %v, %v; want %q", row.raw, got, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("ParseStacks(%q) = %v, %v; want %v", row.raw, got, err, row.want)
			}
		})
	}
}

func TestMergeBotStacksCheckWithoutRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
	}{
		{name: "blank", raw: " "},
		{name: "normalized names", raw: " Acme/Widgets , acme/gadgets "},
		{name: "no membership prerequisite", raw: "acme/other"},
		{name: "duplicate normalized name", raw: "acme/widgets,ACME/Widgets",
			refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "not owner/name after a valid entry", raw: "acme/widgets,widgets",
			refusal: `entry "widgets": widgets is not a GitHub owner/name`},
		{name: "three name parts", raw: "a/b/c",
			refusal: `entry "a/b/c": a/b/c is not a GitHub owner/name`},
		{name: "empty entry", raw: "acme/widgets,",
			refusal: `entry "": want owner/name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := mergebot.CheckStacks(row.raw)
			if row.refusal != "" {
				if err == nil || err.Error() != row.refusal {
					t.Fatalf("CheckStacks(%q) = %v; want the refusal %q", row.raw, err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckStacks(%q) = %v; want no refusal", row.raw, err)
			}
		})
	}
}

// Until a repository's stack route is proven (Stacks, from DISPATCH_MERGE_BOT_STACKS), land mode
// leaves every layer of a GitHub stack out with the reason stack_not_proven, its bottom included,
// and the plain pull request goes as before. Once the repository is proven, land takes the stack's
// unit as stage does; stage and print take it whatever the setting. A bot that takes a layer in land
// mode before the repository is proven fails, and so does one that leaves a stack out once it is
// proven or in stage mode.
func TestMergeBotStackLeavesEveryLayerOutInLandModeUntilItsRepositoryIsProven(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    string
		proven  bool
		members []int
		out     []int
	}{
		{"land, not proven", mergebot.ModeLand, false, []int{4}, []int{1, 2, 3}},
		{"land, proven", mergebot.ModeLand, true, []int{1, 2, 3, 4}, nil},
		{"stage, not proven", mergebot.ModeStage, false, []int{1, 2, 3, 4}, nil},
		{"print, not proven", mergebot.ModePrint, false, []int{1, 2, 3, 4}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prs := append(githubStack(1, 3), plainPulls(4, 1)...)
			in := windowPass(t, prs)
			in.Mode, in.StacksProven = tc.mode, tc.proven
			requireGroup(t, mergebot.Build(in), tc.members, readyUnprovenRows(prs, tc.out...))
		})
	}
}

// A failing check is recorded even when the unproven stack would be left out either way.
func TestMergeBotReadyRecordsChecksForAnUnprovenStack(t *testing.T) {
	t.Parallel()
	prs := append(githubStack(1, 3), plainPulls(4, 1)...)
	prs[1].SuccessfulChecks = slices.DeleteFunc(slices.Clone(prs[1].SuccessfulChecks), func(c string) bool { return c == mergebot.CIOKCheck })
	prs[1].FailedChecks = []string{mergebot.CIOKCheck}
	in := windowPass(t, prs)
	in.Mode = mergebot.ModeLand
	want := readyUnprovenRows(prs, 1, 2, 3)
	want[1].Check = "ci-ok"
	want[1].OwnReadiness = "ci_ok_not_passed"
	requireGroup(t, mergebot.Build(in), []int{4}, want)
}

func TestMergeBotReadyKeepsAChangeToAnUnprovenLayersOwnReadiness(t *testing.T) {
	t.Parallel()
	in := windowPass(t, githubStack(1, 2))
	in.Mode = mergebot.ModeLand
	ready := mergebot.Build(in)
	in.Results[2] = mergebot.IssueResults{Read: true, DesignGateNotOpen: true}
	blocked := mergebot.Build(in)
	if mergebot.SameGroup(ready, blocked) {
		t.Fatal("the two groups omit the same stack, but must record #2's new readiness")
	}
}

func TestMergeBotReadyRecordsAStackLayerThatLeftStaging(t *testing.T) {
	t.Parallel()
	prs := append(githubStack(1, 2), plainPulls(3, 1)...)
	in := windowPass(t, prs)
	in.Excluded = map[int][]string{2: {prs[1].Head}}
	requireGroup(t, mergebot.Build(in), []int{1, 3}, rows(prs, mergebot.LeftOutLeftStaging, 2))

	in.Mode = mergebot.ModeLand
	want := readyUnprovenRows(prs, 1, 2)
	want[1].OwnReadiness = "left_staging"
	requireGroup(t, mergebot.Build(in), []int{3}, want)
}

func readyUnprovenRows(prs []mergewindow.PullRequest, numbers ...int) []mergebot.LeftOut {
	want := rows(prs, mergebot.LeftOutStackNotProven, numbers...)
	for i := range want {
		want[i].OwnReadiness = "ready"
	}
	return want
}

func TestMergeBotReadyRecordsAStackLayerWhoseStackIsNotRead(t *testing.T) {
	t.Parallel()
	prs := githubStack(1, 2)
	prs[0].Stack = &mergewindow.StackPlace{Number: 9, Trunk: botBranch}
	in := windowPass(t, prs)
	in.Mode = mergebot.ModeLand
	want := readyUnprovenRows(prs, 1, 2)
	want[1].OwnReadiness, want[1].Fact = string(mergebot.LeftOutFactNotRead), mergebot.LeftOutFactStack
	requireGroup(t, mergebot.Build(in), nil, want)
}

// The bot builds its land group with the repository's place in Stacks: a land-mode bot whose Stacks
// names the repository takes the stack's unit, and one whose Stacks does not leaves every layer out
// as stack_not_proven. A bot that never hands Stacks to the group it builds fails the proven case.
func TestMergeBotStackSettingReachesTheLandGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stacks  mergebot.Stacks
		members []int
		out     []int
	}{
		{"not proven", nil, []int{3}, []int{1, 2}},
		{"another repository proven", mergebot.Stacks{"acme/widgets": true}, []int{3}, []int{1, 2}},
		{"proven", mergebot.Stacks{botRepo: true}, []int{1, 2, 3}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prs := append(githubStack(1, 2), plainPulls(3, 1)...)
			in := windowPass(t, prs)
			in.Evaluation.Judgement, in.Evaluation.PassAt = 1, botPassAt
			s := &modeStepStore{}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeLand}, GroupSizes: mergebot.GroupSizes{botRepo: 8}, Stacks: tc.stacks,
				Store: s, Stagings: s, Now: func() time.Time { return botPassAt },
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			mergebot.StagingEvaluationForTest(bot, botRepo, in.Snapshot, in.Evaluation)
			if !mergebot.RecordGroupForTest(t.Context(), bot, botRepo) || len(s.groups) != 1 {
				t.Fatalf("the bot recorded %d groups; want one", len(s.groups))
			}
			requireGroup(t, s.groups[0], tc.members, readyUnprovenRows(prs, tc.out...))
		})
	}
}
