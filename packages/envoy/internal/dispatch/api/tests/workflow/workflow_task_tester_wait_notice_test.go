//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The spec's own figure, kept apart from the product's constant so a change of that constant
// fails these tests.
const testerWaitTenMinutes = 10 * time.Minute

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
	proof     delivery.CheckStateAtForTest
	suite     delivery.CheckStateAtForTest
}

// newTesterWait records a waiting tester report; with publish false, no check set at the tested
// head names the checks that apply.
func newTesterWait(t *testing.T, publish bool) testerWait {
	t.Helper()
	return testerWaitOf(t, testserver.NewTaskSettlementFixture(t, testerWaitPlan...), publish)
}

var testerWaitPlan = []map[string]any{{"id": "test", "role": "tester"}, {"id": "next", "role": "reviewer", "needs": []string{"test"}}}

func (w testerWait) besideAnotherIssue(t *testing.T) testerWait {
	t.Helper()
	f := w.f
	created := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Another issue", "spec": "# Spec\n\nWhat the other issue asks for.",
	}, "alice")
	f.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create another issue", created, http.StatusCreated))
	testserver.AwaitSettled(t, f.Database, f.Issue.Document)
	f.SetPlan(t, testerWaitPlan...)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	f.Team = uuid.NewString()
	return testerWaitOf(t, f, false)
}

func testerWaitOf(t *testing.T, f testserver.TaskSettlementFixture, publish bool) testerWait {
	t.Helper()
	architect := f.Worker(t, "session-tester-wait-architect-"+f.Issue.Key)
	apitest.WantStatus(t, "record the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
	w := testerWait{f: f, architect: architect.Token, attempt: f.Take(t, "test", f.Team), tester: f.Worker(t, "session-tester-"+f.Issue.Key)}
	w.binding = f.ConfirmAt(t, w.attempt, w.tester, apitest.TaskWorkflowHead)
	w.proof = *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
	w.suite = *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "unit-suite", State: "yes", Version: 1})
	if publish {
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, w.proof, w.suite)
	}
	w.facts = report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	w.receipt = f.ReportFor(t, w.attempt, w.binding, w.tester, w.facts)
	var decision string
	if err := f.Database.Pool.QueryRow(t.Context(), `select task_decision, received_at from workflow_run_reports where issue_key = $1 and id = $2`,
		f.Issue.Key, w.receipt.ID).Scan(&decision, &w.received); err != nil || decision != "waiting" {
		t.Fatalf("report %s: stored decision %q (%v), want waiting with the time Dispatch received it", w.receipt.ID, decision, err)
	}
	return w
}

// process answers the server dependencies of another process over the fixture's database: a pool
// of its own, so its writers queue apart from the fixture's. giveWay is how long a notice pass there
// lets the writes of a busy issue go first.
func (w testerWait) process(t *testing.T, giveWay time.Duration) core.Deps {
	t.Helper()
	deps := *api.ServerDepsForTest(w.f.Served)
	deps.Store = storetest.SecondProcess(t, w.f.Database)
	limits := deps.Store.Pool.TurnLimits()
	limits.GiveWay = giveWay
	deps.Store.Pool.SetTurnLimitsForTest(limits)
	return deps
}

// pass runs one pass of the notice job at now, on a server of its own over the fixture's pool.
func (w testerWait) pass(t *testing.T, now time.Time) int {
	t.Helper()
	sent, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(w.f.Served), now, time.Minute)
	if err != nil {
		t.Fatalf("the notice pass at %s: %v", now.Format(time.RFC3339Nano), err)
	}
	return sent
}

type testerWaitPass struct {
	sent int
	err  error
}

func (w testerWait) startPass(t *testing.T, deps core.Deps, issueBound time.Duration) <-chan testerWaitPass {
	t.Helper()
	ctx, ended := testwait.Context(t), make(chan testerWaitPass, 1)
	go func() {
		told, err := api.NoticeTesterWaitsForTest(ctx, deps, w.received.Add(testerWaitTenMinutes), issueBound)
		ended <- testerWaitPass{told, err}
	}()
	return ended
}

func (w testerWait) notices(t *testing.T) []string {
	t.Helper()
	rows, err := w.f.Database.Pool.Query(t.Context(), `
		select c.body from comments c join comment_mentions m on m.comment_id = c.id
		where c.issue_key = $1 and m.target = $2 order by c.created_at, c.id`,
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
	(*delivery.CheckStateAtStateForTest(&w.proof)), (*delivery.CheckStateAtReasonForTest(&w.proof)) = "yes", ""
	w.f.PublishAt(t, apitest.TaskWorkflowHead, nil, w.proof, w.suite)
	w.f.RequireStoredDecision(t, w.receipt.ID, "pass")
}

func TestAPassOfTheTesterWaitNoticesLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, false)
	other := w.besideAnotherIssue(t)
	storetest.RequireOneTimeToGiveWay(t, w.f.Database, store.IssueOwner(w.f.Issue.Key), store.IssueOwner(other.f.Issue.Key), func(ctx context.Context) error {
		sent, err := api.NoticeTesterWaitsForTest(ctx, *api.ServerDepsForTest(w.f.Served), other.received.Add(testerWaitTenMinutes), time.Minute)
		if err == nil && sent != 2 {
			err = fmt.Errorf("the pass sent %d notices, want one for each issue", sent)
		}
		return err
	})
}

// v-testing-completion-serial: a tester report whose decision still waits ten minutes after its
// receipt gives the issue's architect one notice naming the task, the receipt and the applicable
// check with no decisive state, and the task stays in testing. Two processes whose passes both
// wait for the issue's owner lock, a restarted process, the tester's retried report and a decision
// after the notice send no second notice. Each pass reads its time from its caller, so no test
// waits ten minutes.
func TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	if sent := w.pass(t, w.received.Add(testerWaitTenMinutes-time.Second)); sent != 0 || len(w.notices(t)) != 0 {
		t.Fatalf("a second before ten minutes the pass sent %d and the architect holds %q, want nothing", sent, w.notices(t))
	}

	deadline := w.received.Add(testerWaitTenMinutes)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.f.Database), w.f.Issue.Key)
	sent := make(chan int, 2)
	for _, deps := range []core.Deps{w.process(t, 0), w.process(t, 0)} {
		go func() {
			told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), deps, deadline, time.Minute)
			if err != nil {
				t.Errorf("a notice pass at ten minutes: %v", err)
			}
			sent <- told
		}()
	}
	apitest.AwaitWaitersBehind(t, hold.Tx, 2, "both processes' passes wait for the issue's owner lock", "the held owner lock", func() {
		select {
		case told := <-sent:
			t.Fatalf("a pass returned with %d notices while another process held the issue's owner lock", told)
		default:
		}
	})
	hold.Release()
	if total := testwait.Receive(t, "the first of two processes' passes", sent) + testwait.Receive(t, "the second of two processes' passes", sent); total != 1 {
		t.Fatalf("two processes' passes at ten minutes sent %d notices, want one", total)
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

	if told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), w.process(t, 0), deadline.Add(time.Hour), time.Minute); err != nil || told != 0 {
		t.Errorf("a restarted process's pass sent %d notices (%v), want none", told, err)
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

// The workflow snapshot gives a stored report the time Dispatch received it
// (workflow_run_reports.received_at), the time from which the report's ten-minute notice counts, so
// a daemon that reads the snapshot measures a report's age on the same clock. The answer holds to
// the route's published schema, and report.Receipt, the type the daemon decodes a report into,
// reads the time.
func TestTheWorkflowSnapshotGivesAReportTheTimeDispatchReceivedIt(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	response := apitest.WantStatus(t, "read the task workflow",
		w.f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	testserver.NewTourContract(t).Hold(t, w.f.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow"), response)

	var wire struct {
		Attempts []struct {
			ID     string                     `json:"id"`
			Report map[string]json.RawMessage `json:"report"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
		t.Fatalf("decode the workflow answer: %v: %s", err, response.Body)
	}
	var sent map[string]json.RawMessage
	for _, attempt := range wire.Attempts {
		if attempt.ID == w.attempt {
			sent = attempt.Report
		}
	}
	if id, _ := json.Marshal(w.receipt.ID); sent == nil || string(sent["id"]) != string(id) {
		t.Fatalf("the workflow answer gives attempt %s the report %s, want receipt %s: %s", w.attempt, sent["id"], w.receipt.ID, response.Body)
	}
	field, present := sent["received_at"]
	if !present {
		t.Fatalf("the workflow answer's report %s has no received_at, want %s: %s", w.receipt.ID, w.received.Format(time.RFC3339Nano), response.Body)
	}
	var at time.Time
	if err := json.Unmarshal(field, &at); err != nil || !at.Equal(w.received) {
		t.Fatalf("the workflow answer's report %s has received_at %s (%v), want the stored %s", w.receipt.ID, field, err, w.received.Format(time.RFC3339Nano))
	}

	decoded := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, response)
	for _, attempt := range decoded.Attempts {
		if attempt.ID != w.attempt {
			continue
		}
		if attempt.Report == nil || attempt.Report.ReceivedAt == nil || !attempt.Report.ReceivedAt.Equal(w.received) {
			t.Fatalf("report.Receipt reads the report of attempt %s as %+v, want received_at %s", w.attempt, attempt.Report, w.received.Format(time.RFC3339Nano))
		}
		return
	}
	t.Fatalf("report.IssueWorkflowSnapshot reads no attempt %s: %s", w.attempt, response.Body)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestATesterWaitNoticeThatAnInstallOvertakesIsWrittenAgainOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	w := newTesterWait(t, true)
	testserver.AwaitSettledDocuments(t, w.f.Database)
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	if sent := w.pass(t, w.received.Add(testerWaitTenMinutes)); sent != 1 {
		t.Fatalf("the pass that an install overtook sent %d notices, want one", sent)
	}
	if got := checks.Load(); got < 2 {
		t.Errorf("the pass reached %d commit checks, want one that the install overtakes and one after it", got)
	}
	if notices := w.notices(t); len(notices) != 1 || !strings.Contains(notices[0], w.receipt.ID) {
		t.Fatalf("the architect holds %q, want one notice for receipt %s", notices, w.receipt.ID)
	}
}

// v-testing-completion-serial: where no current check set at the tested revision names the checks
// that apply, the one notice says so.
func TestATesterReportWithNoCheckSetToldTheArchitectNoneNamesItsChecks(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, false)
	if sent := w.pass(t, w.received.Add(testerWaitTenMinutes)); sent != 1 {
		t.Fatalf("the pass at ten minutes sent %d notices, want one", sent)
	}
	want := "no current check set at revision `" + apitest.TaskWorkflowHead + "` names the applicable checks of `"
	if notices := w.notices(t); len(notices) != 1 || !strings.Contains(notices[0], want) || !strings.Contains(notices[0], w.receipt.ID) {
		t.Fatalf("the architect holds %q, want one notice for receipt %s that says %q", notices, w.receipt.ID, want)
	}
}

// v-testing-completion-serial: an issue whose owner lock another process holds waits no more than
// its own bound of a pass for its turn, and the pass returns without its notice; the next pass
// sends it.
func TestATesterWaitPassLeavesABusyIssueAfterItsBound(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.f.Database), w.f.Issue.Key)
	ended := w.startPass(t, w.process(t, 0), 200*time.Millisecond)
	select {
	case got := <-ended:
		if got.sent != 0 || got.err == nil || !strings.Contains(got.err.Error(), w.f.Issue.Key) {
			t.Errorf("the pass beside the held issue sent %d with error %v, want none and an error naming %s", got.sent, got.err, w.f.Issue.Key)
		}
	case <-time.After(20 * time.Second):
		hold.Release()
		testwait.Receive(t, "the pass's end once the issue's lock was released", ended)
		t.Fatal("the pass waited 20 s for the held issue, past its bound of 200 ms")
	}
	hold.Release()
	if sent := w.pass(t, w.received.Add(testerWaitTenMinutes)); sent != 1 {
		t.Fatalf("the pass after the release sent %d notices, want one", sent)
	}
}

// v-testing-completion-serial: a notice waits for its busy issue without a connection, and lets a
// write of the issue go first that came after it.
func TestATesterWaitNoticeLetsTheWritesOfItsIssueGoFirst(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	deps := w.process(t, time.Minute)
	ctx := context.Background()
	issue := store.IssueOwner(w.f.Issue.Key)
	release := storetest.HoldInTurn(t, deps.Store, issue)
	ended := w.startPass(t, deps, time.Minute)
	if got, early := storetest.AwaitWriterInMemory(t, deps.Store, "the notice pass", ended); early {
		t.Fatalf("the pass ended with %+v while a write held the issue", got)
	}
	if connections := deps.Store.Pool.Stat().AcquiredConns(); connections != 1 {
		t.Errorf("the process uses %d connections while its pass waits, want the holder's alone", connections)
	}
	type turn struct {
		tx  pgx.Tx
		err error
	}
	granted := make(chan turn, 1)
	go func() {
		tx, err := deps.Store.Pool.BeginInTurn(store.WithTurnRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, issue)
		})
		granted <- turn{tx, err}
	}()
	testwait.Until(t, "the pass and the later write to wait in memory", func() (int, bool) {
		waiting := deps.Store.Pool.WritersInMemoryForTest()
		return waiting, waiting == 2
	})
	release()
	later := testwait.Receive(t, "the later write to get its turn", granted)
	if later.err != nil {
		t.Fatal(later.err)
	}
	defer later.tx.Rollback(ctx)
	if notices := w.notices(t); len(notices) != 0 {
		t.Errorf("the later write got its turn after the notice %q, want it to go first", notices)
	}
	if err := later.tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the pass to end once the issue is free", ended); got.err != nil || got.sent != 1 || len(w.notices(t)) != 1 {
		t.Errorf("the pass ended with %+v and the architect holds %q, want one notice", got, w.notices(t))
	}
}

// v-testing-completion-serial: a stop of the issue after the tester's launch was bound, and its
// resume, fence that launch from its worker, but the stored report still waits for the checks and
// the checks still decide it. So the report is still owed its notice, and the notice is true.
func TestATesterReportWaitingAcrossAStopAndResumeIsToldAndThenDecided(t *testing.T) {
	t.Parallel()
	w := newTesterWait(t, true)
	apitest.SetIssueStatus(t, w.f.Handler, w.f.Issue.Key, "backlog")
	apitest.SetIssueStatus(t, w.f.Handler, w.f.Issue.Key, "todo")
	var stoppedAfter, resumed, open bool
	if err := w.f.Database.Pool.QueryRow(t.Context(), `select
			exists (select 1 from workflow_task_issue_lifecycle e
				where e.issue_key = $1 and e.stops_work and e.id > l.team_lifecycle_event_id),
			coalesce((select not e.stops_work from workflow_task_issue_lifecycle e
				where e.issue_key = $1 order by e.seq desc limit 1), false),
			not l.retired
		from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		w.f.Issue.Key, w.attempt).Scan(&stoppedAfter, &resumed, &open); err != nil || !stoppedAfter || !resumed || !open {
		t.Fatalf("premise: a stop after the launch's binding %t, the issue resumed %t, the launch open %t (%v); want all three",
			stoppedAfter, resumed, open, err)
	}
	if sent := w.pass(t, w.received.Add(testerWaitTenMinutes)); sent != 1 {
		t.Fatalf("the pass at ten minutes after a stop and resume sent %d notices, want one", sent)
	}
	w.resolve(t)
	if notices := w.notices(t); len(notices) != 1 || !strings.Contains(notices[0], w.receipt.ID) {
		t.Fatalf("the architect holds %q, want the one notice for receipt %s", notices, w.receipt.ID)
	}
}

// v-testing-completion-serial: a decision before ten minutes suppresses the notice, and a report
// whose launch is retired, whose issue is closed or whose attempt a fold fenced gets none.
func TestATesterReportDecidedEarlyOrNoLongerLiveGetsNoWaitNotice(t *testing.T) {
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
		{"of a closed issue", func(t *testing.T, w testerWait) {
			apitest.SeedExec(t, w.f.Database, "close the issue", `update issues set closed_at = now() where key = $1`, w.f.Issue.Key)
		}},
		{"of an attempt a fold fenced", func(t *testing.T, w testerWait) {
			apitest.SeedExec(t, w.f.Database, "fence the tester's attempt as a fold does", `
				update workflow_task_attempts set task = jsonb_set(task, '{revoked_by_fold}', 'true'::jsonb)
				where issue_key = $1 and id = $2`, w.f.Issue.Key, w.attempt)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTesterWait(t, true)
			tc.before(t, w)
			for _, after := range []time.Duration{testerWaitTenMinutes, time.Hour} {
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
