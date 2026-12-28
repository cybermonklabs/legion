package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A worker names its result pull request by repository and number, and also by GitHub's numeric
// repository_id and pull_id, which it takes from GitHub's pull request answer. Dispatch keeps both
// IDs with the report: the receipt and a later read of the report give them back as they were sent,
// so a replay of the same saved submission is the same report.
func TestARunReportKeepsThePullRequestIDsItWasGiven(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), dispositionRepo)
	const pull, repositoryID, pullID = 73, 1296269, 1347
	doc := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#identified}\nImplement the work.\n:::\n")
	writeHead(t, rig.database, dispositionRepo, pull, taskWorkflowHead, "open", rig.issue.Key)
	seedExec(t, rig.database, "attribute the open pull to the issue", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, dispositionRepo, pull, rig.issue.Key)
	verifyFixturePullRepository(t, rig.database, dispositionRepo, pull)
	wantStatus(t, "select the work", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "identified", "role": "implementer", "repository": dispositionRepo, "merges": false}},
	}), http.StatusOK)
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	team := uuid.NewString()
	attempt := takeDispositionTask(t, rig, taskSlotIn(t, *workflow, "identified"), team)
	worker := rig.worker(t, "session-identified-pull-worker")
	binding := uuid.NewString()
	wantStatus(t, "confirm the producing worker", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: binding, Repository: dispositionRepo, Revision: taskWorkflowHead,
		ReadinessRevision: rig.launchRevision(t, attempt),
	}), http.StatusOK)

	sent := map[string]any{"repository": dispositionRepo, "number": pull, "repository_id": repositoryID, "pull_id": pullID}
	pullOf := func(what string, response *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var body struct {
			PullRequest map[string]any `json:"pull_request"`
		}
		if err := json.Unmarshal(wantStatus(t, what, response, http.StatusOK).Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return body.PullRequest
	}
	receipt := pullOf("record the worker's identified pull request", rig.call(t, http.MethodPut, "/runs/"+attempt+"/report", worker, map[string]any{
		"launch": 1, "binding_id": binding, "summary": "The implementation has an open pull request.", "verdict": "pass",
		"commit": taskWorkflowHead, "body": "{}", "pull_request": sent,
	}))
	read := pullOf("read the run's report", rig.call(t, http.MethodGet, "/runs/"+attempt+"/report", worker, nil))
	for name, got := range map[string]map[string]any{"receipt": receipt, "read": read} {
		if got["repository"] != dispositionRepo || got["number"] != float64(pull) ||
			got["repository_id"] != float64(repositoryID) || got["pull_id"] != float64(pullID) {
			t.Errorf("the %s gives pull_request %v, want what the worker sent: %v", name, got, sent)
		}
	}
}
