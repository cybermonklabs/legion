//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAnActivatedDispatchRefusesANewImplicitTaskPlan(t *testing.T) {
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	id := uuid.NewString()
	path := "/plans/" + id
	body := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "attests": []string{"work"}},
	}}
	type snapshot struct {
		NamedMergesActive bool              `json:"named_merges_active"`
		Plan              *model.PlanRecord `json:"plan"`
		Attempts          []json.RawMessage `json:"attempts"`
	}
	readSnapshot := func() snapshot {
		t.Helper()
		return apitest.DecodeBody[snapshot](t, apitest.WantStatus(t, "read the selected workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := readSnapshot()
	if !before.NamedMergesActive || before.Plan != nil {
		t.Fatalf("the activated fixture already selected work or does not advertise support: %+v", before)
	}
	response := rig.Call(t, http.MethodPut, path, rig.Daemon, body)
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.Database.Pool, rig.Issue.Key, id); err != nil || found {
		t.Fatalf("the refused write stored a plan: %+v, found=%t, err=%v", plan, found, err)
	}
	if refused := readSnapshot(); refused.Plan != nil || len(refused.Attempts) != 0 {
		t.Fatalf("the refused write selected work: %+v", refused)
	}

	body["merge_mode"] = "explicit"
	apitest.WantStatus(t, "select the same graph explicitly", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
	after := readSnapshot()
	if after.Plan == nil || after.Plan.ID != id || after.Plan.MergeMode != workflowstore.ExplicitMerges ||
		len(after.Plan.Tasks) != 2 || after.Plan.Tasks[0].ID != "work" || after.Plan.Tasks[1].ID != "review" {
		t.Fatalf("the explicit request did not select just the producer and reviewer: %+v", after.Plan)
	}
}

func TestEarlierDefaultPlanReplaysTheExplicitOwnerSelection(t *testing.T) {
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work}\nInspect the repository.\n:::\n")
	planID := uuid.NewString()
	apitest.WantStatus(t, "select a new owner plan with no merge tasks", rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit",
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
	}), http.StatusOK)
	defaultID := uuid.NewString()
	answer := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "answer an earlier daemon with the selected owner plan",
		rig.Call(t, http.MethodPut, "/plans/"+defaultID, rig.Daemon, map[string]any{
			"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "implementation", "role": "implementer"}},
		}), http.StatusOK))
	if answer.ID != planID || answer.MergeMode != workflowstore.ExplicitMerges || len(answer.Tasks) != 1 || answer.Tasks[0].ID != "work" {
		t.Fatalf("earlier default request returned %+v, want the selected explicit owner plan %s", answer, planID)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.Database.Pool, rig.Issue.Key, defaultID); err != nil || found {
		t.Fatalf("the earlier no-op request stored a default plan: %+v, found=%t, err=%v", plan, found, err)
	}
}

func TestEarlierWriterReceivesPlanInputForReplacingAMigratedSelection(t *testing.T) {
	db := storetest.OpenBeforeExplicitMergeUpgrade(t)
	tour := testserver.NewRouteTourOnStore(t, db)
	issue := tour.Issue(t)
	daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
	original, replacement := uuid.NewString(), uuid.NewString()
	tasks := []map[string]any{{"id": "work", "role": "implementer"}}
	apitest.WantStatus(t, "select the old default plan", rig.Call(t, http.MethodPut, "/plans/"+original, daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": tasks,
	}), http.StatusOK)
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	response := rig.Call(t, http.MethodPut, "/plans/"+replacement, daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": tasks,
	})
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	if _, reason := testserver.RefusalOf(t, response); !strings.Contains(reason, "cannot replace the selected merge graph") {
		t.Fatalf("the earlier writer received the wrong refusal: %s", response.Body)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), db.Pool, issue.Key, replacement); err != nil || found {
		t.Fatalf("the earlier writer stored a replacement plan: %+v, found=%t, err=%v", plan, found, err)
	}
	snapshot := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the retained migrated plan",
		rig.Call(t, http.MethodGet, "/workflow", daemon, nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != original || snapshot.Plan.Generation != 1 {
		t.Fatalf("the refused writer changed the migrated selection: %+v", snapshot.Plan)
	}
}

func TestExplicitCancellationOfLastMigratedTask(t *testing.T) {
	db := storetest.OpenBeforeExplicitMergeUpgrade(t)
	tour := testserver.NewRouteTourOnStore(t, db)
	issue := tour.Issue(t)
	daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
	document := apitest.UploadVersionsTo(t, rig.Handler, issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\" merges=\"true\"}\nBuild the obsolete guard.\n:::\n", "The obsolete guard is no longer needed.")
	planID := uuid.NewString()
	path := "/plans/" + planID
	apitest.WantStatus(t, "select the original owner plan on the earlier schema", rig.Call(t, http.MethodPut, path, daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
	}), http.StatusOK)
	old, err := workflowstore.NewestPlan(t.Context(), db.Pool, issue.Key)
	if err != nil || old == nil || old.Document == nil || len(old.Tasks) != 1 || old.MergeMode != "" {
		t.Fatalf("the migration must start with the original owner plan: %+v, %v", old, err)
	}
	source := old.Tasks[0].TaskKey()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	storetest.ActivateNamedMergeFixture(t, db)
	before, err := workflowstore.NewestPlan(t.Context(), db.Pool, issue.Key)
	if err != nil || before == nil || before.LegacyMergeSlots[source] == "" || before.MergeMode != "" {
		t.Fatalf("migration did not preserve the source and its generated delivery: %+v, %v", before, err)
	}
	legacyKey := before.LegacyMergeSlots[source]
	legacy := readTaskWorkflowOf(t, rig).SelectedTaskSlot(legacyKey)
	if legacy == nil || legacy.Attempt != "" {
		t.Fatalf("migration did not retain the unstarted generated slot %s: %+v", legacyKey, legacy)
	}
	input := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document, "version": 2, "tasks": []map[string]any{},
		"cancellations": []map[string]string{{"task": "work", "reason": "The obsolete guard is no longer needed."}},
	}
	untreated := rig.Call(t, http.MethodPut, path, daemon, input)
	apitest.RequireRefused(t, untreated, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, untreated); !strings.Contains(detail, "legacy write cannot change the converted merge graph") {
		t.Fatalf("an earlier writer must still receive the legacy graph refusal: %s", untreated.Body)
	}
	input["merge_mode"] = "explicit"
	answer := apitest.WantStatus(t, "cancel the last task with a compatible writer", rig.Call(t, http.MethodPut, path, daemon, input), http.StatusOK)
	selected := apitest.DecodeBody[model.PlanRecord](t, answer)
	if selected.ID != planID || selected.Version == nil || *selected.Version != 2 ||
		selected.Tasks == nil || len(selected.Tasks) != 0 || selected.MergeMode != workflowstore.ExplicitMerges {
		t.Fatalf("cancelled plan = %+v, want explicit version 2 with no selected tasks", selected)
	}
	replay := apitest.WantStatus(t, "replay the same explicit cancellation", rig.Call(t, http.MethodPut, path, daemon, input), http.StatusOK)
	if replay.Body.String() != answer.Body.String() {
		t.Fatalf("replay changed %s to %s", answer.Body, replay.Body)
	}
	stale := apitest.WithFields(input, map[string]any{"version": 1})
	earlier := rig.Call(t, http.MethodPut, path, daemon, stale)
	if earlier.Code == http.StatusBadRequest {
		apitest.RequireRefused(t, earlier, http.StatusBadRequest, "PLAN_INPUT")
		if _, detail := testserver.RefusalOf(t, earlier); !strings.Contains(detail, "which this plan version does not remove") {
			t.Fatalf("the earlier cancellation must be refused for the already removed task: %s", earlier.Body)
		}
	} else {
		apitest.RequireRefused(t, earlier, http.StatusConflict, "RUN_REPORT_CONFLICT")
	}
	take := report.TaskTake{
		TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: legacy.ReadinessRevision,
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(legacyKey)+"/take", daemon, take),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	snapshot := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read cancelled source and retired delivery",
		rig.Call(t, http.MethodGet, "/workflow", daemon, nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != planID || snapshot.Plan.Version == nil ||
		*snapshot.Plan.Version != 2 || len(snapshot.Plan.Tasks) != 0 {
		t.Fatalf("the refused writes changed the selected version: %+v", snapshot.Plan)
	}
	if !slices.ContainsFunc(snapshot.Tasks, func(slot report.TaskSlot) bool {
		return slot.Key == source && slot.Cancelled && !slot.Ready && !slot.LaunchReady
	}) {
		t.Fatalf("the cancelled authored slot %s lost its history: %+v", source, snapshot.Tasks)
	}
	var recorded bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (
			select from workflow_task_slots where issue_key = $1 and task_key = $2 and attempt is null and result_attempt is null
		)`, issue.Key, legacyKey).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("the unstarted legacy slot %s did not retain its stored identity: %t (%v)", legacyKey, recorded, err)
	}
}

func TestExplicitPlanRefusesAttestingAMerger(t *testing.T) {
	rig := testserver.NewActivatedTaskWorkflowRig(t)
	planID := uuid.NewString()
	response := rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
		"source": "default", "generation": 1, "merge_mode": "explicit", "tasks": []map[string]any{
			{"id": "work", "role": "implementer"},
			{"id": "deliver", "role": "merger", "merge_of": "work"},
			{"id": "check", "role": "reviewer", "attests": []string{"deliver"}},
		},
	})
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, response); !strings.Contains(detail, "check") || !strings.Contains(detail, "deliver") {
		t.Fatalf("the refusal must name the checker and merger: %q", detail)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.Database.Pool, rig.Issue.Key, planID); err != nil || found {
		t.Fatalf("the refused attestation was recorded: %+v, found=%t, err=%v", plan, found, err)
	}
}

func TestConvertedLegacyMergerExposesDeliveryWithoutAnAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		protected bool
		delivered bool
	}{
		{name: "protected", protected: true, delivered: true},
		{name: "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.OpenBeforeExplicitMergeUpgrade(t)
			tour := testserver.NewRouteTourOnStore(t, db)
			issue := tour.Issue(t)
			project := core.LegionProjectOfForTest(issue.Key)
			daemon := testserver.OutageByItsDaemon(t, tour, project, nil).As
			rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
			rig.HoldSettlementRepository(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}

			const workKey, mergeKey = "default/work", "generated/merger/1/default/work"
			const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
			const merged = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			observePull := func(state, merge string) {
				t.Helper()
				now := time.Now()
				observation := apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue.Key, BaseRef: "main",
					IssueKey: &issue.Key, AttributionSource: "branch", AttributionComplete: true, VerifiedHeadRepository: repo,
					State: state, MergeCommitSHA: merge, EventAt: &now, CheckedAt: &now,
				})
				if merge != "" {
					observation.MergedAt = &now
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), db.Pool, api.ServerDepsForTest(f.Served).Events, observation); err != nil {
					t.Fatal(err)
				}
			}
			observePull("open", "")
			tasks := []map[string]any{
				{"id": "work", "role": "implementer"},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
			}
			rig.SetPlan(t, tasks...)

			work := f.Take(t, "work", f.Team)
			worker := f.Worker(t, "session-legacy-implementer")
			binding := f.ConfirmAt(t, work, worker, head)
			repoID, pullID := apitest.TestPullIDs(repo, number)
			facts := report.Facts{
				Summary: "Implementation finished.", Body: "{}", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
			}
			receipt := f.ReportFor(t, work, binding, worker, facts)
			var finalizationID string
			readFinalization := func() string {
				t.Helper()
				var id string
				if err := db.Pool.QueryRow(t.Context(), `select min(id)::text from events
					where issue_key = $1 and type = $2 and payload @> jsonb_build_object(
						'repository', $3::text, 'number', $4::int, 'head', $5::text, 'merge', $6::text, 'protected', true)
					having count(*) = 1`,
					issue.Key, delivery.FinalizedEventType, repo, number, head, merged).Scan(&id); err != nil {
					t.Fatalf("read the protected finalization of the reported pull: %v", err)
				}
				return id
			}
			if tc.protected {
				review := f.Take(t, "review", f.Team)
				reviewer := f.Worker(t, "session-legacy-reviewer")
				f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "pass")
				merger := apitest.TaskSlotIn(t, f.Workflow(t), mergeKey)
				if merger.Key != mergeKey || !merger.Ready || merger.Attempt != "" {
					t.Fatalf("legacy review left the wrong generated merger: %+v", merger)
				}
				observePull("merged", merged)
				finalizationID = readFinalization()
			}

			snapshot := func() report.IssueWorkflowSnapshot {
				t.Helper()
				return apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected workflow",
					f.Call(t, http.MethodGet, "/workflow", daemon, nil), http.StatusOK))
			}
			before := snapshot()
			if before.Plan == nil || len(before.Plan.Tasks) != len(tasks) {
				t.Fatalf("legacy snapshot did not select the original tasks: %+v", before.Plan)
			}
			if err := db.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			after := snapshot()
			if after.Plan == nil || after.Plan.ID != before.Plan.ID || len(after.Plan.Tasks) != len(tasks)+1 ||
				!slices.ContainsFunc(after.Plan.Tasks, func(task report.PlanTask) bool {
					return task.ID == mergeKey && task.BlockID == mergeKey && task.Role == "merger" && task.MergeOf == "work"
				}) {
				t.Fatalf("converted plan did not keep %s as the selected merger of work: %+v", mergeKey, after.Plan)
			}
			sourceIndex := slices.IndexFunc(after.Tasks, func(slot report.TaskSlot) bool { return slot.ID == "work" })
			if sourceIndex < 0 {
				t.Fatal("converted snapshot lost the source slot")
			}
			source := after.Tasks[sourceIndex]
			if source.Key != workKey || source.DeliveryReady == nil || *source.DeliveryReady != tc.delivered {
				t.Fatalf("source slot = %+v, want %s with delivery_ready=%t", source, workKey, tc.delivered)
			}
			if len(after.Attempts) != len(before.Attempts) ||
				slices.ContainsFunc(after.Attempts, func(attempt report.TaskAttempt) bool { return attempt.TaskKey == mergeKey }) {
				t.Fatalf("conversion changed the attempt count from %d or added a merger attempt: %+v", len(before.Attempts), after.Attempts)
			}
			workIndex := slices.IndexFunc(after.Attempts, func(attempt report.TaskAttempt) bool { return attempt.ID == work })
			if workIndex < 0 || after.Attempts[workIndex].TaskKey != workKey {
				t.Fatalf("converted snapshot lost attempt %s of %s: %+v", work, workKey, after.Attempts)
			}
			result := after.Attempts[workIndex].Report
			if result == nil || result.ID != receipt.ID || !result.Facts.SameAs(receipt.Facts) {
				t.Fatalf("conversion changed the source report: before %+v, after %+v", receipt, result)
			}
			if len(after.PullRequests) != 1 {
				t.Fatalf("conversion changed the reported pull %s#%d: %+v", repo, number, after.PullRequests)
			}
			pull := after.PullRequests[0]
			if pull.Repository != repo || pull.Number != number || pull.Head != head {
				t.Fatalf("conversion changed the reported pull identity: %+v", pull)
			}
			if tc.protected {
				if pull.State != "merged" || !pull.Protected || pull.Merge != merged || readFinalization() != finalizationID {
					t.Fatalf("conversion changed protected delivery %s: %+v", merged, pull)
				}
			} else if pull.State != "open" || pull.Merge != "" {
				t.Fatalf("conversion recorded delivery for an open pull: %+v", pull)
			}

			mergeIndex := slices.IndexFunc(after.Tasks, func(slot report.TaskSlot) bool { return slot.ID == mergeKey })
			if !tc.delivered {
				if mergeIndex >= 0 {
					t.Fatalf("pending merger appeared runnable or delivered: %+v", after.Tasks[mergeIndex])
				}
				return
			}
			if mergeIndex < 0 {
				t.Fatalf("workflow hides delivered selected merger %s", mergeKey)
			}
			merger := after.Tasks[mergeIndex]
			if merger.Key != mergeKey || merger.Serves == nil || *merger.Serves != workKey ||
				merger.DeliveryReady == nil || !*merger.DeliveryReady ||
				merger.Attempt != "" || merger.Ready || merger.LaunchReady || merger.ClosedAt != nil {
				t.Fatalf("converted merger changed its source, delivery, or custody: %+v", merger)
			}
			if tc.protected {
				close := testserver.CloseRig{RouteTour: tour, Project: project, Issue: issue.Key, Daemon: daemon}
				testserver.WantClosed(t, close.Close(t, daemon, uuid.NewString(), int(after.Revision)), core.CloseOutcomeClosedForTest)
			}
		})
	}
}
