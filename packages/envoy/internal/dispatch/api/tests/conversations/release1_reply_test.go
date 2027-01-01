//go:build testhooks

package conversations_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides: while this build serves one database
// beside a later release that keeps direct messages as comments, the session that release
// addresses an attempt to may accept it and answer it before any sender names a session on it,
// as that release would let it, and another session may not.
//
// The later release's rows are written by SQL, comments_one_owner_or_session dropped in the test's own
// database: three direct posts to S that it carried from messages into comments (a comment with no
// issue and no document and a message of one id), each with its mention, its comment attempt 1,
// the message attempt 1 it mirrored and its comment intent addressed to S, both attempts pending
// and naming no session; and two mirrored messages of this build to S on an issue, each with a
// mention of S and its comment attempt 1 under the message's attempt 1 and its message intent
// addressed to S, both attempts pending and naming no session.
//
// Another session T is refused each first: 403 ACCEPT_FORBIDDEN on the first post's accept, and
// 403 REPLY_FORBIDDEN on the message and comment replies and error callbacks, each refused error
// callback leaving its attempt unchanged. Then S's accept is taken (200, accepted by S), S's two
// replies are taken (201, sent to S with the reply), and S's two error callbacks are taken (200,
// failed by S with the refusal).
func TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides(t *testing.T) {
	t.Parallel()
	const addressee, other = "ses_release1_addressee", "ses_release1_other"
	rig := testserver.NewRoleRouteRepliesPending(t)
	seed := testserver.SweepRig{T: t, Database: rig.Database}
	seed.Exec(`alter table comments drop constraint comments_one_owner_or_session`)
	accepted := seed.UnpinnedCarriedDirectPost(addressee, "Take this as your turn.")
	answered := seed.UnpinnedCarriedDirectPost(addressee, "Please answer on the message side.")
	mirrored := seed.UnpinnedMirroredMessage(rig.Issue, "session:"+addressee)

	if response := apitest.AcceptDelivery(t, rig.Handler, accepted, 1, other); response.Code != http.StatusForbidden ||
		apitest.ResponseCode(t, response) != "ACCEPT_FORBIDDEN" {
		t.Errorf("another session's accept of the later release's message attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := apitest.AcceptDelivery(t, rig.Handler, accepted, 1, addressee); response.Code != http.StatusOK {
		t.Errorf("the addressee's accept of the later release's message attempt: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	} else if got := apitest.DecodeBody[apitest.AcceptedAttempt](t, response); got.SessionID != addressee || got.AcceptedAt == nil ||
		got.State != model.DeliveryStatePending || got.Body != "Take this as your turn." {
		t.Errorf("the addressee's accept answered %+v, want attempt 1 pending and accepted by %s with the post's body", got, addressee)
	}

	messageReply := func(session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/messages/"+answered+"/replies", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Answered by " + session,
		})
	}
	if response := messageReply(other); response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "REPLY_FORBIDDEN" {
		t.Errorf("another session's message reply to the later release's attempt: status=%d body=%s, want 403 REPLY_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := messageReply(addressee); response.Code != http.StatusCreated {
		t.Errorf("the addressee's message reply to the later release's attempt: status=%d body=%s, want 201",
			response.Code, response.Body.String())
	} else {
		reply := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, response)
		if session, state, replyID := rig.MessageAttempt(t, model.Message{ID: answered}); session != addressee ||
			state != model.DeliveryStateSent || replyID == nil || *replyID != reply.ID {
			t.Errorf("the answered message attempt reads session %q state %q reply %v, want sent to %s with reply %s",
				session, state, replyID, addressee, reply.ID)
		}
	}

	commentReply := func(session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+mirrored+"/replies", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Answered by " + session,
		})
	}
	if response := commentReply(other); response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "REPLY_FORBIDDEN" {
		t.Errorf("another session's comment reply to the later release's mirror: status=%d body=%s, want 403 REPLY_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := commentReply(addressee); response.Code != http.StatusCreated {
		t.Errorf("the addressee's comment reply to the later release's mirror: status=%d body=%s, want 201",
			response.Code, response.Body.String())
	} else {
		reply := apitest.DecodeBody[apitest.MentionedCommentRead](t, response)
		if session, state, replyID := rig.CommentAttempt(t, apitest.MentionedCommentRead{ID: mirrored}); session == nil ||
			*session != addressee || state != model.DeliveryStateSent || replyID == nil || *replyID != reply.ID {
			t.Errorf("the answered mirror attempt reads session %v state %q reply %v, want sent to %s with reply %s",
				session, state, replyID, addressee, reply.ID)
		}
	}

	const refusal = "No active model."
	failed := seed.UnpinnedCarriedDirectPost(addressee, "Please fail this on the message side.")
	failedMirror := seed.UnpinnedMirroredMessage(rig.Issue, "session:"+addressee)
	for _, side := range []struct{ name, path, table, owner, id string }{
		{"message", "/api/v2/messages/" + failed + "/replies", "message_deliveries", "message_id", failed},
		{"comment", "/api/v2/comments/" + failedMirror + "/replies", "comment_deliveries", "comment_id", failedMirror},
	} {
		report := func(session string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodPost, side.path, map[string]any{
				"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "error": refusal,
			})
		}
		attempt := func() (session, state, failure string) {
			if err := rig.Database.Pool.QueryRow(context.Background(),
				`select coalesce(session_id, ''), state, coalesce(error, '') from `+side.table+` where `+side.owner+` = $1 and attempt = 1`,
				side.id).Scan(&session, &state, &failure); err != nil {
				t.Fatalf("read the %s side's attempt: %v", side.name, err)
			}
			return session, state, failure
		}
		if response := report(other); response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "REPLY_FORBIDDEN" {
			t.Errorf("another session's error on the %s side: status=%d body=%s, want 403 REPLY_FORBIDDEN", side.name, response.Code, response.Body.String())
		}
		if session, state, failure := attempt(); session != "" || state != model.DeliveryStatePending || failure != "" {
			t.Errorf("the %s side's attempt after another session's error reads session %q state %q error %q, want it as it was", side.name, session, state, failure)
		}
		if response := report(addressee); response.Code != http.StatusOK {
			t.Errorf("the addressee's error on the %s side: status=%d body=%s, want 200", side.name, response.Code, response.Body.String())
		}
		if session, state, failure := attempt(); session != addressee || state != model.DeliveryStateFailed || failure != refusal {
			t.Errorf("the %s side's attempt after the addressee's error reads session %q state %q error %q, want failed by %s with %q", side.name, session, state, failure, addressee, refusal)
		}
	}
}

// TestTheRolesLiveHolderAnswersAReleaseOneAttempt: an attempt to a role that the later release is
// to send names no session yet. The session that holds the role may answer it or report an error on
// it, on the message side and on the comment side. Another session may not, and neither may the
// holder once it is gone.
func TestTheRolesLiveHolderAnswersAReleaseOneAttempt(t *testing.T) {
	t.Parallel()
	const role, holder, other = "release1-role", "ses_release1_holder", "ses_release1_other"
	rig := testserver.NewRoleRouteRepliesPending(t)
	seed := testserver.SweepRig{T: t, Database: rig.Database}
	for _, side := range []struct{ name, route, table, owner string }{
		{"message", "messages", "message_deliveries", "message_id"},
		{"comment", "comments", "comment_deliveries", "comment_id"},
	} {
		for _, answer := range []struct {
			name, state string
			input       map[string]any
			status      int
		}{
			{"reply", model.DeliveryStateSent, map[string]any{"body": "Answered by the holder."}, http.StatusCreated},
			{"error", model.DeliveryStateFailed, map[string]any{"error": "No active model."}, http.StatusOK},
		} {
			post, name := seed.UnpinnedMirroredMessage(rig.Issue, "role:"+role), answer.name+" on the "+side.name+" side"
			send := func(session string) *httptest.ResponseRecorder {
				input := maps.Clone(answer.input)
				input["actor"], input["attempt"] = map[string]any{"kind": "session", "id": session}, 1
				return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/"+side.route+"/"+post+"/replies", input)
			}
			requireState := func(when, want string) {
				t.Helper()
				var state string
				if err := rig.Database.Pool.QueryRow(context.Background(),
					`select state from `+side.table+` where `+side.owner+` = $1 and attempt = 1`, post).Scan(&state); err != nil {
					t.Fatalf("read the %s side's attempt: %v", side.name, err)
				}
				if state != want {
					t.Errorf("after %s's %s the attempt is %s, want %s", when, name, state, want)
				}
			}
			for _, refused := range []struct {
				who, session string
				live         bool
			}{{"a holder that is gone", holder, false}, {"another session", other, true}} {
				rig.Listener.Claim(role, holder, refused.live)
				if response := send(refused.session); response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "REPLY_FORBIDDEN" {
					t.Errorf("%s's %s: status=%d body=%s, want 403 REPLY_FORBIDDEN", refused.who, name, response.Code, response.Body.String())
				}
				requireState(refused.who, model.DeliveryStatePending)
			}
			if response := send(holder); response.Code != answer.status {
				t.Errorf("the live holder's %s: status=%d body=%s, want %d", name, response.Code, response.Body.String(), answer.status)
			}
			requireState("the live holder", answer.state)
		}
	}
}
