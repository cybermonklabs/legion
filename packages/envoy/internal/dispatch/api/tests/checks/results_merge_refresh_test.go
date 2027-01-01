//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func mergeRefreshParityPair(t *testing.T) *parityPair {
	t.Helper()
	return newParityPair(t, apitest.FixtureAppPEM(t))
}

func (s parityScript) answersDetail(number int, detail string) {
	s.pair.each(func(stack *parityStack) {
		stack.github.mu.Lock()
		defer stack.github.mu.Unlock()
		if stack.github.details == nil {
			stack.github.details = map[int]string{}
		}
		stack.github.details[number] = detail
	})
}

func TestAnUnreadableMergeRefreshKeepsTheRequestsLearnedHead(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.Issue(t, "RRA", parityAfterMergeCheck+"\n"+parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-time.Hour)
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.Database, 91, apitest.NewHeadCommit, issue, learned)
		if _, err := stack.rig.Database.Pool.Exec(context.Background(), `
			update pull_request_heads set event_at = null where repo = $1 and number = 91
		`, parityRepo); err != nil {
			t.Fatalf("make the old open row eventless: %v", err)
		}
	})
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	pair.github.answersPulls(func(sha string) string {
		if sha != apitest.HeadCommit {
			return `[]`
		}
		repoID, pullID := apitest.TestPullIDs(parityRepo, 91)
		return fmt.Sprintf(`[{"id":%d,"number":91,"title":%q,"body":"","html_url":"https://github.com/%s/pull/91",
			"state":"closed","merged":true,"merged_at":null,"merge_commit_sha":null,
			"head":{"ref":"legion/work","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, issue+" the work", parityRepo, apitest.HeadCommit, repoID, parityRepo, repoID, parityRepo)
	})
	read := pair.Read(t, issue, "learn the merge, then refresh its unreadable detail")
	read.Calls(t, parityPull, 1)
	before := apitest.CheckOf(t, read.writer, "k1")
	if len(before.ComparedWith) != 1 || before.ComparedWith[0].Commit != apitest.HeadCommit || !before.ComparedWith[0].Merged {
		t.Fatalf("the writer's current head is %+v, want the newly learned merged head %s", before.ComparedWith, apitest.HeadCommit)
	}
}

func mergedPullDetail(number int, sha, titledIssue, merge string, at time.Time) string {
	repoID, pullID := apitest.TestPullIDs(parityRepo, number)
	return fmt.Sprintf(`{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,
		"head":{"ref":"legion/work","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
		pullID, number, titledIssue+" the work", parityRepo, number, at.Format(time.RFC3339), merge, sha, repoID, parityRepo, repoID, parityRepo)
}

func TestCIIsReadAtTheHeadThatABranchChecksMergeRefreshLeaves(t *testing.T) {
	t.Parallel()
	ci := apitest.CiCheckBlock("c1", apitest.CiCheckKept)
	for _, row := range []struct {
		name, checks, check string
		recorded            bool
	}{
		{"the CI check first", ci + "\n" + apitest.ParityDefaultBranchCheck, "c1", true},
		{"the default_branch check first", apitest.ParityDefaultBranchCheck + "\n" + ci, "c1", true},
		{"the CI check before a default_branch check without a result", ci + "\n" + apitest.ParityDefaultBranchCheck, "c1", false},
		{"a default_branch check without a result first", apitest.ParityDefaultBranchCheck + "\n" + ci, "c1", false},
		{"an after_merge check without a result first", parityAfterMergeCheck + "\n" + ci, "c1", false},
		{"no CI check, and a default_branch check without a result last", parityBeforeMergeCheck + "\n" + apitest.ParityDefaultBranchCheck, "k1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := mergeRefreshParityPair(t)
			issue, other := pair.Issue(t, "RRD", row.checks), pair.Issue(t, "RRE", parityBeforeMergeCheck)
			learned := pair.clock.Now().Add(-2 * time.Hour)
			if row.recorded {
				pair.Record(t, issue, "d1", apitest.StrayCommit)
			}
			if row.check == "k1" {
				pair.Record(t, issue, "k1", apitest.HeadCommit)
			}
			pair.each(func(stack *parityStack) {
				for _, merged := range []struct {
					number     int
					sha, merge string
					at         time.Time
				}{
					{5, apitest.HeadCommit, apitest.MergeCommit, learned.Add(time.Minute)},
					{6, apitest.NewHeadCommit, "", learned.Add(time.Hour)},
				} {
					storeParityHead(t, stack.rig.Database, merged.number, merged.sha, issue, learned)
					if _, err := stack.rig.Database.Pool.Exec(context.Background(), `
						update pull_request_heads set state = 'merged', merged_at = $3, merge_commit_sha = $4, event_at = null
						where repo = $1 and number = $2
					`, parityRepo, merged.number, merged.at, merged.merge); err != nil {
						t.Fatalf("store the merge of #%d: %v", merged.number, err)
					}
				}
			})
			pair.github.answersDetail(6, mergedPullDetail(6, apitest.NewHeadCommit, other, apitest.BaseMergeCommit, learned.Add(time.Hour)))
			pair.github.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"))
			read := pair.Read(t, issue, "learn that the newest merge is another issue's")
			read.Calls(t, parityPull, 1)
			check := apitest.CheckOf(t, read.writer, row.check)
			if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.PullRequest == nil ||
				*check.PassStands.Subjects[0].Basis.PullRequest != 5 || check.PassStands.Answer != model.PassStandsYes {
				t.Fatalf("the before_merge check stands at %+v, want a standing pass at pull request 5", check.PassStands)
			}
		})
	}
}

func TestMergeRefreshReattributionChangesBothSubjectsAndCI(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.Issue(t, "RRB", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	other := pair.Issue(t, "RRC", parityBeforeMergeCheck)
	learned := pair.clock.Now().Add(-2 * time.Hour)
	pair.each(func(stack *parityStack) {
		for number, sha := range map[int]string{5: apitest.HeadCommit, 6: apitest.NewHeadCommit} {
			storeParityHead(t, stack.rig.Database, number, sha, issue, learned)
		}
		if _, err := stack.rig.Database.Pool.Exec(context.Background(), `
			update pull_request_heads set state = 'merged', merged_at = null, event_at = null,
				attribution_rule = 0 where repo = $1 and number in (5, 6)
		`, parityRepo); err != nil {
			t.Fatalf("store two legacy merged rows needing a rule refresh: %v", err)
		}
	})
	pair.github.answersDetail(5, mergedPullDetail(5, apitest.HeadCommit, issue, apitest.MergeCommit, learned.Add(time.Minute)))
	pair.github.answersDetail(6, mergedPullDetail(6, apitest.NewHeadCommit, other, apitest.BaseMergeCommit, learned.Add(time.Hour)))
	pair.github.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"))
	read := pair.Read(t, issue, "refresh both legacy merges before choosing a CI subject")
	read.Calls(t, parityPull, 2)
	check := apitest.CheckOf(t, read.writer, "c1")
	if len(check.ComparedWith) != 1 || check.ComparedWith[0].PullRequest == nil || *check.ComparedWith[0].PullRequest != 5 {
		t.Fatalf("comparison retained a reattributed merge: %+v; want only pull request 5", check.ComparedWith)
	}
	if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.PullRequest == nil ||
		*check.PassStands.Subjects[0].Basis.PullRequest != 5 || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("subjects and successful CI disagree after reattribution: %+v; want a standing pass at pull request 5", check.PassStands)
	}
}
