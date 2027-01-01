//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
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
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+root.ID+"/replies", map[string]any{
			"body": "The next release.", "attempt": 1, "actor": map[string]any{"kind": "session", "id": successor},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("successor reply: %d %s", response.Code, response.Body.String())
		}
		var written struct {
			model.Comment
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

		read := func() *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodGet, "/api/v2/comments/"+message.ID+"?session="+successor, nil)
		}
		for what, response := range map[string]*httptest.ResponseRecorder{
			"the successor's reply to the direct message":           rig.ReplyMessage(t, message, successor, map[string]any{"body": "Rebuilt."}, false),
			"the successor's reply to the mention":                  rig.ReplyComment(t, mention, successor, map[string]any{"body": "Done."}),
			"the successor's reply to the direct message on api/v2": rig.ReplyMessageV2(t, message, successor, map[string]any{"body": "Rebuilt."}),
			"the successor's reply to the mention on api/v2":        rig.ReplyCommentV2(t, mention, successor, map[string]any{"body": "Done."}),
			"the successor's read of the direct thread":             read(),
			"the successor's read of the direct thread on api/v2": apitest.BearerRequest(t, rig.Handler, http.MethodGet,
				"/api/v2/comments/"+message.ID+"?session="+successor, nil),
		} {
			unreadSuccessorsNamingNoRecipient(t, what+" with the successor read pending", response, replaced)
		}
		if _, state, replyID := rig.MessageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the attempt while the read is pending = %s with reply %v, want sent and unanswered", state, replyID)
		}

		rig.Listener.Release()
		if response := read(); response.Code != http.StatusOK {
			t.Fatalf("the successor's read of the direct thread once the listener answers: status=%d body=%s, want 200", response.Code, response.Body.String())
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
			path := "/api/v2/comments/" + message.ID + "/replies"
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
	path := "/api/v1/comments/" + comment.ID + "?" + (url.Values{
		"delivery_session": {current}, "delivery_target": {"role:" + role}, "delivery_attempt": {"1"},
	}).Encode()

	setState := func(state string) {
		t.Helper()
		if _, err := brokered.Database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = $1 where comment_id = $2 and attempt = 1`, state, comment.ID); err != nil {
			t.Fatal(err)
		}
	}
	setState("pending")
	pending := brokered.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
	if pending.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read during settlement returned %d, want a retryable 503", pending.Code)
	}

	setState("sent")
	notRecorded := brokered.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
	if notRecorded.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read before the handover record returned %d, want a retryable 503", notRecorded.Code)
	}

	listener.Claim(role, "ses_role_later", true)
	moved := brokered.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
	if moved.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read during a second claim returned %d, want a retryable 503", moved.Code)
	}
	listener.Claim(role, current, true)
	listener.ReplaceAs(original, current, "named:"+apitest.BrokerTestProject+":"+apitest.BrokerTestPerson)
	ready := brokered.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("the controller's read after settlement returned %d: %s", ready.Code, ready.Body)
	}
	read := apitest.DecodeBody[conversationkit.CommentReadForTest](t, ready)
	if read.ReplacedSession != original || len(read.Comment.Deliveries) != 1 ||
		read.Comment.Deliveries[0].SessionID == nil || *read.Comment.Deliveries[0].SessionID != original {
		t.Fatalf("read named predecessor %q and deliveries %+v, want the original recipient %s", read.ReplacedSession, read.Comment.Deliveries, original)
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

func TestADirectMessagesIntentAddresseeAnswersItBeforeTheRelayPinsIt(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_pending_a", "ses_pending_b"
	rig := testserver.NewRoleRouteRepliesPending(t)

	mine := rig.PendingDirect(t, addressed, "How far is the plan?")
	response := rig.ReplyMessage(t, mine, addressed, map[string]any{"body": "Half-way; the seed is next."}, false)
	if response.Code != http.StatusCreated {
		t.Fatalf("the targeted session's reply to its pending attempt: status=%d body=%s, want 201",
			response.Code, response.Body.String())
	}
	if reply := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, response); reply.Body != "Half-way; the seed is next." ||
		reply.Author.Kind != "session" || reply.Author.ID != addressed {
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
	theirs := rig.PendingDirect(t, addressed, "And the seed?")
	apitest.ReplyRefused(t, "another session's reply to a pending direct message",
		rig.ReplyMessage(t, theirs, other, map[string]any{"body": "Not mine to answer."}, false))
	if _, _, replyID := rig.MessageAttempt(t, theirs); replyID != nil {
		t.Fatalf("the refused message's attempt holds reply %s, want none", *replyID)
	}
}
