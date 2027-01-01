//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestTheCommentRelayMarksAPersonsDirectSendOnly holds release 1's comment relay to marking, on the
// send it hands the listener, a person's direct Send or Aside to S as a direct send that names the
// post and its attempt (listenerwire.DirectSend), the mark the listener records the attempt's first
// handling under for a late take to read, and to marking no other post it sends S: a person's BTW,
// a connected-only Send, a post on an issue and a broadcast's copy. Each post is sent once, so a
// post with no mark was sent unmarked. Production change that fails it: a relay that sends a
// person's direct Send with no direct-send mark, or that marks one of the others.
func TestTheCommentRelayMarksAPersonsDirectSendOnly(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	live := true
	sent := []map[string]any{}
	serve := apitest.SessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		serve(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	direct := func(input map[string]any) string {
		t.Helper()
		created := apitest.PostAgentMessage(t, handler, "s1", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("alice's direct post %v: status=%d body=%s", input, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, created).ID
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A relayed issue", "before")
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, handler, map[string]any{
		"body": "Where is the relay?", "delivery": "steer", "session_ids": []string{"s1"},
	}, "alice"))
	posts := []struct {
		what   string
		id     string
		marked bool
	}{
		{"a person's direct Send", direct(map[string]any{"body": "Restart the deploy.", "delivery": "steer"}), true},
		{"a person's direct Aside", direct(map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}), true},
		{"a person's direct BTW", direct(map[string]any{"body": "The build is green.", "delivery": "btw"}), false},
		{"a person's connected-only Send", direct(map[string]any{"body": "/model claude-opus", "delivery": "steer", "connected_only": true}), false},
		{"a person's post on an issue", apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		}, "alice").ID, false},
		{"a broadcast's copy", testserver.AwaitBroadcastDeliveries(t, handler, broadcast.ID).Recipients[0].Message.ID, false},
	}
	ids := make([]string, len(posts))
	for index, post := range posts {
		ids[index] = post.id
	}
	testserver.AwaitIntentsSettled(t, database, ids...)

	mu.Lock()
	sends := slices.Clone(sent)
	mu.Unlock()
	for _, post := range posts {
		var marks []any
		for _, send := range sends {
			payload, _ := send["payload"].(string)
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					CommentID string `json:"comment_id"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(payload), &frame); err != nil {
				t.Fatalf("decode the frame of a send %v: %v", send, err)
			}
			if frame.Delivery.CommentID == post.id || (frame.Delivery.CommentID == "" && frame.Event.Payload.ID == post.id) {
				marks = append(marks, send["direct_send"])
			}
		}
		want := []any{nil}
		if post.marked {
			want = []any{map[string]any{"message_id": post.id, "attempt": float64(1)}}
		}
		if !reflect.DeepEqual(marks, want) {
			t.Errorf("%s (%s) was sent with the direct-send marks %v, want %v", post.what, post.id, marks, want)
		}
	}
}

// TestALateTakeOfAPersonsDirectSendIsTakenOnItsFirstHandling holds each keyed take route of a
// direct post to main's late acceptance, with its case on comment_deliveries: the comment take (PUT
// /api/v2/comments/{id}/deliveries/{attempt}/state) and both message take routes (POST
// /api/v1/messages/{id}/deliveries/{attempt}/accept, PUT
// /api/v2/messages/{id}/deliveries/{attempt}/state). S's take of a person's direct Send requested
// more than a minute ago, which S first handled after a relay pause, is S's turn on the listener's
// record of that first handling, read once for the take's Idempotency-Key and first_handling token,
// and appends one comment.accepted of attempt 1; a record more than a minute old or dated in the
// future, a connected-only post, whose take reads no record, and a record of another envelope are
// each refused 409 ACCEPT_STALE, with nothing accepted. Production change that fails it: a take
// that reads no first-handling record (the late take is refused), or one that takes a record more
// than a minute old.
func TestALateTakeOfAPersonsDirectSendIsTakenOnItsFirstHandling(t *testing.T) {
	t.Parallel()
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	routes := []struct {
		name, method, path string
		state              bool
	}{
		{"the comment take at /api/v2", http.MethodPut, "/api/v2/comments/%s/deliveries/1/state", true},
		{"the message accept at /api/v1", http.MethodPost, "/api/v1/messages/%s/deliveries/1/accept", false},
		{"the message take at /api/v2", http.MethodPut, "/api/v2/messages/%s/deliveries/1/state", true},
	}
	for _, row := range []struct {
		name          string
		code          string
		receiptAge    time.Duration
		connectedOnly bool
		another       bool
		reads         int
	}{
		{name: "a first handling within the minute", reads: 1},
		{name: "a first handling more than a minute old", code: "ACCEPT_STALE", receiptAge: 61 * time.Second, reads: 1},
		{name: "a first handling dated in the future", code: "ACCEPT_STALE", receiptAge: -time.Minute, reads: 1},
		{name: "a connected-only post", code: "ACCEPT_STALE", connectedOnly: true},
		{name: "a first handling of another envelope", code: "ACCEPT_STALE", another: true, reads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			type pin struct {
				key, envelope string
				at            time.Time
				reads         int
			}
			var mu sync.Mutex
			pins := map[string]*pin{}
			seam := testserver.AcceptReceiptSeam{
				AgentPublisher: conversations.NewAgentPublishRecorder(),
				Read: func(_ context.Context, session, post string, attempt int, key, got string) (time.Time, string, error) {
					mu.Lock()
					defer mu.Unlock()
					pinned := pins[post]
					if pinned == nil || session != "s1" || attempt != 1 || key != pinned.key || got != token {
						t.Errorf("the take read the first handling of %s's attempt %d of %s under key %q and token %q, want s1's attempt 1 of a pinned post under its take's key and token",
							session, attempt, post, key, got)
						return time.Time{}, "", nil
					}
					pinned.reads++
					if row.another {
						return pinned.at, "another-publication", nil
					}
					return pinned.at.Add(-row.receiptAge), pinned.envelope, nil
				},
			}
			handler, database, root, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{AgentPublisher: seam})
			posts := []string{root.ID}
			for len(posts) < len(routes) {
				created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("alice's direct Send: status=%d body=%s", created.Code, created.Body.String())
				}
				post := apitest.DecodeBody[model.Message](t, created).ID
				testserver.AwaitIntentsSettled(t, database, post)
				posts = append(posts, post)
			}
			for index, route := range routes {
				post := posts[index]
				pinned := &pin{key: uuid.NewString()}
				if err := database.Pool.QueryRow(t.Context(), `
					update comment_deliveries set created_at = now() - interval '61 seconds', connected_only = $2
					where comment_id = $1 and attempt = 1 returning now(), envelope_id`,
					post, model.ConnectedOnlyColumn(row.connectedOnly)).Scan(&pinned.at, &pinned.envelope); err != nil {
					t.Fatalf("age the Send %s past the minute: %v", post, err)
				}
				mu.Lock()
				pins[post] = pinned
				mu.Unlock()
				body := map[string]any{"actor": map[string]string{"kind": "session", "id": "s1"}, "first_handling": token}
				if route.state {
					body["state"] = "accepted"
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(route.method, fmt.Sprintf(route.path, post), bytes.NewReader(raw))
				request.Header.Set("Authorization", "Bearer agent-token")
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, pinned.key)
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				mu.Lock()
				reads := pinned.reads
				mu.Unlock()
				status := http.StatusOK
				if row.code != "" {
					status = http.StatusConflict
				}
				if answer.Code != status || apitest.ResponseCode(t, answer) != row.code || reads != row.reads {
					t.Errorf("%s: %d %s with %d reads of the first handling, want %d %s with %d",
						route.name, answer.Code, answer.Body.String(), reads, status, row.code, row.reads)
					continue
				}
				if row.code != "" {
					apitest.AssertNothingAccepted(t, database, post, 1, 0)
					continue
				}
				if events := apitest.AcceptedEvents(t, database, post); len(events) != 1 || events[0]["attempt"] != float64(1) ||
					events[0]["accepted_as"] != "user_turn" || events[0]["session_id"] != "s1" {
					t.Errorf("%s appended %v, want one comment.accepted of attempt 1 taken as s1's turn", route.name, events)
				}
			}
		})
	}
}
