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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var checkInStart = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

type checkInView struct {
	ID            string            `json:"id"`
	IssueKey      string            `json:"issue_key"`
	ThreadID      string            `json:"thread_id"`
	Owner         string            `json:"owner"`
	SessionID     string            `json:"session_id"`
	SessionTitle  string            `json:"session_title"`
	State         string            `json:"state"`
	IntervalHours int               `json:"interval_hours"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at"`
	Now           time.Time         `json:"now"`
	Mark          model.CheckInMark `json:"mark"`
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
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"reminders"`
}

type checkInFixture struct {
	*testserver.AnswersFixture
	clock *clocktest.Fake
}

func newCheckInFixture(t *testing.T) checkInFixture {
	t.Helper()
	return newCheckInFixtureOn(t, checkInStart, nil)
}

// newCheckInFixtureOn is newCheckInFixture with its clocks starting at start, its outbox handing
// events to publisher (a recording one where nil) and the stand-in listener's intercepts.
func newCheckInFixtureOn(t *testing.T, start time.Time, publisher outbox.Publisher, intercepts ...func(http.ResponseWriter, *http.Request) bool) checkInFixture {
	t.Helper()
	return newCheckInFixtureServing(t, start, testserver.TestServerOptions{OutboxPublisher: publisher}, intercepts...)
}

// newCheckInFixtureServing is newCheckInFixtureOn on a server of serving.
func newCheckInFixtureServing(t *testing.T, start time.Time, serving testserver.TestServerOptions, intercepts ...func(http.ResponseWriter, *http.Request) bool) checkInFixture {
	t.Helper()
	at := clocktest.New(start)
	serving.Clock = at
	f := checkInFixture{testserver.NewAnswersFixtureServing(t, serving, intercepts...), at}
	// A check-in names a session Dispatch knows, and a write of its own makes it known.
	for _, session := range []string{apitest.AnswersSession, apitest.AnswersOther} {
		f.Credit(t, apitest.AnswersActor(session))
	}
	return f
}

func (f checkInFixture) readThread(t *testing.T, thread, as string) checkInOfThread {
	t.Helper()
	response := f.send(t, http.MethodGet, "/api/v2/comments/"+thread+"/check-in", nil, as)
	requireStatus(t, "read the thread's check-in", response, http.StatusOK, "")
	return apitest.DecodeBody[checkInOfThread](t, response)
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

const approvedDefaultPrompt = "What merged or reached production since the last check-in? Give links. How did the critical path move? " +
	"What stands in the way of the next step, and what do you do about it? What do you need, and from whom?"

func TestAPersonTurnsOnACheckInAndJoinsTheThreadRead(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")

	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	if view.ThreadID != thread || view.IssueKey != f.Issue || view.Owner != "bob" || view.SessionID != apitest.AnswersSession ||
		view.State != model.CheckInStateActive {
		t.Fatalf("the new check-in reads %+v", view)
	}
	if view.Prompt != approvedDefaultPrompt || view.IntervalHours != 2 {
		t.Fatalf("the new check-in has the prompt %q every %d hours, want the approved default prompt every 2 hours", view.Prompt, view.IntervalHours)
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
	if prompt != approvedDefaultPrompt || hours != 2 {
		t.Fatalf("the issue's settings are %q every %d hours, want the approved default prompt every 2 hours", prompt, hours)
	}
}

func TestOnlyTheOwnerChangesACheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	target := "/api/v2/comments/" + thread + "/check-in"

	for name, body := range map[string]map[string]any{
		"pause":  {"state": "paused"},
		"resume": {"state": "active"},
	} {
		requireStatus(t, "carol's "+name, f.send(t, http.MethodPut, target, body, "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
	}
	for name, body := range map[string]map[string]any{
		"agent change":            {"session_id": apitest.AnswersOther},
		"agent change and resume": {"session_id": apitest.AnswersOther, "state": "active"},
		"agent change and pause":  {"session_id": apitest.AnswersOther, "state": "paused"},
	} {
		requireStatus(t, "carol's "+name, f.send(t, http.MethodPut, target, body, "carol"), http.StatusConflict, "CHECK_IN_EXISTS")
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
		requireStatus(t, "the agent's "+write.method+" "+write.target, response, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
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
	requireStatus(t, "bob's settings once his check-in is removed", f.send(t, http.MethodPut, "/api/v2/issues/"+f.Issue+"/check-in-settings",
		map[string]any{"prompt": "Say what you did.", "interval_hours": 4}, "bob"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
}

func TestACheckInResumeStartsANewIntervalAndAnAgentChangeKeepsIt(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	target := "/api/v2/comments/" + thread + "/check-in"

	requireStatus(t, "bob's pause", f.send(t, http.MethodPut, target, map[string]any{"state": "paused"}, "bob"), http.StatusOK, "")
	f.clock.Advance(30 * time.Minute)
	resumedAt := checkInStart.Add(30 * time.Minute)
	requireStatus(t, "bob's resume", f.send(t, http.MethodPut, target, map[string]any{"state": "active"}, "bob"), http.StatusOK, "")
	if got := f.readThread(t, thread, "alice").CheckIn; got == nil || got.NextDueAt == nil || !got.NextDueAt.Equal(resumedAt.Add(2*time.Hour)) {
		t.Fatalf("after the resume at %s the check-in reads %+v, want next_due_at two hours after the resume", resumedAt, got)
	}

	f.clock.Advance(15 * time.Minute)
	requireStatus(t, "bob's agent change", f.send(t, http.MethodPut, target, map[string]any{"session_id": apitest.AnswersOther}, "bob"), http.StatusOK, "")
	got := f.readThread(t, thread, "alice").CheckIn
	if got == nil || got.SessionID != apitest.AnswersOther || got.NextDueAt == nil || !got.NextDueAt.Equal(resumedAt.Add(2*time.Hour)) {
		t.Fatalf("after the agent change the check-in reads %+v, want %s due two hours after the resume at %s", got, apitest.AnswersOther, resumedAt)
	}
}

func TestACheckInRefusesASessionDispatchDoesNotKnow(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	target := "/api/v2/comments/" + thread + "/check-in"
	const stranger = "session-no-one-has-seen"

	requireStatus(t, "a check-in for a session Dispatch does not know", f.send(t, http.MethodPut, target, map[string]any{"session_id": stranger}, "bob"),
		http.StatusBadRequest, "CHECK_IN_INPUT")
	if got := f.readThread(t, thread, "alice"); got.CheckIn != nil {
		t.Fatalf("the refused create left the check-in %+v", got.CheckIn)
	}
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "an agent change to a session Dispatch does not know", f.send(t, http.MethodPut, target, map[string]any{"session_id": stranger}, "bob"),
		http.StatusBadRequest, "CHECK_IN_INPUT")
	if got := f.readThread(t, thread, "alice").CheckIn; got == nil || got.SessionID != apitest.AnswersSession {
		t.Fatalf("after the refused agent change the check-in reads %+v, want %s", got, apitest.AnswersSession)
	}
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}
}

func TestACheckInTakesEverySessionIDEnvoyRoutes(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	const slashed, listedOnly, dotted, starred = "session-pod/answers", "session-only-listed", "session.answers", "session*answers"
	longest, tooLong := strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("s", native.NativeSessionIDMaxBytes+1)
	var listed []map[string]string
	for _, session := range []string{slashed, listedOnly, dotted, starred, longest, tooLong} {
		listed = append(listed, map[string]string{"session_id": session, "title": "", "state": "live"})
	}
	roster, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("encode the registry copy: %v", err)
	}
	apitest.SeedExec(t, f.Database, "the registry copy lists every session", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
		string(roster))
	name := func(session string) string { return session[:min(len(session), 24)] }

	for _, session := range []string{slashed, listedOnly, longest} {
		if view := f.turnOn(t, f.thread(t, "Report here, "+name(session)+"."), session, "bob"); view.SessionID != session {
			t.Fatalf("the check-in of %s names %s", name(session), name(view.SessionID))
		}
	}
	thread := f.thread(t, "Report here.")
	target := "/api/v2/comments/" + thread + "/check-in"
	for _, session := range []string{dotted, starred, tooLong} {
		requireStatus(t, "a check-in for "+name(session), f.send(t, http.MethodPut, target, map[string]any{"session_id": session}, "bob"),
			http.StatusBadRequest, "CHECK_IN_INPUT")
	}
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "an agent change to "+dotted, f.send(t, http.MethodPut, target, map[string]any{"session_id": dotted}, "bob"),
		http.StatusBadRequest, "CHECK_IN_INPUT")
	requireStatus(t, "an agent change to "+slashed, f.send(t, http.MethodPut, target, map[string]any{"session_id": slashed}, "bob"), http.StatusOK, "")
	if got := f.readThread(t, thread, "alice").CheckIn; got == nil || got.SessionID != slashed {
		t.Fatalf("after the agent change the check-in reads %+v, want %s", got, slashed)
	}
	requireStatus(t, "GET /agents/known of "+slashed, f.send(t, http.MethodGet, "/api/v1/agents/known?id="+slashed, nil, "alice"),
		http.StatusBadRequest, "INVALID_QUERY")
}

func TestTheThreadsCheckInReadGivesTheNewestRemindersOldestFirst(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	const recorded = 205
	apitest.SeedExec(t, f.Database, "record more reminders than a read answers", `
		insert into check_in_reminders (check_in_id, session_id, due_at, recorded_at, inserted_at, text, event_id)
		select $1::uuid, $2, $3::timestamptz + make_interval(hours => n), $3::timestamptz + make_interval(hours => n),
			clock_timestamp() + make_interval(secs => n), 'reminder ' || n, 0
		from generate_series(0, $4::int - 1) n`, view.ID, apitest.AnswersSession, checkInStart, recorded)

	reminders := f.readThread(t, thread, "alice").Reminders
	if len(reminders) != 200 {
		t.Fatalf("the thread read answers %d reminders of %d, want 200", len(reminders), recorded)
	}
	if first, last := reminders[0].Text, reminders[len(reminders)-1].Text; first != "reminder 5" || last != "reminder 204" {
		t.Fatalf("the thread read answers reminders %q to %q, want the newest 200, reminder 5 to reminder 204", first, last)
	}
}

func TestTheThreadsCheckInReadFailsOnTwoLiveCheckIns(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	// Only a broken index lets a thread hold two live check-ins, and a read that answers none would hide it.
	apitest.SeedExec(t, f.Database, "drop the one-per-thread index", `drop index check_ins_one_per_thread`)
	apitest.SeedExec(t, f.Database, "a second live check-in on the thread", `
		insert into check_ins (issue_key, thread_id, owner_login, session_id, state, anchor_at, created_at, updated_at)
		select issue_key, thread_id, 'carol', $2, state, anchor_at, created_at, updated_at from check_ins where id = $1::uuid`,
		view.ID, apitest.AnswersOther)

	response := f.send(t, http.MethodGet, "/api/v2/comments/"+thread+"/check-in", nil, "alice")
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), `"check_in"`) {
		t.Fatalf("the read of a thread with two live check-ins: status=%d body=%s, want 500 and no check-in", response.Code, response.Body.String())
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

func TestTheIssuesCheckInsReadTheSettingsAndTheRowsAtOneTime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	held := apitest.HoldGateRow(t, f.Database, "the check-ins", `lock table check_ins in access exclusive mode`)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/issues/"+f.Issue+"/check-ins", nil, "alice")
	}()
	apitest.WaitForLockWait(t, f.Database, "%from public.check_ins ci%", answered)
	if _, err := held.Tx.Exec(t.Context(), `update issue_check_in_settings set prompt = 'Say what merged.', interval_hours = 4 where issue_key = $1`, f.Issue); err != nil {
		t.Fatalf("change the settings while the read waits: %v", err)
	}
	held.Commit(t)
	response := <-answered
	requireStatus(t, "the issue's check-ins", response, http.StatusOK, "")
	got := apitest.DecodeBody[checkInsOfIssue](t, response)
	if got.Settings == nil || len(got.CheckIns) != 1 || got.CheckIns[0].Prompt != got.Settings.Prompt || got.CheckIns[0].IntervalHours != got.Settings.IntervalHours {
		t.Fatalf("one answer reads the settings and the check-ins of two times: %s", response.Body.String())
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
