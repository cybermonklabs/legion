//go:build testhooks

package legion_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestFirstBacklogDistinguishesAnUnstartedProposalFromGrantedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		granted  bool
		retriage bool
		labelled bool
	}{
		{name: "first labelled placement", labelled: true},
		{name: "later label does not turn a placement into a stop"},
		{name: "a grant with no bound launch", granted: true, labelled: true},
		{name: "a grant after a return to Triage", granted: true, retriage: true, labelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx, issue, pool := t.Context(), rig.Issue.Key, rig.Database.Pool
			person := testserver.TourPerson("alice")
			patch := func(what string, body map[string]any) {
				t.Helper()
				apitest.WantStatus(t, what, rig.Call(t, http.MethodPatch, "", person, body), http.StatusOK)
			}
			if tc.labelled {
				patch("label the filed proposal", map[string]any{"labels_add": []string{"legion"}})
			} else {
				patch("put the unlabelled proposal in Todo", map[string]any{"status": "todo"})
			}
			if tc.retriage {
				patch("park the proposal before the grant", map[string]any{"status": "backlog"})
				patch("return the proposal to Triage", map[string]any{"status": "triage"})
			}
			var team, attempt string
			if tc.granted {
				team = uuid.NewString()
				rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
				attempt = rig.Take(t, "work", team)
			}
			apitest.WantStatus(t, "move from filing to Backlog",
				rig.Call(t, http.MethodPatch, "", person, map[string]any{"status": "backlog"}), http.StatusOK)
			backlog := int64(apitest.LastIssueSeq(t, rig.Database, issue))
			apitest.WantStatus(t, "move from Backlog to Icebox",
				rig.Call(t, http.MethodPatch, "", person, map[string]any{"status": "icebox"}), http.StatusOK)
			if !tc.labelled {
				patch("label the parked proposal after its placement", map[string]any{"labels_add": []string{"legion"}})
			}
			state, err := workflowstore.ReadTaskLifecycle(ctx, pool, issue, false, func(key string) bool { return key == issue })
			if err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if tc.granted {
				want = backlog
			}
			if state.HoldSeq != want || (state.Holding != nil) != tc.granted {
				t.Fatalf("the stop held at %d (%+v), want %d", state.HoldSeq, state.Holding, want)
			}
			var launchStop int64
			if err := pool.QueryRow(ctx, `select coalesce(max(seq), 0) from workflow_task_issue_lifecycle
				where issue_key = $1 and stops_work`, issue).Scan(&launchStop); err != nil || launchStop != want {
				t.Fatalf("the latest stop that fences a launch is %d (%v), want %d", launchStop, err, want)
			}
			if tc.granted {
				patch("the person authorizes Todo after the stop", map[string]any{"status": "todo"})
				worker := rig.Worker(t, "session-0123456789abcdef")
				apitest.WantStatus(t, "the pre-stop grant cannot bind its first launch after Todo",
					rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
						"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt),
					}), http.StatusConflict)
			}
		})
	}
}

func TestOnlyThePersonsTodoClearsTheStoppedRootForANewLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		child bool
	}{
		{name: "a stopped root requires its person"},
		{name: "the controller can still resume a child", child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx, issue := t.Context(), rig.Issue.Key
			apitest.SetIssueStatus(t, rig.Handler, issue, "todo")
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			attempt := rig.Take(t, "work", uuid.NewString())
			target := core.RunReportTarget{Issue: issue, Run: attempt}
			tx, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			write := func(status string, actor model.Actor, payload map[string]any) (int64, int64) {
				t.Helper()
				payload["status"] = status
				if tc.child {
					payload["parent"] = core.LegionProjectOf(issue) + "-998"
				}
				var seq, id int64
				if err := tx.QueryRow(ctx, `with bump as (update issues set last_seq = last_seq + 1, status = $2 where key = $1 returning last_seq)
					insert into events (issue_key, seq, type, actor, payload, notify)
					select $1, last_seq, 'issue.updated', $3, $4, false from bump returning seq, id`, issue, status, actor, payload).Scan(&seq, &id); err != nil {
					t.Fatal(err)
				}
				return seq, id
			}
			person := model.Actor{Kind: "user", ID: "person"}
			controller := model.Actor{Kind: "session", ID: "controller", Proven: true}
			stop, _ := write("backlog", person, map[string]any{"changed": []string{"status"}})
			if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, 1, issue); !errors.Is(err, core.ErrReportStale) {
				t.Fatalf("the Backlog stop must hold a new launch: %v", err)
			}
			write("todo", controller, map[string]any{"changed": []string{"status"}, "status_role": "controller"})
			if tc.child {
				if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, 1, issue); err != nil {
					t.Fatalf("the controller's actual Todo of a child must allow a new launch: %v", err)
				}
				return
			}
			if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, 1, issue); !errors.Is(err, core.ErrReportStale) {
				t.Fatalf("the controller's Todo on a stopped root must hold a new launch: %v", err)
			}
			write("backlog", person, map[string]any{"changed": []string{"status"}})
			latestStop, _ := write("backlog", person, map[string]any{"status_rights": true})
			write("todo", controller, map[string]any{"changed": []string{"status"}, "status_role": "controller"})
			write("todo", person, map[string]any{"todo_after_stop": stop})
			if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, 1, issue); !errors.Is(err, core.ErrReportStale) {
				t.Fatalf("a person's proof of the older stop %d must leave the later stop %d held: %v", stop, latestStop, err)
			}
			resume, resumeID := write("todo", person, map[string]any{"todo_after_stop": latestStop})
			if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, 1, issue); err != nil {
				t.Fatalf("the person's matching confirmation %d of stop %d must allow a new launch: %v", resume, latestStop, err)
			}
			var cutoff *int64
			if err := tx.QueryRow(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
				values ($1,$2,1,$2::uuid::text,'task',0,1,'test',gen_random_uuid()) returning team_lifecycle_event_id`, issue, attempt).Scan(&cutoff); err != nil {
				t.Fatal(err)
			}
			if cutoff == nil || *cutoff != resumeID {
				t.Fatalf("binding cutoff %v must name the person's matching Todo event id %d at sequence %d", cutoff, resumeID, resume)
			}
		})
	}
}

func TestATodoWhileUnlabelledCannotConsumeTheStopOfARoot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
	patch := func(body map[string]any) int {
		t.Helper()
		apitest.WantStatus(t, "change the root as the person",
			rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), body), http.StatusOK)
		return apitest.LastIssueSeq(t, rig.Database, issue)
	}
	lifecycle := func() (int, bool) {
		t.Helper()
		var seq int
		var stops bool
		if err := pool.QueryRow(ctx, `select seq, stops_work from workflow_task_issue_lifecycle
			where issue_key = $1 order by seq desc limit 1`, issue).Scan(&seq, &stops); err != nil {
			t.Fatal(err)
		}
		return seq, stops
	}
	patch(map[string]any{"status": "todo", "labels": []string{"legion"}})
	stop := patch(map[string]any{"status": "todo", "labels": []string{"inventory"}})
	patch(map[string]any{"status": "backlog"})
	unlabelledTodo := patch(map[string]any{"status": "todo"})
	if seq, held := lifecycle(); seq != stop || !held {
		t.Fatalf("the person's unlabelled Todo at %d left lifecycle (%d, stop %t), want the label stop at %d", unlabelledTodo, seq, held, stop)
	}
	restored := patch(map[string]any{"status": "todo", "labels": []string{"legion"}})
	if seq, held := lifecycle(); seq != stop || !held {
		t.Fatalf("restoring the label at %d without moving Todo left lifecycle (%d, stop %t), want the label stop at %d", restored, seq, held, stop)
	}
	confirmed := patch(map[string]any{"status": "todo"})
	var provedStop int
	err := pool.QueryRow(ctx, `select coalesce((payload->>'todo_after_stop')::integer, 0) from events
		where issue_key = $1 and seq = $2 and actor->>'kind' = 'user' and actor->>'id' = 'alice'`, issue, confirmed).Scan(&provedStop)
	seq, held := lifecycle()
	if err != nil || provedStop != stop || seq != confirmed || held {
		t.Fatalf("the confirmed Todo at %d names stop %d and leaves lifecycle (%d, stop %t; %v), want a resume of stop %d",
			confirmed, provedStop, seq, held, err, stop)
	}
}

func TestAReparentedRootStillNeedsItsPersonsTodo(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"same-project parent", "foreign-project parent", "relabel in the Backlog write"} {
		t.Run(name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
			project := rig.ProjectOf(t, rig.Issue)
			controller := testserver.NewBrokerCaller(t)
			token := apitest.LiveNamedToken(controller.Jkt)
			token.Projects = []string{project}
			const credential = "the-stopped-roots-controller"
			rig.BrokerSays(credential, token)
			apitest.WantStatus(t, "publish the project's controller", rig.Serve(rig.Daemon.Broker.Presenting(t,
				http.MethodPut, apitest.ControllerAPIPath(project), rig.Daemon.Token,
				map[string]any{"session": token.Session, "revision": 1})), http.StatusOK)
			person := testserver.TourPerson("alice")
			patch := func(caller testserver.TourCaller, body map[string]any) int {
				t.Helper()
				apitest.WantStatus(t, "change the root", rig.Call(t, http.MethodPatch, "", caller, body), http.StatusOK)
				return apitest.LastIssueSeq(t, rig.Database, issue)
			}
			checkLifecycle := func(wantSeq int, wantStop bool) {
				t.Helper()
				var seq int
				var stops bool
				err := pool.QueryRow(ctx, `select seq, stops_work from workflow_task_issue_lifecycle
					where issue_key = $1 order by seq desc limit 1`, issue).Scan(&seq, &stops)
				if err != nil || seq != wantSeq || stops != wantStop {
					t.Errorf("latest lifecycle event = (%d, stop %t, %v), want (%d, stop %t)", seq, stops, err, wantSeq, wantStop)
				}
			}

			patch(person, map[string]any{"status": "todo", "labels": []string{"legion"}})
			apitest.SeedLegionObservation(t, rig.Database, project, issue, legion.FieldTree, fmt.Sprintf("%q", issue), time.Now())
			var parent string
			if name != "relabel in the Backlog write" {
				parentProject := project
				if name == "foreign-project parent" {
					parentProject = rig.Project(t)
				}
				parent = rig.IssueIn(t, parentProject).Key
				if name == "same-project parent" {
					patch(person, map[string]any{"parent": parent})
				}
			}
			backlog := map[string]any{"status": "backlog"}
			if name == "relabel in the Backlog write" {
				removed := patch(person, map[string]any{"labels": []string{"inventory"}})
				checkLifecycle(removed, true)
				backlog["labels"] = []string{"legion"}
			}
			stop := patch(person, backlog)
			if name == "foreign-project parent" {
				patch(person, map[string]any{"parent": parent})
			}
			checkLifecycle(stop, true)
			if name == "relabel in the Backlog write" {
				icebox := patch(person, map[string]any{"status": "icebox"})
				if icebox <= stop {
					t.Fatalf("the person's Icebox did not commit after stop %d: sequence %d", stop, icebox)
				}
				checkLifecycle(stop, true)
			}
			controllerSeq := patch(testserver.TourCaller{Broker: controller, Token: credential}, map[string]any{"status": "todo"})
			if controllerSeq <= stop {
				t.Fatalf("the controller's board Todo did not commit after stop %d: sequence %d", stop, controllerSeq)
			}
			checkLifecycle(stop, true)

			resume := patch(person, map[string]any{"status": "todo"})
			if resume <= controllerSeq {
				t.Fatalf("the person's same-status Todo did not record a new event after controller Todo %d", controllerSeq)
			}
			var provedStop int
			err := pool.QueryRow(ctx, `select coalesce((payload->>'todo_after_stop')::integer, 0) from events
				where issue_key = $1 and seq = $2 and actor->>'kind' = 'user' and actor->>'id' = 'alice'`, issue, resume).Scan(&provedStop)
			if err != nil || provedStop != stop {
				t.Fatalf("the person's Todo %d proves stop %d (%v), want stop %d", resume, provedStop, err, stop)
			}
			checkLifecycle(resume, false)
			if name == "relabel in the Backlog write" {
				state, err := workflowstore.ReadTaskLifecycle(ctx, pool, issue, false, func(key string) bool { return key == issue })
				if err != nil {
					t.Fatalf("read the root's lifecycle after confirmation: %v", err)
				}
				if state.Holding != nil || state.HoldSeq != 0 || state.Resumed == nil ||
					state.Resumed.Seq != int64(resume) || state.Resumed.StopProof != int64(stop) || state.Resumed.ClearsSeq != int64(stop) {
					t.Errorf("recovery holds %+v at %d and resumed %+v, want Todo %d to clear stop %d",
						state.Holding, state.HoldSeq, state.Resumed, resume, stop)
				}
			}
		})
	}
}
