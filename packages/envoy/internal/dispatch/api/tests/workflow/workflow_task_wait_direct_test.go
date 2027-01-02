//go:build testhooks

package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestWorkerTaskWaitKeepsItsBoundReplyAfterALostResponse(t *testing.T) {
	t.Parallel()
	testserver.AtBothAddressesOfAWait(t, checkWorkerWaitReplyAfterALostResponse)
}

func checkWorkerWaitReplyAfterALostResponse(t *testing.T, internal bool) {
	clock := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	tour := testserver.NewRouteTourServing(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		deps.Clock = clock
		return apptest.RegisterModules(mux, lifetime, deps)
	})
	issue := tour.Issue(t)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	const taskID = "work"
	team := uuid.NewString()
	rig.SetPlan(t, map[string]any{"id": taskID, "role": "implementer"})
	held := apitest.WantStatus(t, "take the task", rig.Call(t, http.MethodPost, "/tasks/"+taskID+"/take", rig.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, taskID))), http.StatusOK)
	grant := apitest.DecodeBody[report.TaskGrant](t, held)
	if grant.Task == "" || grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("take returned %+v, want a task key and attempt for team %s", grant, team)
	}
	worker := rig.Worker(t, "session-original-wait-worker")
	laterKey := testserver.NewBrokerCaller(t)
	later := testserver.TourCaller{Token: "later-wait-key-" + uuid.NewString(), Broker: laterKey}
	claims := apitest.LiveNamedToken(laterKey.Jkt)
	claims.Session, claims.Projects = worker.Token, []string{core.LegionProjectOfForTest(rig.Issue.Key)}
	rig.BrokerSays(later.Token, claims)
	confirm := func(number uint64, key *string) (string, string) {
		t.Helper()
		path := fmt.Sprintf("/runs/%s/launches/%d", grant.Attempt, number)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the task launch", rig.Call(t, http.MethodPut, path, rig.Daemon, report.Binding{
			Session: worker.Token, TeamRun: team, BindingID: binding, ReadinessRevision: rig.LaunchRevision(t, grant.Attempt), WorkerKey: key,
		}), http.StatusOK)
		return binding, path
	}
	binding, path := confirm(1, nil)
	declaration := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{Task: grant.Task, Attempt: grant.Attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding},
		WaitingOn:     "the original pull request checks <build>",
		WakeAt:        clock.Now().Add(10 * time.Second),
	}
	request := func(id string, caller testserver.TourCaller, wait report.TaskWaitDeclaration) *http.Request {
		t.Helper()
		return rig.DeclaresWait(t, internal, id, caller, wait)
	}
	forbidden := func(got *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireRefused(t, got, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if got.Header().Get(contracts.IdempotencyKeyHeader) != "" || apitest.Replayed(got) {
			t.Fatalf("a forbidden worker received key settlement headers %v", got.Header())
		}
	}
	controlID := uuid.NewString()
	forbidden(rig.Serve(request(controlID, worker, declaration)))
	control := apitest.WantStatus(t, "the daemon can declare a typed wait without a bound worker key", rig.Call(t, http.MethodPut,
		"/workflow/waits/"+controlID, rig.Daemon, map[string]any{"task_wait": declaration}), http.StatusOK)
	if wait := apitest.DecodeBody[workflowstore.WorkflowWait](t, control); wait.ID != controlID || !wait.Current || wait.TaskWait == nil {
		t.Fatalf("daemon control returned %+v, want a current typed wait", wait)
	}
	apitest.WantStatus(t, "retire the legacy launch", rig.Call(t, http.MethodDelete, path, rig.Daemon, nil), http.StatusOK)
	binding, path = confirm(2, &worker.Broker.Jkt)
	declaration.Launch, declaration.BindingID = 2, binding

	t.Run("a final refusal for a bound wait names its exact key", func(t *testing.T) {
		id := uuid.NewString()
		invalid := declaration
		invalid.WakeAt = clock.Now().Add(48 * time.Hour)
		check := func(req *http.Request, status int, code, wantKey string) {
			t.Helper()
			got := rig.Serve(req)
			apitest.RequireRefused(t, got, status, code)
			if key := got.Header().Get(contracts.IdempotencyKeyHeader); key != wantKey || apitest.Replayed(got) {
				t.Errorf("%s answered with key %q (want %q); replayed=%t", code, key, wantKey, apitest.Replayed(got))
			}
		}
		check(request(id, later, invalid), http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "")
		unknown := invalid
		unknown.Attempt = uuid.NewString()
		check(request(id, worker, unknown), http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "")
		unrelated := request(id, worker, invalid)
		unrelated.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		check(unrelated, http.StatusBadRequest, "RUN_REPORT_INPUT", "")
		for range 2 {
			check(request(id, worker, invalid), http.StatusBadRequest, "INVALID_ASK", id)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and id = $2`, rig.Issue.Key, id); got != 0 {
			t.Errorf("the refused requests wrote %d waits, want none", got)
		}
	})

	id := uuid.NewString()
	eventsBefore := rig.EventCount(t, rig.Issue.Key, report.TaskChangedEvent)
	if eventsBefore == 0 {
		t.Fatal("the daemon control and launch setup produced no task change events")
	}
	forbidden(rig.Serve(request(id, later, declaration)))
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and id = $2`, rig.Issue.Key, id); count != 0 {
		t.Fatalf("the replacement reserved %d waits before the first reply, want zero", count)
	}
	lost := apitest.WantStatus(t, "the worker declaration commits before the reply is dropped",
		dropTaskWaitReply(t, rig.Handler, request(id, worker, declaration)), http.StatusOK)
	if lost.Header().Get(contracts.IdempotencyKeyHeader) != id || apitest.Replayed(lost) {
		t.Fatalf("the first response has unexpected key headers %v", lost.Header())
	}
	if wait := apitest.DecodeBody[workflowstore.WorkflowWait](t, lost); wait.ID != id || !wait.Current || wait.TaskWait == nil ||
		wait.TaskWait.Attempt != grant.Attempt || wait.TaskWait.Launch != 2 || wait.TaskWait.Session != worker.Token ||
		!wait.TaskWait.WakeAt.Equal(declaration.WakeAt) || wait.TaskWait.OwnJob != nil || wait.TaskWait.EndedAt != nil {
		t.Fatalf("lost reply returned %+v (typed wait %+v), want the original open wait %s with own_job omitted", wait, wait.TaskWait, id)
	}
	if got := answeredTaskWait(t, "inspect omitted own_job in the original answer", lost); got == nil {
		t.Fatal("the first answer has no task_wait")
	} else if _, present := got["own_job"]; present {
		t.Fatalf("the original answer includes own_job in %v, want it omitted", got)
	}
	var saved []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select worker_reply from workflow_task_waits where issue_key = $1 and id = $2 and own_job is null`,
		rig.Issue.Key, id).Scan(&saved); err != nil || !bytes.Equal(saved, lost.Body.Bytes()) {
		t.Fatalf("saved reply for a wait with SQL NULL own_job = %q (%v), want original HTTP body %q", saved, err, lost.Body.Bytes())
	}
	checkReplay := func(stage string, handler http.Handler) {
		t.Helper()
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, request(id, worker, declaration))
		apitest.WantStatus(t, stage, got, http.StatusOK)
		if !apitest.Replayed(got) || got.Header().Get(contracts.IdempotencyKeyHeader) != id || !bytes.Equal(got.Body.Bytes(), lost.Body.Bytes()) {
			t.Fatalf("%s replay returned %s with headers %v, want original %s", stage, got.Body, got.Header(), lost.Body)
		}
	}
	checkReplay("live keyed wait", rig.Handler)
	forbidden(rig.Serve(request(id, later, declaration)))
	forbidden(rig.Serve(request(uuid.NewString(), later, declaration)))
	wrongBinding := declaration
	wrongBinding.BindingID = uuid.NewString()
	forbidden(rig.Serve(request(id, worker, wrongBinding)))
	wrongTeam := declaration
	wrongTeam.TeamRun = uuid.NewString()
	forbidden(rig.Serve(request(id, worker, wrongTeam)))
	missingKey := request(uuid.NewString(), worker, declaration)
	missingKey.Header.Del(contracts.IdempotencyKeyHeader)
	apitest.RequireRefused(t, rig.Serve(missingKey), http.StatusBadRequest, "RUN_REPORT_INPUT")
	mismatchedKey := request(uuid.NewString(), worker, declaration)
	mismatchedKey.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	apitest.RequireRefused(t, rig.Serve(mismatchedKey), http.StatusBadRequest, "RUN_REPORT_INPUT")

	changed := request(id, worker, declaration)
	changed.Body = io.NopCloser(io.MultiReader(strings.NewReader(" "), changed.Body))
	changed.ContentLength++
	apitest.RequireRefused(t, rig.Serve(changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	invocation := uuid.NewString()
	withInvocation := request(id, later, declaration)
	withInvocation.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
	withInvocation.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
	apitest.RequireRefused(t, rig.Serve(withInvocation), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if count := apitest.CountRows(t, rig.Database, `select count(*) from request_invocations where invocation_id = $1`, invocation); count != 0 {
		t.Fatalf("the replacement claimed %d shared invocations, want zero", count)
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, id); count != 0 {
		t.Fatalf("the worker path reserved %d generic keys, want zero", count)
	}
	if count := rig.EventCount(t, rig.Issue.Key, report.TaskChangedEvent) - eventsBefore; count != 1 {
		t.Fatalf("worker declaration and all retries wrote %d task change events, want one", count)
	}
	forbidden(rig.Call(t, http.MethodPut, "/workflow/waits/"+id+"/acknowledgement", worker,
		map[string]any{"task_wait": report.TaskWaitEnd{TaskWaitProof: declaration.TaskWaitProof, EndReason: report.WaitEndAgentEnded}}))
	end := func(waitID string, reason report.WaitEndReason) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, "/workflow/waits/"+waitID+"/acknowledgement", rig.Daemon,
			map[string]any{"task_wait": report.TaskWaitEnd{TaskWaitProof: declaration.TaskWaitProof, EndReason: reason}})
	}
	endedWait := func(reason report.WaitEndReason) json.RawMessage {
		t.Helper()
		got := apitest.WantStatus(t, "acknowledge the worker's wait", end(id, reason), http.StatusOK)
		outer := apitest.DecodeBody[struct {
			TaskWait json.RawMessage `json:"task_wait"`
		}](t, got)
		wait := apitest.DecodeBody[workflowstore.WorkflowWait](t, got).TaskWait
		if wait == nil || wait.Current || wait.EndedAt == nil || wait.EndReason != report.WaitEndInterrupted || wait.OwnJob != nil {
			t.Fatalf("acknowledgement returned %+v, want the first interrupted end and no own_job", wait)
		}
		return outer.TaskWait
	}
	firstEnd := endedWait(report.WaitEndInterrupted)
	if retry := endedWait(report.WaitEndAgentEnded); !bytes.Equal(retry, firstEnd) {
		t.Fatalf("the second acknowledgement changed task_wait from %s to %s", firstEnd, retry)
	}
	checkReplay("after acknowledgement", rig.Handler)
	clock.Advance(10 * time.Second)
	fresh := uuid.NewString()
	apitest.RequireRefused(t, rig.Serve(request(fresh, worker, declaration)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and id = $2`, rig.Issue.Key, fresh); count != 0 {
		t.Fatalf("the expired fresh request kept %d waits, want zero", count)
	}
	apitest.WantStatus(t, "retire the worker's launch", rig.Call(t, http.MethodDelete, path, rig.Daemon, nil), http.StatusOK)

	options := testserver.TestServerOptions{Store: rig.Database, Clock: clock}
	options.BrokerTokens = apitest.StubBrokerTokens(t, rig.BrokerTokens)
	restarted, _, _, stop := testserver.NewStoppableTestServer(t, options)
	defer stop()
	refused := httptest.NewRecorder()
	restarted.ServeHTTP(refused, request(id, later, declaration))
	forbidden(refused)
	checkReplay("after reopening Dispatch on the same database and reaching the deadline", restarted)
	var persistedReason string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select end_reason from workflow_task_waits
		where issue_key = $1 and id = $2 and ended_at is not null and own_job is null`,
		rig.Issue.Key, id).Scan(&persistedReason); err != nil || persistedReason != string(report.WaitEndInterrupted) {
		t.Fatalf("the ended wait has reason %q (%v), want interrupted and SQL NULL own_job", persistedReason, err)
	}

	binding, _ = confirm(3, &laterKey.Jkt)
	view := apitest.WantStatus(t, "the successor reads the predecessor's ended wait through the workflow",
		rig.Call(t, http.MethodGet, "/workflow", later, nil), http.StatusOK)
	var predecessor *report.TaskWait
	for _, wait := range apitest.DecodeBody[struct {
		People workflowstore.WorkflowPeople `json:"people"`
	}](t, view).People.Waits {
		if wait.ID == id {
			predecessor = wait.TaskWait
		}
	}
	if predecessor == nil || predecessor.Current || predecessor.EndedAt == nil || predecessor.EndReason != report.WaitEndInterrupted ||
		predecessor.Launch != 2 || predecessor.Attempt != grant.Attempt || predecessor.OwnJob != nil {
		t.Fatalf("the successor read %+v, want its predecessor's interrupted wait %s with no own_job", predecessor, id)
	}
	declaration.Launch, declaration.BindingID, declaration.WakeAt = 3, binding, clock.Now().Add(time.Minute)
	for _, ownJob := range []bool{true, false} {
		declaration.OwnJob = &ownJob
		nextID := uuid.NewString()
		got := apitest.WantStatus(t, "the successor declares its own wait", rig.Serve(request(nextID, later, declaration)), http.StatusOK)
		if answer := answeredTaskWait(t, "inspect explicit own_job", got); answer["own_job"] != ownJob {
			t.Fatalf("worker declaration sent own_job %t and got %v", ownJob, answer)
		}
		var stored *bool
		err := rig.Database.Pool.QueryRow(t.Context(), `select own_job from workflow_task_waits where issue_key = $1 and id = $2`,
			rig.Issue.Key, nextID).Scan(&stored)
		if err != nil || stored == nil || *stored != ownJob {
			t.Fatalf("worker declaration sent own_job %t and stored %v (%v)", ownJob, stored, err)
		}
		if ownJob {
			first := answeredTaskWait(t, "end the wait when the worker ends", end(nextID, report.WaitEndAgentEnded))
			retry := answeredTaskWait(t, "repeat with another end reason", end(nextID, report.WaitEndInterrupted))
			if first["end_reason"] != "agent_ended" || retry["end_reason"] != "agent_ended" ||
				first["ended_at"] == nil || retry["ended_at"] != first["ended_at"] || retry["own_job"] != true {
				t.Fatalf("the worker's own-job wait ended as %v, then read as %v", first, retry)
			}
		}
	}
}

func dropTaskWaitReply(t *testing.T, handler http.Handler, signed *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answers := make(chan *httptest.ResponseRecorder, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host, r.RemoteAddr = signed.Host, signed.RemoteAddr
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, r)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("disconnect without forwarding the task wait response: %v", err)
			return
		}
		answers <- answer
		_ = conn.Close()
	}))
	defer proxy.Close()
	request, err := http.NewRequestWithContext(t.Context(), signed.Method, proxy.URL+signed.URL.RequestURI(), signed.Body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = signed.Header.Clone()
	response, err := proxy.Client().Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("the worker must lose the first task wait reply on its connection: %v", err)
	}
	select {
	case answer := <-answers:
		return answer
	default:
		t.Fatal("the connection ended before Dispatch answered the task wait")
		return nil
	}
}
