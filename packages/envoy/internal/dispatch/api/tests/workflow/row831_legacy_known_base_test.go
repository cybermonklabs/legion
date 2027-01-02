//go:build testhooks

package workflow_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOrdinaryReconcileRecoversLegacyKnownBaseRepositoryProof(t *testing.T) {
	for _, name := range []string{"original", "checked_open", "later_provider_update", "renamed", "not_found",
		"deleted_head_repository", "fork_head_repository", "replacement_answer", "replacement_arrives_during_read"} {
		t.Run(name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx := t.Context()
			const repo, number, revision = "acme/widgets", 831, apitest.TaskWorkflowHead
			merge := strings.Repeat("e", 40)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			apitest.SeedExec(t, rig.Database, "retain the opening from before immutable IDs were imported", `
				update events set payload = jsonb_set(payload, '{opening_github_reference}',
					jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request'))
				where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repo, number)
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			at := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
			openedAt := at.Add(-time.Minute)
			checkedAt := at.Add(time.Second)
			head := delivery.PullRequestHead{
				Repo: repo, Number: number, HeadSHA: revision, HeadRef: "opening-check", BaseRef: "main",
				State: "open", EventAt: &openedAt, CheckedAt: &openedAt, PullRepositoryID: repositoryID, PullRequestID: pullID,
				IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				VerifiedHeadRepository: repo, URL: "https://github.com/acme/widgets/pull/831",
			}
			if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
				t.Fatal(err)
			}
			apitest.WantStatus(t, "bind the original pull with an authenticated default Plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1,
				"tasks": []map[string]any{
					{"id": "test", "role": "tester"},
					{"id": "acceptance", "role": "acceptance", "needs": []string{"test"}, "repository": repo, "pull_request": number, "merges": true},
				},
			}), http.StatusOK)
			head.State, head.EventAt, head.CheckedAt, head.MergedAt = "merged", &at, &checkedAt, &at
			if name == "checked_open" {
				head.State, head.MergedAt, merge = "open", nil, ""
			}
			head.MergeCommitSHA, head.AttributionSource = merge, "task_binding"
			if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{number + 20, number + 21} {
				other := head
				other.Number = n
				other.PullRepositoryID, other.PullRequestID = apitest.TestPullIDs(repo, n)
				other.URL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)
				if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, other); err != nil {
					t.Fatal(err)
				}
			}
			apitest.SeedExec(t, rig.Database, "keep a separate bound pull that already has exact proof", `
				insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
				select repo, number, issue_key, 'proved', pull_repository_id, pull_request_id
				from pull_request_heads where repo = $1 and number = $2`, repo, number+21)
			if name == "checked_open" {
				apitest.SeedExec(t, rig.Database, "retain the inputs and base of all three checked open pulls", `
					update pull_request_heads set read_inputs_digest = 'retained-inputs',
						base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number in ($2, $3, $4)`, repo, number, number+20, number+21)
			}
			read := func() workflowstore.TaskPullHead {
				t.Helper()
				current, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
				if err != nil {
					t.Fatal(err)
				}
				return current
			}
			if current := read(); current.InRepository == nil || !*current.InRepository || current.State != head.State ||
				current.RepositoryID != repositoryID || current.PullRequestID != pullID {
				t.Fatalf("fixture premise: the known-base original is proved before the column change: %+v", current)
			}
			apitest.SeedExec(t, rig.Database, "simulate the nullable provenance columns on the original and unrelated pulls", `
				update pull_request_heads set verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
				where repo = $1 and number in ($2, $3)`, repo, number, number+20)
			var retained bool
			if err := rig.Database.Pool.QueryRow(ctx, `select h.base_ref = 'main' and h.checked_at = $3
				and h.attribution_rule = $4 and h.attribution_complete and h.issue_key = $5
				and h.read_via is null and h.verified_head_repository = h.repo and h.task_base_refresh_after is null
				and h.pull_repository_id = b.original_repository_id and h.pull_request_id = b.original_pull_request_id
				from pull_request_heads h join workflow_task_pull_requests b using (repo, number)
				where h.repo = $1 and h.number = $2 and b.issue_key = h.issue_key`, repo, number, checkedAt, delivery.AttributionRuleVersion,
				rig.Issue.Key).Scan(&retained); err != nil || !retained || read().InRepository != nil {
				t.Fatalf("fixture premise: only repository provenance is missing on checked, bound A: retained=%t err=%v", retained, err)
			}

			pullPath := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
			var reads, redirects, unrelated atomic.Int64
			for _, n := range []int{number + 20, number + 21} {
				rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), func(w http.ResponseWriter, _ *http.Request) {
					unrelated.Add(1)
					w.WriteHeader(http.StatusNotFound)
				})
			}
			payload := apitest.AfterMergePull(rig.Issue.Key, number, revision, head.HeadRef, "main", merge, at.Format(time.RFC3339Nano))
			payload["updated_at"] = at.Format(time.RFC3339Nano)
			switch name {
			case "checked_open":
				payload["state"], payload["merged"] = "open", false
				payload["additions"], payload["deletions"], payload["changed_files"] = 13, 2, 7
				delete(payload, "merged_at")
				delete(payload, "merge_commit_sha")
			case "later_provider_update":
				payload["updated_at"] = at.Add(time.Minute).Format(time.RFC3339Nano)
			case "renamed":
				const renamed = "acme/renamed-widgets"
				repository := map[string]any{"id": repositoryID, "full_name": renamed}
				payload["base"].(map[string]any)["repo"] = repository
				payload["head"].(map[string]any)["repo"] = repository
				renamedPath := fmt.Sprintf("/repos/%s/pulls/%d", renamed, number)
				rig.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, request *http.Request) {
					redirects.Add(1)
					http.Redirect(w, request, githubtest.URL(request, renamedPath), http.StatusMovedPermanently)
				})
				pullPath = renamedPath
			case "replacement_answer":
				payload["id"] = pullID + 1
			case "deleted_head_repository":
				payload["head"].(map[string]any)["repo"] = nil
			case "fork_head_repository":
				payload["head"].(map[string]any)["repo"] = map[string]any{"id": repositoryID + 1, "full_name": "fork/widgets"}
			}
			rig.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, request *http.Request) {
				count := reads.Add(1)
				if name == "renamed" && request.Header.Get("Authorization") != "Bearer ghs_tour" {
					t.Error("the renamed route did not receive the original installation token")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if name == "not_found" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if count == 1 && name == "replacement_arrives_during_read" {
					replacement := head
					replacement.PullRepositoryID, replacement.PullRequestID = repositoryID+1, pullID+1
					replacement.FromEvent = true
					if err := delivery.UpsertPullRequestHead(request.Context(), rig.Database.Pool, nil, replacement); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				core.WriteJSON(w, http.StatusOK, payload)
			})
			team := uuid.NewString()
			attempt := rig.Take(t, "test", team)
			worker := rig.Worker(t, "session-known-base-tester")
			launchPath := "/runs/" + attempt + "/launches/1"
			binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(), Revision: revision,
				ReadinessRevision: rig.LaunchRevision(t, attempt)}
			checkRefusal := func(boundary string, wantReads int64) {
				t.Helper()
				response := rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding)
				if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "RUN_REPORT_CONFLICT") ||
					apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt) != 0 ||
					reads.Load() != wantReads {
					t.Fatalf("%s: status=%d reads=%d body=%s", boundary, response.Code, reads.Load(), response.Body)
				}
			}
			checkRefusal("launch before ordinary reconciliation", 0)

			runLegacyPullReconcile(t, rig)
			if reads.Load() != 1 || unrelated.Load() != 0 {
				t.Fatalf("ordinary known-base reconciliation read A %d times and unrelated heads %d times, want 1 and 0", reads.Load(), unrelated.Load())
			}
			if name == "renamed" && redirects.Load() != 1 {
				t.Fatalf("the original path redirected %d times, want one", redirects.Load())
			}
			current := read()
			if name == "checked_open" {
				var sized bool
				if err := rig.Database.Pool.QueryRow(ctx, `select coalesce(file_counts = array[13,2,7]::bigint[]
					and file_counts_head_sha = $3 and file_counts_base_ref = 'main', false)
					from pull_request_heads where repo = $1 and number = $2`, repo, number, revision).Scan(&sized); err != nil || !sized {
					t.Fatalf("the ordinary proof read did not retain size for its open head and base: %t, %v", sized, err)
				}
			}
			if due, err := stalePullRequestHeads(ctx, rig.Database.Pool, 50); err != nil || len(due) != 0 {
				t.Fatalf("a settled, definitively refused, or unrelated known-base pull is still due: %v, %v", due, err)
			}
			if name == "replacement_answer" {
				terminal := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and task_repository_refresh_after = 'infinity'::timestamptz`, repo, number)
				if terminal != 1 {
					t.Fatalf("replacement response left no terminal refusal for %s#%d", repo, number)
				}
			}
			switch name {
			case "not_found", "replacement_answer":
				if current.InRepository != nil || current.RepositoryID != repositoryID || current.PullRequestID != pullID {
					t.Fatalf("the unavailable or replaced observation changed or proved A: %+v", current)
				}
				checkRefusal("launch after a refused or replacement response", 1)
				return
			case "deleted_head_repository", "fork_head_repository":
				if current.InRepository == nil || *current.InRepository ||
					current.RepositoryID != repositoryID || current.PullRequestID != pullID {
					t.Fatalf("an explicit negative must disprove where the original head is: %+v", current)
				}
				if n := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = $2 and task_repository_refresh_after is null`, repo, number); n != 1 {
					t.Fatal("decided repository proof still has a recheck scheduled")
				}
				checkRefusal("launch after an explicit negative", 1)
				return
			case "replacement_arrives_during_read":
				if current.InRepository == nil || !*current.InRepository || current.RepositoryID != repositoryID+1 || current.PullRequestID != pullID+1 {
					t.Fatalf("a delayed A response changed B's independent stored observation: %+v", current)
				}
				checkRefusal("launch with a freshly proved replacement B", 1)
				return
			}
			if current.InRepository == nil || !*current.InRepository || current.RepositoryID != repositoryID || current.PullRequestID != pullID {
				t.Fatalf("the authoritative response did not recover the original: %+v", current)
			}
			if err := rig.Database.Pool.QueryRow(ctx, `select base_ref = 'main' and merge_commit_sha = $3
				and checked_at = $4 and task_base_refresh_after is null from pull_request_heads where repo = $1 and number = $2`,
				repo, number, merge, checkedAt).Scan(&retained); err != nil || !retained {
				t.Fatalf("repository proof recovery changed the stored merge or scheduled a base read: retained=%t err=%v", retained, err)
			}
			binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
			p := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the already-bound original after its exact observation",
				rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding), http.StatusOK)).Placement
			if p == nil || p.Repository != repo || p.PullRequest != number || p.Revision != revision || p.RepositoryID != repositoryID || p.PullID != pullID || reads.Load() != 1 {
				t.Fatalf("original was not launched at its exact observation: %+v, reads=%d", p, reads.Load())
			}
		})
	}
}

func runLegacyPullReconcile(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	ctx := t.Context()
	deps := api.ServerDepsForTest(rig.Served)
	const interval = 24 * time.Hour
	reconcile := delivery.NewReconcile(rig.Database.Pool, deps.GitHub, deps.Events, deps.Attributor).TickEvery(interval).FirstPassAtStart()
	leases := storetest.RawLeases(t, rig.Database.Pool)
	readCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	defer func() {
		stop()
		testwait.Receive(t, "the ordinary delivery reconciler to stop", stopped)
	}()
	go func() {
		reconcile.Run(readCtx, leases)
		close(stopped)
	}()
	testwait.Eventually(t, "the ordinary delivery reconcile pass", func() bool {
		served, err := duty.PeriodServed(ctx, rig.Database.Pool, "delivery-reconcile", time.Now(), duty.LeasePeriod(interval))
		if err != nil {
			t.Fatal(err)
		}
		return served
	})
}

func TestLegacyKnownBaseRechecksRestoredOriginalAfterNotFound(t *testing.T) {
	for _, failure := range []string{"pull not found", "installation not found", "head repository omitted", "older original observation"} {
		t.Run(failure, func(t *testing.T) {
			checkLegacyKnownBaseRestoration(t, failure)
		})
	}
}

func checkLegacyKnownBaseRestoration(t *testing.T, failure string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	ctx := t.Context()
	const repo, number, revision = "acme/widgets", 831, apitest.TaskWorkflowHead
	repoID, pullID := apitest.TestPullIDs(repo, number)
	merge := strings.Repeat("e", 40)
	at := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Truncate(time.Second).Add(-time.Minute)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-known-base-recovery")
	binding := rig.Confirm(t, attempt, team, worker)
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: revision, HeadRef: "legion/work", BaseRef: "main",
		State: "merged", EventAt: &at, CheckedAt: &at, MergedAt: &at, MergeCommitSHA: merge,
		PullRepositoryID: repoID, PullRequestID: pullID, VerifiedHeadRepository: repo,
		IssueKey: &rig.Issue.Key, AttributionSource: "task_binding", AttributionComplete: true,
	}
	if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, rig.Database, "keep the original binding and model provenance written by the older server", `
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		values ($1, $2, $3, 'work', $4, $5)`, repo, number, rig.Issue.Key, repoID, pullID)
	apitest.SeedExec(t, rig.Database, "store the legacy observation without provider IDs or repository proof", `
		update pull_request_heads set pull_repository_id = null, pull_request_id = null,
			verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
		where repo = $1 and number = $2`, repo, number)
	apitest.SeedExec(t, rig.Database, "restore the name-only saved placement from before the identity change", `
		update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
	readHead := func() workflowstore.TaskPullHead {
		t.Helper()
		h, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
		if err != nil || h.RepositoryID != repoID || h.PullRequestID != pullID || h.Head != revision || h.State != "merged" {
			t.Fatalf("exact original observation = %+v, err=%v", h, err)
		}
		var gotBase, gotMerge string
		if err := rig.Database.Pool.QueryRow(ctx, `select base_ref, merge_commit_sha from pull_request_heads where repo = $1 and number = $2`,
			repo, number).Scan(&gotBase, &gotMerge); err != nil || gotBase != head.BaseRef || gotMerge != merge {
			t.Fatalf("original base=%q and merge=%q, want %q and %q: %v", gotBase, gotMerge, head.BaseRef, merge, err)
		}
		return h
	}
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	var stage atomic.Int32
	var reads [3]atomic.Int64
	var installations [3]atomic.Int64
	var restored atomic.Bool
	payload := apitest.AfterMergePull(rig.Issue.Key, number, revision, head.HeadRef, head.BaseRef, merge, at.Format(time.RFC3339Nano))
	payload["updated_at"] = at.Format(time.RFC3339Nano)
	older := apitest.AfterMergePull(rig.Issue.Key, number, revision, head.HeadRef, head.BaseRef, merge, at.Format(time.RFC3339Nano))
	older["updated_at"] = at.Add(-time.Second).Format(time.RFC3339Nano)
	missingRepo := apitest.AfterMergePull(rig.Issue.Key, number, revision, head.HeadRef, head.BaseRef, merge, at.Format(time.RFC3339Nano))
	missingRepo["updated_at"] = at.Format(time.RFC3339Nano)
	delete(missingRepo["head"].(map[string]any), "repo")
	rig.Github.Mu.Lock()
	backgroundGitHub := &apitest.TourGitHub{Answers: maps.Clone(rig.Github.Answers)}
	rig.Github.Mu.Unlock()
	rig.Github.RejectRequests(t)
	backgroundGitHub.Answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		installations[stage.Load()].Add(1)
		if !restored.Load() && failure == "installation not found" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TourInstallation, "app_slug": "dispatch-tour",
			"permissions": map[string]string{"pull_requests": "read"}})
	})
	provider := githubtest.Server(t, githubtest.Spec{Handle: backgroundGitHub.Serve})
	backgroundGitHub.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
		reads[stage.Load()].Add(1)
		if !restored.Load() {
			switch failure {
			case "pull not found":
				w.WriteHeader(http.StatusNotFound)
			case "older original observation":
				core.WriteJSON(w, http.StatusOK, older)
			case "head repository omitted":
				core.WriteJSON(w, http.StatusOK, missingRepo)
			default:
				t.Error("a refused installation must prevent the pull read")
				w.WriteHeader(http.StatusInternalServerError)
			}
			return
		}
		core.WriteJSON(w, http.StatusOK, payload)
	})
	key := uuid.NewString()
	runBackground := func(interval time.Duration) {
		t.Helper()
		client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.tour", PEM: apitest.FixtureAppPEM(t)}, provider)
		if err != nil {
			t.Fatal(err)
		}
		runKnownBaseReconcilePassOn(t, rig, interval, client)
	}
	body := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "Completed the original pull", Commit: revision, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
	}}
	submit := func() *httptest.ResponseRecorder {
		return rig.Serve(rig.ReportRequest(t, attempt, worker, body, key))
	}
	countReceipts := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
	}
	pending := submit()
	apitest.RequireRefused(t, pending, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if count := countReceipts(); count != 0 || reads[0].Load() != 0 {
		t.Fatalf("pending report receipts=%d provider reads=%d, want both zero", count, reads[0].Load())
	}
	t.Logf("pending report: HTTP %d; receipts=0; foreground reads=%d", pending.Code, reads[0].Load())

	apitest.SeedExec(t, rig.Database, "advance to a recorded original pair still missing repository proof", `
		update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
		where repo = $1 and number = $2`, repo, number, repoID, pullID)
	if h := readHead(); h.InRepository != nil {
		t.Fatalf("legacy observation unexpectedly proves its repository: %+v", h)
	}

	if err := delivery.RecordReconcileProgress(ctx, rig.Database.Pool, "repository-identities", "~", time.Now()); err != nil {
		t.Fatalf("leave the first pass no repository name to ask GitHub for: %v", err)
	}
	stage.Store(1)
	const interval = 200 * time.Millisecond
	runBackground(interval)
	var marker string
	var due *time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `
		select coalesce(task_repository_refresh_after::text, 'null'),
			case when isfinite(task_repository_refresh_after) then task_repository_refresh_after end
		from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&marker, &due); err != nil {
		t.Fatal(err)
	}
	wantReads := int64(1)
	if failure == "installation not found" {
		wantReads = 0
	}
	if h := readHead(); installations[1].Load() != 1 || reads[1].Load() != wantReads || h.InRepository != nil {
		t.Fatalf("first pass installations=%d pull reads=%d proof=%v, want one installation, %d pull reads and no proof",
			installations[1].Load(), reads[1].Load(), h.InRepository, wantReads)
	}
	t.Logf("background %s: original IDs=%d/%d head=%s base=%s merge=%s recheck=%s",
		failure, repoID, pullID, revision, head.BaseRef, merge, marker)

	accepted := submit()
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the same key with the recorded pair before recovery", accepted, http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.Facts.SameAs(body.Facts) {
		t.Fatalf("report with the recorded original pair = %+v, want one accepted receipt", receipt)
	}
	if count := countReceipts(); count != 1 || reads[1].Load() != wantReads {
		t.Fatalf("accepted report receipts=%d pull reads=%d, want one receipt and %d background reads", count, reads[1].Load(), wantReads)
	}
	if h := readHead(); h.InRepository != nil {
		t.Fatalf("the report replaced the missing repository proof: %+v", h)
	}
	t.Logf("same-key acceptance before recovery: HTTP %d; receipts=1; foreground pull reads=0", accepted.Code)

	if due == nil {
		t.Errorf("%s scheduled recheck %s, want a finite time", failure, marker)
	} else if due.After(time.Now().Add(5 * time.Second)) {
		t.Errorf("recheck %s exceeds the fixture's five-second bound", due)
	} else {
		testwait.Eventually(t, "the finite repository recheck time to come due", func() bool { return !time.Now().Before(*due) })
	}

	restored.Store(true)
	stage.Store(2)
	runBackground(time.Hour)
	if h := readHead(); installations[2].Load() != 1 || reads[2].Load() != 1 || h.InRepository == nil || !*h.InRepository {
		t.Errorf("restarted pass installations=%d pull reads=%d proof=%v, want one installation, one pull read and exact proof",
			installations[2].Load(), reads[2].Load(), h.InRepository != nil && *h.InRepository)
	}
	background := reads[2].Load()
	recovery := apitest.WantStatus(t, "replay the original accepted report after proof recovery", submit(), http.StatusOK)
	replayed := apitest.DecodeBody[report.Receipt](t, recovery)
	acceptedKey := apitest.CountRows(t, rig.Database, `
		select count(*) from workflow_run_report_acceptances a join workflow_run_reports r on r.id = a.receipt_id
		where a.receipt_id = $1 and a.request_key = $2 and r.pull_repository_id = $3 and r.pull_request_id = $4`,
		receipt.ID, key, repoID, pullID)
	if !apitest.Replayed(recovery) || receipt.ID != replayed.ID || !replayed.Facts.SameAs(body.Facts) ||
		countReceipts() != 1 || acceptedKey != 1 || reads[2].Load() != background {
		t.Fatalf("same-key receipt=%s replay=%s saved=%d exact acceptance=%d foreground reads=%d",
			receipt.ID, replayed.ID, countReceipts(), acceptedKey, reads[2].Load()-background)
	}
}

func runKnownBaseReconcilePass(t *testing.T, rig testserver.TaskWorkflowRig, interval time.Duration) {
	t.Helper()
	runKnownBaseReconcilePassOn(t, rig, interval, api.ServerDepsForTest(rig.Served).GitHub)
}

func runKnownBaseReconcilePassOn(t *testing.T, rig testserver.TaskWorkflowRig, interval time.Duration, client *githubapp.Client) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	deps := api.ServerDepsForTest(rig.Served)
	reconcile := delivery.NewReconcile(rig.Database.Pool, client, deps.Events, deps.Attributor).TickEvery(interval).FirstPassAtStart()
	leases := storetest.RawLeases(t, rig.Database.Pool)
	stopped := make(chan struct{})
	defer func() {
		stop()
		testwait.Receive(t, "the ordinary delivery reconciler to stop", stopped)
	}()
	go func() {
		reconcile.Run(ctx, leases)
		close(stopped)
	}()
	passKey := duty.PassKey("delivery-reconcile", duty.LeasePeriod(interval))
	testwait.Eventually(t, "the new reconciler's pass to be recorded", func() bool {
		return apitest.CountRows(t, rig.Database, `select count(*) from duty_passes where lease = $1`, passKey) == 1
	})
}
