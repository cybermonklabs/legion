//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type checkInReportRead struct {
	CheckInID string                `json:"check_in_id"`
	DueAt     time.Time             `json:"due_at"`
	Fields    *checkinreport.Report `json:"fields"`
}

type reportAnswer struct {
	ID            string             `json:"id"`
	ReplyTo       *string            `json:"reply_to"`
	Body          string             `json:"body"`
	CheckInReport *checkInReportRead `json:"check_in_report"`
	Advice        struct {
		CheckInReport []string `json:"check_in_report"`
	} `json:"advice"`
}

type reportedRefusal struct {
	Code      string    `json:"code"`
	CommentID string    `json:"comment_id"`
	DueAt     time.Time `json:"due_at"`
}

type dueMovedRefusal struct {
	Code  string    `json:"code"`
	Error string    `json:"error"`
	DueAt time.Time `json:"due_at"`
}

const (
	taskBuilding = "build-form"
	taskWaiting  = "ship-form"
)

func checkInReportsTarget(issue string) string { return checkInTarget(issue) + "/check-in/reports" }

func reportFields(overall string) checkinreport.Report {
	return checkinreport.Report{Overall: overall, Finished: []string{}, Doing: []string{}, FromYou: []string{}, Blocked: []checkinreport.Blocked{}, Tasks: []checkinreport.TaskLine{}}
}

func buildingFields() checkinreport.Report {
	fields := reportFields("On time: the form reads back every trial answer.")
	fields.Doing = []string{"The route that stores the report.", "Next: its tests."}
	fields.Tasks = []checkinreport.TaskLine{{Task: taskBuilding, Line: "The form works; the route is left."}}
	return fields
}

func (f checkInFixture) report(t *testing.T, issue, checkIn, session string, fields checkinreport.Report, key string) *httptest.ResponseRecorder {
	t.Helper()
	return f.bearer(t, "agent-token", http.MethodPost, checkInReportsTarget(issue),
		map[string]any{"check_in_id": checkIn, "fields": fields, "actor": apitest.AnswersActor(session)}, key)
}

func (f checkInFixture) reportAnswering(t *testing.T, checkIn string, fields checkinreport.Report, answers *time.Time) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"check_in_id": checkIn, "fields": fields, "actor": apitest.AnswersActor(apitest.AnswersSession)}
	if answers != nil {
		body["due_at"] = answers.Format(time.RFC3339Nano)
	}
	return f.bearer(t, "agent-token", http.MethodPost, checkInReportsTarget(f.Issue), body, "")
}

func (f checkInFixture) reported(t *testing.T, step, checkIn string, fields checkinreport.Report) reportAnswer {
	t.Helper()
	response := f.report(t, f.Issue, checkIn, apitest.AnswersSession, fields, "")
	requireStatus(t, step, response, http.StatusCreated, "")
	return apitest.DecodeBody[reportAnswer](t, response)
}

// planTasks gives issue a plan of two tasks, and starts the implementer of the first alone.
func (f checkInFixture) planTasks(t *testing.T, issue string) {
	t.Helper()
	daemon := apitest.DaemonSessionOf("ANS")
	steps := []string{"planner", "implementer", "reviewer"}
	apitest.PutPlanRecordOK(t, f.Handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": taskBuilding, "steps": steps}, {"id": taskWaiting, "steps": steps, "needs": []string{taskBuilding}}},
	})
	apitest.PutStepOK(t, f.Handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "task": taskBuilding, "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "agent": "legion-implementer", "started_at": checkInStart,
	})
}

func (f checkInFixture) reportsOf(t *testing.T, checkIn string) int64 {
	t.Helper()
	return apitest.CountRows(t, f.Database, `select count(*) from comments where check_in_id = $1::uuid and deleted_at is null`, checkIn)
}

func TestACheckInReportIsAReplyInItsThreadThatReadsBackItsFields(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.planTasks(t, f.Issue)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	sent := buildingFields()
	sent.Blocked = []checkinreport.Blocked{{What: taskWaiting, Cause: "It waits for Pat to choose the storage."}}
	sent.FromYou = []string{"Choose the storage; I recommend the comment columns.", "Read the form's first trial."}

	written := f.reported(t, "the session's report", view.ID, sent)
	if written.ReplyTo == nil || *written.ReplyTo != thread {
		t.Fatalf("the report replies to %v, want the check-in's thread %s", written.ReplyTo, thread)
	}
	want := checkinreport.Clean(sent)
	if got := written.CheckInReport; got == nil || got.CheckInID != view.ID || !got.DueAt.Equal(checkInStart.Add(2*time.Hour)) ||
		got.Fields == nil || !reportsEqual(*got.Fields, want) {
		t.Fatalf("the report's answer holds %+v, want check-in %s due %s with fields %+v", got, view.ID, checkInStart.Add(2*time.Hour), want)
	}
	if text := checkinreport.Text(f.Issue, want, map[string]string{taskBuilding: "", taskWaiting: ""}); written.Body != text {
		t.Fatalf("the report's text is\n%s\nwant\n%s", written.Body, text)
	}
	if len(written.Advice.CheckInReport) != 0 {
		t.Errorf("a plain report gets advice %q", written.Advice.CheckInReport)
	}
	read := f.send(t, http.MethodGet, "/api/v2/comments/"+written.ID, nil, "bob")
	requireStatus(t, "bob reads the report", read, http.StatusOK, "")
	if got := apitest.DecodeBody[reportAnswer](t, read).CheckInReport; got == nil || got.Fields == nil || !reportsEqual(*got.Fields, want) {
		t.Fatalf("the comment's read holds the report %+v, want its fields", got)
	}
	if unread, last := f.ownerThread(t, thread); !unread || last == nil || *last != written.ID {
		t.Fatalf("the owner's thread reads unread=%t last=%v after the report, want unread with the report last", unread, last)
	}
}

func TestACheckInReportRefusesWhatIsMissingInOneAnswer(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.planTasks(t, f.Issue)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	noCause := buildingFields()
	noCause.Blocked = []checkinreport.Blocked{{What: "the storage", Cause: "  "}}
	noLine := buildingFields()
	noLine.Tasks = nil
	const overall, line, doing, cause = "overall line is empty", "Task " + taskBuilding, "Doing is empty", "does not say what it waits for"
	cases := []struct {
		name   string
		fields checkinreport.Report
		says   []string
	}{
		{"everything missing", reportFields(""), []string{overall, line, doing}},
		{"an empty overall line", func() checkinreport.Report { r := buildingFields(); r.Overall = " * "; return r }(), []string{overall}},
		{"a task under way without a line", noLine, []string{line}},
		{"a task line that says nothing", func() checkinreport.Report { r := buildingFields(); r.Tasks[0].Line = "nothing."; return r }(), []string{line}},
		{"an empty doing while a task is under way", func() checkinreport.Report { r := buildingFields(); r.Doing = []string{}; return r }(), []string{doing}},
		{"a doing of blank items while a task is under way", func() checkinreport.Report { r := buildingFields(); r.Doing = []string{" ", "nothing"}; return r }(), []string{doing}},
		{"a blocked item without a cause", noCause, []string{cause}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			response := f.report(t, f.Issue, view.ID, apitest.AnswersSession, test.fields, "")
			requireStatus(t, test.name, response, http.StatusBadRequest, "INVALID_INPUT")
			for _, part := range []string{overall, line, doing, cause} {
				if said, want := strings.Contains(response.Body.String(), part), slices.Contains(test.says, part); said != want {
					t.Errorf("the refusal %s says %q: %t, want %t", response.Body, part, said, want)
				}
			}
		})
	}
	if rows := f.reportsOf(t, view.ID); rows != 0 {
		t.Fatalf("the refused reports stored %d reports", rows)
	}
	blocked := buildingFields()
	blocked.Tasks = nil
	blocked.Blocked = []checkinreport.Blocked{{What: taskBuilding, Cause: "It waits for Pat's review."}}
	f.reported(t, "a task under way that is blocked, with no line", view.ID, blocked)
}

func TestACheckInReportGivesAdviceAndKeepsWhatWasSent(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.planTasks(t, f.Issue)
	long := strings.TrimSpace(strings.Repeat("word ", 151))
	cases := []struct {
		name   string
		change func(*checkinreport.Report)
		advice string
	}{
		{"a long top part", func(r *checkinreport.Report) { r.Finished = []string{long} }, "words. The reminder asks for under 150."},
		{"a long item", func(r *checkinreport.Report) {
			r.Finished = []string{"The form.", strings.TrimSpace(strings.Repeat("part ", 26))}
		}, "Item 2 of Finished has 26 words. Keep each item short."},
		{"many items", func(r *checkinreport.Report) { r.Doing = []string{"a", "b", "c", "d", "e", "f"} }, "Doing has 6 items. Name at most 5."},
		{"a long item of from you", func(r *checkinreport.Report) {
			r.FromYou = []string{strings.TrimSpace(strings.Repeat("ask ", 26))}
		}, "Item 1 of From you has 26 words. Keep each item short."},
		{"a long task line", func(r *checkinreport.Report) { r.Tasks[0].Line = strings.TrimSpace(strings.Repeat("step ", 26)) }, "The line of " + taskBuilding},
		{"a commit", func(r *checkinreport.Report) { r.Finished = []string{"Merged 9f3c2a1b."} }, `"9f3c2a1b" is a commit`},
		{"a name with an underscore", func(r *checkinreport.Report) { r.Doing = []string{"Writing check_in_due_at next."} }, `"check_in_due_at" is a name with an underscore`},
		{"a file name", func(r *checkinreport.Report) { r.Doing = []string{"Writing checkins.go next."} }, `"checkins.go" is a file name`},
		{"an agent's name", func(r *checkinreport.Report) { r.Doing = []string{"Reviewer-2 reads it next."} }, `"Reviewer-2" is an agent's name`},
		{"another issue's key", func(r *checkinreport.Report) { r.Finished = []string{"The form.", "ACME-42 merged."} }, `"ACME-42" is an issue key`},
		{"text in backticks", func(r *checkinreport.Report) { r.Doing = []string{"Runs `make all` next."} }, "is text in backticks"},
		{"a task id", func(r *checkinreport.Report) { r.Doing = []string{"After " + taskBuilding + " comes the next."} }, `"` + taskBuilding + `" is a task id`},
		{"an unknown task", func(r *checkinreport.Report) {
			r.Tasks = append(r.Tasks, checkinreport.TaskLine{Task: "polish", Line: "Later."})
		}, `"Task polish" is no task of this issue`},
		{"a task not under way", func(r *checkinreport.Report) {
			r.Tasks = append(r.Tasks, checkinreport.TaskLine{Task: taskWaiting, Line: "It waits for the form."})
		}, `"Task ` + taskWaiting + `" is not under way`},
	}
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			issue := f.secondIssueWithTasks(t, index)
			view := f.turnOn(t, f.threadOn(t, issue, test.name), apitest.AnswersSession, "bob")
			fields := buildingFields()
			test.change(&fields)
			response := f.report(t, issue, view.ID, apitest.AnswersSession, fields, "")
			requireStatus(t, test.name, response, http.StatusCreated, "")
			written := apitest.DecodeBody[reportAnswer](t, response)
			if !slices.ContainsFunc(written.Advice.CheckInReport, func(advice string) bool { return strings.Contains(advice, test.advice) }) {
				t.Errorf("the advice %q does not say %q", written.Advice.CheckInReport, test.advice)
			}
			if written.CheckInReport == nil || written.CheckInReport.Fields == nil || !reportsEqual(*written.CheckInReport.Fields, checkinreport.Clean(fields)) {
				t.Errorf("the report stores %+v, want what was sent", written.CheckInReport)
			}
		})
	}
	own := buildingFields()
	own.Finished = []string{f.Issue + " has its form."}
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	if advice := f.reported(t, "a report that names its own issue", view.ID, own).Advice.CheckInReport; len(advice) != 0 {
		t.Errorf("a report that names its own issue gets advice %q", advice)
	}
}

var adviceTitles = []string{"Lantern", "Harbor", "Quartz", "Meadow", "Falcon", "Cobalt", "Juniper", "Orchid", "Tundra", "Velvet", "Walnut", "Saffron", "Ember", "Pewter"}

// secondIssueWithTasks is a new issue with the plan of planTasks, so that each case has its own
// check-in and its own due time.
func (f checkInFixture) secondIssueWithTasks(t *testing.T, index int) string {
	t.Helper()
	issue := f.secondIssue(t, adviceTitles[index])
	f.planTasks(t, issue)
	return issue
}

func TestOnlyTheCheckInsSessionReportsOnAnOpenIssue(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	onIssue := func(title string, change func(issue string)) checkInView {
		t.Helper()
		issue := f.secondIssue(t, title)
		view := f.turnOn(t, f.threadOn(t, issue, title), apitest.AnswersSession, "bob")
		change(issue)
		view.IssueKey = issue
		return view
	}
	paused := onIssue("Paused.", func(issue string) {
		requireStatus(t, "bob pauses", f.send(t, http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
	})
	removed := onIssue("Removed.", func(issue string) {
		requireStatus(t, "bob removes", f.send(t, http.MethodPatch, checkInTarget(issue), checkInBody(nil), "bob"), http.StatusOK, "")
	})
	moved := onIssue("Moved.", func(issue string) {
		requireStatus(t, "bob moves", f.send(t, http.MethodPatch, checkInTarget(issue),
			checkInBody(map[string]any{"thread_id": f.threadOn(t, issue, "Report here now.")}), "bob"), http.StatusOK, "")
	})
	closed := onIssue("Closed.", func(issue string) { f.setIssueStatus(t, issue, "done") })
	active := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	active.IssueKey = f.Issue

	cases := []struct {
		name    string
		view    checkInView
		id      string
		session string
		status  int
		code    string
	}{
		{"an id no check-in has", active, "00000000-0000-4000-8000-000000000000", apitest.AnswersSession, http.StatusNotFound, "CHECK_IN_NOT_FOUND"},
		{"another session", active, active.ID, apitest.AnswersOther, http.StatusForbidden, "CHECK_IN_OTHER_SESSION"},
		{"a removed check-in", removed, removed.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"the former id of a moved check-in", moved, moved.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"a closed issue", closed, closed.ID, apitest.AnswersSession, http.StatusConflict, "ISSUE_CLOSED"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			response := f.report(t, test.view.IssueKey, test.id, test.session, reportFields("On time."), "")
			requireStatus(t, test.name, response, test.status, test.code)
		})
	}
	cookie := apitest.DispatchRequest(t, f.Handler, http.MethodPost, checkInReportsTarget(f.Issue),
		map[string]any{"check_in_id": active.ID, "fields": reportFields("On time.")}, "alice")
	requireStatus(t, "a person's cookie", cookie, http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	for _, view := range []checkInView{active, removed, moved, closed} {
		if rows := f.reportsOf(t, view.ID); rows != 0 {
			t.Fatalf("the refused reports stored %d reports on check-in %s", rows, view.ID)
		}
	}
	requireStatus(t, "a paused check-in", f.report(t, paused.IssueKey, paused.ID, apitest.AnswersSession, reportFields("Paused, and on time."), ""),
		http.StatusCreated, "")
}

// A run that another project's agent made on an issue is hidden from a reader who does not see that
// project, as the steps route hides it: from a full member where that project is private, and from a
// restricted member of the issue's project alone where it is public. The report neither asks for the
// task's line nor takes one.
func TestAReportNamesNoTaskThatAReaderOfTheIssueMayNotSee(t *testing.T) {
	t.Parallel()
	for _, agents := range []struct {
		name, project, kind, reader string
		private                     bool
	}{
		{name: "a private project's agent", project: "PRIV", kind: "full", reader: "mallory", private: true},
		{name: "another public project's agent", project: "PUB", kind: "restricted", reader: "mallory@example.com"},
	} {
		t.Run(agents.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckInFixture(t)
			requireStatus(t, "alice creates a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": agents.project, "name": "Other"}, "alice"),
				http.StatusCreated, "")
			if agents.private {
				testserver.MakeProjectPrivate(t, f.Database, f.Deps, agents.project)
				testserver.SeedMember(t, f.Database, f.Deps, agents.reader, agents.kind, "")
			} else {
				testserver.SeedMember(t, f.Database, f.Deps, agents.reader, agents.kind, "ANS")
			}
			const hidden = "other-task"
			run := uuid.NewString()
			apitest.PutStepOK(t, f.Handler, f.Issue, run, map[string]any{
				"actor": apitest.DaemonSessionOf("ANS"), "task": hidden, "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
				"generation": 1, "agent": "legion-implementer", "started_at": checkInStart,
			})
			apitest.SeedExec(t, f.Database, "another project's agent made the run", `
				update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'other-agent', 'project', $2::text)
				where kind = 'step' and id = $1`, run, agents.project)
			stepsHold := func(who string) bool {
				t.Helper()
				response := f.send(t, http.MethodGet, "/api/v2/issues/"+f.Issue+"/steps", nil, who)
				requireStatus(t, who+" reads the issue's steps", response, http.StatusOK, "")
				return strings.Contains(response.Body.String(), hidden)
			}
			if !stepsHold("alice") || stepsHold(agents.reader) {
				t.Fatalf("the steps route shows the task %s to alice: %t, to %s: %t; want alice alone", hidden, stepsHold("alice"), agents.reader, stepsHold(agents.reader))
			}
			view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
			wide := personTokenListing(t, f, "alice", "ANS", agents.project)
			report := func(fields checkinreport.Report) *httptest.ResponseRecorder {
				t.Helper()
				return f.bearer(t, wide, http.MethodPost, checkInReportsTarget(f.Issue),
					map[string]any{"check_in_id": view.ID, "fields": fields, "actor": apitest.AnswersActor(apitest.AnswersSession)}, "")
			}

			refusal := "Not every reader of this issue may see task " + hidden + ". Leave its line out."
			line := reportFields("On time.")
			line.Doing = []string{"The other project's work."}
			line.Tasks = []checkinreport.TaskLine{{Task: hidden, Line: "Half done."}}
			blocked := reportFields("On time.")
			blocked.Blocked = []checkinreport.Blocked{{What: hidden, Cause: "It waits for a review."}}
			for name, fields := range map[string]checkinreport.Report{"a line": line, "a blocked item": blocked} {
				response := report(fields)
				requireStatus(t, "the session names the hidden task in "+name, response, http.StatusBadRequest, "INVALID_INPUT")
				if !strings.Contains(response.Body.String(), refusal) {
					t.Errorf("the refusal of %s is %s, want it to say %q", name, response.Body, refusal)
				}
			}
			plain := report(reportFields("On time."))
			requireStatus(t, "the session reports with no line of the hidden task", plain, http.StatusCreated, "")
			written := apitest.DecodeBody[reportAnswer](t, plain)
			cut := url.QueryEscape(apitest.DatabaseClock(t, f.Database).UTC().Format(time.RFC3339Nano))
			for what, target := range map[string]string{
				"the comment":               "/api/v2/comments/" + written.ID,
				"the comment at a cut":      "/api/v1/comments/" + written.ID + "?as_of=" + cut,
				"the events of the issue":   "/api/v1/issues/" + f.Issue + "/events",
				"the report's comment list": "/api/v2/issues/" + f.Issue + "/comments",
			} {
				response := f.send(t, http.MethodGet, target, nil, agents.reader)
				requireStatus(t, agents.reader+" reads "+what, response, http.StatusOK, "")
				if strings.Contains(response.Body.String(), hidden) {
					t.Errorf("%s reads the hidden task %s in %s: %s", agents.reader, hidden, what, response.Body)
				}
			}
		})
	}
}

func TestAHiddenIssuesCheckInTakesNoReport(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	mallory := personTokenListing(t, f, "mallory", "ANS")
	absent := apitest.NextIssueKey(t, f.Database, "ANS")
	send := func(issue string) *httptest.ResponseRecorder {
		return f.bearer(t, mallory, http.MethodPost, checkInReportsTarget(issue), map[string]any{
			"check_in_id": view.ID, "fields": reportFields("On time."), "actor": apitest.AnswersActor(apitest.AnswersSession),
		}, "")
	}
	hidden, missing := send(f.Issue), send(absent)
	requireStatus(t, "mallory reports on the hidden issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if a, b := strings.ReplaceAll(hidden.Body.String(), f.Issue, "{key}"), strings.ReplaceAll(missing.Body.String(), absent, "{key}"); a != b {
		t.Fatalf("mallory's report on the hidden issue answers %s, and on a missing issue %s, want the same", a, b)
	}
	if rows := f.reportsOf(t, view.ID); rows != 0 {
		t.Fatalf("mallory's report stored %d reports", rows)
	}
}

func TestACheckInHasOneReportForEachDueTime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	firstDue := checkInStart.Add(2 * time.Hour)
	const key = "check-in-report-once"
	first := f.report(t, f.Issue, view.ID, apitest.AnswersSession, reportFields("On time, before the reminder."), key)
	requireStatus(t, "the report before the first reminder", first, http.StatusCreated, "")
	written := apitest.DecodeBody[reportAnswer](t, first)
	if written.CheckInReport == nil || !written.CheckInReport.DueAt.Equal(firstDue) {
		t.Fatalf("the report before the first reminder counts as %+v, want the next due time %s", written.CheckInReport, firstDue)
	}
	replayed := f.report(t, f.Issue, view.ID, apitest.AnswersSession, reportFields("On time, before the reminder."), key)
	requireStatus(t, "the repeat under the same key", replayed, http.StatusCreated, "")
	if got := apitest.DecodeBody[reportAnswer](t, replayed); !apitest.Replayed(replayed) || got.ID != written.ID {
		t.Fatalf("the repeat answers comment %s (replayed %t), want the first report %s", got.ID, apitest.Replayed(replayed), written.ID)
	}
	second := f.report(t, f.Issue, view.ID, apitest.AnswersSession, reportFields("On time, said again."), "")
	requireStatus(t, "a second report for the due time", second, http.StatusConflict, "CHECK_IN_REPORTED")
	if got := apitest.DecodeBody[reportedRefusal](t, second); got.CommentID != written.ID || !got.DueAt.Equal(firstDue) {
		t.Fatalf("the second report's refusal names %+v, want comment %s due %s", got, written.ID, firstDue)
	}
	if rows := f.reportsOf(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reports, want one", rows)
	}

	f.clock.Set(firstDue)
	f.recorded(t, "the first reminder", f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "a report after the reminder it answered", f.report(t, f.Issue, view.ID, apitest.AnswersSession, reportFields("Again."), ""),
		http.StatusConflict, "CHECK_IN_REPORTED")
	secondDue := firstDue.Add(2 * time.Hour)
	f.clock.Set(secondDue)
	reminded := f.recorded(t, "the second reminder", f.Issue, view.ID, apitest.AnswersSession)
	f.clock.Set(secondDue.Add(30 * time.Minute))
	late := f.reported(t, "the report after the second reminder", view.ID, reportFields("Late by half an hour."))
	if late.CheckInReport == nil || !late.CheckInReport.DueAt.Equal(reminded.Reminder.DueAt) || !late.CheckInReport.DueAt.Equal(secondDue) {
		t.Fatalf("the report after the second reminder counts as %+v, want that reminder's due time %s", late.CheckInReport, secondDue)
	}
	if rows := f.reportsOf(t, view.ID); rows != 2 {
		t.Fatalf("the check-in holds %d reports, want two", rows)
	}
}

func TestAReportThatNamesADueTimeTheCheckInHasLeftIsRefused(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	firstDue := checkInStart.Add(2 * time.Hour)
	f.clock.Set(firstDue)
	f.recorded(t, "the first reminder", f.Issue, view.ID, apitest.AnswersSession)
	secondDue := firstDue.Add(2 * time.Hour)
	f.clock.Set(secondDue)
	f.recorded(t, "the second reminder", f.Issue, view.ID, apitest.AnswersSession)

	stale := f.reportAnswering(t, view.ID, reportFields("On time, for the reminder before."), &firstDue)
	requireStatus(t, "a report that answers the due time before", stale, http.StatusConflict, "CHECK_IN_DUE_MOVED")
	refusal := apitest.DecodeBody[dueMovedRefusal](t, stale)
	if !refusal.DueAt.Equal(secondDue) || !strings.Contains(refusal.Error, firstDue.Format(time.RFC3339Nano)) {
		t.Fatalf("the refusal holds %+v, want the due time now %s and the due time %s in its words", refusal, secondDue, firstDue)
	}
	if rows := f.reportsOf(t, view.ID); rows != 0 {
		t.Fatalf("the report for the due time before stored %d reports", rows)
	}

	present := f.reportAnswering(t, view.ID, reportFields("On time, for the reminder now."), &secondDue)
	requireStatus(t, "a report that answers the due time now", present, http.StatusCreated, "")
	if got := apitest.DecodeBody[reportAnswer](t, present).CheckInReport; got == nil || !got.DueAt.Equal(secondDue) {
		t.Fatalf("the report counts as %+v, want the due time %s", got, secondDue)
	}

	thirdDue := secondDue.Add(2 * time.Hour)
	f.clock.Set(thirdDue)
	f.recorded(t, "the third reminder", f.Issue, view.ID, apitest.AnswersSession)
	named := f.reportAnswering(t, view.ID, reportFields("On time, and this report names no due time."), nil)
	requireStatus(t, "a report that names no due time", named, http.StatusCreated, "")
	if got := apitest.DecodeBody[reportAnswer](t, named).CheckInReport; got == nil || !got.DueAt.Equal(thirdDue) {
		t.Fatalf("the report that names no due time counts as %+v, want the due time %s", got, thirdDue)
	}
	if rows := f.reportsOf(t, view.ID); rows != 2 {
		t.Fatalf("the check-in holds %d reports, want two", rows)
	}
}

func TestAReportKeyGivesItsAnswerOnlyToItsSessionWhileItSeesTheIssue(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	requireStatus(t, "create PUB", apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "PUB", "name": "Public project"}, "alice"), http.StatusCreated, "")
	wide, narrow := personTokenListing(t, f, "alice", "ANS"), personTokenListing(t, f, "alice", "PUB")
	body := map[string]any{"check_in_id": view.ID, "fields": reportFields("On time."), "actor": apitest.AnswersActor(apitest.AnswersSession)}
	send := func(token, key string) *httptest.ResponseRecorder {
		return f.bearer(t, token, http.MethodPost, checkInReportsTarget(f.Issue), body, key)
	}
	const key = "a-session-reports"
	first := send(wide, key)
	requireStatus(t, "the token that lists ANS reports", first, http.StatusCreated, "")
	requireStatus(t, "the token that lists PUB alone repeats the key", send(narrow, key), http.StatusNotFound, "ISSUE_NOT_FOUND")
	repeat := apitest.KeyedRequest(t, f.Handler, http.MethodPost, checkInReportsTarget(f.Issue), body, "alice", key)
	requireStatus(t, "the sign-in repeats the session's key", repeat, http.StatusForbidden, "")
	if apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), `"check_in_report"`) {
		t.Fatalf("the sign-in got the session's report: %s", repeat.Body)
	}
	replay := send(wide, key)
	requireStatus(t, "the token that lists ANS repeats the key", replay, http.StatusCreated, "")
	if !apitest.Replayed(replay) || apitest.DecodeBody[reportAnswer](t, replay).ID != apitest.DecodeBody[reportAnswer](t, first).ID {
		t.Fatalf("the token that lists ANS did not get its report back: %s", replay.Body)
	}
}

func TestAnEditedReportThatNoLongerReadsAsOneHasNoFields(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	written := f.reported(t, "the report", view.ID, reportFields("On time."))
	edited := f.send(t, http.MethodPatch, "/api/v2/comments/"+written.ID, map[string]any{"body": "I take this back."}, apitest.AnswersSession)
	requireStatus(t, "the session edits its report", edited, http.StatusOK, "")
	read := f.send(t, http.MethodGet, "/api/v2/comments/"+written.ID, nil, "bob")
	requireStatus(t, "bob reads the edited report", read, http.StatusOK, "")
	got := apitest.DecodeBody[reportAnswer](t, read).CheckInReport
	if got == nil || got.CheckInID != view.ID || got.Fields != nil {
		t.Fatalf("the edited report reads %+v, want check-in %s with no fields", got, view.ID)
	}
}

func TestAReportKeyAnswersOnlyWhileTheCheckInNamesItsSession(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	sent := map[string]checkinreport.Report{"a-report-written": reportFields("On time."), "a-report-refused": reportFields("On time, again.")}
	requireStatus(t, "the report", f.report(t, f.Issue, view.ID, apitest.AnswersSession, sent["a-report-written"], "a-report-written"),
		http.StatusCreated, "")
	requireStatus(t, "a second report", f.report(t, f.Issue, view.ID, apitest.AnswersSession, sent["a-report-refused"], "a-report-refused"),
		http.StatusConflict, "CHECK_IN_REPORTED")
	requireStatus(t, "bob gives the check-in to another session", f.send(t, http.MethodPatch, checkInTarget(f.Issue),
		checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "bob"), http.StatusOK, "")
	for key, fields := range sent {
		repeat := f.report(t, f.Issue, view.ID, apitest.AnswersSession, fields, key)
		requireStatus(t, "the former session repeats "+key, repeat, http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
		if apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), "comment_id") || strings.Contains(repeat.Body.String(), "check_in_report") {
			t.Fatalf("the former session's repeat of %s got the kept answer: %s", key, repeat.Body)
		}
	}
}

type reportEvent struct {
	Type    string                     `json:"type"`
	Payload map[string]json.RawMessage `json:"payload"`
}

// reportEvents writes a report with fields, edits it, resolves it and deletes it, and gives the
// issue's comment events of the report.
func (f checkInFixture) reportEvents(t *testing.T, fields checkinreport.Report) []reportEvent {
	t.Helper()
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	written := f.reported(t, "the report", view.ID, fields)
	target := "/api/v2/comments/" + written.ID
	edited := fields
	edited.Overall = "Late by a day."
	requireStatus(t, "the session edits its report", f.send(t, http.MethodPatch, target,
		map[string]any{"body": checkinreport.Text(f.Issue, edited, nil)}, apitest.AnswersSession), http.StatusOK, "")
	requireStatus(t, "bob resolves the report", f.send(t, http.MethodPut, target+"/state",
		map[string]any{"state": "resolved"}, "bob"), http.StatusOK, "")
	requireStatus(t, "the session deletes its report", f.send(t, http.MethodDelete, target, nil, apitest.AnswersSession),
		http.StatusOK, "")
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+f.Issue+"/events", nil, "alice")
	requireStatus(t, "alice reads the issue's events", response, http.StatusOK, "")
	var events []reportEvent
	for _, event := range apitest.DecodeBody[[]reportEvent](t, response) {
		var id string
		if json.Unmarshal(event.Payload["id"], &id) == nil && id == written.ID && strings.HasPrefix(event.Type, "comment.") {
			events = append(events, event)
		}
	}
	return events
}

// reportEventTypes is each event type that reportEvents writes of the report.
var reportEventTypes = []string{"comment.created", "comment.edited", "comment.resolved", "comment.deleted"}

func TestAReportsEventsCarryItsCheckInAndDueTimeAlone(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	const marker = "Choose-the-storage-marker"
	fields := reportFields("On time.")
	fields.FromYou = []string{marker}
	seen := map[string]bool{}
	for _, event := range f.reportEvents(t, fields) {
		seen[event.Type] = true
		var mark map[string]json.RawMessage
		if err := json.Unmarshal(event.Payload["check_in_report"], &mark); err != nil || len(mark) != 2 || mark["check_in_id"] == nil || mark["due_at"] == nil {
			t.Errorf("%s carries check_in_report %s, want check_in_id and due_at alone", event.Type, event.Payload["check_in_report"])
		}
		if event.Type == "comment.deleted" && strings.Contains(string(event.Payload["check_in_report"])+string(event.Payload["body"]), marker) {
			t.Errorf("comment.deleted carries the deleted report's words: %s", event.Payload["check_in_report"])
		}
	}
	for _, want := range reportEventTypes {
		if !seen[want] {
			t.Fatalf("the issue's events of the report are %v, want %v", seen, reportEventTypes)
		}
	}
}

// A listener learns from server.started's emits_fields which build's events can carry a report.
func TestServerStartedNamesEachEventThatCarriesAReport(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	carried := map[string]bool{}
	for _, event := range f.reportEvents(t, reportFields("On time.")) {
		if event.Payload["check_in_report"] != nil {
			carried[event.Type] = true
		}
	}
	for _, want := range reportEventTypes {
		if !carried[want] {
			t.Fatalf("the report's events that carry check_in_report are %v, want %v among them", carried, reportEventTypes)
		}
	}
	for eventType := range carried {
		if field := eventType + ":check_in_report"; !slices.Contains(model.RecordEventFields, field) {
			t.Errorf("%s carries check_in_report, and server.started's emits_fields %q lacks %s", eventType, model.RecordEventFields, field)
		}
	}
}

func TestAReportsAnswersReadItsFieldsFromTheBodyTheyCarry(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	written := f.reported(t, "the report", view.ID, reportFields("On time."))
	target := "/api/v2/comments/" + written.ID
	answered := func(step string, response *httptest.ResponseRecorder) *checkInReportRead {
		t.Helper()
		requireStatus(t, step, response, http.StatusOK, "")
		got := apitest.DecodeBody[reportAnswer](t, response).CheckInReport
		if got == nil || got.CheckInID != view.ID || !got.DueAt.Equal(written.CheckInReport.DueAt) {
			t.Fatalf("%s answers check_in_report %+v, want check-in %s due %s", step, got, view.ID, written.CheckInReport.DueAt)
		}
		return got
	}
	rewritten := reportFields("Late by a day: the storage changed.")
	got := answered("the session edits its report into another", f.send(t, http.MethodPatch, target,
		map[string]any{"body": checkinreport.Text(f.Issue, rewritten, nil)}, apitest.AnswersSession))
	if got.Fields == nil || !reportsEqual(*got.Fields, rewritten) {
		t.Fatalf("the edit's answer holds the fields %+v, want the new text's %+v", got.Fields, rewritten)
	}
	if got := answered("the session adds a part of its own after its report", f.send(t, http.MethodPatch, target,
		map[string]any{"body": checkinreport.Text(f.Issue, rewritten, nil) + "\n\n**Note:** Separate work is blocked."}, apitest.AnswersSession)); got.Fields != nil {
		t.Fatalf("the edit with a part of its own answers the fields %+v, want none", got.Fields)
	}
	if got := answered("the session edits its report into plain words", f.send(t, http.MethodPatch, target,
		map[string]any{"body": "I take this back."}, apitest.AnswersSession)); got.Fields != nil {
		t.Fatalf("the edit into plain words answers the fields %+v, want none", got.Fields)
	}
	requireStatus(t, "the session edits it back", f.send(t, http.MethodPatch, target,
		map[string]any{"body": checkinreport.Text(f.Issue, rewritten, nil)}, apitest.AnswersSession), http.StatusOK, "")
	if got := answered("the session deletes its report", f.send(t, http.MethodDelete, target, nil, apitest.AnswersSession)); got.Fields != nil {
		t.Fatalf("the delete's answer holds the fields %+v, want none", got.Fields)
	}
	cut := url.QueryEscape(apitest.DatabaseClock(t, f.Database).UTC().Format(time.RFC3339Nano))
	atCut := f.send(t, http.MethodGet, "/api/v1/comments/"+written.ID+"?as_of="+cut, nil, "bob")
	requireStatus(t, "bob reads the report at a cut after its delete", atCut, http.StatusOK, "")
	if got := apitest.DecodeBody[struct {
		Comment reportAnswer `json:"comment"`
	}](t, atCut).Comment.CheckInReport; got == nil || got.CheckInID != view.ID || got.Fields != nil {
		t.Fatalf("a read at a cut after the delete holds the report %+v, want check-in %s with no fields", got, view.ID)
	}
}

func reportsEqual(a, b checkinreport.Report) bool {
	return a.Overall == b.Overall && slices.Equal(a.Finished, b.Finished) && slices.Equal(a.Doing, b.Doing) && slices.Equal(a.FromYou, b.FromYou) &&
		slices.Equal(a.Blocked, b.Blocked) && slices.Equal(a.Tasks, b.Tasks)
}

type reportFormRead struct {
	Person    string `json:"person"`
	ThreadURL string `json:"thread_url"`
	Questions []struct {
		ID   string `json:"id"`
		URL  string `json:"url"`
		Text string `json:"text"`
	} `json:"questions"`
	Tasks []struct {
		Task      string `json:"task"`
		StateFrom *struct {
			Role      string     `json:"role"`
			Attempt   int        `json:"attempt"`
			StartedAt *time.Time `json:"started_at"`
			SessionID string     `json:"session_id"`
		} `json:"state_from"`
	} `json:"tasks"`
}

func (f checkInFixture) reportForm(t *testing.T, issue string) reportFormRead {
	t.Helper()
	response := f.send(t, http.MethodGet, checkInTarget(issue)+"/check-in/report-form", nil, "alice")
	requireStatus(t, "read the report form", response, http.StatusOK, "")
	return apitest.DecodeBody[reportFormRead](t, response)
}

// TestTheReportFormListsTheTasksThatTheTimelineMarksUnderWay holds the form, and so the report's
// refusals, to the timeline's rule: a task that finished, or that did not start, is not under way.
func TestTheReportFormListsTheTasksThatTheTimelineMarksUnderWay(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.planTasks(t, f.Issue)
	daemon := apitest.DaemonSessionOf("ANS")
	for i, step := range []struct{ role, kind string }{{"planner", "planning"}, {"implementer", "implementation"}, {"reviewer", "review"}} {
		apitest.PutStepOK(t, f.Handler, f.Issue, uuid.NewString(), map[string]any{
			"actor": daemon, "task": taskWaiting, "step": i + 1, "kind": "step", "role": step.role, "type": step.kind,
			"generation": 1, "agent": "legion-" + step.role, "started_at": checkInStart.Add(time.Duration(i) * time.Minute),
			"ended_at": checkInStart.Add(time.Duration(i)*time.Minute + 30*time.Second), "result": "passed",
		})
	}
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")

	underWay := f.timelineUnderWay(t, "alice")
	form := f.reportForm(t, f.Issue)
	var listed []string
	for _, task := range form.Tasks {
		listed = append(listed, task.Task)
	}
	if !slices.Equal(underWay, []string{taskBuilding}) || !slices.Equal(listed, underWay) {
		t.Fatalf("the timeline marks %v under way and the form lists %v, want [%s] in both", underWay, listed, taskBuilding)
	}
	from := form.Tasks[0].StateFrom
	if from == nil || from.Role != "implement" || from.Attempt != 1 || from.StartedAt == nil || !from.StartedAt.Equal(checkInStart) {
		t.Fatalf("the form's task %s takes its state from %+v, want its implement run 1 that started at %s", taskBuilding, from, checkInStart)
	}

	if form.Person != "bob" {
		t.Fatalf("the form names the person %q, want the login bob while bob has no name", form.Person)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `insert into people (email, name) values ('bob', 'Pat Builder')
		on conflict (email) do update set name = excluded.name`); err != nil {
		t.Fatalf("give bob a name: %v", err)
	}
	if person := f.reportForm(t, f.Issue).Person; person != "Pat Builder" {
		t.Fatalf("the form names the person %q, want the name that people see, Pat Builder", person)
	}
	sent := buildingFields()
	sent.Tasks[0].Line = "The form works; " + taskBuilding + " is left."
	advice := f.reported(t, "a report that names a task id", view.ID, sent).Advice.CheckInReport
	if !slices.ContainsFunc(advice, func(line string) bool { return strings.Contains(line, "Pat Builder sees task names") }) {
		t.Fatalf("the report's advice does not name Pat Builder: %q", advice)
	}
}

func (f checkInFixture) timelineUnderWay(t *testing.T, who string) []string {
	t.Helper()
	response := f.send(t, http.MethodGet, checkInTarget(f.Issue)+"?include=timeline", nil, who)
	requireStatus(t, who+" reads the timeline", response, http.StatusOK, "")
	var underWay []string
	for _, task := range apitest.DecodeBody[struct {
		Timeline struct {
			Tasks []struct {
				Key      string `json:"key"`
				UnderWay bool   `json:"under_way"`
			} `json:"tasks"`
		} `json:"timeline"`
	}](t, response).Timeline.Tasks {
		if task.UnderWay {
			underWay = append(underWay, task.Key)
		}
	}
	return underWay
}

// The plan and the run of a private project's agent on a public issue are hidden from a reader who
// does not see that project. The form asks only for the lines that the report takes, so it lists no
// task that such a reader does not see under way.
func TestTheReportFormListsNoTaskThatAReaderOfTheIssueMayNotSee(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	requireStatus(t, "alice creates a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}, "alice"), http.StatusCreated, "")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	f.planTasks(t, f.Issue)
	apitest.SeedExec(t, f.Database, "a private project's agent made the plan and the run", `
		update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'private-agent', 'project', 'PRIV')
		where kind in ('plan', 'step') and attributes->>'issue' = $1`, f.Issue)
	if alice, mallory := f.timelineUnderWay(t, "alice"), f.timelineUnderWay(t, "mallory"); !slices.Equal(alice, []string{taskBuilding}) || len(mallory) != 0 {
		t.Fatalf("the timeline marks %v under way for alice and %v for mallory, want [%s] and none", alice, mallory, taskBuilding)
	}
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	if form := f.reportForm(t, f.Issue); len(form.Tasks) != 0 {
		t.Fatalf("alice's form lists %+v, want no task: mallory does not see %s", form.Tasks, taskBuilding)
	}
	wide := personTokenListing(t, f, "alice", "ANS", "PRIV")
	response := f.bearer(t, wide, http.MethodPost, checkInReportsTarget(f.Issue),
		map[string]any{"check_in_id": view.ID, "fields": reportFields("On time."), "actor": apitest.AnswersActor(apitest.AnswersSession)}, "")
	requireStatus(t, "the session reports with no line of the hidden task", response, http.StatusCreated, "")
}

// Both tasks are under way, and of the owner's three comments in the thread only the last came after
// the session's reply and has no answer: the reminder and the report form give that question, and
// the reminder's form has a line for each task.
func TestACheckInReminderCarriesTheFormWithEachTaskUnderWayAndEachQuestionNobodyAnswered(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.planTasks(t, f.Issue)
	apitest.PutStepOK(t, f.Handler, f.Issue, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf("ANS"), "task": taskWaiting, "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "agent": "legion-implementer", "started_at": checkInStart.Add(time.Minute),
	})
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	f.reply(t, thread, "Does the store keep the fields?", "bob")
	f.reply(t, thread, "It does.", apitest.AnswersSession)
	asked := f.reply(t, thread, "Will the mail go out on Friday?\nSay when.", "bob")
	f.reply(t, thread, "I read along.", "alice")

	form := f.reportForm(t, f.Issue)
	if len(form.Questions) != 1 || form.Questions[0].ID != asked || form.Questions[0].URL != "dispatch://"+f.Issue+"/comment/"+asked ||
		form.Questions[0].Text != "Will the mail go out on Friday? Say when." || form.ThreadURL != "dispatch://"+f.Issue+"/comment/"+thread {
		t.Fatalf("the report form gives the thread %q and the questions %+v, want %s and bob's one question after the session's reply", form.ThreadURL, form.Questions, asked)
	}
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	reminded := f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	want := checkins.Message(checkins.MessageInput{
		IssueKey: f.Issue, ThreadID: thread, Person: "bob", DueAt: checkInStart.Add(2 * time.Hour), Prompt: checkins.DefaultPrompt,
		Tasks:     []checkins.MessageTask{{ID: taskBuilding}, {ID: taskWaiting}},
		Questions: []checkins.Question{{ID: asked, Text: "Will the mail go out on Friday? Say when."}},
	})
	if reminded.Reminder.Message != want {
		t.Fatalf("the reminder reads\n%s\nwant\n%s", reminded.Reminder.Message, want)
	}
}

func TestACheckInsOwnThreadOpeningIsNoQuestion(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.Comment(t, map[string]any{"body": "Report on the digest here."}, "bob")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	if form := f.reportForm(t, f.Issue); len(form.Questions) != 0 {
		t.Fatalf("the report form gives the questions %+v, want none: bob's opening of the thread is where the check-in lives", form.Questions)
	}
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	first := f.recorded(t, "the first reminder", f.Issue, view.ID, apitest.AnswersSession)
	if strings.Contains(first.Reminder.Message, "nobody answered") {
		t.Fatalf("the reminder reads\n%s\nwant no question: the thread holds only bob's opening", first.Reminder.Message)
	}

	asked := f.reply(t, thread, "Does the digest go out at nine?", "bob")
	form := f.reportForm(t, f.Issue)
	if len(form.Questions) != 1 || form.Questions[0].ID != asked {
		t.Fatalf("the report form gives the questions %+v, want bob's reply %s alone", form.Questions, asked)
	}
	f.reply(t, thread, "It goes out at nine.", apitest.AnswersSession)
	if form := f.reportForm(t, f.Issue); len(form.Questions) != 0 {
		t.Fatalf("the report form gives the questions %+v after the session's reply, want none", form.Questions)
	}
}

func TestACheckInQuestionKeepsALongReplyWholeAndSaysWhereItCutsALongerOne(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.Comment(t, map[string]any{"body": "Report on the digest here."}, "bob")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	background := strings.Repeat("The digest goes to the finance team each morning. ", 20)
	f.reply(t, thread, background+"Which mailbox does it go to?", "bob")
	form := f.reportForm(t, f.Issue)
	if len(form.Questions) != 1 || form.Questions[0].Text != strings.TrimSpace(background)+" Which mailbox does it go to?" {
		t.Fatalf("the report form gives the questions %+v, want bob's whole reply of %d characters, the question at its end included",
			form.Questions, len(background)+len("Which mailbox does it go to?"))
	}
	f.reply(t, thread, "It goes to the finance mailbox.", apitest.AnswersSession)

	longer := f.reply(t, thread, strings.Repeat("The digest goes to the finance team each morning. ", 60)+"Which mailbox?", "bob")
	form = f.reportForm(t, f.Issue)
	link := "dispatch://" + f.Issue + "/comment/" + longer
	if len(form.Questions) != 1 || form.Questions[0].ID != longer {
		t.Fatalf("the report form gives the questions %+v, want bob's reply %s alone", form.Questions, longer)
	}
	text := form.Questions[0].Text
	if kept, notice, cut := strings.Cut(text, " … (cut after 2,000 characters; the whole reply: "); !cut || notice != link+")" ||
		len([]rune(kept)) > 2000 || !strings.HasPrefix(kept, "The digest goes to the finance team each morning.") {
		t.Fatalf("the report form gives the longer reply as %q, want at most 2,000 characters of it, then that it is cut, with the link %s", text, link)
	}
}

func checkInInboxFlag(t *testing.T, f checkInFixture, thread, comment string, want bool) {
	t.Helper()
	response := f.send(t, http.MethodGet, "/api/v2/me/inbox?check_ins=true&issue="+f.Issue, nil, "alice")
	requireStatus(t, "read the check-in Inbox row", response, http.StatusOK, "")
	page := apitest.DecodeBody[struct {
		Items []struct {
			Thread struct {
				ID    string `json:"thread_id"`
				Agent *struct {
					ID string `json:"id"`
				} `json:"agent_reply"`
				CheckIn *struct {
					FromYou *bool `json:"from_you"`
				} `json:"check_in"`
			} `json:"thread"`
		} `json:"items"`
	}](t, response)
	for _, item := range page.Items {
		row := item.Thread
		if row.ID != thread {
			continue
		}
		if row.Agent == nil || row.Agent.ID != comment {
			t.Errorf("agent_reply = %+v, want comment %s", row.Agent, comment)
		}
		if row.CheckIn == nil || row.CheckIn.FromYou == nil {
			t.Fatal("check-in row omits from_you")
		}
		if *row.CheckIn.FromYou != want {
			t.Errorf("from_you = %t, want %t for comment %s", *row.CheckIn.FromYou, want, comment)
		}
		return
	}
	t.Fatalf("no row for check-in thread %s in %s", thread, response.Body)
}

func TestInboxFlagFollowsReportAfterShorteningInterval(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here.")
	response := f.setCheckIn(t, f.Issue, map[string]any{
		"thread_id": thread, "session_id": apitest.AnswersSession, "interval_hours": 24,
	}, "alice")
	requireStatus(t, "turn on a daily check-in", response, http.StatusOK, "")
	checkIn := checkInOf(t, response)
	initial := reportFields("The approval is pending.")
	initial.FromYou = []string{"Approve the rollout."}
	older := f.reported(t, "write the daily report", checkIn.ID, initial)
	checkInInboxFlag(t, f, thread, older.ID, true)
	var last string
	for range 8 {
		f.clock.Set(f.clock.Now().Add(time.Second))
		last = f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
			"body":     "**Unexpected:** This is still a plain update.\n\n**From you:** Nothing.",
			"reply_to": thread,
		}, apitest.AnswersSession)
	}
	checkInInboxFlag(t, f, thread, last, true)

	f.clock.Set(f.clock.Now().Add(time.Minute))
	response = f.setCheckIn(t, f.Issue, map[string]any{"interval_hours": 1}, "alice")
	requireStatus(t, "change the check-in to hourly", response, http.StatusOK, "")
	next := reportFields("The rollout is complete.")
	next.FromYou = nil
	newest := f.reported(t, "write the hourly report", checkIn.ID, next)
	if !newest.CheckInReport.DueAt.Before(older.CheckInReport.DueAt) {
		t.Fatal("the new report's due time should precede the old one's")
	}
	checkInInboxFlag(t, f, thread, newest.ID, false)

	for _, body := range []string{
		"Still watching the rollout.",
		"**Unexpected:** Still watching the rollout.\n\n**From you:** Nothing.",
	} {
		response = f.send(t, http.MethodPatch, "/api/v2/comments/"+newest.ID,
			map[string]any{"body": body}, apitest.AnswersSession)
		requireStatus(t, "edit the hourly report into an update without a valid form", response, http.StatusOK, "")
		read := f.send(t, http.MethodGet, "/api/v2/comments/"+newest.ID, nil, "alice")
		requireStatus(t, "read the edited update", read, http.StatusOK, "")
		mark := apitest.DecodeBody[reportAnswer](t, read).CheckInReport
		if mark == nil || mark.CheckInID != checkIn.ID || mark.Fields != nil {
			t.Fatalf("want the original check-in mark and no report fields for %q, got %+v", body, mark)
		}
		checkInInboxFlag(t, f, thread, newest.ID, true)
	}
}

func TestInboxFlagReadsTheFormInAnOrdinaryComment(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here.")
	f.turnOn(t, thread, apitest.AnswersSession, "alice")
	fields := reportFields("The approval is pending.")
	fields.FromYou = []string{"Approve the rollout."}
	post := func(body string) string {
		t.Helper()
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
			"body": body, "reply_to": thread,
		}, apitest.AnswersSession)
	}
	report := post(checkinreport.Text(f.Issue, fields, nil))
	checkInInboxFlag(t, f, thread, report, true)
	f.clock.Set(f.clock.Now().Add(time.Second))
	reply := post("I am still watching the rollout.")
	checkInInboxFlag(t, f, thread, reply, true)
	for range 8 {
		f.clock.Set(f.clock.Now().Add(time.Second))
		reply = post("Doing well on the integration.")
	}
	checkInInboxFlag(t, f, thread, reply, true)
	f.clock.Set(f.clock.Now().Add(time.Second))
	refused := post("**Unexpected:** This is a plain update.\n\n**From you:** Nothing.")
	checkInInboxFlag(t, f, thread, refused, true)
	f.clock.Set(f.clock.Now().Add(time.Second))
	replaced := post("## Finished\nThe rollout went ahead.\n\n## From you\nNothing now.")
	checkInInboxFlag(t, f, thread, replaced, false)
}

func TestInboxFlagFollowsTheAgentReplyWhenReportTimesTie(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here.")
	f.turnOn(t, thread, apitest.AnswersSession, "alice")
	fields := reportFields("The same overall line.")
	fields.FromYou = nil
	body := checkinreport.Text(f.Issue, fields, nil)
	post := func() string {
		t.Helper()
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
			"body": body, "reply_to": thread,
		}, apitest.AnswersSession)
	}
	left, right := post(), post()
	newest, older := max(left, right), min(left, right)
	facts.ExecItems(t, f.Database.Pool,
		`update comments set created_at = (select created_at from comments where id = $1::uuid) where id = $2::uuid`, newest, older)
	fields.FromYou = []string{"Approve the rollout."}
	requireStatus(t, "edit the report with the greater ID", f.send(t, http.MethodPatch, "/api/v2/comments/"+newest,
		map[string]any{"body": checkinreport.Text(f.Issue, fields, nil)}, apitest.AnswersSession), http.StatusOK, "")
	checkInInboxFlag(t, f, thread, newest, true)
}

func TestHeadingShapedOrdinaryUpdatesDoNotDisplaceTheNewestUnmarkedReport(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here.")
	checkIn := f.turnOn(t, thread, apitest.AnswersSession, "alice")
	cleared := reportFields("No decision yet.")
	cleared.FromYou = nil
	older := f.reported(t, "post an older marked report without an action", checkIn.ID, cleared)
	checkInInboxFlag(t, f, thread, older.ID, false)
	post := func(body string) string {
		t.Helper()
		f.clock.Set(f.clock.Now().Add(time.Second))
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
			"body": body, "reply_to": thread,
		}, apitest.AnswersSession)
	}
	fields := reportFields("The approval is pending.")
	fields.FromYou = []string{"Approve the rollout."}
	const update = "**Notes:** Still watching the rollout.\n\n**From you:** Nothing."
	if _, parsed := checkinreport.CommentFromYou(update); parsed {
		t.Fatal("the ordinary update must not be recognized as a report")
	}
	report := post(checkinreport.Text(f.Issue, fields, nil))
	checkInInboxFlag(t, f, thread, report, true)
	for range 7 {
		report = post(update)
	}
	checkInInboxFlag(t, f, thread, report, true)
	eighth := post(update)
	read := f.send(t, http.MethodGet, "/api/v1/comments/"+thread, nil, "alice")
	requireStatus(t, "open the same thread", read, http.StatusOK, "")
	if !strings.Contains(read.Body.String(), "Approve the rollout.") {
		t.Fatal("the readable thread no longer contains the unchanged form")
	}
	checkInInboxFlag(t, f, thread, eighth, true)
	latest := eighth
	for range 12 {
		latest = post(update)
	}
	checkInInboxFlag(t, f, thread, latest, true)

	cleared.Overall = "The rollout is complete."
	latest = post(checkinreport.Text(f.Issue, cleared, nil))
	checkInInboxFlag(t, f, thread, latest, false)
	for range 9 {
		latest = post(update)
	}
	checkInInboxFlag(t, f, thread, latest, false)
}
