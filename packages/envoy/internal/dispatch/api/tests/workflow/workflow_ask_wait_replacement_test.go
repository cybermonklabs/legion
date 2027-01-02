//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAReplacementLaunchOfTheSameArchitectCanDeclareAnAskWait(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	architect := rig.Worker(t, "session-architect-across-reopen")
	attempt := rig.Take(t, "work", team)
	originalBinding := rig.Confirm(t, attempt, team, architect)
	people := testserver.PeopleReviewFixture{
		Tour: rig.RouteTour, Issue: rig.Issue, Architect: architect, Daemon: rig.Daemon,
		Person: testserver.TourPerson("alice"), Path: "/api/v2/issues/" + rig.Issue.Key,
	}
	testserver.PublishPeopleArchitect(t, rig.RouteTour, rig.Issue.Key, architect.Token, rig.Daemon)

	oldAsk, oldWait := people.Open(t), uuid.NewString()
	oldDeclaration := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare the original ask wait",
		people.Declaration(t, oldAsk, oldWait, nil), http.StatusOK))
	if oldDeclaration.Declared == nil || oldDeclaration.Declared.ID <= 0 {
		t.Fatalf("original wait has no declaration event: %+v", oldDeclaration)
	}
	people.Answer(t, oldAsk, people.Person, "Ship the release branch.", nil)
	answer := testserver.PeopleAskEvent(t, rig.RouteTour, rig.Issue.Key, oldAsk.ID, "ask.answered")

	restoreTaskIssueClose(t, rig, model.IssueCloseVerified)
	apitest.WantStatus(t, "the person reopens the verified close in Todo",
		rig.Call(t, http.MethodPatch, "", people.Person, map[string]string{"status": "todo"}), http.StatusOK)

	requireWaitCount := func(t *testing.T, wait string, want int64) {
		t.Helper()
		rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_people_waits where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, wait)
		events := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.wait.declared' and payload->>'wait_id' = $2`, rig.Issue.Key, wait)
		if rows != want || events != want {
			t.Fatalf("wait %s has %d stored rows and %d declaration events, want %d of each", wait, rows, events, want)
		}
	}
	newAsk, newWait := people.Open(t), uuid.NewString()
	t.Run("the unretired pre-close launch still fences new waits", func(t *testing.T) {
		apitest.RequireRefused(t, people.Declaration(t, newAsk, newWait, nil), http.StatusConflict, apicode.RunReportConflict.Name())
		requireWaitCount(t, newWait, 0)
	})

	run := "/runs/" + attempt + "/launches/"
	apitest.WantStatus(t, "retire the old binding after its process stops",
		rig.Call(t, http.MethodDelete, run+"1?cancel=true", rig.Daemon, nil), http.StatusOK)
	t.Run("a stale retired binding still refuses without a replacement", func(t *testing.T) {
		ask, wait := people.Open(t), uuid.NewString()
		apitest.RequireRefused(t, people.Declaration(t, ask, wait, nil), http.StatusConflict, apicode.RunReportConflict.Name())
		requireWaitCount(t, wait, 0)
	})
	replacementBinding := uuid.NewString()
	apitest.WantStatus(t, "confirm the replacement with the same session",
		rig.Call(t, http.MethodPut, run+"2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": architect.Token, "binding_id": replacementBinding, "agent_key": architect.Token,
			"readiness_revision": rig.LaunchRevision(t, attempt),
		}), http.StatusOK)
	apitest.WantStatus(t, "the same architect receives its replacement launch",
		rig.Call(t, http.MethodGet, run+"2?task=work", architect, nil), http.StatusOK)
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
		where issue_key = $1 and run_id = $2 and session = $3
		and ((launch = 1 and binding_id = $4 and retired) or (launch = 2 and binding_id = $5 and not retired))`,
		rig.Issue.Key, attempt, architect.Token, originalBinding, replacementBinding); rows != 2 {
		t.Fatalf("the same session has %d matching old and replacement launch rows, want 2", rows)
	}

	t.Run("the confirmed replacement declares a fresh wait", func(t *testing.T) {
		opened := testserver.PeopleAskEvent(t, rig.RouteTour, rig.Issue.Key, newAsk.ID, "ask.opened")
		got := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare a fresh wait with the confirmed replacement",
			people.Declaration(t, newAsk, newWait, nil), http.StatusOK))
		if got.ID != newWait || got.AskID != newAsk.ID || got.AskRevision != opened.Seq || !got.Current ||
			got.Declared == nil || got.Declared.Seq <= opened.Seq || got.Declared.Actor.ID != architect.Token || got.Answered != nil {
			t.Fatalf("replacement wait = %+v, want current unanswered wait %s for ask %s at revision %d", got, newWait, newAsk.ID, opened.Seq)
		}
		requireWaitCount(t, newWait, 1)
	})

	pausedAsk, pausedWait := people.Open(t), uuid.NewString()
	apitest.WantStatus(t, "the person pauses the issue in Backlog",
		rig.Call(t, http.MethodPatch, "", people.Person, map[string]string{"status": "backlog"}), http.StatusOK)
	t.Run("the paused replacement cannot open another wait", func(t *testing.T) {
		apitest.RequireRefused(t, people.Declaration(t, pausedAsk, pausedWait, nil), http.StatusConflict, apicode.RunReportConflict.Name())
		requireWaitCount(t, pausedWait, 0)
	})
	t.Run("existing wait can be replayed and acknowledged while paused", func(t *testing.T) {
		replayed := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "repeat the original declaration during the pause",
			people.Declaration(t, oldAsk, oldWait, nil), http.StatusOK))
		if replayed.ID != oldWait || replayed.AskID != oldAsk.ID || replayed.AskRevision != oldDeclaration.AskRevision ||
			replayed.Declared == nil || replayed.Declared.ID != oldDeclaration.Declared.ID || replayed.Answered == nil || replayed.Answered.ID != answer.ID {
			t.Fatalf("replayed wait = %+v, want the original declaration at %d and answer at %d", replayed, oldDeclaration.Declared.ID, answer.ID)
		}
		apitest.RequireRefused(t, people.Declaration(t, pausedAsk, oldWait, nil), http.StatusConflict, apicode.IssueChanged.Name())
		requireWaitCount(t, oldWait, 1)

		acknowledge := func() workflowstore.WorkflowWait {
			t.Helper()
			return apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "acknowledge the original answer during the pause",
				rig.Call(t, http.MethodPut, "/workflow/waits/"+oldWait+"/acknowledgement", architect,
					map[string]any{"answer_event_id": answer.ID, "disposition": "received"}), http.StatusOK))
		}
		first, again := acknowledge(), acknowledge()
		if first.ID != oldWait || first.Disposition != "received" || first.Acknowledged == nil || first.Acknowledged.ID <= 0 ||
			again.Acknowledged == nil || again.Acknowledged.ID != first.Acknowledged.ID || again.Disposition != first.Disposition {
			t.Fatalf("acknowledgements = %+v and %+v, want the same received acknowledgement for %s", first, again, oldWait)
		}
	})
}

func TestAnArchitectWithOnlyAnUnstoppedRetiredLaunchCanDeclareAnAskWait(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	architect := rig.Worker(t, "session-architect-after-normal-retirement")
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	rig.Confirm(t, attempt, team, architect)
	people := testserver.PeopleReviewFixture{
		Tour: rig.RouteTour, Issue: rig.Issue, Architect: architect, Daemon: rig.Daemon,
		Person: testserver.TourPerson("alice"), Path: "/api/v2/issues/" + rig.Issue.Key,
	}
	testserver.PublishPeopleArchitect(t, rig.RouteTour, rig.Issue.Key, architect.Token, rig.Daemon)
	apitest.WantStatus(t, "retire the binding without stopping the issue",
		rig.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	ask, wait := people.Open(t), uuid.NewString()
	got := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare a new wait with the unstopped retired binding",
		people.Declaration(t, ask, wait, nil), http.StatusOK))
	if got.ID != wait || got.AskID != ask.ID || !got.Current || got.Declared == nil || got.Declared.ID <= 0 {
		t.Fatalf("wait = %+v, want a current declaration for ask %s and wait %s", got, ask.ID, wait)
	}
}
