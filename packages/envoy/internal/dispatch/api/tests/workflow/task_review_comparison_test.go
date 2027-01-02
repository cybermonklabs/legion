//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAssignedReviewComparisonIsBoundToItsOriginalLaunch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"exact", "wrong_identity", "wrong_pull_identity", "wrong_head", "provider_base_advanced",
		"both_replace_original_pull", "legacy_assignment_without_original_ids", "pull_head_write_lock", "observation_advanced",
		"legacy_assignment_provider_replaced_pull", "legacy_assignment_observation_replaced_pull",
		"no_worker", "unavailable_contents", "older_worker", "slow_worker", "exact_prior", "prior_receipt_advanced", "prior_from_other_pull"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskWorkflowRig(t)
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo, number, repositoryID = mergewindowtest.Repo, 73, mergewindowtest.RepositoryID
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
			})
			f.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, repo)
			})
			f.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
				var requested struct {
					IDs []int64 `json:"repository_ids"`
				}
				if err := json.NewDecoder(r.Body).Decode(&requested); err != nil && err != io.EOF {
					t.Errorf("decode installation request: %v", err)
					http.Error(w, "invalid fixture request", http.StatusBadRequest)
					return
				}
				expires := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
				if len(requested.IDs) == 0 {
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":"ghs_review_installation","expires_at":%q}`, expires)
					return
				}
				if scenario == "unavailable_contents" {
					http.NotFound(w, r)
					return
				}
				if len(requested.IDs) != 1 || requested.IDs[0] != repositoryID {
					t.Errorf("scoped contents mint named %v, want only %d", requested.IDs, repositoryID)
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_review_contents","expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`, expires, repositoryID, repo)
			})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			work := h.Origin.Clone(t)
			mergeBase := h.Origin.SHA("main")
			base := h.Origin.Commit(t, work, mergeBase, "Target moves", map[string]string{"target.txt": "target\n"})
			previousHead := h.Origin.Commit(t, work, mergeBase, "Earlier head", map[string]string{"review.txt": "earlier\n"})
			head := h.Origin.Commit(t, work, previousHead, "Pull to review", map[string]string{"review.txt": "review\n"})
			moved := h.Origin.Commit(t, work, base, "A newer base", map[string]string{"later.txt": "later\n"})
			unassigned := h.Origin.Commit(t, work, mergeBase, "Issue's own pull", map[string]string{"own.txt": "own\n"})
			h.Open(number+1, f.Issue.Key, unassigned, "issue-own-pull", "main")
			apitest.VerifyFixturePullRepository(t, f.Database, repo, number+1)
			h.Open(number, f.Issue.Key, head, "review-evidence", "main")
			apitest.VerifyFixturePullRepository(t, f.Database, repo, number)
			recordBase := func(base string) {
				t.Helper()
				h.Exec(`update pull_request_heads set base_sha=$3, base_sha_head=head_sha, base_sha_ref=base_ref, base_sha_event_at=event_at
					where repo=$1 and number=$2`, repo, number, base)
			}
			recordBase(base)
			f.SetPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": number})
			team := uuid.NewString()
			attempt := f.Take(t, "review", team)
			readiness := f.LaunchRevision(t, attempt)
			const previousBody = `{"finding":"Handle shutdown while the file is open."}`
			var previousRun string
			previousReceipt, replacementReceipt := uuid.NewString(), uuid.NewString()
			switch scenario {
			case "exact_prior", "prior_receipt_advanced", "prior_from_other_pull":
				previousRun = uuid.NewString()
				previousPull := number
				if scenario == "prior_from_other_pull" {
					previousPull = number + 1
				}
				h.Exec(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
					select issue_key, $3::uuid, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at - interval '1 second'
					from workflow_task_attempts where issue_key=$1 and id=$2`, f.Issue.Key, attempt, previousRun)
				h.Exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, retired, placement)
					values ($1, $2::uuid, 1, $2::text, 'task', 0, 1, 'previous-reviewer', gen_random_uuid(), true, $3)`,
					f.Issue.Key, previousRun, report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: repo, PullRequest: previousPull, Revision: previousHead})
				handoff := uuid.NewString()
				h.Exec(`insert into handoffs (id, issue_key, phase, version, body, author)
					values ($1, $2, 'review', 1, $3, '{"kind":"session","id":"previous-reviewer"}')`, handoff, f.Issue.Key, previousBody)
				h.Exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id)
					values ($1, $2, $3, 1, 'Change the earlier review input.', 'fail', $4, '{}', $5)`,
					previousReceipt, f.Issue.Key, previousRun, previousHead, handoff)
				h.Exec(`update workflow_task_attempts set previous_attempt=$3 where issue_key=$1 and id=$2`, f.Issue.Key, attempt, previousRun)
			}

			var githubReads atomic.Int64
			f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, r *http.Request) {
				githubReads.Add(1)
				tx, err := f.Database.Pool.Begin(r.Context())
				if err != nil {
					t.Errorf("probe review launch lock: %v", err)
					http.Error(w, "lock proof unavailable", http.StatusServiceUnavailable)
					return
				}
				locked, err := store.TryLockOwners(r.Context(), tx, store.IssueOwner(f.Issue.Key))
				rollback := tx.Rollback(r.Context())
				if err != nil || rollback != nil || len(locked) != 1 {
					t.Errorf("provider read held the issue lock: locks=%v err=%v rollback=%v", locked, err, rollback)
					http.Error(w, "held issue lock", http.StatusServiceUnavailable)
					return
				}
				id, pullID, providerHead, providerBase := repositoryID, mergewindowtest.PullRequestID(number), head, base
				switch scenario {
				case "wrong_identity":
					id++
				case "wrong_pull_identity", "both_replace_original_pull", "legacy_assignment_provider_replaced_pull":
					pullID++
				case "wrong_head":
					providerHead = moved
				case "provider_base_advanced":
					providerBase = moved
				}
				fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"sha":%q,"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
					pullID, number, providerBase, repositoryID, repo, providerHead, id, repo)
			})
			worker := conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 1)
			var comparisons atomic.Int64
			releaseSlow := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch scenario {
				case "older_worker":
					comparisons.Add(1)
					http.NotFound(w, r)
					return
				case "slow_worker":
					comparisons.Add(1)
					select {
					case <-releaseSlow:
					case <-time.After(12 * time.Second):
					}
					http.Error(w, "the slow fixture did not return a comparison", http.StatusServiceUnavailable)
					return
				case "prior_receipt_advanced":
					tag, err := f.Database.Pool.Exec(r.Context(), `update workflow_run_reports set id=$3 where issue_key=$1 and id=$2`,
						f.Issue.Key, previousReceipt, replacementReceipt)
					if err != nil || tag.RowsAffected() != 1 {
						t.Errorf("replace original report during the comparison: rows=%d err=%v", tag.RowsAffected(), err)
						http.Error(w, "could not replace original report", http.StatusInternalServerError)
						return
					}
				}
				read := comparisons.Add(1)
				if read == 1 && scenario == "legacy_assignment_observation_replaced_pull" {
					tag, err := f.Database.Pool.Exec(r.Context(), `update pull_request_heads set pull_request_id=$3,
						issue_key=null, attribution_complete=false where repo=$1 and number=$2`,
						repo, number, mergewindowtest.PullRequestID(number)+1)
					if err != nil || tag.RowsAffected() != 1 {
						t.Errorf("replace the observed pull during the comparison: rows=%d err=%v", tag.RowsAffected(), err)
						http.Error(w, "could not replace observed pull", http.StatusServiceUnavailable)
						return
					}
				}
				if read == 1 && scenario == "observation_advanced" {
					if _, err := f.Database.Pool.Exec(r.Context(), `update pull_request_heads set base_sha=$3, base_sha_head=head_sha,
						base_sha_ref=base_ref, base_sha_event_at=event_at where repo=$1 and number=$2`, repo, number, moved); err != nil {
						t.Errorf("advance marked base while the comparison is outside the transaction: %v", err)
						http.Error(w, "could not advance review fixture", http.StatusInternalServerError)
						return
					}
				}
				worker.ServeHTTP(w, r)
			}))
			defer func() {
				close(releaseSlow)
				server.Close()
			}()
			if scenario != "no_worker" {
				api.ServerDepsForTest(f.Served).ConflictWorker = conflicts.NewClient(server.URL, server.Client())
			}

			path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
			input := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: readiness,
				Repository: repo, Revision: head, PullRequest: number}
			apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			if githubReads.Load() != 0 || comparisons.Load() != 0 {
				t.Fatal("a launch without signed proof queried the provider or the comparison worker")
			}
			observe := signedPullConsumer(t, f, false, base)
			openedAt := time.Now().UTC().Truncate(time.Second).Add(time.Second)
			observe(repo, number, repositoryID, mergewindowtest.PullRequestID(number), openedAt,
				"opened", "Dispatch: "+f.Issue.Key, func(fields map[string]any) {
					fields["sha"], fields["ref"] = head, "review-evidence"
				})
			input.ReadinessRevision = f.LaunchRevision(t, attempt)
			apitest.WantStatus(t, "a person cannot ask for the launch comparison", f.Call(t, http.MethodPut, path, testserver.TourPerson("alice"), input), http.StatusForbidden)
			wrong := input
			wrong.PullRequest, wrong.Revision = number+1, unassigned
			apitest.WantStatus(t, "an exact request cannot substitute the issue's own pull", f.Call(t, http.MethodPut, path, f.Daemon, wrong), http.StatusConflict)
			wrong = input
			wrong.Revision = moved
			apitest.WantStatus(t, "an exact request cannot substitute another revision of the assigned pull", f.Call(t, http.MethodPut, path, f.Daemon, wrong), http.StatusConflict)
			if githubReads.Load() != 0 || comparisons.Load() != 0 {
				t.Fatal("a refused launch read the source or invoked the comparison worker")
			}
			if scenario == "both_replace_original_pull" {
				h.Exec(`update pull_request_heads set pull_request_id=$3, issue_key=null, attribution_complete=false
					where repo=$1 and number=$2`, repo, number, mergewindowtest.PullRequestID(number)+1)
				apitest.WantStatus(t, "refuse the launch after the recorded original is replaced",
					f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusConflict)
				if launches := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches
					where issue_key = $1 and run_id = $2`, f.Issue.Key, attempt); launches != 0 || githubReads.Load() != 0 || comparisons.Load() != 0 {
					t.Fatalf("replacement refusal stored %d launches, read GitHub %d times and invoked the comparison worker %d times",
						launches, githubReads.Load(), comparisons.Load())
				}
				return
			}
			switch scenario {
			case "legacy_assignment_without_original_ids", "legacy_assignment_provider_replaced_pull", "legacy_assignment_observation_replaced_pull":
				h.Exec(`update workflow_task_pull_requests set original_repository_id=null, original_pull_request_id=null
					where repo=$1 and number=$2 and issue_key=$3`, repo, number, f.Issue.Key)
			}
			if scenario == "pull_head_write_lock" {
				ctx := t.Context()
				writer, err := f.Database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(ctx)
				if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock(`+store.PullRequestHeadLockKey+`)
					from (values ($2::bigint)) pr(number)`, repo, number); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(ctx, `update pull_request_heads set head_sha=$3
					where repo=$1 and number=$2`, repo, number, moved); err != nil {
					t.Fatal(err)
				}
				apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, input),
					http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				var launches int
				if err := f.Database.Pool.QueryRow(ctx, `select count(*) from workflow_run_launches
					where issue_key=$1 and run_id=$2`, f.Issue.Key, attempt).Scan(&launches); err != nil || launches != 0 || githubReads.Load() != 1 {
					t.Fatalf("locked reviewer launch: rows=%d, provider reads=%d, error=%v", launches, githubReads.Load(), err)
				}
				if err := writer.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				observe(repo, number, repositoryID, mergewindowtest.PullRequestID(number), openedAt.Add(time.Second),
					"synchronize", "Dispatch: "+f.Issue.Key, func(fields map[string]any) {
						fields["sha"], fields["ref"] = moved, "review-evidence"
					})
				input.ReadinessRevision = f.LaunchRevision(t, attempt)
				apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches
					where issue_key = $1 and run_id = $2`, f.Issue.Key, attempt); got != 0 {
					t.Fatalf("the signed head change left %d launches for the stale request, want zero", got)
				}
				return
			}
			if scenario == "legacy_assignment_observation_replaced_pull" {
				apitest.WantStatus(t, "refuse proof after the observed pull ID changes at the same head",
					f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusConflict)
				var launches int
				if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches
					where issue_key=$1 and run_id=$2`, f.Issue.Key, attempt).Scan(&launches); err != nil ||
					launches != 0 || comparisons.Load() != 1 || githubReads.Load() != 1 {
					t.Fatalf("legacy replacement: rows=%d, comparison reads=%d, provider reads=%d, error=%v",
						launches, comparisons.Load(), githubReads.Load(), err)
				}
				return
			}
			confirm := func() (*httptest.ResponseRecorder, report.Confirmation) {
				t.Helper()
				res := apitest.WantStatus(t, "confirm the same assigned review", f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusOK)
				confirmed := apitest.DecodeBody[report.Confirmation](t, res)
				if confirmed.ReportWriteRoute != report.DurableWriteRoute {
					t.Fatalf("confirmation omitted the durable report binding: %+v", confirmed)
				}
				return res, confirmed
			}
			started := time.Now()
			res, first := confirm()
			if first.Placement == nil || first.Placement.Repository != repo || first.Placement.Revision != head || first.Placement.PullRequest != number {
				t.Fatalf("first launch differs from the planned checkout: %+v", first)
			}
			wantRepositoryID, wantPullID := repositoryID, mergewindowtest.PullRequestID(number)
			wantComparisonReads := int64(1)
			if scenario == "no_worker" || scenario == "unavailable_contents" {
				wantComparisonReads = 0
			}
			if p := first.Placement; p.RepositoryID != wantRepositoryID || p.PullID != wantPullID {
				t.Fatalf("first reviewer placement identity = (%d, %d), want (%d, %d)", p.RepositoryID, p.PullID, wantRepositoryID, wantPullID)
			}
			if githubReads.Load() != wantComparisonReads {
				t.Fatalf("first launch made %d reads for comparison, want %d", githubReads.Load(), wantComparisonReads)
			}
			if time.Since(started) >= 9*time.Second {
				t.Fatal("the comparison exhausted the launch confirmation window")
			}
			c := first.ReviewComparison
			switch scenario {
			case "no_worker", "older_worker":
				if c != nil || first.ReviewBase != base {
					t.Fatalf("launch on an older comparison route = %+v, want exact base without new evidence", first)
				}
			default:
				if c == nil {
					t.Fatal("a capable confirmation omitted whether it could prove the comparison")
				}
			}
			switch scenario {
			case "exact", "exact_prior", "prior_from_other_pull", "legacy_assignment_without_original_ids":
				if comparisons.Load() != 1 || c.MergeBase != mergeBase || c.RepositoryID != repositoryID || c.State != "proved" || c.Base != base || c.Head != head {
					t.Fatalf("exact comparison = %+v, worker reads=%d, want the origin's merge base %s", c, comparisons.Load(), mergeBase)
				}
				if scenario == "exact_prior" && (c.PreviousReceipt != previousReceipt || c.Previous != previousHead || c.PreviousAncestor == nil || !*c.PreviousAncestor) {
					t.Fatalf("comparison did not prove the preceding authored report: %+v", c)
				}
				if scenario == "prior_from_other_pull" && (c.PreviousReceipt != previousReceipt || c.Previous != "" || c.PreviousAncestor != nil) {
					t.Fatalf("the other pull should supply a report without authorizing incremental diff: %+v", c)
				}
			case "prior_receipt_advanced":
				if comparisons.Load() != 1 || c.State != "unavailable" || c.PreviousReceipt != replacementReceipt ||
					c.Previous != previousHead || c.MergeBase != "" || c.PreviousAncestor != nil {
					t.Fatalf("comparison survived a change to the preceding receipt: %+v", c)
				}
			case "wrong_identity", "wrong_pull_identity", "wrong_head", "provider_base_advanced",
				"legacy_assignment_provider_replaced_pull", "unavailable_contents":
				if comparisons.Load() != 0 || c.State != "unavailable" || c.MergeBase != "" {
					t.Fatalf("comparison used a different pull identity, head or base: %+v, worker reads=%d", c, comparisons.Load())
				}
			case "observation_advanced":
				if comparisons.Load() != 1 || c.State != "unavailable" || c.Base != moved || c.MergeBase != "" {
					t.Fatalf("comparison crossed a moved base observation: %+v, worker reads=%d", c, comparisons.Load())
				}
			case "slow_worker":
				if comparisons.Load() != 1 || c.State != "unavailable" || c.MergeBase != "" {
					t.Fatalf("late comparison did not record an unavailable basis: %+v, worker reads=%d", c, comparisons.Load())
				}
			}
			if previousRun != "" {
				wantReceipt := previousReceipt
				if scenario == "prior_receipt_advanced" {
					wantReceipt = replacementReceipt
				}
				r := first.PrecedingReview
				if r == nil || !r.ForLaunch(f.Issue.Key, previousRun, 1, "previous-reviewer") ||
					r.ID != wantReceipt || r.Commit != previousHead || r.Body != previousBody {
					t.Fatalf("confirmation lost the exact preceding report: %+v", r)
				}
			} else if first.PrecedingReview != nil {
				t.Fatalf("first review received another review's report: %+v", first.PrecedingReview)
			}
			var older struct {
				Placement  *report.Placement `json:"placement,omitempty"`
				ReviewBase string            `json:"review_base,omitempty"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &older); err != nil || older.Placement == nil || *older.Placement != *first.Placement || older.ReviewBase != first.ReviewBase {
				t.Fatalf("an older receiver lost its unchanged launch fields: %+v (%v)", older, err)
			}

			recordBase(moved)
			input.Session = f.Worker(t, "session-review-comparison").Token
			_, replay := confirm()
			if replay.Placement == nil || *replay.Placement != *first.Placement {
				t.Fatalf("replay changed the original review placement from %+v to %+v", first.Placement, replay.Placement)
			}
			if !report.SameReviewComparison(replay.ReviewComparison, c) || replay.ReviewBase != first.ReviewBase || githubReads.Load() != wantComparisonReads {
				t.Fatalf("retry did not replay the original comparison, got %+v; provider reads=%d", replay.ReviewComparison, githubReads.Load())
			}
			if first.PrecedingReview != nil && (replay.PrecedingReview == nil ||
				!replay.PrecedingReview.ForLaunch(f.Issue.Key, previousRun, 1, "previous-reviewer") ||
				replay.PrecedingReview.ID != first.PrecedingReview.ID || replay.PrecedingReview.Body != previousBody) {
				t.Fatalf("retry did not deliver the original report: %+v", replay.PrecedingReview)
			}
			h.Exec(`update workflow_run_launches set review_comparison=null where issue_key=$1 and run_id=$2 and launch=1`, f.Issue.Key, attempt)
			_, retained := confirm()
			if retained.ReviewComparison != nil || retained.PrecedingReview != nil || retained.ReviewBase != first.ReviewBase || githubReads.Load() != wantComparisonReads {
				t.Fatalf("previously bound launch changed after upgrade: %+v, provider reads=%d", retained, githubReads.Load())
			}
		})
	}
}

func TestReviewerLaunchNamesThePullFromItsExactProducerReport(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"exact_producer", "released_producer_result", "missing_producer_launch",
		"superseded_producer_launch", "wrong_pull", "moved_head", "replaced_pull_identity", "unattested_dependency", "pull_head_write_lock"} {
		t.Run(scenario, func(t *testing.T) {
			checkReviewerLaunchPullFromProducer(t, scenario)
		})
	}
}

func checkReviewerLaunchPullFromProducer(t *testing.T, scenario string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "confirm the issue owns the reported pull", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.HoldFixtureSignedLaunchObservation(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	const otherPull = apitest.SettlementPull + 1
	review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	tasks := []map[string]any{{"id": "work", "role": "implementer", "merges": true, "pull_request": apitest.SettlementPull}, review}
	if scenario == "unattested_dependency" {
		f.ServeTaskPullIdentity(apitest.SettlementRepo, otherPull)
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, otherPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, otherPull)
		apitest.HoldFixtureSignedLaunchObservation(t, f.Database, apitest.SettlementRepo, otherPull)
		tasks = append(tasks, map[string]any{"id": "other", "role": "implementer", "merges": true, "pull_request": otherPull})
		review["needs"] = []string{"other"}
	}
	f.SetPlan(t, tasks...)

	producer := f.Worker(t, "session-review-launch-producer")
	work := f.Take(t, "work", f.Team)
	sourceBinding := f.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead)
	source := f.ReportFor(t, work, sourceBinding, producer, report.Facts{
		Summary: "Publish the work this task reviews", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	if !source.ForLaunch(f.Issue.Key, work, 1, producer.Token) {
		t.Fatalf("the producer report is not bound to its launch: %+v", source)
	}
	if scenario == "unattested_dependency" {
		other := f.Take(t, "other", f.Team)
		worker := f.Worker(t, "session-unattested-producer")
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the other producer's own pull",
			f.Call(t, http.MethodPut, "/runs/"+other+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
				TeamRun: f.Team, Session: worker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
				PullRequest: otherPull, Revision: apitest.LifecycleNextHead, ReadinessRevision: f.LaunchRevision(t, other),
			}), http.StatusOK)
		f.ReportFor(t, other, binding, worker, report.Facts{
			Summary: "Work the reviewer needs but does not attest", Body: "{}", Commit: apitest.LifecycleNextHead,
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherPull},
		})
		if producer := apitest.TaskAttemptIn(t, f.Workflow(t), other); !producer.PassStands {
			t.Fatalf("the other producer is not a standing input: %+v", producer)
		}
		repoID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, otherPull)
		f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", apitest.SettlementRepo, otherPull), func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
				pullID, otherPull, repoID, apitest.SettlementRepo, apitest.LifecycleNextHead, repoID, apitest.SettlementRepo)
		})
	}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	var reads atomic.Int64
	f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", apitest.SettlementRepo, apitest.SettlementPull), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
			pullID, apitest.SettlementPull, repositoryID, apitest.SettlementRepo, apitest.TaskWorkflowHead, repositoryID, apitest.SettlementRepo)
	})

	reviewer := f.Worker(t, "session-review-launch-reviewer")
	attempt := f.Take(t, "review", f.Team)
	binding := map[string]any{
		"team_run": f.Team, "session": reviewer.Token, "binding_id": uuid.NewString(),
		"repository": apitest.SettlementRepo, "revision": apitest.TaskWorkflowHead,
		"readiness_revision": f.LaunchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	if scenario == "unattested_dependency" {
		apitest.WantStatus(t, "refuse the caller's substitution of the standing, non-attested producer",
			f.Call(t, http.MethodPut, path, f.Daemon, apitest.WithFields(binding, map[string]any{
				"pull_request": otherPull, "revision": apitest.LifecycleNextHead,
			})), http.StatusConflict)
	}
	switch scenario {
	case "released_producer_result":
		closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the producer after its report",
			f.Call(t, http.MethodPost, "/tasks/work/release/close", f.Daemon,
				report.TaskCloseInput{TeamRun: f.Team, Attempt: work}), http.StatusOK))
		apitest.WantStatus(t, "release the producer after proving its exact launch ended",
			f.Call(t, http.MethodPost, "/tasks/work/release/open", f.Daemon, report.TaskOpenInput{
				TeamRun: f.Team, ReleaseID: closed.ReleaseID,
				Ended: []report.LaunchEnd{{Attempt: work, Number: 1, BindingID: sourceBinding}},
			}), http.StatusOK)
		retained := apitest.TaskAttemptIn(t, f.Workflow(t), work)
		if launch := retained.LatestLaunch(); retained.Current || !retained.PassStands ||
			retained.Report == nil || retained.Report.ID != source.ID || launch == nil || launch.Number != 1 || !launch.Retired {
			t.Fatalf("the released producer did not keep the accepted report from launch 1: %+v", retained)
		}
		binding["readiness_revision"] = f.LaunchRevision(t, attempt)
	case "missing_producer_launch":
		apitest.SeedExec(t, f.Database, "lose the producer launch and its dependent report", `
			delete from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, work)
	case "superseded_producer_launch":
		apitest.SeedExec(t, f.Database, "retire the reported producer launch", `
			update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, work)
		apitest.SeedExec(t, f.Database, "start a replacement that has no report", `
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
			select issue_key, run_id, 2, task, kind, place, start_no, 'session-review-launch-successor', $3, placement
			from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
			f.Issue.Key, work, uuid.NewString())
	case "wrong_pull":
		binding["pull_request"] = apitest.SettlementPull + 1
	case "moved_head":
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	case "replaced_pull_identity":
		apitest.SeedExec(t, f.Database, "record a recreated pull under the same name",
			`update pull_request_heads set pull_repository_id = pull_repository_id + 1, pull_request_id = pull_request_id + 1
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	}
	if scenario == "pull_head_write_lock" {
		writer, err := f.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(t.Context())
		if _, err := writer.Exec(t.Context(), `select pg_advisory_xact_lock(`+store.PullRequestHeadLockKey+`)
			from (values ($2::bigint)) pr(number)`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
			t.Fatal(err)
		}
		refused := f.Call(t, http.MethodPut, path, f.Daemon, binding)
		requireNoAssignedLaunch(t, f.TaskWorkflowRig, attempt)
		apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
		if err := writer.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		reads.Store(0)
	}
	reply := f.Call(t, http.MethodPut, path, f.Daemon, binding)
	switch scenario {
	case "wrong_pull":
		apitest.WantStatus(t, "refuse a different pull from the producer's", reply, http.StatusConflict)
		return
	case "missing_producer_launch":
		apitest.WantStatus(t, "refuse confirmation after the attested input's report is gone", reply, http.StatusConflict)
		return
	}
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the reviewer without a pull hint", reply, http.StatusOK))
	if scenario == "superseded_producer_launch" || scenario == "moved_head" || scenario == "replaced_pull_identity" {
		if confirmation.Placement == nil || confirmation.Placement.PullRequest != 0 {
			t.Fatalf("%s selected a pull without current producer evidence: %+v", scenario, confirmation)
		}
		return
	}
	if p := confirmation.Placement; p == nil || p.Repository != apitest.SettlementRepo ||
		p.PullRequest != apitest.SettlementPull || p.Revision != apitest.TaskWorkflowHead || p.RepositoryID != repositoryID || p.PullID != pullID || reads.Load() != 1 {
		t.Fatalf("reviewer placement = %+v, provider reads = %d, want the producer's exact pull IDs (%d, %d) and one fresh read",
			p, reads.Load(), repositoryID, pullID)
	}
	var owner string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select task_key from workflow_task_pull_requests where issue_key = $1 and repo = $2 and number = $3`,
		f.Issue.Key, apitest.SettlementRepo, apitest.SettlementPull).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if want := apitest.TaskSlotIn(t, f.Workflow(t), "work").Key; owner != want {
		t.Fatalf("pull binding moved to %q, want the implementation task %q", owner, want)
	}
}
