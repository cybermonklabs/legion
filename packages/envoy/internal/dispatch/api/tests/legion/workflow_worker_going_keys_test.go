//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type taskWorkerGoingKeys struct {
	testserver.TaskWorkflowRig
	reads       *apitest.AccessCaseReads
	worker      testserver.TourCaller
	replacement testserver.TourCaller
	elsewhere   testserver.TourCaller
	attempt     string
	binding     string
	team        string
	task        string
	liveRun     string
	foreignRun  string
}

func newTaskWorkerGoingKeys(t *testing.T) taskWorkerGoingKeys {
	t.Helper()
	reads := &apitest.AccessCaseReads{}
	tour := testserver.NewRouteTourTracing(t, reads)
	issue := tour.Issue(t)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build it."})
	worker := rig.Worker(t, "session-going-key-worker")
	claims, found := rig.BrokerAnswer(worker.Token)
	if !found || claims.Person == "" {
		t.Fatal("the worker fixture did not keep its broker-confirmed login")
	}
	team := uuid.NewString()
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the worker's task", rig.Call(t, http.MethodPost, "/tasks/work/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))), http.StatusOK))
	if grant.Task == "" || grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the task take did not return its task, team and attempt: %+v", grant)
	}
	binding, _ := confirmTaskKeyReportLaunch(t, rig, grant.Attempt, team, worker.Token, 1, worker)
	record := func(author model.Actor, words string) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(rig.Served, t.Context(), author, "", words)
		if err != nil {
			t.Fatal(err)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from going_request_facts where id = $1 and now() < ends_at`, run.ID); got != 1 {
			t.Fatalf("Going run %q has %d live graph records, want one", run.ID, got)
		}
		return run.ID
	}
	elsewhere, _ := otherProjectForTaskWorker(t, rig, worker)
	return taskWorkerGoingKeys{
		elsewhere:       elsewhere,
		TaskWorkflowRig: rig, reads: reads, worker: worker, replacement: laterKeyForTaskConversation(t, rig, worker.Token),
		task: grant.Task, attempt: grant.Attempt, binding: binding, team: team,
		liveRun:    record(model.Actor{Kind: "session", ID: worker.Token, Owner: &claims.Person}, "The worker's run."),
		foreignRun: record(model.Actor{Kind: "user", ID: "bob"}, "Another person's run."),
	}
}

func (rig taskWorkerGoingKeys) tracked(t *testing.T, request *http.Request, run string) (*httptest.ResponseRecorder, []apitest.SentStatement) {
	t.Helper()
	if run != "" {
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	rig.reads.Take()
	ctx := context.WithValue(t.Context(), apitest.AccessCaseHandlerStatements{}, true)
	answer := rig.Serve(request.WithContext(ctx))
	var hit []apitest.SentStatement
	for _, statement := range rig.reads.Take() {
		if strings.Contains(statement.Sql, "request_keys") || strings.Contains(statement.Sql, "request_invocations") ||
			strings.Contains(statement.Sql, "worker_request_digest") || strings.Contains(statement.Sql, "worker_reply") || strings.Contains(statement.Sql, "workflow_run_report_acceptances") ||
			strings.Contains(statement.Sql, "workflow_run_report_refusals") {
			hit = append(hit, statement)
		}
	}
	return answer, hit
}

func (rig taskWorkerGoingKeys) expire(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "end the worker's Going run", `update graph_nodes
		set attributes = jsonb_set(attributes, '{ends_at}', to_jsonb(now() - interval '1 second'))
		where kind = 'interaction' and id = $1`, rig.liveRun)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from going_request_facts where id = $1 and ends_at <= now()`, rig.liveRun); got != 1 {
		t.Fatalf("Going run %q has %d expired graph records, want one", rig.liveRun, got)
	}
}

func (rig taskWorkerGoingKeys) submission() report.Submission {
	return report.Submission{Launch: 1, BindingID: rig.binding, Facts: report.Facts{Summary: "Completed the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
}

func (rig taskWorkerGoingKeys) reportRequest(t *testing.T, caller testserver.TourCaller, key string) *http.Request {
	t.Helper()
	return rig.ReportRequest(t, rig.attempt, caller, rig.submission(), key)
}

func (rig taskWorkerGoingKeys) reportRows(t *testing.T) (rows struct{ reports, refusals, notices, events int64 }) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1),
		(select count(*) from workflow_run_report_refusals where issue_key = $1),
		(select count(*) from workflow_run_report_notices where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted')`, rig.Issue.Key).
		Scan(&rows.reports, &rows.refusals, &rows.notices, &rows.events); err != nil {
		t.Fatalf("count the report's rows: %v", err)
	}
	return rows
}

func (rig taskWorkerGoingKeys) checkRefusals(t *testing.T, kept string, request func(*testing.T, testserver.TourCaller, string) *http.Request) {
	t.Helper()
	unused := uuid.NewString()
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1
		and (status is not null or committed_at is not null or recovery is not null)`, kept); got != 1 {
		t.Fatalf("the held ordinary key has %d durable generic rows, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, unused); got != 0 {
		t.Fatalf("the unused key has %d rows before the requests, want zero", got)
	}
	for _, run := range []struct{ name, header string }{
		{"expired", rig.liveRun}, {"malformed", "not-a-run"}, {"missing", uuid.NewString()}, {"foreign", rig.foreignRun}, {"absent", ""},
	} {
		t.Run(run.name, func(t *testing.T) {
			for _, caller := range []struct {
				name   string
				as     testserver.TourCaller
				status int
			}{
				{"replacement", rig.replacement, http.StatusForbidden}, {"elsewhere", rig.elsewhere, http.StatusForbidden},
				{"no caller", testserver.TourCaller{}, http.StatusUnauthorized},
			} {
				var priorCode string
				for _, key := range []string{kept, unused} {
					answer, reads := rig.tracked(t, request(t, caller.as, key), run.header)
					code, _ := testserver.RefusalOf(t, answer)
					if answer.Code != caller.status || caller.status == http.StatusForbidden && code != "RUN_REPORT_FORBIDDEN" ||
						priorCode != "" && code != priorCode || apitest.Replayed(answer) || answer.Header().Get(contracts.IdempotencyKeyHeader) != "" {
						t.Errorf("%s using %s got HTTP %d %s with headers %v after %d key statements, want the same fresh %d refusal without a key", caller.name, key, answer.Code, answer.Body, answer.Header(), len(reads), caller.status)
					}
					if len(reads) != 0 {
						t.Errorf("%s using %s reached %d request or reply key statements before refusal", caller.name, key, len(reads))
					}
					priorCode = code
				}
			}
		})
	}
}

func (rig taskWorkerGoingKeys) checkDaemonRunRefusal(t *testing.T, request *http.Request) {
	t.Helper()
	request.Body.Close()
	request.Body = http.NoBody
	request.ContentLength = 0
	answer, reads := rig.tracked(t, request, rig.foreignRun)
	apitest.RequireRefused(t, answer, http.StatusNotFound, "GOING_REQUEST_NOT_FOUND")
	if len(reads) == 0 {
		t.Fatal("the daemon's ordinary Going-run key lookup did not run")
	}
}

func TestReportWorkerKeyIsCheckedBeforeGoingRunKeyLookup(t *testing.T) {
	t.Parallel()
	for name, prefix := range map[string]string{"the public address": "/api/v2", "the internal address": core.InternalPrefix} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkerGoingKeys(t)
			path := prefix + "/issues/" + rig.Issue.Key + "/runs/" + rig.attempt + "/reports"
			request := func(t *testing.T, caller testserver.TourCaller, key string) *http.Request {
				t.Helper()
				return newIssueCallers(rig.RouteTour, rig.Daemon).send(t, http.MethodPut, http.MethodPost, caller, rig.submission(), key)(path)
			}
			kept := uuid.NewString()
			first, queries := rig.tracked(t, request(t, rig.worker, kept), rig.liveRun)
			apitest.WantStatus(t, "the original bound worker writes with its live Going run", first, http.StatusOK)
			if len(queries) == 0 {
				t.Fatal("the SQL observer missed the admitted report's key statements")
			}
			rig.expire(t)
			rig.checkRefusals(t, kept, request)
			rig.checkDaemonRunRefusal(t, request(t, rig.Daemon, uuid.NewString()))
			answer, queries := rig.tracked(t, request(t, rig.worker, kept), rig.liveRun)
			if answer.Code != http.StatusOK || !apitest.Replayed(answer) || !bytes.Equal(answer.Body.Bytes(), first.Body.Bytes()) || len(queries) == 0 {
				t.Fatalf("the original worker's saved reply after its run expired = %d %s after %d key statements, want exact replay of %s", answer.Code, answer.Body, len(queries), first.Body)
			}
		})
	}
}

func TestAReportsOriginalAnswerOutlivesItsGoingRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, predecessor string
		keyEnded          bool
		status            int
	}{
		{name: "refused", predecessor: "not-a-receipt", status: http.StatusBadRequest},
		{name: "refused and its key expired", predecessor: "not-a-receipt", keyEnded: true, status: http.StatusBadRequest},
		{name: "accepted and its key expired", keyEnded: true, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkerGoingKeys(t)
			input, key := rig.submission(), uuid.NewString()
			input.AfterReceipt = tc.predecessor
			send := func(caller testserver.TourCaller, input report.Submission) *httptest.ResponseRecorder {
				t.Helper()
				answer, _ := rig.tracked(t, rig.ReportRequest(t, rig.attempt, caller, input, key), rig.liveRun)
				return answer
			}
			first := apitest.WantStatus(t, "the report with its live Going run", send(rig.worker, input), tc.status)
			if tc.status != http.StatusOK {
				apitest.RequireRefused(t, first, tc.status, "RUN_REPORT_INPUT")
			}
			if tc.keyEnded {
				apitest.SeedExec(t, rig.Database, "end the time of the report's request key",
					`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
			}
			rig.expire(t)
			before := rig.reportRows(t)
			for range 2 {
				replay := send(rig.worker, input)
				if replay.Code != first.Code || !apitest.Replayed(replay) || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) ||
					replay.Header().Get(contracts.IdempotencyKeyHeader) != key || replay.Header().Get("Content-Type") != first.Header().Get("Content-Type") {
					t.Errorf("the repeat after the run expired = %d %s with headers %v, want the original %d %s", replay.Code, replay.Body, replay.Header(), first.Code, first.Body)
				}
			}
			forwarded := input
			forwarded.Session = rig.worker.Token
			for name, answer := range map[string]*httptest.ResponseRecorder{
				"another key": send(rig.replacement, input), "another project": send(rig.elsewhere, input), "the forwarding daemon": send(rig.Daemon, forwarded),
			} {
				if answer.Code != http.StatusForbidden || apitest.Replayed(answer) {
					t.Errorf("%s was answered %d %s, want a fresh 403", name, answer.Code, answer.Body)
				}
			}
			changed := input
			changed.Summary = "Completed different work"
			if answer := send(rig.worker, changed); answer.Code != http.StatusUnprocessableEntity || apitest.Replayed(answer) {
				t.Errorf("a changed report under the key was answered %d %s, want 422 KEY_REUSED", answer.Code, answer.Body)
			}
			if after := rig.reportRows(t); after != before {
				t.Errorf("the repeats changed the report's rows from %+v to %+v", before, after)
			}
		})
	}
}

func TestAReportRefusedForItsGoingRunLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkerGoingKeys(t)
	rig.expire(t)
	key, none := uuid.NewString(), rig.reportRows(t)
	for range 2 {
		refused, _ := rig.tracked(t, rig.reportRequest(t, rig.worker, key), rig.liveRun)
		apitest.RequireRefused(t, refused, http.StatusNotFound, "GOING_REQUEST_NOT_FOUND")
		if got := refused.Header().Get(contracts.IdempotencyKeyHeader); got != "" {
			t.Fatalf("the refusal for the expired run names key %q, want none", got)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 || rig.reportRows(t) != none {
		t.Fatalf("the refused report left %d request keys and rows %+v, want none", got, rig.reportRows(t))
	}
	accepted := apitest.WantStatus(t, "the same report without the expired run", rig.Serve(rig.reportRequest(t, rig.worker, key)), http.StatusOK)
	again := apitest.WantStatus(t, "its repeat", rig.Serve(rig.reportRequest(t, rig.worker, key)), http.StatusOK)
	if apitest.Replayed(accepted) || !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), accepted.Body.Bytes()) {
		t.Fatalf("the saved report was answered %s and then %s, want one acceptance and its replay", accepted.Body, again.Body)
	}
	if rows := rig.reportRows(t); rows.reports != 1 || rows.events != 1 || rows.refusals != 0 || rows.notices != 0 {
		t.Fatalf("the saved report left %+v, want one report and one event", rows)
	}
}
