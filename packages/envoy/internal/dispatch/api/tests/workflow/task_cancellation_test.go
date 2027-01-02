//go:build testhooks

package workflow_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLastTaskCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		bindPull bool
		joined   bool
	}{
		{name: "reported work"},
		{name: "reported work without its own merge", joined: true},
		{name: "bound pull before the first attempt", bindPull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo, pull = apitest.DispositionRepo, 73
			const holder, reason = "session-architect", "The issue no longer needs this implementation."
			ctx := t.Context()
			database := storetest.Open(t)
			rig := testserver.NewTaskWorkflowRigOnStore(t, database)
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)

			origin := mergewindowtest.NewOrigin(t)
			checkout := origin.Clone(t)
			base := origin.SHA("main")
			commits := origin.Import(t, checkout,
				mergewindowtest.ImportedCommit{Parent: base, Message: "Implement the change", Files: map[string]string{"work.txt": "work\n"}},
				mergewindowtest.ImportedCommit{Parent: "#0", Message: "Retain the change", Files: map[string]string{"archive.txt": "retained\n"}},
			)
			head, archived := commits[0], commits[1]
			if !tc.joined {
				origin.Push(t, checkout, head, archived)
			}
			sibling := origin.Commit(t, checkout, base, "Implement unrelated work", map[string]string{"sibling.txt": "sibling\n"})
			const unrelatedTag, retainedTag = "unrelated-work", "retained-work"
			origin.Git(t, checkout, "push", "origin", sibling+":refs/tags/"+unrelatedTag)
			readTag := func(tag string) string {
				t.Helper()
				ref := "refs/tags/" + tag
				sha, gotRef, ok := strings.Cut(origin.Git(t, checkout, "ls-remote", "--exit-code", "--refs", "origin", ref), "\t")
				if !ok || gotRef != ref {
					t.Fatalf("the remote tag %s resolved to %q at %q", ref, sha, gotRef)
				}
				return sha
			}
			serveTag := func(tag string) {
				tip := readTag(tag)
				testserver.ServeDispositionArchive(t, rig, tag, tip)
				common := origin.Git(t, checkout, "merge-base", head, tip)
				rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+head+"..."+tip, func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, common)
				})
			}
			serveTag(unrelatedTag)

			const original = ":::plan_task{#work role=\"implementer\"}\nImplement the pending change.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", original, "The implementation is no longer needed.\n")
			plan := uuid.NewString()
			work := map[string]any{"id": "work", "role": "implementer", "repository": repo}
			if tc.joined {
				work["merges"] = false
			}
			if tc.bindPull {
				repositoryID, pullID := apitest.TestPullIDs(repo, pull)
				serveTaskArchivePullHead(rig, repo, pull, repositoryID, pullID, head)
				apitest.WriteHead(t, database, repo, pull, head, "open", rig.Issue.Key)
				apitest.VerifyFixturePullRepository(t, database, repo, pull)
				apitest.SeedExec(t, database, "attribute the open pull to the issue", `update pull_request_heads
					set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`, repo, pull, rig.Issue.Key)
				work["pull_request"] = pull
			}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, body)
			}
			versionOne := map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []any{work}}
			apitest.WantStatus(t, "select the authored task", put(versionOne), http.StatusOK)
			team := testserver.ActivateTaskTeam(t, rig)
			read := func() *legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				value := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected issue workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
				return &value
			}
			readSlot := func(snapshot *legionkit.IssueWorkflowSnapshotForTest) workflowstore.TaskSlot {
				t.Helper()
				return apitest.TaskSlotIn(t, *snapshot.TaskWorkflow, "work")
			}
			var attempt, binding string
			var worker testserver.TourCaller
			launchRevision := head
			if tc.joined {
				launchRevision = base
			}
			if !tc.bindPull {
				attempt = testserver.TakeDispositionTask(t, rig, readSlot(read()), team)
				worker, binding = rig.Worker(t, "session-original-worker"), uuid.NewString()
				apitest.WantStatus(t, "confirm the original launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, report.Binding{
					TeamRun: team, Session: worker.Token, BindingID: binding, Repository: repo, Revision: launchRevision, ReadinessRevision: rig.LaunchRevision(t, attempt),
				}), http.StatusOK)
			}
			selected := read()
			custody := selected.PlanCustody
			slot := readSlot(selected)
			if !selected.Open || selected.WorkflowIssueFacts.Status != "in_progress" || custody == nil || custody.Attempt == "" ||
				selected.Plan == nil || selected.Plan.ID != plan || selected.Plan.Version == nil || *selected.Plan.Version != 1 ||
				len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != "work" || slot.Attempt != attempt {
				t.Fatalf("want running version 1 with its only authored task and held plan: plan %+v, slot %+v, holder %+v", selected.Plan, slot, custody)
			}

			if tc.bindPull {
				repositoryID, pullID := apitest.TestPullIDs(repo, pull)
				identity, identityErr := workflowstore.TaskBoundPullIdentity(ctx, database.Pool, rig.Issue.Key, slot.Key, repo, pull)
				observed, headErr := workflowstore.ReadTaskPullHeadForPull(ctx, database.Pool, report.ResultPullRequest{
					Repository: repo, Number: pull, RepositoryID: repositoryID, PullID: pullID,
				})
				if identityErr != nil || headErr != nil || identity.RepositoryID != repositoryID || identity.PullID != pullID ||
					observed.RepositoryID != repositoryID || observed.PullRequestID != pullID ||
					observed.State != "open" || observed.Head != head || observed.Issue != rig.Issue.Key ||
					slices.ContainsFunc(selected.Attempts, func(attempt workflowstore.TaskAttempt) bool { return attempt.TaskKey == slot.Key }) {
					t.Fatalf("want an identified open pull at %s and no attempt for its task: identity %+v (%v), observed %+v (%v), attempts %+v", head, identity, identityErr, observed, headErr, selected.Attempts)
				}
			} else {
				fixture := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}
				fixture.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Prepared the change", Body: "{}", Commit: head, Verdict: "pass"})
			}
			const checkID = "verify-change"
			closeRig := testserver.CloseRig{RouteTour: rig.RouteTour, Project: project, Issue: rig.Issue.Key, Daemon: rig.Daemon}
			closeRig.ApproveVerification(t, apitest.CheckStatesBlock(checkID, apitest.CiCheckOrdinary, "The command exits successfully."))
			before := read()
			checkBefore := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), checkID)
			requireUnchanged := func() {
				t.Helper()
				if after := read(); after.Revision != before.Revision || !reflect.DeepEqual(after.Plan, before.Plan) ||
					!reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
					!reflect.DeepEqual(after.Checks, before.Checks) || !reflect.DeepEqual(after.PullRequests, before.PullRequests) {
					t.Fatalf("refused change altered the selected workflow: plan %+v, slots %+v, attempts %+v", after.Plan, after.Tasks, after.Attempts)
				}
				if check := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), checkID); !reflect.DeepEqual(check, checkBefore) {
					t.Fatalf("refused change altered the agreed check: before %+v, after %+v", checkBefore, check)
				}
			}
			if tc.joined {
				probe := exec.CommandContext(ctx, "git", "cat-file", "--batch-check")
				probe.Dir, probe.Env = origin.Repository(), origin.Environment()
				probe.Stdin = strings.NewReader(head + "\n" + archived + "\n")
				if out, err := probe.CombinedOutput(); err != nil || string(out) != head+" missing\n"+archived+" missing\n" {
					t.Fatalf("the reported commit and its archival descendant must exist only in the clone: %s (%v)", out, err)
				}
			}
			amendment := apitest.WithFields(versionOne, map[string]any{
				"version": 2, "tasks": []any{}, "plan_attempt": custody.Attempt, "architect_session": holder,
			})
			undisposed := put(amendment)
			apitest.RequireRefused(t, undisposed, http.StatusBadRequest, apicode.PlanInput.Name())
			if _, detail := testserver.RefusalOf(t, undisposed); !strings.Contains(detail, "a positional plan cannot replace the selected task workflow") {
				t.Fatalf("removal without a disposition got an unexpected refusal: %s", undisposed.Body)
			}
			requireUnchanged()
			amendment["cancellations"] = []report.PlanTaskCancellation{{Task: "work", Reason: reason}}
			if !tc.bindPull {
				apitest.RequireRefused(t, put(amendment), http.StatusBadRequest, apicode.PlanInput.Name(), "needs its verified remote archive")
				requireUnchanged()
			}
			archive := workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: unrelatedTag, Commit: head}
			wrong := put(apitest.WithFields(amendment, map[string]any{"archives": []workflowstore.TaskArchive{archive}}))
			apitest.RequireRefused(t, wrong, http.StatusBadRequest, apicode.PlanInput.Name())
			if _, detail := testserver.RefusalOf(t, wrong); !strings.Contains(detail, "does not reach task") {
				t.Fatalf("the sibling archive was refused for a different reason: %s", wrong.Body)
			}
			requireUnchanged()
			origin.Git(t, checkout, "push", "origin", archived+":refs/tags/"+retainedTag)
			origin.Git(t, origin.Repository(), "merge-base", "--is-ancestor", head, archived)
			serveTag(retainedTag)

			archive.Tag = retainedTag
			amendment["archives"] = []workflowstore.TaskArchive{archive}
			const nonholder = "session-other-architect"
			apitest.RequireRefused(t, put(apitest.WithFields(amendment, map[string]any{"architect_session": nonholder})),
				http.StatusForbidden, apicode.RunReportForbidden.Name())
			requireUnchanged()
			if tc.bindPull {
				noArchive := apitest.WithFields(amendment, map[string]any{"archives": []workflowstore.TaskArchive{}})
				apitest.RequireRefused(t, put(noArchive), http.StatusBadRequest, apicode.PlanInput.Name(), "needs its verified remote archive")
				requireUnchanged()

				const boundHeadTag = "retained-bound-head"
				origin.Git(t, checkout, "push", "origin", head+":refs/tags/"+boundHeadTag)
				if tip := readTag(boundHeadTag); tip != head {
					t.Fatalf("the remote tag points to %s, want the bound head %s", tip, head)
				}
				archive.Tag = boundHeadTag
				amendment["archives"] = []workflowstore.TaskArchive{archive}
				var disabledReads atomic.Int32
				rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/tags/"+boundHeadTag, func(w http.ResponseWriter, _ *http.Request) {
					disabledReads.Add(1)
					w.WriteHeader(http.StatusForbidden)
				})
				apitest.RequireRefused(t, put(amendment), http.StatusBadRequest, apicode.PlanInput.Name(),
					"the remote tag "+boundHeadTag+" for task "+slot.Key+" could not be verified")
				if disabledReads.Load() != 1 {
					t.Fatalf("the disabled tag reader got %d requests, want one", disabledReads.Load())
				}
				requireUnchanged()

				tagReads := serveTaskArchiveTag(t, rig, repo, boundHeadTag, head)
				first := apitest.WantStatus(t, "cancel the unstarted task with its bound head archived", put(amendment), http.StatusOK)
				after := read()
				cancelled := readSlot(after)
				if after.Plan == nil || after.Plan.ID != plan || after.Plan.ArtifactID == nil || *after.Plan.ArtifactID != document ||
					after.Plan.Version == nil || *after.Plan.Version != 2 || after.Plan.Tasks == nil || len(after.Plan.Tasks) != 0 ||
					!cancelled.Cancelled || cancelled.Key != slot.Key || cancelled.Attempt != "" ||
					cancelled.CancelReason == nil || *cancelled.CancelReason != reason || cancelled.Archive == nil || *cancelled.Archive != archive ||
					!reflect.DeepEqual(after.Attempts, before.Attempts) || tagReads.Load() != 1 {
					t.Fatalf("want an empty version 2 and the original unstarted slot with its verified archive: plan %+v, slot %+v, attempts %+v, tag reads %d",
						after.Plan, cancelled, after.Attempts, tagReads.Load())
				}
				replay := apitest.WantStatus(t, "replay the bound-pull cancellation", put(amendment), http.StatusOK)
				if replay.Body.String() != first.Body.String() || !reflect.DeepEqual(read(), after) || readTag(boundHeadTag) != head || tagReads.Load() != 1 {
					t.Fatalf("replaying the cancellation changed the answer, the workflow, or the remote tag: %s", replay.Body)
				}
				return
			}

			planEvents := func() int {
				t.Helper()
				testserver.AwaitBackgroundWrites(t, rig.Served)
				return len(apitest.PlanEventsOf(t, database, rig.Issue.Key))
			}
			eventsBefore := planEvents()
			originalAttempt := apitest.TaskAttemptIn(t, *before.TaskWorkflow, attempt)
			if originalAttempt.Report == nil || originalAttempt.Report.Commit != head || originalAttempt.Delivered ||
				len(originalAttempt.Launches) != 1 || originalAttempt.Launches[0].Session != worker.Token ||
				originalAttempt.Launches[0].Placement == nil || originalAttempt.Launches[0].Placement.Revision != launchRevision {
				t.Fatalf("the original launch did not report the unmerged revision %s: %+v", head, originalAttempt)
			}

			first := apitest.WantStatus(t, "the holder cancels the last task with its retained revision", put(amendment), http.StatusOK)
			for _, pass := range []string{"after cancellation", "after exact replay"} {
				if pass == "after exact replay" {
					replay := apitest.WantStatus(t, "replay the same cancellation", put(amendment), http.StatusOK)
					if replay.Body.String() != first.Body.String() {
						t.Fatalf("exact replay returned %s, want the original answer %s", replay.Body, first.Body)
					}
				}
				tip := readTag(retainedTag)
				if tip != archived || origin.Git(t, checkout, "merge-base", head, tip) != head {
					t.Fatalf("%s, the remote tag at %s no longer keeps %s", pass, tip, head)
				}
				after := read()
				cancelled := readSlot(after)
				if after.Plan == nil || after.Plan.ID != plan || after.Plan.Version == nil || *after.Plan.Version != 2 ||
					after.Plan.Tasks == nil || len(after.Plan.Tasks) != 0 || !cancelled.Cancelled || cancelled.CancelReason == nil ||
					*cancelled.CancelReason != reason || cancelled.Key != slot.Key || cancelled.Attempt != attempt || cancelled.Archive == nil || *cancelled.Archive != archive {
					t.Fatalf("%s, want version 2 with no tasks and the original slot carrying its cancellation and archive: %+v, %+v", pass, after.Plan, cancelled)
				}
				if !reflect.DeepEqual(after.Checks, before.Checks) || !reflect.DeepEqual(after.PullRequests, before.PullRequests) || len(after.Attempts) != len(before.Attempts) {
					t.Fatalf("%s changed checks, deliveries or attempt count: checks %+v, pulls %+v, attempts %+v", pass, after.Checks, after.PullRequests, after.Attempts)
				}
				for _, earlier := range before.Attempts {
					got := apitest.TaskAttemptIn(t, *after.TaskWorkflow, earlier.ID)
					if !reflect.DeepEqual(got.Launches, earlier.Launches) {
						t.Fatalf("%s changed the launches of attempt %s: got %+v, want %+v", pass, earlier.ID, got.Launches, earlier.Launches)
					}
				}
				retained := apitest.TaskAttemptIn(t, *after.TaskWorkflow, attempt)
				if retained.Current || retained.Delivered || retained.PassStands || !reflect.DeepEqual(retained.Report, originalAttempt.Report) {
					t.Fatalf("%s changed the original unmerged report or delivery: before %+v, after %+v", pass, originalAttempt, retained)
				}
				check := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), checkID)
				if !after.Open || !reflect.DeepEqual(check, checkBefore) || planEvents() != eventsBefore+1 {
					t.Fatalf("%s did not leave the issue open, preserve the approved check and write one plan event: open %t, check %+v", pass, after.Open, check)
				}
			}
			standing := read()
			stale := apitest.WantStatus(t, "relay the old document version", put(apitest.WithFields(versionOne, map[string]any{
				"plan_attempt": custody.Attempt, "architect_session": holder,
			})), http.StatusOK)
			current := apitest.DecodeBody[struct{ Version int }](t, stale)
			if current.Version != 2 {
				t.Fatalf("relay of version 1 returned %+v, want the standing version 2", current)
			}
			testserver.WantCloseRefused(t, closeRig.Close(t, rig.Daemon, uuid.NewString(), closeRig.Revision(t)), apicode.CloseCheckPending, checkID)
			if after := read(); !after.Open || !reflect.DeepEqual(after.Plan, standing.Plan) ||
				!reflect.DeepEqual(after.Tasks, standing.Tasks) || !reflect.DeepEqual(after.Attempts, standing.Attempts) ||
				!reflect.DeepEqual(apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), checkID), checkBefore) ||
				planEvents() != eventsBefore+1 {
				t.Fatalf("stale relay or refused close changed the open issue's cancelled workflow: %+v", after)
			}
		})
	}
}

func TestLastTaskCancellationRechecksItsArchitectAtTheWrite(t *testing.T) {
	t.Parallel()
	for _, replaceArchitect := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace_architect=%t", replaceArchitect), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const holder = "session-architect"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#work role=\"implementer\"}\nImplement the change.\n:::\n", "The work is no longer needed.\n")
			path := "/plans/" + uuid.NewString()
			original := map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
			apitest.WantStatus(t, "select the one-task plan", rig.Call(t, http.MethodPut, path, rig.Daemon, original), http.StatusOK)
			testserver.ActivateTaskTeam(t, rig)
			read := func() legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and holder",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			before := read()
			if before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
				t.Fatalf("the plan needs current architect custody: %+v", before.PlanCustody)
			}
			input := apitest.WithFields(original, map[string]any{
				"version": 2, "tasks": []any{}, "plan_attempt": before.PlanCustody.Attempt, "architect_session": holder,
				"cancellations": []report.PlanTaskCancellation{{Task: "work", Reason: "The work is no longer needed."}},
			})
			request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, input)
			reached, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			hold := sync.OnceFunc(func() {
				close(reached)
				select {
				case <-resume:
				case <-request.Context().Done():
				}
			})
			ctx := context.WithValue(request.Context(), apitest.StatementCounterHookKey{}, func(query pgx.TraceQueryStartData) {
				if query.SQL == "begin" {
					hold()
				}
			})
			answered := apitest.StartResultRequest(rig.Handler, request.WithContext(ctx))
			testwait.Receive(t, "the authorized cancellation to reach its write transaction", reached)
			if replaceArchitect {
				apitest.WantStatus(t, "replace the architect but keep the plan attempt",
					rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
						"holders": []map[string]string{{"role": "architect", "session": "session-new-architect"}},
					}), http.StatusOK)
			}
			held := read()
			if held.PlanCustody == nil || held.PlanCustody.Attempt != before.PlanCustody.Attempt ||
				!reflect.DeepEqual(before.Plan, held.Plan) || !reflect.DeepEqual(before.Tasks, held.Tasks) {
				t.Fatalf("waiting changed the plan or its attempt: before %+v, during %+v", before.Plan, held.Plan)
			}
			release()
			answer := testwait.Receive(t, "the cancellation response after releasing its write", answered)
			after := read()
			if replaceArchitect {
				apitest.RequireRefused(t, answer, http.StatusForbidden, apicode.RunReportForbidden.Name(), "only the plan holder's current architect can write the plan")
				if !reflect.DeepEqual(held.Plan, after.Plan) || !reflect.DeepEqual(held.Tasks, after.Tasks) ||
					!reflect.DeepEqual(held.Attempts, after.Attempts) {
					t.Fatalf("the old architect cancelled selected work: plan %+v, slots %+v", after.Plan, after.Tasks)
				}
				return
			}
			apitest.WantStatus(t, "cancel as the architect who still holds the plan", answer, http.StatusOK)
			if after.Plan == nil || after.Plan.Version == nil || *after.Plan.Version != 2 || len(after.Plan.Tasks) != 0 ||
				!apitest.TaskSlotIn(t, *after.TaskWorkflow, "work").Cancelled {
				t.Fatalf("the held write did not cancel the last task: %+v", after.Plan)
			}
		})
	}
}

func TestLastTaskCancellationRechecksTheSelectedArtifactAtTheWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		replacementVersion int
	}{
		{name: "same-version", replacementVersion: 1},
		{name: "newer-version", replacementVersion: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const holder, reason = "session-architect", "The original review is no longer needed."
			const originalTask = ":::plan_task{#work role=\"reviewer\"}\nReview the original change.\n:::\n"
			const replacementTask = ":::plan_task{#work role=\"reviewer\"}\nReview the replacement change.\n:::\n"
			const movedTask = ":::plan_task{#moved role=\"reviewer\"}\nReview the replacement change.\n:::\n"
			original := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", originalTask, originalTask+"\nContinue the review.",
				originalTask+"\nCheck the evidence.", reason)
			replacement := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "replacement.md", replacementTask, movedTask, replacementTask)
			planID := uuid.NewString()
			path := "/plans/" + planID
			selection := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": original, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "reviewer"}},
			}
			apitest.WantStatus(t, "select the original one-task plan", rig.Call(t, http.MethodPut, path, rig.Daemon, selection), http.StatusOK)
			testserver.ActivateTaskTeam(t, rig)
			read := func() legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and its holder",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			before := read()
			if before.Plan == nil || before.Plan.ID != planID || before.Plan.Generation != 1 || before.Plan.ArtifactID == nil ||
				*before.Plan.ArtifactID != original || before.Plan.Version == nil || *before.Plan.Version != 1 ||
				before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
				t.Fatalf("want the original version 1 with an architect holding its plan task: plan %+v, custody %+v", before.Plan, before.PlanCustody)
			}
			slot := apitest.TaskSlotIn(t, *before.TaskWorkflow, "work")
			authority := map[string]any{"plan_attempt": before.PlanCustody.Attempt, "architect_session": holder}
			cancel := apitest.WithFields(apitest.WithFields(selection, authority), map[string]any{
				"version": 4, "tasks": []any{},
				"cancellations": []report.PlanTaskCancellation{{Task: "work", Reason: reason}},
			})
			request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, cancel)
			reached, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			hold := sync.OnceFunc(func() {
				close(reached)
				select {
				case <-resume:
				case <-request.Context().Done():
				}
			})
			ctx := context.WithValue(request.Context(), apitest.StatementCounterHookKey{}, func(query pgx.TraceQueryStartData) {
				if query.SQL == "begin" {
					hold()
				}
			})
			answered := apitest.StartResultRequest(rig.Handler, request.WithContext(ctx))
			testwait.Receive(t, "the cancellation of the original artifact to reach its write transaction", reached)
			if tc.replacementVersion == 1 {
				apitest.SeedExec(t, rig.Database, "change only the selected artifact", `update workflow_nodes
					set attributes = jsonb_set(attributes, '{artifact_id}', to_jsonb($2::text))
					where kind = 'plan' and id = $1`, planID, replacement)
			} else {
				moved := apitest.WithFields(apitest.WithFields(selection, authority), map[string]any{
					"artifact_id": replacement, "version": 2,
					"tasks":     []map[string]any{{"id": "moved", "role": "reviewer"}},
					"transfers": []report.PlanTaskTransfer{{Task: "work", Binding: "moved"}},
				})
				apitest.WantStatus(t, "transfer the slot to the replacement while the cancellation waits",
					rig.Call(t, http.MethodPut, path, rig.Daemon, moved), http.StatusOK)
				next := apitest.WithFields(apitest.WithFields(selection, authority), map[string]any{
					"artifact_id": replacement, "version": tc.replacementVersion,
					"transfers": []report.PlanTaskTransfer{{Task: "moved", Binding: "work"}},
				})
				apitest.WantStatus(t, "the architect selects the replacement while the cancellation waits",
					rig.Call(t, http.MethodPut, path, rig.Daemon, next), http.StatusOK)
			}
			selected := read()
			newSlot := apitest.TaskSlotIn(t, *selected.TaskWorkflow, "work")
			if selected.Plan == nil || selected.Plan.ID != planID || selected.Plan.Generation != 1 ||
				selected.Plan.ArtifactID == nil || *selected.Plan.ArtifactID != replacement ||
				selected.Plan.Version == nil || *selected.Plan.Version != tc.replacementVersion ||
				len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != "work" ||
				newSlot.Cancelled || newSlot.Key != slot.Key || newSlot.Attempt != slot.Attempt ||
				selected.PlanCustody == nil || selected.PlanCustody.Attempt != before.PlanCustody.Attempt {
				t.Fatalf("the replacement must keep the plan identity, task key, and holder: plan %+v, task %+v, custody %+v",
					selected.Plan, newSlot, selected.PlanCustody)
			}
			if tc.replacementVersion == 1 && !reflect.DeepEqual(before.Tasks, selected.Tasks) {
				t.Fatalf("changing only the selected artifact changed the task slots: before %+v, after %+v", before.Tasks, selected.Tasks)
			}
			release()
			answer := testwait.Receive(t, "the stale cancellation response", answered)
			apitest.RequireRefused(t, answer, http.StatusConflict, apicode.RunReportConflict.Name())
			after := read()
			architect, err := core.CurrentTaskArchitect(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if !reflect.DeepEqual(selected.Plan, after.Plan) || !reflect.DeepEqual(selected.Tasks, after.Tasks) ||
				!reflect.DeepEqual(selected.Attempts, after.Attempts) || !reflect.DeepEqual(selected.PlanCustody, after.PlanCustody) ||
				architect != holder || err != nil {
				t.Fatalf("the stale cancellation changed the replacement or its holder: plan %+v, tasks %+v, custody %+v, architect %q (%v)",
					after.Plan, after.Tasks, after.PlanCustody, architect, err)
			}
		})
	}
}
