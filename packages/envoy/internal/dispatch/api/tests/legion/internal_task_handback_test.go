//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func handBack(task, team, attempt, binding, release string) issueAct {
	return issueAct{
		old: actForm{method: http.MethodPost, path: "/tasks/" + task + "/release/open", body: map[string]any{"team_run": team, "release_id": release, "ended": []any{},
			"hand_back": map[string]any{"attempt": attempt, "launch": 1, "binding_id": binding}}},
		internal: actForm{method: http.MethodPost, path: "/tasks/" + task + "/hand-back",
			body: map[string]any{"team_run": team, "attempt": attempt, "launch": 1, "binding_id": binding, "release_id": release}},
	}
}

func TestATaskIsHandedBackTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two", "three", "four", "unended", "reserved", "reserved-internal")
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
	for index, task := range []string{"one", "two", "three", "four"} {
		attempt, binding, release := f.Take(t, task, f.Team), uuid.NewString(), uuid.NewString()
		act, sender := handBack(task, f.Team, attempt, binding, release), f.Daemon
		if index > 1 {
			sender = daemon
		}
		if index == 0 {
			f.requireSameRefusals(t, act)
			if code := f.requireSameRefusal(t, "a person", f.Issue.Key, act, testserver.TourPerson("alice")); code != apicode.RunReportForbidden.Name() {
				t.Errorf("a person's hand-back was refused %s, want %s", code, apicode.RunReportForbidden.Name())
			}
			for what, refused := range map[string]struct {
				act  issueAct
				code apicode.Code
			}{
				"another attempt":      {handBack(task, f.Team, uuid.NewString(), binding, release), apicode.TaskHandbackMismatch},
				"another team":         {handBack(task, uuid.NewString(), attempt, binding, release), apicode.RunReportConflict},
				"no task of the plan":  {handBack("nothing", f.Team, attempt, binding, release), apicode.RunReportMissing},
				"no team":              {handBack(task, "", attempt, binding, release), apicode.RunReportInput},
				"no attempt":           {handBack(task, f.Team, "", binding, release), apicode.RunReportInput},
				"a binding of no UUID": {handBack(task, f.Team, attempt, "one", release), apicode.RunReportInput},
				"a release of no UUID": {handBack(task, f.Team, attempt, binding, "one"), apicode.RunReportInput},
			} {
				if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
		}
		f.requireWrittenOnce(t, "the hand-back of "+task, index%2 == 1, act, sender)
		if f.Take(t, task, f.Team) == attempt {
			t.Errorf("%s was taken again under the attempt that was handed back", task)
		}
	}

	unended := f.misplaced(t, "unended")
	if code := f.requireSameRefusal(t, "a launch with no recorded end", f.Issue.Key,
		handBack("unended", f.Team, unended.attempt, unended.binding, uuid.NewString()), f.Daemon); code != apicode.TaskHandbackMismatch.Name() {
		t.Errorf("the hand-back of a launch with no recorded end was refused %s, want %s", code, apicode.TaskHandbackMismatch.Name())
	}

	for task, internal := range map[string]bool{"reserved": false, "reserved-internal": true} {
		launch, release := f.misplaced(t, task), uuid.NewString()
		apitest.WantStatus(t, "record that the launch of "+task+" never started", f.Call(t, http.MethodPut, "/runs/"+launch.attempt+"/launches/1/execution", f.Daemon,
			report.LaunchExecution{TeamRun: f.Team, BindingID: launch.binding, ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: time.Now()}}), http.StatusOK)
		act := handBack(task, f.Team, launch.attempt, launch.binding, release)
		given := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "hand "+task+" back", f.send(t, internal, f.Issue.Key, act, f.Daemon), http.StatusOK))
		if given.ClosedAt != nil || given.ReleaseID != release || len(given.Launches) != 1 || given.Launches[0] != (report.LaunchEnd{Attempt: launch.attempt, Number: 1}) {
			t.Errorf("the hand-back of %s (internal: %t) answered %+v, want the open release %s with launch 1 of %s", task, internal, given, release, launch.attempt)
		}
		again := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "repeat it at the other address", f.send(t, !internal, f.Issue.Key, act, f.Daemon), http.StatusOK))
		if again.ClosedAt != nil || again.ReleaseID != release {
			t.Errorf("the repeat of the hand-back of %s answered %+v, want the same open release %s", task, again, release)
		}
	}
}

func TestOnlyTheTeamThatTookATaskHandsItBack(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task for another team", source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon,
		apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK)).Attempt
	acts, act := issueActs{source.RouteTour, source.Issue, source.Daemon}, handBack("work", team, attempt, uuid.NewString(), uuid.NewString())
	if code := acts.requireSameRefusal(t, "the issue's own daemon", source.Issue.Key, act, source.Daemon); code != apicode.RunReportConflict.Name() {
		t.Errorf("the issue's own daemon was refused %s, want %s", code, apicode.RunReportConflict.Name())
	}
	acts.requireWrittenOnce(t, "the hand-back by the team that took the task", true, act, taker.Daemon)
}
