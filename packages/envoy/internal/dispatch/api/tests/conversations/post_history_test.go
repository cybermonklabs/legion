//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A post nobody has edited has an empty history, not an error: the read is the record of what
// replaced a body, and nothing has replaced one.
func TestPostHistoryOfAPostNobodyEditedIsEmptyAndNotAnError(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Untouched posts", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "stands as written"}, "alice")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(), "body": "also stands as written",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)

	for name, target := range map[string]string{
		"comment": "/api/v2/comments/" + comment.ID + "/corrections",
		"message": "/api/v2/messages/" + message.ID + "/corrections",
	} {
		t.Run(name, func(t *testing.T) {
			history := testserver.ReadPostHistory(t, handler, target)
			if len(history.Entries) != 0 || history.DeletedAt != nil || history.DeletedBy != nil {
				t.Fatalf("history of an untouched %s = %#v, want no entries and no deleted mark", name, history)
			}
		})
	}
}

func beforeCorrection(entry testserver.PostCorrection) string {
	return fmt.Sprintf("?before=%s,%d", entry.EditedAt.Format(time.RFC3339Nano), entry.ID)
}

// Two edits leave two rows, newest first, each with the body it replaced, the actor that
// replaced it and the time; ?before= reads the page after a row, and anything that is not an
// RFC 3339 time and a row's id is refused.
func TestCommentHistoryListsEachReplacedBodyNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edited twice", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "first body", "actor": apitest.SessionActor(),
	}, "")
	for _, body := range []string{"second body", "third body"} {
		edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]any{
			"body": body, "actor": apitest.SessionActor(),
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("edit to %q: status=%d body=%s", body, edited.Code, edited.Body.String())
		}
	}
	afterEdits := testserver.DatabaseNow(t, database.Pool)

	corrections := "/api/v2/comments/" + comment.ID + "/corrections"
	history := testserver.ReadPostHistory(t, handler, corrections)
	if len(history.Entries) != 2 {
		t.Fatalf("history = %#v, want the two bodies the two edits replaced", history.Entries)
	}
	if history.Entries[0].Body != "second body" || history.Entries[1].Body != "first body" {
		t.Fatalf("history bodies = %q and %q, want \"second body\" then \"first body\": newest first",
			history.Entries[0].Body, history.Entries[1].Body)
	}
	author := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for index, entry := range history.Entries {
		if !entry.EditedBy.SameAs(author) {
			t.Fatalf("entry %d was replaced by %#v, want the editing session %#v", index, entry.EditedBy, author)
		}
		if entry.EditedAt.IsZero() || entry.EditedAt.After(afterEdits) {
			t.Fatalf("entry %d edited_at = %s, want the time of the edit, no later than the database's clock after both edits, %s",
				index, entry.EditedAt, afterEdits)
		}
	}
	if !history.Entries[0].EditedAt.After(history.Entries[1].EditedAt) {
		t.Fatalf("edited_at %s is not after %s: the list is not newest first",
			history.Entries[0].EditedAt, history.Entries[1].EditedAt)
	}

	page := testserver.ReadPostHistory(t, handler, corrections+beforeCorrection(history.Entries[0]))
	if len(page.Entries) != 1 || page.Entries[0].Body != "first body" {
		t.Fatalf("?before= the newest row answered %#v, want the one row under it", page.Entries)
	}
	empty := testserver.ReadPostHistory(t, handler, corrections+beforeCorrection(history.Entries[1]))
	if len(empty.Entries) != 0 {
		t.Fatalf("?before= the oldest row answered %#v, want nothing under it", empty.Entries)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, corrections+"?before=yesterday", nil, "alice")
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("?before=yesterday: status=%d body=%s, want 400", refused.Code, refused.Body.String())
	}
}

func TestAPositionInAPostsCorrectionsIsNoTimeThatJSONCannotHold(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A comment", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the body"}, "alice")
	if edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]any{"body": "the new body"}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: %d %s", edited.Code, edited.Body)
	}
	for _, read := range []struct {
		position string
		refused  bool
	}{
		{"before=9999-12-31T23:59:59-01:00,1", true},
		{"before=0000-01-01T00:00:00%2B01:00,1", true},
		{"after=9999-12-31T23:59:59-01:00,1", true},
		{"after=0000-01-01T00:00:00%2B01:00,1", true},
		{"before=9999-12-31T23:59:59Z,1", false},
		{"before=0000-01-01T00:00:00Z,1", false},
		{"after=0000-01-01T00:00:00Z,1", false},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID+"/corrections?"+read.position, nil, "alice")
		code, said := http.StatusOK, ""
		if read.refused {
			code, said = http.StatusBadRequest, "the years 0 to 9999 in UTC"
		}
		if response.Code != code || !strings.Contains(response.Body.String(), said) || read.refused && !strings.Contains(response.Body.String(), apicode.PositionInvalid.Name()) {
			t.Errorf("%s answered %d %s, want %d that says %q", read.position, response.Code, response.Body, code, said)
		}
	}
}

// One answer holds the newest contracts.PostHistoryPageLimit rows, the page `dispatch read
// --history` takes as full (POST_HISTORY_PAGE_LIMIT, the declaration this constant is generated
// from); the one row past it is the page after, ?before= the oldest row the first page gave.
func TestPostHistoryAnswersAPageOfThePageLimitAndTheRowsBeforeItAfter(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A long history", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the body today"}, "alice")
	kept := contracts.PostHistoryPageLimit + 1
	if _, err := database.Pool.Exec(context.Background(), `
		insert into post_body_history (comment_id, body, edited_by, edited_at)
		select $1::uuid, 'body ' || n, '{"kind":"user","id":"alice"}'::jsonb, now() - make_interval(mins => n)
		from generate_series(1, $2::int) n
	`, comment.ID, kept); err != nil {
		t.Fatalf("keep %d bodies: %v", kept, err)
	}

	corrections := "/api/v2/comments/" + comment.ID + "/corrections"
	page := testserver.ReadPostHistory(t, handler, corrections)
	if len(page.Entries) != contracts.PostHistoryPageLimit {
		t.Fatalf("the first page holds %d rows, want contracts.PostHistoryPageLimit, %d",
			len(page.Entries), contracts.PostHistoryPageLimit)
	}
	oldest := page.Entries[len(page.Entries)-1]
	if newest, want := page.Entries[0].Body, fmt.Sprintf("body %d", contracts.PostHistoryPageLimit); newest != "body 1" || oldest.Body != want {
		t.Fatalf("the first page runs from %q to %q, want \"body 1\" to %q: the newest rows", newest, oldest.Body, want)
	}
	after := testserver.ReadPostHistory(t, handler, corrections+beforeCorrection(oldest))
	if want := fmt.Sprintf("body %d", kept); len(after.Entries) != 1 || after.Entries[0].Body != want {
		t.Fatalf("?before= the first page's oldest row answered %#v, want the one row %q", after.Entries, want)
	}
}

// A history is read by whoever reads the post: any authenticated caller, the author or not. An
// agent that did not write the comment reads what replaced its bodies, as a person does.
func TestCommentHistoryIsReadByASessionThatIsNotItsAuthor(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Another session reads", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the author's first body", "actor": apitest.SessionActor(),
	}, "")
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]any{
		"body": "the author's second body", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("the author edits: status=%d body=%s", edited.Code, edited.Body.String())
	}

	read := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID+"/corrections", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("another session reads the history: status=%d body=%s", read.Code, read.Body.String())
	}
	history := apitest.DecodeBody[testserver.PostCorrections](t, read)
	if len(history.Entries) != 1 || history.Entries[0].Body != "the author's first body" {
		t.Fatalf("history read by another session = %#v, want the one replaced body", history.Entries)
	}
	if other := testserver.ReadPostHistory(t, handler, "/api/v2/comments/"+comment.ID+"/corrections"); len(other.Entries) != 1 {
		t.Fatalf("history read by another person = %#v, want the one replaced body", other.Entries)
	}
}

// A delete gives no part of the body on any read of the post, so the history it kept is served
// as the mark and no text at all.
func TestDeletedPostHistoryGivesTheMarkAndNoBody(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Deleted history", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the first body"}, "alice")
	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID,
		map[string]any{"body": "the second body"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+comment.ID, nil, "alice")
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete: status=%d body=%s", deleted.Code, deleted.Body.String())
	}

	history := testserver.ReadPostHistory(t, handler, "/api/v2/comments/"+comment.ID+"/corrections")
	if history.DeletedAt == nil || history.DeletedBy == nil || history.DeletedBy.ID != "alice" {
		t.Fatalf("deleted history mark = %#v / %#v, want the time and the deleting actor", history.DeletedAt, history.DeletedBy)
	}
	if len(history.Entries) != 2 {
		t.Fatalf("deleted history = %#v, want the edit's row and the delete's row", history.Entries)
	}
	for index, entry := range history.Entries {
		if entry.Body != "" {
			t.Fatalf("deleted history entry %d carries %q, want no body at all", index, entry.Body)
		}
	}
	if body := deleted.Body.String(); strings.Contains(body, "the second body") {
		t.Fatalf("the delete answered %s, want no part of the body", body)
	}
}

const (
	seedPendingCommentAttempt = `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ($1, 'role:reviewer', 1, 'steer', 'pending')
	`
	movePendingCommentAttempt = `update comment_deliveries set session_id = coalesce(session_id, 's1') where comment_id = $1`
	seedPendingMessageAttempt = `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', '', 'pending')
	`
	movePendingMessageAttempt = `update message_deliveries set session_id = coalesce(nullif(session_id, ''), 's1') where message_id = $1`
)

// A delete settles each send of its post still pending from what its read found of it, and an
// attempt's own sender moves a pending row holding no owner lock: a comment's pins the session
// its send resolved to (recordCommentIntentResolution), a message's the session its renewed
// try goes to (renewMessageIntentClaimTx). The settle therefore holds each row it settles to that
// read (queueDeletedPostSettlement). A row that stands as the read found it is settled, an
// unresolved comment attempt's null session and resolve error included. One whose session moved
// after the read refuses the settle, as one the read never found does, with nothing settled.
func TestADeletesSettleHoldsEachPendingAttemptToWhatItsReadFound(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Settle what the read found", "before")
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
		}
	}
	kinds := []struct {
		name        string
		open        func(t *testing.T) string
		read        func(t *testing.T, id string) conversations.PendingAttemptsReadForTest
		none        conversations.PendingAttemptsReadForTest
		move, state string
	}{
		{
			name: "comment",
			open: func(t *testing.T) string {
				comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "a comment a send waits on"}, "alice")
				exec(t, seedPendingCommentAttempt, comment.ID)
				return comment.ID
			},
			read: func(t *testing.T, id string) conversations.PendingAttemptsReadForTest {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `
					select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 and state = 'pending'
				`, id)
				if err != nil {
					t.Fatalf("read the pending attempts of comment %s: %v", id, err)
				}
				pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
					return conversationkit.ScanCommentDeliveryForTest(row)
				})
				if err != nil {
					t.Fatalf("read the pending attempts of comment %s: %v", id, err)
				}
				return api.CommentPostAttemptsReadForTest(pending)
			},
			none:  api.CommentPostAttemptsReadForTest(nil),
			move:  movePendingCommentAttempt,
			state: `select state from comment_deliveries where comment_id = $1`,
		},
		{
			name: "message",
			open: func(t *testing.T) string {
				message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "a message a send waits on")
				exec(t, seedPendingMessageAttempt, message.ID)
				return message.ID
			},
			read: func(t *testing.T, id string) conversations.PendingAttemptsReadForTest {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `
					select `+conversationkit.MessageDeliveryColumnsForTest+` from message_deliveries where message_id = $1 and state = 'pending'
				`, id)
				if err != nil {
					t.Fatalf("read the pending attempts of message %s: %v", id, err)
				}
				pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.MessageDelivery, error) {
					return conversationkit.ScanMessageDeliveryForTest(row)
				})
				if err != nil {
					t.Fatalf("read the pending attempts of message %s: %v", id, err)
				}
				return api.MessagePostAttemptsReadForTest(pending)
			},
			none:  api.MessagePostAttemptsReadForTest(nil),
			move:  movePendingMessageAttempt,
			state: `select state from message_deliveries where message_id = $1`,
		},
	}
	for _, kind := range kinds {
		for _, shape := range []struct {
			name          string
			moved, unread bool
		}{
			{name: "a row that stands as read is settled"},
			{name: "a row its sender moved after the read refuses the settle", moved: true},
			{name: "a row the read did not find refuses the settle", unread: true},
		} {
			t.Run(kind.name+": "+shape.name, func(t *testing.T) {
				id := kind.open(t)
				read := kind.read(t, id)
				if shape.unread {
					read = kind.none
				}
				if shape.moved {
					exec(t, kind.move, id)
				}

				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the delete's transaction: %v", err)
				}
				defer tx.Rollback(ctx)
				settle := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					conversations.QueueDeletedPostSettlementForTest(b, id, read)
					return nil
				})
				want := model.DeliveryStateFailed
				if shape.moved || shape.unread {
					if settle == nil {
						t.Fatalf("the settle took a row its read did not find as it stands")
					}
					if err := tx.Rollback(ctx); err != nil {
						t.Fatalf("roll the refused settle back: %v", err)
					}
					want = model.DeliveryStatePending
				} else {
					if settle != nil {
						t.Fatalf("settle the row its read found as it stands: %v", settle)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the settle: %v", err)
					}
				}
				var state string
				if err := database.Pool.QueryRow(ctx, kind.state, id).Scan(&state); err != nil {
					t.Fatalf("read the attempt after the settle: %v", err)
				}
				if state != want {
					t.Fatalf("the attempt reads %s after the settle, want %s", state, want)
				}
			})
		}
	}
}

// The settle's refusal as the delete route meets it, driven rather than reasoned about: a send of
// the post is pending, and a transaction of this test's own makes the write that send's own sender
// makes on its row, holding no owner lock - it pins the session its send resolved to - and holds
// the row until it commits. The delete reads the attempt as it stood before that write and queues
// its settle behind it; the write commits, and the settle meets a row its read did not find. The
// delete answers 409 DELETE_CONTENDED with Retry-After: 1 and writes nothing - the body stands,
// no deleted_at, no kept body, the attempt still pending - and the same delete sent again reads
// the attempt as it stands then and answers 200.
func TestADeleteWhoseSendMovesWhileItIsWrittenAnswersDeleteContended(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A send that moves under its delete", "before")
	for _, kind := range []struct {
		name                          string
		open                          func(t *testing.T) string
		route, posts, attempts, owner string
		move                          string
	}{
		{
			name: "comment",
			open: func(t *testing.T) string {
				t.Helper()
				comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "a comment whose send moves"}, "alice")
				if _, err := database.Pool.Exec(ctx, seedPendingCommentAttempt, comment.ID); err != nil {
					t.Fatalf("seed the pending attempt of comment %s: %v", comment.ID, err)
				}
				return comment.ID
			},
			route: "/api/v2/comments/", posts: "comments", attempts: "comment_deliveries", owner: "comment_id",
			move: movePendingCommentAttempt,
		},
		{
			name: "message",
			open: func(t *testing.T) string {
				t.Helper()
				message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "a message whose send moves"}, "alice")
				if _, err := database.Pool.Exec(ctx, seedPendingMessageAttempt, message.ID); err != nil {
					t.Fatalf("seed the pending attempt of message %s: %v", message.ID, err)
				}
				return message.ID
			},
			route: "/api/v2/messages/", posts: "messages", attempts: "message_deliveries", owner: "message_id",
			move: movePendingMessageAttempt,
		},
	} {
		t.Run(kind.name, func(t *testing.T) {
			id := kind.open(t)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the sender's transaction: %v", err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, kind.move, id); err != nil {
				t.Fatalf("move the pending attempt as its sender does: %v", err)
			}

			deleted := make(chan *httptest.ResponseRecorder, 1)
			go func() { deleted <- apitest.DispatchRequest(t, handler, http.MethodDelete, kind.route+id, nil, "alice") }()
			apitest.AwaitWaitersBehind(t, holder, 1, "the delete to queue behind the sender's write", "the sender's write", func() {
				select {
				case early := <-deleted:
					t.Fatalf("the delete answered %d %s before it queued behind the sender's write", early.Code, early.Body.String())
				default:
				}
			})
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the sender's write: %v", err)
			}

			refused := testwait.Receive(t, "the delete's answer once the sender's write committed", deleted)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != apicode.DeleteContended.Name() {
				t.Fatalf("a delete whose send moved under it: status=%d body=%s, want 409 DELETE_CONTENDED",
					refused.Code, refused.Body.String())
			}
			if got := refused.Header().Get("Retry-After"); got != "1" {
				t.Fatalf("the refusal's Retry-After = %q, want 1", got)
			}
			var body, state string
			var markedDeleted bool
			var kept int
			if err := database.Pool.QueryRow(ctx, `
				select p.body, p.deleted_at is not null,
				       (select count(*) from post_body_history h where h.`+kind.owner+` = p.id),
				       (select state from `+kind.attempts+` d where d.`+kind.owner+` = p.id)
				from `+kind.posts+` p where p.id = $1
			`, id).Scan(&body, &markedDeleted, &kept, &state); err != nil {
				t.Fatalf("read the post after the refused delete: %v", err)
			}
			if body == "" || markedDeleted || kept != 0 || state != model.DeliveryStatePending {
				t.Fatalf("after the refused delete the post reads body %q, deleted %v, %d kept bodies, its attempt %s; "+
					"want it standing with nothing kept and the attempt pending: the delete wrote nothing", body, markedDeleted, kept, state)
			}

			if again := apitest.DispatchRequest(t, handler, http.MethodDelete, kind.route+id, nil, "alice"); again.Code != http.StatusOK {
				t.Fatalf("the same delete sent again: status=%d body=%s, want 200", again.Code, again.Body.String())
			}
		})
	}
}
