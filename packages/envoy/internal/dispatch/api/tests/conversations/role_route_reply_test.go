//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roleRouteCommentReply struct {
	ID      string      `json:"id"`
	Body    string      `json:"body"`
	Author  model.Actor `json:"author"`
	ReplyTo *string     `json:"reply_to"`
}

// TestAReplyToARoleRouteAttemptComesFromTheRolesHolder checks that a role's current live holder
// can answer an earlier holder's attempt without replacing its first answer.
func TestAReplyToARoleRouteAttemptComesFromTheRolesHolder(t *testing.T) {
	t.Parallel()
	const holderA, holderB, other = "ses_role_a", "ses_role_b", "ses_role_other"

	t.Run("(1) a different session takes R: its reply and its error callback are accepted", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		const role = "reply-takeover"
		rig.Listener.Claim(role, holderA, true)
		answered := rig.Message(t, role, holderA, "Which release carries the fix?")
		failed := rig.Message(t, role, holderA, "Can you run the migration?")
		answeredMention := rig.Mention(t, role, holderA, "Please review the plan.")
		failedMention := rig.Mention(t, role, holderA, "Please rerun the tests.")
		rig.Listener.Claim(role, holderB, true)

		reply := rig.ReplyMessage(t, answered, holderB, map[string]any{"body": "Release 4 carries it."}, false)
		if reply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the message: status=%d body=%s, want 201", reply.Code, reply.Body.String())
		}
		if stored := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, reply); stored.Author.ID != holderB || stored.Body != "Release 4 carries it." {
			t.Fatalf("the new holder's reply = %+v, want B's body authored by %s", stored, holderB)
		}
		if session, state, replyID := rig.MessageAttempt(t, answered); session != holderA || state != "sent" || replyID == nil {
			t.Fatalf("the answered attempt = session %s state %s reply %v, want A's attempt, sent, with B's reply", session, state, replyID)
		}
		callback := rig.ReplyMessage(t, failed, holderB, map[string]any{"error": "No migration tool on this host"}, false)
		if callback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the message: status=%d body=%s, want 200", callback.Code, callback.Body.String())
		}
		if attempt := apitest.DecodeBody[model.MessageDelivery](t, callback); attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "No migration tool on this host" {
			t.Fatalf("the message attempt after the new holder's error callback = %+v, want failed with its error", attempt)
		}

		mentionReply := rig.ReplyComment(t, answeredMention, holderB, map[string]any{"body": "The plan holds."})
		if mentionReply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the mention: status=%d body=%s, want 201", mentionReply.Code, mentionReply.Body.String())
		}
		if stored := apitest.DecodeBody[roleRouteCommentReply](t, mentionReply); stored.Author.ID != holderB || stored.ReplyTo == nil || *stored.ReplyTo != answeredMention.ID {
			t.Fatalf("the new holder's reply to the mention = %+v, want B's reply under %s", stored, answeredMention.ID)
		}
		mentionCallback := rig.ReplyComment(t, failedMention, holderB, map[string]any{"error": "The test runner is down"})
		if mentionCallback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the mention: status=%d body=%s, want 200", mentionCallback.Code, mentionCallback.Body.String())
		}
		if _, state, _ := rig.CommentAttempt(t, failedMention); state != "failed" {
			t.Fatalf("the mention attempt after the new holder's error callback is %s, want failed", state)
		}
	})

	t.Run("(3) the previous holder replied first: the attempt keeps that reply and the second is answered as today", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		const role = "reply-first-kept"
		rig.Listener.Claim(role, holderA, true)
		message := rig.Message(t, role, holderA, "Is the index rebuilt?")
		comment := rig.Mention(t, role, holderA, "Is the backfill done?")

		first := rig.ReplyMessage(t, message, holderA, map[string]any{"body": "Rebuilt at noon."}, false)
		if first.Code != http.StatusCreated {
			t.Fatalf("the previous holder's reply: status=%d body=%s", first.Code, first.Body.String())
		}
		firstReply := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, first)
		firstMention := rig.ReplyComment(t, comment, holderA, map[string]any{"body": "Done on Tuesday."})
		if firstMention.Code != http.StatusCreated {
			t.Fatalf("the previous holder's mention reply: status=%d body=%s", firstMention.Code, firstMention.Body.String())
		}
		firstMentionReply := apitest.DecodeBody[roleRouteCommentReply](t, firstMention)
		rig.Listener.Claim(role, holderB, true)

		second := rig.ReplyMessage(t, message, holderB, map[string]any{"body": "Not rebuilt yet."}, false)
		if second.Code != http.StatusOK {
			t.Fatalf("the new holder's second reply: status=%d body=%s, want 200 with the stored reply", second.Code, second.Body.String())
		}
		if stored := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, second); stored.ID != firstReply.ID || stored.Author.ID != holderA || stored.Body != "Rebuilt at noon." || !stored.Duplicate {
			t.Fatalf("the second reply's answer = %+v, want the first reply, A's, as a duplicate", stored)
		}
		followUpInput := apitest.SessionAnswerOf(holderB, "Rebuilt again after the restore.")
		followUpPath := "/api/v1/messages/" + message.ID + "/reply?follow_up=true"
		followUp := apitest.KeyedAnswerTargetRequest(t, rig.Handler, followUpPath, followUpInput, "role-follow-up")
		if followUp.Code != http.StatusCreated {
			t.Fatalf("the new holder's follow-up: status=%d body=%s, want 201", followUp.Code, followUp.Body.String())
		}
		posted := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, followUp)
		if posted.Author.ID != holderB || posted.InReplyTo == nil || *posted.InReplyTo != firstReply.ID {
			t.Fatalf("the follow-up = %+v, want B's message under the first reply %s", posted, firstReply.ID)
		}
		apitest.RequireStoredAnswerTarget(t, "the new holder's follow-up", apitest.DecodeBody[model.Message](t, followUp), posted.ID, "role:"+role)
		testserver.RequireAnswerTargetInThread(t, rig.Handler, "/api/v1/messages/"+posted.ID, posted.ID, "role:"+role)
		testserver.RequireAnswerTargetInIssueList(t, rig.Handler, rig.Issue, posted.ID, "role:"+role)
		underKey := apitest.KeyedAnswerTargetRequest(t, rig.Handler, followUpPath, followUpInput, "role-follow-up")
		if underKey.Code != http.StatusCreated || !apitest.Replayed(underKey) {
			t.Fatalf("the follow-up repeated under its key: status=%d replayed=%v body=%s", underKey.Code, apitest.Replayed(underKey), underKey.Body.String())
		}
		apitest.RequireStoredAnswerTarget(t, "the follow-up repeated under its key", apitest.DecodeBody[model.Message](t, underKey), posted.ID, "role:"+role)
		resent := rig.ReplyMessage(t, message, holderB, map[string]any{"body": "Rebuilt again after the restore."}, true)
		if resent.Code != http.StatusOK || apitest.DecodeBody[apitest.RoleRouteMessageReply](t, resent).ID != posted.ID {
			t.Fatalf("a retry of the posted follow-up: status=%d body=%s, want 200 with the follow-up %s", resent.Code, resent.Body.String(), posted.ID)
		}
		if session, _, replyID := rig.MessageAttempt(t, message); session != holderA || replyID == nil || *replyID != firstReply.ID {
			t.Fatalf("the attempt = session %s reply %v, want A's attempt keeping its first reply %s", session, replyID, firstReply.ID)
		}
		retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+posted.ID+"/deliveries",
			map[string]any{"delivery": "aside"}, "alice")
		if retried.Code != http.StatusCreated {
			t.Fatalf("Retry of the new holder's follow-up: status=%d body=%s", retried.Code, retried.Body.String())
		}
		if attempt := testserver.SettledMessageDelivery(t, rig.Database, posted.ID, 1); attempt.State != "sent" || attempt.SessionID != holderB {
			t.Fatalf("Retry of the follow-up = %+v, want sent to %s", attempt, holderB)
		}

		secondMention := rig.ReplyComment(t, comment, holderB, map[string]any{"body": "Not done."})
		if secondMention.Code != http.StatusOK {
			t.Fatalf("the new holder's second mention reply: status=%d body=%s, want 200 with the stored reply", secondMention.Code, secondMention.Body.String())
		}
		if stored := apitest.DecodeBody[roleRouteCommentReply](t, secondMention); stored.ID != firstMentionReply.ID || stored.Author.ID != holderA || stored.Body != "Done on Tuesday." {
			t.Fatalf("the second mention reply's answer = %+v, want the first reply, A's", stored)
		}
		if session, _, replyID := rig.CommentAttempt(t, comment); session == nil || *session != holderA || replyID == nil || *replyID != firstMentionReply.ID {
			t.Fatalf("the mention attempt = session %v reply %v, want A's attempt keeping its first reply %s", session, replyID, firstMentionReply.ID)
		}
	})

	t.Run("(4) a session neither the attempt nor R's claim names is refused, and so is R's holder while it is not live", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		const role = "reply-refused"
		rig.Listener.Claim(role, holderA, true)
		message := rig.Message(t, role, holderA, "Who owns the deploy?")
		comment := rig.Mention(t, role, holderA, "Who owns the rollback?")
		rig.Listener.Claim(role, holderB, true)

		apitest.ReplyRefused(t, "a reply to the message from a session nothing names", rig.ReplyMessage(t, message, other, map[string]any{"body": "I do."}, false))
		apitest.ReplyRefused(t, "an error callback on the message from a session nothing names", rig.ReplyMessage(t, message, other, map[string]any{"error": "no"}, false))
		apitest.ReplyRefused(t, "a reply to the mention from a session nothing names", rig.ReplyComment(t, comment, other, map[string]any{"body": "I do."}))
		apitest.ReplyRefused(t, "an error callback on the mention from a session nothing names", rig.ReplyComment(t, comment, other, map[string]any{"error": "no"}))

		rig.Listener.Claim(role, holderB, false)
		apitest.ReplyRefused(t, "a reply to the message from R's holder while it is not live", rig.ReplyMessage(t, message, holderB, map[string]any{"body": "I do."}, false))
		apitest.ReplyRefused(t, "a reply to the mention from R's holder while it is not live", rig.ReplyComment(t, comment, holderB, map[string]any{"body": "I do."}))
		if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the message attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
		if _, state, replyID := rig.CommentAttempt(t, comment); state != "sent" || replyID != nil {
			t.Fatalf("the mention attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
	})
}

// Whether a session the attempt does not name holds the role is the listener's to say, so a role
// lookup the listener does not answer is a 503 ENVOY_UNAVAILABLE the reply's host can make again,
// never a refusal that ends a reply the role's holder may well be entitled to. The session the
// attempt names is answered as ever, with no lookup at all.
func TestAReplyWhoseRoleHolderTheListenerDoesNotNameIsAskedAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRoleRouteReplies(t)
	const role = "reply-unanswered"
	rig.Listener.Claim(role, "ses_role_a", true)
	message := rig.Message(t, role, "ses_role_a", "Is the cache warm?")
	comment := rig.Mention(t, role, "ses_role_a", "Is the queue drained?")
	rig.Listener.Claim(role, "ses_role_b", true)
	rig.Listener.Mu.Lock()
	rig.Listener.Silent = true
	rig.Listener.Mu.Unlock()

	for what, response := range map[string]*httptest.ResponseRecorder{
		"the message": rig.ReplyMessage(t, message, "ses_role_b", map[string]any{"body": "Warm."}, false),
		"the mention": rig.ReplyComment(t, comment, "ses_role_b", map[string]any{"body": "Drained."}),
	} {
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("the role's holder's reply to %s with the lookup unanswered: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", what, response.Code, response.Body.String())
		}
	}
	if answered := rig.ReplyMessage(t, message, "ses_role_a", map[string]any{"body": "Warm, says A."}, false); answered.Code != http.StatusCreated {
		t.Fatalf("the attempt's own session's reply with the lookup unanswered: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
}

// TestSuccessorDirectReplyNamesThePersonWhoseInboxReceivesIt: an agent that replaced the one a person wrote to answers them, and
// is told that they have it in their Inbox where they do. An agent of a project that they may not read is not told so, and one of
// a project that they may read is.
func TestSuccessorDirectReplyNamesThePersonWhoseInboxReceivesIt(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL, Relay: true})
	deps := api.ServerDepsForTest(served)
	deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	apitest.CreateTestProject(t, handler, "OPEN", "HIDE")
	replies := func(asker, original, successor string, found bool) {
		t.Helper()
		apitest.SeedSession(t, database, original, "OPEN")
		rootResponse := apitest.PostAgentMessage(t, handler, original, map[string]any{
			"body": "Which release?", "delivery": "steer",
		}, asker)
		if rootResponse.Code != http.StatusCreated {
			t.Fatalf("direct message: %d %s", rootResponse.Code, rootResponse.Body.String())
		}
		root := apitest.DecodeBody[model.Message](t, rootResponse)
		listener.Replace(original, successor)
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+root.ID+"/replies", map[string]any{
			"body": "The next release.", "attempt": 1, "actor": map[string]any{"kind": "session", "id": successor},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("successor reply: %d %s", response.Code, response.Body.String())
		}
		var written struct {
			model.Message
			Recipients model.WriteRecipients `json:"write_recipients"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil {
			t.Fatal(err)
		}
		told := slices.ContainsFunc(written.Recipients.Items, func(item model.WriteRecipient) bool {
			return item.Kind == "person" && item.ID == asker && item.State == "inbox"
		})
		if !written.Recipients.Known || told != found {
			t.Errorf("the reply of %s to %s has the audience %#v, want them told of the Inbox: %t", successor, asker, written.Recipients, found)
		}
		page := apitest.GetMyReplies(t, handler, asker, "?kind=agent&state=inbox")
		if !found {
			if apitest.ListsThread(page, root.ID) {
				t.Errorf("the Inbox of %s lists the conversation that only %s answered: %#v", asker, successor, page.Rows)
			}
			return
		}
		if row := apitest.ReplyRow(t, page, root.ID); row.Reply.ID != written.ID || !row.Unread {
			t.Errorf("Inbox row = %#v, want unread successor reply %s", row, written.ID)
		}
	}
	replies("bob", "original-1", "successor", true)
	testserver.SeedMember(t, database, *deps, "alice", "full", "")
	testserver.SeedMember(t, database, *deps, "bob", "full", "")
	apitest.SeedExec(t, database, "make HIDE private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedSession(t, database, "successor-of-open", "OPEN")
	apitest.SeedSession(t, database, "successor-of-hide", "HIDE")
	replies("bob", "original-2", "successor-of-open", true)
	replies("bob", "original-3", "successor-of-hide", false)
	replies("alice", "original-4", "successor-of-hide", true)
}

func unreadSuccessorsNamingNoRecipient(t *testing.T, what string, response *httptest.ResponseRecorder, recipient string) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("%s: status=%d body=%s, want 503 ENVOY_UNAVAILABLE, never a refusal", what, response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), recipient) {
		t.Errorf("%s names the delivery's recipient to a session that nothing has placed in its thread: %s", what, response.Body.String())
	}
}

// A person's direct message to session A, and a mention of A, go to A. A claim that named A as the
// session it replaces has the listener copy what A had not read to the claimant, B, each copy
// keeping A's attempt, so B answers that attempt: its reply and its error callback are accepted
// while the listener names B among A's successors (GET /v1/sessions/<A>/successors), and the
// attempt keeps A as its session and B's reply as its reply. A session the listener names for no
// session, and one it names as the successor of another session, are refused 403
// REPLY_FORBIDDEN, and so is B while the listener does not name it. A successor read the listener
// does not answer is a 503 ENVOY_UNAVAILABLE the reply's host can make again, and A's own reply is
// answered as ever, with no read at all.
// If this test fails because it is brittle, delete it.
func TestAReplyToADirectMessageComesFromTheSessionThatReplacedItsRecipient(t *testing.T) {
	t.Parallel()
	const replaced, successor, other = "ses_handover_a", "ses_handover_b", "ses_handover_other"

	t.Run("(a) the session that replaced the recipient answers its direct message and its mention", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		answered := rig.Direct(t, replaced, "Which release carries the fix?")
		failed := rig.Direct(t, replaced, "Can you run the migration?")
		mention := rig.MentionOf(t, "session:"+replaced, replaced, "Please review the plan.")
		rig.Listener.Replace(replaced, successor)

		reply := rig.ReplyMessage(t, answered, successor, map[string]any{"body": "Release 4 carries it."}, false)
		if reply.Code != http.StatusCreated {
			t.Fatalf("the successor's reply to the direct message: status=%d body=%s, want 201", reply.Code, reply.Body.String())
		}
		if stored := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, reply); stored.Author.ID != successor || stored.Body != "Release 4 carries it." {
			t.Fatalf("the successor's reply = %+v, want its body authored by %s", stored, successor)
		}
		if session, state, replyID := rig.MessageAttempt(t, answered); session != replaced || state != "sent" || replyID == nil {
			t.Fatalf("the answered attempt = session %s state %s reply %v, want A's attempt, sent, with B's reply", session, state, replyID)
		}
		callback := rig.ReplyMessage(t, failed, successor, map[string]any{"error": "No migration tool on this host"}, false)
		if callback.Code != http.StatusOK {
			t.Fatalf("the successor's error callback on the direct message: status=%d body=%s, want 200", callback.Code, callback.Body.String())
		}
		if attempt := apitest.DecodeBody[model.MessageDelivery](t, callback); attempt.State != "failed" {
			t.Fatalf("the attempt after the successor's error callback = %+v, want failed", attempt)
		}

		mentionReply := rig.ReplyComment(t, mention, successor, map[string]any{"body": "The plan holds."})
		if mentionReply.Code != http.StatusCreated {
			t.Fatalf("the successor's reply to the mention: status=%d body=%s, want 201", mentionReply.Code, mentionReply.Body.String())
		}
		if stored := apitest.DecodeBody[roleRouteCommentReply](t, mentionReply); stored.Author.ID != successor || stored.ReplyTo == nil || *stored.ReplyTo != mention.ID {
			t.Fatalf("the successor's reply to the mention = %+v, want B's reply under %s", stored, mention.ID)
		}
		if session, _, replyID := rig.CommentAttempt(t, mention); session == nil || *session != replaced || replyID == nil {
			t.Fatalf("the mention's attempt = session %v reply %v, want A's attempt with B's reply", session, replyID)
		}
	})

	t.Run("(b) a session the listener does not name as the recipient's successor is refused", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		message := rig.Direct(t, replaced, "Who owns the deploy?")
		mention := rig.MentionOf(t, "session:"+replaced, replaced, "Who owns the rollback?")
		apitest.ReplyRefused(t, "the successor's reply before the listener names it", rig.ReplyMessage(t, message, successor, map[string]any{"body": "I do."}, false))
		rig.Listener.Replace(replaced, successor)
		rig.Listener.Replace("ses_handover_elsewhere", other)

		apitest.ReplyRefused(t, "a reply to the direct message from a session nothing names", rig.ReplyMessage(t, message, other, map[string]any{"body": "I do."}, false))
		apitest.ReplyRefused(t, "an error callback on the direct message from a session nothing names", rig.ReplyMessage(t, message, other, map[string]any{"error": "no"}, false))
		apitest.ReplyRefused(t, "a reply to the mention from a session nothing names", rig.ReplyComment(t, mention, other, map[string]any{"body": "I do."}))
		if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the direct message's attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
		if _, state, replyID := rig.CommentAttempt(t, mention); state != "sent" || replyID != nil {
			t.Fatalf("the mention's attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
	})

	t.Run("(c) a successor read the listener does not answer is asked again", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		message := rig.Direct(t, replaced, "Is the cache warm?")
		mention := rig.MentionOf(t, "session:"+replaced, replaced, "Is the queue drained?")
		rig.Listener.Replace(replaced, successor)
		rig.Listener.Silence()

		for what, response := range map[string]*httptest.ResponseRecorder{
			"the direct message":           rig.ReplyMessage(t, message, successor, map[string]any{"body": "Warm."}, false),
			"the mention":                  rig.ReplyComment(t, mention, successor, map[string]any{"body": "Drained."}),
			"the direct message on api/v2": rig.ReplyMessageV2(t, message, successor, map[string]any{"body": "Warm."}),
			"the mention on api/v2":        rig.ReplyCommentV2(t, mention, successor, map[string]any{"body": "Drained."}),
		} {
			unreadSuccessorsNamingNoRecipient(t, "the successor's reply to "+what+" with the read unanswered", response, replaced)
		}
		if answered := rig.ReplyMessage(t, message, replaced, map[string]any{"body": "Warm, says A."}, false); answered.Code != http.StatusCreated {
			t.Fatalf("the attempt's own session's reply with the read unanswered: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("(d) a successor read the listener answers as pending is asked again", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		message := rig.Direct(t, replaced, "Is the index rebuilt?")
		mention := rig.MentionOf(t, "session:"+replaced, replaced, "Is the backfill done?")
		rig.Listener.Replace(replaced, successor)
		rig.Listener.Hold()

		read := func(version string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/messages/"+message.ID+"?session="+successor, nil)
		}
		for what, response := range map[string]*httptest.ResponseRecorder{
			"the successor's reply to the direct message":           rig.ReplyMessage(t, message, successor, map[string]any{"body": "Rebuilt."}, false),
			"the successor's reply to the mention":                  rig.ReplyComment(t, mention, successor, map[string]any{"body": "Done."}),
			"the successor's reply to the direct message on api/v2": rig.ReplyMessageV2(t, message, successor, map[string]any{"body": "Rebuilt."}),
			"the successor's reply to the mention on api/v2":        rig.ReplyCommentV2(t, mention, successor, map[string]any{"body": "Done."}),
			"the successor's read of the direct thread":             read("v1"),
			"the successor's read of the direct thread on api/v2":   read("v2"),
		} {
			unreadSuccessorsNamingNoRecipient(t, what+" with the successor read pending", response, replaced)
		}
		if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the attempt while the read is pending = %s with reply %v, want sent and unanswered", state, replyID)
		}

		rig.Listener.Release()
		for _, version := range []string{"v1", "v2"} {
			response := read(version)
			if response.Code != http.StatusOK {
				t.Fatalf("the successor's %s read of the direct thread once the listener answers: status=%d body=%s, want 200", version, response.Code, response.Body.String())
			}
			if named := replacedSessionIn(t, response); named != replaced {
				t.Fatalf("the successor's %s read names the replaced session %q, want %s", version, named, replaced)
			}
		}
	})
}

// An attempt of a direct message is the session's that took it, though the message is addressed to
// another and that session has written nothing in the conversation. Its reply is stored, on /api/v1 and
// on /api/v2, while the listener answers no read of the recipient's successors and after the listener
// names another session as the recipient's successor. A session that did not take the attempt is asked
// of the listener as ever.
func TestASessionAnswersTheAttemptItTookWithoutTheListener(t *testing.T) {
	t.Parallel()
	const replaced, taker, other = "ses_handover_a", "ses_handover_b", "ses_handover_other"
	for name, listener := range map[string]struct {
		become func(*apitest.RoleRouteListener)
		asked  int
	}{
		"the listener is down":                    {(*apitest.RoleRouteListener).Silence, http.StatusServiceUnavailable},
		"the listener names another as successor": {func(l *apitest.RoleRouteListener) { l.Replace(replaced, other) }, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			rig := testserver.NewRoleRouteReplies(t)
			sent := []model.Message{rig.Direct(t, replaced, "Is the cache warm?"), rig.Direct(t, replaced, "Is the queue drained?")}
			listener.become(rig.Listener)
			if response := rig.ReplyMessage(t, sent[0], taker, map[string]any{"body": "Not mine yet."}, false); response.Code != listener.asked {
				t.Fatalf("a reply of a session that took no attempt: status=%d body=%s, want %d", response.Code, response.Body.String(), listener.asked)
			}
			for index, reply := range []func(model.Message, map[string]any) *httptest.ResponseRecorder{
				func(message model.Message, body map[string]any) *httptest.ResponseRecorder {
					return rig.ReplyMessage(t, message, taker, body, false)
				},
				func(message model.Message, body map[string]any) *httptest.ResponseRecorder {
					return rig.ReplyMessageV2(t, message, taker, body)
				},
			} {
				message := sent[index]
				apitest.SeedExec(t, rig.Database, "the attempt is taken", `update comment_deliveries set session_id = $2 where comment_id = $1`, message.ID, taker)
				answered := apitest.WantStatus(t, "the reply of the session that took the attempt", reply(message, map[string]any{"body": "It is."}), http.StatusCreated)
				stored := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, answered)
				if session, _, replyID := rig.MessageAttempt(t, message); stored.Author.ID != taker || session != taker || replyID == nil || *replyID != stored.ID {
					t.Errorf("the attempt is %s's with reply %v, and the stored reply is %+v, want %s's attempt with its reply", session, replyID, stored, taker)
				}
			}
		})
	}
}

// A successor answers the replaced session's delivery only on a credential that acts for the
// principal the listener names the successors for (actsForSuccessorPrincipal), in the form that
// names the token's kind and scope (ciphertoken.Caller.Principal): the listener names them by the
// records of the sessions' last registrations, and a session run on another principal's broker
// token before a registration records that may not answer the earlier principal's deliveries. A
// person's direct message goes to session A; the listener names B as A's successor for one
// principal; B replies under a broker token that proves B and acts for a principal of its own.
// Each case row - a token acting for another person, for a service, or for the same person on a
// project an operator's entry names, which is an agent's and not the person's own - is refused 403
// REPLY_FORBIDDEN and leaves the attempt unanswered, and fails where Dispatch takes the listener's
// list alone, or compares the token's person alone. Each control is accepted: a token acting for
// the person, the service, or the project entry the listener names, and the shared agent token,
// which proves no session and may name A itself, and so is asked nothing more.
func TestASuccessorsReplyIsHeldToThePrincipalTheListenerNamesIt(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL, Relay: true})
	rig := &testserver.RoleRouteReplies{Listener: listener, Handler: brokered.Handler, Database: brokered.Database}
	personToken := func(person string) func(string) ciphertoken.Introspection {
		return func(jkt string) ciphertoken.Introspection {
			answer := apitest.PersonScopedTokenAnswer(jkt)
			answer.Person = person
			return answer
		}
	}
	entryNoProjectToken := func(jkt string) ciphertoken.Introspection {
		answer := apitest.LiveNamedToken(jkt)
		answer.Projects = nil
		return answer
	}
	personPodToken := func(jkt string) ciphertoken.Introspection {
		answer := apitest.PersonScopedTokenAnswer(jkt)
		answer.Projects = []string{apitest.BrokerTestProject}
		return answer
	}
	const (
		alice        = "person:" + apitest.BrokerTestPerson
		aliceOnEntry = "named:" + apitest.BrokerTestProject + ":" + apitest.BrokerTestPerson
		account      = "service:" + apitest.BrokerTestAccount
	)
	for i, row := range []struct {
		name              string
		named             string
		answer            func(jkt string) ciphertoken.Introspection
		shared, forbidden bool
	}{
		{name: "case: the successor's token acts for another person", named: alice, answer: personToken("bob"), forbidden: true},
		{name: "case: the successor's token acts for a service", named: alice, answer: apitest.PersonlessAccountToken, forbidden: true},
		{name: "case: the successor's token is a project entry's acting for the person whose own session the listener names", named: alice, answer: apitest.LiveNamedToken, forbidden: true},
		{name: "case: the successor's token is an entry's naming the person and no project, whose box session the listener names", named: alice, answer: entryNoProjectToken, forbidden: true},
		{name: "control: the successor's token acts for the person the listener names", named: alice, answer: personToken(apitest.BrokerTestPerson)},
		{name: "control: the successor is the person's pod, whose token acts as the person whose box session the listener names", named: alice, answer: personPodToken},
		{name: "control: the successor's token acts for the service the listener names", named: account, answer: apitest.PersonlessAccountToken},
		{name: "control: the successor's token is the project entry's the listener names", named: aliceOnEntry, answer: apitest.LiveNamedToken},
		{name: "control: the shared agent token, which proves no session", named: alice, shared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			replaced, successor := fmt.Sprintf("ses_principal_a%d", i), fmt.Sprintf("ses_principal_b%d", i)
			message := rig.Direct(t, replaced, "Which release carries the fix?")
			listener.ReplaceAs(replaced, successor, row.named)
			body := map[string]any{"actor": map[string]any{"kind": "session", "id": successor}, "attempt": 1, "body": "Release 4 carries it."}
			path := "/api/v2/messages/" + message.ID + "/replies"
			var reply *httptest.ResponseRecorder
			if row.shared {
				reply = apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body)
			} else {
				caller := testserver.NewBrokerCaller(t)
				token := fmt.Sprintf("a-token-of-%s-row-%d", successor, i)
				answer := row.answer(caller.Jkt)
				answer.Session = successor
				brokered.Broker.Says(token, answer)
				reply = brokered.Serve(caller.Presenting(t, http.MethodPost, path, token, body))
			}
			if row.forbidden {
				apitest.ReplyRefused(t, "the successor's reply on a token of another principal", reply)
				if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
					t.Fatalf("the attempt after the refusal = %s with reply %v, want sent and unanswered", state, replyID)
				}
				return
			}
			if reply.Code != http.StatusCreated {
				t.Fatalf("the successor's reply: status=%d body=%s, want 201", reply.Code, reply.Body.String())
			}
			if session, _, replyID := rig.MessageAttempt(t, message); session != replaced || replyID == nil {
				t.Fatalf("the answered attempt = session %s reply %v, want A's attempt with B's reply", session, replyID)
			}
		})
	}
}

func replacedSessionIn(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		ReplacedSession string `json:"replaced_session"`
	}](t, response).ReplacedSession
}

func TestAnAuthorizedControllerCanReadItsRoleCommentAfterTheAttemptSettles(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	fixture := testserver.SeedProject(t, brokered, apitest.BrokerTestProject, "Controller request list")
	rig := &testserver.RoleRouteReplies{Listener: listener, Handler: brokered.Handler, Database: brokered.Database, Issue: fixture.Issue}
	const role, original, current = "legion-brk-controller", "ses_role_original", "ses_role_replacement"
	listener.Claim(role, original, true)
	comment := rig.Mention(t, role, original, "Please check the board.")
	listener.Claim(role, current, true)

	caller := testserver.NewBrokerCaller(t)
	const token = "controller-replacement-token"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = current
	brokered.Broker.Says(token, answer)
	read := func(address string, query url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return brokered.Serve(caller.Presenting(t, http.MethodGet, address+comment.ID+"?"+query.Encode(), token, nil))
	}
	handover := func(session, target, attempt string) url.Values {
		return url.Values{"session": {session}, "delivery_target": {target}, "delivery_attempt": {attempt}}
	}
	reads := func(when string, want int) (old, now *httptest.ResponseRecorder) {
		t.Helper()
		old = read("/api/v1/comments/", url.Values{"delivery_session": {current}, "delivery_target": {"role:" + role}, "delivery_attempt": {"1"}})
		now = read("/api/v2/comments/", handover(current, "role:"+role, "1"))
		for version, answer := range map[string]*httptest.ResponseRecorder{"/api/v1": old, "/api/v2": now} {
			if answer.Code != want {
				t.Errorf("the controller's read at %s %s returned %d: %s, want %d", version, when, answer.Code, answer.Body, want)
			}
		}
		return old, now
	}

	setState := func(state string) {
		t.Helper()
		if _, err := brokered.Database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = $1 where comment_id = $2 and attempt = 1`, state, comment.ID); err != nil {
			t.Fatal(err)
		}
	}
	setState("pending")
	reads("during settlement", http.StatusServiceUnavailable)

	setState("sent")
	reads("before the handover record", http.StatusServiceUnavailable)

	listener.Claim(role, "ses_role_later", true)
	reads("during a second claim", http.StatusServiceUnavailable)
	listener.Claim(role, current, true)
	listener.ReplaceAs(original, current, "named:"+apitest.BrokerTestProject+":"+apitest.BrokerTestPerson)
	old, now := reads("after settlement", http.StatusOK)
	before := apitest.DecodeBody[conversationkit.CommentReadForTest](t, old)
	after := apitest.DecodeBody[struct {
		model.Comment
		ReplacedSession string `json:"replaced_session"`
	}](t, now)
	for version, got := range map[string]struct {
		replaced   string
		deliveries []model.CommentDelivery
	}{"/api/v1": {before.ReplacedSession, before.Comment.Deliveries}, "/api/v2": {after.ReplacedSession, after.Deliveries}} {
		if got.replaced != original || len(got.deliveries) != 1 || got.deliveries[0].SessionID == nil || *got.deliveries[0].SessionID != original {
			t.Errorf("the read at %s named predecessor %q and deliveries %+v, want the original recipient %s", version, got.replaced, got.deliveries, original)
		}
	}
	for what, query := range map[string]url.Values{
		"names no try":          {"session": {current}},
		"names no session":      {"delivery_target": {"role:" + role}, "delivery_attempt": {"1"}},
		"names another's id":    handover("ses_role_later", "role:"+role, "1"),
		"names another try":     handover(current, "role:"+role, "2"),
		"names a session's try": handover(current, "session:"+original, "1"),
	} {
		answer := read("/api/v2/comments/", query)
		if _, told := apitest.DecodeBody[map[string]any](t, answer)["replaced_session"]; answer.Code != http.StatusOK || told {
			t.Errorf("a read that %s returned %d: %s, want the comment without replaced_session", what, answer.Code, answer.Body)
		}
	}
	if answer := read("/api/v2/comments/", handover(current, "role:"+role, "first")); answer.Code != http.StatusBadRequest {
		t.Errorf("a read whose delivery_attempt is no number returned %d: %s, want 400", answer.Code, answer.Body)
	}
}

type routeReadFault struct{ armed atomic.Bool }

func (f *routeReadFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read := strings.Contains(data.SQL, "from messages m left join message_deliveries d") ||
		strings.Contains(data.SQL, "from comment_mentions m\n\t\tleft join comment_deliveries d")
	if !f.armed.Load() || !read {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (*routeReadFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A reply from the role's live holder, to an attempt that names another session, needs the read of
// the attempt's route and session before the listener is asked. A read that fails says nothing of
// who may answer, so the reply is answered 500 and stores nothing, never refused 403
// REPLY_FORBIDDEN: the holder's host makes the reply again. The control is the same two replies
// once the read answers, which are accepted, so the 500 comes from the failed read alone.
func TestAReplyWhoseRouteReadFailsIsNotRefused(t *testing.T) {
	t.Parallel()
	fault := &routeReadFault{}
	rig := testserver.NewRoleRouteRepliesTraced(t, fault)
	const role = "reply-read-fails"
	rig.Listener.Claim(role, "ses_role_a", true)
	message := rig.Message(t, role, "ses_role_a", "Is the index rebuilt?")
	comment := rig.Mention(t, role, "ses_role_a", "Is the backfill done?")
	rig.Listener.Claim(role, "ses_role_b", true)

	fault.armed.Store(true)
	for what, response := range map[string]*httptest.ResponseRecorder{
		"the message": rig.ReplyMessage(t, message, "ses_role_b", map[string]any{"body": "Rebuilt."}, false),
		"the mention": rig.ReplyComment(t, comment, "ses_role_b", map[string]any{"body": "Done."}),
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
	if response := rig.ReplyMessage(t, message, "ses_role_b", map[string]any{"body": "Rebuilt."}, false); response.Code != http.StatusCreated {
		t.Fatalf("control: the same reply to the message once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	if response := rig.ReplyComment(t, comment, "ses_role_b", map[string]any{"body": "Done."}); response.Code != http.StatusCreated {
		t.Fatalf("control: the same reply to the mention once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
}

// A pending attempt's committed session intent permits its recipient to reply to a mention
// or message, or accept a direct message as its turn, before the relay runs. Another session
// cannot answer or accept it. A reply moves the attempt out of pending, so it commits the
// attempt's receipt with its own event: no relay runs here, and the post's own intent is listed
// as pending until a receipt for its attempt says otherwise. That receipt is the attempt's one
// sent receipt, so its actor is the relay's: the attempt's requester, else the post's author
// (alice wrote both posts). A direct message's receipt names no reply.
func TestASessionAnswersItsOwnPendingAttemptAfterItNamesTheSession(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_pending_a", "ses_pending_b"
	rig := testserver.NewRoleRouteRepliesPending(t)

	t.Run("the mentioned session replies, and no other session does", func(t *testing.T) {
		mine := rig.PendingMention(t, "session:"+addressed, "Please re-run the broadcast spec.")
		response := rig.ReplyComment(t, mine, addressed, map[string]any{"body": "Re-ran: 2 passed."})
		if response.Code != http.StatusCreated {
			t.Fatalf("the mentioned session's reply to its pending attempt: status=%d body=%s, want 201",
				response.Code, response.Body.String())
		}
		reply := apitest.DecodeBody[roleRouteCommentReply](t, response)
		if reply.Body != "Re-ran: 2 passed." || reply.Author.Kind != "session" || reply.Author.ID != addressed {
			t.Fatalf("the stored reply = %#v, want the mentioned session's own", reply)
		}
		if _, _, replyID := rig.CommentAttempt(t, mine); replyID == nil {
			t.Fatal("the mention's attempt holds no reply after the session it names answered it")
		}
		requireReplyReceipts(t, rig.Database, mine.ID, reply.ID, replyReceipt{
			state: model.DeliveryStateSent, sessionID: addressed, replyID: reply.ID, actor: "user:alice", inReplyCommit: true,
		})
		theirs := rig.PendingMention(t, "session:"+addressed, "And the second spec?")
		apitest.ReplyRefused(t, "another session's reply to a pending mention",
			rig.ReplyComment(t, theirs, other, map[string]any{"body": "Not mine to answer."}))
		if _, _, replyID := rig.CommentAttempt(t, theirs); replyID != nil {
			t.Fatalf("the refused mention's attempt holds reply %s, want none", *replyID)
		}
		requireReplyReceipts(t, rig.Database, theirs.ID, "")
	})

	t.Run("the targeted session replies, and no other session does", func(t *testing.T) {
		mine := rig.PendingDirect(t, addressed, "How far is the plan?")
		response := rig.ReplyMessage(t, mine, addressed, map[string]any{"body": "Half-way; the seed is next."}, false)
		if response.Code != http.StatusCreated {
			t.Fatalf("the targeted session's reply to its pending attempt: status=%d body=%s, want 201",
				response.Code, response.Body.String())
		}
		reply := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, response)
		if reply.Body != "Half-way; the seed is next." || reply.Author.Kind != "session" || reply.Author.ID != addressed {
			t.Fatalf("the stored reply = %#v, want the targeted session's own", reply)
		}
		session, _, replyID := rig.MessageAttempt(t, mine)
		if replyID == nil {
			t.Fatal("the message's attempt holds no reply after the session it was sent to answered it")
		}
		if session != addressed {
			t.Errorf("after the reply the message's attempt names %q, want %s", session, addressed)
		}
		reached, err := graphstore.History(t.Context(), rig.Database.Pool, graphstore.KindComment, mine.ID, graphstore.TupleDeliveredTo)
		if err != nil {
			t.Fatalf("read where the message was delivered: %v", err)
		}
		if len(reached) != 1 || reached[0].ToKind != graphstore.KindSession || reached[0].ToID != addressed {
			t.Errorf("the message's delivered_to edges are %+v, want one to the session %s", reached, addressed)
		}
		requireReplyReceipts(t, rig.Database, mine.ID, reply.ID, replyReceipt{
			state: model.DeliveryStateSent, sessionID: addressed, actor: "user:alice", inReplyCommit: true,
		})
		theirs := rig.PendingDirect(t, addressed, "And the seed?")
		apitest.ReplyRefused(t, "another session's reply to a pending direct message",
			rig.ReplyMessage(t, theirs, other, map[string]any{"body": "Not mine to answer."}, false))
		if _, _, replyID := rig.MessageAttempt(t, theirs); replyID != nil {
			t.Fatalf("the refused message's attempt holds reply %s, want none", *replyID)
		}
		requireReplyReceipts(t, rig.Database, theirs.ID, "")
	})

	t.Run("the targeted session accepts, and no other session does", func(t *testing.T) {
		mine := rig.PendingDirect(t, addressed, "Take this as your turn.")
		accepted := apitest.AcceptDelivery(t, rig.Handler, mine.ID, 1, addressed)
		if accepted.Code != http.StatusOK {
			t.Fatalf("the targeted session's accept of its pending attempt: status=%d body=%s, want 200",
				accepted.Code, accepted.Body.String())
		}
		if attempt := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted); attempt.AcceptedAs == nil ||
			*attempt.AcceptedAs != "user_turn" || attempt.State != "pending" || attempt.SessionID != addressed {
			t.Fatalf("the accepted attempt = %+v, want the pending attempt accepted as the session's turn", attempt)
		}
		theirs := rig.PendingDirect(t, addressed, "Not yours to take.")
		refused := apitest.AcceptDelivery(t, rig.Handler, theirs.ID, 1, other)
		if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "ACCEPT_FORBIDDEN" {
			t.Fatalf("another session's accept of a pending attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
				refused.Code, refused.Body.String())
		}
	})
}

type replyReceipt struct {
	state, sessionID, replyID, actor string
	inReplyCommit                    bool
}

func requireReplyReceipts(t *testing.T, database *store.Store, postID, replyID string, want ...replyReceipt) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select r.payload ->> 'state', coalesce(r.payload ->> 'session_id', ''), coalesce(r.payload ->> 'reply_id', ''),
		       concat(r.actor ->> 'kind', ':', r.actor ->> 'id'), coalesce(r.created_at = a.created_at, false)
		from events r
		left join events a on a.type = 'comment.answered' and a.payload ->> 'id' = $2
		where r.type = 'comment.delivery' and r.payload ->> 'comment_id' = $1 and (r.payload ->> 'attempt')::int = 1
		order by r.id
	`, postID, replyID)
	if err != nil {
		t.Fatalf("read the receipts of %s: %v", postID, err)
	}
	receipts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (replyReceipt, error) {
		var receipt replyReceipt
		err := row.Scan(&receipt.state, &receipt.sessionID, &receipt.replyID, &receipt.actor, &receipt.inReplyCommit)
		return receipt, err
	})
	if err != nil {
		t.Fatalf("read the receipts of %s: %v", postID, err)
	}
	if !slices.Equal(receipts, want) {
		t.Fatalf("the comment.delivery receipts of attempt 1 of %s = %+v, want %+v, each committed with the reply's comment.answered",
			postID, receipts, want)
	}
}

// A session's error callback fails its delivery and appends that attempt's receipt, which takes
// the item out of its list. A session that replaced it may still reply to the attempt, which moves
// it from failed to sent under the first session and puts the item back in that list. So the reply
// commits the attempt's sent receipt, an event that names the post: the first session's after
// read from a cursor between the two callbacks names the item once, and the read after it nothing.
// That receipt names the attempt's session, the first one, never the session that replied.
func TestASuccessorsReplyAfterAFailureIsNamedInTheFailedSessionsAfterRead(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixtureWith(t, nil, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions/"+apitest.AnswersSession+"/successors" {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": apitest.AnswersSession, "successors": []string{apitest.AnswersOther}})
		return true
	})
	for _, post := range []string{"mention", "direct post"} {
		t.Run(post, func(t *testing.T) {
			var id, reply string
			attempt := map[string]any{"attempt": 1}
			if post == "mention" {
				id = f.Comment(t, map[string]any{
					"body": "Run the migration, please.", "mentions": []map[string]any{{"target": "session:" + apitest.AnswersSession}},
				}, "alice")
				reply, attempt["target"] = "/api/v1/comments/"+id+"/reply", "session:"+apitest.AnswersSession
			} else {
				id = f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Run the migration, please.", "delivery": "steer"}, "alice")
				reply = "/api/v1/messages/" + id + "/reply"
			}
			refusal := maps.Clone(attempt)
			refusal["error"] = "No migration tool on this host."
			f.Write(t, http.MethodPost, reply, refusal, apitest.AnswersSession)
			f.PublishOutbox(t)
			f.CatchUpAnswers(t)
			failed := f.List(t, apitest.AnswersSession, "")
			if slices.ContainsFunc(failed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == id }) {
				t.Fatalf("%s's list after its error callback holds the %s %s, want it gone with its failed attempt", apitest.AnswersSession, post, id)
			}

			answer := maps.Clone(attempt)
			answer["body"] = "Ran it: 2 passed."
			answered := f.Write(t, http.MethodPost, reply, answer, apitest.AnswersOther)
			relayed := replyReceipt{state: model.DeliveryStateSent, sessionID: apitest.AnswersSession, actor: "user:alice"}
			sent := replyReceipt{
				state: model.DeliveryStateSent, sessionID: apitest.AnswersSession, actor: "user:alice", inReplyCommit: true,
			}
			if post == "mention" {
				sent.replyID = answered
			}
			requireReplyReceipts(t, f.Database, id, answered, relayed,
				replyReceipt{state: model.DeliveryStateFailed, sessionID: apitest.AnswersSession, actor: "session:" + apitest.AnswersSession},
				sent,
			)
			f.PublishOutbox(t)
			f.CatchUpAnswers(t)
			changes := f.ChangesAfter(t, apitest.AnswersSession, failed.Cursor)
			if len(changes.Changed) != 1 || changes.Changed[0].Kind != model.SessionAnswerKindComment || changes.Changed[0].ID != id || len(changes.Removed) != 0 {
				t.Fatalf("%s's after read past its error callback names %+v changed and %+v removed, want only the %s %s",
					apitest.AnswersSession, changes.Changed, changes.Removed, post, id)
			}
			if quiet := f.ChangesAfter(t, apitest.AnswersSession, changes.Cursor); len(quiet.Changed) != 0 || len(quiet.Removed) != 0 {
				t.Fatalf("%s's next after read names %+v changed and %+v removed, want nothing", apitest.AnswersSession, quiet.Changed, quiet.Removed)
			}
		})
	}
}

// Two sessions answer each other's mention at once. Each reply commits the receipt of the attempt
// it answers, and that receipt's actor is the attempt's requester, the other session. A receipt
// stamps no session title, so each reply's transaction records the title of its own replier alone
// (the deferred events_session_title trigger): replies that each recorded both titles, in opposite
// orders, would deadlock at commit. The overlap is forced: a third transaction holds the first
// replier's title row, so the first reply's commit waits on it, the second reply commits or waits
// beside it, and then the row is let go. Both replies commit, and no receipt carries a title.
func TestTwoSessionsAnsweringEachOthersMentionsAtOnceBothCommit(t *testing.T) {
	t.Parallel()
	const first, second = "ses_reciprocal_a", "ses_reciprocal_b"
	ctx := context.Background()
	rig := testserver.NewRoleRouteRepliesPending(t)
	other := apitest.CreateInteractionIssue(t, rig.Handler, "RECIP", "The second session's mention", "before")
	titled := func(session string) map[string]any {
		return map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "Title of " + session}}
	}
	mention := func(issue, author, target string) string {
		response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Over to you.", "delivery": "steer", "actor": titled(author),
			"mentions": []map[string]any{{"target": "session:" + target}},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s's mention of %s: status=%d body=%s", author, target, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	toFirst, toSecond := mention(rig.Issue, second, first), mention(other.Key, first, second)
	reply := func(commentID, session string) <-chan *httptest.ResponseRecorder {
		data, err := json.Marshal(map[string]any{"attempt": 1, "body": "On it.", "actor": titled(session)})
		if err != nil {
			t.Fatalf("encode %s's reply: %v", session, err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/comments/"+commentID+"/reply", strings.NewReader(string(data)))
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set("Content-Type", "application/json")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			rig.Handler.ServeHTTP(recorder, request)
			answered <- recorder
		}()
		return answered
	}
	waiting := func() int {
		var waiters int
		if err := rig.Database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
		`).Scan(&waiters); err != nil {
			t.Fatalf("count the transactions waiting on a lock: %v", err)
		}
		return waiters
	}

	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s's title row: %v", first, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	var held string
	if err := holder.QueryRow(ctx, `select session_id from session_titles where session_id = $1 for update`, first).Scan(&held); err != nil {
		t.Fatalf("hold %s's title row: %v", first, err)
	}
	firstReply := reply(toFirst, first)
	testwait.Until(t, "the first reply's commit to wait on its replier's title row", func() (int, bool) {
		waiters := waiting()
		return waiters, waiters >= 1
	})
	secondReply := reply(toSecond, second)
	var secondAnswer *httptest.ResponseRecorder
	testwait.Until(t, "the second reply to commit, or to wait beside the first", func() (int, bool) {
		select {
		case secondAnswer = <-secondReply:
			return 0, true
		default:
		}
		waiters := waiting()
		return waiters, waiters >= 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of %s's title row: %v", first, err)
	}
	firstAnswer := testwait.Receive(t, "the first reply", firstReply)
	if secondAnswer == nil {
		secondAnswer = testwait.Receive(t, "the second reply", secondReply)
	}
	for session, answer := range map[string]*httptest.ResponseRecorder{first: firstAnswer, second: secondAnswer} {
		if answer.Code != http.StatusCreated {
			t.Errorf("%s's reply beside the other's: status=%d body=%s, want 201", session, answer.Code, answer.Body.String())
		}
	}
	var titledReceipts int
	if err := rig.Database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = any($1)
		  and coalesce(actor -> 'origin' ->> 'session_title', '') <> ''
	`, []string{toFirst, toSecond}).Scan(&titledReceipts); err != nil {
		t.Fatalf("read the replies' receipts: %v", err)
	}
	if titledReceipts != 0 {
		t.Fatalf("%d of the replies' receipts carry a session title, want none", titledReceipts)
	}
}
