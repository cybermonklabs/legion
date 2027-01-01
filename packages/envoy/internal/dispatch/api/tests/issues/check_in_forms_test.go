//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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

func TestARemindersAnswerSaysWhetherAnEarlierRequestRecordedIt(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	due := *view.NextDueAt
	f.clock.Set(due.Add(time.Minute))
	record := func(step, key string, repeated, replayed bool) recordedReminder {
		t.Helper()
		response := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, key, due)
		requireStatus(t, step, response, http.StatusOK, "")
		got := recordedOf(t, response)
		if got.Reminder.Repeated == nil || *got.Reminder.Repeated != repeated || apitest.Replayed(response) != replayed {
			t.Fatalf("%s answers %s replayed=%t, want repeated %t replayed=%t", step, response.Body, apitest.Replayed(response), repeated, replayed)
		}
		if rows := f.reminderEvents(t, view.ID); rows != 1 {
			t.Fatalf("after %s the check-in holds %d reminders, want one", step, rows)
		}
		return got
	}
	first := record("the first process's record", "first-process", false, false)
	second := record("the second process's record of the same due time", "second-process", true, false)
	kept := record("the first process's record again under its own key", "first-process", false, true)
	if second.Reminder.ID != first.Reminder.ID || kept.Reminder.ID != first.Reminder.ID {
		t.Fatalf("the records give reminders %s, %s and %s, want one", first.Reminder.ID, second.Reminder.ID, kept.Reminder.ID)
	}

	requireStatus(t, "bob pauses the check-in", f.setCheckIn(t, f.Issue, map[string]any{"state": "paused"}, "bob"), http.StatusOK, "")
	paused := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "first-process", due)
	requireStatus(t, "the first process's key after the pause", paused, http.StatusConflict, "CHECK_IN_PAUSED")
	if apitest.Replayed(paused) {
		t.Fatalf("the paused check-in replayed the kept reminder: %s", paused.Body)
	}
}

func TestAHiddenIssueAnswersEveryCheckInBodyAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	due := view.NextDueAt.Format(time.RFC3339Nano)
	reminder := map[string]any{"check_in_id": view.ID, "due_at": due}
	absent := apitest.NextIssueKey(t, f.Database, "ANS")
	for _, body := range []map[string]any{
		{"check_in": map[string]any{"thread_id": thread, "session_id": apitest.AnswersSession}},
		{"check_in": map[string]any{"state": "paused"}},
		{"check_in": nil},
		{"check_in": 5},
		{"check_in": "paused"},
		{"check_in": map[string]any{"interval_hours": 3}},
		{"check_in": map[string]any{"prompt": ""}},
		{"check_in": map[string]any{"thread_id": "not-a-thread"}},
		{"check_in": map[string]any{"colour": "red"}},
		{"check_in": map[string]any{"state": "paused"}, "title": "Another title"},
		{"check_in": map[string]any{"state": "paused"}, "Check_In": nil},
		{"check_in": map[string]any{"state": "paused"}, "check_in_reminder": reminder},
		{"check_in_reminder": reminder},
		{"check_in_reminder": nil},
		{"check_in_reminder": map[string]any{"check_in_id": view.ID}},
		{"check_in_reminder": map[string]any{"due_at": due}},
		{"check_in_reminder": map[string]any{"check_in_id": "not-a-check-in", "due_at": "yesterday"}},
		{"check_in_reminder": []any{}},
	} {
		sent, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		hidden := f.send(t, http.MethodPatch, checkInTarget(f.Issue), body, "mallory")
		missing := f.send(t, http.MethodPatch, checkInTarget(absent), body, "mallory")
		requireStatus(t, "mallory sends "+string(sent)+" to the hidden issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
		if shown, unknown := strings.ReplaceAll(hidden.Body.String(), f.Issue, "{key}"), strings.ReplaceAll(missing.Body.String(), absent, "{key}"); hidden.Code != missing.Code || shown != unknown {
			t.Errorf("mallory's %s answers %d %s on the hidden issue and %d %s on a missing one, want the same", sent, hidden.Code, shown, missing.Code, unknown)
		}
	}
	if got := f.issueCheckIn(t, f.Issue, thread); got.State != "active" || f.reminderEvents(t, view.ID) != 0 {
		t.Fatalf("mallory's writes left the check-in %+v with %d reminders, want it active with none", got, f.reminderEvents(t, view.ID))
	}
}

func TestAReminderRepeatAfterEachChangeOfTheCheckIn(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name   string
		change func(f checkInFixture, t *testing.T, view checkInView)
		status int
		code   string
	}{
		{"the interval changes", func(f checkInFixture, t *testing.T, _ checkInView) {
			requireStatus(t, "bob sets four hours", f.setCheckIn(t, f.Issue, map[string]any{"interval_hours": 4}, "bob"), http.StatusOK, "")
		}, http.StatusOK, ""},
		{"the check-in is paused", func(f checkInFixture, t *testing.T, _ checkInView) {
			requireStatus(t, "bob pauses", f.setCheckIn(t, f.Issue, map[string]any{"state": "paused"}, "bob"), http.StatusOK, "")
		}, http.StatusConflict, "CHECK_IN_PAUSED"},
		{"the check-in is paused and resumed", func(f checkInFixture, t *testing.T, _ checkInView) {
			requireStatus(t, "bob pauses", f.setCheckIn(t, f.Issue, map[string]any{"state": "paused"}, "bob"), http.StatusOK, "")
			requireStatus(t, "bob resumes", f.setCheckIn(t, f.Issue, map[string]any{"state": "active"}, "bob"), http.StatusOK, "")
		}, http.StatusOK, ""},
		{"the check-in moves to another thread", func(f checkInFixture, t *testing.T, _ checkInView) {
			moved := f.setCheckIn(t, f.Issue, map[string]any{"thread_id": f.thread(t, "Report here from now on.")}, "bob")
			requireStatus(t, "bob moves the check-in", moved, http.StatusOK, "")
		}, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"the check-in names another session", func(f checkInFixture, t *testing.T, _ checkInView) {
			requireStatus(t, "bob names another session", f.setCheckIn(t, f.Issue, map[string]any{"session_id": apitest.AnswersOther}, "bob"), http.StatusOK, "")
		}, http.StatusForbidden, "CHECK_IN_OTHER_SESSION"},
		{"the check-in is removed", func(f checkInFixture, t *testing.T, _ checkInView) {
			requireStatus(t, "bob removes the check-in", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(nil), "bob"), http.StatusOK, "")
		}, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"the issue is closed", func(f checkInFixture, t *testing.T, _ checkInView) {
			f.setIssueStatus(t, f.Issue, "done")
		}, http.StatusConflict, "ISSUE_CLOSED"},
		{"a newer reminder is recorded", func(f checkInFixture, t *testing.T, view checkInView) {
			f.clock.Advance(2 * time.Hour)
			f.recorded(t, "the next reminder", f.Issue, view.ID, apitest.AnswersSession)
		}, http.StatusConflict, "CHECK_IN_NOT_DUE"},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckInFixture(t)
			view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
			due := *view.NextDueAt
			f.clock.Set(due.Add(time.Minute))
			first := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due)
			requireStatus(t, "the reminder", first, http.StatusOK, "")
			change.change(f, t, view)
			before := f.reminderEvents(t, view.ID)
			repeat := f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, "", due)
			requireStatus(t, "the repeat after "+change.name, repeat, change.status, change.code)
			if after := f.reminderEvents(t, view.ID); after != before {
				t.Fatalf("the repeat after %s appended %d reminders, want none", change.name, after-before)
			}
			if change.status != http.StatusOK {
				return
			}
			again, recorded := recordedOf(t, repeat).Reminder, recordedOf(t, first).Reminder
			if again.ID != recorded.ID || again.Message != recorded.Message || again.Repeated == nil || !*again.Repeated {
				t.Fatalf("the repeat after %s gives %+v, want the recorded reminder %+v given again", change.name, again, recorded)
			}
		})
	}
}

// TestAReminderKeyProvesARecordOnlyWhereItsRequestRecorded: an early refusal stays kept under its key,
// and after a lost answer only the key of the request that recorded the reminder answers
// KEY_COMMITTED, while the key of a request that got the reminder again runs again.
func TestAReminderKeyProvesARecordOnlyWhereItsRequestRecorded(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	due := *view.NextDueAt
	send := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		return f.recordAtAs(t, "agent-token", f.Issue, view.ID, apitest.AnswersSession, key, due)
	}
	f.clock.Set(due.Add(-time.Minute))
	requireStatus(t, "the early record", send("early"), http.StatusConflict, "CHECK_IN_NOT_DUE")
	f.clock.Set(due.Add(time.Minute))
	early := send("early")
	requireStatus(t, "the early key once the check-in is due", early, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if !apitest.Replayed(early) || f.reminderEvents(t, view.ID) != 0 {
		t.Fatalf("the early key once due answers %s replayed=%t with %d reminders, want its kept refusal and none",
			early.Body, apitest.Replayed(early), f.reminderEvents(t, view.ID))
	}

	requireStatus(t, "the recording request", send("recorder"), http.StatusOK, "")
	requireStatus(t, "the request that gets the reminder again", send("loser"), http.StatusOK, "")
	if !apitest.CommittedAt(t, f.Database, "recorder") || apitest.CommittedAt(t, f.Database, "loser") {
		t.Fatalf("the keys' commit marks are recorder=%t loser=%t, want only the recorder's",
			apitest.CommittedAt(t, f.Database, "recorder"), apitest.CommittedAt(t, f.Database, "loser"))
	}
	apitest.LoseAnswer(t, f.Database, "recorder")
	apitest.LoseAnswer(t, f.Database, "loser")
	requireStatus(t, "the recorder's key after its answer was lost", send("recorder"), http.StatusConflict, contracts.IdempotencyKeyCommitted)
	loser := send("loser")
	requireStatus(t, "the other key after its answer was lost", loser, http.StatusOK, "")
	if got := recordedOf(t, loser).Reminder.Repeated; got == nil || !*got || apitest.Replayed(loser) {
		t.Fatalf("the other key after its answer was lost answers %s, want a fresh run that gets the reminder again", loser.Body)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders, want one", rows)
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
	if first, later := recorded.Reminder, again.Reminder; later.ID != first.ID || !later.DueAt.Equal(first.DueAt) ||
		!later.RecordedAt.Equal(first.RecordedAt) || later.Message != first.Message {
		t.Fatalf("the repeat gives the reminder %+v, want the recorded %+v", later, first)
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
	twice := checkInBody(map[string]any{"prompt": "What merged?"})
	twice["Check_In"] = nil
	refused = f.send(t, http.MethodPatch, checkInTarget(f.Issue), twice, "bob")
	requireStatus(t, "check_in beside Check_In", refused, http.StatusBadRequest, "INVALID_BODY")
	if !strings.Contains(refused.Body.String(), "Check_In") {
		t.Fatalf("the refusal %s does not name Check_In", refused.Body)
	}
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.ID != view.ID || got.Prompt == "What merged?" {
		t.Fatalf("after check_in beside Check_In the issue's check-in reads %+v, want %s unchanged", got, view.ID)
	}
	reminderTwice := map[string]any{"check_in_reminder": reminder["check_in_reminder"], "CHECK_IN_REMINDER": reminder["check_in_reminder"],
		"actor": apitest.AnswersActor(apitest.AnswersSession)}
	requireStatus(t, "check_in_reminder beside CHECK_IN_REMINDER", f.bearer(t, "agent-token", http.MethodPatch, checkInTarget(f.Issue), reminderTwice, ""),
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

// Each page of a continued list, read through its next link, gives its rows their check-ins as the
// first page does.
func TestEveryPageOfAContinuedListGivesItsRowsTheirCheckIns(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	want := map[string]string{f.Issue: f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob").ID}
	for _, title := range []string{"Paint the north fence", "Tune the grand piano", "Plant tomatoes in spring", "Recycle old batteries"} {
		issue := f.secondIssue(t, title)
		want[issue] = f.turnOn(t, f.threadOn(t, issue, "Report on this issue."), apitest.AnswersSession, "bob").ID
	}
	got, pages := map[string]string{}, 0
	for target := checkInListTarget(apitest.AnswersSession) + "&continuation=true&limit=2"; target != ""; {
		pages++
		response := f.send(t, http.MethodGet, target, nil, "alice")
		requireStatus(t, fmt.Sprintf("page %d of the list", pages), response, http.StatusOK, "")
		for _, item := range apitest.DecodeBody[checkInListPage](t, response).Items {
			if item.CheckIn == nil {
				t.Fatalf("page %d lists %s with no check-in: %s", pages, item.Key, response.Body)
			}
			got[item.Key] = item.CheckIn.ID
		}
		target = ""
		for _, link := range response.Header().Values("Link") {
			if strings.Contains(link, `rel="next"`) {
				target = apitest.LinkTarget(link)
			}
		}
	}
	if pages != 3 || !maps.Equal(got, want) {
		t.Fatalf("the list reads %d pages holding %v, want 3 pages holding %v", pages, got, want)
	}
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
	for _, refused := range []struct{ target, code, says string }{
		{"/api/v2/issues?check_in=a:b", "INVALID_INPUT", "no session id"},
		{"/api/v2/issues?check_in=" + apitest.AnswersSession + "&changed_after=0", "INVALID_QUERY", "goes to another session"},
		{"/api/v2/projects/ANS/issues?check_in=" + apitest.AnswersSession + "&changed_after=0", "INVALID_QUERY", "goes to another session"},
		{"/api/v2/issues?check_in=" + apitest.AnswersSession + "&as_of=" + f.clock.Now().Format(time.RFC3339), "AS_OF_NOT_SERVED", "check_in"},
	} {
		response := f.send(t, http.MethodGet, refused.target, nil, "alice")
		requireStatus(t, refused.target, response, http.StatusBadRequest, refused.code)
		if !strings.Contains(response.Body.String(), refused.says) {
			t.Fatalf("%s answers %s, want a reason that says %q", refused.target, response.Body, refused.says)
		}
	}
	polled := f.send(t, http.MethodGet, "/api/v2/issues?include=check_in&changed_after=0", nil, "alice")
	requireStatus(t, "include=check_in beside changed_after", polled, http.StatusOK, "")
	if !strings.Contains(polled.Body.String(), active.ID) {
		t.Fatalf("include=check_in beside changed_after answers %s, want the check-in %s", polled.Body, active.ID)
	}
	project := f.send(t, http.MethodGet, "/api/v2/projects/ANS/issues?include=check_in&check_in="+apitest.AnswersOther, nil, "alice")
	requireStatus(t, "the project's list with the filter", project, http.StatusOK, "")
	if listed := sessionCheckInsOf(t, project).CheckIns; len(listed) != 1 || listed[0].IssueKey != other {
		t.Fatalf("the project's list with check_in=%s holds %+v, want %s alone", apitest.AnswersOther, listed, other)
	}
}
