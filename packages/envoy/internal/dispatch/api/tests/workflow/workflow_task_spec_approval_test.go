//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, actor, kind string
		carry             bool
		want              int
	}{
		{name: "a person", actor: `{"kind":"user","id":"smoke"}`, kind: "person", want: http.StatusOK},
		{name: "a person with no kind key", actor: `{"kind":"user","id":"smoke"}`, want: http.StatusOK},
		{name: "a carry of a person's approval", actor: `{"kind":"user","id":"smoke"}`, kind: "person", carry: true, want: http.StatusOK},
		{name: "a session", actor: `{"kind":"session","id":"session-architect"}`, kind: "person", want: http.StatusConflict},
		{name: "an App", actor: `{"kind":"github_app","id":"legion-implement"}`, kind: "person", want: http.StatusConflict},
		{name: "system", actor: `{"kind":"system","id":"document-settlement"}`, kind: "person", want: http.StatusConflict},
		{name: "the empty kind of a shared token", actor: `{"id":"shared-token"}`, kind: "person", want: http.StatusConflict},
		{name: "an approval naming nobody", actor: `{}`, kind: "person", want: http.StatusConflict},
		{name: "a user with an empty id", actor: `{"kind":"user","id":""}`, kind: "person", want: http.StatusConflict},
		{name: "a plan review", actor: `{"kind":"user","id":"smoke"}`, kind: "plan_review", want: http.StatusConflict},
		{name: "a carry of a plan review", actor: `{"kind":"user","id":"smoke"}`, kind: "plan_review", carry: true, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
			apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Read the archived entries.")
			keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
				id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit@v2",
			}})

			team := uuid.NewString()
			before := takeTaskApprovalFixture(t, rig, "work", keys["work"], team)
			apitest.WantStatus(t, "take without a review of the pinned requirement", before, http.StatusConflict)
			const insertReview = `insert into artifact_reviews (artifact_id, version, state, actor, kind, carries_version)
				values ($1::uuid, $2, 'approved', $3::jsonb, $4, $5)`
			switch {
			case tc.kind == "":
				apitest.SeedExec(t, rig.Database, "approval stored before review kinds",
					`insert into artifact_reviews (artifact_id, version, state, actor) values ($1::uuid, 2, 'approved', $2::jsonb)`,
					rig.Issue.Document, tc.actor)
			case tc.carry:
				apitest.SeedExec(t, rig.Database, "source of the carried approval", insertReview, rig.Issue.Document, 1, tc.actor, tc.kind, nil)
				apitest.SeedExec(t, rig.Database, "carried approval of the pinned version", insertReview, rig.Issue.Document, 2, tc.actor, tc.kind, 1)
			default:
				apitest.SeedExec(t, rig.Database, "approval of the pinned version", insertReview, rig.Issue.Document, 2, tc.actor, tc.kind, nil)
			}

			got := takeTaskApprovalFixture(t, rig, "work", keys["work"], team)
			if got.Code != tc.want {
				t.Fatalf("selected task take with %s = HTTP %d, want HTTP %d: %s", tc.name, got.Code, tc.want, got.Body)
			}
			if tc.want == http.StatusConflict {
				if _, reason := testserver.RefusalOf(t, got); !strings.Contains(reason, "still needs its spec approval") {
					t.Fatalf("take with %s was refused for %q, want a Spec approval hold", tc.name, reason)
				}
				if view := rig.Snapshot(t); len(view.Attempts) != 0 {
					t.Fatalf("take with %s persisted attempts: %+v", tc.name, view.Attempts)
				}
				return
			}
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, got)
			if grant.Attempt == "" || grant.TeamRun != team {
				t.Fatalf("take with %s granted %+v, want a new attempt for %s", tc.name, grant, team)
			}
		})
	}
}

func TestSelectedTaskWaitsForFirstApprovalOfItsCitedSpecVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit@v2",
	}})
	taskKey := keys["work"]
	request := apitest.RequestApproval(t, rig.Handler, rig.Issue.Document)
	if request.ID == "" || request.Approval.RequestedVersion != 2 || request.Approval.Approved != nil {
		t.Fatalf("the first approval request must name the cited Spec v2: %+v", request)
	}
	if open := testserver.ReadBlockAsk(t, rig.Handler, request.ID); open.State != "open" || open.WaitingOn != "human" {
		t.Fatalf("the first approval request must be open and waiting for a person: %+v", open)
	}
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 0 {
		t.Fatalf("the cited Spec already has reviews before its first approval: %+v", reviews)
	}

	team := uuid.NewString()
	testserver.FrozenRefuseEarlyTake(t, rig, team, taskKey, "first-cited-approval", "the first request for the cited Spec v2 is still open")

	apitest.AnswerDecisionBlock(t, rig.Handler, request.ID, "alice", []string{"Approve"}, "", nil)
	if answered := testserver.ReadBlockAsk(t, rig.Handler, request.ID); answered.State != "answered" ||
		answered.Answer == nil || answered.Answer.User != "alice" {
		t.Fatalf("the first approval request must record Alice's answer: %+v", answered)
	}
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 ||
		reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Kind != "person" ||
		reviews[0].Actor.Kind != "user" || reviews[0].Actor.ID != "alice" || reviews[0].CarriesVersion != nil ||
		reviews[0].AskID == nil || *reviews[0].AskID != request.ID {
		t.Fatalf("the cited Spec must record one first personal approval of v2 through %s: %+v", request.ID, reviews)
	}
	testserver.FrozenConfirmImplementer(t, rig, team, taskKey)
}

func TestFrozenApprovedVersionSelectedTaskBasis(t *testing.T) {
	t.Parallel()
	parent := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(parent.Issue.Key)
	child := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create a child that may cite its ancestor",
		apitest.DispatchRequest(t, parent.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "parent": parent.Issue.Key, "title": "A separate child archive",
			"spec": "The child archive.", "assignee": "alice", "force": true,
		}, "alice"), http.StatusCreated))
	testserver.AwaitSettled(t, parent.Database, child.Document)
	rig := testserver.TaskWorkflowRig{RouteTour: parent.RouteTour, Issue: child, Daemon: parent.Daemon}
	foreign := parent.Issue
	apitest.WantStatus(t, "publish the child's independent Spec hold",
		rig.Call(t, http.MethodPatch, "", rig.Daemon, map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": child.Document, "holds": true}},
		}), http.StatusOK)
	gates := testserver.RecordedDesignGates(t, rig.Handler, child.Key)
	if len(gates) != 1 || gates[0].ArtifactID != child.Document || gates[0].Holds == nil || !*gates[0].Holds ||
		foreign.Key == child.Key || foreign.Document == child.Document {
		t.Fatalf("foreign citation requires a separately held child Spec: child %+v, parent %+v, gates %+v", child, foreign, gates)
	}
	testserver.WriteTaskApprovalSpec(t, rig, foreign, 2, "Return two entries from the foreign archive.")
	testserver.WriteTaskApprovalSpec(t, rig, foreign, 3, "Return three entries from the foreign archive.")
	apitest.ApproveVersion(t, rig.Handler, foreign.Document, "alice", 3)
	if reviews := apitest.ListReviews(t, rig.Handler, foreign.Document); len(reviews) != 1 || reviews[0].Version != 3 || reviews[0].State != "approved" {
		t.Fatalf("ancestor Spec needs its own personal v3 approval: %+v", reviews)
	}
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two entries from this archive.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three entries from this archive.")
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 || reviews[0].Version != 2 ||
		reviews[0].State != "approved" || reviews[0].Actor.ID != "alice" {
		t.Fatalf("local Spec must have one personal approval of v2 before any take: %+v", reviews)
	}

	local := "dispatch://" + rig.Issue.Key + "/spec#b-limit"
	other := "dispatch://" + foreign.Key + "/spec#b-limit"
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
		{id: "approved", serves: local + "@v2"},
		{id: "draft", serves: local + "@v3"},
		{id: "foreign", serves: other + "@v3"},
		{id: "legacy", serves: local},
	})
	before := rig.Snapshot(t)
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
		if code, reason := testserver.RefusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
			t.Errorf("exact-citation-take: %s conflict was %s %s, want a Spec approval hold", id, code, reason)
		}
	}
	if got := rig.Snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("exact-citation-take: denied tasks persisted attempts: %+v", got.Attempts)
	}

	attempts := []string{
		confirmTaskApprovalFixture(t, rig, "approved", keys["approved"], team),
		confirmTaskApprovalFixture(t, rig, "legacy", keys["legacy"], team),
	}
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	attempts = append(attempts, confirmTaskApprovalFixture(t, rig, "draft", keys["draft"], team))
	response := takeTaskApprovalFixture(t, rig, "foreign", keys["foreign"], team)
	apitest.WantStatus(t, "a foreign citation still cannot use the local or foreign Spec's approval", response, http.StatusConflict)
	got := rig.Snapshot(t)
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
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Read the two existing kinds of archive entry.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	draft := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "spec.md",
		":::requirement{#limit}\nRead the two existing kinds of archive entry.\n:::\n\n"+
			":::requirement{#extra}\nAlso read the new archived revisions.\n:::\n")
	if draft.Artifact.ID != rig.Issue.Document || draft.Version.Number != 3 {
		t.Fatalf("the new requirement must first exist in Spec v3: %+v", draft)
	}
	testserver.AwaitSettled(t, rig.Database, rig.Issue.Document)
	if old := testserver.VersionMarkdown(t, rig.Handler, rig.Issue.Document, 2); strings.Contains(old, "#extra") {
		t.Fatalf("the unpinned requirement must be absent from the approved Spec v2: %s", old)
	}

	const namedFile = "archive-scope.md"
	named := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, namedFile,
		":::requirement{#scope}\nRead only the public archive fields.\n:::\n")
	testserver.AwaitSettled(t, rig.Database, named.ID)
	apitest.ApproveVersion(t, rig.Handler, named.ID, "alice", 1)
	revised := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, namedFile,
		":::requirement{#scope}\nRead the archived detail fields too.\n:::\n")
	if revised.Artifact.ID != named.ID || revised.Version.Number != 2 {
		t.Fatalf("the named document must have its own unapproved v2: %+v", revised)
	}
	testserver.AwaitSettled(t, rig.Database, named.ID)
	if reviews := apitest.ListReviews(t, rig.Handler, named.ID); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("the named document must have only its v1 approval: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
		{id: "new-term", serves: "dispatch://" + rig.Issue.Key + "/spec#b-extra"},
		{id: "named", serves: "dispatch://" + rig.Issue.Key + "/artifact/" + named.Slug + "#b-scope@v2"},
	})
	team := uuid.NewString()
	for _, slot := range rig.Snapshot(t).Tasks {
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
	if got := rig.Snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("unapproved cited requirements persisted grants: %+v", got.Attempts)
	}
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	confirmTaskApprovalFixture(t, rig, "new-term", keys["new-term"], team)
	apitest.WantStatus(t, "Spec v3 still cannot approve a different document",
		takeTaskApprovalFixture(t, rig, "named", keys["named"], team), http.StatusConflict)
	apitest.ApproveVersion(t, rig.Handler, named.ID, "alice", 2)
	confirmTaskApprovalFixture(t, rig, "named", keys["named"], team)
}

func TestFrozenApprovedVersionNamedCitationKeepsPublishedSpecHold(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Limit the scope of the archive reader.")
	apitest.WantStatus(t, "hold implementation on its separately required primary Spec",
		rig.Call(t, http.MethodPatch, "", rig.Daemon, map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": rig.Issue.Document, "holds": true}},
		}), http.StatusOK)
	gates := testserver.RecordedDesignGates(t, rig.Handler, rig.Issue.Key)
	if len(gates) != 1 || gates[0].ArtifactID != rig.Issue.Document || gates[0].Holds == nil || !*gates[0].Holds {
		t.Fatalf("the independent Spec gate is not published: %+v", gates)
	}
	named := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "archive-reader-detail.md",
		":::requirement{#detail}\nRead the archive's index entries.\n:::\n")
	testserver.AwaitSettled(t, rig.Database, named.ID)
	apitest.ApproveVersion(t, rig.Handler, named.ID, "alice", 1)
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 0 {
		t.Fatalf("approving the cited document must leave the required primary Spec unapproved: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.Issue.Key + "/artifact/" + named.Slug + "#b-detail@v1",
	}})
	team := uuid.NewString()
	testserver.FrozenRefuseEarlyTake(t, rig, team, keys["work"], "named-document-separate-gate",
		"the exact named requirement is approved but the required primary Spec still has no approval")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	testserver.FrozenConfirmImplementer(t, rig, team, keys["work"])
}

func TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 || reviews[0].Version != 3 || reviews[0].State != "approved" {
		t.Fatalf("only the higher Spec version may be approved: %+v", reviews)
	}
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit@v2",
	}})
	testserver.FrozenRefuseEarlyTake(t, rig, uuid.NewString(), keys["work"], "higher-approval", "v3 approval does not approve the cited Spec v2")
}

func TestFrozenApprovedVersionRequestedSpecV3UnversionedTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three archive entries.")
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit",
	}})
	ask := apitest.RequestApproval(t, rig.Handler, rig.Issue.Document)
	if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
		t.Fatalf("request must name Spec v3: %+v", ask)
	}
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
		t.Fatalf("v3 was only requested, while the sole approval must still be v2: %+v", reviews)
	}
	team := uuid.NewString()
	testserver.FrozenRefuseEarlyTake(t, rig, team, keys["work"], "open-v3-request", "the requested Spec v3 still needs approval even without a versioned task citation")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	testserver.FrozenConfirmImplementer(t, rig, team, keys["work"])
}

// The person approves a version that changes one requirement while tasks that use approved work
// run. No task is held because it cites the changed requirement: the running tasks keep their
// attempts and launches, a task pinned to the earlier approved version and a task that cites the
// requirement unpinned can still start, and the selected plan stays the same plan version.
func TestAnApprovedRequirementChangeHoldsNoTaskAndAsksNoPlanVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	spec := func(limit, prose string) string {
		return prose + ":::requirement{#limit}\n" + limit + "\n:::\n\n:::requirement{#order}\nReturn the entries newest first.\n:::\n"
	}
	upload := func(text string, version int) {
		t.Helper()
		written := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "spec.md", text)
		if written.Artifact.ID != rig.Issue.Document || written.Version.Number != version {
			t.Fatalf("spec upload = %s v%d, want %s v%d", written.Artifact.ID, written.Version.Number, rig.Issue.Document, version)
		}
		testserver.AwaitSettled(t, rig.Database, rig.Issue.Document)
	}
	upload(spec("Return two archive entries.", ""), 2)
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	local := "dispatch://" + rig.Issue.Key + "/spec#b-"
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
		{id: "needs", serves: local + "limit"},
		{id: "other", serves: local + "order"},
		{id: "later", serves: local + "limit@v2"},
		{id: "fresh", serves: local + "limit"},
	})
	team := uuid.NewString()
	// running holds each started attempt and the worker session confirmTaskApprovalFixture binds to it.
	running := map[string]string{}
	start := func(id string) {
		t.Helper()
		running[confirmTaskApprovalFixture(t, rig, id, keys[id], team)] = "session-exact-spec-" + id
	}
	start("needs")
	start("other")
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := read()
	if before.Plan == nil || before.Plan.Version == nil {
		t.Fatalf("the workflow selects no plan version: %+v", before.Plan)
	}
	requireRunning := func(when string) {
		t.Helper()
		now := read()
		if now.Plan == nil || now.Plan.ID != before.Plan.ID || now.Plan.Version == nil || *now.Plan.Version != *before.Plan.Version {
			t.Fatalf("%s the selected plan is %+v, want plan %s at version %d still", when, now.Plan, before.Plan.ID, *before.Plan.Version)
		}
		seen := 0
		for _, attempt := range now.Attempts {
			session, started := running[attempt.ID]
			if !started {
				continue
			}
			seen++
			launch := attempt.LatestLaunch()
			if !attempt.Current || len(attempt.Launches) != 1 || launch == nil || launch.Retired || launch.EndedAt != nil || launch.Session != session {
				t.Fatalf("%s attempt %s of %s is current=%t with launches %+v, want it current with its one launch bound to %s",
					when, attempt.ID, attempt.Task, attempt.Current, attempt.Launches, session)
			}
		}
		if seen != len(running) {
			t.Fatalf("%s the workflow shows %d of the %d running attempts: %+v", when, seen, len(running), now.Attempts)
		}
	}

	upload(spec("Return two archive entries.", "Draft the order of the archive pages.\n\n"), 3)
	requireRunning("after a draft of the spec")
	upload(spec("Return three archive entries.", ""), 4)
	if approval := apitest.ReadApproval(t, rig.Handler, rig.Issue.Document).Approval; approval == nil || approval.State != "stale" ||
		approval.Version == nil || *approval.Version != 2 || approval.LatestVersion != 4 {
		t.Fatalf("approval while v4 changes the requirement = %+v, want v2 approved beneath v4", approval)
	}
	requireRunning("while the changed requirement waits for approval")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 4)
	if approval := apitest.ReadApproval(t, rig.Handler, rig.Issue.Document).Approval; approval == nil || approval.State != "approved" ||
		approval.Version == nil || *approval.Version != 4 {
		t.Fatalf("approval after the person approves v4 = %+v, want approved v4", approval)
	}
	requireRunning("after the person approves the changed requirement")
	start("later")
	start("fresh")
	requireRunning("after the pinned and the unpinned task start")
}

type taskApprovalFixture struct {
	id, serves string
}

func selectTaskApprovalPlan(t *testing.T, rig testserver.TaskWorkflowRig, fixtures []taskApprovalFixture) map[string]string {
	t.Helper()
	var markdown strings.Builder
	tasks := make([]map[string]any, 0, len(fixtures))
	for _, fixture := range fixtures {
		fmt.Fprintf(&markdown, ":::plan_task{#%s role=\"implementer\" serves=%q}\nImplement %s.\n:::\n\n", fixture.id, fixture.serves, fixture.id)
		tasks = append(tasks, map[string]any{"id": fixture.id, "role": "implementer"})
	}
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", markdown.String())
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the version of the authored plan",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1, "tasks": tasks,
		}), http.StatusOK))
	if selected.ArtifactID == nil || *selected.ArtifactID != plan.ID || selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != len(fixtures) {
		t.Fatalf("selected plan does not identify its authored document version and tasks: %+v", selected)
	}
	stored := testserver.VersionMarkdown(t, rig.Handler, plan.ID, 1)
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

func takeTaskApprovalFixture(t *testing.T, rig testserver.TaskWorkflowRig, id, taskKey, team string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take", rig.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, id)))
}

func confirmTaskApprovalFixture(t *testing.T, rig testserver.TaskWorkflowRig, id, taskKey, team string) string {
	t.Helper()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the approved task "+id,
		takeTaskApprovalFixture(t, rig, id, taskKey, team), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("task %s take = %+v, want a grant to team %s", id, grant, team)
	}
	worker := rig.Worker(t, "session-exact-spec-"+id)
	rig.Confirm(t, grant.Attempt, team, worker)
	return grant.Attempt
}
