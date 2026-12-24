package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestAQualifiedClaimAndTheSourceStartDoNotBothExecute(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	source := createChildIssue(t, rig.handler, "WORK", parent, "Original task").Key
	token := liveNamedToken(caller.jkt)
	token.Session, token.Projects = "source-owner", []string{"WORK"}
	rig.broker.Says(token.Session, token)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with source as (update issues set mode = 'a2', claimed_at = now(),
		    claimed_by = '{"kind":"session","id":"source-owner"}' where key = $1)
		insert into work_tasks (issue_key, task_id) values ($1, 'race')
	`, source); err != nil {
		t.Fatal(err)
	}
	decision := func(issue, actor string, revisionAt int, action map[string]any) *http.Request {
		t.Helper()
		body := workLedgerBody(revision)
		body["expected_record_revision"] = revisionAt
		action["action_id"] = uuid.NewString()
		body["actions"] = []any{action}
		return caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", actor, body)
	}
	startAction := func(taskIssue string) map[string]any {
		action := map[string]any{
			"kind": "session_request", "task_id": "race", "role": "implementer", "model": nil,
			"work_label": "Original task", "agent_key": nil, "brief": "Run the original work", "inputs": []any{},
			"checkout": map[string]any{"repo": "example/project", "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
		}
		if taskIssue != "" {
			action["task_issue_key"] = taskIssue
		}
		return action
	}
	claim := decision(parent, "architect", 0, map[string]any{
		"kind": "plan_select", "source": "architect", "plan_revision": 1, "document_ref": nil, "roles": []any{}, "dispositions": []any{},
		"tasks": []any{map[string]any{
			"task_id": "uses-race", "text": "Use the original task", "needs": []any{map[string]any{"issue_key": source, "task_id": "race"}},
			"merges": false, "sub_owner": nil, "checkout": nil, "steps": []any{}, "pull_requests": []any{},
		}},
	})
	direct := decision(source, "source-owner", 0, startAction(""))
	start := make(chan struct{})
	claimed := make(chan *httptest.ResponseRecorder, 1)
	started := make(chan *httptest.ResponseRecorder, 1)
	go func() { <-start; claimed <- rig.serve(claim) }()
	go func() { <-start; started <- rig.serve(direct) }()
	close(start)
	requireWorkEngineStatus(t, <-claimed, http.StatusOK)
	sourceAnswer := <-started
	claimantAnswer := rig.serve(decision(parent, "architect", 1, startAction(source)))
	switch sourceAnswer.Code {
	case http.StatusOK:
		requireWorkWriterRefused(t, claimantAnswer)
	case http.StatusForbidden:
		requireWorkWriterRefused(t, sourceAnswer)
		requireWorkEngineStatus(t, claimantAnswer, http.StatusOK)
	default:
		t.Fatalf("source start returned HTTP %d: %s", sourceAnswer.Code, sourceAnswer.Body)
	}
	var executions int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from work_session_requests
		where coalesce(task_issue_key, issue_key) = $1 and task_id = 'race'`, source).Scan(&executions); err != nil {
		t.Fatal(err)
	}
	if executions != 1 {
		t.Fatalf("the original task has %d execution requests, want one", executions)
	}
}
