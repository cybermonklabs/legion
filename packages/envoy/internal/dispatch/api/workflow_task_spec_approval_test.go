package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestFrozenApprovedVersionSelectedTaskBasis(t *testing.T) {
	parent := newTaskWorkflowRig(t)
	project := legionProjectOf(parent.issue.Key)
	child := decodeBody[tourIssue](t, wantStatus(t, "create a child that may cite its ancestor",
		dispatchRequest(t, parent.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "parent": parent.issue.Key, "title": "A separate child archive",
			"spec": "The child archive.", "assignee": "alice", "force": true,
		}, "alice"), http.StatusCreated))
	awaitSettled(t, parent.database, child.Document)
	rig := taskWorkflowRig{routeTour: parent.routeTour, issue: child, daemon: parent.daemon}
	foreign := parent.issue
	wantStatus(t, "publish the child's independent Spec hold",
		rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": child.Document, "holds": true}},
		}), http.StatusOK)
	gates := recordedDesignGates(t, rig.handler, child.Key)
	if len(gates) != 1 || gates[0].ArtifactID != child.Document || gates[0].Holds == nil || !*gates[0].Holds ||
		foreign.Key == child.Key || foreign.Document == child.Document {
		t.Fatalf("foreign citation requires a separately held child Spec: child %+v, parent %+v, gates %+v", child, foreign, gates)
	}
	writeTaskApprovalSpec(t, rig, foreign, 2, "Return two entries from the foreign archive.")
	writeTaskApprovalSpec(t, rig, foreign, 3, "Return three entries from the foreign archive.")
	approveVersion(t, rig.handler, foreign.Document, "alice", 3)
	if reviews := listReviews(t, rig.handler, foreign.Document); len(reviews) != 1 || reviews[0].Version != 3 || reviews[0].State != "approved" {
		t.Fatalf("ancestor Spec needs its own personal v3 approval: %+v", reviews)
	}
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two entries from this archive.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three entries from this archive.")
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 1 || reviews[0].Version != 2 ||
		reviews[0].State != "approved" || reviews[0].Actor.ID != "alice" {
		t.Fatalf("local Spec must have one personal approval of v2 before any take: %+v", reviews)
	}

	local := "dispatch://" + rig.issue.Key + "/spec#b-limit"
	other := "dispatch://" + foreign.Key + "/spec#b-limit"
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
		{id: "approved", serves: local + "@v2"},
		{id: "draft", serves: local + "@v3"},
		{id: "foreign", serves: other + "@v3"},
		{id: "legacy", serves: local},
	})
	before := rig.snapshot(t)
	ready := map[string]bool{}
	for _, slot := range before.Tasks {
		ready[slot.ID] = slot.Ready
	}
	for id, want := range map[string]bool{"approved": true, "draft": false, "foreign": false, "legacy": true} {
		if got, found := ready[id]; !found || got != want {
			t.Errorf("per-task-readiness: slot %s present=%t ready=%t, want present and ready=%t", id, found, got, want)
		}
	}

	team := uuid.NewString()
	for _, id := range []string{"draft", "foreign"} {
		response := takeTaskApprovalFixture(t, rig, id, keys[id], team)
		if response.Code != http.StatusConflict {
			t.Errorf("exact-citation-take: %s HTTP %d, want approval conflict: %s", id, response.Code, response.Body.String())
			continue
		}
		if code, reason := refusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
			t.Errorf("exact-citation-take: %s conflict was %s %s, want a Spec approval hold", id, code, reason)
		}
	}
	if got := rig.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("exact-citation-take: denied tasks persisted attempts: %+v", got.Attempts)
	}

	attempts := []string{
		confirmTaskApprovalFixture(t, rig, "approved", keys["approved"], team),
		confirmTaskApprovalFixture(t, rig, "legacy", keys["legacy"], team),
	}
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	attempts = append(attempts, confirmTaskApprovalFixture(t, rig, "draft", keys["draft"], team))
	response := takeTaskApprovalFixture(t, rig, "foreign", keys["foreign"], team)
	wantStatus(t, "a foreign citation still cannot use the local or foreign Spec's approval", response, http.StatusConflict)
	got := rig.snapshot(t)
	if len(got.Attempts) != len(attempts) {
		t.Fatalf("expected three authorized attempts and no foreign grant: %+v", got.Attempts)
	}
	for _, attempt := range got.Attempts {
		if len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || attempt.Launches[0].Session == "" {
			t.Fatalf("each authorized attempt should have one confirmed worker binding: %+v", attempt)
		}
	}
}

func TestFrozenApprovedVersionEveryCitedRequirementNeedsApproval(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Read the two existing kinds of archive entry.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	draft := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "spec.md",
		":::requirement{#limit}\nRead the two existing kinds of archive entry.\n:::\n\n"+
			":::requirement{#extra}\nAlso read the new archived revisions.\n:::\n")
	if draft.Artifact.ID != rig.issue.Document || draft.Version.Number != 3 {
		t.Fatalf("the new requirement must first exist in Spec v3: %+v", draft)
	}
	awaitSettled(t, rig.database, rig.issue.Document)
	if old := versionMarkdown(t, rig.handler, rig.issue.Document, 2); strings.Contains(old, "#extra") {
		t.Fatalf("the unpinned requirement must be absent from the approved Spec v2: %s", old)
	}

	const namedFile = "archive-scope.md"
	named := createIssueDocument(t, rig.handler, rig.issue.Key, namedFile,
		":::requirement{#scope}\nRead only the public archive fields.\n:::\n")
	awaitSettled(t, rig.database, named.ID)
	approveVersion(t, rig.handler, named.ID, "alice", 1)
	revised := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, namedFile,
		":::requirement{#scope}\nRead the archived detail fields too.\n:::\n")
	if revised.Artifact.ID != named.ID || revised.Version.Number != 2 {
		t.Fatalf("the named document must have its own unapproved v2: %+v", revised)
	}
	awaitSettled(t, rig.database, named.ID)
	if reviews := listReviews(t, rig.handler, named.ID); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("the named document must have only its v1 approval: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
		{id: "new-term", serves: "dispatch://" + rig.issue.Key + "/spec#b-extra"},
		{id: "named", serves: "dispatch://" + rig.issue.Key + "/artifact/" + named.Slug + "#b-scope@v2"},
	})
	team := uuid.NewString()
	for _, slot := range rig.snapshot(t).Tasks {
		if _, selected := keys[slot.ID]; selected && slot.Ready {
			t.Errorf("cited-requirement-readiness: %s was released by an unrelated v2 Spec approval", slot.ID)
		}
	}
	for _, id := range []string{"new-term", "named"} {
		response := takeTaskApprovalFixture(t, rig, id, keys[id], team)
		if response.Code != http.StatusConflict {
			t.Errorf("cited-requirement-take: %s HTTP %d, want approval conflict: %s", id, response.Code, response.Body.String())
		}
	}
	if got := rig.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("unapproved cited requirements persisted grants: %+v", got.Attempts)
	}
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	confirmTaskApprovalFixture(t, rig, "new-term", keys["new-term"], team)
	wantStatus(t, "Spec v3 still cannot approve a different document",
		takeTaskApprovalFixture(t, rig, "named", keys["named"], team), http.StatusConflict)
	approveVersion(t, rig.handler, named.ID, "alice", 2)
	confirmTaskApprovalFixture(t, rig, "named", keys["named"], team)
}

func TestFrozenApprovedVersionNamedCitationKeepsPublishedSpecHold(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Limit the scope of the archive reader.")
	wantStatus(t, "hold implementation on its separately required primary Spec",
		rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": rig.issue.Document, "holds": true}},
		}), http.StatusOK)
	gates := recordedDesignGates(t, rig.handler, rig.issue.Key)
	if len(gates) != 1 || gates[0].ArtifactID != rig.issue.Document || gates[0].Holds == nil || !*gates[0].Holds {
		t.Fatalf("the independent Spec gate is not published: %+v", gates)
	}
	named := createIssueDocument(t, rig.handler, rig.issue.Key, "archive-reader-detail.md",
		":::requirement{#detail}\nRead the archive's index entries.\n:::\n")
	awaitSettled(t, rig.database, named.ID)
	approveVersion(t, rig.handler, named.ID, "alice", 1)
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 0 {
		t.Fatalf("approving the cited document must leave the required primary Spec unapproved: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.issue.Key + "/artifact/" + named.Slug + "#b-detail@v1",
	}})
	team := uuid.NewString()
	frozenRefuseEarlyTake(t, rig, team, keys["work"], "named-document-separate-gate",
		"the exact named requirement is approved but the required primary Spec still has no approval")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	frozenConfirmImplementer(t, rig, team, keys["work"])
}

func TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two archive entries.")
	writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three archive entries.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 1 || reviews[0].Version != 3 || reviews[0].State != "approved" {
		t.Fatalf("only the higher Spec version may be approved: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.issue.Key + "/spec#b-limit@v2",
	}})
	frozenRefuseEarlyTake(t, rig, uuid.NewString(), keys["work"], "higher-approval", "v3 approval does not approve the cited Spec v2")
}

func TestFrozenApprovedVersionRequestedSpecV3UnversionedTask(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two archive entries.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three archive entries.")
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.issue.Key + "/spec#b-limit",
	}})
	ask := requestApproval(t, rig.handler, rig.issue.Document)
	if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
		t.Fatalf("request must name Spec v3: %+v", ask)
	}
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
		t.Fatalf("v3 was only requested, while the sole approval must still be v2: %+v", reviews)
	}
	team := uuid.NewString()
	frozenRefuseEarlyTake(t, rig, team, keys["work"], "open-v3-request", "the requested Spec v3 still needs approval even without a versioned task citation")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	frozenConfirmImplementer(t, rig, team, keys["work"])
}

type taskApprovalFixture struct {
	id, serves string
}

func writeTaskApprovalSpec(t *testing.T, rig taskWorkflowRig, issue tourIssue, number int, words string) {
	t.Helper()
	body := ":::requirement{#limit}\n" + words + "\n:::\n"
	written := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", body)
	if written.Artifact.ID != issue.Document || written.Version.Number != number {
		t.Fatalf("write %s Spec v%d: got %s v%d, want document %s", issue.Key, number, written.Artifact.ID, written.Version.Number, issue.Document)
	}
	awaitSettled(t, rig.database, issue.Document)
}

func selectTaskApprovalPlan(t *testing.T, rig taskWorkflowRig, fixtures []taskApprovalFixture) map[string]string {
	t.Helper()
	var markdown strings.Builder
	tasks := make([]map[string]any, 0, len(fixtures))
	for _, fixture := range fixtures {
		fmt.Fprintf(&markdown, ":::plan_task{#%s role=\"implementer\" serves=%q}\nImplement %s.\n:::\n\n", fixture.id, fixture.serves, fixture.id)
		tasks = append(tasks, map[string]any{"id": fixture.id, "role": "implementer"})
	}
	plan := seedPlanWithStagedAttributes(t, rig.handler, rig.issue.Key, "plan.md", markdown.String())
	awaitSettled(t, rig.database, plan.ID)
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the version of the authored plan",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1, "tasks": tasks,
		}), http.StatusOK))
	if selected.ArtifactID == nil || *selected.ArtifactID != plan.ID || selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != len(fixtures) {
		t.Fatalf("selected plan does not identify its authored document version and tasks: %+v", selected)
	}
	stored := versionMarkdown(t, rig.handler, plan.ID, 1)
	keys := make(map[string]string, len(fixtures))
	for i, task := range selected.Tasks {
		fixture := fixtures[i]
		if task.ID != fixture.id || task.BlockID == "" || !strings.Contains(stored, fmt.Sprintf("serves=%q", fixture.serves)) {
			t.Fatalf("selected task %s lost its canonical block or authored citation %s: %+v\n%s", fixture.id, fixture.serves, task, stored)
		}
		keys[task.ID] = task.BlockID
	}
	return keys
}

func takeTaskApprovalFixture(t *testing.T, rig taskWorkflowRig, id, taskKey, team string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take", rig.daemon,
		takeTaskBody(team, uuid.NewString(), rig.revision(t, id)))
}

func confirmTaskApprovalFixture(t *testing.T, rig taskWorkflowRig, id, taskKey, team string) string {
	t.Helper()
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the approved task "+id,
		takeTaskApprovalFixture(t, rig, id, taskKey, team), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("task %s take = %+v, want a grant to team %s", id, grant, team)
	}
	worker := rig.worker(t, "session-exact-spec-"+id)
	rig.confirm(t, grant.Attempt, team, worker)
	return grant.Attempt
}
