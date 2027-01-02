//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestAuthoredMergeTaskSwapsConsumerReadinessWithNeeds(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	const first, second = "consume-first", "consume-second"
	const plan = `:::plan_task{#work}
Implement the change.
:::

:::plan_task{#review}
Review the change independently.
:::

:::plan_task{#deliver merge_of="work"}
Merge the reviewed change.
:::

:::plan_task{#consume-first workspace="worktree"}
Implement the first dependent change.
:::

:::plan_task{#consume-second workspace="worktree"}
Implement the second dependent change.
:::
`
	for _, tc := range []struct{ direct, delivered string }{{first, second}, {second, first}} {
		t.Run(tc.direct+"-needs-work", func(t *testing.T) {
			rig := testserver.NewActivatedTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
			const landed = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			if _, err := f.Database.Pool.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", plan)
			planID := uuid.NewString()
			needs := map[string]string{tc.direct: "work", tc.delivered: "deliver"}
			selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the authored plan",
				f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit",
					"tasks": []map[string]any{
						{"id": "work", "role": "implementer"},
						{"id": "review", "role": "reviewer", "attests": []string{"work"}},
						{"id": "deliver", "role": "merger", "needs": []string{"review"}, "merge_of": "work"},
						{"id": first, "role": "implementer", "needs": []string{needs[first]}},
						{"id": second, "role": "implementer", "needs": []string{needs[second]}},
					},
				}), http.StatusOK))
			if selected.ID != planID || selected.MergeMode != "explicit" || len(selected.Tasks) != 5 || selected.Tasks[2].MergeOf != "work" {
				t.Fatalf("selected plan = %+v, want the five authored tasks with an exact merge target", selected)
			}
			for _, task := range selected.Tasks[3:] {
				want := needs[task.ID]
				if want == "" || task.Role != "implementer" || task.BlockID == "" || task.Workspace == nil || *task.Workspace != "worktree" ||
					task.Needs == nil || len(*task.Needs) != 1 || (*task.Needs)[0] != want {
					t.Fatalf("selected consumer = %+v, want its authored worktree and needs [%s]", task, want)
				}
			}

			take := func(slot workflowstore.TaskSlot, request report.TaskTake) *httptest.ResponseRecorder {
				return f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, request)
			}
			requestFor := func(slot workflowstore.TaskSlot) report.TaskTake {
				return report.TaskTake{TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs}
			}
			grant := func(slot workflowstore.TaskSlot, request report.TaskTake) report.TaskGrant {
				t.Helper()
				answer := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take "+slot.ID, take(slot, request), http.StatusOK))
				if answer.Attempt == "" || answer.Task != slot.Key || answer.TeamRun != f.Team {
					t.Fatalf("take %s returned a different grant: %+v", slot.Key, answer)
				}
				return answer
			}
			claim := func(id string) report.TaskGrant {
				t.Helper()
				slot := apitest.TaskSlotIn(t, f.Workflow(t), id)
				return grant(slot, requestFor(slot))
			}
			mustWait := func(phase string) {
				t.Helper()
				slot := apitest.TaskSlotIn(t, f.Workflow(t), tc.delivered)
				if slot.Ready || slot.Attempt != "" || len(slot.DependencyInputs) != 0 {
					t.Fatalf("%s: %s should have no grant or ready evidence: %+v", phase, tc.delivered, slot)
				}
				apitest.RequireRefused(t, take(slot, requestFor(slot)), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}
			confirmCheckout := func(g report.TaskGrant, worker testserver.TourCaller, want string) string {
				t.Helper()
				key := uuid.NewString()
				confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+g.Task,
					f.Call(t, http.MethodPut, "/runs/"+g.Attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						TeamRun: f.Team, Session: worker.Token, BindingID: key, ReadinessRevision: f.LaunchRevision(t, g.Attempt),
					}), http.StatusOK))
				place := confirmation.Placement
				if place == nil || place.Workspace != "worktree" || place.PlaceKey != f.Issue.Key+"/"+g.Task || place.Repository != repo ||
					place.PullRequest != 0 || place.Revision != want || place.CheckoutRevision != want {
					t.Fatalf("%s checkout = %+v, want its own worktree in %s from %s", g.Task, place, repo, want)
				}
				return key
			}

			testserver.WriteTaskCarryHead(t, f, repo, head, "")
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID}
			work := claim("work")
			implementer := f.Worker(t, "session-merge-swap-implementer")
			workReceipt := f.ReportFor(t, work.Attempt, f.ConfirmAt(t, work.Attempt, implementer, head), implementer,
				report.Facts{Summary: "Work is ready", Commit: head, Body: "{}", PullRequest: &pull})
			if !workReceipt.ForLaunch(f.Issue.Key, work.Attempt, 1, implementer.Token) || workReceipt.Commit != head || workReceipt.PullRequest == nil || *workReceipt.PullRequest != pull {
				t.Fatalf("work's accepted receipt = %+v, want its own revision and pull %+v", workReceipt, pull)
			}
			review := claim("review")
			reviewer := f.Worker(t, "session-merge-swap-reviewer")
			reviewBinding := f.ConfirmAt(t, review.Attempt, reviewer, head)
			standing := f.Workflow(t)
			producer := apitest.TaskAttemptIn(t, standing, work.Attempt)
			observed := standing.ReportedPull(&producer)
			if !producer.PassStands || producer.Delivered || observed == nil || observed.Head != head || observed.State != "open" ||
				observed.RepositoryID != repositoryID || observed.PullID != pullID {
				t.Fatalf("work should have a standing result on its exact open pull, got %+v, pull %+v", producer, observed)
			}
			if pending := apitest.TaskAttemptIn(t, standing, review.Attempt); pending.Report != nil || pending.PassStands {
				t.Fatalf("the independent review should be pending: %+v", pending)
			}
			if merger := apitest.TaskSlotIn(t, standing, "deliver"); merger.Ready || merger.Attempt != "" {
				t.Fatalf("the selected merger should wait for the review: %+v", merger)
			}
			mustWait("before review")

			direct := apitest.TaskSlotIn(t, standing, tc.direct)
			wantWork := report.TaskDependencyResult{Issue: f.Issue.Key, TaskKey: work.Task, Attempt: work.Attempt, Repository: repo, Revision: head, Evidence: workReceipt.ID}
			if len(direct.DependencyInputs) != 1 || direct.DependencyInputs[0] != wantWork {
				t.Fatalf("%s received %+v, want the reported result %+v", direct.ID, direct.DependencyInputs, wantWork)
			}
			missing := requestFor(direct)
			missing.DependencyInputs = nil
			apitest.RequireRefused(t, take(direct, missing), http.StatusConflict, "RUN_REPORT_CONFLICT")
			directGrant := grant(direct, requestFor(direct))
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{
					"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": apitest.LifecycleNextHead},
				})
			})
			confirmCheckout(directGrant, f.Worker(t, "session-merge-swap-direct"), head)

			f.ReportReview(t, review.Attempt, reviewBinding, reviewer, "pass")
			merger := claim("deliver")
			mergeWorker := f.Worker(t, "session-merge-swap-merger")
			mergeBinding := f.ConfirmAt(t, merger.Attempt, mergeWorker, head)
			mergePull := pull
			mergePull.MergeCommit = landed
			facts := report.Facts{Summary: "GitHub merged the assigned pull", Commit: head, PullRequest: &mergePull}
			apitest.RequireRefused(t, f.Submit(t, merger.Attempt, mergeBinding, mergeWorker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
			if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), merger.Attempt); attempt.Report != nil {
				t.Fatalf("the refused merge left a report on its assignment: %+v", attempt.Report)
			}
			withoutFinalization := apitest.TaskSlotIn(t, f.Workflow(t), tc.delivered)

			now := time.Now()
			intermediate := apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: repo, Number: number + 1, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
				BaseRef: "integration", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: apitest.LifecycleNextHead, MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: repo,
			})
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, intermediate); err != nil {
				t.Fatal(err)
			}
			mustWait("after an intermediate merge on another pull")
			testserver.WriteTaskCarryHead(t, f, repo, head, landed)
			mustWait("with a protected pull row but no finalization record")

			now = time.Now()
			final := apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
				BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: landed, MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: repo,
			})
			recordFinalization := func() {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, final); err != nil {
					t.Fatal(err)
				}
			}
			recordFinalization()
			var evidence string
			if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from events where issue_key = $1 and type = $2
				and payload @> jsonb_build_object('repository', $3::text, 'number', $4::int, 'head', $5::text,
					'merge', $6::text, 'state', 'merged', 'base', 'main', 'protected', true)`, f.Issue.Key, delivery.FinalizedEventType, repo, number, head, landed).Scan(&evidence); err != nil {
				t.Fatalf("read the recorded protected finalization of the assigned pull: %v", err)
			}
			ready := apitest.TaskSlotIn(t, f.Workflow(t), tc.delivered)
			wantDelivery := report.TaskDependencyResult{Issue: f.Issue.Key, TaskKey: merger.Task, Attempt: work.Attempt, Repository: repo, Revision: landed, Evidence: evidence}
			if !ready.Ready || len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0] != wantDelivery {
				t.Fatalf("%s received %+v, want its protected merge result %+v", ready.ID, ready, wantDelivery)
			}
			apitest.RequireRefused(t, take(withoutFinalization, requestFor(withoutFinalization)), http.StatusConflict, "RUN_REPORT_CONFLICT")
			stale := requestFor(ready)
			stale.DependencyInputs = []report.TaskDependencyResult{wantWork}
			apitest.RequireRefused(t, take(ready, stale), http.StatusConflict, "RUN_REPORT_CONFLICT")
			request := requestFor(ready)
			delivered := grant(ready, request)
			confirmCheckout(delivered, f.Worker(t, "session-merge-swap-delivered"), landed)
			recordFinalization()
			if replayed := grant(ready, request); replayed != delivered {
				t.Fatalf("finalization and take replay changed grant %+v to %+v", delivered, replayed)
			}
			attempts := 0
			for _, attempt := range f.Workflow(t).Attempts {
				if attempt.TaskKey == ready.Key {
					attempts++
					if attempt.ID != delivered.Attempt || len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 {
						t.Fatalf("protected result bound a different grant or more than one launch: %+v", attempt)
					}
				}
			}
			if attempts != 1 {
				t.Fatalf("protected result and replay produced %d attempts, want 1", attempts)
			}
			retried := f.ReportFor(t, merger.Attempt, mergeBinding, mergeWorker, facts)
			if !retried.ForLaunch(f.Issue.Key, merger.Attempt, 1, mergeWorker.Token) || retried.Commit != head ||
				retried.PullRequest == nil || *retried.PullRequest != mergePull {
				t.Fatalf("retry changed the original merger assignment or its pull: %+v", retried)
			}
			if replay := f.ReportFor(t, merger.Attempt, mergeBinding, mergeWorker, facts); replay.ID != retried.ID {
				t.Fatalf("replaying merge report %s created receipt %s", retried.ID, replay.ID)
			}

			edited := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md",
				plan+"\n:::plan_task{#follow-up}\nRecord the work that comes after delivery.\n:::\n")
			if edited.Artifact.ID != doc.ID || edited.Version.Number != 2 {
				t.Fatalf("amend the original plan after delivery: %+v", edited)
			}
			apitest.WantStatus(t, "add an unfinished prerequisite after protected delivery",
				f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 2, "merge_mode": "explicit",
					"tasks": []map[string]any{
						{"id": "work", "role": "implementer"},
						{"id": "review", "role": "reviewer", "attests": []string{"work"}},
						{"id": "deliver", "role": "merger", "needs": []string{"review", "follow-up"}, "merge_of": "work"},
						{"id": first, "role": "implementer", "needs": []string{needs[first]}},
						{"id": second, "role": "implementer", "needs": []string{needs[second]}},
						{"id": "follow-up", "role": "documenter"},
					},
				}), http.StatusOK)
			amended := f.Workflow(t)
			check := apitest.TaskSlotIn(t, amended, "follow-up")
			landedTask := apitest.TaskSlotIn(t, amended, "deliver")
			consumer := apitest.TaskSlotIn(t, amended, tc.delivered)
			if check.Attempt != "" || landedTask.DeliveryReady == nil || !*landedTask.DeliveryReady ||
				len(consumer.DependencyInputs) != 1 || consumer.DependencyInputs[0] != wantDelivery {
				t.Fatalf("the later unfinished check changed the protected result: check %+v, merger %+v, consumer %+v", check, landedTask, consumer)
			}
		})
	}
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestNamedMergeCompletesUnchangedWorkWithoutAPull(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	const repo, revision = apitest.SettlementRepo, apitest.TaskWorkflowHead
	f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": revision},
		})
	})
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", `:::plan_task{#work}
Inspect the current revision.
:::

:::plan_task{#deliver merge_of="work" workspace="worktree"}
Deliver the inspected work if it changed.
:::

:::plan_task{#consume workspace="worktree"}
Use the delivered revision.
:::
`)
	apitest.WantStatus(t, "select a plan that delivers unchanged work", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
		map[string]any{"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit",
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer"},
				{"id": "deliver", "role": "merger", "merge_of": "work"},
				{"id": "consume", "role": "implementer", "needs": []string{"deliver"}},
			},
		}), http.StatusOK)

	take := func(slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, report.TaskTake{
			TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
		})
	}
	claim := func(slot workflowstore.TaskSlot) report.TaskGrant {
		t.Helper()
		return apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take "+slot.ID, take(slot), http.StatusOK))
	}
	start := func(slot workflowstore.TaskSlot, worker testserver.TourCaller) (report.TaskGrant, string) {
		t.Helper()
		grant := claim(slot)
		binding := uuid.NewString()
		launch := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+slot.ID,
			f.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
				TeamRun: f.Team, Session: worker.Token, BindingID: binding, ReadinessRevision: f.LaunchRevision(t, grant.Attempt),
				Repository: repo, Revision: revision,
			}), http.StatusOK))
		if place := launch.Placement; place == nil || place.Repository != repo || place.Revision != revision ||
			place.PullRequest != 0 || place.PullID != 0 || slot.ID == "consume" && place.CheckoutRevision != revision {
			t.Fatalf("%s got %+v, want %s at %s without a pull", slot.ID, place, repo, revision)
		}
		return grant, binding
	}
	worker := f.Worker(t, "session-unchanged-implementer")
	work, workBinding := start(apitest.TaskSlotIn(t, f.Workflow(t), "work"), worker)
	unchanged := f.ReportFor(t, work.Attempt, workBinding, worker, report.Facts{Summary: "The current revision needs no changes", Body: "{}"})
	if unchanged.Commit != "" || unchanged.PullRequest != nil {
		t.Fatalf("the unchanged work report acquired code delivery evidence: %+v", unchanged)
	}
	waiting := apitest.TaskSlotIn(t, f.Workflow(t), "consume")
	if waiting.Ready || waiting.Attempt != "" || len(waiting.DependencyInputs) != 0 {
		t.Fatalf("the delivery dependent is ready before the named merger reports: %+v", waiting)
	}
	apitest.RequireRefused(t, take(waiting), http.StatusConflict, "RUN_REPORT_CONFLICT")
	f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": apitest.LifecycleNextHead},
		})
	})
	merger := f.Worker(t, "session-unchanged-merger")
	merge := claim(apitest.TaskSlotIn(t, f.Workflow(t), "deliver"))
	mergeBinding := uuid.NewString()
	path := "/runs/" + merge.Attempt + "/launches/1"
	bind := func(revision string) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPut, path+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: merger.Token, BindingID: mergeBinding, ReadinessRevision: f.LaunchRevision(t, merge.Attempt),
			Revision: revision,
		})
	}
	confirm := func(label string) {
		t.Helper()
		launch := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, label, bind(""), http.StatusOK))
		if place := launch.Placement; place == nil || place.Workspace != "worktree" ||
			place.Repository != repo || place.Revision != revision || place.PullRequest != 0 || place.PullID != 0 {
			t.Errorf("%s selected %+v, want the producer's %s at %s without a pull", label, place, repo, revision)
		}
	}
	confirm("bind the named merger after the default branch advanced")
	t.Log("retry the bound named merger with the advanced revision")
	apitest.RequireRefused(t, bind(apitest.LifecycleNextHead), http.StatusConflict, "RUN_REPORT_CONFLICT")
	confirm("retry the bound named merger without a requested revision")
	eligible := func() *httptest.ResponseRecorder {
		t.Helper()
		request := f.RequestFor(t, http.MethodGet, path+"?task="+url.QueryEscape(merge.Task), f.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", merger.Token)
		request.Header.Set("X-Dispatch-Task-Team", f.Team)
		request.Header.Set("X-Dispatch-Task-Binding", mergeBinding)
		return f.Serve(request)
	}
	setSavedRevision := func(prior, next string) {
		t.Helper()
		tag, err := f.Database.Pool.Exec(t.Context(), `update workflow_run_launches
			set placement = jsonb_set(placement, '{revision}', to_jsonb($1::text))
			where issue_key = $2 and run_id = $3 and binding_id::text = $4 and launch = 1
				and session = $5 and placement->>'repository' = $6 and placement->>'revision' = $7`,
			next, f.Issue.Key, merge.Attempt, mergeBinding, merger.Token, repo, prior)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the bound merger revision from %s to %s: %v (%v)", prior, next, err, tag)
		}
	}
	apitest.WantStatus(t, "the merger bound at the producer's revision is eligible", eligible(), http.StatusOK)
	setSavedRevision(revision, apitest.LifecycleNextHead)
	t.Log("renew eligibility on the old binding at the advanced revision")
	apitest.RequireRefused(t, eligible(), http.StatusConflict, "RUN_REPORT_CONFLICT")
	facts := report.Facts{Summary: "The inspected revision has no change to merge"}
	t.Log("report unchanged work on the old binding at the advanced revision")
	apitest.RequireRefused(t, f.Submit(t, merge.Attempt, mergeBinding, merger, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), merge.Attempt); got.Report != nil {
		t.Fatalf("the merger bound at the advanced revision recorded a live result: %+v", got.Report)
	}
	setSavedRevision(apitest.LifecycleNextHead, revision)
	apitest.WantStatus(t, "the same launch is eligible at the producer's revision", eligible(), http.StatusOK)
	f.ReportFor(t, merge.Attempt, mergeBinding, merger, facts)
	after := f.Workflow(t)
	ready := apitest.TaskSlotIn(t, after, "consume")
	want := report.TaskDependencyResult{Issue: f.Issue.Key, TaskKey: merge.Task, Attempt: work.Attempt, Repository: repo, Revision: revision}
	if !ready.Ready || len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0] != want || len(after.PullRequests) != 0 {
		t.Fatalf("unchanged delivery did not supply %+v without a pull: consumer %+v, pulls %+v", want, ready, after.PullRequests)
	}
	start(ready, f.Worker(t, "session-unchanged-consumer"))
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestAuthoringAMergeKeepsTheStandingLegacyReview(t *testing.T) {
	testLegacyReviewAcrossMergeConversion(t, true)
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestAuthoringAMergeKeepsAnUnconfirmedLegacyReviewGrant(t *testing.T) {
	testLegacyReviewAcrossMergeConversion(t, false)
}

func testLegacyReviewAcrossMergeConversion(t *testing.T, reportBeforeConversion bool) {
	t.Helper()
	t.Cleanup(pmdoc.CreateStagedForTest())
	db := storetest.OpenBeforeExplicitMergeUpgrade(t)
	tour := testserver.NewRouteTourOnStore(t, db)
	issue := tour.Issue(t)
	daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	apitest.WriteHead(t, db, repo, number, head, "open", issue.Key)
	apitest.VerifyFixturePullRepository(t, db, repo, number)
	const initial = `:::plan_task{#work}
Implement the change.
:::

:::plan_task{#review}
Review the change independently.
:::
`
	document := testserver.CreateIssueDocument(t, f.Handler, issue.Key, "plan.md", initial)
	planID := uuid.NewString()
	workTask := map[string]any{"id": "work", "role": "implementer", "repository": repo}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}
	selectVersion := func(version int, mode string, tasks ...map[string]any) model.PlanRecord {
		t.Helper()
		input := map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": version, "tasks": tasks}
		if mode != "" {
			input["merge_mode"] = mode
		}
		return apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the edited work plan",
			f.Call(t, http.MethodPut, "/plans/"+planID, daemon, input), http.StatusOK))
	}
	original := selectVersion(1, "", workTask, reviewTask)
	take := func(id string) report.TaskGrant {
		t.Helper()
		slot := apitest.TaskSlotIn(t, f.Workflow(t), id)
		return apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take "+id,
			f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", daemon, report.TaskTake{
				TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
			}), http.StatusOK))
	}
	work := take("work")
	implementer := f.Worker(t, "session-convert-original-implementer")
	repoID, pullID := apitest.TestPullIDs(repo, number)
	source := f.ReportFor(t, work.Attempt, f.ConfirmAt(t, work.Attempt, implementer, head), implementer, report.Facts{
		Summary: "Work is ready.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
	})
	review := take("review")
	reviewer := f.Worker(t, "session-convert-original-reviewer")
	var reviewReceipt report.Receipt
	if reportBeforeConversion {
		reviewReceipt = f.ReportReview(t, review.Attempt, f.ConfirmAt(t, review.Attempt, reviewer, head), reviewer, "pass")
	}
	held := apitest.TaskAttemptIn(t, f.Workflow(t), review.Attempt)
	if !held.Current || len(held.Definition.DependencyInputs) != 0 || held.PassStands != reportBeforeConversion {
		t.Fatalf("the legacy review lost its original attempt and local task edge: %+v", held)
	}
	if !reportBeforeConversion && (held.Report != nil || len(held.Launches) != 0) {
		t.Fatalf("the legacy reviewer already launched before conversion: %+v", held)
	}
	if reportBeforeConversion && (held.Report == nil || held.Report.ID != reviewReceipt.ID || held.Report.Commit != head) {
		t.Fatalf("the original review did not stand at %s: %+v", head, held)
	}

	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	storetest.ActivateNamedMergeFixture(t, db)
	draft := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+issue.Key, "plan.md", initial+`
:::plan_task{#deliver merge_of="work"}
Merge the same reviewed pull.
:::

:::plan_task{#follow}
Use the work's report.
:::
`)
	if draft.Artifact.ID != document.ID || draft.Version.Number != 2 {
		t.Fatalf("expected the same plan's v2: %+v", draft)
	}
	selected := selectVersion(2, "explicit", workTask, reviewTask,
		map[string]any{"id": "deliver", "role": "merger", "merge_of": "work"},
		map[string]any{"id": "follow", "role": "documenter", "needs": []string{"work"}})
	if selected.MergeMode != "explicit" || selected.Tasks[0].BlockID != original.Tasks[0].BlockID ||
		selected.Tasks[1].BlockID != original.Tasks[1].BlockID {
		t.Fatalf("the explicit amendment changed retained occurrences or the selected delivery: %+v", selected)
	}
	if !reportBeforeConversion {
		slot := apitest.TaskSlotIn(t, f.Workflow(t), "review")
		if slot.Attempt != review.Attempt || slot.Ready || !slot.LaunchReady {
			t.Fatalf("conversion must allow the original reviewer to launch without offering a new take: %+v", slot)
		}
		reviewReceipt = f.ReportReview(t, review.Attempt, f.ConfirmAt(t, review.Attempt, reviewer, head), reviewer, "pass")
	}
	after := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the converted workflow as its daemon",
		f.Call(t, http.MethodGet, "/workflow", daemon, nil), http.StatusOK))
	deliver := apitest.TaskSlotIn(t, after, "deliver")
	if key := "generated/merger/1/" + work.Task; deliver.Key != key || !deliver.Ready || deliver.TakeRepository != repo {
		t.Fatalf("the daemon's delivery task did not keep its key %s, readiness and take repository %s: %+v", key, repo, deliver)
	}
	kept := apitest.TaskAttemptIn(t, after, review.Attempt)
	if !kept.PassStands || kept.Report == nil || kept.Report.ID != reviewReceipt.ID || kept.Report.Commit != head ||
		len(kept.Launches) != 1 || len(kept.Definition.DependencyInputs) != 0 {
		t.Fatalf("conversion revised or invalidated the original review: before %+v, after %+v", held, kept)
	}
	follow := take("follow")
	obtained := apitest.TaskAttemptIn(t, f.Workflow(t), follow.Attempt)
	want := report.TaskDependencyResult{Issue: issue.Key, TaskKey: work.Task, Attempt: work.Attempt, Repository: repo, Revision: head, Evidence: source.ID}
	if len(obtained.Definition.DependencyInputs) != 1 || obtained.Definition.DependencyInputs[0] != want {
		t.Fatalf("a fresh explicit attempt froze %+v, want its named result %+v", obtained.Definition.DependencyInputs, want)
	}
	const issueRepo = "acme/issue"
	f.ServeRepositoryRead(issueRepo)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(issue.Key), issueRepo)
	requireOutsideNamedMergerRepository(t, f, "deliver", deliver.Key, issueRepo, repo, head, number)
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestReportWithoutCommitReleasesWorktreeAtDefaultHead(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	const repo, base = apitest.SettlementRepo, apitest.LifecycleNextHead
	f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": base}})
	})
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", `:::plan_task{#research}
Read the existing contract.
:::

:::plan_task{#work workspace="worktree"}
Implement the reported contract.
:::
`)
	apitest.WantStatus(t, "select a worktree task after report-only research",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit",
			"tasks": []map[string]any{
				{"id": "research", "role": "researcher"},
				{"id": "work", "role": "implementer", "workspace": "worktree", "needs": []string{"research"}},
			},
		}), http.StatusOK)
	take := func(id string) report.TaskGrant {
		t.Helper()
		slot := apitest.TaskSlotIn(t, f.Workflow(t), id)
		return apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take "+id,
			f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, report.TaskTake{
				TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
			}), http.StatusOK))
	}
	research := take("research")
	if waiting := apitest.TaskSlotIn(t, f.Workflow(t), "work"); waiting.Ready || waiting.Attempt != "" {
		t.Fatalf("work bypassed the missing research report: %+v", waiting)
	}
	researcher := f.Worker(t, "session-worktree-research")
	result := f.ReportFor(t, research.Attempt, f.Confirm(t, research.Attempt, f.Team, researcher), researcher,
		report.Facts{Summary: "The contract requires an idempotent assignment."})
	ready := apitest.TaskSlotIn(t, f.Workflow(t), "work")
	if !ready.Ready || len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0].Evidence != result.ID ||
		ready.DependencyInputs[0].Revision != "" {
		t.Fatalf("the report-only prerequisite did not release its worktree consumer: %+v", ready)
	}
	work := take("work")
	worker := f.Worker(t, "session-worktree-consumer")
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the worktree on the repository's default head",
		f.Call(t, http.MethodPut, "/runs/"+work.Attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, work.Attempt), Repository: repo,
		}), http.StatusOK))
	if place := confirmed.Placement; place == nil || place.Repository != repo || place.Revision != base || place.PullRequest != 0 {
		t.Fatalf("report-only dependency selected checkout %+v, want %s at %s", place, repo, base)
	}
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestDeliveredNamedMergerDoesNotHoldTheNextChange(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const markdown = ":::plan_task{#work}\nImplement the work.\n:::\n\n" +
		":::plan_task{#review}\nCheck the work.\n:::\n\n" +
		":::plan_task{#deliver merge_of=\"work\"}\nDeliver the work.\n:::\n"
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", markdown)
	plan := uuid.NewString()
	tasks := []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		{"id": "deliver", "role": "merger", "merge_of": "work"},
	}
	selectPlan := func(version int) {
		t.Helper()
		apitest.WantStatus(t, "select the authored change",
			f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version, "merge_mode": "explicit", "tasks": tasks,
			}), http.StatusOK)
	}
	selectPlan(1)
	take := func(id string) string {
		t.Helper()
		slot := apitest.TaskSlotIn(t, f.Workflow(t), id)
		grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take authored "+id,
			f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, report.TaskTake{
				TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
			}), http.StatusOK))
		return grant.Attempt
	}
	observe := func(state, merge string) {
		t.Helper()
		now := time.Now()
		pull := apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
			BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
			State: state, MergeCommitSHA: merge, EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: repo,
		})
		if merge != "" {
			pull.MergedAt = &now
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, pull); err != nil {
			t.Fatal(err)
		}
	}
	observe("open", "")
	work := take("work")
	worker := f.Worker(t, "session-next-change-work")
	repoID, pullID := apitest.TestPullIDs(repo, number)
	f.ReportFor(t, work, f.ConfirmAt(t, work, worker, head), worker, report.Facts{
		Summary: "Implement the work", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
	})
	review := take("review")
	reviewer := f.Worker(t, "session-next-change-review")
	binding := f.ConfirmAt(t, review, reviewer, head)
	observe("merged", apitest.MergeCommit)
	defect := f.ReportFor(t, review, binding, reviewer, report.Facts{
		Summary: "Review found a defect in delivered work", Commit: head, Body: "{}", Verdict: "fail", FailedTasks: []string{"work"},
	})
	finished := f.Workflow(t)
	merger := apitest.TaskSlotIn(t, finished, "deliver")
	if merger.Attempt != "" || merger.DeliveryReady == nil || !*merger.DeliveryReady ||
		len(finished.Defects) != 1 || finished.Defects[0].Receipt != defect.ID || finished.Defects[0].Attempt != work {
		t.Fatalf("the fixture has no protected delivery without a merger attempt and exact recorded defect: merger %+v, defects %+v", merger, finished.Defects)
	}
	edit := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md",
		markdown+"\n:::plan_task{#fix fixes_defect=\""+defect.ID+"\"}\nFix the recorded defect.\n:::\n")
	if edit.Artifact.ID != doc.ID || edit.Version.Number != 2 {
		t.Fatalf("append the defect task to the same plan: %+v", edit)
	}
	tasks = append(tasks, map[string]any{"id": "fix", "role": "implementer", "fixes_defect": defect.ID})
	selectPlan(2)
	if fix := apitest.TaskSlotIn(t, f.Workflow(t), "fix"); !fix.Ready || fix.Attempt != "" {
		t.Fatalf("the protected merger with no attempt held the next change: %+v", fix)
	}
	take("fix")
}
