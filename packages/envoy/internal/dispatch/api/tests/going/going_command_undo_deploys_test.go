//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const undoDeployHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"

type undoDeployRig struct {
	testserver.CloseDeployRig
	alice   http.Handler
	client  agentwire.Client
	run     *agentwire.ClaimedRun
	step    int
	created string
}

func newUndoDeployRig(t *testing.T, closing func()) undoDeployRig {
	t.Helper()
	rig := undoDeployRig{CloseDeployRig: testserver.NewCloseDeployRig(t, "", true, false)}
	canonical, gate := *api.ServerGoingWritesForTest(rig.Served), http.NewServeMux()
	gate.Handle("/", canonical)
	gate.HandleFunc(http.MethodPatch+" "+strings.Replace(goingtools.Issue, "{key}", rig.Key, 1), func(w http.ResponseWriter, r *http.Request) {
		closing()
		canonical.ServeHTTP(w, r)
	})
	*api.ServerGoingWritesForTest(rig.Served) = gate
	witness := headerCommandWitness(rig.Handler, rig.Database, rig.Served, t.Context())
	path, client := witness.Propose(t, "Publish the tide tables, then close the older issue",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{
			"project": apitest.AfterMergeProject, "title": "Publish the tide tables",
		})},
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{
			"issue": rig.Key, "status": "done",
		})})
	plan := witness.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the create and the close",
		witness.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	rig.alice, rig.client = witness.Alice, client
	rig.run, rig.step = apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})

	answer, err := client.Call(t.Context(), rig.rowCall(0))
	var created struct{ Key string }
	if err != nil || answer.Status != http.StatusCreated || json.Unmarshal(answer.Body, &created) != nil || created.Key == "" {
		t.Fatalf("run the approved create: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	rig.created = created.Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.created, "verification.md", testserver.LiveDeployCheck(""))
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 32, undoDeployHead, rig.created, "main", apitest.AfterMergeM)
	rig.Record(t, rig.created, "live", "tester", "pass", apitest.AfterMergeC1)
	read, err := rig.Served.ReadCloseChecks(t.Context(), rig.created, nil, false)
	if err != nil || read == nil {
		t.Fatalf("read the created issue's live check: %+v, %v", read, err)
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

func (rig undoDeployRig) startUndo(t *testing.T) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	served, handler, pid := rig.Serve(t, nil)
	alice := headerCommandWitness(handler, rig.Database, served, t.Context()).Alice
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ReverseCommand(alice, apitest.CommandBarRuns+"/"+rig.run.ID) }()
	return answered, pid
}

func (rig undoDeployRig) requireUndone(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	apitest.RequireCommandStatus(t, "undo the create", response, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, response)
	if len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) != 1 || !undo.Lines[0].Fields[0].OK {
		t.Errorf("the undo answered %s, want the create alone, reversed", response.Body)
	}
	apitest.CloseCheckStatus(t, rig.Database, rig.created, "done", true)
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
}

func advisoryKeyHolders(t *testing.T, database *store.Store, keys ...string) []uint32 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select pid from pg_locks
		where locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())
			and (classid::bigint << 32 | objid::bigint) in (select hashtextextended(key, 0) from unnest($1::text[]) key)`, keys)
	if err != nil {
		t.Fatalf("read the holders of %v: %v", keys, err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the holders of %v: %v", keys, err)
	}
	return holders
}

func TestAnUndoThatWaitsForItsRunHoldsOffNoDeploy(t *testing.T) {
	t.Parallel()
	rig := newUndoDeployRig(t, func() {})
	rig.stop(t)
	guard, err := core.ServerSerializeGoingWritesForTest(rig.Served.Server, t.Context(), rig.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback(context.Background())
	answered, pid := rig.startUndo(t)
	if response, early := storetest.WaitForQueuedBehind(t, guard, pid, answered); early {
		t.Fatalf("the undo answered %d %s before it waited for its run", response.Code, response.Body)
	}
	if slices.Contains(advisoryKeyHolders(t, rig.Database, "deploy-program-set:"+apitest.CloseRepo, "deploy:"+apitest.CloseRepo+":"+testserver.CloseDeployProgram), pid) {
		t.Error("while the undo waits for its run, its backend holds a deploy key")
	}
	recorder, recorderPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
	recorded := testserver.RecordNewerDeploy(t, recorder)
	if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, pid, recorderPID, recorded); !early {
		t.Fatal("a deploy waits behind the undo, which waits for its run")
	} else if err != nil {
		t.Fatal(err)
	}
	rig.Record(t, rig.created, "live", "tester", "pass", apitest.AfterMergeC2)
	if err := guard.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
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
	guards := advisoryKeyHolders(t, rig.Database, "going_plan_writes:"+rig.run.ID)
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
			select from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid)))`, pid).Scan(&behind); err != nil {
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
