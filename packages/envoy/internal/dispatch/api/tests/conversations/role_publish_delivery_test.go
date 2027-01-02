//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

func messageReceipt(t *testing.T, database *store.Store, messageID string) (state, session string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select payload ->> 'state', coalesce(payload ->> 'session_id', '')
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 and (payload ->> 'attempt')::int = 1
	`, messageID).Scan(&state, &session); err != nil {
		t.Fatalf("read attempt 1's receipt of message %s: %v", messageID, err)
	}
	return state, session
}

func messageAttemptSession(t *testing.T, database *store.Store, messageID string) string {
	t.Helper()
	var session string
	if err := database.Pool.QueryRow(t.Context(),
		`select coalesce(session_id, '') from comment_deliveries where comment_id = $1 and attempt = 1`, messageID,
	).Scan(&session); err != nil {
		t.Fatalf("read the message's attempt: %v", err)
	}
	return session
}

func TestARoleMessageAndMentionTheListenerHandsToTheRolesStoppedAgentRecordThatAgentAndTakeItsReply(t *testing.T) {
	t.Parallel()
	listener := apitest.NewStoppedAgentListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handed-off role", "before")
	roleTarget := "role:" + apitest.HandedOffRole

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who planned this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	apitest.AssertHandedOff(t, "the role message", message, apitest.StoppedNewest)
	if state, session := messageReceipt(t, database, message.ID); state != model.DeliveryStateSent || session != apitest.StoppedNewest {
		t.Fatalf("the role message's receipt names %s to %q, want sent to %s", state, session, apitest.StoppedNewest)
	}

	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the planner explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
	}))
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || core.DerefForTest(settled[0].SessionID) != apitest.StoppedNewest || settled[0].Error != nil {
		t.Fatalf("the role mention = %#v, want attempt 1 sent to %s", settled, apitest.StoppedNewest)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); row != "sent///"+apitest.StoppedNewest {
		t.Fatalf("the role mention's attempt row = %q, want sent to %s", row, apitest.StoppedNewest)
	}

	published := listener.Published()
	if len(published) != 2 {
		t.Fatalf("listener publishes = %#v, want the message's and the mention's", published)
	}
	for i, want := range []struct{ kind, id string }{{kind: "comment", id: message.ID}, {kind: "comment", id: comment.ID}} {
		got := published[i]
		post, _ := got["dispatch_post"].(map[string]any)
		if got["topic"] != subjectnamestest.RoleTopic(apitest.HandedOffRole) || got["keep"] != true || post["kind"] != want.kind || post["id"] != want.id {
			t.Fatalf("publish %d = %#v, want it on the role's topic, kept, naming the %s %s", i, got, want.kind, want.id)
		}
	}
	if sent := listener.Sent(); len(sent) != 0 {
		t.Fatalf("listener sends = %v, want none: the listener chooses the role's agent", sent)
	}
	apitest.RequireHandedOffTo(t, listener, apitest.StoppedNewest, 2)

	older := apitest.ReplyAs(t, handler, message.ID, apitest.StoppedAgent, "Not me.")
	if older.Code != http.StatusForbidden || !strings.Contains(older.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("the older agent's reply: status=%d body=%s, want 403 REPLY_FORBIDDEN", older.Code, older.Body.String())
	}
	apitest.AssertAnswered(t, "the role message", apitest.ReplyAs(t, handler, message.ID, apitest.StoppedNewest, "I did."), message.ID)
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.StoppedNewest}, "attempt": 1, "target": roleTarget,
		"body": "Answered by " + apitest.StoppedNewest + "'s daemon.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("%s's reply to the role mention: status=%d body=%s, want 201", apitest.StoppedNewest, answered.Code, answered.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestARoleMessageAndMentionWhoseRoleReadSaysItsProjectAnswersArePublishedForTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                              string
		role                                              string
		notAnswering                                      bool
		publishAnswer                                     int32
		wantState, wantSession, wantFailure, wantEnvelope string
		published                                         bool
	}{
		{
			name: "the listener kept it for the role (its 202)", role: apitest.UnstartedRole,
			wantState: model.DeliveryStateQueued, wantEnvelope: "kept-", published: true,
		},
		{
			name: "the listener kept it for a role of another project than the issue", role: "legion-infra-infra-7347-reviewer",
			wantState: model.DeliveryStateQueued, wantEnvelope: "kept-", published: true,
		},
		{
			name: "the listener handed it to the role's stopped agent", role: apitest.HandedOffRole,
			wantState: model.DeliveryStateSent, wantSession: apitest.StoppedNewest, wantEnvelope: "handed-off-", published: true,
		},
		{
			name: "a live session claimed the role by the publish", role: apitest.UnstartedRole, publishAnswer: http.StatusOK,
			wantState: model.DeliveryStateSent, wantSession: "woken", wantEnvelope: "delivered-", published: true,
		},
		{
			name: "the listener kept nothing", role: apitest.UnstartedRole, publishAnswer: http.StatusNotFound,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role " + apitest.UnstartedRole, published: true,
		},
		{
			name: "control: its project not answering, a role of another issue", role: "legion-test-test-2-planner", notAnswering: true,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role legion-test-test-2-planner",
		},
		{
			name: "its project not answering, a role of the post's own issue", role: apitest.HandedOffRole, notAnswering: true,
			wantState: model.DeliveryStateQueued, wantEnvelope: "kept-", published: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			listener.NotAnswering.Store(tc.notAnswering)
			listener.PublishAnswer.Store(tc.publishAnswer)
			handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unheld role", "before")
			roleTarget := "role:" + tc.role
			envelopeLike := func(envelope *string, prefix string) bool {
				if prefix == "" {
					return envelope == nil
				}
				return envelope != nil && strings.HasPrefix(*envelope, prefix)
			}

			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
			}, "alice")
			if got := message.Deliveries; len(got) != 1 || got[0].State != tc.wantState || got[0].SessionID != tc.wantSession ||
				core.DerefForTest(got[0].Error) != tc.wantFailure || !envelopeLike(got[0].EnvelopeID, tc.wantEnvelope) {
				t.Fatalf("the role message's deliveries = %#v, want one %s attempt to %q failing %q with an envelope %q",
					got, tc.wantState, tc.wantSession, tc.wantFailure, tc.wantEnvelope)
			}
			if state, session := messageReceipt(t, database, message.ID); state != tc.wantState || session != tc.wantSession {
				t.Fatalf("the role message's receipt names %s to %q, want %s to %q", state, session, tc.wantState, tc.wantSession)
			}

			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "[@role](dispatch://role/" + tc.role + ") can you explain this?", "delivery": "btw",
			}))
			settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != tc.wantState || core.DerefForTest(settled[0].SessionID) != tc.wantSession ||
				core.DerefForTest(settled[0].Error) != tc.wantFailure || !envelopeLike(settled[0].EnvelopeID, tc.wantEnvelope) {
				t.Fatalf("the role mention's attempts = %#v, want one %s attempt to %q failing %q with an envelope %q",
					settled, tc.wantState, tc.wantSession, tc.wantFailure, tc.wantEnvelope)
			}
			if row, want := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1),
				tc.wantState+"/"+tc.wantFailure+"//"+tc.wantSession; row != want {
				t.Fatalf("the role mention's attempt row = %q, want %q", row, want)
			}

			type wantPublish struct{ key, expectsReply, mode, postKind, postID string }
			var wants []wantPublish
			if tc.published {
				wants = append(wants, wantPublish{key: model.CommentMentionIdempotencyKey(message.ID, roleTarget, "aside", 1), expectsReply: "optional", mode: "aside", postKind: "comment", postID: message.ID})
			}
			if tc.published {
				wants = append(wants, wantPublish{key: model.CommentMentionIdempotencyKey(comment.ID, roleTarget, "btw", 1), expectsReply: "required", mode: "btw", postKind: "comment", postID: comment.ID})
			}
			published := listener.Published()
			if len(published) != len(wants) {
				t.Fatalf("listener publishes = %#v, want %d: %+v", published, len(wants), wants)
			}
			for i, want := range wants {
				got := published[i]
				if got["topic"] != subjectnamestest.RoleTopic(tc.role) || got["keep"] != true || got["source"] != "dispatch" ||
					got["idempotency_key"] != want.key || got["expects_reply"] != want.expectsReply {
					t.Fatalf("publish %d = %#v, want it on the role's topic, kept, from dispatch, under %q expecting %q",
						i, got, want.key, want.expectsReply)
				}
				if _, named := got["target_session"]; named {
					t.Fatalf("publish %d = %#v, want it to name no session", i, got)
				}
				if post, _ := got["dispatch_post"].(map[string]any); post["kind"] != want.postKind || post["id"] != want.postID {
					t.Fatalf("publish %d names the post %#v, want the %s %s it delivers", i, got["dispatch_post"], want.postKind, want.postID)
				}
				var frame struct {
					Delivery struct {
						Attempt int    `json:"attempt"`
						Mode    string `json:"mode"`
					} `json:"delivery"`
				}
				payload, _ := got["payload"].(string)
				if err := json.Unmarshal([]byte(payload), &frame); err != nil || frame.Delivery.Attempt != 1 ||
					frame.Delivery.Mode != want.mode {
					t.Fatalf("publish %d's payload = %q (%v), want the delivery frame of attempt 1 in %s", i, payload, err, want.mode)
				}
			}
			if sent := listener.Sent(); len(sent) != 0 {
				t.Fatalf("listener sends = %v, want none", sent)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFirstHolderOfARoleMayReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder, intruder, successor = "first-reviewer", "intruder", "successor-reviewer"
	listener := apitest.NewStoppedAgentListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unheld role reply", "before")
	roleTarget := "role:" + apitest.UnstartedRole

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != "" {
		t.Fatalf("the role message's deliveries = %#v, want one queued attempt naming no session", got)
	}
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": roleTarget}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one queued attempt naming no session", settled)
	}
	replyToMention := func(sessionID string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
			"actor": map[string]any{"kind": "session", "id": sessionID}, "attempt": 1, "target": roleTarget,
			"body": "Answered by " + sessionID + ".",
		})
	}
	messageSession := func() string { return messageAttemptSession(t, database, message.ID) }
	forbidden := func(name string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
			t.Fatalf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", name, response.Code, response.Body.String())
		}
	}
	listener.RoleHolder.Store(new(holder))

	forbidden("the intruder's reply to the message", apitest.ReplyAs(t, handler, message.ID, intruder, "Not mine."))
	forbidden("the intruder's reply to the mention", replyToMention(intruder))
	if session := messageSession(); session != "" {
		t.Fatalf("the message's attempt names %q after a refused reply, want no session", session)
	}

	listener.RolesDown.Store(true)
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": apitest.ReplyAs(t, handler, message.ID, holder, "Retry me."),
		"the mention": replyToMention(holder),
	} {
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("the holder's reply to %s while the listener is down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE",
				name, response.Code, response.Body.String())
		}
	}
	listener.RolesDown.Store(false)

	apitest.AssertAnswered(t, "the holder's reply to the message", apitest.ReplyAs(t, handler, message.ID, holder, "I hold it now."), message.ID)
	if answered := replyToMention(holder); answered.Code != http.StatusCreated {
		t.Fatalf("the holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the holder's reply, want %s", session, holder)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasPrefix(row, "sent//") ||
		!strings.HasSuffix(row, "/"+holder) || row == "sent///"+holder {
		t.Fatalf("the mention's attempt row = %q, want it sent, answered and pinned to %s", row, holder)
	}
	var answer *core.ShapedMessageForTest
	for _, row := range issueMessageRows(t, handler, issue.Key) {
		if row.Message.ID != message.ID {
			continue
		}
		if got := row.Message.Deliveries; len(got) != 1 || got[0].SessionID != holder || got[0].ReplyID == nil {
			t.Fatalf("the listed message's deliveries = %#v, want its attempt answered by %s", got, holder)
		}
		for i := range row.Replies {
			if reply := &row.Replies[i]; reply.InReplyTo != nil && *reply.InReplyTo == message.ID && reply.Author.ID == holder {
				answer = reply
			}
		}
	}
	if answer == nil || answer.Body != "I hold it now." {
		t.Fatalf("the listed message's thread carries %#v, want the holder's reply", answer)
	}

	listener.RoleHolder.Store(new(successor))
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": apitest.ReplyAs(t, handler, message.ID, successor, "Me too."),
		"the mention": replyToMention(successor),
	} {
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `"id":"`+holder+`"`) ||
			strings.Contains(body, "Me too.") || strings.Contains(body, "Answered by "+successor) {
			t.Fatalf("the successor's reply to %s: status=%d body=%s, want 200 with the holder's stored answer", name, response.Code, body)
		}
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the successor's reply, want %s", session, holder)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasSuffix(row, "/"+holder) {
		t.Fatalf("the mention's attempt row = %q after the successor's reply, want it still pinned to %s", row, holder)
	}
	for _, row := range issueMessageRows(t, handler, issue.Key) {
		for i := range row.Replies {
			if row.Replies[i].Author.ID == successor {
				t.Fatalf("the issue's messages carry a reply by %s: %#v, want none stored", successor, row.Replies[i])
			}
		}
	}
}

// The listener keeps a role message and a role mention for the role's first holder, so each
// attempt reads queued, names no session, and holds the relay's queued receipt. The holder's reply
// pins the holder on the attempt and moves it to sent in its own transaction, so that transaction
// commits the attempt's sent receipt naming the holder, with the actor a reply's receipt of a
// pending attempt carries: the post's author (alice). The outbox writes the link delivered_to under
// that receipt, but for an attempt that the holder refused before: there the answer itself wrote it.
func TestAHoldersReplyToWhatWasKeptForItsRoleCommitsTheSentReceiptNamingIt(t *testing.T) {
	t.Parallel()
	const holder = "first-reviewer"
	listener := apitest.NewStoppedAgentListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Kept role reply receipt", "before")
	roleTarget := "role:" + apitest.UnstartedRole

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != "" {
		t.Fatalf("the role message's deliveries = %#v, want one queued attempt naming no session", got)
	}
	keptMention := func(body string) string {
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body": body, "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
		}))
		if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
			settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
			t.Fatalf("the role mention's attempts = %#v, want one queued attempt naming no session", settled)
		}
		return comment.ID
	}
	mention, refusedMention := keptMention("Can the reviewer explain this?"), keptMention("Can the reviewer take this?")
	listener.RoleHolder.Store(new(holder))
	kept := replyReceipt{state: model.DeliveryStateQueued, actor: "user:alice"}
	reply := func(t *testing.T, commentID string, status int, answer map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		answer["actor"], answer["attempt"], answer["target"] = map[string]any{"kind": "session", "id": holder}, 1, roleTarget
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/reply", answer)
		if response.Code != status {
			t.Fatalf("the holder's reply %v to the mention: status=%d body=%s, want %d", answer, response.Code, response.Body.String(), status)
		}
		return response
	}
	requireOneLink := func(t *testing.T, postID, cause string) {
		t.Helper()
		apitest.AwaitPublished(t, database, postID)
		var links string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(t.to_id || ' by ' || e.type, ', ' order by t.seq), '')
			from graph_tuples t left join events e on e.id = t.source_event
			where t.from_kind = 'comment' and t.from_id = $1 and t.kind = 'delivered_to' and t.to_kind = 'session'`, postID).Scan(&links); err != nil {
			t.Fatalf("read the links of %s: %v", postID, err)
		}
		if want := holder + " by " + cause; links != want {
			t.Fatalf("the links from %s to sessions are %q, want %q", postID, links, want)
		}
	}

	t.Run("the message", func(t *testing.T) {
		answered := apitest.ReplyAs(t, handler, message.ID, holder, "I hold it now.")
		apitest.AssertAnswered(t, "the holder's reply to the message", answered, message.ID)
		reply := apitest.DecodeBody[model.Message](t, answered).ID
		requireReplyReceipts(t, database, message.ID, reply, kept, replyReceipt{
			state: model.DeliveryStateSent, sessionID: holder, replyID: reply, actor: "user:alice", inReplyCommit: true,
		})
		requireOneLink(t, message.ID, "comment.delivery")
	})
	t.Run("the mention", func(t *testing.T) {
		answer := apitest.DecodeBody[roleRouteCommentReply](t, reply(t, mention, http.StatusCreated, map[string]any{"body": "I hold it now."})).ID
		requireReplyReceipts(t, database, mention, answer, kept, replyReceipt{
			state: model.DeliveryStateSent, sessionID: holder, replyID: answer, actor: "user:alice", inReplyCommit: true,
		})
		requireOneLink(t, mention, "comment.delivery")
	})
	t.Run("the mention that the holder refused first", func(t *testing.T) {
		reply(t, refusedMention, http.StatusOK, map[string]any{"error": "No active model."})
		answer := apitest.DecodeBody[roleRouteCommentReply](t, reply(t, refusedMention, http.StatusCreated, map[string]any{"body": "I can now."})).ID
		requireReplyReceipts(t, database, refusedMention, answer, kept,
			replyReceipt{state: "failed", sessionID: holder, actor: "session:" + holder},
			replyReceipt{state: model.DeliveryStateSent, sessionID: holder, replyID: answer, actor: "user:alice", inReplyCommit: true})
		requireOneLink(t, refusedMention, "comment.answered")
	})
}

func TestAnUnresponsiveHolderOfARoleMayNotReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder = "stalled-reviewer"
	listener := apitest.NewStoppedAgentListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unresponsive holder reply", "before")
	roleTarget := "role:" + apitest.UnstartedRole

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != "" {
		t.Fatalf("the role message's deliveries = %#v, want one queued attempt naming no session", got)
	}
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": roleTarget}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one queued attempt naming no session", settled)
	}
	replyToMention := func(body string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
			"actor": map[string]any{"kind": "session", "id": holder}, "attempt": 1, "target": roleTarget, "body": body,
		})
	}
	messageSession := func() string { return messageAttemptSession(t, database, message.ID) }
	listener.RoleHolder.Store(new(holder))
	listener.HolderUnresponsive.Store(true)

	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": apitest.ReplyAs(t, handler, message.ID, holder, "Stalled, but here."),
		"the mention": replyToMention("Stalled, but here."),
	} {
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
			t.Fatalf("the unresponsive holder's reply to %s: status=%d body=%s, want 403 REPLY_FORBIDDEN",
				name, response.Code, response.Body.String())
		}
	}
	if session := messageSession(); session != "" {
		t.Fatalf("the message's attempt names %q after the unresponsive holder's reply, want no session", session)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateQueued+"///" {
		t.Fatalf("the mention's attempt row = %q after the unresponsive holder's reply, want queued with no session", row)
	}

	listener.HolderUnresponsive.Store(false)
	apitest.AssertAnswered(t, "the live holder's reply to the message", apitest.ReplyAs(t, handler, message.ID, holder, "Live now."), message.ID)
	if answered := replyToMention("Live now."); answered.Code != http.StatusCreated {
		t.Fatalf("the live holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the live holder's reply, want %s", session, holder)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasSuffix(row, "/"+holder) {
		t.Fatalf("the mention's attempt row = %q after the live holder's reply, want it pinned to %s", row, holder)
	}
}
