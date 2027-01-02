//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestADeliverysAddressTakesAndFailsAsTheOlderAddresses sends the take and the failure of one post at each older address, and of a
// post like it at the address of its delivery. Each caller gets the same verdict at both, and both leave the same attempts and
// events. Only the codes differ: the address of a delivery has one for each thing that is missing, and one for each delivery of
// another session.
func TestADeliverysAddressTakesAndFailsAsTheOlderAddresses(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t)
	report := map[string]any{"attempt": 1, "error": "the tool is missing"}
	for _, row := range []struct {
		name, method, older, state string
		sent                       map[string]any
	}{
		{"v1 accept of a message", http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "accepted", map[string]any{}},
		{"v2 state of a message", http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", "accepted", map[string]any{"state": "accepted"}},
		{"v2 state of a comment", http.MethodPut, "/api/v2/comments/{id}/deliveries/{attempt}/state", "accepted", map[string]any{"state": "accepted"}},
		{"v2 state of a comment, saved", http.MethodPut, "/api/v2/comments/{id}/deliveries/{attempt}/state", "saved", map[string]any{"state": "saved"}},
		{"v1 error at the reply", http.MethodPost, "/api/v1/comments/{id}/reply", "failed", report},
		{"v2 error at the replies", http.MethodPost, "/api/v2/comments/{id}/replies", "failed", report},
		{"v2 error at the direct replies", http.MethodPost, "/api/v2/comments/{id}/direct-replies", "failed", report},
		{"v1 error at a message's reply", http.MethodPost, "/api/v1/messages/{id}/reply", "failed", report},
		{"v2 error at a message's replies", http.MethodPost, "/api/v2/messages/{id}/replies", "failed", report},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := apitest.DirectText("A direct post to S")
			target := func() string {
				post := rig.Post(t, apitest.DirectSession, text)
				rig.WrittenIn(t, post)
				return post
			}
			older := func(by, id, attempt string, number int) *httptest.ResponseRecorder {
				body := withMember(row.sent, "actor", apitest.SessionActorOf(by))
				if _, named := row.sent["attempt"]; named {
					body["attempt"] = number
				}
				return apitest.BearerRequest(t, rig.Handler, row.method, strings.NewReplacer("{id}", id, "{attempt}", attempt).Replace(row.older), body)
			}
			delivery := func(by, id string, number int) *httptest.ResponseRecorder {
				members := maps.Clone(row.sent)
				maps.Copy(members, map[string]any{"state": row.state, "attempt": number})
				return changeAs(t, rig, by, id, row.state, members)
			}
			atOlder, atDelivery := target(), target()
			for _, caller := range []struct {
				name, by, attempt string
				number            int
				unheld            bool
			}{
				{"T, outside the conversation,", apitest.StrangerSession, "1", 1, false},
				{"T, of an attempt that the post has not,", apitest.StrangerSession, "7", 7, false},
				{"W, who wrote in the conversation,", apitest.ConversationWriter, "1", 1, false},
				{"S, of an attempt that the post has not,", apitest.DirectSession, "7", 7, false},
				{"S, of an id that nothing has,", apitest.DirectSession, "1", 1, true},
				{"S", apitest.DirectSession, "1", 1, false},
				{"S, once more,", apitest.DirectSession, "1", 1, false},
			} {
				olderID, deliveryID := atOlder, atDelivery
				if caller.unheld {
					olderID, deliveryID = uuid.NewString(), uuid.NewString()
				}
				was, is := older(caller.by, olderID, caller.attempt, caller.number), delivery(caller.by, deliveryID, caller.number)
				if wasCode := apitest.RefusalCode(was.Body.Bytes()); wasCode == "ACCEPT_ALREADY_ACCEPTED" {
					if answer := requireChanged(t, caller.name, is, atDelivery, directTarget, 1); !answer.AlreadyAccepted {
						t.Errorf("%s the address of the delivery answers %s, want already_accepted", caller.name, is.Body)
					}
				} else if is.Code != was.Code || apitest.RefusalCode(is.Body.Bytes()) != deliveryCode(wasCode) {
					t.Errorf("%s the older address answers %d %s, and the address of the delivery %d %s", caller.name, was.Code, was.Body, is.Code, is.Body)
				}
				if is.Code != http.StatusOK && strings.Contains(is.Body.String(), text) {
					t.Errorf("%s the refusal holds the text of the post: %s", caller.name, is.Body)
				}
				if before, after := writtenOf(t, rig, atOlder), writtenOf(t, rig, atDelivery); before != after {
					t.Errorf("%s the older address left %s\nand the address of the delivery %s", caller.name, before, after)
				}
			}
		})
	}
}

func deliveryCode(older string) string {
	switch older {
	case "ACCEPT_FORBIDDEN", "REPLY_FORBIDDEN":
		return "ACTOR_SESSION_MISMATCH"
	case "COMMENT_NOT_FOUND", "MESSAGE_NOT_FOUND":
		return "DELIVERY_NOT_FOUND"
	}
	return older
}

func writtenOf(t *testing.T, rig *testserver.DirectPostRig, post string) string {
	t.Helper()
	var written string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select concat_ws(' | ',
			(select string_agg(row(attempt, target, delivery, state, session_id, error, error_author->>'id', accepted_as, requested_by->>'id', reply_id is null)::text, ',' order by attempt)
			 from comment_deliveries where comment_id = $1),
			(select string_agg(type || ' ' || times, ',' order by type)
			 from (select type, count(*) as times from events where payload->>'comment_id' = $1::text group by type) counted))`, post).Scan(&written); err != nil {
		t.Fatalf("read what was written of %s: %v", post, err)
	}
	return written
}
