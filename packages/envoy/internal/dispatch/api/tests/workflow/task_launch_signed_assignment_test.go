//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestFirstAssignedCheckRequiresSignedLaunchObservation(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, 73
	for _, tc := range []struct {
		name           string
		opening, named bool
		role, kind     string
	}{
		{name: "opening tester", opening: true, role: "tester"},
		{name: "explicitly named opening review", opening: true, named: true, role: "reviewer"},
		{name: "type review", named: true, role: "security", kind: "review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			if tc.opening {
				created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "external": "https://github.com/" + repo + "/pull/73"}, "alice")
				rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "open the issue on the pull request", created, http.StatusCreated)).Key
			}
			task := map[string]any{"id": "check", "role": tc.role}
			if tc.kind != "" {
				task["type"] = tc.kind
			}
			if tc.named {
				task["repository"], task["pull_request"] = repo, number
			}
			rig.SetPlan(t, task)
			team := uuid.NewString()
			attempt := rig.Take(t, "check", team)
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo,
				PullRequest: number, Revision: apitest.TaskWorkflowHead}
			ask := func() *httptest.ResponseRecorder {
				t.Helper()
				binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
				return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
			}
			before := rig.Github.Requests()
			refused := ask()
			requireNoAssignedLaunch(t, rig, attempt)
			apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			wantRepositoryID, wantPullID := apitest.TestPullIDs(repo, number)
			if tc.named {
				observeSignedFixturePull(t, rig, repo, number)
			} else {
				observe := signedPullConsumer(t, rig, false, apitest.OriginalPullBaseCommit)
				observe(repo, number, wantRepositoryID, wantPullID, time.Now().UTC().Truncate(time.Second),
					"opened", "Dispatch: "+rig.Issue.Key)
			}
			answer := apitest.WantStatus(t, "confirm the exact signed pull", ask(), http.StatusOK)
			assertAssignedLaunch(t, answer, repo, number, wantRepositoryID, wantPullID)
			if got := rig.Github.Requests() - before; got != 0 {
				t.Fatalf("confirmation read GitHub %d times, want zero", got)
			}
		})
	}
}

func TestExactFirstLaunchRefusesAReplacementAtAnotherPullNumber(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, 73
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	rig.SetPlan(t, map[string]any{"id": "check", "role": "tester", "repository": repo, "pull_request": number})
	observeSignedFixturePull(t, rig, repo, number)
	team := uuid.NewString()
	attempt := rig.Take(t, "check", team)
	repositoryID, _ := apitest.TestPullIDs(repo, number)
	at := time.Now().UTC().Add(time.Minute)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number + 1, PullRepositoryID: repositoryID + 1, PullRequestID: apitest.TestPullID(repositoryID+1, number+1),
		HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/" + rig.Issue.Key, BaseRef: "main", State: "open", VerifiedHeadRepository: repo,
		IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "branch", EventAt: &at, FromEvent: true,
	}); err != nil {
		t.Fatal(err)
	}
	binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: number,
		Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	refused := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
	requireNoAssignedLaunch(t, rig, attempt)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
}

func TestGeneratedAssignedLaunchRequiresSignedPullObservation(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"merger", "retro"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			apitest.SeedExec(t, m.Database, "retain the provider pull observation without the signed facts", `
				update pull_request_heads set signed_launch_observation = null where repo = $1 and number = $2`,
				apitest.SettlementRepo, apitest.SettlementPull)
			var attempt string
			for _, slot := range generatedRoleSlots(m.Workflow(t), "work", "review") {
				if slot.Role == role && slot.Ready {
					attempt = testserver.TakeGeneratedRolesTask(t, m.TaskSettlementFixture, slot)
					break
				}
			}
			if attempt == "" || apitest.TaskAttemptIn(t, m.Workflow(t), attempt).Definition.PullRequest != apitest.SettlementPull {
				t.Fatalf("no ready %s assignment to pull %d", role, apitest.SettlementPull)
			}
			binding := report.Binding{TeamRun: m.Team, BindingID: uuid.NewString(), Repository: apitest.SettlementRepo,
				PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead}
			ask := func() *httptest.ResponseRecorder {
				t.Helper()
				binding.ReadinessRevision = m.LaunchRevision(t, attempt)
				return m.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, m.Daemon, binding)
			}
			refused := ask()
			requireNoAssignedLaunch(t, m.TaskWorkflowRig, attempt)
			apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			apitest.HoldFixtureSignedLaunchObservation(t, m.Database, apitest.SettlementRepo, apitest.SettlementPull)
			answer := apitest.WantStatus(t, "confirm the generated assignment on signed evidence", ask(), http.StatusOK)
			wantRepositoryID, wantPullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			assertAssignedLaunch(t, answer, apitest.SettlementRepo, apitest.SettlementPull, wantRepositoryID, wantPullID)
		})
	}
}

func TestGeneratedMergerLaunchRetriesWhenPullObservationIsLocked(t *testing.T) {
	t.Parallel()
	m := takeUnconfirmedMergerAt(t, apitest.TaskWorkflowHead, "")
	apitest.HoldFixtureSignedLaunchObservation(t, m.Database, apitest.SettlementRepo, apitest.SettlementPull)
	writer, err := m.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	if _, err := writer.Exec(t.Context(), `select pg_advisory_xact_lock(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
		t.Fatal(err)
	}
	binding := report.Binding{TeamRun: m.Team, BindingID: uuid.NewString(), Repository: apitest.SettlementRepo,
		PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead, ReadinessRevision: m.LaunchRevision(t, m.merger)}
	path := "/runs/" + m.merger + "/launches/1" + apitest.DurableReportBind
	refused := m.Call(t, http.MethodPut, path, m.Daemon, binding)
	requireNoAssignedLaunch(t, m.TaskWorkflowRig, m.merger)
	apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if err := writer.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "retry the same merger binding after intake releases the lock", m.Call(t, http.MethodPut, path, m.Daemon, binding), http.StatusOK)
}

func requireNoAssignedLaunch(t *testing.T, rig testserver.TaskWorkflowRig, attempt string) {
	t.Helper()
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
		rig.Issue.Key, attempt); got != 0 {
		t.Errorf("the refused confirmation stored %d launch rows, want zero", got)
	}
}

func assertAssignedLaunch(t *testing.T, response *httptest.ResponseRecorder, repository string, number int, repositoryID, pullID int64) {
	t.Helper()
	got := apitest.DecodeBody[report.Confirmation](t, response).Placement
	if got == nil || got.Repository != repository || got.PullRequest != number || got.Revision != apitest.TaskWorkflowHead ||
		got.RepositoryID != repositoryID || got.PullID != pullID {
		t.Fatalf("placement = %+v, want %s#%d at %s with IDs %d/%d", got, repository, number, apitest.TaskWorkflowHead, repositoryID, pullID)
	}
}
