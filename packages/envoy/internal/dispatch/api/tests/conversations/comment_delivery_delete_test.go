//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func (m mentionRetryBehindADelete) retry(t *testing.T) <-chan *httptest.ResponseRecorder {
	t.Helper()
	retried := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		retried <- apitest.DispatchRequest(t, m.handler, http.MethodPost, "/api/v1/comments/"+m.comment.ID+"/deliveries",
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
	retried := mention.retry(t)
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
	retried := mention.retry(t)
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
