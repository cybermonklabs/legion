//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func taskClose(task string, body map[string]any) issueAct {
	return issueAct{
		old:      actForm{method: http.MethodPost, path: "/tasks/" + task + "/release/close", body: body},
		internal: actForm{method: http.MethodPost, path: "/tasks/" + task + "/release", body: apitest.WithFields(body, map[string]any{"state": "closed"})},
	}
}

func taskOpen(task string, body map[string]any) issueAct {
	return issueAct{
		old:      actForm{method: http.MethodPost, path: "/tasks/" + task + "/release/open", body: body},
		internal: actForm{method: http.MethodPost, path: "/tasks/" + task + "/release", body: apitest.WithFields(body, map[string]any{"state": "open"})},
	}
}

func (f taskActs) releaseOf(t *testing.T, task string) (closing, opening issueAct) {
	t.Helper()
	release := uuid.NewString()
	return taskClose(task, map[string]any{"team_run": f.Team, "attempt": f.Take(t, task, f.Team), "release_id": release}),
		taskOpen(task, map[string]any{"team_run": f.Team, "release_id": release, "ended": []any{}})
}

func withNoEndedMember(opening issueAct) issueAct {
	opening.internal.body = maps.Clone(opening.internal.body)
	delete(opening.internal.body, "ended")
	return opening
}

func TestATaskIsReleasedTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two", "three", "four", "free", "left", "started")
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
	for index, task := range []string{"one", "two", "three", "four"} {
		closing, opening := f.releaseOf(t, task)
		sender, internalFirst := f.Daemon, index%2 == 1
		if index > 1 {
			sender = daemon
		}
		if internalFirst {
			opening = withNoEndedMember(opening)
		}
		if index == 0 {
			f.requireSameRefusals(t, closing)
			f.requireSameRefusals(t, opening)
			for what, refused := range map[string]struct {
				act  issueAct
				code apicode.Code
			}{
				"a close with no attempt":              {closing.with(map[string]any{"attempt": ""}), apicode.RunReportInput},
				"a close of another attempt":           {closing.with(map[string]any{"attempt": uuid.NewString()}), apicode.RunReportConflict},
				"a close by another team":              {closing.with(map[string]any{"team_run": uuid.NewString()}), apicode.RunReportConflict},
				"a close with no team":                 {closing.with(map[string]any{"team_run": ""}), apicode.RunReportInput},
				"a close under no UUID":                {closing.with(map[string]any{"release_id": "one"}), apicode.RunReportInput},
				"a close whose team is no text":        {closing.with(map[string]any{"team_run": 7}), apicode.InvalidJSON},
				"a close of no task of the plan":       {taskClose("nothing", closing.old.body), apicode.RunReportMissing},
				"an open under another release":        {opening.with(map[string]any{"release_id": uuid.NewString()}), apicode.RunReportConflict},
				"an open with a stop that it states":   {opening.with(map[string]any{"verified_team_stop": true}), apicode.RunReportConflict},
				"an open with no release":              {opening.with(map[string]any{"release_id": ""}), apicode.RunReportInput},
				"an untaken close of a task in hand":   {taskClose(task, map[string]any{}), apicode.RunReportMissing},
				"an untaken open that states a stop":   {taskOpen("free", map[string]any{"release_id": uuid.NewString(), "ended": []any{}, "verified_team_stop": true}), apicode.RunReportInput},
				"an untaken open of no release's task": {taskOpen("free", map[string]any{"release_id": uuid.NewString(), "ended": []any{}}), apicode.RunReportMissing},
			} {
				if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
		}
		f.requireWrittenOnce(t, "the close of "+task, internalFirst, closing, sender)
		if index == 0 {
			unproven := opening.with(map[string]any{"ended": []any{map[string]any{"attempt": closing.old.body["attempt"], "number": 1}}})
			if code := f.requireSameRefusal(t, "an open that proves another end", f.Issue.Key, unproven, f.Daemon); code != apicode.RunReportConflict.Name() {
				t.Errorf("an open that proves another end was refused %s, want %s", code, apicode.RunReportConflict.Name())
			}
		}
		f.requireWrittenOnce(t, "the open of "+task, internalFirst, opening, sender)
		if f.Take(t, task, f.Team) == closing.old.body["attempt"] {
			t.Errorf("%s was taken again under the attempt that its release ended", task)
		}
	}

	release := uuid.NewString()
	f.requireWrittenOnce(t, "the close of a task whose launch started", true, taskClose("started",
		map[string]any{"team_run": f.Team, "attempt": f.launch(t, "started").attempt, "release_id": release}), f.Daemon)
	unended := withNoEndedMember(taskOpen("started", map[string]any{"team_run": f.Team, "release_id": release, "ended": []any{}}))
	if code := f.requireSameRefusal(t, "an open that leaves out a launch", f.Issue.Key, unended, f.Daemon); code != apicode.RunReportConflict.Name() {
		t.Errorf("an open that leaves out a launch was refused %s, want %s", code, apicode.RunReportConflict.Name())
	}

	person := testserver.TourPerson("alice")
	for task, internal := range map[string]bool{"free": false, "left": true} {
		closing := taskClose(url.PathEscape("default/"+task), map[string]any{})
		f.requireWrittenOnce(t, "a person's close of "+task+", which nobody took", internal, closing, person)
	}

	path := "/tasks/one/release"
	for what, body := range map[string]map[string]any{
		"no state":                      {"team_run": f.Team},
		"a state that is none":          {"state": "ended", "team_run": f.Team},
		"a close that proves an end":    {"state": "closed", "team_run": f.Team, "ended": []any{}},
		"a close with a person's word":  {"state": "closed", "team_run": f.Team, "verified_team_stop": true},
		"an open that names an attempt": {"state": "open", "team_run": f.Team, "attempt": uuid.NewString(), "release_id": uuid.NewString(), "ended": []any{}},
	} {
		answer := f.send(t, true, f.Issue.Key, issueAct{internal: actForm{method: http.MethodPost, path: path, body: body}}, f.Daemon)
		if code, _ := testserver.RefusalOf(t, answer); code != apicode.InvalidInput.Name() {
			t.Errorf("%s answered %d %s, want the refusal %s", what, answer.Code, answer.Body, apicode.InvalidInput.Name())
		}
	}
}
