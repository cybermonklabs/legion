//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnOwnWriteLeavesAReplyThatCommittedWhileItWaitedUnread(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "OWNW", "A reply while the writer waits", "A spec")
	f := &testserver.OwnDismissFixture{Handler: handler, Database: database, Issue: issue.Key}

	run := func(t *testing.T, threadID string, request *http.Request, status int, insertReply string) (*httptest.ResponseRecorder, *time.Time) {
		t.Helper()
		ctx := t.Context()
		callHandler, callPID := testserver.OneConnectionHandler(t, deps)
		hold := apitest.BeginGateHold(t, database, "the issue's owner lock")
		if err := store.LockOwner(ctx, hold.Tx, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}

		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			callHandler.ServeHTTP(response, request.WithContext(ctx))
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, callPID, answered); early {
			t.Fatalf("the own write answered before it waited on the owner lock: status=%d body=%s",
				response.Code, response.Body.String())
		}

		var replyID string
		var replyAt time.Time
		if err := database.Pool.QueryRow(ctx, insertReply, issue.Key, threadID).Scan(&replyID, &replyAt); err != nil {
			t.Fatalf("commit bob's reply while alice waits: %v", err)
		}
		hold.Release()
		response := apitest.AwaitResponse(t, answered)
		apitest.RequireOwnWriteStatus(t, response, status)

		testserver.RequireNoOwnDismissal(t, f, apitest.OwnWrite{Person: "alice", RootID: threadID})
		row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", "?kind=reply&state=inbox"), threadID)
		if !row.Unread || row.UnreadCount != 1 || row.Reply.ID != replyID ||
			row.ReadThrough == nil || !replyAt.After(*row.ReadThrough) {
			t.Errorf("Inbox thread %s: reply=%s unread=%t unread_count=%d read_through=%v; want one unread reply %s at %v",
				threadID, row.Reply.ID, row.Unread, row.UnreadCount, row.ReadThrough, replyID, replyAt)
		}
		return response, row.ReadThrough
	}
	requireReadByItsWriter := func(t *testing.T, own model.Message, readThrough *time.Time) {
		t.Helper()
		if readThrough == nil || own.CreatedAt.After(*readThrough) {
			t.Errorf("alice's own message %s is stored at %v and her read mark is %v; want the mark at or after it, or her page draws her own words unread",
				own.ID, own.CreatedAt, readThrough)
		}
	}

	t.Run("answer", func(t *testing.T) {
		ask := f.CreateAsk(t, "bob", "v2")
		apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "I am checking.", "ask_id": ask.ID}, "alice")
		request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
			map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}}, "alice")
		run(t, ask.ID, request, http.StatusOK, `
			insert into comments (issue_key, author, body, ask_id)
			values ($1, '{"kind":"user","id":"bob"}', 'The smoke test passed.', $2)
			returning id::text, created_at`)
	})
	t.Run("decline", func(t *testing.T) {
		ask := f.CreateAsk(t, "bob", "v2")
		apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "I am checking.", "ask_id": ask.ID}, "alice")
		request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
			map[string]any{"state": "declined", "reason": "Not mine to answer."}, "alice")
		run(t, ask.ID, request, http.StatusOK, `
			insert into comments (issue_key, author, body, ask_id)
			values ($1, '{"kind":"user","id":"bob"}', 'The smoke test passed.', $2)
			returning id::text, created_at`)
	})
	t.Run("issue message reply", func(t *testing.T) {
		path := "/api/v1/issues/" + issue.Key + "/messages"
		root := apitest.OwnDismissMessage(t, handler, path, map[string]any{"body": "Is the deploy window open?"}, "alice")
		request := apitest.NewDispatchRequest(t, http.MethodPost, path,
			map[string]any{"body": "I am checking.", "in_reply_to": root.ID}, "alice")
		response, readThrough := run(t, root.ID, request, http.StatusCreated, `
			insert into comments (issue_key, author, body, reply_to, answers)
			values ($1, '{"kind":"user","id":"bob"}', 'It closes at six.', $2, $2)
			returning id::text, created_at`)
		requireReadByItsWriter(t, apitest.DecodeBody[model.Message](t, response), readThrough)
	})
	t.Run("a session's reply after the issue message", func(t *testing.T) {
		path := "/api/v1/issues/" + issue.Key + "/messages"
		root := apitest.OwnDismissMessage(t, handler, path, map[string]any{"body": "Is the canary green?"}, "alice")
		apitest.RequireOwnWriteStatus(t, apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "It is green.", "in_reply_to": root.ID, "actor": apitest.SessionActor(),
		}), http.StatusCreated)
		row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", "?kind=reply&state=inbox"), root.ID)
		if !row.Unread || row.UnreadCount != 1 {
			t.Errorf("Inbox thread %s: unread=%t unread_count=%d, want the session's reply alone unread", root.ID, row.Unread, row.UnreadCount)
		}
		requireReadByItsWriter(t, root, row.ReadThrough)
	})
}

func TestAnOwnDeclineIsDatedByTheDatabaseClock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "OWNK", "A decline that waits", "A spec")
	apitest.AssignIssue(t, handler, issue.Key, "bob")
	f := &testserver.OwnDismissFixture{Handler: handler, Database: database, Issue: issue.Key}
	ask := f.CreateAsk(t, "bob", "v2")
	f.SeedAskWithReaderThread(t, issue.Key, ask.ID)

	ctx := t.Context()
	callHandler, callPID := testserver.OneConnectionHandler(t, deps)
	hold := apitest.BeginGateHold(t, database, "the issue's owner lock")
	if err := store.LockOwner(ctx, hold.Tx, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "declined", "reason": "Not mine to answer."}, "alice")
	declined := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request.WithContext(ctx))
		declined <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, callPID, declined); early {
		t.Fatalf("the decline answered before it waited on the owner lock: status=%d body=%s",
			response.Code, response.Body.String())
	}
	var waiting time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&waiting); err != nil {
		t.Fatalf("read the database's clock while the decline waits: %v", err)
	}
	hold.Release()
	apitest.RequireOwnWriteStatus(t, apitest.AwaitResponse(t, declined), http.StatusOK)

	resolved := testserver.ReadBlockAsk(t, handler, ask.ID)
	if resolved.Resolution == nil || resolved.Resolution.Kind != model.AskResolutionDeclined {
		t.Fatalf("ask %s = state %q resolution %#v, want alice's decline", ask.ID, resolved.State, resolved.Resolution)
	}
	var dismissedAt, readThrough *time.Time
	if err := database.Pool.QueryRow(ctx, `
		select dismissed_at, read_through from user_threads where login = 'alice' and thread_id = $1::uuid
	`, ask.ID).Scan(&dismissedAt, &readThrough); err != nil {
		t.Fatalf("read alice's row of the ask's thread: %v", err)
	}
	if dismissedAt == nil || !dismissedAt.Before(waiting) {
		t.Errorf("alice's dismissal = %v, want a time before %s, the database's clock while the decline waited", dismissedAt, waiting)
	}
	if dismissedAt == nil || readThrough == nil || !readThrough.Equal(*dismissedAt) {
		t.Errorf("alice's read mark = %v, want her dismissal's time %v", readThrough, dismissedAt)
	}
	if dismissedAt == nil || !resolved.Resolution.At.Equal(*dismissedAt) {
		t.Errorf("the decline's time = %s, want the time of alice's dismissal %v", resolved.Resolution.At, dismissedAt)
	}
}
