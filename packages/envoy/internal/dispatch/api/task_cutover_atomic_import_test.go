package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskCutoverImportRollsBackOnALateMismatchedReport(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	issue := rig.issue.Key
	seed := rig.snapshot(t)
	worker := rig.worker(t, "session-0123456789abcdef")
	importID, planID, attemptID, teamID, receiptID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Now().UTC()
	body := func(reportRun string) map[string]any {
		return map[string]any{
			"import_id": importID,
			"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
				"tasks": []map[string]any{{"id": "published-check", "role": "tester", "merges": false}}},
			"attempts": []map[string]any{{"id": attemptID, "task": "published-check", "team_run": teamID, "current": true,
				"launches": []map[string]any{{"number": 1, "session": worker.Token,
					"binding_id": "8a8117dc-c563-4507-9d64-55ba7d6f8e8c",
					"placement":  map[string]any{"workspace": "issue", "place_key": "default/published-check"}}},
				"report": map[string]any{"id": receiptID, "issue": issue, "run": reportRun, "launch": 1,
					"summary": "Checked the published result", "session": worker.Token, "status": "applied"}}},
			"waits": []map[string]any{{"id": "9e526bc7-8b0b-433e-b346-a3d08a3d3b74", "attempt": attemptID,
				"session": worker.Token, "waiting_on": "time", "wake_at": at.Add(time.Hour)}},
			"notices": []map[string]any{{"id": "b9e7392a-2425-44a6-b64a-172f8e2ad45d", "kind": "message",
				"recipient": "session:" + worker.Token, "source_id": receiptID, "owed_at": at, "state": "pending"}},
		}
	}
	wantStatus(t, "refuse a report in the wrong attempt after creating its plan and launch",
		rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body(uuid.NewString())), http.StatusConflict)
	missing := rig.snapshot(t)
	if missing.Revision != seed.Revision || len(missing.Plan.Tasks) != 0 || len(missing.Attempts) != 0 {
		t.Fatalf("refused import left plan or attempt rows: %+v", missing)
	}
	var launches, reports int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_launches where issue_key = $1),
		(select count(*) from workflow_run_reports where issue_key = $1)`, issue).Scan(&launches, &reports); err != nil || launches != 0 || reports != 0 {
		t.Fatalf("failed import has %d launch and %d report rows, query error %v", launches, reports, err)
	}
	first := rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body(attemptID))
	checkImportReceipt(t, first, importID, planID, 1)
	written := rig.snapshot(t)
	replay := rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body(attemptID))
	checkImportReceipt(t, replay, importID, planID, 0)
	snapshot := rig.snapshot(t)
	if snapshot.Revision != written.Revision {
		t.Fatalf("exact retry changed issue revision from %d to %d", written.Revision, snapshot.Revision)
	}
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != attemptID || snapshot.Attempts[0].Report == nil ||
		snapshot.Attempts[0].Report.ID != receiptID || snapshot.Attempts[0].Report.Session != worker.Token {
		t.Fatalf("converted report and session are absent from the single attempt: %+v", snapshot.Attempts)
	}
	var waits, notices int
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_array_length(contents->'waits'), jsonb_array_length(contents->'notices')
		from workflow_task_imports where issue_key = $1 and import_id = $2::uuid`, issue, importID).Scan(&waits, &notices); err != nil || waits != 1 || notices != 1 {
		t.Fatalf("exact retry left %d waits and %d notices, want one each, query error %v", waits, notices, err)
	}
}

func checkImportReceipt(t *testing.T, response *httptest.ResponseRecorder, id, plan string, events int) {
	t.Helper()
	receipt := decodeBody[struct {
		ID         string `json:"import_id"`
		Plan       string `json:"plan_id"`
		Recipients struct {
			Events []int64 `json:"event_ids"`
		} `json:"write_recipients"`
	}](t, wantStatus(t, "read the import receipt", response, http.StatusOK))
	if receipt.ID != id || receipt.Plan != plan || len(receipt.Recipients.Events) != events {
		t.Fatalf("receipt = %+v, want import %s, plan %s and %d newly appended events", receipt, id, plan, events)
	}
}

func TestTaskCutoverImportRecoversAnExactReplayAndRefusesChangedEvidence(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
		},
		"attempts": []map[string]any{{"id": attemptID, "task": "check", "team_run": teamID, "current": true}},
	}
	before := rig.snapshot(t)
	foreign := outageByItsDaemon(t, rig.routeTour, rig.project(t), nil).As
	wantStatus(t, "another project's daemon cannot import this public issue's workflow",
		rig.call(t, http.MethodPut, "/workflow/import", foreign, body), http.StatusForbidden)
	if rejected := rig.snapshot(t); rejected.Revision != before.Revision || len(rejected.Attempts) != len(before.Attempts) || len(rejected.Plan.Tasks) != len(before.Plan.Tasks) {
		t.Fatalf("the refused import changed the source workflow: before %+v, after %+v", before, rejected)
	}
	first := rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body)
	checkImportReceipt(t, first, importID, planID, 1)
	revision := rig.snapshot(t).Revision
	replay := rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body)
	checkImportReceipt(t, replay, importID, planID, 0)
	changed := withFields(body, map[string]any{"attempts": []map[string]any{
		{"id": uuid.NewString(), "task": "check", "team_run": teamID, "current": true},
	}})
	wantStatus(t, "a changed replay cannot replace the converted attempt",
		rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, changed), http.StatusConflict)
	kept := rig.snapshot(t)
	if kept.Revision != revision || len(kept.Attempts) != 1 || kept.Attempts[0].ID != attemptID {
		t.Fatalf("after import replays, snapshot revision = %d and attempts = %+v; want revision %d and only %s",
			kept.Revision, kept.Attempts, revision, attemptID)
	}
}

func TestTaskCutoverImportKeepsAReportAcceptedDuringTheUpgrade(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	issue, attempt, binding := rig.issue.Key, uuid.NewString(), uuid.NewString()
	worker := rig.worker(t, "session-0123456789abcdef")
	rig.writeStep(t, rig.issue, attempt, implementerStart(daemonSessionOf(legionProjectOf(issue))))
	wantStatus(t, "bind the original step launch", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1",
		rig.daemon, report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	facts := report.Facts{Summary: "Worked during the upgrade", Commit: taskWorkflowHead, Body: "{}"}
	accepted := decodeBody[report.Receipt](t, wantStatus(t, "accept a report on the old binding",
		rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if accepted.ID == "" || accepted.Status != report.Accepted || accepted.HandoffID == "" {
		t.Fatalf("the earlier route did not accept the original result: %+v", accepted)
	}
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "change", "role": "implementer", "merges": false}}},
		"attempts": []map[string]any{{"id": attempt, "task": "change", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/change"}}}}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 0)
	current := rig.snapshot(t).Attempts
	if len(current) != 1 || current[0].ID != attempt || current[0].Report == nil ||
		current[0].Report.ID != accepted.ID || current[0].Report.HandoffID != accepted.HandoffID ||
		current[0].Decision != "pass" || !current[0].Report.Facts.SameAs(facts) {
		t.Fatalf("import did not settle the existing receipt %s on the same attempt: %+v", accepted.ID, current)
	}
	replayed := decodeBody[report.Receipt](t, wantStatus(t, "replay the earlier submission on the imported binding",
		rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if replayed.ID != accepted.ID || replayed.HandoffID != accepted.HandoffID {
		t.Fatalf("the original launch returned another receipt after import: %+v", replayed)
	}
}

func TestTaskCutoverImportKeepsAWaitWithoutSelectingAPlan(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	architect := peopleSession(t, rig.routeTour, rig.issue, tourSession)
	answer := rig.call(t, http.MethodPost, "/asks", architect, map[string]any{
		"question": "Which version ships?", "actor": map[string]string{"kind": "session", "id": tourSession},
	})
	ask := decodeBody[model.Ask](t, wantStatus(t, "record the original question", answer, http.StatusCreated))
	before := readPeopleSnapshot(t, rig.routeTour, rig.issue, architect).People
	if len(before.Asks) != 1 || before.Asks[0].ID != ask.ID || before.Asks[0].State != "open" || len(before.Waits) != 0 {
		t.Fatalf("need one original unanswered question without its imported wait: %+v", before)
	}
	waitID, importID := uuid.NewString(), uuid.NewString()
	input := map[string]any{"import_id": importID, "attempts": []any{},
		"person_wait": map[string]any{"id": waitID, "ask_id": ask.ID, "ask_revision": before.Asks[0].Revision}}
	wantStatus(t, "import the wait without a plan", rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, input), http.StatusOK)
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, input), importID, "", 0)
	got := readPeopleSnapshot(t, rig.routeTour, rig.issue, architect).People
	if len(got.Asks) != 1 || got.Asks[0].ID != ask.ID || got.Asks[0].Answered != nil ||
		len(got.Waits) != 1 || got.Waits[0].ID != waitID || got.Waits[0].AskRevision != before.Asks[0].Revision ||
		got.Waits[0].AskID != ask.ID || !got.Waits[0].Current || got.Waits[0].Answer != nil {
		t.Fatalf("import replaced the question, lost its wait, or selected work: %+v", got)
	}
	workflow := rig.snapshot(t)
	if len(workflow.Plan.Tasks) != 0 || len(workflow.Attempts) != 0 {
		t.Fatalf("importing the original question's wait selected tasks or created attempts on %s: %+v", rig.issue.Key, workflow)
	}
	t.Logf("issue %s kept unanswered question %s and wait %s with no task attempt", rig.issue.Key, ask.ID, waitID)
}

func TestTaskCutoverImportKeepsTheSelectedVersionAndSplitTaskText(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const original = "Read the pinned input.\n\nInclude the exact revision."
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#audit}\n"+original+"\n:::\n")
	wantStatus(t, "write an unselected revision", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/artifacts/"+document.ID+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "Read the pinned input.", "with": "Read the new input."},
		}}, "alice"), http.StatusOK)
	wantStatus(t, "read the newer artifact version", dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/artifacts/"+document.ID+"/versions/2", nil, "alice"), http.StatusOK)
	importID, planID := uuid.NewString(), uuid.NewString()
	blockID := document.RefKey + "#audit@1"
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{
				{"id": "audit", "block_id": blockID, "role": "implementer", "text": original},
				{"id": "converted-audit-review", "role": "reviewer", "text": original, "needs": []string{"audit"}},
			}},
		"attempts": []any{},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 0)
	snapshot := decodeBody[struct {
		Plan model.PlanRecord `json:"plan"`
	}](t, wantStatus(t, "read the imported task instructions", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	plan := snapshot.Plan
	if plan.ID != planID || plan.ArtifactID == nil || *plan.ArtifactID != document.ID || plan.Version == nil ||
		*plan.Version != 1 || len(plan.Tasks) != 2 || plan.Tasks[0].ID != "audit" || plan.Tasks[0].BlockID != blockID ||
		plan.Tasks[1].ID != "converted-audit-review" || plan.Tasks[0].Text != original || plan.Tasks[1].Text != original {
		t.Fatalf("imported plan = %+v, want both original task identities and the selected version's text", plan)
	}
}

func TestTaskCutoverImportKeepsUnmarkedPlanInOneTask(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const original = "## Change\nUse the pinned input.\n\n## Proof\nInclude the exact revision."
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", original+"\n")
	wantStatus(t, "write an unselected revision of the old plan", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/artifacts/"+document.ID+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "Use the pinned input.", "with": "Use the new input."},
		}}, "alice"), http.StatusOK)
	wantStatus(t, "read the unselected revision", dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/artifacts/"+document.ID+"/versions/2", nil, "alice"), http.StatusOK)
	importID, planID := uuid.NewString(), uuid.NewString()
	input := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1, "tasks": []map[string]any{
				{"id": "default", "role": "implementer", "text": original},
			}},
		"attempts": []any{},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, input), importID, planID, 1)
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, input), importID, planID, 0)
	got := decodeBody[struct {
		Plan     model.PlanRecord  `json:"plan"`
		Attempts []json.RawMessage `json:"attempts"`
	}](t, wantStatus(t, "read the converted one-task plan", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if got.Plan.ID != planID || got.Plan.ArtifactID == nil || *got.Plan.ArtifactID != document.ID ||
		got.Plan.Version == nil || *got.Plan.Version != 1 || got.Plan.PlanGroup != "owner" ||
		len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "default" || got.Plan.Tasks[0].BlockID != "" ||
		got.Plan.Tasks[0].Text != original || len(got.Attempts) != 0 {
		t.Fatalf("issue %s lost its selected prose or assigned group, split the original task, or created an attempt: %+v", rig.issue.Key, got)
	}
	t.Logf("issue %s kept both unmarked sections of version 1 under task default in group owner, with no task attempt", rig.issue.Key)
}
