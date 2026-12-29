package api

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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAssignedReviewComparisonIsBoundToItsOriginalLaunch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"exact", "wrong_identity", "wrong_pull_identity", "wrong_head", "provider_base_advanced",
		"both_replace_original_pull", "legacy_assignment_without_original_ids", "pull_head_write_lock", "observation_advanced",
		"legacy_assignment_provider_replaced_pull", "legacy_assignment_observation_replaced_pull",
		"no_worker", "older_worker", "slow_worker", "exact_prior", "prior_receipt_advanced", "prior_from_other_pull"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newTaskWorkflowRig(t)
			h := mergewindowtest.NewHarness(t, f.database)
			const repo, number, repositoryID = mergewindowtest.Repo, 73, mergewindowtest.RepositoryID
			f.github.answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
			})
			f.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, repo)
			})
			f.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
				var requested struct {
					IDs []int64 `json:"repository_ids"`
				}
				if err := json.NewDecoder(r.Body).Decode(&requested); err != nil && err != io.EOF {
					t.Errorf("decode installation request: %v", err)
					http.Error(w, "invalid fixture request", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusCreated)
				expires := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
				if len(requested.IDs) == 0 {
					fmt.Fprintf(w, `{"token":"ghs_review_installation","expires_at":%q}`, expires)
					return
				}
				if len(requested.IDs) != 1 || requested.IDs[0] != repositoryID {
					t.Errorf("scoped contents mint named %v, want only %d", requested.IDs, repositoryID)
				}
				fmt.Fprintf(w, `{"token":"ghs_review_contents","expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`, expires, repositoryID, repo)
			})
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			work := h.Origin.Clone(t)
			mergeBase := h.Origin.SHA("main")
			base := h.Origin.Commit(t, work, mergeBase, "Target moves", map[string]string{"target.txt": "target\n"})
			previousHead := h.Origin.Commit(t, work, mergeBase, "Earlier head", map[string]string{"review.txt": "earlier\n"})
			head := h.Origin.Commit(t, work, previousHead, "Pull to review", map[string]string{"review.txt": "review\n"})
			moved := h.Origin.Commit(t, work, base, "A newer base", map[string]string{"later.txt": "later\n"})
			unassigned := h.Origin.Commit(t, work, mergeBase, "Issue's own pull", map[string]string{"own.txt": "own\n"})
			h.Open(number+1, f.issue.Key, unassigned, "issue-own-pull", "main")
			verifyFixturePullRepository(t, f.database, repo, number+1)
			h.Open(number, f.issue.Key, head, "review-evidence", "main")
			verifyFixturePullRepository(t, f.database, repo, number)
			recordBase := func(base string) {
				t.Helper()
				h.Exec(`update pull_request_heads set base_sha=$3, base_sha_head=head_sha, base_sha_ref=base_ref, base_sha_event_at=event_at
					where repo=$1 and number=$2`, repo, number, base)
			}
			recordBase(base)
			f.setPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": number})
			team := uuid.NewString()
			attempt := f.take(t, "review", team)
			readiness := f.launchRevision(t, attempt)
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
					from workflow_task_attempts where issue_key=$1 and id=$2`, f.issue.Key, attempt, previousRun)
				h.Exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, retired, placement)
					values ($1, $2::uuid, 1, $2::text, 'task', 0, 1, 'previous-reviewer', gen_random_uuid(), true, $3)`,
					f.issue.Key, previousRun, report.Placement{Workspace: "issue", PlaceKey: f.issue.Key, Repository: repo, PullRequest: previousPull, Revision: previousHead})
				handoff := uuid.NewString()
				h.Exec(`insert into handoffs (id, issue_key, phase, version, body, author)
					values ($1, $2, 'review', 1, $3, '{"kind":"session","id":"previous-reviewer"}')`, handoff, f.issue.Key, previousBody)
				h.Exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id)
					values ($1, $2, $3, 1, 'Change the earlier review input.', 'fail', $4, '{}', $5)`,
					previousReceipt, f.issue.Key, previousRun, previousHead, handoff)
				h.Exec(`update workflow_task_attempts set previous_attempt=$3 where issue_key=$1 and id=$2`, f.issue.Key, attempt, previousRun)
			}

			var githubReads atomic.Int64
			f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, r *http.Request) {
				githubReads.Add(1)
				tx, err := f.database.Pool.Begin(r.Context())
				if err != nil {
					t.Errorf("probe review launch lock: %v", err)
					http.Error(w, "lock proof unavailable", http.StatusServiceUnavailable)
					return
				}
				locked, err := store.TryLockOwners(r.Context(), tx, store.IssueOwner(f.issue.Key))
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
					tag, err := f.database.Pool.Exec(r.Context(), `update workflow_run_reports set id=$3 where issue_key=$1 and id=$2`,
						f.issue.Key, previousReceipt, replacementReceipt)
					if err != nil || tag.RowsAffected() != 1 {
						t.Errorf("replace original report during the comparison: rows=%d err=%v", tag.RowsAffected(), err)
						http.Error(w, "could not replace original report", http.StatusInternalServerError)
						return
					}
				}
				read := comparisons.Add(1)
				if read == 1 && scenario == "legacy_assignment_observation_replaced_pull" {
					tag, err := f.database.Pool.Exec(r.Context(), `update pull_request_heads set pull_request_id=$3,
						issue_key=null, attribution_complete=false where repo=$1 and number=$2`,
						repo, number, mergewindowtest.PullRequestID(number)+1)
					if err != nil || tag.RowsAffected() != 1 {
						t.Errorf("replace the observed pull during the comparison: rows=%d err=%v", tag.RowsAffected(), err)
						http.Error(w, "could not replace observed pull", http.StatusServiceUnavailable)
						return
					}
				}
				if read == 1 && scenario == "observation_advanced" {
					if _, err := f.database.Pool.Exec(r.Context(), `update pull_request_heads set base_sha=$3, base_sha_head=head_sha,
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
			expectedReadCount := int64(1)
			if scenario != "no_worker" {
				f.served.deps.ConflictWorker = conflicts.NewClient(server.URL, server.Client())
			}

			path := "/runs/" + attempt + "/launches/1" + durableReportBind
			input := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: readiness,
				Repository: repo, Revision: head, PullRequest: number}
			wantStatus(t, "a person cannot ask for the launch comparison", f.call(t, http.MethodPut, path, tourPerson("alice"), input), http.StatusForbidden)
			wrong := input
			wrong.PullRequest, wrong.Revision = number+1, unassigned
			wantStatus(t, "an exact request cannot substitute the issue's own pull", f.call(t, http.MethodPut, path, f.daemon, wrong), http.StatusConflict)
			wrong = input
			wrong.Revision = moved
			wantStatus(t, "an exact request cannot substitute another revision of the assigned pull", f.call(t, http.MethodPut, path, f.daemon, wrong), http.StatusConflict)
			if githubReads.Load() != 0 || comparisons.Load() != 0 {
				t.Fatal("a refused launch read the source or invoked the comparison worker")
			}
			if scenario == "both_replace_original_pull" {
				h.Exec(`update pull_request_heads set pull_request_id=$3, issue_key=null, attribution_complete=false
					where repo=$1 and number=$2`, repo, number, mergewindowtest.PullRequestID(number)+1)
				expectedReadCount = 0
			}
			switch scenario {
			case "legacy_assignment_without_original_ids", "legacy_assignment_provider_replaced_pull", "legacy_assignment_observation_replaced_pull":
				h.Exec(`update workflow_task_pull_requests set original_repository_id=null, original_pull_request_id=null
					where repo=$1 and number=$2 and issue_key=$3`, repo, number, f.issue.Key)
			}
			if scenario == "pull_head_write_lock" {
				ctx := t.Context()
				writer, err := f.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(ctx)
				if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock(`+refs.PullRequestHeadLockKey+`)
					from (values ($2::bigint)) pr(number)`, repo, number); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(ctx, `update pull_request_heads set head_sha=$3
					where repo=$1 and number=$2`, repo, number, moved); err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "refuse while the exact pull head has an uncommitted update",
					f.call(t, http.MethodPut, path, f.daemon, input), http.StatusConflict)
				var launches int
				if err := f.database.Pool.QueryRow(ctx, `select count(*) from workflow_run_launches
					where issue_key=$1 and run_id=$2`, f.issue.Key, attempt).Scan(&launches); err != nil || launches != 0 || githubReads.Load() != 1 {
					t.Fatalf("locked reviewer launch: rows=%d, provider reads=%d, error=%v", launches, githubReads.Load(), err)
				}
				return
			}
			if scenario == "legacy_assignment_observation_replaced_pull" {
				wantStatus(t, "refuse proof after the observed pull ID changes at the same head",
					f.call(t, http.MethodPut, path, f.daemon, input), http.StatusConflict)
				var launches int
				if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches
					where issue_key=$1 and run_id=$2`, f.issue.Key, attempt).Scan(&launches); err != nil ||
					launches != 0 || comparisons.Load() != 1 || githubReads.Load() != 1 {
					t.Fatalf("legacy replacement: rows=%d, comparison reads=%d, provider reads=%d, error=%v",
						launches, comparisons.Load(), githubReads.Load(), err)
				}
				return
			}
			confirm := func() (*httptest.ResponseRecorder, report.Confirmation) {
				t.Helper()
				res := wantStatus(t, "confirm the same assigned review", f.call(t, http.MethodPut, path, f.daemon, input), http.StatusOK)
				confirmed := decodeBody[report.Confirmation](t, res)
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
			switch scenario {
			case "wrong_identity", "wrong_pull_identity", "wrong_head", "both_replace_original_pull",
				"legacy_assignment_without_original_ids", "legacy_assignment_provider_replaced_pull":
				wantRepositoryID, wantPullID = 0, 0
			}
			if p := first.Placement; p.RepositoryID != wantRepositoryID || p.PullID != wantPullID {
				t.Fatalf("first reviewer placement identity = (%d, %d), want (%d, %d)", p.RepositoryID, p.PullID, wantRepositoryID, wantPullID)
			}
			if githubReads.Load() != expectedReadCount {
				t.Fatalf("first launch read GitHub %d times, want %d", githubReads.Load(), expectedReadCount)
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
			case "wrong_identity", "wrong_pull_identity", "wrong_head", "both_replace_original_pull", "provider_base_advanced",
				"legacy_assignment_provider_replaced_pull":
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
				if r == nil || !r.ForLaunch(f.issue.Key, previousRun, 1, "previous-reviewer") ||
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
			input.Session = f.worker(t, "session-review-comparison").Token
			_, replay := confirm()
			if replay.Placement == nil || *replay.Placement != *first.Placement {
				t.Fatalf("replay changed the original review placement from %+v to %+v", first.Placement, replay.Placement)
			}
			if !report.SameReviewComparison(replay.ReviewComparison, c) || replay.ReviewBase != first.ReviewBase || githubReads.Load() != expectedReadCount {
				t.Fatalf("retry did not replay the original comparison, got %+v; provider reads=%d", replay.ReviewComparison, githubReads.Load())
			}
			if first.PrecedingReview != nil && (replay.PrecedingReview == nil ||
				!replay.PrecedingReview.ForLaunch(f.issue.Key, previousRun, 1, "previous-reviewer") ||
				replay.PrecedingReview.ID != first.PrecedingReview.ID || replay.PrecedingReview.Body != previousBody) {
				t.Fatalf("retry did not deliver the original report: %+v", replay.PrecedingReview)
			}
			h.Exec(`update workflow_run_launches set review_comparison=null where issue_key=$1 and run_id=$2 and launch=1`, f.issue.Key, attempt)
			_, retained := confirm()
			if retained.ReviewComparison != nil || retained.PrecedingReview != nil || retained.ReviewBase != first.ReviewBase || githubReads.Load() != expectedReadCount {
				t.Fatalf("previously bound launch changed after upgrade: %+v, provider reads=%d", retained, githubReads.Load())
			}
		})
	}
}

func TestReviewerLaunchNamesThePullFromItsExactProducerReport(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"exact_producer", "released_producer_result", "missing_producer_launch",
		"superseded_producer_launch", "wrong_pull", "wrong_pull_hidden", "moved_head", "replaced_pull_identity", "unattested_dependency"} {
		t.Run(scenario, func(t *testing.T) {
			checkReviewerLaunchPullFromProducer(t, scenario)
		})
	}
}

func checkReviewerLaunchPullFromProducer(t *testing.T, scenario string) {
	t.Helper()
	f := newTaskSettlementFixture(t)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "confirm the issue owns the reported pull", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
	const otherPull = settlementPull + 1
	review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	tasks := []map[string]any{{"id": "work", "role": "implementer", "merges": true, "pull_request": settlementPull}, review}
	if scenario == "unattested_dependency" {
		f.serveTaskPullIdentity(settlementRepo, otherPull)
		writeHead(t, f.database, settlementRepo, otherPull, lifecycleNextHead, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, settlementRepo, otherPull)
		tasks = append(tasks, map[string]any{"id": "other", "role": "implementer", "merges": true, "pull_request": otherPull})
		review["needs"] = []string{"other"}
	}
	f.setPlan(t, tasks...)

	producer := f.worker(t, "session-review-launch-producer")
	work := f.take(t, "work", f.team)
	sourceBinding := f.confirmAt(t, work, producer, taskWorkflowHead)
	source := f.reportFor(t, work, sourceBinding, producer, report.Facts{
		Summary: "Publish the work this task reviews", Body: "{}", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	if !source.ForLaunch(f.issue.Key, work, 1, producer.Token) {
		t.Fatalf("the producer report is not bound to its launch: %+v", source)
	}
	if scenario == "unattested_dependency" {
		other := f.take(t, "other", f.team)
		worker := f.worker(t, "session-unattested-producer")
		binding := uuid.NewString()
		wantStatus(t, "confirm the other producer's own pull",
			f.call(t, http.MethodPut, "/runs/"+other+"/launches/1"+durableReportBind, f.daemon, report.Binding{
				TeamRun: f.team, Session: worker.Token, BindingID: binding, Repository: settlementRepo,
				PullRequest: otherPull, Revision: lifecycleNextHead, ReadinessRevision: f.launchRevision(t, other),
			}), http.StatusOK)
		f.reportFor(t, other, binding, worker, report.Facts{
			Summary: "Work the reviewer needs but does not attest", Body: "{}", Commit: lifecycleNextHead,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: otherPull},
		})
		if producer := taskAttemptIn(t, f.workflow(t), other); !producer.PassStands {
			t.Fatalf("the other producer is not a standing input: %+v", producer)
		}
		repoID, pullID := testPullIDs(settlementRepo, otherPull)
		f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, otherPull), func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
				pullID, otherPull, repoID, settlementRepo, lifecycleNextHead, repoID, settlementRepo)
		})
	}
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	var reads atomic.Int64
	f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, settlementPull), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
			pullID, settlementPull, repositoryID, settlementRepo, taskWorkflowHead, repositoryID, settlementRepo)
	})

	reviewer := f.worker(t, "session-review-launch-reviewer")
	attempt := f.take(t, "review", f.team)
	binding := map[string]any{
		"team_run": f.team, "session": reviewer.Token, "binding_id": uuid.NewString(),
		"repository": settlementRepo, "revision": taskWorkflowHead,
		"readiness_revision": f.launchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + durableReportBind
	if scenario == "unattested_dependency" {
		wantStatus(t, "refuse the caller's substitution of the standing, non-attested producer",
			f.call(t, http.MethodPut, path, f.daemon, withFields(binding, map[string]any{
				"pull_request": otherPull, "revision": lifecycleNextHead,
			})), http.StatusConflict)
	}
	switch scenario {
	case "released_producer_result":
		closed := decodeBody[report.TaskRelease](t, wantStatus(t, "close the producer after its report",
			f.call(t, http.MethodPost, "/tasks/work/release/close", f.daemon,
				report.TaskCloseInput{TeamRun: f.team, Attempt: work}), http.StatusOK))
		wantStatus(t, "release the producer after proving its exact launch ended",
			f.call(t, http.MethodPost, "/tasks/work/release/open", f.daemon, report.TaskOpenInput{
				TeamRun: f.team, ReleaseID: closed.ReleaseID,
				Ended: []report.LaunchEnd{{Attempt: work, Number: 1, BindingID: sourceBinding}},
			}), http.StatusOK)
		retained := taskAttemptIn(t, f.workflow(t), work)
		if launch := retained.LatestLaunch(); retained.Current || !retained.PassStands ||
			retained.Report == nil || retained.Report.ID != source.ID || launch == nil || launch.Number != 1 || !launch.Retired {
			t.Fatalf("the released producer did not keep the accepted report from launch 1: %+v", retained)
		}
		binding["readiness_revision"] = f.launchRevision(t, attempt)
	case "missing_producer_launch":
		seedExec(t, f.database, "lose the producer launch and its dependent report", `
			delete from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.issue.Key, work)
	case "superseded_producer_launch":
		seedExec(t, f.database, "retire the reported producer launch", `
			update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`, f.issue.Key, work)
		seedExec(t, f.database, "start a replacement that has no report", `
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
			select issue_key, run_id, 2, task, kind, place, start_no, 'session-review-launch-successor', $3, placement
			from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
			f.issue.Key, work, uuid.NewString())
	case "wrong_pull":
		binding["pull_request"] = settlementPull + 1
	case "wrong_pull_hidden":
		binding["pull_request"] = otherPull
		f.hidePull(t, settlementRepo, otherPull, false)
	case "moved_head":
		writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	case "replaced_pull_identity":
		const spelling = "Acme/Widgets"
		writeHead(t, f.database, spelling, settlementPull, taskWorkflowHead, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, spelling, settlementPull)
		seedExec(t, f.database, "record a recreated pull under the same name",
			`update pull_request_heads set pull_repository_id = pull_repository_id + 1, pull_request_id = pull_request_id + 1
				where repo = $1 and number = $2`, spelling, settlementPull)
	}
	reply := f.call(t, http.MethodPut, path, f.daemon, binding)
	switch scenario {
	case "wrong_pull", "wrong_pull_hidden":
		wantStatus(t, "refuse a different pull from the producer's", reply, http.StatusConflict)
		return
	case "missing_producer_launch":
		wantStatus(t, "refuse confirmation after the attested input's report is gone", reply, http.StatusConflict)
		return
	}
	confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the reviewer without a pull hint", reply, http.StatusOK))
	if scenario == "superseded_producer_launch" || scenario == "moved_head" || scenario == "replaced_pull_identity" {
		if confirmation.Placement == nil || confirmation.Placement.PullRequest != 0 {
			t.Fatalf("%s selected a pull without current producer evidence: %+v", scenario, confirmation)
		}
		return
	}
	if p := confirmation.Placement; p == nil || p.Repository != settlementRepo ||
		p.PullRequest != settlementPull || p.Revision != taskWorkflowHead || p.RepositoryID != repositoryID || p.PullID != pullID || reads.Load() != 1 {
		t.Fatalf("reviewer placement = %+v, provider reads = %d, want the producer's exact pull IDs (%d, %d) and one fresh read",
			p, reads.Load(), repositoryID, pullID)
	}
	var owner string
	if err := f.database.Pool.QueryRow(t.Context(), `
		select task_key from workflow_task_pull_requests where issue_key = $1 and repo = $2 and number = $3`,
		f.issue.Key, settlementRepo, settlementPull).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if want := taskSlotIn(t, f.workflow(t), "work").Key; owner != want {
		t.Fatalf("pull binding moved to %q, want the implementation task %q", owner, want)
	}
}
