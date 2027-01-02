//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

func TestSignedPullIntakeWithoutGitHub(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)

	t.Run("a recreated repository supersedes the old merged pull", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(apitest.SettlementRepo, number, repositoryID, pullID, at, "opened", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
		observe(apitest.SettlementRepo, number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		observe(apitest.SettlementRepo, number, repositoryID+1, pullID+1, at.Add(2*time.Second), "opened", "A new project under the same repository name.")
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID+1, pullID+1, "open", "", true, false)
		observe(apitest.SettlementRepo, number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID+1, pullID+1, "open", "", true, false)
	})

	t.Run("a signed edit supplies attribution previously owed", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(apitest.SettlementRepo, number, repositoryID, pullID, at, "opened", "This change addresses "+rig.Issue.Key+".")
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID, pullID, "open", "", false, true)
		observe(apitest.SettlementRepo, number, repositoryID, pullID, at.Add(time.Second), "edited", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, apitest.SettlementRepo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	})
}

func TestAssignedReviewsBindTheirOwnPullsAfterTheIssuePullMerges(t *testing.T) {
	t.Parallel()
	const repo, issuePull = apitest.SettlementRepo, 73
	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "Review several assigned pulls",
		"external": fmt.Sprintf("https://github.com/%s/pull/%d", repo, issuePull), "force": true,
	}, "alice", "open-issue-for-several-pull-reviews")
	rig.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "open the issue for its pull", created, http.StatusCreated))

	observe := signedPullConsumer(t, rig, false, signedPullBase)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	repositoryID, issuePullID := apitest.TestPullIDs(repo, issuePull)
	observe(repo, issuePull, repositoryID, issuePullID, at, "opened", body)
	observe(repo, issuePull, repositoryID, issuePullID, at.Add(time.Second), "closed", body)
	checkSignedPullHead(t, rig, repo, issuePull, repositoryID, issuePullID, "merged", rig.Issue.Key, true, false)

	assigned := []struct {
		task, head string
		number     int
	}{
		{"first-review", strings.Repeat("a", 40), 74},
		{"second-review", strings.Repeat("b", 40), 75},
		{"third-review", strings.Repeat("c", 40), 76},
	}
	var tasks []map[string]any
	for _, review := range assigned {
		_, pullID := apitest.TestPullIDs(repo, review.number)
		if review.task == "first-review" {
			cachedAt := at.Add(2 * time.Second)
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: review.number, HeadSHA: review.head, HeadRef: "task-branch",
				PullRepositoryID: repositoryID, PullRequestID: pullID, BaseRef: "main", State: "open",
				IssueKey: &rig.Issue.Key, AttributionComplete: true, AttributionSource: "body",
				VerifiedHeadRepository: repo, EventAt: &cachedAt, CheckedAt: &cachedAt,
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, review.number),
			}); err != nil {
				t.Fatal(err)
			}
			rig.ServeTaskPullIdentity(repo, review.number)
		} else {
			observe(repo, review.number, repositoryID, pullID, at.Add(2*time.Second), "opened", body, func(head map[string]any) {
				head["sha"] = review.head
			})
		}
		tasks = append(tasks, map[string]any{"id": review.task, "role": "reviewer", "merges": false,
			"repository": repo, "pull_request": review.number})
	}
	tasks = append(tasks, map[string]any{"id": "issue-review", "role": "reviewer", "merges": false})
	rig.SetPlan(t, tasks...)

	checkLaunch := func(task string, number int, head string) {
		t.Helper()
		team := uuid.NewString()
		attempt := rig.Take(t, task, team)
		binding := report.Binding{
			TeamRun: team, BindingID: uuid.NewString(), Session: rig.Worker(t, "session-"+task).Token,
			ReadinessRevision: rig.LaunchRevision(t, attempt),
		}
		ask := func() *httptest.ResponseRecorder {
			t.Helper()
			return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
		}
		_, pullID := apitest.TestPullIDs(repo, number)
		if task == "first-review" {
			apitest.RequireRefused(t, ask(), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
				rig.Issue.Key, attempt); count != 0 {
				t.Fatalf("review with only a provider observation saved %d launches, want none", count)
			}
			observe(repo, number, repositoryID, pullID, at.Add(3*time.Second), "synchronize", body, func(fields map[string]any) {
				fields["sha"] = head
			})
			binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
		}
		result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+task+" without checkout hints", ask(), http.StatusOK))
		want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: repo, PullRequest: number,
			Revision: head, RepositoryID: repositoryID, PullID: pullID}
		var saved report.Placement
		err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
			where issue_key = $1 and run_id = $2 and launch = 1 and binding_id = $3::uuid`,
			rig.Issue.Key, attempt, binding.BindingID).Scan(&saved)
		if got := result.Placement; got == nil || *got != want || saved != want || err != nil {
			t.Fatalf("%s returned %+v and saved %+v, want %+v: %v", task, got, saved, want, err)
		}
	}
	for _, review := range assigned {
		checkLaunch(review.task, review.number, review.head)
	}
	checkLaunch("issue-review", issuePull, apitest.TaskWorkflowHead)
}

func TestExistingPullLaunchRequiresItsSignedObservation(t *testing.T) {
	t.Parallel()
	const repo, number, head = apitest.SettlementRepo, 73, apitest.TaskWorkflowHead
	const renamedRepo = "acme/widgets-renamed"
	const taskKey = "default/checker"
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name             string
		withMergeWindow  bool
		reusedRepository bool
		cachedHead       bool
		eventFirst       bool
		noReader         bool
		renamed          bool
		reusedFormerName bool
	}{
		{name: "provider_only"},
		{name: "provider_only_with_merge_window", withMergeWindow: true},
		{name: "provider_and_previous_repository", reusedRepository: true},
		{name: "cached_plan_head", cachedHead: true},
		{name: "cached_plan_head_with_merge_window", withMergeWindow: true, cachedHead: true},
		{name: "event_before_assignment", eventFirst: true},
		{name: "event_under_new_name", renamed: true},
		{name: "former_name_reused_after_rename", renamed: true, reusedFormerName: true},
		{name: "without_window_or_reader", noReader: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntakeWithWindow(t, rig, tc.withMergeWindow)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			if got := apitest.CountRows(t, rig.Database, `select count(*) from project_repository_ids
				where project = $1 and repo = $2 and repository_id = $3`, project, repo, repositoryID); got != 1 {
				t.Fatalf("recorded project repository ID matches %d rows, want 1", got)
			}
			rig.ServeRepositoryRead(repo)
			testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, body)
			eventRepo := repo
			if tc.renamed {
				eventRepo = renamedRepo
			}
			eventAt := at.Add(2 * time.Second)
			if tc.eventFirst {
				observe(eventRepo, number, repositoryID, pullID, eventAt, "opened", body)
				checkSignedPullHead(t, rig, eventRepo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			}
			rig.SetPlan(t, map[string]any{"id": "checker", "role": "tester", "repository": repo, "pull_request": number})
			team := uuid.NewString()
			attempt := rig.Take(t, "checker", team)
			wantProviderHeads := int64(1)
			if !tc.cachedHead {
				if !tc.eventFirst {
					wantProviderHeads = 0
					apitest.SeedExec(t, rig.Database, "clear the provider head that plan registration read",
						`delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
				}
				apitest.SeedExec(t, rig.Database, "keep only the assigned repository name and number",
					`update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
						where issue_key = $1 and task_key = $2 and repo = $3 and number = $4`, rig.Issue.Key, taskKey, repo, number)
				if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_pull_requests
					where issue_key = $1 and task_key = $2 and repo = $3 and number = $4
					  and original_repository_id is null and original_pull_request_id is null`, rig.Issue.Key, taskKey, repo, number); got != 1 {
					t.Fatalf("name-only assigned pull matches %d task rows, want 1", got)
				}
			}
			currentHeads := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and pull_repository_id = $3 and pull_request_id = $4 and head_sha = $5`,
					repo, number, repositoryID, pullID, head)
			}
			if got := currentHeads(); got != wantProviderHeads {
				t.Fatalf("the initial pull evidence has %d exact head rows, want %d", got, wantProviderHeads)
			}

			client := api.ServerDepsForTest(rig.Served).ResultsGitHubForAPI()
			before := rig.Github.Requests()
			path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
			payload, status, _, err := client.Read(t.Context(), "ghs_tour", path)
			var provider struct {
				ID     int64 `json:"id"`
				Number int   `json:"number"`
				Base   struct {
					Repo struct {
						ID int64 `json:"id"`
					} `json:"repo"`
				} `json:"base"`
			}
			if err != nil || status != http.StatusOK || json.Unmarshal(payload, &provider) != nil ||
				provider.ID != pullID || provider.Number != number || provider.Base.Repo.ID != repositoryID ||
				rig.Github.Requests()-before != 1 {
				t.Fatalf("deliberate provider read: HTTP %d, pull %d number %d repository %d, requests %d: %v",
					status, provider.ID, provider.Number, provider.Base.Repo.ID, rig.Github.Requests()-before, err)
			}
			t.Logf("preparation control: GET %s returned HTTP %d with repository=%d pull=%d; provider_calls=1", path, status, repositoryID, pullID)
			deps := *api.ServerDepsForTest(rig.Served)
			restartAPI := func() {
				t.Helper()
				mux := http.NewServeMux()
				testserver.RegisterJoined(t, mux, deps)
				rig.Handler = mux
			}
			if tc.noReader {
				deps.GitHub, deps.ResultsGitHub = nil, nil
				restartAPI()
			}

			if tc.reusedRepository {
				apitest.SeedExec(t, rig.Database, "the project used the previous repository when it received the event",
					`update project_repository_ids set repository_id = $3 where project = $1 and repo = $2`, project, repo, repositoryID-1)
				observe(repo, number, repositoryID-1, pullID-1, at, "opened", body)
				checkSignedPullHead(t, rig, repo, number, repositoryID-1, pullID-1, "open", rig.Issue.Key, true, false)
				apitest.SeedExec(t, rig.Database, "the project uses the replacement repository before launch",
					`update project_repository_ids set repository_id = $3 where project = $1 and repo = $2`, project, repo, repositoryID)
			} else if !tc.eventFirst {
				_, otherPullID := apitest.TestPullIDs(repo, number+1)
				observe(repo, number+1, repositoryID, otherPullID, at, "opened", body)
			}
			launches := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, attempt)
			}
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: repo, PullRequest: number, Revision: head}
			requestLaunch := func(stage string, wantStatus int, oldEpoch bool) *report.Placement {
				t.Helper()
				before := rig.Github.Requests()
				binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
				if oldEpoch {
					binding.ReadinessRevision++
				}
				answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
				calls := rig.Github.Requests() - before
				t.Logf("preparation %s: HTTP %d provider_calls=%d launch_rows=%d", stage, answer.Code, calls, launches())
				if calls != 0 {
					t.Errorf("%s made %d provider calls, want 0", stage, calls)
				}
				if wantStatus != http.StatusOK {
					code := "RUN_REPORT_CONFLICT"
					if wantStatus == http.StatusServiceUnavailable {
						code = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
					}
					apitest.RequireRefused(t, answer, wantStatus, code)
					if got := launches(); got != 0 {
						t.Fatalf("%s recorded %d launches, want none", stage, got)
					}
					return nil
				}
				return apitest.DecodeBody[report.Confirmation](t, answer).Placement
			}
			if !tc.eventFirst {
				requestLaunch("without the current repository's event", http.StatusServiceUnavailable, false)
				if got := currentHeads(); got != wantProviderHeads {
					t.Fatalf("preparation without a matching webhook left %d current pull heads, want %d", got, wantProviderHeads)
				}
				worker := rig.Worker(t, "session-unstarted-assigned-pull")
				before := rig.Github.Requests()
				eligible := rig.RequestFor(t, http.MethodGet, "/runs/"+attempt+"/launches/1?task=default%2Fchecker", rig.Daemon, nil)
				eligible.Header.Set("X-Dispatch-Task-Session", worker.Token)
				eligible.Header.Set("X-Dispatch-Task-Team", team)
				eligible.Header.Set("X-Dispatch-Task-Binding", binding.BindingID)
				apitest.RequireRefused(t, rig.Serve(eligible), http.StatusConflict, "RUN_REPORT_CONFLICT")
				early := rig.Submit(t, attempt, binding.BindingID, worker, report.Facts{Summary: "Unstarted work", Commit: head, Body: "{}"})
				apitest.RequireRefused(t, early, http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
				if receipts := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
					where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); receipts != 0 || rig.Github.Requests() != before {
					t.Fatalf("unstarted worker recorded %d receipts and made %d GitHub requests, want zero", receipts, rig.Github.Requests()-before)
				}
				observe(eventRepo, number, repositoryID, pullID, eventAt, "opened", body)
				if tc.noReader {
					restartAPI()
				}
			}
			checkSignedPullHead(t, rig, eventRepo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			if tc.withMergeWindow {
				if got := apitest.CountRows(t, rig.Database, `select count(*) from merge_window_events
					where repo = $1 and number = $2 and head = $3 and kind = 'push' and event_at = $4`,
					eventRepo, number, head, eventAt); got != 1 {
					t.Fatalf("window journal entries for the signed pull's head = %d, want 1", got)
				}
				t.Logf("merge window journal holds one push for %s#%d at %s", repo, number, head)
			}
			staleHead := strings.Repeat("e", 40)
			observe(eventRepo, number, repositoryID, pullID, at.Add(time.Second), "synchronize", body,
				func(fields map[string]any) { fields["sha"] = staleHead })
			binding.Revision = staleHead
			requestLaunch("with the revision from an older delivery", http.StatusConflict, false)
			binding.Revision = head
			requestLaunch("with a noncurrent readiness revision", http.StatusConflict, true)
			binding.PullRequest = number + 1
			requestLaunch("with the wrong pull number", http.StatusConflict, false)
			binding.PullRequest = number
			signedAt := eventAt
			if tc.cachedHead {
				apitest.SeedExec(t, rig.Database, "simulate a provider retarget at the same head and event time",
					`update pull_request_heads set base_ref = 'release' where repo = $1 and number = $2`, repo, number)
				requestLaunch("with a different base than the signed observation", http.StatusServiceUnavailable, false)
				signedAt = at.Add(3 * time.Second)
				observe(repo, number, repositoryID, pullID, signedAt, "edited", body)
				checkSignedPullHead(t, rig, repo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			}
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: eventRepo, PullRequest: number,
				Revision: head, RepositoryID: repositoryID, PullID: pullID}
			if tc.reusedFormerName {
				observe(repo, number, repositoryID+1, pullID+1, at.Add(4*time.Second), "opened", "The repository name has been reused.")
				checkSignedPullHead(t, rig, repo, number, repositoryID+1, pullID+1, "open", "", true, false)
				requestLaunch("using a former repository name after its reuse", http.StatusConflict, false)
				binding.Repository = eventRepo
			}
			if got := requestLaunch("after the matching event was committed", http.StatusOK, false); got == nil || *got != want {
				t.Fatalf("prepared launch = %+v, want %+v", got, want)
			}
			binding.Repository = want.Repository
			if tc.cachedHead {
				observe(repo, number, repositoryID, pullID, signedAt, "edited", body)
			}
			if tc.reusedRepository {
				observe(repo, number, repositoryID-1, pullID-1, at.Add(time.Second), "closed", body,
					func(fields map[string]any) { fields["repo"] = nil })
				checkSignedPullHead(t, rig, repo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			}
			if got := requestLaunch("same binding replay", http.StatusOK, false); got == nil || *got != want {
				t.Fatalf("replayed launch = %+v, want %+v", got, want)
			}
			if tc.cachedHead && !tc.withMergeWindow {
				observe("acme/widgets-renamed", number, repositoryID, pullID, at.Add(4*time.Second), "edited", body)
				checkSignedPullHead(t, rig, "acme/widgets-renamed", number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
				if got := requestLaunch("same binding replay after a repository rename", http.StatusOK, false); got == nil || *got != want {
					t.Fatalf("replayed launch after rename = %+v, want %+v", got, want)
				}
			}
			var saved report.Placement
			var savedTask, savedBinding string
			err = rig.Database.Pool.QueryRow(t.Context(), `select l.placement, a.task_key, l.binding_id::text
				from workflow_run_launches l
				join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id and l.task = a.id::text
				where l.issue_key = $1 and l.run_id = $2 and l.launch = 1`,
				rig.Issue.Key, attempt).Scan(&saved, &savedTask, &savedBinding)
			if err != nil || saved != want || savedTask != taskKey || savedBinding != binding.BindingID || launches() != 1 {
				t.Fatalf("committed launch = %+v task %q binding %q, want %+v task %q binding %q: %v",
					saved, savedTask, savedBinding, want, taskKey, binding.BindingID, err)
			}
			t.Logf("prepared project=%s issue=%s task=%s attempt=%s launch=1 binding=%s repository=%s repository_id=%d pull=%d pull_id=%d revision=%s",
				project, rig.Issue.Key, savedTask, attempt, savedBinding, saved.Repository, saved.RepositoryID, saved.PullRequest, saved.PullID, saved.Revision)
			if tc.cachedHead && !tc.withMergeWindow {
				worker := rig.Worker(t, "session-assigned-pull-checker")
				binding.Session = worker.Token
				if got := requestLaunch("bind the authenticated worker after rename", http.StatusOK, false); got == nil || *got != want {
					t.Fatalf("worker's placement after the rename = %+v, want %+v", got, want)
				}
				before := rig.Github.Requests()
				_, status, _, err := client.Read(t.Context(), "ghs_tour", path)
				if err != nil || status != http.StatusOK || rig.Github.Requests()-before != 1 {
					t.Fatalf("report provider control: HTTP %d after %d provider calls: %v", status, rig.Github.Requests()-before, err)
				}
				t.Logf("report control: GET %s returned HTTP %d; provider_calls=1", path, status)
				key := uuid.NewString()
				pull := report.ResultPullRequest{Repository: "acme/widgets-renamed", Number: number, RepositoryID: repositoryID, PullID: pullID}
				submission := report.Submission{Launch: 1, BindingID: binding.BindingID, Facts: report.Facts{
					Summary: "Checked the assigned pull request", Body: "{}", Commit: head, PullRequest: &pull,
				}}
				send := func(handler http.Handler, wantStatus int) *httptest.ResponseRecorder {
					t.Helper()
					answer := httptest.NewRecorder()
					before := rig.Github.Requests()
					handler.ServeHTTP(answer, rig.ReportRequest(t, attempt, worker, submission, key))
					calls := rig.Github.Requests() - before
					t.Logf("assigned launch report: HTTP %d provider_calls=%d replay=%t", answer.Code, calls, apitest.Replayed(answer))
					if calls != 0 {
						t.Errorf("report made %d provider calls, want zero", calls)
					}
					return apitest.WantStatus(t, "submit the authenticated worker report", answer, wantStatus)
				}
				first := send(rig.Handler, http.StatusOK)
				receipt := apitest.DecodeBody[report.Receipt](t, first)
				if !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) ||
					receipt.Commit != head || receipt.PullRequest == nil || *receipt.PullRequest != pull {
					t.Fatalf("the report did not keep the worker's verified placement: %+v", receipt)
				}
				restarted := http.NewServeMux()
				testserver.RegisterJoined(t, restarted, *api.ServerDepsForTest(rig.Served))
				replay := send(restarted, http.StatusOK)
				if !apitest.Replayed(replay) || replay.Body.String() != first.Body.String() {
					t.Fatal("the replacement server did not replay the exact report receipt")
				}
				submission.Summary = "Different report under the original key"
				apitest.RequireRefused(t, send(restarted, http.StatusUnprocessableEntity), http.StatusUnprocessableEntity, "KEY_REUSED")
				if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
					where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt); got != 1 {
					t.Fatalf("the worker's launch has %d reports after replay and conflict, want one", got)
				}
			}
		})
	}
	for _, tc := range []struct {
		name       string
		head       string
		base       string
		renamed    bool
		lateEvent  bool
		wantStatus int
	}{
		{name: "later_read_same_signed_facts", head: head, base: "main", wantStatus: http.StatusOK},
		{name: "later_read_same_signed_facts_after_rename", head: head, base: "main", renamed: true, wantStatus: http.StatusOK},
		{name: "later_read_changed_head", head: strings.Repeat("c", 40), base: "main", wantStatus: http.StatusServiceUnavailable},
		{name: "later_read_changed_base", head: head, base: "release", wantStatus: http.StatusServiceUnavailable},
		{name: "late_signed_head_after_read", head: strings.Repeat("c", 40), base: "main", lateEvent: true, wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntake(t, rig)
			at := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(repo, number, repositoryID, pullID, at, "opened", body)
			rig.SetPlan(t, map[string]any{"id": "checker", "role": "tester", "repository": repo, "pull_request": number})
			team := uuid.NewString()
			attempt := rig.Take(t, "checker", team)
			currentRepo := repo
			if tc.renamed {
				currentRepo = renamedRepo
				observe(currentRepo, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			}
			updated := at.Add(2 * time.Second)
			serveSignedLaunchRefresh(t, rig, currentRepo, number, repositoryID, pullID, tc.head, tc.base, updated)
			runLegacyPullReconcile(t, rig)
			requireRead := func() {
				t.Helper()
				if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and pull_repository_id = $3 and pull_request_id = $4
					  and head_sha = $5 and base_ref = $6 and state = 'open' and event_at = $7 and checked_at is not null`,
					currentRepo, number, repositoryID, pullID, tc.head, tc.base, updated); got != 1 {
					t.Fatalf("the reconcile pass left %d rows with the provider's updated facts and time, want one", got)
				}
			}
			requireRead()
			confirm := func(want int) *report.Placement {
				t.Helper()
				binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: currentRepo, PullRequest: number,
					Revision: tc.head, ReadinessRevision: rig.LaunchRevision(t, attempt)}
				requests := rig.Github.Requests()
				answer := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding)
				launches := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, attempt)
				t.Logf("launch confirmation HTTP %d, saved launches %d, GitHub calls %d", answer.Code, launches, rig.Github.Requests()-requests)
				if rig.Github.Requests() != requests {
					t.Fatal("launch confirmation read GitHub")
				}
				if want == http.StatusServiceUnavailable {
					apitest.RequireRefused(t, answer, want, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
					if launches != 0 {
						t.Fatalf("pending confirmation saved %d launches, want zero", launches)
					}
					return nil
				}
				placement := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the signed facts after reconcile", answer, want)).Placement
				if launches != 1 {
					t.Fatalf("confirmation saved %d launches, want one", launches)
				}
				return placement
			}
			if tc.lateEvent || tc.wantStatus == http.StatusServiceUnavailable {
				if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and signed_launch_observation is null`, currentRepo, number); got != 1 {
					t.Errorf("the material change cleared the signed observation in %d rows, want one", got)
				}
			}
			if tc.lateEvent {
				confirm(http.StatusServiceUnavailable)
				observe(repo, number, repositoryID, pullID, at.Add(time.Second), "synchronize", body,
					func(fields map[string]any) { fields["sha"] = tc.head })
				requireRead()
			}
			if got := confirm(tc.wantStatus); tc.wantStatus == http.StatusOK {
				want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: currentRepo,
					PullRequest: number, Revision: tc.head, RepositoryID: repositoryID, PullID: pullID}
				if got == nil || *got != want {
					t.Fatalf("saved placement = %+v, want %+v", got, want)
				}
			}
		})
	}
}

func serveSignedLaunchRefresh(t *testing.T, rig testserver.TaskWorkflowRig, repo string, number int, repositoryID, pullID int64, head, base string, at time.Time) {
	t.Helper()
	rig.ServeRepositoryRead(repo)
	owner, name, _ := strings.Cut(repo, "/")
	repository := map[string]any{"id": repositoryID, "full_name": repo, "name": name, "owner": map[string]string{"login": owner}}
	url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	rig.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"id": pullID, "number": number, "state": "open", "title": "Add widget support", "body": "Dispatch: " + rig.Issue.Key,
			"html_url": url, "updated_at": at.Format(time.RFC3339), "user": map[string]string{"login": "example-author"},
			"head": map[string]any{"sha": head, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"sha": signedPullBase, "ref": base, "repo": repository},
		})
	})
	rig.Github.Answer(http.MethodGet, pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, []any{})
	})
	if err := delivery.NewAttributor().LeaveLinkedHeadsUnread(t.Context(), rig.Database.Pool, []string{url}); err != nil {
		t.Fatal(err)
	}
}

const signedPullBase = "0000000000000000000000000000000000000001"

func observeSignedFixturePull(t *testing.T, rig testserver.TaskWorkflowRig, repo string, number int) {
	t.Helper()
	var repositoryID, pullID int64
	var head, branch, base string
	var at time.Time
	err := rig.Database.Pool.QueryRow(t.Context(), `
		select pull_repository_id, pull_request_id, head_sha, head_ref, coalesce(nullif(base_sha, ''), $3), event_at
		from pull_request_heads
		where repo = $1 and number = $2 and state = 'open' and base_ref = 'main'
	`, repo, number, signedPullBase).Scan(&repositoryID, &pullID, &head, &branch, &base, &at)
	if err != nil {
		t.Fatalf("read the open pull fixture %s#%d: %v", repo, number, err)
	}
	observe := signedPullConsumer(t, rig, false, base)
	observe(repo, number, repositoryID, pullID, at, "synchronize", "Dispatch: "+rig.Issue.Key, func(fields map[string]any) {
		fields["sha"], fields["ref"] = head, branch
	})
	stored, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, number)
	if err != nil || !stored.SignedLaunchObservation {
		t.Fatalf("signed webhook did not confirm the open pull fixture %s#%d: %+v, %v", repo, number, stored, err)
	}
}

func startSignedPullIntake(t *testing.T, rig testserver.TaskWorkflowRig) func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
	t.Helper()
	return startSignedPullIntakeWithWindow(t, rig, false)
}

func startSignedPullIntakeWithWindow(t *testing.T, rig testserver.TaskWorkflowRig, window bool) func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
	t.Helper()
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)

	rejectRead := func(w http.ResponseWriter, request *http.Request) {
		t.Errorf("the pull request intake made a GitHub request: %s %s", request.Method, request.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}
	repoPath := "/repos/" + apitest.SettlementRepo
	rig.Github.Answer(http.MethodGet, repoPath+"/installation", rejectRead)
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull), rejectRead)
	rig.Github.Answer(http.MethodGet, repoPath, rejectRead)
	rig.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), rejectRead)
	return signedPullConsumer(t, rig, window, signedPullBase)
}

func signedPullConsumer(t *testing.T, rig testserver.TaskWorkflowRig, window bool, base string) func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
	t.Helper()

	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("example-worker", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	publisher, err := envoybustest.ConnectOwningStream([]string{server.AdminURL}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(rig.Served)
	ctx, cancel := context.WithCancel(t.Context())
	intake := delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
		},
		Pool: rig.Database.Pool, Leases: leases, Broker: deps.Events, Attributor: deps.Attributor,
	}
	durable := "delivery-pull-requests"
	if window {
		intake.GitHub = deps.GitHub
		intake.WindowRepos = []string{apitest.SettlementRepo}
		intake.Attributor = delivery.NewAttributor().WithMergeWindow(intake.WindowRepos)
		durable = "delivery-events"
	}
	stop, err := delivery.StartIntakes(ctx, intake)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })
	js := publisher.JS()
	const stream = testnatsstream.NotificationsStream
	wait := natsgo.Context(testwait.ReadingContext(t))
	testwait.Until(t, "the pull request durable to bind", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound = %t", info.PushBound), info.PushBound
	})

	const secret = "report-pull-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
		t.Helper()
		owner, name, _ := strings.Cut(repo, "/")
		repository := map[string]any{"id": repositoryID, "full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
		head := map[string]any{"sha": apitest.TaskWorkflowHead, "ref": "legion/work", "repo": repository}
		for _, change := range changeHead {
			change(head)
		}
		pull := map[string]any{
			"id": pullID, "number": number, "state": "open", "title": "Add widget support",
			"body": body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
			"user": map[string]any{"login": "example-author"}, "updated_at": at.Format(time.RFC3339Nano),
			"head": head,
			"base": map[string]any{"sha": base, "ref": "main", "repo": repository},
		}
		if action == "closed" {
			pull["state"], pull["merged"] = "closed", true
			pull["merge_commit_sha"], pull["merged_at"] = apitest.TaskWorkflowHead, at.Format(time.RFC3339)
		}
		payload, err := json.Marshal(map[string]any{"action": action, "number": number, "repository": repository, "pull_request": pull})
		if err != nil {
			t.Fatal(err)
		}
		apitest.PostSignedDelivery(t, route, secret, "pull_request", uuid.NewString(), payload, nil)
		wait := natsgo.Context(testwait.Context(t))
		subject := contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(number))
		stored, err := js.GetLastMsg(stream, subject, wait)
		if err != nil {
			t.Fatal(err)
		}
		var envelope contracts.Envelope
		var normalized map[string]string
		if err := json.Unmarshal(stored.Data, &envelope); err != nil {
			t.Fatalf("decode durable webhook envelope: %v", err)
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &normalized); err != nil ||
			normalized["pull_repository_id"] != fmt.Sprint(repositoryID) || normalized["pull_request_id"] != fmt.Sprint(pullID) ||
			normalized["head_sha"] != head["sha"] || normalized["action"] != action {
			t.Fatalf("normalized webhook = %+v, want action %q repository ID %d pull ID %d head %s: %v",
				normalized, action, repositoryID, pullID, head["sha"], err)
		}
		testwait.Until(t, "the pull request durable to acknowledge the webhook", func() (string, bool) {
			info, err := js.ConsumerInfo(stream, durable, wait)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("acknowledged through %d, want %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
		t.Logf("%s acknowledged signed %s for %s#%d sequence=%d repository_id=%d pull_id=%d", durable, action, repo, number, stored.Sequence, repositoryID, pullID)
	}
}

func checkSignedPullHead(t *testing.T, rig testserver.TaskWorkflowRig, repository string, number int, repositoryID, pullID int64, state, issue string, complete, readDue bool) {
	t.Helper()
	var gotRepository, gotPull int64
	var gotHead, gotBase, gotBaseSHA, gotState, gotIssue string
	var gotComplete, awaitingRead bool
	err := rig.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, head_sha, base_ref,
		base_sha, state, coalesce(issue_key, ''), attribution_complete, checked_at is null
		from pull_request_heads where repo = $1 and number = $2`, repository, number).
		Scan(&gotRepository, &gotPull, &gotHead, &gotBase, &gotBaseSHA, &gotState, &gotIssue, &gotComplete, &awaitingRead)
	if err != nil {
		t.Fatal(err)
	}
	if gotRepository != repositoryID || gotPull != pullID || gotHead != apitest.TaskWorkflowHead || gotBase != "main" || gotBaseSHA != signedPullBase ||
		gotState != state || gotIssue != issue || gotComplete != complete || awaitingRead != readDue {
		t.Fatalf("stored pull = (%d, %d) at %s against %s (%s), state %q, issue %q, complete %t, read due %t; want (%d, %d) at %s against main (%s), state %q, issue %q, complete %t, read due %t",
			gotRepository, gotPull, gotHead, gotBase, gotBaseSHA, gotState, gotIssue, gotComplete, awaitingRead,
			repositoryID, pullID, apitest.TaskWorkflowHead, signedPullBase, state, issue, complete, readDue)
	}
}

func TestBoundImplementerUsesTheProvedHeadAfterARename(t *testing.T) {
	t.Parallel()
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "pull_request": number})

	apitest.SeedExec(t, rig.Database, "retain the original pre-upgrade repository observation", `
		update pull_request_heads set verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
		where repo = $1 and number = $2`, original, number)
	ctx, now := t.Context(), time.Now()
	originalOffer := func() *delivery.PullRequestHead {
		t.Helper()
		offers, err := delivery.StalePullRequestHeads(ctx, rig.Database.Pool, 50, now, now.Add(-delivery.ReconcileInterval/2))
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			if offer.Repo == original && offer.Number == number {
				return &offer
			}
		}
		return nil
	}
	if offer := originalOffer(); offer == nil || offer.PullRepositoryID != repositoryID || offer.PullRequestID != pullID {
		t.Fatalf("reconciliation offer = %+v, want %s#%d with repository and pull IDs %d/%d", offer, original, number, repositoryID, pullID)
	}
	observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
	checkSignedPullHead(t, rig, renamed, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	var oldHead, newHead string
	var oldSeen bool
	for _, pull := range testserver.ReadOriginalPullWorkflow(t, rig).PullRequests {
		if pull.Repository == original && pull.Number == number {
			oldHead = pull.Head
			oldSeen = true
		}
		if pull.Repository == renamed && pull.Number == number {
			newHead = pull.Head
		}
	}
	if !oldSeen || oldHead != "" || newHead != apitest.TaskWorkflowHead {
		t.Fatalf("projected heads under the old and new names = %q (present %t) and %q", oldHead, oldSeen, newHead)
	}
	if offer := originalOffer(); offer != nil {
		t.Fatalf("reconciliation unexpectedly offers the superseded spelling: %+v", offer)
	}

	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-renamed-implementer")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: original, PullRequest: number}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm implementation on the proved renamed pull", response, http.StatusOK))
	if p := confirmation.Placement; p == nil || p.Repository != renamed || p.PullRequest != number ||
		p.Revision != newHead || p.RepositoryID != repositoryID || p.PullID != pullID {
		t.Fatalf("implementation placement = %+v, want %s#%d at %s with IDs %d/%d", p, renamed, number, newHead, repositoryID, pullID)
	}
	binding.Repository, binding.Revision = renamed, newHead
	response = rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the exact placement before starting the implementer", response, http.StatusOK))
	if replay.Placement == nil || *replay.Placement != *confirmation.Placement {
		t.Fatalf("implementation placement changed on confirmation: %+v", replay.Placement)
	}
}

func TestReturnedImplementerUsesNewestObservationOfItsBoundPull(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		rename, push, takeover, reportOnly, fork bool
		reportAtRenamedRepository                bool
		legacyReportAt                           string
		takeoverNumberOffset                     int
		takeoverBeforeReport                     bool
	}{
		{name: "same name and head"},
		{name: "rename at the same head", rename: true},
		{name: "released daemon exact request and report under former name", rename: true, legacyReportAt: apitest.SettlementRepo},
		{name: "released daemon exact request and report under renamed repository", rename: true, legacyReportAt: "acme/widgets-renamed"},
		{name: "rename and push", rename: true, push: true},
		{name: "former name taken over", rename: true, takeover: true},
		{name: "former name taken over at a different pull number before exact launch", rename: true, takeover: true, takeoverNumberOffset: 1},
		{name: "former name taken over at a different pull number before report", rename: true, takeover: true, takeoverNumberOffset: 1, takeoverBeforeReport: true},
		{name: "former name taken over after a verified report", rename: true, takeover: true, reportOnly: true},
		{name: "verified prior report used the renamed repository", rename: true, takeover: true, reportOnly: true, reportAtRenamedRepository: true},
		{name: "rename to a pull with a fork head", rename: true, fork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			const firstHead = apitest.TaskWorkflowHead
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(),
				Settler: apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
			observe := startSignedPullIntake(t, rig)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "pull_request": number, "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
			first, implementer := rig.Take(t, "work", f.Team), rig.Worker(t, "session-implementer")
			firstBinding := f.ConfirmAt(t, first, implementer, firstHead)
			produced := f.ReportFor(t, first, firstBinding, implementer, report.Facts{Summary: "First implementation", Commit: firstHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: original, Number: number, RepositoryID: repositoryID, PullID: pullID}})
			check, tester := rig.Take(t, "test", f.Team), rig.Worker(t, "session-tester")
			checkBinding := f.ConfirmAt(t, check, tester, firstHead)
			f.PublishAt(t, firstHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
				Check: "a-proof", State: "no", Reason: "fail", Version: 1}))
			receipt := f.ReportFor(t, check, checkBinding, tester, report.Facts{Summary: "Return first implementation", FailedTasks: []string{"work"}, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "fail")
			returned := rig.TakeReturned(t, "work", "", produced, []string{receipt.ID})
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), returned); got.Previous != first {
				t.Fatalf("returned attempt %s follows %q, want %s", returned, got.Previous, first)
			}
			if tc.reportOnly {
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
					where issue_key = $1 and run_id = $2 and pull_identity_checked
					  and pull_repository_id = $3 and pull_request_id = $4`, rig.Issue.Key, first, repositoryID, pullID); count != 1 {
					t.Fatalf("verified reports with the original pull IDs = %d, want one", count)
				}
				apitest.SeedExec(t, rig.Database, "restore a binding made before it stored the pull IDs", `
					update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
					where issue_key = $1 and repo = $2 and number = $3`, rig.Issue.Key, original, number)
			}
			repository, head := original, firstHead
			if tc.rename {
				repository = renamed
				observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			}
			if tc.reportAtRenamedRepository {
				apitest.SeedExec(t, rig.Database, "restore a prior launch and report that followed the rename", `
					update workflow_run_launches set placement = jsonb_set(placement, '{repository}', to_jsonb($3::text))
					where issue_key = $1 and run_id = $2`, rig.Issue.Key, first, renamed)
				apitest.SeedExec(t, rig.Database, "restore the verified report's repository name", `
					update workflow_run_reports set result_pull_request = jsonb_set(result_pull_request, '{repository}', to_jsonb($3::text))
					where issue_key = $1 and run_id = $2`, rig.Issue.Key, first, renamed)
			}
			if tc.push {
				head = strings.Repeat("c", 40)
				observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "synchronize", body,
					func(fields map[string]any) { fields["sha"] = head })
			}
			if tc.fork {
				observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "synchronize", body, func(fields map[string]any) {
					fields["repo"] = map[string]any{"id": repositoryID + 1, "full_name": "contributor/widgets", "name": "widgets",
						"owner": map[string]any{"login": "contributor"}}
				})
			}
			observeTakeover := func() {
				t.Helper()
				foreignNumber := number + tc.takeoverNumberOffset
				foreignRepositoryID, foreignPullID := repositoryID+1000000, pullID+1000000
				observe(original, foreignNumber, foreignRepositoryID, foreignPullID, at.Add(3*time.Second), "opened", body)
				checkSignedPullHead(t, rig, original, foreignNumber, foreignRepositoryID, foreignPullID, "open", "", true, false)
			}
			if tc.takeover && !tc.takeoverBeforeReport {
				observeTakeover()
			}
			if !tc.takeover || tc.takeoverNumberOffset != 0 {
				checkSignedPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			}
			view := f.Workflow(t)
			// Decode the added field through JSON so this regression can run against a server that omits it.
			attemptJSON, err := json.Marshal(apitest.TaskAttemptIn(t, view, returned))
			if err != nil {
				t.Fatal(err)
			}
			var projected struct {
				BoundPull *report.ResultPullRequest `json:"bound_pull"`
			}
			if err := json.Unmarshal(attemptJSON, &projected); err != nil {
				t.Fatal(err)
			}
			want := report.ResultPullRequest{Repository: repository, Number: number, RepositoryID: repositoryID, PullID: pullID}
			if tc.rename && (projected.BoundPull == nil || *projected.BoundPull != want) {
				t.Fatalf("returned attempt's bound pull = %+v, want %+v", projected.BoundPull, want)
			}
			worker := rig.Worker(t, "session-returned-implementer")
			binding := report.Binding{TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, returned), Repository: original, PullRequest: number, Revision: firstHead}
			path := "/runs/" + returned + "/launches/1" + apitest.DurableReportBind
			if tc.legacyReportAt != "" {
				checkOlderDaemonRenameLaunch(t, f, binding, returned, want, tc.legacyReportAt)
				return
			}
			if tc.takeoverNumberOffset != 0 {
				binding.AgentKey = "work"
			}
			if tc.takeoverBeforeReport {
				launched := apitest.WantStatus(t, "confirm the exact former-name launch before takeover",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK)
				placement := apitest.DecodeBody[report.Confirmation](t, launched).Placement
				wantFormer := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original,
					PullRequest: number, Revision: firstHead, RepositoryID: repositoryID, PullID: pullID}
				if placement == nil || *placement != wantFormer {
					t.Fatalf("exact launch placement = %+v, want %+v", placement, wantFormer)
				}
				observeTakeover()
				checkSignedPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
				result := report.ResultPullRequest{Repository: original, Number: number}
				answer := f.Submit(t, returned, binding.BindingID, worker, report.Facts{
					Summary: "Second implementation under the former name", Commit: firstHead, Body: "{}", PullRequest: &result,
				})
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report of the already bound launch", answer, http.StatusOK))
				if !receipt.ForLaunch(rig.Issue.Key, returned, 1, worker.Token) || receipt.Status != report.Accepted {
					t.Fatalf("report receipt = %+v, want acceptance for the original launch", receipt)
				}
				var savedRepositoryID, savedPullID int64
				var checked bool
				err := rig.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
					from workflow_run_reports where issue_key = $1 and id = $2`, rig.Issue.Key, receipt.ID).
					Scan(&savedRepositoryID, &savedPullID, &checked)
				if err != nil || !checked || savedRepositoryID != repositoryID || savedPullID != pullID {
					t.Fatalf("report %s stored repository ID %d and pull ID %d (checked %t), want %d and %d: %v",
						receipt.ID, savedRepositoryID, savedPullID, checked, repositoryID, pullID, err)
				}
				workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				delivery := workflow.DeliveryPull(workflow.Attempt(returned))
				if delivery == nil || delivery.Repository != renamed || delivery.Number != number || delivery.Head != firstHead ||
					delivery.RepositoryID != repositoryID || delivery.PullID != pullID {
					t.Fatalf("delivery pull = %+v, want %+v at %s", delivery, want, firstHead)
				}
				t.Logf("accepted report %s stored repository ID %d and pull ID %d and delivers to %s#%d",
					receipt.ID, savedRepositoryID, savedPullID, delivery.Repository, delivery.Number)
				return
			} else if tc.push || tc.takeover {
				apitest.WantStatus(t, "refuse an exact request from before the rename",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, returned); count != 0 {
					t.Fatalf("the stale exact confirmation recorded %d launches", count)
				}
			}
			if tc.rename {
				binding.Revision = ""
			}
			if tc.takeoverNumberOffset != 0 {
				binding.Session = ""
			}
			if tc.fork {
				apitest.WantStatus(t, "refuse the returned implementation on a fork head",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, returned); count != 0 {
					t.Fatalf("a confirmation without own-repository proof recorded %d launches", count)
				}
				return
			}
			confirm := func(binding report.Binding) report.Confirmation {
				t.Helper()
				response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
				return apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the returned implementation", response, http.StatusOK))
			}
			initial := confirm(binding).Placement
			if initial == nil || initial.Repository != repository || initial.PullRequest != number ||
				initial.RepositoryID != repositoryID || initial.PullID != pullID || initial.Revision != head {
				t.Fatalf("implementation placement = %+v, want %+v at %s", initial, want, head)
			}
			binding.Repository, binding.Revision = repository, head
			if replay := confirm(binding).Placement; replay == nil || *replay != *initial {
				t.Fatalf("replaying the exact confirmation returned %+v, want %+v", replay, initial)
			}
		})
	}
}

func checkOlderDaemonRenameLaunch(t *testing.T, f testserver.TaskSettlementFixture, binding report.Binding, attempt string, renamed report.ResultPullRequest, reportRepository string) {
	t.Helper()
	// These are the fields v51.0.0's taskLaunchBinding sends for a ready worker.
	binding.AgentKey = "work"
	path := "/runs/" + attempt + "/launches/"
	want := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: binding.Repository,
		Revision: binding.Revision, PullRequest: binding.PullRequest, RepositoryID: renamed.RepositoryID, PullID: renamed.PullID}
	confirm := func(launch int, binding report.Binding) string {
		t.Helper()
		response := apitest.WantStatus(t, "accept the released daemon's exact request under the former name",
			f.Call(t, http.MethodPut, fmt.Sprintf("%s%d%s", path, launch, apitest.DurableReportBind), f.Daemon, binding), http.StatusOK)
		got := apitest.DecodeBody[report.Confirmation](t, response)
		if got.Placement == nil || *got.Placement != want || got.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("confirmation = %+v, want durable placement %+v", got, want)
		}
		return response.Body.String()
	}
	first := confirm(1, binding)
	if replay := confirm(1, binding); replay != first {
		t.Fatalf("the first confirmation replay changed from %s to %s", first, replay)
	}
	apitest.WantStatus(t, "retire the first launch of the returned attempt", f.Call(t, http.MethodDelete, path+"1", f.Daemon, nil), http.StatusOK)
	worker := f.Worker(t, "session-replacement-implementer")
	binding.Session, binding.BindingID, binding.ReadinessRevision = worker.Token, uuid.NewString(), f.LaunchRevision(t, attempt)
	next := confirm(2, binding)
	if replay := confirm(2, binding); replay != next {
		t.Fatalf("the next confirmation replay changed from %s to %s", next, replay)
	}
	result := renamed
	result.Repository = reportRepository
	head := binding.Revision
	if reportRepository == renamed.Repository {
		foreign := result
		foreign.Repository = "acme/unobserved"
		request := f.ReportRequest(t, attempt, worker, report.Submission{Launch: 2, BindingID: binding.BindingID,
			Facts: report.Facts{Summary: "Unobserved repository", Commit: head, Body: "{}", PullRequest: &foreign}}, uuid.NewString())
		apitest.WantStatus(t, "refuse a repository name without a matching observation", f.Serve(request), http.StatusBadRequest)
	}
	request := f.ReportRequest(t, attempt, worker, report.Submission{Launch: 2, BindingID: binding.BindingID,
		Facts: report.Facts{Summary: "Second implementation", Commit: head, Body: "{}", PullRequest: &result}}, uuid.NewString())
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept a report on the saved former-name placement",
		f.Serve(request), http.StatusOK))
	if !receipt.ForLaunch(f.Issue.Key, attempt, 2, worker.Token) || receipt.Status != report.Accepted {
		t.Fatalf("receipt = %+v, want the report of the second launch", receipt)
	}
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if pull := workflow.DeliveryPull(workflow.Attempt(attempt)); pull == nil ||
		pull.Number != renamed.Number || pull.RepositoryID != renamed.RepositoryID || pull.PullID != renamed.PullID || pull.Head != head {
		t.Fatalf("delivery pull = %+v, want %+v at %s", pull, renamed, head)
	}

	check, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-second-tester")
	testBinding := report.Binding{TeamRun: f.Team, Session: tester.Token, BindingID: uuid.NewString(),
		ReadinessRevision: f.LaunchRevision(t, check), Repository: renamed.Repository, PullRequest: renamed.Number, Revision: head}
	apitest.WantStatus(t, "confirm the second tester", f.Call(t, http.MethodPut, "/runs/"+check+"/launches/1"+apitest.DurableReportBind,
		f.Daemon, testBinding), http.StatusOK)
	failedCheck := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "a-proof", State: "no", Reason: "fail", Version: 2})
	checked := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{
		Repo: renamed.Repository, Head: head, PullRequests: []int{renamed.Number}, States: []apidelivery.CheckStateAtForTest{failedCheck}})
	*apidelivery.HeadStatesChecksForTest(&checked) = append(*apidelivery.HeadStatesChecksForTest(&checked), *apidelivery.CheckStateAtCheckForTest(&failedCheck))
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
		*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{
			Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{checked},
		})); err != nil {
		t.Fatal(err)
	}
	failed := f.ReportFor(t, check, testBinding.BindingID, tester, report.Facts{Summary: "Return second implementation", FailedTasks: []string{"work"}, Body: "{}"})
	f.RequireStoredDecision(t, failed.ID, "fail")
	third := f.TaskWorkflowRig.TakeReturned(t, "work", "", receipt, []string{failed.ID})
	view := f.Workflow(t)
	if next := apitest.TaskAttemptIn(t, view, third); next.Previous != attempt || next.BoundPull == nil || *next.BoundPull != renamed {
		t.Fatalf("third implementation = %+v, want the renamed pull after %s", next, attempt)
	}
	binding.Session, binding.Revision, binding.BindingID, binding.ReadinessRevision = "", "", uuid.NewString(), f.LaunchRevision(t, third)
	response := apitest.WantStatus(t, "confirm the third implementation under the renamed repository",
		f.Call(t, http.MethodPut, "/runs/"+third+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
	current := apitest.DecodeBody[report.Confirmation](t, response).Placement
	want.Repository = renamed.Repository
	if current == nil || *current != want {
		t.Fatalf("third implementation placement = %+v, want %+v", current, want)
	}
}

func TestDefaultCheckerLaunchUsesOpenPullIdentityAfterRename(t *testing.T) {
	testDefaultCheckerLaunchAfterRename(t, false)
}

func TestDefaultCheckerWaitsForRenamedPullAttribution(t *testing.T) {
	testDefaultCheckerLaunchAfterRename(t, true)
}

func testDefaultCheckerLaunchAfterRename(t *testing.T, attributionDue bool) {
	t.Helper()
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	rig.Github.RejectRequests(t)
	ctx, pool := t.Context(), rig.Database.Pool
	apitest.SeedExec(t, rig.Database, "retain the opening name and immutable pull IDs", `update events set payload = jsonb_set(payload,
		'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
		    'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
		rig.Issue.Key, original, number, repositoryID, pullID)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	checkSignedPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	apitest.WantStatus(t, "select the check-only plan for the original pull",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "checker", "role": "tester"},
				{"id": "acceptance", "role": "acceptance", "needs": []string{"checker"}, "repository": original, "pull_request": number, "merges": true},
			},
		}), http.StatusOK)
	team := uuid.NewString()
	attempt := rig.Take(t, "checker", team)
	otherHead := strings.Repeat("e", 40)
	otherAt := at.Add(time.Second)
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: original, Number: number, HeadSHA: otherHead, HeadRef: "replacement-work", BaseRef: "main", State: "open",
		PullRepositoryID: repositoryID + 1, PullRequestID: pullID + 1, VerifiedHeadRepository: original,
		EventAt: &otherAt, CheckedAt: &otherAt, FromEvent: true,
		IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	requireOpen := func(repo, head string, repositoryID, pullID int64) {
		t.Helper()
		got, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
		if err != nil || got.State != "open" || got.Head != head || got.RepositoryID != repositoryID || got.PullRequestID != pullID ||
			got.InRepository == nil || !*got.InRepository || !got.AttributionComplete || got.Issue != rig.Issue.Key {
			t.Fatalf("open observation at %s: %+v, %v", repo, got, err)
		}
	}
	requireOpen(original, otherHead, repositoryID+1, pullID+1)
	worker := rig.Worker(t, "session-open-renamed-checker")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: original, PullRequest: number, Revision: apitest.TaskWorkflowHead}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	if attributionDue {
		observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "edited", "This change addresses "+rig.Issue.Key+".")
		checkSignedPullHead(t, rig, renamed, number, repositoryID, pullID, "open", "", false, true)
		apitest.WantStatus(t, "refuse the first confirmation while the renamed pull's attribution is due",
			rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
		var launches int
		if err := pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
			rig.Issue.Key, attempt).Scan(&launches); err != nil || launches != 0 {
			t.Fatalf("launches while attribution is due = %d, want zero: %v", launches, err)
		}
	}
	observe(renamed, number, repositoryID, pullID, at.Add(3*time.Second), "edited", body)
	requireOpen(renamed, apitest.TaskWorkflowHead, repositoryID, pullID)
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if err := delivery.LockPullRequestHead(ctx, writer, renamed, number); err != nil {
		t.Fatal(err)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, binding),
		http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the checker on the open renamed original", response, http.StatusOK))
	p := confirmation.Placement
	if p == nil || p.Repository != renamed || p.PullRequest != number || p.RepositoryID != repositoryID || p.PullID != pullID || p.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("first checker placement = %+v, want the open %s#%d (%d/%d) at %s", p, renamed, number, repositoryID, pullID, apitest.TaskWorkflowHead)
	}
	var saved report.Placement
	if err := pool.QueryRow(ctx, `select placement from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.Issue.Key, attempt).Scan(&saved); err != nil || saved != *p {
		t.Fatalf("saved first checker placement = %+v, want %+v: %v", saved, p, err)
	}
	const renamedAgain = "acme/widgets-final"
	observe(renamedAgain, number, repositoryID, pullID, at.Add(4*time.Second), "edited", body)
	requireOpen(renamedAgain, apitest.TaskWorkflowHead, repositoryID, pullID)
	binding.Repository = p.Repository
	replayed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the same binding under the former name",
		rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK))
	if replayed.Placement == nil || *replayed.Placement != *p {
		t.Fatalf("replayed checker placement = %+v, want %+v", replayed.Placement, p)
	}
}

func TestDefaultCheckerRecoversRepositoryProofAfterReadingARenamedPull(t *testing.T) {
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	const head, branch = apitest.TaskWorkflowHead, "legion/work"
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	ctx, pool := t.Context(), rig.Database.Pool
	rig.ServeRepositoryRead(original)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), original)
	observe := startSignedPullIntake(t, rig)
	apitest.SeedExec(t, rig.Database, "record the original opening pull", `update events set payload = jsonb_set(payload,
		'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
			'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
		rig.Issue.Key, original, number, repositoryID, pullID)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	checkSignedPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	rig.SetPlan(t, map[string]any{"id": "checker", "role": "tester"},
		map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"checker"}, "repository": original, "pull_request": number, "merges": true})
	team := uuid.NewString()
	attempt := rig.Take(t, "checker", team)
	worker := rig.Worker(t, "session-restore-renamed-pull-proof")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: original, PullRequest: number, Revision: head}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	launch := func() report.Binding {
		binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
		return binding
	}

	updated := at.Add(time.Second)
	repository := map[string]any{"id": repositoryID, "full_name": renamed, "name": "widgets-renamed", "owner": map[string]string{"login": "acme"}}
	pull := map[string]any{
		"id": pullID, "number": number, "state": "open", "title": "Add widget support", "body": body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", renamed, number), "updated_at": updated.Format(time.RFC3339),
		"user": map[string]any{"login": "example-author"},
		"head": map[string]any{"sha": head, "ref": branch, "repo": repository},
		"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
	}
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", original, number)
	rig.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, pull)
	})
	rig.Github.Answer(http.MethodGet, pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, []any{})
	})
	deps := api.ServerDepsForTest(rig.Served)
	if err := deps.Attributor.RefreshPullRequestHead(ctx, pool, deps.GitHub, deps.Events, nil, original, number, time.Now()); err != nil {
		t.Fatal(err)
	}
	read := func() workflowstore.TaskPullHead {
		t.Helper()
		got, err := workflowstore.ReadTaskPullHead(ctx, pool, original, number)
		if err != nil || got.Repository != original || got.State != "open" || got.Head != head || got.RepositoryID != repositoryID ||
			got.PullRequestID != pullID || got.EventAt == nil || !got.EventAt.Equal(updated) || !got.AttributionComplete || got.Issue != rig.Issue.Key {
			t.Fatalf("the original row did not take the renamed pull's updated facts: %+v, %v", got, err)
		}
		return got
	}
	if current := read(); current.InRepository != nil {
		t.Fatalf("the ordinary read should leave repository proof unread at the new update: %+v", current)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, launch()),
		http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if n := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); n != 0 {
		t.Fatalf("the refused confirmation stored %d launches", n)
	}

	runLegacyPullReconcile(t, rig)
	if current := read(); current.InRepository == nil || !*current.InRepository {
		t.Fatalf("the recovery sweep did not restore proof to the original row: %+v", current)
	}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the checker after the sweep",
		rig.Call(t, http.MethodPut, path, rig.Daemon, launch()), http.StatusOK))
	want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original, PullRequest: number,
		Revision: head, RepositoryID: repositoryID, PullID: pullID}
	if confirmed.Placement == nil || *confirmed.Placement != want {
		t.Fatalf("checker placement = %+v, want %+v", confirmed.Placement, want)
	}
	var saved report.Placement
	if err := pool.QueryRow(ctx, `select placement from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.Issue.Key, attempt).Scan(&saved); err != nil || saved != want {
		t.Fatalf("saved checker placement = %+v, want %+v: %v", saved, want, err)
	}
}

func TestCheckerLaunchConfirmsTheRenamedPlacementAtEachDaemonRequest(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		planned, next, sameHead, legacy bool
	}{
		{name: "default opening"},
		{name: "pull named by the plan", planned: true},
		{name: "next launch after replacement", next: true},
		{name: "next launch after same-head replacement", next: true, sameHead: true},
		{name: "next launch from an older planned placement", planned: true, next: true, sameHead: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			const head = apitest.TaskWorkflowHead
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(original)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), original)
			observe := startSignedPullIntake(t, rig)
			check := map[string]any{"id": "checker", "role": "tester"}
			if tc.planned {
				check["repository"], check["pull_request"] = original, number
			} else {
				apitest.SeedExec(t, rig.Database, "record the original opening pull", `update events set payload = jsonb_set(payload,
					'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
						'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
					rig.Issue.Key, original, number, repositoryID, pullID)
			}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			rig.SetPlan(t, check)
			team := uuid.NewString()
			attempt := rig.Take(t, "checker", team)
			makeBinding := func() report.Binding {
				return report.Binding{TeamRun: team, BindingID: uuid.NewString(),
					Repository: original, PullRequest: number, Revision: head}
			}
			path := "/runs/" + attempt + "/launches/"
			binding := makeBinding()
			ask := func(launch int, binding report.Binding, step string, status int) report.Confirmation {
				t.Helper()
				binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
				answer := apitest.WantStatus(t, step, rig.Call(t, http.MethodPut,
					fmt.Sprintf("%s%d%s", path, launch, apitest.DurableReportBind), rig.Daemon, binding), status)
				if status != http.StatusOK {
					return report.Confirmation{}
				}
				return apitest.DecodeBody[report.Confirmation](t, answer)
			}
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original,
				PullRequest: number, Revision: head, RepositoryID: repositoryID, PullID: pullID}
			requirePlacement := func(step string, got report.Confirmation) {
				t.Helper()
				if got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s placement = %+v, want %+v", step, got.Placement, want)
				}
			}
			if tc.next {
				binding.Session = rig.Worker(t, "session-original-checker").Token
				requirePlacement("original placement", ask(1, binding, "confirm under the original name before rename", http.StatusOK))
				if tc.legacy {
					apitest.SeedExec(t, rig.Database, "restore the saved placement from before plan-bound confirmations recorded IDs", `
						update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
						where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
					want.RepositoryID, want.PullID = 0, 0
					requirePlacement("older same-name replay", ask(1, binding, "replay the saved placement before its repository changes names", http.StatusOK))
					want.RepositoryID, want.PullID = repositoryID, pullID
				}
			}
			observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			replacementHead := strings.Repeat("e", 40)
			if tc.sameHead || !tc.next {
				replacementHead = head
			}
			observe(original, number, repositoryID+1, pullID+1, at.Add(2*time.Second), "opened", body,
				func(fields map[string]any) { fields["sha"] = replacementHead })
			launch := 1
			if tc.next {
				if tc.legacy {
					ask(1, binding, "refuse the unanchored placement after the name is replaced", http.StatusConflict)
				} else {
					requirePlacement("running process replay", ask(1, binding, "replay the active original confirmation after rename", http.StatusOK))
				}
				apitest.WantStatus(t, "retire the first worker", rig.Call(t, http.MethodDelete, path+"1", rig.Daemon, nil), http.StatusOK)
				launch = 2
				binding = makeBinding()
			}
			wrong := binding
			wrong.Repository = "acme/unrelated"
			ask(launch, wrong, "refuse an unrelated name", http.StatusConflict)
			if tc.planned {
				binding.Revision = ""
			}
			want.Repository = renamed
			first := ask(launch, binding, "confirm using the name in the plan", http.StatusOK)
			requirePlacement("initial confirmation", first)
			binding.Repository, binding.Revision = first.Placement.Repository, first.Placement.Revision
			requirePlacement("pre-start confirmation", ask(launch, binding, "reconfirm using the returned name", http.StatusOK))
			binding.Session = rig.Worker(t, "session-restored-checker").Token
			requirePlacement("worker attachment", ask(launch, binding, "attach the worker using its confirmed name", http.StatusOK))
			var saved report.Placement
			if err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = $3`, rig.Issue.Key, attempt, launch).Scan(&saved); err != nil || saved != want {
				t.Fatalf("saved placement = %+v, want %+v: %v", saved, want, err)
			}
			binding.Repository = saved.Repository
			requirePlacement("restarted daemon replay", ask(launch, binding, "replay using the saved name after restart", http.StatusOK))
		})
	}
}

func TestRenamedCheckerConfirmationTracksHeadRepositoryProof(t *testing.T) {
	for _, tc := range []struct {
		name       string
		changeHead func(map[string]any)
		deleted    bool
	}{
		{name: "head_repository_deleted", changeHead: func(head map[string]any) { head["repo"] = nil }, deleted: true},
		{name: "head_repository_omitted", changeHead: func(head map[string]any) { delete(head, "repo") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntake(t, rig)
			rig.ServeRepositoryRead(renamed)
			rig.Github.Answer(http.MethodGet, "/repos/"+renamed, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": renamed, "default_branch": "main"})
			})
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), renamed)
			rig.Github.RejectRequests(t)
			ctx, pool := t.Context(), rig.Database.Pool
			apitest.SeedExec(t, rig.Database, "record the opening pull under the current name", `update events set payload = jsonb_set(payload,
				'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
					'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
				rig.Issue.Key, renamed, number, repositoryID, pullID)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			checkSignedPullHead(t, rig, renamed, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			rig.SetPlan(t,
				map[string]any{"id": "checker", "role": "tester"},
				map[string]any{"id": "second-checker", "role": "tester"},
				map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"checker", "second-checker"}, "merges": true,
					"repository": renamed, "pull_request": number})
			team := uuid.NewString()
			first, second := rig.Take(t, "checker", team), rig.Take(t, "second-checker", team)
			makeBinding := func(attempt, session string) report.Binding {
				return report.Binding{TeamRun: team, Session: rig.Worker(t, session).Token, BindingID: uuid.NewString(),
					ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: renamed, PullRequest: number, Revision: apitest.TaskWorkflowHead}
			}
			saved := makeBinding(first, "session-confirmed-renamed-checker")
			pathOf := func(attempt string) string { return "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind }
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: renamed, PullRequest: number,
				Revision: apitest.TaskWorkflowHead, RepositoryID: repositoryID, PullID: pullID}
			confirm := func(step, attempt string, binding report.Binding) {
				t.Helper()
				response := apitest.WantStatus(t, step, rig.Call(t, http.MethodPut, pathOf(attempt), rig.Daemon, binding), http.StatusOK)
				got := apitest.DecodeBody[report.Confirmation](t, response)
				if got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s: placement = %+v, want %+v", step, got.Placement, want)
				}
			}
			confirm("confirm the first checker on the renamed pull", first, saved)
			observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "edited", body, tc.changeHead)
			current, err := workflowstore.ReadTaskPullHead(ctx, pool, renamed, number)
			if err != nil || current.RepositoryID != repositoryID || current.PullRequestID != pullID ||
				current.Head != want.Revision || current.State != "open" || current.EventAt == nil || !current.EventAt.Equal(at.Add(2*time.Second)) ||
				tc.deleted && (current.InRepository == nil || *current.InRepository) || !tc.deleted && current.InRepository != nil {
				t.Fatalf("current proof at %s after %s = %+v, want the same open pull and head with its updated proof: %v", renamed, tc.name, current, err)
			}
			fresh := makeBinding(second, "session-new-renamed-checker")
			response := rig.Call(t, http.MethodPut, pathOf(second), rig.Daemon, fresh)
			if tc.deleted {
				apitest.WantStatus(t, "refuse a first confirmation with a deleted head repository", response, http.StatusConflict)
			} else {
				apitest.RequireRefused(t, response, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			}
			apitest.WantStatus(t, "refuse an exact replay without current own-repository proof",
				rig.Call(t, http.MethodPut, pathOf(first), rig.Daemon, saved), http.StatusConflict)
			var launches int
			if err := pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1`, rig.Issue.Key).
				Scan(&launches); err != nil || launches != 1 {
				t.Fatalf("stored launches = %d, want only the confirmed checker: %v", launches, err)
			}
			var storedBinding, storedSession string
			var storedPlacement report.Placement
			if err := pool.QueryRow(ctx, `select binding_id::text, session, placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, first).
				Scan(&storedBinding, &storedSession, &storedPlacement); err != nil ||
				storedBinding != saved.BindingID || storedSession != saved.Session || storedPlacement != want {
				t.Fatalf("stored binding, session, placement = %q, %q, %+v, want %q, %q, %+v: %v",
					storedBinding, storedSession, storedPlacement, saved.BindingID, saved.Session, want, err)
			}
			observe(renamed, number, repositoryID, pullID, at.Add(3*time.Second), "edited", body)
			confirm("replay the saved binding once current proof returns", first, saved)
			confirm("confirm the new checker once current proof returns", second, fresh)
		})
	}
}
