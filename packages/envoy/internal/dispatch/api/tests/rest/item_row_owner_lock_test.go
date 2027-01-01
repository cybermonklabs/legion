//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type itemRowLockCase struct {
	name     string
	file     string
	function string
	ready    func(t *testing.T) apitest.LockedItemWrite
}

func (c itemRowLockCase) Writer() string { return c.file + " " + c.function }

var itemRowLockTable = []itemRowLockCase{
	{
		name:     "the comment create route",
		file:     "internal/dispatch/api/core/conversationkit/comment_create.go",
		function: "WriteComment",
		ready:    readyCommentCreate,
	},
	{
		name:     "the comment edit route",
		file:     "internal/dispatch/api/conversations/comment_actions.go",
		function: "editCommentAs",
		ready:    readyCommentEdit,
	},
	{
		name:     "the comment resolve route",
		file:     "internal/dispatch/api/conversations/comment_actions.go",
		function: "commentActionUnderSchema",
		ready:    readyCommentResolve,
	},
	{
		name:     "the comment reopen route",
		file:     "internal/dispatch/api/conversations/comment_actions.go",
		function: "reopenCommentAs",
		ready:    readyCommentReopen,
	},
	{
		name:     "the comment delete route",
		file:     "internal/dispatch/api/conversations/post_history.go",
		function: "clearDeletedPostBody",
		ready:    readyCommentDelete,
	},
	{
		name:     "the mention reply route",
		file:     "internal/dispatch/api/conversations/comment_delivery.go",
		function: "answerCommentDelivery",
		ready:    readyCommentReply,
	},
	{
		name:     "the ask create route",
		file:     "internal/dispatch/asks/open.go",
		function: "Open",
		ready:    readyAskCreate,
	},
	{
		name:     "the ask edit route",
		file:     "internal/dispatch/asks/reword.go",
		function: "Reword",
		ready:    readyAskEdit,
	},
	{
		name:     "the ask answer route",
		file:     "internal/dispatch/asks/settle.go",
		function: "Queue",
		ready:    readyAskAnswer,
	},
	{
		name:     "the ask hand-on route",
		file:     "internal/dispatch/asks/handto.go",
		function: "HandTo",
		ready:    readyAskHandOn,
	},
	{
		name:     "the approval request route",
		file:     "internal/dispatch/asks/open.go",
		function: "Open",
		ready:    readyApprovalRequest,
	},
	{
		name:     "the approval hand-back",
		file:     "internal/dispatch/asks/approval.go",
		function: "HandBack",
		ready:    readyApprovalHandBack,
	},
	{
		name:     "the task workflow notice",
		file:     "internal/dispatch/api/core/legionkit/task_dependent_notices.go",
		function: "AppendTaskNoticeMessages",
		ready:    readyTaskWorkflowNotice,
	},
	{
		name:     "the anchor-block backfill",
		file:     "internal/dispatch/docs/anchor_blocks.go",
		function: "backfillAnchorBlock",
		ready:    readyAnchorBlockBackfill,
	},
	{
		name:     "the direct-post reply route",
		file:     "internal/dispatch/api/core/conversationkit/comment_create.go",
		function: "WriteComment",
		ready:    readyDirectPostReply,
	},
	{
		name:     "the direct-post answer route",
		file:     "internal/dispatch/api/conversations/comment_delivery.go",
		function: "answerCommentDelivery",
		ready:    readyDirectPostAnswer,
	},
	{
		name:     "the direct-post take route",
		file:     "internal/dispatch/api/conversations/direct_post_take.go",
		function: "takeCommentDeliveryLocked",
		ready:    readyDirectPostTake,
	},
	{
		name:     "the forms drain of a direct post",
		file:     "internal/dispatch/refs/rebuild.go",
		function: "ReindexOwed",
		ready:    readyDirectPostFormsDrain,
	},
	{
		name:     "the item-blocks drain of a direct post",
		file:     "internal/dispatch/refs/item_blocks.go",
		function: "IndexOwedItemBlocks",
		ready:    readyDirectPostItemBlocksDrain,
	},
	{
		name:     "the anchor artifact spelling fill",
		file:     "internal/dispatch/docs/anchor_blocks.go",
		function: "respellAnchorArtifact",
		ready:    readyAnchorArtifactSpellingFill,
	},
}

// TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites holds the owner lock of the
// row each writer of itemRowLockTable writes, in a transaction of its own, and holds the writer
// to two things: it waits for that lock, and when it waits it has written nothing. The advisory
// lock excludes exactly the writers that take it (store.LockOwner), so a writer of an item row
// that takes no owner lock is the one thing main's `for no key update` of the item row covered
// and this lock does not.
//
// The second half is what tells a writer that locks from one that merely meets the lock on its
// way out. Every route of this module writes its owner's event, and appending an event takes
// that owner's lock (events.Broker.Append), so a route whose own read went to the pool still
// stops at the lock - after its insert or update has run, with a transaction id already open.
// A writer takes its owner's lock in its read phase, before its first write
// (storetest.OwnerLockWaiters), so a waiter holding a transaction id wrote the row it writes
// before it locked it, which is the writer the advisory lock does not exclude.
//
// A row with a meanwhile gets a third question. The holder, which is the other writer of this
// owner, makes that write while the writer under test is queued, and commits it before it lets
// the lock go; what the writer does next says whether it read the row under the lock or before
// it. Waiting proves the lock is taken; only this proves the lock is worth taking.
//
// A direct post has no owner (store.OwnerOf): every writer of its rows takes the post's row
// instead (refs.LockCommentOwners, api's lockDirectPost), and the table's rows of a direct post
// hold that row where the others hold an owner lock. A backend waiting for a row lock holds no
// transaction id of its own until the lock is granted, so the second question reads the same.
//
// It holds the writers itemRowLockTable lists. Nothing finds a writer the table leaves out.
func TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites(t *testing.T) {
	t.Parallel()
	for _, writer := range itemRowLockTable {
		t.Run(writer.name, func(t *testing.T) { apitest.HoldWriterBehindOwnerLock(t, writer.Writer(), writer.ready(t)) })
	}
}

func TestACommentResolveQueuedBehindACloseIsRefused(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{DocumentClock: clocktest.Held()}, "Closed meanwhile", "A spec.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "Resolve this."}, "alice")
	write := fixture.RouteWrite(t, "the comment row it resolves",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			apitest.AssertRefusedOnClosedIssue(t, "a resolve that waited out the close", answer)
			if fixture.CommentResolved(t, comment.ID) {
				t.Error("the refused resolve changed the comment")
			}
		})
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		if tag, err := holder.Exec(context.Background(),
			`update issues set status = 'done', closed_at = now() where key = $1`, fixture.IssueKey); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("close the issue while resolve waits: %d rows, %v", tag.RowsAffected(), err)
		}
	}
	apitest.HoldWriterBehindOwnerLock(t, "the comment resolve route", write)
	var closed bool
	if err := fixture.Database.Pool.QueryRow(t.Context(),
		`select status = 'done' and closed_at is not null from issues where key = $1`, fixture.IssueKey).Scan(&closed); err != nil || !closed {
		t.Fatalf("the close did not commit: closed=%t, %v", closed, err)
	}
}

func TestCurrentResolveAndLabelWritesTakeNoReadPhaseIssueRowLock(t *testing.T) {
	t.Parallel()
	for _, resolve := range []bool{true, false} {
		name := "label addition"
		if resolve {
			name = "comment resolve"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{DocumentClock: clocktest.Held()}, "No read-phase row lock", "A spec.\n")
			comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "Resolve this."}, "alice")
			write := fixture.RouteWrite(t, name,
				func(handler http.Handler) *httptest.ResponseRecorder {
					if resolve {
						return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
					}
					return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.IssueKey,
						map[string]any{"labels_add": []string{"kept"}}, "alice")
				},
				func(t *testing.T, answer *httptest.ResponseRecorder) {
					if answer.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s, want 200", name, answer.Code, answer.Body.String())
					}
					if resolve {
						if !fixture.CommentResolved(t, comment.ID) {
							t.Fatal("the successful resolve left the comment unresolved")
						}
					} else {
						var kept bool
						if err := fixture.Database.Pool.QueryRow(t.Context(),
							`select 'kept' = any(labels) from issues where key = $1`, fixture.IssueKey).Scan(&kept); err != nil || !kept {
							t.Fatalf("the successful PATCH did not keep its label: %t, %v", kept, err)
						}
					}
				})
			holder, err := fixture.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(t.Context(),
				`select 1 from issues where key = $1 for no key update`, fixture.IssueKey); err != nil {
				t.Fatal(err)
			}
			answered := make(chan string, 1)
			finished := false
			defer func() {
				_ = holder.Rollback(context.Background())
				if !finished {
					testwait.Receive(t, name+" to finish after the owner row is released", answered)
				}
			}()
			go func() { answered <- write.Call() }()
			var early string
			early, finished = storetest.WaitForQueuedBehind(t, holder, write.Pid, answered)
			if !finished {
				if _, err := holder.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
					t.Fatal(err)
				}
				var statement, state, waitType, waitEvent, xid string
				var direct, rowWait, commentWritten bool
				if err := holder.QueryRow(t.Context(), `
					select a.query, a.state, coalesce(a.wait_event_type, ''),
						coalesce(a.wait_event, ''), coalesce(a.backend_xid::text, ''),
						pg_backend_pid() = any(pg_blocking_pids(a.pid)),
						exists (
							select 1 from pg_locks waiting join pg_locks holding
								on holding.locktype = waiting.locktype
								and holding.transactionid = waiting.transactionid
							where waiting.pid = a.pid and not waiting.granted
								and waiting.locktype = 'transactionid' and waiting.mode = 'ShareLock'
								and holding.pid = pg_backend_pid() and holding.granted
								and holding.mode = 'ExclusiveLock'
						),
						exists (
							select 1 from comments
							where id = $2::uuid and xmax::text = a.backend_xid::text
						)
					from pg_stat_activity a where a.pid = $1
				`, write.Pid(), comment.ID).Scan(&statement, &state, &waitType, &waitEvent, &xid,
					&direct, &rowWait, &commentWritten); err != nil {
					t.Fatalf("read %s's active wait before releasing its blocker: %v", name, err)
				}
				rig := testserver.StoreWriterRig{Database: fixture.Database}
				held := rig.LocksHeld(t, t.Context(), write.Pid())
				waits, err := storetest.LockWaitsOf(t.Context(), holder, write.Pid())
				if err != nil {
					t.Fatal(err)
				}
				statement = apitest.NormalizedStatement(statement)
				t.Logf("%s: statement=%q state=%s wait=%s/%s xid=%q direct_blocker=%t holder_xid_wait=%t comment_written=%t held=%v waiting=%s",
					name, statement, state, waitType, waitEvent, xid, direct, rowWait, commentWritten, held, waits)
				atWrite := strings.HasPrefix(statement, apitest.NormalizedStatement(apitest.PatchRowStatement)) &&
					slices.Contains(held, apitest.TableLock{Table: "issues", Mode: apitest.RowExclusiveMode})
				if resolve {
					atWrite = statement == apitest.NormalizedStatement(
						`select project_key, pg_current_xact_id() from issues where key = $1 for no key update`) &&
						slices.Contains(held, apitest.TableLock{Table: "issues", Mode: apitest.RowShareMode}) &&
						slices.Contains(held, apitest.TableLock{Table: "comments", Mode: apitest.RowExclusiveMode}) && commentWritten
				}
				if state != "active" || !direct || !rowWait || !atWrite {
					t.Errorf("%s queued on the owner row outside its recognized write phase: statement=%q held=%v waiting=%s",
						name, statement, held, waits)
				}
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !finished {
				testwait.Receive(t, name+" to finish after the owner row is released", answered)
				finished = true
			} else {
				t.Errorf("%s finished before queuing on the held owner row: %s", name, early)
			}
			write.Wrote(t)
		})
	}
}

func readyCommentCreate(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Comment create", "A spec.\n")
	const body = "The comment the held lock delays."
	return fixture.RouteWrite(t, "the comment it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost,
				"/api/v1/issues/"+fixture.IssueKey+"/comments", map[string]any{"body": body}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.CommentBody(t, apitest.DecodeBody[apitest.MentionedCommentRead](t, answer).ID); stored != body {
				t.Fatalf("the comment's stored body = %q, want %q", stored, body)
			}
		})
}

func readyCommentEdit(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Comment edit", "A spec.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "The first wording."}, "alice")
	const edited = "The wording the held lock delays."
	return fixture.RouteWrite(t, "the comment row it rewrites",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch,
				"/api/v1/comments/"+comment.ID, map[string]any{"body": edited}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("edit the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.CommentBody(t, comment.ID); stored != edited {
				t.Fatalf("the comment's stored body = %q, want %q", stored, edited)
			}
		})
}

func readyCommentResolve(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Comment resolve", "A spec.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "Resolve this."}, "alice")
	return fixture.RouteWrite(t, "the comment row it resolves",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost,
				"/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("resolve the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if !fixture.CommentResolved(t, comment.ID) {
				t.Fatal("the comment is not resolved: the route answered without writing the row it meant to write")
			}
		})
}

func readyCommentReopen(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Comment reopen", "A spec.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "Reopen this."}, "alice")
	if resolved := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost,
		"/api/v1/comments/"+comment.ID+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the comment the reopen clears: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	return fixture.RouteWrite(t, "the comment row it reopens",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost,
				"/api/v1/comments/"+comment.ID+"/reopen", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("reopen the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if fixture.CommentResolved(t, comment.ID) {
				t.Fatal("the comment is still resolved: the route answered without writing the row it meant to write")
			}
		})
}

func readyCommentDelete(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Comment delete", "A spec.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{"body": "Withdraw this."}, "alice")
	return fixture.RouteWrite(t, "the comment row it clears",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("delete the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.CommentBody(t, comment.ID); stored != "" {
				t.Fatalf("the deleted comment's stored body = %q, want it cleared", stored)
			}
		})
}

func readyCommentReply(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	listener := apitest.ItemRowSessionListener(t, "steer")
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL}, "Mention reply", "A spec.\n")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body":     "The session this mention names must answer.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.RelaySeededIntents(t, fixture.Served, fixture.Database, comment.ID)
	testserver.SettledCommentDeliveries(t, fixture.Database, comment.ID)
	return fixture.RouteWrite(t, "the reply comment it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
				"actor":   map[string]any{"kind": "session", "id": "s1"},
				"target":  "session:s1",
				"attempt": 1,
				"body":    "The reply the held lock delays.",
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("reply to the mention once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var replies int
			if err := fixture.Database.Pool.QueryRow(context.Background(),
				`select count(*) from comments where reply_to = $1`, comment.ID).Scan(&replies); err != nil {
				t.Fatalf("count the mention's replies: %v", err)
			}
			if replies != 1 {
				t.Fatalf("the mentioned comment has %d replies, want the one the route answered with", replies)
			}
		})
}

func readyAskCreate(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Ask create", "A spec.\n")
	const question = "Which transport, with the lock held?"
	return fixture.RouteWrite(t, "the ask it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.IssueKey+"/asks",
				map[string]any{
					"question": question,
					"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
					"actor":    apitest.SessionActor(),
				})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.AskQuestion(t, apitest.DecodeBody[model.Ask](t, answer).ID); stored != question {
				t.Fatalf("the ask's stored question = %q, want %q", stored, question)
			}
		})
}

func readyAskEdit(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Ask edit", "A spec.\n")
	askID := apitest.CreateIssueAsk(t, fixture.Handler, fixture.IssueKey, "Which transport?")
	const reworded = "Which transport, reworded while the lock was held?"
	return fixture.RouteWrite(t, "the ask row it rewords",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
				"question": reworded,
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
				"actor":    apitest.SessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("edit the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.AskQuestion(t, askID); stored != reworded {
				t.Fatalf("the ask's stored question = %q, want %q", stored, reworded)
			}
		})
}

func readyAskAnswer(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Ask answer", "A spec.\n")
	askID := apitest.CreateIssueAsk(t, fixture.Handler, fixture.IssueKey, "Which transport?")
	return fixture.RouteWrite(t, "the ask row it answers",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
				map[string]any{"selected": []string{"Yes"}}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("answer the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if state := fixture.AskState(t, askID); state != "answered" {
				t.Fatalf("the ask's stored state = %q, want answered", state)
			}
		})
}

func readyAskHandOn(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Ask hand-on", "A spec.\n")
	askID := apitest.CreateIssueAsk(t, fixture.Handler, fixture.IssueKey, "Which transport?")
	return fixture.RouteWrite(t, "the asked_of columns of the ask row it hands on",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of",
				map[string]any{"asked_of": "bob"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("hand the ask on once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			askedOf, by, at := apitest.AskedOfColumns(t, fixture.Database, askID)
			if askedOf == nil || *askedOf != "bob" || by == nil || *by != "alice" || at == nil {
				t.Fatalf("the ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want it waiting on bob",
					askedOf, by, at)
			}
		})
}

func readyApprovalRequest(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Approval request", "A spec.\n")
	return fixture.RouteWrite(t, "the approval ask it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.ArtifactID+"/approval-requests",
				map[string]any{"summary": "Caps retries at three attempts.", "actor": apitest.SessionActor()})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("request approval once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if askID := decodeApprovalAskID(t, answer); !fixture.AskIsApproval(t, askID) {
				t.Fatalf("the ask %s the route answered with carries no approval, so the row it meant "+
					"to write is not the row it wrote", askID)
			}
		})
}

func readyApprovalHandBack(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Approval hand-back", "A spec.\n")
	opened := apitest.SessionRequest(t, fixture.Handler, http.MethodPost,
		"/api/v1/artifacts/"+fixture.ArtifactID+"/approval-requests",
		map[string]any{"summary": "Names the existing proposal.", "actor": apitest.SessionActor()})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the approval request this row hands back: status=%d body=%s",
			opened.Code, opened.Body.String())
	}
	askID := decodeApprovalAskID(t, opened)
	if human := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost,
		"/api/v1/issues/"+fixture.IssueKey+"/comments",
		map[string]any{"ask_id": askID, "body": "Please clarify the rollout."}, "alice"); human.Code != http.StatusCreated {
		t.Fatalf("the human reply that leaves the request waiting on its agent: status=%d body=%s",
			human.Code, human.Body.String())
	}
	return fixture.RouteWrite(t, "the approval ask row it hands back",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.ArtifactID+"/approval-requests",
				map[string]any{"summary": "Clarifies the rollout.", "actor": apitest.SessionActor()})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("hand the approval request back once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var handedBack bool
			if err := fixture.Database.Pool.QueryRow(context.Background(),
				`select handed_back_reply_id is not null from asks where id = $1`, askID).Scan(&handedBack); err != nil {
				t.Fatalf("read the approval ask's hand-back: %v", err)
			}
			if !handedBack {
				t.Fatal("the approval ask records no hand-back: the route answered without writing the row it meant to write")
			}
		})
}

func readyTaskWorkflowNotice(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Task workflow notice", "A spec.\n")
	database, pid := testserver.OneConnectionStore(t, fixture.Deps)
	const body = "The task notice the held lock delays."
	var appended []model.Event
	var err error
	return apitest.LockedItemWrite{
		Database: fixture.Database,
		Owner:    store.IssueOwner(fixture.IssueKey),
		Pid:      pid,
		Writes:   "the issue's task notice",
		Call: func() string {
			appended, err = testserver.WriteTaskNoticeBatch(t.Context(), database, fixture.Deps.Events, &fixture.IssueKey,
				graphstore.LatestEvent, []legionkit.TaskNoticeMessageForTest{*legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{Session: "s1", Body: body})})
			return fmt.Sprint(err)
		},
		Wrote: func(t *testing.T) {
			if err != nil || len(appended) != 1 {
				t.Fatalf("write the notice once the owner lock was released: %d events, %v", len(appended), err)
			}
			payload := appended[0].Payload.(model.CommentEventPayload)
			if got := fixture.CommentBody(t, payload.ID); got != body {
				t.Fatalf("the task notice stored %q, want %q", got, body)
			}
		},
	}
}

const (
	backfillAnchorQuote    = "Target passage"
	backfillOtherMarkQuote = "Introduction"
)

func readyAnchorBlockBackfill(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	ctx := context.Background()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{Settle: apitest.PastTheRun}, "Anchor block backfill", "Introduction.\n\nTarget passage.\n")
	comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body":   "Please clarify this.",
		"anchor": map[string]any{"artifact": "spec", "quote": backfillAnchorQuote},
	}, "alice")
	pinned := fixture.AnchorBlockID(t, comment.ID)
	if pinned == "" {
		t.Fatal("the anchored comment pinned no block, so the backfill would have nothing to write")
	}
	other := apitest.CreateThreadComment(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body":   "And this passage.",
		"anchor": map[string]any{"artifact": "spec", "quote": backfillOtherMarkQuote},
	}, "alice")
	var otherMarkID string
	if err := fixture.Database.Pool.QueryRow(ctx,
		`select anchor->>'mark_id' from comments where id = $1`, other.ID).Scan(&otherMarkID); err != nil {
		t.Fatalf("read the mark id of the comment on the first passage: %v", err)
	}
	if _, err := fixture.Database.Pool.Exec(ctx,
		`update comments set anchor = anchor - 'block_id' where id = $1`, comment.ID); err != nil {
		t.Fatalf("unpin the comment's anchor block: %v", err)
	}

	service, pid := oneConnectionDocs(t, fixture.Deps)
	var report docs.AnchorBlockBackfill
	var backfillErr error
	return apitest.LockedItemWrite{
		Database: fixture.Database,
		Owner:    store.IssueOwner(fixture.IssueKey),
		Pid:      pid,
		Writes:   "the comment anchor it pins",
		Call: func() string {
			report, backfillErr = service.BackfillAnchorBlocks(ctx)
			return fmt.Sprintf("%+v with error %v", report, backfillErr)
		},
		Meanwhile: func(t *testing.T, holder pgx.Tx) {
			if _, err := holder.Exec(ctx, `
				update comments set anchor = jsonb_set(anchor, '{mark_id}', to_jsonb($2::text), true)
				where id = $1
			`, comment.ID, otherMarkID); err != nil {
				t.Fatalf("switch the anchor to the other live mark while the backfill waits: %v", err)
			}
		},
		Wrote: func(t *testing.T) {
			if backfillErr != nil {
				t.Fatalf("backfill the anchor blocks once the lock was released: %v", backfillErr)
			}
			if report.Comments != 1 {
				t.Fatalf("the backfill pinned %+v, want the one comment this fixture unpinned", report)
			}
			switched := fixture.AnchorBlockID(t, other.ID)
			if switched == "" {
				t.Fatal("the comment on the first passage pinned no block, so the row cannot say which mark the backfill read")
			}
			if switched == pinned {
				t.Fatalf("both marks of this row's document lie in block %s, so the row cannot "+
					"tell the anchor the backfill read under the lock from the one it read before it",
					switched)
			}
			if blockID := fixture.AnchorBlockID(t, comment.ID); blockID != switched {
				t.Fatalf("the comment's block_id = %q, want %q, the block of the mark the anchor named "+
					"when the backfill was let through: %q is the block of the mark it named before "+
					"this test's holder switched it, so the backfill read the anchor before it took the "+
					"row's owner lock and pinned the block of a mark the row no longer names. Take "+
					"the owner's lock (refs.LockItemOwner) first and re-read the anchor under it "+
					"(backfillAnchorBlock).", blockID, switched, pinned)
			}
		},
	}
}

func readyAnchorArtifactSpellingFill(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	ctx := context.Background()
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{Settle: apitest.PastTheRun}, "Anchor artifact spelling fill", "Introduction.\n\nTarget passage.\n")
	created := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/issues/"+fixture.IssueKey+"/asks", map[string]any{
		"question": "Is this passage right?",
		"anchor":   map[string]any{"artifact": "spec", "quote": backfillAnchorQuote},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	other := apitest.UploadVersionsTo(t, fixture.Handler, fixture.IssueKey, "other.md", "Another passage.\n")
	if _, err := fixture.Database.Pool.Exec(ctx,
		`update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`,
		askID, "{"+fixture.ArtifactID+"}"); err != nil {
		t.Fatalf("store the ask's document in a legacy spelling: %v", err)
	}

	service, pid := oneConnectionDocs(t, fixture.Deps)
	var rewritten int64
	var fillErr error
	return apitest.LockedItemWrite{
		Database: fixture.Database,
		Owner:    store.IssueOwner(fixture.IssueKey),
		Pid:      pid,
		Writes:   "the ask anchor it respells",
		Call: func() string {
			rewritten, fillErr = service.FillAnchorArtifactSpellings(ctx)
			return fmt.Sprintf("%d row(s) with error %v", rewritten, fillErr)
		},
		Meanwhile: func(t *testing.T, holder pgx.Tx) {
			if _, err := holder.Exec(ctx,
				`update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`,
				askID, "{"+other+"}"); err != nil {
				t.Fatalf("re-anchor the ask to the other document while the fill waits: %v", err)
			}
		},
		Wrote: func(t *testing.T) {
			if fillErr != nil {
				t.Fatalf("run the anchor artifact spelling fill once the lock was released: %v", fillErr)
			}
			if rewritten != 1 {
				t.Fatalf("the fill rewrote %d row(s), want the one ask this fixture spelled in a legacy form", rewritten)
			}
			if held := fixture.AskAnchorArtifactID(t, askID); held != other {
				t.Fatalf("the ask's anchor names %q, want %q, the canonical id of the document the "+
					"holder re-anchored it to: %q is the spec's, the document the anchor named before "+
					"the holder moved it, so the fill read the anchor before it took the row's owner "+
					"lock and moved the ask back. Take the owner's lock (refs.LockItemOwner) first and "+
					"re-read the anchor under it (respellAnchorArtifact).", held, other, fixture.ArtifactID)
			}
		},
	}
}

func readyDirectPost(t *testing.T) (*testserver.DirectPostRig, string) {
	t.Helper()
	rig := testserver.NewDirectPostRig(t)
	return rig, rig.Post(t, apitest.DirectSession, apitest.DirectText("The direct post the held row delays."))
}

func directPostRouteWrite(
	t *testing.T,
	rig *testserver.DirectPostRig,
	post, writes string,
	send func(handler http.Handler) *httptest.ResponseRecorder,
	wrote func(t *testing.T, answer *httptest.ResponseRecorder),
) apitest.LockedItemWrite {
	t.Helper()
	handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	var answer *httptest.ResponseRecorder
	return apitest.LockedItemWrite{
		Database: rig.Database,
		Post:     post,
		Pid:      pid,
		Writes:   writes,
		Call: func() string {
			answer = send(handler)
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		Wrote: func(t *testing.T) { wrote(t, answer) },
	}
}

func readyDirectPostReply(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	reply := apitest.DirectText("Alice's next post the held row delays.")
	return directPostRouteWrite(t, rig, post, "the reply it adds to the post's conversation",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
				map[string]any{"body": reply, "delivery": "steer", "reply_to": post}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("reply in the direct conversation once the post's row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDirectPostAnswer(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	return directPostRouteWrite(t, rig, post, "the answer it records on the post's attempt",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
				apitest.SessionAnswer(apitest.DirectSession, apitest.DirectText("The session's answer the held row delays.")))
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("answer the direct post once its row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDirectPostTake(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	return directPostRouteWrite(t, rig, post, "the take it records on the post's attempt",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": apitest.SessionActorOf(apitest.DirectSession)})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("take the direct post once its row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

func directPostDrain(t *testing.T, rig *testserver.DirectPostRig, post, writes string, drain func(ctx context.Context, pool *store.Pool) (bool, error)) apitest.LockedItemWrite {
	t.Helper()
	callStore, pid := testserver.OneConnectionStore(t, (*api.ServerDepsForTest(rig.Served)))
	var wrote bool
	var drainErr error
	return apitest.LockedItemWrite{
		Database: rig.Database,
		Post:     post,
		Pid:      pid,
		Writes:   writes,
		Call: func() string {
			wrote, drainErr = drain(context.Background(), callStore.Pool)
			return fmt.Sprintf("wrote %v, error %v", wrote, drainErr)
		},
		Wrote: func(t *testing.T) {
			if drainErr != nil || !wrote {
				t.Fatalf("the drain of the direct post once its row was released wrote %v, error %v; want it written", wrote, drainErr)
			}
		},
	}
}

func readyDirectPostFormsDrain(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	var enqueuedAt time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
		on conflict (kind, id) do update set enqueued_at = refs_forms_owed.enqueued_at
		returning enqueued_at
	`, post).Scan(&enqueuedAt); err != nil {
		t.Fatalf("owe the direct post a forms pass: %v", err)
	}
	owed := refs.Owed{Queue: refs.RefsFormsOwed, Kind: "comment", ID: post, EnqueuedAt: enqueuedAt}
	return directPostDrain(t, rig, post, "the post's index, whose forms row it settles",
		func(ctx context.Context, pool *store.Pool) (bool, error) {
			return refs.ReindexOwed(ctx, pool.Begin, owed, api.ServerDepsForTest(rig.Served).Origins)
		})
}

func readyDirectPostItemBlocksDrain(t *testing.T) apitest.LockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	if owed, err := rig.Database.Pool.Exec(context.Background(),
		`update comment_block_state set owed_at = now() where comment_id = $1::uuid`, post); err != nil || owed.RowsAffected() != 1 {
		t.Fatalf("owe the direct post a block index: %d rows, %v", owed.RowsAffected(), err)
	}
	return directPostDrain(t, rig, post, "the post's blocks and block state",
		func(ctx context.Context, pool *store.Pool) (bool, error) {
			return refs.IndexOwedItemBlocks(ctx, pool.Begin, refs.OwedItemBlock{Kind: refs.ItemComment, ID: post}, api.ServerDepsForTest(rig.Served).Origins)
		})
}

func decodeApprovalAskID(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, answer).Ask.ID
}

func oneConnectionDocs(t *testing.T, deps core.Deps) (*docs.Service, storetest.CurrentPID) {
	t.Helper()
	callStore, pid := testserver.OneConnectionStore(t, deps)
	service := docs.New(docs.Deps{
		Store:    callStore,
		Events:   deps.Events,
		Identity: deps.Identity,
		Origins:  deps.Origins,
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown the command's document service: %v", err)
		}
	})
	return service, pid
}
