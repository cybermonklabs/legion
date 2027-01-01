//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func members(t *testing.T, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	return apitest.DecodeBody[map[string]json.RawMessage](t, response)
}

func TestAPatchOfCheckInTurnsOnChangesAndRemovesTheIssuesCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")

	turned := f.setCheckIn(t, f.Issue, map[string]any{"thread_id": thread, "session_id": apitest.AnswersSession}, "bob")
	requireStatus(t, "bob turns the check-in on", turned, http.StatusOK, "")
	view := checkInOf(t, turned)
	if view.IssueKey != f.Issue || view.ThreadID != thread || view.Owner != "bob" || view.State != model.CheckInStateActive ||
		view.NextDueAt == nil || !view.NextDueAt.Equal(checkInStart.Add(2*time.Hour)) || !view.Now.Equal(checkInStart) {
		t.Fatalf("the turn-on answers %s, want the issue %s with bob's active check-in of thread %s due at 11:00", turned.Body, f.Issue, thread)
	}
	if answer := members(t, turned); answer["title"] == nil || answer["check_in_reminder"] != nil {
		t.Fatalf("the turn-on answers %s, want the issue's own fields and no check_in_reminder", turned.Body)
	}

	changed := f.setCheckIn(t, f.Issue, map[string]any{"prompt": "What merged?", "interval_hours": 4}, "bob")
	requireStatus(t, "bob changes the prompt and the interval", changed, http.StatusOK, "")
	if got := checkInOf(t, changed); got.ID != view.ID || got.Prompt != "What merged?" || got.IntervalHours != 4 {
		t.Fatalf("the change answers %+v, want check-in %s with the new prompt every 4 hours", got, view.ID)
	}

	removed := f.setCheckIn(t, f.Issue, nil, "bob")
	requireStatus(t, "bob removes the check-in", removed, http.StatusOK, "")
	if got := members(t, removed); string(got["check_in"]) != "null" || got["key"] == nil {
		t.Fatalf("the removal answers %s, want the issue with check_in null", removed.Body)
	}
	if state := f.Count(t, `select count(*) from check_ins where id = $1::uuid and state = 'removed'`, view.ID); state != 1 {
		t.Fatalf("check-in %s is stored as removed %d times, want once", view.ID, state)
	}
	if last := f.lastChange(t, "the removal"); last.Change != model.CheckInChangeRemoved || last.CheckInID != view.ID {
		t.Fatalf("the removal appended %+v, want change removed of %s", last, view.ID)
	}
	before := len(f.changes(t))
	again := f.setCheckIn(t, f.Issue, nil, "bob")
	requireStatus(t, "bob removes the check-in again", again, http.StatusOK, "")
	if got := members(t, again); string(got["check_in"]) != "null" {
		t.Fatalf("a removal where none is left answers %s, want check_in null", again.Body)
	}
	if after := len(f.changes(t)); after != before {
		t.Fatalf("a removal where none is left appended %d check_in.changed events, want none", after-before)
	}
}

func TestAPatchOfCheckInReminderRecordsTheDueReminderAndGivesItAgain(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.clock.Set(checkInStart.Add(123456789 * time.Nanosecond))
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	due := *view.NextDueAt
	if due.Nanosecond()%int(time.Millisecond) == 0 {
		t.Fatalf("the check-in is due at %s, want a due time that holds microseconds", due.Format(time.RFC3339Nano))
	}

	f.clock.Set(due.Add(-time.Minute))
	early := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due)
	requireStatus(t, "a record a minute before the due time", early, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if got := apitest.DecodeBody[notDueRefusal](t, early); !got.DueAt.Equal(due) || !got.Now.Equal(due.Add(-time.Minute)) {
		t.Fatalf("the early record names due_at %s and now %s, want %s and a minute before", got.DueAt, got.Now, due)
	}

	f.clock.Set(due.Add(time.Minute))
	truncated := due.Truncate(time.Millisecond)
	requireStatus(t, "a record of the due time without its microseconds", f.recordAtAs(t, "agent-token", f.Issue, view.ID,
		apitest.AnswersSession, "", truncated), http.StatusConflict, "CHECK_IN_NOT_DUE")
	sent := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due.In(time.FixedZone("east", 2*60*60)))
	requireStatus(t, "a record of the due time, written in another zone", sent, http.StatusOK, "")
	recorded := recordedOf(t, sent)
	if !recorded.Reminder.DueAt.Equal(due) || !recorded.Reminder.RecordedAt.Equal(due.Add(time.Minute).Truncate(time.Microsecond)) ||
		recorded.Reminder.Message != reminderMessage(f.Issue, view.ThreadID, approvedDefaultPrompt) || recorded.CheckIn.ID != view.ID {
		t.Fatalf("the record answers %s, want the reminder due %s", sent.Body, due.Format(time.RFC3339Nano))
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders, want one", rows)
	}

	requireStatus(t, "bob changes the prompt", f.setCheckIn(t, f.Issue, map[string]any{"prompt": "A later prompt."}, "bob"), http.StatusOK, "")
	repeat := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due)
	requireStatus(t, "the same record again, after a lost answer", repeat, http.StatusOK, "")
	again := recordedOf(t, repeat)
	if again.Reminder != recorded.Reminder {
		t.Fatalf("the repeat gives the reminder %+v, want the recorded %+v", again.Reminder, recorded.Reminder)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the repeat left %d reminders, want one", rows)
	}

	next := *again.CheckIn.NextDueAt
	stale := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due.Add(-2*time.Hour))
	requireStatus(t, "a record of a due time that is neither due nor recorded", stale, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if got := apitest.DecodeBody[notDueRefusal](t, stale); !got.DueAt.Equal(next) {
		t.Fatalf("the refusal names due_at %s, want the next due time %s", got.DueAt, next)
	}
}

func TestAPartOfAnIssueGoesAloneInItsBodyWithActorAtMost(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	beside := checkInBody(map[string]any{"thread_id": thread, "session_id": apitest.AnswersSession})
	beside["title"] = "A new title"
	refused := f.send(t, http.MethodPatch, checkInTarget(f.Issue), beside, "bob")
	requireStatus(t, "check_in beside title", refused, http.StatusBadRequest, "INVALID_BODY")
	if !strings.Contains(refused.Body.String(), "title") {
		t.Fatalf("the refusal %s does not name title", refused.Body)
	}
	if rows := f.Count(t, `select count(*) from check_ins`); rows != 0 {
		t.Fatalf("the refused write left %d check-ins", rows)
	}
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")

	reminder := reminderBody(view.ID, *view.NextDueAt)
	reminder["status"] = "done"
	reminder["actor"] = apitest.AnswersActor(apitest.AnswersSession)
	f.clock.Set(*view.NextDueAt)
	refused = f.bearer(t, "agent-token", http.MethodPatch, checkInTarget(f.Issue), reminder, "")
	requireStatus(t, "check_in_reminder beside status", refused, http.StatusBadRequest, "INVALID_BODY")
	if !strings.Contains(refused.Body.String(), "status") {
		t.Fatalf("the refusal %s does not name status", refused.Body)
	}
	both := checkInBody(map[string]any{"prompt": "What merged?"})
	both["check_in_reminder"] = reminder["check_in_reminder"]
	requireStatus(t, "check_in beside check_in_reminder", f.send(t, http.MethodPatch, checkInTarget(f.Issue), both, "bob"),
		http.StatusBadRequest, "INVALID_BODY")
	if rows := f.reminderEvents(t, view.ID); rows != 0 {
		t.Fatalf("the refused writes left %d reminders", rows)
	}
	f.recorded(t, "the reminder with actor alone beside it", f.Issue, view.ID, apitest.AnswersSession)
}

func TestTheIssueReadGivesItsCheckInAndRemindersOnlyWhenIncluded(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	plain := f.send(t, http.MethodGet, checkInTarget(f.Issue)+"?include=check_in", nil, "alice")
	requireStatus(t, "read an issue with no check-in", plain, http.StatusOK, "")
	if got, present := members(t, plain)["check_in"]; !present || string(got) != "null" {
		t.Fatalf("an issue with no check-in reads %s, want the member check_in, null", plain.Body)
	}
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	without := f.send(t, http.MethodGet, checkInTarget(f.Issue), nil, "alice")
	requireStatus(t, "read the issue without include", without, http.StatusOK, "")
	if got := members(t, without); got["check_in"] != nil || got["check_in_reminders"] != nil {
		t.Fatalf("the read without include holds %s", without.Body)
	}
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.ID != view.ID || got.SessionID != apitest.AnswersSession {
		t.Fatalf("the read with include=check_in holds %+v, want check-in %s", got, view.ID)
	}
	if got := f.readReminders(t, f.Issue, "alice"); got == nil || len(got) != 0 {
		t.Fatalf("the reminders before any record read %+v, want []", got)
	}
	f.clock.Set(*view.NextDueAt)
	f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "bob removes the check-in", f.setCheckIn(t, f.Issue, nil, "bob"), http.StatusOK, "")
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got != nil {
		t.Fatalf("the removed check-in still reads %+v", got)
	}
	if got := f.readReminders(t, f.Issue, "alice"); len(got) != 1 || got[0].ThreadID != view.ThreadID || got[0].Text != approvedDefaultPrompt {
		t.Fatalf("the reminders of the removed check-in read %+v, want the one recorded", got)
	}
	atACut := f.send(t, http.MethodGet, checkInTarget(f.Issue)+"?include=check_in&as_of="+f.clock.Now().Format(time.RFC3339), nil, "alice")
	requireStatus(t, "include=check_in at a cut", atACut, http.StatusBadRequest, "AS_OF_NOT_SERVED")
}

func TestTheIssueListFiltersBySessionAndKeepsPausedCheckInsAndClosedIssues(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	active := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	paused := f.secondIssue(t, "Paint the north fence")
	pausedView := f.turnOn(t, f.threadOn(t, paused, "Report here too."), apitest.AnswersSession, "bob")
	requireStatus(t, "bob pauses the second check-in", f.setCheckIn(t, paused, map[string]any{"state": "paused"}, "bob"), http.StatusOK, "")
	closed := f.secondIssue(t, "Tune the grand piano")
	closedView := f.turnOn(t, f.threadOn(t, closed, "Report here as well."), apitest.AnswersSession, "bob")
	f.setIssueStatus(t, closed, "done")
	other := f.secondIssue(t, "Plant tomatoes in spring")
	f.turnOn(t, f.threadOn(t, other, "Report here, other."), apitest.AnswersOther, "bob")
	none := f.secondIssue(t, "Recycle old batteries")

	listed := f.listOf(t, apitest.AnswersSession)
	got := map[string]sessionCheckIn{}
	for _, checkIn := range listed.CheckIns {
		got[checkIn.IssueKey] = checkIn
	}
	if len(got) != 3 || got[f.Issue].ID != active.ID || got[paused].ID != pausedView.ID || got[paused].State != model.CheckInStatePaused ||
		got[closed].ID != closedView.ID || got[closed].IssueOpen || got[closed].NextDueAt != nil {
		t.Fatalf("the list of %s's check-ins holds %+v, want the active, the paused and the closed issue's", apitest.AnswersSession, listed.CheckIns)
	}

	filtered := f.send(t, http.MethodGet, "/api/v2/issues?check_in="+apitest.AnswersOther, nil, "alice")
	requireStatus(t, "the filter alone", filtered, http.StatusOK, "")
	if body := filtered.Body.String(); !strings.Contains(body, `"`+other+`"`) || strings.Contains(body, `"check_in"`) || strings.Contains(body, `"`+f.Issue+`"`) {
		t.Fatalf("the filter alone lists %s, want %s alone with no check_in member", body, other)
	}
	included := f.send(t, http.MethodGet, "/api/v2/issues?include=check_in", nil, "alice")
	requireStatus(t, "the include alone", included, http.StatusOK, "")
	items := apitest.DecodeBody[struct {
		Items []map[string]json.RawMessage `json:"items"`
	}](t, included).Items
	seen := false
	for _, item := range items {
		var key string
		if err := json.Unmarshal(item["key"], &key); err != nil {
			t.Fatalf("decode a listed key: %v", err)
		}
		if key == none {
			seen = true
			if string(item["check_in"]) != "null" {
				t.Fatalf("the issue with no check-in lists check_in %s, want null", item["check_in"])
			}
		}
	}
	if !seen {
		t.Fatalf("the include alone does not list %s: %s", none, included.Body)
	}
	for _, refused := range []struct{ target, code string }{
		{"/api/v2/issues?check_in=a:b", "INVALID_QUERY"},
		{"/api/v2/issues?check_in=" + apitest.AnswersSession + "&changed_after=0", "INVALID_QUERY"},
		{"/api/v2/issues?check_in=" + apitest.AnswersSession + "&as_of=" + f.clock.Now().Format(time.RFC3339), "AS_OF_NOT_SERVED"},
	} {
		requireStatus(t, refused.target, f.send(t, http.MethodGet, refused.target, nil, "alice"), http.StatusBadRequest, refused.code)
	}
}
