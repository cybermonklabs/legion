package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestAFreshAttesterRevokesOnlyTheChecksItsReportFails(t *testing.T) {
	r := newWorkReportRig(t)
	ctx := t.Context()
	const repo = "example/project"
	head := strings.Repeat("a", 40)
	for _, number := range []int{31, 32} {
		if err := delivery.UpsertPullRequestHead(ctx, r.database.Pool, nil, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open", IssueKey: &r.issueKey,
			AttributionSource: "title", AttributionComplete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.database.Pool.Exec(ctx, `insert into work_pr_bindings (repo,number,issue_key,task_id,carrier_issue)
			values ($1,$2,$3,'implementation',$3)`, repo, number, r.issueKey); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.database.Pool.Exec(ctx, `update work_session_requests set role='tester' where request_id=$1`, r.sessionRequest); err != nil {
		t.Fatal(err)
	}
	prime := func() {
		t.Helper()
		fact := r.fact("running", reportWorkerSession)
		fact["role"], fact["agent_key"] = "tester", "fresh:"+r.attempt
		requireWorkEngineStatus(t, r.postFact(t, r.credential(t, legionDaemonToken), fact), http.StatusOK)
	}
	evidence := func(numbers ...int) map[string]any {
		prs := make([]map[string]any, 0, len(numbers))
		for _, n := range numbers {
			prs = append(prs, map[string]any{"repo": repo, "number": n, "head": head})
		}
		return map[string]any{"pull_requests": prs}
	}
	prime()
	duplicate := r.report()
	duplicate["attests"], duplicate["evidence"] = []string{"implementation"}, evidence(31, 31)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, duplicate), http.StatusBadRequest)
	pass := r.report()
	pass["attests"], pass["evidence"] = []string{"implementation"}, evidence(31, 32)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, pass), http.StatusOK)
	read := func() engineevent.EngineWorkRecord {
		t.Helper()
		got := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issueKey+"/work-record", nil, "alice")
		requireWorkEngineStatus(t, got, http.StatusOK)
		return decodeBody[engineevent.EngineWorkRecord](t, got)
	}
	record := read()
	if len(record.Reports) != 1 || record.Reports[0].Author.AgentKey != "fresh:"+r.attempt || len(record.Checks) != 2 || record.Checks[0].Standing != "holds" || record.Checks[1].Standing != "holds" {
		t.Fatalf("expected two current checks from one proven fresh author: %+v", record)
	}
	r.sessionRequest, r.attempt = uuid.NewString(), uuid.NewString()
	if _, err := r.database.Pool.Exec(ctx, `insert into work_session_requests
		(request_id,issue_key,task_id,role,runtime_handle,brief,checkout,inputs)
		values ($1::text::uuid,$2,'implementation','tester','rh_' || $1::text,'Residual checks','{}','[]')`, r.sessionRequest, r.issueKey); err != nil {
		t.Fatal(err)
	}
	prime()
	failure := r.report()
	failure["attests"], failure["failed_tasks"], failure["outcome"], failure["evidence"] = []string{"implementation"}, []string{"implementation"}, "fail", evidence(31)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, failure), http.StatusOK)
	record = read()
	var stale, holds int
	for _, check := range record.Checks {
		switch check.Standing {
		case "stale":
			stale++
		case "holds":
			holds++
		}
	}
	if stale != 1 || holds != 1 {
		t.Fatalf("failure revoked checks outside its pull request or left its old pass standing: %+v", record.Checks)
	}
	if _, err := r.database.Pool.Exec(ctx, `update issues set status='done',closed_at=clock_timestamp() where key=$1`, r.issueKey); err != nil {
		t.Fatal(err)
	}
	finished := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/projects/"+legionProjectOf(r.issueKey)+"/finished-work", nil, "alice")
	requireWorkEngineStatus(t, finished, http.StatusOK)
	history := decodeBody[engineevent.EngineFinishedWork](t, finished)
	if len(history) != 1 || len(history[0].FailedReports) != 1 || history[0].FailedReports[0].ReportID != failure["request_id"] {
		t.Fatalf("finished work lost its failed original report: %s", finished.Body)
	}
}
