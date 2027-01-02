//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskCutoverCannotIntroduceAnUncertifiedQualifiedNeed(t *testing.T) {
	apitest.UseQualifiedNeedWriterSchema(t, 27)
	rig := testserver.NewTaskWorkflowRig(t)
	source := testserver.NewDependencyPlanIssue(t, rig.RouteTour, "source")
	reference := "dispatch://" + source.Issue.Key
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 2,
			"tasks": []map[string]any{{
				"id": "work", "role": "implementer", "needs": []string{reference},
				"qualified_needs": []map[string]any{{"reference": reference, "issue": source.Issue.Key}},
			}},
		},
		"attempts": []map[string]any{},
	}
	before := rig.Snapshot(t)
	refused := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	apitest.AssertPlanDependencyRefusal(t, refused, "the deployment has not confirmed")
	if after := rig.Snapshot(t); after.Revision != before.Revision || len(after.Attempts) != len(before.Attempts) {
		t.Fatalf("refusing the imported edge changed the source workflow: before %+v, after %+v", before, after)
	}
	var saved bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select exists (select from workflow_nodes where kind = 'plan' and id = $1)
		    or exists (select from workflow_task_imports where issue_key = $2)
	`, planID, rig.Issue.Key).Scan(&saved); err != nil || saved {
		t.Fatalf("refused import left a plan or receipt: %t, %v", saved, err)
	}
	apitest.ActivateQualifiedNeedFixture(t, rig.Database)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
}

func TestTaskCutoverReplaysAnImportWithARetiredPlanRole(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID := uuid.NewString(), uuid.NewString()
	reported, active, teamID, receiptID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	reporter := rig.Worker(t, "session-import-reported")
	worker := rig.Worker(t, "session-import-active")
	plan := map[string]any{
		"id": planID, "source": "default", "generation": 2, "production_check_role": "tester",
		"tasks": []map[string]any{
			{"id": "verified", "role": "tester", "merges": false},
			{"id": "work", "role": "implementer"},
		},
	}
	body := map[string]any{
		"import_id": importID, "plan": plan,
		"attempts": []map[string]any{
			{"id": reported, "task": "verified", "team_run": teamID, "current": true,
				"launches": []map[string]any{{"number": 1, "session": reporter.Token,
					"binding_id": uuid.NewString(),
					"placement":  map[string]any{"workspace": "issue", "place_key": "default/verified"}}},
				"report": map[string]any{"id": receiptID, "issue": rig.Issue.Key, "run": reported, "launch": 1,
					"summary": "Checked the published result", "session": reporter.Token, "status": "applied"}},
			{"id": active, "task": "work", "team_run": teamID, "current": true,
				"launches": []map[string]any{{"number": 1, "session": worker.Token,
					"binding_id": uuid.NewString(),
					"placement":  map[string]any{"workspace": "issue", "place_key": "default/work"}}}},
		},
	}
	importPlan := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	}
	checkRetainedWork := func() {
		t.Helper()
		response := rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
		snapshot := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read imported work", response, http.StatusOK))
		if len(snapshot.Attempts) != 2 {
			t.Fatalf("import left %d attempts, want the original two: %+v", len(snapshot.Attempts), snapshot.Attempts)
		}
		reportedAttempt := apitest.TaskAttemptIn(t, snapshot, reported)
		if reportedAttempt.Report == nil || reportedAttempt.Report.ID != receiptID {
			t.Fatalf("import lost the saved report: %+v", reportedAttempt)
		}
		activeAttempt := apitest.TaskAttemptIn(t, snapshot, active)
		if !activeAttempt.Current || activeAttempt.Report != nil ||
			len(activeAttempt.Launches) != 1 || activeAttempt.Launches[0].Retired || activeAttempt.Launches[0].Session != worker.Token {
			t.Fatalf("import changed the active attempt or launch: %+v", activeAttempt)
		}
		var automatic bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from workflow_task_slots
				where issue_key = $1 and task_key like 'generated/production/%')
		`, rig.Issue.Key).Scan(&automatic); err != nil || automatic {
			t.Fatalf("import created an automatic tester: %t, %v", automatic, err)
		}
	}
	apitest.CheckImportReceipt(t, importPlan(), importID, planID, 1)
	var savedRole *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select contents #>> '{plan,production_check_role}' from workflow_task_imports where issue_key = $1
	`, rig.Issue.Key).Scan(&savedRole); err != nil || savedRole != nil {
		t.Fatalf("a new import did not discard the retired plan role: %v, %v", savedRole, err)
	}
	checkRetainedWork()
	apitest.SeedExec(t, rig.Database, "retain the retired field in a pre-upgrade import receipt", `
		update workflow_task_imports set contents = jsonb_set(contents, '{plan,production_check_role}', '"tester"')
		where issue_key = $1
	`, rig.Issue.Key)
	apitest.CheckImportReceipt(t, importPlan(), importID, planID, 0)
	delete(plan, "production_check_role")
	apitest.CheckImportReceipt(t, importPlan(), importID, planID, 0)
	checkRetainedWork()
	plan["generation"] = 3
	apitest.WantStatus(t, "a different generation must still be refused", importPlan(), http.StatusConflict)
}

func TestTaskCutoverStartsFromBaseAfterACarriedTaskWithoutACommit(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 2,
			"tasks": []map[string]any{
				{"id": "a", "role": "implementer", "merges": false},
				{"id": "x", "role": "implementer", "needs": []string{"a"}, "merges": false},
			},
		},
		"attempts":                 []map[string]any{},
		"completed_without_commit": []string{"a"},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
	if snapshot := rig.Snapshot(t); len(snapshot.Attempts) != 0 {
		t.Fatalf("carrying a completed task created a worker attempt: %+v", snapshot.Attempts)
	}
	team := uuid.NewString()
	apitest.WantStatus(t, "a completed task cannot start again", rig.Call(t, http.MethodPost, "/tasks/a/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "a"))), http.StatusConflict)
	attempt := rig.Take(t, "x", team)
	var joins int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempt_inputs
		where issue_key = $1 and attempt = $2`, rig.Issue.Key, attempt).Scan(&joins); err != nil || joins != 0 {
		t.Fatalf("the successor needs no join inputs and starts from its base: inputs %d, error %v", joins, err)
	}
}

func TestTaskCutoverImportRollsBackOnALateMismatchedReport(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	seed := rig.Snapshot(t)
	worker := rig.Worker(t, "session-0123456789abcdef")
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
	apitest.WantStatus(t, "refuse a report in the wrong attempt after creating its plan and launch",
		rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body(uuid.NewString())), http.StatusConflict)
	missing := rig.Snapshot(t)
	if missing.Revision != seed.Revision || len(missing.Plan.Tasks) != 0 || len(missing.Attempts) != 0 {
		t.Fatalf("refused import left plan or attempt rows: %+v", missing)
	}
	var launches, reports int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_launches where issue_key = $1),
		(select count(*) from workflow_run_reports where issue_key = $1)`, issue).Scan(&launches, &reports); err != nil || launches != 0 || reports != 0 {
		t.Fatalf("failed import has %d launch and %d report rows, query error %v", launches, reports, err)
	}
	first := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body(attemptID))
	apitest.CheckImportReceipt(t, first, importID, planID, 1)
	written := rig.Snapshot(t)
	replay := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body(attemptID))
	apitest.CheckImportReceipt(t, replay, importID, planID, 0)
	snapshot := rig.Snapshot(t)
	if snapshot.Revision != written.Revision {
		t.Fatalf("exact retry changed issue revision from %d to %d", written.Revision, snapshot.Revision)
	}
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != attemptID || snapshot.Attempts[0].Report == nil ||
		snapshot.Attempts[0].Report.ID != receiptID || snapshot.Attempts[0].Report.Session != worker.Token {
		t.Fatalf("converted report and session are absent from the single attempt: %+v", snapshot.Attempts)
	}
	var waits, notices int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_array_length(contents->'waits'), jsonb_array_length(contents->'notices')
		from workflow_task_imports where issue_key = $1 and import_id = $2::uuid`, issue, importID).Scan(&waits, &notices); err != nil || waits != 1 || notices != 1 {
		t.Fatalf("exact retry left %d waits and %d notices, want one each, query error %v", waits, notices, err)
	}
}

func TestTaskCutoverImportRecoversAnExactReplayAndRefusesChangedEvidence(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
		},
		"attempts": []map[string]any{{"id": attemptID, "task": "check", "team_run": teamID, "current": true}},
	}
	before := rig.Snapshot(t)
	foreign := testserver.OutageByItsDaemon(t, rig.RouteTour, rig.Project(t), nil).As
	apitest.WantStatus(t, "another project's daemon cannot import this public issue's workflow",
		rig.Call(t, http.MethodPut, "/workflow/import", foreign, body), http.StatusForbidden)
	if rejected := rig.Snapshot(t); rejected.Revision != before.Revision || len(rejected.Attempts) != len(before.Attempts) || len(rejected.Plan.Tasks) != len(before.Plan.Tasks) {
		t.Fatalf("the refused import changed the source workflow: before %+v, after %+v", before, rejected)
	}
	first := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	apitest.CheckImportReceipt(t, first, importID, planID, 1)
	revision := rig.Snapshot(t).Revision
	replay := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	apitest.CheckImportReceipt(t, replay, importID, planID, 0)
	changed := apitest.WithFields(body, map[string]any{"attempts": []map[string]any{
		{"id": uuid.NewString(), "task": "check", "team_run": teamID, "current": true},
	}})
	apitest.WantStatus(t, "a changed replay cannot replace the converted attempt",
		rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, changed), http.StatusConflict)
	kept := rig.Snapshot(t)
	if kept.Revision != revision || len(kept.Attempts) != 1 || kept.Attempts[0].ID != attemptID {
		t.Fatalf("after import replays, snapshot revision = %d and attempts = %+v; want revision %d and only %s",
			kept.Revision, kept.Attempts, revision, attemptID)
	}
}

func TestAnImportedPositionalAttestationKeepsItsOriginalAttemptNumber(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	const place = "/attestations/1/check/check/1"
	write := map[string]any{
		"step": attemptID, "entry": 0, "attempt": 7, "verdict": "pass",
		"source_head": apitest.TaskWorkflowHead, "read_head": apitest.TaskWorkflowHead,
	}
	initial := apitest.DecodeBody[model.AttestationRecord](t, apitest.WantStatus(t, "record a positional attestation before cutover",
		rig.Call(t, http.MethodPut, place, rig.Daemon, write), http.StatusOK))
	if initial.Attempt != 7 {
		t.Fatalf("the original attestation did not retain its positional ordinal: %+v", initial)
	}
	imported := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
		},
		"attempts": []map[string]any{{"id": attemptID, "task": "check", "team_run": teamID,
			"current": true, "legacy_task": "check", "legacy_place": 1}},
	})
	apitest.CheckImportReceipt(t, imported, importID, planID, 1)
	read := func() []model.AttestationRecord {
		t.Helper()
		return apitest.DecodeBody[model.IssueAttestations](t, apitest.WantStatus(t, "read the positional attestation after cutover",
			rig.Call(t, http.MethodGet, "/attestations", testserver.TourPerson("alice"), nil), http.StatusOK)).Attestations
	}
	if rows := read(); len(rows) != 1 || rows[0].Attempt != 7 || rows[0].Step != attemptID {
		t.Errorf("cutover renumbered the existing positional attestation: %+v", rows)
	}
	replayed := apitest.DecodeBody[model.AttestationRecord](t, apitest.WantStatus(t, "deliver the positional request as saved before cutover",
		rig.Call(t, http.MethodPut, place, rig.Daemon, write), http.StatusOK))
	if replayed.Attempt != 7 || replayed.Step != attemptID || !replayed.WrittenAt.Equal(initial.WrittenAt) {
		t.Errorf("the saved positional request changed its record after cutover: %+v", replayed)
	}
	var runs int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_nodes
		where kind = $1 and attributes->>'issue' = $2 and attributes->>'run' = $3`,
		workflowstore.KindAttestationRun, rig.Issue.Key, attemptID).Scan(&runs); err != nil || runs != 1 {
		t.Errorf("the saved positional request created a different per-run key after cutover: %d runs, err %v", runs, err)
	}
}

func TestNativeAttestationAfterAnImportWithoutPriorAttempts(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{
			"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
		},
		"attempts": nil,
	}), importID, planID, 1)
	step := rig.Take(t, "check", team)
	rig.Confirm(t, step, team, rig.Worker(t, "session-after-empty-attestation-import"))
	const path = "/pull-request-attestations/1/check/check/1/acme/widgets/42"
	body := map[string]any{
		"step": step, "entry": 0, "attempt": 1, "verdict": "pass",
		"source_head": apitest.TaskWorkflowHead, "read_head": apitest.TaskWorkflowHead,
	}
	written := apitest.DecodeBody[model.AttestationRecord](t, apitest.WantStatus(t, "record the first native attestation after cutover",
		rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
	if written.Attempt != 1 || written.Step != step || written.PullRequest == nil || *written.PullRequest != 42 {
		t.Fatalf("the native attestation did not retain the launched Step and its pull: %+v", written)
	}
	read := apitest.DecodeBody[model.IssueAttestations](t, apitest.WantStatus(t, "read the first native attestation after cutover",
		rig.Call(t, http.MethodGet, "/attestations", rig.Daemon, nil), http.StatusOK))
	if len(read.Attestations) != 1 || !reflect.DeepEqual(read.Attestations[0], written) {
		t.Fatalf("the list did not answer the same native attestation: %+v", read)
	}
}

func TestTaskCutoverImportKeepsAReportAcceptedDuringTheUpgrade(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue, attempt, binding := rig.Issue.Key, uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	rig.WriteStep(t, rig.Issue, attempt, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))))
	apitest.WantStatus(t, "bind the original step launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind,
		rig.Daemon, report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	facts := report.Facts{Summary: "Worked during the upgrade", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept a report on the old binding",
		rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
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
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
	current := rig.Snapshot(t).Attempts
	if len(current) != 1 || current[0].ID != attempt || current[0].Report == nil ||
		current[0].Report.ID != accepted.ID || current[0].Report.HandoffID != accepted.HandoffID ||
		current[0].Decision != "pass" || !current[0].Report.Facts.SameAs(facts) {
		t.Fatalf("import did not settle the existing receipt %s on the same attempt: %+v", accepted.ID, current)
	}
	replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the earlier submission on the imported binding",
		rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if replayed.ID != accepted.ID || replayed.HandoffID != accepted.HandoffID {
		t.Fatalf("the original launch returned another receipt after import: %+v", replayed)
	}
}

func TestReportReplayKeepsItsOriginalAnswerAfterSignedImport(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue, attempt, binding := rig.Issue.Key, uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	rig.WriteStep(t, rig.Issue, attempt, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))))
	path := "/runs/" + attempt
	apitest.WantStatus(t, "bind the launch for durable reports",
		rig.Call(t, http.MethodPut, path+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
			report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)

	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "Work kept across the signed import", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}}
	key := uuid.NewString()
	send := func(caller testserver.TourCaller) *httptest.ResponseRecorder {
		return rig.Serve(rig.ReportRequest(t, attempt, caller, submission, key))
	}
	first := apitest.WantStatus(t, "accept the original worker report", send(worker), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, first)
	if accepted.ID == "" || accepted.Status != report.Accepted || accepted.HandoffID == "" ||
		first.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Fatalf("original report = %+v, key = %q, want the accepted report and returned key", accepted, first.Header().Get(contracts.IdempotencyKeyHeader))
	}

	importID, planID := uuid.NewString(), uuid.NewString()
	input := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "change", "role": "implementer", "merges": false}}},
		"attempts": []map[string]any{{"id": attempt, "task": "change", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "retired": true,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/change"}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 1)
	readCurrent := func(t *testing.T) {
		t.Helper()
		current := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the current exact report",
			rig.Call(t, http.MethodGet, path+"/reports/"+accepted.ID, worker, nil), http.StatusOK))
		if current.Status != report.Historical || current.ID != accepted.ID || current.HandoffID != accepted.HandoffID {
			t.Fatalf("current exact report = %+v, want the original report now historical", current)
		}
	}
	readCurrent(t)
	wrongWorker := rig.Worker(t, "session-fedcba9876543210")
	apitest.WantStatus(t, "refuse another session before disclosing the saved reply", send(wrongWorker), http.StatusForbidden)
	removed, err := rig.Database.Pool.Exec(t.Context(), `delete from request_keys where idempotency_key = $1`, key)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("expire the ordinary key before replay: %v (%v)", removed, err)
	}
	retry := apitest.WantStatus(t, "recover the original report answer after the import", send(worker), http.StatusOK)
	if retry.Body.String() != first.Body.String() || retry.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("replay after signed import = %s, want original accepted answer %s", retry.Body.String(), first.Body.String())
	}
	readCurrent(t)

	t.Run("recover the original acceptance under a fresh key", func(t *testing.T) {
		freshKey := uuid.NewString()
		request := func(caller testserver.TourCaller) *httptest.ResponseRecorder {
			return rig.Serve(rig.ReportRequest(t, attempt, caller, submission, freshKey))
		}
		apitest.WantStatus(t, "refuse a different session on the fresh key", request(wrongWorker), http.StatusForbidden)
		apitest.WantStatus(t, "refuse a different session reading the exact receipt",
			rig.Call(t, http.MethodGet, path+"/reports/"+accepted.ID, wrongWorker, nil), http.StatusForbidden)
		fresh := apitest.WantStatus(t, "recover the acceptance under the fresh key", request(worker), http.StatusOK)
		if fresh.Body.String() != first.Body.String() || fresh.Header().Get(contracts.IdempotencyKeyHeader) != freshKey {
			t.Errorf("fresh key after signed import returned %s, want original accepted answer %s", fresh.Body.String(), first.Body.String())
		}
		readCurrent(t)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
			where issue_key = $1 and run_id = $2`, issue, attempt); count != 1 {
			t.Errorf("the original and fresh keys left %d receipts, want one", count)
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from events
			where issue_key = $1 and type = $2 and payload->>'run' = $3`, issue, report.Event, attempt); count != 1 {
			t.Errorf("the original and fresh keys left %d acceptance events, want one", count)
		}
	})

	if _, err := rig.Database.Pool.Exec(t.Context(), `
		create table test_report_acceptance_after_claim (like workflow_run_report_acceptances);
		create function test_restore_report_acceptance_after_claim() returns trigger
		language plpgsql as $$
		begin
			insert into workflow_run_report_acceptances
			select kept.* from test_report_acceptance_after_claim kept
			where kept.key_owner = new.login and kept.request_key = new.idempotency_key;
			return new;
		end
		$$;
		create trigger test_restore_report_acceptance_after_claim after insert on request_keys
		for each row execute function test_restore_report_acceptance_after_claim();
	`); err != nil {
		t.Fatalf("install the post-claim visibility control: %v", err)
	}
	moved, err := rig.Database.Pool.Exec(t.Context(), `
		with hidden as (
			delete from workflow_run_report_acceptances where request_key = $1 returning *
		)
		insert into test_report_acceptance_after_claim select * from hidden`, key)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("hide the original answer until after the next key claim: %v (%v)", moved, err)
	}
	afterClaim := send(worker)
	if afterClaim.Code != http.StatusOK || afterClaim.Body.String() != first.Body.String() ||
		afterClaim.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("a report answer that became visible during the key claim returned %d %s, want the original accepted answer", afterClaim.Code, afterClaim.Body)
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); count != 0 {
		t.Fatalf("recovering the prior answer left %d transient keys, want none", count)
	}
}

func TestFirstSignedImportKeepsThePendingReportBinding(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue, attempt, binding := rig.Issue.Key, uuid.NewString(), uuid.NewString()
	importID, planID := uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	write := report.Submission{Launch: 1, BindingID: binding, Session: worker.Token,
		Facts: report.Facts{Summary: "Preserved work on the imported launch", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "change", "role": "implementer", "merges": false}}},
		"attempts": []map[string]any{{"id": attempt, "task": "change", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/change"}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)

	forwardedKey := key
	send := func() *httptest.ResponseRecorder {
		return rig.Serve(rig.ReportRequest(t, attempt, rig.Daemon, write, forwardedKey))
	}
	first := apitest.WantStatus(t, "forward the pending report on the first signed import's binding", send(), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, first)
	if !accepted.ForLaunch(issue, attempt, 1, worker.Token) || accepted.Status != report.Accepted || accepted.HandoffID == "" ||
		first.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Fatalf("the first imported report returned %+v", accepted)
	}
	forwardedKey = first.Header().Get(contracts.IdempotencyKeyHeader)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
	retry := apitest.WantStatus(t, "recover the same accepted report after replaying the import", send(), http.StatusOK)
	if retry.Body.String() != first.Body.String() || retry.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("retry %s with headers %v, want original receipt %s", retry.Body.String(), retry.Header(), first.Body.String())
	}
	write.Session = ""
	workerKey := uuid.NewString()
	direct := apitest.WantStatus(t, "the imported worker can submit under its own credential",
		rig.Serve(rig.ReportRequest(t, attempt, worker, write, workerKey)), http.StatusOK)
	returned := direct.Header().Get(contracts.IdempotencyKeyHeader)
	if returned != workerKey || direct.Body.String() != first.Body.String() {
		t.Fatalf("direct report = %s under key %q, want the same report under %q", direct.Body, returned, workerKey)
	}
	repeated := apitest.WantStatus(t, "the imported worker can retry under its returned key",
		rig.Serve(rig.ReportRequest(t, attempt, worker, write, returned)), http.StatusOK)
	if repeated.Body.String() != direct.Body.String() || repeated.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("worker retry = %s with headers %v, want original receipt %s", repeated.Body, repeated.Header(), direct.Body)
	}
}

func TestTaskCutoverImportKeepsAWaitWithoutSelectingAPlan(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	contract, workflowRoute := testserver.NewTourContract(t), rig.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow")
	readWorkflow := func(caller testserver.TourCaller) legion.IssueWorkflowReadForTest {
		t.Helper()
		response := apitest.WantStatus(t, "read the question's workflow", rig.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		contract.Hold(t, workflowRoute, response)
		return apitest.DecodeBody[legion.IssueWorkflowReadForTest](t, response)
	}
	architect := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, apitest.TourSession)
	asked := apitest.WantStatus(t, "record the original question", rig.Call(t, http.MethodPost, "/asks", architect, map[string]any{
		"question": "Which version ships?", "actor": map[string]string{"kind": "session", "id": apitest.TourSession},
	}), http.StatusCreated)
	contract.Hold(t, rig.RequireMounted(t, http.MethodPost, "/issues/{key}/asks"), asked)
	ask := apitest.DecodeBody[displaymodel.AskCreatedV2](t, asked)
	before := readWorkflow(architect).People
	if len(before.Asks) != 1 || before.Asks[0].ID != ask.ID || before.Asks[0].State != "open" || len(before.Waits) != 0 {
		t.Fatalf("need one original unanswered question without its imported wait: %+v", before)
	}
	waitID, importID := uuid.NewString(), uuid.NewString()
	input := map[string]any{"import_id": importID, "attempts": []any{},
		"person_wait": map[string]any{"id": waitID, "ask_id": ask.ID, "ask_revision": before.Asks[0].Revision}}
	imported := apitest.WantStatus(t, "import the wait without a plan", rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), http.StatusOK)
	repeated := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input)
	apitest.CheckImportReceipt(t, repeated, importID, "", 0)
	importRoute := rig.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/import")
	for _, response := range []*httptest.ResponseRecorder{imported, repeated} {
		contract.Hold(t, importRoute, response)
		if receipt := apitest.DecodeBody[workflowstore.TaskWorkflowImportReceipt](t, response); receipt.ID != importID || receipt.Plan != "" {
			t.Fatalf("receipt = %+v, want import %s and no plan", receipt, importID)
		}
	}
	got := readWorkflow(architect).People
	if len(got.Asks) != 1 || got.Asks[0].ID != ask.ID || got.Asks[0].Answered != nil ||
		len(got.Waits) != 1 || got.Waits[0].ID != waitID || got.Waits[0].AskRevision != before.Asks[0].Revision ||
		got.Waits[0].AskID != ask.ID || !got.Waits[0].Current || got.Waits[0].Answered != nil {
		t.Fatalf("import replaced the question, lost its wait, or selected work: %+v", got)
	}
	var declared string
	var whole bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select payload::text, payload = jsonb_build_object('wait_id', $2::text, 'ask_id', $3::text, 'ask_revision', $4::int)
		from events where issue_key = $1 and type = 'workflow.wait.declared'
	`, rig.Issue.Key, waitID, ask.ID, before.Asks[0].Revision).Scan(&declared, &whole); err != nil || !whole {
		t.Fatalf("the import recorded the declaration %s (%v), want wait %s on the original question alone", declared, err, waitID)
	}
	workflow := readWorkflow(testserver.TourPerson("alice"))
	if workflow.Plan != nil && len(workflow.Plan.Tasks) != 0 || len(workflow.Attempts) != 0 {
		t.Fatalf("importing the original question's wait selected tasks or created attempts on %s: %+v", rig.Issue.Key, workflow)
	}
	t.Logf("issue %s kept unanswered question %s and wait %s with no task attempt", rig.Issue.Key, ask.ID, waitID)
}

func TestTaskCutoverImportKeepsTheSelectedVersionAndSplitTaskText(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const original = "Read the pinned input.\n\nInclude the exact revision."
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#audit}\n"+original+"\n:::\n")
	apitest.WantStatus(t, "write an unselected revision", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/artifacts/"+document.ID+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "Read the pinned input.", "with": "Read the new input."},
		}}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "read the newer artifact version", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v2/artifacts/"+document.ID+"/versions/2", nil, "alice"), http.StatusOK)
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
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
	snapshot := apitest.DecodeBody[struct {
		Plan model.PlanRecord `json:"plan"`
	}](t, apitest.WantStatus(t, "read the imported task instructions", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	plan := snapshot.Plan
	if plan.ID != planID || plan.ArtifactID == nil || *plan.ArtifactID != document.ID || plan.Version == nil ||
		*plan.Version != 1 || len(plan.Tasks) != 2 || plan.Tasks[0].ID != "audit" || plan.Tasks[0].BlockID != blockID ||
		plan.Tasks[1].ID != "converted-audit-review" || plan.Tasks[0].Text != original || plan.Tasks[1].Text != original {
		t.Fatalf("imported plan = %+v, want both original task identities and the selected version's text", plan)
	}
}

func TestTaskCutoverImportKeepsUnmarkedPlanInOneTask(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const original = "## Change\nUse the pinned input.\n\n## Proof\nInclude the exact revision."
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", original+"\n")
	apitest.WantStatus(t, "write an unselected revision of the old plan", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/artifacts/"+document.ID+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "Use the pinned input.", "with": "Use the new input."},
		}}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "read the unselected revision", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v2/artifacts/"+document.ID+"/versions/2", nil, "alice"), http.StatusOK)
	importID, planID, attemptID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-retained-implementer")
	input := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1, "tasks": []map[string]any{
				{"id": "default", "role": "implementer", "text": original},
			}},
		"attempts": []map[string]any{{"id": attemptID, "task": "default", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/default"}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 1)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 0)
	type slot struct {
		Key       string `json:"key"`
		Attempt   string `json:"attempt"`
		Cancelled bool   `json:"cancelled"`
		Ready     bool   `json:"ready"`
	}
	type workflow struct {
		Plan     model.PlanRecord  `json:"plan"`
		Slots    []slot            `json:"tasks"`
		Attempts []json.RawMessage `json:"attempts"`
	}
	read := func(what string) workflow {
		t.Helper()
		return apitest.DecodeBody[workflow](t, apitest.WantStatus(t, what, rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	running := []slot{{Key: "default/default", Attempt: attemptID}}
	got := read("read the converted one-task plan")
	if got.Plan.ID != planID || got.Plan.ArtifactID == nil || *got.Plan.ArtifactID != document.ID ||
		got.Plan.Version == nil || *got.Plan.Version != 1 || got.Plan.PlanGroup != "owner" ||
		len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "default" || got.Plan.Tasks[0].BlockID != "" ||
		got.Plan.Tasks[0].Text != original || len(got.Attempts) != 1 || !reflect.DeepEqual(got.Slots, running) {
		t.Fatalf("issue %s lost its selected prose or assigned group, split the original task, or changed its running attempt: %+v", rig.Issue.Key, got)
	}
	const change, proof = "Use the pinned input.", "Include the exact revision."
	marked := "## Change\n\n:::plan_task{#default}\n" + change + "\n:::\n\n## Proof\n\n:::plan_task{#proof parent=\"dispatch://" +
		rig.Issue.Key + "/artifact/plan-md#b-default\"}\n" + proof + "\n:::\n"
	if uploaded := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", marked); uploaded.ID != document.ID {
		t.Fatalf("the architect's edit named document %s, want %s", uploaded.ID, document.ID)
	}
	apitest.WantStatus(t, "select the architect's marked sections", rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
		"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 3,
		"tasks": []map[string]any{{"id": "default", "role": "implementer"}},
	}), http.StatusOK)
	after := read("read the marked plan")
	if len(after.Plan.Tasks) != 1 || after.Plan.Tasks[0].ID != "default" || after.Plan.Tasks[0].BlockID != document.RefKey+"#default@3" ||
		after.Plan.Tasks[0].Text != change+"\n\n"+proof {
		t.Fatalf("the marked sections are not the one original task: %+v", after.Plan.Tasks)
	}
	var launches int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1`, rig.Issue.Key).Scan(&launches); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Slots, running) || len(after.Attempts) != 1 || launches != 1 {
		t.Fatalf("marking the sections replaced the running work or readied another launch: slots %+v, %d attempts, %d launches", after.Slots, len(after.Attempts), launches)
	}
}

func TestTaskCutoverKeepsTheEarlierStepRecordsReadable(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue, project := rig.Issue.Key, core.LegionProjectOfForTest(rig.Issue.Key)
	apitest.WantStatus(t, "record the earlier release's positional plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer"}}},
	}), http.StatusOK)
	built := apitest.StartRun(t, rig.Handler, project, issue, "default", "implementer", 1, 1, apitest.At(10))
	apitest.PutStepOK(t, rig.Handler, issue, built, map[string]any{"actor": apitest.DaemonSessionOf(project),
		"task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "result": "passed", "ended_at": apitest.At(20)})
	review := apitest.StartRun(t, rig.Handler, project, issue, "default", "reviewer", 2, 1, apitest.At(30))
	steps := func(what string) ([]model.StepRecord, []model.StepRecord) {
		t.Helper()
		page := apitest.DecodeBody[struct {
			Items []model.StepRecord `json:"items"`
		}](t, apitest.WantStatus(t, what, rig.Call(t, http.MethodGet, "/steps", testserver.TourPerson("alice"), nil), http.StatusOK))
		return apitest.StepsOf(t, rig.Handler, issue), page.Items
	}
	before, beforeV2 := steps("read the earlier release's steps")
	if len(before) != 2 || before[0].ID != built || before[0].Step != 1 || before[1].ID != review || before[1].Step != 2 {
		t.Fatalf("the fixture's step records are %+v, want the implementer at place 1 and the reviewer at place 2", before)
	}
	var reviewTask string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue).Scan(&reviewTask); err != nil {
		t.Fatal(err)
	}
	importID, planID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-retained-reviewer")
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "default", "role": "implementer", "type": "implementation", "merges": false},
			{"id": reviewTask, "role": "reviewer", "type": "review", "needs": []string{"default"}, "merges": false},
		}},
		"completed_without_commit": []string{"default"},
		"attempts": []map[string]any{{"id": review, "task": reviewTask, "team_run": team, "current": true,
			"legacy_task": "default", "legacy_place": 2,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/" + reviewTask}}}}},
	}), importID, planID, 1)
	after, afterV2 := steps("read the steps after the import")
	if !reflect.DeepEqual(after, before) || !reflect.DeepEqual(afterV2, beforeV2) {
		t.Fatalf("the import changed the earlier step records:\nbefore %+v\nafter  %+v\nv2 before %+v\nv2 after  %+v", before, after, beforeV2, afterV2)
	}
}

func TestTaskCutoverImportedPlanTextPreservesAttemptsAndCancelledSlots(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
	const retained = "\n\nKeep the existing compatibility notes."
	const oldSteps, changedSteps = "implementer reviewer tester", "implementer critic tester"
	markdown := func(steps, brief string) string {
		return ":::plan_task{#build steps=\"" + steps + "\"}\n" + brief + "\n:::\n"
	}
	document := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", markdown(oldSteps, oldText))
	for i, body := range []string{markdown(changedSteps, oldText), markdown(oldSteps, newText),
		markdown(oldSteps, "Build the parser and explain the input format.")} {
		version := i + 2
		uploaded := testserver.UploadIssueDocument(t, rig.Handler, issue, "plan.md", body)
		if uploaded.ID != document.ID {
			t.Fatalf("upload version %d named a different document %s, want %s", version, uploaded.ID, document.ID)
		}
		saved := apitest.ReadVersionBlocks(t, rig.Handler, "/api/v2/artifacts/"+document.ID+"/versions/"+strconv.Itoa(version)+"?include=blocks")
		if block := apitest.OnlyBlock(t, saved, "plan_task"); saved.Number != version || block.ID != "build" || strings.TrimSpace(saved.Markdown) != strings.TrimSpace(body) {
			t.Fatalf("saved version %d = %+v, want the uploaded work block and markdown %q", version, saved, body)
		}
	}

	planID, importID, attemptID, teamRun := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-retained-reviewer")
	var reviewID, testID string
	err := rig.Database.Pool.QueryRow(t.Context(), `select
		'converted-' || md5(jsonb_build_array($1::text, 1, 'build', 2)::text),
		'converted-' || md5(jsonb_build_array($1::text, 1, 'build', 3)::text)`, issue).Scan(&reviewID, &testID)
	if err != nil {
		t.Fatalf("derive the converted positional task IDs: %v", err)
	}
	imported := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1, "tasks": []map[string]any{
				{"id": "build", "role": "implementer", "type": "implementation", "text": oldText, "merges": false},
				{"id": reviewID, "role": "reviewer", "type": "review", "needs": []string{"build"}, "text": oldText + retained, "merges": false},
				{"id": testID, "role": "tester", "type": "testing", "needs": []string{reviewID}, "text": oldText, "merges": false},
			}},
		"attempts": []map[string]any{{
			"id": attemptID, "task": reviewID, "legacy_task": "build", "legacy_place": 2,
			"team_run": teamRun, "current": true, "model": "provider/retained-model",
			"launches": []map[string]any{{
				"number": 1, "session": worker.Token, "agent_key": "retained-agent", "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/" + reviewID},
			}},
		}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, imported), importID, planID, 1)
	updated, err := rig.Database.Pool.Exec(t.Context(), `update workflow_task_slots set cancelled = true, cancel_reason = 'already cancelled'
		where issue_key = $1 and task_key = $2`, issue, "default/"+testID)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("seed the converted cancelled slot: %v (%v)", updated, err)
	}
	type snapshot struct {
		Plan     model.PlanRecord  `json:"plan"`
		Attempts []json.RawMessage `json:"attempts"`
		Slots    []json.RawMessage `json:"tasks"`
		Revision int64             `json:"revision"`
	}
	read := func() snapshot {
		t.Helper()
		return apitest.DecodeBody[snapshot](t, apitest.WantStatus(t, "read the imported plan and attempts", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	put := func(from, to int, caller testserver.TourCaller) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+planID, caller, map[string]any{
			"source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "previous_version": from, "version": to, "tasks": []any{},
		})
	}
	before := read()
	if len(before.Attempts) != 1 || before.Plan.Version == nil || *before.Plan.Version != 1 {
		t.Fatalf("the fixture did not import version 1 with a live attempt: %+v", before)
	}
	apitest.WantStatus(t, "role edit refused", put(1, 2, rig.Daemon), http.StatusBadRequest)
	apitest.WantStatus(t, "unauthorized edit refused", put(1, 3, testserver.TourPerson("alice")), http.StatusForbidden)
	if got := read(); !reflect.DeepEqual(got, before) {
		t.Fatalf("a refusal changed the imported workflow: before %+v, after %+v", before, got)
	}
	type custody struct {
		Task    string `json:"task"`
		TaskKey string `json:"task_key"`
		Attempt string `json:"attempt"`
		State   string `json:"state"`
	}
	type receipt struct {
		model.PlanRecord
		Attempts []custody `json:"attempts"`
	}
	first := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "prose edit selected", put(1, 3, rig.Daemon), http.StatusOK))
	running := custody{Task: reviewID, TaskKey: "default/" + reviewID, Attempt: attemptID, State: "running"}
	if !reflect.DeepEqual(first.Attempts, []custody{running}) {
		t.Errorf("authorized selection receipt attempts = %+v, want %+v", first.Attempts, running)
	}
	after := read()
	want := before.Plan
	want.Tasks = append([]model.PlanTask(nil), before.Plan.Tasks...)
	want.Version = new(3)
	want.TextEditBaseVersion = new(1)
	for i := range want.Tasks {
		want.Tasks[i].Text = newText
		if want.Tasks[i].ID == reviewID {
			want.Tasks[i].Text += retained
		}
	}
	if !reflect.DeepEqual(after.Plan, want) || !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.Slots, before.Slots) {
		t.Fatalf("prose edit should keep the original graph, live attempt and slots: selected %+v, attempts %s, slots %s",
			after.Plan, after.Attempts, after.Slots)
	}
	var cancelled bool
	var reason string
	err = rig.Database.Pool.QueryRow(t.Context(), `select cancelled, cancel_reason from workflow_task_slots
		where issue_key = $1 and task_key = $2`, issue, "default/"+testID).Scan(&cancelled, &reason)
	if err != nil || !cancelled || reason != "already cancelled" {
		t.Fatalf("the prose edit reopened or changed the cancelled slot: cancelled %t, reason %q, error %v", cancelled, reason, err)
	}
	replayed := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "same edit can be retried", put(1, 3, rig.Daemon), http.StatusOK))
	if !reflect.DeepEqual(replayed.PlanRecord, want) || !reflect.DeepEqual(replayed.Attempts, []custody{running}) {
		t.Errorf("authorized replay returned %+v, want the exact selection and running attempt %+v", replayed, running)
	}
	apitest.WantStatus(t, "an unauthorized replay cannot read custody", put(1, 3, testserver.TourPerson("alice")), http.StatusForbidden)
	apitest.WantStatus(t, "the unselected material version did not write this receipt", put(2, 3, rig.Daemon), http.StatusConflict)
	apitest.WantStatus(t, "older basis cannot replace the selected version", put(1, 4, rig.Daemon), http.StatusConflict)
	if got := read(); !reflect.DeepEqual(got, after) {
		t.Fatalf("retry or stale edit changed the selected workflow: before %+v, after %+v", after, got)
	}
	retired, err := rig.Database.Pool.Exec(t.Context(), `update workflow_run_launches set retired = true
		where issue_key = $1 and run_id = $2::uuid and launch = 1 and not retired`, issue, attemptID)
	if err != nil || retired.RowsAffected() != 1 {
		t.Fatalf("retire the launch before replay: %v (%v)", retired, err)
	}
	waiting := running
	waiting.State = "waiting"
	reply := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "replay after retiring the launch", put(1, 3, rig.Daemon), http.StatusOK))
	if !reflect.DeepEqual(reply.PlanRecord, want) || !reflect.DeepEqual(reply.Attempts, []custody{waiting}) {
		t.Errorf("replay after retiring the launch = %+v, want the exact selection and waiting attempt %+v", reply, waiting)
	}

	hidden := testserver.DefaultDependencyIssue(t, rig.RouteTour)
	apitest.SeedExec(t, rig.Database, "bind a task of the plan to a child of another project", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,1,child_issue}', to_jsonb($2::text)) where id = $1`, planID, hidden.Issue.Key)
	makeSightProjectPrivate(t, rig.RouteTour, core.LegionProjectOfForTest(hidden.Issue.Key))
	for _, edit := range []struct {
		what     string
		from, to int
	}{{"the repeat of the edit", 1, 3}, {"an edit", 3, 4}} {
		answer := apitest.WantStatus(t, edit.what, put(edit.from, edit.to, rig.Daemon), http.StatusOK).Body.String()
		if strings.Contains(answer, hidden.Issue.Key) {
			t.Errorf("%s names the child %s to a daemon that does not see it: %s", edit.what, hidden.Issue.Key, answer)
		}
		if stored := read().Plan.Tasks[1].ChildIssue; stored != hidden.Issue.Key {
			t.Errorf("after %s the plan binds the child %q, want %s", edit.what, stored, hidden.Issue.Key)
		}
	}
	var event string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload::text from events where payload->>'issue' = $1 and type = $2 order by id desc limit 1`,
		issue, model.PlanRecordedEventType).Scan(&event); err != nil || !strings.Contains(event, hidden.Issue.Key) {
		t.Errorf("the event of the edit is %s (%v), want the whole plan with the child %s", event, err, hidden.Issue.Key)
	}
}

func TestImportedPositionalPlanCannotCancelToEmpty(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work steps=\"implementer\"}\nBuild the parser.\n:::\n", "Retire the parser implementation.")
	planID, importID := uuid.NewString(), uuid.NewString()
	imported := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": doc, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "type": "implementation", "text": "Build the parser.", "merges": false}},
		},
		"attempts": []any{},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, imported), importID, planID, 1)
	before := readTaskWorkflowOf(t, rig)
	if before.Plan == nil || !before.Plan.TaskForm() || len(before.Plan.Tasks) != 1 || before.Plan.Tasks[0].Role != "implementer" {
		t.Fatalf("the imported positional task must have a converted runtime role: %+v", before.Plan)
	}
	response := rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
		"source": "owner", "plan_group": "owner", "generation": 1,
		"artifact_id": doc, "version": 2, "tasks": []any{},
		"cancellations": []map[string]string{{"task": "work", "reason": "Retire the parser implementation."}},
	})
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, response); !strings.Contains(detail, "selected plan document") ||
		!strings.Contains(detail, "task-form") {
		t.Fatalf("the refusal must identify the positional document: %s", response.Body)
	}
	after := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) {
		t.Fatalf("refusing the positional cancellation changed the plan or task: %+v", after)
	}
}

func TestKeyedImportedPlanTextReplayChecksTheCurrentHolder(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
	document := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
	apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
	team := testserver.ActivateTaskTeam(t, rig)
	readCustody := func() *workflowstore.TaskSlot {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the current plan holder",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	}
	custody := readCustody()
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("fixture did not take a plan attempt: %+v", custody)
	}
	planID, importID, attemptID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-retained-implementer")
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
		"attempts": []map[string]any{{"id": attemptID, "task": "build", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/build"}}}}},
	}), importID, planID, 1)
	const oldSession, newSession = "session-architect", "session-architect-replacement"
	key := uuid.NewString()
	put := func(session, requestKey, invocation string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.RequestFor(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
			"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{},
			"artifact_id": document.ID, "previous_version": 1, "version": 2,
			"plan_attempt": custody.Attempt, "architect_session": session,
		})
		if requestKey != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
		}
		if invocation != "" {
			request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
			request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		}
		return rig.Serve(request)
	}
	first := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select edited text with a key", put(oldSession, key, ""), http.StatusOK))
	if first.Version == nil || *first.Version != 2 || len(first.Attempts) != 1 || first.Attempts[0].Attempt != attemptID {
		t.Fatalf("the first keyed write did not return the expected selected revision and running custody: %+v", first)
	}
	again := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "authorized holder can replay with the same key", put(oldSession, key, ""), http.StatusOK))
	if !reflect.DeepEqual(again, first) {
		t.Fatalf("same holder got %+v from the keyed retry, want %+v", again, first)
	}
	const invocation = "plan-text-edit"
	stepped := apitest.WantStatus(t, "the holder sends the edit as a step", put(oldSession, key, invocation), http.StatusOK)
	repeated := apitest.WantStatus(t, "the holder repeats the step", put(oldSession, key, invocation), http.StatusOK)
	if apitest.Replayed(stepped) || !apitest.Replayed(repeated) || !reflect.DeepEqual(apitest.DecodeBody[model.PlanRecord](t, repeated), first) {
		t.Fatalf("the step answered %s and its repeat %s with headers %v, want one stored step of the selection %+v", stepped.Body, repeated.Body, repeated.Header(), first)
	}
	before, err := core.CurrentTaskArchitectForTest(t.Context(), rig.Database.Pool, issue)
	if err != nil || before != oldSession {
		t.Fatalf("the original proven holder was %q (%v), want %q", before, err, oldSession)
	}
	apitest.WantStatus(t, "replace the architect without releasing plan custody",
		rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": newSession}},
		}), http.StatusOK)
	after, err := core.CurrentTaskArchitectForTest(t.Context(), rig.Database.Pool, issue)
	if got := readCustody(); err != nil || after != newSession || after == before || got == nil || got.Attempt != custody.Attempt {
		t.Fatalf("failed to replace the proven holder while keeping its attempt: before %q, after %q (%v), slot %+v", before, after, err, got)
	}
	apitest.WantStatus(t, "the old holder cannot replay without a key", put(oldSession, "", ""), http.StatusForbidden)
	t.Run("a keyed receipt cannot bypass the replaced holder", func(t *testing.T) {
		apitest.WantStatus(t, "the old holder cannot replay with its original key", put(oldSession, key, ""), http.StatusForbidden)
	})
	t.Run("a stored step cannot bypass the replaced holder", func(t *testing.T) {
		apitest.WantStatus(t, "the old holder cannot replay its step", put(oldSession, key, invocation), http.StatusForbidden)
	})
	apitest.WantStatus(t, "the replacement holder can obtain the exact selection", put(newSession, "", ""), http.StatusOK)
}

func TestOrdinaryPlanWritesStillUseKeyedReplay(t *testing.T) {
	for _, tt := range []struct {
		name string
		task map[string]any
	}{
		{"native", map[string]any{"id": "work", "role": "implementer"}},
		{"legacy", map[string]any{"id": "work", "steps": []string{"implementer"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			path, key := "/plans/"+uuid.NewString(), uuid.NewString()
			put := func() *httptest.ResponseRecorder {
				request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, map[string]any{
					"source": "default", "generation": 1, "tasks": []any{tt.task},
				})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "first keyed plan write", put(), http.StatusOK))
			replay := apitest.WantStatus(t, "same key replays the ordinary plan write", put(), http.StatusOK)
			if !apitest.Replayed(replay) || !reflect.DeepEqual(first, apitest.DecodeBody[model.PlanRecord](t, replay)) {
				t.Fatalf("ordinary plan retry did not return the keyed receipt: %v %s", replay.Header(), replay.Body)
			}
		})
	}
}

func TestTaskCutoverContinuesOriginalTesterOnce(t *testing.T) {
	for _, competing := range []bool{false, true} {
		t.Run("native-take-first="+strconv.FormatBool(competing), func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
			original := map[string]any{
				"import_id": imported,
				"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
						{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, original), imported, plan, 1)
			worker := rig.Worker(t, "session-0123456789abcdef")
			const agent = "legion-leg-leg-1-tester"
			namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))
			run := uuid.NewSHA1(namespace, []byte(issue+"/1/default/step/2/1"))
			rig.WriteStep(t, rig.Issue, run.String(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))),
				map[string]any{"role": "tester", "type": "testing", "agent": agent}))
			binding := uuid.NewSHA1(run, []byte("launch/1")).String()
			launch := map[string]any{"number": 1, "session": worker.Token, "binding_id": binding, "agent_key": agent,
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": apitest.TaskWorkflowHead}}
			attempt := map[string]any{"id": run.String(), "task": "default", "team_run": team, "current": true,
				"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart,
				"launches": []map[string]any{launch}}
			body := map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": attempt}
			put := func(b map[string]any) *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, b)
			}
			if competing {
				winner := rig.Take(t, "default", team)
				before := rig.Snapshot(t)
				apitest.WantStatus(t, "a native take already won", put(body), http.StatusConflict)
				if got := rig.Snapshot(t); !reflect.DeepEqual(before, got) {
					t.Fatalf("continuation replaced native attempt %s: %+v", winner, got)
				}
			} else {
				apitest.WantStatus(t, "a different team cannot continue", put(apitest.WithFields(body, map[string]any{
					"attempt": apitest.WithFields(attempt, map[string]any{"team_run": uuid.NewString()}),
				})), http.StatusConflict)
				apitest.CheckImportReceipt(t, put(body), imported, plan, 1)
				apitest.CheckImportReceipt(t, put(body), imported, plan, 0)
				changed := apitest.WithFields(attempt, map[string]any{"launches": []map[string]any{apitest.WithFields(launch, map[string]any{"session": "another-session"})}})
				apitest.WantStatus(t, "another session cannot replay the continuation", put(apitest.WithFields(body, map[string]any{"attempt": changed})), http.StatusConflict)
				facts := report.Facts{Summary: "Test passed", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"}
				first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "original tester reports", rig.Submit(t, run.String(), binding, worker, facts), http.StatusOK))
				replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "same tester retries", rig.Submit(t, run.String(), binding, worker, facts), http.StatusOK))
				if first.ID == "" || first.ID != replay.ID || first.Session != worker.Token || first.Launch != 1 || first.Run != run.String() {
					t.Fatalf("continuation lost the tester's report: %+v, %+v", first, replay)
				}
				apitest.CheckImportReceipt(t, put(body), imported, plan, 0)
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, original), imported, plan, 0)
		})
	}
}

func TestTaskCutoverContinuationRequiresTheExactImplementation(t *testing.T) {
	t.Parallel()
	for mode, tester := range map[string]testserver.EarlierTester{
		"live": testserver.TesterRunning, "earlier pass": testserver.TesterPassed,
		"native winner": testserver.TesterRunning, "empty plan": testserver.TesterWithEmptyPlan,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			actor := rig.Worker(t, "session-0123456789abcdef")
			continuation := testserver.PrepareTaskContinuation(t, rig, actor.Token, tester)
			attempt := continuation.Attempt
			launch := attempt["launches"].([]map[string]any)[0]
			place := launch["placement"].(map[string]any)
			put := func(a map[string]any) *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, continuation.Body(a))
			}
			if mode == "native winner" {
				rig.Take(t, attempt["task"].(string), attempt["team_run"].(string))
				before := rig.Snapshot(t)
				apitest.WantStatus(t, "native winner", put(attempt), http.StatusConflict)
				if !reflect.DeepEqual(before, rig.Snapshot(t)) {
					t.Fatal("the native winner lost custody")
				}
				return
			}
			apitest.WantStatus(t, "foreign team", put(apitest.WithFields(attempt, map[string]any{"team_run": uuid.NewString()})), http.StatusConflict)
			apitest.WantStatus(t, "stale parent", put(apitest.WithFields(attempt, map[string]any{"inputs": []map[string]any{{"attempt": uuid.NewString(), "attests": true}}})), http.StatusConflict)
			for _, changed := range []map[string]any{{"revision": "abcdabcdabcdabcdabcdabcdabcdabcdabcdabcd"}, {"workspace": "worktree"}, {"place_key": "another"}} {
				wrong := apitest.WithFields(launch, map[string]any{"placement": apitest.WithFields(place, changed)})
				apitest.WantStatus(t, "wrong placement", put(apitest.WithFields(attempt, map[string]any{"launches": []map[string]any{wrong}})), http.StatusConflict)
			}
			if report, ok := attempt["report"].(map[string]any); ok {
				apitest.WantStatus(t, "changed earlier report", put(apitest.WithFields(attempt, map[string]any{"report": apitest.WithFields(report, map[string]any{"body": "different"})})), http.StatusConflict)
				unborn := apitest.NextIssueKey(t, rig.Database, core.LegionProjectOfForTest(issue))
				apitest.WantStatus(t, "another issue's report", put(apitest.WithFields(attempt, map[string]any{"report": apitest.WithFields(report, map[string]any{"issue": unborn})})), http.StatusConflict)
			}
			apitest.CheckImportReceipt(t, put(attempt), continuation.Import, continuation.Plan, 1)
			apitest.CheckImportReceipt(t, put(attempt), continuation.Import, continuation.Plan, 0)
			if continuation.Handoff != "" {
				var saved, session string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select handoff_id::text, session from workflow_run_reports join workflow_run_launches
					using (issue_key,run_id,launch) where issue_key = $1 and run_id = $2`, issue, attempt["id"]).Scan(&saved, &session); err != nil || saved != continuation.Handoff || session != actor.Token {
					t.Fatalf("saved handoff %q and worker %q, want %q and %q: %v", saved, session, continuation.Handoff, actor.Token, err)
				}
			}
		})
	}
}

// An import whose task sends an empty list of dependency inputs says what one that leaves the list out
// says, so each is a retry of the other: it answers the saved receipt and writes nothing. A list that
// holds an input is another import, which is refused 409 RUN_REPORT_CONFLICT and writes nothing.
func TestTaskCutoverImportTakesAnEmptyInputListAsAnOmittedOne(t *testing.T) {
	t.Parallel()
	empty := map[string]any{"dependency_inputs": []any{}}
	for _, tc := range []struct {
		name         string
		first, other map[string]any
	}{
		{name: "the empty list first", first: empty},
		{name: "the omitted list first", other: empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			send := func(inputs map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				task := apitest.WithFields(map[string]any{"id": "work", "role": "implementer", "merges": false}, inputs)
				return rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
					"import_id": importID,
					"plan":      map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{task}},
					"attempts":  []map[string]any{{"id": attemptID, "task": "work", "team_run": teamID, "current": true}},
				})
			}
			apitest.CheckImportReceipt(t, send(tc.first), importID, planID, 1)
			imported := rig.Snapshot(t)
			apitest.CheckImportReceipt(t, send(tc.first), importID, planID, 0)
			apitest.CheckImportReceipt(t, send(tc.other), importID, planID, 0)
			apitest.RequireRefused(t, send(map[string]any{"dependency_inputs": []any{
				map[string]any{"issue": rig.Issue.Key, "task_key": "default/earlier", "attempt": uuid.NewString()},
			}}), http.StatusConflict, "RUN_REPORT_CONFLICT")
			if after := rig.Snapshot(t); !reflect.DeepEqual(after, imported) {
				t.Fatalf("the retries and the refused import changed the workflow:\nbefore %+v\nafter  %+v", imported, after)
			}
		})
	}
}

// An import whose task holds dependency inputs other than the ones Dispatch computes for it is
// stored, with the attempt that holds the task, but that attempt cannot launch: the workflow reads
// it as not ready to launch, and its first launch is refused 409 RUN_REPORT_CONFLICT with no launch
// written. Control: the same import with the inputs Dispatch computes launches.
func TestTaskCutoverImportedAttemptWithOtherDependencyInputsDoesNotLaunch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale bool
	}{
		{name: "an input at another revision", stale: true},
		{name: "control: the inputs Dispatch computes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tour, waiting, computed := computedQualifiedNeed(t)
			inputs := slices.Clone(computed)
			if tc.stale {
				inputs[0].Revision = strings.Repeat("a", 40)
			}
			issue := tour.Issue(t)
			consumer := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			importID, planID, team, attempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			body := map[string]any{
				"import_id": importID,
				"plan": map[string]any{
					"id": planID, "source": "default", "generation": 2,
					"tasks": []map[string]any{{"id": "waiting", "role": "implementer", "merges": false,
						"needs": *waiting.Needs, "qualified_needs": waiting.QualifiedNeeds, "dependency_inputs": inputs}},
				},
				"attempts": []map[string]any{{"id": attempt, "task": "waiting", "team_run": team, "current": true}},
			}
			apitest.CheckImportReceipt(t, consumer.Call(t, http.MethodPut, "/workflow/import", consumer.Daemon, body), importID, planID, 1)
			stored := apitest.TaskAttemptIn(t, *testserver.ReadDependencyWorkflow(t, consumer).TaskWorkflow, attempt)
			if !reflect.DeepEqual(stored.Definition.DependencyInputs, inputs) {
				t.Fatalf("premise: the imported attempt holds inputs %+v, want the %+v the import sent", stored.Definition.DependencyInputs, inputs)
			}
			consumer.RequireLaunchReady(t, attempt, !tc.stale)
			worker := consumer.Worker(t, "session-imported-waiting")
			launch := consumer.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, consumer.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": consumer.LaunchRevision(t, attempt),
			})
			if !tc.stale {
				apitest.WantStatus(t, "launch the imported attempt that holds the computed inputs", launch, http.StatusOK)
				return
			}
			apitest.RequireRefused(t, launch, http.StatusConflict, "RUN_REPORT_CONFLICT")
			var launches int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2::uuid`,
				issue.Key, attempt).Scan(&launches); err != nil || launches != 0 {
				t.Fatalf("the refused launch left %d launches of %s (%v), want none", launches, attempt, err)
			}
		})
	}
}

func computedQualifiedNeed(t *testing.T) (*testserver.RouteTour, workflowstore.PlanTask, []report.TaskDependencyResult) {
	t.Helper()
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	team := uuid.NewString()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the prerequisite", producer.Call(t, http.MethodPost,
		"/tasks/"+testserver.SelectedDependencyTaskPath(t, producer, "work")+"/take", producer.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), producer.Revision(t, "work"))), http.StatusOK))
	worker := producer.Worker(t, "session-imported-prerequisite")
	binding := producer.Confirm(t, grant.Attempt, team, worker)
	apitest.WantStatus(t, "accept the prerequisite's result", producer.Submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Completed prerequisite", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)

	twin := testserver.NewDependencyPlanIssue(t, tour, "waiting")
	apitest.WantStatus(t, "select the qualified prerequisite on the twin", tour.Serve(twin.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("waiting", producer.Need("work")))), http.StatusOK)
	computed := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, twin.TaskWorkflowRig).TaskWorkflow, "waiting")
	if !computed.Ready || len(computed.DependencyInputs) != 1 {
		t.Fatalf("premise: Dispatch computes %+v for the twin's task, want one ready input", computed)
	}
	selected, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, twin.Issue.Key)
	if err != nil || selected == nil {
		t.Fatalf("read the twin's selected plan: %+v, %v", selected, err)
	}
	for _, task := range selected.Tasks {
		if task.ID == "waiting" && task.Needs != nil && len(task.QualifiedNeeds) == 1 {
			return tour, task, computed.DependencyInputs
		}
	}
	t.Fatalf("premise: the twin's selected plan %+v has no task waiting with one resolved qualified need", selected.Tasks)
	return nil, workflowstore.PlanTask{}, nil
}

// TestAnImportOfAttemptsThatFollowEachOtherEnds imports two unreported attempts of one task, each
// naming the other as its previous attempt. The import takes them, as it checks only that an
// attempt and its previous attempt share the task, and the import and the read after it end: each
// walk over a task's earlier attempts stops at an attempt it has already passed. The read keeps
// each previous attempt as the import named it.
func TestAnImportOfAttemptsThatFollowEachOtherEnds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	importID, planID, team, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
		"attempts": []map[string]any{
			{"id": first, "task": "check", "team_run": team, "current": true, "previous_attempt": second},
			{"id": second, "task": "check", "team_run": team, "previous_attempt": first},
		},
	}), importID, planID, 1)
	w := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.Workflow(t)
	if a, b := apitest.TaskAttemptIn(t, w, first), apitest.TaskAttemptIn(t, w, second); a.Previous != second || b.Previous != first {
		t.Fatalf("the read names %q before %s and %q before %s, want each attempt before the other", a.Previous, first, b.Previous, second)
	}
}
