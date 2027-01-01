//go:build testhooks

package plain_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCheckInReminderRestartsWriteAdvice(t *testing.T) {
	t.Parallel()
	const session, other = apitest.AnswersSession, apitest.AnswersOther
	const stopAdvice = "Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back."
	start := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	clock := clocktest.New(start)
	f := testserver.NewAnswersFixtureWith(t, clock, nil)
	issue := apitest.SeededIssueKey("ANS", 2)
	path := "/api/v2/issues/" + issue
	apitest.CopySeededRows(t, f.Database, "issues", apitest.SeededIssueColumns, [][]any{apitest.SeededIssueRow{
		Key: issue, Project: "ANS", Number: 2, Title: "An issue with no writes by a person", Status: "in_progress",
		Rank: apitest.SeededRank(2), At: start,
	}.Values()})
	var checkIn, thread, elsewhere string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		with threads as (
			insert into comments (issue_key, author, body)
			select $1, jsonb_build_object('kind', 'session', 'id', $2::text), body
			from (values ('Check-in thread'), ('Other thread')) roots(body)
			returning id, body
		), check_in as (
			insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours,
				state, anchor_at, created_at, updated_at, event_id_before_creation)
			select $1, id, 'alice', $2, 'Report here.', 1, 'active', $3, $3, $3,
				coalesce((select max(id) from events), 0)
			from threads where body = 'Check-in thread'
			returning id, thread_id
		)
		select check_in.id::text, thread_id::text, threads.id::text
		from check_in cross join threads where threads.body = 'Other thread'`,
		issue, session, start).Scan(&checkIn, &thread, &elsewhere); err != nil {
		t.Fatalf("seed the check-in and its two threads: %v", err)
	}

	posts := make(chan *httptest.ResponseRecorder, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/comments") {
			f.Handler.ServeHTTP(w, r)
			return
		}
		written := httptest.NewRecorder()
		f.Handler.ServeHTTP(written, r)
		select {
		case posts <- written:
		default:
			t.Errorf("dispatch sent more than one comment request: %s", r.URL.Path)
		}
		for key, values := range written.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(written.Code)
		_, _ = w.Write(written.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	post := func(actor, replyTo, body string, want int) {
		t.Helper()
		run := apitest.RunDispatchCLIAs(t, server.URL, actor, "comment", "--issue", issue, "--reply-to", replyTo, "--body", body)
		if run.Code != 0 {
			t.Fatalf("%s: %s", body, run)
		}
		var count int
		select {
		case written := <-posts:
			count = testserver.AdviceFromResponse(t, written.Code, written.Body.String()).SessionWritesSinceHuman
		default:
			t.Fatalf("%s: dispatch made no comment request: %s", body, run)
		}
		t.Logf("%s: count %d, stop advice %t", body, count, strings.Contains(run.Stdout, "Stop posting here"))
		if count != want {
			t.Errorf("%s: count %d, want %d", body, count, want)
		}
		if want >= 6 && !strings.Contains(run.Stdout, stopAdvice) {
			t.Errorf("%s: dispatch did not give the stop advice: %s", body, run)
		}
		if want < 3 && (strings.Contains(run.Stdout, "Progress ledger or scratchpad?") || strings.Contains(run.Stdout, "Stop posting here")) {
			t.Errorf("%s: dispatch gave cadence advice: %s", body, run)
		}
	}

	for hour := 1; hour <= 8; hour++ {
		clock.Advance(time.Hour)
		recordCheckInReminder(t, f, path, checkIn, session)
		post(session, thread, fmt.Sprintf("Answer %d", hour), 1)
		if hour <= 6 {
			post(other, thread, fmt.Sprintf("Second agent's post %d", hour), hour)
		}
		if hour == 7 {
			for count := 2; count <= 6; count++ {
				post(session, elsewhere, fmt.Sprintf("First agent's post %d before the next reminder", count), count)
			}
		}
	}
	var personEvents int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and actor->>'kind' = 'user'`,
		issue).Scan(&personEvents); err != nil || personEvents != 0 {
		t.Fatalf("person events on %s: %d, error %v", issue, personEvents, err)
	}
}

func TestWriteAdviceAfterCheckInReminder(t *testing.T) {
	t.Parallel()
	const session, other = apitest.AnswersSession, apitest.AnswersOther
	for _, name := range []string{"newest reminder", "another session", "before the latest person write", "another issue", "previous recipient", "moved away and back"} {
		t.Run(name, func(t *testing.T) {
			clock := clocktest.New(time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC))
			var gone atomic.Bool
			f := testserver.NewAnswersFixtureServing(t, testserver.TestServerOptions{Clock: clock}, func(w http.ResponseWriter, r *http.Request) bool {
				if !gone.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+session {
					return false
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + session + `"}`))
				return true
			})
			f.Credit(t, apitest.AnswersActor(session))
			path := "/api/v2/issues/" + f.Issue
			if name == "previous recipient" {
				f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim", map[string]any{}, session)
			}
			thread := f.Write(t, http.MethodPost, path+"/comments", map[string]any{"body": "Report here every hour."}, "alice")
			checkIn := writeCheckIn(t, f, path, map[string]any{
				"thread_id": thread, "session_id": session, "interval_hours": 1,
			})
			post := func(issue, actor, body, replyTo string, want int) {
				t.Helper()
				input := map[string]any{"body": body}
				if replyTo != "" {
					input["reply_to"] = replyTo
				}
				response := f.Request(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", input, actor)
				got := testserver.AdviceFromResponse(t, response.Code, response.Body.String()).SessionWritesSinceHuman
				if got != want {
					t.Errorf("%s on %s, %q: count %d, want %d", actor, issue, body, got, want)
				}
			}
			remind := func() {
				t.Helper()
				clock.Advance(time.Hour)
				recordCheckInReminder(t, f, path, checkIn, session)
			}

			post(f.Issue, session, "Posted before the reminder.", "", 1)
			var secondIssue string
			switch name {
			case "another session", "previous recipient":
				post(f.Issue, other, "Another session posted first.", "", 1)
			case "another issue":
				secondIssue = testserver.CreateAdviceIssue(t, f.Handler, "ANS", "A separate issue", nil).Key
				otherPath := "/api/v2/issues/" + secondIssue
				otherThread := f.Write(t, http.MethodPost, otherPath+"/comments", map[string]any{"body": "Report on this issue."}, "alice")
				writeCheckIn(t, f, otherPath, map[string]any{
					"thread_id": otherThread, "session_id": other, "interval_hours": 1,
				})
				post(secondIssue, session, "Posted on the separate issue.", "", 1)
			}
			remind()
			post(f.Issue, session, "Answered the first reminder.", thread, 1)

			switch name {
			case "newest reminder":
				for count := 2; count <= 6; count++ {
					post(f.Issue, session, fmt.Sprintf("Unsolicited update %d.", count), "", count)
				}
				remind()
				post(f.Issue, session, "Answered the next reminder.", thread, 1)
			case "another session":
				post(f.Issue, other, "Another session posted again.", "", 2)
			case "before the latest person write":
				f.Write(t, http.MethodPost, path+"/comments", map[string]any{"body": "Thanks for the update."}, "alice")
				post(f.Issue, session, "Posted after the person's comment.", "", 1)
				post(f.Issue, session, "Posted again after the person's comment.", "", 2)
			case "another issue":
				post(secondIssue, session, "Posted again on the separate issue.", "", 2)
			case "previous recipient":
				gone.Store(true)
				f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim", map[string]any{}, other)
				view := apitest.DecodeBody[struct {
					CheckIn struct {
						ID        string `json:"id"`
						SessionID string `json:"session_id"`
					} `json:"check_in"`
				}](t, f.Request(t, http.MethodGet, path+"?include=check_in", nil, "alice"))
				if view.CheckIn.ID != checkIn || view.CheckIn.SessionID != other {
					t.Fatalf("after takeover: check-in %+v, want %s assigned to %s", view.CheckIn, checkIn, other)
				}
				post(f.Issue, other, "Posted after taking over the check-in.", "", 2)
				post(f.Issue, session, "The former recipient posted after takeover.", "", 2)
			case "moved away and back":
				elsewhere := f.Write(t, http.MethodPost, path+"/comments", map[string]any{"body": "Move the check-in here."}, "alice")
				moved := writeCheckIn(t, f, path, map[string]any{"thread_id": elsewhere, "session_id": other})
				clock.Advance(time.Hour)
				recordCheckInReminder(t, f, path, moved, other)
				checkIn = writeCheckIn(t, f, path, map[string]any{"thread_id": thread, "session_id": session})
				f.Write(t, http.MethodPost, path+"/comments", map[string]any{"body": "Keep reporting in the original thread."}, "alice")
				post(f.Issue, session, "Posted before the reminder in the original thread.", "", 1)
				remind()
				post(f.Issue, session, "Answered the reminder after the move back.", thread, 1)
			}
		})
	}
}

type checkInRead struct {
	CheckIn *struct {
		ID        string  `json:"id"`
		NextDueAt *string `json:"next_due_at"`
	} `json:"check_in"`
}

func writeCheckIn(t *testing.T, f *testserver.AnswersFixture, path string, input map[string]any) string {
	t.Helper()
	response := f.Request(t, http.MethodPatch, path, map[string]any{"check_in": input}, "alice")
	written := apitest.DecodeBody[checkInRead](t, response)
	if response.Code != http.StatusOK || written.CheckIn == nil || written.CheckIn.ID == "" {
		t.Fatalf("write the check-in of %s with %v: status=%d body=%s, want 200 and the check-in", path, input, response.Code, response.Body.String())
	}
	return written.CheckIn.ID
}

func recordCheckInReminder(t *testing.T, f *testserver.AnswersFixture, path, checkIn, session string) {
	t.Helper()
	read := apitest.DecodeBody[checkInRead](t, f.Request(t, http.MethodGet, path+"?include=check_in", nil, "alice"))
	if read.CheckIn == nil || read.CheckIn.ID != checkIn || read.CheckIn.NextDueAt == nil {
		t.Fatalf("read the check-in of %s: %+v, want %s with a due time", path, read.CheckIn, checkIn)
	}
	response := f.Request(t, http.MethodPatch, path, map[string]any{
		"check_in_reminder": map[string]any{"check_in_id": checkIn, "due_at": *read.CheckIn.NextDueAt},
	}, session)
	if response.Code != http.StatusOK {
		t.Fatalf("record a reminder of %s for %s: status=%d body=%s, want 200", checkIn, session, response.Code, response.Body.String())
	}
}
