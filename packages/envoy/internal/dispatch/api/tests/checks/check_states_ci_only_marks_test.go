//go:build testhooks

package checks_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/poolguard"
)

func TestOnePassDropsTheCIMarksOfEveryIssueWhoseChecksDoNotRestOnCI(t *testing.T) {
	t.Parallel()
	const issues = 12
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	keys := []string{rig.Issue}
	for len(keys) < issues-1 {
		issue := rig.FileIssue(t, fmt.Sprintf("Change %d", len(keys)))
		rig.Upload(t, issue, apitest.CheckStatesTwoChecks)
		keys = append(keys, issue)
	}
	keys = append(keys, rig.FileIssue(t, "A change with no Verification document"))
	head := func(index int) string { return fmt.Sprintf("%040x", 0xa0+index) }
	for index, issue := range keys {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+index, head(index), "open", issue)
	}
	settler, statements := rig.CountedSettler(t, "a counted settler")
	testserver.SettleOwedBy(t, rig.Database, settler)

	for index := range keys {
		rig.Ci.Webhook(apitest.CiJobRepository, head(index), "some-job", int64(700+index), "completed", "failure", apitest.CiRunCompletedAt)
	}
	for _, issue := range keys {
		if marks := apitest.MarksOf(t, rig.Database, issue); marks == 0 {
			t.Fatalf("the CI fact at the head of %s left no mark", issue)
		}
	}
	after, since := apitest.LastEventID(t, rig.Database), statements.Mark()
	apiMoveDelivery.CheckStatesSettlerPassForTest(settler, poolguard.WithTransactionTracking(t.Context()))
	if left := apitest.DueCheckStateMarks(t, rig.Database); left != 0 {
		t.Errorf("one pass left %d marks due, want none", left)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Errorf("the pass published %v, want nothing", apitest.EventLines(events))
	}
	if sent := statements.Mark() - since; sent != 4 {
		t.Errorf("one pass over %d issues sent %d statements, want 4: the issues owed, the versions of their checks, the delete and the next due mark", issues, sent)
	}
}

func TestACIFactStillSettlesAnIssue(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	fact := func(rig *testserver.CheckStatesRig) {
		rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
	}
	settled := func(t *testing.T, verification string) *testserver.CheckStatesRig {
		t.Helper()
		rig := testserver.NewCheckStatesRig(t, verification)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		return rig
	}
	passed := apitest.StateWant{Check: "k3", Head: head, State: "yes"}

	t.Run("whose check rests on CI", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesWithCI)
		fact(rig)
		apitest.WantEvents(t, "the run's pass", testserver.SettleOwed(t, rig), passed)
	})
	t.Run("whose new version another process settled", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)
		testserver.SettleOwedBy(t, rig.Database, rig.NewSettler(t, "the other process"))
		fact(rig)
		apitest.WantEvents(t, "the added check", testserver.SettleOwed(t, rig), passed)
	})
	t.Run("that another write owes too", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)
		fact(rig)
		if events := testserver.SettleOwed(t, rig); len(apitest.EventsOfCheck(events, "k1", eachHeadH2)) != 1 {
			t.Fatalf("the settle published %v, want k1's state at the new head", apitest.EventLines(events))
		}
	})
	t.Run("that a task workflow runs", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		rig.Exec(t, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default', 'default')`, rig.Issue)
		settler, statements := rig.CountedSettler(t, "a counted settler")
		rig.Owe(t, rig.Issue)
		testserver.SettleOwedBy(t, rig.Database, settler)
		fact(rig)
		since := statements.Mark()
		testserver.SettleOwedBy(t, rig.Database, settler)
		if reads := statements.Count(since, "linked_pulls", rig.Issue); reads == 0 {
			t.Fatal("the settle read no pull request head, want the settle that its joined merges and reviews wait for")
		}
	})
}

func TestACIFactThatMeetsTheSettleOfANewVersionIsPublished(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
	other := rig.NewSettler(t, "the other process")
	testserver.SettleOwedBy(t, rig.Database, other)
	rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)

	met := false
	settler := rig.SettlerOf(t, *api.ServerDepsForTest(rig.Served), "this process", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{
		AfterCompute: func(string) {
			if met {
				return
			}
			met = true
			rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
			apiMoveDelivery.CheckStatesSettlerPassForTest(other, poolguard.WithTransactionTracking(t.Context()))
		},
	}))
	events := testserver.SettleOwedBy(t, rig.Database, settler)
	if !met {
		t.Fatal("no settle computed the new version")
	}
	published := apitest.EventsOfCheck(events, "k3", head)
	if len(published) == 0 || published[len(published)-1].State() != "yes" {
		t.Fatalf("the settles published %v for k3, want its pass last", apitest.EventLines(published))
	}
}
