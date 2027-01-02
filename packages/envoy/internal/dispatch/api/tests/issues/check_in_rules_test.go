//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (f checkInFixture) anchorOf(t *testing.T, checkIn string) time.Time {
	t.Helper()
	var anchor time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select anchor_at from check_ins where id = $1::uuid`, checkIn).Scan(&anchor); err != nil {
		t.Fatalf("read the anchor of check-in %s: %v", checkIn, err)
	}
	return anchor
}

// TestAPausedCheckInRefusesItsDueReminderAndKeepsItsDueTime is the pause step of check c3: after a
// change to 4 hours and a new prompt, the owner pauses the check-in, and at its due time Dispatch
// refuses the reminder, records none, leaves the start of the interval where it was and lists the
// check-in with no next due time.
func TestAPausedCheckInRefusesItsDueReminderAndKeepsItsDueTime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	first := f.recorded(t, "the first reminder", f.Issue, view.ID, apitest.AnswersSession)
	target := checkInTarget(f.Issue)
	requireStatus(t, "bob's change to 4 hours and a new prompt", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"interval_hours": 4, "prompt": "Say what merged."}), "bob"), http.StatusOK, "")
	f.clock.Advance(time.Hour)
	requireStatus(t, "bob's pause", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
	f.clock.Set(first.Reminder.RecordedAt.Add(4 * time.Hour))
	requireStatus(t, "a record of the paused check-in at its due time", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusConflict, "CHECK_IN_PAUSED")
	if rows, anchor := f.reminderEvents(t, view.ID), f.anchorOf(t, view.ID); rows != 1 || !anchor.Equal(first.Reminder.RecordedAt) {
		t.Fatalf("after the refused record the check-in holds %d reminders from %s, want 1 from %s", rows, anchor, first.Reminder.RecordedAt)
	}
	if listed := f.listOf(t, apitest.AnswersSession).CheckIns; len(listed) != 1 || listed[0].State != model.CheckInStatePaused || listed[0].NextDueAt != nil {
		t.Fatalf("the session lists %+v, want its paused check-in with next_due_at null", listed)
	}
}

func TestAMoveThatNamesOnlyTheThreadKeepsEveryOtherSetting(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	const prompt = "Say what merged, with links."
	thread, other := f.thread(t, "Report here."), f.thread(t, "Report here from now on.")
	target := checkInTarget(f.Issue)
	turned := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": thread, "session_id": apitest.AnswersOther, "prompt": prompt, "interval_hours": 12}), "bob")
	requireStatus(t, "bob turns on a 12-hour check-in", turned, http.StatusOK, "")
	old := checkInOf(t, turned)
	requireStatus(t, "bob's pause", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
	moved := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": other}), "bob")
	requireStatus(t, "bob's move by thread_id alone", moved, http.StatusOK, "")
	got := checkInOf(t, moved)
	if got.ID == old.ID || got.ThreadID != other || got.SessionID != apitest.AnswersOther || got.Prompt != prompt || got.IntervalHours != 12 ||
		got.State != model.CheckInStatePaused || got.NextDueAt != nil {
		t.Fatalf("the moved check-in reads %+v, want a new one in %s for %s, paused, every 12 hours with %q", got, other, apitest.AnswersOther, prompt)
	}
}

// TestATakeoverKeepsTheCheckInsDueTime: a takeover 30 minutes into an interval, forced or not,
// moves the check-in to the new session and keeps its due time; a takeover while the check-in names
// a session other than the former claimant changes nothing.
func TestATakeoverKeepsTheCheckInsDueTime(t *testing.T) {
	t.Parallel()
	const third = "session-third"
	for _, test := range []struct {
		name, named, taker, want string
		force                    bool
		changes                  int
	}{
		{"a takeover", apitest.AnswersSession, apitest.AnswersOther, apitest.AnswersOther, false, 1},
		{"a forced takeover", apitest.AnswersSession, apitest.AnswersOther, apitest.AnswersOther, true, 1},
		{"a takeover from a session the check-in does not name", apitest.AnswersOther, third, apitest.AnswersOther, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var gone atomic.Bool
			f := newCheckInFixtureOn(t, checkInStart, nil, func(w http.ResponseWriter, r *http.Request) bool {
				if !gone.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.AnswersSession {
					return false
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + apitest.AnswersSession + `"}`))
				return true
			})
			f.claim(t, f.Issue, apitest.AnswersSession)
			view := f.turnOn(t, f.thread(t, "Report here every two hours."), test.named, "bob")
			before := len(f.changes(t))
			f.clock.Set(checkInStart.Add(30 * time.Minute))
			if test.force {
				token := apitest.MintPersonalToken(t, f.Handler, "alice", "forcing", nil).Token
				requireStatus(t, "alice forces the claim to "+test.taker, apitest.AgentRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim",
					map[string]any{"actor": apitest.AnswersActor(test.taker), "force": true}, token), http.StatusOK, "")
			} else {
				gone.Store(true)
				f.claim(t, f.Issue, test.taker)
			}
			got := f.issueCheckIn(t, f.Issue, view.ThreadID)
			if due := checkInStart.Add(2 * time.Hour); got.SessionID != test.want || got.NextDueAt == nil || !got.NextDueAt.Equal(due) || len(f.changes(t)) != before+test.changes {
				t.Fatalf("after the claim of %s the check-in reads %+v with %d changes, want %s due %s with %d", test.taker, got, len(f.changes(t)), test.want, due, before+test.changes)
			}
		})
	}
}

// TestATakeoverMovesALimitedMembersCheckInOnlyToAnAgentThatTheirWordsReach holds that a claim's takeover takes a limited
// member's check-in along only to an agent of which a login named the issue's project, and removes it otherwise, so nobody
// reminds that agent. A full member's check-in goes to any agent.
func TestATakeoverMovesALimitedMembersCheckInOnlyToAnAgentThatTheirWordsReach(t *testing.T) {
	t.Parallel()
	const taker = apitest.AnswersOther
	for _, test := range []struct {
		name, kind, named string
		moves             bool
	}{
		{"a limited member's, and no login of the agent names the project", "restricted", "{OTHER}", false},
		{"a limited member's, and a login of the agent names the project", "restricted", "{ANS,OTHER}", true},
		{"a full member's, and no login of the agent names the project", "full", "{OTHER}", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckInFixture(t)
			f.claim(t, f.Issue, apitest.AnswersSession)
			thread := f.thread(t, "Report here every two hours.")
			view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
			apitest.SeedExec(t, f.Database, "the kind of member that bob is now", `
				insert into people (email, member_kind) values ('bob', $1) on conflict (email) do update set member_kind = excluded.member_kind`, test.kind)
			apitest.SeedExec(t, f.Database, "the projects that the logins of the next agent named", `
				insert into agent_sessions (id, target_project_keys) values ($1, $2::text[])
				on conflict (id) do update set target_project_keys = excluded.target_project_keys`, taker, test.named)
			token := apitest.MintPersonalToken(t, f.Handler, "alice", "forcing", nil).Token
			requireStatus(t, "alice forces the claim to "+taker, apitest.AgentRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim",
				map[string]any{"actor": apitest.AnswersActor(taker), "force": true}, token), http.StatusOK, "")

			f.clock.Advance(2 * time.Hour)
			change, holds := f.lastChange(t, "the takeover"), f.listOf(t, taker).CheckIns
			reminded := f.record(t, f.Issue, view.ID, taker)
			if test.moves {
				if change.Change != model.CheckInChangeClaimTakeover || change.SessionID != taker || change.PreviousSessionID != apitest.AnswersSession ||
					len(holds) != 1 || reminded.Code >= http.StatusMultipleChoices {
					t.Errorf("the takeover wrote %+v, the next agent lists %+v and its reminder answers %d %s, want the check-in moved to it", change, holds, reminded.Code, reminded.Body)
				}
				return
			}
			if change.Change != model.CheckInChangeRemoved || change.State != model.CheckInStateRemoved || change.SessionID != apitest.AnswersSession ||
				change.PreviousSessionID != "" || len(holds) != 0 || f.readIssue(t, f.Issue, "alice").CheckIn != nil {
				t.Errorf("the takeover wrote %+v and the next agent lists %+v, want the check-in of %s removed", change, holds, apitest.AnswersSession)
			}
			if reminded.Code < http.StatusBadRequest || f.reminderEvents(t, view.ID) != 0 {
				t.Errorf("a reminder of the next agent answers %d %s, want a refusal", reminded.Code, reminded.Body)
			}
		})
	}
}

// TestALimitedMembersCheckInNamesOnlyAnAgentThatTheirWordsReach holds that a limited member turns a check-in on, and gives it to
// another agent, only for an agent of theirs of which a login named the issue's project. Their other agent is refused as a
// session that Dispatch does not know, and what is set stays.
func TestALimitedMembersCheckInNamesOnlyAnAgentThatTheirWordsReach(t *testing.T) {
	t.Parallel()
	const guest, near, far, nobody = "bob@example.com", apitest.AnswersSession, apitest.AnswersOther, "session-nobody"
	f := newCheckInFixture(t)
	apitest.CreateInteractionIssue(t, f.Handler, "SIDE", "Paint the boat", "before")
	for session, named := range map[string]string{near: "{ANS,SIDE}", far: "{SIDE}"} {
		apitest.SeedExec(t, f.Database, "the projects that the logins of "+session+" named", `
			insert into agent_sessions (id, target_project_keys) values ($1, $2::text[])
			on conflict (id) do update set target_project_keys = excluded.target_project_keys`, session, named)
		if _, err := access.TieSession(t.Context(), f.Database.Pool, session, guest, access.ProofHeld); err != nil {
			t.Fatal(err)
		}
	}
	for _, project := range []string{"ANS", "SIDE"} {
		testserver.SeedMember(t, f.Database, f.Deps, guest, "restricted", project)
	}
	thread := f.thread(t, "Report here every two hours.")
	names := func(session string) *httptest.ResponseRecorder {
		return f.setCheckIn(t, f.Issue, map[string]any{"thread_id": thread, "session_id": session}, guest)
	}
	holder := func() string {
		if checkIn := f.readIssue(t, f.Issue, "alice").CheckIn; checkIn != nil {
			return checkIn.SessionID
		}
		return ""
	}
	requireRefused := func(held string) {
		t.Helper()
		for _, session := range []string{far, nobody} {
			if response := names(session); response.Code != http.StatusBadRequest || apitest.RefusalCode(response.Body.Bytes()) != "INVALID_INPUT" ||
				!strings.Contains(response.Body.String(), "names no session Dispatch knows") {
				t.Errorf("a check-in for %s beside one of %q: %d %s, want 400 INVALID_INPUT for a session that nobody knows", session, held, response.Code, response.Body)
			}
		}
		if got := holder(); got != held {
			t.Errorf("after the refusals the check-in names %q, want %q", got, held)
		}
	}
	requireRefused("")
	requireStatus(t, "a check-in for an agent whose login named the project", names(near), http.StatusOK, "")
	requireRefused(near)
	testserver.SeedMember(t, f.Database, f.Deps, guest, "full", "")
	requireStatus(t, "the same check-in for the other agent, by a full member", names(far), http.StatusOK, "")
}

// TestACheckInTakesTheFiveIntervalsAndAPromptOfOneTo4000Characters pins the limits the route
// documents with literal numbers, not with checkins.Intervals or checkins.MaxPromptLength.
func TestACheckInTakesTheFiveIntervalsAndAPromptOfOneTo4000Characters(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	put := func(step string, body map[string]any, status int, code string) checkInView {
		t.Helper()
		response := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(body), "bob")
		requireStatus(t, step, response, status, code)
		if status != http.StatusOK {
			return checkInView{}
		}
		return checkInOf(t, response)
	}
	for _, hours := range []int{1, 2, 4, 12, 24} {
		if got := put(fmt.Sprintf("every %d hours", hours), map[string]any{"interval_hours": hours}, http.StatusOK, ""); got.IntervalHours != hours {
			t.Fatalf("after a change to every %d hours the check-in comes every %d", hours, got.IntervalHours)
		}
	}
	for _, hours := range []int{0, 3} {
		put(fmt.Sprintf("every %d hours", hours), map[string]any{"interval_hours": hours}, http.StatusBadRequest, "INVALID_INPUT")
	}
	for _, prompt := range []string{"a", strings.Repeat("a", 4000)} {
		if got := put(fmt.Sprintf("a prompt of %d characters", len(prompt)), map[string]any{"prompt": prompt}, http.StatusOK, ""); got.Prompt != prompt {
			t.Fatalf("after a prompt of %d characters the check-in holds %d", len(prompt), len(got.Prompt))
		}
	}
	put("a prompt of 0 characters", map[string]any{"prompt": ""}, http.StatusBadRequest, "INVALID_INPUT")
	put("a prompt of 4001 characters", map[string]any{"prompt": strings.Repeat("a", 4001)}, http.StatusBadRequest, "CAP_EXCEEDED")
}

// TestAFailedReminderWriteLeavesNoEventAndTheDueTime fails the anchor update after the event is
// appended. The rollback lets a retry record the same due time.
func TestAFailedReminderWriteLeavesNoEventAndTheDueTime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	apitest.SeedExec(t, f.Database, "refuse the anchor update after the reminder event", `alter table check_ins add constraint refuse_reminder_anchor check (anchor_at = created_at) not valid`)
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	requireStatus(t, "a record whose anchor update fails", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusInternalServerError, "")
	events := apitest.CountRows(t, f.Database, `select count(*) from events where type = $1`, model.CheckInReminded)
	if anchor := f.anchorOf(t, view.ID); events != 0 || !anchor.Equal(checkInStart) {
		t.Fatalf("the failed record left %d check_in.reminded events and the anchor %s, want none and %s", events, anchor, checkInStart)
	}
	apitest.SeedExec(t, f.Database, "accept the anchor update", `alter table check_ins drop constraint refuse_reminder_anchor`)
	if got := f.recorded(t, "the retry", f.Issue, view.ID, apitest.AnswersSession); !got.Reminder.DueAt.Equal(checkInStart.Add(2 * time.Hour)) {
		t.Fatalf("the retry records due_at %s, want %s", got.Reminder.DueAt, checkInStart.Add(2*time.Hour))
	}
}

// TestAFailedMoveLeavesTheCheckInInItsThread: the new thread's row fails after the old row is
// removed, and the whole move rolls back.
func TestAFailedMoveLeavesTheCheckInInItsThread(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread, other := f.thread(t, "Report here."), f.thread(t, "Report here from now on.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	apitest.SeedExec(t, f.Database, "refuse a check-in in the other thread",
		`alter table check_ins add constraint refuse_other check (thread_id <> '`+other+`'::uuid) not valid`)
	target := checkInTarget(f.Issue)
	requireStatus(t, "a move whose new row fails", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": other}), "bob"), http.StatusInternalServerError, "")
	if got, changes := f.issueCheckIn(t, f.Issue, thread), f.changes(t); got.ID != view.ID || got.State != model.CheckInStateActive || len(changes) != 1 {
		t.Fatalf("after the failed move the issue's check-in reads %+v with the changes %+v, want %s active in %s and only its start", got, changes, view.ID, thread)
	}
	apitest.SeedExec(t, f.Database, "take the other thread again", `alter table check_ins drop constraint refuse_other`)
	requireStatus(t, "the retried move", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": other}), "bob"), http.StatusOK, "")
}

// TestAReminderLineKeepsTheTitleOfTheSessionItReminded: after the owner gives the check-in to
// another agent, the check-in shows the new agent's title and the reminder shows the reminded agent's title.
func TestAReminderLineKeepsTheTitleOfTheSessionItReminded(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "bob's agent change", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "bob"), http.StatusOK, "")
	for session, title := range map[string]string{apitest.AnswersSession: "The reminded agent", apitest.AnswersOther: "The new agent"} {
		apitest.SeedExec(t, f.Database, "the title of "+session, `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
			on conflict (session_id) do update set title = excluded.title`, session, title)
	}
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.SessionTitle != "The new agent" {
		t.Fatalf("the issue's check-in reads %+v, want the new agent's title", got)
	}
	if reminders := f.readReminders(t, f.Issue, "alice"); len(reminders) != 1 || reminders[0].SessionID != apitest.AnswersSession ||
		reminders[0].SessionTitle != "The reminded agent" {
		t.Fatalf("the issue's history reads %+v, want one reminder for %s with the reminded agent's title", reminders, apitest.AnswersSession)
	}
}

func TestASessionListsItsCheckInsOldestFirst(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	var want, got []string
	for _, title := range []string{"First", "Second", "Third", "Fourth"} {
		issue := f.secondIssue(t, title+" issue")
		want = append(want, f.turnOn(t, f.threadOn(t, issue, "Report here."), apitest.AnswersSession, "bob").ID)
		f.clock.Advance(time.Minute)
	}
	for _, listed := range f.listOf(t, apitest.AnswersSession).CheckIns {
		got = append(got, listed.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the session lists its check-ins %v, want the oldest first %v", got, want)
	}
}

func TestTheCheckInFilterKeepsTheOrderOfTheIssueList(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	mine := map[string]bool{}
	for _, title := range []string{"Paint the north fence", "Tune the grand piano", "Plant tomatoes in spring", "Recycle old batteries"} {
		issue := f.secondIssue(t, title)
		f.turnOn(t, f.threadOn(t, issue, "Report here."), apitest.AnswersSession, "bob")
		mine[issue] = true
		f.clock.Advance(time.Minute)
	}
	whole := f.send(t, http.MethodGet, "/api/v2/issues?include=check_in", nil, "alice")
	requireStatus(t, "the whole list", whole, http.StatusOK, "")
	var want, got []string
	for _, item := range apitest.DecodeBody[checkInListPage](t, whole).Items {
		if mine[item.Key] {
			want = append(want, item.Key)
		}
	}
	for _, listed := range f.filteredOf(t, apitest.AnswersSession).CheckIns {
		got = append(got, listed.IssueKey)
	}
	if len(want) != len(mine) || !slices.Equal(got, want) {
		t.Fatalf("the list with check_in holds %v, want %v in the order of the whole list", got, want)
	}
}

// TestTheCheckInClockHookMovesTheCheckInClock: each test hook moves the check-in clock by its
// offset_seconds, so a reminder comes due with no wait.
func TestTheCheckInClockHookMovesTheCheckInClock(t *testing.T) {
	t.Parallel()
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{TestHooks: true, CheckInClock: checkins.NewOffsetClock(clocktest.New(checkInStart))})
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	for index, hook := range []string{"/api/v1/check-ins/_test/clock", "/api/v2/_test/check-ins/clock"} {
		requireStatus(t, "a record before "+hook, f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusConflict, "CHECK_IN_NOT_DUE")
		ahead := time.Duration(2*(index+1)) * time.Hour
		requireStatus(t, hook, f.send(t, http.MethodPost, hook, map[string]any{"offset_seconds": int64(ahead / time.Second)}, "alice"), http.StatusOK, "")
		if got := f.recorded(t, "a record after "+hook, f.Issue, view.ID, apitest.AnswersSession); !got.Now.Equal(checkInStart.Add(ahead)) {
			t.Fatalf("after %s the record reads now %s, want %s", hook, got.Now, checkInStart.Add(ahead))
		}
	}
}
