//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAKeyRequiredConfirmationCannotBindAnUnkeyedTaskSession(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true})
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-key-required")
	path := fmt.Sprintf("/runs/%s/launches/1", attempt)
	input := report.Binding{Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, attempt)}
	keyed := path + "?report_write_route=reports-worker-key"
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, keyed, f.Daemon, input), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if rows := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, f.Issue.Key, attempt); rows != 0 {
		t.Fatalf("an unkeyed request bound %d launches on the key-required route", rows)
	}
	apitest.WantStatus(t, "old daemon confirms the same launch without a key", f.Call(t, http.MethodPut,
		path+"?report_write_route=reports", f.Daemon, input), http.StatusOK)
	input.WorkerKey = &worker.Broker.Jkt
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, keyed, f.Daemon, input), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if rows := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2 and worker_key_thumbprint is null`,
		f.Issue.Key, attempt); rows != 1 {
		t.Fatalf("a key-required retry changed the already confirmed legacy launch, got %d unkeyed rows", rows)
	}
}

func TestReportPullRequestLegacyLaunchAcceptsProjectIdentityAfterRename(t *testing.T) {
	t.Parallel()
	const renamedRepo = "acme/widgets-renamed"
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true})
	f.Github.RejectRequests(t)
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-0123456789abcdef")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	var projectRepositoryID int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select repository_id from project_repository_ids
		where project = (select project_key from issues where key = $1) and repo = $2`,
		f.Issue.Key, apitest.SettlementRepo).Scan(&projectRepositoryID); err != nil || projectRepositoryID != repositoryID {
		t.Fatalf("project recorded repository ID %d, want %d: %v", projectRepositoryID, repositoryID, err)
	}
	stripLaunchPullIdentity(t, f, attempt)
	apitest.SeedExec(t, f.Database, "keep the complete pull observation only under the renamed repository", `update pull_request_heads
		set repo = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, renamedRepo)

	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID}}
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	var placement report.Placement
	var checked bool
	var savedRepository, savedPull int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select l.placement, r.pull_identity_checked, r.pull_repository_id, r.pull_request_id
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		where r.id = $1`, receipt.ID).Scan(&placement, &checked, &savedRepository, &savedPull); err != nil {
		t.Fatal(err)
	}
	if placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull ||
		placement.Revision != apitest.TaskWorkflowHead || placement.RepositoryID != repositoryID || placement.PullID != pullID {
		t.Fatalf("launch placement = %+v, want the original %s#%d at %s with IDs (%d, %d)",
			placement, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, repositoryID, pullID)
	}
	if !checked || savedRepository != repositoryID || savedPull != pullID {
		t.Fatalf("receipt IDs = (%d, %d) checked %t, want (%d, %d) checked", savedRepository, savedPull, checked, repositoryID, pullID)
	}
}

func TestAReportConfirmsTheIdentityItsLaunchDidNotRecord(t *testing.T) {
	t.Parallel()
	const otherNumber = apitest.SettlementPull + 1
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	otherRepositoryID := repositoryID + 1
	type identity struct{ repository, pull int64 }
	original := identity{repositoryID, pullID}
	suppliedIdentity := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID}
	for _, tc := range []struct {
		name                     string
		legacy                   bool
		pullIDOnly               bool
		unattributed             bool
		ambiguous                bool
		renamed                  bool
		renamedConflict          bool
		otherSpelling            bool
		heldConflictsWithProject bool
		reportFirst              bool
		observeElsewhere         bool
		supplied                 *report.ResultPullRequest
		refusal                  int
		code, reason             string
		wantLaunch               identity
		wantReceipt              identity
		wantUnchecked            bool
	}{
		{name: "attributed observation fills the legacy launch", legacy: true, wantLaunch: original, wantReceipt: original},
		{name: "the same repository in another spelling fills the legacy launch", legacy: true, otherSpelling: true,
			wantLaunch: original, wantReceipt: original},
		{name: "a read through a fork is not an observation of the fork's pull", legacy: true, observeElsewhere: true,
			wantLaunch: original, wantReceipt: original},
		{name: "launch lacks the repository ID for its pull ID", legacy: true, pullIDOnly: true,
			refusal: http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "pull ID without its repository ID", wantLaunch: identity{pull: pullID}},
		{name: "launch IDs disagree with the report",
			supplied: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: otherRepositoryID, PullID: pullID},
			refusal:  http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "differ from the IDs its launch recorded", wantLaunch: original},
		{name: "a partial supplied identity", legacy: true,
			supplied: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID},
			refusal:  http.StatusBadRequest, code: "RUN_REPORT_INPUT", reason: "supplied together"},
		{name: "an unattributed observation confirms the legacy launch by name", legacy: true, unattributed: true,
			wantLaunch: original, wantReceipt: original, wantUnchecked: true},
		{name: "explicit IDs match a same-name observation without held identity", legacy: true, unattributed: true,
			supplied: suppliedIdentity, wantLaunch: original, wantReceipt: original, wantUnchecked: true},
		{name: "held repository accepts another pull only after its event", legacy: true, reportFirst: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherNumber},
			wantLaunch: identity{repository: repositoryID}, wantReceipt: identity{repositoryID, apitest.TestPullID(repositoryID, otherNumber)}},
		{name: "supplied IDs disagree with the held repository", legacy: true,
			supplied: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherNumber, RepositoryID: otherRepositoryID, PullID: apitest.TestPullID(otherRepositoryID, otherNumber)},
			refusal:  http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "differs from the one Dispatch holds"},
		{name: "two repository IDs are held under the same name", legacy: true, ambiguous: true,
			refusal: http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "holds different repository IDs"},
		{name: "a held repository ID disagrees with the project repository ID", legacy: true, heldConflictsWithProject: true,
			refusal: http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "the project's recorded repository ID"},
		{name: "an unanchored launch waits when the pull is observed only under the new name", legacy: true, renamed: true,
			refusal: http.StatusServiceUnavailable, code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", reason: "After a rename"},
		{name: "explicit IDs cannot anchor a named launch to a renamed observation", legacy: true, renamed: true,
			supplied: suppliedIdentity, refusal: http.StatusServiceUnavailable, code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", reason: "After a rename"},
		{name: "renamed observations disagree on pull ID", renamedConflict: true, wantLaunch: original,
			refusal: http.StatusConflict, code: "RUN_REPORT_CONFLICT", reason: "observations of the pull request with different IDs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			f.Github.RejectRequests(t)
			launched := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			binding := f.ConfirmAt(t, launched, worker, apitest.TaskWorkflowHead)
			launchIdentity := func() (report.Placement, identity) {
				t.Helper()
				var placement report.Placement
				if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
					where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, launched).Scan(&placement); err != nil {
					t.Fatalf("read the launch placement: %v", err)
				}
				return placement, identity{placement.RepositoryID, placement.PullID}
			}
			if tc.legacy {
				stripLaunchPullIdentity(t, f, launched)
				if !tc.heldConflictsWithProject {
					removeProjectRepositoryIdentity(t, f)
				}
			}
			if tc.pullIDOnly {
				apitest.SeedExec(t, f.Database, "store an incomplete placement", `update workflow_run_launches
					set placement = placement || jsonb_build_object('pull_id', $3::bigint) where issue_key = $1 and run_id = $2 and launch = 1`,
					f.Issue.Key, launched, pullID)
			}
			if tc.unattributed {
				apitest.SeedExec(t, f.Database, "record an unattributed observation", `update pull_request_heads
					set attribution_complete = false where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.observeElsewhere {
				apitest.SeedExec(t, f.Database, "record the fork parent's pull read through the launch repository", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id, read_via)
					select 'upstream/widgets', number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, $3, $4, repo
					from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull,
					otherRepositoryID, apitest.TestPullID(otherRepositoryID, apitest.SettlementPull))
			}
			if tc.renamed || tc.renamedConflict {
				apitest.SeedExec(t, f.Database, "store the renamed repository's pull", `update pull_request_heads
					set repo = 'acme/widgets-renamed' where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.otherSpelling {
				apitest.SeedExec(t, f.Database, "store the same repository under another spelling", `update pull_request_heads
					set repo = upper(repo) where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.heldConflictsWithProject {
				apitest.SeedExec(t, f.Database, "keep an attributed pull whose repository differs from the project record", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, otherRepositoryID, apitest.TestPullID(otherRepositoryID, apitest.SettlementPull))
			}
			if tc.renamedConflict {
				apitest.SeedExec(t, f.Database, "store a different pull ID for the repository's same pull number", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, event_at, pull_repository_id, pull_request_id)
					select 'acme/renamed-widgets', number, head_sha, head_ref, base_ref, state, event_at, pull_repository_id, pull_request_id + 1
					from pull_request_heads where repo = 'acme/widgets-renamed' and number = $1`, apitest.SettlementPull)
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}", PullRequest: tc.supplied}
			if tc.reportFirst {
				apitest.RequireRefused(t, f.Submit(t, launched, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if apitest.TaskAttemptIn(t, f.Workflow(t), launched).Report != nil {
					t.Fatal("a report without a recorded pull left a receipt")
				}
			}
			if tc.ambiguous || tc.reportFirst {
				apitest.WriteHead(t, f.Database, apitest.SettlementRepo, otherNumber, apitest.TaskWorkflowHead, "open", f.Issue.Key)
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, otherNumber)
				if tc.ambiguous {
					apitest.SeedExec(t, f.Database, "record the same repository name with another ID", `update pull_request_heads
						set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						apitest.SettlementRepo, otherNumber, otherRepositoryID, apitest.TestPullID(otherRepositoryID, otherNumber))
				}
			}
			noReceipt := func(what string) {
				t.Helper()
				if apitest.TaskAttemptIn(t, f.Workflow(t), launched).Report != nil {
					t.Fatalf("%s left a receipt", what)
				}
			}
			if tc.refusal != 0 {
				response := f.Submit(t, launched, binding, worker, facts)
				apitest.RequireRefused(t, response, tc.refusal, tc.code)
				if !strings.Contains(response.Body.String(), tc.reason) {
					t.Errorf("refusal %s does not say %q", response.Body.String(), tc.reason)
				}
				if tc.renamed {
					for _, text := range []string{apitest.SettlementRepo, "/webhook/github", "retry the same submission"} {
						if !strings.Contains(response.Body.String(), text) {
							t.Errorf("refusal %s does not say %q", response.Body.String(), text)
						}
					}
				}
				noReceipt("a refused identity")
				if placement, got := launchIdentity(); got != tc.wantLaunch || placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull {
					t.Fatalf("after the refusal the launch holds %+v, want %s#%d with %+v", placement, apitest.SettlementRepo, apitest.SettlementPull, tc.wantLaunch)
				}
				return
			}
			receipt := f.ReportFor(t, launched, binding, worker, facts)
			placement, got := launchIdentity()
			if got != tc.wantLaunch || placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull || placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the launch holds %+v, want its original %s#%d at %s with %+v", placement, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, tc.wantLaunch)
			}
			var checked bool
			var savedRepository, savedPull int64
			if err := f.Database.Pool.QueryRow(t.Context(), `select pull_identity_checked, coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&checked, &savedRepository, &savedPull); err != nil {
				t.Fatal(err)
			}
			if checked != !tc.wantUnchecked || (identity{savedRepository, savedPull}) != tc.wantReceipt {
				t.Fatalf("receipt identity = (%d, %d) checked %t, want %+v checked %t",
					savedRepository, savedPull, checked, tc.wantReceipt, !tc.wantUnchecked)
			}
		})
	}
}

func TestReportDeliversALegacyLaunchAfterItsPullIdentityArrives(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
		map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
	f.Github.RejectRequests(t)
	apitest.SeedExec(t, f.Database, "record the protected default branch", storetest.WindowSeed(`insert into merge_window_repositories
		(repo, followed_branch, followed_commit, required_checks, read_at) values ($1, 'main', $2, '{}', now())`),
		apitest.SettlementRepo, strings.Repeat("b", 40))
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-0123456789abcdef")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	stripLaunchPullIdentity(t, f, attempt)
	removeProjectRepositoryIdentity(t, f)
	apitest.SeedExec(t, f.Database, "keep an old pull observation without IDs", `update pull_request_heads
		set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)

	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Report != nil || got.Delivered {
		t.Fatalf("the attempt without pull identity has report %+v and delivered = %t", got.Report, got.Delivered)
	}

	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead,
		f.Issue.Key, "main", strings.Repeat("c", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !got.Delivered || got.Report == nil || got.Report.ID != receipt.ID {
		t.Fatalf("attempt report = %+v, delivered = %t, want delivered with receipt %s", got.Report, got.Delivered, receipt.ID)
	}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	launch := got.LatestLaunch()
	if launch == nil || launch.Placement == nil || launch.Placement.RepositoryID != repositoryID || launch.Placement.PullID != pullID {
		t.Fatalf("delivered launch = %+v, want placement with IDs (%d, %d)", launch, repositoryID, pullID)
	}
}

func stripLaunchPullIdentity(t *testing.T, f testserver.TaskSettlementFixture, attempt string) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "store a launch created before identity was recorded", `update workflow_run_launches
		set placement = placement - 'repository_id' - 'pull_id' where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt)
}

func removeProjectRepositoryIdentity(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "remove the project repository ID to exercise legacy evidence", `delete from project_repository_ids
		where project = (select project_key from issues where key = $1) and repo = $2`, f.Issue.Key, apitest.SettlementRepo)
}

// A launch that recorded no repository gives a name-only pull request nothing to confirm it against,
// so the report must send the pull request's IDs.
func TestAReportOfALaunchWithoutARepositorySendsItsPullIDs(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	f.Github.RejectRequests(t)
	f.SetPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true})
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-0123456789abcdef")
	binding := f.Confirm(t, attempt, f.Team, worker)
	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}}
	response := f.Submit(t, attempt, binding, worker, facts)
	apitest.RequireRefused(t, response, http.StatusBadRequest, "RUN_REPORT_INPUT")
	if !strings.Contains(response.Body.String(), "must carry its repository_id and pull_id") {
		t.Errorf("refusal %s does not name the missing IDs", response.Body.String())
	}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	for _, tc := range []struct {
		name                 string
		repositoryID, pullID any
		code                 string
	}{
		{"zero repository ID", 0, pullID, "RUN_REPORT_INPUT"},
		{"zero pull ID", repositoryID, 0, "RUN_REPORT_INPUT"},
		{"string repository ID", fmt.Sprint(repositoryID), pullID, "INVALID_JSON"},
		{"string pull ID", repositoryID, fmt.Sprint(pullID), "INVALID_JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := f.ReportRequest(t, attempt, worker, map[string]any{
				"launch": 1, "binding_id": binding, "summary": facts.Summary, "commit": facts.Commit, "body": facts.Body,
				"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull,
					"repository_id": tc.repositoryID, "pull_id": tc.pullID},
			}, uuid.NewString())
			apitest.RequireRefused(t, f.Serve(request), http.StatusBadRequest, tc.code)
		})
	}
	if apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report != nil {
		t.Fatal("a report without both positive integer IDs left a receipt")
	}
	facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, pullID
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report; got != nil {
		t.Fatalf("a report with IDs that have no observation left a receipt: %+v", got)
	}
	const otherRepo = "acme/unrelated"
	apitest.WriteHead(t, f.Database, otherRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", "")
	apitest.SeedExec(t, f.Database, "record the report's IDs under another name", `update pull_request_heads
		set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
		otherRepo, apitest.SettlementPull, repositoryID, pullID)
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	other := f.Worker(t, "session-fedcba9876543210")
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, other, facts), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	if replay := f.ReportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("the original worker's retry returned %+v, want %+v", replay, receipt)
	}
	var savedRepository, savedPull int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
		from workflow_run_reports where id = $1`, receipt.ID).Scan(&savedRepository, &savedPull); err != nil {
		t.Fatal(err)
	}
	if savedRepository != repositoryID || savedPull != pullID {
		t.Fatalf("receipt IDs = (%d, %d), want (%d, %d)", savedRepository, savedPull, repositoryID, pullID)
	}
}
