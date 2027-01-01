//go:build testhooks

package legion_test

import (
	"bytes"
	"net/http"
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
		r := rig.RequestFor(t, http.MethodPut, "/workflow/waits/"+key, caller, map[string]any{"task_wait": declaration})
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		return r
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
