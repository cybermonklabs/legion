//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func execution(attempt, number string, body map[string]any) issueAct {
	form := actForm{method: http.MethodPut, path: "/runs/" + attempt + "/launches/" + number + "/execution", body: body}
	return issueAct{old: form, internal: form}
}

func TestALaunchsExecutionIsRecordedTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two", "three", "four")
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
	for index, task := range []string{"one", "two", "three", "four"} {
		launch, sender, internalFirst := f.launch(t, task), f.Daemon, index%2 == 1
		if index > 1 {
			sender = daemon
		}
		proof := map[string]any{"team_run": f.Team, "binding_id": launch.binding}
		model := execution(launch.attempt, "1", apitest.WithFields(proof, map[string]any{"execution_model": "anthropic/claude-opus-5"}))
		stop := execution(launch.attempt, "1", apitest.WithFields(proof, map[string]any{"ended_at": apitest.StepEnd,
			"scope_end": map[string]any{"kind": report.TaskScopeStopped, "session": launch.worker.Token, "generation": 1, "at": apitest.StepEnd}}))
		if index == 0 {
			f.requireSameRefusals(t, model)
			without := func(member string) issueAct {
				rest := maps.Clone(model.old.body)
				delete(rest, member)
				return execution(launch.attempt, "1", rest)
			}
			for what, refused := range map[string]struct {
				act  issueAct
				code apicode.Code
			}{
				"no observation":             {execution(launch.attempt, "1", proof), apicode.RunReportInput},
				"no binding":                 {without("binding_id"), apicode.RunReportInput},
				"no team":                    {without("team_run"), apicode.RunReportInput},
				"another binding":            {model.with(map[string]any{"binding_id": uuid.NewString()}), apicode.RunReportConflict},
				"another team":               {model.with(map[string]any{"team_run": uuid.NewString()}), apicode.RunReportForbidden},
				"a launch of no number":      {execution(launch.attempt, "one", model.old.body), apicode.RunReportInput},
				"a launch that is not there": {execution(launch.attempt, "2", model.old.body), apicode.RunReportMissing},
				"an attempt of no UUID":      {execution("one", "1", model.old.body), apicode.RunReportInput},
			} {
				if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
		}
		f.requireWrittenOnce(t, "the model of "+task, internalFirst, model, sender)
		f.requireWrittenOnce(t, "the stop of "+task, internalFirst, stop, sender)
		for what, other := range map[string]issueAct{
			"another model": model.with(map[string]any{"execution_model": "openai/gpt-5"}),
			"another end":   stop.with(map[string]any{"ended_at": apitest.StepEnd.Add(time.Hour)}),
		} {
			if code := f.requireSameRefusal(t, what, f.Issue.Key, other, sender); code != apicode.RunReportConflict.Name() {
				t.Errorf("%s than the recorded one was refused %s, want %s", what, code, apicode.RunReportConflict.Name())
			}
		}
		f.requireWrittenOnce(t, "the end of "+task+" after its stop", internalFirst, launchEnd(launch.attempt, "1", report.LaunchRetired, ""), sender)
	}
}

func TestALaunchIsReadTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two")
	launch := f.launch(t, "one")
	read := func(number, task string, headers map[string]string) issueAct {
		form := actForm{method: http.MethodGet, path: "/runs/" + launch.attempt + "/launches/" + number + "?task=" + url.QueryEscape(task), headers: headers}
		return issueAct{old: form, internal: form}
	}
	proof := map[string]string{"X-Dispatch-Task-Session": launch.worker.Token, "X-Dispatch-Task-Team": f.Team, "X-Dispatch-Task-Binding": launch.binding}
	same := func(what string, act issueAct, caller testserver.TourCaller) report.TaskLaunchEligibility {
		t.Helper()
		answers := map[bool]string{}
		for _, internal := range []bool{false, true} {
			answers[internal] = apitest.WantStatus(t, what, f.send(t, internal, f.Issue.Key, act, caller), http.StatusOK).Body.String()
		}
		if answers[true] != answers[false] {
			t.Errorf("%s: the internal address answered %s, want the old one's %s", what, answers[true], answers[false])
		}
		return apitest.DecodeBody[report.TaskLaunchEligibility](t, f.send(t, true, f.Issue.Key, act, caller))
	}
	if read := same("the worker's read", read("1", "one", nil), launch.worker); !read.Eligible || read.TaskText != nil && read.TaskText.Text != "" {
		t.Errorf("the worker read %+v, want an eligible launch without its text", read)
	}
	for what, daemon := range map[string]testserver.TourCaller{"the daemon's read": f.Daemon, "the read of a daemon whose person does not see the project": daemonOfAStranger(t, f.RouteTour, f.Issue)} {
		if read := same(what, read("1", "one", proof), daemon); !read.Eligible {
			t.Errorf("%s answered %+v, want an eligible launch", what, read)
		}
	}
	f.requireSameRefusals(t, read("1", "one", proof))
	another := maps.Clone(proof)
	another["X-Dispatch-Task-Binding"] = uuid.NewString()
	for what, refused := range map[string]issueAct{
		"another task":                 read("1", "two", proof),
		"another binding":              read("1", "one", another),
		"a launch of no number":        read("one", "one", proof),
		"a launch that is not there":   read("2", "one", proof),
		"a daemon that proves nothing": read("1", "one", nil),
	} {
		f.requireSameRefusal(t, what, f.Issue.Key, refused, f.Daemon)
	}
	apitest.WantStatus(t, "end the launch", f.send(t, true, f.Issue.Key, launchEnd(launch.attempt, "1", report.LaunchRetired, ""), f.Daemon), http.StatusOK)
	if code := f.requireSameRefusal(t, "a launch that has ended", f.Issue.Key, read("1", "one", nil), launch.worker); code != apicode.RunReportConflict.Name() {
		t.Errorf("the read of a launch that has ended was refused %s, want %s", code, apicode.RunReportConflict.Name())
	}
}
