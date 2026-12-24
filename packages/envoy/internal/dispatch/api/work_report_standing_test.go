package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
	prime := func(role string) {
		t.Helper()
		fact := r.fact("running", reportWorkerSession)
		fact["role"], fact["agent_key"] = role, "fresh:"+r.attempt
		requireWorkEngineStatus(t, r.postFact(t, r.credential(t, legionDaemonToken), fact), http.StatusOK)
	}
	evidence := func(numbers ...int) map[string]any {
		prs := make([]map[string]any, 0, len(numbers))
		for _, n := range numbers {
			prs = append(prs, map[string]any{"repo": repo, "number": n, "head": head})
		}
		return map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": prs}
	}
	prime("tester")
	duplicate := r.report()
	duplicate["attests"], duplicate["evidence"] = []string{"implementation"}, evidence(31, 31)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, duplicate), http.StatusBadRequest)
	pass := r.report()
	pass["attests"], pass["evidence"] = []string{"implementation"}, evidence(31, 32)
	pass["rating"] = engineevent.EngineReportRating{Score: 1, Reason: "Not a retro"}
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
	own, carried, base := strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var want conflicts.ForwardMergeRequest
		if err := json.NewDecoder(req.Body).Decode(&want); err != nil || want.Repo != repo || want.Base != base ||
			len(want.Pairs) != 1 || want.Pairs[0].From != head || (want.Pairs[0].To != own && want.Pairs[0].To != carried) {
			t.Errorf("invalid per-PR carry request: %+v (%v)", want, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: want.Pairs[0], BaseMergesOnly: want.Pairs[0].To == carried, ConflictMerges: []string{},
		}}})
	}))
	t.Cleanup(worker.Close)
	if _, err := r.database.Pool.Exec(ctx, `update pull_request_heads set head_sha=case when number=31 then $2 else $3 end,base_ref=$4 where issue_key=$1`,
		r.issueKey, own, carried, base); err != nil {
		t.Fatal(err)
	}
	settler := newCheckStatesSettler(&server{deps: Deps{Store: r.database, Events: events.NewBroker(), ConflictWorker: conflicts.NewClient(worker.URL, nil)}}, nil, checkStatesSchedule{}, checkStatesHooks{})
	settler.standing.contents = map[string]gateContentsToken{repo: {value: "fixture-only", expires: time.Now().Add(time.Hour)}}
	var computed checkStatesComputed
	if err := settler.prepareEngineCheckStateHooks(ctx, r.issueKey, &computed); err != nil {
		t.Fatal(err)
	}
	written, err := settler.publish(ctx, r.issueKey, nil, 0, computed)
	if err != nil {
		t.Fatal(err)
	}
	var evidenceChanges, passChanges int
	for _, event := range written {
		switch event.Type {
		case "evidence.standing_changed":
			evidenceChanges++
		case "pull_request.independent_pass_changed":
			passChanges++
		}
	}
	if evidenceChanges != 1 || passChanges != 2 {
		t.Fatalf("want one evidence change and one independent check change per head: %v", written)
	}
	moved := read().Checks
	if len(moved) != 2 || moved[0].PullRequest == nil || *moved[0].PullRequest != 31 || moved[0].Standing != "stale" || moved[1].Standing != "holds" {
		t.Fatalf("base-only merge did not differ from own push: %+v", moved)
	}
	independentTestCheck(t, r.brokerTokenRig, r.issueKey, 31, own, "no", "no_result")
	independentTestCheck(t, r.brokerTokenRig, r.issueKey, 32, carried, "yes", "")
	if _, err := r.database.Pool.Exec(ctx, `update pull_request_heads set head_sha=$2 where issue_key=$1`, r.issueKey, head); err != nil {
		t.Fatal(err)
	}
	computed = checkStatesComputed{}
	if err := settler.prepareEngineCheckStateHooks(ctx, r.issueKey, &computed); err != nil {
		t.Fatal(err)
	}
	if _, err := settler.publish(ctx, r.issueKey, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	start := func(role, task string) {
		t.Helper()
		r.sessionRequest, r.attempt = uuid.NewString(), uuid.NewString()
		if _, err := r.database.Pool.Exec(ctx, `insert into work_session_requests(request_id,issue_key,task_id,role)
			values ($1,$2,$3,$4)`, r.sessionRequest, r.issueKey, task, role); err != nil {
			t.Fatal(err)
		}
		prime(role)
	}
	start("reviewer", "implementation")
	reviewPass := r.report()
	reviewPass["attests"], reviewPass["evidence"] = []string{"implementation"}, evidence(31)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, reviewPass), http.StatusOK)
	for _, row := range []struct {
		task    string
		attests []string
	}{
		{"other-step", []string{"implementation"}},
		{"implementation", []string{}},
	} {
		start("tester", row.task)
		unrelated := r.report()
		unrelated["attests"], unrelated["failed_tasks"], unrelated["outcome"], unrelated["evidence"] =
			row.attests, []string{"implementation"}, "fail", evidence()
		requireWorkEngineStatus(t, r.postReport(t, r.worker, unrelated), http.StatusOK)
		for _, check := range read().Checks {
			if check.Standing != "holds" {
				t.Fatalf("failure from task %q attesting %v revoked a different step: %+v", row.task, row.attests, check)
			}
		}
	}
	start("tester", "implementation")
	failure := r.report()
	failure["attests"], failure["failed_tasks"], failure["outcome"], failure["evidence"] = []string{"implementation"}, []string{"implementation"}, "fail", evidence(31)
	failure["work_round"] = 2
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
	if stale != 1 || holds != 2 {
		t.Fatalf("failure revoked checks outside its pull request or left its old pass standing: %+v", record.Checks)
	}
	start("tester", "implementation")
	failedWithoutHeads := r.report()
	failedWithoutHeads["attests"], failedWithoutHeads["failed_tasks"], failedWithoutHeads["outcome"], failedWithoutHeads["evidence"] =
		[]string{"implementation"}, []string{"implementation"}, "fail", evidence()
	requireWorkEngineStatus(t, r.postReport(t, r.worker, failedWithoutHeads), http.StatusOK)
	var holdsFrom []string
	if err := r.database.Pool.QueryRow(ctx, `select coalesce(array_agg(report_id::text),'{}'::text[])
		from work_report_evidence where issue_key=$1 and standing='holds'`, r.issueKey).Scan(&holdsFrom); err != nil ||
		len(holdsFrom) != 1 || holdsFrom[0] != reviewPass["request_id"] {
		t.Fatalf("a failure without heads must revoke this step, and not the review step: %v (%v)", holdsFrom, err)
	}
	start("retro", "implementation")
	retro := r.report()
	retro["outcome"], retro["rating"] = "done", engineevent.EngineReportRating{Score: 4, Reason: "Tests named the exact heads"}
	requireWorkEngineStatus(t, r.postReport(t, r.worker, retro), http.StatusOK)
	if _, err := r.database.Pool.Exec(ctx, `update issues set status='done',closed_at=clock_timestamp() where key=$1`, r.issueKey); err != nil {
		t.Fatal(err)
	}
	finished := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/projects/"+legionProjectOf(r.issueKey)+"/finished-work", nil, "alice")
	requireWorkEngineStatus(t, finished, http.StatusOK)
	history := decodeBody[engineevent.EngineFinishedWork](t, finished)
	if len(history) != 1 || len(history[0].FailedReports) != 4 ||
		history[0].FailedReports[2].ReportID != failure["request_id"] ||
		history[0].FailedReports[3].ReportID != failedWithoutHeads["request_id"] {
		t.Fatalf("finished work lost its failed original report: %s", finished.Body)
	}
	if len(history[0].Ratings) != 1 || history[0].Ratings[0].Score != 4 || history[0].Ratings[0].Reason != "Tests named the exact heads" {
		t.Fatalf("finished work did not distinguish the retro rating: %s", finished.Body)
	}
}
