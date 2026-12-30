//go:build testhooks

package asks_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func defaultTaskSlot(t *testing.T, rig testserver.TaskWorkflowRig, task string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range testserver.ReadDependencyWorkflow(t, rig).Tasks {
		if slot.ID == task && !slot.Cancelled {
			return slot
		}
	}
	t.Fatalf("%s has no selected slot for %s", rig.Issue.Key, task)
	return workflowstore.TaskSlot{}
}

func TestPlanDependencySelectsOriginalDocumentlessTask(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	source.SetPlan(t, apitest.GraphTask("work"))
	ref := "dispatch://" + source.Issue.Key + "/tasks/default/work"
	local := "dispatch://" + waiter.Issue.Key + "/tasks/default/work"
	waiter.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("wait", ref), apitest.GraphTask("wait-local", local))
	selected := testserver.ReadDependencyWorkflow(t, waiter)
	if selected.Plan == nil || len(selected.Plan.Tasks) != 3 || len(selected.Plan.Tasks[1].QualifiedNeeds) != 1 {
		t.Fatalf("expected one canonical need for %s, got %+v", ref, selected.Plan)
	}
	if need := selected.Plan.Tasks[1].QualifiedNeeds[0]; need.Reference != ref || need.Issue != source.Issue.Key || need.TaskKey != "default/work" {
		t.Fatalf("canonical need = %+v, want %s and its original default/work key", need, ref)
	}
	reportWork := func(rig testserver.TaskWorkflowRig) string {
		t.Helper()
		team := uuid.NewString()
		attempt := rig.Take(t, "work", team)
		worker := rig.Worker(t, "session-default-"+strings.ToLower(rig.Issue.Key))
		binding := rig.Confirm(t, attempt, team, worker)
		apitest.WantStatus(t, "report work in "+rig.Issue.Key, rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
		return attempt
	}
	reportWork(waiter)
	if slot := defaultTaskSlot(t, waiter, "wait-local"); !slot.Ready {
		t.Fatalf("the qualified local need did not use the original local result: %+v", slot)
	}
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("a same-slug local result satisfied the foreign need: %+v", slot)
	}
	original := reportWork(source)
	slot := defaultTaskSlot(t, waiter, "wait")
	if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != source.Issue.Key ||
		slot.DependencyInputs[0].TaskKey != "default/work" || slot.DependencyInputs[0].Attempt != original {
		t.Fatalf("wait slot = %+v, want current original attempt %s from %s/default/work", slot, original, source.Issue.Key)
	}
}

func TestPlanDependencyRefusesUnavailableDocumentlessTasks(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	documented := testserver.NewDependencyPlanIssue(t, tour, "work")
	source.SetPlan(t, apitest.GraphTask("work"))
	waiter.SetPlan(t, apitest.GraphTask("work"))
	initial := testserver.ReadDependencyWorkflow(t, waiter).Plan
	if initial == nil || len(initial.Tasks) != 1 {
		t.Fatalf("expected the waiter's original selection, got %+v", initial)
	}
	refuse := func(ref string) {
		t.Helper()
		response := waiter.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), waiter.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{apitest.GraphTask("work"), apitest.GraphTask("wait", ref)},
		})
		apitest.AssertPlanDependencyRefusal(t, response, ref)
		if current := testserver.ReadDependencyWorkflow(t, waiter).Plan; current == nil || current.ID != initial.ID {
			t.Fatalf("refused need %s changed the selected plan: %+v", ref, current)
		}
	}
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/missing")
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/work/extra")
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/%77ork")
	refuse("dispatch://" + documented.Issue.Key + "/tasks/default/work")
	ctx := t.Context()
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	project := core.LegionProjectOfForTest(source.Issue.Key)
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/work")
}

func TestPlanDependencyKeepsRemovedDocumentlessWait(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	source.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("independent"))
	ref := "dispatch://" + source.Issue.Key + "/tasks/default/work"
	waiter.SetPlan(t, apitest.GraphTask("wait", ref))
	reverse := "dispatch://" + waiter.Issue.Key + "/tasks/default/wait"
	write := func(rig testserver.TaskWorkflowRig, tasks ...map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks,
		})
	}
	apitest.AssertPlanDependencyRefusal(t, write(source, apitest.GraphTask("work", reverse), apitest.GraphTask("independent")), "cycle")
	apitest.WantStatus(t, "remove the original default task", write(source, apitest.GraphTask("independent")), http.StatusOK)
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready {
		t.Fatalf("removing the default task released the waiter: %+v", slot)
	}
	plan := testserver.ReadDependencyWorkflow(t, waiter).Plan
	if plan == nil || len(plan.Tasks) != 1 || len(plan.Tasks[0].QualifiedNeeds) != 1 || plan.Tasks[0].QualifiedNeeds[0].Reference != ref {
		t.Fatalf("the removal lost the original qualified need: %+v", plan)
	}
	newWaiter := testserver.DefaultDependencyIssue(t, tour)
	apitest.AssertPlanDependencyRefusal(t, write(newWaiter, apitest.GraphTask("wait", ref)), ref)
	var notices int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
		  and e.payload->>'body' like '%' || $3 || '%'
	`, waiter.Issue.Key, "role:"+api.LegionRoleTokenOfForTest(waiter.Issue.Key, "architect"), ref).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("durable notices for the removed default task = %d, err=%v, want 1", notices, err)
	}
}

type planningBlocker struct {
	tour    *testserver.RouteTour
	blocker testserver.TaskWorkflowRig
	waiter  testserver.TaskWorkflowRig
}

func openPlanningBlocker(t *testing.T, planned bool, more ...map[string]any) planningBlocker {
	t.Helper()
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	c := planningBlocker{tour: tour, blocker: testserver.DefaultDependencyIssue(t, tour), waiter: testserver.DefaultDependencyIssue(t, tour)}
	if planned {
		c.blocker.SetPlan(t, apitest.GraphTask("work"))
	}
	plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, c.blocker.Issue.Key)
	if err != nil || (plan != nil) != planned {
		t.Fatalf("premise: the plan of %s is %+v (err %v); want a plan %t", c.blocker.Issue.Key, plan, err, planned)
	}
	tasks := append([]map[string]any{{"id": "planner", "role": "planner", "needs": []string{}, "merges": false}, apitest.GraphTask("work")}, more...)
	c.waiter.SetPlan(t, tasks...)
	apitest.WantStatus(t, "link the waiter to its blocker", c.waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"blocked_by": []string{c.blocker.Issue.Key}}), http.StatusOK)
	for _, task := range tasks {
		if slot := defaultTaskSlot(t, c.waiter, task["id"].(string)); slot.Ready {
			t.Fatalf("%s/%s is ready while its blocker %s is open: %+v", c.waiter.Issue.Key, task["id"], c.blocker.Issue.Key, slot)
		}
	}
	return c
}

func (c planningBlocker) closeAs(t *testing.T, caller testserver.TourCaller) {
	t.Helper()
	apitest.WantStatus(t, "close the blocker done", c.blocker.Call(t, http.MethodPatch, "", caller, map[string]string{"status": "done"}), http.StatusOK)
}

func (c planningBlocker) recordedClose(t *testing.T) (model.Actor, string, bool) {
	t.Helper()
	var actor model.Actor
	var disposition string
	var byPerson bool
	if err := c.tour.Database.Pool.QueryRow(t.Context(), `
		select actor, coalesce(payload #>> '{close,disposition}', ''), coalesce((payload->>'closed_by_person')::boolean, false) from events
		where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, c.blocker.Issue.Key).Scan(&actor, &disposition, &byPerson); err != nil {
		t.Fatal(err)
	}
	t.Logf("the close of %s recorded the actor %+v with the act %+v, disposition %q and closed_by_person %t", c.blocker.Issue.Key, actor, actor.Act, disposition, byPerson)
	return actor, disposition, byPerson
}

func closedPlanningBlocker(t *testing.T, planned bool, more ...map[string]any) planningBlocker {
	t.Helper()
	c := openPlanningBlocker(t, planned, more...)
	c.closeAs(t, testserver.TourPerson("alice"))
	if actor, disposition, _ := c.recordedClose(t); actor.Kind != "user" || actor.Act != nil || disposition != model.IssueCloseOrdinary {
		t.Fatalf("premise: the close of %s recorded actor %+v and disposition %q; want a person's own ordinary close", c.blocker.Issue.Key, actor, disposition)
	}
	return c
}

func (c planningBlocker) rewriteClose(t *testing.T, change string, args ...any) {
	t.Helper()
	if _, err := c.tour.Database.Pool.Exec(t.Context(), `update events set `+change+`
		where id = (select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1)`,
		append([]any{c.blocker.Issue.Key}, args...)...); err != nil {
		t.Fatal(err)
	}
}

func (c planningBlocker) admissionUnmet(t *testing.T) []string {
	t.Helper()
	var unmet []string
	if err := c.tour.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), c.waiter.Issue.Key).Scan(&unmet); err != nil {
		t.Fatal(err)
	}
	t.Logf("admission's unmet blockers of %s: %v", c.waiter.Issue.Key, unmet)
	return unmet
}

func (c planningBlocker) wantWaiting(t *testing.T, why string) {
	t.Helper()
	for _, task := range []string{"planner", "work"} {
		if slot := defaultTaskSlot(t, c.waiter, task); slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("%s/%s = %+v once %s %s; want it waiting", c.waiter.Issue.Key, task, slot, c.blocker.Issue.Key, why)
		}
	}
}

func TestAPlanningTaskTakesAPersonsOwnCloseOfAPlanlessBlocker(t *testing.T) {
	c := closedPlanningBlocker(t, false)
	for _, rule := range []struct {
		name    string
		planned bool
		unmet   []string
	}{
		{name: "the done-only rule", unmet: nil},
		{name: "the planned delivery rule", planned: true, unmet: []string{c.blocker.Issue.Key}},
	} {
		if rule.planned {
			apitest.EnablePlannedBlockerDelivery(t, c.tour.Database)
		}
		if unmet := c.admissionUnmet(t); !slices.Equal(unmet, rule.unmet) {
			t.Fatalf("under %s admission holds %s on %v once a person closed its planless blocker done; want %v", rule.name, c.waiter.Issue.Key, unmet, rule.unmet)
		}
		if slot := defaultTaskSlot(t, c.waiter, "planner"); !slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("under %s %s/planner = %+v once a person closed %s, which has no plan, done; want it ready with no input",
				rule.name, c.waiter.Issue.Key, slot, c.blocker.Issue.Key)
		}
		if slot := defaultTaskSlot(t, c.waiter, "work"); slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("under %s %s/work started to rely on an unverified close of %s: %+v", rule.name, c.waiter.Issue.Key, c.blocker.Issue.Key, slot)
		}
	}
}

func TestAPlanningTaskWaitsOnACancelledCloseOfAPlanlessBlocker(t *testing.T) {
	c := closedPlanningBlocker(t, false)
	c.rewriteClose(t, `payload = jsonb_set(payload, '{close,disposition}', to_jsonb($2::text))`, model.IssueCloseCancelled)
	c.admissionUnmet(t)
	c.wantWaiting(t, "was closed cancelled by a person")
}

func TestAPlanningTaskWaitsOnAnUnverifiedCloseOfPlannedWork(t *testing.T) {
	c := closedPlanningBlocker(t, true)
	c.admissionUnmet(t)
	c.wantWaiting(t, "closed its planned work done unverified")
}

func TestAPlanningTaskWaitsOnAnAgentsCloseOfAPlanlessBlocker(t *testing.T) {
	c := closedPlanningBlocker(t, false)
	agent := `{"kind":"session","id":"session-closer"}`
	c.rewriteClose(t, `actor = $2::text::jsonb, payload = jsonb_set(payload - 'closed_by_person', '{close,actor}', $2::text::jsonb)`, agent)
	c.admissionUnmet(t)
	c.wantWaiting(t, "was closed done by an agent's session")
}

func TestAPlanningTaskWaitsOnASessionsCloseThroughAPersonScopedToken(t *testing.T) {
	c := openPlanningBlocker(t, false)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	const token = "a-person-scoped-session-token"
	c.tour.BrokerSays(token, answer)
	c.closeAs(t, testserver.TourCaller{Token: token, Broker: caller})
	actor, disposition, byPerson := c.recordedClose(t)
	if !actor.Proven || actor.Act == nil || actor.Act.Session != answer.Session || !actor.Act.SessionProven ||
		!byPerson || disposition != model.IssueCloseOrdinary {
		t.Fatalf("premise: the close of %s recorded actor %+v, act %+v, closed_by_person %t and disposition %q; want the ordinary close "+
			"of the session %s its person-scoped token proved, which Dispatch marks closed by a person",
			c.blocker.Issue.Key, actor, actor.Act, byPerson, disposition, answer.Session)
	}
	c.admissionUnmet(t)
	c.wantWaiting(t, "was closed done by the session "+answer.Session+" through a person-scoped token")
	apitest.EnablePlannedBlockerDelivery(t, c.tour.Database)
	c.admissionUnmet(t)
	c.wantWaiting(t, "was closed done by the session "+answer.Session+" through a person-scoped token, under the planned delivery rule")
}

func TestAPlanningTaskWaitsOnAPersonsCloseThatCarriesAnAct(t *testing.T) {
	c := closedPlanningBlocker(t, false)
	acted, err := json.Marshal(model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{
		TokenID: uuid.NewString(), TokenName: "command runner", Scopes: []string{model.ScopePerson}, Run: uuid.NewString(),
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.rewriteClose(t, `actor = $2::text::jsonb, payload = jsonb_set(payload, '{close,actor}', $2::text::jsonb)`, string(acted))
	if actor, disposition, _ := c.recordedClose(t); actor.Kind != "user" || actor.Act == nil || actor.Act.TokenID == "" || actor.Act.Run == "" ||
		disposition != model.IssueCloseOrdinary {
		t.Fatalf("premise: the close of %s recorded actor %+v, act %+v and disposition %q; want alice's ordinary close by a command run through her personal token",
			c.blocker.Issue.Key, actor, actor.Act, disposition)
	}
	c.admissionUnmet(t)
	c.wantWaiting(t, "was closed done as alice by a command run through her personal token")
}

func TestATaskThatProducesWorkWaitsOnAPersonsOwnCloseOfAPlanlessBlocker(t *testing.T) {
	c := closedPlanningBlocker(t, false,
		map[string]any{"id": "implementer-planning", "role": "implementer", "type": "planning", "needs": []string{}, "merges": false},
		map[string]any{"id": "planner-implementation", "role": "planner", "type": "implementation", "needs": []string{}, "merges": false})
	c.admissionUnmet(t)
	if slot := defaultTaskSlot(t, c.waiter, "planner"); !slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("premise: %s/planner = %+v once a person closed %s, which has no plan, done; want it ready with no input", c.waiter.Issue.Key, slot, c.blocker.Issue.Key)
	}
	for _, task := range []string{"implementer-planning", "planner-implementation", "work"} {
		if slot := defaultTaskSlot(t, c.waiter, task); slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("%s/%s, which produces work, = %+v once a person closed %s, which has no plan, done; want it waiting",
				c.waiter.Issue.Key, task, slot, c.blocker.Issue.Key)
		}
	}
}

func TestAPlanningTaskKeepsADeliveredBlockersEvidenceBesideAPersonsOwnClose(t *testing.T) {
	c := openPlanningBlocker(t, false)
	delivered := planningBlocker{tour: c.tour, blocker: testserver.DefaultDependencyIssue(t, c.tour), waiter: c.waiter}
	apitest.WantStatus(t, "link the waiter to both blockers", c.waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"blocked_by": []string{c.blocker.Issue.Key, delivered.blocker.Issue.Key}}), http.StatusOK)
	c.closeAs(t, testserver.TourPerson("alice"))
	delivered.closeAs(t, testserver.TourPerson("alice"))
	delivered.rewriteClose(t, `payload = jsonb_set(jsonb_set(payload, '{close,disposition}', to_jsonb($2::text)), '{close,request_id}', to_jsonb($3::text))`,
		model.IssueCloseVerified, uuid.NewString())
	if actor, disposition, _ := c.recordedClose(t); actor.Kind != "user" || actor.Act != nil || disposition != model.IssueCloseOrdinary {
		t.Fatalf("premise: the close of %s recorded actor %+v and disposition %q; want a person's own ordinary close", c.blocker.Issue.Key, actor, disposition)
	}
	c.admissionUnmet(t)
	planner := defaultTaskSlot(t, c.waiter, "planner")
	if !planner.Ready || len(planner.DependencyInputs) != 1 || planner.DependencyInputs[0].Issue != delivered.blocker.Issue.Key ||
		planner.DependencyInputs[0].Evidence == "" {
		t.Fatalf("%s/planner = %+v once a person closed %s, which has no plan, and %s was closed verified; want it ready with the evidence of %s alone",
			c.waiter.Issue.Key, planner, c.blocker.Issue.Key, delivered.blocker.Issue.Key, delivered.blocker.Issue.Key)
	}
	if slot := defaultTaskSlot(t, c.waiter, "work"); slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("%s/work = %+v while %s has no delivery; want it waiting", c.waiter.Issue.Key, slot, c.blocker.Issue.Key)
	}
}

func TestAPlanningTaskTakesADeliveredBlockerAsItsInput(t *testing.T) {
	c := closedPlanningBlocker(t, false)
	c.rewriteClose(t, `payload = jsonb_set(jsonb_set(payload, '{close,disposition}', to_jsonb($2::text)), '{close,request_id}', to_jsonb($3::text))`,
		model.IssueCloseVerified, uuid.NewString())
	c.admissionUnmet(t)
	var evidence string
	for _, task := range []string{"planner", "work"} {
		slot := defaultTaskSlot(t, c.waiter, task)
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != c.blocker.Issue.Key || slot.DependencyInputs[0].Evidence == "" {
			t.Fatalf("%s/%s = %+v once %s was closed verified; want it ready with the evidence of that close", c.waiter.Issue.Key, task, slot, c.blocker.Issue.Key)
		}
		if evidence != "" && slot.DependencyInputs[0].Evidence != evidence {
			t.Fatalf("%s's tasks read different evidence of %s: %s and %s", c.waiter.Issue.Key, c.blocker.Issue.Key, evidence, slot.DependencyInputs[0].Evidence)
		}
		evidence = slot.DependencyInputs[0].Evidence
	}
}
