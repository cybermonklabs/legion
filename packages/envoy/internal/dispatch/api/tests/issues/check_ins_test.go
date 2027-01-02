//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type recordedReminder struct {
	Reminder struct {
		ID         string    `json:"id"`
		DueAt      time.Time `json:"due_at"`
		RecordedAt time.Time `json:"recorded_at"`
		Message    string    `json:"message"`
	} `json:"reminder"`
	NextDueAt time.Time `json:"next_due_at"`
	Now       time.Time `json:"now"`
}

type notDueRefusal struct {
	Code  string    `json:"code"`
	DueAt time.Time `json:"due_at"`
	Now   time.Time `json:"now"`
}

type sessionCheckIns struct {
	Now      time.Time        `json:"now"`
	CheckIns []sessionCheckIn `json:"check_ins"`
}

type sessionCheckIn struct {
	ID            string     `json:"id"`
	IssueKey      string     `json:"issue_key"`
	ThreadID      string     `json:"thread_id"`
	ThreadURL     string     `json:"thread_url"`
	State         string     `json:"state"`
	IssueOpen     bool       `json:"issue_open"`
	IntervalHours int        `json:"interval_hours"`
	Prompt        string     `json:"prompt"`
	NextDueAt     *time.Time `json:"next_due_at"`
}

type checkInListPage struct {
	Items []struct {
		Key      string       `json:"key"`
		ClosedAt *time.Time   `json:"closed_at"`
		CheckIn  *checkInView `json:"check_in"`
	} `json:"items"`
	Total *int `json:"total"`
}

func sessionCheckInsOf(t *testing.T, response *httptest.ResponseRecorder) sessionCheckIns {
	t.Helper()
	page := apitest.DecodeBody[checkInListPage](t, response)
	listed := sessionCheckIns{CheckIns: []sessionCheckIn{}}
	for _, item := range page.Items {
		if item.CheckIn == nil {
			t.Fatalf("the list holds %s with no check-in: %s", item.Key, response.Body)
		}
		listed.Now = item.CheckIn.Now
		listed.CheckIns = append(listed.CheckIns, sessionCheckIn{
			ID: item.CheckIn.ID, IssueKey: item.Key, ThreadID: item.CheckIn.ThreadID, State: item.CheckIn.State, IssueOpen: item.ClosedAt == nil,
			IntervalHours: item.CheckIn.IntervalHours, Prompt: item.CheckIn.Prompt, NextDueAt: item.CheckIn.NextDueAt,
		})
	}
	return listed
}

func checkInListTarget(session string) string {
	return "/api/v2/issues?include=check_in&check_in=" + url.QueryEscape(session)
}

func (f checkInFixture) bearer(t *testing.T, token, method, target string, payload map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, target, err)
		}
		body = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, target, body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, request)
	return response
}

func (f checkInFixture) recordAs(t *testing.T, token, issue, checkIn, session, key string) *httptest.ResponseRecorder {
	t.Helper()
	return f.bearer(t, token, http.MethodPost, checkInRemindersTarget(issue),
		map[string]any{"check_in_id": checkIn, "actor": apitest.AnswersActor(session)}, key)
}

func (f checkInFixture) provedReminderRecorder(t *testing.T, broker *ciphertokentest.StubBroker, person string) func(string, string) *httptest.ResponseRecorder {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.Projects = person, apitest.AnswersSession, []string{"ANS"}
	const token = "proved-reminder-recorder"
	broker.Says(token, answer)
	return func(id, key string) *httptest.ResponseRecorder {
		req := caller.Presenting(t, http.MethodPost, checkInRemindersTarget(f.Issue), token, map[string]any{"check_in_id": id})
		if key != "" {
			req.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, req)
		return response
	}
}

func (f checkInFixture) record(t *testing.T, issue, checkIn, session string) *httptest.ResponseRecorder {
	t.Helper()
	return f.recordAs(t, "agent-token", issue, checkIn, session, "")
}

func (f checkInFixture) recorded(t *testing.T, step, issue, checkIn, session string) recordedReminder {
	t.Helper()
	response := f.record(t, issue, checkIn, session)
	requireStatus(t, step, response, http.StatusCreated, "")
	return apitest.DecodeBody[recordedReminder](t, response)
}

func (f checkInFixture) listOf(t *testing.T, session string) sessionCheckIns {
	t.Helper()
	response := f.bearer(t, "agent-token", http.MethodGet, "/api/v2/agents/"+url.PathEscape(session)+"/check-ins", nil, "")
	requireStatus(t, session+" lists its check-ins", response, http.StatusOK, "")
	return apitest.DecodeBody[sessionCheckIns](t, response)
}

func (f checkInFixture) filteredOf(t *testing.T, session string) sessionCheckIns {
	t.Helper()
	response := f.bearer(t, "agent-token", http.MethodGet, checkInListTarget(session), nil, "")
	requireStatus(t, "the issues whose check-in names "+session, response, http.StatusOK, "")
	return sessionCheckInsOf(t, response)
}

func (f checkInFixture) lastChange(t *testing.T, step string) model.CheckInChangedPayload {
	t.Helper()
	changes := f.changes(t)
	if len(changes) == 0 {
		t.Fatalf("%s wrote no check_in.changed event of %s", step, f.Issue)
	}
	return changes[len(changes)-1]
}

func (f checkInFixture) reply(t *testing.T, thread, body, as string) string {
	t.Helper()
	return f.Comment(t, map[string]any{"body": body, "reply_to": thread}, as)
}

func (f checkInFixture) issueCheckIn(t *testing.T, issue, thread string) checkInView {
	t.Helper()
	read := f.readIssue(t, issue, "alice")
	if read.CheckIn == nil || read.CheckIn.ThreadID != thread {
		t.Fatalf("GET /issues/%s?include=check_in reads %+v, want the check-in of thread %s", issue, read.CheckIn, thread)
	}
	return *read.CheckIn
}

func (f checkInFixture) claim(t *testing.T, issue, session string) model.Issue {
	t.Helper()
	response := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{
		"actor": apitest.AnswersActor(session),
	})
	requireStatus(t, session+" claims "+issue, response, http.StatusOK, "")
	return apitest.DecodeBody[core.ClaimAnswer](t, response).Issue
}

func (f checkInFixture) secondIssue(t *testing.T, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "ANS", "title": title, "spec": "The second issue's spec.",
	}, "alice")
	requireStatus(t, "create "+title, response, http.StatusCreated, "")
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func (f checkInFixture) threadOn(t *testing.T, issue, body string) string {
	t.Helper()
	return f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
}

func (f checkInFixture) setIssueStatus(t *testing.T, issue, status string) {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, "alice")
	requireStatus(t, "set "+issue+" to "+status, response, http.StatusOK, "")
}

func (f checkInFixture) reminderEvents(t *testing.T, checkIn string) int64 {
	t.Helper()
	return apitest.CountRows(t, f.Database, `select count(*) from events where type = 'check_in.reminded' and payload->>'check_in_id' = $1`, checkIn)
}

func (f checkInFixture) ownerThread(t *testing.T, thread string) (unread bool, last *string) {
	t.Helper()
	if err := f.Database.Pool.QueryRow(t.Context(), `select unread, last_reply_id::text from user_threads where login = 'bob' and thread_id = $1`,
		thread).Scan(&unread, &last); err != nil {
		t.Fatalf("read bob's place in thread %s: %v", thread, err)
	}
	return unread, last
}

func (f checkInFixture) threadState(t *testing.T, thread string) string {
	t.Helper()
	var state string
	if err := f.Database.Pool.QueryRow(t.Context(), `select concat(
		(select count(*) from comments where issue_key = $2), ';',
		(select string_agg(concat_ws(':', login, read_through, replied_at, last_reply_id, dismissed_at), ',' order by login)
			from user_threads where thread_id = $1::uuid))`, thread, f.Issue).Scan(&state); err != nil {
		t.Fatalf("read the rows of thread %s: %v", thread, err)
	}
	return state
}

func TestAReminderLeavesTheThreadReadAndTheAgentPostMarksItUnread(t *testing.T) {
	t.Parallel()
	f := newCheckInFixtureOn(t, time.Now().UTC().Truncate(time.Second), nil)
	thread := f.thread(t, "Report here on the hour.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireOwner := func(step string, wantUnread bool, wantLast string) {
		t.Helper()
		unread, last := f.ownerThread(t, thread)
		if unread != wantUnread || wantLast != "" && (last == nil || *last != wantLast) {
			t.Fatalf("%s: bob's thread reads unread=%t newest unread post %v, want unread=%t and %q", step, unread, last, wantUnread, wantLast)
		}
	}
	recordLeavingTheThread := func(step string) {
		t.Helper()
		before := f.threadState(t, thread)
		f.clock.Advance(2 * time.Hour)
		f.recorded(t, step, f.Issue, view.ID, apitest.AnswersSession)
		if after := f.threadState(t, thread); after != before {
			t.Fatalf("%s wrote a comment or changed user_threads: before %s, after %s", step, before, after)
		}
	}

	requireOwner("after the check-in starts", false, "")
	recordLeavingTheThread("the first reminder")
	requireOwner("after the first reminder", false, "")

	answer := f.reply(t, thread, "Nothing merged yet; the review is open.", apitest.AnswersSession)
	requireOwner("after the agent posts", true, answer)

	recordLeavingTheThread("the second reminder")
	requireOwner("after the second reminder, with the agent post unread", true, answer)

	read := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v1/me/threads/"+thread+"/read",
		map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}, "bob")
	requireStatus(t, "bob reads the thread", read, http.StatusNoContent, "")
	requireOwner("after bob reads the thread", false, "")

	recordLeavingTheThread("the third reminder")
	requireOwner("after the third reminder", false, "")
	again := f.reply(t, thread, "Nothing merged yet; the review is open.", apitest.AnswersSession)
	requireOwner("after the agent posts the same text", true, again)
}

func TestNoCheckInRunsUntilAPersonTurnsOneOn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.claim(t, f.Issue, apitest.AnswersSession)
	f.thread(t, "Work on the first issue goes here.")
	second := f.secondIssue(t, "A second issue")
	secondThread := f.threadOn(t, second, "Report here every two hours.")
	f.claim(t, second, apitest.AnswersOther)
	f.turnOn(t, secondThread, apitest.AnswersOther, "bob")

	recorded := map[string]int{}
	for hour := 1; hour <= 48; hour++ {
		f.clock.Advance(time.Hour)
		for _, session := range []string{apitest.AnswersSession, apitest.AnswersOther} {
			listed := f.listOf(t, session)
			if session == apitest.AnswersSession && len(listed.CheckIns) != 0 {
				t.Fatalf("hour %d: the session of the first issue reads the check-ins %+v, want none", hour, listed.CheckIns)
			}
			for _, checkIn := range listed.CheckIns {
				if checkIn.NextDueAt != nil && !checkIn.NextDueAt.After(listed.Now) {
					f.recorded(t, "a due reminder", checkIn.IssueKey, checkIn.ID, session)
					recorded[session]++
				}
			}
		}
	}
	if recorded[apitest.AnswersOther] != 24 || recorded[apitest.AnswersSession] != 0 {
		t.Fatalf("48 hours recorded %v reminders, want 24 for %s and none for %s", recorded, apitest.AnswersOther, apitest.AnswersSession)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from check_ins where issue_key = $1`, f.Issue); got != 0 {
		t.Fatalf("the first issue holds %d check-ins, want none", got)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from events where type = 'check_in.reminded' and payload->>'issue' = $1`, second); got != 24 {
		t.Fatalf("the second issue holds %d reminders, want 24", got)
	}
}

func TestATakeoverMovesTheCheckInAndItsSilence(t *testing.T) {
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
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")

	f.clock.Advance(2 * time.Hour)
	first := f.recorded(t, "the first agent's reminder", f.Issue, view.ID, apitest.AnswersSession)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(first.Reminder.RecordedAt) {
		t.Fatalf("after a reminder with no post the check-in reads %+v, want silent since %s", got, first.Reminder.RecordedAt)
	}

	gone.Store(true)
	claimed := f.claim(t, f.Issue, apitest.AnswersOther)
	var lastSeq int
	var updatedAt time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select last_seq, updated_at from issues where key = $1`, f.Issue).
		Scan(&lastSeq, &updatedAt); err != nil {
		t.Fatal(err)
	}
	if claimed.LastSeq != lastSeq || !claimed.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("the takeover answered last_seq=%d and updated_at=%s, want the committed %d and %s",
			claimed.LastSeq, claimed.UpdatedAt, lastSeq, updatedAt)
	}
	if got := f.issueCheckIn(t, f.Issue, thread); got.SessionID != apitest.AnswersOther || got.Mark.Kind != "" {
		t.Fatalf("after the takeover the check-in reads %+v, want %s and no mark", got, apitest.AnswersOther)
	}
	if last := f.lastChange(t, "the takeover"); last.Change != model.CheckInChangeClaimTakeover || last.SessionID != apitest.AnswersOther ||
		last.PreviousSessionID != apitest.AnswersSession || last.CheckInID != view.ID {
		t.Fatalf("the takeover wrote %+v, want claim_takeover from %s to %s", last, apitest.AnswersSession, apitest.AnswersOther)
	}
	if listed := f.listOf(t, apitest.AnswersSession); len(listed.CheckIns) != 0 {
		t.Fatalf("the former agent still lists %+v", listed.CheckIns)
	}
	if listed := f.listOf(t, apitest.AnswersOther); len(listed.CheckIns) != 1 || listed.CheckIns[0].ID != view.ID {
		t.Fatalf("the new agent lists %+v, want the check-in %s", listed.CheckIns, view.ID)
	}

	f.clock.Advance(2 * time.Hour)
	requireStatus(t, "the former agent's reminder", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	second := f.recorded(t, "the new agent's reminder", f.Issue, view.ID, apitest.AnswersOther)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(second.Reminder.RecordedAt) {
		t.Fatalf("after the new agent's reminder the check-in reads %+v, want silent since %s", got, second.Reminder.RecordedAt)
	}
	f.reply(t, thread, "Late: the review merged.", apitest.AnswersSession)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(second.Reminder.RecordedAt) {
		t.Fatalf("after the former agent's late post the check-in reads %+v, want the new agent still silent since %s", got, second.Reminder.RecordedAt)
	}
}

func TestAnAgentChangeBackBringsNoFormerSilence(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"the owner", "takeovers"} {
		t.Run("by "+by, func(t *testing.T) {
			t.Parallel()
			var gone atomic.Value
			gone.Store("")
			f := newCheckInFixtureOn(t, checkInStart, nil, func(w http.ResponseWriter, r *http.Request) bool {
				session := gone.Load().(string)
				if session == "" || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+session {
					return false
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + session + `"}`))
				return true
			})
			f.claim(t, f.Issue, apitest.AnswersSession)
			thread := f.thread(t, "Report here every two hours.")
			view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
			target := checkInTarget(f.Issue)
			move := func(from, to string) {
				t.Helper()
				if by == "the owner" {
					requireStatus(t, "bob moves the check-in to "+to, f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": to}), "bob"), http.StatusOK, "")
					return
				}
				gone.Store(from)
				f.claim(t, f.Issue, to)
				if last := f.lastChange(t, "the takeover by "+to); last.Change != model.CheckInChangeClaimTakeover || last.SessionID != to || last.PreviousSessionID != from {
					t.Fatalf("the takeover by %s wrote %+v, want claim_takeover from %s", to, last, from)
				}
			}

			f.clock.Advance(2 * time.Hour)
			first := f.recorded(t, "the first agent's reminder", f.Issue, view.ID, apitest.AnswersSession)
			if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent {
				t.Fatalf("after a reminder with no post the check-in reads %+v, want silent since %s", got, first.Reminder.RecordedAt)
			}
			move(apitest.AnswersSession, apitest.AnswersOther)
			if got := f.issueCheckIn(t, f.Issue, thread); got.SessionID != apitest.AnswersOther || got.Mark.Kind != "" {
				t.Fatalf("after the agent change the check-in reads %+v, want %s and no mark", got, apitest.AnswersOther)
			}
			move(apitest.AnswersOther, apitest.AnswersSession)
			got := f.issueCheckIn(t, f.Issue, thread)
			if got.SessionID != apitest.AnswersSession || got.Mark.Kind != "" || got.NextDueAt == nil || !got.NextDueAt.After(got.Now) {
				t.Fatalf("back on %s before the next due time the check-in reads %+v, want no mark: the reminder at %s went to its former assignment",
					apitest.AnswersSession, got, first.Reminder.RecordedAt)
			}

			f.clock.Advance(2 * time.Hour)
			second := f.recorded(t, "the first agent's reminder of its new assignment", f.Issue, view.ID, apitest.AnswersSession)
			if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(second.Reminder.RecordedAt) {
				t.Fatalf("after a reminder of the new assignment the check-in reads %+v, want silent since %s", got, second.Reminder.RecordedAt)
			}
		})
	}
}

type agentCopies struct {
	conn  *natsgo.Conn
	mu    sync.Mutex
	seen  []*natsgo.Msg
	sends []listenerSend
}

type listenerSend struct {
	target  string
	eventID int64
}

func newCheckInBus(t *testing.T) (client *bus.Client, copies *agentCopies, intercept func(http.ResponseWriter, *http.Request) bool) {
	t.Helper()
	_, url := testnats.Start(t)
	conn, err := natsgo.Connect(url)
	if err != nil {
		t.Fatalf("connect the recording subscriber: %v", err)
	}
	t.Cleanup(conn.Close)
	copies = &agentCopies{conn: conn}
	if _, err := conn.Subscribe(">", func(message *natsgo.Msg) {
		copies.mu.Lock()
		defer copies.mu.Unlock()
		copies.seen = append(copies.seen, message)
	}); err != nil {
		t.Fatalf("subscribe the recorder: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the recorder's subscription: %v", err)
	}
	client, err = bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's publisher: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return client, copies, copies.recordSend(t)
}

func (c *agentCopies) recordSend(t *testing.T) func(http.ResponseWriter, *http.Request) bool {
	return func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read a send to the listener: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var send struct {
			Target  string `json:"target_session"`
			Payload string `json:"payload"`
		}
		var carried struct {
			Event struct {
				ID int64 `json:"id"`
			} `json:"event"`
		}
		if err := json.Unmarshal(body, &send); err != nil || json.Unmarshal([]byte(send.Payload), &carried) != nil {
			t.Errorf("decode a send to the listener: %s", body)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.sends = append(c.sends, listenerSend{target: send.Target, eventID: carried.Event.ID})
		return false
	}
}

func (c *agentCopies) about(t *testing.T, eventID int64) map[string]int {
	t.Helper()
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("flush the recorder: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	want := events.EnvelopeEventID(eventID)
	found := map[string]int{}
	for _, message := range c.seen {
		if envelope, err := listenerwire.DecodeEnvelope(message.Data); err == nil && envelope.EventID == want {
			found[message.Subject]++
		}
	}
	for _, send := range c.sends {
		if send.eventID == eventID {
			found["send:"+send.target]++
		}
	}
	return found
}

func eventOf(t *testing.T, f checkInFixture, eventType, member, value string) int64 {
	t.Helper()
	var id int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select id from events where type = $1 and payload->>$2 = $3`, eventType, member, value).Scan(&id); err != nil {
		t.Fatalf("read the %s event whose %s is %s: %v", eventType, member, value, err)
	}
	return id
}

func promptThread(t *testing.T, f checkInFixture) (thread, prompt string) {
	t.Helper()
	apitest.SeedPeople(t, f.Database, apitest.MentionCarol)
	thread = f.thread(t, "Report here every two hours.")
	f.reply(t, thread, "I take the store.", apitest.AnswersSession)
	f.reply(t, thread, "I take the review.", apitest.AnswersOther)
	f.reply(t, thread, "I review the copy.", apitest.MentionCarol)
	prompt = "What merged? [@Other](dispatch://agent/" + apitest.AnswersOther + ") and " + apitest.CarolLink + ", say what you need."
	return thread, prompt
}

func published(t *testing.T, f checkInFixture, event int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to publish event %d", event), func() (bool, bool) {
		var done bool
		if err := f.Database.Pool.QueryRow(t.Context(), `select published_at is not null from event_delivery where id = $1`, event).Scan(&done); err != nil {
			t.Fatalf("read whether event %d is published: %v", event, err)
		}
		return done, done
	})
}

func TestACheckInChangeAndRemovalReachTheSameSessionsWithRecipientsAtCommit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		stored bool
	}{
		{name: "outbox lookup"},
		{name: "recipients at commit", stored: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{RecipientsByLookup: !test.stored})
			view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
			target := checkInTarget(f.Issue)
			requireStatus(t, "change the assigned session", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "bob"), http.StatusOK, "")
			f.clock.Advance(2 * time.Hour)
			f.recorded(t, "record a due reminder", f.Issue, view.ID, apitest.AnswersOther)
			requireStatus(t, "remove the check-in", f.send(t, http.MethodPatch, target, checkInBody(nil), "bob"), http.StatusOK, "")

			agent := eventOf(t, f, model.CheckInChanged, "change", model.CheckInChangeAgent)
			removed := eventOf(t, f, model.CheckInChanged, "change", model.CheckInChangeRemoved)
			reminded := eventOf(t, f, model.CheckInReminded, "check_in_id", view.ID)
			for _, want := range []struct {
				event    int64
				sessions []string
			}{
				{event: agent, sessions: []string{apitest.AnswersOther, apitest.AnswersSession}},
				{event: removed, sessions: []string{apitest.AnswersOther}},
				{event: reminded},
			} {
				published(t, f, want.event)
				var subjects []string
				var marked bool
				if err := f.Database.Pool.QueryRow(t.Context(), `
					select published_destinations,
					       exists (select from event_recipients_written where event_id = d.id)
					from event_delivery d where id = $1`, want.event).Scan(&subjects, &marked); err != nil {
					t.Fatal(err)
				}
				var expected []string
				for _, session := range want.sessions {
					expected = append(expected, contracts.AgentTopicPrefix+session)
				}
				if !slices.Equal(subjects, expected) || marked != test.stored {
					t.Errorf("event %d published to %v, marked %t, want %v, marked %t", want.event, subjects, marked, expected, test.stored)
				}
				rows := storetest.ReadRecipientRows(t, f.Database, []int64{want.event})[want.event]
				var sessions []string
				for _, row := range rows {
					if row.PersonWords || row.AtCommit != test.stored {
						t.Errorf("event %d has recipient row %+v, want a delivery row with at_commit=%t", want.event, row, test.stored)
					}
					sessions = append(sessions, row.Addressee)
				}
				if !slices.Equal(sessions, want.sessions) {
					t.Errorf("event %d has recipient rows for %v, want %v", want.event, sessions, want.sessions)
				}
			}
		})
	}
}

func TestAReminderReachesOnlyTheNamedAgent(t *testing.T) {
	t.Parallel()
	client, copies, intercept := newCheckInBus(t)
	f := newCheckInFixtureOn(t, checkInStart, client, intercept)
	thread, prompt := promptThread(t, f)
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "bob sets the prompt", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": prompt, "interval_hours": 2}), "bob"), http.StatusOK, "")

	f.clock.Advance(2 * time.Hour)
	if listed := f.listOf(t, apitest.AnswersOther); len(listed.CheckIns) != 0 {
		t.Fatalf("the second agent lists %+v, want no check-in", listed.CheckIns)
	}
	requireStatus(t, "the second agent's reminder", f.record(t, f.Issue, view.ID, apitest.AnswersOther), http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	reminded := f.recorded(t, "the first agent's reminder", f.Issue, view.ID, apitest.AnswersSession)
	if want := reminderMessage(f.Issue, thread, prompt, checkInStart.Add(2*time.Hour)); reminded.Reminder.Message != want {
		t.Fatalf("the reminder's message reads %q, want %q", reminded.Reminder.Message, want)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders, want the first agent's one", rows)
	}
	var reminderEvent int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select id from events where type = 'check_in.reminded' and id = $1::text::bigint`, reminded.Reminder.ID).Scan(&reminderEvent); err != nil {
		t.Fatalf("read the reminder's event: %v", err)
	}
	published(t, f, reminderEvent)
	sentinel := f.reply(t, thread, "Sentinel for [@Other](dispatch://agent/"+apitest.AnswersOther+").", "bob")
	sentinelEvent := eventOf(t, f, "comment.created", "id", sentinel)
	published(t, f, sentinelEvent)
	testwait.Until(t, "a copy of the sentinel on the stream and its send to the second agent", func() (map[string]int, bool) {
		about := copies.about(t, sentinelEvent)
		streamed := false
		for subject := range about {
			streamed = streamed || !strings.HasPrefix(subject, "send:")
		}
		return about, streamed && about["send:"+apitest.AnswersOther] > 0
	})
	about := copies.about(t, reminderEvent)
	for subject := range about {
		if strings.Contains(subject, apitest.AnswersOther) {
			t.Errorf("the stream holds the reminder on the second agent's subject %s", subject)
		}
	}
	if len(about) != 0 {
		t.Errorf("the stream holds the reminder on %v, want no subject at all", about)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from item_person_mentions where login = $1`, apitest.MentionCarol); got != 0 {
		t.Errorf("carol has %d item_person_mentions rows after the reminder, want none", got)
	}
}

// TestAnOwnerCommentWithThePromptReachesBoth is c15's control: the reminder's text as the owner's
// comment does reach the second agent's subject and the person, so the reads that find neither
// for the reminder can find them.
func TestAnOwnerCommentWithThePromptReachesBoth(t *testing.T) {
	t.Parallel()
	client, copies, intercept := newCheckInBus(t)
	f := newCheckInFixtureOn(t, checkInStart, client, intercept)
	thread, prompt := promptThread(t, f)
	f.turnOn(t, thread, apitest.AnswersSession, "bob")

	comment := f.reply(t, thread, prompt, "bob")
	event := eventOf(t, f, "comment.created", "id", comment)
	published(t, f, event)
	testwait.Until(t, "a copy of bob's comment on the second agent's subject", func() (map[string]int, bool) {
		about := copies.about(t, event)
		for subject := range about {
			if strings.Contains(subject, apitest.AnswersOther) {
				return about, true
			}
		}
		return about, false
	})
	if got := apitest.CountRows(t, f.Database, `select count(*) from item_person_mentions where login = $1 and comment_id = $2::uuid`,
		apitest.MentionCarol, comment); got != 1 {
		t.Fatalf("carol has %d item_person_mentions rows for bob's comment, want one", got)
	}
}

func TestTwoRecordsAtOneDueTimeRecordOneReminder(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	f.clock.Advance(2*time.Hour + 123*time.Nanosecond)
	now := checkInStart.Add(2 * time.Hour)

	start := make(chan struct{})
	answers := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for index := range answers {
		wg.Go(func() {
			<-start
			answers[index] = f.record(t, f.Issue, view.ID, apitest.AnswersSession)
		})
	}
	close(start)
	wg.Wait()

	var won *recordedReminder
	var lost *notDueRefusal
	for _, answer := range answers {
		switch {
		case answer.Code == http.StatusCreated:
			got := apitest.DecodeBody[recordedReminder](t, answer)
			won = &got
		case answer.Code == http.StatusConflict && apitest.RefusalCode(answer.Body.Bytes()) == "CHECK_IN_NOT_DUE":
			requireConflictProblem(t, "the refused record", answer)
			got := apitest.DecodeBody[notDueRefusal](t, answer)
			lost = &got
		default:
			t.Fatalf("a record at the due time answered %d %s", answer.Code, answer.Body.String())
		}
	}
	if won == nil || lost == nil {
		t.Fatalf("two records at one due time answered %d and %d, want one 201 and one 409", answers[0].Code, answers[1].Code)
	}
	if !lost.DueAt.After(lost.Now) || !lost.DueAt.Equal(won.NextDueAt) || !lost.Now.Equal(now) {
		t.Fatalf("the refused record names due_at %s and now %s, want the winner's next due time %s, after now %s", lost.DueAt, lost.Now, won.NextDueAt, now)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders, want one", rows)
	}
}

func TestResumeAndReopenStartANewInterval(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	target := checkInTarget(f.Issue)
	requireNotDueUntil := func(step string, due time.Time) {
		t.Helper()
		refused := f.record(t, f.Issue, view.ID, apitest.AnswersSession)
		requireStatus(t, step, refused, http.StatusConflict, "CHECK_IN_NOT_DUE")
		if got := apitest.DecodeBody[notDueRefusal](t, refused); !got.DueAt.Equal(due) {
			t.Fatalf("%s: the refusal names due_at %s, want %s", step, got.DueAt, due)
		}
		f.clock.Set(due.Add(-time.Minute))
		requireStatus(t, step+", a minute before", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusConflict, "CHECK_IN_NOT_DUE")
		f.clock.Set(due)
		f.recorded(t, step+", at the due time", f.Issue, view.ID, apitest.AnswersSession)
	}

	due := checkInStart.Add(2 * time.Hour)
	f.clock.Set(due.Add(-30 * time.Minute))
	requireStatus(t, "bob's pause", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
	f.clock.Set(due.Add(2 * time.Hour))
	requireStatus(t, "bob's resume", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "active"}), "bob"), http.StatusOK, "")
	requireNotDueUntil("a record after the resume", due.Add(4*time.Hour))

	due = f.clock.Now().Add(2 * time.Hour)
	f.clock.Set(due.Add(-30 * time.Minute))
	f.setIssueStatus(t, f.Issue, "done")
	f.clock.Set(due.Add(2 * time.Hour))
	requireStatus(t, "a record while the issue is closed", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusConflict, "ISSUE_CLOSED")
	f.setIssueStatus(t, f.Issue, "todo")
	if last := f.lastChange(t, "the reopen"); last.Change != model.CheckInChangeReopened || last.CheckInID != view.ID {
		t.Fatalf("the reopen wrote %+v, want change reopened", last)
	}
	requireNotDueUntil("a record after the reopen", due.Add(4*time.Hour))
}

func TestACheckInPostClearsSilenceWhenTheCheckInClockRunsAhead(t *testing.T) {
	t.Parallel()
	f := newCheckInFixtureOn(t, time.Now().UTC().Add(3*time.Hour), nil)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	f.clock.Advance(2 * time.Hour)
	f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent {
		t.Fatalf("after the reminder the check-in reads %+v, want silent", got)
	}
	f.reply(t, thread, "The review merged: it is linked above.", apitest.AnswersSession)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != "" {
		t.Fatalf("after the agent's post the check-in reads %+v, want no mark", got)
	}
}

// TestASessionThatStartsLateGetsOneReminder: a session that first records after three due times
// passed gets one reminder, due at the first due time, two hours after the 09:00 turn-on, and its
// next due time is one interval after the record, so a second record at once is early.
func TestASessionThatStartsLateGetsOneReminder(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	late := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	due, next := time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC), time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	f.clock.Set(late)
	recorded := f.recorded(t, "the late record", f.Issue, view.ID, apitest.AnswersSession)
	if !recorded.Reminder.DueAt.Equal(due) || !recorded.Reminder.RecordedAt.Equal(late) || !recorded.NextDueAt.Equal(next) || !recorded.Now.Equal(late) {
		t.Fatalf("the late record answers due_at %s, recorded_at %s, next_due_at %s and now %s, want %s, %s, %s and %s",
			recorded.Reminder.DueAt, recorded.Reminder.RecordedAt, recorded.NextDueAt, recorded.Now, due, late, next, late)
	}
	again := f.record(t, f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "a second record at once", again, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if got := apitest.DecodeBody[notDueRefusal](t, again); !got.DueAt.Equal(next) || !got.Now.Equal(late) {
		t.Fatalf("the second record names due_at %s and now %s, want %s and %s", got.DueAt, got.Now, next, late)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders after three missed due times, want one", rows)
	}
}

func TestAChangedPromptAndIntervalReachTheNextReminder(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	f.clock.Set(checkInStart.Add(2*time.Hour + time.Minute))
	first := f.recorded(t, "the first reminder", f.Issue, view.ID, apitest.AnswersSession)
	if first.Reminder.Message != reminderMessage(f.Issue, view.ThreadID, approvedDefaultPrompt, checkInStart.Add(2*time.Hour)) || !first.Reminder.DueAt.Equal(checkInStart.Add(2*time.Hour)) {
		t.Fatalf("the first reminder is due %s with %q, want %s with the default prompt", first.Reminder.DueAt, first.Reminder.Message, checkInStart.Add(2*time.Hour))
	}

	const prompt = "Say what merged since the last reminder, with links."
	requireStatus(t, "bob's change of the prompt and the interval", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": prompt, "interval_hours": 4}), "bob"), http.StatusOK, "")
	due := first.Reminder.RecordedAt.Add(4 * time.Hour)
	f.clock.Set(due.Add(-time.Minute))
	early := f.record(t, f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "a record a minute before the new due time", early, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if got := apitest.DecodeBody[notDueRefusal](t, early); !got.DueAt.Equal(due) || !got.Now.Equal(due.Add(-time.Minute)) {
		t.Fatalf("the early record names due_at %s and now %s, want %s and a minute before", got.DueAt, got.Now, due)
	}
	f.clock.Set(due)
	second := f.recorded(t, "the record at the new due time", f.Issue, view.ID, apitest.AnswersSession)
	if second.Reminder.Message != reminderMessage(f.Issue, view.ThreadID, prompt, due) || !second.Reminder.DueAt.Equal(due) || !second.NextDueAt.Equal(due.Add(4*time.Hour)) {
		t.Fatalf("the second reminder is due %s with %q and next due %s, want %s with %q and four hours later",
			second.Reminder.DueAt, second.Reminder.Message, second.NextDueAt, due, prompt)
	}
	if listed := f.listOf(t, apitest.AnswersSession).CheckIns; len(listed) != 1 || listed[0].Prompt != prompt || listed[0].IntervalHours != 4 {
		t.Fatalf("the session lists %+v, want its one check-in with the new prompt every 4 hours", listed)
	}
}

func reminderMessage(issue, thread, prompt string, due time.Time) string {
	return checkins.Message(checkins.MessageInput{IssueKey: issue, ThreadID: thread, Person: "bob", DueAt: due, Prompt: prompt})
}

func TestARecordAnswersTheAgentsMessageAndTheThreadShowsThePromptAlone(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	reply := f.reply(t, thread, "A reply in the thread.", "alice")
	const prompt = "Say what you'd ship next.\nRun `dispatch results` and quote the \"why\"."
	requireStatus(t, "bob turns the check-in on", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": reply, "session_id": apitest.AnswersSession, "prompt": prompt}), "bob"), http.StatusOK, "")
	view := f.readIssue(t, f.Issue, "bob").CheckIn
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	answer := f.record(t, f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "the record", answer, http.StatusCreated, "")
	var body struct {
		Reminder map[string]json.RawMessage `json:"reminder"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the record's answer %s: %v", answer.Body.String(), err)
	}
	members := slices.Sorted(maps.Keys(body.Reminder))
	if want := []string{"due_at", "id", "message", "recorded_at"}; !slices.Equal(members, want) {
		t.Fatalf("the record's reminder has the members %v, want %v", members, want)
	}
	var message string
	if err := json.Unmarshal(body.Reminder["message"], &message); err != nil || message != reminderMessage(f.Issue, thread, prompt, checkInStart.Add(2*time.Hour)) {
		t.Fatalf("the record's message reads %q (%v), want\n%s", message, err, reminderMessage(f.Issue, thread, prompt, checkInStart.Add(2*time.Hour)))
	}

	read := f.send(t, http.MethodGet, checkInRemindersReadTarget(f.Issue), nil, "alice")
	requireStatus(t, "alice reads the issue's reminders", read, http.StatusOK, "")
	var lines struct {
		Reminders []map[string]json.RawMessage `json:"check_in_reminders"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &lines); err != nil || len(lines.Reminders) != 1 {
		t.Fatalf("the issue's reminder history reads %s (%v), want one reminder", read.Body.String(), err)
	}
	if !bytes.Equal(lines.Reminders[0]["id"], body.Reminder["id"]) {
		t.Fatalf("the reminder line names %s, want the record's event id %s", lines.Reminders[0]["id"], body.Reminder["id"])
	}
	var text string
	if _, shown := lines.Reminders[0]["message"]; shown || json.Unmarshal(lines.Reminders[0]["text"], &text) != nil || text != prompt {
		t.Fatalf("the thread's reminder line reads %s, want the text %q and no message", read.Body.String(), prompt)
	}
	var stored string
	if err := f.Database.Pool.QueryRow(t.Context(), `select payload->>'text' from events where type = 'check_in.reminded' and payload->>'check_in_id' = $1`, view.ID).Scan(&stored); err != nil || stored != prompt {
		t.Fatalf("the stored reminder holds %q (%v), want the prompt %q", stored, err, prompt)
	}
}

func TestRecordRefusals(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	early := f.turnOn(t, f.thread(t, "Early."), apitest.AnswersSession, "bob")
	onIssue := func(title, state string, closed bool) checkInView {
		t.Helper()
		issue := f.secondIssue(t, title)
		view := f.turnOn(t, f.threadOn(t, issue, title), apitest.AnswersSession, "bob")
		switch state {
		case model.CheckInStatePaused:
			requireStatus(t, "bob's pause on "+issue, f.send(t, http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
		case model.CheckInStateRemoved:
			requireStatus(t, "bob's removal on "+issue, f.send(t, http.MethodPatch, checkInTarget(issue), checkInBody(nil), "bob"), http.StatusOK, "")
		}
		if closed {
			f.setIssueStatus(t, issue, "done")
		}
		return view
	}
	paused := onIssue("Paused.", model.CheckInStatePaused, false)
	removed := onIssue("Removed.", model.CheckInStateRemoved, false)
	closedActive := onIssue("Closed and active.", model.CheckInStateActive, true)
	closedPaused := onIssue("Closed and paused.", model.CheckInStatePaused, true)
	closedRemoved := onIssue("Closed and removed.", model.CheckInStateRemoved, true)

	now := checkInStart.Add(time.Hour)
	f.clock.Set(now)
	cases := []struct {
		name, issue, checkIn, session string
		status                        int
		code                          string
	}{
		{"an id no check-in has", f.Issue, "00000000-0000-4000-8000-000000000000", apitest.AnswersSession, http.StatusNotFound, "CHECK_IN_NOT_FOUND"},
		{"an id that is no id", f.Issue, "not-a-check-in", apitest.AnswersSession, http.StatusNotFound, "CHECK_IN_NOT_FOUND"},
		{"a UUID URN normalized by the route", f.Issue, "urn:uuid:" + early.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_NOT_DUE"},
		{"another session", f.Issue, early.ID, apitest.AnswersOther, http.StatusForbidden, "CHECK_IN_OTHER_SESSION"},
		{"another session, on a removed check-in", removed.IssueKey, removed.ID, apitest.AnswersOther, http.StatusForbidden, "CHECK_IN_OTHER_SESSION"},
		{"a removed check-in", removed.IssueKey, removed.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"a removed check-in of a closed issue", closedRemoved.IssueKey, closedRemoved.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_REMOVED"},
		{"a closed issue", closedActive.IssueKey, closedActive.ID, apitest.AnswersSession, http.StatusConflict, "ISSUE_CLOSED"},
		{"a paused check-in of a closed issue", closedPaused.IssueKey, closedPaused.ID, apitest.AnswersSession, http.StatusConflict, "ISSUE_CLOSED"},
		{"a paused check-in", paused.IssueKey, paused.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_PAUSED"},
		{"a check-in before its due time", f.Issue, early.ID, apitest.AnswersSession, http.StatusConflict, "CHECK_IN_NOT_DUE"},
	}
	for index, test := range cases {
		key := "check-in-refusal-" + string(rune('a'+index))
		response := f.recordAs(t, "agent-token", test.issue, test.checkIn, test.session, key)
		requireStatus(t, test.name, response, test.status, test.code)
		if echoed := response.Header().Values(contracts.IdempotencyKeyHeader); len(echoed) != 1 || echoed[0] != key {
			t.Errorf("%s: the answer names the keys %q, want the request's own %q", test.name, echoed, key)
		}
	}
	refused := f.record(t, f.Issue, early.ID, apitest.AnswersSession)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(refused.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode the early refusal: %v", err)
	}
	got := apitest.DecodeBody[notDueRefusal](t, refused)
	if _, top := members["due_at"]; !top || !got.DueAt.Equal(checkInStart.Add(2*time.Hour)) || !got.Now.Equal(now) {
		t.Fatalf("the early refusal reads %s, want due_at %s and now %s at its top level", refused.Body.String(), checkInStart.Add(2*time.Hour), now)
	}
	cookie := apitest.DispatchRequest(t, f.Handler, http.MethodPost, checkInRemindersTarget(f.Issue), map[string]any{"check_in_id": early.ID}, "alice")
	requireStatus(t, "a person's cookie", cookie, http.StatusForbidden, "CHECK_IN_OTHER_SESSION")

	api.ServerDepsForTest(f.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Database}, ids)
	}
	f.clock.Set(checkInStart.Add(2 * time.Hour))
	const key = "check-in-recorded"
	first := f.recordAs(t, "agent-token", f.Issue, early.ID, apitest.AnswersSession, key)
	requireStatus(t, "the due record", first, http.StatusCreated, "")
	if echoed := first.Header().Values(contracts.IdempotencyKeyHeader); len(echoed) != 1 || echoed[0] != key {
		t.Errorf("the record names the keys %q, want %q", echoed, key)
	}
	var reminderEvent int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select id from events where type = 'check_in.reminded' and id = $1::text::bigint`,
		apitest.DecodeBody[recordedReminder](t, first).Reminder.ID).Scan(&reminderEvent); err != nil {
		t.Fatalf("read the reminder's event: %v", err)
	}
	if recipients := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, first).Recipients; recipients == nil || !recipients.Known ||
		len(recipients.Items) != 0 || !slices.Equal(recipients.EventIDs, []int64{reminderEvent}) {
		t.Errorf("the record names the recipients %+v, want a known empty audience of event %d", recipients, reminderEvent)
	}
	replayed := f.recordAs(t, "agent-token", f.Issue, early.ID, apitest.AnswersSession, key)
	requireStatus(t, "the record's replay", replayed, http.StatusCreated, "")
	if a, b := apitest.DecodeBody[recordedReminder](t, first), apitest.DecodeBody[recordedReminder](t, replayed); a.Reminder.ID != b.Reminder.ID {
		t.Fatalf("the replay answers reminder %s, want the first answer's %s", b.Reminder.ID, a.Reminder.ID)
	}
	recorded := apitest.DecodeBody[recordedReminder](t, first)
	wantURL := "dispatch://" + f.Issue + "/comment/" + early.ThreadID
	if recorded.Reminder.Message != reminderMessage(f.Issue, early.ThreadID, approvedDefaultPrompt, checkInStart.Add(2*time.Hour)) || !recorded.Reminder.DueAt.Equal(checkInStart.Add(2*time.Hour)) ||
		!recorded.NextDueAt.Equal(checkInStart.Add(4*time.Hour)) {
		t.Fatalf("the record answers %+v", recorded)
	}
	if rows := f.reminderEvents(t, early.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders after a record and its replay, want one", rows)
	}
	listed := f.listOf(t, apitest.AnswersSession)
	for _, checkIn := range listed.CheckIns {
		if checkIn.ID == removed.ID || checkIn.ID == closedRemoved.ID {
			t.Errorf("the session lists the removed check-in %s", checkIn.ID)
		}
		if checkIn.ID == early.ID && (checkIn.ThreadURL != wantURL || checkIn.NextDueAt == nil || !checkIn.NextDueAt.Equal(checkInStart.Add(4*time.Hour)) || !checkIn.IssueOpen) {
			t.Errorf("the session lists %+v, want next_due_at %s", checkIn, checkInStart.Add(4*time.Hour))
		}
		if checkIn.ID == closedActive.ID && (checkIn.IssueOpen || checkIn.NextDueAt != nil) {
			t.Errorf("the session lists the closed issue's check-in as %+v, want issue_open false and no next due time", checkIn)
		}
	}
	if len(listed.CheckIns) != 4 {
		t.Errorf("the session lists %d check-ins, want 4", len(listed.CheckIns))
	}
}

func TestTheEarlyRecordsRefusalDeclaresItsDueTimeAndNow(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	document, _ := tree.(map[string]any)
	content := apitest.OpenAPIAt(document, "paths", checkInRemindersTarget("{key}"), "post", "responses", "409", "content")
	var schemas []map[string]any
	var collect func(node map[string]any)
	collect = func(node map[string]any) {
		if reference, named := node["$ref"].(string); named {
			node = apitest.OpenAPIAt(document, "components", "schemas", strings.TrimPrefix(reference, api.SchemaPrefix))
		}
		arms, _ := node["anyOf"].([]any)
		for _, arm := range arms {
			armNode, _ := arm.(map[string]any)
			collect(armNode)
		}
		schemas = append(schemas, node)
	}
	for _, media := range content {
		collect(apitest.OpenAPIAt(media.(map[string]any), "schema"))
	}
	declares := slices.ContainsFunc(schemas, func(schema map[string]any) bool {
		properties, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)
		return properties["due_at"] != nil && properties["now"] != nil && slices.Contains(required, any("due_at")) && slices.Contains(required, any("now"))
	})
	if !declares {
		t.Fatalf("POST %s answers 409 with %v, want a schema that requires due_at and now", checkInRemindersTarget("{key}"), content)
	}
}

func TestTheCheckInClockHooksDeclareTheOffsetBody(t *testing.T) {
	t.Parallel()
	files, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	for _, file := range files {
		if file.Path == api.OpenAPITestHooksDocumentPath {
			if err := json.Unmarshal(file.Bytes, &document); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	for _, path := range []string{"/api/v1/check-ins/_test/clock", "/api/v2/_test/check-ins/clock"} {
		body := apitest.OpenAPIAt(document, "paths", path, "post", "requestBody")
		schema := apitest.OpenAPIAt(body, "content", "application/json", "schema")
		ref, _ := schema["$ref"].(string)
		offset := apitest.OpenAPIAt(document, "components", "schemas", strings.TrimPrefix(ref, api.SchemaPrefix), "properties", "offset_seconds")
		if body["required"] != true || offset["type"] != "integer" {
			t.Errorf("%s declares requestBody %v and offset_seconds %v, want a required JSON body with an integer offset", path, body, offset)
		}
	}
}

func personTokenListing(t *testing.T, f checkInFixture, owner string, projects ...string) string {
	t.Helper()
	plaintext, hash := apiaccess.NewAgentTokenForTest()
	if _, err := f.Database.Pool.Exec(t.Context(), `insert into agent_tokens (owner, name, token_hash, prefix, scopes, projects)
		values ($1, 'listing', $2, $3, $4, $5)`, owner, hash[:], plaintext[len("dsp_"):len("dsp_")+apiaccess.AgentTokenPrefixLengthForTest],
		[]string{model.ScopePerson}, projects); err != nil {
		t.Fatalf("insert %s's personal token: %v", owner, err)
	}
	return plaintext
}

// TestASessionsCheckInsAnswerOnlyCallersThatSeeTheirIssue checks project visibility for both
// personal tokens that name a session in the request and broker tokens that prove the assignment.
func TestASessionsCheckInsAnswerOnlyCallersThatSeeTheirIssue(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, time.Now().UTC().Add(-2*time.Hour).Truncate(time.Second),
		testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	sessionList := "/api/v2/agents/" + apitest.AnswersSession + "/check-ins"
	listsTheCheckIn := func(step string, response *httptest.ResponseRecorder) bool {
		t.Helper()
		requireStatus(t, step, response, http.StatusOK, "")
		return slices.ContainsFunc(apitest.DecodeBody[sessionCheckIns](t, response).CheckIns, func(listed sessionCheckIn) bool {
			return listed.ID == view.ID
		})
	}
	caller := testserver.NewBrokerCaller(t)
	const unlisted, listed = "assigned-session-unlisted", "assigned-session-lists-ans"
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session, answer.Person = apitest.AnswersSession, "alice"
	broker.Says(unlisted, answer)
	answer.Projects = []string{"ANS"}
	broker.Says(listed, answer)
	asAssigned := func(token, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, caller.Presenting(t, method, target, token, body))
		return response
	}
	target := checkInRemindersTarget(f.Issue)
	body := map[string]any{"check_in_id": view.ID}
	if !listsTheCheckIn("the assigned session lists the public check-in", asAssigned(unlisted, http.MethodGet, sessionList, nil)) {
		t.Fatalf("the assigned session without a project list does not see public check-in %s", view.ID)
	}
	f.clock.Advance(2 * time.Hour)
	publicRecord := asAssigned(unlisted, http.MethodPost, target, body)
	requireStatus(t, "the assigned session records a public reminder without a project list", publicRecord, http.StatusCreated, "")
	publicID := apitest.DecodeBody[recordedReminder](t, publicRecord).Reminder.ID

	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	mallory, alice := personTokenListing(t, f, "mallory", "ANS"), personTokenListing(t, f, "alice", "ANS")

	requireStatus(t, "mallory reads the issue's check-in", f.bearer(t, mallory, http.MethodGet, checkInReadTarget(f.Issue), nil, ""),
		http.StatusNotFound, "ISSUE_NOT_FOUND")
	if listsTheCheckIn("mallory lists the session's check-ins", f.bearer(t, mallory, http.MethodGet, sessionList, nil, "")) {
		t.Fatalf("mallory, who does not see %s, lists the session's check-in %s of it", f.Issue, view.ID)
	}
	hiddenList := f.bearer(t, mallory, http.MethodGet, checkInListTarget(apitest.AnswersSession), nil, "")
	unknownList := f.bearer(t, mallory, http.MethodGet, checkInListTarget("session-nobody-knows"), nil, "")
	if hiddenList.Code != unknownList.Code || hiddenList.Body.String() != unknownList.Body.String() {
		t.Fatalf("mallory lists %d %s for the session of the hidden issue and %d %s for a session nobody knows, want one answer",
			hiddenList.Code, hiddenList.Body, unknownList.Code, unknownList.Body)
	}
	if !listsTheCheckIn("alice lists the session's check-ins", f.bearer(t, alice, http.MethodGet, sessionList, nil, "")) {
		t.Fatalf("alice, who owns the project, does not list the session's check-in %s of %s", view.ID, f.Issue)
	}

	f.clock.Advance(2 * time.Hour)
	absent := apitest.NextIssueKey(t, f.Database, "ANS")
	hidden := f.recordAs(t, mallory, f.Issue, view.ID, apitest.AnswersSession, "")
	missing := f.recordAs(t, mallory, absent, view.ID, apitest.AnswersSession, "")
	requireStatus(t, "mallory records the session's reminder", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
	requireStatus(t, "mallory records on an issue that does not exist", missing, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if a, b := strings.ReplaceAll(hidden.Body.String(), f.Issue, "{key}"), strings.ReplaceAll(missing.Body.String(), absent, "{key}"); a != b {
		t.Fatalf("mallory's record on the hidden issue answers %s, and on a missing issue %s, want the same", a, b)
	}
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the check-in holds %d reminders after mallory's attempt, want only the public reminder", rows)
	}
	other := f.recordAs(t, alice, f.Issue, view.ID, apitest.AnswersOther, "")
	requireStatus(t, "alice's token records the reminder as another session", other, http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	if strings.Contains(other.Body.String(), apitest.AnswersSession) {
		t.Fatalf("the refusal of another session names the check-in's session: %s", other.Body.String())
	}

	requireStatus(t, "the assigned session without project access reads the issue's check-in",
		asAssigned(unlisted, http.MethodGet, checkInReadTarget(f.Issue), nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
	requireStatus(t, "the same token cannot read the private issue",
		asAssigned(unlisted, http.MethodGet, "/api/v2/issues/"+f.Issue, nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
	comment := asAssigned(unlisted, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments",
		map[string]any{"body": "An answer to the prompt."})
	requireStatus(t, "the same token cannot answer in the private issue", comment, http.StatusNotFound, "")
	if listsTheCheckIn("the assigned session without project access lists its check-ins", asAssigned(unlisted, http.MethodGet, sessionList, nil)) {
		t.Fatalf("the assigned session without project access lists check-in %s", view.ID)
	}
	requireStatus(t, "the assigned session without project access records a reminder",
		asAssigned(unlisted, http.MethodPost, target, body), http.StatusNotFound, "ISSUE_NOT_FOUND")
	requireStatus(t, "the assigned session without project access reads the issue's reminders",
		asAssigned(unlisted, http.MethodGet, checkInRemindersReadTarget(f.Issue), nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
	if rows := f.reminderEvents(t, view.ID); rows != 1 {
		t.Fatalf("the assigned session without project access left %d reminders, want only the public reminder", rows)
	}
	f.clock.Advance(11 * time.Minute)
	ownerView := f.send(t, http.MethodGet, checkInReadTarget(f.Issue), nil, "alice")
	requireStatus(t, "the owner reads the overdue check-in", ownerView, http.StatusOK, "")
	if current := apitest.DecodeBody[issueCheckIn](t, ownerView).CheckIn; current == nil || current.Mark.Kind != model.CheckInMarkNotReminded {
		t.Fatalf("the owner reads %s after the reminder was refused, want a Not reminded mark", ownerView.Body)
	}
	if !listsTheCheckIn("the assigned session lists its check-in with ANS in its credential", asAssigned(listed, http.MethodGet, sessionList, nil)) {
		t.Fatalf("the assigned session with ANS access does not list check-in %s", view.ID)
	}
	recorded := asAssigned(listed, http.MethodPost, target, body)
	requireStatus(t, "the assigned session records its private reminder with ANS in its credential", recorded, http.StatusCreated, "")
	history := asAssigned(listed, http.MethodGet, checkInRemindersReadTarget(f.Issue), nil)
	requireStatus(t, "the assigned session with project access reads the issue's reminders", history, http.StatusOK, "")
	reminders := apitest.DecodeBody[issueCheckInReminders](t, history).Reminders
	id := apitest.DecodeBody[recordedReminder](t, recorded).Reminder.ID
	if len(reminders) != 2 || reminders[0].ID != publicID || reminders[1].ID != id {
		t.Fatalf("the assigned session reads reminders %+v, want its public reminder %s and private reminder %s", reminders, publicID, id)
	}
}

func TestACheckInHidesItsSessionFromAReaderWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	requireStatus(t, "alice creates a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}, "alice"), http.StatusCreated, "")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	mallory, alice := personTokenListing(t, f, "mallory", "ANS"), personTokenListing(t, f, "alice", "ANS", "PRIV")
	list := func(who, token, session string) (string, []sessionCheckIn) {
		t.Helper()
		response := f.bearer(t, token, http.MethodGet, "/api/v2/agents/"+session+"/check-ins", nil, "")
		requireStatus(t, who+" lists the check-ins of "+session, response, http.StatusOK, "")
		return response.Body.String(), apitest.DecodeBody[sessionCheckIns](t, response).CheckIns
	}
	requireListed := func(when, who, token string) {
		t.Helper()
		if body, listed := list(who, token, apitest.AnswersSession); len(listed) != 1 || listed[0].ID != view.ID {
			t.Fatalf("%s, %s lists %s, want the check-in %s", when, who, body, view.ID)
		}
	}

	const title = "The private agent"
	apitest.SeedExec(t, f.Database, "the title of the session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
		on conflict (session_id) do update set title = excluded.title`, apitest.AnswersSession, title)
	requireTimes := func(step string, response *httptest.ResponseRecorder, want int) {
		t.Helper()
		requireStatus(t, step, response, http.StatusOK, "")
		if got := strings.Count(response.Body.String(), title); got != want {
			t.Fatalf("%s: the answer holds the session's title %d times, want %d: %s", step, got, want, response.Body.String())
		}
	}
	requireTitle := func(when, who string, target func(string) string, want int) {
		t.Helper()
		path := target(f.Issue)
		requireTimes(when+", "+who+" reads "+path, f.send(t, http.MethodGet, path, nil, who), want)
	}

	requireListed("before the session is placed", "mallory", mallory)
	requireTitle("before the session is placed", "mallory", checkInReadTarget, 1)
	requireTimes("before the session is placed, bob changes the check-in",
		f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": "What is left?"}), "bob"), 1)
	apitest.SeedExec(t, f.Database, "place the session", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, apitest.AnswersSession)
	requireTimes("after the session is placed, bob changes the check-in",
		f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": "What else is left?"}), "bob"), 0)
	hidden, _ := list("mallory", mallory, apitest.AnswersSession)
	unknown, none := list("mallory", mallory, "session-nobody-knows")
	if hidden != unknown || len(none) != 0 {
		t.Fatalf("mallory gets %s for a session of a private project and %s for one that nobody knows, want one empty answer", hidden, unknown)
	}
	filtered := f.bearer(t, mallory, http.MethodGet, checkInListTarget(apitest.AnswersSession), nil, "")
	requireTimes("after the session is placed, mallory lists the issues whose check-in names the session", filtered, 0)
	if listed := sessionCheckInsOf(t, filtered).CheckIns; len(listed) != 1 || listed[0].ID != view.ID {
		t.Fatalf("after the session is placed, mallory, who reads ANS and not PRIV, lists %s, want the check-in %s", filtered.Body, view.ID)
	}
	requireListed("after the session is placed", "alice, who owns the project,", alice)
	requireTimes("after the session is placed, alice lists the issues whose check-in names the session",
		f.bearer(t, alice, http.MethodGet, checkInListTarget(apitest.AnswersSession), nil, ""), 1)
	f.clock.Advance(2 * time.Hour)
	f.recorded(t, "the placed session records its reminder", f.Issue, view.ID, apitest.AnswersSession)
	for _, target := range []func(string) string{checkInReadTarget, checkInRemindersReadTarget} {
		requireTitle("after the session is placed", "alice", target, 1)
		requireTitle("after the session is placed", "mallory", target, 0)
	}
}

func TestAReminderReplayRechecksTheCallersProjectAccess(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	requireStatus(t, "create PUB", apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "PUB", "name": "Public project"}, "alice"), http.StatusCreated, "")
	wide := personTokenListing(t, f, "alice", "ANS")
	narrow := personTokenListing(t, f, "alice", "PUB")
	f.clock.Advance(2 * time.Hour)
	send := func(token, key string) *httptest.ResponseRecorder {
		return f.recordAs(t, token, f.Issue, "urn:uuid:"+view.ID, apitest.AnswersSession, key)
	}

	const key = "record-check-in"
	first := send(wide, key)
	requireStatus(t, "the token with access records the reminder", first, http.StatusCreated, "")
	requireStatus(t, "the token without access with a fresh key", send(narrow, "new-key"), http.StatusNotFound, "ISSUE_NOT_FOUND")
	requireStatus(t, "the token without access with the original key", send(narrow, key), http.StatusNotFound, "ISSUE_NOT_FOUND")
	const refusedKey = "wrong-session-reminder"
	requireStatus(t, "the visible check-in refuses the other session",
		f.recordAs(t, wide, f.Issue, view.ID, apitest.AnswersOther, refusedKey), http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	requireStatus(t, "the saved refusal does not reveal the hidden check-in",
		f.recordAs(t, narrow, f.Issue, view.ID, apitest.AnswersOther, refusedKey), http.StatusNotFound, "ISSUE_NOT_FOUND")
	replay := send(wide, key)
	requireStatus(t, "the token with access replays the reminder", replay, http.StatusCreated, "")
	if !apitest.Replayed(replay) || apitest.DecodeBody[recordedReminder](t, replay).Reminder.ID != apitest.DecodeBody[recordedReminder](t, first).Reminder.ID {
		t.Fatalf("the token with access did not get its original reminder: %s", replay.Body.String())
	}
}

func TestTheNewSessionDoesNotReplayTheFormerSessionsReminder(t *testing.T) {
	t.Parallel()
	for _, visibility := range []struct {
		name    string
		private bool
	}{
		{name: "public"},
		{name: "private", private: true},
	} {
		t.Run(visibility.name, func(t *testing.T) {
			t.Parallel()
			checkReminderReplayAfterReassignment(t, visibility.private)
		})
	}
}

func checkReminderReplayAfterReassignment(t *testing.T, private bool) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "alice")
	if private {
		testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	}
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person = "alice"
	if private {
		answer.Projects = []string{"ANS"}
	}
	const former, current = "former-check-in-session", "current-check-in-session"
	answer.Session = apitest.AnswersSession
	broker.Says(former, answer)
	answer.Session = apitest.AnswersOther
	broker.Says(current, answer)
	send := func(token, key string) *httptest.ResponseRecorder {
		t.Helper()
		req := caller.Presenting(t, http.MethodPost, checkInRemindersTarget(f.Issue), token,
			map[string]string{"check_in_id": view.ID})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, req)
		return response
	}
	const refusedKey = "former-session-early-reminder"
	requireStatus(t, "the assigned session records too early", send(former, refusedKey), http.StatusConflict, "CHECK_IN_NOT_DUE")
	earlyReplay := send(former, refusedKey)
	requireStatus(t, "the writer can replay its early refusal", earlyReplay, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if !apitest.Replayed(earlyReplay) {
		t.Fatalf("the early refusal was not replayed: %s", earlyReplay.Body)
	}

	f.clock.Advance(2 * time.Hour)
	const heldKey = "former-session-reminder"
	requireStatus(t, "the original session records its reminder", send(former, heldKey), http.StatusCreated, "")
	reassigned := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "alice")
	requireStatus(t, "reassign the check-in to another session of Alice", reassigned, http.StatusOK, "")
	f.clock.Advance(2 * time.Hour)
	t.Run("former session's own receipt", func(t *testing.T) {
		repeat := send(former, heldKey)
		requireStatus(t, "the writer is no longer assigned", repeat, http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
		if apitest.Replayed(repeat) {
			t.Fatalf("the former session replayed its receipt: %s", repeat.Body)
		}
	})
	t.Run("new session uses the former session's receipt key", func(t *testing.T) {
		requireStatus(t, "the new session does not replay the old session's reminder", send(current, heldKey), http.StatusCreated, "ANSWER_NOT_KEPT")
	})
	t.Run("new session uses the former session's refusal key", func(t *testing.T) {
		requireStatus(t, "the new session does not replay the old session's early refusal", send(current, refusedKey), http.StatusConflict, "ANSWER_NOT_KEPT")
	})
	if got := f.reminderEvents(t, view.ID); got != 1 {
		t.Fatalf("the refused repeat left %d reminders, want one", got)
	}
	requireStatus(t, "the new session records its own reminder", send(current, "new-session-reminder"), http.StatusCreated, "")
}

func TestAReminderCannotBeRecordedOrReplayedOnAnotherIssue(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	other := f.secondIssue(t, "Another issue for the same session")
	otherView := f.turnOn(t, f.threadOn(t, other, "Report on this issue too."), apitest.AnswersSession, "bob")
	f.clock.Advance(2 * time.Hour)
	send := func(issue, key string) *httptest.ResponseRecorder {
		t.Helper()
		return f.recordAs(t, "agent-token", issue, view.ID, apitest.AnswersSession, key)
	}
	requireStatus(t, "a fresh request on the wrong issue", send(other, "wrong-issue"), http.StatusNotFound, "CHECK_IN_NOT_FOUND")
	for _, checkIn := range []string{view.ID, otherView.ID} {
		if rows := f.reminderEvents(t, checkIn); rows != 0 {
			t.Fatalf("the wrong issue request wrote %d reminders of %s, want none", rows, checkIn)
		}
	}

	const key = "record-check-in-on-its-issue"
	first := send(f.Issue, key)
	requireStatus(t, "the request on the check-in's issue", first, http.StatusCreated, "")
	f.clock.Advance(2 * time.Hour)
	wrong := send(other, key)
	requireStatus(t, "the completed request's key on the wrong issue", wrong, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	if apitest.Replayed(wrong) {
		t.Fatalf("the request on %s replayed a reminder of %s: %s", other, f.Issue, wrong.Body.String())
	}
	replay := send(f.Issue, key)
	requireStatus(t, "a repeat on the check-in's issue", replay, http.StatusCreated, "")
	if !apitest.Replayed(replay) || apitest.DecodeBody[recordedReminder](t, replay).Reminder.ID != apitest.DecodeBody[recordedReminder](t, first).Reminder.ID {
		t.Fatalf("the repeat did not replay the original reminder: %s", replay.Body.String())
	}
	if own, other := f.reminderEvents(t, view.ID), f.reminderEvents(t, otherView.ID); own != 1 || other != 0 {
		t.Fatalf("the two issues hold %d and %d reminders, want one on the check-in's issue and none on the other", own, other)
	}
}

func TestASessionListReadsProjectAccessWithTheCheckIns(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	token := personTokenListing(t, f, "mallory", "ANS")
	ctx := t.Context()
	gate, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `lock table check_ins in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- f.bearer(t, token, http.MethodGet, "/api/v2/agents/"+apitest.AnswersSession+"/check-ins", nil, "")
	}()
	storetest.WaitForLockWaiters(t, gate, 1)
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	const prompt = "A prompt written after the project became private."
	if _, err := gate.Exec(ctx, `update check_ins set prompt = $1 where id = $2`, prompt, view.ID); err != nil {
		t.Fatal(err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the list after the table lock is released", answered)
	requireStatus(t, "the session list after the visibility change", response, http.StatusOK, "")
	if got := apitest.DecodeBody[sessionCheckIns](t, response); len(got.CheckIns) != 0 {
		t.Fatalf("the caller without project access saw check-ins %+v", got.CheckIns)
	}
}

// A page of the issue list judges its rows by the viewer of the snapshot that reads their check-ins,
// on the first page, on a page read with changed_after and on a later page of a continued list: a
// caller who loses the project before that snapshot reads no row of it, and no row without its
// check-in.
func TestAListPageJudgesItsRowsAndTheirCheckInsByOneViewer(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name, target string
		later        bool
	}{
		{name: "the first page", target: "/api/v2/issues?include=check_in"},
		{name: "a page read with changed_after", target: "/api/v2/issues?include=check_in&changed_after=0"},
		{name: "a later page", target: checkInListTarget(apitest.AnswersSession) + "&continuation=true&limit=1", later: true},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			gate := newStatementGate("begin isolation level repeatable read")
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{Tracer: gate})
			f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
			second := f.secondIssue(t, "Paint the north fence")
			f.turnOn(t, f.threadOn(t, second, "Report here too."), apitest.AnswersSession, "bob")
			testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
			token := personTokenListing(t, f, "mallory", "ANS")
			target := read.target
			if read.later {
				first := f.bearer(t, token, http.MethodGet, target, nil, "")
				requireStatus(t, "the first page of the continued list", first, http.StatusOK, "")
				target, _ = apitest.NextTargetOf(t, first)
			}
			response := gate.hold(t, f, read.name, func() *httptest.ResponseRecorder {
				return f.bearer(t, token, http.MethodGet, target, nil, "")
			})
			if read.later && response.Code == http.StatusGone && apitest.ResponseCode(t, response) == "PAGE_TOKEN_EXPIRED" {
				return
			}
			requireStatus(t, read.name+" after ANS became private", response, http.StatusOK, "")
			page := apitest.DecodeBody[checkInListPage](t, response)
			for _, item := range page.Items {
				if item.Key == f.Issue || item.Key == second {
					t.Fatalf("the caller who lost ANS before the snapshot reads %s with check_in %+v: %s", item.Key, item.CheckIn, response.Body)
				}
			}
			if page.Total != nil && *page.Total != 0 {
				t.Fatalf("the caller who lost ANS before the snapshot counts %d issues: %s", *page.Total, response.Body)
			}
		})
	}
}

// statementGate holds the first statement that holds fragment, once armed, until release closes.
type statementGate struct {
	fragment         string
	armed            atomic.Bool
	started, release chan struct{}
}

func newStatementGate(fragment string) *statementGate {
	return &statementGate{fragment: fragment, started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *statementGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, g.fragment) && g.armed.CompareAndSwap(true, false) {
		g.started <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*statementGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// hold sends a request held at the gate's statement, makes ANS private while it waits there, and
// answers what the request answers after it goes on.
func (g *statementGate) hold(t *testing.T, f checkInFixture, step string, send func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	release := sync.OnceFunc(func() { close(g.release) })
	defer release()
	g.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send() }()
	testwait.Receive(t, step+" at its held statement", g.started)
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	release()
	return testwait.Receive(t, step+" after ANS became private", answered)
}

func TestAnIssuesCheckInAnswersEachReadOnlyTokenAsAnotherIssueReadDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	issue := testserver.SeedProject(t, rig, "WORK", "Work").Issue
	answers := ciphertokentest.NarrowedAnswers(t, caller.Jkt, apitest.BrokerTestSession, time.Now().Add(time.Hour).Unix())
	compare := func(when string) {
		t.Helper()
		for kind, answer := range answers {
			token := "narrowed-from-a-" + kind
			rig.Broker.Says(token, answer)
			for _, key := range []string{issue, "WORK-404"} {
				read := func(resource string) string {
					response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+key+resource, token, nil))
					return fmt.Sprintf("%d %s", response.Code, apitest.RefusalCode(response.Body.Bytes()))
				}
				want := read("?include=pull_request")
				for _, resource := range []string{"?include=check_in", "?include=check_in_reminders"} {
					if got := read(resource); got != want {
						t.Errorf("%s, the token narrowed from a %s reads %s of %s: %s, and its attestations: %s", when, kind, resource, key, got, want)
					}
				}
			}
		}
	}
	compare("while no project is private")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "WORK")
	compare("once WORK is private")
}

func TestAnIssuesCheckInReadsProjectAccessWithTheCheckIn(t *testing.T) {
	t.Parallel()
	for resource, target := range map[string]func(string) string{"check-in": checkInReadTarget, "reminders": checkInRemindersReadTarget} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			gate := newStatementGate("begin isolation level repeatable read")
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{Tracer: gate})
			view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
			f.clock.Advance(2 * time.Hour)
			record := f.recorded(t, "the session records its reminder", f.Issue, view.ID, apitest.AnswersSession)
			testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
			token := personTokenListing(t, f, "mallory", "ANS")
			read := func() *httptest.ResponseRecorder {
				return f.bearer(t, token, http.MethodGet, target(f.Issue), nil, "")
			}
			initial := read()
			requireStatus(t, "the read of the open project", initial, http.StatusOK, "")
			if resource == "reminders" {
				lines := apitest.DecodeBody[issueCheckInReminders](t, initial).Reminders
				if len(lines) != 1 || lines[0].ID != record.Reminder.ID {
					t.Fatalf("the open project answers %+v, want reminder %s", lines, record.Reminder.ID)
				}
			}
			release := sync.OnceFunc(func() { close(gate.release) })
			defer release()
			gate.armed.Store(true)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- read() }()
			testwait.Receive(t, "the read's snapshot", gate.started)
			testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
			release()
			after := testwait.Receive(t, "the read after its snapshot", answered)
			requireStatus(t, "the read whose check-in snapshot follows the visibility change", after, http.StatusOK, "")
			member, want := "check_in", "null"
			if resource == "reminders" {
				member, want = "check_in_reminders", "[]"
			}
			if got := string(members(t, after)[member]); got != want {
				t.Fatalf("the read whose check-in snapshot follows the visibility change holds %s %s, want %s", member, got, want)
			}
		})
	}
}

func TestAnIssuesCheckInReadsItsSessionsTitleByTheAccessOfItsSnapshot(t *testing.T) {
	t.Parallel()
	for resource, target := range map[string]func(string) string{"check-in": checkInReadTarget, "reminders": checkInRemindersReadTarget} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			gate := newStatementGate("begin isolation level repeatable read")
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{Tracer: gate})
			view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
			f.clock.Advance(2 * time.Hour)
			f.recorded(t, "the session records its reminder", f.Issue, view.ID, apitest.AnswersSession)
			requireStatus(t, "alice creates a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}, "alice"), http.StatusCreated, "")
			testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
			const title = "The private agent"
			apitest.SeedExec(t, f.Database, "the title of the session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
				on conflict (session_id) do update set title = excluded.title`, apitest.AnswersSession, title)
			apitest.SeedExec(t, f.Database, "place the session", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, apitest.AnswersSession)
			requireSessionAndTitle := func(step string, response *httptest.ResponseRecorder, want int) {
				t.Helper()
				requireStatus(t, step, response, http.StatusOK, "")
				if !strings.Contains(response.Body.String(), fmt.Sprintf(`"session_id":%q`, apitest.AnswersSession)) {
					t.Fatalf("%s: the answer omits the assigned session ID: %s", step, response.Body.String())
				}
				if got := strings.Count(response.Body.String(), title); got != want {
					t.Fatalf("%s: the answer holds the session's title %d times, want %d: %s", step, got, want, response.Body.String())
				}
			}
			read := func() *httptest.ResponseRecorder {
				return f.send(t, http.MethodGet, target(f.Issue), nil, "mallory")
			}
			requireSessionAndTitle("the read while the session's project is open", read(), 1)
			release := sync.OnceFunc(func() { close(gate.release) })
			defer release()
			gate.armed.Store(true)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- read() }()
			testwait.Receive(t, "the read's snapshot", gate.started)
			testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
			release()
			requireSessionAndTitle("the read whose snapshot follows the change of the session's project", testwait.Receive(t, "the read after its snapshot", answered), 0)
		})
	}
}

func TestAnIssuesCheckInHidesTheDaemonOfAnUnreadableProject(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{
		BrokerTokens: apitest.StubBrokerTokens(t, broker),
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.AnswersSession {
			return false
		}
		http.NotFound(w, r)
		return true
	})
	const project, daemon = "VAULT", "legion-daemon:VAULT"
	requireStatus(t, "create the daemon's project", f.send(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": "Vault"}, "alice"), http.StatusCreated, "")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	f.claim(t, f.Issue, apitest.AnswersSession)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")

	caller := testserver.NewBrokerCaller(t)
	const token = "check-in-daemon"
	broker.Says(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	asDaemon := func(method, target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, caller.Presenting(t, method, target, token, body))
		return response
	}
	refused := f.setCheckIn(t, f.Issue, map[string]any{"session_id": daemon}, "bob")
	requireStatus(t, "direct assignment of the daemon", refused, http.StatusBadRequest, "INVALID_INPUT")
	requireStatus(t, "the daemon takes over the claim", asDaemon(http.MethodPut, checkInTarget(f.Issue)+"/claim",
		map[string]any{}), http.StatusOK, "")
	if last := f.lastChange(t, "the daemon's takeover"); last.Change != model.CheckInChangeClaimTakeover || last.SessionID != daemon {
		t.Fatalf("the takeover wrote %+v, want a check-in assignment to %s", last, daemon)
	}
	f.clock.Advance(2 * time.Hour)
	recorded := asDaemon(http.MethodPost, checkInRemindersTarget(f.Issue), map[string]any{"check_in_id": view.ID})
	requireStatus(t, "the daemon records its reminder", recorded, http.StatusCreated, "")
	reminder := apitest.DecodeBody[recordedReminder](t, recorded).Reminder

	requireAssignment := func(surface, reader, want string, got *checkInView) {
		t.Helper()
		if got == nil || got.ID != view.ID || got.SessionID != want || got.SessionTitle != "" {
			t.Errorf("%s reads check-in %+v on %s, want %s with session_id %q and an empty title", reader, got, surface, view.ID, want)
		}
	}
	requireSession := func(reader, want string) {
		t.Helper()
		requireAssignment(checkInReadTarget(f.Issue), reader, want, f.readIssue(t, f.Issue, reader).CheckIn)
		if got := f.readReminders(t, f.Issue, reader); len(got) != 1 || got[0].ID != reminder.ID || got[0].SessionID != want || got[0].SessionTitle != "" {
			t.Errorf("%s reads reminders %+v, want %s with session_id %q and an empty title", reader, got, reminder.ID, want)
		}
		query := "?include=check_in&key=" + f.Issue
		for _, path := range []string{"/api/v2/issues", "/api/v2/projects/ANS/issues"} {
			response := f.send(t, http.MethodGet, path+query, nil, reader)
			requireStatus(t, path+" for "+reader, response, http.StatusOK, "")
			items := apitest.DecodeBody[checkInListPage](t, response).Items
			if len(items) != 1 || items[0].Key != f.Issue {
				t.Fatalf("%s reads %s on %s, want only %s", reader, response.Body, path, f.Issue)
			}
			requireAssignment(path, reader, want, items[0].CheckIn)
		}
	}
	requireSession("mallory", daemon)
	change := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue),
			checkInBody(map[string]any{"prompt": "Report the next change."}), "bob", "check-in-with-daemon")
	}
	first := change()
	requireStatus(t, "the owner's change before the daemon's project becomes private", first, http.StatusOK, "")
	if got := checkInOf(t, first); got.SessionID != daemon || got.SessionTitle != "" {
		t.Fatalf("the first write read check-in %+v, want the daemon ID and an empty title", got)
	}
	visibleReplay := change()
	requireStatus(t, "the owner's kept answer while the daemon's project is visible", visibleReplay, http.StatusOK, "")
	if !apitest.Replayed(visibleReplay) || !bytes.Equal(first.Body.Bytes(), visibleReplay.Body.Bytes()) {
		t.Fatalf("the visible replay changed the response bytes: first %q, replay %q", first.Body, visibleReplay.Body)
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, project)
	requireSession("alice", daemon)
	requireSession("mallory", "")
	replay := change()
	requireStatus(t, "the owner's kept answer after the daemon's project becomes private", replay, http.StatusOK, "")
	if !apitest.Replayed(replay) {
		t.Fatalf("the owner receives a new answer when replaying the check-in write")
	}
	replayed := checkInOf(t, replay)
	requireAssignment("kept PATCH response", "bob", "", &replayed)
	suffix := func(response *httptest.ResponseRecorder) string {
		body := response.Body.String()
		return body[strings.LastIndexByte(body, '}')+1:]
	}
	if got, want := suffix(replay), suffix(first); got != want {
		t.Errorf("the replay's JSON ends with %q, want the original suffix %q", got, want)
	}

	fresh := f.setCheckIn(t, f.Issue, map[string]any{"prompt": "Report the result."}, "bob")
	requireStatus(t, "the owner's new change after the daemon's project becomes private", fresh, http.StatusOK, "")
	updated := checkInOf(t, fresh)
	requireAssignment("new PATCH response", "bob", "", &updated)
}

func TestACheckInChangeAndDeleteReplayRecheckProjectAccess(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	put := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"interval_hours": 4}), "bob", key)
	}
	remove := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), checkInBody(nil), "bob", key)
	}
	const putKey, deleteKey = "change-check-in", "delete-check-in"
	requireStatus(t, "the owner's change", put(putKey), http.StatusOK, "")
	requireStatus(t, "the owner's delete", remove(deleteKey), http.StatusOK, "")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	requireStatus(t, "the former reader's new change", put("new-change"), http.StatusNotFound, "ISSUE_NOT_FOUND")
	requireStatus(t, "the former reader's new delete", remove("new-delete"), http.StatusNotFound, "ISSUE_NOT_FOUND")
	if response := put(putKey); response.Code != http.StatusNotFound {
		t.Errorf("the former reader's replay of the change answered %d %s, want 404", response.Code, response.Body.String())
	}
	if response := remove(deleteKey); response.Code != http.StatusNotFound {
		t.Errorf("the former reader's replay of the delete answered %d %s, want 404", response.Code, response.Body.String())
	}
}

// TestAReminderKeyGivesItsAnswerOnlyToTheSessionThatSentIt checks that a login's key, which all its
// callers share, never gives a session's kept reminder answer to a sign-in, which records no reminder.
func TestAReminderKeyGivesItsAnswerOnlyToTheSessionThatSentIt(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	f.clock.Set(*view.NextDueAt)
	body := map[string]any{"check_in_id": view.ID, "actor": apitest.AnswersActor(apitest.AnswersSession)}
	const key = "a-session-records"
	requireStatus(t, "the session records through its person's token",
		f.bearer(t, personTokenListing(t, f, "alice", "ANS"), http.MethodPost, checkInRemindersTarget(f.Issue), body, key), http.StatusCreated, "")
	signIn := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPost, checkInRemindersTarget(f.Issue), body, "alice", key)
	}
	fresh := signIn("a-sign-in-records")
	requireStatus(t, "the sign-in records a reminder of its own", fresh, http.StatusForbidden, "")
	repeat := signIn(key)
	requireStatus(t, "the sign-in repeats the session's key", repeat, http.StatusForbidden, "")
	if apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), `"reminder"`) {
		t.Fatalf("the sign-in got the session's reminder: %s", repeat.Body)
	}
}

// TestACheckInRepeatHoldsThePartsCallerRule checks that a repeat under a login's key is refused to a
// caller that the write refuses, as the caller's own request is.
func TestACheckInRepeatHoldsThePartsCallerRule(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.Scope = "bob", apitest.AnswersSession, "dispatch.write"
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopeNamed, []string{"ANS"}
	broker.Says("a-session-only-token", answer)
	bySession := func(method, target string, body map[string]any, key string) *httptest.ResponseRecorder {
		req := caller.Presenting(t, method, target, "a-session-only-token", body)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, req)
		return response
	}
	change := checkInBody(map[string]any{"prompt": "A prompt that the owner sets."})
	const changeKey = "the-owner-changes-the-check-in"
	requireStatus(t, "the owner changes the check-in", apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), change, "bob", changeKey), http.StatusOK, "")
	requireStatus(t, "the session changes the check-in", bySession(http.MethodPatch, checkInTarget(f.Issue), change, "the-session-changes-it"), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	repeat := bySession(http.MethodPatch, checkInTarget(f.Issue), change, changeKey)
	requireStatus(t, "the session repeats the owner's key", repeat, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	if apitest.Replayed(repeat) {
		t.Fatalf("the session got the owner's change: %s", repeat.Body)
	}

	f.clock.Set(*view.NextDueAt)
	remind := map[string]any{"check_in_id": view.ID}
	const remindKey = "the-session-records"
	requireStatus(t, "the session records its reminder", bySession(http.MethodPost, checkInRemindersTarget(f.Issue), remind, remindKey), http.StatusCreated, "")
	repeat = apitest.KeyedRequest(t, f.Handler, http.MethodPost, checkInRemindersTarget(f.Issue), remind, "bob", remindKey)
	requireStatus(t, "the owner's sign-in repeats the session's key", repeat, http.StatusForbidden, "")
	if apitest.Replayed(repeat) {
		t.Fatalf("the sign-in got the session's reminder: %s", repeat.Body)
	}
}

// TestAKeptCheckInAnswerReadsItsSessionTitleAgain checks that a repeat gives the session's title
// only to a caller who may still see the session, as a fresh write does.
func TestAKeptCheckInAnswerReadsItsSessionTitleAgain(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	requireStatus(t, "create a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}, "alice"), http.StatusCreated, "")
	const title = "The title of a session that turns private"
	apitest.SeedExec(t, f.Database, "title the session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
		on conflict (session_id) do update set title = excluded.title`, apitest.AnswersSession, title)
	apitest.SeedExec(t, f.Database, "put the session in the project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, apitest.AnswersSession)
	change := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": "A changed prompt."}), "bob", key)
	}
	const key = "the-owner-changes-the-prompt"
	first := change(key)
	requireStatus(t, "the owner changes the check-in while the session shows", first, http.StatusOK, "")
	if !strings.Contains(first.Body.String(), title) {
		t.Fatalf("the first answer lacks the session's title: %s", first.Body)
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
	fresh := change("a-new-key")
	requireStatus(t, "a new change after the session's project turns private", fresh, http.StatusOK, "")
	if strings.Contains(fresh.Body.String(), title) {
		t.Fatalf("control: a new change shows the hidden title: %s", fresh.Body)
	}
	repeat := change(key)
	requireStatus(t, "the repeat", repeat, http.StatusOK, "")
	if !apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), title) {
		t.Fatalf("the repeat (replayed %t) shows the hidden title: %s", apitest.Replayed(repeat), repeat.Body)
	}
	var kept struct {
		CheckIn struct {
			SessionID    string  `json:"session_id"`
			SessionTitle *string `json:"session_title"`
		} `json:"check_in"`
	}
	if err := json.Unmarshal(repeat.Body.Bytes(), &kept); err != nil || kept.CheckIn.SessionID != apitest.AnswersSession ||
		kept.CheckIn.SessionTitle == nil || *kept.CheckIn.SessionTitle != "" {
		t.Fatalf("the repeat's check-in is not the kept one with an empty title (%v): %s", err, repeat.Body)
	}
}

// TestAReminderKeyThatKeptNoAnswerTextAnswersEachSessionTheCheckInNames checks a repeat under a key
// that committed and lost the text of its answer, from the session that sent it and from another.
func TestAReminderKeyThatKeptNoAnswerTextAnswersEachSessionTheCheckInNames(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	f.clock.Set(*view.NextDueAt)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Projects = "alice", []string{"ANS"}
	const sender, other = "the-sending-session", "another-session"
	answer.Session = apitest.AnswersSession
	broker.Says(sender, answer)
	answer.Session = apitest.AnswersOther
	broker.Says(other, answer)
	const key = "a-reminder-whose-answer-is-lost"
	send := func(token string) *httptest.ResponseRecorder {
		req := caller.Presenting(t, http.MethodPost, checkInRemindersTarget(f.Issue), token, map[string]any{"check_in_id": view.ID})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, req)
		return response
	}
	requireStatus(t, "the session records its reminder with no actor", send(sender), http.StatusCreated, "")
	apitest.LoseAnswer(t, f.Database, key)
	var charged string
	var status *int
	var text bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(charged_session, ''), status, response is not null from request_keys where idempotency_key = $1`, key).Scan(&charged, &status, &text); err != nil {
		t.Fatal(err)
	}
	if charged != "" || text || status != nil || !apitest.CommittedAt(t, f.Database, key) {
		t.Fatalf("the key holds the charged session %q, the status %v and text %t, or no commit; want a commit that names no session and keeps no text", charged, status, text)
	}
	requireStatus(t, "the session that sent it repeats", send(sender), http.StatusConflict, contracts.IdempotencyKeyCommitted)
	requireStatus(t, "a session that the check-in does not name repeats", send(other), http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	requireStatus(t, "the owner moves the check-in to the other session",
		f.setCheckIn(t, f.Issue, map[string]any{"session_id": apitest.AnswersOther}, "bob"), http.StatusOK, "")
	requireStatus(t, "the session that the check-in now names repeats", send(other), http.StatusConflict, contracts.IdempotencyKeyCommitted)
	requireStatus(t, "the session that sent it repeats after the move", send(sender), http.StatusForbidden, "CHECK_IN_OTHER_SESSION")
	if got := f.reminderEvents(t, view.ID); got != 1 {
		t.Fatalf("the repeats left %d reminders, want the one that committed", got)
	}
}

// TestAKeptCheckInAnswerJudgesItsSessionTitleInOneSnapshot checks that the caller's projects and the
// session's projects are read at one time, so a title hidden at the start and at the end stays hidden.
func TestAKeptCheckInAnswerJudgesItsSessionTitleInOneSnapshot(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("from unnest($1::text[]) as roster(id)")
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{Tracer: gate})
	f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	for _, project := range []string{"OPEN", "PRIV"} {
		requireStatus(t, "create "+project, f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}, "alice"), http.StatusCreated, "")
	}
	const title = "The title of a session hidden during the whole repeat"
	apitest.SeedExec(t, f.Database, "title the session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
		on conflict (session_id) do update set title = excluded.title`, apitest.AnswersSession, title)
	change := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": "A changed prompt."}), "bob", key)
	}
	const key = "the-owner-changes-the-prompt"
	first := change(key)
	requireStatus(t, "the owner changes the check-in while the session shows", first, http.StatusOK, "")
	if !strings.Contains(first.Body.String(), title) {
		t.Fatalf("the first answer lacks the session's title: %s", first.Body)
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
	apitest.SeedExec(t, f.Database, "put the session in PRIV", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, apitest.AnswersSession)
	if fresh := change("a-change-before-the-repeat"); fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), title) {
		t.Fatalf("control: a new change before the repeat answers %d and shows the title: %s", fresh.Code, fresh.Body)
	}
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	gate.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- change(key) }()
	testwait.Receive(t, "the repeat at its read of the sessions the caller sees", gate.started)
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "OPEN")
	apitest.SeedExec(t, f.Database, "move the session to OPEN", `update session_projects set project_key = 'OPEN' where session_id = $1 and project_key = 'PRIV'`, apitest.AnswersSession)
	release()
	repeat := testwait.Receive(t, "the repeat after the session moved", answered)
	requireStatus(t, "the repeat", repeat, http.StatusOK, "")
	if fresh := change("a-change-after-the-repeat"); fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), title) {
		t.Fatalf("control: a new change after the repeat answers %d and shows the title: %s", fresh.Code, fresh.Body)
	}
	if !apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), title) {
		t.Fatalf("the repeat (replayed %t) shows a title that its caller could see neither before nor after it: %s", apitest.Replayed(repeat), repeat.Body)
	}
}

// TestAPartWriteUndoesItselfWhereItCannotReadItsAnswer checks that a write of the check-in part reads
// the check-in it answers before it commits, so that a failed read leaves nothing written.
func TestAPartWriteUndoesItselfWhereItCannotReadItsAnswer(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here."), apitest.AnswersSession, "bob")
	apitest.SeedExec(t, f.Database, "make the titles unreadable", "alter table session_titles rename to hidden_session_titles")
	const prompt, key = "A prompt that the answer cannot show.", "a-change-with-no-answer"
	requireStatus(t, "the change", apitest.KeyedRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue),
		checkInBody(map[string]any{"prompt": prompt}), "bob", key), http.StatusInternalServerError, "")
	if stored := f.Count(t, "select count(*) from check_ins where id = $1 and prompt = $2", view.ID, prompt); stored != 0 {
		t.Fatalf("the refused change stored its prompt")
	}
	if committed := f.Count(t, "select count(*) from request_keys where idempotency_key = $1 and committed_at is not null", key); committed != 0 {
		t.Fatalf("the refused change's key records a commit")
	}
}

// TestACheckInWriteRepeatAsksAgainForTheIssueAfterThePathCheck checks that a repeat rechecks
// the caller's issue access before showing the answer. The test makes the project private while
// the repeat claims its key, after the path check has passed.
func TestACheckInWriteRepeatAsksAgainForTheIssueAfterThePathCheck(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name, method string
		body         any
	}{
		{"change", http.MethodPatch, checkInBody(map[string]any{"interval_hours": 4})},
		{"delete", http.MethodPatch, checkInBody(nil)},
		{"record a reminder", http.MethodPost, nil},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			gate := newStatementGate("insert into request_keys")
			broker := ciphertokentest.NewStubBroker(t)
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{
				Tracer: gate, BrokerTokens: apitest.StubBrokerTokens(t, broker),
			})
			view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
			status := http.StatusOK
			send := func(key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, f.Handler, write.method, checkInTarget(f.Issue), write.body, "bob", key)
			}
			requestKey := "check-in-write"
			if write.method == http.MethodPost {
				testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
				record := f.provedReminderRecorder(t, broker, "mallory")
				f.clock.Advance(2 * time.Hour)
				status = http.StatusCreated
				send = func(key string) *httptest.ResponseRecorder {
					return record(view.ID, key)
				}
			}
			requireStatus(t, "the first request", send(requestKey), status, "")
			repeat := gate.hold(t, f, "the repeat", func() *httptest.ResponseRecorder { return send(requestKey) })
			fresh := send("check-in-write-after-access-ends")
			requireStatus(t, "a fresh "+write.name+" after ANS became private", fresh, http.StatusNotFound, "ISSUE_NOT_FOUND")
			replayedReminder := write.method == http.MethodPost && apitest.Replayed(repeat)
			if repeat.Code != fresh.Code || repeat.Body.String() != fresh.Body.String() || replayedReminder {
				t.Fatalf("the repeat answers %d %s with a replayed reminder=%t, want the fresh request's %d %s",
					repeat.Code, repeat.Body.String(), replayedReminder, fresh.Code, fresh.Body.String())
			}
			if write.method == http.MethodPost && f.reminderEvents(t, view.ID) != 1 {
				t.Fatal("the refused repeat or fresh request recorded another reminder")
			}
		})
	}
}

func TestAMissingCheckInRepeatAsksAgainForTheIssueAfterThePathCheck(t *testing.T) {
	t.Parallel()
	for _, missing := range []struct{ name, id string }{
		{"unknown UUID", "00000000-0000-4000-8000-000000000000"},
		{"invalid UUID", "not-a-check-in"},
	} {
		t.Run(missing.name, func(t *testing.T) {
			t.Parallel()
			gate := newStatementGate("insert into request_keys")
			broker := ciphertokentest.NewStubBroker(t)
			f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{
				Tracer: gate, BrokerTokens: apitest.StubBrokerTokens(t, broker),
			})
			testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
			record := f.provedReminderRecorder(t, broker, "mallory")
			const key = "missing-check-in"
			requireStatus(t, "visible issue, absent check-in", record(missing.id, key), http.StatusNotFound, "CHECK_IN_NOT_FOUND")
			repeat := gate.hold(t, f, "repeat of the absent check-in", func() *httptest.ResponseRecorder { return record(missing.id, key) })
			requireStatus(t, "a fresh request for the hidden issue", record(missing.id, "fresh-key"), http.StatusNotFound, "ISSUE_NOT_FOUND")
			requireStatus(t, "the issue is now hidden", repeat, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if apitest.Replayed(repeat) {
				t.Fatalf("the repeat exposed the saved refusal: %s", repeat.Body)
			}
		})
	}
}

func TestAReminderRechecksProjectAccessAfterWaitingForTheIssue(t *testing.T) {
	t.Parallel()
	for _, proved := range []bool{false, true} {
		t.Run(fmt.Sprintf("session_proved=%t", proved), func(t *testing.T) {
			t.Parallel()
			checkReminderAccessAfterIssueLock(t, proved)
		})
	}
}

func checkReminderAccessAfterIssueLock(t *testing.T, proved bool) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	token := personTokenListing(t, f, "mallory", "ANS")
	record := func(id, key string) *httptest.ResponseRecorder {
		return f.recordAs(t, token, f.Issue, id, apitest.AnswersSession, key)
	}
	if proved {
		record = f.provedReminderRecorder(t, broker, "mallory")
	}
	f.clock.Advance(2 * time.Hour)

	ctx := t.Context()
	gate, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := store.LockOwner(ctx, gate, store.IssueOwner(f.Issue)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- record(view.ID, "waiting-reminder")
	}()
	if response, early, _ := storetest.AwaitOwnerLockWaiter(t, f.Database, "the reminder record", answered); early {
		t.Fatalf("the reminder answered %d %s before the issue lock was released", response.Code, response.Body.String())
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the reminder after the issue lock is released", answered)
	requireStatus(t, "the caller lost access while waiting", response, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if apitest.Replayed(response) {
		t.Fatalf("the caller without access received a replay: %s", response.Body)
	}
	if got := f.reminderEvents(t, view.ID); got != 0 {
		t.Fatalf("the caller without access recorded %d reminders", got)
	}
}

func TestACheckInChangeRechecksProjectAccessAfterWaitingForTheIssue(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	token := personTokenListing(t, f, "bob", "ANS")
	ctx := t.Context()
	gate, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := store.LockOwner(ctx, gate, store.IssueOwner(f.Issue)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.AgentRequest(t, f.Handler, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"interval_hours": 4}), token)
	}()
	if response, early, _ := storetest.AwaitOwnerLockWaiter(t, f.Database, "the check-in change", answered); early {
		t.Fatalf("the change answered %d %s before the issue lock was released", response.Code, response.Body.String())
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the change after the issue lock is released", answered)
	requireStatus(t, "the owner lost project access while waiting", response, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if got := f.issueCheckIn(t, f.Issue, thread).IntervalHours; got != 2 {
		t.Fatalf("the caller without project access changed the interval to %d hours", got)
	}
}

func TestAHiddenReminderDoesNotWaitForTheIssueLock(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	token := personTokenListing(t, f, "mallory", "ANS")
	ctx := t.Context()
	gate, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := store.LockOwner(ctx, gate, store.IssueOwner(f.Issue)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- f.recordAs(t, token, f.Issue, view.ID, apitest.AnswersSession, "")
	}()
	response, early, _ := storetest.AwaitOwnerLockWaiter(t, f.Database, "the hidden reminder record", answered)
	if !early {
		t.Fatal("the hidden reminder waited for the issue lock")
	}
	requireStatus(t, "the hidden reminder", response, http.StatusNotFound, "ISSUE_NOT_FOUND")
}

// TestAPersonalTokensListHoldsACheckInWriteToTheProjectsItSees: a personal token holds the person
// scope beside a list of projects, which decides what it sees, and holds it to no one project. The
// three check-in writes answer such a token as DELETE /api/v2/artifacts/{id}, a person write that
// the public-project sweep leaves out for the same reason, does: a token that lists only ANS reaches
// the handler of a public project's document and writes its thread and issue, one that lists only
// PUB answers private ANS's as missing ones and writes nothing, and one that lists both writes ANS's.
func TestAPersonalTokensListHoldsACheckInWriteToTheProjectsItSees(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	requireStatus(t, "create PUB", apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": "PUB", "name": "A public project"}, "alice"), http.StatusCreated, "")
	created := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "PUB", "title": "A public issue", "spec": "The public issue's spec."}, "alice")
	requireStatus(t, "create the public issue", created, http.StatusCreated, "")
	public := apitest.DecodeBody[model.Issue](t, created).Key
	document := func(issue string) string {
		t.Helper()
		posted := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes\n"}, "alice")
		requireStatus(t, "add a document to "+issue, posted, http.StatusCreated, "")
		return apitest.DecodeBody[struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}](t, posted).Artifact.ID
	}
	publicThread, publicDocument := f.threadOn(t, public, "Report here on the public issue."), document(public)
	hiddenThread, hiddenDocument := f.thread(t, "Report here on the issue."), document(f.Issue)
	send := func(token, method, target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		var reader io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode the body of %s %s: %v", method, target, err)
			}
			reader = bytes.NewReader(data)
		}
		request := httptest.NewRequest(method, target, reader)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, request)
		return response
	}
	type write struct {
		step, method, target string
		body                 map[string]any
		status               int
	}
	writes := func(issue, thread string) []write {
		return []write{
			{"turn the check-in on", http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"thread_id": thread, "session_id": apitest.AnswersSession}), http.StatusOK},
			{"change the prompt and the interval", http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"prompt": "What moved?", "interval_hours": 4}), http.StatusOK},
			{"remove the check-in", http.MethodPatch, checkInTarget(issue), checkInBody(nil), http.StatusOK},
		}
	}

	listsANS := personTokenListing(t, f, "alice", "ANS")
	requireStatus(t, "the token that lists ANS deletes the public document, which holds text", send(listsANS, http.MethodDelete,
		"/api/v2/artifacts/"+publicDocument, nil), http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED")
	for _, w := range writes(public, publicThread) {
		requireStatus(t, "the token that lists ANS: "+w.step+" on "+public, send(listsANS, w.method, w.target, w.body), w.status, "")
	}

	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "ANS")
	listsPUB := personTokenListing(t, f, "alice", "PUB")
	before := f.threadState(t, hiddenThread)
	const absentThread, absentIssue = "00000000-0000-4000-8000-000000000000", "ANS-9999"
	missing := writes(absentIssue, absentThread)
	for at, w := range writes(f.Issue, hiddenThread) {
		hidden := send(listsPUB, w.method, w.target, w.body)
		unknown := send(listsPUB, missing[at].method, missing[at].target, missing[at].body)
		requireStatus(t, "the token that lists PUB: "+w.step+" on "+f.Issue, hidden, http.StatusNotFound, "")
		shown := strings.NewReplacer(hiddenThread, "{id}", f.Issue, "{key}").Replace(hidden.Body.String())
		absent := strings.NewReplacer(absentThread, "{id}", absentIssue, "{key}").Replace(unknown.Body.String())
		if hidden.Code != unknown.Code || shown != absent {
			t.Fatalf("%s on ANS by the token that lists PUB answers %d %s, and on a missing one %d %s, want the same",
				w.step, hidden.Code, shown, unknown.Code, absent)
		}
	}
	if rows := apitest.CountRows(t, f.Database, `select count(*) from check_ins where thread_id = $1::uuid`, hiddenThread); rows != 0 {
		t.Fatalf("the token that lists PUB left %d check-ins on ANS's thread, want none", rows)
	}
	if after := f.threadState(t, hiddenThread); after != before {
		t.Fatalf("the token that lists PUB changed ANS's thread from %s to %s", before, after)
	}
	requireStatus(t, "the token that lists PUB deletes ANS's document", send(listsPUB, http.MethodDelete,
		"/api/v2/artifacts/"+hiddenDocument, nil), http.StatusNotFound, "ARTIFACT_NOT_FOUND")

	listsBoth := personTokenListing(t, f, "alice", "PUB", "ANS")
	for _, w := range writes(f.Issue, hiddenThread) {
		requireStatus(t, "the token that lists both: "+w.step+" on "+f.Issue, send(listsBoth, w.method, w.target, w.body), w.status, "")
	}
}

func TestAReopenThatOpensTheParentStartsTheParentsInterval(t *testing.T) {
	t.Parallel()
	f := newCheckInFixtureServing(t, checkInStart, testserver.TestServerOptions{ParentStatusRuleProjects: []string{"ANS"}})
	f.setIssueStatus(t, f.Issue, "in_progress")
	child := f.childOf(t, f.Issue, "A child of the issue")
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")

	f.clock.Set(checkInStart.Add(time.Hour))
	f.setIssueStatus(t, child, "done")
	f.setIssueStatus(t, f.Issue, "done")
	reopened := checkInStart.Add(5 * time.Hour)
	f.clock.Set(reopened)
	f.setIssueStatus(t, child, "todo")
	if status, _ := f.issueState(t, f.Issue); status == "done" {
		t.Fatalf("the child's reopen left its parent %s done; the parent status rule did not open it", f.Issue)
	}
	if last := f.lastChange(t, "the parent's reopen"); last.Change != model.CheckInChangeReopened || last.CheckInID != view.ID {
		t.Fatalf("the parent's reopen wrote %+v, want change reopened of %s", last, view.ID)
	}
	var changedBy, updatedBy string
	if err := f.Database.Pool.QueryRow(t.Context(), `select
		(select actor::text from events where issue_key = $1 and type = $2 order by id desc limit 1),
		(select actor::text from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1)`,
		f.Issue, model.CheckInChanged).Scan(&changedBy, &updatedBy); err != nil {
		t.Fatalf("read the actors of the parent's reopen: %v", err)
	}
	if changedBy != updatedBy || !strings.Contains(changedBy, `"system"`) {
		t.Fatalf("the parent's reopen wrote its check-in change as %s and its status change as %s, want both the parent status rule's", changedBy, updatedBy)
	}
	refused := f.record(t, f.Issue, view.ID, apitest.AnswersSession)
	requireStatus(t, "a record at the reopen", refused, http.StatusConflict, "CHECK_IN_NOT_DUE")
	if got := apitest.DecodeBody[notDueRefusal](t, refused); !got.DueAt.Equal(reopened.Add(2 * time.Hour)) {
		t.Fatalf("after the parent's reopen the check-in is due at %s, want %s", got.DueAt, reopened.Add(2*time.Hour))
	}
}

func (f checkInFixture) childOf(t *testing.T, parent, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ANS", "title": title, "parent": parent, "force": true,
	}, "alice")
	requireStatus(t, "file "+title, response, http.StatusCreated, "")
	key := apitest.DecodeBody[model.Issue](t, response).Key
	f.setIssueStatus(t, key, "in_progress")
	return key
}

func (f checkInFixture) issueState(t *testing.T, key string) (string, *time.Time) {
	t.Helper()
	var status string
	var closed *time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select status, closed_at from issues where key = $1`, key).Scan(&status, &closed); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return status, closed
}

// TestAReminderLeavesTheIssueAsItWas holds a reminder to a record of its issue, no event of the
// issue: a person who read the issue still has it read, by the issue list's unread filter and by
// the last_seq that the board compares with the read mark, the issue keeps its update times and its
// newest event in issue_last_event, and neither list of the issue's events names the reminder.
func TestAReminderLeavesTheIssueAsItWas(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here every two hours."), apitest.AnswersSession, "bob")
	type issueRow struct {
		lastSeq                int
		updatedAt, lastEventAt time.Time
		lastEventID            int64
	}
	readIssue := func(step string) (row issueRow) {
		t.Helper()
		if err := f.Database.Pool.QueryRow(t.Context(), `select i.last_seq, i.updated_at, i.last_event_at, l.last_event_id
			from issues i join issue_last_event l on l.key = i.key where i.key = $1`, f.Issue).
			Scan(&row.lastSeq, &row.updatedAt, &row.lastEventAt, &row.lastEventID); err != nil {
			t.Fatalf("%s: read %s: %v", step, f.Issue, err)
		}
		return row
	}
	unread := func(step, login string) bool {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/ANS/issues?unread=true&limit=50", nil, login)
		requireStatus(t, step, response, http.StatusOK, "")
		return slices.ContainsFunc(apitest.DecodeBody[core.PageForTest[struct {
			Key string `json:"key"`
		}]](t, response).Items, func(item struct {
			Key string `json:"key"`
		}) bool {
			return item.Key == f.Issue
		})
	}
	before := readIssue("before the reminder")
	requireStatus(t, "bob reads the issue", apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v1/me/issues/"+f.Issue+"/state",
		map[string]int{"last_read_seq": before.lastSeq}, "bob"), http.StatusOK, "")
	if !unread("alice's unread issues", "alice") || unread("bob's unread issues before the reminder", "bob") {
		t.Fatalf("before the reminder the unread filter does not tell alice, who never read %s, from bob, who read it", f.Issue)
	}

	f.clock.Advance(2 * time.Hour)
	reminded := f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	after := readIssue("after the reminder")
	if after.lastSeq != before.lastSeq || !after.updatedAt.Equal(before.updatedAt) || !after.lastEventAt.Equal(before.lastEventAt) ||
		after.lastEventID != before.lastEventID {
		t.Fatalf("the reminder moved %s from last_seq %d, updated_at %s, last_event_at %s and issue_last_event %d to %d, %s, %s and %d, want it as it was",
			f.Issue, before.lastSeq, before.updatedAt, before.lastEventAt, before.lastEventID, after.lastSeq, after.updatedAt, after.lastEventAt, after.lastEventID)
	}
	if unread("bob's unread issues after the reminder", "bob") {
		t.Fatalf("the reminder marked %s unread for bob, who read it", f.Issue)
	}
	var event int64
	var owner *string
	var named string
	if err := f.Database.Pool.QueryRow(t.Context(), `select e.id, e.issue_key, e.payload ->> 'issue'
		from events e where e.type = 'check_in.reminded' and e.id = $1::text::bigint`, reminded.Reminder.ID).Scan(&event, &owner, &named); err != nil {
		t.Fatalf("read the reminder's event: %v", err)
	}
	if owner != nil || named != f.Issue {
		t.Fatalf("the reminder's event %d has issue_key %v and names the issue %q, want no issue_key and %s", event, owner, named, f.Issue)
	}
	type listedEvent struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	for _, route := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, route+"/issues/"+f.Issue+"/events", nil, "alice")
		requireStatus(t, route+"'s events of the issue", response, http.StatusOK, "")
		var listed []listedEvent
		if route == "/api/v1" {
			listed = apitest.DecodeBody[[]listedEvent](t, response)
		} else {
			listed = apitest.DecodeBody[core.PageForTest[listedEvent]](t, response).Items
		}
		started := slices.ContainsFunc(listed, func(e listedEvent) bool { return e.Type == model.CheckInChanged })
		named := slices.ContainsFunc(listed, func(e listedEvent) bool { return e.ID == event || e.Type == model.CheckInReminded })
		if !started || named {
			t.Errorf("%s's events of %s are %+v, want the check_in.changed of the check-in's start and not the reminder %d", route, f.Issue, listed, event)
		}
	}
}

// TestACheckInReminderFollowsItsIssuesProject holds a reminder, which names its issue only in its
// payload as a Legion run's records do, to the project of that issue: the live and resumed event
// feeds and both event logs show a private project's reminder to a reader of that project and to
// no reader of another.
func TestACheckInReminderFollowsItsIssuesProject(t *testing.T) {
	t.Parallel()
	type prepared struct {
		view           checkInView
		session, token string
	}
	var checkIns map[string]prepared
	prepare := func(t *testing.T, rig *testserver.PrivateProjectRig, private, public string) {
		t.Helper()
		checkIns = map[string]prepared{}
		var ahead time.Duration
		for project, issue := range map[string]string{apitest.PrivateTestProject: private, apitest.BrokerTestProject: public} {
			session, token := "ses_check_in_"+strings.ToLower(project), "check-in-agent-"+project
			answer := apitest.LiveNamedToken(rig.Caller.Jkt)
			answer.Session, answer.Projects = session, []string{project}
			rig.Broker.Says(token, answer)
			posted := rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "I report here."})
			apitest.RequireTaken(t, session+" opens a thread", posted, http.StatusCreated)
			thread := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, posted).ID
			turned := rig.AsPerson(t, http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"thread_id": thread, "session_id": session}))
			apitest.RequireTaken(t, "turn on a check-in on "+issue, turned, http.StatusOK)
			view := checkInOf(t, turned)
			ahead = max(ahead, view.NextDueAt.Sub(view.Now)+time.Minute)
			checkIns[issue] = prepared{view: view, session: session, token: token}
		}
		rig.Deps.CheckInClock.(*checkins.OffsetClock).Set(ahead)
	}
	checkOwnerlessRecordVisibility(t, model.CheckInReminded, prepare, func(t *testing.T, rig *testserver.PrivateProjectRig, project, issue string) apitest.RecordedEvent[model.CheckInRemindedPayload] {
		t.Helper()
		checkIn, found := checkIns[issue]
		if !found {
			t.Fatalf("no check-in was turned on for %s of %s", issue, project)
		}
		view, session := checkIn.view, checkIn.session
		recorded := rig.Send(t, checkIn.token, http.MethodPost, checkInRemindersTarget(issue), map[string]any{"check_in_id": view.ID})
		apitest.RequireTaken(t, session+" records its reminder", recorded, http.StatusCreated)
		stored := apitest.RecordedEvent[model.CheckInRemindedPayload]{}
		var actor, payload []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select e.id, e.issue_key, e.seq, e.actor, e.notify, e.payload
			from events e where e.type = 'check_in.reminded' and e.id = $1::text::bigint`, apitest.DecodeBody[recordedReminder](t, recorded).Reminder.ID).
			Scan(&stored.ID, &stored.IssueKey, &stored.Seq, &actor, &stored.Notify, &payload); err != nil {
			t.Fatalf("read the reminder's event: %v", err)
		}
		if err := json.Unmarshal(actor, &stored.Actor); err != nil {
			t.Fatalf("decode the reminder's actor %s: %v", actor, err)
		}
		if err := json.Unmarshal(payload, &stored.Record); err != nil {
			t.Fatalf("decode the reminder's payload %s: %v", payload, err)
		}
		if stored.Record.Issue != issue || stored.Record.CheckInID != view.ID || stored.Actor.ID != session {
			t.Fatalf("the reminder's event is %+v, want check-in %s of %s by %s", stored, view.ID, issue, session)
		}
		return stored
	}, nil)
}

// TestAReminderLeavesTheAgentsLastActivity: Dispatch records a reminder under the session that it
// reminds, but the reminder is no work of the session's, so GET /api/v2/agents keeps the time of
// the session's newest other event.
func TestAReminderLeavesTheAgentsLastActivity(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	f.reply(t, thread, "The review is open.", apitest.AnswersSession)
	newest := func(step, kinds string) time.Time {
		t.Helper()
		var at time.Time
		if err := f.Database.Pool.QueryRow(t.Context(), `select max(created_at) from events
			where actor->>'kind' = 'session' and actor->>'id' = $1 and `+kinds, apitest.AnswersSession).Scan(&at); err != nil {
			t.Fatalf("%s: read the session's newest event: %v", step, err)
		}
		return at
	}
	own := newest("the session's post", "type <> 'check_in.reminded'")
	f.clock.Advance(2 * time.Hour)
	f.recorded(t, "the reminder", f.Issue, view.ID, apitest.AnswersSession)
	if reminded := newest("the reminder", "type = 'check_in.reminded'"); !reminded.After(own) {
		t.Fatalf("the reminder's event at %s is not after the session's post at %s, so the list cannot tell them apart", reminded, own)
	}
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	requireStatus(t, "the agents list", response, http.StatusOK, "")
	type agentRow struct {
		SessionID    string  `json:"session_id"`
		LastActivity *string `json:"last_activity"`
	}
	rows := apitest.DecodeBody[core.PageForTest[agentRow]](t, response).Items
	at := slices.IndexFunc(rows, func(row agentRow) bool { return row.SessionID == apitest.AnswersSession })
	if at < 0 || rows[at].LastActivity == nil {
		t.Fatalf("the agents list is %+v, want %s with a last activity", rows, apitest.AnswersSession)
	}
	if got, err := time.Parse(time.RFC3339Nano, *rows[at].LastActivity); err != nil || !got.Equal(own) {
		t.Fatalf("the agents list gives %s the last activity %s (%v), want its post's %s", apitest.AnswersSession, *rows[at].LastActivity, err, own.UTC().Format(time.RFC3339Nano))
	}
}
