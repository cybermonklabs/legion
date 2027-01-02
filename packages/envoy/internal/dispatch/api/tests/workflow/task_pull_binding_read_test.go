//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTaskPlanReadsNamedOriginalPullThroughGitHubApp(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		github     int
		headRepo   string
		wantStatus int
		wantReason string
	}{
		{name: "unprojected source branch", github: http.StatusOK, headRepo: "acme/widgets", wantStatus: http.StatusOK},
		{name: "unreadable", github: http.StatusNotFound, wantStatus: http.StatusBadRequest, wantReason: "needs the head repository"},
		{name: "timed out", github: http.StatusGatewayTimeout, wantStatus: http.StatusBadRequest, wantReason: "needs the head repository"},
		{name: "fork with the same branch", github: http.StatusOK, headRepo: "alice/widgets", wantStatus: http.StatusBadRequest, wantReason: "outside the source repository"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const other = 84
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			apitest.WantStatus(t, "link an unrelated pull request", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
				"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/84"}},
			}), http.StatusOK)
			apitest.WriteHead(t, rig.Database, repo, other, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			before := testserver.ReadOriginalPullWorkflow(t, rig)
			calls := testserver.ServeOriginalPull(t, rig, test.github, test.headRepo)
			id := uuid.NewString()
			response := rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			})
			apitest.WantStatus(t, "select the plan for the explicitly named original pull request", response, test.wantStatus)
			if calls.Load() == 0 {
				t.Fatal("the plan route never read the named pull request from GitHub")
			}
			after := testserver.ReadOriginalPullWorkflow(t, rig)
			if test.wantStatus != http.StatusOK {
				if !strings.Contains(response.Body.String(), test.wantReason) {
					t.Fatalf("binding refusal = %s, want %q", response.Body.String(), test.wantReason)
				}
				if after.Plan.ID != before.Plan.ID || len(after.PullRequests) != 0 {
					t.Fatalf("refused binding changed the plan or assigned work: %+v", after)
				}
				return
			}
			if after.Plan.ID != id || len(after.Plan.Tasks) != 1 || after.Plan.Tasks[0].PullRequest != 73 {
				t.Fatalf("selected plan = %+v, want the check on original pull request 73", after.Plan)
			}
			want := apitest.OriginalPullSnapshot{Repository: repo, Number: 73, Head: apitest.TaskWorkflowHead,
				Base: "main", BaseCommit: apitest.OriginalPullBaseCommit,
				HeadRepository: repo, OriginalAuthor: "renovate[bot]", OriginalBranch: "deps/x"}
			if len(after.PullRequests) != 1 || after.PullRequests[0] != want {
				t.Fatalf("assigned pull requests = %+v, want %+v only", after.PullRequests, want)
			}
			const advanced = "cccccccccccccccccccccccccccccccccccccccc"
			apitest.SeedExec(t, rig.Database, "record a new head without base commit evidence as an older writer would", `
				update pull_request_heads set head_sha = $2, event_at = event_at + interval '1 second',
					verified_repository_head_sha = $2, verified_repository_event_at = event_at + interval '1 second'
				where repo = $1 and number = 73`, repo, advanced)
			moved := testserver.ReadOriginalPullWorkflow(t, rig)
			want.Head, want.BaseCommit = advanced, ""
			if len(moved.PullRequests) != 1 || moved.PullRequests[0] != want {
				t.Fatalf("advanced pull requests = %+v, want %+v only", moved.PullRequests, want)
			}
		})
	}
}

func TestAssignedReviewConfirmationFreezesOnlyTheObservedPullBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantBase string
		prerequisite   bool
	}{
		{name: "observed base", wantBase: apitest.OriginalPullBaseCommit},
		{name: "observed base with prerequisite", wantBase: apitest.OriginalPullBaseCommit, prerequisite: true},
		{name: "absent observation"},
		{name: "stale observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.SeedExec(t, rig.Database, "record a different repository base tip", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("d", 40))
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			review := map[string]any{"id": "check", "role": "reviewer", "pull_request": 73}
			tasks := []map[string]any{review}
			if tc.prerequisite {
				review["needs"], review["merges"] = []string{"inspect"}, false
				tasks = append(tasks, map[string]any{"id": "inspect", "role": "implementer", "merges": false})
			}
			rig.SetPlan(t, tasks...)
			switch tc.name {
			case "absent observation":
				apitest.SeedExec(t, rig.Database, "remove the exact base observation", `
					update pull_request_heads
					set base_sha = null, base_sha_head = null, base_sha_ref = null, base_sha_event_at = null
					where repo = $1 and number = 73`, repo)
			case "stale observation":
				apitest.SeedExec(t, rig.Database, "make the exact base observation stale", `
					update pull_request_heads set base_sha_event_at = event_at - interval '1 second'
					where repo = $1 and number = 73`, repo)
			}
			team := uuid.NewString()
			if tc.prerequisite {
				before := rig.Snapshot(t)
				reply := rig.Call(t, http.MethodPost, "/tasks/check/take", rig.Daemon,
					apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "check")))
				apitest.RequireRefused(t, reply, http.StatusConflict, "RUN_REPORT_CONFLICT")
				if after := rig.Snapshot(t); !reflect.DeepEqual(after, before) {
					t.Fatalf("taking the review before its prerequisite changed the workflow: before %+v, after %+v", before, after)
				}
				prerequisite := rig.Take(t, "inspect", team)
				inspector := rig.Worker(t, "session-inspect-before-review")
				binding := rig.Confirm(t, prerequisite, team, inspector)
				apitest.WantStatus(t, "record the prerequisite at the assigned head",
					rig.Submit(t, prerequisite, binding, inspector, report.Facts{
						Summary: "Inspected the assigned revision", Commit: apitest.TaskWorkflowHead, Body: "{}",
					}), http.StatusOK)
			}
			workflow := testserver.ReadDependencyWorkflow(t, rig).TaskWorkflow
			slot := apitest.TaskSlotIn(t, *workflow, "check")
			take := apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)
			if tc.prerequisite {
				if !slot.Ready {
					t.Fatalf("the completed prerequisite did not release the review: %+v", slot)
				}
				take["dependency_inputs"] = slot.DependencyInputs
			}
			attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the assigned review",
				rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", rig.Daemon, take), http.StatusOK)).Attempt
			path := "/runs/" + attempt + "/launches/1"
			input := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				Session:           rig.Worker(t, "session-review-base").Token,
				ReadinessRevision: rig.LaunchRevision(t, attempt), Revision: apitest.TaskWorkflowHead}
			confirm := func() {
				t.Helper()
				result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the assigned review",
					rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK))
				if result.Placement == nil || result.Placement.Repository != repo || result.Placement.PullRequest != 73 ||
					result.Placement.Revision != apitest.TaskWorkflowHead || result.ReviewBase != tc.wantBase {
					t.Fatalf("review confirmation = %+v at %+v, want the original placement and frozen base %q", result, result.Placement, tc.wantBase)
				}
			}
			confirm()
			apitest.SeedExec(t, rig.Database, "record a later base observation for the same head", `
				update pull_request_heads set base_sha = $2, base_sha_event_at = event_at
				where repo = $1 and number = 73`, repo, strings.Repeat("e", 40))
			confirm()
			if tc.prerequisite {
				state, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if len(state.Tasks) != 2 || state.Plan.SeparatelyMerges(*state.PlanTask("check")) {
					t.Fatalf("the prerequisite and assigned review should have no merger: %+v", state.Tasks)
				}
			}
		})
	}
}

func TestUnplannedWorkflowReportsOnlyTheOpeningGitHubReference(t *testing.T) {
	t.Parallel()
	for _, imported := range []bool{false, true} {
		t.Run(fmt.Sprintf("native import=%t", imported), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			testserver.SetDefaultRepository(t, rig.Handler, project, "acme/widgets")
			if imported {
				created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "external": "acme/widgets#73",
				}, "alice")
				rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "import the native external reference", created, http.StatusCreated)).Key
			} else {
				apitest.WantStatus(t, "add a link indistinguishable from a native import in the current issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
					"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/issues/73", "kind": "github_issue"}},
				}), http.StatusOK)
			}
			got := testserver.ReadOriginalPullWorkflow(t, rig)
			if got.Plan != nil || len(got.PullRequests) != 0 {
				t.Fatalf("reading an unplanned issue selected a plan or assigned work: %+v", got)
			}
			ref := got.OpeningGitHubReference
			if imported {
				if ref == nil || ref.Repository != "acme/widgets" || ref.Number != 73 {
					t.Fatalf("default planner input = %+v, want original GitHub import acme/widgets#73", ref)
				}
				apitest.SeedExec(t, rig.Database, "reproduce a native import from before the typed creation fact", `
					update events set payload = payload - 'opening_github_reference' where issue_key = $1 and type = 'issue.created'`,
					rig.Issue.Key)
				apitest.WriteHead(t, rig.Database, "acme/widgets", 73, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
				apitest.SeedExec(t, rig.Database, "store the exact pull request's existing repository proof", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
						verified_pull_repository_id, verified_pull_request_id)
					select repo, number, head_sha, event_at, $1, true, pull_repository_id, pull_request_id from pull_request_heads
					where repo = 'acme/widgets' and number = 73`, rig.Issue.Key)
				legacy := testserver.ReadOriginalPullWorkflow(t, rig)
				if p := legacy.OpeningPullRequest; p == nil || p.Repository != "acme/widgets" || p.Number != 73 {
					t.Fatalf("older import with stored pull evidence = %+v, want original acme/widgets#73", legacy)
				}
			} else if ref != nil {
				t.Fatalf("linking an existing issue created default planner input %+v", ref)
			}
		})
	}
}

func TestUnplannedWorkflowKeepsOnlyItsAttributedProtectedDelivery(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.SeedExec(t, rig.Database, "record the repository's protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, repo, apitest.TaskWorkflowHead)
	other := rig.RouteTour.Issue(t)
	apitest.RecordMerge(t, rig.Database, repo, 73, rig.Issue.Key, "main")
	apitest.RecordMerge(t, rig.Database, repo, 74, other.Key, "main")
	current := testserver.ReadOriginalPullWorkflow(t, rig)
	if current.Plan != nil || len(current.PullRequests) != 1 {
		t.Fatalf("unplanned workflow should have one original delivery: %+v", current)
	}
	pull := current.PullRequests[0]
	if pull.Repository != repo || pull.Number != 73 || !pull.Protected || pull.Merge == "" {
		t.Fatalf("expected protected delivery of the original pull request %s#73, got %+v", repo, pull)
	}
}

func TestLegacyImplementerCanReadItsRecordedMergeBeforeAndAfterWorkflowImport(t *testing.T) {
	t.Parallel()
	checkImportedMergeRepositoryProof(t, "legacy")
}

func TestExactImportedPullRecoversAbsentStaleAndPartialRepositoryProof(t *testing.T) {
	for _, proof := range []string{"absent", "stale", "partial"} {
		t.Run(proof, func(t *testing.T) {
			checkImportedMergeRepositoryProof(t, proof)
		})
	}
}

func TestKnownImportedPullRecoversAcrossRenameAndRefusesReplacement(t *testing.T) {
	for _, source := range []string{"launch", "opening", "binding", "updated-opening", "retired", "historical-report"} {
		t.Run(source, func(t *testing.T) {
			checkImportedMergeRepositoryProof(t, "renamed-"+source)
		})
	}
}

func TestConflictingBindingCannotRefreshAnImportedOriginal(t *testing.T) {
	for _, source := range []string{"launch", "opening", "launch-other-task", "renamed-launch", "renamed-sibling-binding",
		"renamed-borrowed-binding", "renamed-independent-pull"} {
		t.Run(source, func(t *testing.T) {
			checkImportedMergeRepositoryProof(t, "conflicting-"+source)
		})
	}
}

func checkImportedMergeRepositoryProof(t *testing.T, proof string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repository, claim = "acme/widgets", "legion-example-implementer"
	branch, unassignedBranch := "legion/"+rig.Issue.Key, "legion/"+rig.Issue.Key+".unassigned"
	repositoryID, originalID := apitest.TestPullIDs(repository, 73)
	currentRepository := repository
	renamed := strings.HasPrefix(proof, "renamed-")
	conflicting := strings.HasPrefix(proof, "conflicting-")
	borrowedBinding := proof == "conflicting-renamed-borrowed-binding"
	independentPull := proof == "conflicting-renamed-independent-pull"
	twoPlacements := borrowedBinding || independentPull
	siblingBindings := proof == "conflicting-renamed-sibling-binding" || twoPlacements
	const independentRepository = "acme/independent"
	independentRepoID := repositoryID + 5
	independentPullID := apitest.TestPullID(independentRepoID, 73)
	if renamed {
		currentRepository = "acme/widgets-renamed"
		rig.ServeRepositoryRead(currentRepository)
	}
	placementRepository := repository
	if proof == "conflicting-renamed-launch" || siblingBindings {
		placementRepository = "acme/widgets-renamed"
	}
	if proof == "renamed-opening" || proof == "conflicting-opening" {
		apitest.SeedExec(t, rig.Database, "retain the original pull identity in the stored opening event", `
			update events set payload = payload || jsonb_build_object('opening_github_reference',
				jsonb_build_object('repository', $2::text, 'number', 73, 'kind', 'pull_request',
					'repository_id', $3::bigint, 'pull_id', $4::bigint))
			where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repository, repositoryID, originalID)
	}
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repository)
	if proof != "legacy" {
		apitest.SeedExec(t, rig.Database, "record the original repository's protected default branch", `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now())`, currentRepository, apitest.HeadCommit)
	}
	team := testserver.ActivateTaskTeam(t, rig)
	other := rig.RouteTour.Issue(t)
	apitest.WriteHead(t, rig.Database, repository, 73, apitest.HeadCommit, "open", rig.Issue.Key)
	apitest.RecordMerge(t, rig.Database, repository, 74, rig.Issue.Key, "integration")
	apitest.RecordMerge(t, rig.Database, repository, 75, other.Key, "main")
	apitest.VerifyFixturePullRepository(t, rig.Database, repository, 73)
	apitest.VerifyFixturePullRepository(t, rig.Database, repository, 74)
	reads := testserver.ServeOriginalPull(t, rig, http.StatusInternalServerError, "")
	worker := rig.Worker(t, "session-legacy-implementer")
	unassigned := rig.Worker(t, "session-legacy-no-pull")
	type snapshot struct {
		PullRequests []apitest.OriginalPullSnapshot `json:"pull_requests"`
		Legacy       []struct {
			Claim      string `json:"claim"`
			Launch     int64  `json:"launch"`
			Repository string `json:"repository"`
			Number     int    `json:"number"`
			Branch     string `json:"branch"`
			Head       string `json:"head"`
		} `json:"legacy_merged_pulls"`
	}
	read := func(actor testserver.TourCaller) snapshot {
		t.Helper()
		return apitest.DecodeBody[snapshot](t, apitest.WantStatus(t, "read the current workflow",
			rig.Call(t, http.MethodGet, "/workflow", actor, nil), http.StatusOK))
	}
	if got := read(worker); len(got.Legacy) != 0 {
		t.Fatalf("read legacy merge evidence without the imported launch: %+v", got.Legacy)
	}
	placement := map[string]any{"workspace": "issue", "place_key": branch, "repository": placementRepository, "pull_request": 73}
	if proof != "legacy" && proof != "conflicting-opening" &&
		(!renamed || proof == "renamed-launch" || proof == "renamed-retired" || proof == "renamed-historical-report") {
		placement["repository_id"], placement["pull_id"] = repositoryID, originalID
	}
	otherPlacement := map[string]any{"workspace": "worktree", "place_key": unassignedBranch, "repository": repository}
	if twoPlacements {
		otherPlacement["workspace"] = "issue"
	}
	if borrowedBinding {
		otherPlacement["place_key"], otherPlacement["repository"], otherPlacement["pull_request"] = branch, placementRepository, 73
	}
	if independentPull {
		otherPlacement["place_key"], otherPlacement["repository"], otherPlacement["pull_request"] = branch, independentRepository, 73
		otherPlacement["repository_id"], otherPlacement["pull_id"] = independentRepoID, independentPullID
	}
	attempts := []map[string]any{
		{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"agent_key": claim,
				"placement": placement}}},
		{"id": uuid.NewString(), "task": "unassigned", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 2, "session": unassigned.Token, "binding_id": uuid.NewString(),
				"agent_key": "legion-unassigned-implementer",
				"placement": otherPlacement}}},
	}
	var oldReport string
	if proof == "renamed-historical-report" {
		old := rig.Worker(t, "session-historical-implementer")
		oldAttempt := uuid.NewString()
		oldReport = uuid.NewString()
		attempts = append(attempts, map[string]any{
			"id": oldAttempt, "task": "build", "team_run": team, "current": false, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": old.Token, "retired": true,
				"binding_id": uuid.NewString(), "agent_key": "legion-historical-implementer",
				"placement": map[string]any{"workspace": "issue", "place_key": branch, "repository": repository}}},
			"report": map[string]any{"id": oldReport, "issue": rig.Issue.Key, "run": oldAttempt, "launch": 1,
				"session": old.Token, "status": report.Applied, "summary": "Implemented an earlier version", "commit": apitest.HeadCommit,
				"pull_request": report.ResultPullRequest{Repository: repository, Number: 73,
					RepositoryID: repositoryID + 1, PullID: apitest.TestPullID(repositoryID+1, 9073)}},
		})
	}
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "build", "role": "implementer", "merges": false},
				{"id": "unassigned", "role": "implementer", "merges": false},
			}},
		"attempts": attempts,
	}), importID, planID, 1)
	if oldReport != "" {
		if n := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
			where id = $1 and state = 'applied' and result_pull_request->>'pull_id' = $2::bigint::text`, oldReport,
			apitest.TestPullID(repositoryID+1, 9073)); n != 1 {
			t.Fatalf("fixture premise: retained applied report with conflicting IDs, got %d", n)
		}
	}
	if proof == "renamed-retired" {
		tag, err := rig.Database.Pool.Exec(t.Context(), `update workflow_run_launches set retired = true,
			placement = placement || jsonb_build_object('pull_request', 73, 'repository_id', $3::bigint, 'pull_id', $4::bigint)
			where issue_key = $1 and session = $2 and launch = 2`, rig.Issue.Key, unassigned.Token,
			repositoryID+1, apitest.TestPullID(repositoryID+1, 9073))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("fixture premise: retain a conflicting retired launch: %v, %v", tag, err)
		}
	}
	if proof == "renamed-binding" {
		apitest.SeedExec(t, rig.Database, "retain the binding as the only source of the original pull identity", `
			insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
			select $1, 73, issue_key, task_key, $3, $4 from workflow_task_slots
			where issue_key = $2 and task_id = 'build'
			on conflict (repo, number) do update set original_repository_id = excluded.original_repository_id,
				original_pull_request_id = excluded.original_pull_request_id`, repository, rig.Issue.Key, repositoryID, originalID)
	} else if proof != "legacy" {
		apitest.SeedExec(t, rig.Database, "remove any separate binding as a source of original identity", `
			update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
			where issue_key = $1 and repo = $2 and number = 73`, rig.Issue.Key, repository)
	}
	if proof == "renamed-updated-opening" {
		apitest.SeedExec(t, rig.Database, "retain the opening name without a pair at creation", `
			update events set payload = payload || jsonb_build_object('opening_github_reference',
				jsonb_build_object('repository', $2::text, 'number', 73, 'kind', 'pull_request'))
			where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repository)
		apitest.SeedExec(t, rig.Database, "preserve discovery of the pair in the later verification event", `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, max(seq) + 1, 'issue.updated', '{"kind":"system","id":"fixture"}',
				jsonb_build_object('opening_github_reference', jsonb_build_object(
					'repository', $2::text, 'number', 73, 'kind', 'pull_request',
					'repository_id', $3::bigint, 'pull_id', $4::bigint)), false
			from events where issue_key = $1`, rig.Issue.Key, repository, repositoryID, originalID)
	}
	before := read(worker)
	if len(before.Legacy) == 0 || !twoPlacements &&
		(len(before.Legacy) != 1 || len(before.PullRequests) != 1 || before.PullRequests[0].Number != 73) {
		t.Fatalf("expected the assigned pull in both workflow views: %+v", before)
	}
	pending := before.Legacy[0]
	if !twoPlacements && (pending.Claim != claim || pending.Launch != 1 || pending.Repository != placementRepository ||
		pending.Number != 73 || pending.Branch != branch || pending.Head != "") {
		t.Fatalf("the assigned pull must be visible without a verified merge head: %+v", pending)
	}
	apitest.RecordMerge(t, rig.Database, repository, 73, rig.Issue.Key, "main")
	apitest.SeedExec(t, rig.Database, "record the launch's own branch as the merged pull's head",
		`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, repository, 73, branch)
	at := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
	var observedRepository, observedAt any = repository, at
	var observedRepositoryID, observedPullID any
	switch proof {
	case "absent", "renamed-launch", "renamed-opening", "renamed-binding", "renamed-updated-opening", "renamed-retired", "renamed-historical-report",
		"conflicting-launch", "conflicting-opening", "conflicting-launch-other-task", "conflicting-renamed-launch",
		"conflicting-renamed-sibling-binding", "conflicting-renamed-borrowed-binding", "conflicting-renamed-independent-pull":
		observedRepository, observedAt = nil, nil
	case "stale":
		observedAt, observedRepositoryID, observedPullID = at.Add(-time.Second), repositoryID, originalID
	case "partial":
		observedRepositoryID = repositoryID
	}
	apitest.SeedExec(t, rig.Database, "keep the exact merged subject with incomplete repository proof", `
		update pull_request_heads set event_at = $3, checked_at = $3, merged_at = $3,
			attribution_rule = $4, verified_head_repository = $5,
			verified_repository_head_sha = case when $5::text is not null then head_sha end,
			verified_repository_event_at = $6, verified_repository_pull_repository_id = $7,
			verified_repository_pull_request_id = $8
		where repo = $1 and number = $2`, repository, 73, at, delivery.AttributionRuleVersion,
		observedRepository, observedAt, observedRepositoryID, observedPullID)
	apitest.SeedExec(t, rig.Database, "keep the two unrelated merged pulls settled before reconciliation", `
		update pull_request_heads set checked_at = $2, event_at = $2, attribution_rule = $3,
			verified_head_repository = repo, verified_repository_head_sha = head_sha,
			verified_repository_event_at = $2, verified_repository_pull_repository_id = null,
			verified_repository_pull_request_id = null
		where repo = $1 and number in (74, 75)`, repository, at, delivery.AttributionRuleVersion)
	if conflicting {
		replacementRepoID, replacementPullID := repositoryID+1, apitest.TestPullID(repositoryID+1, 9073)
		boundTask := "build"
		if proof == "conflicting-launch-other-task" {
			boundTask = "unassigned"
		}
		if placementRepository != repository {
			replacementRepoID, replacementPullID = repositoryID, apitest.TestPullID(repositoryID, 9073)
			apitest.RecordMerge(t, rig.Database, placementRepository, 73, rig.Issue.Key, "main")
			apitest.SeedExec(t, rig.Database, "retain the contradictory renamed candidate without proof", `
				update pull_request_heads set pull_repository_id = $2, pull_request_id = $3,
					attribution_complete = true, attribution_rule = $4, head_ref = $5, event_at = $6, checked_at = $6
				where repo = $1 and number = 73`, placementRepository, repositoryID, originalID, delivery.AttributionRuleVersion, branch, at)
		}
		apitest.SeedExec(t, rig.Database, "store an independently bound replacement conflicting with the original source", `
			insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
			select $1, 73, issue_key, task_key, $3, $4 from workflow_task_slots
			where issue_key = $2 and task_id = $5
			on conflict (repo, number) do update set task_key = excluded.task_key, original_repository_id = excluded.original_repository_id,
				original_pull_request_id = excluded.original_pull_request_id`, repository, rig.Issue.Key, replacementRepoID, replacementPullID, boundTask)
		apitest.SeedExec(t, rig.Database, "make the conflicting replacement a checked candidate without repository proof", `
			update pull_request_heads set pull_repository_id = $2, pull_request_id = $3
			where repo = $1 and number = 73`, repository, replacementRepoID, replacementPullID)
		if siblingBindings {
			apitest.SeedExec(t, rig.Database, "bind the original identity at the current name alongside the conflicting former binding", `
				insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
				select $1, 73, issue_key, task_key, $3, $4 from workflow_task_slots
				where issue_key = $2 and task_id = 'build'`, placementRepository, rig.Issue.Key, repositoryID, originalID)
			apitest.SeedExec(t, rig.Database, "let both bindings identify the same original pull",
				`update workflow_task_pull_requests set original_pull_request_id = $2 where repo = $1 and number = 73`, repository, originalID)
			offers, err := stalePullRequestHeads(t.Context(), rig.Database.Pool, 50)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(offers, func(offer delivery.PullRequestHead) bool {
				return offer.Repo == placementRepository && offer.Number == 73 &&
					offer.PullRepositoryID == repositoryID && offer.PullRequestID == originalID
			}) {
				t.Fatalf("agreeing bindings must offer recovery for %s#73 with original IDs: %+v", placementRepository, offers)
			}
			apitest.SeedExec(t, rig.Database, "restore the conflicting former binding",
				`update workflow_task_pull_requests set original_pull_request_id = $2 where repo = $1 and number = 73`, repository, replacementPullID)
		}
		if independentPull {
			apitest.RecordMerge(t, rig.Database, independentRepository, 73, rig.Issue.Key, "main")
			apitest.SeedExec(t, rig.Database, "record a checked pull for the independent task on the same branch and number", `
				update pull_request_heads set pull_repository_id = $2, pull_request_id = $3,
					attribution_complete = true, attribution_rule = $4, head_ref = $5, event_at = $6, checked_at = $6
				where repo = $1 and number = 73`, independentRepository, independentRepoID, independentPullID,
				delivery.AttributionRuleVersion, branch, at)
		}
		offers, err := stalePullRequestHeads(t.Context(), rig.Database.Pool, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			if (offer.Repo == repository || offer.Repo == placementRepository) && offer.Number == 73 {
				t.Errorf("contradictory binding and launch authorized a recovery offer: %+v", offer)
			}
		}
		if independentPull {
			if !slices.ContainsFunc(offers, func(offer delivery.PullRequestHead) bool {
				return offer.Repo == independentRepository && offer.Number == 73 &&
					offer.PullRepositoryID == independentRepoID && offer.PullRequestID == independentPullID
			}) {
				t.Fatalf("the unrelated task lost its own recovery offer: %+v", offers)
			}
			return
		}
		if borrowedBinding {
			apitest.SeedExec(t, rig.Database, "keep a matching legacy observation with no provider IDs in its proof", `
				update pull_request_heads set verified_head_repository = repo, verified_repository_head_sha = head_sha,
					verified_repository_event_at = event_at, verified_repository_pull_repository_id = null,
					verified_repository_pull_request_id = null where repo = $1 and number = 73`, placementRepository)
			offers, err = stalePullRequestHeads(t.Context(), rig.Database.Pool, 50)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(offers, func(offer delivery.PullRequestHead) bool {
				return offer.Repo == placementRepository && offer.Number == 73
			}) {
				t.Errorf("a legacy observation let the second placement reuse a disputed binding: %+v", offers)
			}
			return
		}
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" ||
			slices.ContainsFunc(got.PullRequests, func(p apitest.OriginalPullSnapshot) bool { return p.Protected }) {
			t.Errorf("the conflicting binding authorized replacement delivery: %+v", got)
		}
		return
	}
	if renamed {
		apitest.SeedExec(t, rig.Database, "retain the original merge under the new repository name", `
			update pull_request_heads set repo = $2 where repo = $1 and number = 73`, repository, currentRepository)
		if proof == "renamed-updated-opening" {
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), currentRepository)
		}
		apitest.RecordMerge(t, rig.Database, repository, 73, other.Key, "main")
		apitest.SeedExec(t, rig.Database, "record a new repository and same-head pull at the original name", `
			update pull_request_heads set pull_repository_id = $2, pull_request_id = $3
			where repo = $1 and number = 73`, repository, repositoryID+1, apitest.TestPullID(repositoryID+1, 9073))
		apitest.VerifyFixturePullRepository(t, rig.Database, repository, 73)
		replacement, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repository, 73)
		if err != nil || replacement.InRepository == nil || !*replacement.InRepository ||
			replacement.RepositoryID != repositoryID+1 || replacement.Head != apitest.HeadCommit {
			t.Fatalf("fixture premise: an independently proved replacement occupies the original name: %+v, %v", replacement, err)
		}
		offers, err := stalePullRequestHeads(t.Context(), rig.Database.Pool, 50)
		if err != nil {
			t.Fatal(err)
		}
		var replacementUnread bool
		for _, offer := range offers {
			if offer.Repo == repository && offer.Number == 73 {
				replacementUnread = offer.PullRepositoryID == 0 && offer.PullRequestID == 0
			}
		}
		if !replacementUnread {
			t.Fatalf("fixture premise: the replacement must have an ordinary unread offer: %+v", offers)
		}
		apitest.SeedExec(t, rig.Database, "settle the replacement's ordinary attribution offer independently of repository proof", `
			update pull_request_heads set checked_at = event_at, attribution_rule = $2
			where repo = $1 and number = 73`, repository, delivery.AttributionRuleVersion)
		offers, err = stalePullRequestHeads(t.Context(), rig.Database.Pool, 50)
		if err != nil {
			t.Fatal(err)
		}
		var originalOffered bool
		for _, offer := range offers {
			if offer.Repo == repository && offer.Number == 73 {
				t.Fatalf("the replacement is still due for unrelated ordinary work: %+v", offer)
			}
			if offer.Repo == currentRepository && offer.Number == 73 {
				originalOffered = offer.PullRepositoryID == repositoryID && offer.PullRequestID == originalID
			}
		}
		if !originalOffered {
			t.Fatalf("the exact original is missing from the repository proof offers: %+v", offers)
		}
	}
	if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0] != pending || reads.Load() != 0 {
		t.Fatalf("the checked legacy pull carried an unproved merged head or caused a read: %+v, reads=%d", got.Legacy, reads.Load())
	}
	if proof == "legacy" {
		var hasBinding bool
		err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_task_pull_requests
			where issue_key = $1 and number = 73
			  and (original_repository_id is not null or original_pull_request_id is not null))`, rig.Issue.Key).Scan(&hasBinding)
		if err != nil || hasBinding {
			t.Fatalf("fixture premise: legacy recovery has a binding with provider IDs = %t, error %v", hasBinding, err)
		}
	}
	var refreshes atomic.Int64
	var unrelatedReads atomic.Int64
	for _, number := range []int{74, 75, 76} {
		rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repository, number),
			func(w http.ResponseWriter, _ *http.Request) {
				unrelatedReads.Add(1)
				w.WriteHeader(http.StatusNotFound)
			})
	}
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/73", currentRepository), func(w http.ResponseWriter, _ *http.Request) {
		refreshes.Add(1)
		payload := apitest.AfterMergePull(rig.Issue.Key, 73, apitest.HeadCommit, branch, "main",
			apitest.BaseMergeCommit, at.Format(time.RFC3339Nano))
		payload["updated_at"] = at.Format(time.RFC3339Nano)
		if renamed {
			current := map[string]any{"id": repositoryID, "full_name": currentRepository}
			payload["head"].(map[string]any)["repo"] = current
			payload["base"].(map[string]any)["repo"] = current
		}
		core.WriteJSON(w, http.StatusOK, payload)
	})
	runLegacyPullReconcile(t, rig)
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("ordinary reconciliation read the imported pull %d times, want one", got)
	}
	after := read(worker)
	if len(after.Legacy) != 1 || len(after.PullRequests) != 1 || after.PullRequests[0].Number != 73 {
		t.Fatalf("readback of the exact launch added unrelated delivery or omitted the merge: %+v", after)
	}
	if proof != "legacy" && (!after.PullRequests[0].Protected || after.PullRequests[0].Merge != apitest.BaseMergeCommit ||
		after.PullRequests[0].Repository != currentRepository) {
		t.Fatalf("the recovered original lost its protected merge %s: %+v", apitest.BaseMergeCommit, after.PullRequests[0])
	}
	legacy := after.Legacy[0]
	if legacy.Claim != claim || legacy.Launch != 1 || legacy.Repository != repository ||
		legacy.Number != 73 || legacy.Branch != branch || legacy.Head != apitest.HeadCommit {
		t.Fatalf("the launch got a different merge: %+v", legacy)
	}
	if unrelated := read(rig.Worker(t, "session-another-implementer")); len(unrelated.Legacy) != 0 {
		t.Fatalf("another session got the original launch's merge: %+v", unrelated.Legacy)
	}
	if proof == "renamed-binding" {
		apitest.SeedExec(t, rig.Database, "attribute the known renamed observation to another issue", `
			update pull_request_heads set issue_key = $2 where repo = $1 and number = 73`, currentRepository, other.Key)
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" || len(got.PullRequests) != 0 {
			t.Errorf("another issue's renamed observation supplied the original merge: %+v", got)
		}
		apitest.SeedExec(t, rig.Database, "restore the original issue attribution", `
			update pull_request_heads set issue_key = $2 where repo = $1 and number = 73`, currentRepository, rig.Issue.Key)
	}
	if proof == "renamed-launch" {
		apitest.SeedExec(t, rig.Database, "mark the matching renamed observation as discovered by a result read", `
			insert into pull_request_commit_read_heads (repo, number) values (lower($1), 73)`, currentRepository)
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" {
			t.Fatalf("the marked row supplied the imported merge by ID: %+v", got)
		}
		apitest.SeedExec(t, rig.Database, "restore the confirmed identity of the exact renamed observation", `
			delete from pull_request_commit_read_heads where repo = lower($1) and number = 73`, currentRepository)
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != apitest.HeadCommit {
			t.Fatalf("the confirmed renamed observation did not supply the imported merge: %+v", got)
		}
		archiveHead, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repository, 73, repositoryID, originalID)
		if err != nil || archiveHead.Head != apitest.HeadCommit || archiveHead.Repository != currentRepository || archiveHead.State != "merged" || !archiveHead.Identified() {
			t.Fatalf("the confirmed alias did not supply the merged head for cancellation: %+v (%v)", archiveHead, err)
		}
		apitest.SeedExec(t, rig.Database, "make the complete replacement the newest original-name observation", `
			update pull_request_heads set issue_key = $2, event_at = $3, checked_at = $3
			where repo = $1 and number = 73`, repository, rig.Issue.Key, at.Add(time.Second))
		apitest.SeedExec(t, rig.Database, "mark the newer original-name observation as discovered by a result read", `
			insert into pull_request_commit_read_heads (repo, number) values (lower($1), 73)`, repository)
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" || len(got.PullRequests) != 0 {
			t.Fatalf("the older alias supplied the imported merge despite the newer marked original: %+v", got)
		}
		if head, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repository, 73, repositoryID, originalID); err != nil || head.Identified() {
			t.Fatalf("the newer marked original left a merged head eligible for cancellation: %+v (%v)", head, err)
		}
		apitest.SeedExec(t, rig.Database, "remove the result-read mark before testing a genuinely incomplete observation", `
			delete from pull_request_commit_read_heads where repo = lower($1) and number = 73`, repository)

		apitest.SeedExec(t, rig.Database, "keep the old positive alias beside a newer incomplete original observation", `
			update pull_request_heads set issue_key = $2, pull_repository_id = $3, pull_request_id = null,
				event_at = $4, checked_at = $4, verified_head_repository = null
			where repo = $1 and number = 73`, repository, rig.Issue.Key, repositoryID, at.Add(time.Second))
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" || len(got.PullRequests) != 0 {
			t.Errorf("an older alias supplied the merge despite the newer incomplete original: %+v", got)
		}
		if head, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repository, 73, repositoryID, originalID); err != nil || head.Identified() {
			t.Fatalf("the newer incomplete original left a merged head eligible for cancellation: %+v (%v)", head, err)
		}
	}
	if renamed {
		apitest.SeedExec(t, rig.Database, "give the proved replacement the same issue and branch as the assigned pull", `
			update pull_request_heads set issue_key = $2
			where repo = $1 and number = 73`, repository, rig.Issue.Key)
		apitest.SeedExec(t, rig.Database, "leave a current merge observation with the original pull ID missing", `
			update pull_request_heads set pull_request_id = null,
				verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
			where repo = $1 and number = 73`, currentRepository)
		if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != "" || len(got.PullRequests) != 0 {
			t.Fatalf("the known pull accepted a missing ID or the replacement at the old name: %+v", got)
		}
		if reads.Load() != 0 || unrelatedReads.Load() != 0 || refreshes.Load() != 1 {
			t.Fatalf("unexpected provider reads: former name=%d, original=%d, unrelated=%d",
				reads.Load(), refreshes.Load(), unrelatedReads.Load())
		}
		return
	}
	apitest.RecordMerge(t, rig.Database, repository, 76, rig.Issue.Key, "main")
	apitest.SeedExec(t, rig.Database, "record a single exact branch match without a launch assignment",
		`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`,
		repository, 76, unassignedBranch)
	apitest.VerifyFixturePullRepository(t, rig.Database, repository, 76)
	if got := read(unassigned); len(got.Legacy) != 0 || len(got.PullRequests) != 1 || got.PullRequests[0].Number != 73 {
		t.Fatalf("an unnumbered launch inherited a merge or changed native delivery: %+v", got)
	}
	apitest.SeedExec(t, rig.Database, "retain the immutable binding for the same imported pull", `
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		select $1, 73, issue_key, task_key, $3, $4 from workflow_task_slots
		where issue_key = $2 and task_id = 'build'
		on conflict (repo, number) do update set original_repository_id = excluded.original_repository_id,
			original_pull_request_id = excluded.original_pull_request_id`, repository, rig.Issue.Key, repositoryID, originalID)
	if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Head != apitest.HeadCommit {
		t.Fatalf("the exact original binding did not retain the merged head: %+v", got.Legacy)
	}
	replacementID := apitest.TestPullID(repositoryID, 9073)
	apitest.SeedExec(t, rig.Database, "record a replacement at the same head and its independent repository proof", `
		update pull_request_heads set pull_request_id = $2, verified_repository_pull_request_id = $2
		where repo = $1 and number = 73`, repository, replacementID)
	pull, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repository, 73)
	if err != nil || pull.InRepository == nil || !*pull.InRepository || pull.RepositoryID != repositoryID ||
		pull.PullRequestID != replacementID || pull.Head != apitest.HeadCommit {
		t.Fatalf("fixture premise: the replacement has its own repository proof at the original head: %+v, %v", pull, err)
	}
	if got := read(worker); len(got.Legacy) != 1 || got.Legacy[0].Number != 73 || got.Legacy[0].Head != "" {
		t.Fatalf("the replacement's proof satisfied the retained import's original binding: %+v", got.Legacy)
	}
	if proof != "legacy" {
		apitest.SeedExec(t, rig.Database, "make the replacement and unassigned pull need proof", `
			update pull_request_heads set verified_head_repository = repo,
				verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
				verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null,
				checked_at = $2, attribution_rule = $3 where repo = $1 and number in (73, 76)`,
			repository, at, delivery.AttributionRuleVersion)
		apitest.SeedExec(t, rig.Database, "leave the signed placement as the only original identity",
			`update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
			where issue_key = $1 and repo = $2 and number = 73`, rig.Issue.Key, repository)
		runKnownBaseReconcilePass(t, rig, time.Hour)
	}
	if reads.Load() != 0 || refreshes.Load() != 1 || unrelatedReads.Load() != 0 {
		t.Fatalf("workflow and recovery reads reached the provider: other reads=%d, assigned reads=%d, unrelated reads=%d",
			reads.Load(), refreshes.Load(), unrelatedReads.Load())
	}
}

func TestOpeningPullDefaultChecksUseTheSingleBoundSubject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	var issueReads atomic.Int64
	rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
		issueReads.Add(1)
		fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
	})
	unread := testserver.ServeOriginalPull(t, rig, http.StatusNotFound, "")
	importBody := map[string]any{"project": project, "external": "acme/widgets#73"}
	created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", importBody, "alice")
	rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "import the pull request while its head is unreadable", created, http.StatusCreated)).Key
	if issueReads.Load() != 1 || unread.Load() != 1 {
		t.Fatalf("the import issued %d GitHub issue reads and %d pull request reads, want one of each", issueReads.Load(), unread.Load())
	}
	waiting := testserver.ReadOriginalPullWorkflow(t, rig)
	if waiting.OpeningGitHubReference == nil || waiting.OpeningGitHubReference.Kind != "" || waiting.OpeningPullRequest != nil || waiting.Plan != nil {
		t.Fatalf("unread opening pull request yielded an ordinary default or selected work: %+v", waiting)
	}
	apitest.SeedExec(t, rig.Database, "reproduce an import from before the typed creation fact", `
		update events set payload = payload - 'opening_github_reference' where issue_key = $1 and type = 'issue.created'`,
		rig.Issue.Key)
	calls := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	stored := testserver.ReadOriginalPullWorkflow(t, rig)
	if stored.OpeningPullRequest != nil || calls.Load() != 0 || issueReads.Load() != 1 || unread.Load() != 1 {
		t.Fatalf("a workflow read retried the provider or returned unrecorded evidence: %+v, issue reads=%d, pull reads=%d",
			stored, issueReads.Load(), calls.Load())
	}
	retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", importBody, "alice")
	reopened := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "resolve the original issue by retrying the authorized import", retried, http.StatusOK))
	if reopened.Key != rig.Issue.Key || calls.Load() != 1 || issueReads.Load() != 2 {
		t.Fatalf("retry returned %s with %d issue reads and %d pull requests, want %s with one new read of each",
			reopened.Key, issueReads.Load(), calls.Load(), rig.Issue.Key)
	}
	var typedCreation bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload ? 'opening_github_reference' from events
		where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key).Scan(&typedCreation); err != nil || typedCreation {
		t.Fatalf("retry rewrote issue.created: typed=%t, err=%v", typedCreation, err)
	}
	ready := testserver.ReadOriginalPullWorkflow(t, rig)
	if p := ready.OpeningPullRequest; p == nil || p.Repository != repo || p.Number != 73 || ready.Plan != nil || len(ready.PullRequests) != 0 {
		t.Fatalf("unplanned workflow = %+v, want the verified opening pull request as input to the plan holder", ready)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "select the check-only default", rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "test", "role": "tester"},
			{"id": "review", "role": "reviewer"},
			{"id": "acceptance", "role": "acceptance", "needs": []string{"test", "review"}, "repository": repo, "pull_request": 73, "merges": true},
		},
	}), http.StatusOK)
	readCount, issueCount := calls.Load(), issueReads.Load()
	selected := testserver.ReadOriginalPullWorkflow(t, rig)
	if selected.Plan == nil || selected.Plan.ID != id || len(selected.PullRequests) != 1 || selected.OpeningPullRequest == nil {
		t.Fatalf("selected default = %+v, want one bound pull request shared by its checks", selected)
	}
	for _, role := range []string{"test", "review"} {
		team := uuid.NewString()
		attempt := rig.Take(t, role, team)
		body := map[string]any{
			"team_run": team, "session": rig.Worker(t, "session-"+role).Token,
			"binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt),
			"repository": "acme/unrelated", "pull_request": 73,
		}
		path := "/runs/" + attempt + "/launches/1"
		apitest.WantStatus(t, "refuse checkout of a similarly numbered pull request in another repository",
			rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
		if calls.Load() != readCount || issueReads.Load() != issueCount {
			t.Fatalf("the workflow read, take or refused %s confirmation contacted GitHub", role)
		}
		delete(body, "repository")
		delete(body, "pull_request")
		result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the default check at the bound pull request",
			rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
		repositoryID, pullID := apitest.TestPullIDs(repo, 73)
		if p := result.Placement; p == nil || p.Repository != repo || p.PullRequest != 73 || p.Revision != apitest.TaskWorkflowHead ||
			p.RepositoryID != repositoryID || p.PullID != pullID {
			t.Fatalf("%s placement = %+v, want %s#73 at %s with ids %d/%d", role, p, repo, apitest.TaskWorkflowHead, repositoryID, pullID)
		}
		if role == "review" {
			readCount++
		}
		if calls.Load() != readCount || issueReads.Load() != issueCount {
			t.Fatalf("%s confirmation used %d issue reads and %d pull reads, want %d and %d",
				role, issueReads.Load(), calls.Load(), issueCount, readCount)
		}
	}
}

func TestOpeningPullDefaultRefusesAReplacementAtTheSameHead(t *testing.T) {
	t.Parallel()
	t.Run("shorthand", func(t *testing.T) {
		testOpeningPullDefaultRefusesAReplacement(t, "acme/widgets#73")
	})
	t.Run("explicit pull URL", func(t *testing.T) {
		testOpeningPullDefaultRefusesAReplacement(t, "https://github.com/acme/widgets/pull/73")
	})
}

func testOpeningPullDefaultRefusesAReplacement(t *testing.T, external string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	const number = 73
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
	})
	calls := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	imported := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "external": external}, "alice")
	rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "verify and import the opening pull", imported, http.StatusCreated)).Key
	if calls.Load() != 1 {
		t.Fatalf("the original import issued %d GitHub pull reads, want one", calls.Load())
	}
	apitest.WantStatus(t, "select the check-only default", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "review", "role": "reviewer"},
			{"id": "acceptance", "role": "acceptance", "needs": []string{"review"}, "repository": repo, "pull_request": number, "merges": true},
		},
	}), http.StatusOK)
	assertOpening := func() {
		t.Helper()
		answer := testserver.ReadOriginalPullWorkflow(t, rig)
		p := answer.OpeningPullRequest
		if p == nil || p.Repository != repo || p.Number != number || p.RepositoryID != repositoryID || p.PullID != pullID {
			t.Errorf("opening pull = %+v, want original %s#%d with immutable ids %d/%d", p, repo, number, repositoryID, pullID)
		}
	}
	assertOpening()
	team := uuid.NewString()
	attempt := rig.Take(t, "review", team)
	path := "/runs/" + attempt + "/launches/1"
	body := map[string]any{
		"team_run": team, "session": rig.Worker(t, "session-review").Token,
		"binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt),
		"repository": repo, "pull_request": number, "revision": apitest.TaskWorkflowHead,
	}
	for _, replacement := range []struct {
		repositoryID int64
		pullID       int64
	}{{repositoryID, pullID + 1}, {repositoryID + 1, pullID}} {
		apitest.SeedExec(t, rig.Database, "replace one observed immutable id but keep the name, number and head", `
			update pull_request_heads set pull_repository_id = $1, pull_request_id = $2
			where repo = $3 and number = $4 and head_sha = $5`,
			replacement.repositoryID, replacement.pullID, repo, number, apitest.TaskWorkflowHead)
		observed, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, number)
		if err != nil || observed.Head != apitest.TaskWorkflowHead ||
			observed.RepositoryID != replacement.repositoryID || observed.PullRequestID != replacement.pullID {
			t.Fatalf("replacement at the exact head = %+v, error %v, want immutable ids %d/%d",
				observed, err, replacement.repositoryID, replacement.pullID)
		}
		assertOpening()
		apitest.WantStatus(t, "refuse to confirm a replacement pull at the same head",
			rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
	}
	apitest.SeedExec(t, rig.Database, "restore the originally imported repository and pull ids", `
		update pull_request_heads set pull_repository_id = $1, pull_request_id = $2
		where repo = $3 and number = $4`, repositoryID, pullID, repo, number)
	unavailable := testserver.ServeOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
	apitest.WantStatus(t, "refuse to bind while GitHub cannot verify the original opening pull",
		rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusConflict)
	var launches int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches
		where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt).Scan(&launches); err != nil || launches != 0 || unavailable.Load() != 1 {
		t.Fatalf("unproved opening launch: rows=%d, provider reads=%d, query error=%v", launches, unavailable.Load(), err)
	}
	restored := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the restored opening pull",
		rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.PullID != pullID || p.RepositoryID != repositoryID || p.Revision != apitest.TaskWorkflowHead || restored.Load() != 1 {
		t.Fatalf("restored launch placement = %+v, provider reads=%d, want original ids %d/%d at %s and one read",
			p, restored.Load(), repositoryID, pullID, apitest.TaskWorkflowHead)
	}
	unavailable = testserver.ServeOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
	replayed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the same bound opening while GitHub is unavailable",
		rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK))
	if p := replayed.Placement; p == nil || *p != *confirmed.Placement || unavailable.Load() != 0 {
		t.Fatalf("opening launch replay changed placement to %+v or read GitHub %d times", p, unavailable.Load())
	}
}

func TestTaskWorkflowReadsTheReportedPullInItsOwnRepository(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const originalRepo = "acme/widgets"
	const reportRepo = "acme/build"
	rig.ServeRepositoryRead(originalRepo)
	rig.ServeTaskPullIdentity(reportRepo, 73)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), originalRepo)
	apitest.WantStatus(t, "link both pull requests to the issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/acme/widgets/pull/73"},
			{"url": "https://github.com/acme/build/pull/73"},
		},
	}), http.StatusOK)
	apitest.WriteHead(t, rig.Database, originalRepo, 73, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.WriteHead(t, rig.Database, reportRepo, 73, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "repository": reportRepo})
	if got := testserver.ReadOriginalPullWorkflow(t, rig).PullRequests; len(got) != 0 {
		t.Fatalf("the links alone assigned pull requests: %+v", got)
	}
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-implementer")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "report the task's pull request in the second repository", rig.Submit(t, attempt, binding, worker, report.Facts{
		Summary: "Prepared the change", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: reportRepo, Number: 73},
	}), http.StatusOK)
	got := testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || got[0].Repository != reportRepo || got[0].Number != 73 || got[0].Head != apitest.TaskWorkflowHead {
		t.Fatalf("task workflow exposes %+v, want only the reported pull request in %s", got, reportRepo)
	}
	apitest.SeedExec(t, rig.Database, "record the second repository's protected base",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		reportRepo, strings.Repeat("c", 40))
	apitest.SeedExec(t, rig.Database, "record the reported pull request merged from a fork", `
		update pull_request_heads set state = 'merged', merge_commit_sha = $2,
			verified_head_repository = 'a-fork/build', verified_repository_head_sha = head_sha,
			verified_repository_event_at = event_at, verified_repository_pull_repository_id = pull_repository_id,
			verified_repository_pull_request_id = pull_request_id
		where repo = $1 and number = 73`, reportRepo, strings.Repeat("c", 40))
	got = testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || got[0].Protected {
		t.Fatalf("reported fork-head pull request counted as protected delivery: %+v", got)
	}
	apitest.SeedExec(t, rig.Database, "record exact evidence of the head being in the source repository",
		`update pull_request_heads set verified_head_repository = repo where repo = $1 and number = 73`, reportRepo)
	got = testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || !got[0].Protected {
		t.Fatalf("same-repository protected merge was lost: %+v", got)
	}
}

// TestAPlanOfABotsOpenPullRequestDeliversItsAcceptedHeadByItsMerge runs an issue whose work is the
// open pull request P that a bot pushed on deps/x, with no implementer: the owner's plan, a review
// and the owner's acceptance that names P, and the default of the issue Dispatch opened for P, which
// adds a test. The checks pass at P's head and the owner accepts that head. P's merge at that head is
// the delivery of the acceptance alone, and a merge at a later head delivers nothing.
func TestAPlanOfABotsOpenPullRequestDeliversItsAcceptedHeadByItsMerge(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name          string
		opened, later bool
	}{
		{name: "owner plan"},
		{name: "owner plan merged at a later head", later: true},
		{name: "default of the opening pull request", opened: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			checks := []string{"review"}
			plan := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{
				{"id": "review", "role": "reviewer"},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": checks, "repository": repo, "pull_request": 73, "merges": true},
			}}
			take := func(task, team string) string { return rig.Take(t, task, team) }
			if tc.opened {
				checks = []string{"test", "review"}
				plan["tasks"] = []map[string]any{
					{"id": "test", "role": "tester"},
					{"id": "review", "role": "reviewer"},
					{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": checks, "repository": repo, "pull_request": 73, "merges": true},
				}
				rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
				})
				created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "external": "acme/widgets#73"}, "alice")
				rig.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "open the issue for the pull request", created, http.StatusCreated))
			} else {
				document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
					":::plan_task{#review}\nReview the dependency bump.\n:::\n\n:::plan_task{#acceptance}\nAccept the dependency bump.\n:::\n")
				testserver.AwaitSettled(t, rig.Database, document.ID)
				plan["source"], plan["artifact_id"], plan["version"] = "owner", document.ID, 1
				take = func(task, team string) string {
					path := "/tasks/" + url.PathEscape(document.RefKey+"#"+task+"@1") + "/take"
					return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the authored "+task, rig.Call(t, http.MethodPost, path,
						rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))), http.StatusOK)).Attempt
				}
			}
			apitest.WantStatus(t, "select the plan of the open pull request", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, plan), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the task workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			if selected := read(); len(selected.PullRequests) != 1 || selected.PullRequests[0].Number != 73 || selected.PullRequests[0].Head != apitest.TaskWorkflowHead {
				t.Fatalf("the selected plan works on %+v, want P alone at its head", selected.PullRequests)
			}
			owner := rig.Worker(t, "session-owner")
			apitest.WantStatus(t, "name the owner's session as the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			team := uuid.NewString()
			run := func(task string, worker testserver.TourCaller, body string) string {
				t.Helper()
				attempt := take(task, team)
				binding := rig.ConfirmAuthor(t, attempt, team, worker)
				apitest.WantStatus(t, "report "+task+" at P's head", rig.Submit(t, attempt, binding, worker, report.Facts{
					Summary: "Passed " + task, Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: body,
				}), http.StatusOK)
				return attempt
			}
			for _, check := range checks {
				run(check, rig.Worker(t, "session-"+check), "{}")
			}
			settled := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Settler: apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
			checked := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: repo, Head: apitest.TaskWorkflowHead, PullRequests: []int{73}})
			if _, err := apidelivery.CheckStatesSettlerPublishForTest(settled.Settler, t.Context(), rig.Issue.Key, nil, 0, *apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{
				Artifact: &rig.Issue.Document, PullScopeOwed: settled.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{checked},
			})); err != nil {
				t.Fatalf("settle the checks' reports at P's head: %v", err)
			}
			acceptance := run("acceptance", owner, "")
			landed := apitest.TaskWorkflowHead
			if tc.later {
				landed = strings.Repeat("e", 40)
			}
			when := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: repo, Number: 73, HeadSHA: landed, HeadRef: "deps/x", BaseRef: "main", IssueKey: &rig.Issue.Key, AttributionSource: "branch",
				AttributionComplete: true, State: "merged", MergeCommitSHA: strings.Repeat("d", 40),
				MergedAt: &when, EventAt: &when, CheckedAt: &when, VerifiedHeadRepository: repo,
			})); err != nil {
				t.Fatal(err)
			}
			var merged workflowstore.TaskWorkflow
			for _, pruned := range []bool{false, true} {
				if pruned {
					computed, err := apidelivery.CheckStatesSettlerComputeForTest(settled.Settler, t.Context(), rig.Issue.Key)
					if err != nil {
						t.Fatalf("compute the check states after P's merge: %v", err)
					}
					(*apidelivery.CheckStatesComputedPullScopeOwedForTest(&computed)) = settled.ScopeMarks(t)
					if _, err := apidelivery.CheckStatesSettlerPublishForTest(settled.Settler, t.Context(), rig.Issue.Key, nil, 0, computed); err != nil {
						t.Fatalf("drop P's check set after its merge: %v", err)
					}
				}
				merged = read()
				if pruned && len(merged.Checks) != 0 {
					t.Fatalf("the settlement after P's merge kept the check sets %+v", merged.Checks)
				}
				var delivered []string
				for _, attempt := range merged.Attempts {
					if attempt.Delivered {
						delivered = append(delivered, attempt.ID)
					}
				}
				for _, slot := range merged.Tasks {
					ready := slot.DeliveryReady != nil && *slot.DeliveryReady
					if want := slot.ID == "acceptance" && !tc.later; ready != want || slices.Contains(delivered, slot.Attempt) != want {
						t.Fatalf("P's merge at %s (check set dropped: %t) left the task %s delivery ready %t and its attempt delivered %t, want %t: the acceptance alone, at P's accepted head",
							landed, pruned, slot.ID, ready, slices.Contains(delivered, slot.Attempt), want)
					}
				}
				if !tc.later && len(delivered) != 1 {
					t.Fatalf("P's merge (check set dropped: %t) delivered the attempts %v, want the acceptance %s alone", pruned, delivered, acceptance)
				}
			}
			accepted := apitest.TaskAttemptIn(t, merged, acceptance)
			if launch := accepted.LatestLaunch(); launch == nil || launch.Placement == nil ||
				launch.Placement.Repository != repo || launch.Placement.PullRequest != 73 || launch.Placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the acceptance %s was bound to %+v, want P at its head %s", acceptance, launch, apitest.TaskWorkflowHead)
			}
		})
	}
}

func TestProducerFreePullChecksRequireRenewedAssignment(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 73
	const first, next = apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	for _, origin := range []string{"opening", "opening_returns", "opening_legacy_worker", "opening_shared_binding",
		"opening_shared_tester", "opening_shared_tester_returns", "opening_shared_tester_rollback", "imported", "workflow_import", "link_only"} {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			base, variant := origin, ""
			for _, suffix := range []string{"_returns", "_rollback"} {
				if trimmed, found := strings.CutSuffix(origin, suffix); found {
					base, variant = trimmed, suffix
				}
			}
			returns, rollback := variant == "_returns", variant == "_rollback"
			testingReceipt := base == "opening_shared_tester"
			sharedBinding := base == "opening_shared_binding" || testingReceipt
			legacyWorker := base == "opening_legacy_worker"
			isOpening := base == "opening" || legacyWorker || sharedBinding
			workflowImport := origin == "workflow_import"
			role, firstLaunch := "reviewer", first
			if testingReceipt {
				role, firstLaunch = "tester", apitest.NearHeadCommit
			}
			rig := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			if isOpening || workflowImport || origin == "link_only" {
				api.ServerDepsForTest(rig.Served).MergeWindowRepos = []string{repo}
				apitest.SeedExec(t, rig.Database, "register the pull's repository and required check", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, array['Dispatch verification'], now())`,
					repo, apitest.OriginalPullBaseCommit)
			}
			moved := false
			observe := func(head string, issue *string) {
				t.Helper()
				if head != first || testingReceipt || moved {
					moved = true
					rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/pulls/73", func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"id":%d,"number":73,"state":"open","user":{"login":"renovate[bot]"},"head":{"ref":"deps/x","sha":%q,"repo":{"full_name":%q,"id":%d}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q,"id":%d}}}`,
							pullID, head, repo, repositoryID, apitest.OriginalPullBaseCommit, repo, repositoryID)
					})
				}
				at := time.Now()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: repo, Number: number, HeadSHA: head, HeadRef: "deps/x", BaseRef: "main", IssueKey: issue,
					AttributionSource: "branch", AttributionComplete: true, State: "open", EventAt: &at, CheckedAt: &at,
					PullRequestAuthor: "renovate[bot]", VerifiedHeadRepository: repo, BaseSHA: apitest.OriginalPullBaseCommit,
				})); err != nil {
					t.Fatalf("record the ordinary pull observation: %v", err)
				}
			}
			rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{
					"ref": "refs/heads/main", "object": map[string]string{"sha": apitest.OriginalPullBaseCommit, "type": "commit"},
				})
			})
			rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/commits/"+first+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, []any{})
			})
			if isOpening {
				rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
				})
				created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "external": "acme/widgets#73"}, "alice")
				rig.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "open a Dispatch issue for the bot's pull", created, http.StatusCreated))
			} else {
				apitest.WantStatus(t, "link the pre-existing GitHub pull", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
					"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/73", "kind": "github_pr"}},
				}), http.StatusOK)
			}

			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			bindingOfPull := func() (string, string, error) {
				t.Helper()
				return workflowstore.TaskPullBinding(t.Context(), rig.Database.Pool, repo, number)
			}
			if origin == "link_only" {
				rig.SetPlan(t, map[string]any{"id": "unrelated-review", "role": "reviewer", "merges": false})
				observe(next, &rig.Issue.Key)
				if seen, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, number); err != nil ||
					seen.Head != next || seen.Issue != rig.Issue.Key || !seen.AttributionComplete {
					t.Fatalf("linked pull was not attributed to %s at %s: %+v (%v)", rig.Issue.Key, next, seen, err)
				}
				got := f.Workflow(t)
				plan := testserver.ReadOriginalPullWorkflow(t, rig)
				if issue, task, err := bindingOfPull(); err != pgx.ErrNoRows || plan.OpeningPullRequest != nil ||
					plan.Plan == nil || len(got.Tasks) != 1 || len(got.Attempts) != 0 {
					t.Fatalf("an observed linked pull selected work in an unrelated plan: binding=%s/%s (%v), plan=%+v, workflow=%+v", issue, task, err, plan.Plan, got)
				}
				attempt := rig.Take(t, "unrelated-review", f.Team)
				worker := rig.Worker(t, "session-unrelated-review")
				launch := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the unrelated review without the linked pull",
					rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
						TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt),
					}), http.StatusOK))
				if launch.Placement == nil || launch.Placement.PullRequest != 0 || launch.Placement.Revision == next {
					t.Fatalf("the unrelated review inherited the linked pull's subject: %+v", launch.Placement)
				}
				return
			}

			task := map[string]any{"id": "check", "role": "reviewer", "agent": "checker", "repository": repo, "pull_request": number, "merges": true}
			tasks := []map[string]any{task}
			checkPull := number
			if sharedBinding {
				task = map[string]any{"id": "check", "role": role, "agent": "checker"}
				tasks = []map[string]any{task, {
					"id": "acceptance", "role": "acceptance", "needs": []string{"check"},
					"repository": repo, "pull_request": number, "merges": true,
				}}
				checkPull = 0
			}
			checker := rig.Worker(t, "session-checker-first")
			facts := func(head string) report.Facts {
				facts := report.Facts{Summary: "Checked the dependencies", Verdict: "pass", Commit: head, Body: "{}"}
				if testingReceipt {
					facts.Commit, facts.Verdict = "", ""
				}
				if !isOpening {
					facts.PullRequest = &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID}
				}
				return facts
			}
			var attempt, binding, firstResult string
			var receipt report.Receipt
			wantAttempts := 0
			var importedPlanID string
			if workflowImport {
				observe(first, &rig.Issue.Key)
				importedPlanID = uuid.NewString()
				wantAttempts = 1
			}
			if !t.Run("select_the_authorized_checking_assignment", func(t *testing.T) {
				if workflowImport {
					importID := uuid.NewString()
					attempt, binding = uuid.NewString(), uuid.NewString()
					checked := facts(first)
					checked.Body = ""
					receipt = report.Receipt{ID: uuid.NewString(), Issue: rig.Issue.Key, Run: attempt, Launch: 1,
						Session: checker.Token, Status: report.Applied, Facts: checked}
					placement := &report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Revision: first,
						Repository: repo, RepositoryID: repositoryID, PullRequest: number, PullID: pullID}
					apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
						"import_id": importID,
						"plan":      map[string]any{"id": importedPlanID, "source": "default", "generation": 1, "tasks": tasks},
						"attempts": []workflowstore.TaskImportAttempt{{
							ID: attempt, Task: "check", TeamRun: f.Team, Current: true, Decision: string(report.TaskPass), Report: &receipt,
							Launches: []workflowstore.TaskImportLaunch{{Number: 1, Session: checker.Token, Agent: "checker",
								BindingID: binding, Placement: placement}},
						}},
					}), importID, importedPlanID, 1)
				} else {
					rig.SetPlan(t, tasks...)
				}
			}) {
				return
			}
			if !workflowImport {
				observe(first, &rig.Issue.Key)
			}
			selected, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Plan == nil {
				t.Fatalf("read the authorized plan: %+v (%v)", selected, err)
			}
			if workflowImport && selected.Plan.ID != importedPlanID {
				t.Fatalf("selected plan = %q, want the imported plan %q", selected.Plan.ID, importedPlanID)
			}
			slot := apitest.TaskSlotIn(t, *selected, "check")
			if definition := selected.Plan.TaskByKey(slot.Key); definition == nil || definition.ProducesWork() ||
				definition.Role != role || definition.Agent != "checker" || definition.PullRequest != checkPull ||
				len(selected.Plan.Tasks) != len(tasks) || len(selected.Attempts) != wantAttempts {
				t.Fatalf("selected plan = %+v with %d attempts, want only the planned tasks and %d prior attempts", selected.Plan, len(selected.Attempts), wantAttempts)
			}
			if workflowImport && slot.Attempt != attempt {
				t.Fatalf("selected checking attempt = %q, want the imported attempt %q", slot.Attempt, attempt)
			}
			opening := selected.OpeningGitHubReference.PullRequest()
			if isOpening && (opening == nil || opening.RepositoryID != repositoryID || opening.PullID != pullID) ||
				!isOpening && opening != nil {
				t.Fatalf("%s plan has opening pull %+v, want only the bot's opening case to name the pull as its creation subject", origin, opening)
			}
			if workflowImport {
				if issue, task, err := bindingOfPull(); err != pgx.ErrNoRows {
					t.Fatalf("the imported plan had a separate pull binding before renewal: %s/%s (%v)", issue, task, err)
				}
			} else {
				boundSlot := slot.Key
				if sharedBinding {
					boundSlot = apitest.TaskSlotIn(t, *selected, "acceptance").Key
				}
				if issue, task, err := bindingOfPull(); err != nil || issue != rig.Issue.Key || task != boundSlot {
					t.Fatalf("pull binding = %s/%s (%v), want %s/%s", issue, task, err, rig.Issue.Key, boundSlot)
				}
				identity, err := workflowstore.TaskBoundPullIdentity(t.Context(), rig.Database.Pool, rig.Issue.Key, boundSlot, repo, number)
				if err != nil || identity.RepositoryID != repositoryID || identity.PullID != pullID {
					t.Fatalf("saved pull identity = %+v (%v), want repository %d and pull %d", identity, err, repositoryID, pullID)
				}
			}

			const proof = "manual-proof"
			verification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md",
				apitest.CheckStatesBlock(proof, apitest.CiCheckOrdinary, "Run the dependency check and its negative control.")).Artifact.ID
			testserver.AwaitSettled(t, rig.Database, verification)
			apitest.ApproveVersion(t, rig.Handler, verification, "alice", 1)
			api.ServerDepsForTest(rig.Served).ForwardMergeManualResults = true
			deps := *api.ServerDepsForTest(rig.Served)
			const forward = apitest.BaseMergeCommit
			var ordinaryReads, forwardReads atomic.Int64
			conflictWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input conflicts.ForwardMergeRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" || json.NewDecoder(r.Body).Decode(&input) != nil ||
					input.Repo != repo || input.Base != apitest.OriginalPullBaseCommit || len(input.Pairs) != 1 || input.Pairs[0].From != first {
					t.Error("the gate asked for a different forward-merge range")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				pair := input.Pairs[0]
				answer := conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{}}
				switch pair.To {
				case forward:
					forwardReads.Add(1)
					answer.BaseMergesOnly, answer.ConflictMerges = true, []string{forward}
				case next:
					ordinaryReads.Add(1)
				default:
					t.Error("the gate asked for an unexpected head")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if legacyWorker {
					core.WriteJSON(w, http.StatusOK, map[string][]map[string]any{"answers": {{
						"pair": answer.Pair, "forward_merge_only": false, "conflict_merges": answer.ConflictMerges,
					}}})
					return
				}
				core.WriteJSON(w, http.StatusOK, conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{answer}})
			}))
			t.Cleanup(conflictWorker.Close)
			deps.ConflictWorker = conflicts.NewClient(conflictWorker.URL, conflictWorker.Client())
			f.Settler = apidelivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			gate := apidelivery.NewGateReader(deps, deps.ConflictWorker)
			record := func(t *testing.T, worker testserver.TourCaller, head string) string {
				t.Helper()
				apitest.WantStatus(t, "publish the assigned checker", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
					map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: role, Session: worker.Token}}}), http.StatusOK)
				testserver.RequireHeldRole(t, rig.Database, rig.Issue.Key, worker.Token, role)
				body := apitest.ResultBody(proof, "pass", head, map[string]any{
					"actor": map[string]string{"kind": "session", "id": worker.Token}, "ran": true,
				})
				result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "write the assigned checker's fresh exact-head result",
					rig.Call(t, http.MethodPost, "/results", worker, body), http.StatusCreated)).Result
				if result.ID == "" || result.Session != worker.Token || result.Role != role || result.CommitSHA != head ||
					result.CarriedFrom != nil || result.Ran == nil || !*result.Ran || result.NegativeControl == "" {
					t.Fatalf("manual result = %+v, want the assigned checker's fresh result at %s", result, head)
				}
				settleRounds(t, f.Settler, rig.Issue.Key)
				return result.ID
			}
			confirm := func(t *testing.T, attempt string, input report.Binding) *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, input)
			}
			launch := func(t *testing.T, attempt string, worker testserver.TourCaller, head string, refuseOld bool) string {
				t.Helper()
				input := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), Session: worker.Token, AgentKey: "checker",
					ReadinessRevision: rig.LaunchRevision(t, attempt)}
				if refuseOld {
					stale := input
					stale.Revision = first
					apitest.RequireRefused(t, confirm(t, attempt, stale), http.StatusConflict, "RUN_REPORT_CONFLICT")
				}
				launched := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the authorized check at the bound revision",
					confirm(t, attempt, input), http.StatusOK))
				if p := launched.Placement; p == nil || p.Repository != repo || p.PullRequest != number || p.Revision != head ||
					p.RepositoryID != repositoryID || p.PullID != pullID {
					t.Fatalf("check placement = %+v, want the binding to %s#%d at %s", p, repo, number, head)
				}
				return input.BindingID
			}
			receiptAt := func(a workflowstore.TaskAttempt, id, head string) bool {
				if a.Report == nil || a.Report.ID != id {
					return false
				}
				if testingReceipt {
					return a.Report.Commit == "" && a.TestedCommit == head
				}
				return a.Report.Commit == head
			}
			if !t.Run("first_assignment_at_original_head", func(t *testing.T) {
				if workflowImport {
					firstResult = record(t, checker, first)
					return
				}
				if testingReceipt {
					observe(firstLaunch, &rig.Issue.Key)
				}
				attempt = rig.Take(t, "check", f.Team)
				binding = launch(t, attempt, checker, firstLaunch, false)
				if testingReceipt {
					observe(first, &rig.Issue.Key)
				}
				firstResult = record(t, checker, first)
				receipt = f.ReportFor(t, attempt, binding, checker, facts(first))
			}) {
				return
			}
			if rollback {
				apitest.SeedExec(t, rig.Database, "store a push invalidation as the renewal writes it", `
					update workflow_run_reports set task_decision = 'stale', check_serial = $3
					where issue_key = $1 and id = $2::uuid and task_decision = 'pass'`,
					rig.Issue.Key, receipt.ID, (int64(1)<<62)+apitest.TaskAttemptIn(t, f.Workflow(t), attempt).CheckSerial)
				record(t, checker, first)
				f.RequireStoredDecision(t, receipt.ID, "stale")
				if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.PassStands {
					t.Fatalf("a later pass at the checked commit made the invalidated receipt stand again: %+v", got)
				}
				return
			}
			assertGate := func(stage, head string, allowed bool) {
				t.Helper()
				state, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, apitest.OriginalPullBaseCommit, number)
				stale := !allowed && head == first
				passed := state.AcceptancePassed && len(state.Failing) == 0
				if sharedBinding {
					passed = !slices.Contains(state.Failing, proof)
				}
				if err != nil || !state.Read || passed != allowed || !allowed && !slices.Contains(state.Failing, proof) ||
					stale && (state.StaleHead == nil || state.StaleHead.Stored != next || state.StaleHead.Asked != first) ||
					!stale && state.StaleHead != nil {
					t.Errorf("%s: merge evidence for %s = %+v (%v), want readiness %t and stale head %t", stage, head, state, err, allowed, stale)
				}
			}
			assertGate("before the push", first, true)
			original := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if !original.PassStands || !receiptAt(original, receipt.ID, first) || forwardReads.Load() != 0 || ordinaryReads.Load() != 0 {
				t.Fatalf("the accepted check at the exact head does not stand without a range read: %+v", original)
			}
			if workflowImport && t.Failed() {
				return
			}

			rig.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusCreated, map[string]any{
					"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour), "permissions": map[string]string{"contents": "read"},
					"repository_selection": "selected", "repositories": []map[string]any{{"id": repositoryID, "full_name": repo}},
				})
			})
			if !workflowImport && !t.Run("destination_only_merge_keeps_the_report", func(t *testing.T) {
				observe(forward, &rig.Issue.Key)
				settleRounds(t, f.Settler, rig.Issue.Key)
				kept := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
				if testingReceipt {
					f.RequireStoredDecision(t, receipt.ID, "pass")
				}
				if forwardReads.Load() == 0 || ordinaryReads.Load() != 0 || !receiptAt(kept, receipt.ID, first) ||
					(!testingReceipt && !kept.PassStands) {
					t.Fatalf("destination-only merge changed the original pass: %+v", kept)
				}
			}) {
				return
			}
			observe(next, &rig.Issue.Key)
			settleRounds(t, f.Settler, rig.Issue.Key)
			pushed := f.Workflow(t)
			old := apitest.TaskAttemptIn(t, pushed, attempt)
			if len(pushed.Attempts) != 1 || len(old.Launches) != 1 || !receiptAt(old, receipt.ID, first) {
				t.Errorf("push alone selected a check or rewrote its old receipt: %+v", pushed.Attempts)
			}
			if !t.Run("ordinary_push_stales_the_report_and_waits_for_release", func(t *testing.T) {
				if ordinaryReads.Load() == 0 || old.Decision != report.TaskStale || old.PassStands {
					t.Errorf("ordinary head did not make the accepted report stale: %+v", old)
				}
				held := apitest.TaskSlotIn(t, pushed, "check")
				if held.Attempt != attempt || held.Ready || !held.ReleaseRequired {
					t.Errorf("old checking assignment no longer requires release: %+v", held)
				}
				apitest.RequireRefused(t, rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(held.Key)+"/take", rig.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), held.ReadinessRevision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
				replayed := facts(next)
				replayed.Commit = next
				apitest.RequireRefused(t, rig.Submit(t, attempt, binding, checker, replayed), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}) {
				return
			}
			var storedSerial int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select check_serial from workflow_run_reports
				where issue_key = $1 and id = $2`, rig.Issue.Key, receipt.ID).Scan(&storedSerial); err != nil ||
				storedSerial != (1<<62)+original.CheckSerial || old.CheckSerial != original.CheckSerial {
				t.Fatalf("stale receipt %s has stored serial %d and displayed serial %d (%v), want %d and %d",
					receipt.ID, storedSerial, old.CheckSerial, err, (1<<62)+original.CheckSerial, original.CheckSerial)
			}
			if workflowImport {
				if issue, task, err := bindingOfPull(); err != nil || issue != rig.Issue.Key || task != slot.Key {
					t.Fatalf("renewed import pull binding = %s/%s (%v), want %s/%s", issue, task, err, rig.Issue.Key, slot.Key)
				}
			}
			t.Run("old_result_does_not_count_at_latest_head", func(t *testing.T) {
				got := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), proof)
				if got.PassStands.Answer != model.PassStandsNo || len(got.Results) != 1 || got.Results[0].ID != firstResult {
					t.Errorf("after the push the old result is %+v with %d result rows, want no pass and the original row", got.PassStands, len(got.Results))
				}
			})
			assertGate("after the ordinary push", first, false)
			assertGate("at the current head before renewing the assignment", next, false)

			release := testserver.CloseReportedTask(t, f, "check", attempt)
			ended := slices.Clone(release.Launches)
			if len(ended) != 1 {
				t.Fatalf("release of the original checker named %d launches, want one", len(ended))
			}
			ended[0].BindingID = binding
			apitest.WantStatus(t, "release the original checking assignment", rig.Call(t, http.MethodPost, "/tasks/check/release/open", rig.Daemon,
				report.TaskOpenInput{TeamRun: f.Team, ReleaseID: release.ReleaseID, Ended: ended}), http.StatusOK)
			if returns {
				observe(first, &rig.Issue.Key)
				settleRounds(t, f.Settler, rig.Issue.Key)
				back := f.Workflow(t)
				slot = apitest.TaskSlotIn(t, back, "check")
				if kept := apitest.TaskAttemptIn(t, back, attempt); slot.Ready || len(back.Attempts) != 1 ||
					!receiptAt(kept, receipt.ID, first) || (!testingReceipt && !kept.PassStands) {
					t.Errorf("after the head returned to checked commit %s: slot %+v, attempts %+v; want the original pass and no second run",
						first, slot, back.Attempts)
				}
				apitest.RequireRefused(t, rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", rig.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
				assertGate("after the head returned to the checked commit", first, true)
				return
			}
			var renewed string
			if !t.Run("renewed_assignment_at_current_head", func(t *testing.T) {
				slot = apitest.TaskSlotIn(t, f.Workflow(t), "check")
				taken := apitest.WantStatus(t, "renew the bound checking assignment after the ordinary push", rig.Call(t,
					http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", rig.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
				renewed = apitest.DecodeBody[apitest.TaskTakeResult](t, taken).Attempt
				if renewed == "" || renewed == attempt {
					t.Fatalf("renewing the authorized checker returned %q, want a new attempt", renewed)
				}
			}) {
				return
			}
			replacement := rig.Worker(t, "session-checker-renewed")
			newBinding := launch(t, renewed, replacement, next, true)
			if result := record(t, replacement, next); result == firstResult {
				t.Fatalf("the renewed checking assignment reused old result %s", result)
			}
			final := f.ReportFor(t, renewed, newBinding, replacement, facts(next))
			after := f.Workflow(t)
			if current := apitest.TaskAttemptIn(t, after, renewed); !receiptAt(current, final.ID, next) ||
				!current.PassStands || len(after.Attempts) != 2 {
				t.Errorf("renewed assignment did not settle one checker at the authorized head: %+v", after.Attempts)
			}
			if old := apitest.TaskAttemptIn(t, after, attempt); !receiptAt(old, receipt.ID, first) {
				t.Errorf("the renewed assignment overwrote the original report: %+v", old)
			}
			assertGate("after the renewed decision", next, true)
		})
	}
}

func TestBoundOriginalPullKeepsItsCanonicalIssueOnAttributionRefresh(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, 73, apitest.TaskWorkflowHead, "open", "")
	apitest.SeedExec(t, rig.Database, "seed exact repository evidence without any issue attribution", `
		with original as (
			update pull_request_heads set event_at = to_timestamp(1)
			where repo = $1 and number = 73 returning repo, number, head_sha, event_at, pull_repository_id, pull_request_id
		)
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select repo, number, head_sha, event_at, '', true, pull_repository_id, pull_request_id from original`,
		repo)
	readIssue := func() string {
		t.Helper()
		var key string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, '') from pull_request_heads
			where repo = $1 and number = 73`, repo).Scan(&key); err != nil {
			t.Fatalf("read the canonical issue of %s#73: %v", repo, err)
		}
		return key
	}
	if got := readIssue(); got != "" {
		t.Fatalf("the fixture already attributes the pull to %s", got)
	}
	rig.SetPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": 73})
	if got := readIssue(); got != rig.Issue.Key {
		t.Fatalf("binding left the canonical pull attributed to %q, want %s", got, rig.Issue.Key)
	}

	other := rig.RouteTour.Issue(t)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(other.Key), repo)
	apitest.WantStatus(t, "link the bound pull from another issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+other.Key,
		map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/73"}}}, "alice"), http.StatusOK)
	calls := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	if err := api.ServerDepsForTest(rig.Served).Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).GitHub,
		api.ServerDepsForTest(rig.Served).Events, nil, repo, 73, time.Now()); err != nil {
		t.Fatalf("refresh the original pull through delivery: %v", err)
	}
	if got := readIssue(); calls.Load() != 1 || got != rig.Issue.Key {
		t.Fatalf("the refreshed pull has issue %q after %d reads, want original issue %s after one read", got, calls.Load(), rig.Issue.Key)
	}
}

func TestRejectedTaskPlanDoesNotAttributeTheObservedOriginalPull(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	prior := testserver.ReadOriginalPullWorkflow(t, rig)
	calls := testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, "Dispatch: "+rig.Issue.Key)
	response := apitest.WantStatus(t, "refuse a change to the fixed plan group", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		map[string]any{
			"source": "default", "generation": 2, "plan_group": "default",
			"tasks": []map[string]any{{"id": "review", "role": "reviewer", "repository": repo, "pull_request": 73}},
		}), http.StatusBadRequest)
	if calls.Load() != 1 {
		t.Fatalf("refusal did not follow one observed GitHub read: reads=%d, body=%s", calls.Load(), response.Body)
	}
	var stored, bound, moved bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select exists(select from pull_request_heads where repo = $1 and number = 73),
		       exists(select from workflow_task_pull_requests where repo = $1 and number = 73),
		       exists(select from events where issue_key = $2 and type = 'issue.pull_request_attribution_changed')`,
		repo, rig.Issue.Key).Scan(&stored, &bound, &moved); err != nil || stored || bound || moved {
		t.Fatalf("refused plan left a stored head=%t binding=%t attribution event=%t err=%v", stored, bound, moved, err)
	}
	if selected := testserver.ReadOriginalPullWorkflow(t, rig); selected.Plan.ID != prior.Plan.ID {
		t.Fatalf("refused plan changed the selected version from %s to %s", prior.Plan.ID, selected.Plan.ID)
	}
}

func TestDuplicateTaskPullRefusalNamesOnlyAVisibleBoundTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	rig.SetPlan(t, map[string]any{"id": "original-review", "role": "reviewer", "repository": repo, "pull_request": 73})
	other := rig.RouteTour.Issue(t)
	otherDaemon := testserver.OutageByItsDaemon(t, rig.RouteTour, core.LegionProjectOfForTest(other.Key), nil).As
	otherRig := testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: other, Daemon: otherDaemon}
	for _, tc := range []struct {
		name  string
		owner testserver.TaskWorkflowRig
		hide  bool
	}{
		{name: "visible task", owner: rig},
		{name: "private task", owner: otherRig, hide: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := testserver.ReadOriginalPullWorkflow(t, rig)
			if before.Plan == nil || len(before.PullRequests) != 1 || before.PullRequests[0].Head != apitest.TaskWorkflowHead {
				t.Fatalf("the original review must have its pull request and head bound before the refusal: %+v", before)
			}
			ownerBefore := tc.owner.Snapshot(t)
			if tc.hide {
				apitest.SeedExec(t, rig.Database, "make the original task's project private",
					`update projects set visibility = 'private' where key = $1`, project)
			}
			answer := apitest.WantStatus(t, "refuse a second binding", tc.owner.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), tc.owner.Daemon,
				map[string]any{
					"source": "default", "generation": 2,
					"tasks": []map[string]any{{"id": "replacement-review", "role": "reviewer", "repository": repo, "pull_request": 73}},
				}), http.StatusBadRequest)
			code, text := testserver.RefusalOf(t, answer)
			if code != apicode.PlanInput.Name() || !strings.Contains(text, repo+"#73") {
				t.Fatalf("duplicate refusal must name the pull request and have code %s: %s", apicode.PlanInput.Name(), answer.Body)
			}
			if namesTask, namesIssue := strings.Contains(text, "original-review"), strings.Contains(text, rig.Issue.Key); namesTask == tc.hide || namesIssue == tc.hide {
				t.Fatalf("duplicate refusal has the wrong visibility for the bound task: %s", text)
			}
			if after := testserver.ReadOriginalPullWorkflow(t, rig); !reflect.DeepEqual(after, before) {
				t.Fatalf("duplicate refusal changed the selected plan or pull binding: before %+v, after %+v", before, after)
			}
			if after := tc.owner.Snapshot(t); !reflect.DeepEqual(after, ownerBefore) {
				t.Fatalf("duplicate refusal changed the requesting issue's workflow: before %+v, after %+v", ownerBefore, after)
			}
		})
	}
}

// Plan selection binds a pull request only with GitHub's ids of it (R34): a stored head holding
// none is read again, and a read that gives none leaves no binding and names why. The ids bind
// only under the repository id the issue's project recorded from GitHub's repository read when
// its default repository was written (ruling (a)); control: a project that recorded none binds
// nothing, though the read gives the ids.
func TestTaskPlanBindsAPullRequestOnlyWithGitHubsIDs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		github     int
		unrecorded bool
		wantStatus int
		wantReason string
	}{
		{name: "the read gives the ids", github: http.StatusOK, wantStatus: http.StatusOK},
		{name: "the read fails", github: http.StatusNotFound, wantStatus: http.StatusBadRequest, wantReason: "needs the head repository"},
		{name: "the project recorded no repository id", github: http.StatusOK, unrecorded: true, wantStatus: http.StatusBadRequest, wantReason: "recorded no GitHub repository id"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			if !test.unrecorded {
				rig.ServeRepositoryRead(repo)
			}
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			var recorded bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from project_repository_ids
				where project = $1 and repo = $2 and repository_id is not null)`, core.LegionProjectOfForTest(rig.Issue.Key), repo).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded == test.unrecorded {
				t.Fatalf("the default repository write recorded a repository id = %t, want %t", recorded, !test.unrecorded)
			}
			storeOpenHead(t, rig.Database, repo, 73)
			unverified, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, 73)
			if err != nil || unverified.Head != apitest.TaskWorkflowHead || unverified.RepositoryID != 0 ||
				unverified.PullRequestID != 0 || unverified.InRepository != nil {
				t.Fatalf("the historical head must have no identified repository proof before the provider read: %+v, %v", unverified, err)
			}
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			before := testserver.ReadOriginalPullWorkflow(t, rig)
			calls := testserver.ServeOriginalPull(t, rig, test.github, repo)
			response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			})
			apitest.WantStatus(t, "select a plan naming a pull request whose stored head holds no ids", response, test.wantStatus)
			if calls.Load() == 0 {
				t.Fatal("plan selection bound a stored head holding no GitHub ids without reading them")
			}
			after := testserver.ReadOriginalPullWorkflow(t, rig)
			if test.wantStatus != http.StatusOK {
				if !strings.Contains(response.Body.String(), test.wantReason) || after.Plan.ID != before.Plan.ID || len(after.PullRequests) != 0 {
					t.Fatalf("a read without ids or a project without a recorded repository id bound the pull request or hid why (want %q): %s, %+v", test.wantReason, response.Body.String(), after)
				}
				return
			}
			var repositoryID, pullID int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from pull_request_heads where repo = $1 and number = 73`, repo).Scan(&repositoryID, &pullID); err != nil {
				t.Fatal(err)
			}
			if wantRepository, wantPull := apitest.TestPullIDs(repo, 73); repositoryID != wantRepository || pullID != wantPull {
				t.Fatalf("bound head holds ids %d/%d, want GitHub's %d/%d", repositoryID, pullID, wantRepository, wantPull)
			}
		})
	}
}

func planWaitingForItsRepository(t *testing.T, rig testserver.TaskWorkflowRig, repo string) (pgx.Tx, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	branchWriter, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = branchWriter.Rollback(context.Background()) })
	if _, err := branchWriter.Exec(t.Context(), `
		select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower($1), 0))`, repo); err != nil {
		t.Fatalf("hold the repository as the write of its default branch does: %v", err)
	}
	request := rig.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	handler, pid := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		answers <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, branchWriter, pid, answers); answered {
		t.Fatalf("the plan's write did not wait for the repository: %d %s", early.Code, early.Body)
	}
	return branchWriter, answers
}

func TestAPlanThatBindsAPullRequestHoldsNoIssueWhileItWaitsForTheRepository(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)

	branchWriter, answers := planWaitingForItsRepository(t, rig, repo)
	var headFree bool
	if err := branchWriter.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(`+store.PullRequestHeadLockKey+`) from (values ($2::bigint)) pr(number)`,
		repo, 73).Scan(&headFree); err != nil || !headFree {
		t.Fatalf("the pull request's lock is free while the plan's write waits = %t, %v; want true", headFree, err)
	}
	if err := store.LockOwner(t.Context(), branchWriter, store.IssueOwner(rig.Issue.Key)); err != nil {
		t.Fatalf("take the plan's issue in the default branch's write, while the plan's write waits: %v", err)
	}
	if err := branchWriter.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "save the plan once the default branch is written", apitest.AwaitResponse(t, answers), http.StatusOK)
}

// A plan that takes over a pull request whose stored head has GitHub's ids reads nothing from GitHub, and keeps the
// author of the stored head. Where the head has none, it keeps none, also where the delivery record has one.
func TestAPlanBindingKeepsTheStoredAuthorOfAPullRequest(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct{ name, ofHead, want string }{
		{name: "the stored head has one", ofHead: "renovate[bot]", want: "renovate[bot]"},
		{name: "only the delivery record has one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			repositoryID, pullID := apitest.TestPullIDs(repo, 73)
			at := time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)
			apitest.SeedExec(t, rig.Database, "store a read head with GitHub's ids", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, pull_request_author,
					verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
					verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ($1, 73, $2, 'deps/x', 'main', 'open', $3, $3, nullif($4, ''), $1, $2, $3, $5, $6, $5, $6)`,
				repo, apitest.TaskWorkflowHead, at, tc.ofHead, repositoryID, pullID)
			apitest.SeedExec(t, rig.Database, "store its row of the delivery record", `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at)
				values ($1, 73, 'Bump dependencies', 'https://github.com/acme/widgets/pull/73', 'octocat', $2)`, repo, at)
			calls := testserver.ServeOriginalPull(t, rig, http.StatusServiceUnavailable, repo)

			rig.SetPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": 73})
			pulls := testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
			if len(pulls) != 1 || pulls[0].OriginalAuthor != tc.want || calls.Load() != 0 {
				t.Errorf("the plan assigns %+v after %d reads of GitHub, want the author %q and no read", pulls, calls.Load(), tc.want)
			}
		})
	}
}

// The number of a bound pull request can be one of an earlier repository of the same name. Its row
// then credits another pull request, and the binding's own read of GitHub takes that issue away.
func TestAPlanBindingRecordsTheIssueThatAnotherPullRequestLoses(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name string
		race bool
	}{
		{name: "it was credited to the plan's own issue"},
		{name: "it is credited to another issue after the plan read it", race: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			_, pullID := apitest.TestPullIDs(repo, 73)
			storeOpenHead(t, rig.Database, repo, 73)
			apitest.SeedExec(t, rig.Database, "make it another pull request, without its repository's id", `
				update pull_request_heads set pull_request_id = $1 where number = 73`, pullID+1)
			credit := func(issue string) {
				t.Helper()
				apitest.SeedExec(t, rig.Database, "credit it", `update pull_request_heads set issue_key = $1, attribution_source = 'branch' where number = 73`, issue)
			}
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			want, moves := rig.Issue.Key, []string{rig.Issue.Key + " to nobody", "nobody to " + rig.Issue.Key}
			if tc.race {
				want, moves = rig.RouteTour.Issue(t).Key, nil
				branchWriter, answers := planWaitingForItsRepository(t, rig, repo)
				credit(want)
				if err := branchWriter.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				wantAnotherIssuesPullRefused(t, apitest.AwaitResponse(t, answers))
			} else {
				credit(want)
				rig.SetPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": 73})
			}
			var issue string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, '') from pull_request_heads where number = 73`).Scan(&issue); err != nil || issue != want {
				t.Errorf("the pull request is credited to %q, %v; want %s", issue, err, want)
			}
			rows, err := rig.Database.Pool.Query(t.Context(), `
				select coalesce(payload->>'from', 'nobody') || ' to ' || coalesce(payload->>'to', 'nobody') from events where type = $1 order by id`, model.IssuePullRequestAttributionChanged.Type())
			if err != nil {
				t.Fatal(err)
			}
			if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, moves) {
				t.Errorf("the recorded moves are %q, %v; want %q", got, err, moves)
			}
		})
	}
}

// A finished pull request can have a delivery row and no head row. The plan's own read of GitHub
// stores the head row under the issue of the delivery row.
func TestAPlanBindingTakesTheIssueOfADeliveryRowWithoutAHead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for name, own := range map[string]bool{"another issue's": false, "the plan's own": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			credited := rig.Issue.Key
			if !own {
				credited = rig.RouteTour.Issue(t).Key
			}
			apitest.SeedExec(t, rig.Database, "store its delivery row", `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
				values ($1, 73, 'Bump dependencies', 'https://github.com/acme/widgets/pull/73', 'renovate[bot]', $2, $2, $3)`,
				repo, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC), credited)
			task := map[string]any{"id": "check", "role": "reviewer", "pull_request": 73}
			want := []string{credited}
			if own {
				rig.SetPlan(t, task)
			} else {
				want = nil
				wantAnotherIssuesPullRefused(t, rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
					map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{task}}))
			}
			rows, err := rig.Database.Pool.Query(t.Context(), `select coalesce(issue_key, 'nobody') from pull_request_heads where number = 73`)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, want) {
				t.Errorf("the head rows are credited to %q, %v; want %q", got, err, want)
			}
		})
	}
}

func wantAnotherIssuesPullRefused(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, "refuse another issue's pull request", answer, http.StatusBadRequest)
	if !strings.Contains(answer.Body.String(), "already belongs to other work") {
		t.Errorf("the refusal does not say that the pull request is another issue's: %s", answer.Body)
	}
}

func stalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]delivery.PullRequestHead, error) {
	now := time.Now()
	return delivery.StalePullRequestHeads(ctx, pool, limit, now, now.Add(-delivery.ReconcileInterval/2))
}
