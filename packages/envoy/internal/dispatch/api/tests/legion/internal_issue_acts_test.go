//go:build testhooks

package legion_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type actForm struct {
	method, path string
	headers      map[string]string
	body         map[string]any
	tail         string
}

type issueAct struct{ old, internal actForm }

func (act issueAct) with(fields map[string]any) issueAct {
	act.old.body, act.internal.body = apitest.WithFields(act.old.body, fields), apitest.WithFields(act.internal.body, fields)
	return act
}

type issueActs struct {
	tour   *testserver.RouteTour
	issue  apitest.TourIssue
	daemon testserver.TourCaller
}

func (f issueActs) send(t *testing.T, internal bool, issue string, act issueAct, caller testserver.TourCaller) *httptest.ResponseRecorder {
	t.Helper()
	root, form := "/api/v2", act.old
	if internal {
		root, form = core.InternalPrefix, act.internal
	}
	sent := testserver.TourRequest{As: caller}
	if form.body != nil {
		sent.Body = form.body
	}
	request := f.tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{
		RouteRow: core.RouteRowForTest{Method: form.method, Pattern: root + "/issues/" + issue + form.path},
	}), sent, "")
	for name, value := range form.headers {
		request.Header.Set(name, value)
	}
	if form.tail != "" {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read the body of %s: %v", form.path, err)
		}
		request.Body = io.NopCloser(strings.NewReader(string(body) + form.tail))
		request.ContentLength = int64(len(body) + len(form.tail))
	}
	return f.tour.Serve(request)
}

func sharedCodeOf(code string) string {
	if slices.Contains([]string{apicode.RunReportInput.Name(), apicode.InvalidAsk.Name(), apicode.InvalidJSON.Name()}, code) {
		return apicode.InvalidInput.Name()
	}
	return code
}

func (f issueActs) requireSameRefusal(t *testing.T, what, issue string, act issueAct, caller testserver.TourCaller) (code string) {
	t.Helper()
	first, second := f.send(t, false, issue, act, caller), f.send(t, true, issue, act, caller)
	if first.Code < http.StatusBadRequest {
		t.Errorf("%s: %s answered %d %s, want a refusal", what, act.old.path, first.Code, first.Body)
		return ""
	}
	code, _ = testserver.RefusalOf(t, first)
	got, _ := testserver.RefusalOf(t, second)
	if second.Code != first.Code || got != sharedCodeOf(code) || got == code && second.Body.String() != first.Body.String() {
		t.Errorf("%s: %s answered %d %s, want the answer of %s: %d %s", what, act.internal.path, second.Code, second.Body, act.old.path, first.Code, first.Body)
	}
	return code
}

func (f issueActs) requireSameRefusals(t *testing.T, act issueAct) {
	t.Helper()
	hidden := f.tour.Issue(t).Key
	testserver.MakeProjectPrivateFor(t, f.tour.Database, *api.ServerDepsForTest(f.tour.Served), core.LegionProjectOfForTest(hidden), "alice")
	worker := testserver.PeopleSession(t, f.tour, f.issue, "session-without-the-right")
	for what, sent := range map[string]struct {
		issue  string
		caller testserver.TourCaller
	}{
		"another project's daemon":                    {f.issue.Key, testserver.OutageByItsDaemon(t, f.tour, f.tour.Project(t), nil).As},
		"a session that is neither":                   {f.issue.Key, worker},
		"the deployment's shared token":               {f.issue.Key, testserver.TourBearer("agent-token")},
		"a caller with no credential":                 {f.issue.Key, testserver.TourCaller{}},
		"the daemon, of a hidden issue":               {hidden, f.daemon},
		"a person who does not see the issue":         {hidden, testserver.TourPerson("mallory")},
		"the daemon, of an issue that does not exist": {missingIssueBeside(f.issue.Key), f.daemon},
		"a session, of an issue that does not exist":  {missingIssueBeside(f.issue.Key), worker},
		"a person, of an issue that does not exist":   {missingIssueBeside(f.issue.Key), testserver.TourPerson("alice")},
	} {
		f.requireSameRefusal(t, what, sent.issue, act, sent.caller)
	}
	if act.internal.body == nil {
		return
	}
	for _, tail := range apitest.JSONBodyTails() {
		act.internal.tail = tail.Text
		apitest.RequireRefused(t, f.send(t, true, f.issue.Key, act, f.daemon), http.StatusBadRequest, apicode.InvalidInput.Name())
	}
}

func (f issueActs) requireWrittenOnce(t *testing.T, what string, internalFirst bool, act issueAct, caller testserver.TourCaller) string {
	t.Helper()
	wrote := withoutRecipients(t, apitest.WantStatus(t, what, f.send(t, internalFirst, f.issue.Key, act, caller), http.StatusOK))
	for _, internal := range []bool{!internalFirst, internalFirst} {
		repeat := apitest.WantStatus(t, "a repeat of "+what, f.send(t, internal, f.issue.Key, act, caller), http.StatusOK)
		if again := withoutRecipients(t, repeat); again != wrote {
			t.Errorf("%s: a repeat (internal: %t) answered %s, want the first answer %s", what, internal, again, wrote)
		}
	}
	return wrote
}

type taskActs struct {
	issueActs
	testserver.TaskSettlementFixture
}

func newTaskActs(t *testing.T, tasks ...string) taskActs {
	t.Helper()
	planned := make([]map[string]any, 0, len(tasks))
	for _, name := range tasks {
		planned = append(planned, map[string]any{"id": name, "role": "implementer"})
	}
	f := testserver.NewTaskSettlementFixture(t, planned...)
	return taskActs{issueActs{f.RouteTour, f.Issue, f.Daemon}, f}
}

type boundLaunch struct {
	attempt, binding string
	worker           testserver.TourCaller
}

func (f taskActs) launch(t *testing.T, task string) boundLaunch {
	t.Helper()
	attempt, worker := f.Take(t, task, f.Team), f.Worker(t, "session-of-"+task)
	return boundLaunch{attempt: attempt, binding: f.Confirm(t, attempt, f.Team, worker), worker: worker}
}

func waitEnd(id string, body map[string]any) issueAct {
	return issueAct{
		old:      actForm{method: http.MethodPut, path: "/workflow/waits/" + id + "/acknowledgement", body: body},
		internal: actForm{method: http.MethodPost, path: "/waits/" + id + "/end", body: body},
	}
}

func (f taskActs) declaredWait(t *testing.T, task string) (id string, proof map[string]any) {
	t.Helper()
	launch := f.launch(t, task)
	id, proof = uuid.NewString(), map[string]any{"task_key": "default/" + task, "attempt": launch.attempt, "launch": 1,
		"session": launch.worker.Token, "team_run": f.Team, "binding_id": launch.binding}
	apitest.WantStatus(t, "declare the wait of "+task, f.Call(t, http.MethodPut, "/workflow/waits/"+id, f.Daemon, map[string]any{
		"task_wait": apitest.WithFields(proof, map[string]any{"waiting_on": "the review", "wake_at": time.Now().Add(time.Hour).UTC().Truncate(time.Second)}),
	}), http.StatusOK)
	return id, proof
}

func TestATaskWaitEndsTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two", "three", "four")
	one, proof := f.declaredWait(t, "one")
	two, secondProof := f.declaredWait(t, "two")
	matched := func(id string, proof map[string]any) issueAct {
		return waitEnd(id, map[string]any{"task_wait": apitest.WithFields(proof, map[string]any{"end_reason": report.WaitEndMatched})})
	}
	end := matched(one, proof)
	f.requireSameRefusals(t, end)
	changed := func(fields map[string]any) issueAct {
		return waitEnd(one, map[string]any{"task_wait": apitest.WithFields(proof, fields)})
	}
	without := func(member string) issueAct {
		rest := maps.Clone(proof)
		delete(rest, member)
		return waitEnd(one, map[string]any{"task_wait": rest})
	}
	for what, refused := range map[string]struct {
		act  issueAct
		code apicode.Code
	}{
		"no body member":                    {waitEnd(one, map[string]any{}), apicode.InvalidAsk},
		"a task's wait and an ask's":        {end.with(map[string]any{"answer_event_id": 7}), apicode.InvalidAsk},
		"a reason that is none":             {changed(map[string]any{"end_reason": "bored"}), apicode.InvalidAsk},
		"a launch that is no number":        {changed(map[string]any{"launch": "one"}), apicode.InvalidJSON},
		"a wait that is no UUID":            {matched("one", proof), apicode.RunReportInput},
		"a wait that nobody declared":       {matched(uuid.NewString(), proof), apicode.RunReportMissing},
		"an attempt that is no UUID":        {changed(map[string]any{"attempt": "one"}), apicode.RunReportMissing},
		"another launch than the attempt's": {changed(map[string]any{"launch": 2}), apicode.RunReportConflict},
		"another binding than the launch's": {changed(map[string]any{"binding_id": uuid.NewString()}), apicode.RunReportForbidden},
		"no session":                        {without("session"), apicode.RunReportForbidden},
		"no attempt":                        {without("attempt"), apicode.RunReportMissing},
	} {
		if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
			t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
		}
	}

	f.requireWrittenOnce(t, "the end at the old address", false, end, f.Daemon)
	f.requireWrittenOnce(t, "the end at the internal address", true, matched(two, secondProof), f.Daemon)
	stands := f.requireWrittenOnce(t, "an end with another reason", true, waitEnd(one, map[string]any{
		"task_wait": apitest.WithFields(proof, map[string]any{"end_reason": report.WaitEndInterrupted})}), f.Daemon)
	if first := withoutRecipients(t, f.send(t, false, f.Issue.Key, end, f.Daemon)); stands != first {
		t.Errorf("an end with another reason answered %s, want the first end %s", stands, first)
	}

	three, thirdProof := f.declaredWait(t, "three")
	four, fourthProof := f.declaredWait(t, "four")
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
	f.requireWrittenOnce(t, "the end at the old address by the daemon of a person who does not see the project", false, matched(three, thirdProof), daemon)
	f.requireWrittenOnce(t, "the end at the internal address by the daemon of a person who does not see the project", true, matched(four, fourthProof), daemon)
	if open := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, f.Issue.Key); open != 0 {
		t.Errorf("%d waits are open after all ended, want none", open)
	}
}

func TestAnAsksWaitEndsTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewPeopleReviewFixture(t)
			acts := issueActs{f.Tour, f.Issue, f.Daemon}
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			received := waitEnd(wait, map[string]any{"answer_event_id": answer.ID, "disposition": "received"})
			acts.requireSameRefusals(t, received)
			for what, refused := range map[string]struct {
				act  issueAct
				code apicode.Code
			}{
				"no disposition":              {waitEnd(wait, map[string]any{"answer_event_id": answer.ID}), apicode.InvalidAsk},
				"a disposition that is none":  {received.with(map[string]any{"disposition": "seen"}), apicode.InvalidAsk},
				"an answer and a deadline":    {received.with(map[string]any{"deadline_event_id": answer.ID}), apicode.InvalidAsk},
				"a wait that is no UUID":      {waitEnd("one", received.old.body), apicode.InvalidAsk},
				"a wait that nobody declared": {waitEnd(uuid.NewString(), received.old.body), apicode.WorkflowWaitMissing},
				"another event":               {received.with(map[string]any{"answer_event_id": answer.ID + 1}), apicode.IssueChanged},
				"a deadline of a wait that has none": {waitEnd(wait, map[string]any{"deadline_event_id": answer.ID, "disposition": "received"}),
					apicode.IssueChanged},
			} {
				if code := acts.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Architect); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
			acts.requireWrittenOnce(t, "the end of the wait", order.first == core.InternalPrefix, received, f.Architect)
			superseded := received.with(map[string]any{"disposition": "superseded"})
			if code := acts.requireSameRefusal(t, "another disposition", f.Issue.Key, superseded, f.Architect); code != apicode.IssueChanged.Name() {
				t.Errorf("another disposition after the end was refused %s, want %s", code, apicode.IssueChanged.Name())
			}

			testserver.MakeProjectPrivateFor(t, f.Tour.Database, *api.ServerDepsForTest(f.Tour.Served), core.LegionProjectOfForTest(f.Issue.Key), "bob")
			acts.requireSameRefusal(t, "the architect whose person lost the project", f.Issue.Key, received, f.Architect)
		})
	}
}

func TestTheArchitectOfALimitedMemberIsRefusedAWaitsEndAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	acts := issueActs{f.Tour, f.Issue, f.Daemon}
	ask, wait := f.Wait(t)
	f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
	answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	received := waitEnd(wait, map[string]any{"answer_event_id": answer.ID, "disposition": "received"})
	project := core.LegionProjectOfForTest(f.Issue.Key)
	for person, listed := range map[string]string{"listed@example.com": project, "elsewhere@example.com": f.Tour.Project(t)} {
		testserver.SeedMember(t, f.Tour.Database, *api.ServerDepsForTest(f.Tour.Served), person, "restricted", listed)
		// The server keeps the broker's answer for a token, so a token that it has read before would still name alice.
		token, named := "architect-of-"+person, apitest.LiveNamedToken(f.Architect.Broker.Jkt)
		named.Person, named.Session, named.Projects = person, apitest.TourSession, []string{project}
		f.Tour.BrokerSays(token, named)
		for _, internal := range []bool{false, true} {
			apitest.RequireRefused(t, acts.send(t, internal, f.Issue.Key, received, testserver.TourCaller{Token: token, Broker: f.Architect.Broker}), http.StatusForbidden, apicode.RestrictedMember.Name())
		}
	}
}
