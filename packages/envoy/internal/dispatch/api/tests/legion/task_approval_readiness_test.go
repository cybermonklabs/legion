//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskApprovalChangesInvalidateReadiness(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	apitest.WantStatus(t, "publish the source's spec gate", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
	}), http.StatusOK)
	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	planner := rig.Revision(t, "planning")
	team := uuid.NewString()
	take := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
	restoreApproval := func() {
		t.Helper()
		apitest.ReviewDocument(t, rig.Handler, rig.Issue.Document, "alice", "changes_requested", "Recheck the source scope.")
		apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
		if got := rig.Revision(t, "planning"); got != planner {
			t.Fatalf("the approval moved the unrelated planner's revision from %d to %d", planner, got)
		}
	}
	restoreApproval()
	apitest.WantStatus(t, "an old take stays stale after restoring approval", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, take), http.StatusConflict)
	grant := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-approval-fence")
	binding := uuid.NewString()
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, grant)}
	restoreApproval()
	path := "/runs/" + grant + "/launches/1"
	apitest.WantStatus(t, "an old confirmation stays stale after restoring approval", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.LaunchRevision(t, grant)
	apitest.WantStatus(t, "the current readiness confirms the original team's grant", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusOK)
}

// A design-gate write that changes the documents the issue's task approval rests on moves the readiness of the
// tasks that produce work and of the generated merger, retro and production checks of those that merge separately
// (TaskDesignReadinessChanged), so a take or launch confirm sent at the old readiness is refused as stale. The
// daemon reads an issue again only on an event of that issue (its intake hands each event to the issue worker), so
// the write appends, and publishes, one task change of the issue for each slot it moved, and a PATCH answers the
// last_seq of the last of them. A write that moves no readiness appends none (design_gate_changes_test.go). Both
// writers of the gates are covered: the daemon's PUT /api/v1/issues/{key}/design-gates and a PATCH /issues/{key}
// of the gates alone.
func TestADesignGateWriteThatMovesTaskReadinessAppendsATaskChange(t *testing.T) {
	t.Parallel()
	gate := func(document string) []map[string]any {
		return []map[string]any{{"step": model.GatedStepSpec, "artifact_id": document, "holds": true}}
	}
	for _, route := range []struct {
		name      string
		write     func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder
		answersAt bool // the answer is the issue, whose last_seq names the write's last event
	}{
		{"the daemon's v1 PUT", func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder {
			route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodPut, Pattern: "/api/v1/issues/" + rig.Issue.Key + "/design-gates"}})
			return rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"gates": gate(document)}}, ""))
		}, false},
		{"a PATCH of the gates alone", func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"design_gates": gate(document)})
		}, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			// The work merges separately and the plan configures a production check, so the work's generated merger,
			// retro and production checks hold slots of their own (Plan.generatedTasks).
			apitest.WantStatus(t, "select a plan whose work merges separately, with a production check", rig.Call(t, http.MethodPut,
				"/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
					"source": "default", "generation": 1, "production_check_role": "tester",
					"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
				}), http.StatusOK)
			apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "work-scope.md", "# Scope\n\nThe cited work.\n").Artifact.ID
			revisions := func() map[string]int64 {
				t.Helper()
				rows, err := rig.Database.Pool.Query(t.Context(), `select task_id, readiness_revision from workflow_task_slots where issue_key = $1`, rig.Issue.Key)
				if err != nil {
					t.Fatalf("read the readiness of %s's slots: %v", rig.Issue.Key, err)
				}
				defer rows.Close()
				held := map[string]int64{}
				for rows.Next() {
					var id string
					var revision int64
					if err := rows.Scan(&id, &revision); err != nil {
						t.Fatal(err)
					}
					held[id] = revision
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return held
			}
			lastSeq := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select coalesce(max(seq), 0) from events where issue_key = $1`, rig.Issue.Key)
			}
			type taskChange struct {
				id, seq int64
				task    string
			}
			changesAfter := func(seq int64) []taskChange {
				t.Helper()
				rows, err := rig.Database.Pool.Query(t.Context(), `select id, seq, coalesce(payload->>'task', '') from events
					where issue_key = $1 and type = $2 and seq > $3 order by seq`, rig.Issue.Key, report.TaskChangedEvent, seq)
				if err != nil {
					t.Fatalf("read the task changes of %s: %v", rig.Issue.Key, err)
				}
				defer rows.Close()
				var changes []taskChange
				for rows.Next() {
					var change taskChange
					if err := rows.Scan(&change.id, &change.seq, &change.task); err != nil {
						t.Fatal(err)
					}
					changes = append(changes, change)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return changes
			}
			published, unsubscribe := api.ServerDepsForTest(rig.Served).Events.Subscribe()
			defer unsubscribe()

			held, before := revisions(), lastSeq()
			response := apitest.WantStatus(t, "name a separate document governing the issue's work", route.write(t, rig, source), http.StatusOK)
			var moved []string
			for id, revision := range revisions() {
				if revision != held[id] {
					moved = append(moved, id)
				}
			}
			slices.Sort(moved)
			for _, want := range []string{"work", "generated/merger/", "generated/retro/", "generated/production/"} {
				if !slices.ContainsFunc(moved, func(id string) bool { return id == want || strings.HasSuffix(want, "/") && strings.HasPrefix(id, want) }) {
					t.Fatalf("premise: the gate write moved the readiness of the slots %v, want the work task and its generated merger, retro "+
						"and production checks: naming a document other than the configured primary one changes the task approval scope "+
						"(taskApprovalGateScopeChanged), and the work's readiness reaches the checks of its merge (TaskReadinessChanged)", moved)
				}
			}
			changes := changesAfter(before)
			tasks := make([]string, 0, len(changes))
			for _, change := range changes {
				tasks = append(tasks, change.task)
			}
			if got := slices.Sorted(slices.Values(tasks)); !slices.Equal(got, moved) {
				t.Fatalf("the gate write moved the readiness of the slots %v and appended task changes of %v to %s, want one for each "+
					"moved slot: a take or launch confirm sent at the old readiness is refused as stale, and without an event of the "+
					"issue the daemon does not read it again", moved, got, rig.Issue.Key)
			}
			if route.answersAt {
				answered := apitest.DecodeBody[struct {
					LastSeq int64 `json:"last_seq"`
				}](t, response)
				if last := changes[len(changes)-1].seq; answered.LastSeq != last {
					t.Errorf("the gate write answered last_seq %d, want %d, the seq of its last task change", answered.LastSeq, last)
				}
			}
			unseen := map[int64]bool{}
			for _, change := range changes {
				unseen[change.id] = true
			}
			for len(unseen) > 0 {
				event := testwait.Receive(t, "the gate write's task changes on the bus", published)
				if event.Type == "" {
					t.Fatalf("the bus closed its subscription before it carried the task changes %v", unseen)
				}
				delete(unseen, event.ID)
			}

			held, before = revisions(), lastSeq()
			apitest.WantStatus(t, "name the same document again", route.write(t, rig, source), http.StatusOK)
			if after, appended := revisions(), changesAfter(before); !maps.Equal(after, held) || len(appended) != 0 || lastSeq() != before {
				t.Fatalf("the same gate written again left the slots' readiness at %v (want %v), appended %d task changes and moved the "+
					"issue's last seq from %d to %d, want none: a write that moves no readiness appends no event", after, held,
					len(appended), before, lastSeq())
			}
		})
	}
}

// With approval on, the planner of a new issue takes and starts its plan task while the spec is
// not approved, and the implementation task the plan names starts only after the approval. With
// approval off, the implementation task starts as soon as the plan names it.
func TestThePlannerRunsBeforeApprovalAndImplementationWaitsOnlyWhereApprovalIsOn(t *testing.T) {
	for _, approvalOn := range []bool{true, false} {
		name := "approval off"
		if approvalOn {
			name = "approval on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			if approvalOn {
				apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
				apitest.WantStatus(t, "hold implementation on the spec's approval", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
					"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
				}), http.StatusOK)
			}
			read := func() legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			team := testserver.ActivateTaskTeam(t, rig)
			custody := read().PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("the planner holds no plan attempt for team %s before any approval: %+v", team, custody)
			}
			architect := rig.Worker(t, "session-architect")
			apitest.WantStatus(t, "the planner starts before any approval", rig.Call(t, http.MethodPut, "/runs/"+custody.Attempt+"/launches/1"+apitest.DurableReportBind,
				rig.Daemon, map[string]any{"team_run": team, "session": architect.Token, "binding_id": uuid.NewString(), "readiness_revision": custody.ReadinessRevision}), http.StatusOK)
			if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 0 {
				t.Fatalf("the spec holds reviews %+v, want none while the planner runs", reviews)
			}
			apitest.WantStatus(t, "the planner's plan names the implementation task", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1, "plan_attempt": custody.Attempt, "architect_session": architect.Token,
				"tasks": []map[string]any{{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work")},
			}), http.StatusOK)
			take := func() *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work")))
			}
			if !approvalOn {
				apitest.WantStatus(t, "with approval off the implementation task starts right after the plan", take(), http.StatusOK)
				return
			}
			apitest.WantStatus(t, "with approval on the implementation task waits for the approval", take(), http.StatusConflict)
			if attempts := read().Attempts; len(attempts) != 1 {
				t.Fatalf("the refused take left attempts %+v, want the planner's alone", attempts)
			}
			apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
			apitest.WantStatus(t, "the implementation task starts after the approval", take(), http.StatusOK)
		})
	}
}
