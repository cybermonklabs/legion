//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerWait is a tester report whose decision waits: of the two applicable checks at the tested
// head, functional-proof has no result and unit-suite passed.
type testerWait struct {
	f         testserver.TaskSettlementFixture
	attempt   string
	binding   string
	tester    testserver.TourCaller
	facts     report.Facts
	receipt   report.Receipt
	received  time.Time
	architect string
	proof     api.CheckStateAtForTest
	suite     api.CheckStateAtForTest
}

// newTesterWait records a waiting tester report; with publish false, no check set at the tested
// head names the checks that apply.
func newTesterWait(t *testing.T, publish bool) testerWait {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	architect := f.Worker(t, "session-tester-wait-architect")
	apitest.WantStatus(t, "record the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
	w := testerWait{f: f, architect: architect.Token, attempt: f.Take(t, "test", f.Team), tester: f.Worker(t, "session-tester")}
	w.binding = f.ConfirmAt(t, w.attempt, w.tester, apitest.TaskWorkflowHead)
	w.proof = *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
	w.suite = *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "unit-suite", State: "yes", Version: 1})
	if publish {
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, w.proof, w.suite)
	}
	w.facts = report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	w.receipt = f.ReportFor(t, w.attempt, w.binding, w.tester, w.facts)
	var decision string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select r.task_decision, e.created_at from workflow_run_reports r
		join events e on e.issue_key = r.issue_key and e.type = $2 and e.payload->>'receipt' = r.id::text
		where r.issue_key = $1 and r.id = $3`, f.Issue.Key, report.Event, w.receipt.ID).Scan(&decision, &w.received); err != nil || decision != "waiting" {
		t.Fatalf("report %s: stored decision %q (%v), want waiting with the time Dispatch received it", w.receipt.ID, decision, err)
	}
	return w
}

// pass runs one pass of the notice job at now, on a server of its own over the fixture's database.
func (w testerWait) pass(t *testing.T, now time.Time) int {
	t.Helper()
	sent, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(w.f.Served), now)
	if err != nil {
		t.Fatalf("the notice pass at %s: %v", now.Format(time.RFC3339Nano), err)
	}
	return sent
}

func (w testerWait) notices(t *testing.T) []string {
	t.Helper()
	rows, err := w.f.Database.Pool.Query(t.Context(), `select body from messages where issue_key = $1 and target = $2 order by created_at, id`,
		w.f.Issue.Key, "session:"+w.architect)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return bodies
}

func (w testerWait) resolve(t *testing.T) {
	t.Helper()
	(*api.CheckStateAtStateForTest(&w.proof)), (*api.CheckStateAtReasonForTest(&w.proof)) = "yes", ""
	w.f.PublishAt(t, apitest.TaskWorkflowHead, nil, w.proof, w.suite)
	w.f.RequireStoredDecision(t, w.receipt.ID, "pass")
}

// v-testing-completion-serial: a tester report whose decision still waits ten minutes after its
// receipt gives the issue's architect one notice naming the task, the receipt and the applicable
// check with no decisive state, and the task stays in testing. Passes of two servers at once over
// the same database, a pass after them, the tester's retried report and a decision after the
// notice send no second notice. Each pass reads its time from its caller, so no test waits ten
// minutes.
func TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	if sent := w.pass(t, w.received.Add(api.TesterWaitNoticeAfter-time.Second)); sent != 0 || len(w.notices(t)) != 0 {
		t.Fatalf("a second before ten minutes the pass sent %d and the architect holds %q, want nothing", sent, w.notices(t))
	}

	deadline := w.received.Add(api.TesterWaitNoticeAfter)
	sent := make(chan int, 2)
	for range 2 {
		go func() {
			told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(w.f.Served), deadline)
			if err != nil {
				t.Errorf("a notice pass at ten minutes: %v", err)
			}
			sent <- told
		}()
	}
	if total := testwait.Receive(t, "the first of two passes at once", sent) + testwait.Receive(t, "the second of two passes at once", sent); total != 1 {
		t.Fatalf("two passes at once at ten minutes sent %d notices, want one", total)
	}
	notices := w.notices(t)
	if len(notices) != 1 {
		t.Fatalf("the architect holds %q, want one notice", notices)
	}
	for _, part := range []string{"`test`", w.attempt, w.receipt.ID, apitest.TaskWorkflowHead, "`functional-proof`"} {
		if !strings.Contains(notices[0], part) {
			t.Errorf("the notice %q does not name %s", notices[0], part)
		}
	}
	if strings.Contains(notices[0], "unit-suite") {
		t.Errorf("the notice %q names unit-suite, whose state is decisive", notices[0])
	}

	w.f.RequireStoredDecision(t, w.receipt.ID, "waiting")
	after := w.f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, after, w.attempt); !a.Current || a.Decision != report.TaskWaiting || a.PassStands ||
		apitest.TaskSlotIn(t, after, "test").Attempt != w.attempt || apitest.TaskSlotIn(t, after, "next").Ready || len(after.FailureRounds) != 0 {
		t.Fatalf("after the notice the test attempt is %+v and the workflow %+v, want the task still in testing", a, after)
	}

	if sent := w.pass(t, deadline.Add(time.Hour)); sent != 0 {
		t.Errorf("a pass after a restart sent %d notices, want none", sent)
	}
	if retried := w.f.ReportFor(t, w.attempt, w.binding, w.tester, w.facts); retried.ID != w.receipt.ID {
		t.Fatalf("the retried report has receipt %s, want %s", retried.ID, w.receipt.ID)
	}
	if sent := w.pass(t, deadline.Add(time.Hour)); sent != 0 {
		t.Errorf("a pass after the retried report sent %d notices, want none", sent)
	}
	w.resolve(t)
	if sent := w.pass(t, deadline.Add(2*time.Hour)); sent != 0 {
		t.Errorf("a pass after the decision sent %d notices, want none", sent)
	}
	if notices := w.notices(t); len(notices) != 1 {
		t.Fatalf("the architect holds %q, want the one notice", notices)
	}
}

// v-testing-completion-serial: where no current check set at the tested revision names the checks
// that apply, the one notice says so.
func TestATesterReportWithNoCheckSetToldTheArchitectNoneNamesItsChecks(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, false)
	if sent := w.pass(t, w.received.Add(api.TesterWaitNoticeAfter)); sent != 1 {
		t.Fatalf("the pass at ten minutes sent %d notices, want one", sent)
	}
	want := "no current check set at revision `" + apitest.TaskWorkflowHead + "` names the applicable checks"
	if notices := w.notices(t); len(notices) != 1 || !strings.Contains(notices[0], want) || !strings.Contains(notices[0], w.receipt.ID) {
		t.Fatalf("the architect holds %q, want one notice for receipt %s that says %q", notices, w.receipt.ID, want)
	}
}

// v-testing-completion-serial: a decision before ten minutes suppresses the notice, and a report
// whose launch is retired gets none.
func TestATesterReportDecidedEarlyOrRetiredGetsNoWaitNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(*testing.T, testerWait)
	}{
		{"decided before ten minutes", func(t *testing.T, w testerWait) { w.resolve(t) }},
		{"from a retired launch", func(t *testing.T, w testerWait) {
			apitest.SeedExec(t, w.f.Database, "retire the tester's launch", `
				update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`, w.f.Issue.Key, w.attempt)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTesterWait(t, true)
			tc.before(t, w)
			for _, after := range []time.Duration{api.TesterWaitNoticeAfter, time.Hour} {
				if sent := w.pass(t, w.received.Add(after)); sent != 0 {
					t.Errorf("the pass %s after the receipt sent %d notices, want none", after, sent)
				}
			}
			if notices := w.notices(t); len(notices) != 0 {
				t.Fatalf("the architect holds %q, want no notice", notices)
			}
		})
	}
}
