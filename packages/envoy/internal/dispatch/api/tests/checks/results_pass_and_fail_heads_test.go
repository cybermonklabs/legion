//go:build testhooks

package checks_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	reasonOrderBoth  = "f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7"
	reasonOrderOther = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
)

func learnedInOrder(t *testing.T, database *store.Store, repo string, numbers ...int) {
	t.Helper()
	newest := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for index, number := range numbers {
		at := newest.Add(-time.Duration(index) * time.Minute)
		if _, err := database.Pool.Exec(context.Background(),
			`update pull_request_heads set event_at = $3, checked_at = $3 where repo = $1 and number = $2`,
			repo, number, at); err != nil {
			t.Fatalf("set when the head of %s#%d was learned: %v", repo, number, err)
		}
	}
}

func TestTheCheckReasonIsTheSameWhateverTheOrderOfItsHeads(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		name, verdict, answer, reason string
	}{
		{"beside a head that holds a fail", "fail", "no", ""},
		{"beside a head that holds a pass", "pass", "unknown", "pass_and_fail"},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			for _, order := range [][2]int{{70, 71}, {71, 70}} {
				rig := passAndFailRig{testserver.NewHeadRuleRig(t)}
				apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, reasonOrderBoth, "open", rig.Issue)
				apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, reasonOrderOther, "open", rig.Issue)
				learnedInOrder(t, rig.Database, apitest.CiJobRepository, order[0], order[1])
				testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", reasonOrderBoth)
				testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", reasonOrderBoth)
				testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", each.verdict, reasonOrderOther)
				stands := rig.Read(t, "").PassStands
				first := map[int]string{70: reasonOrderBoth, 71: reasonOrderOther}[order[0]]
				if len(stands.Subjects) != 2 || stands.Subjects[0].Basis.Commit != first {
					t.Fatalf("with #%d learned last, k1's subjects are %+v, want the two open heads, #%d's first", order[0], stands.Subjects, order[0])
				}
				if stands.Answer != each.answer || stands.Reason != each.reason {
					t.Fatalf("with #%d learned last, k1 reads %q (reason %q), want %q (reason %q)",
						order[0], stands.Answer, stands.Reason, each.answer, each.reason)
				}
			}
		})
	}
}

func TestAResultAtTheHeadOfAnOpenAndAMergedPullRequestStandsAtTheOpenOne(t *testing.T) {
	t.Parallel()
	for _, order := range [][2]int{{70, 71}, {71, 70}} {
		rig := testserver.NewHeadRuleRig(t)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, reasonOrderBoth, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, reasonOrderBoth, "merged", rig.Issue)
		learnedInOrder(t, rig.Database, apitest.CiJobRepository, order[0], order[1])
		failed := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", reasonOrderBoth)
		basis := apitest.StandsAt(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1", failed,
			"a fail at the head of the open #70 and the merged #71", model.CommitAtBasis, false).Basis
		if basis == nil || basis.PullRequest == nil || *basis.PullRequest != 70 || basis.Merged {
			t.Errorf("with #%d learned last, a fail at the head of the open #70 and the merged #71 stands at %+v, want #70", order[0], basis)
		}
	}
}

func TestTheReasonOfAnUnknownCheckNamesAPassAndAFailAtAnyOfItsHeads(t *testing.T) {
	t.Parallel()
	const unread, both = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1", "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	moved := false
	at := func(id, verdict string, minute int) displaymodel.CheckResult {
		return displaymodel.CheckResult{ID: id, Verdict: verdict, CommitSHA: both, Role: "ci",
			CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}, CheckWordsMoved: &moved,
			CreatedAt: time.Date(2026, 11, 19, 0, minute, 0, 0, time.UTC)}
	}
	check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge,
		Results: []displaymodel.CheckResult{at("fail", "fail", 2), at("pass", "pass", 1)}}
	const repo = "acme/widgets"
	seventy, seventyOne := 70, 71
	unreadHead := *checkkit.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: unread, PullRequest: &seventy}, Repo: repo})
	bothHead := *checkkit.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: both, PullRequest: &seventyOne}, Repo: repo})
	ci := map[checkkit.CiHeadKeyForTest]*model.CheckCI{*checkkit.NewCiHeadKeyForTest(core.CiHeadKeyFieldsForTest{Repo: repo, Commit: unread}): {Run: "go-checks", State: model.CIStateUnread}}
	for _, order := range [][]checkkit.HeadSubjectForTest{{unreadHead, bothHead}, {bothHead, unreadHead}} {
		stands := checkkit.PassStandsOfForTest(check, *checkkit.NewComparisonForTest(checkkit.ComparisonFieldsForTest{Bases: []model.CheckBasis{checkkit.HeadSubjectBasisForTest(&order[0]), checkkit.HeadSubjectBasisForTest(&order[1])}, Subjects: order, Ci: ci}))
		if len(stands.Subjects) != 2 || stands.Subjects[0].Basis.Commit != checkkit.HeadSubjectBasisForTest(&order[0]).Commit || stands.Subjects[0].Reason == stands.Subjects[1].Reason {
			t.Fatalf("with the head at %s first, the subjects are %+v, want that head first of two, one read_failed and one pass_and_fail", checkkit.HeadSubjectBasisForTest(&order[0]).Commit, stands.Subjects)
		}
		if stands.Answer != model.PassStandsUnknown || stands.Reason != model.PassStandsReasonPassAndFail {
			t.Fatalf("with the head at %s first, c1 reads %q (reason %q), want unknown for pass_and_fail: the head at %s holds a pass and a fail",
				checkkit.HeadSubjectBasisForTest(&order[0]).Commit, stands.Answer, stands.Reason, both)
		}
	}
}
