//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitersAtALock(t *testing.T, held pgx.Tx) int {
	t.Helper()
	waiting, err := storetest.LockWaiters(testwait.ReadingContext(t), held)
	if err != nil {
		t.Fatal(err)
	}
	return waiting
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
	held := apitest.BeginGateHold(t, seed.Database, "the lock that the press waits for")
	if err := first.lock(context.Background(), held.Tx); err != nil {
		t.Fatalf("hold the lock that the press waits for: %v", err)
	}
	ahead := apitest.StartRequest(first.write)
	storetest.WaitForLockWaiters(t, held.Tx, 1)
	waiting := waitersAtALock(t, held.Tx)
	pressed := apitest.StartRequest(press)
	testwait.Until(t, "the press to wait behind the write ahead of it", func() (string, bool) {
		now := waitersAtALock(t, held.Tx)
		return fmt.Sprintf("%d writers wait at a lock, and %d before the press", now, waiting), now > waiting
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

func TestARestoreThatWaitsBehindAnotherWriteKeepsANewerDismissal(t *testing.T) {
	t.Parallel()
	for name, restore := range map[string]struct {
		method, route string
		body          func(through time.Time) map[string]any
		restored      func(*testing.T, *httptest.ResponseRecorder) int
	}{
		"up to a time": {
			method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			body: func(through time.Time) map[string]any {
				return map[string]any{"dismiss_through": through.UTC().Format(time.RFC3339Nano), "restore": true}
			},
			restored: apitest.DismissedBy,
		},
		"of everything": {
			method: http.MethodPatch, route: "/api/v2/me/marks",
			body: func(time.Time) map[string]any { return map[string]any{"set": map[string]any{"dismissed": false}} },
			restored: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return apitest.DecodeBody[api.MarkUpdatesV2ForTest](t, response).Updated
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			handler, database := seed.Handler, seed.Database
			if dismissed := testserver.DismissRows(t, handler, database, "alice",
				api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent); dismissed != 2 {
				t.Fatalf("dismissed = %d, want the reply thread and the agent thread", dismissed)
			}
			through := testserver.DatabaseNow(t, database.Pool)
			newer := through.Add(time.Minute)
			response := pressBehindAnotherWrite(t, seed, aheadAtTheIssue(t, seed), func(held pgx.Tx) {
				for _, dismissal := range []string{
					`update user_threads set dismissed_at = $1 where login = 'alice' and thread_id = $2`,
					`update user_agent_thread_dismissed set dismissed_at = $1 where login = 'alice' and message_id = $2`,
				} {
					thread := seed.First
					if strings.Contains(dismissal, "agent") {
						thread = seed.Agent
					}
					if _, err := held.Exec(context.Background(), dismissal, newer, thread); err != nil {
						t.Fatalf("dismiss the thread %s again: %v", thread, err)
					}
				}
			}, func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, restore.method, restore.route, restore.body(through), "alice")
			})
			if restored := restore.restored(t, response); restored != 0 {
				t.Errorf("the restore changed %d threads, want none: both were dismissed again after the press", restored)
			}
			for what, at := range map[string]*time.Time{
				"reply": apitest.ThreadDismissal(t, database, "alice", seed.First),
				"agent": apitest.AgentThreadDismissal(t, database, "alice", seed.Agent),
			} {
				if at == nil || !at.Equal(newer) {
					t.Errorf("the %s thread is dismissed at %v, want the newer dismissal at %s", what, at, newer)
				}
			}
		})
	}
}
