//go:build testhooks

package checks_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func mergeRefreshWriter(stack *parityStack, at time.Time) *delivery.FactReads {
	deps := stack.rig.Deps
	return &delivery.FactReads{
		Pool: deps.Store.Pool, GitHub: deps.ResultsGitHubForAPI(), Attributor: deps.Attributor,
		Events: deps.Events, Clock: clocktest.New(at),
	}
}

func mergeRefreshJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestAnUnreadableMergeRefreshKeepsTheStoredLearnedHead(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "RRA", parityAfterMergeCheck+"\n"+parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-time.Hour)
	const number = 91
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.Database, number, apitest.NewHeadCommit, issue, learned)
		apitest.SeedExec(t, stack.rig.Database, "make the old open row eventless",
			`update pull_request_heads set event_at = null where repo = $1 and number = $2`, parityRepo, number)
	})
	pair.recordWithoutApp(t, issue, "k1", apitest.HeadCommit)
	pull := coldPull{repo: parityRepo, number: number, issue: issue, head: apitest.HeadCommit, at: learned.Add(time.Minute)}.answer()
	pull["state"], pull["merged"] = "closed", true
	listed := mergeRefreshJSON(t, []any{pull})
	pair.github.answersPulls(func(sha string) string {
		if sha == apitest.HeadCommit {
			return listed
		}
		return `[]`
	})
	pair.each(func(stack *parityStack) {
		stack.github.headsAt(number, apitest.HeadCommit)
		writer := mergeRefreshWriter(stack, pair.clock.Now())
		before := stack.calls.Snapshot()
		ctx := delivery.WithReadID(t.Context(), "the-merge-refresh-writer")
		if err := writer.Resolve(ctx, delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: apitest.HeadCommit}); err != nil {
			t.Fatalf("store the merged head from the commit's pull request list: %v", err)
		}
		var head, state string
		if err := stack.rig.Database.Pool.QueryRow(ctx, `select head_sha, state from pull_request_heads where repo = $1 and number = $2`,
			parityRepo, number).Scan(&head, &state); err != nil || head != apitest.HeadCommit || state != "merged" {
			t.Fatalf("the list writer stored pull request %d as %s at %s, %v, want merged at %s", number, state, head, err, apitest.HeadCommit)
		}
		if err := writer.Resolve(ctx, delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: parityRepo, Number: number}); !errors.Is(err, delivery.ErrFactRefused) {
			t.Fatalf("refresh the merge missing at GitHub: %v, want a stored refusal", err)
		}
		calls := stack.calls.Since(before)
		if calls[parityPulls] != 1 || calls[parityPull] != 1 {
			t.Fatalf("merge writer calls were %v, want one commit list and one pull request detail read", calls)
		}
	})

	read := pair.Read(t, issue, "the merged head after its detail was refused")
	read.callsNone(t)
	bases := apitest.CheckOf(t, read.writer, "k1").ComparedWith
	if len(bases) != 1 || bases[0].PullRequest == nil || *bases[0].PullRequest != number || bases[0].Commit != apitest.HeadCommit || !bases[0].Merged {
		t.Fatalf("the stored comparison bases are %+v, want only merged pull request %d at %s", bases, number, apitest.HeadCommit)
	}
}

func TestMergeRefreshReattributionChangesBothSubjectsAndCI(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	const checkID = "c1"
	verification := apitest.CiCheckBlock(checkID, apitest.CiCheckKept)
	issue := pair.Issue(t, "RRB", verification)
	other := pair.Issue(t, "RRC", verification)
	learned := pair.clock.Now().Add(-2 * time.Hour)
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.Database, 5, apitest.HeadCommit, issue, learned)
		storeParityHead(t, stack.rig.Database, 6, apitest.NewHeadCommit, issue, learned)
		apitest.SeedExec(t, stack.rig.Database, "store two legacy merged rows with no merge times",
			`update pull_request_heads set state = 'merged', merged_at = null, event_at = null, attribution_rule = 0
			 where repo = $1 and number in (5, 6)`, parityRepo)
	})
	pair.github.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"))
	pair.github.deliversRuns(apitest.NewHeadCommit, apitest.CompletedRun(12, apitest.CiCheckRun, "failure"))
	before := pair.Read(t, issue, "both legacy merges without merge times")
	before.callsNone(t)
	prior := apitest.CheckOf(t, before.writer, checkID)
	if len(prior.ComparedWith) != 2 || len(prior.PassStands.Subjects) != 0 || prior.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("the two unordered merges gave bases %+v and pass standing %+v, want both bases and no deciding subject", prior.ComparedWith, prior.PassStands)
	}

	pulls := []coldPull{
		{repo: parityRepo, number: 5, issue: issue, head: apitest.HeadCommit, merge: apitest.MergeCommit, at: learned.Add(time.Minute)},
		{repo: parityRepo, number: 6, issue: other, head: apitest.NewHeadCommit, merge: apitest.BaseMergeCommit, at: learned.Add(time.Hour)},
	}
	pair.each(func(stack *parityStack) {
		writer := mergeRefreshWriter(stack, pair.clock.Now())
		before := stack.calls.Snapshot()
		for _, pull := range pulls {
			detail := mergeRefreshJSON(t, pull.answer())
			stack.github.mu.Lock()
			if stack.github.details == nil {
				stack.github.details = map[int]string{}
			}
			stack.github.details[pull.number] = detail
			stack.github.mu.Unlock()
			stack.github.headsAt(pull.number, pull.head)
			if err := writer.Resolve(t.Context(), delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: parityRepo, Number: pull.number}); err != nil {
				t.Fatalf("refresh merged pull request %d: %v", pull.number, err)
			}
		}
		if calls := stack.calls.Since(before); calls[parityPull] != 2 {
			t.Fatalf("the writer's merge refresh calls were %v, want two pull request detail reads", calls)
		}
	})

	for _, want := range []struct {
		issue, head, conclusion, verdict, standing string
		number                                     int
		run                                        int64
	}{
		{issue, apitest.HeadCommit, "success", model.CIStatePass, model.PassStandsYes, 5, 11},
		{other, apitest.NewHeadCommit, "failure", model.CIStateFail, model.PassStandsNo, 6, 12},
	} {
		read := pair.Read(t, want.issue, "the stored subjects and CI after reattribution")
		read.callsNone(t)
		check := apitest.CheckOf(t, read.writer, checkID)
		if len(check.ComparedWith) != 1 || check.ComparedWith[0].PullRequest == nil || *check.ComparedWith[0].PullRequest != want.number ||
			check.ComparedWith[0].Commit != want.head || !check.ComparedWith[0].Merged {
			t.Fatalf("%s's comparison holds %+v, want only merged pull request %d at %s", want.issue, check.ComparedWith, want.number, want.head)
		}
		if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.PullRequest == nil ||
			*check.PassStands.Subjects[0].Basis.PullRequest != want.number || check.PassStands.Answer != want.standing {
			t.Fatalf("%s's subjects and CI disagree after reattribution: %+v, want %s at pull request %d",
				want.issue, check.PassStands, want.standing, want.number)
		}
		apitest.AssertCI(t, check, apitest.CiCheckRun, want.verdict, want.conclusion,
			apitest.CiVerdictLineOf(checkID, apitest.CiCheckRun, want.verdict, want.head))
		assertDerived(t, check, want.run, apitest.CiCheckRun, want.conclusion, want.verdict, want.head)
	}
}
