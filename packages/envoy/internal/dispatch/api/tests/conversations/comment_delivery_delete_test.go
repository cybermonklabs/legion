//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func framesOf(listener *apitest.MentionListener, session, body string) (sends int, keys []string, handedOver int) {
	for _, send := range listener.Sent() {
		if !send.Is(session, body) {
			continue
		}
		sends++
		if !slices.Contains(keys, send.Key) {
			keys = append(keys, send.Key)
		}
		if !send.Duplicate {
			handedOver++
		}
	}
	return sends, keys, handedOver
}

const endedByThePostsDelete = "ended by the post's delete"

type mentionRetryBehindADelete struct {
	handler  http.Handler
	served   *api.ServerForTest
	database *store.Store
	issueKey string
	comment  apitest.MentionedCommentRead
	listener *apitest.MentionListener
}

func newMentionRetryBehindADelete(t *testing.T, title string) mentionRetryBehindADelete {
	t.Helper()
	listener, state := apitest.NewMentionListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "The mention a delete withdraws while its Retry is under way.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("the mention's first attempt = %#v, want one attempt sent to s1", settled)
	}
	return mentionRetryBehindADelete{
		handler: handler, served: served, database: database, issueKey: issue.Key, comment: comment, listener: state,
	}
}

func (m mentionRetryBehindADelete) Retry(t *testing.T) <-chan *httptest.ResponseRecorder {
	t.Helper()
	retried := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		retried <- apitest.DispatchRequest(t, m.handler, http.MethodPost, "/api/v2/comments/"+m.comment.ID+"/deliveries",
			map[string]any{"delivery": "steer"}, "alice")
	}()
	return retried
}

func (m mentionRetryBehindADelete) framesSent() int {
	sends, _, _ := framesOf(m.listener, "s1", m.comment.Body)
	return sends
}

func endedByTheDelete(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("the Retry: status=%d body=%s, want 201 with the attempt the delete settled", answer.Code, answer.Body.String())
	}
	if retried := apitest.DecodeBody[apitest.CommentDeliveryRead](t, answer); retried.Attempt != 2 || retried.State != model.DeliveryStateFailed ||
		core.DerefForTest(retried.Error) != endedByThePostsDelete {
		t.Fatalf("the Retry answered attempt %d %s %q, want attempt 2 failed %q",
			retried.Attempt, retried.State, core.DerefForTest(retried.Error), endedByThePostsDelete)
	}
}

// The settle beats the sender. A sender claims its attempt and then resolves the mention with
// nothing held; the comment's delete commits in between and settles that attempt, moving its
// claim. The record of the resolution is scoped to the claim, so it finds the attempt no longer
// the sender's, and the sender sends nothing: the listener takes no frame of the Retry, and the
// attempt reads as the delete left it. A sender that sent on a claim it no longer held put the
// withdrawn text on the wire after the delete had committed.
func TestAMentionSendWhoseClaimADeleteSettledSendsNothing(t *testing.T) {
	t.Parallel()
	mention := newMentionRetryBehindADelete(t, "A delete inside a send's resolution")
	letResolve := mention.listener.HoldLookups("/v1/registry/s1")
	testcleanup.Add(t, letResolve)
	retried := mention.Retry(t)
	testserver.WaitForCommentDeliveries(t, mention.database, mention.comment.ID, "the Retry's claim of attempt 2",
		func(attempts []model.CommentDelivery) bool { return len(attempts) == 2 })
	apitest.DeleteThreadComment(t, mention.handler, mention.comment.ID, "alice")
	letResolve()

	endedByTheDelete(t, <-retried)
	if sends := mention.framesSent(); sends != 1 {
		t.Fatalf("the listener took %d frames of the comment, want its first attempt's alone: the Retry sent on a "+
			"claim the delete had settled", sends)
	}
}

// The send first, then the delete: the Retry's frame reached s1 and only its answer was
// outstanding when the delete settled its attempt. The attempt and its receipt read the delete's
// words, and they stay true of that attempt, frame and all: the words say the delete ended it and
// nothing of whether a frame had gone out, which here it had.
func TestAMentionWhoseFrameLeftBeforeTheDeleteReadsEndedByThePostsDelete(t *testing.T) {
	t.Parallel()
	mention := newMentionRetryBehindADelete(t, "A delete after a send left")
	landed, answer := mention.listener.HoldAnswer("s1")
	testcleanup.Add(t, answer)
	retried := mention.Retry(t)
	testwait.Receive(t, "the Retry's frame at the listener", landed)
	apitest.DeleteThreadComment(t, mention.handler, mention.comment.ID, "alice")
	answer()

	endedByTheDelete(t, <-retried)
	if sends := mention.framesSent(); sends != 2 {
		t.Fatalf("the listener took %d frames of the comment, want two: the Retry's left before the delete", sends)
	}
	if receipts, want := apitest.CommentDeliveryReceipts(t, mention.database, mention.comment.ID, "session:s1", 2),
		"failed/"+endedByThePostsDelete+"//s1"; receipts != want {
		t.Fatalf("attempt 2's receipts = %q, want the one the delete's settle appended, %q", receipts, want)
	}
}

// A delete waits for the relay that holds an attempt of its post for as long as that takes, past the
// role's default statement_timeout, and then answers by what it finds. A new claim changes nothing the
// delete read, so the delete ends the attempt. A session the relay gave the attempt is a change: the
// delete is refused, and the same delete sent again ends the attempt. The relay that goes on behind
// the delete sends the post to nobody.
//
//nolint:paralleltest // the delete runs under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestADeleteWaitsForTheRelaysHoldOfAnAttemptPastTheRolesDefault(t *testing.T) {
	for _, row := range []struct {
		name    string
		write   func(ctx context.Context, tx pgx.Tx, attempt attempts.Key) error
		refused bool
	}{
		{name: "a new claim", write: func(ctx context.Context, tx pgx.Tx, attempt attempts.Key) error {
			claimed, err := attempts.Claim(ctx, tx, attempt)
			if err == nil && !claimed.Waits {
				err = errors.New("the attempt does not wait")
			}
			return err
		}},
		{name: "a session", refused: true, write: func(ctx context.Context, tx pgx.Tx, attempt attempts.Key) error {
			_, _, held, err := attempts.Resolve(ctx, tx, attempt, attempts.Resolution{Delivery: "steer", SessionID: new("s1")})
			if err == nil && !held {
				err = errors.New("the attempt does not wait")
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			const body = "A mention deleted while the relay holds its attempt."
			listener, state := apitest.NewMentionListener(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delete behind a held attempt", "before")
			comment := apitest.PostMentionOfS1(t, handler, issue.Key, body)
			intent := testserver.IntentOfPost(t, database, comment)
			storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
			bounded, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Store: storetest.Reopened(t, database, func(*pgxpool.Config) {}), EnvoyURL: listener.URL,
			})
			remove := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, bounded, http.MethodDelete, "/api/v2/comments/"+comment, nil, "alice")
			}

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the relay's transaction: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := row.write(ctx, holder, attempts.KeyOf(intent)); err != nil {
				t.Fatalf("write %s on the attempt as the relay does: %v", row.name, err)
			}
			deleted := make(chan *httptest.ResponseRecorder, 1)
			go func() { deleted <- remove() }()
			apitest.AwaitWaitersBehind(t, holder, 1, "the delete to queue behind the relay's write", "the relay's write", func() {
				select {
				case early := <-deleted:
					t.Fatalf("the delete answered %d %s before it queued behind the relay's write", early.Code, early.Body.String())
				default:
				}
			})
			storetest.HoldPastTheDefault(t)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the relay's write: %v", err)
			}

			answer := testwait.Receive(t, "the delete's answer once the relay's write committed", deleted)
			if row.refused {
				if answer.Code != http.StatusConflict {
					t.Fatalf("the delete behind %s: status=%d body=%s, want 409", row.name, answer.Code, answer.Body.String())
				}
				if code, _ := testserver.RefusalOf(t, answer); code != apicode.DeleteContended.Name() {
					t.Fatalf("the delete behind %s was refused %s, want %s", row.name, code, apicode.DeleteContended.Name())
				}
				answer = remove()
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("the delete: status=%d body=%s, want 200", answer.Code, answer.Body.String())
			}
			if _, err := api.ServerBackgroundForTest(served).RelayIntent(ctx, intent, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the deleted mention: %v", err)
			}
			if sends, _, _ := framesOf(state, "s1", body); sends != 0 {
				t.Fatalf("the listener took %d frames of the deleted comment, want none", sends)
			}
			var ended string
			if err := database.Pool.QueryRow(ctx, `
				select state || '/' || coalesce(error, '') from comment_deliveries where comment_id = $1`, comment).Scan(&ended); err != nil {
				t.Fatalf("read the attempt: %v", err)
			}
			if want := model.DeliveryStateFailed + "/" + endedByThePostsDelete; ended != want {
				t.Fatalf("the attempt reads %q, want %q", ended, want)
			}
		})
	}
}
