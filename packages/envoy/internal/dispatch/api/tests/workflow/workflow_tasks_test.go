//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskTakeGrantsOnlyOneTeam(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	task := "work"
	rig.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
	revision := rig.Revision(t, task)
	path := "/tasks/" + task + "/take"
	teams := []string{uuid.NewString(), uuid.NewString()}
	requests := []map[string]any{apitest.TakeTaskBody(teams[0], uuid.NewString(), revision), apitest.TakeTaskBody(teams[1], uuid.NewString(), revision)}
	first := rig.RequestFor(t, http.MethodPost, path, rig.Daemon, requests[0])
	second := rig.RequestFor(t, http.MethodPost, path, rig.Daemon, requests[1])
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, request := range []*http.Request{first, second} {
		go func() {
			<-start
			responses <- rig.Serve(request)
		}()
	}
	close(start)
	var grant apitest.TaskTakeResult
	for range teams {
		response := <-responses
		switch response.Code {
		case http.StatusOK:
			if grant.Attempt != "" {
				t.Fatalf("the second squad also got a take: %s", response.Body.String())
			}
			grant = apitest.DecodeBody[apitest.TaskTakeResult](t, response)
		case http.StatusConflict:
		default:
			t.Fatalf("racing take got %d: %s", response.Code, response.Body.String())
		}
	}
	if grant.Attempt == "" || (grant.TeamRun != teams[0] && grant.TeamRun != teams[1]) {
		t.Fatalf("racing takes produced no bound grant: %+v", grant)
	}
	tasks := rig.Snapshot(t).Tasks
	if len(tasks) != 1 || tasks[0].Attempt != grant.Attempt || tasks[0].TeamRun != grant.TeamRun || tasks[0].ReadinessRevision <= revision {
		t.Fatalf("snapshot tasks = %+v, want one holder %+v at a newer revision", tasks, grant)
	}
	for _, request := range requests {
		if request["team_run"] == grant.TeamRun {
			repeat := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "recover exact take", rig.Call(t, http.MethodPost, path, rig.Daemon, request), http.StatusOK))
			if repeat != grant {
				t.Fatalf("take retry returned %+v, want %+v", repeat, grant)
			}
			apitest.WantStatus(t, "refuse changed retry", rig.Call(t, http.MethodPost, path, rig.Daemon, apitest.WithFields(request, map[string]any{"readiness_revision": tasks[0].ReadinessRevision})), http.StatusConflict)
		}
	}
}

func TestTaskFailureRoundCapturesOnlyConfirmedChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	checker := func(id string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}
	}
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, checker("failed"), checker("owed"), checker("held"), checker("prepared"),
		map[string]any{"id": "independent-work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	takeID := uuid.NewString()
	workTake := apitest.TakeTaskBody(team, takeID, rig.Revision(t, "work"))
	work := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the work with a known request ID",
		rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, workTake), http.StatusOK)).Attempt
	worker := rig.Worker(t, "session-0123456789abcdef")
	workBinding := rig.Confirm(t, work, team, worker)
	original := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record finished work",
		rig.Submit(t, work, workBinding, worker, report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	failed, owed, held := rig.Take(t, "failed", team), rig.Take(t, "owed", team), rig.Take(t, "held", team)
	failureBinding, owedBinding := rig.Confirm(t, failed, team, worker), rig.Confirm(t, owed, team, worker)
	prepared := rig.Take(t, "prepared", team)
	preparePath := "/runs/" + prepared + "/launches/1"
	apitest.WantStatus(t, "prepare a launch before its reviewer registers", rig.Call(t, http.MethodPut, preparePath, rig.Daemon,
		report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, prepared)}), http.StatusOK)
	beforeReport := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the saved prepared launch",
		rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil), http.StatusOK))
	preparedAttempt := apitest.TaskAttemptIn(t, beforeReport, prepared)
	if latest := preparedAttempt.LatestLaunch(); latest == nil || latest.Number != 1 || latest.Session != "" || latest.Retired ||
		preparedAttempt.Report != nil || !preparedAttempt.Current {
		t.Fatalf("the prepared checker must hold an unconfirmed launch: %+v", preparedAttempt)
	}
	firstFacts := report.Facts{Summary: "Needs a fix", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{"work"}}
	first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report a failure with no daemon serving",
		rig.Submit(t, failed, failureBinding, worker, firstFacts), http.StatusOK))
	opened := rig.Snapshot(t)
	if len(opened.Rounds) != 1 || len(opened.Rounds[0].Members) != 2 ||
		!slices.Contains(opened.Rounds[0].Members, failed) || !slices.Contains(opened.Rounds[0].Members, owed) {
		t.Fatalf("open rounds = %+v, want the two confirmed launches %s and %s, excluding unprepared attempt %s and unconfirmed launch %s",
			opened.Rounds, failed, owed, held, prepared)
	}
	slotKey, premature := rig.ReadTaskRetry(t, "work", "", original, []string{first.ID})
	takePath := "/tasks/" + url.PathEscape(slotKey) + "/take"
	path := takePath + "?return=true"
	assertPriorTake := func() {
		t.Helper()
		sequence := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
		replayed := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "recover the prior daemon's ordinary Take",
			rig.Call(t, http.MethodPost, takePath, rig.Daemon, workTake), http.StatusOK))
		if replayed.Attempt != work || replayed.TeamRun != team {
			t.Fatalf("the prior daemon recovered %+v, want original attempt %s", replayed, work)
		}
		apitest.RequireRefused(t, rig.Call(t, http.MethodPost, takePath, rig.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))), http.StatusConflict, "RUN_REPORT_CONFLICT")
		if now := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key); now != sequence {
			t.Fatalf("an ordinary Take wrote to the held round: issue sequence %d became %d", sequence, now)
		}
	}
	assertPriorTake()
	refused := rig.Call(t, http.MethodPost, path, rig.Daemon, premature)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, "confirmed checks have not settled") {
		t.Fatalf("the premature retry was refused for the wrong reason: %s", refused.Body)
	}
	wrongReceipt := premature
	wrongReceipt.RequestID = uuid.NewString()
	retry := *premature.Retry
	retry.Receipt = uuid.NewString()
	wrongReceipt.Retry = &retry
	refusedWrongReceipt := rig.Call(t, http.MethodPost, path, rig.Daemon, wrongReceipt)
	apitest.RequireRefused(t, refusedWrongReceipt, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if refusedWrongReceipt.Body.String() == refused.Body.String() {
		t.Fatalf("two different refusals on the same failed attempt gave the same reason: %s", refusedWrongReceipt.Body)
	}
	apitest.WantStatus(t, "an unconfirmed check cannot begin on held work", rig.Call(t, http.MethodPut, "/runs/"+held+"/launches/1", rig.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.LaunchRevision(t, held),
	}), http.StatusConflict)
	lastFacts := report.Facts{Summary: "The second review also fails", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{"work"}}
	last := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the last review with no daemon serving",
		rig.Submit(t, owed, owedBinding, worker, lastFacts), http.StatusOK))
	after := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read both recorded reviews",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	for _, review := range []struct {
		run     string
		receipt report.Receipt
		facts   report.Facts
	}{
		{failed, first, firstFacts},
		{owed, last, lastFacts},
	} {
		attempt := apitest.TaskAttemptIn(t, after, review.run)
		if got := attempt.Report; got == nil || got.ID != review.receipt.ID || !got.ForLaunch(rig.Issue.Key, review.run, 1, worker.Token) ||
			got.Status != report.Accepted || !got.Facts.SameAs(review.facts) || attempt.Decision != report.TaskFail {
			t.Fatalf("review attempt %s has report %+v and decision %q, want accepted failed report %s naming work", review.run, got, attempt.Decision, review.receipt.ID)
		}
	}
	replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "repeat the last review under a fresh request key",
		rig.Submit(t, owed, owedBinding, worker, lastFacts), http.StatusOK))
	if !reflect.DeepEqual(replayed, last) {
		t.Fatalf("repeated review = %+v, want original receipt %+v", replayed, last)
	}
	var workAttempts int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1 and task_id = 'work'`, rig.Issue.Key).Scan(&workAttempts); err != nil || workAttempts != 1 {
		t.Fatalf("stored work attempts before a daemon return request = %d, err=%v; want only the original", workAttempts, err)
	}
	if slot := apitest.TaskSlotIn(t, after, "work"); slot.Attempt != work || slot.TeamRun != team {
		t.Fatalf("work after the last review = %+v, want the original attempt %s for team %s", slot, work, team)
	}
	assertPriorTake()
	repeated := rig.Call(t, http.MethodPost, path, rig.Daemon, premature)
	if repeated.Code != refused.Code || repeated.Body.String() != refused.Body.String() {
		t.Fatalf("after the second report, replay returned %d %s, want the original %d %s",
			repeated.Code, repeated.Body, refused.Code, refused.Body)
	}
	findings := []string{first.ID, last.ID}
	slices.Sort(findings)
	_, request := rig.ReadTaskRetry(t, "work", "", original, findings)
	asReturn := request
	asReturn.RequestID = takeID
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, path, rig.Daemon, asReturn), http.StatusConflict, "RUN_REPORT_CONFLICT")
	reused := request
	reused.RequestID = premature.RequestID
	changed := rig.Call(t, http.MethodPost, path, rig.Daemon, reused)
	apitest.RequireRefused(t, changed, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if _, reason := testserver.RefusalOf(t, changed); !strings.Contains(reason, "already names another take") {
		t.Fatalf("changed evidence was credited to a refused request: %s", changed.Body)
	}
	returnEvents := func(response *httptest.ResponseRecorder) []int64 {
		var reply struct {
			Recipients model.WriteRecipients `json:"write_recipients"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
			t.Fatalf("decode the return reply: %v", err)
		}
		return reply.Recipients.EventIDs
	}
	granted := rig.Call(t, http.MethodPost, path, rig.Daemon, request)
	apitest.WantStatus(t, "return the work with a fresh decision after both reports", granted, http.StatusOK)
	originalEvents := returnEvents(granted)
	if len(originalEvents) != 1 || originalEvents[0] <= 0 {
		t.Fatalf("return observed events %v, want exactly one committed workflow change", originalEvents)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, granted)
	if grant.Attempt == "" || grant.Attempt == work || grant.TeamRun != team {
		t.Fatalf("the fresh decision did not return the original team's work: %+v", grant)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, takePath, rig.Daemon, workTake), http.StatusConflict, "RUN_REPORT_CONFLICT")
	for _, change := range []string{`readiness_revision = 1`, `refusal = '{}'::jsonb`} {
		_, err := rig.Database.Pool.Exec(t.Context(), `update workflow_task_take_requests set `+change+`
			where issue_key = $1 and request_id = $2`, rig.Issue.Key, request.RequestID)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23514" || refusal.ConstraintName != "workflow_task_take_requests_answer_check" {
			t.Fatalf("saved return accepted %s or failed outside its answer constraint: %v", change, err)
		}
	}
	successReplay := rig.Call(t, http.MethodPost, path, rig.Daemon, request)
	refusalReplay := rig.Call(t, http.MethodPost, path, rig.Daemon, premature)
	if successReplay.Code != granted.Code || successReplay.Body.String() != granted.Body.String() ||
		refusalReplay.Code != refused.Code || refusalReplay.Body.String() != refused.Body.String() {
		t.Fatalf("replay after return changed a saved answer: success %d %s, refusal %d %s",
			successReplay.Code, successReplay.Body, refusalReplay.Code, refusalReplay.Body)
	}
	if replay := rig.Call(t, http.MethodPost, path, rig.Daemon, wrongReceipt); replay.Code != refusedWrongReceipt.Code ||
		replay.Body.String() != refusedWrongReceipt.Body.String() {
		t.Fatalf("second refusal did not survive the return: %d %s, want %d %s",
			replay.Code, replay.Body, refusedWrongReceipt.Code, refusedWrongReceipt.Body)
	}
	otherPath := "/tasks/independent-work/take"
	otherRevision := rig.Revision(t, "independent-work")
	beforeConflicts := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
	for _, id := range []string{request.RequestID, premature.RequestID, wrongReceipt.RequestID} {
		apitest.RequireRefused(t, rig.Call(t, http.MethodPost, otherPath, rig.Daemon,
			apitest.TakeTaskBody(team, id, otherRevision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	}
	changedTeam := request
	changedTeam.TeamRun = uuid.NewString()
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, path, rig.Daemon, changedTeam), http.StatusConflict, "RUN_REPORT_CONFLICT")
	changedAttempt := request
	retry = *request.Retry
	retry.Attempt = failed
	changedAttempt.Retry = &retry
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, path, rig.Daemon, changedAttempt), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, otherPath+"?return=true", rig.Daemon, request), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, takePath, rig.Daemon,
		apitest.TakeTaskBody(team, request.RequestID, request.ReadinessRevision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if after := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key); after != beforeConflicts {
		t.Fatalf("reusing a request identifier wrote another event: issue sequence %d became %d", beforeConflicts, after)
	}
	actual := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "the independent work was available under a fresh Take ID",
		rig.Call(t, http.MethodPost, otherPath, rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), otherRevision)), http.StatusOK))
	if actual.Attempt == "" || actual.Attempt == grant.Attempt {
		t.Fatalf("independent Take did not create a distinct grant: %+v", actual)
	}
	afterTake := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
	afterHistory := rig.Call(t, http.MethodPost, path, rig.Daemon, request)
	replayEvents := returnEvents(afterHistory)
	if afterHistory.Code != granted.Code || afterHistory.Body.String() != granted.Body.String() ||
		!slices.Equal(replayEvents, originalEvents) || apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key) != afterTake {
		t.Fatalf("return replay after a later Take returned %d %s with events %v, want original %d %s with events %v and no additional event",
			afterHistory.Code, afterHistory.Body, replayEvents, granted.Code, granted.Body, originalEvents)
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_take_requests r
		join workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.attempt)
		where r.issue_key = $1 and r.attempt = $2 and a.previous_attempt = $3 and r.request_id = $4
		  and r.readiness_revision = 0 and r.return_readiness_revision = $6 and r.return_digest is not null and r.refusal is null and r.event_id = $5`,
		rig.Issue.Key, grant.Attempt, work, request.RequestID, originalEvents[0], request.ReadinessRevision); count != 1 {
		t.Fatalf("the return request %s did not record replacement %s and event %d in its answer", request.RequestID, grant.Attempt, originalEvents[0])
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id in ($2, $3) and attempt = $4
		  and readiness_revision = 0 and return_digest is not null and refusal is not null and event_id is null`,
		rig.Issue.Key, premature.RequestID, wrongReceipt.RequestID, work); count != 2 {
		t.Fatalf("found %d of the two refused return requests anchored to %s without a replacement", count, work)
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_attempts where issue_key = $1 and task_id = 'work'`,
		rig.Issue.Key); count != 2 {
		t.Fatalf("want exactly one replacement for the original work, got %d attempts total", count)
	}

	freshBinding := rig.Confirm(t, grant.Attempt, team, worker)
	apitest.WantStatus(t, "report the repaired work at its new revision", rig.Submit(t, grant.Attempt, freshBinding, worker,
		report.Facts{Summary: "Fixed both findings", Commit: apitest.LifecycleNextHead, Body: "{}"}), http.StatusOK)
	ready := apitest.TaskSlotIn(t, daemonTaskWorkflow(t, rig), "prepared")
	if !ready.Ready || ready.Attempt != prepared {
		t.Fatalf("the reviewer prepared before the failure cannot take the repaired work: %+v", ready)
	}
	replacement := rig.Take(t, "prepared", team)
	if replacement == prepared {
		t.Fatal("the reviewer recovered the attempt bound to the original work")
	}
	reviewer := rig.Worker(t, "session-recovered-prepared-reviewer")
	reviewBinding := rig.Confirm(t, replacement, team, reviewer)
	apitest.WantStatus(t, "report the replacement review of the repaired work",
		rig.Submit(t, replacement, reviewBinding, reviewer,
			report.Facts{Summary: "Reviewed the repair", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"}), http.StatusOK)
	bound := apitest.TaskAttemptIn(t, daemonTaskWorkflow(t, rig), replacement)
	if !slices.Equal(bound.Inputs, []workflowstore.AttemptInput{{Attempt: grant.Attempt, Attests: true}}) ||
		bound.Report == nil || bound.Report.Commit != apitest.LifecycleNextHead || bound.Decision != report.TaskPass {
		t.Fatalf("the replacement reviewer did not confirm on the repaired input: %+v", bound)
	}
}

func TestTaskReturnWithNoFailedAttemptStillReplaysItsRefusal(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	key := uuid.NewString()
	attempt := uuid.NewString()
	revision := rig.Revision(t, "work")
	const takePath = "/tasks/work/take"
	const path = takePath + "?return=true"
	request := report.TaskTake{TeamRun: team, RequestID: key, ReadinessRevision: revision, Retry: &report.TaskRetry{
		Attempt: attempt, Receipt: uuid.NewString(), Inputs: []report.AttemptInput{}, Findings: []string{},
	}}
	before := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, takePath, rig.Daemon, request),
		http.StatusBadRequest, "RUN_REPORT_INPUT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, path, rig.Daemon, apitest.TakeTaskBody(team, key, revision)),
		http.StatusBadRequest, "RUN_REPORT_INPUT")
	first := rig.Call(t, http.MethodPost, path, rig.Daemon, request)
	apitest.RequireRefused(t, first, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_attempts where issue_key = $1 and task_id = 'work'`,
		rig.Issue.Key); rows != 0 || apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key) != before {
		t.Fatalf("refusing a request for nonexistent failed attempt %s updated the issue or created %d attempts", attempt, rows)
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_return_refusals f
		where f.issue_key = $1 and f.request_id = $2 and not exists (
			select from workflow_task_take_requests r where r.issue_key = f.issue_key and r.request_id = f.request_id
		)`, rig.Issue.Key, key); rows != 1 {
		t.Fatalf("the refused request %s did not reserve its ID independently of a task attempt", key)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, takePath, rig.Daemon, apitest.TakeTaskBody(team, key, revision)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	work := rig.Take(t, "work", team)
	if work == "" || work == attempt {
		t.Fatalf("the fresh Take did not grant the unclaimed task: %s", work)
	}
	changedAt := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
	replayed := rig.Call(t, http.MethodPost, path, rig.Daemon, request)
	if replayed.Code != first.Code || replayed.Body.String() != first.Body.String() ||
		apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key) != changedAt {
		t.Fatalf("the refusal %d %s replayed as %d %s or wrote another event", first.Code, first.Body, replayed.Code, replayed.Body)
	}
	request.RequestID = uuid.NewString()
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, path, rig.Daemon, request),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id = $2 and attempt = $3 and readiness_revision = 0
		  and refusal is not null and event_id is null`, rig.Issue.Key, request.RequestID, work); rows != 1 {
		t.Fatalf("the refusal for missing attempt %s did not use the slot's current attempt %s", attempt, work)
	}
}

func TestTaskReturnRefusalSurvivesImportOfItsMissingAttempt(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := "/tasks/check/take?return=true"
	args := report.TaskTake{TeamRun: teamID, RequestID: uuid.NewString(), ReadinessRevision: 1, Retry: &report.TaskRetry{
		Attempt: attemptID, Receipt: uuid.NewString(), Inputs: []report.AttemptInput{}, Findings: []string{},
	}}
	before := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key)
	missing := rig.Call(t, http.MethodPost, path, rig.Daemon, args)
	apitest.RequireRefused(t, missing, http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	if after := apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key); after != before {
		t.Fatalf("the first refusal changed the issue sequence from %d to %d", before, after)
	}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
		},
		"attempts": []map[string]any{{"id": attemptID, "task": "check", "team_run": teamID, "current": true}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	standing := rig.Snapshot(t)
	if len(standing.Attempts) != 1 || standing.Attempts[0].ID != attemptID {
		t.Fatalf("the real import did not create the previously missing attempt %s: %+v", attemptID, standing.Attempts)
	}
	retained := rig.Call(t, http.MethodPost, path, rig.Daemon, args)
	if retained.Code != missing.Code || retained.Body.String() != missing.Body.String() {
		t.Fatalf("the previously missing attempt's refusal changed after import: %d %s, want %d %s",
			retained.Code, retained.Body, missing.Code, missing.Body)
	}
	args.RequestID = uuid.NewString()
	fresh := rig.Call(t, http.MethodPost, path, rig.Daemon, args)
	apitest.RequireRefused(t, fresh, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if after := rig.Snapshot(t); after.Revision != standing.Revision || len(after.Attempts) != 1 ||
		after.Attempts[0].ID != attemptID {
		t.Fatalf("refusal replay or fresh refusal after import changed the current attempt: %+v", after)
	}
}

func TestTaskCIFailureRecordsEvidenceBeforeADaemonRequestsAFix(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("owed"))
	const head = apitest.TaskWorkflowHead
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, head, head)
	owed := f.Take(t, "owed", f.Team)
	f.ConfirmAt(t, owed, f.Worker(t, "session-reviewer"), head)

	f.PublishAt(t, head, nil, testserver.FailedBuild())
	snapshot := f.Workflow(t)
	if !slices.ContainsFunc(snapshot.Checks, func(set report.TaskCheckSet) bool {
		return set.Current && set.Repository == apitest.SettlementRepo && set.Head == head && set.Serial > 0 &&
			slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool {
				return check.ID == "build" && check.State == "no" && check.Reason == "fail" && check.CI == "failure"
			})
	}) {
		t.Fatalf("current CI failure on %s at %s was not recorded: %+v", apitest.SettlementRepo, head, snapshot.Checks)
	}
	var attempts []string
	for _, attempt := range snapshot.Attempts {
		if attempt.Task == "join" {
			attempts = append(attempts, attempt.ID)
		}
	}
	if !slices.Equal(attempts, []string{join}) {
		t.Fatalf("recording the failed job changed the join attempts before a daemon request: got %v, want only %s", attempts, join)
	}
}

func TestClosedTaskRetainsItsBoundReportAsHistory(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "do not replay a task confirmation as a projected step binding", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"session": worker.Token, "start": 1, "binding_id": binding,
		}), http.StatusNotFound)
	facts := report.Facts{Summary: "Finished before stop", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	body := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	key := uuid.NewString()
	stalled := rig.ReportRequest(t, attempt, worker, body, key)
	apitest.WantStatus(t, "close the whole task before delivering the prepared report", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
	before := rig.Snapshot(t)
	feed := "/api/v1/issues/" + rig.Issue.Key + "/events"
	prior := apitest.ReadFeed(t, rig.Handler, feed)
	var last int64
	for _, event := range prior {
		last = max(last, event.ID)
	}
	if last == 0 {
		t.Fatal("the populated issue feed held no events before the historical report")
	}
	received := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the late report", rig.Serve(stalled), http.StatusOK))
	if received.ID == "" || received.Status != "historical" || received.Run != attempt || received.Summary != facts.Summary {
		t.Fatalf("late receipt = %+v, want the bound historical report", received)
	}
	again := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "repeat exact historical report", rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if again.ID != received.ID || again.Status != received.Status {
		t.Fatalf("historical retry = %+v, want %+v", again, received)
	}
	facts.Summary = "Changed retry"
	apitest.WantStatus(t, "refuse changed history", rig.Submit(t, attempt, binding, worker, facts), http.StatusConflict)
	apitest.WantStatus(t, "refuse wrong binding", rig.Submit(t, attempt, uuid.NewString(), worker, body.Facts), http.StatusConflict)
	other := rig.Worker(t, "session-fedcba9876543210")
	apitest.WantStatus(t, "refuse another proven session", rig.Submit(t, attempt, binding, other, body.Facts), http.StatusForbidden)
	var refreshed, accepted int
	for _, event := range apitest.ReadFeed(t, rig.Handler, feed) {
		if event.ID <= last {
			continue
		}
		switch event.Type {
		case report.TaskChangedEvent:
			refreshed++
		case report.Event:
			accepted++
		}
	}
	if refreshed != 1 || accepted != 0 {
		t.Fatalf("history and exact replay wrote %d task wakes and %d accepted reports; want one and zero", refreshed, accepted)
	}
	after := rig.Snapshot(t)
	if after.Revision <= before.Revision {
		t.Fatalf("the task history event did not advance the snapshot revision: %d to %d", before.Revision, after.Revision)
	}
	after.Revision = before.Revision
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("history changed current workflow: before=%+v after=%+v", before, after)
	}
}

func TestIssueWorkflowSnapshotQueryCountDoesNotGrowWithTheProject(t *testing.T) {
	t.Parallel()
	t.Run("step form", func(t *testing.T) {
		t.Parallel()
		measureWorkflowSnapshot(t, false)
	})
	t.Run("task form", func(t *testing.T) {
		t.Parallel()
		measureWorkflowSnapshot(t, true)
	})
}

func measureWorkflowSnapshot(t *testing.T, taskForm bool) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	worker := rig.Worker(t, "session-0123456789abcdef")
	var run, binding string
	if taskForm {
		rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
		team := uuid.NewString()
		revision := rig.Revision(t, "work")
		start := time.Now()
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the target task", rig.Call(t, http.MethodPost,
			"/tasks/work/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), revision)), http.StatusOK))
		takeTime := time.Since(start)
		run, binding = grant.Attempt, uuid.NewString()
		revision = rig.LaunchRevision(t, run)
		start = time.Now()
		apitest.WantStatus(t, "confirm the target launch", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
		}), http.StatusOK)
		t.Logf("synthetic target take %s, confirmation %s, HTTP handler elapsed", takeTime, time.Since(start))
	} else {
		run, binding = uuid.NewString(), uuid.NewString()
		rig.WritePlan(t, rig.Issue, uuid.NewString(), apitest.DefaultPlanBody(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key)), 1))
		rig.WriteStep(t, rig.Issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))))
		apitest.WantStatus(t, "bind a projected step launch", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
			report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	}
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "write target evidence", rig.Submit(t, run, binding, worker,
		report.Facts{Summary: "Target evidence", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if accepted.ID == "" {
		t.Fatal("target report write produced no receipt")
	}

	sent := &storetest.SentStatements{}
	_, github := apitest.NewGitHubTrap(t)
	handler, counted, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, rig.Database, sent),
		App: &auth.AppConfig{ClientID: "Iv1.task-workflow", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: github})
	target := "/api/v2/issues/" + rig.Issue.Key + "/workflow"
	read := func(extraIssue string) (apitest.TaskWorkflowSnapshot, int) {
		t.Helper()
		start := len(sent.Statements())
		if extraIssue != "" {
			var title string
			if err := counted.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, extraIssue).Scan(&title); err != nil || title == "" {
				t.Fatalf("execute the extra issue read at the same PostgreSQL boundary: %q %v", title, err)
			}
		}
		response := apitest.WantStatus(t, "GET exact workflow target", apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
		if blind := sent.Blind(); len(blind) > 0 {
			t.Fatalf("PostgreSQL statement recorder was blind: %v", blind)
		}
		statements := sent.Statements()[start:]
		count := 0
		for _, statement := range statements {
			if statement.SQL != storetest.PoolPing {
				count++
			}
		}
		if count == 0 {
			t.Fatal("no PostgreSQL statements observed")
		}
		return apitest.DecodeBody[apitest.TaskWorkflowSnapshot](t, response), count
	}
	_ = apitest.WantStatus(t, "warm the snapshot reader", apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
	before, count := read("")
	if before.Issue != rig.Issue.Key || len(before.Plan.Tasks) == 0 || len(before.Attempts) != 1 || before.Attempts[0].ID != run ||
		len(before.Attempts[0].Launches) != 1 || before.Attempts[0].Launches[0].Session != worker.Token ||
		before.Attempts[0].Report == nil || before.Attempts[0].Report.ID != accepted.ID || before.Attempts[0].Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("GET %s returned %+v; want its actual plan, launch and receipt %s", target, before, accepted.ID)
	}
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	added, err := rig.Database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Unrelated issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0')
		from generate_series(1001, 1200) n`, project)
	if err != nil || added.RowsAffected() != 200 {
		t.Fatalf("add 200 unrelated issues: %d rows, err=%v", added.RowsAffected(), err)
	}
	if taskForm {
		other, err := rig.Database.Pool.Exec(t.Context(), `
			with slots as (
				insert into workflow_task_slots (issue_key, task_key, task_id)
				select key, 'default/synthetic', 'synthetic' from issues where project_key = $1 and number between 1001 and 1200
				returning issue_key, task_key, task_id
			)
			insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			select issue_key, task_key, task_id, gen_random_uuid(), $1, gen_random_uuid()::text, 0, '{"id":"synthetic","role":"implementer"}' from slots
		`, project)
		if err != nil || other.RowsAffected() != 200 {
			t.Fatalf("add unrelated task attempts: %d rows, err=%v", other.RowsAffected(), err)
		}
	}
	withExtra, extraCount := read(project + "-1001")
	if !reflect.DeepEqual(withExtra, before) || extraCount != count+1 {
		t.Fatalf("extra unrelated issue read: count=%d, normal before growth=%d, same evidence=%t", extraCount, count, reflect.DeepEqual(withExtra, before))
	}
	after, afterCount := read("")
	if afterCount != count || !reflect.DeepEqual(after, before) {
		t.Fatalf("target read changed: queries %d -> %d, exact evidence unchanged=%t", count, afterCount, reflect.DeepEqual(after, before))
	}
	t.Logf("target %s: %d PostgreSQL statements before and after 200 unrelated issues; injected control %d; receipt %s", rig.Issue.Key, count, extraCount, accepted.ID)
}

func TestTaskPlanKeepsWorkspaceAbsentDistinctFromIssue(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	workspaces := []string{"", "issue", "worktree", "pod"}
	var tasks []map[string]any
	for index, workspace := range workspaces {
		task := map[string]any{"id": fmt.Sprintf("task-%d", index), "role": "implementer"}
		if workspace != "" {
			task["workspace"] = workspace
		}
		tasks = append(tasks, task)
	}
	rig.SetPlan(t, tasks...)
	plan := rig.Snapshot(t).Plan
	if len(plan.Tasks) != len(workspaces) {
		t.Fatalf("read %d plan tasks, want %d", len(plan.Tasks), len(workspaces))
	}
	for index, workspace := range workspaces {
		got := plan.Tasks[index].Workspace
		if (workspace == "" && got != nil) || (workspace != "" && (got == nil || *got != workspace)) {
			t.Fatalf("task %s workspace = %v, want %q (empty means absent)", plan.Tasks[index].ID, got, workspace)
		}
	}
	legacy := rig.RouteTour.Issue(t)
	stored := rig.WritePlan(t, legacy, uuid.NewString(), apitest.DefaultPlanBody(apitest.DaemonSessionOf(core.LegionProjectOfForTest(legacy.Key)), 1))
	if stored.Issue != legacy.Key || len(stored.Tasks) != 1 || len(stored.Tasks[0].Steps) == 0 {
		t.Fatalf("legacy plan write lost its steps: %+v", stored)
	}
}

func TestSerialLessStepTesterStillUsesItsVerdict(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	run := uuid.NewString()
	rig.WriteStep(t, rig.Issue, run, apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))), map[string]any{"role": "tester", "type": "testing"}))
	worker := rig.Worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind legacy tester", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	facts := report.Facts{Summary: "Test passed", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	apitest.WantStatus(t, "legacy tester requires a verdict", rig.Submit(t, run, binding, worker, facts), http.StatusBadRequest)
	facts.Verdict = "pass"
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "legacy tester may report its verdict", rig.Submit(t, run, binding, worker, facts), http.StatusOK))
	if receipt.Verdict != "pass" || receipt.Status != "accepted" || receipt.HandoffID == "" {
		t.Fatalf("legacy tester receipt = %+v, want an accepted pass", receipt)
	}
	apitest.WantNoStoredSerial(t, rig.Database, receipt.HandoffID)
	if stored := apitest.StepOf(t, rig.Handler, rig.Issue.Key, run); stored.Result != "" || stored.EndedAt != nil {
		t.Fatalf("Dispatch changed the legacy step: %+v", stored)
	}
}

func TestTaskTesterUsesCheckStatesOnTheTestedHead(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "probe", "role": "tester"})
	team := uuid.NewString()
	attempt := rig.Take(t, "probe", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	const repo = "acme/widgets"
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm exact tester subject", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "repository": repo, "revision": apitest.TaskWorkflowHead,
		"readiness_revision": rig.LaunchRevision(t, attempt),
	}), http.StatusOK)
	verification := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Test the bound revision."))
	otherHead := strings.Repeat("a", 40)
	for index, item := range []struct{ head, state, reason string }{
		{apitest.TaskWorkflowHead, "no", "fail"}, {otherHead, "yes", ""},
	} {
		seedStandaloneTesterCheck(t, rig, verification.ID, repo, item.head, int64(index+1), item.state, item.reason)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into check_state_serials (issue_key, serial, verification_serial) values ($1, 2, 2)
		on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial
	`, rig.Issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "retain the tester's facts even when its typed pass conflicts with Dispatch",
		rig.Submit(t, attempt, binding, worker, report.Facts{Summary: "Tester supplied the evidence", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}),
		http.StatusOK)
	for _, got := range rig.Snapshot(t).Attempts {
		if got.ID == attempt {
			if got.Report == nil || got.Report.Commit != apitest.TaskWorkflowHead || got.Decision != "fail" || got.CheckSerial != 2 {
				t.Fatalf("test attempt = %+v, want the failure at its tested head through serial 2, not its typed pass or the other head", got)
			}
			return
		}
	}
	t.Fatalf("test attempt %s was lost", attempt)
}

func seedStandaloneTesterCheck(t *testing.T, rig testserver.TaskWorkflowRig, artifact, repo, head string, cursor int64, state, reason string) {
	t.Helper()
	scope := workflowstore.PublishedPullChecks{
		EventSeq: cursor, VerificationVersion: 1,
		RevisionChecks: []workflowstore.RevisionCheckScope{{Check: "proof", State: state, Reason: reason, Results: []string{}}},
	}
	apitest.SeedExec(t, rig.Database, "publish the check for this exact repository and revision", `
		with held as (
			insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id,
				check_version, state, reason, roles, event_seq)
			values ($1, $2, $3, 'proof', $4, 1, $5, $6, '{tester}', $7)
		), settled_scope as (
			delete from check_state_pull_scope_owed where issue_key = $1
		)
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks,
			event_seq, verification_serial, pull_checks)
		values ($1, $2, $3, $4, '{proof}', $7, $7, $8::jsonb)
	`, rig.Issue.Key, repo, head, artifact, state, reason, cursor, scope)
}

func TestTaskReleaseRequiresExactPostCloseLaunchProof(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	binding := rig.Confirm(t, attempt, team, worker)
	launch := "/runs/" + attempt + "/launches/1?task=work"
	apitest.WantStatus(t, "the current launch is eligible before release", rig.Call(t, http.MethodGet, launch, worker, nil), http.StatusOK)
	closePath := "/tasks/work/release/close"
	openPath := "/tasks/work/release/open"
	closeBody := map[string]any{"team_run": team, "attempt": attempt}
	keeperID := uuid.NewString()
	type release struct {
		ID       string                    `json:"release_id"`
		Launches []workflowstore.LaunchEnd `json:"launches"`
	}
	closed := apitest.DecodeBody[release](t, apitest.WantStatus(t, "close custody with the durable operation's release ID",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, apitest.WithFields(closeBody, map[string]any{"release_id": keeperID})), http.StatusOK))
	repeated := apitest.DecodeBody[release](t, apitest.WantStatus(t, "repeat close", rig.Call(t, http.MethodPost, closePath, rig.Daemon, closeBody), http.StatusOK))
	wantCensus := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}
	if closed.ID != keeperID || repeated.ID != keeperID || !slices.Equal(closed.Launches, wantCensus) ||
		!slices.Equal(repeated.Launches, wantCensus) {
		t.Fatalf("close returned %+v then %+v, want one release", closed, repeated)
	}
	competing := apitest.DecodeBody[release](t, apitest.WantStatus(t, "a different command cannot replace the standing close",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, apitest.WithFields(closeBody, map[string]any{"release_id": uuid.NewString()})), http.StatusOK))
	if competing.ID != closed.ID || !slices.Equal(competing.Launches, closed.Launches) {
		t.Fatalf("a competing command replaced the standing close: before %+v, after %+v", closed, competing)
	}
	apitest.WantStatus(t, "the old launch cannot receive work after close", rig.Call(t, http.MethodGet, launch, worker, nil), http.StatusConflict)
	echo := map[string]any{"team_run": team, "release_id": closed.ID, "ended": closed.Launches}
	apitest.WantStatus(t, "the close response alone contains no process-end proof", rig.Call(t, http.MethodPost, openPath, rig.Daemon, echo), http.StatusConflict)
	apitest.WantStatus(t, "a person must attest the executing daemon and processes have stopped", rig.Call(t, http.MethodPost, openPath, testserver.TourPerson("alice"), echo), http.StatusConflict)
	apitest.WantStatus(t, "a worker cannot attest a team stop", rig.Call(t, http.MethodPost, openPath, worker,
		apitest.WithFields(echo, map[string]any{"verified_team_stop": true})), http.StatusForbidden)
	proof := map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}
	apitest.WantStatus(t, "the proof omits the task's confirmed launch", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusConflict)
	proof["ended"] = []map[string]any{{"attempt": attempt, "number": 1, "binding_id": uuid.NewString()}}
	apitest.WantStatus(t, "a different binding does not prove this launch", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusConflict)
	proof["ended"] = []map[string]any{{"attempt": attempt, "number": 1, "binding_id": binding}}
	stale := apitest.WithFields(proof, map[string]any{"release_id": uuid.NewString()})
	apitest.WantStatus(t, "the proof names a different close", rig.Call(t, http.MethodPost, openPath, rig.Daemon, stale), http.StatusConflict)
	apitest.WantStatus(t, "the exact post-close proof opens the task", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusOK)
	apitest.WantStatus(t, "an exact Open retry returns the completed release", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusOK)
	next := rig.Take(t, "work", team)
	if next == attempt {
		t.Fatalf("the same team obtained the retired attempt %s", attempt)
	}
	apitest.WantStatus(t, "the old launch stays ineligible after the same team takes again", rig.Call(t, http.MethodGet, launch, worker, nil), http.StatusConflict)
	rig.Confirm(t, next, team, worker)
	legacy := apitest.DecodeBody[release](t, apitest.WantStatus(t, "close the second grant", rig.Call(t, http.MethodPost, closePath, rig.Daemon,
		map[string]any{"team_run": team, "attempt": next}), http.StatusOK))
	if len(legacy.Launches) != 1 {
		t.Fatalf("manual release census = %+v, want one confirmed launch", legacy)
	}
	apitest.WantStatus(t, "the person can attest the exact stopped team without a worker binding", rig.Call(t, http.MethodPost, openPath, testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "release_id": legacy.ID, "ended": legacy.Launches, "verified_team_stop": true}), http.StatusOK)
	untaken := "/tasks/" + url.PathEscape(apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig).TaskWorkflow, "work").Key) + "/release/"
	muted := apitest.DecodeBody[release](t, apitest.WantStatus(t, "close the now untaken selected task", rig.Call(t, http.MethodPost, untaken+"close", rig.Daemon, map[string]any{}), http.StatusOK))
	apitest.WantStatus(t, "the former held team cannot open the later untaken close", rig.Call(t, http.MethodPost, untaken+"open", rig.Daemon,
		map[string]any{"team_run": team, "release_id": muted.ID, "ended": []any{}}), http.StatusConflict)
	apitest.WantStatus(t, "the source can open the untaken close", rig.Call(t, http.MethodPost, untaken+"open", rig.Daemon,
		map[string]any{"release_id": muted.ID, "ended": []any{}}), http.StatusOK)
}

func TestManualTaskOpenRequiresExactEndForAnUnregisteredLaunch(t *testing.T) {
	rig, taker, team, take := testserver.ManualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	apitest.WantStatus(t, "prepare the original launch before a worker registers",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, map[string]any{
			"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt),
		}), http.StatusOK)
	person := testserver.TourPerson("alice")
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the prepared attempt",
		rig.Call(t, http.MethodPost, "/tasks/work/release/close", person,
			map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}) {
		t.Fatalf("manual Close did not hold the prepared launch: %+v", closed)
	}
	open := map[string]any{
		"team_run": team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true,
	}
	apitest.WantStatus(t, "manual Open cannot release the still-prepared launch", rig.Call(t, http.MethodPost,
		"/tasks/work/release/open", person, open), http.StatusConflict)
	held := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig).TaskWorkflow, "work")
	if held.Attempt != attempt || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
		t.Fatalf("the refused Open changed the closed grant: %+v", held)
	}
	ended := closed.ClosedAt.Add(time.Second)
	apitest.WantStatus(t, "the executing daemon records the exact prepared launch end",
		rig.Call(t, http.MethodPut, launch+"/execution", taker.Daemon,
			stoppedOutsideExecution(team, binding, "", ended)), http.StatusOK)
	apitest.WantStatus(t, "the person can reopen the ended grant using the original census",
		rig.Call(t, http.MethodPost, "/tasks/work/release/open", person, open), http.StatusOK)
	next := take()
	if next == attempt {
		t.Fatalf("the same team got the ended attempt %s instead of a fresh one", attempt)
	}
	worker := taker.Worker(t, "session-fresh-after-manual-open")
	apitest.WantStatus(t, "confirm the fresh attempt under the executing team",
		rig.Call(t, http.MethodPut, "/runs/"+next+"/launches/1", taker.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": rig.LaunchRevision(t, next),
		}), http.StatusOK)
	apitest.WantStatus(t, "the new worker can get its own launch", rig.Call(t, http.MethodGet,
		"/runs/"+next+"/launches/1?task=work", worker, nil), http.StatusOK)
}

func TestOutsideRetirementResultDoesNotProveScopeEnd(t *testing.T) {
	t.Parallel()
	for _, result := range []string{report.CheckoutMismatch, "retained_result"} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			rig, taker, team, take := testserver.ManualOutsideTask(t)
			attempt := take()
			binding := uuid.NewString()
			launch := "/runs/" + attempt + "/launches/1"
			apitest.WantStatus(t, "prepare without a registered worker", rig.Call(t, http.MethodPut, launch, taker.Daemon,
				map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt)}), http.StatusOK)
			apitest.WantStatus(t, "retire without recording scope end", rig.Call(t, http.MethodDelete, launch, taker.Daemon, nil), http.StatusOK)
			apitest.SeedExec(t, rig.Database, "restore a retirement result with no scope observation",
				`update workflow_run_launches set end_result=$3
				 where issue_key=$1 and run_id=$2::uuid and launch=1 and retired and ended_at is null`,
				rig.Issue.Key, attempt, result)
			const release = "/tasks/work/release/"
			person := testserver.TourPerson("alice")
			closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the person closes the retired grant",
				rig.Call(t, http.MethodPost, release+"close", person, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK))
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []any{}}
			apitest.WantStatus(t, "result text cannot establish an exact stop",
				rig.Call(t, http.MethodPost, release+"open", taker.Daemon, open), http.StatusConflict)
			open["verified_team_stop"] = true
			apitest.WantStatus(t, "person attestation without the exact retired binding cannot reopen",
				rig.Call(t, http.MethodPost, release+"open", person, open), http.StatusConflict)
			want := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}
			if !slices.Equal(closed.StopProofLaunches, want) {
				t.Fatalf("Close did not return the exact retired launch to verify: %+v", closed.StopProofLaunches)
			}
			open["ended"] = closed.StopProofLaunches
			apitest.WantStatus(t, "verified stop of that binding opens the grant without the daemon",
				rig.Call(t, http.MethodPost, release+"open", person, open), http.StatusOK)
		})
	}
}

func TestPersonReopensExactPreparedOutsideLaunchWithoutItsDaemon(t *testing.T) {
	t.Parallel()
	rig, taker, team, take := testserver.ManualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepared := map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt)}
	apitest.WantStatus(t, "prepare before any worker registers", rig.Call(t, http.MethodPut, launch, taker.Daemon, prepared), http.StatusOK)
	person := testserver.TourPerson("alice")
	for _, reader := range []struct {
		name   string
		caller testserver.TourCaller
		want   string
	}{{"executing daemon", taker.Daemon, binding}, {"source daemon", rig.Daemon, ""}, {"person", person, ""}} {
		show := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the prepared launch",
			rig.Call(t, http.MethodGet, "/workflow", reader.caller, nil), http.StatusOK))
		shown := slices.IndexFunc(show.TaskWorkflow.Attempts, func(a workflowstore.TaskAttempt) bool { return a.ID == attempt })
		if shown < 0 || len(show.TaskWorkflow.Attempts[shown].Launches) != 1 ||
			show.TaskWorkflow.Attempts[shown].Launches[0].BindingID != reader.want {
			t.Fatalf("workflow read has incorrect launch binding scope for the %s", reader.name)
		}
	}
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the person closes the prepared launch",
		rig.Call(t, http.MethodPost, "/tasks/work/release/close", person, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || len(closed.Launches) != 1 || closed.Launches[0].Attempt != attempt {
		t.Fatalf("Close did not identify the exact launch: %+v", closed)
	}
	if !slices.Equal(closed.StopProofLaunches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}) {
		t.Fatalf("the authorized Close omitted the binding to verify: %+v", closed.StopProofLaunches)
	}
	openPath := "/tasks/work/release/open"
	ends := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: uuid.NewString()}}
	open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": ends, "verified_team_stop": true}
	apitest.WantStatus(t, "independent stop must provide the exact binding", rig.Call(t, http.MethodPost, openPath, person, open), http.StatusConflict)
	ends[0] = closed.StopProofLaunches[0]
	apitest.WantStatus(t, "a daemon cannot impersonate the person who verified the stop",
		rig.Call(t, http.MethodPost, openPath, taker.Daemon, open), http.StatusConflict)
	withoutAttestation := apitest.WithFields(open, map[string]any{"verified_team_stop": false})
	apitest.WantStatus(t, "an exact binding alone is not stop evidence", rig.Call(t, http.MethodPost, openPath, person, withoutAttestation), http.StatusConflict)
	held := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig).TaskWorkflow, "work")
	if held.Attempt != attempt || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
		t.Fatalf("refusing inexact proof changed the stopped grant: %+v", held)
	}
	// The authorized person obtained the scope's exact identity independently.
	// The old daemon sends no execution end or other write after this point.
	apitest.WantStatus(t, "the authorized person reopens the stopped launch with exact proof",
		rig.Call(t, http.MethodPost, openPath, person, open), http.StatusOK)
	snapshot := testserver.ReadDependencyWorkflow(t, rig)
	predecessor := slices.IndexFunc(snapshot.TaskWorkflow.Attempts, func(a workflowstore.TaskAttempt) bool { return a.ID == attempt })
	if predecessor < 0 || len(snapshot.TaskWorkflow.Attempts[predecessor].Launches) != 1 {
		t.Fatal("Open lost the prepared launch")
	}
	stopped := snapshot.TaskWorkflow.Attempts[predecessor].Launches[0]
	if stopped.EndedAt == nil || stopped.EndedAt.Before(*closed.ClosedAt) || !stopped.Retired {
		t.Fatalf("the person did not durably end and retire the exact launch: %+v", stopped)
	}
	apitest.WantStatus(t, "replay the verified release",
		rig.Call(t, http.MethodPost, openPath, person, open), http.StatusOK)
	takeRequest := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, rig.Revision(t, "work"), "acme/source", "implementer")
	newGrant := func() string {
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the newly open task",
			rig.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, takeRequest), http.StatusOK)).Attempt
	}
	next := newGrant()
	if next == attempt || newGrant() != next {
		t.Fatalf("release did not permit exactly one fresh grant: previous %s, next %s", attempt, next)
	}
	apitest.WantStatus(t, "late confirmation cannot restart the stopped launch",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepared), http.StatusConflict)
	snapshot = testserver.ReadDependencyWorkflow(t, rig)
	if got := apitest.TaskSlotIn(t, *snapshot.TaskWorkflow, "work").Attempt; got != next {
		t.Fatalf("late confirmation changed the holder to %s, want %s", got, next)
	}
}

func TestRegisteredTaskLaunchCannotBePreparedAgainWithoutItsSession(t *testing.T) {
	rig, taker, team, take := testserver.ManualOutsideTask(t)
	attempt := take()
	worker := taker.Worker(t, "session-registered-before-stale-prepare")
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepare := map[string]any{
		"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt),
	}
	prepare["session"] = worker.Token
	apitest.WantStatus(t, "confirm the registered worker of the executing team",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusOK)
	delete(prepare, "session")
	apitest.WantStatus(t, "a sessionless prepare cannot start a registered launch again",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusConflict)
	prepare["session"] = worker.Token
	apitest.WantStatus(t, "the bound worker's exact confirmation can still be retried",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusOK)
}

func TestEndedUnregisteredTaskLaunchCannotBePreparedAgain(t *testing.T) {
	rig, taker, team, take := testserver.ManualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepare := map[string]any{
		"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt),
	}
	apitest.WantStatus(t, "prepare the task before a worker registers",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusOK)
	ended := time.Now().UTC().Truncate(time.Microsecond)
	apitest.WantStatus(t, "the exact launch ends while the task still has custody",
		rig.Call(t, http.MethodPut, launch+"/execution", taker.Daemon,
			stoppedOutsideExecution(team, binding, "", ended)), http.StatusOK)
	apitest.WantStatus(t, "recorded end prevents a delayed prepare from regaining spawn authority",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusConflict)
	prepare["session"] = taker.Worker(t, "session-arrived-after-exact-end").Token
	apitest.WantStatus(t, "a late registration cannot attach to an ended launch",
		rig.Call(t, http.MethodPut, launch, taker.Daemon, prepare), http.StatusConflict)
}

func TestTaskReleaseRequiresPersonProofAfterOrdinaryLaunchRetirement(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	rig.Confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1"
	apitest.WantStatus(t, "retire the launch through ordinary process exit", rig.Call(t, http.MethodDelete, path, rig.Daemon, nil), http.StatusOK)
	person := testserver.TourPerson("alice")
	closed := apitest.DecodeBody[struct {
		ID       string           `json:"release_id"`
		Launches []map[string]any `json:"launches"`
	}](t, apitest.WantStatus(t, "close the held task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", person,
		map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ID == "" || closed.Launches == nil || len(closed.Launches) != 0 {
		t.Fatalf("expected an empty confirmed-launch census following ordinary retirement, got %+v", closed)
	}
	apitest.WantStatus(t, "ordinary retirement cannot prove the ended launch named by a legacy Open",
		rig.Call(t, http.MethodPost, "/tasks/work/release/open", rig.Daemon, map[string]any{
			"team_run": team, "release_id": closed.ID, "ended": []map[string]any{{"attempt": attempt, "number": 1}},
		}), http.StatusConflict)
	body := map[string]any{"team_run": team, "release_id": closed.ID, "ended": closed.Launches}
	apitest.WantStatus(t, "retirement alone says nothing about detached task processes", rig.Call(t, http.MethodPost,
		"/tasks/work/release/open", person, body), http.StatusConflict)
	body["verified_team_stop"] = true
	apitest.WantStatus(t, "a person can attest the stopped team after ordinary retirement", rig.Call(t, http.MethodPost,
		"/tasks/work/release/open", person, body), http.StatusOK)
}

func TestUntakenTaskStaysMutedUntilTheExactOpen(t *testing.T) {
	rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	before := apitest.TaskSlotIn(t, rig.Workflow(t), "work")
	if !before.Ready || before.Attempt != "" {
		t.Fatalf("expected the selected work ready without an attempt: %+v", before)
	}
	path := "/tasks/" + url.PathEscape(before.Key)
	closePath, openPath := path+"/release/close", path+"/release/open"
	closeBody := map[string]any{}
	worker := rig.Worker(t, "session-untaken-worker")
	apitest.WantStatus(t, "an unbound worker cannot close the selected task", rig.Call(t, http.MethodPost, closePath, worker, closeBody), http.StatusForbidden)
	foreign, _ := testserver.ActiveTaskTeam(t, rig.RouteTour)
	apitest.WantStatus(t, "a different project's daemon cannot close an untaken source task",
		rig.Call(t, http.MethodPost, closePath, foreign.Daemon, closeBody), http.StatusForbidden)
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the source daemon closes the untaken task",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, closeBody), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID == "" || len(closed.Launches) != 0 {
		t.Fatalf("untaken close = %+v, want a standing release with no launch proof", closed)
	}
	other := uuid.NewString()
	apitest.WantStatus(t, "a caller cannot choose an ID reusable across untaken closures",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, map[string]string{"release_id": other}), http.StatusBadRequest)
	competing := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "a repeated untaken close returns the standing receipt",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, closeBody), http.StatusOK))
	if competing.ReleaseID != closed.ReleaseID || competing.ClosedAt == nil || !closed.ClosedAt.Equal(*competing.ClosedAt) {
		t.Fatalf("the competing request replaced the standing close: before %+v, after %+v", closed, competing)
	}
	slot := apitest.TaskSlotIn(t, rig.Workflow(t), "work")
	apitest.WantStatus(t, "no team can take a closed untaken task",
		rig.Call(t, http.MethodPost, path+"/take", rig.Daemon,
			apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	proof := map[string]any{"release_id": other, "ended": []any{}}
	apitest.WantStatus(t, "the wrong release cannot open the task", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusConflict)
	proof["release_id"] = closed.ReleaseID
	apitest.WantStatus(t, "an unbound worker cannot open the exact release", rig.Call(t, http.MethodPost, openPath, worker, proof), http.StatusForbidden)
	apitest.WantStatus(t, "a different project's daemon cannot open an untaken source task",
		rig.Call(t, http.MethodPost, openPath, foreign.Daemon, proof), http.StatusForbidden)
	apitest.WantStatus(t, "an untaken release does not accept a held-team stop attestation",
		rig.Call(t, http.MethodPost, openPath, testserver.TourPerson("alice"), apitest.WithFields(proof, map[string]any{"verified_team_stop": true})), http.StatusBadRequest)
	apitest.WantStatus(t, "the exact explicitly authorized open restores readiness", rig.Call(t, http.MethodPost, openPath, rig.Daemon, proof), http.StatusOK)
	if slot := apitest.TaskSlotIn(t, rig.Workflow(t), "work"); slot.ClosedAt != nil || !slot.Ready || slot.Attempt != "" {
		t.Fatalf("explicit open did not restore untaken readiness: %+v", slot)
	}
	rig.Take(t, "work", rig.Team)
	apitest.WantStatus(t, "a stale untaken close cannot close a taken task",
		rig.Call(t, http.MethodPost, closePath, rig.Daemon, closeBody), http.StatusConflict)
}

func TestTaskRetakeRefusesStaleActionsButKeepsLateEvidence(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	oldTake := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
	attempt := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take as first team",
		rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, oldTake), http.StatusOK)).Attempt
	worker := rig.Worker(t, "session-first-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the original task", rig.Call(t, http.MethodPost,
		"/tasks/work/release/close", rig.Daemon, report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK))
	open := report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}
	apitest.WantStatus(t, "release the first team's task", rig.Call(t, http.MethodPost, "/tasks/work/release/open", rig.Daemon, open), http.StatusOK)
	next := rig.Take(t, "work", uuid.NewString())
	revision := rig.LaunchRevision(t, next)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, oldTake), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: binding, ReadinessRevision: revision,
	}), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, "/tasks/work/release/open", rig.Daemon, open), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "the old team may still record execution of its own retired launch",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.Daemon, report.LaunchExecution{
			TeamRun: team, BindingID: binding, ExecutionModel: new("observed-model"),
		}), http.StatusOK)
	old := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain a bound late report from the old worker",
		rig.Submit(t, attempt, binding, worker, report.Facts{Summary: "Old work", Body: "{}", Commit: apitest.TaskWorkflowHead}), http.StatusOK))
	if old.Status != "historical" || old.Run != attempt || rig.LaunchRevision(t, next) != revision {
		t.Fatalf("an old action changed the new team's custody or did not keep its own evidence: %+v", old)
	}
}

func TestTaskCustodyWakeNamesTheSlugEvenWhenAddressedByKey(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "block_id": "b-work-identity", "role": "implementer"})
	apitest.WantStatus(t, "take by its stable task key", rig.Call(t, http.MethodPost, "/tasks/b-work-identity/take", rig.Daemon,
		apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), rig.Revision(t, "work"))), http.StatusOK)
	feed := "/api/v1/issues/" + rig.Issue.Key + "/events"
	events := apitest.DecodeBody[[]model.Event](t, apitest.WantStatus(t, "read the task wake",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, feed, nil, "alice"), http.StatusOK))
	for _, event := range events {
		if event.Type == "workflow.task.changed" {
			payload, ok := event.Payload.(map[string]any)
			if !ok || payload["task"] != "work" {
				t.Fatalf("the take woke readers with the path key instead of the task slug: %+v", event.Payload)
			}
			return
		}
	}
	t.Fatal("the take wrote no task wake")
}

func TestTaskLaunchDistinguishesMissingIssueFromMissingLaunch(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	worker := rig.Worker(t, "session-check-launch")
	suffix := "/runs/" + uuid.NewString() + "/launches/1?task=work"
	apitest.RequireRefused(t, rig.Call(t, http.MethodGet, suffix, worker, nil), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	absent := rig
	absent.Issue.Key = core.LegionProjectOfForTest(rig.Issue.Key) + "-999999"
	apitest.RequireRefused(t, absent.Call(t, http.MethodGet, suffix, worker, nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
}

func TestTaskWorkflowWireKeepsSelectedAndSavedDependencyFieldsDistinct(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "explicit", "role": "implementer", "needs": []string{}})
	team := uuid.NewString()
	rig.Take(t, "work", team)
	rig.Take(t, "explicit", team)
	answer := apitest.WantStatus(t, "read the public snapshot", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	snapshot := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, answer)
	if snapshot.TaskWorkflow == nil || snapshot.Plan == nil || len(snapshot.Plan.Tasks) != 2 || len(snapshot.Attempts) != 2 ||
		snapshot.Plan.Tasks[0].ID != "work" || snapshot.Plan.Tasks[0].Needs != nil ||
		snapshot.Plan.Tasks[1].ID != "explicit" || snapshot.Plan.Tasks[1].Needs == nil || len(*snapshot.Plan.Tasks[1].Needs) != 0 {
		t.Fatalf("public workflow did not retain omitted and explicitly empty needs: %+v", snapshot)
	}
	fields := apitest.DecodeBody[struct {
		Plan struct {
			Tasks []map[string]json.RawMessage `json:"tasks"`
		} `json:"plan"`
		Attempts []struct {
			Definition map[string]json.RawMessage `json:"definition"`
		} `json:"attempts"`
	}](t, answer)
	if string(fields.Plan.Tasks[0]["needs"]) != "null" || string(fields.Plan.Tasks[0]["attesters"]) != "null" {
		t.Fatalf("selected plan did not name unknown legacy lists as null: %+v", fields.Plan.Tasks[0])
	}
	for _, attempt := range fields.Attempts {
		definition := attempt.Definition
		switch string(definition["id"]) {
		case `"work"`:
			if definition["needs"] != nil || definition["attesters"] != nil {
				t.Fatalf("the saved definition added an unstated list: %+v", definition)
			}
		case `"explicit"`:
			if string(definition["needs"]) != "[]" || definition["attesters"] != nil {
				t.Fatalf("the saved definition lost its stated empty list: %+v", definition)
			}
		default:
			t.Fatalf("unexpected attempt definition: %+v", definition)
		}
	}
}

func TestTaskRenameKeepsTheOriginalGrantConfirmableByStableIdentity(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const key = "b-owned-task"
	rig.SetPlan(t, map[string]any{"id": "old-name", "block_id": key, "role": "implementer"})
	team := uuid.NewString()
	attempt := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take by its block identity", rig.Call(t, http.MethodPost, "/tasks/"+key+"/take",
		rig.Daemon, report.TaskTake{TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: rig.Revision(t, "old-name")}), http.StatusOK)).Attempt
	apitest.WantStatus(t, "select a new slug for the same task identity", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "new-name", "block_id": key, "role": "implementer"}}}), http.StatusOK)
	worker := rig.Worker(t, "session-retained-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "the original attempt still accepts its exact work", rig.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "The original attempt completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
}

func TestTaskMergeRequiresIndependentPassForEveryContributor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const (
		repo       = mergewindowtest.Repo
		joinedPull = 70
		aPull      = 71
		bPull      = 72
	)
	for _, pull := range []int{joinedPull, aPull, bPull} {
		rig.ServeTaskPullIdentity(repo, pull)
	}
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.Database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	a := h.Origin.Commit(t, work, base, "Contribute a", map[string]string{"a.txt": "a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", a)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	for _, contribution := range []string{a, b} {
		h.Origin.Git(t, work, "merge-base", "--is-ancestor", contribution, head)
	}
	openPull := func(number int, branch, commit string) {
		t.Helper()
		ref := "refs/heads/" + branch
		h.Origin.Git(t, work, "push", "--quiet", "origin", commit+":"+ref)
		if observed := h.Origin.Git(t, h.Origin.Repository(), "rev-parse", ref); observed != commit {
			t.Fatalf("observed %s at %s, want %s", ref, observed, commit)
		}
		h.Open(number, rig.Issue.Key, commit, branch, "main")
		apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
		h.Exec(`update pull_request_heads
			set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
			where repo = $1 and number = $2`, repo, number, base)
	}
	openPull(aPull, "contribution-a", a)
	openPull(bPull, "contribution-b", b)
	openPull(joinedPull, "joined", head)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	check := func(id, target string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "attests": []string{target}}
	}
	aAgain := check("a-again", "a")
	aAgain["needs"] = []string{"joined"}
	aReviewed := apitest.WithFields(check("a-reviewed", "a"), map[string]any{"role": "architect"})
	rig.SetPlan(t, map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		aAgain, check("b-reviewed", "b"), check("joined-reviewed", "joined"), check("a-aliased", "a"), aReviewed)
	team := uuid.NewString()
	run := func(task, agent, session, commit, verdict string, pullNumber int) {
		t.Helper()
		attempt := rig.Take(t, task, team)
		worker := rig.Worker(t, session)
		binding := uuid.NewString()
		launch := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
		input := report.Binding{
			TeamRun: team, Session: session, AgentKey: agent, BindingID: binding,
			Repository: repo, Revision: commit, PullRequest: pullNumber, ReadinessRevision: rig.LaunchRevision(t, attempt),
		}
		if task == "a-again" {
			misplaced := input
			misplaced.Revision, misplaced.PullRequest = head, joinedPull
			apitest.RequireRefused(t, rig.Call(t, http.MethodPut, launch, rig.Daemon, misplaced), http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
		confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+task, rig.Call(t, http.MethodPut, launch, rig.Daemon, input), http.StatusOK))
		if place := confirmed.Placement; place == nil || place.Repository != repo || place.Revision != commit || place.PullRequest != pullNumber ||
			confirmed.ReportWriteRoute != report.DurableWriteRoute || confirmed.ReviewBase != base {
			t.Fatalf("confirm %s at %s#%d head %s base %s: %+v, placement=%+v", task, repo, pullNumber, commit, base, confirmed, place)
		}
		body := "{}"
		if task == "joined" || task == "a-reviewed" {
			body = ""
		}
		apitest.WantStatus(t, "report "+task, rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished " + task, Commit: commit, Verdict: verdict, Body: body}), http.StatusOK)
	}
	run("a", "owner", "session-a", a, "", aPull)
	run("b", "author-b", "session-b", b, "", bPull)
	run("joined", "author-j", "session-j", head, "pass", joinedPull)
	run("a-again", "owner", "session-a-reconnected", a, "pass", aPull)
	run("b-reviewed", "reviewer-b", "session-review-b", b, "pass", bPull)
	run("joined-reviewed", "reviewer-j", "session-review-j", head, "pass", joinedPull)
	gate := apidelivery.NewGateReader(deps, h.Evaluator.Worker)
	failing, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, joinedPull)
	if err != nil || !failing.Read || !slices.Equal(failing.Failing, []string{"task_check:a-aliased", "task_check:a-reviewed", "independent_pass:a"}) {
		t.Fatalf("merge before an independent pass of A: %+v, err=%v", failing, err)
	}
	run("a-aliased", "architect", "session-a-new-runtime", a, "pass", aPull)
	aliased, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, joinedPull)
	if err != nil || !aliased.Read || !slices.Equal(aliased.Failing, []string{"task_check:a-reviewed", "independent_pass:a"}) {
		t.Fatalf("the same architect under both historical keys made its own contribution independent: %+v, err=%v", aliased, err)
	}
	run("a-reviewed", "architect-checker-a", "session-review-a", a, "pass", aPull)
	passing, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, joinedPull)
	if err != nil || !passing.Read || passing.EvidenceHead != head || len(passing.Failing) != 0 {
		t.Fatalf("merge with an independent pass for each contribution: %+v, err=%v", passing, err)
	}
}

// TestAnAdoptedImplementationNeedsAnIndependentPassAtItsRevision: an outside team takes the
// source's original implementation task and its agent reports it at head R. A pass at R by the
// same agent in another session is kept as an attestation of that exact attempt but is no
// independent merge evidence; a pass at R by another agent is. Mutant: the author rule counts
// the author's own pass as independent (the merge gate stops asking for independent_pass:work).
func TestAnAdoptedImplementationNeedsAnIndependentPassAtItsRevision(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	source := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "own-review", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	outside := func(task, role, session string, facts report.Facts) (string, report.Receipt) {
		t.Helper()
		attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the outside team takes "+task, source.Call(t, http.MethodPost,
			"/tasks/"+task+"/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), apitest.SettlementRepo, role)),
			http.StatusOK)).Attempt
		worker, binding := taker.Worker(t, session), uuid.NewString()
		apitest.WantStatus(t, "confirm the outside author's launch of "+task, source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind,
			taker.Daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": "author",
				"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": head, "readiness_revision": source.LaunchRevision(t, attempt)}),
			http.StatusOK)
		return attempt, source.ReportFor(t, attempt, binding, worker, facts)
	}
	work, authored := outside("work", "implementer", "session-outside-author", report.Facts{Summary: "Implemented the change", Commit: head, Body: "{}"})
	own, attested := outside("own-review", "reviewer", "session-outside-author-again", report.Facts{Summary: "My own change passes", Verdict: "pass", Commit: head, Body: "{}"})
	gate := apidelivery.NewGateReader((*api.ServerDepsForTest(source.Served)), nil)
	merge := func() []string {
		t.Helper()
		result, err := gate.ResultsAt(t.Context(), source.Issue.Key, head, apitest.SettlementRepo, "", apitest.SettlementPull)
		if err != nil || !result.Read {
			t.Fatalf("the merge gate read %+v, err=%v", result, err)
		}
		return result.Failing
	}
	if failing := merge(); !slices.Equal(failing, []string{"task_check:review", "independent_pass:work"}) {
		t.Fatalf("with only the author's pass the merge gate fails %v, want task_check:review and independent_pass:work", failing)
	}
	// The write's answer carries no receipt time; the snapshot gives the report the stored one.
	sameReport := func(got *report.Receipt, written report.Receipt) bool {
		if got == nil || got.ReceivedAt == nil || got.ReceivedAt.IsZero() {
			return false
		}
		untimed := *got
		untimed.ReceivedAt = nil
		return reflect.DeepEqual(untimed, written)
	}
	kept := func(w workflowstore.TaskWorkflow) workflowstore.TaskAttempt {
		t.Helper()
		implemented, check := apitest.TaskAttemptIn(t, w, work), apitest.TaskAttemptIn(t, w, own)
		if implemented.TeamIssue != taker.Issue.Key || implemented.LatestLaunch() == nil || implemented.LatestLaunch().Agent != "author" ||
			!sameReport(implemented.Report, authored) || !implemented.PassStands {
			t.Fatalf("the adopted attempt does not keep its outside author's report at %s: %+v", head, implemented)
		}
		if !sameReport(check.Report, attested) || !check.PassStands ||
			!slices.Equal(check.Inputs, []workflowstore.AttemptInput{{Attempt: work, Attests: true}}) || len(check.Independent) != 0 {
			t.Fatalf("the author's own pass is not kept as a non-independent attestation of %s: %+v", work, check)
		}
		return implemented
	}
	implemented := kept(source.Workflow(t))
	review := source.Take(t, "review", source.Team)
	reviewer := source.Worker(t, "session-independent-reviewer")
	source.ReportReview(t, review, source.ConfirmAt(t, review, reviewer, head), reviewer, "pass")
	if failing := merge(); len(failing) != 0 {
		t.Fatalf("with an independent pass at %s the merge gate still fails %v", head, failing)
	}
	after := source.Workflow(t)
	kept(after)
	if independent := apitest.TaskAttemptIn(t, after, review); !independent.PassStands ||
		!slices.Equal(independent.Inputs, []workflowstore.AttemptInput{{Attempt: work, Attests: true}}) ||
		!slices.Equal(independent.Independent, []string{implemented.TaskKey}) {
		t.Fatalf("the other agent's pass is not independent evidence for %s: %+v", implemented.TaskKey, independent)
	}
}

func TestTaskConfirmationRefusesReadinessLostAfterTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}},
		map[string]any{"id": "rejection", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	binding := rig.Confirm(t, work, team, worker)
	apitest.WantStatus(t, "a producer makes the review ready", rig.Submit(t, work, binding, worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	review := rig.Take(t, "review", team)
	rejection := rig.Take(t, "rejection", team)
	rejector := rig.Worker(t, "session-reject-retained-work")
	rejectionBinding := uuid.NewString()
	rejectionLaunch := "/runs/" + rejection + "/launches/1" + apitest.DurableReportBind
	rejectionProof := map[string]any{"team_run": team, "session": rejector.Token, "binding_id": rejectionBinding,
		"readiness_revision": rig.LaunchRevision(t, rejection)}
	type release struct {
		ID string `json:"release_id"`
	}
	closed := apitest.DecodeBody[release](t, apitest.WantStatus(t, "close the producer without releasing the review's custody", rig.Call(t, http.MethodPost,
		"/tasks/work/release/close", rig.Daemon, map[string]string{"team_run": team, "attempt": work}), http.StatusOK))
	rig.RequireLaunchReady(t, review, true)
	apitest.WantStatus(t, "release the selected producer after proving its exact launch ended", rig.Call(t, http.MethodPost,
		"/tasks/work/release/open", rig.Daemon, map[string]any{
			"team_run": team, "release_id": closed.ID, "ended": []map[string]any{{"attempt": work, "number": 1, "binding_id": binding}},
		}), http.StatusOK)
	rig.RequireLaunchReady(t, review, true)
	revision := rig.LaunchRevision(t, review)
	apitest.WantStatus(t, "a confirmation saved before the producer release is stale",
		rig.Call(t, http.MethodPut, rejectionLaunch, rig.Daemon, rejectionProof), http.StatusConflict)
	rejectionProof["readiness_revision"] = rig.LaunchRevision(t, rejection)
	apitest.WantStatus(t, "the current confirmation can check the retained producer result",
		rig.Call(t, http.MethodPut, rejectionLaunch, rig.Daemon, rejectionProof), http.StatusOK)
	rejected := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reject the original unmerged result after its custody was released",
		rig.Submit(t, rejection, rejectionBinding, rejector,
			report.Facts{Summary: "Rework the original result", Commit: apitest.TaskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK))
	if rejected.Status != report.Accepted || rejected.Verdict != "fail" || !rejected.ForLaunch(rig.Issue.Key, rejection, 1, rejector.Token) {
		t.Fatalf("expected the verified rejection on its exact launch, got %+v", rejected)
	}
	rig.RequireLaunchReady(t, review, false)
	newRevision := rig.LaunchRevision(t, review)
	if newRevision <= revision {
		t.Fatalf("review readiness revision = %d, want greater than %d", newRevision, revision)
	}
	for _, revision := range []int64{revision, newRevision} {
		apitest.WantStatus(t, "refuse launch after the original producer's evidence was rejected", rig.Call(t, http.MethodPut,
			"/runs/"+review+"/launches/1", rig.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": revision,
			}), http.StatusConflict)
	}
}

func TestTaskTakeOnAnotherIssueCommitsWhileOneIssueWaits(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	other := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the second issue in the same project",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Another task workflow", "force": true}, "alice"), http.StatusCreated))
	b := testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Daemon: rig.Daemon, Issue: apitest.TourIssue{Key: other.Key}}
	for _, row := range []testserver.TaskWorkflowRig{rig, b} {
		row.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	}
	team := uuid.NewString()
	aRevision, bRevision := rig.Revision(t, "work"), b.Revision(t, "work")
	aRequest := rig.RequestFor(t, http.MethodPost, "/tasks/work/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), aRevision))
	aSecond := rig.RequestFor(t, http.MethodPost, "/tasks/work/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), aRevision))
	bRequest := b.RequestFor(t, http.MethodPost, "/tasks/work/take", b.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), bRevision))
	held, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(t.Context())
	var pid int
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from workflow_task_slots where issue_key = $1 for update`,
		rig.Issue.Key).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := issuekit.LockDeploymentIssueDependenciesForTest(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	waiters := func(backend int) int {
		var count int
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))
		`, backend).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	aAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { aAnswer <- rig.Serve(aRequest) }()
	aPID := testwait.UntilBeforeAnswer(t, "the first take to hold the issue lock and wait for its own task row", "the first take", aAnswer, func() (int, bool) {
		var writer int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(min(pid), 0)
			from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, pid).Scan(&writer); err != nil {
			t.Fatal(err)
		}
		return writer, writer != 0
	})
	aSecondAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { aSecondAnswer <- rig.Serve(aSecond) }()
	testwait.UntilBeforeAnswer(t, "the second take to wait behind the first issue writer", "the second take", aSecondAnswer, func() (int, bool) {
		waiting := waiters(aPID)
		return waiting, waiting > 0
	})
	bAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { bAnswer <- b.Serve(bRequest) }()
	select {
	case response := <-bAnswer:
		apitest.WantStatus(t, "the second issue's take while the first is locked", response, http.StatusOK)
	case <-time.After(3 * time.Second):
		t.Fatal("the second issue could not take while the first issue and the dependency lock were held")
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "the first take commits after its issue can proceed", testwait.Receive(t, "first take", aAnswer), http.StatusOK)
	apitest.WantStatus(t, "the second take of the first issue sees that commit", testwait.Receive(t, "second take", aSecondAnswer), http.StatusConflict)
	if b.Snapshot(t).Tasks[0].TeamRun != team || rig.Snapshot(t).Tasks[0].TeamRun != team {
		t.Fatal("the successful independent takes are not visible in both issue snapshots")
	}
}

func TestTaskLaunchPinsDefaultBranchHead(t *testing.T) {
	for _, tc := range []struct {
		name, workspace string
		sealed          bool
	}{
		{name: "worktree", workspace: "worktree"},
		{name: "pod", workspace: "pod"},
		{name: "worktree, each launch after a number that Dispatch never got", workspace: "worktree", sealed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := tc.workspace
			rig := testserver.NewTaskWorkflowRig(t)
			repo := rig.ArchitectureRepo(t)
			rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
			})
			owner := store.IssueOwner(rig.Issue.Key)
			held, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), held, owner); err != nil {
				t.Fatal(err)
			}
			if free, err := apitest.IssueOwnerIsFree(t.Context(), rig.Database, rig.Issue.Key); err != nil || free {
				t.Fatalf("checkout lock probe with issue locked = %v, %v, want a refused lock", free, err)
			}
			if err := held.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var headReads atomic.Int32
			setHead := func(head string) {
				rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, r *http.Request) {
					if free, err := apitest.IssueOwnerIsFree(r.Context(), rig.Database, rig.Issue.Key); err != nil || !free {
						t.Errorf("checkout lock probe inside GitHub read = %v, %v, want the issue lock available", free, err)
						http.Error(w, "issue already locked", http.StatusInternalServerError)
						return
					}
					headReads.Add(1)
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, head)
				})
			}
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			const task = "work"
			rig.SetPlan(t, map[string]any{"id": task, "role": "implementer", "workspace": workspace})
			setHead(apitest.TaskWorkflowHead)
			before := headReads.Load()
			team := uuid.NewString()
			attempt := rig.Take(t, task, team)
			revision := rig.LaunchRevision(t, attempt)
			number := 0
			nextLaunch := func() string {
				t.Helper()
				number++
				launch := fmt.Sprintf("/runs/%s/launches/%d", attempt, number)
				if tc.sealed {
					apitest.WantStatus(t, "seal a launch that Dispatch never got",
						rig.Call(t, http.MethodDelete, launch+"?downgrade=true", rig.Daemon, nil), http.StatusOK)
					number++
					launch = fmt.Sprintf("/runs/%s/launches/%d", attempt, number)
				}
				return launch
			}
			path := nextLaunch()
			body := report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: revision}
			want := report.Placement{Workspace: workspace, PlaceKey: rig.Issue.Key + "/default/" + task, Repository: repo, Revision: apitest.TaskWorkflowHead}
			requirePlacement := func(answer *httptest.ResponseRecorder) {
				t.Helper()
				confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the task checkout", answer, http.StatusOK))
				if confirmation.Placement == nil || *confirmation.Placement != want {
					t.Fatalf("placement = %+v, want %+v", confirmation.Placement, want)
				}
			}
			requirePlacement(rig.Call(t, http.MethodPut, path, rig.Daemon, body))
			const next = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			setHead(next)
			requirePlacement(rig.Call(t, http.MethodPut, path, rig.Daemon, body))
			if reads := headReads.Load() - before; reads != 1 {
				t.Fatalf("read the moving default head %d times, want exactly one read", reads)
			}
			retire := rig.RequestFor(t, http.MethodDelete, path+"?result=checkout_mismatch", rig.Daemon, nil)
			retire.Header.Set("X-Dispatch-Task-Binding", body.BindingID)
			apitest.WantStatus(t, "end the exact checkout that failed", rig.Serve(retire), http.StatusOK)
			body.BindingID = uuid.NewString()
			body.ReadinessRevision = rig.LaunchRevision(t, attempt)
			want.Revision = next
			requirePlacement(rig.Call(t, http.MethodPut, nextLaunch(), rig.Daemon, body))
			if reads := headReads.Load() - before; reads != 2 {
				t.Fatalf("read the default head %d times across two launch numbers, want 2", reads)
			}
			for _, record := range rig.Snapshot(t).Attempts {
				if record.ID == attempt {
					if len(record.Launches) != 2 || record.Launches[0].ReadinessRevision != revision ||
						record.Launches[1].ReadinessRevision != body.ReadinessRevision {
						t.Fatalf("recorded launches = %+v, want the readiness revision %d compared at confirmation", record.Launches, revision)
					}
					return
				}
			}
			t.Fatalf("no recorded launch for attempt %s", attempt)
		})
	}
}

func TestTaskLaunchAfterIssueRepositoryCorrection(t *testing.T) {
	t.Parallel()
	const (
		task   = "work"
		before = "acme/widgets"
		after  = "acme/gadgets"
	)
	for _, tc := range []struct {
		name, repository, correction, version, workspace string
		ended, finished, restarts, unplaced              bool
	}{
		{name: "ended", correction: after, version: "v1", ended: true, restarts: true},
		{name: "running", correction: after, version: "v2", restarts: true},
		{name: "inherited worktree", correction: after, version: "v2", restarts: true, workspace: "worktree"},
		{name: "inherited pod", correction: after, version: "v2", restarts: true, workspace: "pod"},
		{name: "before first confirmation", correction: after, version: "v2", restarts: true, unplaced: true},
		{name: "explicit repository", repository: before, correction: after, version: "v2"},
		{name: "finished", correction: after, version: "v2", finished: true},
		{name: "same repository", correction: "ACME/Widgets", version: "v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(before)
			rig.ServeRepositoryRead(after)
			correct := func(repository string) {
				t.Helper()
				apitest.WantStatus(t, "edit the issue repository", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
					"/api/"+tc.version+"/issues/"+rig.Issue.Key, map[string]any{"repo": repository}, "alice"), http.StatusOK)
			}
			correct(before)
			definition := map[string]any{"id": task, "role": "implementer"}
			if tc.repository != "" {
				definition["repository"] = tc.repository
			}
			if tc.workspace != "" {
				definition["workspace"] = tc.workspace
				for _, repository := range []string{before, after} {
					rig.Github.Answer(http.MethodGet, "/repos/"+repository+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
						_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, apitest.TaskWorkflowHead)
					})
				}
			}
			rig.SetPlan(t, definition)
			team := uuid.NewString()
			attempt := rig.Take(t, task, team)
			worker := rig.Worker(t, "session-before-repository-correction")
			var binding string
			if !tc.unplaced {
				binding = rig.Confirm(t, attempt, team, worker)
			}
			facts := report.Facts{Summary: "Work on widgets", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			read := func() report.TaskWorkflow { return readRepositoryCorrectionWorkflow(t, rig) }
			oldPath := "/runs/" + attempt + "/launches/1"
			if tc.ended {
				apitest.WantStatus(t, "end the launch", rig.Call(t, http.MethodDelete, oldPath, rig.Daemon, nil), http.StatusOK)
			}
			if tc.finished {
				apitest.WantStatus(t, "finish the task", rig.Submit(t, attempt, binding, worker, facts), http.StatusOK)
				if state := read(); len(state.Attempts) != 1 || !state.Attempts[0].PassStands {
					t.Fatalf("the finished task's result did not count before the correction: %+v", state.Attempts)
				}
			}
			original := read().Tasks[0]
			correct(tc.correction)
			state := read()
			if len(state.Tasks) != 1 {
				t.Fatalf("task slots = %+v, want the work slot", state.Tasks)
			}
			selected := state.Tasks[0]
			if !tc.restarts {
				if !reflect.DeepEqual(selected, original) || len(state.Attempts) != 1 || state.Attempts[0].Launches[0].Retired {
					t.Fatalf("unaffected attempt changed: %+v, %+v", selected, state.Attempts)
				}
				if tc.finished && !state.Attempts[0].PassStands {
					t.Fatalf("the finished task's result ceased to count: %+v", state.Attempts[0])
				}
				return
			}
			if !tc.ended && !tc.unplaced {
				apitest.RequireRefused(t, rig.Submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}
			if selected.Attempt == attempt {
				answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2"+apitest.DurableReportBind, rig.Daemon,
					report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: selected.ReadinessRevision, Repository: after})
				t.Fatalf("correction retained attempt %s; next launch answered %d %s", attempt, answer.Code, answer.Body)
			}
			if selected.Attempt == "" || selected.TeamRun != team || !selected.LaunchReady {
				t.Fatalf("corrected task = %+v, want the next attempt ready with the same team", selected)
			}
			tryLaunch := func(slot report.TaskSlot, repo string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPut, "/runs/"+slot.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
					report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: slot.ReadinessRevision, Repository: repo})
			}
			requireLaunch := func(slot report.TaskSlot, repo string) {
				t.Helper()
				confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t,
					"launch attempt in corrected repository", tryLaunch(slot, repo), http.StatusOK))
				if confirmation.Placement == nil || confirmation.Placement.Repository != repo {
					t.Fatalf("new placement = %+v, want %s", confirmation.Placement, repo)
				}
			}
			apitest.RequireRefused(t, tryLaunch(original, before), http.StatusConflict, "RUN_REPORT_CONFLICT")
			apitest.RequireRefused(t, tryLaunch(selected, before), http.StatusConflict, "RUN_REPORT_CONFLICT")
			requireLaunch(selected, after)
			if !slices.ContainsFunc(state.Attempts, func(saved report.TaskAttempt) bool {
				launch := saved.LatestLaunch()
				return saved.ID == attempt && !saved.Current && (tc.unplaced && launch == nil ||
					launch != nil && launch.Retired && launch.Placement != nil && launch.Placement.Repository == before)
			}) {
				t.Fatalf("historical attempt with its original placement was not retained: %+v", state.Attempts)
			}
			correct(before)
			again := read()
			if len(again.Attempts) != 3 || len(again.Tasks) != 1 || again.Tasks[0].Attempt == attempt ||
				again.Tasks[0].Attempt == selected.Attempt || !again.Tasks[0].LaunchReady {
				t.Fatalf("the second correction did not select a third attempt: %+v", again)
			}
			apitest.RequireRefused(t, tryLaunch(again.Tasks[0], after), http.StatusConflict, "RUN_REPORT_CONFLICT")
			requireLaunch(again.Tasks[0], before)
		})
	}
}

func TestReviewerLaunchAfterIssueRepositoryCorrection(t *testing.T) {
	t.Parallel()
	const before, after = "acme/widgets", "acme/gadgets"
	const head = apitest.TaskWorkflowHead
	for _, tc := range []struct {
		name      string
		pull      int
		want      string
		wrongLive bool
		outside   bool
	}{
		{name: "no pull", want: after},
		{name: "verified attested pull", pull: apitest.SettlementPull, want: before},
		{name: "different live pull identity", pull: apitest.SettlementPull, want: before, wrongLive: true},
		{name: "outside holder resumes verified pull", pull: apitest.SettlementPull, want: before, outside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			f.ServeRepositoryRead(after)
			workTask := map[string]any{"id": "work", "role": "implementer", "merges": true}
			if tc.pull != 0 {
				workTask["pull_request"] = tc.pull
				apitest.SeedExec(t, f.Database, "confirm the issue owns the reported pull", `
					update pull_request_heads set attribution_complete = true
					where repo = $1 and number = $2 and issue_key = $3`, before, tc.pull, f.Issue.Key)
			}
			f.SetPlan(t, workTask, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work := f.Take(t, "work", f.Team)
			implementer := f.Worker(t, "session-corrected-review-producer")
			facts := report.Facts{Summary: "Work ready", Commit: head, Body: "{}"}
			var binding string
			if tc.pull != 0 {
				binding = f.ConfirmAt(t, work, implementer, head)
				facts.PullRequest = &report.ResultPullRequest{Repository: before, Number: tc.pull}
			} else {
				binding = f.ConfirmRevision(t, work, implementer, head)
			}
			receipt := f.ReportFor(t, work, binding, implementer, facts)
			if (receipt.PullRequest == nil) != (tc.pull == 0) {
				t.Fatalf("producer report pull = %+v, want pull number %d", receipt.PullRequest, tc.pull)
			}

			repositoryID, pullID := apitest.TestPullIDs(before, tc.pull)
			if tc.pull != 0 {
				apitest.WriteHead(t, f.Database, after, tc.pull, head, "open", f.Issue.Key)
				livePullID := pullID
				if tc.wrongLive {
					livePullID++
				}
				f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", before, tc.pull), func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
						livePullID, tc.pull, repositoryID, before, head, repositoryID, before)
				})
			}
			var original string
			team, daemon := f.Team, f.Daemon
			reviewer := f.Worker(t, "session-corrected-reviewer")
			number := "1"
			if tc.outside {
				taker, run := testserver.ActiveTaskTeam(t, f.RouteTour)
				team, daemon = run, taker.Daemon
				reviewer = taker.Worker(t, "session-corrected-outside-reviewer")
				slot := apitest.TaskSlotIn(t, f.Workflow(t), "review")
				request := apitest.OutsideTaskTakeBody(taker.Issue.Key, run, slot.ReadinessRevision, before, "reviewer")
				original = apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the review in its original repository",
					f.Call(t, http.MethodPost, "/tasks/review/take", daemon, request), http.StatusOK)).Attempt
				first := "/runs/" + original + "/launches/1"
				binding := uuid.NewString()
				initial := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the original outside review",
					f.Call(t, http.MethodPut, first+apitest.DurableReportBind, daemon, report.Binding{BindingID: binding,
						TeamRun: run, Session: reviewer.Token, ReadinessRevision: f.LaunchRevision(t, original),
						Repository: before, Revision: head}), http.StatusOK))
				if p := initial.Placement; p == nil || p.Repository != before || p.PullRequest != tc.pull ||
					p.RepositoryID != repositoryID || p.PullID != pullID {
					t.Fatalf("first review did not bind the verified pull: %+v", p)
				}
				apitest.WantStatus(t, "correct the issue repository during the outside review",
					f.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"repo": after}), http.StatusOK)
				replay := f.Call(t, http.MethodPost, "/tasks/review/take", daemon, request)
				if grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "recover the original pull-bound grant",
					replay, http.StatusOK)); grant.Attempt != original || grant.TeamRun != run {
					t.Fatalf("correction changed the pull-bound grant: %+v", grant)
				}
				apitest.WantStatus(t, "record the original review's exact scope end", f.Call(t, http.MethodPut,
					first+"/execution", daemon, stoppedOutsideExecution(run, binding, reviewer.Token, time.Now())), http.StatusOK)
				apitest.WantStatus(t, "retire the ended review launch", f.Call(t, http.MethodDelete, first, daemon, nil), http.StatusOK)
				number = "2"
			} else {
				original = f.Take(t, "review", team)
			}
			originalRevision := f.LaunchRevision(t, original)
			if !tc.outside {
				apitest.WantStatus(t, "correct the issue repository before confirming the reviewer",
					f.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"repo": after}), http.StatusOK)
			}
			selected := apitest.TaskSlotIn(t, f.Workflow(t), "review")
			if selected.Attempt == "" || selected.TeamRun != team || !selected.LaunchReady ||
				tc.outside && selected.Attempt != original ||
				!tc.outside && (selected.Attempt == original || selected.ReadinessRevision <= originalRevision) {
				t.Fatalf("review after repository correction has the wrong grant or readiness: %+v", selected)
			}
			if producer := apitest.TaskAttemptIn(t, f.Workflow(t), work); producer.Report == nil ||
				producer.Report.ID != receipt.ID || !producer.PassStands {
				t.Fatalf("correction changed the reviewer's standing producer report: %+v", producer)
			}
			launchCount := len(apitest.TaskAttemptIn(t, f.Workflow(t), selected.Attempt).Launches)
			launch := func(repo string, pull int) *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, "/runs/"+selected.Attempt+"/launches/"+number+apitest.DurableReportBind, daemon, report.Binding{
					BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: selected.ReadinessRevision, Session: reviewer.Token,
					Repository: repo, Revision: head, PullRequest: pull,
				})
			}
			if tc.pull == 0 {
				apitest.RequireRefused(t, launch(before, 0), http.StatusConflict, "RUN_REPORT_CONFLICT")
			} else {
				apitest.RequireRefused(t, launch(after, tc.pull), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}
			if tc.wrongLive {
				apitest.RequireRefused(t, launch(after, 0), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}
			if a := apitest.TaskAttemptIn(t, f.Workflow(t), selected.Attempt); len(a.Launches) != launchCount {
				t.Fatalf("refused confirmation changed the persisted launches: %+v", a.Launches)
			}
			if tc.wrongLive {
				return
			}
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t,
				"confirm the replacement reviewer from the daemon's inherited repository hint", launch(after, 0), http.StatusOK))
			if p := confirmation.Placement; p == nil || p.Repository != tc.want || p.Revision != head || p.PullRequest != tc.pull ||
				tc.pull != 0 && (p.RepositoryID != repositoryID || p.PullID != pullID) {
				t.Fatalf("replacement reviewer placement = %+v, want %s at %s with pull %d", p, tc.want, head, tc.pull)
			}
		})
	}
}

func TestRepositoryCorrectionKeepsTheOriginalPullBindingAndReport(t *testing.T) {
	t.Parallel()
	const (
		task   = "check"
		before = "acme/widgets"
		after  = "acme/gadgets"
		branch = "legion/original"
		pull   = 73
	)
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeTaskPullIdentity(before, pull)
	correct := func(repository string) {
		t.Helper()
		apitest.WantStatus(t, "set the issue repository", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"repo": repository}), http.StatusOK)
	}
	correct(before)
	rig.SetPlan(t, map[string]any{"id": task, "role": "tester"})
	repositoryID, pullID := apitest.TestPullIDs(before, pull)
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: before, Number: pull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: branch, BaseRef: "main",
		State: "open", IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "title",
		VerifiedHeadRepository: before, EventAt: &now, CheckedAt: &now,
	})); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, rig.Database, "keep the observed branch of the task's pull request", `
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
		select $1, $2, issue_key, task_key, $4, $5, $6
		from workflow_task_slots where issue_key = $3 and task_id = $7`, before, pull, rig.Issue.Key, branch, repositoryID, pullID, task)
	team := uuid.NewString()
	attempt := rig.Take(t, task, team)
	worker := rig.Worker(t, "session-old-check")
	binding := uuid.NewString()
	apitest.WantStatus(t, "place the original tester on its pull request",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, report.Binding{
			BindingID: binding, TeamRun: team, ReadinessRevision: rig.LaunchRevision(t, attempt), Session: worker.Token, AgentKey: task,
			Repository: before, PullRequest: pull,
		}), http.StatusOK)
	apitest.WantStatus(t, "record the tester's work before its checks settle", rig.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "Tested the original pull", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"}), http.StatusOK)
	original := readRepositoryCorrectionWorkflow(t, rig)
	if len(original.Attempts) != 1 || original.Attempts[0].Report == nil || original.Attempts[0].PassStands ||
		len(original.PullRequests) != 1 || original.PullRequests[0].OriginalBranch != branch {
		t.Fatalf("want one unfinished reported attempt on the original branch, got %+v", original)
	}
	correct(after)
	revised := readRepositoryCorrectionWorkflow(t, rig)
	history := slices.IndexFunc(revised.Attempts, func(a report.TaskAttempt) bool { return a.ID == attempt })
	if len(revised.Attempts) != 2 || history < 0 || revised.Attempts[history].Current {
		t.Fatalf("the original attempt did not become history: %+v", revised.Attempts)
	}
	saved := revised.Attempts[history]
	if !reflect.DeepEqual(saved.Report, original.Attempts[0].Report) ||
		!reflect.DeepEqual(saved.LatestLaunch().Placement, original.Attempts[0].LatestLaunch().Placement) ||
		saved.LatestLaunch().Placement.PullRequest != pull || !reflect.DeepEqual(revised.PullRequests, original.PullRequests) {
		t.Fatalf("the correction changed the old report, checkout, or pull request: %+v, %+v", saved, revised.PullRequests)
	}
	if revised.Tasks[0].Attempt == attempt || revised.Attempts[1-history].Report != nil || !revised.Tasks[0].LaunchReady {
		t.Fatalf("the new attempt reused the old result: %+v", revised)
	}
}

func TestRepositoryCorrectionKeepsDependentsWaitingForTheReplacementResult(t *testing.T) {
	t.Parallel()
	const before, after = "acme/widgets", "acme/gadgets"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(before)
	rig.ServeRepositoryRead(after)
	correct := func(repo string) {
		t.Helper()
		apitest.WantStatus(t, "edit the repository", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"repo": repo}), http.StatusOK)
	}
	correct(before)
	rig.SetPlan(t, map[string]any{"id": "check", "role": "tester", "merges": false},
		map[string]any{"id": "dependent", "role": "implementer", "repository": after, "needs": []string{"check"}})
	team := uuid.NewString()
	oldCheck := rig.Take(t, "check", team)
	worker := rig.Worker(t, "session-checked-before-correction")
	verification := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Test the issue's repository."))
	pass := func(attempt, repo string, serial int) {
		t.Helper()
		seedStandaloneTesterCheck(t, rig, verification.ID, repo, apitest.TaskWorkflowHead, int64(serial), "yes", "")
		apitest.SeedExec(t, rig.Database, "record the published verification serial", `
			insert into check_state_serials (issue_key, serial, verification_serial) values ($1, $2, $2)
			on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial`,
			rig.Issue.Key, serial)
		binding := uuid.NewString()
		apitest.WantStatus(t, "bind the tester to the check's head",
			rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, report.Binding{
				BindingID: binding, TeamRun: team, ReadinessRevision: rig.LaunchRevision(t, attempt),
				Session: worker.Token, AgentKey: "check", Repository: repo, Revision: apitest.TaskWorkflowHead,
			}), http.StatusOK)
		apitest.WantStatus(t, "report the tested head", rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Passed the test", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"}), http.StatusOK)
		if !slices.ContainsFunc(readRepositoryCorrectionWorkflow(t, rig).Attempts, func(a report.TaskAttempt) bool {
			return a.ID == attempt && a.PassStands
		}) {
			t.Fatalf("the published check did not pass for attempt %s", attempt)
		}
	}
	pass(oldCheck, before, 1)
	dependent := rig.Take(t, "dependent", team)
	rig.RequireLaunchReady(t, dependent, true)
	apitest.SeedExec(t, rig.Database, "make the old check wait for new evidence", `
		delete from check_state_sets where issue_key = $1 and repo = $2`, rig.Issue.Key, before)
	correct(after)
	revised := readRepositoryCorrectionWorkflow(t, rig)
	var check, held report.TaskSlot
	for _, slot := range revised.Tasks {
		switch slot.ID {
		case "check":
			check = slot
		case "dependent":
			held = slot
		}
	}
	if check.Attempt == "" || check.Attempt == oldCheck || held.Attempt != dependent || held.Ready || held.LaunchReady {
		t.Fatalf("after correction the check must start again and the original dependent must wait: %+v, %+v", check, held)
	}
	pass(check.Attempt, after, 2)
	next := rig.Take(t, "dependent", team)
	for _, a := range readRepositoryCorrectionWorkflow(t, rig).Attempts {
		if a.ID == next && next != dependent && len(a.Inputs) == 1 && a.Inputs[0].Attempt == check.Attempt {
			return
		}
	}
	t.Fatalf("dependent attempt %s did not take the replacement result from %s", next, check.Attempt)
}

func readRepositoryCorrectionWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) report.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, "read the task workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
}

func TestImportedWorktreeLaunchRetainsRecordedPlacementAfterCheckoutMismatch(t *testing.T) {
	t.Parallel()
	for role, kind := range map[string]string{"implementer": "implementation", "reviewer": "review"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			checkImportedWorktreeLaunch(t, role, kind)
		})
	}
}

func checkImportedWorktreeLaunch(t *testing.T, role, kind string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const task = "recorded"
	const repo = "acme/widgets"
	const recordedRevision = "6749ffc2081ba103bfa5cf93058809e3e13fa9f7"
	const movedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	want := report.Placement{Workspace: "worktree", PlaceKey: "legion/" + rig.Issue.Key + "." + task,
		Repository: repo, Revision: recordedRevision}
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	var headReads atomic.Int32
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		headReads.Add(1)
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, movedHead)
	})
	importID, planID, attempt, team := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	legacyWorker := rig.Worker(t, "session-legacy-recorded")
	importBody := map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 2, "tasks": []map[string]any{{
			"id": task, "role": role, "type": kind, "workspace": "worktree", "merges": false,
		}}},
		"attempts": []map[string]any{{
			"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": task, "legacy_place": 1,
			"launches": []map[string]any{{"number": 1, "session": legacyWorker.Token, "agent_key": "legacy-implementer",
				"retired": true, "binding_id": uuid.NewString(), "placement": want}},
		}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, importBody), importID, planID, 1)
	run := "/runs/" + attempt + "/launches/"
	requirePlacement := func(number string, body report.Binding) {
		t.Helper()
		got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm launch "+number,
			rig.Call(t, http.MethodPut, run+number+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK))
		if got.Placement == nil || *got.Placement != want {
			t.Fatalf("launch %s placement = %+v, want recorded worktree %+v", number, got.Placement, want)
		}
	}
	newBinding := func() report.Binding {
		return report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	}
	first := newBinding()
	first.Session = rig.Worker(t, "session-first-replacement").Token
	requirePlacement("2", first)
	apitest.WantStatus(t, "retire the ended replacement",
		rig.Call(t, http.MethodDelete, run+"2", rig.Daemon, nil), http.StatusOK)

	obstructed := newBinding()
	requirePlacement("3", obstructed)
	retire := rig.RequestFor(t, http.MethodDelete, run+"3?result="+report.CheckoutMismatch, rig.Daemon, nil)
	retire.Header.Set("X-Dispatch-Task-Binding", obstructed.BindingID)
	got := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "retire the unstarted checkout", rig.Serve(retire), http.StatusOK))
	if got.Result != report.CheckoutMismatch || got.Receipt != nil {
		t.Fatalf("retired checkout = %+v, want checkout_mismatch without a report", got)
	}

	retry := newBinding()
	requirePlacement("4", retry)
	if reads := headReads.Load(); reads != 0 {
		t.Fatalf("read the moved default head %d times while opening the recorded worktree", reads)
	}
	retry.Revision = movedHead
	apitest.WantStatus(t, "refuse changing the recorded revision",
		rig.Call(t, http.MethodPut, run+"4"+apitest.DurableReportBind, rig.Daemon, retry), http.StatusConflict)
}

func TestContinuedWorktreeLaunchRetainsRecordedPlacementAfterCheckoutMismatch(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	const movedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	issue := rig.Issue.Key
	want := report.Placement{Workspace: "worktree", PlaceKey: "legion/" + issue + ".default",
		Repository: repo, Revision: apitest.TaskWorkflowHead}
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, movedHead)
	})
	importID, planID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team, "attempts": []any{},
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{{
			"id": "default", "role": "implementer", "type": "implementation", "workspace": "worktree", "merges": false,
		}}},
	}), importID, planID, 1)
	namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))
	run := uuid.NewSHA1(namespace, []byte(issue+"/1/default/step/2/1"))
	step := apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)))
	rig.WriteStep(t, rig.Issue, run.String(), step)
	commits := testserver.StepWriteOf(rig.Issue, run.String(), map[string]any{"start_commit": want.Revision})
	apitest.WantStatus(t, "record the legacy checkout", rig.Send(t,
		rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}), commits, ""), http.StatusOK)
	worker := rig.Worker(t, "session-continued-worker")
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, map[string]any{
		"import_id": importID, "plan_id": planID, "generation": 1, "start": 1,
		"attempt": map[string]any{"id": run.String(), "task": "default", "team_run": team, "current": true,
			"role": "implementer", "type": "implementation", "legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart,
			"launches": []map[string]any{{"number": 1, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
				"agent_key": step["agent"], "session": worker.Token, "placement": want}}},
	}), importID, planID, 1)
	path := "/runs/" + run.String() + "/launches/"
	apitest.WantStatus(t, "retire the continued worker", rig.Call(t, http.MethodDelete, path+"1", rig.Daemon, nil), http.StatusOK)
	body := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, run.String())}
	apitest.WantStatus(t, "confirm the unstarted checkout",
		rig.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK)
	retire := rig.RequestFor(t, http.MethodDelete, path+"2?result="+report.CheckoutMismatch, rig.Daemon, nil)
	retire.Header.Set("X-Dispatch-Task-Binding", body.BindingID)
	apitest.WantStatus(t, "retire the unstarted checkout", rig.Serve(retire), http.StatusOK)

	body.BindingID, body.ReadinessRevision = uuid.NewString(), rig.LaunchRevision(t, run.String())
	got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm launch after checkout mismatch",
		rig.Call(t, http.MethodPut, path+"3"+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK))
	if got.Placement == nil || *got.Placement != want {
		t.Fatalf("launch 3 placement = %+v, want continued worktree %+v", got.Placement, want)
	}
}

func TestRevisionlessImportedTaskCheckoutRetirement(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"import", "import_no_pull_request", "continuation", "native"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const task, repo = "default", "acme/widgets"
			pull := 41
			if source == "import_no_pull_request" {
				pull = 0
			}
			issue := rig.Issue.Key
			want := report.Placement{Workspace: "worktree", PlaceKey: "legion/" + issue + "." + task,
				Repository: repo, PullRequest: pull}
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			definition := map[string]any{"id": task, "role": "implementer", "type": "implementation", "workspace": "worktree", "merges": false}
			team := uuid.NewString()
			var attempt string
			if source == "native" {
				rig.SetPlan(t, definition)
				attempt = rig.Take(t, task, team)
			} else {
				importID, planID := uuid.NewString(), uuid.NewString()
				run := uuid.New()
				legacyPlace := 1
				if source == "continuation" {
					legacyPlace = 2
					ns := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))
					run = uuid.NewSHA1(ns, []byte(issue+"/1/default/step/2/1"))
				}
				attempt = run.String()
				worker := rig.Worker(t, "session-revisionless-legacy")
				legacy := map[string]any{"number": 1, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
					"agent_key": "legacy-implementer", "session": worker.Token, "placement": want}
				imported := map[string]any{"id": attempt, "task": task, "team_run": team, "current": true,
					"legacy_task": task, "legacy_place": legacyPlace, "launches": []map[string]any{legacy}}
				var attempts []map[string]any
				if source != "continuation" {
					legacy["retired"] = true
					attempts = append(attempts, imported)
				} else {
					attempts = []map[string]any{}
				}
				apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
					"import_id": importID, "team_run": team, "attempts": attempts,
					"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{definition}},
				}), importID, planID, 1)
				if source == "continuation" {
					step := apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)))
					rig.WriteStep(t, rig.Issue, attempt, step)
					legacy["agent_key"] = step["agent"]
					imported["role"], imported["type"], imported["started_at"] = "implementer", "implementation", apitest.StepStart
					apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, map[string]any{
						"import_id": importID, "plan_id": planID, "generation": 1, "start": 1, "attempt": imported,
					}), importID, planID, 1)
					apitest.WantStatus(t, "retire the continued worker", rig.Call(t, http.MethodDelete,
						"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)
				}
			}
			number := 2
			if source == "native" {
				number = 1
			}
			path := "/runs/" + attempt + "/launches/"
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt)}
			if source == "native" {
				binding.Repository, binding.Revision = repo, apitest.TaskWorkflowHead
			}
			confirm := func(n int, body report.Binding) report.Confirmation {
				t.Helper()
				return apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the exact task launch",
					rig.Call(t, http.MethodPut, path+strconv.Itoa(n)+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK))
			}
			retire := func(id string) *httptest.ResponseRecorder {
				t.Helper()
				request := rig.RequestFor(t, http.MethodDelete, path+strconv.Itoa(number)+"?result="+report.CheckoutMismatch, rig.Daemon, nil)
				request.Header.Set("X-Dispatch-Task-Binding", id)
				return rig.Serve(request)
			}
			setPlacement := func(p report.Placement) {
				t.Helper()
				apitest.SeedExec(t, rig.Database, "set the launch placement", `
					update workflow_run_launches set placement=$4::jsonb where issue_key=$1 and run_id=$2::uuid and launch=$3`,
					issue, attempt, number, p)
			}
			got := confirm(number, binding)
			if source == "native" {
				if got.Placement == nil || got.Placement.Revision != apitest.TaskWorkflowHead {
					t.Fatalf("native control did not confirm a worktree: %+v", got)
				}
				setPlacement(want)
				apitest.RequireRefused(t, retire(binding.BindingID), http.StatusConflict, "RUN_REPORT_CONFLICT")
				withoutPull := want
				withoutPull.PullRequest = 0
				setPlacement(withoutPull)
				apitest.RequireRefused(t, retire(binding.BindingID), http.StatusConflict, "RUN_REPORT_CONFLICT")
				return
			}
			if got.Placement == nil || *got.Placement != want {
				t.Fatalf("launch %d confirmed %+v, want its exact revisionless imported worktree %+v", number, got.Placement, want)
			}
			apitest.RequireRefused(t, retire(uuid.NewString()), http.StatusConflict, "RUN_REPORT_CONFLICT")
			if source != "import_no_pull_request" {
				for _, other := range []report.Placement{
					{Workspace: "worktree", PlaceKey: want.PlaceKey + ".another", Repository: repo, PullRequest: pull},
					{Workspace: "worktree", PlaceKey: want.PlaceKey, Repository: repo, PullRequest: pull + 1},
				} {
					setPlacement(other)
					apitest.RequireRefused(t, retire(binding.BindingID), http.StatusConflict, "RUN_REPORT_CONFLICT")
				}
				setPlacement(want)
			}

			for _, stage := range []string{"record the revisionless checkout failure", "replay the exact checkout failure"} {
				ended := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, stage, retire(binding.BindingID), http.StatusOK))
				if ended.Result != report.CheckoutMismatch || ended.Receipt != nil {
					t.Fatalf("%s returned %+v, want checkout_mismatch alone", stage, ended)
				}
			}
			apitest.RequireRefused(t, retire(uuid.NewString()), http.StatusConflict, "RUN_REPORT_CONFLICT")
			binding.BindingID, binding.ReadinessRevision = uuid.NewString(), rig.LaunchRevision(t, attempt)
			binding.Session = rig.Worker(t, "session-revisionless-replacement").Token
			number++
			got = confirm(number, binding)
			if got.Placement == nil || *got.Placement != want {
				t.Fatalf("replacement confirmed %+v, want the same revisionless placement %+v", got.Placement, want)
			}
			apitest.RequireRefused(t, retire(binding.BindingID), http.StatusConflict, "RUN_REPORT_CONFLICT")
		})
	}
}

func TestTaskLaunchRecordsTheResolvedRoleTypeOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	repo := rig.ArchitectureRepo(t)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, apitest.TaskWorkflowHead)
	})
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	const task = "check"
	rig.SetPlan(t, map[string]any{"id": task, "role": "checker", "workspace": "worktree"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{task}})
	team := uuid.NewString()
	attempt := rig.Take(t, task, team)
	path := "/runs/" + attempt + "/launches/1"
	binding := uuid.NewString()
	body := map[string]any{"binding_id": binding, "team_run": team, "readiness_revision": rig.LaunchRevision(t, attempt)}
	requireType := func(want string) {
		t.Helper()
		for _, recorded := range rig.Snapshot(t).Attempts {
			if recorded.ID == attempt {
				if recorded.RoleType != want || recorded.Definition.Type != "" {
					t.Fatalf("attempt %s has role type %q and declared type %q, want observation %q only", attempt, recorded.RoleType, recorded.Definition.Type, want)
				}
				return
			}
		}
		t.Fatalf("no recorded attempt %s", attempt)
	}
	requireType("")
	apitest.WantStatus(t, "confirm placement with an older client's request", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
	requireType("")

	body["role_type"], body["binding_id"] = "testing", uuid.NewString()
	apitest.WantStatus(t, "refuse another binding", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
	requireType("")
	body["binding_id"] = binding
	apitest.WantStatus(t, "record the type on the exact binding", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
	requireType("testing")
	apitest.WantStatus(t, "replay the same type", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)

	delete(body, "role_type")
	apitest.WantStatus(t, "replay with an older client's request", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
	requireType("testing")
	body["role_type"] = "implementation"
	apitest.WantStatus(t, "refuse a different type on the same binding", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
	requireType("testing")

	retire := rig.RequestFor(t, http.MethodDelete, path+"?result=checkout_mismatch", rig.Daemon, nil)
	retire.Header.Set("X-Dispatch-Task-Binding", binding)
	apitest.WantStatus(t, "retire only the original launch", rig.Serve(retire), http.StatusOK)
	body["binding_id"] = uuid.NewString()
	body["readiness_revision"] = rig.LaunchRevision(t, attempt)
	retry := "/runs/" + attempt + "/launches/2"
	apitest.WantStatus(t, "record a different repository role type on the new launch", rig.Call(t, http.MethodPut, retry, rig.Daemon, body), http.StatusOK)
	requireType("implementation")
	for _, recorded := range rig.Snapshot(t).Attempts {
		if recorded.ID == attempt {
			if len(recorded.Launches) != 2 || recorded.Launches[0].Number != 1 || recorded.Launches[0].RoleType != "testing" ||
				recorded.Launches[1].Number != 2 || recorded.Launches[1].RoleType != "implementation" {
				t.Fatalf("attempt %s lost the type of one of its launches: %+v", attempt, recorded.Launches)
			}
			return
		}
	}
	t.Fatalf("no recorded attempt %s after retry", attempt)
}

func TestARecordedImplementationBindingSurvivesAnUpgradeBeforeSessionRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		savedRoleType string
		want          int
	}{
		{name: "recorded implementation", savedRoleType: "implementation", want: http.StatusOK},
		{name: "untyped reservation", want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "build", "role": "repo-builder", "merges": false})
			attempt := rig.Take(t, "build", rig.Team)
			worker := rig.Worker(t, "session-repository-builder")
			path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
			body := report.Binding{TeamRun: rig.Team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt),
				Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, AgentKey: worker.Token}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "reserve the launch before the worker registers",
				rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
			if confirmed.Placement == nil {
				t.Fatal("the reserved launch has no placement")
			}
			body.Repository, body.Revision, body.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
			if tc.savedRoleType != "" {
				// The old server recorded the resolved type before the daemon started the worker.
				apitest.SeedExec(t, rig.Database, "record type on the existing binding", `
					update workflow_task_attempts
					set task = jsonb_set(task, '{launch_role_types}', jsonb_build_object('1', $3::text))
					where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, attempt, tc.savedRoleType)
			}
			before := apitest.TaskAttemptIn(t, rig.Workflow(t), attempt)
			if len(before.Launches) != 1 || before.Launches[0].RoleType != tc.savedRoleType || before.Launches[0].Session != "" {
				t.Fatalf("wrong launch state before session registration: %+v", before.Launches)
			}
			body.RoleType, body.Session = "implementation", worker.Token
			answer := rig.Call(t, http.MethodPut, path, rig.Daemon, body)
			if tc.want == http.StatusConflict {
				apitest.RequireRefused(t, answer, tc.want, "RUN_REPORT_CONFLICT")
				after := apitest.TaskAttemptIn(t, rig.Workflow(t), attempt)
				if !strings.Contains(answer.Body.String(), "no task checks build") || !reflect.DeepEqual(before, after) {
					t.Fatalf("the refusal must name the missing checker and leave the reservation intact: %s, %+v", answer.Body, after.Launches)
				}
				return
			}
			apitest.WantStatus(t, "finish registering the already authorized launch", answer, tc.want)
			receipt := rig.ReportFor(t, attempt, body.BindingID, worker,
				report.Facts{Summary: "Built the package", Commit: apitest.TaskWorkflowHead})
			if !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) || receipt.Commit != apitest.TaskWorkflowHead {
				t.Fatalf("the report was attached to different work: %+v", receipt)
			}
		})
	}
}

func TestTaskLaunchRejectsStaleOrAbsentAssignedPull(t *testing.T) {
	t.Parallel()
	const (
		repo = "acme/widgets"
		pull = 70
		next = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	for _, kind := range []string{"assigned", "opening"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			if kind == "assigned" {
				rig.ServeRepositoryRead(repo)
			}
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			writeAssignedHead := func(head string) {
				t.Helper()
				now := time.Now().UTC()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: head, HeadRef: "work/check", BaseRef: "main",
					State: "open", IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "title",
					VerifiedHeadRepository: repo, EventAt: &now, CheckedAt: &now,
				})); err != nil {
					t.Fatal(err)
				}
			}
			task := map[string]any{"id": "review", "role": "reviewer"}
			if kind == "assigned" {
				task["repository"], task["pull_request"] = repo, pull
				writeAssignedHead(apitest.TaskWorkflowHead)
			} else {
				created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "Review the opening pull request",
					"external": "https://github.com/acme/widgets/pull/70", "force": true,
				}, "alice", "open-task-launch-check")
				rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create from the opening pull request", created, http.StatusCreated)).Key
			}
			rig.SetPlan(t, task)
			if kind == "assigned" {
				apitest.SeedExec(t, rig.Database, "remove only the selected pull's stored checkout evidence",
					`delete from pull_request_heads where repo = $1 and number = $2`, repo, pull)
			}
			team := uuid.NewString()
			attempt := rig.Take(t, "review", team)
			path := "/runs/" + attempt + "/launches/1"
			body := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Repository: repo,
				PullRequest: pull, Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
			apitest.WriteHead(t, rig.Database, repo, pull+1, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			apitest.WriteHead(t, rig.Database, "acme/unrelated", pull, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			apitest.WantStatus(t, "refuse checkout without the exact assigned pull row", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
			writeAssignedHead(apitest.TaskWorkflowHead)
			body.ReadinessRevision = rig.LaunchRevision(t, attempt)
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the exact current pull", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
			if got := confirmation.Placement; got == nil || got.Repository != repo || got.PullRequest != pull || got.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("confirmation = %+v, want %s#%d at %s", got, repo, pull, apitest.TaskWorkflowHead)
			}
			writeAssignedHead(next)
			body.ReadinessRevision = rig.LaunchRevision(t, attempt)
			apitest.WantStatus(t, "refuse replay of the placed launch after its assigned pull moves", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
			writeAssignedHead(apitest.TaskWorkflowHead)
			body.Session = rig.Worker(t, "session-task-review").Token
			body.ReadinessRevision = rig.LaunchRevision(t, attempt)
			apitest.WantStatus(t, "attach the worker while the placed head is current", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
			writeAssignedHead(next)
			body.ReadinessRevision = rig.LaunchRevision(t, attempt)
			repeated := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the active worker's exact binding",
				rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
			if repeated.Placement == nil || *repeated.Placement != *confirmation.Placement {
				t.Fatalf("active replay returned %+v, want its original placement %+v", repeated.Placement, confirmation.Placement)
			}
			body.Revision = next
			apitest.WantStatus(t, "refuse to rewrite the active worker's checkout", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
			if kind == "opening" {
				const corrected = "acme/gadgets"
				rig.ServeRepositoryRead(corrected)
				apitest.WantStatus(t, "correct the issue repository", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
					map[string]string{"repo": corrected}), http.StatusOK)
				state := readRepositoryCorrectionWorkflow(t, rig)
				if len(state.Attempts) != 1 || len(state.Tasks) != 1 || state.Tasks[0].Attempt != attempt ||
					state.Attempts[0].LatestLaunch().Retired {
					t.Fatalf("correcting the issue replaced the review of its opening pull: %+v", state.Attempts)
				}
				apitest.WantStatus(t, "end the first worker", rig.Call(t, http.MethodDelete, path, rig.Daemon, nil), http.StatusOK)
				writeAssignedHead(apitest.TaskWorkflowHead)
				body.BindingID, body.Session, body.Revision = uuid.NewString(), "", apitest.TaskWorkflowHead
				body.ReadinessRevision = rig.LaunchRevision(t, attempt)
				later := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "resume review on the opening pull",
					rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2", rig.Daemon, body), http.StatusOK))
				if later.Placement == nil || *later.Placement != *confirmation.Placement {
					t.Fatalf("review after repository correction = %+v, want %+v", later.Placement, confirmation.Placement)
				}
			}
		})
	}
}

func TestDefaultReviewRefusesAnOpeningPullFromAnUnrelatedRepository(t *testing.T) {
	t.Parallel()
	const issueRepo, pullRepo, pull = "acme/gadgets", "acme/widgets", 73
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(issueRepo)
	rig.ServeTaskPullIdentity(pullRepo, pull)
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "Work in the gadgets repository",
		"repo": issueRepo, "external": "https://github.com/acme/widgets/pull/73", "force": true,
	}, "alice", "open-from-an-unrelated-pull")
	issue := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the issue with the external link", created, http.StatusCreated))
	if issue.ResolvedRepo == nil || *issue.ResolvedRepo != issueRepo || len(issue.ExternalLinks) != 1 {
		t.Fatalf("the issue must keep %s and its external link: %+v", issueRepo, issue)
	}
	rig.Issue.Key = issue.Key
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: pullRepo, Number: pull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "work/check", BaseRef: "main",
		State: "open", AttributionComplete: true, AttributionSource: "none", VerifiedHeadRepository: pullRepo, EventAt: &now, CheckedAt: &now,
	})); err != nil {
		t.Fatal(err)
	}
	rig.SetPlan(t, map[string]any{"id": "review", "role": "reviewer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "review", team)
	workflow := apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, "read the default review's evidence",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if slices.ContainsFunc(workflow.PullRequests, func(p report.TaskPull) bool {
		return p.Repository == pullRepo && p.Number == pull
	}) {
		t.Errorf("the default plan took checkout evidence from %s#%d", pullRepo, pull)
	}
	binding := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Repository: pullRepo, PullRequest: pull,
		Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
}

func TestTaskLaunchRetirementRecordsCheckoutMismatch(t *testing.T) {
	const mismatch = "checkout_mismatch"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "mismatch", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "plain", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "reported", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "shared", "role": "implementer", "workspace": "issue"})
	team := uuid.NewString()
	confirm := func(task, session string) (string, string, string) {
		t.Helper()
		attempt := rig.Take(t, task, team)
		path := "/runs/" + attempt + "/launches/1"
		binding := uuid.NewString()
		body := report.Binding{BindingID: binding, TeamRun: team, Session: session, Repository: "acme/widgets",
			Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
		apitest.WantStatus(t, "confirm "+task, rig.Call(t, http.MethodPut, path+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK)
		return attempt, path, binding
	}
	retire := func(path, binding string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.RequestFor(t, http.MethodDelete, path+"?result="+mismatch, rig.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return rig.Serve(request)
	}
	mismatchAttempt, path, binding := confirm("mismatch", "")
	for _, option := range []string{"cancel=true", "downgrade=true"} {
		request := rig.RequestFor(t, http.MethodDelete, path+"?result="+mismatch+"&"+option, rig.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		apitest.WantStatus(t, "refuse checkout mismatch combined with "+option, rig.Serve(request), http.StatusBadRequest)
	}
	apitest.WantStatus(t, "another binding cannot end the launch", retire(path, uuid.NewString()), http.StatusConflict)
	apitest.WantStatus(t, "the binding cannot end a different launch number", retire("/runs/"+mismatchAttempt+"/launches/2", binding), http.StatusNotFound)
	type retired struct {
		Result  string          `json:"result"`
		Receipt *report.Receipt `json:"receipt"`
	}
	for _, name := range []string{"record checkout mismatch", "replay checkout mismatch"} {
		got := apitest.DecodeBody[retired](t, apitest.WantStatus(t, name, retire(path, binding), http.StatusOK))
		if got.Result != mismatch || got.Receipt != nil {
			t.Fatalf("%s returned %+v, want the stored checkout mismatch alone", name, got)
		}
	}
	apitest.WantStatus(t, "another binding cannot claim this exact retirement", retire(path, uuid.NewString()), http.StatusConflict)
	_, sharedPath, sharedBinding := confirm("shared", "")
	shared := apitest.DecodeBody[retired](t, apitest.WantStatus(t, "record the missing requested revision in an issue workspace",
		retire(sharedPath, sharedBinding), http.StatusOK))
	if shared.Result != mismatch || shared.Receipt != nil {
		t.Fatalf("shared-workspace retirement = %+v, want the stored checkout mismatch", shared)
	}
	type launchEnd struct {
		Attempt string `json:"attempt"`
		Number  int64  `json:"number"`
		Result  string `json:"result"`
	}
	type release struct {
		ID       string      `json:"release_id"`
		Launches []launchEnd `json:"launches"`
	}
	closed := apitest.DecodeBody[release](t, apitest.WantStatus(t, "close the task", rig.Call(t, http.MethodPost, "/tasks/mismatch/release/close", rig.Daemon,
		map[string]any{"team_run": team, "attempt": mismatchAttempt}), http.StatusOK))
	if len(closed.Launches) != 0 {
		t.Fatalf("release requires proof for already ended launch %+v", closed.Launches)
	}
	opened := apitest.DecodeBody[release](t, apitest.WantStatus(t, "open without an active launch to prove ended", rig.Call(t, http.MethodPost,
		"/tasks/mismatch/release/open", rig.Daemon, map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}), http.StatusOK))
	if want := []launchEnd{{Attempt: mismatchAttempt, Number: 1, Result: mismatch}}; !slices.Equal(opened.Launches, want) {
		t.Errorf("release result = %+v, want the recorded end %+v", opened.Launches, want)
	}
	_, plainPath, plainBinding := confirm("plain", "")
	apitest.WantStatus(t, "retire with the old form", rig.Call(t, http.MethodDelete, plainPath, rig.Daemon, nil), http.StatusOK)
	apitest.WantStatus(t, "refuse changing an earlier retirement into a checkout mismatch", retire(plainPath, plainBinding), http.StatusConflict)
	worker := rig.Worker(t, "session-task-reported")
	reportedAttempt, reportedPath, reportedBinding := confirm("reported", worker.Token)
	facts := report.Facts{Summary: "Completed the exact checkout", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the task's report", rig.Submit(t, reportedAttempt, reportedBinding, worker, facts), http.StatusOK))
	got := apitest.DecodeBody[retired](t, apitest.WantStatus(t, "retain the standing receipt", retire(reportedPath, reportedBinding), http.StatusOK))
	if got.Result != "" || got.Receipt == nil || got.Receipt.ID != first.ID {
		t.Fatalf("retire a reported launch = %+v, want the original receipt %s", got, first.ID)
	}
}

func TestALaunchWithNoSessionAndNoRevisionEndsOnlyByAnOrdinaryRetirement(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	path := "/runs/" + attempt + "/launches/"
	bind := func(number string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		binding := report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: rig.LaunchRevision(t, attempt)}
		return rig.Call(t, http.MethodPut, path+number+apitest.DurableReportBind, rig.Daemon, binding), binding.BindingID
	}
	first, binding := bind("1")
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the first launch", first, http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Workspace != "issue" || p.Revision != "" {
		t.Fatalf("the first launch is placed at %+v, want the issue's copy with no revision", p)
	}
	mismatch := rig.RequestFor(t, http.MethodDelete, path+"1?result="+report.CheckoutMismatch, rig.Daemon, nil)
	mismatch.Header.Set("X-Dispatch-Task-Binding", binding)
	apitest.RequireRefused(t, rig.Serve(mismatch), http.StatusConflict, "RUN_REPORT_CONFLICT")
	early, _ := bind("2")
	apitest.RequireRefused(t, early, http.StatusConflict, "RUN_REPORT_CONFLICT")
	ended := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "retire the first launch",
		rig.Call(t, http.MethodDelete, path+"1", rig.Daemon, nil), http.StatusOK))
	if ended != (report.Retirement{}) {
		t.Fatalf("the ordinary retirement answered %+v, want no result and no receipt", ended)
	}
	second, _ := bind("2")
	apitest.WantStatus(t, "confirm the second launch", second, http.StatusOK)
}

func TestBuiltInJoinerAcceptsItsBoundImplementationReport(t *testing.T) {
	const resultHead = "abcdef0123456789abcdef0123456789abcdef01"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "join", "role": "joiner", "workspace": "worktree"},
		map[string]any{"id": "observe", "role": "observer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-bound-joiner")
	attempt := rig.Take(t, "join", team)
	binding := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Session: worker.Token,
		Repository: "acme/widgets", Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the joiner's exact checkout", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding), http.StatusOK))
	if got := confirmed.Placement; got == nil || got.Workspace != "worktree" || got.Repository != "acme/widgets" || got.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("joiner checkout = %+v, want acme/widgets at %s in its worktree", got, apitest.TaskWorkflowHead)
	}
	facts := report.Facts{Summary: "Joined the inputs", Commit: resultHead,
		Body: fmt.Sprintf(`{"head":%q,"summary":"Joined the inputs"}`, resultHead)}
	observer := rig.Worker(t, "session-bound-observer")
	other := rig.Take(t, "observe", team)
	otherBinding := rig.Confirm(t, other, team, observer)
	apitest.WantStatus(t, "refuse implementation JSON from a role with no handoff phase",
		rig.Submit(t, other, otherBinding, observer, facts), http.StatusBadRequest)
	apitest.WantStatus(t, "refuse the same JSON with a different launch binding",
		rig.Submit(t, attempt, uuid.NewString(), worker, facts), http.StatusConflict)

	received := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept implementing JSON from the exact bound joiner",
		rig.Submit(t, attempt, binding.BindingID, worker, facts), http.StatusOK))
	if !received.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) || received.Status != report.Accepted ||
		received.Commit != resultHead || received.Body != facts.Body || received.HandoffID == "" {
		t.Fatalf("receipt = %+v, want the accepted joiner report, its result head, and its implementation handoff", received)
	}
	path := "/api/v1/issues/" + rig.Issue.Key + "/handoffs/implement/latest"
	handoff := apitest.DecodeBody[model.Handoff](t, apitest.WantStatus(t, "read the joined result as an implementation handoff",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	if handoff.ID != received.HandoffID || handoff.Body != facts.Body {
		t.Fatalf("implementation handoff = %+v, want receipt handoff %s with the original body", handoff, received.HandoffID)
	}
}

func TestAnOlderDaemonCanReportItsAttestingJoinToNewDispatch(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "build", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"build"}, "attests": []string{"build"}, "merges": true},
		apitest.ReviewOfJoin("review"))
	build := f.Take(t, "build", f.Team)
	builder := f.Worker(t, "session-build")
	head := apitest.TaskWorkflowHead
	f.ReportFor(t, build, f.ConfirmAt(t, build, builder, head), builder,
		report.Facts{Summary: "Built the change", Body: "{}", Commit: head})

	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-join")
	binding := f.ConfirmAt(t, join, joiner, head)
	started := apitest.TaskAttemptIn(t, f.Workflow(t), join)
	if len(started.Launches) != 1 || started.Launches[0].RoleType != "" {
		t.Fatalf("the older daemon's launch unexpectedly recorded a role type: %+v", started.Launches)
	}
	const changed = "abcdef0123456789abcdef0123456789abcdef01"
	facts := report.Facts{Summary: "Checked the change", Body: "{}", Verdict: "pass", Commit: changed}
	apitest.WantStatus(t, "the untyped checker cannot report on another revision", f.Submit(t, join, binding, joiner, facts), http.StatusBadRequest)
	facts.Commit = head
	receipt := f.ReportFor(t, join, binding, joiner, facts)
	settled := apitest.TaskAttemptIn(t, f.Workflow(t), join)
	if settled.Report == nil || settled.Report.ID != receipt.ID || settled.Report.Commit != head ||
		settled.Decision != report.TaskPass || !settled.PassStands {
		t.Fatalf("the older join's assigned check did not stand: %+v", settled)
	}
}

func TestAnUntypedJoinKeepsItsDefaultMergerWhenThePlanSyncs(t *testing.T) {
	testDefaultJoinMerger(t, defaultJoinMergerCase{syncPlan: true})
}

func TestAnOlderDaemonReportAddsDefaultMergeDutiesWithoutAPlanWrite(t *testing.T) {
	t.Run("untyped launch", func(t *testing.T) {
		testDefaultJoinMerger(t, defaultJoinMergerCase{})
	})
	t.Run("typed launch", func(t *testing.T) {
		testDefaultJoinMerger(t, defaultJoinMergerCase{roleType: "joining"})
	})
	t.Run("untyped launch after the merge assignment changed", func(t *testing.T) {
		testDefaultJoinMerger(t, defaultJoinMergerCase{amendPlan: true})
	})
}

type defaultJoinMergerCase struct {
	roleType  string
	syncPlan  bool
	amendPlan bool
}

func testDefaultJoinMerger(t *testing.T, tc defaultJoinMergerCase) {
	t.Helper()
	const head = apitest.TaskWorkflowHead
	ctx := t.Context()
	buildTask := map[string]any{"id": "build", "role": "implementer", "merges": false}
	joinTask := map[string]any{"id": "join", "role": "joiner", "needs": []string{"build"}, "attests": []string{"build"}}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"join"}, "attests": []string{"build", "join"}}
	initialJoin := joinTask
	if tc.roleType == "" {
		initialJoin = map[string]any{"id": "join", "role": "joiner", "needs": []string{"build"}, "merges": tc.amendPlan}
	}
	f := testserver.NewTaskSettlementFixture(t, buildTask, initialJoin, reviewTask)
	apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	duties := func() []workflowstore.TaskSlot {
		t.Helper()
		state, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		return generatedRoleSlots(*state, "build", "join", "review")
	}
	joinSlot := apitest.TaskSlotIn(t, f.Workflow(t), "join")
	storedMerges := func() bool {
		t.Helper()
		var merges bool
		if err := f.Database.Pool.QueryRow(ctx, `select merges from workflow_task_slots where issue_key = $1 and task_key = $2`,
			f.Issue.Key, joinSlot.Key).Scan(&merges); err != nil {
			t.Fatalf("read the join slot's merge assignment: %v", err)
		}
		return merges
	}
	requireBlockerDelivery := func(wantIntegrations, wantQualified, wantOwed int64) {
		t.Helper()
		var integrations, qualified, owed int64
		err := f.Database.Pool.QueryRow(ctx, `select integrations, qualified, owed from issue_blocker_deliveries(array[$1]::text[])
			where blocker = $1`, f.Issue.Key).Scan(&integrations, &qualified, &owed)
		if err != nil || integrations != wantIntegrations || qualified != wantQualified || owed != wantOwed {
			t.Errorf("blocker delivery = %d integrations, %d qualified, %d owed (%v), want %d, %d, %d",
				integrations, qualified, owed, err, wantIntegrations, wantQualified, wantOwed)
		}
	}
	before := duties()
	if tc.amendPlan && (!storedMerges() || len(before) != 2 || joinSlot.Attempt != "") {
		t.Fatalf("the untaken merging task must already have two duties: %+v", before)
	}
	if !tc.amendPlan && len(before) != 0 {
		t.Fatalf("the selected plan already has merge duties: %+v", before)
	}
	build := f.Take(t, "build", f.Team)
	builder := f.Worker(t, "session-default-build")
	f.ReportFor(t, build, f.ConfirmAt(t, build, builder, head), builder,
		report.Facts{Summary: "Built the change", Body: "{}", Commit: head})
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-default-join")
	pull := report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
	launchPull := pull.Number
	if tc.roleType == "" && !tc.amendPlan {
		launchPull = 0
	}
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind the join launch", f.Call(t, http.MethodPut,
		"/runs/"+join+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
			BindingID: binding, TeamRun: f.Team, Session: joiner.Token, AgentKey: joiner.Token, RoleType: tc.roleType,
			Repository: pull.Repository, PullRequest: launchPull, Revision: head, ReadinessRevision: f.LaunchRevision(t, join),
		}), http.StatusOK)
	if tc.roleType == "" {
		f.SetPlan(t, buildTask, joinTask, reviewTask)
		after := duties()
		if storedMerges() || !slices.EqualFunc(before, after, func(a, b workflowstore.TaskSlot) bool { return a.Key == b.Key }) {
			t.Fatalf("the plan edit must clear the merge flag and keep the same duties: before=%+v after=%+v", before, after)
		}
	}
	facts := report.Facts{Summary: "Joined the change", Body: "{}", Commit: head, Verdict: "pass", PullRequest: &pull}
	receipt := f.ReportFor(t, join, binding, joiner, facts)
	t.Logf("launch pull %d, result pull %s#%d, receipt %s", launchPull, pull.Repository, pull.Number, receipt.ID)
	if tc.amendPlan {
		if !storedMerges() {
			t.Error("the untyped report left the authored slot's merge flag false")
		}
		requireBlockerDelivery(1, 0, 1)
	}
	if !tc.syncPlan {
		first := duties()
		t.Logf("generated duties %+v", first)
		replayed := f.ReportFor(t, join, binding, joiner, facts)
		if replayed.ID != receipt.ID || !reflect.DeepEqual(duties(), first) {
			t.Fatal("replaying the join report changed its receipt or generated duties")
		}
		if tc.roleType != "" {
			if len(first) != 0 {
				t.Fatalf("the typed attester acquired merge duties: %+v", first)
			}
			return
		}
		if len(first) != 2 || !slices.ContainsFunc(first, func(slot workflowstore.TaskSlot) bool {
			return slot.Role == "merger" && slot.Serves != nil
		}) || !slices.ContainsFunc(first, func(slot workflowstore.TaskSlot) bool {
			return slot.Role == "retro" && slot.Serves != nil
		}) {
			t.Fatalf("the untyped join report did not create one merger and one retro: %+v", first)
		}
	}
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-default-review")
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "pass")

	if tc.syncPlan {
		tx, err := f.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		plan, err := workflowstore.NewestPlan(ctx, tx, f.Issue.Key)
		if err != nil || plan == nil {
			t.Fatalf("read selected plan: %v", err)
		}
		if err := workflowstore.SyncTaskPlan(ctx, tx, f.Issue.Key, plan, plan, nil); err != nil {
			t.Fatalf("sync the selected plan: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	state := f.Workflow(t)
	at := slices.IndexFunc(state.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == joinSlot.Key && slot.Ready
	})
	if at < 0 {
		t.Fatalf("the untyped join's default merger did not become ready: %+v", state.Tasks)
	}
	merge := testserver.TakeGeneratedRolesTask(t, f, state.Tasks[at])
	merger := f.Worker(t, "session-default-merge")
	mergeBinding := f.ConfirmAt(t, merge, merger, head)
	now := time.Now()
	pull.MergeCommit = strings.Repeat("c", 40)
	if err := delivery.UpsertPullRequestHead(ctx, f.Database.Pool, api.ServerDepsForTest(f.Served).Events,
		apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: pull.Repository, Number: pull.Number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
			BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
			State: "merged", MergeCommitSHA: pull.MergeCommit, MergedAt: &now, EventAt: &now, CheckedAt: &now,
			VerifiedHeadRepository: pull.Repository,
		})); err != nil {
		t.Fatal(err)
	}
	f.ReportFor(t, merge, mergeBinding, merger, report.Facts{Summary: "Merged the join", Commit: head, PullRequest: &pull})
	if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), join); !attempt.Delivered {
		t.Fatalf("the protected merge did not deliver the original join attempt: %+v", attempt)
	}
	if tc.amendPlan {
		requireBlockerDelivery(1, 1, 0)
	}
}

func TestTaskConfirmationDoesNotReopenASealedLaunch(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	launch := "/runs/" + attempt + "/launches/1"
	retired := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "seal the missing exact attempt launch",
		rig.Call(t, http.MethodDelete, launch+"?downgrade=true", rig.Daemon, nil), http.StatusOK))
	if !retired.Retired {
		t.Fatalf("the downgrade did not confirm the seal: %+v", retired)
	}
	apitest.WantStatus(t, "refuse a delayed task confirmation for the sealed launch", rig.Call(t, http.MethodPut,
		launch, rig.Daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": rig.LaunchRevision(t, attempt)}), http.StatusConflict)
	apitest.WantStatus(t, "refuse a skipped launch number without a seal", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/3", rig.Daemon, map[string]any{"team_run": team, "session": worker.Token,
			"binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt)}), http.StatusConflict)
	next := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.LaunchRevision(t, attempt)}
	apitest.WantStatus(t, "confirm launch two after the first was sealed on this same attempt", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/2", rig.Daemon, next), http.StatusOK)
	apitest.WantStatus(t, "replay launch two of the same task attempt", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/2", rig.Daemon, next), http.StatusOK)
	var launches []int64
	for _, row := range rig.Snapshot(t).Attempts {
		if row.ID == attempt {
			for _, launch := range row.Launches {
				launches = append(launches, launch.Number)
			}
		}
	}
	if !slices.Equal(launches, []int64{2}) {
		t.Fatalf("the same attempt must retain only its confirmed second launch: %v", launches)
	}
	otherTeam := uuid.NewString()
	other := rig.Take(t, "other", otherTeam)
	rig.Confirm(t, other, otherTeam, worker)
}

func TestWorkflowRecordsExecutionFactsForTheExactTaskLaunch(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const planned = "configured-model"
	const executed = "anthropic/claude-opus-5-5"
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "model": planned},
		map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-execution-facts")
	binding := rig.Confirm(t, attempt, team, worker)
	otherTeam := uuid.NewString()
	other := rig.Take(t, "other", otherTeam)
	rig.Confirm(t, other, otherTeam, rig.Worker(t, "session-execution-other"))
	path := "/runs/" + attempt + "/launches/1/execution"
	write := func(payload map[string]any, want int) {
		t.Helper()
		apitest.WantStatus(t, "record execution facts for the exact launch", rig.Call(t, http.MethodPut, path, rig.Daemon, payload), want)
	}
	ended := time.Date(2026, 12, 1, 11, 13, 14, 0, time.UTC)
	original := rig.Snapshot(t)
	first := map[string]any{"team_run": team, "binding_id": binding, "execution_model": executed}
	apitest.WantStatus(t, "a proven worker cannot add execution observations", rig.Call(t, http.MethodPut, path, worker, first), http.StatusForbidden)
	write(map[string]any{"team_run": team, "binding_id": binding}, http.StatusBadRequest)
	write(map[string]any{"team_run": otherTeam, "binding_id": binding, "execution_model": executed}, http.StatusConflict)
	write(first, http.StatusOK)
	modelRevision := rig.Snapshot(t).Revision
	if modelRevision <= original.Revision {
		t.Fatalf("the execution observation did not advance the issue snapshot revision: %d to %d", original.Revision, modelRevision)
	}
	write(first, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "execution_model": "different-model"}, http.StatusConflict)
	write(map[string]any{"team_run": team, "binding_id": uuid.NewString(), "ended_at": ended}, http.StatusConflict)
	if got := rig.Snapshot(t).Revision; got != modelRevision {
		t.Fatalf("replay or refusal advanced the revision: %d to %d", modelRevision, got)
	}
	apitest.WantStatus(t, "retire the exact task launch without clearing its observation", rig.Call(t,
		http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended}, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended.In(time.FixedZone("UTC+1", 3600))}, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended.Add(time.Second)}, http.StatusConflict)
	response := apitest.WantStatus(t, "read immutable launch facts from the workflow snapshot", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	payload := apitest.DecodeBody[struct {
		Attempts []struct {
			ID       string                       `json:"id"`
			Launches []map[string]json.RawMessage `json:"launches"`
		} `json:"attempts"`
	}](t, response)
	seen := 0
	for _, row := range payload.Attempts {
		if len(row.Launches) != 1 {
			t.Fatalf("expected one launch in attempt %s: %+v", row.ID, row.Launches)
		}
		got := row.Launches[0]
		switch row.ID {
		case attempt:
			if string(got["execution_model"]) != fmt.Sprintf("%q", executed) || string(got["ended_at"]) != fmt.Sprintf("%q", ended.Format(time.RFC3339)) {
				t.Errorf("the exact launch lost its resolved model or end time: %+v", got)
			}
			seen++
		case other:
			if string(got["execution_model"]) != "null" || string(got["ended_at"]) != "null" {
				t.Errorf("the unrelated unobserved launch must explicitly lack both facts: %+v", got)
			}
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("workflow snapshot lost an exact attempt: %s", response.Body)
	}
}

func TestTaskRetroReportRetainsItsSignedRating(t *testing.T) {
	t.Parallel()
	for _, historical := range []bool{false, true} {
		name := "current launch"
		if historical {
			name = "closed launch"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "retro", "role": "retro"})
			team := uuid.NewString()
			attempt := rig.Take(t, "retro", team)
			worker := rig.Worker(t, "session-task-retro-rating")
			binding := rig.Confirm(t, attempt, team, worker)
			if historical {
				apitest.WantStatus(t, "close the exact task before its report arrives", rig.Call(t, http.MethodPost,
					"/tasks/retro/release/close", rig.Daemon, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
			}
			input := map[string]any{"launch": 1, "binding_id": binding, "summary": "Rated the plan",
				"rating": 4, "rating_reason": "The documented scope fit the work."}
			type ratedReceipt struct {
				ID     string  `json:"id"`
				Status string  `json:"status"`
				Rating *int    `json:"rating"`
				Reason *string `json:"rating_reason"`
			}
			check := func(response *httptest.ResponseRecorder, id string) string {
				t.Helper()
				got := apitest.DecodeBody[ratedReceipt](t, apitest.WantStatus(t, "retain the signed rating on the exact receipt", response, http.StatusOK))
				state := "accepted"
				if historical {
					state = "historical"
				}
				if got.Status != state || got.ID == "" || id != "" && got.ID != id || got.Rating == nil || *got.Rating != 4 ||
					got.Reason == nil || *got.Reason != input["rating_reason"] {
					t.Fatalf("wrong signed rating facts on receipt: %+v", got)
				}
				return got.ID
			}
			key := uuid.NewString()
			id := check(rig.Serve(rig.ReportRequest(t, attempt, worker, input, key)), "")
			check(rig.Serve(rig.ReportRequest(t, attempt, worker, input, key)), id)
			check(rig.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+id, worker, nil), id)
			apitest.WantStatus(t, "refuse a retry with a different rating reason under a fresh key",
				rig.Serve(rig.ReportRequest(t, attempt, worker, apitest.WithFields(input, map[string]any{"rating_reason": "A different reason"}), uuid.NewString())), http.StatusConflict)
			if !historical {
				response := apitest.WantStatus(t, "read the standing signed report through the snapshot", rig.Call(t,
					http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
				workflow := apitest.DecodeBody[struct {
					Attempts []struct {
						ID     string        `json:"id"`
						Report *ratedReceipt `json:"report"`
					} `json:"attempts"`
				}](t, response)
				if len(workflow.Attempts) != 1 || workflow.Attempts[0].ID != attempt || workflow.Attempts[0].Report == nil ||
					workflow.Attempts[0].Report.Rating == nil || *workflow.Attempts[0].Report.Rating != 4 ||
					workflow.Attempts[0].Report.Reason == nil || *workflow.Attempts[0].Report.Reason != input["rating_reason"] {
					t.Fatalf("the workflow omitted its stored retro rating: %s", response.Body)
				}
			}
		})
	}
}
