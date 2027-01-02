//go:build testhooks

package legion_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestWaitWorkerKeyIsCheckedBeforeGoingRunKeyLookup(t *testing.T) {
	t.Parallel()
	testserver.AtBothAddressesOfAWait(t, checkWaitWorkerKeyBeforeGoingRunKeyLookup)
}

func checkWaitWorkerKeyBeforeGoingRunKeyLookup(t *testing.T, internal bool) {
	rig := newTaskWorkerGoingKeys(t)
	kept := uuid.NewString()
	declaration := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{Task: rig.task, Attempt: rig.attempt, Launch: 1, Session: rig.worker.Token, TeamRun: rig.team, BindingID: rig.binding},
		WaitingOn:     "the build",
		WakeAt:        time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute),
		OwnJob:        new(true),
	}
	requestWait := func(t *testing.T, caller testserver.TourCaller, key string, declaration report.TaskWaitDeclaration) *http.Request {
		t.Helper()
		return rig.DeclaresWait(t, internal, key, caller, declaration)
	}
	request := func(t *testing.T, caller testserver.TourCaller, key string) *http.Request {
		return requestWait(t, caller, key, declaration)
	}
	first, queries := rig.tracked(t, request(t, rig.worker, kept), "")
	apitest.WantStatus(t, "store the authorized direct wait", first, http.StatusOK)
	if len(queries) == 0 {
		t.Fatal("the SQL observer missed the admitted wait's stored reply")
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, kept); got != 0 {
		t.Fatalf("the direct wait reserved %d ordinary request keys, want zero", got)
	}
	ordinary, queries := rig.tracked(t, rig.reportRequest(t, rig.worker, kept), rig.liveRun)
	apitest.WantStatus(t, "an authorized report with the same key stores the ordinary key used by the fallback", ordinary, http.StatusOK)
	if len(queries) == 0 {
		t.Fatal("the SQL observer missed the admitted ordinary request key")
	}
	rig.expire(t)
	rig.checkRefusals(t, kept, request)
	rig.checkDaemonRunRefusal(t, request(t, rig.Daemon, uuid.NewString()))
	wrongTask, wrongTeam := declaration, declaration
	wrongTask.Task += "-other"
	wrongTeam.TeamRun = uuid.NewString()
	for _, proof := range []struct {
		name, code  string
		status      int
		declaration report.TaskWaitDeclaration
	}{
		{"wrong-task", "RUN_REPORT_NOT_FOUND", http.StatusNotFound, wrongTask},
		{"wrong-team", "RUN_REPORT_FORBIDDEN", http.StatusForbidden, wrongTeam},
	} {
		t.Run(proof.name, func(t *testing.T) {
			for _, key := range []string{kept, uuid.NewString()} {
				answer, reads := rig.tracked(t, requestWait(t, rig.worker, key, proof.declaration), rig.liveRun)
				if len(reads) != 0 {
					t.Errorf("key %q caused %d request or reply lookups before the proof was refused", key, len(reads))
				}
				apitest.RequireRefused(t, answer, proof.status, proof.code)
			}
		})
	}
	answer, queries := rig.tracked(t, request(t, rig.worker, kept), "")
	if answer.Code != http.StatusOK || !apitest.Replayed(answer) || !bytes.Equal(answer.Body.Bytes(), first.Body.Bytes()) || len(queries) == 0 {
		t.Fatalf("the original worker's settled wait reply = %d %s after %d key statements, want exact replay of %s", answer.Code, answer.Body, len(queries), first.Body)
	}
}

func TestAWorkersOriginalWaitReplyOutlivesItsGoingRun(t *testing.T) {
	t.Parallel()
	testserver.AtBothAddressesOfAWait(t, checkWaitReplyOutlivesItsGoingRun)
}

func checkWaitReplyOutlivesItsGoingRun(t *testing.T, internal bool) {
	rig := newTaskWorkerGoingKeys(t)
	declaration := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{Task: rig.task, Attempt: rig.attempt, Launch: 1, Session: rig.worker.Token, TeamRun: rig.team, BindingID: rig.binding},
		WaitingOn:     "the build",
		WakeAt:        time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute),
	}
	send := func(caller testserver.TourCaller, id string, declaration report.TaskWaitDeclaration) *httptest.ResponseRecorder {
		t.Helper()
		answer, _ := rig.tracked(t, rig.DeclaresWait(t, internal, id, caller, declaration), rig.liveRun)
		return answer
	}
	type waitRows struct {
		waits, open int64
		events      int
	}
	rows := func() waitRows {
		t.Helper()
		return waitRows{
			waits:  apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1`, rig.Issue.Key),
			open:   apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, rig.Issue.Key),
			events: rig.EventCount(t, rig.Issue.Key, report.TaskChangedEvent),
		}
	}
	id := uuid.NewString()
	first := apitest.WantStatus(t, "the wait with its live Going run", send(rig.worker, id, declaration), http.StatusOK)
	rig.expire(t)
	before := rows()
	if before.waits != 1 || before.open != 1 {
		t.Fatalf("the first wait left %+v, want one open wait", before)
	}
	for range 2 {
		replay := send(rig.worker, id, declaration)
		if replay.Code != http.StatusOK || !apitest.Replayed(replay) || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) || replay.Header().Get(contracts.IdempotencyKeyHeader) != id {
			t.Errorf("the repeat after the run expired = %d %s with headers %v, want the original %s", replay.Code, replay.Body, replay.Header(), first.Body)
		}
	}
	for name, caller := range map[string]testserver.TourCaller{"another key": rig.replacement, "another project": rig.elsewhere} {
		if answer := send(caller, id, declaration); answer.Code != http.StatusForbidden || apitest.Replayed(answer) {
			t.Errorf("%s was answered %d %s, want a fresh 403", name, answer.Code, answer.Body)
		}
	}
	changed := declaration
	changed.WaitingOn = "another build"
	if answer := send(rig.worker, id, changed); answer.Code != http.StatusConflict || apitest.Replayed(answer) || answer.Header().Get(contracts.IdempotencyKeyHeader) != id {
		t.Errorf("a changed wait under its id was answered %d %s with the headers %v, want 409 with its key", answer.Code, answer.Body, answer.Header())
	}
	apitest.RequireRefused(t, send(rig.worker, uuid.NewString(), declaration), http.StatusNotFound, "GOING_REQUEST_NOT_FOUND")
	if after := rows(); after != before {
		t.Errorf("the repeats changed the wait's rows from %+v to %+v", before, after)
	}
}
