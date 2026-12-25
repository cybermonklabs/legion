package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestGeneratedMergerAndRetroUseOrdinaryTaskCustody(t *testing.T) {
	rig := newTaskWorkflowRig(t)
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
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	first := map[string]any{"id": "first", "role": "implementer", "merges": true}
	second := map[string]any{"id": "second", "role": "implementer", "merges": true}
	review := func(id string) map[string]any {
		return map[string]any{"id": id + "-review", "role": "reviewer", "attests": []string{id}}
	}
	rig.setPlan(t, first, review("first"), second, review("second"))
	const secondPull = 71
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
		wantStatus(t, "confirm at the task's pull request", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, map[string]any{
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

func TestGeneratedProductionFollowsEachProtectedMerge(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	const projectRole = "tester"
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "register the plan with configured production verification",
		f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": projectRole,
			"tasks": []map[string]any{
				{"id": "first", "role": "implementer", "merges": true},
				{"id": "second", "role": "implementer", "merges": true},
				{"id": "unrelated", "role": "reviewer"},
			},
		}), http.StatusOK))
	if selected.ProductionCheckRole != projectRole || len(selected.Tasks) != 3 {
		t.Fatalf("selected plan lost its production verification configuration or authored work: %+v", selected)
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
	observe := func(m mergeCase, attempt string) {
		t.Helper()
		writeKnownMergeOnBase(t, f.database, settlementRepo, m.number, m.head, f.issue.Key, "main", m.landed)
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
	firstSlot := slots[0]
	attempt := takeGeneratedRolesTask(t, f, firstSlot)
	worker := f.worker(t, "session-production-tester")
	binding := uuid.NewString()
	input := map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding,
		"repository": settlementRepo, "pull_request": first.number, "readiness_revision": f.launchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "refuse production confirmation on the unmerged head",
		f.call(t, http.MethodPut, path, f.daemon, withFields(input, map[string]any{"revision": first.head})), http.StatusConflict)
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm on the actual merge",
		f.call(t, http.MethodPut, path, f.daemon, withFields(input, map[string]any{"revision": first.landed})), http.StatusOK))
	if pin := confirmed.Placement; pin == nil || pin.Repository != settlementRepo || pin.PullRequest != first.number || pin.Revision != first.landed {
		t.Fatalf("production launch placement %+v does not pin the protected delivery", confirmed.Placement)
	}
	f.take(t, "unrelated", f.team)
	observe(first, firstAttempt)
	observe(second, secondAttempt)
	slots = productionSlots()
	if len(slots) != 2 {
		t.Fatalf("delivering and replaying two protected merges yielded %+v, want two production duties", slots)
	}
	secondKey := taskSlotIn(t, f.workflow(t), second.task).Key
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
	}
	facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: first.head, Verdict: "pass"}
	wantStatus(t, "refuse stale production evidence", f.submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = first.landed
	f.reportFor(t, attempt, binding, worker, facts)
	if result := taskAttemptIn(t, f.workflow(t), attempt); !result.PassStands || result.Decision != "pass" {
		t.Fatalf("the exact protected-delivery result did not stand: %+v", result)
	}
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
