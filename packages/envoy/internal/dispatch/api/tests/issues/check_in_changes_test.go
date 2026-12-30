//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var checkInStart = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

type checkInView struct {
	ID            string        `json:"id"`
	IssueKey      string        `json:"issue_key"`
	ThreadID      string        `json:"thread_id"`
	Owner         string        `json:"owner"`
	SessionID     string        `json:"session_id"`
	SessionTitle  string        `json:"session_title"`
	State         string        `json:"state"`
	IntervalHours int           `json:"interval_hours"`
	Prompt        string        `json:"prompt"`
	NextDueAt     *time.Time    `json:"next_due_at"`
	Now           time.Time     `json:"now"`
	Mark          checkins.Mark `json:"mark"`
}

type checkInSettings struct {
	Prompt        string `json:"prompt"`
	IntervalHours int    `json:"interval_hours"`
}

type checkInsOfIssue struct {
	Settings *checkInSettings `json:"settings"`
	CheckIns []checkInView    `json:"check_ins"`
}

type checkInOfThread struct {
	CheckIn   *checkInView     `json:"check_in"`
	Settings  *checkInSettings `json:"settings"`
	Reminders []struct {
		ID string `json:"id"`
	} `json:"reminders"`
}

type checkInFixture struct {
	*testserver.AnswersFixture
}

func newCheckInFixture(t *testing.T) checkInFixture {
	t.Helper()
	return checkInFixture{testserver.NewAnswersFixtureWith(t, clocktest.New(checkInStart), nil)}
}

func (f checkInFixture) send(t *testing.T, method, target string, body map[string]any, as string) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil && method != http.MethodGet {
		body = map[string]any{}
	}
	if strings.HasPrefix(as, "session-") {
		body["actor"] = apitest.AnswersActor(as)
		return apitest.SessionRequest(t, f.Handler, method, target, body)
	}
	if body == nil {
		return apitest.DispatchRequest(t, f.Handler, method, target, nil, as)
	}
	return apitest.DispatchRequest(t, f.Handler, method, target, body, as)
}

func (f checkInFixture) thread(t *testing.T, body string) string {
	t.Helper()
	return f.Comment(t, map[string]any{"body": body}, "alice")
}

func (f checkInFixture) turnOn(t *testing.T, thread, session, as string) checkInView {
	t.Helper()
	response := f.send(t, http.MethodPut, "/api/v2/comments/"+thread+"/check-in", map[string]any{"session_id": session}, as)
	requireStatus(t, "turn on a check-in", response, http.StatusCreated, "")
	return apitest.DecodeBody[checkInView](t, response)
}

func (f checkInFixture) changes(t *testing.T) []model.CheckInChangedPayload {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `select payload from events where type = $1 and issue_key = $2 order by id`, model.CheckInChanged, f.Issue)
	if err != nil {
		t.Fatalf("read the check_in.changed events: %v", err)
	}
	defer rows.Close()
	var changes []model.CheckInChangedPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a check_in.changed event: %v", err)
		}
		var payload model.CheckInChangedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode a check_in.changed event %s: %v", raw, err)
		}
		changes = append(changes, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check_in.changed events: %v", err)
	}
	return changes
}

func requireStatus(t *testing.T, step string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", step, response.Code, response.Body.String(), status)
	}
	if code != "" {
		if got := apitest.RefusalCode(response.Body.Bytes()); got != code {
			t.Fatalf("%s: code=%q body=%s, want %s", step, got, response.Body.String(), code)
		}
	}
}

func TestAPersonTurnsOnACheckInAndJoinsTheThreadRead(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")

	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	if view.ThreadID != thread || view.IssueKey != f.Issue || view.Owner != "bob" || view.SessionID != apitest.AnswersSession ||
		view.State != model.CheckInStateActive {
		t.Fatalf("the new check-in reads %+v", view)
	}
	if view.Prompt != checkins.DefaultPrompt || view.IntervalHours != checkins.DefaultIntervalHours {
		t.Fatalf("the new check-in has the prompt %q every %d hours, want the default prompt every %d hours", view.Prompt, view.IntervalHours, checkins.DefaultIntervalHours)
	}
	if !view.Now.Equal(checkInStart) || view.NextDueAt == nil || !view.NextDueAt.Equal(checkInStart.Add(2*time.Hour)) {
		t.Fatalf("the new check-in reads now %s and next due %v, want %s and two hours later", view.Now, view.NextDueAt, checkInStart)
	}
	changes := f.changes(t)
	if len(changes) != 1 || changes[0].Change != model.CheckInChangeCreated || changes[0].CheckInID != view.ID ||
		changes[0].SessionID != apitest.AnswersSession || changes[0].ThreadID != thread || changes[0].State != model.CheckInStateActive {
		t.Fatalf("the create wrote the check_in.changed events %+v, want one with change created", changes)
	}
	var unread bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select unread from user_threads where login = 'bob' and thread_id = $1`, thread).Scan(&unread); err != nil {
		t.Fatalf("read bob's place in the thread: %v", err)
	}
	if unread {
		t.Fatal("the owner's thread is unread after the create")
	}
	var prompt string
	var hours int
	if err := f.Database.Pool.QueryRow(t.Context(), `select prompt, interval_hours from issue_check_in_settings where issue_key = $1`, f.Issue).Scan(&prompt, &hours); err != nil {
		t.Fatalf("read the issue's check-in settings: %v", err)
	}
	if prompt != checkins.DefaultPrompt || hours != 2 {
		t.Fatalf("the issue's settings are %q every %d hours, want the default prompt every 2 hours", prompt, hours)
	}
}

func TestOnlyTheOwnerChangesACheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	target := "/api/v2/comments/" + thread + "/check-in"

	for name, body := range map[string]map[string]any{
		"pause":        {"state": "paused"},
		"agent change": {"session_id": apitest.AnswersOther, "state": "active"},
	} {
		requireStatus(t, "carol's "+name, f.send(t, http.MethodPut, target, body, "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
	}
	requireStatus(t, "carol's delete", f.send(t, http.MethodDelete, target, nil, "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
	requireStatus(t, "carol's settings", f.send(t, http.MethodPut, "/api/v2/issues/"+f.Issue+"/check-in-settings",
		map[string]any{"prompt": "Say what you did.", "interval_hours": 4}, "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")

	other := f.thread(t, "Another thread.")
	for _, write := range []struct{ method, target string }{
		{http.MethodPut, "/api/v2/comments/" + other + "/check-in"},
		{http.MethodPut, target},
		{http.MethodDelete, target},
		{http.MethodPut, "/api/v2/issues/" + f.Issue + "/check-in-settings"},
	} {
		body := map[string]any{"session_id": apitest.AnswersSession}
		if strings.HasSuffix(write.target, "check-in-settings") {
			body = map[string]any{"prompt": "Say what you did.", "interval_hours": 4}
		}
		response := f.send(t, write.method, write.target, body, apitest.AnswersSession)
		if response.Code != http.StatusForbidden {
			t.Errorf("the agent's %s %s: status=%d body=%s, want 403", write.method, write.target, response.Code, response.Body.String())
		}
	}
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}

	paused := f.send(t, http.MethodPut, target, map[string]any{"state": "paused"}, "bob")
	requireStatus(t, "bob's pause", paused, http.StatusOK, "")
	if view := apitest.DecodeBody[checkInView](t, paused); view.State != model.CheckInStatePaused || view.NextDueAt != nil || view.Mark.Kind != "paused" {
		t.Fatalf("the paused check-in reads %+v", view)
	}
	moved := f.send(t, http.MethodPut, target, map[string]any{"session_id": apitest.AnswersOther}, "bob")
	requireStatus(t, "bob's agent change", moved, http.StatusOK, "")
	changes := f.changes(t)
	if last := changes[len(changes)-1]; last.Change != model.CheckInChangeAgent || last.SessionID != apitest.AnswersOther || last.PreviousSessionID != apitest.AnswersSession {
		t.Fatalf("the agent change wrote %+v", last)
	}
	requireStatus(t, "bob's delete", f.send(t, http.MethodDelete, target, nil, "bob"), http.StatusOK, "")
	changes = f.changes(t)
	if last := changes[len(changes)-1]; last.Change != model.CheckInChangeRemoved || last.State != model.CheckInStateRemoved {
		t.Fatalf("the delete wrote %+v", last)
	}
}

func TestAThreadHasOneCheckInAtATime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	target := "/api/v2/comments/" + thread + "/check-in"
	f.turnOn(t, thread, apitest.AnswersSession, "bob")

	requireStatus(t, "carol's second create", f.send(t, http.MethodPut, target, map[string]any{"session_id": apitest.AnswersOther}, "carol"),
		http.StatusConflict, "CHECK_IN_EXISTS")
	requireStatus(t, "bob's delete", f.send(t, http.MethodDelete, target, nil, "bob"), http.StatusOK, "")
	requireStatus(t, "a second delete", f.send(t, http.MethodDelete, target, nil, "bob"), http.StatusNotFound, "CHECK_IN_NOT_FOUND")
	view := f.turnOn(t, thread, apitest.AnswersOther, "carol")
	if view.Owner != "carol" || view.SessionID != apitest.AnswersOther {
		t.Fatalf("the create after the delete reads %+v", view)
	}
}

func TestACheckInRefusesAnAskThreadAndABadInterval(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which store?")
	reply := f.Comment(t, map[string]any{"body": "Postgres, I think.", "ask_id": ask}, "alice")
	requireStatus(t, "a check-in on an ask's thread", f.send(t, http.MethodPut, "/api/v2/comments/"+reply+"/check-in",
		map[string]any{"session_id": apitest.AnswersSession}, "bob"), http.StatusBadRequest, "CHECK_IN_THREAD_KIND")

	thread := f.thread(t, "Report here on the hour.")
	requireStatus(t, "a check-in every 3 hours", f.send(t, http.MethodPut, "/api/v2/comments/"+thread+"/check-in",
		map[string]any{"session_id": apitest.AnswersSession, "interval_hours": 3}, "bob"), http.StatusBadRequest, "CHECK_IN_INPUT")
	requireStatus(t, "a check-in with no session", f.send(t, http.MethodPut, "/api/v2/comments/"+thread+"/check-in",
		map[string]any{}, "bob"), http.StatusBadRequest, "CHECK_IN_INPUT")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "settings every 3 hours", f.send(t, http.MethodPut, "/api/v2/issues/"+f.Issue+"/check-in-settings",
		map[string]any{"prompt": "Say what you did.", "interval_hours": 3}, "bob"), http.StatusBadRequest, "CHECK_IN_INPUT")
	requireStatus(t, "a prompt on a check-in that exists", f.send(t, http.MethodPut, "/api/v2/comments/"+thread+"/check-in",
		map[string]any{"prompt": "Say what you did."}, "bob"), http.StatusBadRequest, "CHECK_IN_INPUT")
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}
}

func TestTheIssueSettingsMoveEveryCheckInOfTheIssue(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	first, second := f.thread(t, "Report here on the hour."), f.thread(t, "And here.")
	f.turnOn(t, first, apitest.AnswersSession, "bob")
	f.turnOn(t, second, apitest.AnswersOther, "carol")

	const prompt = "Say what merged, with links."
	changed := f.send(t, http.MethodPut, "/api/v2/issues/"+f.Issue+"/check-in-settings", map[string]any{"prompt": prompt, "interval_hours": 4}, "carol")
	requireStatus(t, "carol's settings", changed, http.StatusOK, "")
	if settings := apitest.DecodeBody[checkInSettings](t, changed); settings.Prompt != prompt || settings.IntervalHours != 4 {
		t.Fatalf("the settings answer %+v", settings)
	}
	settingsChanges := map[string]bool{}
	for _, change := range f.changes(t) {
		if change.Change == model.CheckInChangeSettings {
			settingsChanges[change.ThreadID] = true
		}
	}
	if len(settingsChanges) != 2 || !settingsChanges[first] || !settingsChanges[second] {
		t.Fatalf("the settings change wrote change settings for the threads %v, want %s and %s", settingsChanges, first, second)
	}
	listed := f.send(t, http.MethodGet, "/api/v2/issues/"+f.Issue+"/check-ins", nil, "alice")
	requireStatus(t, "the issue's check-ins", listed, http.StatusOK, "")
	got := apitest.DecodeBody[checkInsOfIssue](t, listed)
	if got.Settings == nil || got.Settings.Prompt != prompt || got.Settings.IntervalHours != 4 || len(got.CheckIns) != 2 {
		t.Fatalf("the issue's check-ins read %+v", got)
	}
	for _, view := range got.CheckIns {
		if view.Prompt != prompt || view.IntervalHours != 4 || view.NextDueAt == nil || !view.NextDueAt.Equal(checkInStart.Add(4*time.Hour)) {
			t.Errorf("the check-in of %s reads %+v, want the new prompt, every 4 hours from its start", view.ThreadID, view)
		}
	}
}

const checkInOutsider = "check-in-outsider@example.com"

// noGateHandler serves one route with the framework's sight check off, so a test sees whether the
// handler holds a hidden row by itself.
func noGateHandler(t *testing.T, f checkInFixture, method, pattern string) http.Handler {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(f.Served) {
		if route.Method != method || route.Pattern != pattern {
			continue
		}
		route.Sight = core.SightFilteredForTest
		if route.IDs != nil && api.ServerHeldByTheHiddenTargetCheckForTest(f.Served, route) {
			ids := *route.IDs
			ids.Kind = ""
			route.IDs = &ids
		}
		if api.ServerHeldByTheHiddenTargetCheckForTest(f.Served, route) {
			t.Fatalf("the hidden-target check still holds %s %s", method, pattern)
		}
		mux := http.NewServeMux()
		mux.Handle(method+" "+pattern, api.ServerRouteHandlerForTest(f.Served, route))
		return mux
	}
	t.Fatalf("the server mounts no %s %s", method, pattern)
	return nil
}

func TestAReaderWhoCannotSeeAThreadDoesNotSeeItsCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	testserver.SeedMember(t, f.Database, f.Deps, checkInOutsider, "restricted", "")

	visible := f.send(t, http.MethodGet, "/api/v2/comments/"+thread+"/check-in", nil, "alice")
	requireStatus(t, "alice's read of the thread's check-in", visible, http.StatusOK, "")
	if got := apitest.DecodeBody[checkInOfThread](t, visible); got.CheckIn == nil || got.Settings == nil || got.Reminders == nil {
		t.Fatalf("alice reads the thread's check-in as %s", visible.Body.String())
	}
	reads := map[string]http.Handler{
		"the route":                  f.Handler,
		"the handler with no gate":   noGateHandler(t, f, http.MethodGet, "/api/v2/comments/{id}/check-in"),
		"the list route":             f.Handler,
		"the list handler (no gate)": noGateHandler(t, f, http.MethodGet, "/api/v2/issues/{key}/check-ins"),
	}
	for name, handler := range reads {
		target, code := "/api/v2/comments/"+thread+"/check-in", "COMMENT_NOT_FOUND"
		if strings.HasPrefix(name, "the list") {
			target, code = "/api/v2/issues/"+f.Issue+"/check-ins", "ISSUE_NOT_FOUND"
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, checkInOutsider)
		if response.Code != http.StatusNotFound || apitest.RefusalCode(response.Body.Bytes()) != code {
			t.Errorf("%s answers the outsider %d %s, want 404 %s", name, response.Code, response.Body.String(), code)
		}
		if strings.Contains(response.Body.String(), apitest.AnswersSession) {
			t.Errorf("%s names the check-in's session to the outsider: %s", name, response.Body.String())
		}
	}
}
