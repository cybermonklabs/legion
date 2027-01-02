//go:build testhooks

package inbox_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writeAgentReplyBehind(into core.QueryerForTest, parent, kind, id string, at time.Time) <-chan error {
	written := make(chan error, 1)
	go func() {
		var reply string
		written <- into.QueryRow(context.Background(), apitest.WriteAgentReplyInsert,
			parent, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&reply)
	}()
	return written
}

func writeThreadReply(t *testing.T, into core.QueryerForTest, issue, thread, kind, id string, at time.Time) string {
	t.Helper()
	var written string
	if err := into.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to, created_at)
		values ($1, jsonb_build_object('kind', $3::text, 'id', $4::text), 'Written at ' || $5::text,
		        $2, $5::text::timestamptz)
		returning id::text
	`, issue, thread, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&written); err != nil {
		t.Fatalf("write a %s comment in %s: %v", kind, thread, err)
	}
	return written
}

func TestADismissedAgentThreadComesBackOnASessionReplyWhateverItsTime(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	if dismissed := testserver.DismissV2(t, handler, database, "alice", apitest.MessageV2(seed.Agent)); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the agent thread", dismissed)
	}
	mark := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent)
	if mark == nil {
		t.Fatal("the dismissal wrote no mark on the agent thread")
	}

	testserver.WriteAgentReply(t, database.Pool, seed.Agent, "user", "alice", mark.Add(time.Minute))
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at == nil {
		t.Fatal("the agent thread's mark is gone after a reply of the caller's own")
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateDismissedForTest); !slices.Contains(away, seed.Agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread still there", away)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateInboxForTest); slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread still out of it", inbox)
	}

	testserver.WriteAgentReply(t, database.Pool, seed.AgentReply, "session", "s1", mark.Add(-time.Minute))
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at != nil {
		t.Fatalf("the agent thread still carries the mark %s after a session replied in it", at)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateInboxForTest); !slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread back", inbox)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateDismissedForTest); slices.Contains(away, seed.Agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread gone from it", away)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Contains(unread, seed.Agent) {
		t.Fatalf("state=unread = %#v, want the agent thread unread again", unread)
	}
}

func threadArtifact(t *testing.T, database *store.Store, login, thread string) string {
	t.Helper()
	var artifact string
	if err := database.Pool.QueryRow(context.Background(), `
		select artifact_id::text from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&artifact); err != nil {
		t.Fatalf("read the document %s's thread %s hangs under: %v", login, thread, err)
	}
	return artifact
}

func holdGateDocument(t *testing.T, database *store.Store, document string) apitest.GateHold {
	t.Helper()
	hold := apitest.BeginGateHold(t, database, "the gate document's owner")
	if err := store.LockOwner(context.Background(), hold.Tx, store.ArtifactOwner(document)); err != nil {
		t.Fatalf("hold the gate document's owner: %v", err)
	}
	return hold
}

func threadLeftUnreadInTheInbox(t *testing.T, handler http.Handler, thread string, at *time.Time) {
	t.Helper()
	if at != nil {
		t.Fatalf("thread %s carries the dismissal %s, past a reply nobody has read", thread, at)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateInboxForTest); !slices.Contains(inbox, thread) {
		t.Fatalf("state=inbox = %#v, want the thread replied to while the dismiss ran", inbox)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiinbox.MyRepliesStateDismissedForTest); slices.Contains(away, thread) {
		t.Fatalf("state=dismissed = %#v, want the thread replied to while the dismiss ran left out of it", away)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Contains(unread, thread) {
		t.Fatalf("state=unread = %#v, want the thread replied to while the dismiss ran unread", unread)
	}
}

func dismissRanAndLeftTheThread(
	t *testing.T, seed apitest.InboxReadSeed, response *httptest.ResponseRecorder,
	dismissed int, thread string, mark *time.Time,
) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if changed := apitest.MarksUpdatedV2(t, response); changed != dismissed {
		t.Fatalf("dismissed = %d, want %d: the threads this window leaves the dismiss free to write",
			changed, dismissed)
	}
	if at := apitest.ThreadDismissal(t, seed.Database, "alice", seed.Document); at == nil {
		t.Fatal("the document thread carries no mark, so the dismiss wrote nothing at all")
	}
	threadLeftUnreadInTheInbox(t, seed.Handler, thread, mark)
}

func dismissChangedNothing(t *testing.T, response *httptest.ResponseRecorder, why string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if dismissed := apitest.MarksUpdatedV2(t, response); dismissed != 0 {
		t.Fatalf("dismissed = %d, want none: %s", dismissed, why)
	}
}

func dismissChangedNothingAndLeftTheThread(
	t *testing.T, handler http.Handler, response *httptest.ResponseRecorder,
	thread string, mark *time.Time, why string,
) {
	t.Helper()
	dismissChangedNothing(t, response, why)
	threadLeftUnreadInTheInbox(t, handler, thread, mark)
}

func TestDismissLeavesAThreadRepliedToWhileItRan(t *testing.T) {
	t.Parallel()
	type window struct {
		body      func(t *testing.T, seed apitest.InboxReadSeed) map[string]any
		write     func(t *testing.T, seed apitest.InboxReadSeed)
		thread    func(seed apitest.InboxReadSeed) string
		mark      func(t *testing.T, seed apitest.InboxReadSeed) *time.Time
		dismissed int
	}
	replyThread := window{
		write: func(t *testing.T, seed apitest.InboxReadSeed) {
			apitest.SessionComment(t, seed.Handler, "/api/v1/issues/"+seed.FirstIssue+"/comments",
				map[string]any{"body": "One more thing.", "reply_to": seed.First})
		},
		thread: func(seed apitest.InboxReadSeed) string { return seed.First },
		mark: func(t *testing.T, seed apitest.InboxReadSeed) *time.Time {
			return apitest.ThreadDismissal(t, seed.Database, "alice", seed.First)
		},
	}
	named, filtered := replyThread, replyThread
	named.body = func(t *testing.T, seed apitest.InboxReadSeed) map[string]any {
		return testserver.DismissBodyV2(t, seed.Database, "alice", apitest.ThreadV2(seed.Document), apitest.ThreadV2(seed.First))
	}
	named.dismissed = 1
	filtered.body = func(t *testing.T, seed apitest.InboxReadSeed) map[string]any {
		return apitest.SetThroughV2("dismissed_through", testserver.DatabaseNow(t, seed.Database.Pool),
			map[string]any{"kind": []string{apiinbox.MyReplyKindReplyForTest}})
	}
	filtered.dismissed = 3
	for name, row := range map[string]window{
		"a named reply dismiss":    named,
		"a filtered reply dismiss": filtered,
		"an agent dismiss": {
			body: func(t *testing.T, seed apitest.InboxReadSeed) map[string]any {
				return testserver.DismissBodyV2(t, seed.Database, "alice", apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent))
			},
			write: func(t *testing.T, seed apitest.InboxReadSeed) {
				replied := apitest.ReplyTo(t, seed.Handler, seed.Agent, "And another thing.")
				if replied.Code != http.StatusCreated {
					t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
				}
			},
			thread: func(seed apitest.InboxReadSeed) string { return seed.Agent },
			mark: func(t *testing.T, seed apitest.InboxReadSeed) *time.Time {
				return apitest.AgentThreadDismissal(t, seed.Database, "alice", seed.Agent)
			},
			dismissed: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			database := seed.Database
			body := row.body(t, seed)
			held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.Document))
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.PatchMarksV2(t, seed.Handler, "alice", body) }()
			storetest.WaitForStatementBehind(t, database, held.Tx, store.OwnersLockShared)
			row.write(t, seed)
			held.Release()
			dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), row.dismissed, row.thread(seed), row.mark(t, seed))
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
				return apitest.DecodeBody[apiinbox.MarkUpdatesV2ForTest](t, response).Updated
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			handler, database := seed.Handler, seed.Database
			if dismissed := testserver.DismissRows(t, handler, database, "alice",
				apiinbox.InboxDismissReplyPrefixForTest+seed.First, apiinbox.InboxDismissAgentPrefixForTest+seed.Agent); dismissed != 2 {
				t.Fatalf("dismissed = %d, want the reply thread and the agent thread", dismissed)
			}
			through := testserver.DatabaseNow(t, database.Pool)
			newer := through.Add(time.Minute)
			response := pressBehindAnotherWrite(t, seed, aheadAtTheIssue(t, seed), func(held pgx.Tx) {
				for _, thread := range []string{seed.First, seed.Agent} {
					if changed, err := held.Exec(context.Background(), `update user_threads set dismissed_at = $1 where login = 'alice' and thread_id = $2`,
						newer, thread); err != nil || changed.RowsAffected() != 1 {
						t.Fatalf("dismiss the thread %s again: %v %v", thread, changed, err)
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

func TestARestoreOnlyTriesTheDismissalThatAReplyTakesAway(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	row := apiinbox.InboxDismissAgentPrefixForTest + seed.Agent
	if dismissed := testserver.DismissRows(t, handler, database, "alice", row); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the agent thread", dismissed)
	}
	replying := holdSessionReply(t, database, seed.AgentReply)
	restored := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/dismiss",
		map[string]any{"threads": []string{row}, "restore": true}, "alice")
	apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
	replying.Commit(t)
	if response := apitest.AwaitResponse(t, restored); response.Code != http.StatusOK || apitest.DismissedBy(t, response) != 0 {
		t.Errorf("the restore answered %d %s, want 200 with no thread: the reply had put the thread back", response.Code, response.Body.String())
	}
}

func holdSessionReply(t *testing.T, database *store.Store, parent string) apitest.GateHold {
	t.Helper()
	hold := apitest.BeginGateHold(t, database, "the reply this test holds")
	testserver.WriteAgentReply(t, hold.Tx, parent, "session", "s1", testserver.DatabaseNow(t, hold.Tx))
	return hold
}

func TestDismissLeavesAnAgentThreadWhoseReplyCommitsAsItWrites(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent))
	held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.Document))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	dismissing := storetest.WaitForStatementBehind(t, database, held.Tx, store.OwnersLockShared)
	replying := holdSessionReply(t, database, seed.AgentReply)
	held.Release()
	apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
	if queued, err := storetest.QueuedBehind(context.Background(), replying.Tx, dismissing); err != nil || queued {
		t.Fatalf("the dismiss's backend waits for the held root: %t, error: %v; want a nonblocking attempt", queued, err)
	}
	replying.Commit(t)

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent))
}

func TestADismissHoldingTheAgentRootGivesTheThreadBackOnTheReply(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent))
	held := apitest.HoldGateThread(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.Tx, marks.LockThreadsForTest+" nowait")
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() { replied <- apitest.ReplyTo(t, handler, seed.Agent, "And another thing.") }()
	apitest.AwaitWaitersBehind(t, held.Tx, 2, "the dismiss and the reply to queue behind the gate row", "the gate row", func() {
		select {
		case response := <-answered:
			t.Fatalf("the dismiss answered %d %s before the reply queued behind it", response.Code, response.Body.String())
		case reply := <-replied:
			t.Fatalf("the reply answered %d %s without queuing at the root the dismiss holds", reply.Code, reply.Body.String())
		default:
		}
	})
	held.Release()

	response := testwait.Receive(t, "the dismiss to answer", answered)
	if reply := testwait.Receive(t, "the reply to answer", replied); reply.Code != http.StatusCreated {
		t.Fatalf("the reply answered %d %s", reply.Code, reply.Body.String())
	}
	dismissRanAndLeftTheThread(t, seed, response, 2, seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent))
}

func TestAPersonsOwnAgentReplyAndADismissOfItsRootRunOneAfterTheOther(t *testing.T) {
	t.Parallel()
	t.Run("the dismiss holds the root first", func(t *testing.T) {
		seed := testserver.SeedHeldInboxRead(t)
		body := testserver.DismissBodyV2(t, seed.Database, "alice", apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent))
		held := apitest.HoldGateThread(t, seed.Database)
		dismiss := make(chan *httptest.ResponseRecorder, 1)
		go func() { dismiss <- apitest.PatchMarksV2(t, seed.Handler, "alice", body) }()
		storetest.WaitForStatementBehind(t, seed.Database, held.Tx, marks.LockThreadsForTest+" nowait")
		reply := apitest.StartOwnAgentReply(t, seed.Handler, seed.AgentReply)
		if response, early := storetest.AwaitWriterInMemory(t, seed.Database, "the own reply", reply); early {
			t.Fatalf("the own reply answered %d %s while Dismiss held the person's marks", response.Code, response.Body.String())
		}
		held.Release()

		response := testwait.Receive(t, "Dismiss to answer", dismiss)
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		if changed := apitest.MarksUpdatedV2(t, response); changed != 2 {
			t.Fatalf("Dismiss changed %d threads, want both", changed)
		}
		response = testwait.Receive(t, "the own reply to answer", reply)
		apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
		written := apitest.DecodeBody[model.Message](t, response)
		if mark := apitest.AgentThreadDismissal(t, seed.Database, "alice", seed.Agent); mark == nil || !mark.Before(written.CreatedAt) {
			t.Errorf("after the own reply committed last, the mark is %v, want the Dismiss's, earlier than the reply's time %s", mark, written.CreatedAt)
		}
	})
	t.Run("the reply holds the root first", func(t *testing.T) {
		seed := testserver.SeedHeldInboxRead(t)
		body := testserver.DismissBodyV2(t, seed.Database, "alice", apitest.MessageV2(seed.Agent))
		held := apitest.HoldGateRow(t, seed.Database, "a read mark of the session reply alice answers", `
			insert into user_agent_reply_read (login, session_id, reply_id)
			select 'alice', direct_session_id, id from comments where id = $1`, seed.AgentReply)
		reply := apitest.StartOwnAgentReply(t, seed.Handler, seed.AgentReply)
		apitest.AwaitWaitersBehind(t, held.Tx, 1, "the own reply", "the read mark", func() {
			select {
			case response := <-reply:
				t.Fatalf("the own reply answered %d %s before it queued", response.Code, response.Body.String())
			default:
			}
		})
		dismiss := make(chan *httptest.ResponseRecorder, 1)
		go func() { dismiss <- apitest.PatchMarksV2(t, seed.Handler, "alice", body) }()
		if response, early := storetest.AwaitWriterInMemory(t, seed.Database, "Dismiss", dismiss); early {
			t.Fatalf("Dismiss answered %d %s while the own reply held the person's marks", response.Code, response.Body.String())
		}
		held.Release()

		response := testwait.Receive(t, "the own reply to answer", reply)
		apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
		written := apitest.DecodeBody[model.Message](t, response)
		response = testwait.Receive(t, "Dismiss to answer", dismiss)
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		if changed := apitest.MarksUpdatedV2(t, response); changed != 1 {
			t.Fatalf("Dismiss changed %d threads, want the Agent thread", changed)
		}
		if mark := apitest.AgentThreadDismissal(t, seed.Database, "alice", seed.Agent); mark == nil || !mark.After(written.CreatedAt) {
			t.Errorf("after Dismiss committed last, the mark is %v, want it later than the reply's time %s", mark, written.CreatedAt)
		}
	})
}

// TestMarksOfBothBuildsTakeTheirLocksInOneOrder: a write of a conversation takes the person's lock alone and then the first post,
// so it meets no write of the release before, which takes the person's lock shared and then a dismissal, in the other order.
func TestMarksOfBothBuildsTakeTheirLocksInOneOrder(t *testing.T) {
	t.Parallel()
	t.Run("a restore of the release before runs", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedHeldInboxRead(t)
		row := apiinbox.InboxDismissAgentPrefixForTest + seed.Agent
		if dismissed := testserver.DismissRows(t, seed.Handler, seed.Database, "alice", row); dismissed != 1 {
			t.Fatalf("dismissed = %d, want the agent thread", dismissed)
		}
		older := apitest.BeginGateHold(t, seed.Database, "a restore of the release before")
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := older.Tx.Exec(t.Context(), statement, args...); err != nil {
				t.Fatalf("restore as the release before does: %v", err)
			}
		}
		exec(`select pg_advisory_xact_lock_shared($1::int4, hashtext($2))`, core.PersonMarksLockNamespaceForTest, "alice")
		exec(`select 1 from user_agent_comment_thread_dismissed
			where login = $1 and comment_id = any($2::uuid[])
			order by comment_id
			for no key update`, "alice", []string{seed.Agent})
		restored := apitest.ServeRequest(t, seed.Handler, http.MethodPost, "/api/v1/me/inbox/dismiss",
			map[string]any{"threads": []string{row}, "restore": true}, "alice")
		apitest.AwaitMarkTurnPlaces(t, seed.Database, nil, 1, 0, restored)
		exec(`delete from user_agent_comment_thread_dismissed
			where login = $1 and comment_id = any($3::uuid[])
			  and dismissed_at <= coalesce($2::text::timestamptz, 'infinity')
			returning comment_id::text, false`, "alice", nil, []string{seed.Agent})
		older.Commit(t)
		if response := apitest.AwaitResponse(t, restored); response.Code != http.StatusOK || apitest.DismissedBy(t, response) != 0 {
			t.Errorf("the restore answered %d %s, want 200 with no thread: the one before it had put the thread back", response.Code, response.Body.String())
		}
		requireSameConversations(t, seed.Database)
	})
	t.Run("a dismissal waits for the first post", func(t *testing.T) {
		t.Parallel()
		seed := testserver.SeedHeldInboxRead(t)
		body := testserver.DismissBodyV2(t, seed.Database, "alice", apitest.MessageV2(seed.Agent))
		post := apitest.HoldGateRow(t, seed.Database, "the first post", `select 1 from comments where id = $1 for update`, seed.Agent)
		dismiss := make(chan *httptest.ResponseRecorder, 1)
		go func() { dismiss <- apitest.PatchMarksV2(t, seed.Handler, "alice", body) }()
		apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
		reply := apitest.StartOwnAgentReply(t, seed.Handler, seed.AgentReply)
		apitest.AwaitMarkTurnPlaces(t, seed.Database, post.Tx, 0, 2, dismiss, reply)
		post.Release()
		response := testwait.Receive(t, "Dismiss to answer", dismiss)
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		if changed := apitest.MarksUpdatedV2(t, response); changed != 1 {
			t.Errorf("Dismiss changed %d threads, want the Agent thread", changed)
		}
		apitest.RequireOwnWriteStatus(t, testwait.Receive(t, "the own reply to answer", reply), http.StatusCreated)
		requireSameConversations(t, seed.Database)
	})
}

func requireSameConversations(t *testing.T, database *store.Store) {
	t.Helper()
	if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
		t.Errorf("the older tables differ from user_threads for %q", apart)
	}
}

func TestDismissLeavesAnAgentThreadWhoseOlderReplyCommitsAtItsRoot(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.MessageV2(seed.Agent))
	replying := holdSessionReply(t, database, seed.AgentReply)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
	replying.Commit(t)

	dismissChangedNothingAndLeftTheThread(t, handler, testwait.Receive(t, "the dismiss to answer", answered), seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent),
		"the thread holds a reply the page never drew")
}

func TestADismissHoldingTheAgentRootGivesTheThreadBackOnAnOlderReply(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent))
	replying := apitest.BeginGateHold(t, database, "the reply this test holds")
	stamp := testserver.DatabaseNow(t, replying.Tx)
	held := apitest.HoldGateThread(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.Tx, marks.LockThreadsForTest+" nowait")
	written := writeAgentReplyBehind(replying.Tx, seed.AgentReply, "session", "s1", stamp)
	apitest.AwaitWaitersBehind(t, held.Tx, 2, "the dismiss and the reply to queue behind the gate row", "the gate row", func() {
		select {
		case response := <-answered:
			t.Fatalf("the dismiss answered %d %s before the reply queued behind it", response.Code, response.Body.String())
		case err := <-written:
			t.Fatalf("the reply's write ended (%v) without queuing at the root the dismiss holds", err)
		default:
		}
	})
	held.Release()

	response := testwait.Receive(t, "the dismiss to answer", answered)
	if err := testwait.Receive(t, "the held reply write to end once the dismiss lets the root go", written); err != nil {
		t.Fatalf("write the reply this test held behind the root: %v", err)
	}
	replying.Commit(t)
	dismissRanAndLeftTheThread(t, seed, response, 2, seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent))
}

func TestDismissLeavesAReplyThreadWhoseOlderCommentCommitsBeforeItWrites(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.Document), apitest.ThreadV2(seed.First))
	writing := apitest.BeginGateHold(t, database, "the comment this test holds")
	stamp := testserver.DatabaseNow(t, writing.Tx)
	held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.Document))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.Tx, store.OwnersLockShared)
	writeThreadReply(t, writing.Tx, seed.FirstIssue, seed.First, "session", "s1", stamp)
	writing.Commit(t)
	held.Release()

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.First,
		apitest.ThreadDismissal(t, database, "alice", seed.First))
}

func TestDismissSkipsAReplyThreadWhoseTriggerHoldsTheRowItWrites(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.Document), apitest.ThreadV2(seed.First))
	writing := apitest.BeginGateHold(t, database, "the comment this test holds")
	writeThreadReply(t, writing.Tx, seed.FirstIssue, seed.First, "session", "s1", testserver.DatabaseNow(t, writing.Tx))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	apitest.AwaitInboxRowAttempt(t, seed.Trace, marks.LockThreadsForTest)
	writing.Commit(t)

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.First,
		apitest.ThreadDismissal(t, database, "alice", seed.First))
}

func TestDismissLeavesAnAgentThreadWhoseInterleavedRepliesInvertTheirStamps(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedHeldInboxRead(t)
	handler, database := seed.Handler, seed.Database
	replying := apitest.BeginGateHold(t, database, "the reply this test holds")
	testserver.WriteAgentReply(t, replying.Tx, seed.AgentReply, "session", "s1", testserver.DatabaseNow(t, replying.Tx))
	newest := testserver.WriteAgentReply(t, database.Pool, seed.AgentReply, "session", "s1", testserver.DatabaseNow(t, database.Pool))
	drawn := testserver.DismissItemsV2(t, database, "alice", apitest.MessageV2(seed.Agent))
	body := map[string]any{"items": drawn}
	seen, _ := drawn[0]["newest_reply"].(string)
	if seen != newest {
		t.Fatalf("the dismissal names %s as the row's newest reply, want %s, the one committed second", seen, newest)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.PatchMarksV2(t, handler, "alice", body) }()
	apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
	replying.Commit(t)

	dismissChangedNothingAndLeftTheThread(t, handler, testwait.Receive(t, "the dismiss to answer", answered), seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent),
		"the thread holds a reply nobody has read")
}

func TestDismissLeavesAnAgentThreadWhoseOlderReplyLandsBeforeThePress(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	replying := apitest.BeginGateHold(t, database, "the reply this test holds")
	older := testserver.WriteAgentReply(t, replying.Tx, seed.AgentReply, "session", "s1", testserver.DatabaseNow(t, replying.Tx))
	newest := testserver.WriteAgentReply(t, database.Pool, seed.AgentReply, "session", "s1", testserver.DatabaseNow(t, database.Pool))
	row := apitest.MessageV2(seed.Agent)
	drawn := testserver.DismissItemsV2(t, database, "alice", row)
	if seen, _ := drawn[0]["newest_reply"].(string); seen != newest {
		t.Fatalf("the page drew %s as the row's newest reply, want %s, the newer-stamped of the two", seen, newest)
	}
	if unread, _ := drawn[0]["unread_replies"].([]string); slices.Contains(unread, older) {
		t.Fatalf("the page drew %v as unread, which holds the reply still in flight", unread)
	}

	replying.Commit(t)
	landed := testserver.DismissItemsV2(t, database, "alice", row)[0]
	if seen, _ := landed["newest_reply"].(string); seen != newest {
		t.Fatalf("the thread's newest reply is %s after the older one landed, want %s: this row is about a write that moves neither stamp", seen, newest)
	}
	if unread, _ := landed["unread_replies"].([]string); !slices.Contains(unread, older) {
		t.Fatalf("the reply that landed is not unread (%v), so the press would have nothing to be refused by", unread)
	}

	dismissChangedNothingAndLeftTheThread(t, handler, apitest.PatchMarksV2(t, handler, "alice", map[string]any{"items": drawn}), seed.Agent,
		apitest.AgentThreadDismissal(t, database, "alice", seed.Agent),
		"the thread holds a reply the page never drew")
}

func TestDismissLeavesAReplyThreadWhoseOlderCommentLandsBeforeThePress(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	writing := apitest.BeginGateHold(t, database, "the comment this test holds")
	stamp := testserver.DatabaseNow(t, writing.Tx)
	apitest.SessionComment(t, handler, "/api/v1/issues/"+seed.FirstIssue+"/comments",
		map[string]any{"body": "One more thing.", "reply_to": seed.First})
	body := testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(seed.First))
	drawn := apitest.ThreadRowWrites(t, database, "alice", seed.First)

	writeThreadReply(t, writing.Tx, seed.FirstIssue, seed.First, "session", "s1", stamp)
	writing.Commit(t)
	landed := apitest.ThreadRowWrites(t, database, "alice", seed.First)
	if landed.Version == drawn.Version {
		t.Fatalf("version %d after a comment by somebody else landed, want it moved off the %d the page drew",
			landed.Version, drawn.Version)
	}
	if landed.LastReply != drawn.LastReply || !landed.RepliedAt.Equal(drawn.RepliedAt) {
		t.Fatalf("last_reply_id %s and replied_at %s after the older comment landed, want the %s and %s the page drew: this row is about the write that moves neither",
			landed.LastReply, landed.RepliedAt, drawn.LastReply, drawn.RepliedAt)
	}

	dismissChangedNothingAndLeftTheThread(t, handler, apitest.PatchMarksV2(t, handler, "alice", body), seed.First,
		apitest.ThreadDismissal(t, database, "alice", seed.First),
		"the row holds a comment the page never drew")
}
