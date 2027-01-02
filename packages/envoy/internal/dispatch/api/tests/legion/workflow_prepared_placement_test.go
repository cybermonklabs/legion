//go:build testhooks

package legion_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const preparedPlacementTask = "d"
const preparedPlacementNumber = 47

type preparedPlacementFixture struct {
	testserver.TaskWorkflowRig
	body                            map[string]any
	queued                          map[string]any
	importID, planID, attempt, team string
	want                            report.Placement
}

func newPreparedPlacementFixture(t *testing.T) preparedPlacementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(apitest.PreparedFixtureRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.PreparedFixtureRepo)
	f := preparedPlacementFixture{
		TaskWorkflowRig: rig, importID: uuid.NewString(), planID: uuid.NewString(), attempt: uuid.NewString(), team: uuid.NewString(),
		want: report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: apitest.PreparedFixtureRepo,
			Revision: preparedFixtureHead, PullRequest: preparedPlacementNumber},
	}
	source := uuid.NewString()
	worker := rig.Worker(t, "session-prepared-input")
	f.queued = map[string]any{
		"id": f.attempt, "task": preparedPlacementTask, "team_run": f.team, "current": true,
		"inputs": []map[string]any{{"attempt": source, "attests": false}}, "prepared_placement": f.want,
	}
	f.body = map[string]any{
		"import_id": f.importID,
		"plan": map[string]any{"id": f.planID, "source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "i", "role": "implementer", "merges": false},
			{"id": preparedPlacementTask, "role": "reviewer", "merges": false, "needs": []string{"i"},
				"repository": apitest.PreparedFixtureRepo, "pull_request": preparedPlacementNumber},
		}},
		"attempts": []map[string]any{{
			"id": source, "task": "i", "team_run": f.team, "current": true, "legacy_task": "i", "legacy_place": 1, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(),
				"placement": report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: apitest.PreparedFixtureRepo}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": rig.Issue.Key, "run": source, "launch": 1,
				"session": worker.Token, "status": report.Applied, "summary": "Implemented the input", "commit": apitest.PreparedFixtureI},
		}, f.queued},
	}
	return f
}

func (f preparedPlacementFixture) importWorkflow(t *testing.T, events int) {
	t.Helper()
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, f.body), f.importID, f.planID, events)
}

func (f preparedPlacementFixture) savedImport(t *testing.T) string {
	t.Helper()
	var contents string
	if err := f.Database.Pool.QueryRow(t.Context(), `select contents::text from workflow_task_imports where issue_key = $1`, f.Issue.Key).Scan(&contents); err != nil {
		t.Fatalf("read the immutable import for %s: %v", f.Issue.Key, err)
	}
	return contents
}

func (f preparedPlacementFixture) readAttempt(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	got := apitest.DecodeBody[struct {
		Attempts []map[string]json.RawMessage `json:"attempts"`
	}](t,
		apitest.WantStatus(t, "read the imported workflow", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	var prepared map[string]json.RawMessage
	for _, attempt := range got.Attempts {
		var id string
		if err := json.Unmarshal(attempt["id"], &id); err != nil {
			t.Fatal(err)
		}
		if id == f.attempt {
			prepared = attempt
			continue
		}
		if _, exists := attempt["prepared_placement"]; exists {
			t.Errorf("other attempt %s carries the prepared placement for %s", id, f.attempt)
		}
	}
	if prepared != nil {
		return prepared
	}
	t.Fatalf("workflow omitted imported attempt %s", f.attempt)
	return nil
}

func (f preparedPlacementFixture) launchCount(t *testing.T, want int) {
	t.Helper()
	var got int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
		f.Issue.Key, f.attempt).Scan(&got); err != nil || got != want {
		t.Fatalf("attempt %s has %d launch rows (error %v), want %d", f.attempt, got, err, want)
	}
}

func (f preparedPlacementFixture) binding(t *testing.T) report.Binding {
	t.Helper()
	return report.Binding{TeamRun: f.team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, f.attempt),
		Repository: apitest.PreparedFixtureRepo, Revision: preparedFixtureHead, PullRequest: preparedPlacementNumber}
}

func (f preparedPlacementFixture) observePull(t *testing.T, repository, head, state string, owner *string, attributed bool) {
	t.Helper()
	repositoryID, pullID := apitest.TestPullIDs(apitest.PreparedFixtureRepo, preparedPlacementNumber)
	f.observePullWithIDs(t, repository, head, state, owner, attributed, repositoryID, pullID)
}

func (f preparedPlacementFixture) observePullWithIDs(t *testing.T, repository, head, state string, owner *string, attributed bool, repositoryID, pullID int64) {
	t.Helper()
	at := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
		Repo: apitest.PreparedFixtureRepo, Number: preparedPlacementNumber, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key + ".d",
		PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: "main", State: state, IssueKey: owner, AttributionComplete: attributed, AttributionSource: "branch",
		VerifiedHeadRepository: repository, EventAt: &at, CheckedAt: &at, URL: "https://github.com/acme/widgets/pull/47",
	}); err != nil {
		t.Fatal(err)
	}
}

func (f preparedPlacementFixture) observePullEvent(t *testing.T) {
	t.Helper()
	placement := f.want
	placement.RepositoryID, placement.PullID = apitest.TestPullIDs(placement.Repository, placement.PullRequest)
	at := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
		Repo: placement.Repository, Number: placement.PullRequest, HeadSHA: placement.Revision, HeadRef: "legion/" + f.Issue.Key + ".d",
		PullRepositoryID: placement.RepositoryID, PullRequestID: placement.PullID, BaseRef: "main", State: "open",
		IssueKey: &f.Issue.Key, AttributionComplete: true, AttributionSource: "branch",
		VerifiedHeadRepository: placement.Repository, EventAt: &at, FromEvent: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", placement.Repository, placement.PullRequest),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedPlacementImportRoundTrip(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.importWorkflow(t, 1)
	f.launchCount(t, 0)
	contents := f.savedImport(t)
	var saved struct {
		Attempts []struct {
			ID        string            `json:"id"`
			Placement *report.Placement `json:"prepared_placement"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal([]byte(contents), &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Attempts) != 2 || saved.Attempts[0].Placement != nil || saved.Attempts[1].ID != f.attempt ||
		saved.Attempts[1].Placement == nil || *saved.Attempts[1].Placement != f.want {
		t.Fatalf("frozen import lacks the queued attempt's exact placement: %s", contents)
	}
	var placement *report.Placement
	read := f.readAttempt(t)
	if err := json.Unmarshal(read["prepared_placement"], &placement); err != nil || placement == nil || *placement != f.want {
		t.Fatalf("workflow placement = %s (error %v), want %+v", read["prepared_placement"], err, f.want)
	}
	f.importWorkflow(t, 0)
	changed := f.want
	changed.Revision = preparedMovedHead
	f.queued["prepared_placement"] = changed
	apitest.WantStatus(t, "refuse a changed placement on the same import", f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, f.body), http.StatusConflict)
	if got := f.savedImport(t); got != contents {
		t.Fatalf("replaying the import changed its frozen contents from %s to %s", contents, got)
	}
	f.launchCount(t, 0)
}

func TestPreparedPlacementArchivedImportOmitsField(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	delete(f.queued, "prepared_placement")
	f.importWorkflow(t, 1)
	before := f.savedImport(t)
	f.importWorkflow(t, 0)
	if _, exists := f.readAttempt(t)["prepared_placement"]; exists || strings.Contains(before, `"prepared_placement"`) || before != f.savedImport(t) {
		t.Fatalf("an import that omitted prepared placement changed shape: %s", before)
	}
	f.launchCount(t, 0)
}

func TestImportedReviewKeepsItsReviewIDAndLaunchPlacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		current bool
		// relaunched adds a later launch of the same attempt, which supersedes the review's launch.
		relaunched bool
		// applied means the review stands as the attempt's pass. Otherwise R34 keeps it history
		// only, with no decision and no defect.
		applied bool
	}{
		{name: "current", current: true, applied: true},
		{name: "archived"},
		{name: "superseded launch", current: true, relaunched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			delete(f.queued, "prepared_placement")
			plan := f.body["plan"].(map[string]any)
			plan["tasks"].([]map[string]any)[1]["attests"] = []string{"i"}
			const legacyReviewID = 438
			worker := f.Worker(t, "session-imported-reviewer")
			handoff := apitest.HandoffIDOf(t, apitest.WantCreated(t, "write the legacy review handoff",
				apitest.PostHandoff(t, f.Handler, f.Issue.Key, "review", `{"summary":"Reviewed the change"}`)))
			pull := report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest}
			source := f.body["attempts"].([]map[string]any)[0]
			source["launches"].([]map[string]any)[0]["agent_key"] = "implementer"
			sourceReport := source["report"].(map[string]any)
			sourceReport["commit"], sourceReport["pull_request"] = f.want.Revision, pull
			f.queued["current"] = tc.current
			f.queued["legacy_task"], f.queued["legacy_place"], f.queued["legacy_review_id"] = "d", 1, legacyReviewID
			f.queued["inputs"] = []map[string]any{{"attempt": source["id"], "attests": true}}
			imported := []map[string]any{{
				"number": 1, "session": worker.Token, "retired": true,
				"binding_id": uuid.NewString(), "agent_key": "reviewer", "placement": f.want,
			}}
			if tc.relaunched {
				relaunch := f.Worker(t, "session-relaunched-reviewer")
				imported = append(imported, map[string]any{
					"number": 2, "session": relaunch.Token, "retired": true,
					"binding_id": uuid.NewString(), "agent_key": "reviewer", "placement": f.want,
				})
			}
			f.queued["launches"] = imported
			review := uuid.NewString()
			f.queued["report"] = map[string]any{
				"id": review, "issue": f.Issue.Key, "run": f.attempt, "launch": 1,
				"session": worker.Token, "status": report.Historical, "summary": "Reviewed the change",
				"verdict": "pass", "commit": f.want.Revision, "pull_request": pull,
				"handoff_id": handoff, "handoff_version": 1,
			}
			f.observePull(t, f.want.Repository, f.want.Revision, "open", &f.Issue.Key, true)
			f.importWorkflow(t, 1)
			frozen := f.savedImport(t)
			f.importWorkflow(t, 0)
			got := f.readAttempt(t)
			var reviewID int
			if err := json.Unmarshal(got["legacy_review_id"], &reviewID); err != nil || reviewID != legacyReviewID {
				t.Fatalf("workflow legacy review = %s (%v), want %d", got["legacy_review_id"], err, legacyReviewID)
			}
			var launches []struct {
				Number    int               `json:"number"`
				Placement *report.Placement `json:"placement"`
			}
			if err := json.Unmarshal(got["launches"], &launches); err != nil || len(launches) != len(imported) ||
				launches[0].Number != 1 || launches[0].Placement == nil || *launches[0].Placement != f.want {
				t.Fatalf("workflow launch placement = %s (%v), want launch 1 at %+v", got["launches"], err, f.want)
			}
			if _, found := got["prepared_placement"]; found || f.savedImport(t) != frozen {
				t.Fatal("readback or replay changed the archived import")
			}
			if tc.applied && string(got["decision"]) != `"pass"` {
				t.Fatalf("valid current legacy review has decision %s, want pass", got["decision"])
			}
			var state, decision string
			var defects int
			if err := f.Database.Pool.QueryRow(t.Context(), `select r.state, coalesce(r.task_decision, ''),
				(select count(*) from workflow_task_defects d where d.issue_key = r.issue_key)
				from workflow_run_reports r where r.issue_key = $1 and r.run_id = $2::uuid and r.id = $3::uuid`,
				f.Issue.Key, f.attempt, review).Scan(&state, &decision, &defects); err != nil {
				t.Fatalf("read the imported review receipt %s: %v", review, err)
			}
			wantState, wantDecision := report.Historical, ""
			if tc.applied {
				wantState, wantDecision = report.Applied, "pass"
			}
			if state != wantState || decision != wantDecision || defects != 0 {
				t.Fatalf("review receipt %s is %s with decision %q and %d defects, want %s with decision %q and no defect",
					review, state, decision, defects, wantState, wantDecision)
			}
			if tc.applied {
				var standing report.Receipt
				if err := json.Unmarshal(got["report"], &standing); err != nil || standing.ID != review || standing.Status != report.Applied {
					t.Fatalf("workflow report = %s (%v), want applied review %s", got["report"], err, review)
				}
				return
			}
			if _, found := got["report"]; found {
				t.Fatalf("history-only review stands as the attempt's report: %s", got["report"])
			}
			if _, found := got["decision"]; found {
				t.Fatalf("history-only review has decision %s", got["decision"])
			}
		})
	}
}

// R34 on import: the undecided report of an attempt that no longer holds its task stays history
// only, with no decision and no defect, while the current attempt's decided report keeps its state.
// Red control: remove the !attempt.Current branch in settleImportedRunReports; the superseded
// receipt keeps the imported applied state and the state check fails.
func TestImportedReportOfASupersededAttemptStaysHistory(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	delete(f.queued, "prepared_placement")
	old := f.Worker(t, "session-superseded-implementer")
	superseded, oldReport := uuid.NewString(), uuid.NewString()
	source := f.body["attempts"].([]map[string]any)[0]
	f.body["attempts"] = append([]map[string]any{{
		"id": superseded, "task": "i", "team_run": f.team, "current": false,
		"launches": []map[string]any{{"number": 1, "session": old.Token, "retired": true, "binding_id": uuid.NewString(),
			"placement": report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.PreparedFixtureRepo}}},
		"report": map[string]any{"id": oldReport, "issue": f.Issue.Key, "run": superseded, "launch": 1,
			"session": old.Token, "status": report.Applied, "summary": "Implemented an earlier version", "commit": apitest.PreparedFixtureI},
	}}, f.body["attempts"].([]map[string]any)...)
	f.importWorkflow(t, 1)
	f.importWorkflow(t, 0)
	receipt := func(run, id string) (string, string) {
		t.Helper()
		var state, decision string
		if err := f.Database.Pool.QueryRow(t.Context(), `select state, coalesce(task_decision, '') from workflow_run_reports
			where issue_key = $1 and run_id = $2::uuid and id = $3::uuid`, f.Issue.Key, run, id).Scan(&state, &decision); err != nil {
			t.Fatalf("read the imported receipt %s: %v", id, err)
		}
		return state, decision
	}
	if state, decision := receipt(superseded, oldReport); state != report.Historical || decision != "" {
		t.Fatalf("superseded attempt's receipt %s is %s with decision %q, want %s with no decision", oldReport, state, decision, report.Historical)
	}
	if defects := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_defects where issue_key = $1`, f.Issue.Key); defects != 0 {
		t.Fatalf("the imported history recorded %d defects, want none", defects)
	}
	current := source["report"].(map[string]any)["id"].(string)
	if state, decision := receipt(source["id"].(string), current); state != report.Applied || decision != "pass" {
		t.Fatalf("current attempt's receipt %s is %s with decision %q, want %s with pass", current, state, decision, report.Applied)
	}
}

func TestPreparedPlacementRefusesOutOfScopeImport(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"wrong_repository", "wrong_number", "abbreviated_revision", "zero_revision", "wrong_workspace",
		"wrong_place", "historical", "stopped", "already_bound", "already_reported", "wrong_plan_version"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			placement := f.want
			switch name {
			case "wrong_repository":
				placement.Repository = "acme/other"
			case "wrong_number":
				placement.PullRequest++
			case "abbreviated_revision":
				placement.Revision = placement.Revision[:12]
			case "zero_revision":
				placement.Revision = strings.Repeat("0", 40)
			case "wrong_workspace":
				placement.Workspace = "worktree"
			case "wrong_place":
				placement.PlaceKey += "/default/other"
			case "historical":
				f.queued["current"] = false
			case "stopped":
				f.body["stopped_tasks"] = []string{preparedPlacementTask}
			case "already_bound":
				f.queued["launches"] = []map[string]any{{"number": 1, "binding_id": uuid.NewString(), "placement": f.want}}
			case "already_reported":
				f.queued["report"] = map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": f.attempt, "launch": 1,
					"status": report.Applied, "summary": "Reported", "commit": preparedFixtureHead}
			case "wrong_plan_version":
				f.queued["plan_version"] = 1
			}
			f.queued["prepared_placement"] = placement
			apitest.WantStatus(t, "refuse an out-of-scope prepared import", f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, f.body), http.StatusConflict)
			f.launchCount(t, 0)
			var imports int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_imports where issue_key = $1`, f.Issue.Key).
				Scan(&imports); err != nil || imports != 0 {
				t.Fatalf("refused request wrote %d imports (error %v), want none", imports, err)
			}
		})
	}
}

func TestPreparedPlacementRequiresSignedObservationForFirstConfirmation(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = "tester"
	f.Github.RejectRequests(t)
	want := f.want
	want.RepositoryID, want.PullID = apitest.TestPullIDs(want.Repository, want.PullRequest)
	f.queued["prepared_placement"] = want
	f.importWorkflow(t, 1)
	binding := f.binding(t)
	path := "/runs/" + f.attempt + "/launches/1"
	ask := func() *httptest.ResponseRecorder {
		t.Helper()
		binding.ReadinessRevision = f.LaunchRevision(t, f.attempt)
		return f.Call(t, http.MethodPut, path, f.Daemon, binding)
	}
	checkPending := func() {
		t.Helper()
		apitest.RequireRefused(t, ask(), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
		f.launchCount(t, 0)
	}
	checkPending()
	f.observePull(t, want.Repository, want.Revision, "open", &f.Issue.Key, true)
	checkPending()

	f.observePullEvent(t)
	checkConfirmed := func(step string) {
		t.Helper()
		answer := apitest.WantStatus(t, step, ask(), http.StatusOK)
		if got := apitest.DecodeBody[report.Confirmation](t, answer); got.Placement == nil || *got.Placement != want {
			t.Fatalf("%s returned placement %+v, want %+v", step, got.Placement, want)
		}
		f.launchCount(t, 1)
	}
	checkConfirmed("confirm on the signed observation")
	apitest.SeedExec(t, f.Database, "remove signed evidence after saving the binding", `
		update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`,
		want.Repository, want.PullRequest)
	checkConfirmed("replay the saved confirmation")
}

func TestPreparedLaunchWithAReplacementRepositoryCannotAdoptIt(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.importWorkflow(t, 1)
	binding := f.binding(t)
	repositoryID, pullID := apitest.TestPullIDs(f.want.Repository, f.want.PullRequest)
	at := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
		Repo: f.want.Repository, Number: f.want.PullRequest, HeadSHA: f.want.Revision, HeadRef: "legion/" + f.Issue.Key + ".d",
		PullRepositoryID: repositoryID + 1, PullRequestID: pullID + 1, BaseRef: "main", State: "open",
		IssueKey: &f.Issue.Key, AttributionComplete: true, AttributionSource: "branch",
		VerifiedHeadRepository: f.want.Repository, EventAt: &at, FromEvent: true,
	}); err != nil {
		t.Fatal(err)
	}
	response := f.Call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding)
	f.launchCount(t, 0)
	apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
}

func TestPreparedReviewerFirstConfirmationStoresBothProvedIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		identified, opening bool
	}{
		{name: "missing imported IDs"},
		{name: "imported IDs", identified: true},
		{name: "identified opening pull", identified: true, opening: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			want := f.want
			want.RepositoryID, want.PullID = apitest.TestPullIDs(want.Repository, want.PullRequest)
			if tc.identified {
				f.queued["prepared_placement"] = want
			}
			if tc.opening {
				plan := f.body["plan"].(map[string]any)
				task := plan["tasks"].([]map[string]any)[1]
				delete(task, "needs")
				delete(f.queued, "inputs")
				plan["tasks"] = []map[string]any{task}
				f.body["attempts"] = []map[string]any{f.queued}
				apitest.SeedExec(t, f.Database, "record the issue's original opening pull", `
					update events set payload = jsonb_set(payload, '{opening_github_reference}',
						jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
							'repository_id', $4::bigint, 'pull_id', $5::bigint))
					where issue_key = $1 and type = 'issue.created'`,
					f.Issue.Key, want.Repository, want.PullRequest, want.RepositoryID, want.PullID)
			}
			f.importWorkflow(t, 1)
			f.observePullEvent(t)
			binding := f.binding(t)
			path := "/runs/" + f.attempt + "/launches/1" + apitest.DurableReportBind
			ask := func() *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, path, f.Daemon, binding)
			}
			check := func(description string) {
				t.Helper()
				confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, description, ask(), http.StatusOK))
				if confirmed.Placement == nil || *confirmed.Placement != want {
					t.Fatalf("placement = %+v, want %+v", confirmed.Placement, want)
				}
			}
			before := f.Github.Requests()
			check("confirm a prepared reviewer on the signed pull")
			binding.Session = f.Worker(t, "prepared-review-with-signed-identity").Token
			check("attach the reviewer to its exact binding")
			if calls := f.Github.Requests() - before; calls != 0 {
				t.Fatalf("confirming and attaching the prepared reviewer made %d GitHub requests, want zero", calls)
			}
			var saved report.Placement
			if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.attempt).Scan(&saved); err != nil || saved != want {
				t.Fatalf("stored placement = %+v, want %+v (%v)", saved, want, err)
			}
			f.launchCount(t, 1)
		})
	}
}

func TestPreparedPlacementConfirmFirstLaunch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"absent", "matching", "moved", "closed", "foreign", "unattributed", "fork", "moved_under_another_spelling",
		"wrong_binding_head", "missing_binding_repository", "missing_binding_pull"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			f.importWorkflow(t, 1)
			f.launchCount(t, 0)
			binding := f.binding(t)
			issue := f.Issue.Key
			status := http.StatusConflict
			wantBase := ""
			const observedBase = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			recordBase := func(base string) {
				t.Helper()
				apitest.SeedExec(t, f.Database, "record the prepared pull's exact base", `
					update pull_request_heads
					set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number = $2`, apitest.PreparedFixtureRepo, preparedPlacementNumber, base)
			}
			switch name {
			case "absent":
				status = http.StatusServiceUnavailable
			case "matching":
				f.observePullEvent(t)
				recordBase(observedBase)
				wantBase = observedBase
				status = http.StatusOK
			case "moved":
				f.observePull(t, apitest.PreparedFixtureRepo, preparedMovedHead, "open", &issue, true)
			case "closed":
				f.observePull(t, apitest.PreparedFixtureRepo, preparedFixtureHead, "closed", &issue, true)
			case "foreign":
				other := f.RouteTour.Issue(t).Key
				f.observePull(t, apitest.PreparedFixtureRepo, preparedFixtureHead, "open", &other, true)
			case "unattributed":
				f.observePull(t, apitest.PreparedFixtureRepo, preparedFixtureHead, "open", nil, false)
			case "fork":
				f.observePull(t, "acme/fork", preparedFixtureHead, "open", &issue, true)
			case "moved_under_another_spelling":
				f.observePull(t, apitest.PreparedFixtureRepo, preparedMovedHead, "open", &issue, true)
				apitest.SeedExec(t, f.Database, "the row holds the moved pull under another spelling of the repository", `update pull_request_heads
					set repo = upper(repo) where repo = $1 and number = $2`, apitest.PreparedFixtureRepo, preparedPlacementNumber)
			case "wrong_binding_head":
				binding.Revision = preparedMovedHead
			case "missing_binding_repository":
				binding.Repository = ""
			case "missing_binding_pull":
				binding.PullRequest = 0
			}
			path := "/runs/" + f.attempt + "/launches/1"
			res := apitest.WantStatus(t, "confirm the prepared task launch", f.Call(t, http.MethodPut, path, f.Daemon, binding), status)
			if name == "absent" {
				apitest.RequireRefused(t, res, status, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				var heads, subjects int
				if err := f.Database.Pool.QueryRow(t.Context(), `select
					(select count(*) from pull_request_heads where lower(repo) = $1 and number = $2),
					(select count(*) from workflow_task_pull_requests where issue_key = $3)`,
					apitest.PreparedFixtureRepo, preparedPlacementNumber, issue).Scan(&heads, &subjects); err != nil || heads != 0 || subjects != 0 {
					t.Fatalf("refusal left %d pull heads and %d subject bindings (error %v), want none", heads, subjects, err)
				}
			}
			if status != http.StatusOK {
				f.launchCount(t, 0)
				return
			}
			want := f.want
			want.RepositoryID, want.PullID = apitest.TestPullIDs(want.Repository, want.PullRequest)
			assertPlacement := func() {
				t.Helper()
				got := apitest.DecodeBody[report.Confirmation](t, res)
				if got.Placement == nil || *got.Placement != want {
					t.Fatalf("launch placement = %+v, want %+v", got.Placement, want)
				}
				if got.ReviewBase != wantBase {
					t.Fatalf("prepared launch review base = %q, want %q", got.ReviewBase, wantBase)
				}
			}
			assertPlacement()
			f.launchCount(t, 1)
			recordBase(preparedMovedHead)
			binding.Session = f.Worker(t, "session-prepared-launch").Token
			wrong := binding
			wrong.BindingID = uuid.NewString()
			apitest.WantStatus(t, "refuse attaching a session with a different binding", f.Call(t, http.MethodPut, path, f.Daemon, wrong), http.StatusConflict)
			res = apitest.WantStatus(t, "attach a session to the original binding", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
			assertPlacement()
			res = apitest.WantStatus(t, "reconfirm the original session binding", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
			assertPlacement()
			f.observePull(t, apitest.PreparedFixtureRepo, preparedMovedHead, "open", &issue, true)
			apitest.WantStatus(t, "refuse reconfirmation after the exact observation moves", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusConflict)
			f.launchCount(t, 1)
		})
	}
}

func TestPreparedPlacementRefusalNamesThePullAndCause(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"repository proof", "head changed", "pull identity differs", "pull identity is incomplete"} {
		t.Run(cause, func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = "implementer"
			f.Github.RejectRequests(t)
			prepared := f.want
			prepared.RepositoryID, prepared.PullID = apitest.TestPullIDs(apitest.PreparedFixtureRepo, preparedPlacementNumber)
			f.queued["prepared_placement"] = prepared
			f.importWorkflow(t, 1)
			frozen := f.savedImport(t)
			binding := f.binding(t)
			path := "/runs/" + f.attempt + "/launches/1" + apitest.DurableReportBind
			repository, head, repoID, pullID := apitest.PreparedFixtureRepo, preparedFixtureHead, prepared.RepositoryID, prepared.PullID
			switch cause {
			case "repository proof":
				repository = "acme/fork"
			case "head changed":
				head = preparedMovedHead
			case "pull identity differs":
				pullID++
			}
			f.observePullWithIDs(t, repository, head, "open", &f.Issue.Key, true, repoID, pullID)
			if cause == "pull identity is incomplete" {
				apitest.SeedExec(t, f.Database, "retain the head without an identified and attributed observation", `
					update pull_request_heads set pull_repository_id = null, pull_request_id = null,
						issue_key = null, attribution_complete = false
					where repo = $1 and number = $2`, apitest.PreparedFixtureRepo, preparedPlacementNumber)
			}
			refused := f.Call(t, http.MethodPut, path, f.Daemon, binding)
			status, code := http.StatusConflict, "RUN_REPORT_CONFLICT"
			if cause == "pull identity is incomplete" {
				status, code = http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
			}
			apitest.RequireRefused(t, refused, status, code)
			_, reason := testserver.RefusalOf(t, refused)
			pull := fmt.Sprintf("pull request #%d", preparedPlacementNumber)
			if !strings.Contains(reason, pull) || !strings.Contains(reason, cause) {
				t.Errorf("refusal %q must name %q and %q", reason, pull, cause)
			}
			f.launchCount(t, 0)
			if f.savedImport(t) != frozen {
				t.Fatal("refused confirmation changed the prepared import")
			}

			f.observePullEvent(t)
			binding.ReadinessRevision = f.LaunchRevision(t, f.attempt)
			accepted := apitest.WantStatus(t, "confirm after Dispatch records the original pull",
				f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
			if got := apitest.DecodeBody[report.Confirmation](t, accepted); got.Placement == nil || *got.Placement != prepared {
				t.Fatalf("launch placement = %+v, want %+v", got.Placement, prepared)
			}
			f.launchCount(t, 1)
		})
	}
}

func TestPreparedPlacementKeepsTheIdentityOfItsFirstConfirmation(t *testing.T) {
	t.Parallel()
	repositoryID, pullID := apitest.TestPullIDs(apitest.PreparedFixtureRepo, preparedPlacementNumber)
	type identity struct{ repository, pull int64 }
	whole, repositoryAlone, pullAlone := identity{repositoryID, pullID}, identity{repository: repositoryID}, identity{pull: pullID}
	const conflict, pending = "RUN_REPORT_CONFLICT", "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
	for _, tc := range []struct {
		name, role               string
		imported, observed, want identity
		refusal                  string
		recheck                  bool
		renamed                  bool
		sealed                   bool
	}{
		{name: "import supplies both IDs", imported: whole, want: whole},
		{name: "observation supplies a missing pull ID", imported: repositoryAlone, observed: whole, want: whole, recheck: true},
		{name: "observation supplies a missing repository ID", imported: pullAlone, observed: whole, want: whole, recheck: true},
		{name: "observation supplies both missing IDs", observed: whole, want: whole, recheck: true},
		{name: "renamed observation supplies a missing repository ID", imported: pullAlone, observed: whole, want: whole, recheck: true, renamed: true},
		{name: "renamed observation supplies a missing pull ID", imported: repositoryAlone, observed: whole, want: whole, renamed: true},
		{name: "partial import without a repository ID waits", imported: pullAlone, refusal: pending},
		{name: "observed repository conflicts with the import", imported: identity{repository: repositoryID + 1}, observed: whole, refusal: conflict},
		{name: "observed pull conflicts with the import", imported: identity{pull: pullID + 1}, observed: whole, refusal: conflict},
		{name: "import supplies both IDs, after a launch that Dispatch never got", imported: whole, want: whole, sealed: true},
		{name: "observation supplies both missing IDs, after a launch that Dispatch never got", observed: whole, want: whole, recheck: true, sealed: true},
		{name: "observed pull conflicts with the import, after a launch that Dispatch never got", imported: identity{pull: pullID + 1}, observed: whole, refusal: conflict, sealed: true},
		{name: "a tester supplies a missing pull ID", role: "tester", imported: repositoryAlone, observed: whole, want: whole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = cmp.Or(tc.role, "implementer")
			f.Github.RejectRequests(t)
			prepared, want := f.want, f.want
			prepared.RepositoryID, prepared.PullID = tc.imported.repository, tc.imported.pull
			want.RepositoryID, want.PullID = tc.want.repository, tc.want.pull
			f.queued["prepared_placement"] = prepared
			f.importWorkflow(t, 1)
			binding := f.binding(t)
			observedRepo := apitest.PreparedFixtureRepo
			store := func(id identity) {
				t.Helper()
				apitest.SeedExec(t, f.Database, "seed the historical observation's IDs", `update pull_request_heads
					set pull_repository_id = nullif($4::bigint, 0), pull_request_id = nullif($5::bigint, 0),
						verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
					where repo = $1 and number = $2 and issue_key = $3`,
					observedRepo, preparedPlacementNumber, f.Issue.Key, id.repository, id.pull)
			}
			checkObservation := func(step string, id identity) {
				t.Helper()
				if got := apitest.CountRows(t, f.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4
					  and state = 'open' and attribution_complete
					  and pull_repository_id is not distinct from nullif($5::bigint, 0)
					  and pull_request_id is not distinct from nullif($6::bigint, 0)`,
					observedRepo, preparedPlacementNumber, f.Issue.Key, preparedFixtureHead, id.repository, id.pull); got != 1 {
					t.Fatalf("%s: found %d matching observations of %s#%d with IDs %+v, want one",
						step, got, observedRepo, preparedPlacementNumber, id)
				}
			}
			observe := func(id identity, fromEvent bool) {
				t.Helper()
				at := time.Now().UTC()
				head := delivery.PullRequestHead{
					Repo: observedRepo, Number: preparedPlacementNumber, HeadSHA: preparedFixtureHead, HeadRef: "legion/" + f.Issue.Key + ".d",
					PullRepositoryID: id.repository, PullRequestID: id.pull, FromEvent: fromEvent,
					BaseRef: "main", State: "open", IssueKey: &f.Issue.Key, AttributionComplete: true, AttributionSource: "branch",
					VerifiedHeadRepository: observedRepo, EventAt: &at, URL: fmt.Sprintf("https://github.com/%s/pull/%d", observedRepo, preparedPlacementNumber),
				}
				if !fromEvent {
					head.CheckedAt = &at
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, head); err != nil {
					t.Fatal(err)
				}
			}
			if tc.observed != (identity{}) {
				observe(tc.observed, false)
				checkObservation("before confirming the prepared launch", tc.observed)
			}
			launchNumber := uint64(1)
			launch := "/runs/" + f.attempt + "/launches/1"
			if tc.sealed {
				apitest.WantStatus(t, "seal the launch that Dispatch never got", f.Call(t, http.MethodDelete, launch+"?downgrade=true", f.Daemon, nil), http.StatusOK)
				launchNumber = 2
			}
			launch = fmt.Sprintf("/runs/%s/launches/%d", f.attempt, launchNumber)
			ask := func() *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, launch+apitest.DurableReportBind, f.Daemon, binding)
			}
			if tc.renamed {
				const renamed = "acme/widgets-renamed"
				apitest.SeedExec(t, f.Database, "record the observation under the new repository name and a different pull number", `
					update pull_request_heads set repo = $3::text, verified_head_repository = $3, number = $2::integer + 1,
						url = format('https://github.com/%s/pull/%s', $3::text, $2::integer + 1)
					where repo = $1 and number = $2`, apitest.PreparedFixtureRepo, preparedPlacementNumber, renamed)
				apitest.RequireRefused(t, ask(), http.StatusServiceUnavailable, pending)
				f.launchCount(t, 0)
				apitest.SeedExec(t, f.Database, "record that same pull ID at the assigned number", `
					update pull_request_heads set number = $2::integer, url = format('https://github.com/%s/pull/%s', repo, $2::integer)
					where repo = $1 and number = $2 + 1`, renamed, preparedPlacementNumber)
				observedRepo = renamed
			}
			confirm := func(step string, accepted bool) {
				t.Helper()
				if !accepted {
					apitest.RequireRefused(t, ask(), http.StatusConflict, conflict)
					return
				}
				response := apitest.WantStatus(t, step, ask(), http.StatusOK)
				if got := apitest.DecodeBody[report.Confirmation](t, response); got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s: launch placement = %+v, want %+v", step, got.Placement, want)
				}
				f.launchCount(t, 1)
			}
			if tc.refusal != "" {
				status := http.StatusConflict
				if tc.refusal == pending {
					status = http.StatusServiceUnavailable
				}
				apitest.RequireRefused(t, ask(), status, tc.refusal)
				f.launchCount(t, 0)
				return
			}
			observe(whole, true)
			confirm("confirm before the session starts", true)
			if !tc.recheck {
				return
			}
			worker := f.Worker(t, "session-prepared-identity")
			binding.Session = worker.Token
			confirm("attach the session", true)
			observe(identity{}, false)
			checkObservation("after the writer receives no IDs", identity{})
			confirm("repeat the same binding while the stored pull has no IDs", tc.imported == identity{} || tc.renamed)
			savedBinding := binding.BindingID
			binding.BindingID = uuid.NewString()
			confirm("refuse a different binding while the stored pull has no IDs", false)
			binding.BindingID = savedBinding

			facts := report.Facts{
				Summary: "Finished the prepared task", Commit: preparedFixtureHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.PreparedFixtureRepo, Number: preparedPlacementNumber,
					RepositoryID: repositoryID, PullID: pullID},
			}
			submit := func(key string) *httptest.ResponseRecorder {
				t.Helper()
				return f.Serve(f.ReportRequest(t, f.attempt, worker, report.Submission{Launch: launchNumber, BindingID: binding.BindingID, Facts: facts}, key))
			}
			checkReportEffects := func(step string, want int64) {
				t.Helper()
				var receipts, acceptances int64
				err := f.Database.Pool.QueryRow(t.Context(), `select count(distinct r.id), count(a.receipt_id)
					from workflow_run_reports r left join workflow_run_report_acceptances a on a.receipt_id = r.id
					where r.issue_key = $1 and r.run_id = $2`, f.Issue.Key, f.attempt).Scan(&receipts, &acceptances)
				if err != nil {
					t.Fatalf("%s: read prepared report effects: %v", step, err)
				}
				if receipts != want || acceptances != want {
					t.Fatalf("%s left %d receipts and %d durable acceptances, want %d each", step, receipts, acceptances, want)
				}
				t.Logf("%s: receipts=%d durable_acceptances=%d", step, receipts, acceptances)
			}
			checkOldNameAbsent := func(step string) {
				t.Helper()
				if tc.renamed && apitest.CountRows(t, f.Database, `select count(*) from pull_request_heads
					where lower(repo) = lower($1) and number = $2`, apitest.PreparedFixtureRepo, preparedPlacementNumber) != 0 {
					t.Fatalf("%s: renamed pull acquired an observation under the old repository name", step)
				}
			}
			key := uuid.NewString()
			expectPending := func(step string) {
				t.Helper()
				answer := submit(key)
				apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, pending)
				if apitest.Replayed(answer) {
					t.Fatalf("%s replayed an earlier refusal", step)
				}
				checkReportEffects(step, 0)
			}
			expectPending("report while the observation has no IDs")
			if tc.imported == pullAlone {
				observe(repositoryAlone, false)
				checkObservation("after the writer receives only a repository ID", identity{})
				store(repositoryAlone)
				checkObservation("seeded historical repository-only observation", repositoryAlone)
				expectPending("report while the historical observation has only the repository ID")
			}

			wrongPull := identity{repositoryID, pullID + 1}
			store(wrongPull)
			checkObservation("wrong pull control", wrongPull)
			if !tc.renamed {
				confirm("repeat it once the number names another pull", false)
			}
			apitest.RequireRefused(t, submit(uuid.NewString()), http.StatusConflict, conflict)
			checkReportEffects("report for the wrong pull", 0)
			store(identity{repositoryID + 1, pullID})
			if tc.renamed {
				expectPending("report while the renamed observation has a different repository ID")
			} else {
				confirm("repeat it once the name is another repository's", false)
			}

			if tc.imported == pullAlone {
				store(repositoryAlone)
				checkObservation("historical observation before the matching event", repositoryAlone)
			} else {
				store(identity{})
			}
			observe(whole, true)
			checkObservation("after the matching pull event", whole)
			confirm("repeat the same binding when the event supplies both IDs", true)
			checkReportEffects("matching event before retry", 0)
			checkOldNameAbsent("matching event before retry")

			response := apitest.WantStatus(t, "accept the same pending report after the matching event", submit(key), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, response)
			if pull := receipt.PullRequest; apitest.Replayed(response) || receipt.Status != report.Accepted || pull == nil ||
				pull.RepositoryID != repositoryID || pull.PullID != pullID {
				t.Fatalf("the prepared report is %+v, want a new acceptance with both IDs", receipt)
			}
			if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports
				where id = $1 and pull_repository_id = $2 and pull_request_id = $3`, receipt.ID, repositoryID, pullID); got != 1 {
				t.Fatalf("receipt %s did not store the exact original pair", receipt.ID)
			}
			checkReportEffects("acceptance of the pending prepared report", 1)
			checkOldNameAbsent("acceptance of the pending prepared report")
			replay := apitest.WantStatus(t, "replay the accepted prepared report", submit(key), http.StatusOK)
			if got := apitest.DecodeBody[report.Receipt](t, replay); !apitest.Replayed(replay) || got.ID != receipt.ID {
				t.Fatalf("retry returned receipt %s (replayed %t), want %s replayed", got.ID, apitest.Replayed(replay), receipt.ID)
			}
			checkReportEffects("replay of the accepted prepared report", 1)
			checkOldNameAbsent("replay of the accepted prepared report")
		})
	}
}

func TestAnImportedTesterCanReportWithOnlyItsLaunchPullID(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = "tester"
	f.Github.RejectRequests(t)
	repositoryID, pullID := apitest.TestPullIDs(apitest.PreparedFixtureRepo, preparedPlacementNumber)
	prepared := f.want
	prepared.PullID = pullID
	f.queued["prepared_placement"] = prepared
	f.importWorkflow(t, 1)
	f.observePullEvent(t)
	binding := f.binding(t)
	worker := f.Worker(t, "session-prepared-tester")
	binding.Session = worker.Token
	path := "/runs/" + f.attempt + "/launches/1" + apitest.DurableReportBind
	result := f.Call(t, http.MethodPut, path, f.Daemon, binding)
	want := prepared
	want.RepositoryID = repositoryID
	if got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the imported tester launch", result, http.StatusOK)); got.Placement == nil || *got.Placement != want {
		t.Fatalf("first tester launch placement = %+v, want %+v", got.Placement, want)
	}
	apitest.SeedExec(t, f.Database, "restore a confirmation saved by a server that kept the partial prepared identity", `
		update workflow_run_launches set placement = placement - 'repository_id'
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.attempt)
	result = f.Call(t, http.MethodPut, path, f.Daemon, binding)
	if got := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the partial historical confirmation", result, http.StatusOK)); got.Placement == nil || *got.Placement != prepared {
		t.Fatalf("replayed tester launch placement = %+v, want %+v", got.Placement, prepared)
	}

	facts := report.Facts{Summary: "The checks passed", Verdict: "pass", Commit: prepared.Revision, Body: "{}"}
	conflicting := facts
	conflicting.PullRequest = &report.ResultPullRequest{Repository: prepared.Repository, Number: prepared.PullRequest,
		RepositoryID: repositoryID, PullID: pullID + 1}
	apitest.RequireRefused(t, f.Submit(t, f.attempt, binding.BindingID, worker, conflicting), http.StatusConflict, "RUN_REPORT_CONFLICT")
	const countReceipts = `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`
	if got := apitest.CountRows(t, f.Database, countReceipts, f.Issue.Key, f.attempt); got != 0 {
		t.Fatalf("conflicting tester report left %d receipts, want zero", got)
	}

	answer := apitest.WantStatus(t, "record the tester's report without a result pull",
		f.Submit(t, f.attempt, binding.BindingID, worker, facts), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, answer)
	if receipt.Status != report.Accepted || receipt.PullRequest != nil {
		t.Fatalf("tester receipt = %+v, want accepted without a result pull", receipt)
	}
	if got := apitest.CountRows(t, f.Database, countReceipts, f.Issue.Key, f.attempt); got != 1 {
		t.Fatalf("tester report left %d receipts, want one", got)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports
		where id = $1 and pull_repository_id is null and pull_request_id is null`, receipt.ID); got != 1 {
		t.Fatalf("receipt %s stored pull identity", receipt.ID)
	}
	var saved report.Placement
	if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.attempt).Scan(&saved); err != nil || saved != prepared {
		t.Fatalf("stored tester launch placement = %+v (error %v), want %+v", saved, err, prepared)
	}
}

func TestPreparedPlacementAttachesAtCurrentReadiness(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.importWorkflow(t, 1)
	f.observePullEvent(t)
	binding := f.binding(t)
	path := "/runs/" + f.attempt + "/launches/1"
	apitest.WantStatus(t, "confirm on the signed observation before starting the session", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
	f.launchCount(t, 1)

	issue := f.Issue.Key
	result, err := f.Database.Pool.Exec(t.Context(), `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and attempt = $2::uuid`, issue, f.attempt)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("advance readiness for the prepared attempt: updated %d rows, error %v", result.RowsAffected(), err)
	}

	binding.Session = f.Worker(t, "session-prepared-current-readiness").Token
	apitest.WantStatus(t, "refuse the original readiness revision", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusConflict)
	f.launchCount(t, 1)
	binding.ReadinessRevision = f.LaunchRevision(t, f.attempt)
	res := apitest.WantStatus(t, "attach the session to the original binding at current readiness", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
	got := apitest.DecodeBody[report.Confirmation](t, res)
	want := f.want
	want.RepositoryID, want.PullID = apitest.TestPullIDs(want.Repository, want.PullRequest)
	if got.Placement == nil || *got.Placement != want {
		t.Fatalf("launch placement = %+v, want %+v", got.Placement, want)
	}
	var session string
	if err := f.Database.Pool.QueryRow(t.Context(), `select session from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		issue, f.attempt).Scan(&session); err != nil || session != binding.Session {
		t.Fatalf("stored session = %q, error %v, want %q", session, err, binding.Session)
	}
	f.launchCount(t, 1)
}

func TestPreparedPlacementCapabilityOnlyOnPreparedPull(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	servePreparedRepositoryRead(rig)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), apitest.PreparedFixtureRepo)
	call := func(reason string, supported bool) {
		t.Helper()
		response := apitest.WantStatus(t, "check the prepared pull", rig.Call(t, http.MethodPost, apitest.PreparedPullRoute, rig.Daemon, apitest.PreparedPullBody(issue)), http.StatusOK)
		answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		capability, exists := answer["prepared_placement_supported"]
		if string(answer["reason"]) != `"`+reason+`"` || exists != supported || supported && string(capability) != "true" {
			t.Fatalf("prepared-pull response = %s, want reason %q and capability present = %t", response.Body, reason, supported)
		}
	}
	call("plan_missing", false)
	preparePlacementPullCheck(t, rig)
	call("prepared", true)
}

func preparePlacementPullCheck(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	issue := rig.Issue.Key
	plan := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", "A legacy plan.")
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	apitest.WantStatus(t, "record the legacy plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "i", "steps": []string{"implementer"}}, {"id": "r", "steps": []string{"reviewer"}, "needs": []string{"i"}},
			{"id": "d", "steps": []string{"reviewer:reviewer-2"}, "needs": []string{"r"}}},
	}), http.StatusOK)
	servePreparedPullGitHub(t, rig, "legion/"+issue+".d", time.Now().UTC().Truncate(time.Second), preparedPullGitHubCase{})
}

func TestPreparedPlacementReplaysItsPreMigrationConfirmation(t *testing.T) {
	t.Parallel()
	f := newPreparedPlacementFixture(t)
	f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = "implementer"
	f.Github.RejectRequests(t)
	want := f.want
	want.RepositoryID, want.PullID = apitest.TestPullIDs(want.Repository, want.PullRequest)
	f.queued["prepared_placement"] = want
	f.importWorkflow(t, 1)
	f.observePullEvent(t)
	binding := f.binding(t)
	binding.Session = f.Worker(t, "session-pre-migration-launch").Token
	path := "/runs/" + f.attempt + "/launches/1" + apitest.DurableReportBind
	confirm := func(step string) {
		t.Helper()
		response := apitest.WantStatus(t, step, f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
		if got := apitest.DecodeBody[report.Confirmation](t, response); got.Placement == nil || *got.Placement != want {
			t.Fatalf("%s: placement = %+v, want %+v", step, got.Placement, want)
		}
	}
	confirm("confirm the identified prepared launch")
	apitest.SeedExec(t, f.Database, "restore only the pre-migration repository observation", `
		update pull_request_heads set verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null,
			signed_launch_observation = null
		where repo = $1 and number = $2`, want.Repository, want.PullRequest)
	confirm("replay the exact confirmation with pre-migration proof")
	apitest.SeedExec(t, f.Database, "leave the head repository unanswered", `
		update pull_request_heads set verified_head_repository = null
		where repo = $1 and number = $2`, want.Repository, want.PullRequest)
	apitest.WantStatus(t, "refuse replay without the old repository observation",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusConflict)
	apitest.SeedExec(t, f.Database, "record a deleted head repository for the exact pull", `
		update pull_request_heads set verified_head_repository = '',
			verified_repository_pull_repository_id = pull_repository_id,
			verified_repository_pull_request_id = pull_request_id
		where repo = $1 and number = $2`, want.Repository, want.PullRequest)
	apitest.WantStatus(t, "refuse replay of a deleted head repository",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusConflict)
	f.launchCount(t, 1)

	var savedBinding, savedSession string
	var savedPlacement report.Placement
	err := f.Database.Pool.QueryRow(t.Context(), `select binding_id::text, session, placement
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.attempt).
		Scan(&savedBinding, &savedSession, &savedPlacement)
	if err != nil || savedBinding != binding.BindingID || savedSession != binding.Session || savedPlacement != want {
		t.Fatalf("stored replay binding/session/placement = %q/%q/%+v, want %q/%q/%+v: %v",
			savedBinding, savedSession, savedPlacement, binding.BindingID, binding.Session, want, err)
	}
}
