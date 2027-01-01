//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An unpinned message route and an unrelated session do not authorize a reply.
// A failed unpinned mention is refused too; a pending mention's committed
// intent permits its addressee to reply before the relay runs.
func TestUnpinnedSessionRoutesDoNotAuthorizeDeliveryReplies(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_access_addressed", "ses_access_other"

	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			rig := testserver.NewRoleRouteRepliesPending(t)
			message := rig.PendingDirect(t, addressed, "Private direct message")
			comment := rig.PendingMention(t, "session:"+addressed, "Private mentioned comment")
			if state == "failed" {
				for _, row := range []struct{ query, id string }{
					{`update comment_deliveries set state = 'failed', error = 'listener unavailable' where comment_id = $1 and attempt = 1`, message.ID},
					{`update comment_deliveries set state = 'failed', error = 'listener unavailable' where comment_id = $1 and attempt = 1`, comment.ID},
				} {
					if tag, err := rig.Database.Pool.Exec(t.Context(), row.query, row.id); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("mark %s attempt failed: rows=%d err=%v", row.id, tag.RowsAffected(), err)
					}
				}
			} else {
				testserver.RemoveMessageIntent(t, rig, message.ID)
			}
			for _, version := range []string{"v1", "v2"} {
				for _, kind := range []string{"body", "error"} {
					for _, session := range []string{addressed, other} {
						payload := map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, kind: "answer"}
						messagePath := "/api/" + version + "/messages/" + message.ID + "/reply"
						commentPath := "/api/" + version + "/comments/" + comment.ID + "/reply"
						if version == "v2" {
							messagePath = "/api/v2/comments/" + message.ID + "/replies"
							commentPath = "/api/v2/comments/" + comment.ID + "/replies"
						}
						apitest.ReplyRefused(t, fmt.Sprintf("%s %s message callback by %s", version, kind, session), apitest.BearerRequest(t, rig.Handler, http.MethodPost, messagePath, payload))
						if state != "pending" || session != addressed {
							apitest.ReplyRefused(t, fmt.Sprintf("%s %s mention callback by %s", version, kind, session), apitest.BearerRequest(t, rig.Handler, http.MethodPost, commentPath, payload))
						}
					}
				}
			}
			if session, gotState, reply := rig.MessageAttempt(t, message); session != "" || gotState != state || reply != nil {
				t.Fatalf("message after refusals = session %q state %q reply %v", session, gotState, reply)
			}
			if session, gotState, reply := rig.CommentAttempt(t, comment); session != nil || gotState != state || reply != nil {
				t.Fatalf("mention after refusals = session %v state %q reply %v", session, gotState, reply)
			}
			for _, row := range []struct{ query, id string }{
				{`update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, message.ID},
				{`update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, comment.ID},
			} {
				if _, err := rig.Database.Pool.Exec(t.Context(), row.query, row.id, other); err != nil {
					t.Fatal(err)
				}
			}
			apitest.ReplyRefused(t, "the route's session when the message names another", rig.ReplyMessage(t, message, addressed, map[string]any{"body": "not mine"}, false))
			apitest.ReplyRefused(t, "the route's session when the mention names another", rig.ReplyComment(t, comment, addressed, map[string]any{"body": "not mine"}))

			if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, message.ID, addressed); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, comment.ID, addressed); err != nil {
				t.Fatal(err)
			}
			for what, response := range map[string]int{
				"message": rig.ReplyMessage(t, message, addressed, map[string]any{"body": "the message answer"}, false).Code,
				"mention": rig.ReplyComment(t, comment, addressed, map[string]any{"body": "the mention answer"}).Code,
			} {
				if response != http.StatusCreated {
					t.Fatalf("pinned %s reply = %d, want 201", what, response)
				}
			}
			if _, gotState, reply := rig.MessageAttempt(t, message); gotState != "sent" || reply == nil {
				t.Fatalf("pinned message after reply = state %q reply %v", gotState, reply)
			}
			if _, gotState, reply := rig.CommentAttempt(t, comment); gotState != "sent" || reply == nil {
				t.Fatalf("pinned mention after reply = state %q reply %v", gotState, reply)
			}
		})
	}
}

// Both acceptance routes use the same ownership test. A second v2 accept
// discloses no body of the accepted row, and while the row names no session it
// is refused as the first accept of such a row is.
func TestUnpinnedSessionRouteDoesNotAuthorizeAcceptanceOrItsReplay(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_access_accept", "ses_access_accept_other"
	rig := testserver.NewRoleRouteRepliesPending(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			message := rig.PendingDirect(t, addressed, "Take this as your turn")
			testserver.RemoveMessageIntent(t, rig, message.ID)
			path := "/api/v1/messages/" + message.ID + "/deliveries/1/accept"
			method := http.MethodPost
			if version == "v2" {
				path = "/api/v2/comments/" + message.ID + "/deliveries/1/state"
				method = http.MethodPut
			}
			accept := func(session string) {
				t.Helper()
				body := map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
				if version == "v2" {
					body["state"] = "accepted"
				}
				response := apitest.BearerRequest(t, rig.Handler, method, path, body)
				if response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "ACCEPT_FORBIDDEN" {
					t.Fatalf("unpinned %s accept by %s: %d %s, want 403 ACCEPT_FORBIDDEN", version, session, response.Code, response.Body.String())
				}
			}
			accept(addressed)
			accept(other)
			if events := apitest.AcceptedEvents(t, rig.Database, message.ID); len(events) != 0 {
				t.Fatalf("refused accepts wrote events: %v", events)
			}
			failed := rig.PendingDirect(t, addressed, "A failed delivery")
			if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set state = 'failed', error = 'listener unavailable' where comment_id = $1 and attempt = 1`, failed.ID); err != nil {
				t.Fatal(err)
			}
			failedPath := "/api/v1/messages/" + failed.ID + "/deliveries/1/accept"
			failedBody := map[string]any{"actor": map[string]any{"kind": "session", "id": addressed}}
			if version == "v2" {
				failedPath = "/api/v2/comments/" + failed.ID + "/deliveries/1/state"
				failedBody["state"] = "accepted"
			}
			refused := apitest.BearerRequest(t, rig.Handler, method, failedPath, failedBody)
			if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "ACCEPT_FORBIDDEN" {
				t.Fatalf("unpinned failed %s accept: %d %s, want 403 ACCEPT_FORBIDDEN", version, refused.Code, refused.Body.String())
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, failed.ID, addressed); err != nil {
				t.Fatal(err)
			}
			refused = apitest.BearerRequest(t, rig.Handler, method, failedPath, failedBody)
			if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ACCEPT_FAILED" {
				t.Fatalf("pinned failed %s accept: %d %s, want 409 ACCEPT_FAILED", version, refused.Code, refused.Body.String())
			}
			if events := apitest.AcceptedEvents(t, rig.Database, failed.ID); len(events) != 0 {
				t.Fatalf("failed attempt wrote acceptance events: %v", events)
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, message.ID, addressed); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"actor": map[string]any{"kind": "session", "id": addressed}}
			if version == "v2" {
				body["state"] = "accepted"
			}
			response := apitest.BearerRequest(t, rig.Handler, method, path, body)
			if response.Code != http.StatusOK || apitest.DecodeBody[apitest.AcceptedAttempt](t, response).Body != "Take this as your turn" {
				t.Fatalf("pinned %s accept: %d %s, want 200 and stored body", version, response.Code, response.Body.String())
			}
			if len(apitest.AcceptedEvents(t, rig.Database, message.ID)) != 1 {
				t.Fatal("pinned accept did not write exactly one acceptance event")
			}
			if version == "v2" {
				repeated := apitest.BearerRequest(t, rig.Handler, method, path, body)
				if repeated.Code != http.StatusConflict || apitest.ResponseCode(t, repeated) != "ACCEPT_ALREADY_ACCEPTED" ||
					strings.Contains(repeated.Body.String(), "Take this as your turn") {
					t.Fatalf("pinned second v2 accept: %d %s, want 409 ACCEPT_ALREADY_ACCEPTED without the stored body", repeated.Code, repeated.Body.String())
				}
				if len(apitest.AcceptedEvents(t, rig.Database, message.ID)) != 1 {
					t.Fatal("pinned second v2 accept changed acceptance events")
				}
				if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = null where comment_id = $1 and attempt = 1`, message.ID); err != nil {
					t.Fatal(err)
				}
				accept(addressed)
				if len(apitest.AcceptedEvents(t, rig.Database, message.ID)) != 1 {
					t.Fatal("refused second v2 accept changed acceptance events")
				}
			}
		})
	}
}

// A broker credential proves its session; its actor cannot name a different
// session. A shared token makes only the body's claim, and the ownership test
// must still refuse that claim while the attempt has no session.
func TestUnpinnedReplyDoesNotExpandProvenOrSharedActorAccess(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_access_proven", "ses_access_proven_other"
	listener := apitest.NewRoleRouteListener(t)
	brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	rig := &testserver.RoleRouteReplies{Listener: listener, Handler: brokered.Handler, Database: brokered.Database}
	message := rig.PendingDirect(t, addressed, "A message for the named session")
	testserver.RemoveMessageIntent(t, rig, message.ID)
	caller := testserver.NewBrokerCaller(t)
	const token = "reply-access-proven-token"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = addressed
	brokered.Broker.Says(token, answer)
	path := "/api/v1/messages/" + message.ID + "/reply"
	body := map[string]any{"attempt": 1, "body": "answer", "actor": map[string]any{"kind": "session", "id": addressed}}
	apitest.ReplyRefused(t, "the proven target before the attempt names it", brokered.Serve(caller.Presenting(t, http.MethodPost, path, token, body)))
	body["actor"] = map[string]any{"kind": "session", "id": other}
	mismatch := brokered.Serve(caller.Presenting(t, http.MethodPost, path, token, body))
	if mismatch.Code != http.StatusForbidden || apitest.ResponseCode(t, mismatch) != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("proven credential naming another actor: %d %s", mismatch.Code, mismatch.Body.String())
	}
	body["actor"] = map[string]any{"kind": "session", "id": addressed}
	apitest.ReplyRefused(t, "the shared token claiming the unpinned target", apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body))
	if _, err := rig.Database.Pool.Exec(t.Context(), `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1`, message.ID, addressed); err != nil {
		t.Fatal(err)
	}
	response := brokered.Serve(caller.Presenting(t, http.MethodPost, path, token, body))
	if response.Code != http.StatusCreated {
		t.Fatalf("the proven session's reply after pinning: %d %s, want 201", response.Code, response.Body.String())
	}
	if got := apitest.DecodeBody[apitest.RoleRouteMessageReply](t, response); got.Author.Kind != "session" || got.Author.ID != addressed || !got.Author.Proven {
		t.Fatalf("stored reply actor = %+v, want the proven session %s", got.Author, addressed)
	}
}

// An unpinned role route is different: the listener's live-holder verdict,
// not a session spelled in the route, authorizes its current holder.
func TestUnpinnedRoleRouteStillAcceptsTheLiveHoldersReply(t *testing.T) {
	t.Parallel()
	const role, holder, other = "access-role", "ses_access_role_holder", "ses_access_role_other"
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			rig := testserver.NewRoleRouteRepliesPending(t)
			rig.Listener.Claim(role, holder, true)
			comment := rig.PendingMention(t, "role:"+role, "A role's mention")
			message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
				"body": "A role's message", "target": "role:" + role, "delivery": "steer",
			}, "alice")
			if session, gotState, _ := rig.MessageAttempt(t, message); session != "" || gotState != model.DeliveryStatePending {
				t.Fatalf("role message before reply = session %q state %q, want unpinned pending", session, gotState)
			}
			if state == "failed" {
				for _, row := range []struct{ query, id string }{
					{`update comment_deliveries set state = 'failed', error = 'listener unavailable' where comment_id = $1 and attempt = 1`, message.ID},
					{`update comment_deliveries set state = 'failed', error = 'listener unavailable' where comment_id = $1 and attempt = 1`, comment.ID},
				} {
					if tag, err := rig.Database.Pool.Exec(t.Context(), row.query, row.id); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("mark role attempt %s failed: rows=%d err=%v", row.id, tag.RowsAffected(), err)
					}
				}
			}
			apitest.ReplyRefused(t, "another session's role message reply", rig.ReplyMessage(t, message, other, map[string]any{"body": "not mine"}, false))
			apitest.ReplyRefused(t, "another session's role mention reply", rig.ReplyComment(t, comment, other, map[string]any{"body": "not mine"}))
			if response := rig.ReplyMessage(t, message, holder, map[string]any{"body": "the holder's reply"}, false); response.Code != http.StatusCreated {
				t.Fatalf("live holder's message reply: %d %s", response.Code, response.Body.String())
			}
			if response := rig.ReplyComment(t, comment, holder, map[string]any{"body": "the holder's reply"}); response.Code != http.StatusCreated {
				t.Fatalf("live holder's mention reply: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

// The relay pins before the send, so refusing an unpinned route does not
// refuse the recipient of a frame delivered before the send's receipt.
func TestMentionReplyDuringSendUsesTheRelaysPin(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, listenerState := apitest.NewMentionListenerOn(t, clock.Now)
	landed, release := listenerState.HoldAnswer("s1")
	defer release()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clock, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply before receipt", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Please answer.", "delivery": "steer",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testwait.Receive(t, "the mention reaching s1 before its receipt", landed)
	rig := &testserver.RoleRouteReplies{Handler: handler, Database: database}
	if session, state, reply := rig.CommentAttempt(t, comment); session == nil || *session != "s1" || state != "pending" || reply != nil {
		t.Fatalf("attempt while the receipt is held = session %v state %q reply %v, want s1 pinned, pending and unanswered", session, state, reply)
	}
	if response := rig.ReplyComment(t, comment, "s1", map[string]any{"body": "Answered before receipt."}); response.Code != http.StatusCreated {
		t.Fatalf("reply before receipt: %d %s, want 201", response.Code, response.Body.String())
	}
	release()
}

// A credential that does not read a private project - the token scoped to another project, or the
// shared token, which lists none - is answered by the sight gate as for a post nobody holds,
// before either reply route reads the attempt (sightPath), except where the project check holds a
// project-scoped token's write first: the comment route's PROJECT_SCOPE. A credential that reads
// the project reaches the attempt checks, which must not make the message answerable merely because
// its route names the token's session, nor let another session answer the mention.
func TestUnpinnedPrivateProjectRepliesDoNotUseTheirRouteAsAuthority(t *testing.T) {
	t.Parallel()
	const otherSession, otherToken = "ses_other_private", "a-token-of-another-session-naming-the-private-project"
	const nobodysPost = "6c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	listener := apitest.NewRoleRouteListener(t)
	private := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	other := apitest.LiveNamedToken(private.Caller.Jkt)
	other.Session, other.Projects = otherSession, []string{apitest.PrivateTestProject}
	private.Broker.Says(otherToken, other)
	issue := private.Issue(t, apitest.PrivateTestProject, "A private delivery", nil)
	private.MakePrivate(t)
	message := apitest.CreateIssueMessage(t, private.Handler, issue, map[string]any{
		"body": "A private message", "target": "session:" + apitest.BrokerTestSession, "delivery": "steer",
	}, apitest.BrokerTestPerson)
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, private.Handler, issue, map[string]any{
		"body": "A private mention", "delivery": "steer",
		"mentions": []map[string]any{{"target": "session:" + apitest.BrokerTestSession}},
	}))
	rig := &testserver.RoleRouteReplies{Handler: private.Handler, Database: private.Database}
	testserver.RemoveMessageIntent(t, rig, message.ID)
	if session, state, reply := rig.MessageAttempt(t, message); session != "" || state != "pending" || reply != nil {
		t.Fatalf("private message attempt = session %q state %q reply %v, want unpinned pending", session, state, reply)
	}
	if session, state, reply := rig.CommentAttempt(t, comment); session != nil || state != "pending" || reply != nil {
		t.Fatalf("private mention attempt = session %v state %q reply %v, want unpinned pending", session, state, reply)
	}
	body := map[string]any{"attempt": 1, "body": "answer", "actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}}
	otherBody := map[string]any{"attempt": 1, "body": "answer", "actor": map[string]any{"kind": "session", "id": otherSession}}
	messagePath := "/api/v1/messages/" + message.ID + "/reply"
	commentPath := "/api/v1/comments/" + comment.ID + "/reply"
	answeredAsMissing := func(what, code, path, id string, send func(path string) *httptest.ResponseRecorder) {
		t.Helper()
		hidden, missing := send(path), send(strings.Replace(path, id, nobodysPost, 1))
		if hidden.Code != http.StatusNotFound || apitest.ResponseCode(t, hidden) != code {
			t.Fatalf("%s: status=%d body=%s, want the sight gate's 404 %s", what, hidden.Code, hidden.Body.String(), code)
		}
		if differences := apitest.AnswerDifferences(hidden, missing, strings.NewReplacer(nobodysPost, id)); len(differences) > 0 {
			t.Fatalf("%s and the same reply to a post nobody holds: %s", what, strings.Join(differences, "; "))
		}
	}
	answeredAsMissing("the other project's proven session replying to an unpinned private message", "MESSAGE_NOT_FOUND", messagePath, message.ID,
		func(path string) *httptest.ResponseRecorder {
			return private.Send(t, apitest.ScopedToken, http.MethodPost, path, body)
		})
	answeredAsMissing("the shared token claiming the unpinned private message's session", "MESSAGE_NOT_FOUND", messagePath, message.ID,
		func(path string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, private.Handler, http.MethodPost, path, body)
		})
	apitest.ReplyRefused(t, "the private project's proven session, named by the unpinned private message's route",
		private.Send(t, apitest.NamingToken, http.MethodPost, messagePath, body))
	scopedComment := private.Send(t, apitest.ScopedToken, http.MethodPost, commentPath, body)
	if scopedComment.Code != http.StatusForbidden || apitest.ResponseCode(t, scopedComment) != "PROJECT_SCOPE" {
		t.Fatalf("the other project's token replying to the private comment: %d %s, want 403 PROJECT_SCOPE", scopedComment.Code, scopedComment.Body.String())
	}
	answeredAsMissing("the shared token claiming another session's reply to the unpinned private mention", "COMMENT_NOT_FOUND", commentPath, comment.ID,
		func(path string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, private.Handler, http.MethodPost, path, otherBody)
		})
	apitest.ReplyRefused(t, "another session's token naming the private project, replying to the unpinned private mention",
		private.Send(t, otherToken, http.MethodPost, commentPath, otherBody))
	if _, state, reply := rig.MessageAttempt(t, message); state != "pending" || reply != nil {
		t.Fatalf("private message after the refusals = state %q reply %v", state, reply)
	}
	if _, state, reply := rig.CommentAttempt(t, comment); state != "pending" || reply != nil {
		t.Fatalf("private mention after the refusals = state %q reply %v", state, reply)
	}
}

// The session named in a mention intent may answer before its relay runs. A role
// mention instead names the holder its relay reached; an unrelated session may
// answer neither attempt, also one whose id is the role's name.
func TestMentionIntentAddresseeAndReachedRoleHolderMayReply(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_intent_addressed", "ses_intent_other"
	t.Run("session before relay", func(t *testing.T) {
		rig := testserver.NewRoleRouteRepliesPending(t)
		comment := rig.PendingMention(t, "session:"+addressed, "Please answer.")
		apitest.ReplyRefused(t, "another session before the relay", rig.ReplyComment(t, comment, other, map[string]any{"body": "not mine"}))
		response := rig.ReplyComment(t, comment, addressed, map[string]any{"body": "my answer"})
		if response.Code != http.StatusCreated {
			t.Fatalf("intent addressee's reply before the relay: %d %s, want 201", response.Code, response.Body.String())
		}
		if session, _, _ := rig.CommentAttempt(t, comment); session == nil || *session != addressed {
			t.Fatalf("the answered attempt names %v, want %s", session, addressed)
		}
		if replay := rig.ReplyComment(t, comment, addressed, map[string]any{"body": "my answer"}); replay.Code != http.StatusOK {
			t.Fatalf("the addressee's replay: %d %s, want 200", replay.Code, replay.Body.String())
		}
		apitest.ReplyRefused(t, "another session after the reply", rig.ReplyComment(t, comment, other, map[string]any{"body": "not mine"}))
	})
	t.Run("reached role holder", func(t *testing.T) {
		rig := testserver.NewRoleRouteReplies(t)
		const role = "intent-reply-role"
		rig.Listener.Claim(role, addressed, true)
		comment := rig.Mention(t, role, addressed, "Please answer the role.")
		apitest.ReplyRefused(t, "another session after the role send", rig.ReplyComment(t, comment, other, map[string]any{"body": "not mine"}))
		response := rig.ReplyComment(t, comment, addressed, map[string]any{"body": "the holder's answer"})
		if response.Code != http.StatusCreated {
			t.Fatalf("reached role holder's reply: %d %s, want 201", response.Code, response.Body.String())
		}
	})
	t.Run("session of the role's name before the relay", func(t *testing.T) {
		const name = "intent-reply-name"
		rig := testserver.NewRoleRouteRepliesPending(t)
		rig.Listener.Claim(name, addressed, true)
		comment := rig.PendingMention(t, "role:"+name, "Please answer the role.")
		message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
			"body": "A message to the role.", "target": "role:" + name, "delivery": "steer",
		}, "alice")
		for _, kind := range []string{"body", "error"} {
			apitest.ReplyRefused(t, "the namesake's "+kind+" on the mention", rig.ReplyComment(t, comment, name, map[string]any{kind: "not mine"}))
			apitest.ReplyRefused(t, "the namesake's "+kind+" on the message", rig.ReplyMessage(t, message, name, map[string]any{kind: "not mine"}, false))
		}
		for path, body := range map[string]map[string]any{
			"/api/v2/comments/" + comment.ID + "/deliveries/1/state": {"state": "accepted"},
			"/api/v2/comments/" + message.ID + "/deliveries/1/state": {"state": "accepted"},
		} {
			body["actor"] = map[string]any{"kind": "session", "id": name}
			if take := apitest.BearerRequest(t, rig.Handler, http.MethodPut, path, body); take.Code != http.StatusForbidden || apitest.ResponseCode(t, take) != "ACCEPT_FORBIDDEN" {
				t.Errorf("the namesake's take at %s: %d %s, want 403 ACCEPT_FORBIDDEN", path, take.Code, take.Body.String())
			}
		}
		if session, state, reply := rig.CommentAttempt(t, comment); session != nil || state != "pending" || reply != nil {
			t.Errorf("the role's mention after the refusals = session %v state %q reply %v, want it pending with no session", session, state, reply)
		}
		if session, state, reply := rig.MessageAttempt(t, message); session != "" || state != "pending" || reply != nil {
			t.Errorf("the role's message after the refusals = session %q state %q reply %v, want it pending with no session", session, state, reply)
		}
		own := rig.PendingMention(t, "session:"+name, "Please answer yourself.")
		if response := rig.ReplyComment(t, own, name, map[string]any{"body": "my answer"}); response.Code != http.StatusCreated {
			t.Errorf("the session's answer to its own mention: %d %s, want 201", response.Code, response.Body.String())
		}
		turn := rig.PendingDirect(t, name, "Take this yourself.")
		if response := apitest.AcceptDelivery(t, rig.Handler, turn.ID, 1, name); response.Code != http.StatusOK {
			t.Errorf("the session's take of its own message: %d %s, want 200", response.Code, response.Body.String())
		}
	})
}

func setMessageIntentAddressee(t *testing.T, rig *testserver.RoleRouteReplies, messageID, session string) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(t.Context(), `
		update delivery_intents set addressee = $2
		where post_kind = 'comment' and post_id = $1 and attempt = 1
	`, messageID, session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set attempt 1's intent addressee: rows=%d err=%v", tag.RowsAffected(), err)
	}
}

func TestAnUnpinnedMessageReplyRequiresItsOwnCommittedSessionIntent(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_intent_reply", "ses_other_reply"
	rig := testserver.NewRoleRouteRepliesPending(t)
	message := rig.PendingDirect(t, addressed, "Please answer.")
	if message.Target == nil || *message.Target != "session:"+addressed {
		t.Fatalf("route-only control: message target = %v, want the session making the reply", message.Target)
	}
	setMessageIntentAddressee(t, rig, message.ID, other)
	apitest.ReplyRefused(t, "the route's session when its intent names another",
		rig.ReplyMessage(t, message, addressed, map[string]any{"body": "Not mine."}, false))
	if session, state, reply := rig.MessageAttempt(t, message); session != "" || state != "pending" || reply != nil {
		t.Fatalf("refusal left session %q in state %q with reply %v, want the unpinned pending attempt", session, state, reply)
	}

	setMessageIntentAddressee(t, rig, message.ID, addressed)
	if response := rig.ReplyMessage(t, message, addressed, map[string]any{"body": "Answered."}, false); response.Code != http.StatusCreated {
		t.Fatalf("the exact intent addressee's reply before the relay: %d %s, want 201", response.Code, response.Body.String())
	}
	if session, state, reply := rig.MessageAttempt(t, message); session != addressed || state != "sent" || reply == nil {
		t.Fatalf("the answer left session %q in state %q with reply %v, want a sent attempt pinned to %s", session, state, reply, addressed)
	}
}

func TestAnUnpinnedMessageAcceptRequiresItsOwnCommittedSessionIntent(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_intent_accept", "ses_other_accept"
	const body = "Take this as your turn."
	rig := testserver.NewRoleRouteRepliesPending(t)

	t.Run("intent names another session", func(t *testing.T) {
		message := rig.PendingDirect(t, addressed, body)
		setMessageIntentAddressee(t, rig, message.ID, other)
		response := apitest.AcceptDelivery(t, rig.Handler, message.ID, 1, addressed)
		if response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "ACCEPT_FORBIDDEN" {
			t.Fatalf("accept with another session's intent: %d %s, want 403 ACCEPT_FORBIDDEN", response.Code, response.Body.String())
		}
		if session, state, _ := rig.MessageAttempt(t, message); session != "" || state != "pending" {
			t.Fatalf("refusal left session %q in state %q, want an unpinned pending attempt", session, state)
		}
		if events := apitest.AcceptedEvents(t, rig.Database, message.ID); len(events) != 0 {
			t.Fatalf("refused accept wrote %d acceptance events, want none", len(events))
		}
	})
	t.Run("intent names this session", func(t *testing.T) {
		message := rig.PendingDirect(t, addressed, body)
		response := apitest.AcceptDelivery(t, rig.Handler, message.ID, 1, addressed)
		if response.Code != http.StatusOK {
			t.Fatalf("accept with this session's intent: %d %s, want 200", response.Code, response.Body.String())
		}
		accepted := apitest.DecodeBody[apitest.AcceptedAttempt](t, response)
		if accepted.SessionID != addressed || accepted.Body != body || accepted.AcceptedAt == nil {
			t.Fatalf("accepted attempt = %#v, want an acceptance for %s returning %q", accepted, addressed, body)
		}
	})
}
