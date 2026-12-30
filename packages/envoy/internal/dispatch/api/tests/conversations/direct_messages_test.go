//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func directConversation(t *testing.T) (http.Handler, model.Message, func(body string) *httptest.ResponseRecorder, *[]map[string]any) {
	t.Helper()
	handler, _, root, reply, sent := testserver.DirectConversationFrom(t, "alice")
	return handler, root, reply, sent
}

// A session that answers a human's direct message and then has more to say posts that follow-up
// into the same conversation, threaded under its first reply, instead of being refused. A retry
// of either reply with the same text still posts nothing.
func TestSessionFollowUpToADirectMessageThreadsUnderItsFirstReply(t *testing.T) {
	t.Parallel()
	handler, root, reply, sent := directConversation(t)
	sendsAfterRoot := len(*sent)

	firstResponse := reply("On it.")
	if firstResponse.Code != http.StatusCreated {
		t.Fatalf("first reply: status=%d body=%s", firstResponse.Code, firstResponse.Body.String())
	}
	first := apitest.DecodeBody[model.Message](t, firstResponse)

	secondResponse := reply("Done: the dashboard is at /dash.")
	if secondResponse.Code != http.StatusCreated {
		t.Fatalf("follow-up reply: status=%d body=%s, want 201 with a new message", secondResponse.Code, secondResponse.Body.String())
	}
	second := apitest.DecodeBody[model.Message](t, secondResponse)
	if second.ID == first.ID || second.Body != "Done: the dashboard is at /dash." ||
		second.InReplyTo == nil || *second.InReplyTo != first.ID ||
		second.IssueKey != nil || second.Target == nil || *second.Target != "session:s1" {
		t.Fatalf("follow-up = %#v, want an issue-less reply to %s in session:s1's conversation", second, first.ID)
	}

	if retried := reply("Done: the dashboard is at /dash."); retried.Code != http.StatusOK ||
		apitest.DecodeBody[model.Message](t, retried).ID != second.ID {
		t.Fatalf("retried follow-up: status=%d body=%s, want 200 with %s", retried.Code, retried.Body.String(), second.ID)
	}
	if retried := reply("On it."); retried.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, retried).ID != first.ID {
		t.Fatalf("retried first reply: status=%d body=%s, want 200 with %s", retried.Code, retried.Body.String(), first.ID)
	}
	if len(*sent) != sendsAfterRoot {
		t.Fatalf("a session's own replies were delivered: %#v", (*sent)[sendsAfterRoot:])
	}

	conversation := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	if len(conversation) != 1 || conversation[0].Message.ID != root.ID {
		t.Fatalf("conversation = %#v, want the one direct message", conversation)
	}
	replies := conversation[0].Replies
	if len(replies) != 2 || replies[0].ID != first.ID || replies[1].ID != second.ID {
		t.Fatalf("replies = %#v, want [%s %s]", replies, first.ID, second.ID)
	}
	if attempt := conversation[0].Message.Deliveries[0]; attempt.ReplyID == nil || *attempt.ReplyID != first.ID {
		t.Fatalf("answered attempt = %#v, want it to keep naming the first reply", attempt)
	}
}

type replyResponse struct {
	model.Message
	Duplicate bool `json:"duplicate"`
}

// A follow-up is something the session asks for. Without ?follow_up=true an answered attempt
// answers with its stored reply and posts nothing, as the host's automatic BTW answer relies on,
// so a frame handed to the session twice cannot post a second answer. Whenever the route posts
// nothing and hands back a message the conversation already holds, it says so.
func TestAnsweredDeliveryPostsAFollowUpOnlyWhenAskedAndSaysWhenItPostedNothing(t *testing.T) {
	t.Parallel()
	handler, root, reply, _ := directConversation(t)
	unflagged := func(body string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": body,
		})
	}
	answered := unflagged("Automatic answer.")
	if answered.Code != http.StatusCreated {
		t.Fatalf("first answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	first := apitest.DecodeBody[replyResponse](t, answered)
	if first.Duplicate {
		t.Fatalf("first answer = %#v, want a fresh post", first)
	}

	again := unflagged("A second automatic answer to the same frame.")
	if got := apitest.DecodeBody[replyResponse](t, again); again.Code != http.StatusOK || got.ID != first.ID || !got.Duplicate {
		t.Fatalf("unflagged second answer: status=%d %#v, want 200 with the stored answer marked duplicate", again.Code, got)
	}

	followed := reply("And a follow-up.")
	followUp := apitest.DecodeBody[replyResponse](t, followed)
	if followed.Code != http.StatusCreated || followUp.Duplicate || followUp.InReplyTo == nil || *followUp.InReplyTo != first.ID {
		t.Fatalf("flagged follow-up: status=%d %#v, want 201 under %s", followed.Code, followUp, first.ID)
	}
	for body, want := range map[string]string{"Automatic answer.": first.ID, "And a follow-up.": followUp.ID} {
		resent := reply(body)
		if got := apitest.DecodeBody[replyResponse](t, resent); resent.Code != http.StatusOK || got.ID != want || !got.Duplicate {
			t.Fatalf("resending %q: status=%d %#v, want 200 with %s marked duplicate", body, resent.Code, got, want)
		}
	}

	conversation := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	if replies := conversation[0].Replies; len(replies) != 2 || replies[0].ID != first.ID || replies[1].ID != followUp.ID {
		t.Fatalf("replies = %#v, want only the first answer and the one follow-up", replies)
	}
}

// follow_up is true, false or absent. Anything else is refused rather than read as a retry, so a
// caller's typo is not answered as "already answered" with nothing posted.
func TestReplyFollowUpIsTrueFalseOrAbsent(t *testing.T) {
	t.Parallel()
	handler, root, reply, _ := directConversation(t)
	first := apitest.DecodeBody[replyResponse](t, reply("On it."))
	answer := func(query string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply"+query, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "More to say.",
		})
	}
	for _, value := range []string{"1", "TRUE", "yes", ""} {
		if got := answer("?follow_up=" + value); got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "follow_up") {
			t.Fatalf("follow_up=%q: status=%d body=%s, want 400 naming follow_up", value, got.Code, got.Body.String())
		}
	}
	retried := answer("?follow_up=false")
	if got := apitest.DecodeBody[replyResponse](t, retried); retried.Code != http.StatusOK || got.ID != first.ID || !got.Duplicate {
		t.Fatalf("follow_up=false: status=%d %#v, want the stored answer marked duplicate", retried.Code, got)
	}
}

// The session that sent a reply to a human's direct message can read that conversation back by
// any message id in it, the same way a human reads it on the Agents page: the root and every
// reply, oldest first.
func TestGetMessageReadsTheConversationAMessageBelongsTo(t *testing.T) {
	t.Parallel()
	handler, root, reply, _ := directConversation(t)
	first := apitest.DecodeBody[model.Message](t, reply("On it."))
	followUp := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Thanks.", "delivery": "aside", "in_reply_to": first.ID,
	}, "alice")
	if followUp.Code != http.StatusCreated {
		t.Fatalf("human follow-up: status=%d body=%s", followUp.Code, followUp.Body.String())
	}
	human := apitest.DecodeBody[model.Message](t, followUp)

	for _, id := range []string{root.ID, first.ID, human.ID} {
		read := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+id+"?session=s1", nil)
		if read.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/messages/%s: status=%d body=%s", id, read.Code, read.Body.String())
		}
		thread := apitest.DecodeBody[api.MessageReadForTest](t, read)
		if thread.Message.ID != root.ID || thread.Message.IssueKey != nil || len(thread.Message.Deliveries) != 1 {
			t.Fatalf("thread of %s starts at %#v, want the direct message %s with its delivery", id, thread.Message, root.ID)
		}
		if len(thread.Replies) != 2 || thread.Replies[0].ID != first.ID || thread.Replies[1].ID != human.ID ||
			len(thread.Replies[1].Deliveries) != 1 {
			t.Fatalf("thread of %s replies = %#v, want [%s %s] with the follow-up's delivery", id, thread.Replies, first.ID, human.ID)
		}
	}

	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Issue thread", "before")
	onIssue := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "On the issue"}, "alice")
	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+onIssue.ID, nil, "alice"); read.Code != http.StatusOK ||
		apitest.DecodeBody[api.MessageReadForTest](t, read).Message.ID != onIssue.ID {
		t.Fatalf("issue message by id: status=%d body=%s", read.Code, read.Body.String())
	}
	if missing := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/5a660655-04ad-4ce0-8a9b-93dd03c412b7?session=s1", nil); missing.Code != http.StatusNotFound {
		t.Fatalf("missing message: status=%d body=%s", missing.Code, missing.Body.String())
	}
	if malformed := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/7430fab?session=s1", nil); malformed.Code != http.StatusBadRequest ||
		!strings.Contains(malformed.Body.String(), `"code":"MESSAGE_ID_INPUT"`) {
		t.Fatalf("malformed message id: status=%d body=%s", malformed.Code, malformed.Body.String())
	}
}

// A direct message is between a human and one session: a bearer reads an issue-less conversation
// only as the session its root targets (or one that replied in it), so a session cannot read
// another session's direct conversation by mistake. The session is the caller's own claim, like
// `actor`, so this guards against accidents rather than authorizing. An issue thread follows the
// issue's rule, the same as GET /issues/{key}/messages/{id}.
func TestBearerReadsADirectConversationOnlyAsItsSessionAndAnIssueThreadAsTheIssueAllows(t *testing.T) {
	t.Parallel()
	handler, root, reply, _ := directConversation(t)
	first := apitest.DecodeBody[model.Message](t, reply("On it."))

	for _, id := range []string{root.ID, first.ID} {
		read := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+id+"?session=s2", nil)
		if read.Code != http.StatusForbidden || !strings.Contains(read.Body.String(), `"code":"THREAD_FORBIDDEN"`) ||
			strings.Contains(read.Body.String(), "Where is the dashboard?") || strings.Contains(read.Body.String(), "On it.") {
			t.Fatalf("s2 reading s1's direct conversation by %s: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text", id, read.Code, read.Body.String())
		}
	}
	if unnamed := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+root.ID, nil); unnamed.Code != http.StatusBadRequest ||
		!strings.Contains(unnamed.Body.String(), `"code":"SESSION_REQUIRED"`) {
		t.Fatalf("bearer read naming no session: status=%d body=%s, want 400 SESSION_REQUIRED", unnamed.Code, unnamed.Body.String())
	}
	if human := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+first.ID, nil, "bob"); human.Code != http.StatusOK ||
		apitest.DecodeBody[api.MessageReadForTest](t, human).Message.ID != root.ID {
		t.Fatalf("a human reading the conversation: status=%d body=%s, want 200", human.Code, human.Body.String())
	}

	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Issue thread", "before")
	onIssue := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Who owns this?"}, "alice")
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "I do.", "in_reply_to": onIssue.ID, "actor": map[string]any{"kind": "session", "id": "s2"},
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("s2 replying on the issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	viaIssue := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+onIssue.ID, nil)
	if viaIssue.Code != http.StatusOK {
		t.Fatalf("bearer reading the issue thread through the issue: status=%d body=%s", viaIssue.Code, viaIssue.Body.String())
	}
	reply2 := apitest.DecodeBody[model.Message](t, answered)
	for _, query := range []string{"?session=s1", "?session=s2", ""} {
		read := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+reply2.ID+query, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("bearer reading the issue thread by id with %q: status=%d body=%s, want 200 as the issue route answers", query, read.Code, read.Body.String())
		}
		if thread := apitest.DecodeBody[api.MessageReadForTest](t, read); thread.Message.ID != onIssue.ID || len(thread.Replies) != 1 {
			t.Fatalf("bearer reading the issue thread by id with %q = %#v, want the issue thread with s2's reply", query, thread)
		}
	}
}

type directReadFixture struct {
	handler            http.Handler
	database           *store.Store
	direct, roleDirect string
	citing             []string
	outsiders          []apitest.DirectReadCaller
	insiders           map[string][]apitest.DirectReadCaller
}

func (f directReadFixture) read(caller apitest.DirectReadCaller, path string, trees bool) *httptest.ResponseRecorder {
	return apitest.ReadDirectAs(f.handler, caller, path, trees)
}

func newDirectReadFixture(t *testing.T) directReadFixture {
	t.Helper()
	handler, database, direct, _, _ := testserver.DirectConversationFrom(t, "alice")
	const roleDirect, roleReply = "00000000-0000-4000-8000-000000000543", "00000000-0000-4000-8000-000000000544"
	apitest.SeedExec(t, database, "a direct message to a role", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Who reviews the dashboard?', 'role:reviewer')
	`, roleDirect)
	apitest.SeedExec(t, database, "its delivery to s-reviewer", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, 1, 'aside', 's-reviewer', 'sent')
	`, roleDirect)
	apitest.SeedExec(t, database, "a reply s-replier wrote in its conversation", `
		insert into messages (id, issue_key, author, body, in_reply_to, target)
		values ($1::uuid, null, '{"kind":"session","id":"s-replier"}'::jsonb, 'I review it.', $2::uuid, 'role:reviewer')
	`, roleReply, roleDirect)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cites two direct messages", "A spec.")
	cites := "See dispatch://" + issue.Key + "/message/" + direct.ID + " and dispatch://" + issue.Key + "/message/" + roleDirect + "."
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": cites}, "alice")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, cites)
	person := apitest.PersonCaller("a person", "bob")
	personToken := apitest.BearerCaller("a person token holding the person scope", testserver.PersonalTokenOwnedBy(t, database, "dave", model.ScopePerson), "")
	return directReadFixture{
		handler: handler, database: database, direct: direct.ID, roleDirect: roleDirect,
		citing: []string{"dispatch://" + issue.Key + "/message/" + message.ID, "dispatch://" + issue.Key + "/comment/" + comment.ID},
		outsiders: []apitest.DirectReadCaller{
			apitest.BearerCaller("a person token without the person scope", testserver.PersonalTokenOwnedBy(t, database, "carol"), ""),
			apitest.BearerCaller("the shared token naming no session", "agent-token", ""),
			apitest.BearerCaller("a session in neither conversation", "agent-token", "s2"),
			apitest.BearerCaller("a session the message to the role reached that wrote no reply in it", "agent-token", "s-reviewer"),
		},
		insiders: map[string][]apitest.DirectReadCaller{
			direct.ID:  {apitest.BearerCaller("its recipient", "agent-token", "s1"), person, personToken},
			roleDirect: {apitest.BearerCaller("a session that replied in it", "agent-token", "s-replier"), person, personToken},
		},
	}
}

// GET /api/v1/references and GET /api/v2/references read a direct message, whatever issue key its
// reference spells, only to a caller GET /api/v1/messages/{id} admits: one holding the person scope,
// or one naming in session the session the conversation was sent to or one that replied in it.
// Every other caller is refused with none of the message's node or text, and so is a reference to a
// block of one; a session the message reached is refused while it holds no reply in the conversation.
func TestTheReferencesRouteReadsADirectMessageOnlyAsItsConversationReads(t *testing.T) {
	t.Parallel()
	f := newDirectReadFixture(t)
	refusals := map[string]struct {
		status int
		code   string
	}{
		"a person token without the person scope":                             {http.StatusBadRequest, "SESSION_REQUIRED"},
		"the shared token naming no session":                                  {http.StatusBadRequest, "SESSION_REQUIRED"},
		"a session in neither conversation":                                   {http.StatusForbidden, "THREAD_FORBIDDEN"},
		"a session the message to the role reached that wrote no reply in it": {http.StatusForbidden, "THREAD_FORBIDDEN"},
	}
	for _, id := range []string{f.direct, f.roleDirect} {
		for _, reference := range []string{"dispatch://TEST-1/message/" + id, "dispatch://TEST-1/message/" + id + "#b-b1"} {
			for _, route := range []string{"/api/v1/references", "/api/v2/references"} {
				path := route + "?to=" + url.QueryEscape(reference)
				for _, caller := range f.outsiders {
					want := refusals[caller.Name]
					response := f.read(caller, path, false)
					if response.Code != want.status || !strings.Contains(response.Body.String(), `"code":"`+want.code+`"`) ||
						strings.Contains(response.Body.String(), "dashboard") || strings.Contains(response.Body.String(), `"node"`) {
						t.Errorf("%s reading %s on %s: status=%d body=%s, want %d %s with none of the message's node or text",
							caller.Name, reference, route, response.Code, response.Body.String(), want.status, want.code)
					}
				}
			}
		}
	}

	for id, callers := range f.insiders {
		reference := url.QueryEscape("dispatch://TEST-1/message/" + id)
		for _, caller := range callers {
			for _, path := range []string{
				"/api/v1/references?view=node&to=" + reference, "/api/v1/references?to=" + reference,
				"/api/v2/references?to=" + reference, "/api/v1/references?from=" + reference, "/api/v2/references?from=" + reference,
			} {
				response := f.read(caller, path, false)
				if response.Code != http.StatusOK || apitest.DecodeBody[core.GraphReferencesRead](t, response).Node.ID != id {
					t.Errorf("%s reading %s: status=%d body=%s, want 200 with the message's node", caller.Name, path, response.Code, response.Body.String())
				}
			}
		}
	}
}

func TestReferencesReadAnIssueReplyByItsMovedRootsConversation(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An issue conversation", "A spec.")
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Who has the notes?"}, "alice")
	ref := func(kind, id string) string { return "dispatch://" + issue.Key + "/" + kind + "/" + id }
	destination := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "The notes from the meeting.")
	const excerpt = "The draft stays with the reviewer."
	replyBody := excerpt + "\n\nSee " + ref("comment", destination.ID) + "."
	reply := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "post a reply on the issue",
		apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body":        replyBody,
			"in_reply_to": root.ID,
			"actor":       apitest.NamedSession("s-replier"),
		}), http.StatusCreated))
	if reply.IssueKey == nil || *reply.IssueKey != issue.Key {
		t.Fatalf("reply issue = %v, want %s", reply.IssueKey, issue.Key)
	}
	replyRef := ref("message", reply.ID)
	source := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+replyRef+".")
	apitest.SeedExec(t, database, "move only the root off the issue",
		`update messages set issue_key = null, target = 'session:s-recipient' where id = $1`, root.ID)

	outside := apitest.BearerCaller("without a session", "agent-token", "")
	inside := apitest.BearerCaller("the root's recipient", "agent-token", "s-recipient")
	for _, version := range []string{"v1", "v2"} {
		api := "/api/" + version
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/trees=%t", version, trees), func(t *testing.T) {
				read := func(caller apitest.DirectReadCaller, path string) *httptest.ResponseRecorder {
					return apitest.ReadDirectAs(handler, caller, api+path, trees)
				}
				conversationPath := "/messages/" + reply.ID
				refusal := apitest.WantStatus(t, "read the conversation without a session", read(outside, conversationPath), http.StatusBadRequest)
				if code := apitest.ResponseCode(t, refusal); code != "SESSION_REQUIRED" {
					t.Fatalf("conversation returned %s, want SESSION_REQUIRED", code)
				}
				conversation := apitest.WantStatus(t, "read the conversation as its recipient", read(inside, conversationPath), http.StatusOK)
				if !strings.Contains(conversation.Body.String(), root.ID) || !strings.Contains(conversation.Body.String(), excerpt) {
					t.Fatalf("conversation omitted the root or reply: %s", conversation.Body)
				}

				for _, direction := range []string{"to", "from"} {
					path := "/references?" + direction + "=" + url.QueryEscape(replyRef)
					denied := read(outside, path)
					if denied.Code != refusal.Code || apitest.ResponseCode(t, denied) != "SESSION_REQUIRED" ||
						strings.Contains(denied.Body.String(), root.ID) || strings.Contains(denied.Body.String(), excerpt) {
						t.Errorf("reply as %s node returned %d %s, want the conversation's 400 SESSION_REQUIRED without the root or text",
							direction, denied.Code, denied.Body)
					}
					allowed := apitest.WantStatus(t, "read the reply's node as the recipient", read(inside, path), http.StatusOK)
					node := apitest.DecodeBody[core.GraphReferencesRead](t, allowed).Node
					if node.ID != reply.ID || node.Parent == nil || node.Parent.ID != root.ID {
						t.Errorf("reply as %s node = %+v, want reply %s with parent %s", direction, node, reply.ID, root.ID)
					}
				}

				for _, edge := range []struct{ direction, comment string }{
					{"from", source.ID}, {"to", destination.ID},
				} {
					path := "/references?" + edge.direction + "=" + url.QueryEscape(ref("comment", edge.comment))
					for _, caller := range []apitest.DirectReadCaller{outside, inside} {
						response := apitest.WantStatus(t, "read the comment's edges "+caller.Name, read(caller, path), http.StatusOK)
						var edges []core.GraphEdgeRead
						if version == "v1" {
							edges = apitest.DecodeBody[core.GraphReferencesRead](t, response).Edges
						} else {
							edges = apitest.DecodeBody[core.Page[core.GraphEdgeRead]](t, response).Items
						}
						listed := slices.ContainsFunc(edges, func(edge core.GraphEdgeRead) bool {
							return edge.Node.ID == reply.ID || edge.Node.Parent != nil && edge.Node.Parent.ID == reply.ID
						})
						if listed != (caller.Name == inside.Name) || caller.Name == outside.Name &&
							(strings.Contains(response.Body.String(), excerpt) || strings.Contains(response.Body.String(), root.ID)) {
							t.Errorf("%s read %s edges and returned %s", caller.Name, edge.direction, response.Body)
						}
					}
				}

				for _, caller := range []apitest.DirectReadCaller{outside, inside} {
					path := "/reference-targets?ref=" + url.QueryEscape(replyRef)
					response := apitest.WantStatus(t, "read the reply's target "+caller.Name, read(caller, path), http.StatusOK)
					var targets []displaymodel.ReferenceTarget
					if version == "v1" {
						targets = apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
					} else {
						targets = apitest.DecodeBody[core.Page[displaymodel.ReferenceTarget]](t, response).Items
					}
					if len(targets) != 1 {
						t.Fatalf("%s read %d targets, want one: %s", caller.Name, len(targets), response.Body)
					}
					target := targets[0]
					if caller.Name == outside.Name {
						if !target.Gone || target.Name != "" || target.Author != nil {
							t.Errorf("reply target read %s returned %s, want gone with no name or author", caller.Name, response.Body)
						}
					} else if target.Gone || target.Name != replyBody || target.Author == nil || target.Author.ID != "s-replier" {
						t.Errorf("reply target read %s returned %s, want the reply's text and author", caller.Name, response.Body)
					}
				}
			})
		}
	}
}

type messageReferenceRoute struct {
	version  string
	resource string
}

func messageReferenceRoutes() []messageReferenceRoute {
	return []messageReferenceRoute{
		{"v1", "references"}, {"v1", "reference-targets"},
		{"v2", "references"}, {"v2", "reference-targets"},
	}
}

func (r messageReferenceRoute) path(ref string) string {
	key := "to"
	if r.resource == "reference-targets" {
		key = "ref"
	}
	return "/api/" + r.version + "/" + r.resource + "?" + url.Values{key: {ref}}.Encode()
}

func (r messageReferenceRoute) targets(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	if r.version == "v1" {
		return apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
	}
	return apitest.DecodeBody[core.Page[displaymodel.ReferenceTarget]](t, response).Items
}

type messageReferenceWant struct {
	id, text, authorKind, authorID string
}

func (r messageReferenceRoute) requireResult(t *testing.T, response *httptest.ResponseRecorder, base, written, block string, want messageReferenceWant) {
	t.Helper()
	apitest.WantStatus(t, "read "+written, response, http.StatusOK)
	canonical := base + want.id
	id, kind := want.id, "message"
	if block != "" {
		id, kind = "message/"+id+"#"+block, "block"
		canonical += "#b-" + block
	}
	if r.resource == "reference-targets" {
		targets := r.targets(t, response)
		if len(targets) != 1 {
			t.Fatalf("read %s returned %d targets, want one: %s", written, len(targets), response.Body)
		}
		target := targets[0]
		if target.Ref != written || target.Kind != kind || target.Gone || target.Ambiguous ||
			target.Name != want.text || target.Author == nil || target.Author.Kind != want.authorKind || target.Author.ID != want.authorID {
			t.Fatalf("read %s did not name %s %q by %s:%s: %s", written, kind, want.text, want.authorKind, want.authorID, response.Body)
		}
		return
	}
	node := apitest.DecodeBody[core.GraphReferencesRead](t, response).Node
	if node.Kind != kind || node.ID != id || node.Ref != canonical ||
		len(node.MadeBy) != 1 || node.MadeBy[0].Kind != want.authorKind || node.MadeBy[0].ID != want.authorID {
		t.Fatalf("read %s did not return %s %s at %s by %s:%s: %s", written, kind, id, canonical, want.authorKind, want.authorID, response.Body)
	}
	if block != "" && (node.Parent == nil || node.Parent.ID != want.id || node.BlockID != block || node.Text != want.text) {
		t.Fatalf("read %s did not return block %s of %s with text %q: %s", written, block, want.id, want.text, response.Body)
	}
}

func (r messageReferenceRoute) requireAbsentBlock(t *testing.T, response *httptest.ResponseRecorder, written string) {
	t.Helper()
	if r.resource == "references" {
		apitest.WantStatus(t, "read the absent block", response, http.StatusNotFound)
		if code := apitest.ResponseCode(t, response); code != "NOT_FOUND" {
			t.Fatalf("absent block returned %s, want NOT_FOUND: %s", code, response.Body)
		}
		return
	}
	apitest.WantStatus(t, "name the absent block", response, http.StatusOK)
	targets := r.targets(t, response)
	if len(targets) != 1 || targets[0].Ref != written || targets[0].Kind != "block" || !targets[0].Gone ||
		targets[0].Ambiguous || targets[0].Name != "" || targets[0].Author != nil {
		t.Fatalf("absent block did not return one gone, nameless target: %s", response.Body)
	}
}

const insertSnapshotMessageBlock = `
	insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
	values ($1::uuid, $2, 'message/' || $1::uuid::text || '#' || $2, $3, 'paragraph', $4, $5, now(), now())`

func TestMessageReferencesKeepTheSelectedReplyAcrossAParentAccessSwap(t *testing.T) {
	t.Parallel()
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			checkReferenceParentAccessSwap(t, route, "", false)
		})
	}
}

func TestMessageBlockReferencesKeepTheSelectedParentAndTextAcrossAnAccessSwap(t *testing.T) {
	t.Parallel()
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			checkReferenceParentAccessSwap(t, route, "b1", false)
		})
	}
}

func TestMessageBlockReferencesKeepAnAbsentBlockAbsentAcrossAParentAccessSwap(t *testing.T) {
	t.Parallel()
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			checkReferenceParentAccessSwap(t, route, "b2", true)
		})
	}
}

func checkReferenceParentAccessSwap(t *testing.T, route messageReferenceRoute, block string, absentBefore bool) {
	t.Helper()
	rig := newMessageReadCommitRig(t, testserver.TestServerOptions{})
	const originalRoot = "ab000001-0000-4000-8000-000000000001"
	const replacementRoot = "ab000001-0000-4000-8000-000000000002"
	const prefix = "ab010100"
	original := messageReferenceWant{"ab010100-0000-4000-8000-000000000002", "The original note is ready.", "session", "s-original-writer"}
	replacement := messageReferenceWant{"ab010100-0000-4000-8000-000000000001", "The replacement note is ready.", "session", "s-replacement-writer"}
	const originalAfter = "The original note has changed."
	const replacementBefore = "The replacement note is still private."
	apitest.SeedExec(t, rig.writer, "two parents with opposite access and two issue-keyed replies", `
		insert into messages (id, issue_key, target, in_reply_to, author, body)
		values ($1::uuid, $3, 'session:s-private', null, $4::jsonb, 'Original parent.'),
		       ($2::uuid, null, 'session:s-private', null, $4::jsonb, 'Replacement parent.'),
		       ($5::uuid, $3, null, $1::uuid, jsonb_build_object('kind', 'session', 'id', $6::text), $7),
		       ($8::uuid, $3, null, $2::uuid, jsonb_build_object('kind', 'session', 'id', $9::text), $10)
	`, originalRoot, replacementRoot, rig.issue, apitest.IdPrefixAuthor, original.id, original.authorID, original.text,
		replacement.id, replacement.authorID, replacementBefore)
	if block != "" {
		apitest.SeedExec(t, rig.writer, "index the original reply's paragraph", insertSnapshotMessageBlock,
			original.id, "b1", 0, apitest.Sha256Hex(original.text), original.text)
		apitest.SeedExec(t, rig.writer, "index the replacement reply's paragraph", insertSnapshotMessageBlock,
			replacement.id, block, 0, apitest.Sha256Hex(replacementBefore), replacementBefore)
		markSnapshotMessageBlocksCurrent(t, rig.writer, original.id, original.text)
		markSnapshotMessageBlocksCurrent(t, rig.writer, replacement.id, replacementBefore)
	}
	base := "dispatch://" + rig.issue + "/message/"
	short := base + prefix
	if block != "" {
		short += "#b-" + block
	}
	caller := apitest.BearerCaller("a bearer without a session", "agent-token", "")
	read := func() *httptest.ResponseRecorder {
		return apitest.ReadDirectAs(rig.handler, caller, route.path(short), false)
	}
	before := read()
	if absentBefore {
		route.requireAbsentBlock(t, before, short)
	} else {
		route.requireResult(t, before, base, short, block, original)
	}
	rig.arm(func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := updateMessageReadRows(ctx, tx, 2, `
			update messages set issue_key = case when id = $2::uuid then $3::text end
			where id in ($1::uuid, $2::uuid)
		`, originalRoot, replacementRoot, rig.issue); err != nil {
			return err
		}
		if block == "" {
			return updateMessageReadRows(ctx, tx, 1, `update messages set body = $2 where id = $1::uuid`, replacement.id, replacement.text)
		}
		if err := updateMessageReadRows(ctx, tx, 2, `
			update messages set body = case when id = $1::uuid then $3::text else $4::text end
			where id in ($1::uuid, $2::uuid)
		`, original.id, replacement.id, originalAfter, replacement.text); err != nil {
			return err
		}
		if err := updateMessageReadRows(ctx, tx, 2, `
			update message_blocks set
				excerpt = case when message_id = $1::uuid then $3::text else $4::text end,
				text_sha256 = case when message_id = $1::uuid then $5::text else $6::text end
			where message_id in ($1::uuid, $2::uuid)
		`, original.id, replacement.id, originalAfter, replacement.text,
			apitest.Sha256Hex(originalAfter), apitest.Sha256Hex(replacement.text)); err != nil {
			return err
		}
		return updateMessageReadRows(ctx, tx, 2, `
			update message_block_state s set body_sha256 = b.text_sha256, owed_at = null
			from message_blocks b where s.message_id = b.message_id and s.message_id in ($1::uuid, $2::uuid)
		`, original.id, replacement.id)
	})
	spanning := read()
	rig.requireCommit(t)
	after := read()
	route.requireResult(t, after, base, short, block, replacement)
	requireMessageReadSwap(t, before, spanning, after)
}

const setSnapshotMessageBlockState = `update message_block_state set body_sha256 = $2, owed_at = null where message_id = $1::uuid`

func markSnapshotMessageBlocksCurrent(t *testing.T, writer *store.Store, id, body string) {
	t.Helper()
	apitest.SeedExec(t, writer, "mark the message block index current", setSnapshotMessageBlockState, id, apitest.Sha256Hex(body))
}

func TestMessageBlockReferencesKeepAnAbsentBlockAbsentAcrossItsCreation(t *testing.T) {
	t.Parallel()
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			rig := newMessageReadCommitRig(t, testserver.TestServerOptions{})
			const prefix, id = "ab020200", "ab020200-0000-4000-8000-000000000001"
			const first, newBlock = "The first paragraph exists.", "The new paragraph is ready."
			apitest.SeedExec(t, rig.writer, "an issue message with one indexed paragraph", `
				insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
			`, id, rig.issue, apitest.IdPrefixAuthor, first)
			apitest.SeedExec(t, rig.writer, "index the first paragraph", insertSnapshotMessageBlock, id, "b1", 0, apitest.Sha256Hex(first), first)
			markSnapshotMessageBlocksCurrent(t, rig.writer, id, first)
			base := "dispatch://" + rig.issue + "/message/"
			short := base + prefix + "#b-b2"
			caller := apitest.BearerCaller("a bearer without a session", "agent-token", "")
			read := func() *httptest.ResponseRecorder {
				return apitest.ReadDirectAs(rig.handler, caller, route.path(short), false)
			}
			before := read()
			route.requireAbsentBlock(t, before, short)
			rig.arm(func(tx pgx.Tx) error {
				ctx := t.Context()
				if err := updateMessageReadRows(ctx, tx, 1, `update messages set body = $2 where id = $1::uuid`,
					id, first+"\n\n"+newBlock); err != nil {
					return err
				}
				if err := updateMessageReadRows(ctx, tx, 1, insertSnapshotMessageBlock, id, "b2", 1, apitest.Sha256Hex(newBlock), newBlock); err != nil {
					return err
				}
				return updateMessageReadRows(ctx, tx, 1, setSnapshotMessageBlockState, id, apitest.Sha256Hex(first+"\n\n"+newBlock))
			})
			spanning := read()
			rig.requireCommit(t)
			after := read()
			route.requireResult(t, after, base, short, "b2", messageReferenceWant{id, newBlock, "user", "alice"})
			requireMessageReadSwap(t, before, spanning, after)
		})
	}
}

func TestShortMessageReferencesReachAnIssueRootBeyondTheAncestorLimit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "DEEP")
	issue := apitest.SeedLegionIssue(t, database, "DEEP", 1, "An issue conversation with a deep reply", "a", nil, "")
	const prefix, id = "ab030300", "ab030300-0000-4000-8000-000000000001"
	const body = "The deep issue reply is visible."
	parent := seedLongMessageThread(t, database, issue, "ab030301", 1024)
	apitest.SeedExec(t, database, "the sole matching reply 1025 ancestors below its issue root", `
		insert into messages (id, issue_key, in_reply_to, author, body, created_at)
		values ($1::uuid, $2, $3::uuid, $4::jsonb, $5, $6)
	`, id, issue, parent, apitest.IdPrefixAuthor, body, time.Unix(0, 0).UTC())
	caller := apitest.BearerCaller("a bearer without a session", "agent-token", "")
	compareDeepMessageReferences(t, handler, caller, issue, prefix, messageReferenceWant{id, body, "user", "alice"})
	t.Run("v1/issue-message", func(t *testing.T) {
		base := "/api/v1/issues/" + issue + "/messages/"
		whole := apitest.WantStatus(t, "read the issue reply by its whole ID",
			apitest.ReadDirectAs(handler, caller, base+id, false), http.StatusOK)
		answer := apitest.DecodeBody[struct{ Message model.Message }](t, whole)
		if answer.Message.ID != id || answer.Message.Body != body {
			t.Fatalf("whole-ID issue read did not return %s with text %q: %s", id, body, whole.Body)
		}
		short := apitest.ReadDirectAs(handler, caller, base+prefix, false)
		t.Logf("short-ID replay: status=%d body=%q", short.Code, short.Body.String())
		requireSameMessageRead(t, "short issue message vs whole-ID issue message", whole.Code, whole.Body.String(), short.Code, short.Body.String())
	})
}

func TestShortMessageReferencesReachAParticipantBeyondTheReplyLimit(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("s-old-recipient", "s-replacement")
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	apitest.CreateTestProject(t, handler, "DEEP")
	issue := apitest.SeedLegionIssue(t, database, "DEEP", 1, "A direct conversation with a deep participant", "a", nil, "")
	const prefix, id = "ab040400", "ab040400-0000-4000-8000-000000000001"
	const body, participant = "The reply on the other branch is visible.", "s-deep-participant"
	root := apitest.ChosenID("ab040401", 0)
	parent := seedLongMessageThread(t, database, issue, "ab040401", 1025)
	apitest.SeedExec(t, database, "one short match next to the branch with the participant's only reply", `
		insert into messages (id, issue_key, in_reply_to, author, body, created_at)
		values ($1::uuid, $2, $3::uuid, $4::jsonb, $5, $9),
		       ($6::uuid, $2, $7::uuid, jsonb_build_object('kind', 'session', 'id', $8::text), 'The participant replies here.', $9)
	`, id, issue, root, apitest.IdPrefixAuthor, body, apitest.ChosenID("ab040401", 1026), parent, participant, time.Unix(0, 0).UTC())
	apitest.SeedExec(t, database, "move just the root to the original recipient", `
		update messages set issue_key = null, target = 'session:s-old-recipient' where id = $1::uuid
	`, root)
	caller := apitest.BearerCaller("the deep participant", "agent-token", participant)
	path := "/api/v1/messages/" + id
	whole := apitest.WantStatus(t, "read the whole-ID thread as the deep participant", apitest.ReadDirectAs(handler, caller, path, false), http.StatusOK)
	thread := apitest.DecodeBody[struct {
		Message         model.Message
		Replies         []model.Message
		ReplacedSession string `json:"replaced_session"`
	}](t, whole)
	if thread.Message.ID != root || thread.Message.Target == nil || *thread.Message.Target != "session:s-old-recipient" ||
		thread.ReplacedSession != "" || !slices.ContainsFunc(thread.Replies, func(reply model.Message) bool {
		return reply.ID == apitest.ChosenID("ab040401", 1026) && reply.Author.Kind == "session" && reply.Author.ID == participant
	}) {
		t.Fatalf("whole-ID message did not return root %s with the deep participant's own reply and no replacement", root)
	}
	successor := apitest.BearerCaller("the listener's actual successor", "agent-token", "s-replacement")
	replaced := apitest.WantStatus(t, "read the whole-ID thread as the recipient's replacement",
		apitest.ReadDirectAs(handler, successor, path, false), http.StatusOK)
	if got := apitest.DecodeBody[map[string]any](t, replaced)["replaced_session"]; got != "s-old-recipient" {
		t.Fatalf("whole-ID replacement control recorded %v, want s-old-recipient", got)
	}
	compareDeepMessageReferences(t, handler, caller, issue, prefix, messageReferenceWant{id, body, "user", "alice"})
}

func TestIssueMessagePrefixKeepsTheWholeIDRouteScope(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "DEEP")
	issue := apitest.SeedLegionIssue(t, database, "DEEP", 1, "An issue reply with a direct ancestor", "a", nil, "")
	const root = "ab060601-0000-4000-8000-000000000001"
	const prefix, reply = "ab060600", "ab060600-0000-4000-8000-000000000001"
	const replyText = "The issue's recorded reply."
	apitest.SeedExec(t, database, "a direct root with an issue-scoped reply", `
		insert into messages (id, issue_key, in_reply_to, author, body, target, created_at)
		values ($1::uuid, null, null, $4::jsonb, 'The direct ancestor.', 'session:s-original', $6),
		       ($2::uuid, $3, $1::uuid, $4::jsonb, $5, null, $6)
	`, root, reply, issue, apitest.IdPrefixAuthor, replyText, time.Unix(0, 0).UTC())

	caller := apitest.BearerCaller("an issue reader without a session", "agent-token", "")
	path := "/api/v1/issues/" + issue + "/messages/"
	whole := apitest.WantStatus(t, "read the issue reply by its whole ID",
		apitest.ReadDirectAs(handler, caller, path+reply, false), http.StatusOK)
	answer := apitest.DecodeBody[struct{ Message model.Message }](t, whole)
	if answer.Message.ID != reply || answer.Message.Body != replyText || strings.Contains(whole.Body.String(), "The direct ancestor.") {
		t.Fatalf("the issue route should return the issue reply alone: %s", whole.Body)
	}
	short := apitest.ReadDirectAs(handler, caller, path+prefix, false)
	t.Logf("issue reply by whole ID: %d %s", whole.Code, whole.Body.String())
	t.Logf("issue reply by short ID: %d %s", short.Code, short.Body.String())
	requireSameMessageRead(t, "short issue message vs whole-ID issue message", whole.Code, whole.Body.String(), short.Code, short.Body.String())
	for _, route := range messageReferenceRoutes() {
		ref := "dispatch://" + issue + "/message/" + prefix
		response := apitest.ReadDirectAs(handler, caller, route.path(ref), false)
		if route.resource == "references" {
			apitest.WantStatus(t, "the References graph follows conversation admission", response, http.StatusNotFound)
		} else {
			apitest.WantStatus(t, "request the reference target", response, http.StatusOK)
			targets := route.targets(t, response)
			if len(targets) != 1 || !targets[0].Gone || targets[0].Ambiguous || targets[0].Name != "" || targets[0].Author != nil {
				t.Errorf("the reference target should be missing without any direct reply details: %s", response.Body)
			}
		}
	}
}

func seedLongMessageThread(t *testing.T, database *store.Store, issue, ancestorPrefix string, replies int) string {
	t.Helper()
	apitest.SeedExec(t, database, "a root and its off-prefix thread", `
		insert into messages (id, issue_key, in_reply_to, author, body, created_at)
		select ($1 || '-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, $2,
		       case when n > 0 then ($1 || '-0000-4000-8000-' || lpad((n-1)::text, 12, '0'))::uuid end,
		       $3::jsonb, case when n = 0 then 'The original conversation root.' else 'An off-prefix reply.' end,
		       $5::timestamptz + n * interval '1 second'
		from generate_series(0, $4::integer) n
	`, ancestorPrefix, issue, apitest.IdPrefixAuthor, replies, time.Unix(0, 0).UTC())
	return apitest.ChosenID(ancestorPrefix, replies)
}

func compareDeepMessageReferences(t *testing.T, handler http.Handler, caller apitest.DirectReadCaller, issue, prefix string, want messageReferenceWant) {
	t.Helper()
	base := "dispatch://" + issue + "/message/"
	short, canonical := base+prefix, base+want.id
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			whole := apitest.ReadDirectAs(handler, caller, route.path(canonical), false)
			route.requireResult(t, whole, base, canonical, "", want)
			body := whole.Body.String()
			if route.resource == "reference-targets" {
				if strings.Count(body, canonical) != 1 {
					t.Fatalf("whole-ID target must echo its spelling exactly once: %s", body)
				}
				body = strings.Replace(body, canonical, short, 1)
			}
			response := apitest.ReadDirectAs(handler, caller, route.path(short), false)
			t.Logf("short-ID replay: status=%d body=%q", response.Code, response.Body.String())
			requireSameMessageRead(t, "deep short ID vs whole-ID oracle", whole.Code, body, response.Code, response.Body.String())
			if response.Code == http.StatusOK {
				route.requireResult(t, response, base, short, "", want)
			}
		})
	}
}

func TestUnreadableRepliesDoNotCrowdOutAReadableMessagePrefix(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Short message references", "A spec.")
	const (
		prefix        = "e0000020"
		otherPrefix   = "f0000020"
		readableBody  = "The meeting starts at noon."
		otherBody     = "The meeting room is available."
		hiddenAuthor  = "s-prefix-private-replier"
		hiddenExcerpt = "The private draft needs review."
		replyCount    = 10
	)
	readableID := apitest.ChosenID(prefix, replyCount+1)
	otherID := apitest.ChosenID(otherPrefix, 1)
	apitest.SeedExec(t, database, "two readable issue messages with distinct prefixes", `
		insert into messages (id, issue_key, author, body)
		values ($1::uuid, $2, $3::jsonb, $4), ($5::uuid, $2, $3::jsonb, $6)
	`, readableID, issue.Key, apitest.IdPrefixAuthor, readableBody, otherID, otherBody)

	replyIDs := make([]string, replyCount)
	for index := range replyIDs {
		replyIDs[index] = apitest.ChosenID(prefix, index+1)
	}
	hidden := append([]string{root.ID, root.Body, hiddenAuthor, hiddenExcerpt}, replyIDs...)
	baseRef := "dispatch://" + issue.Key + "/message/"
	singlePath := "/references?" + url.Values{"to": {baseRef + prefix}}.Encode()
	targetRefs := []string{baseRef + prefix, baseRef + otherPrefix}
	batchPath := "/reference-targets?" + url.Values{"ref": targetRefs}.Encode()
	caller := apitest.BearerCaller("a bearer without a session", "agent-token", "")

	checkReads := func(stage string) {
		for _, version := range []string{"v1", "v2"} {
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/trees=%t", stage, version, trees), func(t *testing.T) {
					read := func(t *testing.T, path string) *httptest.ResponseRecorder {
						t.Helper()
						response := apitest.ReadDirectAs(handler, caller, "/api/"+version+path, trees)
						body := response.Body.String()
						for _, value := range hidden {
							if strings.Contains(body, value) {
								t.Errorf("response exposed %q from the unreadable conversation: %s", value, body)
							}
						}
						return response
					}
					t.Run("references", func(t *testing.T) {
						response := apitest.WantStatus(t, "resolve the readable message prefix", read(t, singlePath), http.StatusOK)
						node := apitest.DecodeBody[core.GraphReferencesRead](t, response).Node
						if node.Kind != "message" || node.ID != readableID || node.Ref != baseRef+readableID {
							t.Errorf("resolved node kind=%q id=%q ref=%q, want message %s at %s", node.Kind, node.ID, node.Ref, readableID, baseRef+readableID)
						}
					})
					t.Run("reference-targets", func(t *testing.T) {
						response := apitest.WantStatus(t, "resolve two message prefixes in a batch", read(t, batchPath), http.StatusOK)
						var targets []displaymodel.ReferenceTarget
						if version == "v1" {
							targets = apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
						} else {
							targets = apitest.DecodeBody[core.Page[displaymodel.ReferenceTarget]](t, response).Items
						}
						if len(targets) != len(targetRefs) {
							t.Fatalf("got %d targets, want %d: %s", len(targets), len(targetRefs), response.Body)
						}
						for index, name := range []string{readableBody, otherBody} {
							target := targets[index]
							if target.Ref != targetRefs[index] || target.Kind != "message" || target.Gone || target.Ambiguous ||
								target.Name != name || target.Author == nil || target.Author.Kind != "user" || target.Author.ID != "alice" {
								t.Errorf("target for %s should name %q by alice, present and unambiguous: %s", targetRefs[index], name, response.Body)
							}
						}
					})
				})
			}
		}
	}

	checkReads("before_unreadable_replies")
	apitest.SeedExec(t, database, "issue-attached replies to the direct root with earlier matching IDs", `
		insert into messages (id, issue_key, author, body, in_reply_to)
		select reply.id::uuid, $2, jsonb_build_object('kind', 'session', 'id', $3::text), $4, $5::uuid
		from unnest($1::text[]) as reply(id)
	`, replyIDs, issue.Key, hiddenAuthor, hiddenExcerpt, root.ID)
	t.Run("direct_reply_requires_a_session", func(t *testing.T) {
		denied := apitest.WantStatus(t, "read an unreadable reply by its whole ID",
			apitest.ReadDirectAs(handler, caller, "/api/v1/messages/"+replyIDs[0], false), http.StatusBadRequest)
		if code := apitest.ResponseCode(t, denied); code != "SESSION_REQUIRED" {
			t.Errorf("whole-ID reply read returned %q, want SESSION_REQUIRED: %s", code, denied.Body)
		}
	})
	checkReads("after_unreadable_replies")
	laterReply := apitest.ChosenID(prefix, replyCount+2)
	apitest.SeedExec(t, database, "put an unreadable reply after the readable page boundary", `
		with moved as (
			update messages reply set issue_key = null, target = root.target
			from messages root where reply.id = $2::uuid and reply.in_reply_to = root.id
			returning reply.author, reply.body, reply.in_reply_to
		)
		insert into messages (id, issue_key, author, body, in_reply_to)
		select $1::uuid, $3, moved.author, moved.body, moved.in_reply_to from moved
	`, laterReply, replyIDs[0], issue.Key)
	hidden = append(hidden, laterReply)
	checkReads("readable_page_boundary")
	caller = apitest.BearerCaller("a session outside the conversation", "agent-token", "s-prefix-outsider")
	checkReads("readable_page_boundary_with_session")

	apitest.SeedExec(t, database, "add enough unreadable replies to spend the successor check budget", `
		insert into messages (id, issue_key, author, body, in_reply_to)
		select ($1 || '-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, $2,
		       jsonb_build_object('kind', 'session', 'id', $3::text), $4, $5::uuid
		from generate_series(13, 112) n
	`, prefix, issue.Key, hiddenAuthor, hiddenExcerpt, root.ID)
	for _, version := range []string{"v1", "v2"} {
		t.Run("broad_prefix/"+version, func(t *testing.T) {
			for _, path := range []string{singlePath, batchPath} {
				response := apitest.WantStatus(t, "refuse a prefix that cannot be resolved within its budget",
					apitest.ReadDirectAs(handler, caller, "/api/"+version+path, false), http.StatusBadRequest)
				if code := apitest.ResponseCode(t, response); code != "INVALID_QUERY" {
					t.Errorf("broad prefix returned %q, want INVALID_QUERY: %s", code, response.Body)
				}
				body := response.Body.String()
				if !strings.Contains(body, "Write more of the message ID") {
					t.Errorf("broad prefix did not tell the reader to write more of the ID: %s", body)
				}
				for _, value := range append(append([]string{}, hidden...), readableID, apitest.ChosenID(prefix, 112)) {
					if strings.Contains(body, value) {
						t.Errorf("broad prefix refusal exposed %q: %s", value, body)
					}
				}
			}
		})
	}

	const crowdedPrefix = "e0000025"
	readableID = apitest.ChosenID(crowdedPrefix, 26)
	apitest.SeedExec(t, database, "one issue message after 25 earlier replies in a different prefix", `
		insert into messages (id, issue_key, author, body, in_reply_to)
		select ($1 || '-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, $2,
		       jsonb_build_object('kind', 'session', 'id', $3::text), $4, $5::uuid
		from generate_series(1, 25) n
		union all
		select $6::uuid, $2, $7::jsonb, $8, null::uuid
	`, crowdedPrefix, issue.Key, hiddenAuthor, hiddenExcerpt, root.ID, readableID, apitest.IdPrefixAuthor, readableBody)
	for n := 1; n <= 25; n++ {
		hidden = append(hidden, apitest.ChosenID(crowdedPrefix, n))
	}
	targetRefs = []string{baseRef + crowdedPrefix, baseRef + otherPrefix}
	singlePath = "/references?" + url.Values{"to": {targetRefs[0]}}.Encode()
	batchPath = "/reference-targets?" + url.Values{"ref": targetRefs}.Encode()
	outside := caller
	caller = apitest.BearerCaller("a bearer without a session", "agent-token", "")
	checkReads("25_earlier_unreadable_replies")
	caller = outside
	checkReads("25_earlier_unreadable_replies_with_session")
}

// An edge whose other end is a direct message is listed only to a caller its conversation admits
// (GET /api/v1/messages/{id}), on both routes, with or without display trees: to any other caller the
// item that cites the message lists no edge to it, so its answer carries none of the message's node,
// author, time or text, as an edge to a node the caller may not read is left out.
func TestAnEdgeToADirectMessageIsListedOnlyToACallerItsConversationAdmits(t *testing.T) {
	t.Parallel()
	f := newDirectReadFixture(t)
	edgesOf := func(route string, response *httptest.ResponseRecorder) []core.GraphEdgeRead {
		if strings.HasPrefix(route, "/api/v2/") {
			return apitest.DecodeBody[core.Page[core.GraphEdgeRead]](t, response).Items
		}
		return apitest.DecodeBody[core.GraphReferencesRead](t, response).Edges
	}
	for _, citing := range f.citing {
		for _, route := range []string{"/api/v1/references", "/api/v2/references"} {
			for _, trees := range []bool{false, true} {
				path := route + "?from=" + url.QueryEscape(citing)
				for _, caller := range f.outsiders {
					response := f.read(caller, path, trees)
					if response.Code != http.StatusOK {
						t.Errorf("%s reading %s (trees %t): status=%d body=%s, want 200", caller.Name, path, trees, response.Code, response.Body.String())
						continue
					}
					for _, edge := range edgesOf(route, response) {
						if edge.Node.ID == f.direct || edge.Node.ID == f.roleDirect {
							t.Errorf("%s reading %s (trees %t) lists the edge to direct message %s: %+v", caller.Name, path, trees, edge.Node.ID, edge)
						}
					}
					if strings.Contains(response.Body.String(), "dashboard") {
						t.Errorf("%s reading %s (trees %t) carries a direct message's text: %s", caller.Name, path, trees, response.Body.String())
					}
				}
				for id, callers := range f.insiders {
					for _, caller := range callers {
						response := f.read(caller, path, trees)
						listed := response.Code == http.StatusOK && slices.ContainsFunc(edgesOf(route, response), func(edge core.GraphEdgeRead) bool {
							return edge.Node.ID == id && edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, "dashboard")
						})
						if !listed {
							t.Errorf("%s reading %s (trees %t): status=%d body=%s, want the edge to %s with its text",
								caller.Name, path, trees, response.Code, response.Body.String(), id)
						}
					}
				}
			}
		}
	}
}

// GET /api/v1/reference-targets and GET /api/v2/reference-targets name a direct message only to a
// caller its conversation admits (GET /api/v1/messages/{id}); to any other caller its member is gone,
// with no name and no author, as a member naming a node the caller may not read is.
func TestAReferenceTargetNamesADirectMessageOnlyToACallerItsConversationAdmits(t *testing.T) {
	t.Parallel()
	f := newDirectReadFixture(t)
	membersOf := func(route string, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
		if strings.HasPrefix(route, "/api/v2/") {
			return apitest.DecodeBody[core.Page[displaymodel.ReferenceTarget]](t, response).Items
		}
		return apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
	}
	bodies := map[string]string{f.direct: "Where is the dashboard?", f.roleDirect: "Who reviews the dashboard?"}
	for _, route := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		for id, body := range bodies {
			path := route + "?ref=" + url.QueryEscape("dispatch://TEST-1/message/"+id)
			for _, caller := range f.outsiders {
				response := f.read(caller, path, false)
				members := membersOf(route, response)
				if response.Code != http.StatusOK || len(members) != 1 || !members[0].Gone || members[0].Name != "" ||
					members[0].Author != nil || strings.Contains(response.Body.String(), "dashboard") {
					t.Errorf("%s reading %s: status=%d body=%s, want its member gone with no name and no author",
						caller.Name, path, response.Code, response.Body.String())
				}
			}
			for _, caller := range f.insiders[id] {
				response := f.read(caller, path, false)
				members := membersOf(route, response)
				if response.Code != http.StatusOK || len(members) != 1 || members[0].Gone || members[0].Name != body ||
					members[0].Author == nil || members[0].Author.ID != "alice" {
					t.Errorf("%s reading %s: status=%d body=%s, want the member named %q by alice",
						caller.Name, path, response.Code, response.Body.String(), body)
				}
			}
		}
	}
}

// A session that replaced the session a direct message was sent to reads the message by reference
// as GET /api/v1/messages/{id} reads it: its node, an edge to it and its name. While the Envoy
// listener cannot say who replaced the recipient, a read of the message's node is 503
// ENVOY_UNAVAILABLE, and an edge to it or its name is left out as for a session outside it.
func TestTheSessionThatReplacedARecipientReadsItsDirectMessageByReference(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	const direct = "00000000-0000-4000-8000-000000000545"
	apitest.SeedExec(t, database, "a direct message to s-old", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Where is the dashboard?', 'session:s-old')
	`, direct)
	listener.Replace("s-old", "s-new")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cites a direct message", "A spec.")
	reference := "dispatch://" + issue.Key + "/message/" + direct
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+reference+".")
	from := "?from=" + url.QueryEscape("dispatch://"+issue.Key+"/comment/"+comment.ID)
	read := func(path, session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodGet, path+"&session="+session, nil)
	}
	reads := func(session string) (node int, edge bool, name string) {
		node = read("/api/v1/references?to="+url.QueryEscape(reference), session).Code
		listed := read("/api/v1/references"+from, session)
		edge = slices.ContainsFunc(apitest.DecodeBody[core.GraphReferencesRead](t, listed).Edges, func(edge core.GraphEdgeRead) bool { return edge.Node.ID == direct })
		targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, read("/api/v1/reference-targets?ref="+url.QueryEscape(reference), session)).Targets
		if len(targets) == 1 {
			name = targets[0].Name
		}
		return node, edge, name
	}
	if node, edge, name := reads("s-new"); node != http.StatusOK || !edge || name != "Where is the dashboard?" {
		t.Errorf("s-new, which replaced s-old, reads node %d, edge %t, name %q; want 200, the edge and the message's text", node, edge, name)
	}
	if node, edge, name := reads("s-other"); node != http.StatusForbidden || edge || name != "" {
		t.Errorf("s-other reads node %d, edge %t, name %q; want 403 and neither the edge nor the text", node, edge, name)
	}
	listener.Silence()
	if node, edge, name := reads("s-new"); node != http.StatusServiceUnavailable || edge || name != "" {
		t.Errorf("s-new while the listener is silent reads node %d, edge %t, name %q; want 503 and neither the edge nor the text", node, edge, name)
	}
}

func TestTheListenerIsAskedWhoReplacedARecipientWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	fixture := storetest.Open(t)
	const poolName = "dm-successor-requests"
	statements := &storetest.StatementCounter{}
	requests := storetest.Reopened(t, fixture, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = poolName
		config.ConnConfig.Tracer = statements
	})
	type observation struct {
		session, transactions string
		count                 int
		err                   error
	}
	probe := func(ctx context.Context) (seen observation) {
		seen.err = fixture.Pool.QueryRow(ctx, `
			select count(*), coalesce(string_agg(state || ': ' || left(query, 120), ' | '), '')
			from pg_stat_activity
			where datname = current_database() and application_name like $1 || '%'
			  and xact_start is not null and pid <> pg_backend_pid()
		`, poolName).Scan(&seen.count, &seen.transactions)
		return seen
	}
	ctx := context.Background()
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "select 1 /* successor transaction control */"); err != nil {
		t.Fatal(err)
	}
	if seen := probe(ctx); seen.err != nil || seen.count == 0 || !strings.Contains(seen.transactions, "successor transaction control") {
		t.Fatalf("open transaction control cannot see its query: %+v", seen)
	} else {
		t.Logf("open transaction control: %d (%s)", seen.count, seen.transactions)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	waitIdle := func(t *testing.T) {
		t.Helper()
		testwait.Until(t, "no request transaction open", func() (observation, bool) {
			seen := probe(ctx)
			if seen.err != nil {
				t.Fatal(seen.err)
			}
			return seen, seen.count == 0
		})
	}
	waitIdle(t)
	t.Log("idle transaction control: 0")

	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("s-old", "s-new")
	listener.Replace("s-z-last", "s-new")
	var mu sync.Mutex
	var calls []observation
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.HasSuffix(r.URL.Path, "/successors") && r.Method == http.MethodGet {
			seen := probe(r.Context())
			seen.session = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
			mu.Lock()
			calls = append(calls, seen)
			mu.Unlock()
		}
		listener.Serve(w, r)
	}))
	testcleanup.Add(t, server.Close)
	takeCalls := func() []observation {
		mu.Lock()
		defer mu.Unlock()
		taken := calls
		calls = nil
		return taken
	}
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: server.URL, Store: requests})
	seedMessage := func(id, session string) string {
		apitest.SeedExec(t, fixture, "direct message to "+session, `
			insert into messages (id, issue_key, author, body, target)
			values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Where is the dashboard?', $2)
		`, id, "session:"+session)
		return "dispatch://" + rig.Issue + "/message/" + id
	}
	const direct = "00000000-0000-4000-8000-000000000545"
	reference := seedMessage(direct, "s-old")
	comment := apitest.CreateReferenceAPIComment(t, rig.Handler, rig.Issue, "See "+reference+".")
	apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{"body": "See " + reference + "."}, "alice")
	from := "?from=" + url.QueryEscape("dispatch://"+rig.Issue+"/comment/"+comment.ID)
	issueRoute := "/issues/" + rig.Issue + "/references"
	get := func(t *testing.T, path, session string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.ReadDirectAs(rig.Handler, apitest.BearerCaller(session, "agent-token", session), path, false)
	}
	if response := get(t, "/api/v1/messages/"+direct, "s-new"); response.Code != http.StatusOK {
		t.Fatalf("conversation does not admit the successor: status=%d body=%s", response.Code, response.Body)
	}
	if response := get(t, "/api/v1/messages/"+direct, "s-other"); response.Code != http.StatusForbidden ||
		apitest.DecodeBody[apitest.RefusedAnswer](t, response).Code != "THREAD_FORBIDDEN" {
		t.Fatalf("conversation does not refuse an outsider: status=%d body=%s", response.Code, response.Body)
	}
	capture := func(t *testing.T, run func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, []observation) {
		t.Helper()
		waitIdle(t)
		takeCalls()
		before := statements.Count()
		response := run()
		seen := takeCalls()
		t.Logf("status=%d statements=%d successor lookups=%d", response.Code, statements.Count()-before, len(seen))
		return response, seen
	}
	checkCalls := func(t *testing.T, calls []observation, target string) {
		t.Helper()
		if !slices.ContainsFunc(calls, func(seen observation) bool { return seen.session == target }) {
			t.Errorf("request never reached the listener for %s: %+v", target, calls)
		}
		for _, seen := range calls {
			if seen.err != nil {
				t.Errorf("could not observe %s's lookup: %v", seen.session, seen.err)
			} else if seen.count != 0 {
				t.Errorf("listener asked about %s with %d transaction(s) open: %s", seen.session, seen.count, seen.transactions)
			} else {
				t.Logf("listener asked about %s with 0 transactions open", seen.session)
			}
		}
	}
	t.Run("direct node read", func(t *testing.T) {
		response, calls := capture(t, func() *httptest.ResponseRecorder {
			return get(t, "/api/v1/references?view=node&to="+url.QueryEscape(reference), "s-new")
		})
		if response.Code != http.StatusOK || apitest.DecodeBody[core.GraphReferencesRead](t, response).Node.ID != direct {
			t.Fatalf("successor node read: status=%d body=%s", response.Code, response.Body)
		}
		checkCalls(t, calls, "s-old")
	})
	for _, row := range []struct{ name, path, member string }{
		{"v1 edges", "/api/v1/references" + from, "edges"},
		{"v2 edges", "/api/v2/references" + from, "items"},
		{"v1 issue links", "/api/v1" + issueRoute, "links"},
		{"v2 issue links", "/api/v2" + issueRoute + "?relation=links", "items"},
	} {
		t.Run(row.name, func(t *testing.T) {
			list := func(response *httptest.ResponseRecorder) (present bool, total int) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Fatalf("read %s: status=%d body=%s", row.path, response.Code, response.Body)
				}
				body := apitest.DecodeBody[struct {
					Edges, Items, Links []model.ReferenceLink
					Total               int
				}](t, response)
				members := map[string][]model.ReferenceLink{"edges": body.Edges, "items": body.Items, "links": body.Links}[row.member]
				return slices.ContainsFunc(members, func(link model.ReferenceLink) bool { return link.Node.ID == direct }), body.Total
			}
			bob := apitest.ReadDirectAs(rig.Handler, apitest.PersonCaller("a person", "bob"), row.path, false)
			present, total := list(bob)
			if !present {
				t.Fatalf("person control does not list the direct message at %s: %s", row.path, bob.Body)
			}
			response, calls := capture(t, func() *httptest.ResponseRecorder { return get(t, row.path, "s-new") })
			if got, n := list(response); !got || n != total {
				t.Errorf("successor does not have the same visible result as the person: %s", response.Body)
			}
			checkCalls(t, calls, "s-old")
		})
	}
	t.Run("successor among unrelated recipients", func(t *testing.T) {
		refs := make([]string, 0, 10)
		for index := range 9 {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", 600+index)
			refs = append(refs, seedMessage(id, fmt.Sprintf("s-a%d", index)))
		}
		const last = "00000000-0000-4000-8000-000000000699"
		refs = append(refs, seedMessage(last, "s-z-last"))
		comment := apitest.CreateReferenceAPIComment(t, rig.Handler, rig.Issue, "See "+strings.Join(refs, " ")+".")
		path := "/api/v1/references?from=" + url.QueryEscape("dispatch://"+rig.Issue+"/comment/"+comment.ID)
		person := apitest.ReadDirectAs(rig.Handler, apitest.PersonCaller("a person", "bob"), path, false)
		if person.Code != http.StatusOK || len(apitest.DecodeBody[core.GraphReferencesRead](t, person).Edges) != len(refs) {
			t.Fatalf("person control does not see all %d seeded edges: status=%d body=%s", len(refs), person.Code, person.Body)
		}
		response, calls := capture(t, func() *httptest.ResponseRecorder { return get(t, path, "s-new") })
		if response.Code != http.StatusOK {
			t.Fatalf("successor edge read: status=%d body=%s", response.Code, response.Body)
		}
		edges := apitest.DecodeBody[core.GraphReferencesRead](t, response).Edges
		if len(edges) != 1 || edges[0].Node.ID != last {
			t.Errorf("successor must see their one edge among %d unrelated targets: %s", len(refs)-1, response.Body)
		}
		checkCalls(t, calls, "s-z-last")
	})
	const replyPrefix, replyID = "ab070700", "ab070700-0000-4000-8000-000000000001"
	const replyText = "The dashboard is in the meeting notes."
	apitest.SeedExec(t, fixture, "an issue-keyed short reply under the issue-less direct root", `
		insert into messages (id, issue_key, author, body, in_reply_to)
		values ($1::uuid, $2, '{"kind":"session","id":"s-old"}'::jsonb, $3, $4::uuid)
	`, replyID, rig.Issue, replyText, direct)
	base := "dispatch://" + rig.Issue + "/message/"
	for _, route := range messageReferenceRoutes() {
		t.Run("short_reply/"+route.version+"/"+route.resource, func(t *testing.T) {
			ref := base + replyPrefix
			response, calls := capture(t, func() *httptest.ResponseRecorder {
				return get(t, route.path(ref), "s-new")
			})
			checkCalls(t, calls, "s-old")
			route.requireResult(t, response, base, ref, "", messageReferenceWant{replyID, replyText, "session", "s-old"})
		})
	}
}

// A session's reply to a human's direct message is unread for that human until they read it or
// clear the conversation: the count is theirs alone, their own messages never count, marking a
// conversation read never moves backwards, and a Clear keeps the read mark beside it.
func TestAgentRepliesToADirectMessageAreUnreadForItsSenderUntilRead(t *testing.T) {
	t.Parallel()
	handler, _, reply, _ := directConversation(t)
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("before any reply: %#v, want nothing unread", got)
	}

	first := apitest.DecodeBody[model.Message](t, reply("On it."))
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("after the reply: %#v, want one unread reply", got)
	}
	if got := testserver.UnreadReplies(t, handler, "bob", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("bob sees %#v for alice's conversation, want nothing unread", got)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": first.CreatedAt,
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 || got.ReadThrough == nil ||
		!apitest.ParseTimestamp(t, *got.ReadThrough).Equal(first.CreatedAt) {
		t.Fatalf("after reading: %#v, want nothing unread, read through %s", got, first.CreatedAt)
	}

	followUp := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Thanks.", "delivery": "aside", "in_reply_to": first.ID,
	}, "alice")
	if followUp.Code != http.StatusCreated {
		t.Fatalf("human follow-up: status=%d body=%s", followUp.Code, followUp.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("after alice's own follow-up: %#v, want nothing unread", got)
	}

	second := apitest.DecodeBody[model.Message](t, reply("Done."))
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("after the follow-up reply: %#v, want one unread reply", got)
	}
	apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{"read_through": second.CreatedAt}, "alice")
	stale := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{"read_through": first.CreatedAt}, "alice")
	if stale.Code != http.StatusOK {
		t.Fatalf("stale mark read: status=%d body=%s", stale.Code, stale.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 || got.ReadThrough == nil ||
		!apitest.ParseTimestamp(t, *got.ReadThrough).Equal(second.CreatedAt) {
		t.Fatalf("after a stale mark: %#v, want it still read through %s", got, second.CreatedAt)
	}

	third := apitest.DecodeBody[model.Message](t, reply("Also: the old URL redirects."))
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("after a third reply: %#v, want one unread reply", got)
	}
	if cleared := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"cleared_before": third.CreatedAt,
	}, "alice"); cleared.Code != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 || got.ClearedBefore == nil ||
		!apitest.ParseTimestamp(t, *got.ClearedBefore).Equal(third.CreatedAt) || got.ReadThrough == nil ||
		!apitest.ParseTimestamp(t, *got.ReadThrough).Equal(second.CreatedAt) {
		t.Fatalf("after a Clear: %#v, want nothing unread, cleared before %s, still read through %s", got, third.CreatedAt, second.CreatedAt)
	}
}

// Three things turn this red and nothing else does: the read-mark write's model.CanonicalLogin
// (state.go:307), direct_marks' deliberate canonical/raw split, and the arguments the shared read
// path builds (unreadDirectRepliesArgs). It never calls the conversation window, so it is not
// window coverage; deleting it as redundant would take all three guards away with every other
// test still green.
//
// It exercises GET /me/agents/state and the read-mark write; it never reads the conversation
// window.
//
// A viewer is one person however their identity source spells their login: the replies to the
// direct messages they sent count unread under any casing of it, and a read mark written under
// one casing clears them under another. The Clear is keyed the other way and is
// TestClearIsKeyedOnTheRawActorID's.
func TestAViewersRepliesCountAndClearWhateverTheCasingOfTheirLogin(t *testing.T) {
	t.Parallel()
	handler, _, _, reply, _ := testserver.DirectConversationFrom(t, "Alice")
	first := apitest.DecodeBody[model.Message](t, reply("On it."))
	for _, login := range []string{"Alice", "alice", "ALICE"} {
		if got := testserver.UnreadReplies(t, handler, login, "s1"); got.UnreadReplies != 1 {
			t.Fatalf("%s reads %#v, want the reply to Alice's message unread", login, got)
		}
	}
	marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": first.CreatedAt,
	}, "aLiCe")
	if marked.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	for _, login := range []string{"Alice", "alice"} {
		if got := testserver.UnreadReplies(t, handler, login, "s1"); got.UnreadReplies != 0 || got.ReadThrough == nil {
			t.Fatalf("%s after aLiCe read it: %#v, want nothing unread and the read mark", login, got)
		}
	}
}

// The Clear is the other half of that state. user_agent_state (migration 0033) is keyed on the
// actor id as written, and every identity now names a person by their lowercase email (the
// trusted header lowercases, the sign-in pool's username is lowercased, migrate-people rewrites
// the rows older images wrote under a login's display casing), so a viewer's Clear is one row
// whatever casing reaches the header.
func TestClearIsKeyedOnTheCanonicalPerson(t *testing.T) {
	t.Parallel()
	handler, _, _, reply, _ := testserver.DirectConversationFrom(t, "Alice")
	first := apitest.DecodeBody[model.Message](t, reply("On it."))
	if got := testserver.UnreadReplies(t, handler, "Alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("before the Clear: %#v, want the reply unread", got)
	}
	cleared := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"cleared_before": first.CreatedAt,
	}, "Alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "Alice", "s1"); got.ClearedBefore == nil || got.UnreadReplies != 0 {
		t.Fatalf("Alice reads %#v, want the Clear they wrote and nothing unread", got)
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.ClearedBefore == nil || got.UnreadReplies != 0 {
		t.Fatalf("alice reads %#v, want the Clear Alice wrote: one person, one Clear", got)
	}
}

// A session id no route can name is refused as input, never answered 500 after the write.
func TestAgentStateRefusesASessionIDNoRouteNames(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, field := range []string{"read_through", "cleared_before"} {
		put := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/odd.session/state", map[string]any{
			field: time.Now().UTC().Format(time.RFC3339Nano),
		}, "alice")
		if put.Code != http.StatusBadRequest || !strings.Contains(put.Body.String(), "odd.session") {
			t.Fatalf("%s for odd.session: status=%d body=%s, want 400 naming the session", field, put.Code, put.Body.String())
		}
	}
}

// A browser clock running fast stamps a read mark or a Clear in the future. The route accepts one
// up to agentStateCutoffSkew ahead of the server's clock, but stores it as no later than the
// database's now() (putUserAgentState's least(mark, now())), so a reply that arrives after the
// write still counts as unread instead of being hidden by a mark the viewer never read past.
//
// The server runs on a fake clock that stands still a day (pastTheRun) ahead of the database's,
// as on a host whose clock runs fast, and the browser is 30 s ahead of that server. The mark lies
// inside the server's one-minute allowance, so the route must take it, and a day past the
// database's now(), so the reply counts unread only because the store clamped the mark to that
// now(). The server's clock does not move, so both hold however slowly the run goes.
func TestAFastBrowserClockNeitherHidesNorUncountsTheNextReply(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"read_through", "cleared_before"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			server := clocktest.New(testserver.DatabaseNow(t, database.Pool).Add(apitest.PastTheRun))
			handler, _, _, reply, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{Store: database, Clock: server})
			ahead := server.Now().Add(30 * time.Second).UTC().Format(time.RFC3339Nano)
			marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{field: ahead}, "alice")
			if marked.Code != http.StatusOK {
				t.Fatalf("mark 30s ahead of the server's clock: status=%d body=%s", marked.Code, marked.Body.String())
			}
			reply("Arrived inside the gap.")
			if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
				t.Fatalf("after a reply inside the gap: %#v, want it counted unread", got)
			}
		})
	}
}

// A read mark or Clear is announced on the live event feed with the login it belongs to, so the
// viewer's other open tabs and devices refresh their badge instead of waiting for a focus.
func TestAgentStateWriteAnnouncesItselfToTheViewersOtherDevices(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": time.Now().UTC().Format(time.RFC3339Nano),
	}, "alice")
	if marked.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	var login, session string
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->>'login', payload->>'session_id' from events where type = 'user_agent_state.updated'
	`).Scan(&login, &session); err != nil {
		t.Fatalf("read the user_agent_state.updated event: %v", err)
	}
	if login != "alice" || session != "s1" {
		t.Fatalf("event names %s/%s, want alice/s1", login, session)
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"user_agent_state.updated-writer.json", map[string]any{
		"login": "alice", "session_id": "s1",
	})
}

func seedConversations(t *testing.T, database *store.Store, count int, issueKey *string, login, tag string) {
	t.Helper()
	author := fmt.Sprintf(`{"kind":"user","id":%q}`, login)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		select $2, $3::jsonb, $4 || ' question ' || n, 'session:s1', null
		from generate_series(1, $1) as n
	`, count, issueKey, author, tag); err != nil {
		t.Fatalf("seed %s roots: %v", tag, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		select issue_key, '{"kind":"session","id":"s1"}'::jsonb, $1 || ' answer', target, id
		from messages where in_reply_to is null and body like $1 || ' question %'
	`, tag); err != nil {
		t.Fatalf("seed %s replies: %v", tag, err)
	}
}

// The unread term of the window has no ceiling, because it is exactly what the count counts: 60
// unread conversations come back beside the 50 that moved last, and one read mark over the window
// clears the badge with every reply already shown.
func TestTheWindowReturnsEveryUnreadConversationBesideTheFiftyMostActive(t *testing.T) {
	t.Parallel()
	handler, database, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	seedConversations(t, database, 60, nil, "alice", "unread")
	issue := apitest.CreateInteractionIssue(t, handler, "WINDOW", "Issue traffic", "seed")
	seedConversations(t, database, 50, &issue.Key, "alice", "busier")

	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 60 {
		t.Fatalf("before opening the view: %#v, want 60 unread replies", got)
	}
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	seen := map[string]bool{}
	unread, busier := 0, 0
	var newestReply string
	for _, read := range window {
		if seen[read.Message.ID] {
			t.Fatalf("conversation %s is in the window twice", read.Message.ID)
		}
		seen[read.Message.ID] = true
		switch {
		case strings.HasPrefix(read.Message.Body, "unread question"):
			unread++
		case strings.HasPrefix(read.Message.Body, "busier question"):
			busier++
		}
		for _, reply := range read.Replies {
			if reply.Author.Kind == "session" && (newestReply == "" || reply.CreatedAt.Format(time.RFC3339Nano) > newestReply) {
				newestReply = reply.CreatedAt.Format(time.RFC3339Nano)
			}
		}
	}
	if unread != 60 || busier != 50 || len(window) != 110 {
		t.Fatalf("window = %d conversations (%d unread, %d busier), want 110 (60 unread and the 50 most active)", len(window), unread, busier)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": newestReply,
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("after one read mark over the window: %#v, want nothing unread", got)
	}
}

// The count and the window read one definition of an unread reply (unreadDirectRepliesCTE), so
// for every session the count equals the number of unread replies the window shows. The login is
// mixed-case on purpose: with a login whose raw and canonical forms are the same, a call site
// passing the raw one would pass this test while the window read zero roots.
func TestTheUnreadCountEqualsWhatTheWindowShowsForEverySession(t *testing.T) {
	t.Parallel()
	const login = "Alice"
	if login == model.CanonicalLogin(login) {
		t.Fatalf("the fixture login %q is already canonical, or this test stops testing the canonicalization it is named for", login)
	}
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, login)
	first := apitest.DecodeBody[model.Message](t, reply("The first answer."))
	seedConversations(t, database, 2, nil, login, "direct")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		select null, '{"kind":"user","id":"Alice"}'::jsonb, 'To another session', 'session:s2', null
	`); err != nil {
		t.Fatalf("seed s2: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		select null, '{"kind":"session","id":"s2"}'::jsonb, 'An answer from s2', target, id
		from messages where body = 'To another session'
	`); err != nil {
		t.Fatalf("seed s2 reply: %v", err)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "SHARED", "Issue traffic", "seed")
	seedConversations(t, database, 50, &issue.Key, login, "busier")
	marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s2/state", map[string]any{
		"read_through": time.Now().UTC().Format(time.RFC3339Nano),
	}, "alice")
	if marked.Code != http.StatusOK {
		t.Fatalf("mark s2 read: status=%d body=%s", marked.Code, marked.Body.String())
	}

	states := apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "ALICE"))
	if len(states) == 0 {
		t.Fatalf("no per-session state for ALICE, want s1 and s2")
	}
	for _, session := range []string{"s1", "s2"} {
		counted := states[session].UnreadReplies
		shown := unreadRepliesShownInWindow(t, handler, session, states[session])
		if counted != shown {
			t.Fatalf("session %s: unread_replies=%d, window shows %d unread replies; the count and the window disagree", session, counted, shown)
		}
	}
	if states["s1"].UnreadReplies == 0 {
		t.Fatalf("session s1 counts nothing unread, so the equality above proves nothing; first reply %s", first.ID)
	}
	if root.Target == nil {
		t.Fatalf("the fixture's root has no target")
	}
	assertRootCarriesDelivery(t, database, root.ID, "s1")
}

func unreadRepliesShownInWindow(t *testing.T, handler http.Handler, sessionID string, state core.UserAgentStateForTest) int {
	t.Helper()
	watermark := time.Time{}
	for _, at := range []*string{state.ReadThrough, state.ClearedBefore} {
		if at == nil {
			continue
		}
		if parsed := apitest.ParseTimestamp(t, *at); parsed.After(watermark) {
			watermark = parsed
		}
	}
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+sessionID+"/messages", nil, "ALICE"))
	shown := 0
	for _, read := range window {
		if !read.Unread {
			continue
		}
		for _, reply := range read.Replies {
			if reply.Author.Kind == "session" && reply.Author.ID == sessionID && reply.CreatedAt.After(watermark) {
				shown++
			}
		}
	}
	return shown
}

// The window's top term is the 50 conversations that moved last, where moving is the newest
// message anywhere in the conversation, not the root's own age: an old question answered a moment
// ago is the one the Agents page opens on. Ordering or limiting `messages` before the reply walk
// would make it "the 50 most recently created" and drop this conversation, which is the same
// defect the unread union fixes, for a conversation the viewer has already read.
func TestAnOldConversationAnsweredNowIsInsideTheWindow(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	seedConversations(t, database, 50, nil, "bob", "quiet")
	if _, err := database.Pool.Exec(context.Background(), `
		delete from messages where body like 'quiet answer%'
	`); err != nil {
		t.Fatalf("drop the quiet answers: %v", err)
	}
	answer := apitest.DecodeBody[model.Message](t, reply("Answered now, long after the question."))
	read := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": answer.CreatedAt,
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("%#v, want the reply read, so only the activity order can keep its conversation in the window", got)
	}

	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	if len(window) != 50 {
		t.Fatalf("window = %d conversations, want the 50 that moved last", len(window))
	}
	if window[0].Message.ID != root.ID {
		t.Fatalf("window opens on %s, want %s: the oldest question, answered last", window[0].Message.ID, root.ID)
	}
}

// This test and TestAnOldConversationAnsweredNowIsInsideTheWindow read alike and are not one
// test: that one fails if the ranking drifts to the root's own created_at, this one if it ranks
// on direct replies alone. Merging them would drop whichever mutation the survivor does not see.
//
// A conversation moves on its newest message wherever it sits: a reply to a reply, deep in the
// chain, is what brings an old question back to the top. Ranking roots on their own created_at,
// or on their direct replies alone, would bury it under a newer question nobody has touched.
func TestAConversationMovesOnActivityDeepInItsChain(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	assertRootCarriesDelivery(t, database, root.ID, "s1")
	first := apitest.DecodeBody[model.Message](t, reply("On it."))
	newer := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "A newer question nobody has touched.", "delivery": "aside",
	}, "alice"))
	deep := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "And here is the detail.", "delivery": "aside", "in_reply_to": first.ID,
	}, "alice")
	if deep.Code != http.StatusCreated {
		t.Fatalf("deep reply: status=%d body=%s", deep.Code, deep.Body.String())
	}
	deepest := apitest.DecodeBody[model.Message](t, deep)
	read := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": deepest.CreatedAt,
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("%#v, want everything read, so only the activity order can rank these", got)
	}
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	if len(window) != 2 || window[0].Message.ID != root.ID || window[1].Message.ID != newer.ID {
		ids := []string{}
		for _, read := range window {
			ids = append(ids, read.Message.ID)
		}
		t.Fatalf("window = %v, want [%s (answered deep in its chain) %s]", ids, root.ID, newer.ID)
	}
}

// A root the session reaches only through a delivery - targeted at a role rather than at the
// session - is a conversation the window lists by activity, and never an unread one: it is not a
// direct message this viewer sent that session. The count and the window agree on that, as they
// do on everything else.
func TestADeliveredOnlyConversationIsListedAndCountsNothingUnread(t *testing.T) {
	t.Parallel()
	const login = "Alice"
	handler, database, _, _, _ := testserver.DirectConversationFrom(t, login)
	var rootID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		values (null, $1::jsonb, 'A role question the session answered', 'role:planner', null)
		returning id::text
	`, `{"kind":"user","id":"`+login+`"}`).Scan(&rootID); err != nil {
		t.Fatalf("seed the role-targeted root: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, 1, 'aside', 's1', 'sent')
	`, rootID); err != nil {
		t.Fatalf("seed its delivery to s1: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body, target, in_reply_to)
		values (null, '{"kind":"session","id":"s1"}'::jsonb, 'The session answered it.', 'role:planner', $1::uuid)
	`, rootID); err != nil {
		t.Fatalf("seed its reply: %v", err)
	}

	states := apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "ALICE"))
	if got := states["s1"].UnreadReplies; got != 0 {
		t.Fatalf("unread_replies = %d, want 0: a delivered-only root is not a direct message this viewer sent", got)
	}
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "ALICE"))
	listed := false
	for _, read := range window {
		if read.Message.ID == rootID {
			listed = true
			if read.Unread {
				t.Fatalf("the delivered-only conversation %s is marked unread", rootID)
			}
		}
	}
	if !listed {
		t.Fatalf("window of %d conversations does not list the delivered-only conversation %s", len(window), rootID)
	}
	if shown := unreadRepliesShownInWindow(t, handler, "s1", states["s1"]); shown != states["s1"].UnreadReplies {
		t.Fatalf("session s1: unread_replies=%d, window shows %d", states["s1"].UnreadReplies, shown)
	}
}

func assertRootCarriesDelivery(t *testing.T, database *store.Store, rootID, sessionID string) {
	t.Helper()
	var deliveries int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from message_deliveries where message_id = $1::uuid and session_id = $2
	`, rootID, sessionID).Scan(&deliveries); err != nil {
		t.Fatalf("read %s deliveries: %v", rootID, err)
	}
	if deliveries == 0 {
		t.Fatalf("root %s carries no delivery to %s, so this fixture no longer covers the window's delivered branch", rootID, sessionID)
	}
}

// The flag a conversation comes back with is the read mark's verdict, not "this session has
// replied here". It hangs off directConversationFrom, as
// TestARootInBothCandidateBranchesIsListedOnce does, so a change to that helper fails both at
// once, which is the point of sharing it.
func TestTheWindowsUnreadFlagIsReadAgainstTheMarkNotThePresenceOfAReply(t *testing.T) {
	t.Parallel()
	handler, _, readRoot, replyToRead, _ := testserver.DirectConversationFrom(t, "alice")
	readReply := apitest.DecodeBody[model.Message](t, replyToRead("Answered, and read."))

	followed := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "A question its session answered twice.", "delivery": "aside",
	}, "alice"))
	answer := func(body string, followUp bool) model.Message {
		t.Helper()
		query := ""
		if followUp {
			query = "?follow_up=true"
		}
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+followed.ID+"/reply"+query, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": body,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("answer %q: status=%d body=%s", body, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, response)
	}
	firstAnswer := answer("The first answer, which they read.", false)

	mark := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": firstAnswer.CreatedAt,
	}, "alice")
	if mark.Code != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", mark.Code, mark.Body.String())
	}
	followUp := answer("And the follow-up, which they have not.", true)

	state := testserver.UnreadReplies(t, handler, "alice", "s1")
	if state.ReadThrough == nil {
		t.Fatalf("%#v, want a read mark", state)
	}
	watermark := apitest.ParseTimestamp(t, *state.ReadThrough)

	if readReply.CreatedAt.After(watermark) {
		t.Fatalf("the read conversation's reply %s is after the mark; it must be at or before it", readReply.ID)
	}
	if firstAnswer.CreatedAt.After(watermark) {
		t.Fatalf("the followed conversation's first answer %s is after the mark, so it holds no read reply", firstAnswer.ID)
	}
	if !followUp.CreatedAt.After(watermark) {
		t.Fatalf("the follow-up %s is not after the mark, so nothing is unread", followUp.ID)
	}

	if state.UnreadReplies != 1 {
		t.Fatalf("unread_replies = %d, want 1: the follow-up alone", state.UnreadReplies)
	}
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	flags := map[string]bool{}
	for _, read := range window {
		flags[read.Message.ID] = read.Unread
	}
	if flags[readRoot.ID] {
		t.Fatalf("the read conversation %s is flagged unread: the flag is the presence of a reply, not a verdict against the mark", readRoot.ID)
	}
	if !flags[followed.ID] {
		t.Fatalf("the followed conversation %s is not flagged unread, though its follow-up is after the mark", followed.ID)
	}
	if shown := unreadRepliesShownInWindow(t, handler, "s1", state); shown != 1 {
		t.Fatalf("the window shows %d unread replies, want 1: the follow-up, not the first answer the viewer already read", shown)
	}
}

// A reply read by its id (read_replies, what the broadcast page writes for the replies it shows)
// is read, and nothing else moves: the session's older reply to another message, which the read
// mark would have covered, and a reply that arrives after, both stay unread, in the count and in
// the window's flags alike. The login is mixed-case so a write and a read keyed on two spellings
// of it would show up as a mark that marks nothing.
func TestRepliesReadByIDMarkOnlyThoseReplies(t *testing.T) {
	t.Parallel()
	handler, _, older, reply, _ := testserver.DirectConversationFrom(t, "Alice")
	olderAnswer := apitest.DecodeBody[model.Message](t, reply("The older answer, never shown."))
	shownRoot := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "The question the page shows.", "delivery": "aside",
	}, "Alice"))
	answerShown := func(body string) model.Message {
		t.Helper()
		response := apitest.ReplyTo(t, handler, shownRoot.ID, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("answer %q: status=%d body=%s", body, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, response)
	}
	shown := answerShown("The answer the page shows.")
	if !shown.CreatedAt.After(olderAnswer.CreatedAt) {
		t.Fatalf("the shown answer %s is not newer than %s, so a read mark through it would not cover the older one", shown.CreatedAt, olderAnswer.CreatedAt)
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 2 {
		t.Fatalf("before reading: %#v, want both answers unread", got)
	}

	marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_replies": []string{shown.ID},
	}, "aLiCe")
	if marked.Code != http.StatusOK {
		t.Fatalf("read by id: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if answered := apitest.DecodeBody[core.UserAgentStateForTest](t, marked); answered.UnreadReplies != 1 || answered.ReadThrough != nil {
		t.Fatalf("the PUT answered %#v, want the older answer alone unread and no read mark", answered)
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("after reading the shown answer: %#v, want the older answer still unread", got)
	}
	if entry := testserver.WindowEntry(t, handler, "alice", "s1", older.ID); !entry.Unread {
		t.Fatalf("the conversation holding the older answer lost its unread flag")
	}
	if entry := testserver.WindowEntry(t, handler, "alice", "s1", shownRoot.ID); entry.Unread {
		t.Fatalf("the conversation whose only answer was read by id is still flagged unread")
	}

	answerShown("A follow-up the page has not shown yet.")
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 2 {
		t.Fatalf("after a newer answer: %#v, want it and the older answer unread", got)
	}
	if entry := testserver.WindowEntry(t, handler, "alice", "s1", shownRoot.ID); !entry.Unread {
		t.Fatalf("the conversation with a newer answer is not flagged unread")
	}
}

// read_replies names the session's own messages; anything else is refused before a row is
// written, so every row the table holds names a message the path's session wrote.
func TestRepliesReadByIDRefuseAnythingButTheSessionsOwnMessages(t *testing.T) {
	t.Parallel()
	handler, root, reply, _ := directConversation(t)
	answer := apitest.DecodeBody[model.Message](t, reply("On it."))
	for _, refusal := range []struct {
		name, session string
		ids           []string
	}{
		{"the viewer's own message", "s1", []string{answer.ID, root.ID}},
		{"an id that is no message", "s1", []string{"00000000-0000-4000-8000-000000000000"}},
		{"a string that is no uuid", "s1", []string{"not-an-id"}},
		{"another session's message", "s2", []string{answer.ID}},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/"+refusal.session+"/state", map[string]any{
				"read_replies": refusal.ids,
			}, "alice")
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "INVALID_STATE") {
				t.Fatalf("status=%d body=%s, want 400 INVALID_STATE", refused.Code, refused.Body.String())
			}
		})
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 {
		t.Fatalf("after the refusals: %#v, want the answer still unread", got)
	}
}

// An id passes as any form uuid.Parse reads, and the write and its check take the canonical form,
// the one Postgres takes, so a form Postgres refuses (urn:uuid:) never reaches it and is not a 500
// where the route documents 400 INVALID_STATE for what it refuses.
func TestRepliesReadByIDTakeEveryFormOfAnIDThatParses(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name  string
		write func(id string) string
	}{
		{"urn", func(id string) string { return "urn:uuid:" + id }},
		{"braced upper case", func(id string) string { return "{" + strings.ToUpper(id) + "}" }},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			handler, _, reply, _ := directConversation(t)
			answer := apitest.DecodeBody[model.Message](t, reply("On it."))
			marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
				"read_replies": []string{form.write(answer.ID)},
			}, "alice")
			if marked.Code != http.StatusOK {
				t.Fatalf("read %s by id: status=%d body=%s", form.write(answer.ID), marked.Code, marked.Body.String())
			}
			if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
				t.Fatalf("after reading the answer by id: %#v, want nothing unread", got)
			}
		})
	}
}

// Reading by id replies that are already read changes nothing, so it records nothing: no
// user_agent_state.updated event, which would refetch the badge in every tab the viewer has open.
// A broadcast page sends its replies again on each visit while the session has an unread reply
// elsewhere. A read that adds a reply still announces itself.
func TestRepliesReadByIDAgainRecordNoEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, reply, _ := testserver.DirectConversationFrom(t, "alice")
	answer := apitest.DecodeBody[model.Message](t, reply("On it."))
	announced := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from events where type = 'user_agent_state.updated'
		`).Scan(&count); err != nil {
			t.Fatalf("count user_agent_state.updated events: %v", err)
		}
		return count
	}
	read := func(ids ...string) {
		t.Helper()
		marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
			"read_replies": ids,
		}, "alice")
		if marked.Code != http.StatusOK {
			t.Fatalf("read %v by id: status=%d body=%s", ids, marked.Code, marked.Body.String())
		}
	}

	read(answer.ID)
	if got := announced(); got != 1 {
		t.Fatalf("after the first read: %d events, want 1", got)
	}
	read(answer.ID)
	if got := announced(); got != 1 {
		t.Fatalf("after reading the same reply again: %d events, want still 1", got)
	}
	followUp := apitest.DecodeBody[model.Message](t, reply("Done."))
	read(answer.ID, followUp.ID)
	if got := announced(); got != 2 {
		t.Fatalf("after a read that adds the follow-up: %d events, want 2", got)
	}
}

func readByIDRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	read, err := database.Pool.Query(context.Background(), `
		select login || '/' || reply_id::text from user_agent_reply_read order by 1
	`)
	if err != nil {
		t.Fatalf("read user_agent_reply_read: %v", err)
	}
	rows, err := pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read user_agent_reply_read: %v", err)
	}
	return rows
}

func seedDirectAnswer(t *testing.T, database *store.Store, login, sessionID string) string {
	t.Helper()
	var answer string
	if err := database.Pool.QueryRow(context.Background(), `
		with root as (
			insert into messages (issue_key, author, body, target, in_reply_to)
			values (null, jsonb_build_object('kind', 'user', 'id', $1::text), 'A question', 'session:' || $2, null)
			returning id, target
		)
		insert into messages (issue_key, author, body, target, in_reply_to)
		select null, jsonb_build_object('kind', 'session', 'id', $2::text), 'An answer', target, id from root
		returning id::text
	`, login, sessionID).Scan(&answer); err != nil {
		t.Fatalf("seed %s's answer to %s: %v", sessionID, login, err)
	}
	return answer
}

// A reply at or before the session's read mark is read whatever user_agent_reply_read holds, so
// the write that moves the mark deletes the rows of that viewer's replies from that session it
// passes, and only those: a reply read by id that the mark has not reached keeps its row and stays
// read, and so do the viewer's rows for another session and another viewer's rows for this one,
// though their replies are older than the mark. The login is mixed-case so a delete keyed on
// another spelling would leave rows.
func TestAReadMarkDeletesTheRowsOfRepliesItPasses(t *testing.T) {
	t.Parallel()
	handler, database, _, reply, _ := testserver.DirectConversationFrom(t, "Alice")
	otherSession := seedDirectAnswer(t, database, "alice", "s2")
	apitest.PutAgentState(t, handler, "Alice", "s2", map[string]any{"read_replies": []string{otherSession}})
	bobsRoot := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Bob's question.", "delivery": "aside",
	}, "bob"))
	otherLogin := apitest.DecodeBody[model.Message](t, apitest.ReplyTo(t, handler, bobsRoot.ID, "Bob's answer."))
	apitest.PutAgentState(t, handler, "bob", "s1", map[string]any{"read_replies": []string{otherLogin.ID}})
	first := apitest.DecodeBody[model.Message](t, reply("First."))
	second := apitest.DecodeBody[model.Message](t, reply("Second."))
	if !second.CreatedAt.After(first.CreatedAt) || !first.CreatedAt.After(otherLogin.CreatedAt) {
		t.Fatalf("answers at %s, %s and %s, want each after the one before", otherLogin.CreatedAt, first.CreatedAt, second.CreatedAt)
	}
	apitest.PutAgentState(t, handler, "Alice", "s1", map[string]any{"read_replies": []string{first.ID, second.ID}})
	apitest.PutAgentState(t, handler, "Alice", "s1", map[string]any{"read_through": first.CreatedAt})
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("after a read mark through the first answer: %#v, want nothing unread", got)
	}
	apitest.PutAgentState(t, handler, "Alice", "s1", map[string]any{"read_through": second.CreatedAt})
	for _, viewer := range []struct{ login, session string }{{"alice", "s1"}, {"alice", "s2"}, {"bob", "s1"}} {
		if got := testserver.UnreadReplies(t, handler, viewer.login, viewer.session); got.UnreadReplies != 0 {
			t.Fatalf("%s's %s after the read mark: %#v, want nothing unread", viewer.login, viewer.session, got)
		}
	}
}

// Reading by id a reply the session's read mark has already passed changes nothing: no row comes
// back for the mark to delete again, and no event goes out. A broadcast page revisited while the
// session has an unread reply elsewhere sends such replies again.
func TestRepliesReadByIDThatAReadMarkPassedRecordNothing(t *testing.T) {
	t.Parallel()
	handler, database, _, reply, _ := testserver.DirectConversationFrom(t, "alice")
	answer := apitest.DecodeBody[model.Message](t, reply("On it."))
	announced := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from events where type = 'user_agent_state.updated'
		`).Scan(&count); err != nil {
			t.Fatalf("count user_agent_state.updated events: %v", err)
		}
		return count
	}

	apitest.PutAgentState(t, handler, "alice", "s1", map[string]any{"read_replies": []string{answer.ID}})
	apitest.PutAgentState(t, handler, "alice", "s1", map[string]any{"read_through": answer.CreatedAt})
	if got := readByIDRows(t, database); len(got) != 0 {
		t.Fatalf("after a read mark through the answer: rows %v, want none", got)
	}
	before := announced()
	apitest.PutAgentState(t, handler, "alice", "s1", map[string]any{"read_replies": []string{answer.ID}})
	if got := readByIDRows(t, database); len(got) != 0 {
		t.Fatalf("after reading by id an answer the mark passed: rows %v, want none", got)
	}
	if got := announced(); got != before {
		t.Fatalf("after reading by id an answer the mark passed: %d events, want still %d", got, before)
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 0 {
		t.Fatalf("after reading by id an answer the mark passed: %#v, want nothing unread", got)
	}
}

// Two writes naming the same new replies in opposite orders both land: each takes its row locks in
// the ids' own order, so neither waits on the other in a cycle, which Postgres ends by killing one
// of them (40P01) and the route answers that valid write 500. Every round reads a fresh batch,
// since only rows not yet written take the locks two inserters contend for.
func TestOverlappingRepliesReadByIDInOppositeOrdersBothLand(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	const rounds, size = 20, 40
	var failures []string
	write := func(batch []string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
				"read_replies": batch,
			}, "alice")
		}
	}
	for round := range rounds {
		seeded, err := database.Pool.Query(context.Background(), `
			insert into messages (issue_key, author, body, target, in_reply_to)
			select null, '{"kind":"session","id":"s1"}'::jsonb, 'Batch answer ' || n, 'session:s1', $1::uuid
			from generate_series(1, $2::int) as n
			returning id::text
		`, root.ID, size)
		if err != nil {
			t.Fatalf("seed round %d: %v", round, err)
		}
		ids, err := pgx.CollectRows(seeded, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("seed round %d: %v", round, err)
		}
		reversed := slices.Clone(ids)
		slices.Reverse(reversed)
		forward, backward := apitest.Race(t, round, write(ids), write(reversed))
		for _, response := range []*httptest.ResponseRecorder{forward, backward} {
			if response.Code != http.StatusOK {
				failures = append(failures, fmt.Sprintf("round %d: %d %s", round, response.Code, response.Body.String()))
			}
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d writes failed, first: %s", len(failures), 2*rounds, failures[0])
	}
}

// The candidate roots are read as two indexed branches unioned, so a root that is in both - one
// targeted at the session that also carries a delivery to it - must come back once. `union all`
// would list it twice.
func TestARootInBothCandidateBranchesIsListedOnce(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")

	var targeted, delivered int
	if err := database.Pool.QueryRow(context.Background(), `
		select
			(select count(*) from messages where id = $1::uuid and in_reply_to is null
			   and target = 'session:s1'),
			(select count(*) from message_deliveries where message_id = $1::uuid and session_id = 's1')
	`, root.ID).Scan(&targeted, &delivered); err != nil {
		t.Fatalf("read the root's branches: %v", err)
	}
	if targeted != 1 || delivered < 1 {
		t.Fatalf("root %s is targeted=%d delivered=%d, want it in both candidate branches",
			root.ID, targeted, delivered)
	}

	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	seen := 0
	for _, read := range window {
		if read.Message.ID == root.ID {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("the window lists %s %d times, want once: a root in both candidate branches is one conversation", root.ID, seen)
	}
}
