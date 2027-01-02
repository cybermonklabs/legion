//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestMentionedCommentDeliversAndProjectsResolvedMention(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	sent := []map[string]any{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener delivery: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, input)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Comment mentions", "before")

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Please inspect this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create mentioned comment: status=%d body=%s", response.Code, response.Body.String())
	}
	var created struct {
		ID       string `json:"id"`
		Mentions []struct {
			Target    string  `json:"target"`
			Delivery  string  `json:"delivery"`
			SessionID *string `json:"session_id"`
		} `json:"mentions"`
		Deliveries []struct {
			Target string `json:"target"`
			State  string `json:"state"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created comment: %v", err)
	}
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" ||
		created.Mentions[0].Delivery != "steer" || created.Mentions[0].SessionID == nil ||
		*created.Mentions[0].SessionID != "s1" {
		t.Fatalf("created mentions = %#v, want the resolved default-steer session mention", created.Mentions)
	}
	if len(created.Deliveries) != 1 || created.Deliveries[0].Target != "session:s1" ||
		created.Deliveries[0].State != "pending" {
		t.Fatalf("created deliveries = %#v, want one pending session:s1 attempt", created.Deliveries)
	}
	if settled := testserver.SettledCommentDeliveries(t, database, created.ID); len(settled) != 1 ||
		settled[0].Target != "session:s1" || settled[0].State != "sent" {
		t.Fatalf("settled deliveries = %#v, want one sent session:s1 attempt", settled)
	}
	if len(sent) != 1 {
		t.Fatalf("listener sends = %#v, want exactly one mention delivery", sent)
	}
	frame, ok := sent[0]["payload"].(string)
	if !ok {
		t.Fatalf("listener payload = %#v, want JSON frame", sent[0])
	}
	var delivered struct {
		Event struct {
			Type    string `json:"type"`
			Payload struct {
				ID       string `json:"id"`
				Mentions []struct {
					Target    string  `json:"target"`
					Delivery  string  `json:"delivery"`
					SessionID *string `json:"session_id"`
				} `json:"mentions"`
			} `json:"payload"`
		} `json:"event"`
		Delivery struct {
			Attempt int    `json:"attempt"`
			Mode    string `json:"mode"`
			Comment string `json:"comment_id"`
			Target  string `json:"target"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(frame), &delivered); err != nil {
		t.Fatalf("decode mention delivery frame: %v", err)
	}
	if delivered.Event.Type != "comment.created" || delivered.Event.Payload.ID != created.ID ||
		len(delivered.Event.Payload.Mentions) != 1 || delivered.Event.Payload.Mentions[0].SessionID == nil ||
		*delivered.Event.Payload.Mentions[0].SessionID != "s1" || delivered.Delivery.Attempt != 1 ||
		delivered.Delivery.Mode != "steer" || delivered.Delivery.Comment != created.ID ||
		delivered.Delivery.Target != "session:s1" {
		t.Fatalf("mention delivery frame = %#v", delivered)
	}

	type mentioned struct {
		ID       string `json:"id"`
		Mentions []struct {
			Target string `json:"target"`
		} `json:"mentions"`
		Deliveries []struct {
			State string `json:"state"`
		} `json:"deliveries"`
	}
	comments := apitest.ReadWholeList[mentioned](t, handler, "/api/v2/issues/"+issue.Key+"/comments", "alice")
	if len(comments) != 1 || comments[0].ID != created.ID || len(comments[0].Mentions) != 1 ||
		comments[0].Mentions[0].Target != "session:s1" || len(comments[0].Deliveries) != 1 ||
		comments[0].Deliveries[0].State != "sent" {
		t.Fatalf("reloaded comments = %#v, want projected mention and sent delivery", comments)
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"comment.delivery"`) {
		t.Fatalf("mention delivery event: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestTheIssueCommentListKeepsMentionsAndAttemptsInOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SIDE", "Comment mentions and attempts", "A spec")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Check this."}, "alice")

	if _, err := database.Pool.Exec(t.Context(), `
		with mentions as (
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, 'session:s2', 'aside', 's2'), ($1, 'role:reviewer', 'steer', null)
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:s2', 2, 'btw', 's3', 'sent'),
		       ($1, 'session:s2', 1, 'aside', 's2', 'failed'),
		       ($1, 'session:s1', 3, 'steer', null, 'failed')
	`, comment.ID); err != nil {
		t.Fatalf("seed the comment's mentions and attempts: %v", err)
	}

	comments := apitest.ListIssueComments(t, handler, issue.Key)
	if len(comments) != 1 || comments[0].ID != comment.ID {
		t.Fatalf("listed comments = %#v, want only %s", comments, comment.ID)
	}
	got := comments[0]
	if len(got.Mentions) != 2 || got.Mentions[0].Target != "role:reviewer" || got.Mentions[0].SessionID != nil ||
		got.Mentions[1].Target != "session:s2" || core.DerefForTest(got.Mentions[1].SessionID) != "s2" {
		t.Errorf("listed mentions = %#v, want role:reviewer then session:s2 (resolved to s2), once each", got.Mentions)
	}
	if len(got.Deliveries) != 3 {
		t.Fatalf("listed deliveries = %#v, want all three attempts", got.Deliveries)
	}
	for index, want := range []struct {
		target, session string
		attempt         int
	}{{"session:s1", "", 3}, {"session:s2", "s2", 1}, {"session:s2", "s3", 2}} {
		attempt := got.Deliveries[index]
		if attempt.CommentID != comment.ID || attempt.Target != want.target ||
			attempt.Attempt != want.attempt || core.DerefForTest(attempt.SessionID) != want.session {
			t.Errorf("delivery %d = %#v, want %s attempt %d with session %q", index, attempt, want.target, want.attempt, want.session)
		}
	}
}

func TestReopenCommentClearsResolutionAndReprojects(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reopen comment", "before")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "resolve this", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": apitest.SessionActor(),
	}, "")
	resolve := func(t *testing.T) {
		t.Helper()
		resolved := apitest.PutCommentState(t, handler, root.ID, "resolved", "alice")
		if resolved.Code != http.StatusOK {
			t.Fatalf("resolve comment: status=%d body=%s", resolved.Code, resolved.Body.String())
		}
		if projection := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, root.ID); projection["resolved"] != true {
			t.Fatalf("resolved mark projection = %#v, want resolved", projection)
		}
	}
	requireReopened := func(t *testing.T, writer string) {
		t.Helper()
		stored := testserver.ReadThreadComment(t, handler, root.ID)
		if stored.Resolved || stored.ResolvedBy != nil || stored.ResolvedAt != nil {
			t.Fatalf("reopened comment = %#v, want unresolved without resolution metadata", stored)
		}
		if projection := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, root.ID); projection["resolved"] != false {
			t.Fatalf("reopened mark projection = %#v, want unresolved", projection)
		}
		reopened := apitest.EventWriters(t, handler, issue.Key, "comment.reopened")
		if len(reopened) == 0 || reopened[len(reopened)-1] != writer {
			t.Fatalf("the comment.reopened events record %v, want the newest by %s", reopened, writer)
		}
	}

	resolve(t)
	unnamed := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/comments/"+root.ID+"/state", map[string]any{"state": "open"})
	if code, _ := testserver.RefusalOf(t, unnamed); unnamed.Code != http.StatusBadRequest || code != "ACTOR_KIND" {
		t.Fatalf("the shared token's reopen naming no writer: status=%d body=%s, want 400 ACTOR_KIND", unnamed.Code, unnamed.Body.String())
	}
	if stored := testserver.ReadThreadComment(t, handler, root.ID); !stored.Resolved {
		t.Fatalf("the comment after the refused reopen = %#v, want it resolved still", stored)
	}
	shared := apitest.PutCommentState(t, handler, root.ID, "open", "")
	if shared.Code != http.StatusOK {
		t.Fatalf("the shared token's reopen naming its session: status=%d body=%s", shared.Code, shared.Body.String())
	}
	requireReopened(t, "session/"+apitest.SessionActor()["id"].(string))

	resolve(t)
	reopened := apitest.PutCommentState(t, handler, root.ID, "open", "bob")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen comment: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	requireReopened(t, "user/bob")

	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "reply", "reply_to": root.ID}, "alice")
	invalid := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+reply.ID+"/reopen", nil, "bob")
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_COMMENT"`) || !strings.Contains(invalid.Body.String(), "reopen the thread root") {
		t.Fatalf("reopen reply: status=%d body=%s", invalid.Code, invalid.Body.String())
	}

	ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which word?")
	underAsk := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the first", "ask_id": ask}, "alice")
	resolve(t)
	contract, state := testserver.NewTourContract(t), testserver.TableRoute(t, "PUT /api/v2/comments/{id}/state")
	reopens := len(apitest.EventWriters(t, handler, issue.Key, "comment.reopened"))
	for _, below := range []struct{ name, id string }{
		{"a reply of a resolved root", reply.ID}, {"a comment under an ask", underAsk.ID},
	} {
		refused := apitest.DispatchRequest(t, handler, state.Method, strings.Replace(state.Pattern, "{id}", below.id, 1), map[string]any{"state": "open"}, "bob")
		contract.HoldStatusOrDefault(t, state, refused)
		if code, words := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_COMMENT" || words != "reopen the thread root" {
			t.Errorf("open on %s: status=%d body=%s, want 400 INVALID_COMMENT", below.name, refused.Code, refused.Body.String())
		}
	}
	if stored := testserver.ReadThreadComment(t, handler, root.ID); !stored.Resolved {
		t.Errorf("the root after the refused reopens = %#v, want it resolved still", stored)
	}
	if after := len(apitest.EventWriters(t, handler, issue.Key, "comment.reopened")); after != reopens {
		t.Errorf("the refused reopens appended %d comment.reopened events, want none", after-reopens)
	}

	apitest.CloseIssue(t, handler, issue.Key)
	apitest.AssertRefusedOnClosedIssue(t, "a reply's reopen", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+reply.ID+"/reopen", nil, "bob"))
	apitest.AssertRefusedOnClosedIssue(t, "a reply's state open", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+reply.ID+"/state", map[string]any{"state": "open"}, "bob"))
}

func TestReplyToResolvedRootReopensIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply reopens root", "before")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	if response := apitest.PutCommentState(t, handler, root.ID, "resolved", "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve root: status=%d body=%s", response.Code, response.Body.String())
	}

	reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "new reply", "reply_to": root.ID,
	}, "bob")
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to resolved root: status=%d body=%s", reply.Code, reply.Body.String())
	}
	stored := testserver.ReadThreadComment(t, handler, root.ID)
	if stored.Resolved || stored.ResolvedBy != nil || stored.ResolvedAt != nil {
		t.Fatalf("root after reply = %#v, want unresolved without resolution metadata", stored)
	}
	types := strings.Join(apitest.CommentEventTypes(t, handler, issue.Key), ",")
	if !strings.Contains(types, "comment.created") || !strings.Contains(types, "comment.reopened") {
		t.Fatalf("reply event log = %s, want comment.created and comment.reopened", types)
	}
}

func TestReplyToADecidedSuggestionLandsAndKeepsTheDecision(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"accept", "reject"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply after "+action, "The quick brown fox")
			root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Use red.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
				"suggestion": map[string]string{"replace_with": "red"}, "actor": apitest.SessionActor(),
			}, "")
			decided := apitest.PutCommentState(t, handler, root.ID, action+"ed", "alice")
			if decided.Code != http.StatusOK {
				t.Fatalf("%s suggestion: status=%d body=%s", action, decided.Code, decided.Body.String())
			}

			reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
				"body": "After the decision", "reply_to": root.ID,
			}, "bob")
			if reply.Code != http.StatusCreated {
				t.Fatalf("reply after %s: status=%d body=%s", action, reply.Code, reply.Body.String())
			}
			stored := testserver.ReadThreadComment(t, handler, root.ID)
			if !stored.Resolved || stored.ResolvedBy == nil || stored.ResolvedBy.ID != "alice" || stored.ResolvedAt == nil {
				t.Fatalf("root after the reply = %#v, want still resolved by alice", stored)
			}
			if stored.Suggestion == nil || stored.Suggestion.Accepted == nil || *stored.Suggestion.Accepted != (action == "accept") {
				t.Fatalf("root's suggestion after the reply = %#v, want the %s kept", stored.Suggestion, action)
			}
			if types := strings.Join(apitest.CommentEventTypes(t, handler, issue.Key), ","); strings.Contains(types, "comment.reopened") {
				t.Fatalf("event log after the reply = %s, want no comment.reopened", types)
			}
		})
	}
}

func TestReplyToNestedCommentUsesThreadRoot(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Thread root replies", "before")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "first reply", "reply_to": root.ID}, "bob")

	nested := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "nested reply", "reply_to": reply.ID,
	}, "alice")
	if nested.Code != http.StatusCreated {
		t.Fatalf("reply to nested comment: status=%d body=%s", nested.Code, nested.Body.String())
	}
	created := apitest.DecodeBody[model.Comment](t, nested)
	if created.ReplyTo == nil || *created.ReplyTo != root.ID {
		t.Fatalf("nested reply reply_to = %#v, want root %q", created.ReplyTo, root.ID)
	}
	if created.AskID != nil {
		t.Fatalf("nested reply ask_id = %#v, want nil", created.AskID)
	}
	if rows := apitest.CountCommentRows(t, handler, issue.Key); rows != 3 {
		t.Fatalf("comments after nested reply = %d, want 3", rows)
	}
}

func TestReplyToAskClarificationContinuesAskThread(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask clarification", "before")
	askResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": apitest.SessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	clarification := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "What does that change?", "ask_id": ask.ID,
	}, "alice")

	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "It changes the delivery contract.", "reply_to": clarification.ID, "actor": apitest.SessionActor(),
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to clarification: status=%d body=%s", reply.Code, reply.Body.String())
	}
	created := apitest.DecodeBody[model.Comment](t, reply)
	if created.AskID == nil || *created.AskID != ask.ID {
		t.Fatalf("clarification reply ask_id = %#v, want %q", created.AskID, ask.ID)
	}
	if created.ReplyTo != nil {
		t.Fatalf("clarification reply reply_to = %#v, want nil", created.ReplyTo)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask thread: status=%d body=%s", read.Code, read.Body.String())
	}
	thread := apitest.DecodeBody[struct {
		Replies []model.Comment `json:"replies"`
	}](t, read)
	if len(thread.Replies) != 2 || thread.Replies[0].ID != clarification.ID || thread.Replies[1].ID != created.ID {
		t.Fatalf("ask replies = %#v, want clarification then reply", thread.Replies)
	}
}

func TestAReplyUnderAClosedAskJoinsItsThreadAndRecordsNoTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		close func(t *testing.T, handler http.Handler, issueKey, askID string)
		state string
		kind  string
	}{
		{
			name: "answered",
			close: func(t *testing.T, handler http.Handler, _, askID string) {
				t.Helper()
				if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
					"text": "Yes.",
				}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("answer the ask: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			state: "answered",
		},
		{name: "resolved", close: apitest.ResolveAskAs("resolved"), state: "resolved", kind: "resolved"},
		{name: "retracted", close: apitest.ResolveAskAs("retracted"), state: "resolved", kind: "retracted"},
		{
			name: "declined",
			close: func(t *testing.T, handler http.Handler, _, askID string) {
				t.Helper()
				if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
					"note": "Not mine to say.",
				}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("decline the ask: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			state: "resolved",
			kind:  "declined",
		},
		{
			name: "withdrawn by the issue's close",
			close: func(t *testing.T, handler http.Handler, issueKey, _ string) {
				t.Helper()
				apitest.CloseIssue(t, handler, issueKey)
			},
			state: "resolved",
			kind:  "withdrawn",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed asks", "before")
			askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which transport?")
			row.close(t, handler, issue.Key, askID)

			comments := "/api/v2/issues/" + issue.Key + "/comments"
			replies := []struct {
				who  string
				send func() *httptest.ResponseRecorder
			}{
				{"a person's", func() *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
						"body": "One more thing.", "ask_id": askID, "turn": "agent",
					}, "alice")
				}},
				{"an agent's", func() *httptest.ResponseRecorder {
					return apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
						"body": "Noted, and the transport stays.", "ask_id": askID, "turn": "agent", "actor": apitest.SessionActor(),
					})
				}},
			}
			var replyIDs []string
			for _, reply := range replies {
				response := reply.send()
				if response.Code != http.StatusCreated {
					t.Fatalf("%s reply: status=%d body=%s", reply.who, response.Code, response.Body.String())
				}
				created := apitest.DecodeBody[model.Comment](t, response)
				if created.AskID == nil || *created.AskID != askID {
					t.Fatalf("%s reply ask_id = %#v, want %q", reply.who, created.AskID, askID)
				}
				if created.Turn != nil {
					t.Fatalf("%s reply turn = %q, want none under a closed ask", reply.who, *created.Turn)
				}
				payload := apitest.LatestCommentCreatedPayload(t, handler, issue.Key)
				if _, present := payload["ask_waiting_on"]; present || payload["ask_state"] != row.state || payload["turn"] != nil {
					t.Fatalf("%s reply's comment.created = %#v, want ask_state %s with no turn and no ask_waiting_on",
						reply.who, payload, row.state)
				}
				replyIDs = append(replyIDs, created.ID)
			}

			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
			}
			thread := apitest.DecodeBody[struct {
				Ask     model.Ask       `json:"ask"`
				Replies []model.Comment `json:"replies"`
			}](t, read)
			kind := ""
			if thread.Ask.Resolution != nil {
				kind = thread.Ask.Resolution.Kind
			}
			if thread.Ask.State != row.state || kind != row.kind || thread.Ask.WaitingOn != "" {
				t.Fatalf("the ask after its replies = state %q resolution kind %q waiting_on %q, want state %q kind %q waiting_on empty",
					thread.Ask.State, kind, thread.Ask.WaitingOn, row.state, row.kind)
			}
			if len(thread.Replies) != len(replyIDs) {
				t.Fatalf("the ask's replies = %#v, want %v", thread.Replies, replyIDs)
			}
			for index, stored := range thread.Replies {
				if stored.ID != replyIDs[index] || stored.AskID == nil || *stored.AskID != askID || stored.Turn != nil {
					t.Fatalf("the ask's reply %d = %#v, want %s under ask %s with no turn", index, stored, replyIDs[index], askID)
				}
			}
		})
	}
}

func TestCreateCommentSeparatesMalformedAndWrongOwnerThreadIDs(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Thread IDs", "before")
	otherResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Other owner", "spec": "before",
	}, "alice")
	if otherResponse.Code != http.StatusCreated {
		t.Fatalf("create other issue: status=%d body=%s", otherResponse.Code, otherResponse.Body.String())
	}
	other := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, otherResponse)
	foreignComment := apitest.CreateThreadComment(t, handler, other.Key, map[string]any{"body": "other"}, "alice")
	foreignAskResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other.Key+"/asks", map[string]any{
		"question": "Other ask?", "actor": apitest.SessionActor(),
	})
	if foreignAskResponse.Code != http.StatusCreated {
		t.Fatalf("create foreign ask: status=%d body=%s", foreignAskResponse.Code, foreignAskResponse.Body.String())
	}
	foreignAsk := apitest.DecodeBody[model.Ask](t, foreignAskResponse)
	own := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "own"}, "alice")

	cases := []struct {
		name    string
		input   map[string]any
		code    string
		message string
	}{
		{
			name:    "short reply_to",
			input:   map[string]any{"body": "reply", "reply_to": "aabbccdd"},
			code:    "INVALID_COMMENT",
			message: "reply_to must be a full comment id",
		},
		{
			name:    "reply_to as a URN",
			input:   map[string]any{"body": "reply", "reply_to": "urn:uuid:" + own.ID},
			code:    "INVALID_COMMENT",
			message: "reply_to must be a full comment id",
		},
		{
			name:    "ask_id in quotes",
			input:   map[string]any{"body": "reply", "ask_id": `"` + foreignAsk.ID + `"`},
			code:    "ASK_ID_INPUT",
			message: "ask IDs are UUIDs; use the full ask ID; this issue's open asks: none",
		},
		{
			name:    "wrong-owner reply_to",
			input:   map[string]any{"body": "reply", "reply_to": foreignComment.ID},
			code:    "INVALID_COMMENT",
			message: "reply_to must identify a comment on this owner",
		},
		{
			name:    "reply_to of no comment",
			input:   map[string]any{"body": "reply", "reply_to": "5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
			code:    "INVALID_COMMENT",
			message: "reply_to must identify a comment on this owner",
		},
		{
			name:    "short ask_id",
			input:   map[string]any{"body": "reply", "ask_id": "aabbccdd"},
			code:    "ASK_ID_INPUT",
			message: "ask IDs are UUIDs; use the full ask ID; this issue's open asks: none",
		},
		{
			name:    "wrong-owner ask_id",
			input:   map[string]any{"body": "reply", "ask_id": foreignAsk.ID},
			code:    "INVALID_COMMENT",
			message: "ask_id must identify an ask on this owner",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", testCase.input, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+testCase.code+`"`) || !strings.Contains(response.Body.String(), testCase.message) {
				t.Fatalf("invalid thread id: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	if rows := apitest.CountCommentRows(t, handler, issue.Key); rows != 1 {
		t.Fatalf("comments after rejected thread ids = %d, want the one posted before them", rows)
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if created := strings.Count(events.Body.String(), `"type":"comment.created"`); events.Code != http.StatusOK || created != 1 {
		t.Fatalf("comment.created events after rejected thread ids = %d (status=%d), want the one posted before them", created, events.Code)
	}
}

// TestAnIssueCommentIgnoresTheMembersThatOnlyAMessageHad: POST /api/v2/issues/{key}/comments stores a
// comment whose body names in_reply_to or urgency as one that names neither: it answers nothing, and
// neither its attempts nor its event carry an urgency.
func TestAnIssueCommentIgnoresTheMembersThatOnlyAMessageHad(t *testing.T) {
	t.Parallel()
	live, sent := true, []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Members of a message", "before")
	parent := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Which queue?"}, "alice")
	for _, row := range []struct {
		member   string
		attempts int
		input    map[string]any
	}{
		{"in_reply_to", 0, map[string]any{"body": "The second one.", "in_reply_to": parent.ID}},
		{"urgency", 1, map[string]any{
			"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "btw", "urgency": "high",
		}},
	} {
		t.Run(row.member, func(t *testing.T) {
			id := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", row.input, "alice"))
			stored := apitest.ReadCommentThread(t, handler, id).Comment
			if stored.ReplyTo != nil || stored.Answers != nil {
				t.Errorf("the stored comment answers %q in the thread of %q, want nothing", core.DerefForTest(stored.Answers), core.DerefForTest(stored.ReplyTo))
			}
			var urgent int
			var event string
			if err := database.Pool.QueryRow(t.Context(), `
				select (select count(urgency) from comment_deliveries where comment_id = $1::uuid),
				       (select payload::text from events where type = 'comment.created' and payload ->> 'id' = $1)
			`, id).Scan(&urgent, &event); err != nil {
				t.Fatalf("read the comment's attempts and event: %v", err)
			}
			if len(stored.Deliveries) != row.attempts || urgent != 0 {
				t.Errorf("the stored comment has %d attempts, %d of them urgent, want %d and none", len(stored.Deliveries), urgent, row.attempts)
			}
			if strings.Contains(event, `"urgency"`) || strings.Contains(event, parent.ID) {
				t.Errorf("the comment's event carries an urgency or the comment that in_reply_to names: %s", event)
			}
		})
	}
}

func TestCommentReplyToNumberedAskListsOpenAsks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply target", "A spec")
	first := apitest.CreateEditableAsk(t, handler, issue.Key)
	second := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which rollout?", "actor": apitest.SessionActor(),
	})
	if second.Code != http.StatusCreated {
		t.Fatalf("create second ask: status=%d body=%s", second.Code, second.Body.String())
	}
	secondAsk := apitest.DecodeBody[model.Ask](t, second)

	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "I recommend the first option.", "ask_id": "12", "actor": apitest.SessionActor(),
	})
	want := "ask IDs are UUIDs; use the full ask ID; this issue's open asks: " + first.ID[:8] + "… Which implementation?, " + secondAsk.ID[:8] + "… Which rollout?"
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ASK_ID_INPUT"`) || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("reply to numbered ask: status=%d body=%s, want 400 ASK_ID_INPUT %q", response.Code, response.Body.String(), want)
	}
}

func TestCreateCommentRejectsReplySuggestions(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply suggestions", "before")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	askResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": apitest.SessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)

	for _, testCase := range []struct {
		name  string
		input map[string]any
	}{
		{
			name: "comment reply",
			input: map[string]any{
				"body": "suggestion", "reply_to": root.ID, "suggestion": map[string]any{"replace_with": "replacement"},
			},
		},
		{
			name: "ask reply",
			input: map[string]any{
				"body": "suggestion", "ask_id": ask.ID, "suggestion": map[string]any{"replace_with": "replacement"},
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", testCase.input, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_COMMENT"`) || !strings.Contains(response.Body.String(), "replies cannot carry suggestions") {
				t.Fatalf("reply suggestion: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func requireNotAuthor(t *testing.T, what string, response *httptest.ResponseRecorder, post, verb, author, writer string) {
	t.Helper()
	want := "only the " + post + " author may " + verb + " it: Dispatch records " + author +
		" as its author, and this request writes as " + writer
	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.NotAuthor.Name() || text != want {
		t.Fatalf("%s: status=%d body=%s, want 403 %s %q", what, response.Code, response.Body.String(), apicode.NotAuthor.Name(), want)
	}
}

func TestEditCommentIsAuthorOnly(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit comment", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "before edit", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")

	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]string{"body": "after edit"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	updated := apitest.DecodeBody[model.Comment](t, edited)
	if updated.Body != "after edit" || updated.EditedAt == nil {
		t.Fatalf("edited comment = %#v, want updated body and edited_at", updated)
	}
	if projection := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID); projection["text"] != "after edit" {
		t.Fatalf("edited mark projection = %#v, want updated text", projection)
	}
	if !strings.Contains(strings.Join(apitest.CommentEventTypes(t, handler, issue.Key), ","), "comment.edited") {
		t.Fatalf("event log is missing comment.edited")
	}

	other := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]string{"body": "bob edit"}, "bob")
	requireNotAuthor(t, "edit by another user", other, "comment", "edit", "person alice", "person bob")
	bearer := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]any{
		"body": "agent edit", "actor": apitest.SessionActor(),
	})
	requireNotAuthor(t, "a session edits a person's comment", bearer, "comment", "edit",
		"person alice", "session session-0123456789abcdef")
	stored := testserver.ReadThreadComment(t, handler, comment.ID)
	if stored.Body != "after edit" {
		t.Fatalf("comment after rejected edits = %q, want %q", stored.Body, "after edit")
	}

	agents := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the session's first body", "actor": apitest.SessionActor(),
	}, "")
	author := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+agents.ID, map[string]any{
		"body": "the session's second body", "actor": apitest.SessionActor(),
	})
	if author.Code != http.StatusOK {
		t.Fatalf("the authoring session edits its own comment: status=%d body=%s", author.Code, author.Body.String())
	}
	if own := apitest.DecodeBody[model.Comment](t, author); own.Body != "the session's second body" || own.EditedAt == nil {
		t.Fatalf("the session's edit = %#v, want the new body and edited_at", own)
	}
	second := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+agents.ID, map[string]any{
		"body": "another session's edit", "actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	requireNotAuthor(t, "a second session edits it", second, "comment", "edit",
		"session session-0123456789abcdef", "session session-fedcba9876543210")
	if held := testserver.ReadThreadComment(t, handler, agents.ID); held.Body != "the session's second body" {
		t.Fatalf("the session's comment after the refused edit = %q, want its own second body", held.Body)
	}
}

func TestACommentStoredUnderAnotherCaseIsEditableByItsAuthor(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit a comment stored in another case", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "before edit"}, "alice")
	if moved := facts.ExecItems(t, database.Pool,
		`update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, comment.ID); moved.RowsAffected() != 1 {
		t.Fatalf("restated %d comment(s) with id %s, want the comment", moved.RowsAffected(), comment.ID)
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]string{"body": "after edit"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("alice's edit of the comment stored under \"Alice\" answers %d, want 200: the author is compared in its canonical form", edited.Code)
	}
	if stored := testserver.ReadThreadComment(t, handler, comment.ID); stored.Body != "after edit" {
		t.Fatalf("the comment stored under \"Alice\" reads %q after alice's edit, want %q", stored.Body, "after edit")
	}
}

func TestResolveRecordsWhoAndWhen(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Resolution metadata", "before")
	started := testserver.DatabaseNow(t, database.Pool)

	assertResolution := func(name string, comment model.Comment, actor model.Actor) {
		t.Helper()
		if !comment.Resolved || comment.ResolvedBy == nil || *comment.ResolvedBy != actor || comment.ResolvedAt == nil {
			t.Fatalf("%s result = %#v, want resolved by %#v with a timestamp", name, comment, actor)
		}
		resolvedAt, err := time.Parse(time.RFC3339Nano, *comment.ResolvedAt)
		if after := testserver.DatabaseNow(t, database.Pool); err != nil || resolvedAt.Before(started) || resolvedAt.After(after) {
			t.Fatalf("%s resolved_at = %q (%v), want the resolve's moment on the database's clock, between %s and %s",
				name, *comment.ResolvedAt, err, started, after)
		}
	}

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "resolve", "actor": apitest.SessionActor()}, "")
	resolved := apitest.PutCommentState(t, handler, comment.ID, "resolved", "")
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	assertResolution("resolve", apitest.DecodeBody[model.Comment](t, resolved), model.Actor{Kind: "session", ID: "session-0123456789abcdef"})

	acceptedSuggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "accept", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "suggestion": map[string]string{"replace_with": "after"}, "actor": apitest.SessionActor(),
	}, "")
	accepted := apitest.PutCommentState(t, handler, acceptedSuggestion.ID, "accepted", "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	assertResolution("accept", apitest.DecodeBody[model.Comment](t, accepted), model.Actor{Kind: "user", ID: "alice", Proven: true})

	rejectedSuggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "reject", "suggestion": map[string]string{"replace_with": "ignored"}, "actor": apitest.SessionActor(),
	}, "")
	rejected := apitest.PutCommentState(t, handler, rejectedSuggestion.ID, "rejected", "bob")
	if rejected.Code != http.StatusOK {
		t.Fatalf("reject suggestion: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	assertResolution("reject", apitest.DecodeBody[model.Comment](t, rejected), model.Actor{Kind: "user", ID: "bob", Proven: true})
}

func TestAPIWritesStoredTimestampsInUTC(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Timestamps", "The quick brown fox")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "written first"}, "alice")
	const written = "2026-10-02T00:00:01.12Z"
	facts.ExecItems(t, database.Pool,
		`update comments set created_at = $2::timestamptz where id = $1`, comment.ID, written)

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the comment: status=%d body=%s", read.Code, read.Body.String())
	}
	if !strings.Contains(read.Body.String(), `"created_at":"`+written+`"`) {
		t.Fatalf("the comment reads back as %s, want created_at %q", read.Body.String(), written)
	}
	if got := apitest.DecodeBody[model.Comment](t, read).CreatedAt.Location(); got != time.UTC {
		t.Fatalf("created_at carries %s, want %s", got, time.UTC)
	}
}
