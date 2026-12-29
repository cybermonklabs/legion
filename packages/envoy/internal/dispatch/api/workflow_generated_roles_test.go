package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestGeneratedMergerAndRetroUseOrdinaryTaskCustody(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.holdSettlementRepository(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#work}\nImplement the change.\n:::\n\n:::plan_task{#review}\nReview the change.\n:::\n")
	planID := uuid.NewString()
	selectPlan := func(version int) model.PlanRecord {
		t.Helper()
		return decodeBody[model.PlanRecord](t, wantStatus(t, "select the architect's plan",
			f.call(t, http.MethodPut, "/plans/"+planID, f.daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
				"tasks": []map[string]any{
					{"id": "work", "role": "implementer", "merges": true},
					{"id": "review", "role": "reviewer", "attests": []string{"work"}},
				},
			}), http.StatusOK))
	}
	selected := selectPlan(1)
	if selected.ID != planID || len(selected.Tasks) != 2 || selected.Tasks[0].ID != "work" || selected.Tasks[1].ID != "review" {
		t.Fatalf("selected plan = %+v, want the architect's work and review", selected)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, "open", f.issue.Key)
	if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)

	work := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "work"))
	implementer := f.worker(t, "session-generated-implementer")
	f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "The change is ready", Commit: taskWorkflowHead, Body: "{}"})
	for _, slot := range generatedRoleSlots(f.workflow(t), "work", "review") {
		if slot.Ready {
			t.Fatalf("generated task %s became ready before independent review", slot.Key)
		}
	}
	review := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "review"))
	reviewer := f.worker(t, "session-generated-reviewer")
	f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
	standing := f.workflow(t)
	if pass := taskAttemptIn(t, standing, review); !pass.PassStands || !slices.Contains(pass.Independent, taskSlotIn(t, standing, "work").Key) {
		t.Fatalf("the independent review did not qualify: %+v", pass)
	}

	ready := generatedRoleSlots(standing, "work", "review")
	if len(ready) != 2 || !ready[0].Ready || !ready[1].Ready || ready[0].Key == ready[1].Key {
		t.Fatalf("standing review yielded generated slots %+v, want distinct ready merger and retro", ready)
	}
	firstOccurrence := generatedRoleOccurrence(t, f, taskSlotIn(t, standing, "work").Key, ready)
	byRole := make(map[string]workflowstore.TaskAttempt)
	var retroWorker tourCaller
	var retroBinding string
	for _, slot := range ready {
		attempt := takeGeneratedRolesTask(t, f, slot)
		worker := f.worker(t, "session-generated-"+uuid.NewString())
		binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
		stored := taskAttemptIn(t, f.workflow(t), attempt)
		if stored.TaskKey != slot.Key || len(stored.Launches) != 1 || stored.Launches[0].Session != worker.Token {
			t.Fatalf("ordinary confirmation did not bind the generated task %s: %+v", slot.Key, stored)
		}
		byRole[stored.Definition.Role] = stored
		if stored.Definition.Role == "retro" {
			retroWorker, retroBinding = worker, binding
		}
	}
	merger, retro := byRole["merger"], byRole["retro"]
	if merger.ID == "" || retro.ID == "" {
		t.Fatalf("confirmed roles = %v, want merger and retro", byRole)
	}
	selectPlan(1)
	editToVersion(t, f.handler, doc.ID, 2, map[string]any{
		"op": "replace", "find": "Implement the change.", "with": "Implement the same change.",
	})
	if revised := selectPlan(2); revised.ID != selected.ID || revised.Version == nil || *revised.Version != 2 {
		t.Fatalf("the plan edit did not select version 2 of %s: %+v", selected.ID, revised)
	}
	launches := "/runs/" + merger.ID + "/launches/"
	wantStatus(t, "retire the merger's exited launch", f.call(t, http.MethodDelete, launches+"1", f.daemon, nil), http.StatusOK)
	retry := map[string]any{
		"team_run": f.team, "session": merger.Launches[0].Session, "binding_id": uuid.NewString(),
		"readiness_revision": f.launchRevision(t, merger.ID),
	}
	wantStatus(t, "refuse the merger retry from another team",
		f.call(t, http.MethodPut, launches+"2", f.daemon, withFields(retry, map[string]any{"team_run": uuid.NewString()})), http.StatusConflict)
	wantStatus(t, "confirm the merger's next launch", f.call(t, http.MethodPut, launches+"2", f.daemon, retry), http.StatusOK)

	if _, err := f.database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	if f.workflow(t).Open {
		t.Fatal("the fixture did not observe the issue closure")
	}
	f.reportFor(t, retro.ID, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the workflow after close"})

	after := f.workflow(t)
	slots := generatedRoleSlots(after, "work", "review")
	if len(slots) != 2 {
		t.Fatalf("replay, edit and retry left %d generated slots, want the original pair: %+v", len(slots), slots)
	}
	if current := generatedRoleOccurrence(t, f, taskSlotIn(t, after, "work").Key, slots); current != firstOccurrence {
		t.Fatalf("plan replay, edit or retry changed the merge occurrence from %s to %s", firstOccurrence, current)
	}
	for _, slot := range slots {
		if slot.Key == retro.TaskKey && slot.Attempt == retro.ID && !slot.Ready {
			continue
		}
		if slot.Key != merger.TaskKey || slot.Attempt != merger.ID {
			t.Fatalf("replay, edit or retry changed generated slot identity or custody: %+v", slot)
		}
	}
	if now := taskAttemptIn(t, after, retro.ID); now.Report == nil || len(now.Launches) != 1 {
		t.Fatalf("the original retro lost its result or launched again: %+v", now)
	}
	if now := taskAttemptIn(t, after, merger.ID); len(now.Launches) != 2 || now.Launches[1].Number != 2 {
		t.Fatalf("the merger did not retry under its original task and attempt: %+v", now)
	}
}

func TestGeneratedRolesKeepTwoMergingTasksIndependent(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.holdSettlementRepository(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	first := map[string]any{"id": "first", "role": "implementer", "merges": true}
	second := map[string]any{"id": "second", "role": "implementer", "merges": true}
	review := func(id string) map[string]any {
		return map[string]any{"id": id + "-review", "role": "reviewer", "attests": []string{id}}
	}
	rig.setPlan(t, first, review("first"), second, review("second"))
	const secondPull = 71
	rig.serveTaskPullIdentity(settlementRepo, secondPull)
	for _, item := range []struct {
		number int
		head   string
	}{{settlementPull, taskWorkflowHead}, {secondPull, lifecycleNextHead}} {
		writeHead(t, f.database, settlementRepo, item.number, item.head, "open", f.issue.Key)
	}
	if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	implementer := f.worker(t, "session-generated-implementer")
	reviewer := f.worker(t, "session-generated-reviewer")
	confirm := func(attempt string, worker tourCaller, pull int, head string) string {
		t.Helper()
		binding := uuid.NewString()
		wantStatus(t, "confirm at the task's pull request", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": settlementRepo, "pull_request": pull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	finish := func(id string, pull int, head string) string {
		t.Helper()
		attempt := f.take(t, id, f.team)
		f.reportFor(t, attempt, confirm(attempt, implementer, pull, head), implementer,
			report.Facts{Summary: "Work is ready", Commit: head, Body: "{}"})
		return attempt
	}
	pass := func(id string, pull int, head string) {
		t.Helper()
		attempt := f.take(t, id+"-review", f.team)
		f.reportFor(t, attempt, confirm(attempt, reviewer, pull, head), reviewer,
			report.Facts{Summary: "Independent review", Verdict: "pass", Commit: head, Body: "{}"})
	}
	ready := func() []workflowstore.TaskSlot {
		slots := generatedRoleSlots(f.workflow(t), "first", "first-review", "second", "second-review")
		return slices.DeleteFunc(slots, func(slot workflowstore.TaskSlot) bool { return !slot.Ready })
	}
	firstWork := finish("first", settlementPull, taskWorkflowHead)
	secondWork := finish("second", secondPull, lifecycleNextHead)
	pass("first", settlementPull, taskWorkflowHead)
	firstSlots := ready()
	if len(firstSlots) != 2 {
		t.Fatalf("only the first pull request has a standing review; ready generated slots = %+v, want its pair", firstSlots)
	}
	firstOccurrence := generatedRoleOccurrence(t, f, taskSlotIn(t, f.workflow(t), "first").Key, firstSlots)
	for _, slot := range firstSlots {
		id := takeGeneratedRolesTask(t, f, slot)
		attempt := taskAttemptIn(t, f.workflow(t), id)
		if !slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == firstWork }) ||
			slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == secondWork }) {
			t.Fatalf("the first pull request's generated slot %s uses the wrong attempt inputs: %+v", slot.Key, attempt.Inputs)
		}
	}
	pass("second", secondPull, lifecycleNextHead)
	secondSlots := ready()
	if len(secondSlots) != 2 {
		t.Fatalf("second independent review yielded %+v, want a second ready pair", secondSlots)
	}
	if secondOccurrence := generatedRoleOccurrence(t, f, taskSlotIn(t, f.workflow(t), "second").Key, secondSlots); firstOccurrence == secondOccurrence {
		t.Fatalf("two distinct merging tasks share merge occurrence %s", firstOccurrence)
	}
	for _, slot := range secondSlots {
		if slices.ContainsFunc(firstSlots, func(first workflowstore.TaskSlot) bool { return first.Key == slot.Key }) {
			t.Fatalf("second pull request reused a generated slot from the first pull request: %s", slot.Key)
		}
		id := takeGeneratedRolesTask(t, f, slot)
		attempt := taskAttemptIn(t, f.workflow(t), id)
		if !slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == secondWork }) ||
			slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == firstWork }) {
			t.Fatalf("the second pull request's generated slot %s uses the wrong attempt inputs: %+v", slot.Key, attempt.Inputs)
		}
	}
}

func TestTypedMergerReportRequiresExactProtectedFinalization(t *testing.T) {
	for _, tc := range []struct {
		name string
		base string
	}{
		{name: "unprotected finalization", base: "integration"},
		{name: "protected finalization", base: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t,
				map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			if _, err := f.database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key); err != nil {
				t.Fatal(err)
			}
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			work := f.take(t, "work", f.team)
			implementer := f.worker(t, "session-merger-test-implementer")
			f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
				report.Facts{Summary: "Work ready", Commit: taskWorkflowHead, Body: "{}"})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-merger-test-reviewer")
			f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
			slots := generatedRoleSlots(f.workflow(t), "work", "review")
			index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
			if index < 0 || !slots[index].Ready {
				t.Fatalf("the standing review produced no ready merger: %+v", slots)
			}
			attempt := takeGeneratedRolesTask(t, f, slots[index])
			worker := f.worker(t, "session-merger-test-worker")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			sendReport := func(body map[string]any, key string) *httptest.ResponseRecorder {
				return f.serve(f.reportRequest(t, attempt, worker, body, key))
			}
			submission := func(head, landed string, number int) map[string]any {
				return map[string]any{
					"launch": 1, "binding_id": binding, "summary": "GitHub merged the assigned pull.", "body": "",
					"commit": head, "pull_request": map[string]any{
						"repository": settlementRepo, "number": number, "merge_commit": landed,
					},
				}
			}
			exact := submission(taskWorkflowHead, merge, settlementPull)
			if tc.base == "main" {
				wantStatus(t, "refuse a merge report while the pull is open",
					sendReport(exact, uuid.NewString()), http.StatusConflict)
			}
			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, withTestPullIDs(delivery.PullRequestHead{
				Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/" + f.issue.Key,
				BaseRef: tc.base, IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: settlementRepo,
			})); err != nil {
				t.Fatal(err)
			}
			var final delivery.PullRequestFinalizedEventPayload
			if err := f.database.Pool.QueryRow(t.Context(),
				`select payload from events where issue_key = $1 and type = $2`, f.issue.Key, delivery.FinalizedEventType).Scan(&final); err != nil {
				t.Fatalf("read the issue's actual finalization event: %v", err)
			}
			if final.Repository != settlementRepo || final.Number != settlementPull || final.Head != taskWorkflowHead ||
				final.Merge != merge || final.State != "merged" || final.Base != tc.base || final.Protected != (tc.base == "main") {
				t.Fatalf("unexpected finalization evidence: %+v", final)
			}
			if !final.Protected {
				wantStatus(t, "refuse an exact report for the unprotected merge",
					sendReport(exact, uuid.NewString()), http.StatusBadRequest)
				state := f.workflow(t)
				if taskAttemptIn(t, state, work).Delivered || taskAttemptIn(t, state, attempt).Report != nil {
					t.Fatalf("unprotected finalization conferred delivery or a report: %+v", state.Attempts)
				}
				return
			}
			for _, wrong := range []map[string]any{
				submission(lifecycleNextHead, merge, settlementPull),
				submission(taskWorkflowHead, lifecycleNextHead, settlementPull),
				submission(taskWorkflowHead, merge, settlementPull+1),
			} {
				wantStatus(t, "refuse a report that names different merge facts",
					sendReport(wrong, uuid.NewString()), http.StatusBadRequest)
			}
			acceptedKey := uuid.NewString()
			receipted := decodeBody[report.Receipt](t, wantStatus(t, "record the bound merger's exact report",
				sendReport(exact, acceptedKey), http.StatusOK))
			if receipted.ID == "" || !receipted.ForLaunch(f.issue.Key, attempt, 1, worker.Token) ||
				receipted.Status != report.Accepted || receipted.Commit != taskWorkflowHead ||
				receipted.PullRequest == nil || receipted.PullRequest.MergeCommit != merge {
				t.Fatalf("the merger did not receive its exact typed receipt: %+v", receipted)
			}
			replay := decodeBody[report.Receipt](t, wantStatus(t, "recover the same merger receipt",
				sendReport(exact, acceptedKey), http.StatusOK))
			if replay.ID != receipted.ID || !replay.Facts.SameAs(receipted.Facts) {
				t.Fatalf("replayed merger report %+v, want original receipt %+v", replay, receipted)
			}
			var applied int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_reports
				where issue_key = $1 and run_id = $2::uuid and launch = 1`, f.issue.Key, attempt).Scan(&applied); err != nil || applied != 1 {
				t.Fatalf("the exact merger replay left %d reports for the bound launch, want 1: %v", applied, err)
			}
			var events int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events
				where issue_key = $1 and type = $2 and payload->>'run' = $3`, f.issue.Key, report.Event, attempt).Scan(&events); err != nil || events != 1 {
				t.Fatalf("the exact merger replay published %d report events for the bound attempt, want 1: %v", events, err)
			}
			wantStatus(t, "refuse changed merge facts for an existing receipt",
				sendReport(submission(taskWorkflowHead, lifecycleNextHead, settlementPull), uuid.NewString()), http.StatusConflict)
			state := f.workflow(t)
			if !taskAttemptIn(t, state, work).Delivered || taskAttemptIn(t, state, attempt).Report == nil {
				t.Fatalf("the protected merge or the bound receipt is missing: %+v", state.Attempts)
			}
		})
	}
}

func TestGeneratedProductionFollowsEachProtectedMerge(t *testing.T) {
	for _, tc := range []struct {
		name         string
		siblingFirst bool
		failLast     bool
	}{
		{name: "the input merges first"},
		{name: "the sibling merges first", siblingFirst: true},
		{name: "a defect belongs to its own delivery", failLast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if found := checkProductionFollowsEachProtectedMerge(t, tc.siblingFirst, tc.failLast, ""); found != "" {
				t.Fatalf("healthy delivery reported fault %q", found)
			}
		})
	}
}

type separateDeliveryFault string

const (
	omitReviewerDelivery  separateDeliveryFault = "omitted reviewer-only delivery"
	suppressClose         separateDeliveryFault = "suppressed Dispatch close"
	suppressProduction    separateDeliveryFault = "suppressed production check"
	creditProductionTwice separateDeliveryFault = "one production check credited to both deliveries"
	prematureClose        separateDeliveryFault = "premature Dispatch close"
	holdUnrelatedStart    separateDeliveryFault = "unrelated start held until a production result"
)

func TestSeparateDeliveryVerificationControls(t *testing.T) {
	for _, fault := range []separateDeliveryFault{
		omitReviewerDelivery, suppressClose, suppressProduction,
		creditProductionTwice, prematureClose, holdUnrelatedStart,
	} {
		t.Run(string(fault), func(t *testing.T) {
			if found := checkProductionFollowsEachProtectedMerge(t, false, false, fault); found != fault {
				t.Fatalf("damaged delivery reported %q, want %q", found, fault)
			}
		})
	}
}

func checkProductionFollowsEachProtectedMerge(t *testing.T, siblingFirst, failLast bool, fault separateDeliveryFault) separateDeliveryFault {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	rig.holdSettlementRepository(t)
	rig.serveTaskPullIdentity(settlementRepo, settlementPull+1)
	const projectRole = "tester"
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "register the plan with configured production verification",
		f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": projectRole,
			"tasks": []map[string]any{
				{"id": "first", "role": "implementer", "agent": "implement-first", "merges": true},
				{"id": "second", "role": "implementer", "agent": "implement-second", "merges": true},
				{"id": "review-second", "role": "reviewer", "agent": "review-second", "attests": []string{"second"}},
				{"id": "unrelated", "role": "reviewer"},
				{"id": "follow", "role": "design", "needs": []string{"first"}},
			},
		}), http.StatusOK))
	if selected.ProductionCheckRole != projectRole {
		t.Fatalf("selected plan lost its production verification configuration: %+v", selected)
	}
	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	type mergeCase struct {
		task, head, landed string
		number             int
	}
	first := mergeCase{"first", taskWorkflowHead, strings.Repeat("a", 40), settlementPull}
	second := mergeCase{"second", lifecycleNextHead, strings.Repeat("c", 40), settlementPull + 1}
	implementer := f.worker(t, "session-production-source")
	recordWork := func(m mergeCase) string {
		t.Helper()
		writeHead(t, f.database, settlementRepo, m.number, m.head, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, settlementRepo, m.number)
		if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
			where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, m.number, f.issue.Key); err != nil {
			t.Fatal(err)
		}
		attempt := f.take(t, m.task, f.team)
		binding := f.confirm(t, attempt, f.team, implementer)
		f.reportFor(t, attempt, binding, implementer, report.Facts{
			Summary: "Work published", Body: "{}", Commit: m.head,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: m.number},
		})
		return attempt
	}
	firstAttempt, secondAttempt := recordWork(first), recordWork(second)
	review := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "review-second"))
	reviewer := f.worker(t, "session-review-only-delivery")
	reviewBinding := uuid.NewString()
	reviewPlacement := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the reviewer on the second pull request",
		f.call(t, http.MethodPut, "/runs/"+review+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": reviewer.Token, "binding_id": reviewBinding,
			"repository": settlementRepo, "pull_request": second.number, "revision": second.head,
			"readiness_revision": f.launchRevision(t, review),
		}), http.StatusOK)).Placement
	if reviewPlacement == nil || reviewPlacement.Repository != settlementRepo ||
		reviewPlacement.PullRequest != second.number || reviewPlacement.Revision != second.head {
		t.Fatalf("the second task's reviewer has the wrong placement: %+v", reviewPlacement)
	}
	f.reportFor(t, review, reviewBinding, reviewer, report.Facts{
		Summary: "Independent review of the second pull request", Body: "{}", Commit: second.head, Verdict: "pass",
	})
	reviewed := f.workflow(t)
	if verdict := taskAttemptIn(t, reviewed, review); !verdict.PassStands ||
		!slices.Contains(verdict.Independent, taskSlotIn(t, reviewed, "second").Key) {
		t.Fatalf("the reviewer-only delivery lacks its independent review: %+v", verdict)
	}
	followInput, followMerge := firstAttempt, first.landed
	if siblingFirst {
		first, second = second, first
		firstAttempt, secondAttempt = secondAttempt, firstAttempt
	}
	productionSlots := func() []workflowstore.TaskSlot {
		var slots []workflowstore.TaskSlot
		for _, slot := range f.workflow(t).Tasks {
			if slot.Role == projectRole && slot.Serves != nil {
				slots = append(slots, slot)
			}
		}
		return slots
	}
	if slots := productionSlots(); len(slots) != 0 {
		t.Fatalf("two open pull requests produced verification duties before protected delivery: %+v", slots)
	}
	requireFollowHeld := func() {
		t.Helper()
		slot := taskSlotIn(t, f.workflow(t), "follow")
		if slot.Ready || slot.Attempt != "" || slot.ReadinessRevision <= 0 {
			t.Fatalf("the dependent did not stay waiting on its input pull: %+v", slot)
		}
		wantStatus(t, "refuse the dependent's take while its input is open",
			f.call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
				f.daemon, takeTaskBody(f.team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	}
	requireFollowHeld()
	reportFollow := func() {
		t.Helper()
		follow := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "follow"))
		if row := taskAttemptIn(t, f.workflow(t), follow); !slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: followInput}}) {
			t.Fatalf("the dependent did not take its own input delivery: %+v", row)
		}
		worker := f.worker(t, "session-production-follow")
		binding := uuid.NewString()
		wantStatus(t, "confirm the dependent on its protected input without a pull assignment",
			f.call(t, http.MethodPut, "/runs/"+follow+"/launches/1"+durableReportBind, f.daemon, map[string]any{
				"team_run": f.team, "session": worker.Token, "binding_id": binding, "repository": settlementRepo,
				"revision": followMerge, "readiness_revision": f.launchRevision(t, follow),
			}), http.StatusOK)
		receipt := f.reportFor(t, follow, binding, worker, report.Facts{
			Summary: "Checked the delivered input", Commit: followMerge, Verdict: "pass",
		})
		row := taskAttemptIn(t, f.workflow(t), follow)
		if !row.PassStands || row.Report == nil ||
			row.Report.ID != receipt.ID || row.Report.Commit != followMerge || row.Report.PullRequest != nil {
			t.Fatalf("the dependent did not report its exact input merge: %+v", row)
		}
		launch := row.LatestLaunch()
		if launch == nil || launch.Session != worker.Token || launch.Placement == nil ||
			launch.Placement.Repository != settlementRepo || launch.Placement.Revision != followMerge || launch.Placement.PullRequest != 0 {
			t.Fatalf("the dependent launch did not keep its input merge without a pull assignment: %+v", launch)
		}
	}
	observe := func(m mergeCase, attempt string) {
		t.Helper()
		writeKnownMergeOnBase(t, f.database, settlementRepo, m.number, m.head, f.issue.Key, "main", m.landed)
		verifyFixturePullRepository(t, f.database, settlementRepo, m.number)
		if row := taskAttemptIn(t, f.workflow(t), attempt); !row.Delivered {
			t.Fatalf("the test did not record the original task's protected delivery: %+v", row)
		}
	}
	observe(first, firstAttempt)
	slots := productionSlots()
	sourceKey := taskSlotIn(t, f.workflow(t), first.task).Key
	if len(slots) != 1 || *slots[0].Serves != sourceKey || !slots[0].Ready {
		t.Fatalf("first protected delivery yielded production slots %+v, want one ready duty for %s", slots, sourceKey)
	}
	if taskAttemptIn(t, f.workflow(t), secondAttempt).Delivered {
		t.Fatal("the first protected merge delivered the still-open task")
	}
	if siblingFirst {
		requireFollowHeld()
	} else {
		reportFollow()
		if taskAttemptIn(t, f.workflow(t), secondAttempt).Delivered {
			t.Fatal("the dependent's report delivered the still-open sibling")
		}
	}
	firstSlot := slots[0]
	attempt := takeGeneratedRolesTask(t, f, firstSlot)
	worker := f.worker(t, "session-production-first")
	binding := uuid.NewString()
	input := map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding,
		"repository": settlementRepo, "pull_request": first.number, "readiness_revision": f.launchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + durableReportBind
	wantStatus(t, "refuse production confirmation on the unmerged head",
		f.call(t, http.MethodPut, path, f.daemon, withFields(input, map[string]any{"revision": first.head})), http.StatusConflict)
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm on the actual merge",
		f.call(t, http.MethodPut, path, f.daemon, withFields(input, map[string]any{"revision": first.landed})), http.StatusOK))
	if pin := confirmed.Placement; pin == nil || pin.Repository != settlementRepo || pin.PullRequest != first.number || pin.Revision != first.landed {
		t.Fatalf("production launch placement %+v does not pin the protected delivery", confirmed.Placement)
	}
	close := closeRig{routeTour: f.routeTour, project: legionProjectOf(f.issue.Key), issue: f.issue.Key, daemon: f.daemon}
	observe(first, firstAttempt)
	if fault != omitReviewerDelivery {
		observe(second, secondAttempt)
	}
	if !taskAttemptIn(t, f.workflow(t), secondAttempt).Delivered {
		wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)),
			apicode.ClosePullRequestOpen, "still open")
		state := close.closeState(t, close.daemon)
		if !slices.ContainsFunc(state.Blockers, func(blocker issueCloseBlocker) bool {
			return blocker.Rule == apicode.CloseDeliveryMissing.Name() && slices.Contains(blocker.Keys, second.task)
		}) {
			t.Fatalf("the open reviewer-only task did not hold delivery and close: %+v", state)
		}
		return omitReviewerDelivery
	}
	if siblingFirst {
		reportFollow()
	}
	if fault != holdUnrelatedStart {
		unrelated := f.take(t, "unrelated", f.team)
		unrelatedWorker := f.worker(t, "session-production-unrelated")
		unrelatedBinding := f.confirm(t, unrelated, f.team, unrelatedWorker)
		f.reportFor(t, unrelated, unrelatedBinding, unrelatedWorker, report.Facts{
			Summary: "Finished the independent review", Commit: first.landed, Body: "{}", Verdict: "pass",
		})
	}
	observed := f.workflow(t)
	if check := taskAttemptIn(t, observed, attempt); check.Report != nil {
		t.Fatalf("the unrelated launch was measured after a production result: %+v", check.Report)
	}
	unrelated := taskSlotIn(t, observed, "unrelated")
	if unrelated.Attempt == "" {
		return holdUnrelatedStart
	}
	unrelatedAttempt := taskAttemptIn(t, observed, unrelated.Attempt)
	if unrelatedAttempt.LatestLaunch() == nil {
		return holdUnrelatedStart
	}
	slots = productionSlots()
	if len(slots) != 2 {
		t.Fatalf("delivering and replaying two protected merges yielded %+v, want two production duties", slots)
	}
	secondKey := taskSlotIn(t, f.workflow(t), second.task).Key
	var secondSlot workflowstore.TaskSlot
	for _, slot := range slots {
		if slot.Key == firstSlot.Key {
			if slot.Attempt != attempt {
				t.Fatalf("the second delivery replaced the first production attempt: %+v", slot)
			}
			continue
		}
		if *slot.Serves != secondKey || !slot.Ready || slot.MergeOccurrence == nil ||
			firstSlot.MergeOccurrence == nil || *slot.MergeOccurrence == *firstSlot.MergeOccurrence {
			t.Fatalf("the second delivery failed to create its own production duty: %+v", slot)
		}
		secondSlot = slot
	}
	requireProductionHold := func(keys ...string) {
		t.Helper()
		slices.Sort(keys)
		wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseCheckPending, keys...)
		state := close.closeState(t, close.daemon)
		if state.State != "open" || close.events(t, "issue.closed") != 0 || !slices.ContainsFunc(state.Blockers, func(blocker issueCloseBlocker) bool {
			return blocker.Rule == apicode.CloseCheckPending.Name() && slices.Equal(slices.Sorted(slices.Values(blocker.Keys)), keys)
		}) {
			t.Fatalf("close did not preserve the exact pending production checks %v: %+v", keys, state)
		}
	}
	if fault == prematureClose {
		if _, err := f.database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.issue.Key); err != nil {
			t.Fatal(err)
		}
	}
	if !f.workflow(t).Open || close.events(t, "issue.closed") != 0 {
		return prematureClose
	}
	requireProductionHold(firstSlot.Key, secondSlot.Key)
	facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: first.head, Verdict: "pass"}
	wantStatus(t, "refuse a production report on the pull request head", f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
	facts.Commit = first.landed
	firstReceipt := f.reportFor(t, attempt, binding, worker, facts)
	if result := taskAttemptIn(t, f.workflow(t), attempt); !result.PassStands || result.Decision != "pass" {
		t.Fatalf("the exact protected-delivery result did not stand: %+v", result)
	}
	requireProductionHold(secondSlot.Key)
	secondCheck := takeGeneratedRolesTask(t, f, secondSlot)
	secondWorker := f.worker(t, "session-production-second")
	secondBinding := uuid.NewString()
	wantStatus(t, "confirm the second production check at its exact merge",
		f.call(t, http.MethodPut, "/runs/"+secondCheck+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": secondWorker.Token, "binding_id": secondBinding,
			"repository": settlementRepo, "pull_request": second.number, "revision": second.landed,
			"readiness_revision": f.launchRevision(t, secondCheck),
		}), http.StatusOK)
	if !failLast {
		if fault == creditProductionTwice {
			wantStatus(t, "refuse crediting the first delivery's pass to the second",
				f.submit(t, secondCheck, secondBinding, secondWorker, facts), http.StatusBadRequest)
		} else if fault != suppressProduction {
			facts.Commit = second.landed
			f.reportFor(t, secondCheck, secondBinding, secondWorker, facts)
		}
		result := taskAttemptIn(t, f.workflow(t), secondCheck)
		if !result.PassStands || result.Report == nil {
			requireProductionHold(secondSlot.Key)
			if fault == creditProductionTwice {
				return creditProductionTwice
			}
			return suppressProduction
		}
		if result.Report.ID == firstReceipt.ID || result.Report.Commit != second.landed {
			return creditProductionTwice
		}
		if launch := result.LatestLaunch(); launch == nil || launch.Session != secondWorker.Token ||
			launch.Session == worker.Token || launch.Session == reviewer.Token ||
			launch.Placement == nil || launch.Placement.Revision != second.landed {
			t.Fatalf("the second delivery did not verify with its own tester at its merge: %+v", launch)
		}
		if fault != suppressClose {
			wantClosed(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), closeOutcomeClosed)
		}
		state := close.closeState(t, close.daemon)
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" || close.events(t, "issue.closed") != 1 {
			return suppressClose
		}
		return ""
	}
	failure := report.Facts{Summary: "The second production check found a regression", Body: "{}", Commit: second.landed,
		Verdict: "fail", FailedTasks: []string{second.task}}
	wrongTarget := failure
	wrongTarget.FailedTasks = []string{first.task}
	wantStatus(t, "refuse a failure attributed to the other protected merge",
		f.submit(t, secondCheck, secondBinding, secondWorker, wrongTarget), http.StatusBadRequest)
	receipt := f.reportFor(t, secondCheck, secondBinding, secondWorker, failure)
	if replay := f.reportFor(t, secondCheck, secondBinding, secondWorker, failure); replay.ID != receipt.ID {
		t.Fatalf("retry returned receipt %s, want %s", replay.ID, receipt.ID)
	}
	after := f.workflow(t)
	want := []workflowstore.TaskDefect{{Attempt: secondAttempt, Receipt: receipt.ID}}
	if !slices.Equal(after.Defects, want) {
		t.Fatalf("production report %s recorded defects %+v, want one for its delivered attempt %+v", receipt.ID, after.Defects, want)
	}
	if result := taskAttemptIn(t, after, secondCheck); result.Decision != "fail" || result.PassStands {
		t.Errorf("production failure passed verification: %+v", result)
	}
	if source := taskSlotIn(t, after, second.task); source.Attempt != secondAttempt || source.Ready || !taskAttemptIn(t, after, secondAttempt).Delivered {
		t.Errorf("production failure restarted delivered work: %+v", source)
	}
	return ""
}

func generatedRoleOccurrence(t *testing.T, f taskSettlementFixture, sourceKey string, generated []workflowstore.TaskSlot) string {
	t.Helper()
	snapshot := decodeBody[struct {
		Tasks []struct {
			Key        string  `json:"key"`
			Role       string  `json:"role"`
			Serves     *string `json:"serves"`
			Occurrence *string `json:"merge_occurrence"`
		} `json:"tasks"`
	}](t, wantStatus(t, "read the generated tasks with the authored ones", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	var occurrence string
	var found int
	for _, slot := range snapshot.Tasks {
		if slot.Key == sourceKey && (slot.Serves != nil || slot.Occurrence != nil) {
			t.Fatalf("authored task %s carries generated metadata: %+v", sourceKey, slot)
		}
		if !slices.ContainsFunc(generated, func(task workflowstore.TaskSlot) bool { return task.Key == slot.Key }) {
			continue
		}
		if slot.Serves == nil || *slot.Serves != sourceKey || slot.Occurrence == nil || *slot.Occurrence == "" || slot.Role == "" {
			t.Fatalf("generated task %s does not identify its role and merge of %s: %+v", slot.Key, sourceKey, slot)
		}
		if occurrence != "" && *slot.Occurrence != occurrence {
			t.Fatalf("generated tasks for the same source have different merge occurrences: %s and %s", occurrence, *slot.Occurrence)
		}
		occurrence = *slot.Occurrence
		found++
	}
	if found != len(generated) {
		t.Fatalf("read %d of %d generated tasks for %s", found, len(generated), sourceKey)
	}
	return occurrence
}

func TestTaskPlanRefusesTransitiveMergeWaitCycles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tasks []map[string]any
	}{
		{
			name: "review waits through a delivery consumer",
			tasks: []map[string]any{
				{"id": "source", "role": "implementer", "merges": true},
				{"id": "consumer", "role": "implementer", "needs": []string{"source"}},
				{"id": "checker", "role": "reviewer", "attests": []string{"source"}, "needs": []string{"consumer"}},
			},
		},
		{
			name: "two mergers wait through each other's consumers",
			tasks: []map[string]any{
				{"id": "first", "role": "implementer", "merges": true},
				{"id": "second", "role": "implementer", "merges": true},
				{"id": "first-consumer", "role": "implementer", "needs": []string{"first"}},
				{"id": "second-consumer", "role": "implementer", "needs": []string{"second"}},
				{"id": "first-review", "role": "reviewer", "attests": []string{"first"}, "needs": []string{"second-consumer"}},
				{"id": "second-review", "role": "reviewer", "attests": []string{"second"}, "needs": []string{"first-consumer"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			unrelated := map[string]any{"id": "unrelated", "role": "reviewer"}
			rig.setPlan(t, unrelated)
			attempt := rig.take(t, "unrelated", uuid.NewString())
			before := rig.snapshot(t)
			response := rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
				"source": "default", "generation": 2, "tasks": append(slices.Clone(tc.tasks), unrelated),
			})
			wantStatus(t, "refuse the plan whose check waits for its own delivery", response, http.StatusBadRequest)
			if code := responseCode(t, response); code != "PLAN_INPUT" ||
				!strings.Contains(response.Body.String(), "merge") || !strings.Contains(response.Body.String(), "cycle") {
				t.Fatalf("refusal does not identify the implicit merge cycle: %s", response.Body.String())
			}
			after := rig.snapshot(t)
			if after.Revision != before.Revision || len(after.Tasks) != 1 || after.Tasks[0].Attempt != attempt {
				t.Fatalf("refusing the cycle changed the selected plan or unrelated attempt: %+v", after)
			}
		})
	}

	t.Run("review waits through a join that uses ready work", func(t *testing.T) {
		rig := newTaskWorkflowRig(t)
		rig.setPlan(t,
			map[string]any{"id": "source", "role": "implementer", "merges": true},
			map[string]any{"id": "join", "role": "joiner", "needs": []string{"source"}},
			map[string]any{"id": "checker", "role": "reviewer", "attests": []string{"source"}, "needs": []string{"join"}},
		)
		if snapshot := rig.snapshot(t); len(snapshot.Plan.Tasks) != 3 {
			t.Fatalf("plan with a ready-work join was not selected: %+v", snapshot.Plan)
		}
	})
}

func TestTaskPlanHoldsMergeWorkUntilTheReviewerReportsItsBoundHead(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)

	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-head-recovery-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	wantStatus(t, "refuse a new review without its reviewed commit",
		f.submit(t, review, binding, reviewer, report.Facts{Summary: "The review omitted its head", Verdict: "pass", Body: "{}"}),
		http.StatusBadRequest)
	after := f.workflow(t)
	kept := taskAttemptIn(t, after, review)
	slot := taskSlotIn(t, after, "review")
	if kept.Report != nil || kept.PassStands || slot.Attempt != review || !slot.LaunchReady {
		t.Fatalf("the refusal changed the still-bound review: attempt=%+v, slot=%+v", kept, slot)
	}
	if slots := generatedRoleSlots(after, "join", "review"); len(slots) != 0 {
		t.Fatalf("merge work started while its required review was missing a head: %+v", slots)
	}
	if source := taskSlotIn(t, after, "join"); source.Attempt != join || source.Ready {
		t.Fatalf("missing review evidence returned the completed join: %+v", source)
	}

	f.reportReview(t, review, binding, reviewer, "pass")
	after = f.workflow(t)
	if result := taskAttemptIn(t, after, review); !result.PassStands || result.Report == nil || result.Report.Commit != taskWorkflowHead {
		t.Fatalf("the same bound reviewer could not report the exact head: %+v", result)
	}
	if slots := generatedRoleSlots(after, "join", "review"); len(slots) != 2 || !slots[0].Ready || !slots[1].Ready {
		t.Fatalf("the exact-head replacement review left merge work unavailable: %+v", slots)
	}
}

func TestTaskMergeGateKeepsTheAuthoredPullBindingAfterRetro(t *testing.T) {
	f := newTaskSettlementFixture(t)
	doc := createIssueDocument(t, f.handler, f.issue.Key, "plan.md",
		":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n"+
			":::plan_task{#other}\nPrepare the other work.\n:::\n")
	planID := uuid.NewString()
	reviewToProducer := false
	selectPlan := func(version int, reviewMerges bool) {
		t.Helper()
		reviewTask := reviewOfJoin("review")
		reviewTask["merges"] = reviewMerges
		if reviewToProducer {
			reviewTask["role"] = "implementer"
			delete(reviewTask, "merges")
		}
		wantStatus(t, "select the owner plan", f.call(t, http.MethodPut, "/plans/"+planID, f.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
			"tasks": []map[string]any{joinedTask(), reviewTask, {"id": "other", "role": "implementer", "merges": false}},
		}), http.StatusOK)
	}
	selectPlan(1, false)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	join := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "join"))
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	review := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "review"))
	reviewer := f.worker(t, "session-gate-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, 'alice', 1, 'APPROVED', $3, clock_timestamp(), true)`,
		settlementRepo, settlementPull, taskWorkflowHead); err != nil {
		t.Fatal(err)
	}
	gate := NewGateReader(f.served.deps, nil)
	beforeReport, err := gate.ResultsAt(t.Context(), f.issue.Key, taskWorkflowHead, settlementRepo, "", settlementPull)
	if err != nil || !slices.Contains(beforeReport.Failing, "task_check:review") {
		t.Fatalf("a person's GitHub approval substituted for the authored review: %+v, err=%v", beforeReport, err)
	}
	originalReview := f.reportReview(t, review, binding, reviewer, "pass")
	requireGatePass := func(stage string) {
		t.Helper()
		state, err := gate.ResultsAt(t.Context(), f.issue.Key, taskWorkflowHead, settlementRepo, "", settlementPull)
		if err != nil || !state.Read || !state.AcceptancePassed || len(state.Failing) != 0 {
			t.Fatalf("merge gate %s = %+v, err=%v, want the authored binding and its independent review", stage, state, err)
		}
	}
	requireGatePass("before retro")
	slots := generatedRoleSlots(f.workflow(t), "join", "review")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" })
	if index < 0 {
		t.Fatalf("the current review started no generated retro: %+v", slots)
	}
	retro := takeGeneratedRolesTask(t, f, slots[index])
	worker := f.worker(t, "session-gate-retro")
	f.reportFor(t, retro, f.confirmAt(t, retro, worker, taskWorkflowHead), worker, report.Facts{Summary: "Retro complete"})
	requireGatePass("after retro")

	requireBindingRefusal := func(stage string) {
		t.Helper()
		state, err := gate.ResultsAt(t.Context(), f.issue.Key, taskWorkflowHead, settlementRepo, "", settlementPull)
		if err != nil || !state.Read || state.AcceptancePassed || !slices.Equal(state.Failing, []string{"task_pull_request_binding"}) {
			t.Fatalf("merge gate %s = %+v, err=%v, want a pull binding refusal", stage, state, err)
		}
	}
	editToVersion(t, f.handler, doc.ID, 2, map[string]any{"op": "replace", "find": "Review the work.", "with": "Review the joined work."})
	selectPlan(2, true)
	requireBindingRefusal("after selecting a second merge owner")
	editToVersion(t, f.handler, doc.ID, 3, map[string]any{"op": "replace", "find": "Review the joined work.", "with": "Review the work."})
	selectPlan(3, false)
	requireGatePass("after restoring the original merge intent")
	if standing := taskAttemptIn(t, f.workflow(t), review); !standing.PassStands || standing.Report == nil || standing.Report.ID != originalReview.ID {
		t.Fatalf("reselection replaced the original exact review: %+v", standing)
	}
	editToVersion(t, f.handler, doc.ID, 4, map[string]any{"op": "replace", "find": "Review the work.", "with": "Keep the original independent result."})
	reviewToProducer = true
	selectPlan(4, false)
	requireGatePass("after relabeling the original review with no authored output")

	other := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "other"))
	otherWorker := f.worker(t, "session-other-producer")
	f.reportFor(t, other, f.confirmAt(t, other, otherWorker, taskWorkflowHead), otherWorker, report.Facts{
		Summary: "The other producer also claims the pull", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	requireBindingRefusal("after a nonmerging producer explicitly claims the same pull")
}

func TestGeneratedMergerCarriesTheGateVerifiedForwardMerge(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	h := mergewindowtest.NewHarness(t, f.database)
	repo := mergewindowtest.Repo
	rig.serveTaskPullIdentity(repo, settlementPull)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
	forward := h.Origin.SHA("m_apart")
	worktree := h.Origin.Clone(t)
	checked := h.Origin.Git(t, worktree, "rev-parse", forward+"^2")
	base := h.Origin.SHA("main")
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
	readHead := func(head string) {
		t.Helper()
		writeHead(t, f.database, repo, settlementPull, head, "open", f.issue.Key)
		h.Exec(`update pull_request_heads set attribution_complete = true,
			verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at
			where repo = $1 and number = $2 and issue_key = $3`, repo, settlementPull, f.issue.Key)
	}
	f.setPlan(t, joinedTask(), reviewOfJoin("review"),
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	readHead(checked)
	confirm := func(attempt string, worker tourCaller, head string) {
		t.Helper()
		binding := uuid.NewString()
		wantStatus(t, "confirm the exact current pull head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": repo, "pull_request": settlementPull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
		}), http.StatusOK)
		if head != checked {
			return
		}
		facts := report.Facts{Summary: "Work finished", Verdict: "pass", Commit: checked}
		if worker.Token == "session-forward-reviewer" {
			facts.Body = "{}"
		}
		f.reportFor(t, attempt, binding, worker, facts)
	}
	join := f.take(t, "join", f.team)
	confirm(join, f.worker(t, "session-forward-joiner"), checked)
	review := f.take(t, "review", f.team)
	confirm(review, f.worker(t, "session-forward-reviewer"), checked)
	owner := f.worker(t, "session-forward-architect")
	wantStatus(t, "the daemon names the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.take(t, "accept", f.team)
	binding := uuid.NewString()
	wantStatus(t, "confirm the acceptance on the shared revision without a pull assignment", f.call(t, http.MethodPut,
		"/runs/"+accept+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": owner.Token, "binding_id": binding, "agent_key": owner.Token,
			"repository": repo, "revision": checked, "readiness_revision": f.launchRevision(t, accept),
		}), http.StatusOK)
	f.reportFor(t, accept, binding, owner, report.Facts{Summary: "Accepted the joined work", Verdict: "pass", Commit: checked})
	accepted := taskAttemptIn(t, f.workflow(t), accept)
	launch := accepted.LatestLaunch()
	if !accepted.PassStands || accepted.Report == nil || accepted.Report.Commit != checked ||
		launch == nil || launch.Session != owner.Token || launch.Placement == nil || launch.Placement.PullRequest != 0 ||
		!slices.Equal(accepted.Inputs, []workflowstore.AttemptInput{{Attempt: review}}) {
		t.Fatalf("acceptance did not stand on the exact reviewer input and shared revision without a pull: %+v", accepted)
	}
	if slots := generatedRoleSlots(f.workflow(t), "join", "review", "accept"); len(slots) != 2 {
		t.Fatalf("same-head review did not qualify both generated tasks: %+v", slots)
	}
	deps := f.served.deps
	deps.GitHub = h.GitHubClient()
	gate := NewGateReader(deps, h.Evaluator.Worker)
	ordinary := h.Origin.Commit(t, worktree, checked, "ordinary change", map[string]string{"ordinary.txt": "new code\n"})
	h.Origin.Push(t, worktree, ordinary)
	readHead(ordinary)
	if result, err := gate.ResultsAt(t.Context(), f.issue.Key, ordinary, repo, base, settlementPull); err != nil || result.AcceptancePassed {
		t.Fatalf("the gate carried a pass over an ordinary commit: %+v, %v", result, err)
	}
	if slots := generatedRoleSlots(f.workflow(t), "join", "review", "accept"); len(slots) != 0 {
		t.Fatalf("the ordinary commit made generated work ready: %+v", slots)
	}
	readHead(forward)
	if slots := generatedRoleSlots(f.workflow(t), "join", "review", "accept"); len(slots) != 0 {
		t.Fatalf("the forward head was trusted before the gate verified it: %+v", slots)
	}
	if result, err := gate.ResultsAt(t.Context(), f.issue.Key, forward, repo, base, settlementPull); err != nil ||
		!result.AcceptancePassed || len(result.Failing) != 0 {
		t.Fatalf("the gate fixture did not verify the actual base merge: %+v, %v", result, err)
	}
	after := f.workflow(t)
	if slots := generatedRoleSlots(after, "join", "review", "accept"); len(slots) != 2 || !slots[0].Ready || !slots[1].Ready {
		t.Fatalf("verified forward merge did not carry the needs-only acceptance into merger and retro readiness: %+v", slots)
	}
	if got := taskSlotIn(t, after, "review"); got.Ready || got.Attempt != review {
		t.Fatalf("verified forward merge reopened the existing review: %+v", got)
	}
	if _, err := gate.ResultsAt(t.Context(), f.issue.Key, forward, repo, base, settlementPull); err != nil {
		t.Fatalf("repeat the same verified pair: %v", err)
	}
	if replay := f.workflow(t); replay.Revision != after.Revision {
		t.Fatalf("replaying the same proof moved the issue revision from %d to %d", after.Revision, replay.Revision)
	}
	slots := generatedRoleSlots(after, "join", "review", "accept")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
	if index < 0 {
		t.Fatalf("verified forward merge produced no merger: %+v", slots)
	}
	merger := slots[index]
	attempt := takeGeneratedRolesTask(t, f, merger)
	recordDefaultBranch := func(branch string) {
		t.Helper()
		if changed := h.Exec(`update merge_window_repositories set default_branch = $2, read_at = clock_timestamp() where repo = $1`, repo, branch); changed.RowsAffected() != 1 {
			t.Fatalf("record %s as the default branch of %s: changed %d rows", branch, repo, changed.RowsAffected())
		}
	}
	recordDefaultBranch("trunk")
	if after := f.workflow(t); taskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger kept its proof after the default branch changed at the same revision")
	}
	recordDefaultBranch("main")
	if after := f.workflow(t); !taskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger did not regain its proof on the original default branch and revision")
	}
	confirm(attempt, f.worker(t, "session-forward-merger"), forward)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, ordinary, repo)
	if after := f.workflow(t); taskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger kept its proof after the repository's recorded default-base revision changed")
	}
}

func generatedRoleSlots(workflow workflowstore.TaskWorkflow, authored ...string) []workflowstore.TaskSlot {
	var slots []workflowstore.TaskSlot
	for _, slot := range workflow.Tasks {
		if !slices.Contains(authored, slot.ID) && !slot.Cancelled {
			slots = append(slots, slot)
		}
	}
	return slots
}

func takeGeneratedRolesTask(t *testing.T, f taskSettlementFixture, slot workflowstore.TaskSlot) string {
	t.Helper()
	response := wantStatus(t, "take "+slot.Key, f.call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
		f.daemon, takeTaskBody(f.team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
	grant := decodeBody[taskTakeResult](t, response)
	if grant.TeamRun != f.team || grant.Attempt == "" {
		t.Fatalf("take %s = %+v, want an attempt for %s", slot.Key, grant, f.team)
	}
	return grant.Attempt
}

func TestAnEarlierTaskMergeReportsDoNotChangeTheNextRun(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first report after the next change", "replay an accepted report"} {
		t.Run(name, func(t *testing.T) {
			work := map[string]any{"id": "work", "role": "implementer", "merges": true}
			review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
			f := newTaskSettlementFixture(t, work, review)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			seedExec(t, f.database, "record the protected base", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40))
			seedExec(t, f.database, "attribute the pull request to its issue", `
				update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			workAttempt := f.take(t, "work", f.team)
			implementer := f.worker(t, "session-implementer")
			f.reportFor(t, workAttempt, f.confirmAt(t, workAttempt, implementer, taskWorkflowHead), implementer,
				report.Facts{Summary: "Work ready", Commit: taskWorkflowHead, Body: "{}"})
			reviewAttempt := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			f.reportReview(t, reviewAttempt, f.confirmAt(t, reviewAttempt, reviewer, taskWorkflowHead), reviewer, "pass")
			slots := generatedRoleSlots(f.workflow(t), "work", "review")
			index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
			if index < 0 || !slots[index].Ready {
				t.Fatalf("the approved work produced no ready merger: %+v", slots)
			}
			mergerSlot := slots[index]
			attempt := takeGeneratedRolesTask(t, f, mergerSlot)
			worker := f.worker(t, "session-merger")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, withTestPullIDs(delivery.PullRequestHead{
				Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/" + f.issue.Key,
				BaseRef: "main", IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: mergeCommit, MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: settlementRepo,
			})); err != nil {
				t.Fatal(err)
			}
			if got := taskAttemptIn(t, f.workflow(t), workAttempt); !got.Delivered {
				t.Fatalf("the original implementation has no protected delivery: %+v", got)
			}
			key := uuid.NewString()
			input := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
				Summary: "GitHub merged the assigned pull.", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull, MergeCommit: mergeCommit},
			}}
			submit := func() *httptest.ResponseRecorder {
				return f.serve(f.reportRequest(t, attempt, worker, input, key))
			}
			requireReceipt := func(response *httptest.ResponseRecorder, status string) report.Receipt {
				t.Helper()
				receipt := decodeBody[report.Receipt](t, response)
				if !receipt.ForLaunch(f.issue.Key, attempt, input.Launch, worker.Token) || receipt.Status != status ||
					!receipt.Facts.SameAs(input.Facts) || receipt.HandoffID != "" || receipt.HandoffVersion != 0 {
					t.Fatalf("merge receipt = %+v, want %s for the bound launch with the submitted facts and no handoff", receipt, status)
				}
				stored, err := workflowstore.ReadRunReport(t.Context(), f.database.Pool, f.issue.Key, attempt, receipt.ID)
				if err != nil {
					t.Fatalf("read stored merge receipt %s: %v", receipt.ID, err)
				}
				if stored.ID != receipt.ID || !stored.ForLaunch(f.issue.Key, attempt, input.Launch, worker.Token) ||
					stored.Status != status || !stored.Facts.SameAs(receipt.Facts) || stored.Reason != receipt.Reason ||
					stored.HandoffID != receipt.HandoffID || stored.HandoffVersion != receipt.HandoffVersion {
					t.Fatalf("stored merge receipt = %+v, want %+v", stored, receipt)
				}
				return receipt
			}
			var saved *httptest.ResponseRecorder
			if name == "replay an accepted report" {
				saved = wantStatus(t, "record the exact protected merge report", submit(), http.StatusOK)
				accepted := requireReceipt(saved, report.Accepted)
				if got := countRows(t, f.database, `select count(*) from events
					where issue_key = $1 and type = $2 and payload->>'run' = $3 and payload->>'receipt' = $4`,
					f.issue.Key, report.Event, attempt, accepted.ID); got != 1 {
					t.Fatalf("accepting the bound merge report stored %d report events for receipt %s, want 1", got, accepted.ID)
				}
			}
			closeReportedTask(t, f, url.PathEscape(mergerSlot.Key), attempt)
			afterMerge := map[string]any{"id": "after-merge", "role": "reviewer", "attests": []string{"work"}}
			f.setPlan(t, work, review, afterMerge)
			check := f.take(t, "after-merge", f.team)
			checker := f.worker(t, "session-after-merge")
			defect := f.reportReview(t, check, f.confirmAt(t, check, checker, taskWorkflowHead), checker, "fail")
			closeReportedTask(t, f, "after-merge", check)
			if view := f.workflow(t); !slices.ContainsFunc(view.Defects, func(d report.TaskDefect) bool {
				return d.Attempt == workAttempt && d.Receipt == defect.ID
			}) {
				t.Fatalf("the failed check did not record a defect on the delivered work: %+v", view.Defects)
			}
			f.setPlan(t, work, review, afterMerge,
				map[string]any{"id": "fix", "role": "implementer", "merges": false, "fixes_defect": defect.ID})
			next := f.take(t, "fix", f.team)
			nextWorker := f.worker(t, "session-next-change")
			f.confirm(t, next, f.team, nextWorker)
			before := f.workflow(t)
			priorMerger := taskAttemptIn(t, before, attempt)
			beforeFix := taskAttemptIn(t, before, next)
			beforeWork := taskAttemptIn(t, before, workAttempt)
			if !beforeWork.Delivered || beforeWork.Report == nil {
				t.Fatalf("the active fix lost the original delivered work: %+v", beforeWork)
			}
			revision := taskSlotIn(t, before, "fix").ReadinessRevision
			lastEvent := countRows(t, f.database, `select coalesce(max(id), 0) from events where issue_key = $1`, f.issue.Key)
			if lastEvent == 0 {
				t.Fatal("the workflow fixture stored no issue events before the merge report")
			}

			var wantTaskWakes int
			if saved != nil {
				answer := wantStatus(t, "replay the original merge receipt while the fix runs", submit(), http.StatusOK)
				if !replayed(answer) || answer.Body.String() != saved.Body.String() {
					t.Fatalf("old merge replay = %s, want the original %s", answer.Body.String(), saved.Body.String())
				}
				requireReceipt(answer, report.Accepted)
			} else {
				answer := wantStatus(t, "retain the late merge report while the fix runs", submit(), http.StatusOK)
				requireReceipt(answer, report.Historical)
				wantTaskWakes = 1
			}
			if got := countRows(t, f.database, `select count(*) from workflow_run_reports
				where issue_key = $1 and run_id = $2::uuid and launch = $3`, f.issue.Key, attempt, int64(input.Launch)); got != 1 {
				t.Fatalf("the merger's bound launch holds %d reports, want 1", got)
			}
			var reports, taskWakes, mergerWakes int
			if err := f.database.Pool.QueryRow(t.Context(), `
				select count(*) filter (where type = $3),
				       count(*) filter (where type = $4),
				       count(*) filter (where type = $4 and payload->>'task' = $5)
				from events where issue_key = $1 and id > $2
			`, f.issue.Key, lastEvent, report.Event, report.TaskChangedEvent, priorMerger.Task).Scan(&reports, &taskWakes, &mergerWakes); err != nil {
				t.Fatalf("read issue events after the earlier merge report: %v", err)
			}
			if reports != 0 || taskWakes != wantTaskWakes || mergerWakes != wantTaskWakes {
				t.Fatalf("the old merge wrote %d current report events and %d task wakes (%d for the merger), want 0 report events and %d merger wakes",
					reports, taskWakes, mergerWakes, wantTaskWakes)
			}
			after := f.workflow(t)
			if got := taskAttemptIn(t, after, next); !got.Current || got.Report != nil || len(got.Launches) != 1 ||
				got.Launches[0].Session != nextWorker.Token || got.Launches[0].Retired || got.Launches[0].EndedAt != nil ||
				!reflect.DeepEqual(got, beforeFix) || taskSlotIn(t, after, "fix").Attempt != next ||
				taskSlotIn(t, after, "fix").ReadinessRevision != revision {
				t.Fatalf("the earlier merge changed its successor %s: %+v", next, got)
			}
			if got := taskAttemptIn(t, after, attempt); !reflect.DeepEqual(got.Report, priorMerger.Report) ||
				got.Decision != priorMerger.Decision || saved == nil && got.Report != nil {
				t.Fatalf("the earlier merge changed its standing result: before=%+v after=%+v", priorMerger, got)
			}
			if got := taskAttemptIn(t, after, workAttempt); !got.Delivered || !reflect.DeepEqual(got.Report, beforeWork.Report) {
				t.Fatalf("the earlier merge changed the delivered work: before=%+v after=%+v", beforeWork, got)
			}
			if !slices.Equal(after.Defects, before.Defects) || !slices.Contains(after.Defects, report.TaskDefect{Attempt: workAttempt, Receipt: defect.ID}) {
				t.Fatalf("the earlier merge changed the delivered work's defects: before=%+v after=%+v", before.Defects, after.Defects)
			}
		})
	}
}
