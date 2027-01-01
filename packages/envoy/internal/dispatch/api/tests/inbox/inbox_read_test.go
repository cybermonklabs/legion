//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type threadState struct {
	readThrough time.Time
	unread      bool
	dismissedAt *time.Time
}

func threadStates(t *testing.T, database *store.Store, login string, threads []string) map[string]threadState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select thread_id::text, read_through, unread, dismissed_at from user_threads
		where login = $1 and thread_id = any($2::uuid[])
	`, login, threads)
	if err != nil {
		t.Fatalf("read %s's rows on %v: %v", login, threads, err)
	}
	defer rows.Close()
	states := make(map[string]threadState, len(threads))
	for rows.Next() {
		var thread string
		var state threadState
		if err := rows.Scan(&thread, &state.readThrough, &state.unread, &state.dismissedAt); err != nil {
			t.Fatalf("scan %s's row: %v", login, err)
		}
		states[thread] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's rows on %v: %v", login, threads, err)
	}
	for _, thread := range threads {
		if _, found := states[thread]; !found {
			t.Fatalf("read %s's row on %s: %s has no row there", login, thread, login)
		}
	}
	return states
}

func markAllProjects(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key from events
		where type = 'user_thread_state.updated' and payload->>'thread_id' is null
		order by project_key
	`)
	if err != nil {
		t.Fatalf("read the mark-all events: %v", err)
	}
	defer rows.Close()
	projects := []string{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			t.Fatalf("scan a mark-all event: %v", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mark-all events: %v", err)
	}
	return projects
}

func heldMarksUpdated(t *testing.T, handler http.Handler, login string, body map[string]any) int {
	t.Helper()
	response := apitest.WantStatus(t, "update the marks", apitest.PatchMarksV2(t, handler, login, body), http.StatusOK)
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "PATCH /api/v2/me/marks"), response)
	return apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated
}

func TestInboxReadMarksEveryUnreadThreadThroughTheMark(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database

	apitest.AssignIssue(t, handler, seed.FirstIssue, "alice")
	ask := apitest.CreateAnswerListAsk(t, handler, seed.FirstIssue, "Which way on the deploy?")
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "Why ask?", "ask_id": ask.ID}, "alice")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+seed.FirstIssue+"/comments", map[string]any{"body": "Because.", "ask_id": ask.ID})

	alreadyRead := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+seed.SecondIssue+"/comments", "Read already?")
	later := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+seed.SecondIssue+"/comments", "Not yet read?")
	cutoff := testserver.DatabaseNow(t, database.Pool)
	if response := apitest.MarkThreadReadV2(t, handler, "alice", alreadyRead, cutoff.Add(time.Second)); response.Code != http.StatusOK {
		t.Fatalf("read %s past the mark: status=%d body=%s", alreadyRead, response.Code, response.Body.String())
	}
	readFurther, _ := apitest.ThreadMark(t, database, "alice", alreadyRead)
	apitest.SessionComment(t, handler, "/api/v1/issues/"+seed.SecondIssue+"/comments",
		map[string]any{"body": "One more thing.", "reply_to": later})

	agentStates := apitest.CountEvents(t, database, "user_agent_state.updated")
	if marked := heldMarksUpdated(t, handler, "alice", apitest.SetThroughV2("read_through", cutoff, nil)); marked != 5 {
		t.Fatalf("marked = %d, want the four Reply threads and the Agent thread", marked)
	}
	unreadPage := apitest.WantStatus(t, "list the unread threads", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/me/threads?kind=reply,agent&limit=200&state=unread", nil, "alice"), http.StatusOK)
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET /api/v2/me/threads"), unreadPage)
	var left []string
	for _, row := range apitest.DecodeBody[inbox.MyThreadsV2ForTest](t, unreadPage).Items {
		left = append(left, row.ThreadID)
	}
	if !slices.Equal(left, []string{later}) {
		t.Fatalf("still unread = %#v, want the thread written in after the mark alone", left)
	}
	for _, thread := range []string{seed.First, seed.Second, seed.Other, seed.Document} {
		if through, unread := apitest.ThreadMark(t, database, "alice", thread); unread || through.Before(seed.Cutoff) {
			t.Fatalf("thread %s = %s unread=%v, want it read through the mark", thread, through, unread)
		}
	}
	if through, _ := apitest.ThreadMark(t, database, "alice", alreadyRead); !through.Equal(readFurther) {
		t.Fatalf("the thread read past the mark moved back to %s, want %s", through, readFurther)
	}
	if _, unread := apitest.ThreadMark(t, database, "alice", ask.ID); !unread {
		t.Fatalf("the open ask's thread was marked read, want the Inbox's Waiting on you row left alone")
	}

	if read := apitest.CountRows(t, database, `
		select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1
	`, seed.AgentReply); read != 1 {
		t.Fatalf("%d rows for the agent reply, want the one the mark wrote", read)
	}
	if marks := apitest.CountRows(t, database, `select count(*) from user_agent_read where login = 'alice'`); marks != 0 {
		t.Fatalf("%d user_agent_read rows, want none: a mark-all moves no session's read mark", marks)
	}

	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("mark-all events = %#v, want one for each project it touched", projects)
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"user_thread_state.updated-writer.json", map[string]any{
		"login": "alice", "thread_id": payloadcases.Absent,
	})
	if got := apitest.CountEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("%d user_agent_state.updated events, want one for the session it touched", got-agentStates)
	}

	if marked := heldMarksUpdated(t, handler, "alice", apitest.SetThroughV2("read_through", cutoff, nil)); marked != 0 {
		t.Fatalf("the second mark-all marked %d, want 0", marked)
	}
	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("mark-all events = %#v after a request that moved nothing, want the first request's two", projects)
	}
	if got := apitest.CountEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("a mark-all that moved nothing appended %d agent events, want none", got-agentStates-1)
	}
}

func TestInboxReadMarksOnlyWhatTheNarrowingNames(t *testing.T) {
	t.Parallel()
	t.Run("kind", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedInboxRead(t)
		if marked := apitest.ReadThroughV2(t, seed.Handler, "alice", seed.Cutoff, map[string]any{"kind": []string{"reply"}}); marked != 4 {
			t.Fatalf("marked = %d, want the four Reply threads", marked)
		}
		if left := apitest.UnreadThreadsV2(t, seed.Handler, "alice"); !slices.Equal(left, []string{seed.Agent}) {
			t.Fatalf("still unread = %#v, want the Agent thread alone", left)
		}
	})
	t.Run("issue", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedInboxRead(t)
		if marked := apitest.ReadThroughV2(t, seed.Handler, "alice", seed.Cutoff, map[string]any{"issue": seed.FirstIssue}); marked != 1 {
			t.Fatalf("marked = %d, want that issue's one thread", marked)
		}
		left := apitest.UnreadThreadsV2(t, seed.Handler, "alice")
		want := []string{seed.Second, seed.Other, seed.Document, seed.Agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want every thread outside the issue", left)
		}
	})
	t.Run("priority", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedInboxRead(t)
		if marked := apitest.ReadThroughV2(t, seed.Handler, "alice", seed.Cutoff, map[string]any{"priority": []string{"P0"}}); marked != 1 {
			t.Fatalf("marked = %d, want the P0 issue's one thread", marked)
		}
		left := apitest.UnreadThreadsV2(t, seed.Handler, "alice")
		want := []string{seed.Second, seed.Other, seed.Document, seed.Agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want the P1 thread, the ones with no priority and the Agent thread", left)
		}
	})
	t.Run("project", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedInboxRead(t)
		if marked := apitest.ReadThroughV2(t, seed.Handler, "alice", seed.Cutoff, map[string]any{"project": []string{"TEST"}}); marked != 3 {
			t.Fatalf("marked = %d, want TEST's two issue threads and its document thread", marked)
		}
		left := apitest.UnreadThreadsV2(t, seed.Handler, "alice")
		want := []string{seed.Other, seed.Agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want the other project's thread and the Agent thread", left)
		}
	})
	t.Run("urgency", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedInboxRead(t)
		if marked := apitest.ReadThroughV2(t, seed.Handler, "alice", seed.Cutoff, map[string]any{"urgency": []string{"high"}}); marked != 0 {
			t.Fatalf("marked = %d, want none: no thread of either kind carries an urgency", marked)
		}
		if left := apitest.UnreadThreadsV2(t, seed.Handler, "alice"); len(left) != 5 {
			t.Fatalf("still unread = %#v, want all five threads", left)
		}
		if projects := markAllProjects(t, seed.Database); len(projects) != 0 {
			t.Fatalf("mark-all events = %#v, want none", projects)
		}
	})
}

func TestInboxReadRefusesWhatItCannotMark(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Add(-time.Hour))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	now := fake.Now().UTC().Format(time.RFC3339Nano)
	through := func(mark any, filter map[string]any) map[string]any {
		return map[string]any{"filter": filter, "set": map[string]any{"read_through": mark}}
	}
	for name, refusal := range map[string]struct {
		body map[string]any
		code string
	}{
		"no mark":          {map[string]any{"set": map[string]any{}}, "INVALID_STATE"},
		"unreadable mark":  {through("yesterday", nil), "INVALID_STATE"},
		"mark ahead":       {through(fake.Now().Add(time.Minute+time.Second).UTC().Format(time.RFC3339Nano), nil), "INVALID_STATE"},
		"both owners":      {through(now, map[string]any{"issue": issue.Key, "artifact": "7c9e6679-7425-40de-944b-e07fc1f90ae7"}), "INVALID_QUERY"},
		"unknown kind":     {through(now, map[string]any{"kind": []string{"ask"}}), "INVALID_QUERY"},
		"empty kind":       {through(now, map[string]any{"kind": []string{""}}), "INVALID_QUERY"},
		"unknown priority": {through(now, map[string]any{"priority": []string{"P9"}}), "INVALID_QUERY"},
		"unknown urgency":  {through(now, map[string]any{"urgency": []string{"urgent"}}), "INVALID_QUERY"},
		"unreadable owner": {through(now, map[string]any{"artifact": "not-a-uuid"}), "INVALID_QUERY"},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.PatchMarksV2(t, handler, "alice", refusal.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
				t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), refusal.code)
			}
		})
	}
	bearer := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", through(now, nil))
	if bearer.Code != http.StatusForbidden {
		t.Fatalf("a session's mark-all: status=%d body=%s, want 403", bearer.Code, bearer.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestInboxReadRacingASessionReply(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Race", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
	apitest.SessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": root.ID})
	marks := 0
	for round := range apitest.RaceRounds {
		before, _ := apitest.ThreadMark(t, database, "alice", root.ID)
		mark := testserver.DatabaseNow(t, database.Pool)
		marked, replied := apitest.Race(t, round,
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, handler, "alice", apitest.SetThroughV2("read_through", mark, nil))
			},
			func() *httptest.ResponseRecorder {
				return apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
					"body": "Reply", "reply_to": root.ID, "actor": apitest.SessionActor(),
				})
			})
		if marked.Code != http.StatusOK || replied.Code != http.StatusCreated {
			t.Fatalf("round %d: mark-all %d %s, reply %d %s", round, marked.Code, marked.Body.String(), replied.Code, replied.Body.String())
		}
		marks += apitest.MarksUpdatedV2(t, marked)
		reply := apitest.DecodeBody[model.Comment](t, replied)
		through, repliedAt := apitest.ReadThrough(t, database, root.ID)
		if through.Before(before) {
			t.Fatalf("round %d: read mark %s moved back from %s", round, through, before)
		}
		if repliedAt == nil || repliedAt.Before(reply.CreatedAt) {
			t.Fatalf("round %d: replied_at %v lost the reply at %s", round, repliedAt, reply.CreatedAt)
		}
	}
	if marks == 0 {
		t.Fatalf("over %d rounds the mark-all marked nothing: the race never took the write path", apitest.RaceRounds)
	}
}

type writeAhead struct {
	lock  func(ctx context.Context, tx pgx.Tx) error
	write func() *httptest.ResponseRecorder
}

func aheadAtTheIssue(t *testing.T, seed apitest.InboxReadSeed) writeAhead {
	return writeAhead{func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(seed.FirstIssue))
	}, func() *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, seed.Handler, http.MethodPost, "/api/v1/issues/"+seed.FirstIssue+"/comments", map[string]any{
			"body": "A write ahead of the press.", "actor": apitest.SessionActor(),
		})
	}}
}

func aheadAtThePersonsMarks(t *testing.T, seed apitest.InboxReadSeed) writeAhead {
	return writeAhead{func(ctx context.Context, tx pgx.Tx) error {
		return core.LockPersonMarksForTest(ctx, tx, "alice", core.MarksAloneForTest)
	}, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, seed.Handler, http.MethodPut, "/api/v1/me/agents/other/state", map[string]any{"pinned": true}, "alice")
	}}
}

func pressBehindAnotherWrite(
	t *testing.T, seed apitest.InboxReadSeed, first writeAhead, meanwhile func(held pgx.Tx), press func() *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	pool := seed.Database.Pool
	held := apitest.BeginGateHold(t, seed.Database, "the lock that the press waits for")
	if err := first.lock(context.Background(), held.Tx); err != nil {
		t.Fatalf("hold the lock that the press waits for: %v", err)
	}
	ahead := apitest.StartRequest(first.write)
	storetest.WaitForLockWaiters(t, held.Tx, 1)
	waiting := pool.WritersInMemoryForTest()
	pressed := apitest.StartRequest(press)
	testwait.Until(t, "the press to wait behind the write ahead of it", func() (string, bool) {
		now := pool.WritersInMemoryForTest()
		return fmt.Sprintf("%d writers wait in memory, and %d before the press", now, waiting), now > waiting
	})
	meanwhile(held.Tx)
	held.Commit(t)
	testwait.Receive(t, "the write ahead to answer", ahead.Done)
	testwait.Receive(t, "the press to answer", pressed.Done)
	if ahead.Response.Code/100 != 2 || pressed.Response.Code/100 != 2 {
		t.Fatalf("the write ahead: %s\nthe press: %s\nwant both of them stored", ahead, pressed)
	}
	return pressed.Response
}

func TestAPressThatWaitsBehindAnotherWriteKeepsTheThreadsItFound(t *testing.T) {
	t.Parallel()
	for name, press := range map[string]struct {
		post     func(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder
		through  string
		replied  time.Duration
		changed  func(t *testing.T, response *httptest.ResponseRecorder) int
		want     int
		readUpTo bool
	}{
		"mark all as read": {
			post: apitest.PostInboxRead, through: "read_through", replied: time.Second,
			changed: apitest.MarkedBy, want: 1, readUpTo: true,
		},
		"dismiss": {
			post: apitest.PostInboxDismiss, through: "dismiss_through", replied: -time.Millisecond,
			changed: apitest.DismissedBy, want: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			handler, database := seed.Handler, seed.Database
			through := testserver.DatabaseNow(t, database.Pool)
			response := pressBehindAnotherWrite(t, seed, aheadAtTheIssue(t, seed), func(held pgx.Tx) {
				writeThreadReply(t, held, seed.FirstIssue, seed.First, "session", "s1", through.Add(press.replied))
			}, func() *httptest.ResponseRecorder {
				return press.post(t, handler, "alice", map[string]any{
					press.through: through.UTC().Format(time.RFC3339Nano), "issue": seed.FirstIssue,
				})
			})
			if changed := press.changed(t, response); changed != press.want {
				t.Errorf("the press changed %d threads, want %d", changed, press.want)
			}
			if read, _ := apitest.ReadThrough(t, database, seed.First); read.Equal(through) != press.readUpTo {
				t.Errorf("the thread is read up to %s and the press was made at %s, want them equal: %t", read, through, press.readUpTo)
			}
			threadLeftUnreadInTheInbox(t, handler, seed.First, apitest.ThreadDismissal(t, database, "alice", seed.First))
		})
	}
}

func TestAMarkFromAClockThatIsAheadReachesNoReplyThatCameWhileItWaited(t *testing.T) {
	t.Parallel()
	const (
		threadRead = `select read_through from user_threads where login = 'alice' and thread_id = $1`
		agentRead  = `select read_through from user_agent_read where login = 'alice' and session_id = $1`
		agentClear = `select cleared_before from user_agent_state where login = 'alice' and session_id = $1`
	)
	for name, mark := range map[string]struct {
		method, route, field, stored string
	}{
		"mark all as read":        {http.MethodPost, "/api/v1/me/inbox/read", "read_through", threadRead},
		"the read of a thread":    {http.MethodPut, "/api/v1/me/threads/%s/read", "read_through", threadRead},
		"the mark of a thread":    {http.MethodPatch, "/api/v2/me/marks/thread/%s", "read_through", threadRead},
		"the state of an agent":   {http.MethodPut, "/api/v1/me/agents/%s/state", "read_through", agentRead},
		"the mark of an agent":    {http.MethodPatch, "/api/v2/me/marks/agent/%s", "read_through", agentRead},
		"the clear of an agent":   {http.MethodPut, "/api/v1/me/agents/%s/state", "cleared_before", agentClear},
		"a clear among the marks": {http.MethodPatch, "/api/v2/me/marks/agent/%s", "cleared_before", agentClear},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			first, marked := aheadAtTheIssue(t, seed), seed.First
			if mark.stored != threadRead {
				first, marked = aheadAtThePersonsMarks(t, seed), "s1"
			}
			route := mark.route
			if strings.Contains(route, "%s") {
				route = fmt.Sprintf(route, marked)
			}
			pressed := testserver.DatabaseNow(t, seed.Database.Pool)
			var replied time.Time
			pressBehindAnotherWrite(t, seed, first, func(held pgx.Tx) {
				replied = testserver.DatabaseNow(t, seed.Database.Pool)
				if mark.stored == threadRead {
					writeThreadReply(t, held, seed.FirstIssue, seed.First, "session", "s1", replied)
				} else {
					testserver.WriteAgentReply(t, held, seed.AgentReply, "session", "s1", replied)
				}
			}, func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, seed.Handler, mark.method, route, map[string]any{
					mark.field: pressed.Add(30 * time.Second).UTC().Format(time.RFC3339Nano),
				}, "alice")
			})
			var through time.Time
			if err := seed.Database.Pool.QueryRow(t.Context(), mark.stored, marked).Scan(&through); err != nil {
				t.Fatalf("read the stored mark: %v", err)
			}
			if through.Before(pressed) || !through.Before(replied) {
				t.Errorf("the mark reaches to %s, want a time from its press at %s up to before the reply at %s", through, pressed, replied)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestInboxReadRacingOneThreadsOwnMark(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mark race", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	shared := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
	other := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Also racing"}, "alice")
	for round := range apitest.RaceRounds {
		apitest.SessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": shared.ID})
		apitest.SessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": other.ID})
		mark := testserver.DatabaseNow(t, database.Pool)
		all, one := apitest.Race(t, round,
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, handler, "alice", apitest.SetThroughV2("read_through", mark, nil))
			},
			func() *httptest.ResponseRecorder {
				return apitest.MarkThreadReadV2(t, handler, "alice", shared.ID, mark)
			})
		if all.Code != http.StatusOK || one.Code != http.StatusOK {
			t.Fatalf("round %d: mark-all %d %s, thread mark %d %s",
				round, all.Code, all.Body.String(), one.Code, one.Body.String())
		}
		marked := apitest.MarksUpdatedV2(t, all)
		if marked == 0 {
			t.Fatalf("round %d: the mark-all marked nothing, so it never took the write path", round)
		}
		states := threadStates(t, database, "alice", []string{shared.ID, other.ID})
		for name, thread := range map[string]string{"the shared thread": shared.ID, "the other thread": other.ID} {
			through, unread := states[thread].readThrough, states[thread].unread
			if through.Before(mark.Truncate(time.Microsecond)) || unread {
				t.Fatalf("round %d: %s's read mark %s lost the mark %s (unread %v)", round, name, through, mark, unread)
			}
		}
	}
}

const inboxReadRaceThreads = 24

func markAllOnPlan(t *testing.T, deps core.Deps, plan storetest.Plan) http.Handler {
	t.Helper()
	deps.Store = &store.Store{Pool: storetest.Planned(t, deps.Store.Pool, plan)}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	(*api.ServerInboxStatementBoundForTest(served)) = apitest.PastTheRun
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	return mux
}

func unreadAgain(t *testing.T, database *store.Store, threads []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with lifted as (
			delete from user_threads
			where login = 'alice' and thread_id = any($1::uuid[])
			returning login, thread_id, kind, project_key, issue_key, artifact_id, replied_at,
			          last_reply_id
		)
		insert into user_threads (
			login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at,
			last_reply_id
		)
		select login, thread_id, kind, project_key, issue_key, artifact_id,
		       replied_at - interval '1 second', replied_at, last_reply_id
		from lifted order by thread_id desc
	`, threads); err != nil {
		t.Fatalf("leave the threads unread again: %v", err)
	}
}

func heapOrder(t *testing.T, database *store.Store, threads []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select thread_id::text from user_threads
		where login = 'alice' and thread_id = any($1::uuid[])
		order by ctid
	`, threads)
	if err != nil {
		t.Fatalf("read the caller's rows in heap order: %v", err)
	}
	heap, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the caller's rows in heap order: %v", err)
	}
	if len(heap) != len(threads) {
		t.Fatalf("the heap holds %d of the %d threads", len(heap), len(threads))
	}
	return heap
}

const raceGateAttempts = 10

func raceGate(t *testing.T, database *store.Store, threads []string) []string {
	t.Helper()
	for attempt := range raceGateAttempts {
		if attempt > 0 {
			unreadAgain(t, database, threads)
		}
		heap := heapOrder(t, database, threads)
		var marked []string
		for position, candidate := range heap {
			above, behind := []string{candidate}, 0
			for other, thread := range heap {
				if thread > candidate {
					above = append(above, thread)
					if other < position {
						behind++
					}
				}
			}
			if behind > 0 && len(above) > len(marked) {
				marked = above
			}
		}
		if marked != nil {
			slices.Sort(marked)
			return marked
		}
	}
	t.Fatalf(
		"after %d re-lays the heap still holds the threads in thread id order, so the two presses would agree",
		raceGateAttempts,
	)
	return nil
}

func markThreadsRead(t *testing.T, database *store.Store, threads []string) {
	t.Helper()
	if len(threads) == 0 {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update user_threads set read_through = now()
		where login = 'alice' and thread_id = any($1::uuid[])
	`, threads); err != nil {
		t.Fatalf("mark the threads this round leaves out read: %v", err)
	}
}

func raceBehindGate(
	t *testing.T, round int, held apitest.GateHold, names [2]string, first, second func() *httptest.ResponseRecorder,
) (*httptest.ResponseRecorder, *httptest.ResponseRecorder, int) {
	t.Helper()
	requests := [2]*apitest.PendingRequest{apitest.StartRequest(first), apitest.StartRequest(second)}
	type gateQueue struct {
		waiting int
		err     error
		early   int
	}
	queue := testwait.Until(t, fmt.Sprintf(
		"round %d: %s and %s to queue behind the gate row, or one of them to answer (the queue last read)",
		round, names[0], names[1],
	), func() (gateQueue, bool) {
		for which, request := range requests {
			if request.Finished() {
				return gateQueue{early: which}, true
			}
		}
		waiting, err := storetest.LockWaiters(context.Background(), held.Tx)
		return gateQueue{waiting: waiting, err: err, early: -1}, err != nil || waiting >= 2
	})
	held.Release()
	for which, request := range requests {
		testwait.Receive(t, fmt.Sprintf("round %d: %s to answer once the gate row was released", round, names[which]), request.Done)
	}
	if queue.err != nil {
		t.Fatalf("round %d: read the backends queued behind the gate row: %v", round, queue.err)
	}
	if queue.early >= 0 {
		early := requests[queue.early].Response
		t.Fatalf("round %d: %s answered %d %s while the gate row was held, so it never queued behind it",
			round, names[queue.early], early.Code, early.Body.String())
	}
	return requests[0].Response, requests[1].Response, queue.waiting
}

func TestInboxReadRacingAnotherMarkAll(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two presses", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := make([]string, 0, inboxReadRaceThreads)
	for index := range inboxReadRaceThreads {
		threads = append(threads, apitest.SeedUnreadThread(t, handler, comments, fmt.Sprintf("Racing %d?", index)))
	}
	byThreadID := markAllOnPlan(t, deps, storetest.IndexScan)
	byHeap := markAllOnPlan(t, deps, storetest.SequentialScan)
	for round := range apitest.RaceRounds {
		unreadAgain(t, database, threads)
		marks := raceGate(t, database, threads)
		markThreadsRead(t, database, slices.DeleteFunc(slices.Clone(threads), func(thread string) bool {
			return slices.Contains(marks, thread)
		}))
		mark := testserver.DatabaseNow(t, database.Pool)
		later := mark.Add(time.Millisecond)
		held := apitest.HoldGateThread(t, database)
		first, second, queued := raceBehindGate(t, round, held,
			[2]string{"the press in thread_id order", "the press in heap order"},
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byThreadID, "alice", apitest.SetThroughV2("read_through", mark, nil))
			},
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byHeap, "alice", apitest.SetThroughV2("read_through", later, nil))
			})
		if queued != 2 {
			t.Fatalf("round %d: %d presses queued on the gate row, want both of them", round, queued)
		}
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("round %d: the press in thread_id order %d %s, the press in heap order %d %s",
				round, first.Code, first.Body.String(), second.Code, second.Body.String())
		}
		marked := apitest.MarksUpdatedV2(t, first) + apitest.MarksUpdatedV2(t, second)
		if marked < len(marks) {
			t.Fatalf("round %d: the two presses marked %d threads between them, want at least %d",
				round, marked, len(marks))
		}
		states := threadStates(t, database, "alice", marks)
		for _, thread := range marks {
			through, unread := states[thread].readThrough, states[thread].unread
			if through.Before(mark.Truncate(time.Microsecond)) || unread {
				t.Fatalf("round %d: thread %s's read mark %s lost the mark %s (unread %v)",
					round, thread, through, mark, unread)
			}
		}
	}
}

func TestAMarkAllOverTwoProjectsTakesTheirLocksInLockKeyOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	candidates := []string{"PA", "PB", "PC", "PD", "PE", "PF", "PG", "PH"}
	var named, sorted string
	for _, first := range candidates {
		for _, second := range candidates {
			if first >= second || named != "" {
				continue
			}
			var inverted bool
			if err := database.Pool.QueryRow(ctx, `select hashtext($1) > hashtext($2)`,
				store.ProjectOwner(first).LockKey(), store.ProjectOwner(second).LockKey()).Scan(&inverted); err != nil {
				t.Fatalf("order the lock keys: %v", err)
			}
			if inverted {
				named, sorted = first, second
			}
		}
	}
	if named == "" {
		t.Fatal("no two candidate projects order differently by name and by lock key")
	}
	for _, project := range []string{named, sorted} {
		issue := apitest.CreateInteractionIssue(t, handler, project, "Unread in "+project, "A spec")
		apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Read me in "+project+"?")
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(sorted)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", sorted, err)
	}
	through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.PatchMarksV2(t, handler, "alice", map[string]any{"set": map[string]any{"read_through": through}})
	}()
	if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered); answeredEarly {
		t.Fatalf("the press answered %d %s while this test held %s's owner lock", early.Code, early.Body.String(), sorted)
	}
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(named)); err != nil {
		t.Fatalf("the other writer could not take %s's owner lock behind %s's: %v; the press held %s's lock while "+
			"it waited for %s's, against the lock-key order", named, sorted, err, named, sorted)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other writer: %v", err)
	}
	if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK || apitest.MarksUpdatedV2(t, response) != 2 {
		t.Fatalf("the press once the other writer committed: status=%d body=%s, want both threads marked",
			response.Code, response.Body.String())
	}
}

func TestAMarkAllWhoseStatementWaitsPastItsBoundAnswersTheTimeoutAndMarksNothing(t *testing.T) {
	t.Parallel()
	trace := &apitest.StatementTrace{}
	seed := testserver.SeedInboxReadOn(t, testserver.TestServerOptions{Tracer: trace})
	testserver.AwaitSettledDocuments(t, seed.Database)
	unread := []string{seed.First, seed.Second, seed.Other, seed.Document, seed.Agent}
	slices.Sort(unread)
	if before := apitest.UnreadThreadsV2(t, seed.Handler, "alice"); !slices.Equal(before, unread) {
		t.Fatalf("still unread before the press = %#v, want the seed's five threads %#v", before, unread)
	}
	held := apitest.HoldGateThread(t, seed.Database)
	through := seed.Cutoff.UTC().Format(time.RFC3339Nano)
	press := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return apitest.PatchMarksV2(t, seed.Handler, "alice", map[string]any{"set": map[string]any{"read_through": through}})
	})
	testwait.Receive(t, "the press to answer once its statement bound ended its wait on the held row", press.Done)
	var ends []apitest.StatementTraceEvent
	for _, event := range trace.Recorded() {
		if event.Ended && event.Sql == inbox.InboxReadLockThreadsForTest+" nowait" {
			ends = append(ends, event)
		}
	}
	timedOut := func(err error) bool {
		state := store.ReadSQLState(err)
		return state.Is(pgerrcode.QueryCanceled) && strings.Contains(state.PgError().Message, "statement timeout")
	}
	if len(ends) != 1 || !timedOut(ends[0].Err) {
		t.Fatalf("the press's lock of alice's threads ended %v, want once, with Postgres's statement timeout (%s)", ends, pgerrcode.QueryCanceled)
	}
	if press.Response.Code != http.StatusInternalServerError {
		t.Fatalf("the press whose wait outlasted its statement bound answered %s, want 500", press)
	}
	held.Release()
	if after := apitest.UnreadThreadsV2(t, seed.Handler, "alice"); !slices.Equal(after, unread) {
		t.Fatalf("still unread after the cancelled press = %#v, want the seed's five threads %#v", after, unread)
	}
}
