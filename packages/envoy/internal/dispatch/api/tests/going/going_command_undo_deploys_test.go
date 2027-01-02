//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const undoDeployFiling = "Publish the tide tables"

type undoDeployRig struct {
	testserver.CloseDeployRig
	alice  http.Handler
	client agentwire.Client
	run    *agentwire.ClaimedRun
	step   int
}

func newUndoDeployRig(t *testing.T, filing func()) undoDeployRig {
	t.Helper()
	rig := undoDeployRig{CloseDeployRig: testserver.NewCloseDeployRig(t, "", true, false)}
	closed := testwait.Receive(t, "the close of the issue before the run", apitest.StartJSONRequest(t, t.Context(), rig.Handler, http.MethodPost,
		"/api/v2/issues/"+rig.Key+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, rig.Key).LastSeq,
		}))
	apitest.RequireCommandStatus(t, "close the issue before the run", closed, http.StatusOK)
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "done", true)
	canonical, gate := testserver.GoingWritesOf(rig.Served).Handler(), http.NewServeMux()
	gate.Handle("/", canonical)
	gate.HandleFunc(http.MethodPost+" /api/v2/issues", func(w http.ResponseWriter, r *http.Request) {
		filing()
		canonical.ServeHTTP(w, r)
	})
	testserver.GoingWritesOf(rig.Served).Put(gate)
	witness := testserver.HeaderCommandWitness(rig.Handler, rig.Database, rig.Served, t.Context())
	path, client := witness.Propose(t, "Open the closed issue again, then file the tide tables",
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+rig.Key, map[string]any{"status": "triage"}),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.AfterMergeProject, "title": undoDeployFiling,
		}))
	plan := witness.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the reopening and the filing",
		witness.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	rig.alice, rig.client = witness.Alice, client
	rig.run, rig.step = apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})

	if answer, err := client.Call(t.Context(), rig.rowCall(0)); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("run the approved reopening: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
	read, err := issuekit.Of(rig.Served.Server).ReadCloseChecks(t.Context(), rig.Key, nil, false)
	if err != nil || read == nil {
		t.Fatalf("read the reopened issue's live check: %+v, %v", read, err)
	}
	if deploys := core.CloseDeploysForTest(read, apitest.CloseRepo).Deploys; len(deploys) != 1 || read.Refusal != nil {
		t.Fatalf("the undo's close reads %+v and refuses %v, want one sampled deploy and a passing check", deploys, read.Refusal)
	}
	return rig
}

func (rig undoDeployRig) rowCall(index int) agentwire.CallRequest {
	row := rig.run.Rows[index]
	return agentwire.CallRequest{Run: rig.run.ID, LeaseToken: rig.run.LeaseToken, Step: rig.step + index, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
}

func (rig undoDeployRig) stop(t *testing.T) {
	t.Helper()
	apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, rig.alice, http.MethodPut,
		apitest.CommandBarRuns+"/"+rig.run.ID+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
}

func (rig undoDeployRig) startUndo(t *testing.T) (<-chan *httptest.ResponseRecorder, storetest.CurrentPID) {
	t.Helper()
	served, handler, pid := rig.Serve(t, nil)
	alice := testserver.HeaderCommandWitness(handler, rig.Database, served, t.Context()).Alice
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ReverseCommand(alice, apitest.CommandBarRuns+"/"+rig.run.ID) }()
	return answered, pid
}

func (rig undoDeployRig) requireUndone(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	apitest.RequireCommandStatus(t, "undo the reopening", response, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, response)
	if len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) != 1 || !undo.Lines[0].Fields[0].OK {
		t.Errorf("the undo answered %s, want the reopening alone, reversed", response.Body)
	}
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "done", true)
	var filed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issues where title = $1`, undoDeployFiling).Scan(&filed); err != nil || filed != 0 {
		t.Errorf("the run's filing, never written, left %d issues (%v), want none", filed, err)
	}
}

func TestAnUndoThatWaitsForItsRunHoldsOffNoDeploy(t *testing.T) {
	t.Parallel()
	rig := newUndoDeployRig(t, func() {})
	rig.stop(t)
	release, err := going.ServerSerializeGoingWritesForTest(rig.Served.Server, t.Context(), rig.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	guards := testserver.AdvisoryKeyHolders(t, rig.Database, "going_plan_writes:"+rig.run.ID)
	if len(guards) != 1 {
		t.Fatalf("the backends %v hold the run's write lock, want the guard's one", guards)
	}
	answered, pid := rig.startUndo(t)
	if response, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, guards[0], pid, answered); early {
		t.Fatalf("the undo answered %d %s before it waited for its run", response.Code, response.Body)
	}
	if slices.Contains(testserver.AdvisoryKeyHolders(t, rig.Database, "deploy-program-set:"+apitest.CloseRepo, "deploy:"+apitest.CloseRepo+":"+testserver.CloseDeployProgram), pid()) {
		t.Error("while the undo waits for its run, its backend holds a deploy key")
	}
	recorder, recorderPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
	recorded := testserver.RecordNewerDeploy(t, recorder)
	if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, pid, recorderPID, recorded); !early {
		t.Fatal("a deploy waits behind the undo, which waits for its run")
	} else if err != nil {
		t.Fatal(err)
	}
	rig.Record(t, rig.Key, "live", "tester", "pass", apitest.AfterMergeC2)
	release()
	rig.requireUndone(t, testwait.Receive(t, "the undo once its run is free", answered))
}

func TestAnUndoAndACallInFlightOfItsRunBothFinish(t *testing.T) {
	t.Parallel()
	writing, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume()
	rig := newUndoDeployRig(t, func() {
		close(writing)
		<-resumed
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	called := e4CallPlanAsynchronously(ctx, rig.client, rig.rowCall(1))
	select {
	case <-writing:
	case result := <-called:
		t.Fatalf("the call ended before its write: HTTP %d %s, %v", result.answer.Status, result.answer.Body, result.err)
	}
	guards := testserver.AdvisoryKeyHolders(t, rig.Database, "going_plan_writes:"+rig.run.ID)
	if len(guards) != 1 {
		t.Fatalf("the backends %v hold the run of the call in flight, want one", guards)
	}
	rig.stop(t)
	answered, pid := rig.startUndo(t)
	if response, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, guards[0], pid, answered); early {
		t.Fatalf("the undo answered %d %s before it waited for the call in flight", response.Code, response.Body)
	}
	resume()

	var result e4PlanCallResult
	var ended bool
	testwait.Until(t, "the call in flight to end, or to wait behind the undo", func() (bool, bool) {
		select {
		case result = <-called:
			ended = true
			return false, true
		default:
		}
		var behind bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (
			select from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid)))`, pid()).Scan(&behind); err != nil {
			t.Fatal(err)
		}
		return behind, behind
	})
	if !ended {
		t.Fatal("the call in flight waits behind the undo, which waits for that call")
	}
	if result.err == nil {
		t.Errorf("the call of a stopped run answered HTTP %d %s, want it refused", result.answer.Status, result.answer.Body)
	}
	rig.requireUndone(t, testwait.Receive(t, "the undo once the call in flight ended", answered))
}
