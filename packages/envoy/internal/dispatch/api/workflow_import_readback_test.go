package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// importedPull is what Dispatch stores for the number that an import sends.
type importedPull struct {
	stored, hidden, foreign bool
	// produced makes the prepared task one that produces work, whose first confirmation adds GitHub's ids.
	produced bool
	// anchored makes the input's launch and the stored pull hold GitHub's ids, which make the pull a review's input.
	anchored bool
	// decided makes the earlier review its attempt's report, which the next review's launch gets with its confirmation.
	decided bool
}

const (
	importedPullBranch = "concealed-branch"
	importedPullTitle  = "Concealed title"
	importedPullBase   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	importedPullReview = 438
)

// importPull sends an import that names one pull at every place that an import can: the plan's task, the report of
// its input, an earlier attempt with its launch and its review, and the prepared placement. The pull is on no branch
// of the issue and bound to no task, so only the import ties it to the daemon.
func importPull(t *testing.T, pull importedPull, more ...map[string]any) (preparedPlacementFixture, string) {
	t.Helper()
	f := newPreparedPlacementFixture(t)
	f.branch = importedPullBranch
	plan := f.body["plan"].(map[string]any)
	tasks := plan["tasks"].([]map[string]any)
	if pull.produced {
		tasks[1]["role"] = "implementer"
		f.serveTaskPullIdentity(preparedFixtureRepo, preparedPlacementNumber)
	}
	plan["tasks"] = append(tasks, more...)
	f.storePull(t, pull)

	attempts := f.body["attempts"].([]map[string]any)
	f.reportSource()
	if pull.anchored {
		anchor := f.want
		anchor.RepositoryID, anchor.PullID = testPullIDs(preparedFixtureRepo, preparedPlacementNumber)
		attempts[0]["launches"].([]map[string]any)[0]["placement"] = anchor
		seedExec(t, f.database, "record the pull's ids", `update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
			where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, anchor.RepositoryID, anchor.PullID)
	}
	reviewer, earlier := f.worker(t, "session-imported-review"), uuid.NewString()
	review := map[string]any{
		"id": earlier, "task": preparedPlacementTask, "team_run": f.team, "current": false, "started_at": "2026-12-01T10:00:00Z",
		"inputs": f.queued["inputs"], "legacy_task": "d", "legacy_place": 1,
		"launches": []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": uuid.NewString(),
			"agent_key": "reviewer", "placement": f.want}},
		"report": map[string]any{"id": uuid.NewString(), "issue": f.issue.Key, "run": earlier, "launch": 1, "session": reviewer.Token,
			"status": report.Historical, "summary": "Reviewed the change", "verdict": "pass", "commit": f.want.Revision,
			"pull_request": report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest}},
	}
	switch {
	case pull.decided:
		// Without a worker for comparisons, a launch names no earlier review.
		worker := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(worker.Close)
		f.served.deps.ConflictWorker = conflicts.NewClient(worker.URL, worker.Client())
		review["decision"] = "pass"
		review["report"].(map[string]any)["status"] = report.Applied
	case !pull.produced:
		review["legacy_review_id"] = importedPullReview
	}
	attempts[0]["started_at"] = "2026-12-01T09:00:00Z"
	f.queued["started_at"], f.queued["previous_attempt"] = "2026-12-01T11:00:00Z", earlier
	f.body["attempts"] = []map[string]any{attempts[0], review, f.queued}
	f.importWorkflow(t, 1)
	return f, earlier
}

// storePull stores the prepared pull on the fixture's branch, and hides it or a pull that no import names.
func (f preparedPlacementFixture) storePull(t *testing.T, pull importedPull) {
	t.Helper()
	if pull.stored {
		owner := f.issue.Key
		if pull.foreign {
			owner = f.routeTour.issue(t).Key
		}
		f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &owner, true)
		seedExec(t, f.database, "record the pull's title and base", `update pull_request_heads
			set title = $3, base_sha = $4, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
			where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, importedPullTitle, importedPullBase)
	}
	hidden := preparedPlacementNumber
	if !pull.hidden {
		hidden++
	}
	f.hidePull(t, preparedFixtureRepo, hidden, false)
}

type importedAddress struct {
	Repository string
	Number     int
}

type importedAddresses struct {
	Prepared, Launched                *report.Placement
	Plan, Definition, Earlier, Source importedAddress
	SourceCommit                      string
	Review                            int64
}

func (f preparedPlacementFixture) sentAddresses() importedAddresses {
	pull := importedAddress{f.want.Repository, f.want.PullRequest}
	return importedAddresses{Prepared: &f.want, Launched: &f.want, Plan: pull, Definition: pull, Earlier: pull, Source: pull,
		SourceCommit: f.want.Revision, Review: importedPullReview}
}

func (f preparedPlacementFixture) readAddresses(t *testing.T, caller tourCaller, earlier string) (importedAddresses, *httptest.ResponseRecorder) {
	t.Helper()
	response := wantStatus(t, "read the imported workflow", f.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
	snapshot := decodeBody[report.IssueWorkflowSnapshot](t, response)
	var got importedAddresses
	for _, task := range snapshot.Plan.Tasks {
		if task.ID == preparedPlacementTask {
			got.Plan = importedAddress{task.Repository, task.PullRequest}
		}
	}
	for _, attempt := range snapshot.Attempts {
		definition := importedAddress{attempt.Definition.Repository, attempt.Definition.PullRequest}
		switch attempt.ID {
		case f.attempt:
			got.Prepared, got.Definition = attempt.PreparedPlacement, definition
		case earlier:
			got.Earlier, got.Review = definition, attempt.LegacyReviewID
			if len(attempt.Launches) == 1 {
				got.Launched = attempt.Launches[0].Placement
			}
		}
		if sent := attempt.Report; attempt.Task == "i" && sent != nil {
			got.SourceCommit = sent.Commit
			if sent.PullRequest != nil {
				got.Source = importedAddress{sent.PullRequest.Repository, sent.PullRequest.Number}
			}
		}
	}
	return got, response
}

var importedIdentity = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z`)

// likeAnyImport leaves out what names one fixture, so that the answers of two can be compared.
func (f preparedPlacementFixture) likeAnyImport(response *httptest.ResponseRecorder) string {
	body := strings.ReplaceAll(response.Body.String(), f.issue.Key, "<issue>")
	return importedIdentity.ReplaceAllString(strings.ReplaceAll(body, legionProjectOf(f.issue.Key), "<project>"), "<id>")
}

func TestAnImportingDaemonReadsBackTheAddressesItSent(t *testing.T) {
	answers := make(map[string][]string)
	for _, tc := range []struct {
		name   string
		pull   importedPull
		launch int
	}{
		{name: "unknown", pull: importedPull{hidden: true}, launch: http.StatusOK},
		{name: "public", pull: importedPull{stored: true}, launch: http.StatusOK},
		{name: "hidden", pull: importedPull{stored: true, hidden: true}, launch: http.StatusOK},
		{name: "hidden, of another issue", pull: importedPull{stored: true, hidden: true, foreign: true}, launch: http.StatusConflict},
		{name: "public, of another issue", pull: importedPull{stored: true, foreign: true}, launch: http.StatusConflict},
		{name: "unknown, of a task that produces work", pull: importedPull{hidden: true, produced: true}, launch: http.StatusOK},
		{name: "hidden, of a task that produces work", pull: importedPull{stored: true, hidden: true, produced: true}, launch: http.StatusOK},
		{name: "unknown, after a decided review", pull: importedPull{hidden: true, decided: true}, launch: http.StatusOK},
		{name: "hidden, after a decided review", pull: importedPull{stored: true, hidden: true, decided: true}, launch: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, earlier := importPull(t, tc.pull)
			want, launch := f.sentAddresses(), f.want
			if tc.pull.produced || tc.pull.decided {
				want.Review = 0
			}
			if tc.pull.produced {
				launch.RepositoryID, launch.PullID = testPullIDs(preparedFixtureRepo, preparedPlacementNumber)
			}
			answer := func(response *httptest.ResponseRecorder) {
				answers[tc.name] = append(answers[tc.name], f.likeAnyImport(response))
				if !tc.pull.hidden {
					return
				}
				for _, stored := range []string{importedPullBranch, importedPullTitle, importedPullBase} {
					if strings.Contains(response.Body.String(), stored) {
						t.Errorf("the daemon got %q of the hidden pull: %s", stored, response.Body)
					}
				}
			}
			got, read := f.readAddresses(t, f.daemon, earlier)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the daemon reads its import back as %+v, want %+v", got, want)
			}
			answer(read)
			if others, _ := f.readAddresses(t, tourPerson("alice"), earlier); tc.pull.hidden && others != (importedAddresses{}) {
				t.Errorf("a person got the hidden pull: %+v", others)
			}

			binding := f.binding(t)
			for _, session := range []string{"", f.worker(t, "session-imported-launch").Token} {
				binding.Session = session
				response := wantStatus(t, "confirm the prepared launch", f.call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/1", f.daemon, binding), tc.launch)
				answer(response)
				if tc.launch != http.StatusOK {
					f.launchCount(t, 0)
					return
				}
				confirmed := decodeBody[report.Confirmation](t, response)
				if confirmed.Placement == nil || *confirmed.Placement != launch || confirmed.HiddenFromProject != tc.pull.hidden {
					t.Fatalf("the confirmation = %+v, want %+v marked hidden=%t", confirmed, launch, tc.pull.hidden)
				}
				if before := confirmed.PrecedingReview; tc.pull.decided && (before == nil || before.Commit != f.want.Revision || before.PullRequest == nil ||
					*before.PullRequest != (report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest})) {
					t.Fatalf("the launch came with the earlier review %+v, want it on %+v", before, f.want)
				}
			}
			launched, read := f.readAddresses(t, f.daemon, earlier)
			if !reflect.DeepEqual(launched, want) {
				t.Errorf("after the launch the daemon reads its import back as %+v, want %+v", launched, want)
			}
			answer(read)
			for _, attempt := range decodeBody[report.IssueWorkflowSnapshot](t, read).Attempts {
				if attempt.ID == f.attempt && (len(attempt.Launches) != 1 || attempt.Launches[0].Placement == nil || *attempt.Launches[0].Placement != launch) {
					t.Errorf("the daemon reads its own launch as %+v, want it on %+v", attempt.Launches, launch)
				}
			}
		})
	}
	for _, kind := range []string{"", ", of a task that produces work", ", after a decided review"} {
		unknown, hidden := answers["unknown"+kind], answers["hidden"+kind]
		if len(unknown) != 4 || len(hidden) != len(unknown) {
			t.Fatalf("compared %d answers on the unknown pull%s with %d on the hidden one, want 4 of each", len(unknown), kind, len(hidden))
		}
		for i := range unknown {
			if unknown[i] != hidden[i] {
				t.Errorf("answer %d tells the hidden pull%s from an unknown one:\nunknown %s\nhidden  %s", i, kind, unknown[i], hidden[i])
			}
		}
	}
}

func TestALaunchCutsTheEarlierReviewOfAnotherTeam(t *testing.T) {
	for name, pull := range map[string]importedPull{"unknown": {hidden: true, decided: true}, "hidden": {stored: true, hidden: true, decided: true}} {
		t.Run(name, func(t *testing.T) {
			f, earlier := importPull(t, pull)
			seedExec(t, f.database, "give the earlier review to another team", `update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2`,
				f.issue.Key, earlier, f.project(t))
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the prepared launch",
				f.call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/1", f.daemon, f.binding(t)), http.StatusOK))
			if confirmed.Placement == nil || *confirmed.Placement != f.want {
				t.Fatalf("the launch starts at %+v, want the place that its own daemon imported: %+v", confirmed.Placement, f.want)
			}
			if before := confirmed.PrecedingReview; before == nil || before.Run != earlier || before.Commit != "" || before.PullRequest != nil {
				t.Fatalf("the launch came with the other team's review %+v, want it without its commit and its pull request", before)
			}
		})
	}
}

func TestACheckerStartsAtTheCommitThatItsTeamReported(t *testing.T) {
	const defaultHead = "9999999999999999999999999999999999999999"
	checkers := func(source string) []map[string]any {
		var tasks []map[string]any
		for _, role := range []string{"tester", "reviewer"} {
			tasks = append(tasks, map[string]any{"id": role, "role": role, "workspace": "worktree", "needs": []string{source}, "attests": []string{source}})
		}
		return tasks
	}
	imported := func(pull importedPull) func(*testing.T) (taskWorkflowRig, string) {
		return func(t *testing.T) (taskWorkflowRig, string) {
			f, _ := importPull(t, pull, checkers("i")...)
			return f.taskWorkflowRig, f.team
		}
	}
	for _, tc := range []struct {
		name, source string
		reported     func(*testing.T) (taskWorkflowRig, string)
	}{
		{"imported, on an unknown pull", "i", imported(importedPull{hidden: true})},
		{"imported, on a hidden pull", "i", imported(importedPull{stored: true, hidden: true})},
		{"imported, on a hidden pull with its ids", "i", imported(importedPull{stored: true, hidden: true, anchored: true})},
		{"from a worker, on an unknown pull", "work", func(t *testing.T) (taskWorkflowRig, string) {
			f := newTaskSettlementFixture(t, append(checkers("work"), map[string]any{"id": "work", "role": "implementer", "merges": true})...)
			f.serveTaskPullIdentity(settlementRepo, preparedPlacementNumber)
			f.hidePull(t, settlementRepo, preparedPlacementNumber, false)
			attempt, worker := f.take(t, "work", f.team), f.worker(t, "session-reporting-worker")
			f.reportFor(t, attempt, f.confirmAuthor(t, attempt, f.team, worker), worker, report.Facts{Summary: "Did the work", Commit: preparedFixtureHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: preparedPlacementNumber}})
			return f.taskWorkflowRig, f.team
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, team := tc.reported(t)
			rig.serveRepositoryRead(preparedFixtureRepo)
			rig.github.answer(http.MethodGet, "/repos/"+preparedFixtureRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"type": "commit", "sha": defaultHead}})
			})
			for _, checker := range []string{"tester", "reviewer"} {
				attempt := rig.take(t, checker, team)
				binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.launchRevision(t, attempt), Repository: preparedFixtureRepo}
				read := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "the daemon reads the workflow", rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK))
				for _, source := range read.Attempts {
					if source.Task == tc.source && source.Report != nil {
						binding.Revision = source.Report.Commit
					}
				}
				want := report.Placement{Workspace: "worktree", PlaceKey: rig.issue.Key + "/default/" + checker, Repository: preparedFixtureRepo, Revision: preparedFixtureHead}
				for _, session := range []string{"", rig.worker(t, "session-"+checker).Token} {
					binding.Session = session
					confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the "+checker+"'s launch",
						rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, binding), http.StatusOK))
					if confirmed.Placement == nil || *confirmed.Placement != want {
						t.Fatalf("the %s starts at %+v, want the reported commit: %+v", checker, confirmed.Placement, want)
					}
				}
			}
		})
	}
}

func TestACheckerDoesNotStartAtTheDefaultBranchInPlaceOfAHiddenReport(t *testing.T) {
	const defaultHead = "9999999999999999999999999999999999999999"
	for _, tc := range []struct {
		name          string
		pull          importedPull
		noCommit, old bool
		status        int
	}{
		{name: "another team's report on an unknown pull", pull: importedPull{hidden: true}, status: http.StatusConflict},
		{name: "another team's report on a hidden pull", pull: importedPull{stored: true, hidden: true}, status: http.StatusConflict},
		{name: "a report read before its pull was visible", pull: importedPull{stored: true}, old: true, status: http.StatusConflict},
		{name: "another team's report on a visible pull", pull: importedPull{stored: true}, status: http.StatusOK},
		{name: "another team's report without a commit", pull: importedPull{stored: true, hidden: true}, noCommit: true, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checkers []map[string]any
			for _, role := range []string{"tester", "reviewer"} {
				checkers = append(checkers, map[string]any{"id": role, "role": role, "workspace": "worktree", "needs": []string{"i"}, "attests": []string{"i"}})
			}
			f, _ := importPull(t, tc.pull, checkers...)
			source := f.body["attempts"].([]map[string]any)[0]["id"]
			if tc.noCommit {
				seedExec(t, f.database, "take the commit out of the report", `update workflow_run_reports set commit_id = '', result_pull_request = null where issue_key = $1 and run_id = $2`,
					f.issue.Key, source)
			}
			seedExec(t, f.database, "give the report to another team", `update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2`,
				f.issue.Key, source, f.project(t))
			f.serveRepositoryRead(preparedFixtureRepo)
			f.github.answer(http.MethodGet, "/repos/"+preparedFixtureRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"type": "commit", "sha": defaultHead}})
			})
			for _, checker := range []string{"tester", "reviewer"} {
				attempt := f.take(t, checker, f.team)
				binding := report.Binding{TeamRun: f.team, BindingID: uuid.NewString(), ReadinessRevision: f.launchRevision(t, attempt), Repository: preparedFixtureRepo}
				read := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "the daemon reads the workflow", f.call(t, http.MethodGet, "/workflow", f.daemon, nil), http.StatusOK))
				for _, a := range read.Attempts {
					if a.ID == source && a.Report != nil && !tc.old {
						binding.Revision = a.Report.Commit
					}
				}
				path := "/runs/" + attempt + "/launches/1"
				response := wantStatus(t, "start the "+checker, f.call(t, http.MethodPut, path, f.daemon, binding), tc.status)
				launches := 0
				if tc.status == http.StatusOK {
					launches = 1
					want := defaultHead
					if !tc.noCommit {
						want = preparedFixtureHead
					}
					if place := decodeBody[report.Confirmation](t, response).Placement; place == nil || place.Revision != want {
						t.Fatalf("the %s starts at %+v, want commit %s", checker, place, want)
					}
				} else {
					unknown := binding
					unknown.PullRequest = preparedPlacementNumber + 100
					if other := wantStatus(t, "start the "+checker+" on an unknown number", f.call(t, http.MethodPut, path, f.daemon, unknown), http.StatusConflict); other.Body.String() != response.Body.String() {
						t.Fatalf("the refusals differ:\nhidden report  %s\nunknown number %s", response.Body, other.Body)
					}
				}
				var stored int
				if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, f.issue.Key, attempt).Scan(&stored); err != nil || stored != launches {
					t.Fatalf("the %s has %d stored launches (error %v), want %d", checker, stored, err, launches)
				}
			}
		})
	}
}

func TestAnImportedCurrentReviewOfAHiddenPullIsRefusedLikeOneOfAnUnknownPull(t *testing.T) {
	refused := make(map[string]string)
	for _, tc := range []struct {
		name       string
		pull       importedPull
		taskBranch bool
		status     int
	}{
		{name: "unknown", pull: importedPull{hidden: true}, status: http.StatusConflict},
		{name: "public", pull: importedPull{stored: true}, status: http.StatusOK},
		{name: "hidden, on the task's branch", pull: importedPull{stored: true, hidden: true}, taskBranch: true, status: http.StatusOK},
		{name: "hidden", pull: importedPull{stored: true, hidden: true}, status: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			if !tc.taskBranch {
				f.branch = importedPullBranch
			}
			f.storePull(t, tc.pull)
			f.reviewIsCurrent(t)
			response := wantStatus(t, "import the review", f.call(t, http.MethodPut, "/workflow/import", f.daemon, f.body), tc.status)
			var imports int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_imports where issue_key = $1`, f.issue.Key).Scan(&imports); err != nil {
				t.Fatal(err)
			}
			if tc.status == http.StatusOK {
				if decision := string(f.readAttempt(t)["decision"]); decision != `"pass"` || imports != 1 {
					t.Fatalf("the accepted review has decision %s and %d stored imports, want pass and one", decision, imports)
				}
				return
			}
			if imports != 0 {
				t.Fatalf("the refused import left %d rows", imports)
			}
			refused[tc.name] = response.Body.String()
		})
	}
	if refused["unknown"] == "" || refused["hidden"] != refused["unknown"] {
		t.Fatalf("the refusal tells the hidden pull from an unknown one:\nunknown %s\nhidden  %s", refused["unknown"], refused["hidden"])
	}
}

// No request can move an issue today: the database refuses a project that the issue's key does not name. The test
// turns that trigger off, so that the rule already holds when a move comes.
func TestAnImportIsReadBackByTheDaemonThatSentItAfterTheIssueMoved(t *testing.T) {
	for name, pull := range map[string]importedPull{"unknown": {hidden: true}, "hidden": {stored: true, hidden: true}} {
		t.Run(name, func(t *testing.T) {
			f, earlier := importPull(t, pull)
			project := f.project(t)
			setDefaultRepository(t, f.handler, project, preparedFixtureRepo)
			present := outageByItsDaemon(t, f.routeTour, project, nil).As
			seedExec(t, f.database, "let the issue keep its key", `alter table issues disable trigger issues_key_has_project_prefix`)
			seedExec(t, f.database, "move the issue", `update issues set project_key = $2 where key = $1`, f.issue.Key, project)
			if got, read := f.readAddresses(t, present, earlier); got != (importedAddresses{}) {
				t.Errorf("the daemon of the issue's present project got what another daemon sent: %+v\n%s", got, read.Body)
			}
			if got, _ := f.readAddresses(t, f.daemon, earlier); !reflect.DeepEqual(got, f.sentAddresses()) {
				t.Errorf("the daemon that sent the import reads it back as %+v, want %+v", got, f.sentAddresses())
			}
		})
	}
}
