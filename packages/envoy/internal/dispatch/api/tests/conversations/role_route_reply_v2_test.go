//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestAV2ReplyToARoleRouteAttemptComesFromTheRolesHolder(t *testing.T) {
	t.Parallel()
	const holderA, holderB, other = "ses_role_a", "ses_role_b", "ses_role_other"

	t.Run("a different session takes R: its reply and its error callback are accepted", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRoleRouteReplies(t)
		const role = "v2-reply-takeover"
		rig.Listener.Claim(role, holderA, true)
		answered := rig.Message(t, role, holderA, "Which release carries the fix?")
		failed := rig.Message(t, role, holderA, "Can you run the migration?")
		answeredMention := rig.Mention(t, role, holderA, "Please review the plan.")
		failedMention := rig.Mention(t, role, holderA, "Please rerun the tests.")
		rig.Listener.Claim(role, holderB, true)

		reply := rig.ReplyMessageV2(t, answered, holderB, map[string]any{"body": "Release 4 carries it."})
		if reply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the message: status=%d body=%s, want 201", reply.Code, reply.Body.String())
		}
		if stored := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, reply); stored.Author.ID != holderB || stored.Body != "Release 4 carries it." {
			t.Fatalf("the new holder's reply = %+v, want B's body authored by %s", stored, holderB)
		}
		if session, state, replyID := rig.MessageAttempt(t, answered); session != holderA || state != "sent" || replyID == nil {
			t.Fatalf("the answered attempt = session %s state %s reply %v, want A's attempt, sent, with B's reply", session, state, replyID)
		}
		callback := rig.ReplyMessageV2(t, failed, holderB, map[string]any{"error": "No migration tool on this host"})
		if callback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the message: status=%d body=%s, want 200", callback.Code, callback.Body.String())
		}
		if attempt := apitest.DecodeBody[model.MessageDelivery](t, callback); attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "No migration tool on this host" {
			t.Fatalf("the message attempt after the new holder's error callback = %+v, want failed with its error", attempt)
		}

		mentionReply := rig.ReplyCommentV2(t, answeredMention, holderB, map[string]any{"body": "The plan holds."})
		if mentionReply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the mention: status=%d body=%s, want 201", mentionReply.Code, mentionReply.Body.String())
		}
		if stored := apitest.DecodeBody[roleRouteCommentReply](t, mentionReply); stored.Author.ID != holderB || stored.ReplyTo == nil || *stored.ReplyTo != answeredMention.ID {
			t.Fatalf("the new holder's reply to the mention = %+v, want B's reply under %s", stored, answeredMention.ID)
		}
		mentionCallback := rig.ReplyCommentV2(t, failedMention, holderB, map[string]any{"error": "The test runner is down"})
		if mentionCallback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the mention: status=%d body=%s, want 200", mentionCallback.Code, mentionCallback.Body.String())
		}
		if _, state, _ := rig.CommentAttempt(t, failedMention); state != "failed" {
			t.Fatalf("the mention attempt after the new holder's error callback is %s, want failed", state)
		}
	})

	t.Run("a session neither the attempt nor R's claim names is refused, and so is R's holder while it is not live", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRoleRouteReplies(t)
		const role = "v2-reply-refused"
		rig.Listener.Claim(role, holderA, true)
		message := rig.Message(t, role, holderA, "Who owns the deploy?")
		comment := rig.Mention(t, role, holderA, "Who owns the rollback?")
		rig.Listener.Claim(role, holderB, true)

		apitest.ReplyRefused(t, "a reply to the message from a session nothing names", rig.ReplyMessageV2(t, message, other, map[string]any{"body": "I do."}))
		apitest.ReplyRefused(t, "a reply to the mention from a session nothing names", rig.ReplyCommentV2(t, comment, other, map[string]any{"body": "I do."}))
		rig.Listener.Claim(role, holderB, false)
		apitest.ReplyRefused(t, "a reply to the message from R's holder while it is not live", rig.ReplyMessageV2(t, message, holderB, map[string]any{"body": "I do."}))
		apitest.ReplyRefused(t, "a reply to the mention from R's holder while it is not live", rig.ReplyCommentV2(t, comment, holderB, map[string]any{"body": "I do."}))
		if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the message attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
		if _, state, replyID := rig.CommentAttempt(t, comment); state != "sent" || replyID != nil {
			t.Fatalf("the mention attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
	})

	t.Run("a role lookup the listener does not answer is 503 ENVOY_UNAVAILABLE", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRoleRouteReplies(t)
		const role = "v2-reply-unanswered"
		rig.Listener.Claim(role, holderA, true)
		message := rig.Message(t, role, holderA, "Is the cache warm?")
		comment := rig.Mention(t, role, holderA, "Is the queue drained?")
		rig.Listener.Claim(role, holderB, true)
		rig.Listener.Mu.Lock()
		rig.Listener.Silent = true
		rig.Listener.Mu.Unlock()

		for what, response := range map[string]*httptest.ResponseRecorder{
			"the message": rig.ReplyMessageV2(t, message, holderB, map[string]any{"body": "Warm."}),
			"the mention": rig.ReplyCommentV2(t, comment, holderB, map[string]any{"body": "Drained."}),
		} {
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("the role's holder's reply to %s with the lookup unanswered: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", what, response.Code, response.Body.String())
			}
		}
		if answered := rig.ReplyMessageV2(t, message, holderA, map[string]any{"body": "Warm, says A."}); answered.Code != http.StatusCreated {
			t.Fatalf("the attempt's own session's reply with the lookup unanswered: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("a failed read of the attempt's route is 500, never a refusal", func(t *testing.T) {
		t.Parallel()
		fault := &routeReadFault{}
		rig := testserver.NewRoleRouteRepliesTraced(t, fault)
		const role = "v2-reply-read-fails"
		rig.Listener.Claim(role, holderA, true)
		message := rig.Message(t, role, holderA, "Is the index rebuilt?")
		comment := rig.Mention(t, role, holderA, "Is the backfill done?")
		rig.Listener.Claim(role, holderB, true)

		fault.armed.Store(true)
		for what, response := range map[string]*httptest.ResponseRecorder{
			"the message": rig.ReplyMessageV2(t, message, holderB, map[string]any{"body": "Rebuilt."}),
			"the mention": rig.ReplyCommentV2(t, comment, holderB, map[string]any{"body": "Done."}),
		} {
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "REPLY_FORBIDDEN") {
				t.Fatalf("the role's live holder's reply to %s while the route read fails: status=%d body=%s, want 500 and no refusal", what, response.Code, response.Body.String())
			}
		}
		if _, _, replyID := rig.MessageAttempt(t, message); replyID != nil {
			t.Fatalf("the message's attempt has reply %s after a reply answered 500; want none", *replyID)
		}
		if _, _, replyID := rig.CommentAttempt(t, comment); replyID != nil {
			t.Fatalf("the mention's attempt has reply %s after a reply answered 500; want none", *replyID)
		}

		fault.armed.Store(false)
		if response := rig.ReplyMessageV2(t, message, holderB, map[string]any{"body": "Rebuilt."}); response.Code != http.StatusCreated {
			t.Fatalf("control: the same reply to the message once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
		if response := rig.ReplyCommentV2(t, comment, holderB, map[string]any{"body": "Done."}); response.Code != http.StatusCreated {
			t.Fatalf("control: the same reply to the mention once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
	})
}
