//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestAWriteThatLeavesItsIndexOwesTheStatesOfItsChecks(t *testing.T) {
	t.Parallel()
	const bound = 20
	rows := "\n" + strings.Repeat("A line of its own.\n\n", bound)
	rig := testserver.NewCheckStatesRigOf(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server answers."),
		apitest.CheckStatesRigOptions{DeferBlockIndexBlocks: bound}, apitest.SettlerServerOptions{}, nil)
	writeSettlerBranchHead(t, rig, apitest.CiJobRepository, 70, "legion/work", "", apitest.EachHeadH1, apitest.FormerSecond(0))
	testserver.RecordStored(t, rig.Handler, rig.Issue, "k1", apitest.EachHeadH1)
	settleBy(t, rig, rig.Settler)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held || row.State != "yes" {
		t.Fatalf("before the write, the state of k1 is %+v (held %t), want yes", row, held)
	}
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks != 0 {
		t.Fatalf("the settle before the write left %d marks, so a mark after it says nothing of the write", marks)
	}

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server answers in time.")+rows)
	if indexed := apitest.BlockIndexVersion(t, rig.Database, rig.Verification); indexed != nil {
		t.Fatalf("the upload indexed version %d itself, want its index left to the pass", *indexed)
	}
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks == 0 {
		t.Error("the upload owed no settle of the issue's states, want one before its index pass")
	}
	apitest.WantEvents(t, "the settle before the index pass", settleBy(t, rig, rig.Settler),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})

	testserver.ReconcileBlockIndexPass(t, (*api.ServerDepsForTest(rig.Served)))
	apitest.RequireIndexedAt(t, rig.Database, rig.Verification, 2)
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks == 0 {
		t.Error("the index pass owed no settle of the issue's states, want one with no further write")
	}
	if events := settleBy(t, rig, rig.Settler); len(events) != 0 {
		t.Errorf("the settle after the index pass published %v, want nothing", apitest.EventLines(events))
	}
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held || row.State != "no" {
		t.Errorf("after the index pass, the state of k1 is %+v (held %t), want no", row, held)
	}
}

func TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	a, b := rig.Settler, rig.NewSettler(t, "check states of a second process")
	testserver.SettleOwedBy(t, rig.Database, b)
	ctx := poolguard.WithTransactionTracking(t.Context())
	var k1 []apitest.CheckStatesEvent

	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); held {
		t.Fatalf("step 1: a state of k1 at H1 is published before #70 is at H1: %s/%s", row.State, row.Reason)
	}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "step 1", apitest.EventsOfCheck(settleBy(t, rig, b), "k1", apitest.EachHeadH1), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	wantPublishedIsComputed(t, "step 1", rig, "k1", apitest.EachHeadH1)

	pass := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	hold := newHoldOnce(t)
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(a))) = hold.Hook
	after := apitest.LastEventID(t, rig.Database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(a, ctx, rig.Issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle")
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Fatalf("step 2: A published %v while it was held after its compute, want nothing before its release", apitest.EventLines(events))
	}
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held || row.State != "no" || row.Reason != "no_result" {
		t.Fatalf("step 2: while A is held after its compute, the stored state of k1 at H1 is %s/%s (held %v), want no/no_result, step 1's", row.State, row.Reason, held)
	}
	if retracted := apitest.RetractAsPerson(t, rig.Handler, pass, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if ran, _, _ := delivery.CheckStatesSettlerSettleForTest(b, ctx, rig.Issue); ran {
		t.Fatal("B settled ACME-1 while A held its lease")
	}
	hold.Release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(a))) = nil
	step := apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, rig.Database, after), "k1", apitest.EachHeadH1)
	apitest.WantEvents(t, "step 2", step, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 2", rig, "k1", apitest.EachHeadH1)

	pass = testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	step = apitest.EventsOfCheck(settleBy(t, rig, a), "k1", apitest.EachHeadH1)
	apitest.WantEvents(t, "step 3, A", step, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	k1 = append(k1, step...)
	if retracted := apitest.RetractAsPerson(t, rig.Handler, pass, "Writer 2 retracts the pass again."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's second retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	step = apitest.EventsOfCheck(settleBy(t, rig, b), "k1", apitest.EachHeadH1)
	apitest.WantEvents(t, "step 3, B", step, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 3", rig, "k1", apitest.EachHeadH1)

	pass = testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	if retracted := apitest.RetractAsPerson(t, rig.Handler, pass, "Writer 2 retracts before a settle."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's third retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if events := settleBy(t, rig, a); len(events) != 0 {
		t.Fatalf("step 4: a record and its retraction settled together published %v, want nothing", apitest.EventLines(events))
	}
	wantPublishedIsComputed(t, "step 4", rig, "k1", apitest.EachHeadH1)

	writer3, err := rig.Database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin writer 3: %v", err)
	}
	testcleanup.Add(t, func() { _ = writer3.Rollback(context.Background()) })
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := writer3.Exec(ctx, sql, args...)
		return err
	}, "k1", apitest.EachHeadH1)
	var writer3Marks []int64
	if err := writer3.QueryRow(context.Background(),
		`select coalesce(array_agg(id order by id), '{}') from check_states_owed where issue_key = $1`, rig.Issue).Scan(&writer3Marks); err != nil {
		t.Fatalf("read writer 3's marks: %v", err)
	}
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "implementer", "pass", apitest.EachHeadH1)
	k2Marks := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
	if len(writer3Marks) == 0 || len(k2Marks) == 0 || writer3Marks[len(writer3Marks)-1] >= k2Marks[0] {
		t.Fatalf("step 5: writer 3's marks are %v and the marks of k2's pass %v, want marks of each, writer 3's of the lower ids", writer3Marks, k2Marks)
	}
	hold = newHoldOnce(t)
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(a))) = hold.Hook
	after = apitest.LastEventID(t, rig.Database)
	go func() {
		ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(a, ctx, rig.Issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle of k2")
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Fatalf("step 5: A published %v while it was held after its compute, want nothing before its release", apitest.EventLines(events))
	}
	if err := writer3.Commit(context.Background()); err != nil {
		t.Fatalf("commit writer 3: %v", err)
	}
	hold.Release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle in step 5 answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(a))) = nil
	events := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "step 5", events, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	k1 = append(k1, apitest.EventsOfCheck(events, "k1", apitest.EachHeadH1)...)
	wantPublishedIsComputed(t, "step 5", rig, "k1", apitest.EachHeadH1)

	apitest.WantEvents(t, "the events of k1 at H1 after step 1", k1,
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"},
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"},
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
}

type loopReport struct {
	at, made time.Time
	armed    bool
}

type loopWaits struct {
	reports testwait.Stream[loopReport]
	count   atomic.Int64
}

func anyLoopReport(loopReport) bool { return true }

func runServedCheckStatesLoop(t *testing.T, rig *testserver.CheckStatesRig, wake <-chan struct{}) *loopWaits {
	t.Helper()
	if (*api.ServerCheckStatesScheduleForTest(rig.Served)) != delivery.CheckStatesProductionForTest {
		t.Fatalf("the server runs the schedule %+v, want production's %+v", (*api.ServerCheckStatesScheduleForTest(rig.Served)), delivery.CheckStatesProductionForTest)
	}
	waits := &loopWaits{}
	(*core.CheckStatesHooksWaitingForTest(api.ServerCheckStatesHooksForTest(rig.Served))) = func(at time.Time, armed bool) {
		waits.count.Add(1)
		waits.reports.Add(loopReport{at: at, made: time.Now(), armed: armed})
	}
	leases, err := rig.Callers.For("check states loop")
	if err != nil {
		t.Fatalf("reserve the loop's lease connection: %v", err)
	}
	background := api.ServerBackgroundForTest(rig.Served)
	apitest.RunCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) { background.RunCheckStates(ctx, leases, wake) }, wake)
	return waits
}

type checkStatesHub struct {
	wake                    <-chan struct{}
	connected, disconnected chan struct{}
	gate                    chan struct{}
	pid                     atomic.Uint32
}

func startCheckStatesHub(t *testing.T, database *store.Store) *checkStatesHub {
	t.Helper()
	h := &checkStatesHub{connected: make(chan struct{}, 8), disconnected: make(chan struct{}, 8), gate: make(chan struct{})}
	dials := 0
	hub := &pglisten.Hub{Owner: "check states test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		dials++
		if dials > 1 {
			select {
			case <-h.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := database.Pool.Listener(ctx)
		if err == nil {
			h.pid.Store(conn.PgConn().PID())
		}
		return conn, err
	}}
	h.wake = hub.Wake(delivery.CheckStatesOwedChannel)
	hub.OnConnected(func() { h.connected <- struct{}{} })
	hub.OnDisconnected(func() { h.disconnected <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the check states hub to stop", done)
	})
	testwait.Receive(t, "the hub's first LISTEN", h.connected)
	testwait.Until(t, "the hub's signal after its first LISTEN", func() (int, bool) { return len(h.wake), len(h.wake) == 1 })
	return h
}

func (h *checkStatesHub) disconnect(t *testing.T, database *store.Store) {
	t.Helper()
	pid := h.pid.Load()
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select pg_terminate_backend($1)`, int32(pid)).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the backend of the hub's connection, pid %d: ended %t, %v", pid, ended, err)
	}
	testwait.Receive(t, "the hub to close its connection", h.disconnected)
}

func (h *checkStatesHub) Reconnect(t *testing.T) {
	t.Helper()
	close(h.gate)
	testwait.Receive(t, "the hub's LISTEN on its new connection", h.connected)
}

func startIdleHubbedLoop(t *testing.T, rig *testserver.CheckStatesRig) (*checkStatesHub, *loopWaits) {
	t.Helper()
	hub := startCheckStatesHub(t, rig.Database)
	loop := runServedCheckStatesLoop(t, rig, hub.wake)
	for _, what := range []string{"the loop's attempt at start", "the loop's attempt the first LISTEN's signal earned"} {
		if attempt := testwait.Next(t, what, &loop.reports, anyLoopReport); !attempt.armed {
			t.Fatalf("%s is a rest, want an armed attempt", what)
		}
	}
	if rest := testwait.Next(t, "the loop's wait once those passes ended", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("with nothing owed and no mark held for later, the loop armed its timer for %s on, want no timer", rest.at.Sub(rest.made))
	}
	return hub, loop
}

func TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	after := apitest.LastEventID(t, rig.Database)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	loop := runServedCheckStatesLoop(t, rig, make(chan struct{}))
	if start := testwait.Next(t, "the loop's attempt at start", &loop.reports, anyLoopReport); !start.armed {
		t.Fatalf("the loop's first report is a rest: it ran no pass at its start, so the mark written before it stays owed (%d marks of %s)",
			apitest.MarksOf(t, rig.Database, rig.Issue), rig.Issue)
	}
	if rest := testwait.Next(t, "the loop's wait after its pass at start", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("after its pass at start the loop armed its timer for %s on, want no timer: nothing is owed and no mark is held for later", rest.at.Sub(rest.made))
	}
	apitest.WantEvents(t, "the pass at start", apitest.CheckStateEventsAfter(t, rig.Database, after), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the pass at start left %d marks of %s", left, rig.Issue)
	}
}

func TestWindowReadinessWakeSurvivesAnOlderSettlerDrainingItsMark(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	testserver.SettleOwed(t, rig)
	want := report.TaskGitHubReadinessWake{Repository: apitest.CiJobRepository, Number: 70, Head: apitest.EachHeadH1}
	rig.Exec(t, `
		insert into workflow_task_github_readiness_owed (issue_key, repository, number, head, basis, pending)
		values ($1, $2, $3, $4, '["main", "base", "APPROVED", "MERGEABLE", null]', true)`,
		rig.Issue, want.Repository, want.Number, want.Head)
	rig.Owe(t, rig.Issue)
	rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)

	after := apitest.LastEventID(t, rig.Database)
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(issue string) {
		var count int
		if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and id > $2 and type = $3`,
			issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&count); err != nil || count != 0 {
			t.Errorf("before the new settler committed: typed wakes = %d, error = %v", count, err)
		}
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)

	var got report.TaskGitHubReadinessWake
	if err := rig.Database.Pool.QueryRow(ctx, `select payload from events where issue_key = $1 and id > $2 and type = $3`,
		rig.Issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&got); err != nil || got != want {
		t.Fatalf("typed issue wake after settlement = %+v, error = %v, want %+v", got, err, want)
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	var count int
	if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and id > $2 and type = $3`,
		rig.Issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&count); err != nil || count != 1 {
		t.Fatalf("typed issue wakes after a second pass = %d, error = %v, want one", count, err)
	}
}

func TestApprovingAVerificationChangeWakesCheckSettlementAtTheSameHead(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the approved v1 pass", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully and prints a receipt."))
	if draft := testserver.SettleOwed(t, rig); len(draft) != 0 {
		t.Errorf("the unapproved draft published %v, want no change to the standing pass", apitest.EventLines(draft))
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the draft settle left %d marks; approval must be the only new cause of settlement", left)
	}
	hub := startCheckStatesHub(t, rig.Database)
	testwait.Receive(t, "the first LISTEN's wake", hub.wake)

	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
	if due := dueMarksHeld(t, rig.Database, rig.Issue); due == 0 {
		t.Fatal("approving Verification v2 left no due check-state mark")
	}
	testwait.Receive(t, "the wake from approving Verification v2", hub.wake)
	events := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "approval at the unchanged head", events, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	event := events[0]
	if version := event.Payload.CheckVersion; version == nil || *version != 2 ||
		!slices.Equal(event.Payload.PullRequests, []int{70}) || len(event.Payload.Results) != 0 {
		t.Fatalf("approval published %+v, want version 2 of the check for the same pull request, with no result that counts", event.Payload)
	}
	wantQuiet(t, "approval made the pass stale", events, false)
}

func TestRequestingChangesToApprovedVerificationRestoresThePriorApproval(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the approved v1 pass", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully and prints a receipt."))
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
	apitest.WantEvents(t, "the approved v2 check", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("settling the approval of v2 left %d marks; requesting changes must supply the next mark", left)
	}

	review := apitest.ReviewDocument(t, rig.Handler, rig.Verification, "alice", "changes_requested", "Keep the receipt optional.")
	if review.Version != 2 || review.State != "changes_requested" {
		t.Fatalf("review = %+v, want changes requested on v2", review)
	}
	t.Run("settle", func(t *testing.T) {
		if due := dueMarksHeld(t, rig.Database, rig.Issue); due == 0 {
			t.Fatal("requesting changes to approved Verification v2 left no due check-state mark")
		}
		apitest.WantEvents(t, "the pass of v1 restored at the same head", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	})
	t.Run("read", func(t *testing.T) {
		got := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check)
		if got.Version != 1 || got.PassStands.Answer != model.PassStandsYes {
			t.Errorf("current check version = %d, pass = %s; want v1 with its pass restored", got.Version, got.PassStands.Answer)
		}
	})
	t.Run("record", func(t *testing.T) {
		response := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record a pass after requesting changes to v2: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.CheckVersion; got != 1 {
			t.Errorf("recorded check version = %d, want 1", got)
		}
	})
}

func TestChangingAProjectsApprovalRequirementOwesCheckSettlement(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the original pass", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully and prints a receipt."))
	if draft := testserver.SettleOwed(t, rig); len(draft) != 0 {
		t.Fatalf("the draft published %v instead of keeping the approved result", apitest.EventLines(draft))
	}
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepCriteria})
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks != 0 {
		t.Fatalf("changing the named step without changing the approval requirement left %d marks", marks)
	}

	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{})
	apitest.WantEvents(t, "stopping approval at the same head", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})

	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.WantEvents(t, "requiring approval again at the same head", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})
}

func TestAMarkWrittenWhileTheHubHasNoConnectionIsSettledByThePassAfterItsNextLISTEN(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	hub, loop := startIdleHubbedLoop(t, rig)

	hub.disconnect(t, rig.Database)
	reported := loop.count.Load()
	after := apitest.LastEventID(t, rig.Database)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	if due := dueMarksHeld(t, rig.Database, rig.Issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.Issue)
	}
	if more := loop.count.Load() - reported; more != 0 {
		t.Fatalf("the loop reported %d waits while the hub had no connection, want none: no wake and no timer may start a pass", more)
	}

	hub.Reconnect(t)
	testwait.Next(t, "the loop to rest after the pass the hub's new LISTEN earned", &loop.reports, func(report loopReport) bool { return !report.armed })
	apitest.WantEvents(t, "the pass after the new LISTEN", apitest.CheckStateEventsAfter(t, rig.Database, after), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the pass after the new LISTEN left %d marks of %s", left, rig.Issue)
	}
}

func TestJoinedSettlementRetriesAStaleReadWithBackoff(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	testserver.SettleOwed(t, rig)
	rig.Owe(t, rig.Issue)
	ctx := poolguard.WithTransactionTracking(t.Context())

	for _, round := range []struct {
		failures int64
		later    bool
	}{{failures: 0}, {failures: 1, later: true}} {
		marks, failures, err := delivery.DueMarksOfForTest(ctx, rig.Database.Pool, rig.Issue)
		if err != nil || len(marks) != 1 || failures != round.failures {
			t.Fatalf("stale retry round %d started with marks %v and %d failures: %v", round.failures, marks, failures, err)
		}
		if _, err := delivery.CheckStatesSettlerPublishForTest(rig.Settler, ctx, rig.Issue, marks, failures, *delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{RecheckJoined: true})); err != nil {
			t.Fatal(err)
		}
		left := apitest.MarksHeld(t, rig.Database, rig.Issue)
		if len(left) != 1 || left[0].Id == marks[0] || left[0].Failures != failures+1 || (left[0].DueIn > 0) != round.later {
			t.Fatalf("stale retry round %d left %+v, want one new mark with %d failures and due later=%t", failures, left, failures+1, round.later)
		}
	}
}

type receiptCoverageQueryer struct {
	*store.Pool
	samples int
	started time.Time
}

func (q *receiptCoverageQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == "select clock_timestamp()" {
		q.samples++
		return q.Pool.QueryRow(ctx, `select $1::timestamptz`, q.started)
	}
	return q.Pool.QueryRow(ctx, sql, args...)
}

func TestTheSettlerRetriesWhileAnotherRepositoryHasAPendingCIReceipt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	ctx, pool := t.Context(), rig.Database.Pool
	_, url := testnats.Start(t)
	take := testnats.WatchJetStreamRequests(t, url)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || !consumer.Exists {
		t.Fatalf("receipt consumer: %+v, %v", consumer, err)
	}
	if requests := take(); !slices.ContainsFunc(requests, func(request testnats.JetStreamRequest) bool {
		return request.Subject == "$JS.API.CONSUMER.INFO."+cievidence.ReceiptsStream+"."+cievidence.ReceiptsDurable
	}) {
		t.Fatalf("wire control missed the receipt durable info request: %v", requests)
	}
	noHub := func() {
		t.Helper()
		if requests := take(); len(requests) != 0 {
			t.Errorf("settlement sent %d hub requests, main sends zero: %v", len(requests), requests)
		}
	}
	coverage := &receiptCoverageQueryer{Pool: pool, started: testserver.DatabaseNow(t, pool)}
	rig.Exec(t, `insert into ci_event_positions
		(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at, covered_at, last_receipt_fetch_at)
		values ($1, 0, $2, $3, 0, now(), now(), clock_timestamp(), clock_timestamp())`, cievidence.ReceiptsDurable, receipts.Epoch, consumer.Created)
	reader := cievents.NewServingReader(coverage, nil)
	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = reader
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	rig.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`,
		apitest.CiJobRepository, eachHeadH3)
	before := testserver.SettleOwed(t, rig)
	noHub()
	wantCISuccess(t, "repository A's current head before a receipt is pending", apitest.EventsOfCheck(before, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	wantCISuccess(t, "repository A's former head before a receipt is pending", apitest.EventsOfCheck(before, "k3", eachHeadH3), eachHeadH3)
	if coverage.samples != 1 {
		t.Errorf("settling repository A sampled receipt coverage %d times for its two heads, want 1", coverage.samples)
	}

	body := map[string]any{
		"repository": map[string]any{"full_name": "acme/other"},
		"sha":        eachHeadH2, "context": "build", "state": "success",
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{
		Event: "status", Delivery: "other-repository-settler-receipt", Body: body, EventID: "other-repository-settler-event",
	}
	ciCopy, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatal("the status of repository B produced no CI copy")
	}
	ciCopy.Topic = contracts.GitHubCICopyReferenceStreamSubject(ciCopy.Topic)
	publish := func(item contracts.Envelope, stream string) uint64 {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(item.Topic, data)
		if err != nil || ack.Stream != stream || ack.Sequence == 0 {
			t.Fatalf("store %s for repository B: ack=%+v, err=%v", stream, ack, err)
		}
		return ack.Sequence
	}
	copies, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptForCopy(input, publish(ciCopy, cievidence.CopiesStream), copies.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := publish(contracts.GitHubCIReceiptForDispatch(ciCopy, receipt), cievidence.ReceiptsStream)
	coverage.started = testserver.DatabaseNow(t, pool)
	rig.Exec(t, `update ci_event_positions set last_receipt_fetch_at = clock_timestamp()
		where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	take()
	head, err := reader.Read(ctx, apitest.CiJobRepository, apitest.EachHeadH1)
	if err != nil || !head.Known || len(head.Missing) != 1 || head.Missing[0].Reason != cievents.GapCIReceiptsUnprocessed {
		t.Fatalf("repository A with repository B's pending receipt: known=%t, gaps=%+v, err=%v", head.Known, head.Missing, err)
	}

	rig.Owe(t, rig.Issue)
	began := testserver.DatabaseNow(t, pool)
	if events := testserver.SettleOwed(t, rig); len(events) != 0 {
		t.Errorf("settling repository A published events while repository B's receipt was pending: %+v", events)
	}
	noHub()
	var state string
	if err := pool.QueryRow(ctx, `select state from check_states
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k3'`,
		rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&state); err != nil || state != "yes" {
		t.Errorf("repository A's published check is %q (%v), want its earlier pass", state, err)
	}
	retry := apitest.MarksHeld(t, rig.Database, rig.Issue)
	apitest.WantRetryDuring(t, retry, began, testserver.DatabaseNow(t, pool), (*core.CheckStatesScheduleRetryForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))))

	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	deliveries, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("fetch repository B's receipt: deliveries=%d, err=%v", len(deliveries), err)
	}
	delivery := deliveries[0]
	position, err := delivery.Metadata()
	if err != nil || position.Stream != cievidence.ReceiptsStream || position.Sequence.Stream != receiptSeq {
		t.Fatalf("repository B receipt position: %+v, err=%v", position, err)
	}
	cieventstest.Apply(t, pool, cievents.Raw{
		Subject: delivery.Subject, Data: delivery.Data, Stream: position.Stream,
		StreamEpoch: receipts.Epoch, StreamSeq: receiptSeq, PublishedAt: position.Timestamp,
	})
	coverage.started = testserver.DatabaseNow(t, pool)
	rig.Exec(t, `update ci_event_positions set last_applied_seq = $1, covered_through_seq = $1,
		covered_at = clock_timestamp(), last_receipt_fetch_at = clock_timestamp()
		where durable = $2 and worker = 0`, int64(receiptSeq), cievidence.ReceiptsDurable)
	if err := delivery.AckSync(); err != nil {
		t.Fatal(err)
	}
	take()
	head, err = reader.Read(ctx, apitest.CiJobRepository, apitest.EachHeadH1)
	if err != nil || !head.Whole() {
		t.Fatalf("repository A after applying B's receipt: known=%t, gaps=%+v, err=%v", head.Known, head.Missing, err)
	}
	if marks := apitest.MarksHeld(t, rig.Database, rig.Issue); !slices.Equal(markIDs(marks), markIDs(retry)) {
		t.Fatalf("applying B's receipt left A's marks %+v, want only the original retry %+v", marks, retry)
	}

	rig.Exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].Id)
	coverage.samples = 0
	apitest.WantEvents(t, "repository A's retry after B's receipt was processed", testserver.SettleOwed(t, rig))
	noHub()
	if coverage.samples != 1 {
		t.Errorf("retrying repository A sampled receipt coverage %d times for its two heads, want 1", coverage.samples)
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Errorf("repository A's completed retry left %d marks, want none", left)
	}
}

func TestTheSettlersRetriesDoubleFromHalfAMinuteToTenMinutes(t *testing.T) {
	t.Parallel()
	settler := delivery.NewCheckStatesSettlerForTest(core.Deps{}, nil, delivery.CheckStatesProductionForTest, core.CheckStatesHooksForTest{})
	want := []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute,
	}
	var got []time.Duration
	for failures := range want {
		got = append(got, delivery.CheckStatesSettlerRetryAfterForTest(settler, int64(failures)))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the waits of a mark with 0, 1, 2, ... failures before it = %v, want %v", got, want)
	}
}

// TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater: the loop runs as the server
// runs it, woken by a hub of its own, and rests with no timer. (a) Once the server's reads of
// Dispatch's CI record fail, a write marks the issue. The settle leaves a retry mark without
// publishing k3, and the loop arms its timer for that mark.
// (b) A mark due 5 minutes on is inserted as another process's settle
// leaves one, the release before this one's included: its insert notifies
// (check_states_owed_notify_later), so the resting loop wakes and arms its timer for that due time.
// (c) With its timer armed for a mark due 10 minutes on, the loop is woken by a mark due 5
// minutes on and moves its timer earlier, to the new mark's due time: the earliest of the marks
// held, read while a later timer stands. Each fails at a loop that, idle, arms its timer a second
// on, a period; without the migration's trigger, and with no periodic pass, (b)'s and
// (c)'s loops never wake; with the latest due time read in place of the earliest, (c)'s loop
// keeps its timer for the later mark.
func TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater(t *testing.T) {
	t.Parallel()
	deadline := func(t *testing.T, rig *testserver.CheckStatesRig, loop *loopWaits, what string, due, processBefore, dbBefore time.Time) {
		t.Helper()
		armed := testwait.Next(t, what, &loop.reports, func(report loopReport) bool {
			return report.armed && report.at.Sub(report.made) > core.CheckStatesScheduleMinGapForTest(&delivery.CheckStatesProductionForTest)
		})
		dbAfter := testserver.DatabaseNow(t, rig.Database.Pool)
		wait, most, least := armed.at.Sub(armed.made), due.Sub(dbBefore), due.Sub(dbAfter)-armed.made.Sub(processBefore)
		if wait > most+time.Millisecond || wait < least-time.Millisecond {
			t.Fatalf("%s: the loop armed its timer %s on, want the wait to the mark's due time %s: between %s and %s", what, wait, due, least, most)
		}
	}
	t.Run("a mark its own settle left", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		wantCISuccess(t, "k3 at H1", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		if held := apitest.MarksOf(t, rig.Database, rig.Issue); held != 0 {
			t.Fatalf("the settle of #70 at H1 left %d marks of %s, want none", held, rig.Issue)
		}
		api.ServerDepsForTest(rig.Served).CIEvidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		_, loop := startIdleHubbedLoop(t, rig)
		after := apitest.LastEventID(t, rig.Database)
		processBefore, dbBefore := time.Now(), testserver.DatabaseNow(t, rig.Database.Pool)
		rig.Exec(t, `with unpublished as (
			update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k3'
			returning issue_key
		) select check_states_owe(issue_key) from unpublished`, rig.Issue)
		testwait.Until(t, "the loop's settle to leave a CI retry mark", func() ([]apitest.CheckStateMark, bool) {
			marks := apitest.MarksHeld(t, rig.Database, rig.Issue)
			return marks, len(marks) == 1 && marks[0].Failures == 1
		})
		marks := apitest.MarksHeld(t, rig.Database, rig.Issue)
		if len(marks) != 1 || marks[0].Failures != 1 || marks[0].DueIn <= 2*core.CheckStatesScheduleMinGapForTest(&delivery.CheckStatesProductionForTest) {
			t.Fatalf("the marks of %s after the settle are %+v, want one retry mark, due %s on", rig.Issue, marks, (*core.CheckStatesScheduleRetryForTest(&delivery.CheckStatesProductionForTest)))
		}
		deadline(t, rig, loop, "the loop's timer after the settle that left its retry mark", marks[0].DueAt, processBefore, dbBefore)
		apitest.WantEvents(t, "the loop's failed CI read", apitest.CheckStateEventsAfter(t, rig.Database, after))
		var state string
		var seq int64
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select state, event_seq from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k3'
		`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&state, &seq)
		if err != nil || state != "yes" || seq != 0 {
			t.Fatalf("k3 at H1 after the failed read = %q at sequence %d (%v); want the unchanged unpublished pass", state, seq, err)
		}
	})
	t.Run("a mark another process left", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		var due time.Time
		processBefore, dbBefore := time.Now(), testserver.DatabaseNow(t, rig.Database.Pool)
		if err := rig.Database.Pool.QueryRow(testwait.Context(t), `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + interval '5 minutes', 1)
			returning due_at`, rig.Issue).Scan(&due); err != nil {
			t.Fatalf("leave a mark of %s due 5 minutes on: %v", rig.Issue, err)
		}
		deadline(t, rig, loop, "the loop's timer after another process left a mark for later", due, processBefore, dbBefore)
	})
	t.Run("an earlier mark while a later one's timer stands", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		leave := func(what string, in time.Duration) time.Time {
			t.Helper()
			var due time.Time
			processBefore, dbBefore := time.Now(), testserver.DatabaseNow(t, rig.Database.Pool)
			if err := rig.Database.Pool.QueryRow(testwait.Context(t), `
				insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), 1)
				returning due_at`, rig.Issue, in.Seconds()).Scan(&due); err != nil {
				t.Fatalf("leave a mark of %s due %s on: %v", rig.Issue, in, err)
			}
			deadline(t, rig, loop, what, due, processBefore, dbBefore)
			return due
		}
		later := leave("the loop's timer for the mark due 10 minutes on", 10*time.Minute)
		earlier := leave("the loop's timer once a mark due 5 minutes on is left beside it", 5*time.Minute)
		if !earlier.Before(later) {
			t.Fatalf("the second mark is due at %s and the first at %s, want the second first", earlier, later)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAMarkThatFallsDueWhileAPassRunsEarnsTheNextPass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	second := rig.FileIssue(t, "A second issue")
	testserver.SettleOwed(t, rig)
	rig.Exec(t, `insert into check_states_owed (issue_key, due_at) values ($1, now() + interval '1 hour')`, second)
	rig.Owe(t, rig.Issue)
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(issue string) {
		if issue == rig.Issue {
			rig.Exec(t, `update check_states_owed set due_at = now() - interval '1 millisecond' where issue_key = $1`, second)
		}
	}
	next := delivery.CheckStatesSettlerPassForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()))
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want its settle to have deleted them", left, rig.Issue)
	}
	if due := dueMarksHeld(t, rig.Database, second); due != 1 {
		t.Fatalf("%s holds %d due marks after the pass, want the one that fell due while it ran", second, due)
	}
	if next.IsZero() || next.After(time.Now()) {
		t.Fatalf("the pass answers its next pass at %v, want no later than now: a mark of %s fell due while it ran", next, second)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassPublishesTheStateAWithholdingReleaseStoredWhileItHeldTheIssuesLease(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	seqs := storedSeqs(t, rig, apitest.EachHeadH1)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	if due := dueMarksHeld(t, rig.Database, rig.Issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.Issue)
	}
	leases, err := rig.Callers.For("a settle of a release that withholds the event")
	if err != nil {
		t.Fatalf("reserve the withholding settle's lease connection: %v", err)
	}
	after := apitest.LastEventID(t, rig.Database)
	var next time.Time
	held := duty.Exclusive(ctx, nil, leases, delivery.CheckStatesLeasePrefixForTest+rig.Issue, time.Time{}, 0, func(context.Context) {
		rig.Exec(t, `update check_states set state = 'no', reason = 'fail', roles = '{tester}', event_seq = 0
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1'`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1)
		rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)
		next = delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	})
	if !held {
		t.Fatalf("the withholding settle did not take the lease of %s", rig.Issue)
	}
	if next.IsZero() || time.Until(next) > core.CheckStatesScheduleMinGapForTest(&testserver.CheckStatesTestSchedule) {
		t.Fatalf("the pass made while another process held the lease of %s answers its next pass at %v, want no later than %s on", rig.Issue, next, core.CheckStatesScheduleMinGapForTest(&testserver.CheckStatesTestSchedule))
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Fatalf("the pass made while another process held the lease of %s published %v, want nothing", rig.Issue, apitest.EventLines(events))
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	published := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the pass after the lease was given back", published, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	seqs["k1"] = published[0].Seq
	wantStoredSeqs(t, "after the pass", rig, apitest.EachHeadH1, seqs)
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want none", left, rig.Issue)
	}
}

func TestTheSettlerReadsNoCIRecordWithoutAMark(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	counting := &apitest.CountingCIReader{Reader: cievents.StoreReader{Queryer: rig.Database.Pool}}
	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = counting
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	wantEventSet(t, "#70 at H1", testserver.SettleOwed(t, rig),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if reads := counting.Reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.Reads.Store(0)
	ctx := poolguard.WithTransactionTracking(t.Context())
	for range 10 {
		delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	}
	if reads := counting.Reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}

func TestASettleOfAHolderThatLostItsLeaseStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		noMark              bool
		endState, endReason string
	}{
		{"a round with a mark", false, "no", "no_result"},
		{"a round with no mark", true, "yes", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
			a, b := rig.Settler, rig.NewSettler(t, "check states of a second process")
			testserver.SettleOwedBy(t, rig.Database, b)
			ctx := poolguard.WithTransactionTracking(t.Context())
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			settleBy(t, rig, b)
			wantK1 := func(step, state, reason string) {
				t.Helper()
				if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held || row.State != state || row.Reason != reason {
					t.Fatalf("%s: k1 at H1 is %s/%s (held %v), want %s/%s", step, row.State, row.Reason, held, state, reason)
				}
			}

			var change string
			if row.noMark {
				rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
			} else {
				change = testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
			}
			holdA := newHoldOnce(t)
			(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(a))) = holdA.Hook
			(*core.CheckStatesScheduleRoundsForTest(delivery.CheckStatesSettlerScheduleForTest(a))) = 1
			settled := make(chan [3]bool, 1)
			go func() {
				ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(a, ctx, rig.Issue)
				settled <- [3]bool{ran, failed, owed}
			}()
			holdA.await(t, "A's settle")
			dutytest.LoseLease(t, rig.Database.Pool, delivery.CheckStatesLeasePrefixForTest+rig.Issue)
			if row.noMark {
				testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
			} else if retracted := apitest.RetractAsPerson(t, rig.Handler, change, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
				t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
			}
			settleBy(t, rig, b)
			wantK1("after B's settle", row.endState, row.endReason)

			after := apitest.LastEventID(t, rig.Database)
			serial, err := delivery.CheckStatesSerialForTest(ctx, rig.Database.Pool, rig.Issue)
			if err != nil {
				t.Fatal(err)
			}
			holdA.Release()
			if outcome := testwait.Receive(t, "A's settle", settled); outcome != [3]bool{false, true, false} {
				t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle its refused commit ended", outcome)
			}
			if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
				t.Fatalf("A's refused settle published %v, want nothing", apitest.EventLines(events))
			}
			if now, err := delivery.CheckStatesSerialForTest(ctx, rig.Database.Pool, rig.Issue); err != nil || now != serial {
				t.Fatalf("A's refused settle left the serial at %d (%v), want %d", now, err, serial)
			}
			wantK1("at the end", row.endState, row.endReason)
			if marks := apitest.MarksHeld(t, rig.Database, rig.Issue); len(marks) != 0 {
				t.Fatalf("%d marks of %s are left, want none", len(marks), rig.Issue)
			}
		})
	}
}

func TestASettleThatLosesItsLeaseWritesNothingMoreOfAHeadsRow(t *testing.T) {
	t.Parallel()
	const headAsked = `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`
	for _, row := range []struct {
		name, column     string
		suiteFacts       bool
		asked            bool
		lostAfterCompute bool
	}{
		{"when its CI record expires", "ci_record_expires_at", true, false, true},
		{"a request for a whole read", "ci_read_whole_sha", false, false, false},
		{"the clear of a request", "ci_read_whole_sha", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
			owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
			rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
			if row.suiteFacts {
				rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, 501, apitest.CiWorkflowPath, "pull_request", 7501, 1, apitest.CiAttemptStartedAt)
			}
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			if row.asked {
				rig.Exec(t, headAsked, apitest.CiJobRepository)
			}
			held := func() string {
				t.Helper()
				var value string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(`+row.column+`::text, '') from pull_request_heads
					where repo = $1 and number = 70`, apitest.CiJobRepository).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			before, lease := held(), delivery.CheckStatesLeasePrefixForTest+rig.Issue
			if row.lostAfterCompute {
				(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) {
					if _, err := duty.AdvanceGeneration(t.Context(), rig.Database.Pool, lease); err != nil {
						t.Error(err)
					}
				}
			} else {
				rig.Exec(t, `create function lose_lease() returns trigger language plpgsql as $$ begin
					update duty_lease_generations set generation = generation + 1 where name = tg_argv[0]; return null; end $$`)
				rig.Exec(t, `create trigger lose_lease after update of ci_record_expires_at on pull_request_heads
					for each row execute function lose_lease('`+lease+`')`)
			}
			if _, failed, _ := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue); !failed {
				t.Fatal("the settle that lost its lease did not fail")
			}
			if after := held(); after != before {
				t.Fatalf("the settle that lost its lease moved %s from %q to %q", row.column, before, after)
			}

			rig.Exec(t, `drop trigger if exists lose_lease on pull_request_heads`)
			rig.Owe(t, rig.Issue)
			settleBy(t, rig, rig.NewSettler(t, "check states of a second process"))
			if after := held(); after == before {
				t.Fatalf("the next holder's settle left %s at %q, want it moved", row.column, before)
			}
		})
	}
}

func TestTheSettlerReadsNoCIRecordWithoutAMarkInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
	counting := &countingCIRecords{records: rig.Listener.Reader}
	(*delivery.CheckStatesSettlerCiRecordsForTest(rig.Settler)) = counting
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	wantEventSet(t, "#70 at H1", testserver.SettleOwed(t, rig),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if reads := counting.reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.reads.Store(0)
	ctx := poolguard.WithTransactionTracking(t.Context())
	for range 10 {
		delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	}
	if reads := counting.reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}
