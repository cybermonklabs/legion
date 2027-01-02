//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func directPostCount(t *testing.T, rig *testserver.DirectPostRig) string {
	t.Helper()
	var count string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', (select count(*) from comments), (select count(*) from comment_mentions),
		                      (select count(*) from comment_deliveries), (select count(*) from delivery_intents),
		                      (select count(*) from comment_send_request_keys))`).Scan(&count); err != nil {
		t.Fatalf("count the posts: %v", err)
	}
	return count
}

// TestADirectPostDeliversOnlyToItsSession: a direct post goes to its session, and the request names
// nobody. A create whose mentions list names anybody, the session itself among them, is refused 400
// MENTION_INPUT and stores nothing; one whose list is empty is stored. A session the body names is a
// plain reference: the post mentions S alone, opens attempts to S alone, and no send of it reaches T.
// A create that wrote the mentions it was sent, or read the body's parties as mentions, fails a row.
func TestADirectPostDeliversOnlyToItsSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	for _, mentions := range [][]string{
		{"session:" + apitest.StrangerSession},
		{"role:" + apitest.DirectRole},
		{"session:" + apitest.DirectSession, "session:" + apitest.StrangerSession},
		{"session:" + apitest.DirectSession},
		{"session:" + apitest.DirectSession, "session:" + apitest.DirectSession},
	} {
		before := directPostCount(t, rig)
		named := make([]map[string]any, len(mentions))
		for index, target := range mentions {
			named[index] = map[string]any{"target": target}
		}
		text := apitest.DirectText("A direct post naming " + strings.Join(mentions, " and "))
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
			map[string]any{"body": text, "delivery": "steer", "mentions": named}, "alice")
		apitest.RequireDirectRefusal(t, "a direct post mentioning "+strings.Join(mentions, ", "), response, http.StatusBadRequest, "MENTION_INPUT", "")
		if after := directPostCount(t, rig); after != before {
			t.Errorf("the refused direct post mentioning %v stored rows: %s, then %s", mentions, before, after)
		}
	}
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
		map[string]any{"body": apitest.DirectText("A direct post naming nobody"), "mentions": []any{}}, "alice"); response.Code != http.StatusCreated {
		t.Errorf("a direct post with an empty mentions list: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	text := apitest.DirectText("A direct post. Ask [@Beta](dispatch://agent/" + apitest.StrangerSession + ") too.")
	post := rig.Post(t, apitest.DirectSession, text)
	var mentions, attempts []string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select coalesce((select array_agg(target order by target) from comment_mentions where comment_id = $1), '{}'),
		       coalesce((select array_agg(distinct target) from comment_deliveries where comment_id = $1), '{}')`, post,
	).Scan(&mentions, &attempts); err != nil {
		t.Fatalf("read the mentions and attempts of %s: %v", post, err)
	}
	want := []string{"session:" + apitest.DirectSession}
	if !slices.Equal(mentions, want) || !slices.Equal(attempts, want) {
		t.Errorf("the direct post whose body names %s mentions %v with attempts to %v, want %v alone", apitest.StrangerSession, mentions, attempts, want)
	}
	sends := rig.Listened.SendsOf(text)
	for _, call := range sends {
		if call.Send.Session != apitest.DirectSession {
			t.Errorf("a send of the direct post went to session %q role %q, want %s alone", call.Send.Session, call.Send.Role, apitest.DirectSession)
		}
	}
	if len(sends) == 0 {
		t.Errorf("no send of the direct post reached Envoy, want one to %s", apitest.DirectSession)
	}
}

// TestAPostToASessionThatNoTargetCanNameIsRefused: a post to an id that session:<id> cannot hold is
// the caller's mistake, which each route that writes one answers 400 with its own code, storing
// nothing.
func TestAPostToASessionThatNoTargetCanNameIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	before := directPostCount(t, rig)
	for path, code := range map[string]string{
		"/api/v1/agents/%s/messages": "MESSAGE_INPUT", "/api/v2/agents/%s/messages": "MESSAGE_INPUT", "/api/v2/agents/%s/comments": "MENTION_INPUT",
	} {
		for _, session := range []string{"role:keeper", "keeper.one", "keeper@one"} {
			text := apitest.DirectText("A direct post to " + session)
			to := fmt.Sprintf(path, session)
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, to, map[string]any{"body": text, "delivery": "steer"}, "alice")
			apitest.RequireDirectRefusal(t, "a post to "+to, response, http.StatusBadRequest, code, text)
		}
	}
	if after := directPostCount(t, rig); after != before {
		t.Errorf("the refused direct posts stored rows: %s, then %s", before, after)
	}
}

// TestADirectPostCreateNeedsThePersonScope: the create is a person's, as POST
// /agents/{session_id}/messages is: the shared agent token, which holds no scope, is refused 403
// OAUTH_SCOPE_REQUIRED, and so is a token that proves a session and holds no person scope, each
// storing nothing. A create that took a session's actor, as the comment routes take it, fails.
func TestADirectPostCreateNeedsThePersonScope(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	before := directPostCount(t, rig)
	text := apitest.DirectText("A direct post an agent sent")
	for credential, response := range map[string]func() *httptest.ResponseRecorder{
		"under the shared agent token": func() *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
				map[string]any{"body": text, "delivery": "steer", "actor": apitest.SessionActorOf(apitest.StrangerSession)})
		},
		"under a session's token": func() *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(apitest.StrangerSession, false), http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
				map[string]any{"body": text, "delivery": "steer"})
		},
	} {
		apitest.RequireDirectRefusal(t, "a direct post "+credential, response(), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
	}
	if after := directPostCount(t, rig); after != before {
		t.Errorf("the refused direct posts stored rows: %s, then %s", before, after)
	}
}

// TestAPostThroughAnAgentsTokenIsNeverATurn: a person's direct post through a token of theirs
// that an agent holds is recorded with that token's act beside the person, as actingPerson
// records it, so the session reads it as a card and never takes it as the person's own turn (the
// take refuses a post whose author carries an act); the same post from the person's browser
// carries none. A create that recorded the person alone fails the first row.
func TestAPostThroughAnAgentsTokenIsNeverATurn(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		apitest.DirectSession: {Title: "alpha", Capabilities: []string{"btw", "aside", "steer"}},
	}, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun, Relay: true})
	caller := testserver.NewBrokerCaller(t)
	token := "person-" + apitest.DirectSession
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = apitest.StrangerSession
	rig.Broker.Says(token, answer)
	for _, row := range []struct {
		name    string
		send    func(text string) *httptest.ResponseRecorder
		withAct bool
	}{
		{"through the person's token an agent holds", func(text string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments", token,
				map[string]any{"body": text, "delivery": "steer"}))
		}, true},
		{"from the person's browser", func(text string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments", map[string]any{"body": text, "delivery": "steer"}, "alice")
		}, false},
	} {
		text := apitest.DirectText("A direct post " + row.name)
		response := row.send(text)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", row.name, response.Code, response.Body.String())
		}
		var author model.Actor
		if err := rig.Database.Pool.QueryRow(context.Background(), `select author from comments where body = $1`, text).Scan(&author); err != nil {
			t.Fatalf("%s: read the stored author: %v", row.name, err)
		}
		if author.Kind != "user" || author.ID != "alice" || (author.Act != nil) != row.withAct {
			t.Errorf("%s: the post is stored as %+v (act %+v), want alice with an act %t", row.name, author, author.Act, row.withAct)
		}
	}
}

// TestADirectThreadTakesNoFollowAndItsReplyReachesOnlyItsSession: a direct conversation reaches its
// session alone. A follow of its thread is refused (409 NOT_AN_ISSUE_MESSAGE), and a follow row
// written beside the route for T does not make a person's reply in the conversation reach T: the
// reply is sent to S, and the outbox publishes nothing of it on T's subject. A reply in the
// conversation keeps the thread's head in reply_to and the post it answers in answers.
func TestADirectThreadTakesNoFollowAndItsReplyReachesOnlyItsSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	root := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post T follows"))
	apitest.RequireDirectRefusal(t, "a follow of the direct thread", apitest.BearerRequest(t, rig.Handler, http.MethodPut,
		"/api/v1/comments/"+root+"/followers/"+apitest.StrangerSession, map[string]any{"actor": apitest.SessionActorOf(apitest.StrangerSession)}), http.StatusConflict, "NOT_AN_ISSUE_MESSAGE", "")
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`with link as (
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1, 'followed_by', 'session', $2, now(), '{"kind":"user","id":"alice"}', 0))
		insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1::uuid, $2, true, now())`, root, apitest.StrangerSession); err != nil {
		t.Fatalf("write T's follow of the direct thread: %v", err)
	}
	text := apitest.DirectText("A person's reply in the direct conversation")
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
		map[string]any{"body": text, "delivery": "steer", "reply_to": root}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("alice's reply in the direct conversation: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	reply := apitest.DecodeBody[struct {
		ID              string  `json:"id"`
		ReplyTo         *string `json:"reply_to"`
		Answers         *string `json:"answers"`
		DirectSessionID *string `json:"direct_session_id"`
	}](t, response)
	if reply.ReplyTo == nil || *reply.ReplyTo != root || reply.Answers == nil || *reply.Answers != root ||
		reply.DirectSessionID == nil || *reply.DirectSessionID != apitest.DirectSession {
		t.Errorf("the reply answers reply_to %v answers %v in the conversation of %v, want %s, %s and %s", reply.ReplyTo, reply.Answers, reply.DirectSessionID, root, root, apitest.DirectSession)
	}
	testserver.AwaitIntentsSettled(t, rig.Database, reply.ID)
	sends := rig.Listened.SendsOf(text)
	if len(sends) == 0 || slices.ContainsFunc(sends, func(call envoytest.Call) bool { return !call.About(apitest.DirectSession) }) {
		t.Errorf("the reply was sent %+v, want to %s alone", sends, apitest.DirectSession)
	}
	testwait.Until(t, "the outbox to publish the reply's events", func() (int, bool) {
		var unpublished int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select count(*) from event_delivery
			where (payload ->> 'id' = $1 or payload ->> 'comment_id' = $1) and published_at is null`, reply.ID).Scan(&unpublished); err != nil {
			t.Fatalf("read the reply's unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
	})
	topics := rig.Published.TopicsAbout(t, reply.ID)
	for _, topic := range topics {
		if strings.Contains(topic, apitest.StrangerSession) {
			t.Errorf("the outbox published the reply on %s, T's subject: a follow reached a direct conversation (topics %v)", topic, topics)
		}
	}
}

// TestADirectPostsEventsCarryNoProject: a direct post's events, its comment.created, its attempt's
// receipt and its session's answer's comment.answered, name no issue, no document and no project,
// and each carries the conversation's session as direct_session_id, which owns it
// (agent:<session>). An event of a direct post written with a project would route to the
// project's subscribers.
func TestADirectPostsEventsCarryNoProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post whose events name no project"))
	answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 1, "body": "The direct post, answered."})
	if answered.Code != http.StatusCreated {
		t.Fatalf("S's answer at direct-replies: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	reply := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, answered).ID
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select type, issue_key, artifact_id::text, project_key, payload->>'direct_session_id'
		from events where payload->>'id' = any($1) or payload->>'comment_id' = any($1)
		order by id`, []string{post, reply})
	if err != nil {
		t.Fatalf("read the direct post's events: %v", err)
	}
	type event struct {
		kind                     string
		issue, artifact, project *string
		session                  *string
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event, error) {
		var e event
		return e, row.Scan(&e.kind, &e.issue, &e.artifact, &e.project, &e.session)
	})
	if err != nil {
		t.Fatalf("read the direct post's events: %v", err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.kind)
		if e.issue != nil || e.artifact != nil || e.project != nil {
			t.Errorf("the %s of the direct post names issue %v document %v project %v, want none", e.kind, e.issue, e.artifact, e.project)
		}
		if e.session == nil || *e.session != apitest.DirectSession {
			t.Errorf("the %s of the direct post carries direct_session_id %v, want %s", e.kind, e.session, apitest.DirectSession)
		}
	}
	for _, want := range []string{"comment.created", "comment.delivery", "comment.answered"} {
		if !slices.Contains(kinds, want) {
			t.Errorf("the direct post's events are %v, want a %s among them", kinds, want)
		}
	}
}

// TestADirectPostCreateAnswersTheOutcomeTheRelaySettled: on the server's fake clock, the create of
// a direct post waits up to a second for the relay's outcome of its attempt and answers the
// attempt as the relay settled it - sent, queued for a stopped session - or pending once nothing
// settled it within the second, as a direct message's create answers. Each act a direct post's
// attempt carries is answered as the relay settled it too: its urgency on the sent attempt, a
// model switch to a stopped session failed because the session is stopped, a command line sent, and
// a post to a session that Envoy knows nothing of queued by Dispatch itself. A create that answered
// at once, as an issue comment's does, answers pending in each settled row.
func TestADirectPostCreateAnswersTheOutcomeTheRelaySettled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAnswersRig(t)
	for _, row := range []struct {
		name, session, body string
		extra               map[string]any
		advance             time.Duration
		state               string
		check               func(model.CommentDelivery) bool
	}{
		{name: "the relay settles it sent 200 ms after the commit", session: "s-connected", advance: 200 * time.Millisecond, state: model.DeliveryStateSent},
		{name: "the relay settles it queued for a stopped session", session: "s-stopped", state: model.DeliveryStateQueued},
		{name: "nothing settles it within a second on the server's clock", session: "s-connected", advance: time.Second, state: model.DeliveryStatePending},
		{name: "an urgent post is settled sent with its urgency", session: "s-connected", extra: map[string]any{"urgency": "high"},
			advance: 200 * time.Millisecond, state: model.DeliveryStateSent,
			check: func(attempt model.CommentDelivery) bool { return core.DerefForTest(attempt.Urgency) == "high" }},
		{name: "a switch to a stopped session is settled failed", session: "s-stopped", body: "/model claude-opus", state: model.DeliveryStateFailed,
			check: func(attempt model.CommentDelivery) bool {
				return core.DerefForTest(attempt.Error) == "the session is stopped"
			}},
		{name: "a command post is settled sent", session: "s-connected", body: "/compact", advance: 200 * time.Millisecond, state: model.DeliveryStateSent},
		{name: "a post to a session the listener does not know is queued by Dispatch", session: "s-unknown", state: model.DeliveryStateQueued,
			check: func(attempt model.CommentDelivery) bool {
				return core.DerefForTest(attempt.SessionID) == "s-unknown" && attempt.EnvelopeID != nil
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := apitest.DirectText("A direct post whose create waits for the relay")
			if row.body != "" {
				text = row.body + "-" + strings.TrimSpace(apitest.DirectText(""))
			}
			release := rig.Listened.Hold(t)
			bound := rig.Fake.Now().Add(time.Second)
			body := map[string]any{"body": text, "delivery": "steer"}
			maps.Copy(body, row.extra)
			answered := rig.InBackgroundOn(t, context.Background(), &apitest.AnswersRequest{
				Method: http.MethodPost, Path: "/api/v2/agents/" + row.session + "/comments", Input: body,
			})
			post := testwait.Until(t, "the direct post to commit its delivery intent", func() (string, bool) {
				select {
				case answer := <-answered:
					t.Fatalf("the create answered %d %s before it committed a delivery intent", answer.Code, answer.Body.String())
				default:
				}
				var post string
				err := rig.Database.Pool.QueryRow(context.Background(),
					`select c.id::text from comments c join delivery_intents i on i.post_id = c.id where c.body = $1`, text).Scan(&post)
				return post, err == nil
			})
			testserver.RequireRelay(t, rig.Served)
			testwait.Until(t, "the create to wait for the relay's outcome, its bound armed at "+bound.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
				select {
				case answer := <-answered:
					t.Fatalf("the create answered %d %s before the relay settled its attempt: it does not wait for the relay's outcome", answer.Code, answer.Body.String())
				default:
				}
				armed := rig.Fake.Armed()
				return armed, slices.ContainsFunc(armed, bound.Equal)
			})
			rig.Fake.Advance(row.advance)
			if row.state != model.DeliveryStatePending {
				release()
			}
			answer := testwait.Receive(t, "the create's answer", answered)
			if answer.Code != http.StatusCreated {
				t.Fatalf("the create: status=%d body=%s, want 201", answer.Code, answer.Body.String())
			}
			var created struct {
				Deliveries []model.CommentDelivery `json:"deliveries"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &created); err != nil {
				t.Fatalf("decode the create's answer: %v", err)
			}
			if len(created.Deliveries) != 1 || created.Deliveries[0].State != row.state || (row.check != nil && !row.check(created.Deliveries[0])) {
				t.Errorf("the create answered the attempts %+v, want one %s as the row says", created.Deliveries, row.state)
			}
			release()
			testserver.AwaitIntentsSettled(t, rig.Database, post)
		})
	}
}
