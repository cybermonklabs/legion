//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// readyAskUnfollow drives DELETE /api/v1/asks/{id}/followers/{session_id}, a person taking a
// follower off an ask, which deletes the follower row under the ask owner's lock
// (changeAskFollower).
func readyAskUnfollow(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Ask unfollow")
	created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/asks",
		map[string]any{"question": "Who follows this?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[model.Ask](t, created)
	if followed := dispatchRequest(t, fixture.handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/s3", nil, "alice"); followed.Code != http.StatusNoContent {
		t.Fatalf("follow the ask: status=%d body=%s", followed.Code, followed.Body.String())
	}
	return fixture.routeWrite(t, "the ask's follower row it deletes",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/asks/"+ask.ID+"/followers/s3", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusNoContent {
				t.Fatalf("unfollow the ask: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if followers := fixture.rowCount(t, `select count(*) from ask_followers where ask_id = $1 and session_id = 's3'`, ask.ID); followers != 0 {
				t.Fatalf("the ask still has %d followers named s3", followers)
			}
		})
}

// readyBroadcast drives POST /api/v1/broadcasts to two live sessions, which writes the broadcast,
// its recovery point and each recipient's message, index, event and first attempt in one
// transaction (writeBroadcast) and then delivers to each.
func readyBroadcast(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	listener, _ := newBroadcastListener(t, broadcastSessions)
	base.options.envoyURL = listener.URL
	fixture := base.issue(t, "Broadcast")
	return fixture.routeWrite(t, "the broadcast and its messages",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return postBroadcast(t, handler, map[string]any{
				"body": "Stand down and report status.", "delivery": "steer",
				"session_ids": []string{"planner", "tester"},
			}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("broadcast: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if sent := decodeBody[broadcastResponse](t, answer); len(sent.Recipients) != 2 {
				t.Fatalf("the broadcast reached %d recipients, want planner and tester", len(sent.Recipients))
			}
		})
}

// readyDirectMessage drives POST /api/v1/agents/{session_id}/messages, a person's direct message
// to a live session, which stores the message (createStoredMessage) and delivers it.
func readyDirectMessage(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	listener, _ := newBroadcastListener(t, xidDeliverySessions)
	base.options.envoyURL = listener.URL
	fixture := base.issue(t, "Direct message")
	return fixture.routeWrite(t, "the direct message",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return postAgentMessage(t, handler, "s1", map[string]any{
				"body": "Read the migration section of the spec and tell me what it costs.", "delivery": "aside",
			}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("direct message to s1: status=%d body=%s", answer.Code, answer.Body.String())
			}
		})
}

// readyBlockAskDecline drives POST /api/v1/asks/{id}/decline on the ask settlement opened from
// the spec's `:::ask` block, whose block the decline writes resolved into the spec.
func readyBlockAskDecline(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	base.spec += "\n" + transportAsk
	fixture := base.issue(t, "Decline")
	awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "decision", "Which transport?")
	askID := blockAskID(t, fixture.handler, fixture.issueKey, "decision")
	note := "The team decides this one, not me."
	return fixture.routeWrite(t, "the declined ask",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", declineBody(&note), "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("decline the ask: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if resolution := storedAskResolution(t, fixture.database, askID); resolution.Kind != "declined" {
				t.Fatalf("the ask's resolution = %q, want declined", resolution.Kind)
			}
		})
}

// unreadReplyThread gives alice a Reply thread in her Inbox: her own comment on the issue, which
// gives her the thread's user_threads row, and a session's reply to it, which leaves that row
// unread, so a mark or a dismissal of her Inbox moves it.
func unreadReplyThread(t *testing.T, fixture itemRowFixture) model.Comment {
	t.Helper()
	root := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{
		"body": "Does the migration section still hold?",
	}, "alice")
	sessionComment(t, fixture.handler, "/api/v1/issues/"+fixture.issueKey+"/comments", map[string]any{
		"body": "It does, and the next release carries it.", "reply_to": root.ID,
	})
	return root
}

// readyInboxMarkAll drives POST /api/v1/me/inbox/read, the Inbox's Mark all read, over one
// unread Reply thread (markInboxReadThreads).
func readyInboxMarkAll(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Inbox mark all")
	unreadReplyThread(t, fixture)
	// The mark is read once, here on the test goroutine, off the clock that stamps the replies it
	// is compared with (databaseNow), not off the test process's.
	through := databaseNow(t, fixture.database.Pool).UTC().Format(time.RFC3339Nano)
	return fixture.routeWrite(t, "the thread's read mark",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{
				"read_through": through,
			}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("mark the inbox read: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if marked := decodeBody[inboxReadResponse](t, answer).Marked; marked != 1 {
				t.Fatalf("the mark-all marked %d threads, want the one unread thread", marked)
			}
		})
}

// readyInboxDismiss drives POST /api/v1/me/inbox/dismiss under the list's filters, over one
// unread Reply thread (dismissInboxThreads).
func readyInboxDismiss(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Inbox dismiss")
	unreadReplyThread(t, fixture)
	// The mark is read once, here on the test goroutine, off the clock that stamps the replies it
	// is compared with (databaseNow), not off the test process's.
	through := databaseNow(t, fixture.database.Pool).UTC().Format(time.RFC3339Nano)
	return fixture.routeWrite(t, "the thread's dismissal",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return postInboxDismiss(t, handler, "alice", map[string]any{
				"dismiss_through": through,
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("dismiss the inbox: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if dismissed := dismissedBy(t, answer); dismissed != 1 {
				t.Fatalf("the dismissal changed %d threads, want the one unread thread", dismissed)
			}
		})
}
