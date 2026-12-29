package api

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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const preparedPlacementTask = "d"
const preparedPlacementNumber = 47

type preparedPlacementFixture struct {
	taskWorkflowRig
	body                            map[string]any
	queued                          map[string]any
	importID, planID, attempt, team string
	branch                          string
	want                            report.Placement
}

func newPreparedPlacementFixture(t *testing.T) preparedPlacementFixture {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), preparedFixtureRepo)
	f := preparedPlacementFixture{
		taskWorkflowRig: rig, importID: uuid.NewString(), planID: uuid.NewString(), attempt: uuid.NewString(), team: uuid.NewString(),
		branch: "legion/" + rig.issue.Key + ".d",
		want: report.Placement{Workspace: "issue", PlaceKey: rig.issue.Key, Repository: preparedFixtureRepo,
			Revision: preparedFixtureHead, PullRequest: preparedPlacementNumber},
	}
	source := uuid.NewString()
	worker := rig.worker(t, "session-prepared-input")
	f.queued = map[string]any{
		"id": f.attempt, "task": preparedPlacementTask, "team_run": f.team, "current": true,
		"inputs": []map[string]any{{"attempt": source, "attests": false}}, "prepared_placement": f.want,
	}
	f.body = map[string]any{
		"import_id": f.importID,
		"plan": map[string]any{"id": f.planID, "source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "i", "role": "implementer", "merges": false},
			{"id": preparedPlacementTask, "role": "reviewer", "merges": false, "needs": []string{"i"},
				"repository": preparedFixtureRepo, "pull_request": preparedPlacementNumber},
		}},
		"attempts": []map[string]any{{
			"id": source, "task": "i", "team_run": f.team, "current": true, "legacy_task": "i", "legacy_place": 1, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(),
				"placement": report.Placement{Workspace: "issue", PlaceKey: rig.issue.Key, Repository: preparedFixtureRepo}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": rig.issue.Key, "run": source, "launch": 1,
				"session": worker.Token, "status": report.Applied, "summary": "Implemented the input", "commit": preparedFixtureI},
		}, f.queued},
	}
	return f
}

func (f preparedPlacementFixture) importWorkflow(t *testing.T, events int) {
	t.Helper()
	checkImportReceipt(t, f.call(t, http.MethodPut, "/workflow/import", f.daemon, f.body), f.importID, f.planID, events)
}

// reportSource makes the input's report name the prepared pull at its head.
func (f preparedPlacementFixture) reportSource() {
	source := f.body["attempts"].([]map[string]any)[0]
	source["launches"].([]map[string]any)[0]["agent_key"] = "implementer"
	sent := source["report"].(map[string]any)
	sent["commit"], sent["pull_request"] = f.want.Revision, report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest}
}

// reviewIsCurrent makes the queued attempt an earlier version's approval of the input's work, and returns the review's id.
func (f preparedPlacementFixture) reviewIsCurrent(t *testing.T) string {
	t.Helper()
	delete(f.queued, "prepared_placement")
	f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["attests"] = []string{"i"}
	worker := f.worker(t, "session-imported-reviewer")
	handoff := handoffIDOf(t, wantCreated(t, "write the legacy review handoff",
		postHandoff(t, f.handler, f.issue.Key, "review", `{"summary":"Reviewed the change"}`)))
	f.reportSource()
	source := f.body["attempts"].([]map[string]any)[0]
	f.queued["legacy_task"], f.queued["legacy_place"], f.queued["legacy_review_id"] = "d", 1, importedPullReview
	f.queued["inputs"] = []map[string]any{{"attempt": source["id"], "attests": true}}
	f.queued["launches"] = []map[string]any{{
		"number": 1, "session": worker.Token, "retired": true,
		"binding_id": uuid.NewString(), "agent_key": "reviewer", "placement": f.want,
	}}
	review := uuid.NewString()
	f.queued["report"] = map[string]any{
		"id": review, "issue": f.issue.Key, "run": f.attempt, "launch": 1,
		"session": worker.Token, "status": report.Historical, "summary": "Reviewed the change",
		"verdict": "pass", "commit": f.want.Revision, "pull_request": report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest},
		"handoff_id": handoff, "handoff_version": 1,
	}
	return review
}

func (f preparedPlacementFixture) savedImport(t *testing.T) string {
	t.Helper()
	var contents string
	if err := f.database.Pool.QueryRow(t.Context(), `select contents::text from workflow_task_imports where issue_key = $1`, f.issue.Key).Scan(&contents); err != nil {
		t.Fatalf("read the immutable import for %s: %v", f.issue.Key, err)
	}
	return contents
}

func (f preparedPlacementFixture) readAttempt(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	got := decodeBody[struct {
		Attempts []map[string]json.RawMessage `json:"attempts"`
	}](t,
		wantStatus(t, "read the imported workflow", f.call(t, http.MethodGet, "/workflow", f.daemon, nil), http.StatusOK))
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
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
		f.issue.Key, f.attempt).Scan(&got); err != nil || got != want {
		t.Fatalf("attempt %s has %d launch rows (error %v), want %d", f.attempt, got, err, want)
	}
}

func (f preparedPlacementFixture) binding(t *testing.T) report.Binding {
	t.Helper()
	return report.Binding{TeamRun: f.team, BindingID: uuid.NewString(), ReadinessRevision: f.launchRevision(t, f.attempt),
		Repository: preparedFixtureRepo, Revision: preparedFixtureHead, PullRequest: preparedPlacementNumber}
}

func (f preparedPlacementFixture) observePull(t *testing.T, repository, head, state string, owner *string, attributed bool) {
	t.Helper()
	at := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
		Repo: preparedFixtureRepo, Number: preparedPlacementNumber, HeadSHA: head, HeadRef: f.branch,
		BaseRef: "main", State: state, IssueKey: owner, AttributionComplete: attributed, AttributionSource: "branch",
		VerifiedHeadRepository: repository, EventAt: &at, CheckedAt: &at, URL: "https://github.com/acme/widgets/pull/47",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedPlacementImportRoundTrip(t *testing.T) {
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
	wantStatus(t, "refuse a changed placement on the same import", f.call(t, http.MethodPut, "/workflow/import", f.daemon, f.body), http.StatusConflict)
	if got := f.savedImport(t); got != contents {
		t.Fatalf("replaying the import changed its frozen contents from %s to %s", contents, got)
	}
	f.launchCount(t, 0)
}

func TestPreparedPlacementArchivedImportOmitsField(t *testing.T) {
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
			f := newPreparedPlacementFixture(t)
			review := f.reviewIsCurrent(t)
			f.queued["current"] = tc.current
			imported := f.queued["launches"].([]map[string]any)
			if tc.relaunched {
				relaunch := f.worker(t, "session-relaunched-reviewer")
				imported = append(imported, map[string]any{
					"number": 2, "session": relaunch.Token, "retired": true,
					"binding_id": uuid.NewString(), "agent_key": "reviewer", "placement": f.want,
				})
			}
			f.queued["launches"] = imported
			f.observePull(t, f.want.Repository, f.want.Revision, "open", &f.issue.Key, true)
			f.importWorkflow(t, 1)
			frozen := f.savedImport(t)
			f.importWorkflow(t, 0)
			got := f.readAttempt(t)
			var reviewID int
			if err := json.Unmarshal(got["legacy_review_id"], &reviewID); err != nil || reviewID != importedPullReview {
				t.Fatalf("workflow legacy review = %s (%v), want %d", got["legacy_review_id"], err, importedPullReview)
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
			if err := f.database.Pool.QueryRow(t.Context(), `select r.state, coalesce(r.task_decision, ''),
				(select count(*) from workflow_task_defects d where d.issue_key = r.issue_key)
				from workflow_run_reports r where r.issue_key = $1 and r.run_id = $2::uuid and r.id = $3::uuid`,
				f.issue.Key, f.attempt, review).Scan(&state, &decision, &defects); err != nil {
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
	f := newPreparedPlacementFixture(t)
	delete(f.queued, "prepared_placement")
	old := f.worker(t, "session-superseded-implementer")
	superseded, oldReport := uuid.NewString(), uuid.NewString()
	source := f.body["attempts"].([]map[string]any)[0]
	f.body["attempts"] = append([]map[string]any{{
		"id": superseded, "task": "i", "team_run": f.team, "current": false,
		"launches": []map[string]any{{"number": 1, "session": old.Token, "retired": true, "binding_id": uuid.NewString(),
			"placement": report.Placement{Workspace: "issue", PlaceKey: f.issue.Key, Repository: preparedFixtureRepo}}},
		"report": map[string]any{"id": oldReport, "issue": f.issue.Key, "run": superseded, "launch": 1,
			"session": old.Token, "status": report.Applied, "summary": "Implemented an earlier version", "commit": preparedFixtureI},
	}}, f.body["attempts"].([]map[string]any)...)
	f.importWorkflow(t, 1)
	f.importWorkflow(t, 0)
	receipt := func(run, id string) (string, string) {
		t.Helper()
		var state, decision string
		if err := f.database.Pool.QueryRow(t.Context(), `select state, coalesce(task_decision, '') from workflow_run_reports
			where issue_key = $1 and run_id = $2::uuid and id = $3::uuid`, f.issue.Key, run, id).Scan(&state, &decision); err != nil {
			t.Fatalf("read the imported receipt %s: %v", id, err)
		}
		return state, decision
	}
	if state, decision := receipt(superseded, oldReport); state != report.Historical || decision != "" {
		t.Fatalf("superseded attempt's receipt %s is %s with decision %q, want %s with no decision", oldReport, state, decision, report.Historical)
	}
	if defects := countRows(t, f.database, `select count(*) from workflow_task_defects where issue_key = $1`, f.issue.Key); defects != 0 {
		t.Fatalf("the imported history recorded %d defects, want none", defects)
	}
	current := source["report"].(map[string]any)["id"].(string)
	if state, decision := receipt(source["id"].(string), current); state != report.Applied || decision != "pass" {
		t.Fatalf("current attempt's receipt %s is %s with decision %q, want %s with pass", current, state, decision, report.Applied)
	}
}

func TestPreparedPlacementRefusesOutOfScopeImport(t *testing.T) {
	for _, name := range []string{"wrong_repository", "wrong_number", "abbreviated_revision", "zero_revision", "wrong_workspace",
		"wrong_place", "historical", "stopped", "already_bound", "already_reported", "wrong_plan_version"} {
		t.Run(name, func(t *testing.T) {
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
				f.queued["report"] = map[string]any{"id": uuid.NewString(), "issue": f.issue.Key, "run": f.attempt, "launch": 1,
					"status": report.Applied, "summary": "Reported", "commit": preparedFixtureHead}
			case "wrong_plan_version":
				f.queued["plan_version"] = 1
			}
			f.queued["prepared_placement"] = placement
			wantStatus(t, "refuse an out-of-scope prepared import", f.call(t, http.MethodPut, "/workflow/import", f.daemon, f.body), http.StatusConflict)
			f.launchCount(t, 0)
			var imports int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_imports where issue_key = $1`, f.issue.Key).
				Scan(&imports); err != nil || imports != 0 {
				t.Fatalf("refused request wrote %d imports (error %v), want none", imports, err)
			}
		})
	}
}

func TestPreparedPlacementConfirmFirstLaunch(t *testing.T) {
	for _, name := range []string{"absent", "matching", "moved", "closed", "foreign", "unattributed", "fork", "ambiguous",
		"wrong_binding_head", "missing_binding_repository", "missing_binding_pull"} {
		t.Run(name, func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			f.importWorkflow(t, 1)
			f.launchCount(t, 0)
			binding := f.binding(t)
			issue := f.issue.Key
			status := http.StatusConflict
			wantBase := ""
			const observedBase = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			recordBase := func(base string) {
				t.Helper()
				seedExec(t, f.database, "record the prepared pull's exact base", `
					update pull_request_heads
					set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, base)
			}
			switch name {
			case "absent":
				status = http.StatusOK
			case "matching":
				f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &issue, true)
				recordBase(observedBase)
				wantBase = observedBase
				status = http.StatusOK
			case "moved":
				f.observePull(t, preparedFixtureRepo, preparedMovedHead, "open", &issue, true)
			case "closed":
				f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "closed", &issue, true)
			case "foreign":
				other := f.routeTour.issue(t).Key
				f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &other, true)
			case "unattributed":
				f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", nil, false)
			case "fork":
				f.observePull(t, "acme/fork", preparedFixtureHead, "open", &issue, true)
			case "ambiguous":
				f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &issue, true)
				if _, err := f.database.Pool.Exec(t.Context(), `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, attribution_complete)
					select upper(repo), number, $3, head_ref, base_ref, state, issue_key, event_at, true
					from pull_request_heads where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, preparedMovedHead); err != nil {
					t.Fatal(err)
				}
			case "wrong_binding_head":
				binding.Revision = preparedMovedHead
			case "missing_binding_repository":
				binding.Repository = ""
			case "missing_binding_pull":
				binding.PullRequest = 0
			}
			path := "/runs/" + f.attempt + "/launches/1"
			res := wantStatus(t, "confirm the prepared task launch", f.call(t, http.MethodPut, path, f.daemon, binding), status)
			if status != http.StatusOK {
				f.launchCount(t, 0)
				return
			}
			assertPlacement := func() {
				t.Helper()
				got := decodeBody[report.Confirmation](t, res)
				if got.Placement == nil || *got.Placement != f.want {
					t.Fatalf("launch placement = %+v, want %+v", got.Placement, f.want)
				}
				if got.ReviewBase != wantBase {
					t.Fatalf("prepared launch review base = %q, want %q", got.ReviewBase, wantBase)
				}
			}
			assertPlacement()
			f.launchCount(t, 1)
			if name == "matching" {
				recordBase(preparedMovedHead)
				binding.Session = f.worker(t, "session-prepared-launch").Token
				res = wantStatus(t, "attach after the pull's observed base changes", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK)
				assertPlacement()
				f.launchCount(t, 1)
			}
			if name != "absent" {
				return
			}
			var heads, subjects int
			if err := f.database.Pool.QueryRow(t.Context(), `select
				(select count(*) from pull_request_heads where lower(repo) = $1 and number = $2),
				(select count(*) from workflow_task_pull_requests where issue_key = $3)`,
				preparedFixtureRepo, preparedPlacementNumber, issue).Scan(&heads, &subjects); err != nil || heads != 0 || subjects != 0 {
				t.Fatalf("confirmation produced %d pull heads and %d subject bindings (error %v), want none", heads, subjects, err)
			}
			f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &issue, true)
			recordBase(observedBase)
			binding.Session = f.worker(t, "session-prepared-launch").Token
			wrong := binding
			wrong.BindingID = uuid.NewString()
			wantStatus(t, "refuse attaching a session with a different binding", f.call(t, http.MethodPut, path, f.daemon, wrong), http.StatusConflict)
			res = wantStatus(t, "attach a session to the original binding", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK)
			assertPlacement()
			res = wantStatus(t, "reconfirm the original session binding", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK)
			assertPlacement()
			f.observePull(t, preparedFixtureRepo, preparedMovedHead, "open", &issue, true)
			wantStatus(t, "refuse reconfirmation after the exact observation moves", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusConflict)
			f.launchCount(t, 1)
		})
	}
}

func TestPreparedPlacementKeepsTheIdentityOfItsFirstConfirmation(t *testing.T) {
	repositoryID, pullID := testPullIDs(preparedFixtureRepo, preparedPlacementNumber)
	type identity struct{ repository, pull int64 }
	whole, repositoryAlone, pullAlone := identity{repositoryID, pullID}, identity{repository: repositoryID}, identity{pull: pullID}
	repositoryPath := "/repos/" + preparedFixtureRepo
	pullPath := fmt.Sprintf("%s/pulls/%d", repositoryPath, preparedPlacementNumber)
	type answers map[string]http.HandlerFunc
	failed := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	redirected := func(id int64) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, map[string]any{"id": id, "full_name": "acme/widgets-renamed", "default_branch": "main"})
		}
	}
	elsewhere := func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": preparedPlacementNumber,
			"base": map[string]any{"repo": map[string]any{"id": repositoryID + 1, "full_name": preparedFixtureRepo}}})
	}
	for _, tc := range []struct {
		name, role     string
		imported, want identity
		github         answers
		deferred       int
		refused        bool
		reportWaits    bool
	}{
		{name: "GitHub answers both ids", want: whole},
		{name: "GitHub answers the repository's id alone", github: answers{pullPath: failed}, want: repositoryAlone},
		{name: "GitHub answers neither", github: answers{repositoryPath: failed}},
		{name: "GitHub's two answers disagree", github: answers{pullPath: elsewhere}, deferred: http.StatusConflict, want: whole},
		{name: "the import's repository id, and GitHub answers both", imported: repositoryAlone, want: whole},
		{name: "the import's repository id, and GitHub answers neither", imported: repositoryAlone, github: answers{repositoryPath: failed}, want: repositoryAlone},
		{name: "the import's repository id, and GitHub's two answers disagree", imported: repositoryAlone, github: answers{pullPath: elsewhere}, deferred: http.StatusConflict, want: whole},
		{name: "the import's repository id, and its name leads to another repository", imported: repositoryAlone, github: answers{repositoryPath: redirected(repositoryID + 1)}, deferred: http.StatusConflict, want: whole},
		{name: "the import's repository id, and GitHub answers another", imported: identity{repository: repositoryID + 1}, refused: true},
		{name: "both of the import's ids, and GitHub answers neither", imported: whole, github: answers{repositoryPath: failed}, want: whole},
		{name: "both of the import's ids, and the repository has a new name", imported: whole, github: answers{repositoryPath: redirected(repositoryID)}, want: whole},
		{name: "the import's pull id, and GitHub answers both", imported: pullAlone, want: whole},
		{name: "the import's pull id, and GitHub answers the repository's alone", imported: pullAlone, github: answers{pullPath: failed}, want: whole, reportWaits: true},
		{name: "the import's pull id, and GitHub answers neither", imported: pullAlone, github: answers{repositoryPath: failed}, deferred: http.StatusServiceUnavailable, want: whole},
		{name: "the import's pull id, and GitHub answers another", imported: identity{pull: pullID + 1}, refused: true},
		{name: "a tester's import with the repository's id alone", role: "tester", imported: repositoryAlone, want: repositoryAlone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]["role"] = cmp.Or(tc.role, "implementer")
			f.serveTaskPullIdentity(preparedFixtureRepo, preparedPlacementNumber)
			for path, answer := range tc.github {
				f.github.answer(http.MethodGet, path, answer)
			}
			prepared, want := f.want, f.want
			prepared.RepositoryID, prepared.PullID = tc.imported.repository, tc.imported.pull
			want.RepositoryID, want.PullID = tc.want.repository, tc.want.pull
			f.queued["prepared_placement"] = prepared
			f.importWorkflow(t, 1)
			binding := f.binding(t)
			confirm := func(step string, accepted bool) {
				t.Helper()
				status := cmp.Or(tc.deferred, http.StatusConflict)
				if accepted {
					status = http.StatusOK
				}
				response := wantStatus(t, step, f.call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/1"+durableReportBind, f.daemon, binding), status)
				if !accepted {
					return
				}
				if got := decodeBody[report.Confirmation](t, response); got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s: launch placement = %+v, want %+v", step, got.Placement, want)
				}
				f.launchCount(t, 1)
			}
			if tc.deferred != 0 {
				confirm("confirm before GitHub bears the import out", false)
				f.launchCount(t, 0)
				tc.deferred = 0
				f.serveTaskPullIdentity(preparedFixtureRepo, preparedPlacementNumber)
			}
			confirm("confirm before the session starts", !tc.refused)
			if tc.refused {
				f.launchCount(t, 0)
				return
			}
			confirm("repeat the confirmation", true)
			worker := f.worker(t, "session-prepared-identity")
			binding.Session = worker.Token
			confirm("attach the session", true)
			f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &f.issue.Key, true)
			confirm("repeat it once the pull is stored without GitHub's ids", tc.imported == identity{})
			submit := func(ids identity) *httptest.ResponseRecorder {
				t.Helper()
				facts := report.Facts{Summary: "Finished the prepared task", Commit: preparedFixtureHead, Body: "{}", PullRequest: &report.ResultPullRequest{
					Repository: preparedFixtureRepo, Number: preparedPlacementNumber, RepositoryID: ids.repository, PullID: ids.pull}}
				if tc.role == "tester" {
					facts.Verdict = "pass"
				}
				return f.submit(t, f.attempt, binding.BindingID, worker, facts)
			}
			if tc.reportWaits {
				wantStatus(t, "report while GitHub still answers the repository's id alone", submit(identity{}), http.StatusServiceUnavailable)
			}
			store := func(id identity) {
				t.Helper()
				seedExec(t, f.database, "store the pull's ids", `update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, id.repository, id.pull)
			}
			store(whole)
			confirm("repeat it once the pull is stored with its ids", true)
			store(identity{repositoryID, pullID + 1})
			confirm("repeat it once the number names another pull", tc.want.pull == 0)
			store(identity{repositoryID + 1, pullID})
			confirm("repeat it once the name is another repository's", tc.want.repository == 0)

			store(whole)
			f.serveTaskPullIdentity(preparedFixtureRepo, preparedPlacementNumber)
			receipt := decodeBody[report.Receipt](t, wantStatus(t, "report from the launch", submit(whole), http.StatusOK))
			if pull := receipt.PullRequest; receipt.Status != report.Accepted || pull == nil || pull.RepositoryID != repositoryID || pull.PullID != pullID {
				t.Fatalf("the launch's report is %+v, want it accepted with both ids", receipt)
			}
		})
	}
}

func TestPreparedPlacementAttachesAtCurrentReadiness(t *testing.T) {
	f := newPreparedPlacementFixture(t)
	f.importWorkflow(t, 1)
	binding := f.binding(t)
	path := "/runs/" + f.attempt + "/launches/1"
	wantStatus(t, "confirm before observing the pull or starting the session", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK)
	f.launchCount(t, 1)

	issue := f.issue.Key
	f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &issue, true)
	result, err := f.database.Pool.Exec(t.Context(), `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and attempt = $2::uuid`, issue, f.attempt)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("advance readiness for the prepared attempt: updated %d rows, error %v", result.RowsAffected(), err)
	}

	binding.Session = f.worker(t, "session-prepared-current-readiness").Token
	wantStatus(t, "refuse the original readiness revision", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusConflict)
	f.launchCount(t, 1)
	binding.ReadinessRevision = f.launchRevision(t, f.attempt)
	res := wantStatus(t, "attach the session to the original binding at current readiness", f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK)
	got := decodeBody[report.Confirmation](t, res)
	if got.Placement == nil || *got.Placement != f.want {
		t.Fatalf("launch placement = %+v, want %+v", got.Placement, f.want)
	}
	var session string
	if err := f.database.Pool.QueryRow(t.Context(), `select session from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		issue, f.attempt).Scan(&session); err != nil || session != binding.Session {
		t.Fatalf("stored session = %q, error %v, want %q", session, err, binding.Session)
	}
	f.launchCount(t, 1)
}

func TestPreparedPlacementCapabilityOnlyOnPreparedPull(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	issue := rig.issue.Key
	servePreparedRepositoryRead(rig)
	setDefaultRepository(t, rig.handler, legionProjectOf(issue), preparedFixtureRepo)
	call := func(reason string, supported bool) {
		t.Helper()
		response := wantStatus(t, "check the prepared pull", rig.call(t, http.MethodPost, preparedPullRoute, rig.daemon, preparedPullBody(issue)), http.StatusOK)
		answer := decodeBody[map[string]json.RawMessage](t, response)
		capability, exists := answer["prepared_placement_supported"]
		if string(answer["reason"]) != `"`+reason+`"` || exists != supported || supported && string(capability) != "true" {
			t.Fatalf("prepared-pull response = %s, want reason %q and capability present = %t", response.Body, reason, supported)
		}
	}
	call("plan_missing", false)
	preparePlacementPullCheck(t, rig)
	call("prepared", true)
}

func preparePlacementPullCheck(t *testing.T, rig taskWorkflowRig) {
	t.Helper()
	issue := rig.issue.Key
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", "A legacy plan.")
	awaitSettled(t, rig.database, plan.ID)
	wantStatus(t, "record the legacy plan", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "i", "steps": []string{"implementer"}}, {"id": "r", "steps": []string{"reviewer"}, "needs": []string{"i"}},
			{"id": "d", "steps": []string{"reviewer:reviewer-2"}, "needs": []string{"r"}}},
	}), http.StatusOK)
	servePreparedPullGitHub(t, rig, "legion/"+issue+".d", time.Now().UTC().Truncate(time.Second), preparedPullGitHubCase{})
}
