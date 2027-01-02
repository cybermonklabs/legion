//go:build testhooks

package workflow_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

// R16 and v-work-disposition: the owner cancels a running implementation
// before its worker reports. Dispatch verifies the archival tag, then records
// it on the original slot only when it names the repository of the attempt's
// confirmed launch. The original slot, attempt and launch keep their identity,
// and a replay of the same cancellation changes nothing.
func TestRunningTaskCancellationRetainsVerifiedArchiveBeforeReport(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	for _, tc := range []struct {
		name, repo, refusal string
		placementOnly       bool
		unrelatedTask       bool
		wrongTag            bool
		withoutArchive      bool
	}{
		{name: "verified", repo: apitest.DispositionRepo},
		{name: "no-archive-submitted", repo: apitest.DispositionRepo, withoutArchive: true},
		{name: "wrong-repository", repo: otherRepo, refusal: "does not match the confirmed launch repository"},
		{name: "no-worker-bound", repo: apitest.DispositionRepo, placementOnly: true, refusal: "has no confirmed producing launch"},
		{name: "unrelated-task", repo: apitest.DispositionRepo, unrelatedTask: true, refusal: "does not name a task this plan removes"},
		{name: "wrong-tag", repo: apitest.DispositionRepo, wrongTag: true, refusal: "does not reach task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), otherRepo)
			const gate = ":::plan_task{#gate}\nReview the remaining work.\n:::\n"
			const mayCancel = ":::plan_task{#obsolete}\nOriginal implementation.\n:::\n\n" + gate
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", mayCancel, gate)
			plan := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			original := map[string]any{"id": "obsolete", "role": "implementer", "merges": false}
			apitest.WantStatus(t, "select the plan with the original task", rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []map[string]any{original, kept},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			task := apitest.TaskSlotIn(t, read(), "obsolete")
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, task, team)
			launch := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				Repository: apitest.DispositionRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
			if !tc.placementOnly {
				launch.Session = rig.Worker(t, "session-running-implementation-before-report").Token
			}
			apitest.WantStatus(t, "confirm placement for the original attempt", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, launch), http.StatusOK)
			before := read()
			active := apitest.TaskAttemptIn(t, before, attempt)
			if l := active.LatestLaunch(); !active.Current || active.Report != nil || l == nil || l.Session != launch.Session ||
				l.Placement == nil || l.Placement.Repository != apitest.DispositionRepo || l.Placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("test needs the original unreported launch in %s: %+v", apitest.DispositionRepo, active)
			}
			const tag = "legion-cancelled/17a0e8ee92d9485b8a47abe19f441c21/" + apitest.LifecycleNextHead
			tip := apitest.LifecycleNextHead
			var comparisons atomic.Int32
			if tc.wrongTag {
				tip = apitest.TaskWorkflowHead
				rig.Github.Answer(http.MethodGet, "/repos/"+tc.repo+"/compare/"+apitest.LifecycleNextHead+"..."+tip, func(w http.ResponseWriter, _ *http.Request) {
					comparisons.Add(1)
					fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, apitest.TaskWorkflowHead)
				})
			}
			reads := serveTaskArchiveTag(t, rig, tc.repo, tag, tip)
			archive := workflowstore.TaskArchive{Task: task.Key, Repository: tc.repo, Tag: tag, Commit: apitest.LifecycleNextHead}
			if tc.unrelatedTask {
				archive.Task = apitest.TaskSlotIn(t, before, "gate").Key
			}
			const reason = "Stop the obsolete implementation without losing its pushed changes."
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2,
				"tasks":         []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": reason}},
			}
			var wantArchive *workflowstore.TaskArchive
			if !tc.withoutArchive {
				input["archives"] = []workflowstore.TaskArchive{archive}
				wantArchive = &archive
			}
			answer := rig.Call(t, http.MethodPut, plan, rig.Daemon, input)
			if (reads.Load() > 0) != !tc.withoutArchive {
				t.Fatalf("Dispatch made %d remote tag reads, archive submitted: %t", reads.Load(), !tc.withoutArchive)
			}
			if tc.wrongTag && comparisons.Load() == 0 {
				t.Fatal("Dispatch did not compare the retained revision with the remote tag")
			}
			after := read()
			if tc.refusal != "" {
				apitest.WantStatus(t, "refuse the submitted archive", answer, http.StatusBadRequest)
				if code, text := testserver.RefusalOf(t, answer); code != apicode.PlanInput.Name() || !strings.Contains(text, tc.refusal) {
					t.Fatalf("archive refusal = %s %q, want PlanInput with %q", code, text, tc.refusal)
				}
				selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil || selected == nil || selected.Document == nil || selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal changed the selected plan or workflow: selected=%+v, err=%v", selected, err)
				}
				return
			}
			first := apitest.WantStatus(t, "cancel the original task", answer, http.StatusOK).Body.String()
			selected := apitest.DecodeBody[model.PlanRecord](t, answer)
			if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "gate" {
				t.Fatalf("selected plan = %+v, want version 2 with only the gate", selected)
			}
			tagReads := reads.Load()
			for _, label := range []string{"cancel the original task", "replay the same cancellation"} {
				if label != "cancel the original task" {
					again := apitest.WantStatus(t, label, rig.Call(t, http.MethodPut, plan, rig.Daemon, input), http.StatusOK).Body.String()
					if again != first || reads.Load() != tagReads {
						t.Fatalf("%s answered %s after %d more tag reads, want the original answer %s and no read",
							label, again, reads.Load()-tagReads, first)
					}
					after = read()
				}
				cancelled := apitest.TaskSlotIn(t, after, "obsolete")
				if !cancelled.Cancelled || cancelled.Key != task.Key || cancelled.Attempt != attempt || cancelled.CancelReason == nil || *cancelled.CancelReason != reason {
					t.Fatalf("%s: cancelled task lost its original identity or reason: %+v", label, cancelled)
				}
				if !reflect.DeepEqual(cancelled.Archive, wantArchive) {
					t.Fatalf("%s: cancelled running task recorded archive %+v, want %+v", label, cancelled.Archive, wantArchive)
				}
				var stored *workflowstore.TaskArchive
				var storedAttempt string
				var storedCancelled bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select archive, coalesce(attempt::text, ''), cancelled from workflow_task_slots
					where issue_key = $1 and task_key = $2`, rig.Issue.Key, task.Key).Scan(&stored, &storedAttempt, &storedCancelled); err != nil ||
					!reflect.DeepEqual(stored, wantArchive) || storedAttempt != attempt || !storedCancelled {
					t.Fatalf("%s: slot row of %s holds archive %+v, attempt %q, cancelled %t; want %+v, %q, true (%v)",
						label, task.Key, stored, storedAttempt, storedCancelled, wantArchive, attempt, err)
				}
				a := apitest.TaskAttemptIn(t, after, attempt)
				if a.Current || a.Report != nil || a.PassStands || a.Delivered || len(after.Attempts) != len(before.Attempts) {
					t.Fatalf("%s: cancellation replaced the original attempt or created result evidence: %+v", label, a)
				}
				l := a.LatestLaunch()
				if len(a.Launches) != 1 || l == nil || l.Number != 1 || l.Session != launch.Session || l.Placement == nil ||
					l.Placement.Repository != apitest.DispositionRepo || l.Placement.Revision != apitest.TaskWorkflowHead ||
					wantArchive != nil && !strings.EqualFold(wantArchive.Repository, l.Placement.Repository) {
					t.Fatalf("%s: the archived launch lost its identity: %+v, archive %+v", label, a.Launches, wantArchive)
				}
			}
		})
	}
}

func TestEmptyTaskPlanCancellationCannotReplaceAnotherArtifact(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const task = ":::plan_task{#obsolete role=\"implementer\"}\nImplement the obsolete guard.\n:::\n"
	const remaining = "Retain the original task's work."
	original := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "first-plan.md", task, task+"\nOriginal plan.", remaining, task)
	replacement := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "second-plan.md", remaining, task, remaining)
	const planID = "4e6024fc-b622-48d7-943c-cb63fad9224b"
	plan := "/plans/" + planID
	taskDefinitions := []map[string]any{{"id": "obsolete", "role": "implementer", "merges": false}}
	input := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": original, "version": 1, "tasks": taskDefinitions,
	}
	apitest.WantStatus(t, "select the original plan", rig.Call(t, http.MethodPut, plan, rig.Daemon, input), http.StatusOK)
	input["artifact_id"], input["version"] = replacement, 2
	apitest.WantStatus(t, "select a different plan document with the same task ID", rig.Call(t, http.MethodPut, plan, rig.Daemon, input), http.StatusOK)
	before := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the replacement plan",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	slotIndex := slices.IndexFunc(before.Tasks, func(slot report.TaskSlot) bool {
		return slot.ID == "obsolete" && !slot.Cancelled
	})
	if before.Plan == nil || before.Plan.ID != planID || before.Plan.Generation != 1 ||
		before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != replacement ||
		before.Plan.Version == nil || *before.Plan.Version != 2 || slotIndex < 0 {
		t.Fatalf("the replacement document must have its own current task: %+v, %+v", before.Plan, before.Tasks)
	}

	t.Logf("Selected plan %s generation %d version %d with task key %s",
		before.Plan.ID, before.Plan.Generation, *before.Plan.Version, before.Tasks[slotIndex].Key)
	for _, tc := range []struct {
		name, artifact, refusal string
		version                 int
	}{
		{"earlier version of the selected document", replacement, "must be newer than the selected version 2", 1},
		{"newer version of another document", original, "cancellation names document " + original + ", and the selected plan uses " + replacement, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": tc.artifact, "version": tc.version, "tasks": []map[string]any{},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": "Retain the original plan's work."}},
			})
			apitest.RequireRefused(t, answer, http.StatusConflict, apicode.RunReportConflict.Name())
			if _, detail := testserver.RefusalOf(t, answer); !strings.Contains(detail, tc.refusal) {
				t.Fatalf("wrong stale cancellation refusal: %s, want %q", answer.Body, tc.refusal)
			}
			after := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected plan after refusal",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			if !reflect.DeepEqual(after.Plan, before.Plan) || !reflect.DeepEqual(after.Tasks, before.Tasks) {
				t.Fatalf("the cancellation changed the replacement plan or task: %+v, %+v", after.Plan, after.Tasks)
			}
		})
	}
	cancel := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": replacement, "version": 3, "tasks": []map[string]any{},
		"cancellations": []map[string]string{{"task": "obsolete", "reason": "Retain the original plan's work."}},
	}
	first := apitest.WantStatus(t, "cancel the same task from the selected document", rig.Call(t, http.MethodPut, plan, rig.Daemon, cancel), http.StatusOK)
	selected := apitest.DecodeBody[model.PlanRecord](t, first)
	if selected.ArtifactID == nil || *selected.ArtifactID != replacement || selected.Version == nil || *selected.Version != 3 ||
		selected.Tasks == nil || len(selected.Tasks) != 0 {
		t.Fatalf("the matching document did not cancel its task: %+v", selected)
	}
	input["artifact_id"], input["version"] = original, 4
	apitest.WantStatus(t, "select the next authored document", rig.Call(t, http.MethodPut, plan, rig.Daemon, input), http.StatusOK)
	replay := apitest.WantStatus(t, "replay the exact cancellation after another selection", rig.Call(t, http.MethodPut, plan, rig.Daemon, cancel), http.StatusOK)
	held, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if first.Body.String() != replay.Body.String() || err != nil || held == nil || held.Document == nil ||
		held.Document.ArtifactID != original || held.Document.Version != 4 || len(held.Tasks) != 1 {
		t.Fatalf("replay changed the saved answer or newer selection: %+v (%v), answer %s", held, err, replay.Body)
	}
}

func TestLastTaskCancellationRechecksTheSelectedArtifactAfterArchiveRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = apitest.DispositionRepo
	const task = ":::plan_task{#obsolete role=\"implementer\"}\nImplement the obsolete guard.\n:::\n"
	const moved = ":::plan_task{#moved role=\"implementer\"}\nImplement the obsolete guard.\n:::\n"
	const reason = "Retain the obsolete guard's work."
	original := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "first-plan.md", task, task+"\nOne.", task+"\nTwo.", reason)
	replacement := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "second-plan.md", task, moved, task, reason)
	const planID = "cc2bf7d0-4cb5-4e13-8a44-5e57b1ccb898"
	path := "/plans/" + planID
	selectTask := func(label, doc string, version int, task, from string) {
		t.Helper()
		input := map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": version,
			"tasks": []map[string]any{{"id": task, "role": "implementer", "merges": false}},
		}
		if from != "" {
			input["transfers"] = []report.PlanTaskTransfer{{Task: from, Binding: task}}
		}
		apitest.WantStatus(t, label, rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK)
	}
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	selectTask("select the plan before starting cancellation", original, 1, "obsolete", "")
	slot := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "obsolete")
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, slot, team)
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	head := origin.Commit(t, work, origin.SHA("main"), "Save the work to retain", map[string]string{"work.txt": "original\n"})
	tip := origin.Commit(t, work, head, "Retain the work in the archive", map[string]string{"archive.txt": "retained\n"})
	const tag = "legion-cancelled/obsolete"
	origin.Git(t, work, "push", "origin", tip+":refs/tags/"+tag)
	base := origin.Git(t, work, "merge-base", head, tip)
	if base != head || tip == head {
		t.Fatalf("the archive tip %s must be a descendant of %s, got merge base %s", tip, head, base)
	}
	worker := rig.Worker(t, "session-cancellation-archive-race")
	apitest.WantStatus(t, "confirm the original worker's launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
		TeamRun: team, BindingID: uuid.NewString(), Session: worker.Token, Repository: repo,
		Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
	}), http.StatusOK)
	readTag := serveTaskArchiveTag(t, rig, repo, tag, tip)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(release) })
	defer releaseRead()
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+head+"..."+tip, func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
			fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, base)
		case <-r.Context().Done():
		}
	})
	cancel := func(doc string) map[string]any {
		return map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": 4, "tasks": []any{},
			"cancellations": []report.PlanTaskCancellation{{Task: "obsolete", Reason: reason}},
			"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: head}},
		}
	}
	request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, cancel(original))
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.Serve(request) }()
	testwait.Receive(t, "the original cancellation's archive comparison before the owner lock", entered)
	selectTask("select the replacement document and transfer the same slot", replacement, 2, "moved", "obsolete")
	selectTask("retain the original authored ID and task key in the replacement", replacement, 3, "obsolete", "moved")
	before := readTaskWorkflowOf(t, rig)
	changed := apitest.TaskSlotIn(t, *before, "obsolete")
	if before.Plan == nil || before.Plan.ID != planID || before.Plan.Generation != 1 || before.Plan.Document == nil ||
		before.Plan.Document.ArtifactID != replacement || before.Plan.Document.Version != 3 ||
		changed.Key != slot.Key || changed.Attempt != attempt || changed.Cancelled {
		t.Fatalf("the competing selection must change the artifact and retain the task and attempt: plan %+v, slot %+v", before.Plan, changed)
	}
	select {
	case early := <-answer:
		t.Fatalf("the original cancellation answered before completing archive verification: HTTP %d %s", early.Code, early.Body)
	default:
	}
	releaseRead()
	result := testwait.Receive(t, "the original cancellation after competing selection", answer)
	apitest.RequireRefused(t, result, http.StatusConflict, apicode.RunReportConflict.Name())
	if _, detail := testserver.RefusalOf(t, result); !strings.Contains(detail, "cancellation names document "+original+", and the selected plan uses "+replacement) {
		t.Fatalf("the refusal must name both artifacts: HTTP %d %s", result.Code, result.Body)
	}
	after := readTaskWorkflowOf(t, rig)
	if readTag.Load() != 1 || !reflect.DeepEqual(before.Plan, after.Plan) ||
		!reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) {
		t.Fatalf("the refused cancellation must retain the competing selection and original launch: %+v", after)
	}
	t.Logf("Cancellation version 4 of %s lost to selected document %s at version 3, with the same plan %s and task %s", original, replacement, planID, slot.Key)
	apitest.WantStatus(t, "cancel the same task at version 4 of the selected artifact",
		rig.Call(t, http.MethodPut, path, rig.Daemon, cancel(replacement)), http.StatusOK)
}

func TestCancellationOfLastTaskRetainsItsBoundPullBeforeAReport(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsBoundPull(t, "")
}

func TestCancellationOfLastTaskRetainsPreviouslyBoundPullBeforeAReport(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsBoundPull(t, "implementer")
}

func TestCancellationKeepsTheBoundPullAfterAnAuthoredRoleEdit(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsBoundPull(t, "reviewer")
}

func TestCancellationOfBoundReviewerDoesNotNeedAnImplementationArchive(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = apitest.DispositionRepo, 73
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	const reason = "The review is no longer needed."
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#review role=\"reviewer\"}\nReview this existing pull request.\n:::\n", reason)
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select a review of an existing pull", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "review", "role": "reviewer", "repository": repo, "pull_request": pull, "merges": false}},
	}), http.StatusOK)
	before := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "review")
	apitest.WantStatus(t, "cancel the review without archiving the work it would review", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
		"cancellations": []map[string]string{{"task": "review", "reason": reason}},
	}), http.StatusOK)
	after := readTaskWorkflowOf(t, rig).Slot(before.Key)
	if after == nil || !after.Cancelled || after.Archive != nil {
		t.Fatalf("the cancelled review acquired an implementation archive: %+v", after)
	}
}

func checkCancellationKeepsBoundPull(t *testing.T, revisedRole string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = apitest.DispositionRepo, 73
	const tag, siblingTag = "cancelled-bound-pull", "unrelated-sibling"
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.SHA("main")
	head := origin.Commit(t, work, base, "Bound pull work", map[string]string{"work.txt": "bound pull\n"})
	sibling := origin.Commit(t, work, base, "Unrelated work", map[string]string{"sibling.txt": "unrelated\n"})
	const branch = "refs/heads/bound-work"
	origin.Git(t, work, "push", "origin", head+":"+branch, head+":refs/tags/"+tag, sibling+":refs/tags/"+siblingTag)
	if common := origin.Git(t, work, "merge-base", head, sibling); common != base || head == sibling {
		t.Fatalf("the bound head %s and sibling %s must be distinct children of %s, got merge base %s", head, sibling, base, common)
	}
	for ref, commit := range map[string]string{branch: head, "refs/tags/" + tag: head, "refs/tags/" + siblingTag: sibling} {
		if got := origin.Git(t, work, "ls-remote", "--exit-code", "--refs", "origin", ref); got != commit+"\t"+ref {
			t.Fatalf("remote %s = %q, want %s", ref, got, commit)
		}
	}
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, head, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	const taskText = ":::plan_task{#work role=\"implementer\"}\nComplete this open pull request.\n:::\n"
	const obsolete = "The change is now obsolete."
	versions := []string{taskText, obsolete}
	if revisedRole != "" {
		revisedText := strings.Replace(taskText, `role="implementer"`, fmt.Sprintf(`role=%q`, revisedRole), 1)
		versions = []string{taskText, revisedText + "\nContinue in the same slot without an explicit pull reference.", obsolete}
	}
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", versions...)
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select the task bound to an open pull", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}},
	}), http.StatusOK)
	before := readTaskWorkflowOf(t, rig)
	slot := apitest.TaskSlotIn(t, *before, "work")
	if revisedRole != "" {
		apitest.WantStatus(t, "save a new definition for the same task without its pull request field", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": 2,
			"tasks": []map[string]any{{"id": "work", "role": revisedRole, "repository": repo, "merges": false}},
		}), http.StatusOK)
		before = readTaskWorkflowOf(t, rig)
		saved := before.Plan.TaskByKey(slot.Key)
		if next := apitest.TaskSlotIn(t, *before, "work"); next.Key != slot.Key ||
			saved == nil || saved.PullRequest != 0 || saved.Role != revisedRole {
			t.Fatalf("editing the pull field must leave the same selected task slot: %+v, plan %+v", next, before.Plan)
		}
	}
	var bound bool
	err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_task_pull_requests
		where issue_key = $1 and task_key = $2 and repo = $3 and number = $4)`, rig.Issue.Key, slot.Key, repo, pull).Scan(&bound)
	if err != nil || !bound || slot.Attempt != "" {
		t.Fatalf("the selected task must hold a repository-bound pull before any worker reported: %+v, bound %t (%v)", slot, bound, err)
	}
	input := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": len(versions), "tasks": []any{},
		"cancellations": []map[string]string{{"task": "work", "reason": obsolete}},
	}
	missing := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
	apitest.RequireRefused(t, missing, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, missing); !strings.Contains(detail, head) ||
		!strings.Contains(detail, "verified remote archive") {
		t.Fatalf("the refusal must name the unreported head and required archive: %s", missing.Body)
	}
	siblingReads := serveTaskArchiveTag(t, rig, repo, siblingTag, sibling)
	repositoryID, pullID := apitest.TestPullIDs(repo, pull)
	serveTaskArchivePullHead(rig, repo, pull, repositoryID, pullID, head)
	input["archives"] = []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: siblingTag, Commit: sibling}}
	other := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
	apitest.RequireRefused(t, other, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, other); !strings.Contains(detail, head) ||
		!strings.Contains(detail, "needs its verified remote archive") || siblingReads.Load() != 1 {
		t.Fatalf("the real tag %s reaches its submitted sibling %s, but must not archive bound head %s: HTTP %d %s (%d tag reads)",
			siblingTag, sibling, head, other.Code, other.Body, siblingReads.Load())
	}
	t.Logf("Dispatch read remote tag %s at submitted sibling %s once, then refused because %s#%d is bound to %s: %s",
		siblingTag, sibling, repo, pull, head, other.Body)
	unchanged := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, unchanged.Plan) || !reflect.DeepEqual(before.Tasks, unchanged.Tasks) ||
		!reflect.DeepEqual(before.Attempts, unchanged.Attempts) {
		t.Fatalf("refusing the missing and unrelated archives changed the workflow: %+v", unchanged)
	}
	reads := serveTaskArchiveTag(t, rig, repo, tag, head)
	verified := workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: tag, Commit: head}
	input["archives"] = []workflowstore.TaskArchive{verified}
	first := apitest.WantStatus(t, "archive the unreported bound head", rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK)
	replay := apitest.WantStatus(t, "replay the cancellation of the bound task", rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK)
	after := readTaskWorkflowOf(t, rig)
	got := apitest.TaskSlotIn(t, *after, "work")
	remote, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, pull)
	if first.Body.String() != replay.Body.String() || reads.Load() != 1 ||
		!got.Cancelled || got.Key != slot.Key || got.Archive == nil || *got.Archive != verified ||
		len(after.Attempts) != len(before.Attempts) || err != nil || remote.State != "open" || remote.Head != head {
		t.Fatalf("cancellation must retain the exact pull head and history with one remote tag read: %+v, %+v (%v), %d", got, remote, err, reads.Load())
	}
	t.Logf("Cancellation archived exact bound head %s at remote tag %s on task %s and replayed without another tag read", head, tag, slot.Key)
}

// TestCancellationArchiveOfABoundTaskMustNameItsHead cancels a task bound to an open pull before any
// report, with a verified tag that reaches the pull's head but an archive that names an older commit.
// Dispatch refuses the archive, names the head it must keep, and leaves the plan and the task as they were.
func TestCancellationArchiveOfABoundTaskMustNameItsHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = apitest.DispositionRepo, 73
	const head, older = apitest.LifecycleNextHead, apitest.TaskWorkflowHead
	const tag = "cancelled-bound-pull"
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, head, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	const obsolete = "The change is now obsolete."
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\"}\nComplete this open pull request.\n:::\n", obsolete)
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select the task bound to an open pull", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}},
	}), http.StatusOK)
	before := readTaskWorkflowOf(t, rig)
	slot := apitest.TaskSlotIn(t, *before, "work")
	reads := serveTaskArchiveTag(t, rig, repo, tag, head)
	var comparisons atomic.Int32
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+older+"..."+head, func(w http.ResponseWriter, _ *http.Request) {
		comparisons.Add(1)
		fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, older)
	})
	repositoryID, pullID := apitest.TestPullIDs(repo, pull)
	serveTaskArchivePullHead(rig, repo, pull, repositoryID, pullID, head)
	answer := rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
		"cancellations": []map[string]string{{"task": "work", "reason": obsolete}},
		"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: older}},
	})
	if answer.Code != http.StatusBadRequest || reads.Load() != 1 || comparisons.Load() == 0 {
		t.Fatalf("an archive of older commit %s must be refused for bound head %s after one tag read and a comparison: HTTP %d %s (%d tag reads, %d comparisons)",
			older, head, answer.Code, answer.Body, reads.Load(), comparisons.Load())
	}
	if code, text := testserver.RefusalOf(t, answer); code != apicode.PlanInput.Name() ||
		!strings.Contains(text, "exact bound revision") || !strings.Contains(text, head) {
		t.Fatalf("archive refusal = %s %q, want PlanInput for an exact bound revision that names head %s", code, text, head)
	}
	after := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) ||
		!reflect.DeepEqual(before.Attempts, after.Attempts) {
		t.Fatalf("refusing the archive of an older commit changed the workflow: %+v", after)
	}
}

func TestCancellationOfAnUnreportedBoundTaskNeedsDispositionBesideAnotherTask(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "closed", "merged"} {
		t.Run(state, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const repo, pull = apitest.DispositionRepo, 73
			repositoryID, pullID := apitest.TestPullIDs(repo, pull)
			origin := mergewindowtest.NewOrigin(t)
			work := origin.Clone(t)
			base := origin.SHA("main")
			head := origin.Commit(t, work, base, "Implement bound work", map[string]string{"bound-work": "retained\n"})
			const branch = "refs/heads/legion/work"
			origin.Git(t, work, "push", "origin", head+":"+branch)
			if got := origin.Git(t, work, "ls-remote", "origin", branch); got != head+"\t"+branch {
				t.Fatalf("the original pull branch did not publish %s: %s", head, got)
			}
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.SeedExec(t, rig.Database, "record the protected base",
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				 values ($1, 'main', $2, '{}', now())`, repo, base)
			apitest.WriteHead(t, rig.Database, repo, pull, head, "open", rig.Issue.Key)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			const remaining = ":::plan_task{#keep}\nReview the other work.\n:::\n"
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#work}\nImplement the bound work.\n:::\n\n"+remaining, remaining)
			keep := map[string]any{"id": "keep", "role": "reviewer"}
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select a bound implementation and a remaining task", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}, keep},
			}), http.StatusOK)
			if state != "open" {
				now := time.Now()
				var merge string
				var mergedAt *time.Time
				if state == "merged" {
					origin.Git(t, work, "switch", "--detach", base)
					origin.Git(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
						"merge", "--no-ff", "-m", "Land bound work", head)
					merge = origin.Git(t, work, "rev-parse", "HEAD")
					origin.Git(t, work, "push", "origin", merge+":refs/heads/main")
					mergedAt = &now
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: head, HeadRef: "legion/work", BaseRef: "main",
					IssueKey: &rig.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: repo,
					PullRepositoryID: repositoryID, PullRequestID: pullID, State: state,
					MergeCommitSHA: merge, MergedAt: mergedAt, EventAt: &now, CheckedAt: &now,
				}); err != nil {
					t.Fatalf("record original pull %s: %v", state, err)
				}
				if state == "merged" && apitest.CountRows(t, rig.Database, `select count(*) from events
					where issue_key=$1 and type='pull_request.finalized' and payload @>
					jsonb_build_object('number', $2::int, 'head', $3::text, 'merge', $4::text, 'base', 'main', 'protected', true)`,
					rig.Issue.Key, pull, head, merge) != 1 {
					t.Fatalf("Dispatch did not record %s as protected delivery of %s", merge, head)
				}
			}
			before := readTaskWorkflowOf(t, rig)
			p, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, pull, repositoryID, pullID)
			slot := apitest.TaskSlotIn(t, *before, "work")
			keeper := apitest.TaskSlotIn(t, *before, "keep")
			if err != nil || p.State != state || p.Head != head || p.RepositoryID != repositoryID || p.PullRequestID != pullID || slot.Attempt != "" {
				t.Fatalf("expected original %s pull and no report: %+v, %+v (%v)", state, p, slot, err)
			}
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []map[string]any{keep},
			}
			const reason = "Retire the bound work."
			cancel := []map[string]string{{"task": "work", "reason": reason}}
			submit := func() *httptest.ResponseRecorder { return rig.Call(t, http.MethodPut, path, rig.Daemon, input) }
			refused := func(detail string) {
				t.Helper()
				res := submit()
				apitest.RequireRefused(t, res, http.StatusBadRequest, "PLAN_INPUT")
				if _, reason := testserver.RefusalOf(t, res); !strings.Contains(reason, detail) || !strings.Contains(reason, head) {
					t.Fatalf("refusal must name %s and %q: %s", head, detail, res.Body)
				}
				after := readTaskWorkflowOf(t, rig)
				if before.Revision != after.Revision || !reflect.DeepEqual(before.Plan, after.Plan) ||
					!reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) {
					t.Fatalf("refusing incomplete disposition changed workflow revision %d to %d: %+v", before.Revision, after.Revision, after)
				}
			}
			var wantArchive *workflowstore.TaskArchive
			if state != "merged" {
				refused("explicit disposition")
				input["cancellations"] = cancel
				refused("verified remote archive")
				const tag = "retain-bound-head"
				origin.Git(t, work, "push", "origin", head+":refs/tags/"+tag)
				tags := strings.Fields(origin.Git(t, work, "ls-remote", "origin", "refs/tags/"+tag))
				if len(tags) != 2 || tags[0] != head {
					t.Fatalf("the origin has no retention tag %s at %s: %v", tag, head, tags)
				}
				serveTaskArchiveTag(t, rig, repo, tag, tags[0])
				serveTaskArchivePullHead(rig, repo, pull, repositoryID, pullID, head)
				wantArchive = &workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: tag, Commit: head}
				input["archives"] = []workflowstore.TaskArchive{*wantArchive}
			}
			input["cancellations"] = cancel
			apitest.WantStatus(t, "cancel with retained work or a protected merge", submit(), http.StatusOK)
			after := readTaskWorkflowOf(t, rig)
			got, remains := after.Slot(slot.Key), after.Slot(keeper.Key)
			if got == nil || !got.Cancelled || got.CancelReason == nil || *got.CancelReason != reason ||
				!reflect.DeepEqual(got.Archive, wantArchive) || remains == nil || remains.Cancelled ||
				after.Plan.Document.Version != 2 || len(after.Attempts) != 0 {
				t.Fatalf("cancellation lost disposition, archive or keeper: %+v, %+v, plan %+v", got, remains, after.Plan)
			}
		})
	}
}

func TestCancellationRetainsEveryDurablePullOfTheSlot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, first, second = apitest.DispositionRepo, 73, 74
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	firstHead := origin.Commit(t, work, origin.SHA("main"), "First pull", map[string]string{"first": "first\n"})
	secondHead := origin.Commit(t, work, firstHead, "Second pull", map[string]string{"second": "second\n"})
	const firstTag, bothTag = "retain-first", "retain-both"
	origin.Git(t, work, "push", "origin", firstHead+":refs/tags/"+firstTag, secondHead+":refs/tags/"+bothTag)
	if common := origin.Git(t, work, "merge-base", firstHead, secondHead); common != firstHead || firstHead == secondHead {
		t.Fatalf("the two distinct pull heads must be retained by the second head: %s %s, common %s", firstHead, secondHead, common)
	}
	rig.ServeTaskPullIdentity(repo, first)
	rig.ServeTaskPullIdentity(repo, second)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, first, firstHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, first)
	apitest.WriteHead(t, rig.Database, repo, second, secondHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, second)
	const task = ":::plan_task{#work role=\"implementer\"}\nComplete this bound pull request.\n:::\n"
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", task, task+"\nContinue the work.", "Retire the work.")
	path := "/plans/" + uuid.NewString()
	selectPull := func(version, number int) *workflowstore.TaskWorkflow {
		apitest.WantStatus(t, "select the task with a bound pull", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": version,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": number, "merges": false}},
		}), http.StatusOK)
		return readTaskWorkflowOf(t, rig)
	}
	slot := apitest.TaskSlotIn(t, *selectPull(1, first), "work")
	before := selectPull(2, second)
	if got := apitest.TaskSlotIn(t, *before, "work"); got.Key != slot.Key || got.Attempt != "" ||
		apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_pull_requests
			where issue_key = $1 and task_key = $2 and repo = $3 and number in ($4, $5)`,
			rig.Issue.Key, slot.Key, repo, first, second) != 2 {
		t.Fatalf("both pulls must remain bound to the same slot before any attempt: %+v", got)
	}
	archive := workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: firstTag, Commit: firstHead}
	input := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 3, "tasks": []any{},
		"cancellations": []map[string]string{{"task": "work", "reason": "Retire the work."}},
		"archives":      []workflowstore.TaskArchive{archive},
	}
	serveTaskArchiveTag(t, rig, repo, firstTag, firstHead)
	for number, head := range map[int]string{first: firstHead, second: secondHead} {
		repositoryID, pullID := apitest.TestPullIDs(repo, number)
		serveTaskArchivePullHead(rig, repo, number, repositoryID, pullID, head)
	}
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+secondHead+"..."+firstHead, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, firstHead)
	})
	refusal := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
	apitest.RequireRefused(t, refusal, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, refusal); !strings.Contains(detail, secondHead) {
		t.Fatalf("retaining the former binding alone must identify the missing head %s: %s", secondHead, refusal.Body)
	}
	archive.Tag = bothTag
	serveTaskArchiveTag(t, rig, repo, bothTag, secondHead)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+firstHead+"..."+secondHead, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, firstHead)
	})
	input["archives"] = []workflowstore.TaskArchive{archive}
	apitest.WantStatus(t, "cancel with an archive retaining both bound heads", rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK)
	after := readTaskWorkflowOf(t, rig)
	if got := after.Slot(slot.Key); got == nil || !got.Cancelled || got.Archive == nil || *got.Archive != archive {
		t.Fatalf("the slot must retain its archive of both bound heads: %+v", got)
	}
}

func TestCancellationKeepsTheNewHeadOfAReportedBoundPull(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsNewPullHead(t, apitest.DispositionRepo, true, false, false)
}

func TestCancellationKeepsTheProviderHeadWhenTheCachedHeadLosesItsIdentity(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsNewPullHead(t, apitest.DispositionRepo, true, false, true)
}

func TestCancellationKeepsTheNewHeadAfterRepositoryRename(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsNewPullHead(t, "acme/renamed-widgets", true, false, false)
}

func TestCancellationRequiresProofOfAnUnreadableLaterHead(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsNewPullHead(t, apitest.DispositionRepo, false, false, false)
}

func TestCancellationRejectsArchiveFromAReplacementRepository(t *testing.T) {
	t.Parallel()
	checkCancellationKeepsNewPullHead(t, "acme/renamed-widgets", true, true, false)
}

func checkCancellationKeepsNewPullHead(t *testing.T, observedRepo string, verified, reusedName, omitCachedIdentity bool) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = apitest.DispositionRepo, 73
	const oldTag, bothTag = "reported-only", "retain-both"
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	reported := origin.Commit(t, work, origin.SHA("main"), "Report the pull", map[string]string{"work.txt": "reported\n"})
	pushed := origin.Commit(t, work, reported, "Push more work before another report", map[string]string{"work.txt": "pushed\n"})
	origin.Git(t, work, "push", "origin", reported+":refs/tags/"+oldTag, pushed+":refs/tags/"+bothTag)
	if base := origin.Git(t, work, "merge-base", reported, pushed); base != reported || reported == pushed {
		t.Fatalf("the later head %s must retain the distinct reported revision %s, got %s", pushed, reported, base)
	}
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, reported, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\"}\nComplete this open pull request.\n:::\n", "Retain the obsolete change.")
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select the sole bound task", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}},
	}), http.StatusOK)
	slot := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "work")
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, slot, team)
	worker := rig.Worker(t, "session-reported-bound-pull")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the worker at the original head", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, report.Binding{
			TeamRun: team, BindingID: binding, Session: worker.Token, Repository: repo, PullRequest: pull,
			Revision: reported, ReadinessRevision: rig.LaunchRevision(t, attempt),
		}), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the original producing report",
		rig.Submit(t, attempt, binding, worker, report.Facts{
			Summary: "Published the first version.", Body: "{}", Commit: reported, Verdict: "pass",
			PullRequest: &report.ResultPullRequest{Repository: repo, Number: pull},
		}), http.StatusOK))
	if receipt.Status != report.Accepted {
		t.Fatalf("the control needs a producing receipt: %+v", receipt)
	}
	apitest.WriteHead(t, rig.Database, observedRepo, pull, pushed, "open", rig.Issue.Key)
	repositoryID, pullID := apitest.TestPullIDs(repo, pull)
	apitest.SeedExec(t, rig.Database, "record the same provider pull at a later head",
		`update pull_request_heads set pull_repository_id = $3, pull_request_id = $4, event_at = clock_timestamp(), checked_at = null
		 where repo = $1 and number = $2`, observedRepo, pull, repositoryID, pullID)
	if verified {
		apitest.VerifyFixturePullRepository(t, rig.Database, observedRepo, pull)
	}
	if head, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, observedRepo, pull); err != nil ||
		head.Head != pushed || head.RepositoryID != repositoryID || head.PullRequestID != pullID || head.State != "open" ||
		(head.InRepository != nil && *head.InRepository) != verified {
		t.Fatalf("the original provider pull must have a later head with verification %t: %+v (%v)", verified, head, err)
	}
	if observedRepo != repo {
		old, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, pull)
		if err != nil || old.Head != reported {
			t.Fatalf("the old name must still read the reported head: %+v (%v)", old, err)
		}
	}
	if omitCachedIdentity {
		apitest.SeedExec(t, rig.Database, "retain a legacy observation without provider IDs", `
			update pull_request_heads set pull_repository_id = null, pull_request_id = null
			where repo = $1 and number = $2`, observedRepo, pull)
		unread, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, pull, repositoryID, pullID)
		if err != nil || unread.Head != "" {
			t.Fatalf("the original identity still finds its locally cached head: %+v (%v)", unread, err)
		}
	}
	before := readTaskWorkflowOf(t, rig)
	archive := workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: oldTag, Commit: reported}
	input := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
		"cancellations": []map[string]string{{"task": "work", "reason": "Retain the obsolete change."}},
		"archives":      []workflowstore.TaskArchive{archive},
	}
	serveTaskArchiveTag(t, rig, repo, oldTag, reported)
	installation := int64(77)
	if observedRepo != repo {
		installation = 78
	}
	reads := serveTaskArchiveTagForInstallation(t, rig, observedRepo, bothTag, pushed, repositoryID, installation)
	serveTaskArchivePullHead(rig, observedRepo, pull, repositoryID, pullID, pushed)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+pushed+"..."+reported, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, reported)
	})
	refusal := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
	apitest.RequireRefused(t, refusal, http.StatusBadRequest, "PLAN_INPUT")
	if _, detail := testserver.RefusalOf(t, refusal); !strings.Contains(detail, pushed) {
		t.Fatalf("a tag retaining only the old report must identify the unarchived head %s: %s", pushed, refusal.Body)
	}
	unchanged := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(unchanged.Plan, before.Plan) || !reflect.DeepEqual(unchanged.Tasks, before.Tasks) ||
		!reflect.DeepEqual(unchanged.Attempts, before.Attempts) {
		t.Fatalf("refusing the old archive changed the selection or its history: %+v", unchanged)
	}
	if !verified {
		apitest.VerifyFixturePullRepository(t, rig.Database, observedRepo, pull)
	}
	archive.Tag = bothTag
	if reusedName {
		serveTaskArchiveTagForID(t, rig, repo, bothTag, pushed, apitest.TestRepositoryIDOf("acme/replacement-widgets"))
	} else if observedRepo != repo {
		serveTaskArchiveTag(t, rig, repo, bothTag, pushed)
		rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"full_name":%q}`, repositoryID, observedRepo)
		})
	}
	if observedRepo != repo {
		rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+reported+"..."+pushed, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, reported)
		})
		input["archives"] = []workflowstore.TaskArchive{archive}
		answer := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
		apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
		if answer.Code != http.StatusBadRequest {
			t.Fatalf("an archive at the old name succeeded after the provider changed its identity: HTTP %d %s", answer.Code, answer.Body)
		}
	}
	archive.Repository = observedRepo
	rig.Github.Answer(http.MethodGet, "/repos/"+observedRepo+"/compare/"+reported+"..."+pushed, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, reported)
	})
	input["archives"] = []workflowstore.TaskArchive{archive}
	apitest.WantStatus(t, "archive the reported and later head on the current repository", rig.Call(t, http.MethodPut, path, rig.Daemon, input), http.StatusOK)
	if reads.Load() != 1 {
		t.Fatalf("the provider verified the exact archive tag %d times, want one", reads.Load())
	}
	final := readTaskWorkflowOf(t, rig)
	if got := final.Slot(slot.Key); got == nil || !got.Cancelled || got.Archive == nil || *got.Archive != archive {
		t.Fatalf("the cancelled task lost its archive of both revisions: %+v", got)
	}
	if old := final.Attempt(attempt); old == nil || old.Current || old.Report == nil || old.Report.ID != receipt.ID {
		t.Fatalf("cancellation lost or reactivated its original report: %+v", old)
	}
}

func TestCancellationRequiresArchiveAfterAnIntermediateBoundMerge(t *testing.T) {
	const rename = "acme/renamed-widgets"
	for _, tc := range []struct {
		name, base, renamed string
		pendingJoin         bool
	}{
		{name: "integration", base: "integration"},
		{name: "main", base: "main"},
		{name: "renamed-protected", base: "main", renamed: rename},
		{name: "renamed-before-join-delivery", base: "main", renamed: rename, pendingJoin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := tc.base
			rig := testserver.NewTaskWorkflowRig(t)
			const repo, pull, head = apitest.DispositionRepo, 73, apitest.TaskWorkflowHead
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.SeedExec(t, rig.Database, "record the default branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("b", 40))
			apitest.WriteHeadOnBase(t, rig.Database, repo, pull, head, "open", rig.Issue.Key, base)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#work role=\"implementer\"}\nComplete this open pull request.\n:::\n", "Retire the obsolete implementation.")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the bound task before its pull merges", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}},
			}), http.StatusOK)
			mergedRepo := cmp.Or(tc.renamed, repo)
			if tc.renamed != "" {
				apitest.SeedExec(t, rig.Database, "record the default branch under the new provider name", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, mergedRepo, strings.Repeat("b", 40))
			}
			joinHead := strings.Repeat("c", 40)
			apitest.WriteKnownMergeOnBase(t, rig.Database, mergedRepo, pull, head, rig.Issue.Key, base, joinHead)
			repositoryID, pullID := apitest.TestPullIDs(repo, pull)
			if tc.renamed != "" {
				apitest.SeedExec(t, rig.Database, "record the original provider IDs under the current name", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					where repo = $1 and number = $2`, mergedRepo, pull, repositoryID, pullID)
				replacement, replacementPull := apitest.TestPullIDs("acme/replacement-widgets", pull)
				apitest.SeedExec(t, rig.Database, "record the replacement at the old name", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					where repo = $1 and number = $2`, repo, pull, replacement, replacementPull)
			}
			apitest.VerifyFixturePullRepository(t, rig.Database, mergedRepo, pull)
			if tc.pendingJoin {
				const terminal = pull + 1
				apitest.WriteHeadOnBase(t, rig.Database, repo, terminal, joinHead, "open", rig.Issue.Key, base)
				apitest.SeedExec(t, rig.Database, "record the still-open joining pull under the original name", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					where repo = $1 and number = $2`, repo, terminal, repositoryID, apitest.TestPullID(repositoryID, terminal))
				joined, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, terminal, repositoryID, apitest.TestPullID(repositoryID, terminal))
				if err != nil || joined.State != "open" || joined.Head != joinHead || joined.Repository != repo {
					t.Fatalf("the joining pull must still be open under the old repository name: %+v (%v)", joined, err)
				}
			}
			before := readTaskWorkflowOf(t, rig)
			observed, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, pull, repositoryID, pullID)
			if err != nil || observed.Head != head || observed.State != "merged" || observed.Repository != mergedRepo ||
				observed.InRepository == nil || !*observed.InRepository || len(before.Attempts) != 0 {
				t.Fatalf("the original pull must have merged at %s before any report: %+v (%v)", mergedRepo, observed, err)
			}
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
				"cancellations": []map[string]string{{"task": "work", "reason": "Retire the obsolete implementation."}},
			}
			first := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
			if base == "integration" || tc.pendingJoin {
				apitest.RequireRefused(t, first, http.StatusBadRequest, "PLAN_INPUT")
				if _, detail := testserver.RefusalOf(t, first); !strings.Contains(detail, head) {
					t.Fatalf("a merge to %s must still require an archive for %s: %s", base, head, first.Body)
				}
				unchanged := readTaskWorkflowOf(t, rig)
				if !reflect.DeepEqual(unchanged.Plan, before.Plan) || !reflect.DeepEqual(unchanged.Tasks, before.Tasks) {
					t.Fatalf("the refusal changed the selected plan or its task: %+v", unchanged)
				}
				const tag = "retain-intermediate"
				serveTaskArchiveTagForID(t, rig, mergedRepo, tag, head, repositoryID)
				serveTaskArchivePullHead(rig, mergedRepo, pull, repositoryID, pullID, head)
				input["archives"] = []workflowstore.TaskArchive{{Task: apitest.TaskSlotIn(t, *before, "work").Key, Repository: mergedRepo, Tag: tag, Commit: head}}
				first = rig.Call(t, http.MethodPut, path, rig.Daemon, input)
			}
			apitest.WantStatus(t, "cancel only after verified delivery or archival retention", first, http.StatusOK)
		})
	}
}

func TestCancellationQualifiesJoinedMergeByRepositoryID(t *testing.T) {
	for _, tc := range []struct {
		name             string
		foreign, renamed bool
	}{
		{name: "replacement", foreign: true},
		{name: "original"},
		{name: "original-renamed", renamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo, pull, terminal, head = apitest.DispositionRepo, 73, 74, apitest.TaskWorkflowHead
			joinHead, landed := strings.Repeat("c", 40), strings.Repeat("d", 40)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			other := apitest.CreateExcerptTargetIssue(t, rig.Handler, project, "Land the joined pull")
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			apitest.SeedExec(t, rig.Database, "record the protected branch",
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				 values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("b", 40))
			apitest.WriteHead(t, rig.Database, repo, pull, head, "open", rig.Issue.Key)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#work role=\"implementer\"}\nComplete this bound pull request.\n:::\n", "Retire the obsolete implementation.")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the bound task before its merge", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": pull, "merges": false}},
			}), http.StatusOK)
			sourceRepo := repo
			if tc.renamed {
				sourceRepo = "acme/renamed-widgets"
				apitest.SeedExec(t, rig.Database, "record the protected branch after the rename",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					 values ($1, 'main', $2, '{}', now())`, sourceRepo, strings.Repeat("b", 40))
			}
			apitest.WriteKnownMergeOnBase(t, rig.Database, sourceRepo, pull, head, rig.Issue.Key, "main", joinHead)
			sourceRepositoryID, sourcePullID := apitest.TestPullIDs(repo, pull)
			apitest.SeedExec(t, rig.Database, "record the original pull identity under its current name",
				`update pull_request_heads set attribution_complete = true, pull_repository_id = $3, pull_request_id = $4
				 where repo = $1 and number = $2`, sourceRepo, pull, sourceRepositoryID, sourcePullID)
			apitest.VerifyFixturePullRepository(t, rig.Database, sourceRepo, pull)
			repositoryID := apitest.TestRepositoryIDOf(repo)
			if tc.foreign {
				apitest.WriteHead(t, rig.Database, repo, terminal+1, joinHead, "open", other.Key)
				apitest.VerifyFixturePullRepository(t, rig.Database, repo, terminal+1)
				repositoryID = apitest.TestRepositoryIDOf("acme/replacement-widgets")
			}
			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, delivery.PullRequestHead{
				Repo: repo, Number: terminal, HeadSHA: joinHead, HeadRef: "legion/join", BaseRef: "main",
				IssueKey: &other.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: repo,
				PullRepositoryID: repositoryID, PullRequestID: apitest.TestPullID(repositoryID, terminal),
				State: "merged", MergeCommitSHA: landed, MergedAt: &now, EventAt: &now, CheckedAt: &now,
			}); err != nil {
				t.Fatalf("record the terminal merge: %v", err)
			}
			stored, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, repo, terminal)
			if err != nil || stored.RepositoryID != repositoryID || stored.Head != joinHead || stored.State != "merged" {
				t.Fatalf("the terminal must hold the intended identity and merged head: %+v (%v)", stored, err)
			}
			before := readTaskWorkflowOf(t, rig)
			source, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, pull, sourceRepositoryID, sourcePullID)
			if err != nil || source.Repository != sourceRepo || source.Head != head || source.State != "merged" || len(before.Attempts) != 0 {
				t.Fatalf("the original pull must hold the joined head under %s before a worker report: %+v (%v)", sourceRepo, source, err)
			}
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
				"cancellations": []map[string]string{{"task": "work", "reason": "Retire the obsolete implementation."}},
			}
			answer := rig.Call(t, http.MethodPut, path, rig.Daemon, input)
			if tc.foreign {
				apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
				if _, detail := testserver.RefusalOf(t, answer); !strings.Contains(detail, head) {
					t.Fatalf("the refusal must name the original unarchived head %s: %s", head, answer.Body)
				}
				tag := "retain-original"
				serveTaskArchiveTag(t, rig, repo, tag, head)
				serveTaskArchivePullHead(rig, repo, pull, sourceRepositoryID, sourcePullID, head)
				input["archives"] = []workflowstore.TaskArchive{{Task: apitest.TaskSlotIn(t, *before, "work").Key, Repository: repo, Tag: tag, Commit: head}}
				answer = rig.Call(t, http.MethodPut, path, rig.Daemon, input)
			}
			apitest.WantStatus(t, "cancel with the original landing or verified archive", answer, http.StatusOK)
		})
	}
}

func serveTaskArchivePullHead(rig testserver.TaskWorkflowRig, repository string, number int, repositoryID, pullID int64, head string) {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repository, number)
	rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
		repo := map[string]any{"id": repositoryID, "full_name": repository}
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"id": pullID, "number": number, "base": map[string]any{"repo": repo},
			"head": map[string]any{"sha": head, "repo": repo},
		})
	})
}

func serveTaskArchiveTag(t *testing.T, rig testserver.TaskWorkflowRig, repository, tag, tip string) *atomic.Int32 {
	t.Helper()
	return serveTaskArchiveTagForID(t, rig, repository, tag, tip, apitest.TestRepositoryIDOf(repository))
}

func serveTaskArchiveTagForID(t *testing.T, rig testserver.TaskWorkflowRig, repository, tag, tip string, repositoryID int64) *atomic.Int32 {
	t.Helper()
	return serveTaskArchiveTagForInstallation(t, rig, repository, tag, tip, repositoryID, 77)
}

func serveTaskArchiveTagForInstallation(t *testing.T, rig testserver.TaskWorkflowRig, repository, tag, tip string, repositoryID, installation int64) *atomic.Int32 {
	t.Helper()
	const credential = "example-task-archive-tag-fixture"
	rig.Github.Answer(http.MethodGet, "/repos/"+repository+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`, installation)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q}`, repositoryID, repository)
	})
	rig.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
			credential, time.Now().Add(time.Hour).Format(time.RFC3339), repositoryID, repository)
	})
	reads := new(atomic.Int32)
	rig.Github.Answer(http.MethodGet, "/repos/"+repository+"/git/ref/tags/"+tag, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("the archive read did not use the repository installation token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reads.Add(1)
		fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/tags/"+tag, tip)
	})
	return reads
}

// TestAPlanWhoseArchiveReadOutlastsItsCredentialWritesNothing holds the remote tag answer after
// the request body has arrived. Removing the credential check before the write transaction permits
// the revoked daemon to cancel the task and replace the selected plan.
func TestAPlanWhoseArchiveReadOutlastsItsCredentialWritesNothing(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const keptText = ":::plan_task{#gate}\nReview the work.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#obsolete}\nBuild the work.\n:::\n\n"+keptText, keptText)
			path := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			apitest.WantStatus(t, "select the original plan", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "obsolete", "role": "implementer", "merges": false}, kept},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			task := apitest.TaskSlotIn(t, read(), "obsolete")
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, task, team)
			apitest.WantStatus(t, "confirm the running task", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
				TeamRun: team, BindingID: uuid.NewString(), Repository: apitest.DispositionRepo, Revision: apitest.TaskWorkflowHead,
				ReadinessRevision: rig.LaunchRevision(t, attempt), Session: rig.Worker(t, "session-archive-wait").Token,
			}), http.StatusOK)
			before := read()
			const tag = "retained/task-work"
			serveTaskArchiveTag(t, rig, apitest.DispositionRepo, tag, apitest.LifecycleNextHead)
			asked, release := testserver.HoldPlanGitHubRead(t, rig, "/repos/"+apitest.DispositionRepo+"/git/ref/tags/"+tag)
			response := planWriteAfterGitHubWait(t, rig, path, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2, "tasks": []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": "Retain the pushed work."}},
				"archives":      []workflowstore.TaskArchive{{Task: task.Key, Repository: apitest.DispositionRepo, Tag: tag, Commit: apitest.LifecycleNextHead}},
			}, "archive", asked, release, revoked)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read the selected plan: %+v, %v", selected, err)
			}
			if revoked {
				apitest.WantStatus(t, "refuse the revoked credential", response, http.StatusUnauthorized)
				if code, _ := testserver.RefusalOf(t, response); code != apicode.BrokerTokenNotActive.Name() {
					t.Errorf("the archive wait's refusal is %s, want BROKER_TOKEN_NOT_ACTIVE", code)
				}
				if after := read(); selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Errorf("the refused archive write changed the plan or workflow: version=%d, before=%+v, after=%+v", selected.Document.Version, before, after)
				}
			} else {
				apitest.WantStatus(t, "accept the live credential after the same wait", response, http.StatusOK)
				if selected.Document.Version != 2 || !apitest.TaskSlotIn(t, read(), "obsolete").Cancelled {
					t.Error("the live credential did not replace the plan and cancel the original task")
				}
			}
		})
	}
}

// TestAPlanWhosePullReadOutlastsItsCredentialWritesNothing names no archive and holds the
// pull-request read after body admission. An archive-only recheck still lets this revoked write
// replace the selected plan and bind the pull request.
func TestAPlanWhosePullReadOutlastsItsCredentialWritesNothing(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#check}\nReview the work.\n:::\n",
				":::plan_task{#check}\nReview the original pull request.\n:::\n")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the plan before its pull is bound", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer"}},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			before := read()
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			asked, release := testserver.HoldPlanGitHubRead(t, rig, "/repos/"+repo+"/pulls/73")
			response := planWriteAfterGitHubWait(t, rig, path, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "repository": repo, "pull_request": 73}},
			}, "pull request without archives", asked, release, revoked)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read the selected plan: %+v, %v", selected, err)
			}
			if revoked {
				apitest.WantStatus(t, "refuse the revoked credential", response, http.StatusUnauthorized)
				if code, _ := testserver.RefusalOf(t, response); code != apicode.BrokerTokenNotActive.Name() {
					t.Errorf("the pull wait's refusal is %s, want BROKER_TOKEN_NOT_ACTIVE", code)
				}
				if after := read(); selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Errorf("the refused pull write changed the plan or workflow: version=%d, before=%+v, after=%+v", selected.Document.Version, before, after)
				}
			} else {
				apitest.WantStatus(t, "accept the live credential after the same wait", response, http.StatusOK)
				if selected.Document.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].PullRequest != 73 {
					t.Fatalf("the live credential did not select version 2 with its pull request: %+v", selected)
				}
				pulls := testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
				if len(pulls) != 1 || pulls[0].Repository != repo || pulls[0].Number != 73 {
					t.Errorf("the live credential did not bind the pull request: %+v", pulls)
				}
			}
		})
	}
}

func planWriteAfterGitHubWait(t *testing.T, rig testserver.TaskWorkflowRig, path string, input map[string]any, wait string, asked <-chan struct{}, release func(), revoked bool) *httptest.ResponseRecorder {
	t.Helper()
	fake := clocktest.New(time.Now())
	api.ServerDepsForTest(rig.Served).Clock = fake
	var checking atomic.Bool
	var timed atomic.Pointer[core.AuthTimeForTest]
	api.ServerDepsForTest(rig.Served).BrokerTokens = apitest.StubBrokerTokens(t, rig.BrokerTokens, func(options *ciphertoken.Options) {
		options.Now = fake.Now
		options.HTTP = &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			if checking.Load() {
				current := timed.Load()
				core.AuthTimeMuForTest(current).Lock()
				open, observed := core.AuthTimeOpenForTest(current), core.AuthTimeObservedForTest(current)
				core.AuthTimeMuForTest(current).Unlock()
				if open == 0 || observed {
					t.Errorf("the %s wait's late credential check has %d open spans and observed=%t on the original auth timer", wait, open, observed)
				}
				testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})(rig.Database)
	registry := metrics.New()
	(*api.ServerAuthSecondsForTest(rig.Served)) = requestkit.RegisterAuthSecondsForTest(registry)
	handler := api.ServerTimeAuthForTest(rig.Served, func(w http.ResponseWriter, r *http.Request) {
		timed.Store(core.AuthTimeOfForTest(r.Context()))
		rig.Handler.ServeHTTP(w, r)
	})
	answered := apitest.StartResultRequest(handler, rig.RequestFor(t, http.MethodPut, path, rig.Daemon, input))
	testwait.Receive(t, "the remote "+wait+" read after the body ended", asked)
	current := timed.Load()
	core.AuthTimeMuForTest(current).Lock()
	spent, open, observed := core.AuthTimeSpentForTest(current), core.AuthTimeOpenForTest(current), core.AuthTimeObservedForTest(current)
	core.AuthTimeMuForTest(current).Unlock()
	if open != 0 || observed {
		t.Errorf("the held %s read has %d open auth spans and observed=%t, want an idle, unobserved request timer", wait, open, observed)
	}
	if revoked {
		rig.BrokerTokens.Says(rig.Daemon.Token, ciphertoken.Introspection{Active: false})
	}
	fake.Advance(apitest.RevokedWithin)
	checking.Store(true)
	released := time.Now()
	release()
	response := testwait.Receive(t, "the plan write after the "+wait+" read", answered)
	took := time.Since(released)
	checking.Store(false)
	testserver.RequireAuthMoved(t, "the plan write", nil, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent.Seconds(); observed < apitest.AccessHeld.Seconds() || observed > took.Seconds() {
		t.Errorf("the plan write added %.3f s of auth time after the %s read began, want the %s second broker answer in it and none of the held GitHub wait; the response took %s after release",
			observed, wait, apitest.AccessHeld, took)
	}
	return response
}
