//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func answerWhileHeld(
	t *testing.T, fake *clocktest.Fake, calls *apitest.ListenerCalls, request func() *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- request() }()
	return apitest.AnswerWhileCallsAreHeld(t, fake, calls, answered)
}

func createIssueMessageWhileHeld(
	t *testing.T, fake *clocktest.Fake, calls *apitest.ListenerCalls,
	handler http.Handler, issueKey string, input map[string]any, login string,
) model.Message {
	t.Helper()
	response := answerWhileHeld(t, fake, calls, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", input, login)
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, response)
}

func TestCreateMessageAlwaysReturnsDeliveriesArray(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message deliveries", "before")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "An ordinary message",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode message response: %v", err)
	}
	deliveries, ok := payload["deliveries"]
	if !ok || string(deliveries) != "[]" {
		t.Fatalf("deliveries = %s, want []", deliveries)
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateMessageRejectsMalformedMissingAndCrossIssueInReplyTo(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message threading", "before")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other issue", "before")
	otherMessage := apitest.CreateIssueMessage(t, handler, other.Key, map[string]any{"body": "on the other issue"}, "alice")

	malformed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "reply", "in_reply_to": "not-a-uuid",
	}, "alice")
	if malformed.Code != http.StatusBadRequest || !strings.Contains(malformed.Body.String(), `"code":"MESSAGE_INPUT"`) {
		t.Fatalf("malformed in_reply_to: status=%d body=%s", malformed.Code, malformed.Body.String())
	}

	crossIssue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "reply", "in_reply_to": otherMessage.ID,
	}, "alice")
	if crossIssue.Code != http.StatusBadRequest || !strings.Contains(crossIssue.Body.String(), `"code":"MESSAGE_INPUT"`) {
		t.Fatalf("cross-issue in_reply_to: status=%d body=%s", crossIssue.Code, crossIssue.Body.String())
	}

	missing := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "reply", "in_reply_to": "5a660655-04ad-4ce0-8a9b-93dd03c412b7",
	}, "alice")
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), `"code":"MESSAGE_INPUT"`) {
		t.Fatalf("nonexistent in_reply_to: status=%d body=%s", missing.Code, missing.Body.String())
	}

	if rows := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"); strings.Count(rows.Body.String(), `"type":"comment.created"`) != 0 {
		t.Fatalf("rejected replies must not append events: %s", rows.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateMessageReplyCarriesReplyBodyAndGetMessageReturnsChain(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message threading", "before")
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Ship the build tonight"}, "alice")
	reply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Sounds good", "in_reply_to": root.ID}, "bob")
	if reply.InReplyTo == nil || *reply.InReplyTo != root.ID {
		t.Fatalf("reply.InReplyTo = %v, want %s", reply.InReplyTo, root.ID)
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	if !strings.Contains(events.Body.String(), `"reply_to":"`+root.ID+`"`) {
		t.Fatalf("the reply's comment.created names no reply_to %s: %s", root.ID, events.Body.String())
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+root.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("get message: status=%d body=%s", read.Code, read.Body.String())
	}
	decoded := apitest.DecodeBody[struct {
		Message model.Message   `json:"message"`
		Replies []model.Message `json:"replies"`
	}](t, read)
	if decoded.Message.ID != root.ID {
		t.Fatalf("get message id = %s, want %s", decoded.Message.ID, root.ID)
	}
	if len(decoded.Replies) != 1 || decoded.Replies[0].ID != reply.ID {
		t.Fatalf("get message replies = %#v, want [%s]", decoded.Replies, reply.ID)
	}

	notFound := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/5a660655-04ad-4ce0-8a9b-93dd03c412b7", nil, "alice")
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("get missing message: status=%d body=%s", notFound.Code, notFound.Body.String())
	}

	otherIssue := apitest.CreateInteractionIssue(t, handler, "OTHER", "Different issue", "before")
	wrongIssue := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+otherIssue.Key+"/messages/"+root.ID, nil, "alice")
	if wrongIssue.Code != http.StatusNotFound {
		t.Fatalf("get message via wrong issue: status=%d body=%s", wrongIssue.Code, wrongIssue.Body.String())
	}
}

func TestAMessageCitingAnotherMessageRecordsAReferenceToItsComment(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message refs", "before")
	target := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The decision"}, "alice")
	citing := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "See dispatch://" + issue.Key + "/comment/" + target.ID,
	}, "bob")

	var toKind, toID string
	if err := database.Pool.QueryRow(context.Background(), `
		select to_kind, to_id from refs where from_kind = 'comment' and from_id = $1
	`, citing.ID).Scan(&toKind, &toID); err != nil {
		t.Fatalf("read stored reference: %v", err)
	}
	if toKind != "comment" || toID != target.ID {
		t.Fatalf("reference = (%q, %q), want (comment, %s)", toKind, toID, target.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestTargetedMessageDeliveryRetriesAndAcceptsOnlyTargetReplies(t *testing.T) {
	t.Parallel()
	starting := false
	sent := []map[string]any{}
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if starting {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"service starting"}`))
				return
			}
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode listener send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, request)
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Targeted message", "before")

	created := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw", "urgency": "high",
	}, "alice")
	if created.Target == nil || *created.Target != "session:s1" || len(created.Deliveries) != 1 {
		t.Fatalf("targeted message = %#v", created)
	}
	if delivery := created.Deliveries[0]; delivery.Attempt != 1 || delivery.State != "sent" ||
		delivery.EnvelopeID == nil || *delivery.EnvelopeID != "envelope-1" {
		t.Fatalf("first delivery = %#v", delivery)
	}
	if len(sent) != 1 || sent[0]["source"] != "dispatch" || sent[0]["target_session"] != "s1" ||
		sent[0]["expects_reply"] != "required" || sent[0]["idempotency_key"] != model.CommentMentionIdempotencyKey(created.ID, "session:s1", "btw", 1) {
		t.Fatalf("listener request = %#v", sent)
	}
	frame := decodeDeliveryFrame(t, sent[0])
	if frame.Event.Type != "comment.created" || frame.Event.Payload.ID != created.ID ||
		frame.Delivery.Attempt != 1 || frame.Delivery.Mode != "btw" {
		t.Fatalf("listener payload frame = %s", sent[0]["payload"])
	}

	asked := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the build green?", "target": "session:s1", "delivery": "btw",
		"actor": map[string]any{"kind": "session", "id": "s2"},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("bearer target: status=%d body=%s", asked.Code, asked.Body.String())
	}
	agentAsked := apitest.DecodeBody[model.Message](t, asked)
	if agentAsked.Author.Kind != "session" || agentAsked.Author.ID != "s2" ||
		len(agentAsked.Deliveries) != 1 || agentAsked.Deliveries[0].State != "sent" {
		t.Fatalf("agent-authored targeted message = %#v", agentAsked)
	}
	agentFrame := decodeDeliveryFrame(t, sent[1])
	if agentFrame.Event.Actor.Kind != "session" || agentFrame.Event.Actor.ID != "s2" {
		t.Fatalf("agent frame actor = %#v, want session s2", agentFrame.Event.Actor)
	}

	personalTokenResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{
		"name": "btw-owner",
	}, "alice")
	if personalTokenResponse.Code != http.StatusCreated {
		t.Fatalf("mint personal token: status=%d body=%s", personalTokenResponse.Code, personalTokenResponse.Body.String())
	}
	personalToken := apitest.DecodeBody[apitest.AgentTokenResponse](t, personalTokenResponse)
	personalSendIndex := len(sent)
	personalAskedResponse := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Can a personal bearer ask?", "target": "session:s1", "delivery": "btw",
		"actor": map[string]any{"kind": "session", "id": "s3", "owner": "mallory"},
	}, personalToken.Token)
	if personalAskedResponse.Code != http.StatusCreated {
		t.Fatalf("personal-token bearer target: status=%d body=%s", personalAskedResponse.Code, personalAskedResponse.Body.String())
	}
	personalAsked := apitest.DecodeBody[model.Message](t, personalAskedResponse)
	if personalAsked.Author.Kind != "session" || personalAsked.Author.ID != "s3" ||
		personalAsked.Author.Owner == nil || *personalAsked.Author.Owner != "alice" ||
		len(personalAsked.Deliveries) != 1 || personalAsked.Deliveries[0].State != "sent" {
		t.Fatalf("personal-token targeted message = %#v, want session s3 owned by alice with sent delivery", personalAsked)
	}
	if len(sent) != personalSendIndex+1 {
		t.Fatalf("personal-token target sent %d listener requests, want %d", len(sent), personalSendIndex+1)
	}
	personalFrame := decodeDeliveryFrame(t, sent[personalSendIndex])
	if personalFrame.Event.Actor.Kind != "session" || personalFrame.Event.Actor.ID != "s3" ||
		personalFrame.Event.Actor.Owner == nil || *personalFrame.Event.Actor.Owner != "alice" {
		t.Fatalf("personal-token frame actor = %#v, want session s3 owned by alice", personalFrame.Event.Actor)
	}

	anonymous := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Who is asking?", "target": "session:s1", "delivery": "btw",
	})
	if anonymous.Code != http.StatusBadRequest || !strings.Contains(anonymous.Body.String(), `"code":"ACTOR_KIND"`) {
		t.Fatalf("bearer target without actor = %d %s", anonymous.Code, anonymous.Body.String())
	}

	starting = true
	failed := createIssueMessageWhileHeld(t, clock, &calls, handler, issue.Key, map[string]any{
		"body": "Retry me", "target": "session:s1", "delivery": "btw",
	}, "alice")
	testserver.RelayOutOfItsRetries(t, database, failed.ID)
	if settled := testserver.SettledMessageDelivery(t, database, failed.ID, 1); settled.State != "failed" ||
		settled.Error == nil || !strings.HasPrefix(*settled.Error, conversations.ListenerUnreachablePrefixForTest) {
		t.Fatalf("failed delivery = %#v", settled)
	}

	starting = false
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry delivery: status=%d body=%s", retry.Code, retry.Body.String())
	}
	retried := apitest.DecodeBody[model.MessageDelivery](t, retry)
	if retried.Attempt != 2 || retried.Delivery != "steer" || retried.State != "sent" {
		t.Fatalf("retried delivery = %#v", retried)
	}
	agentRetry := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/deliveries", map[string]any{
		"delivery": "btw", "actor": map[string]any{"kind": "session", "id": "s2"},
	})
	if agentRetry.Code != http.StatusCreated {
		t.Fatalf("bearer retry: status=%d body=%s", agentRetry.Code, agentRetry.Body.String())
	}
	if attempt := apitest.DecodeBody[model.MessageDelivery](t, agentRetry); attempt.Attempt != 3 || attempt.Delivery != "btw" || attempt.State != "sent" {
		t.Fatalf("bearer retried delivery = %#v", attempt)
	}
	retryEventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if retryEventsResponse.Code != http.StatusOK {
		t.Fatalf("read retry events: status=%d body=%s", retryEventsResponse.Code, retryEventsResponse.Body.String())
	}
	retryEvents := apitest.DecodeBody[[]struct {
		Type    string      `json:"type"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			CommentID string `json:"comment_id"`
			Attempt   int    `json:"attempt"`
		} `json:"payload"`
	}](t, retryEventsResponse)
	foundAgentRetryEvent := false
	for _, event := range retryEvents {
		if event.Type == "comment.delivery" && event.Payload.CommentID == failed.ID && event.Payload.Attempt == 3 {
			foundAgentRetryEvent = true
			if event.Actor.Kind != "session" || event.Actor.ID != "s2" {
				t.Fatalf("bearer retry event actor = %#v, want session s2", event.Actor)
			}
		}
	}
	if !foundAgentRetryEvent {
		t.Fatalf("bearer retry event for message %s attempt 3 not found in %#v", failed.ID, retryEvents)
	}
	anonymousRetry := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/deliveries", map[string]any{"delivery": "btw"})
	if anonymousRetry.Code != http.StatusBadRequest || !strings.Contains(anonymousRetry.Body.String(), `"code":"ACTOR_KIND"`) {
		t.Fatalf("bearer retry without actor = %d %s", anonymousRetry.Code, anonymousRetry.Body.String())
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "Ship it.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	answered := apitest.DecodeBody[model.Message](t, reply)
	if answered.InReplyTo == nil || *answered.InReplyTo != failed.ID {
		t.Fatalf("answer = %#v", answered)
	}
	repeated := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "Ship it.",
	})
	if repeated.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, repeated).ID != answered.ID {
		t.Fatalf("repeated reply: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
	wrongSession := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failed.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 2, "body": "No.",
	})
	if wrongSession.Code != http.StatusForbidden || !strings.Contains(wrongSession.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("wrong session reply: status=%d body=%s", wrongSession.Code, wrongSession.Body.String())
	}
}

func TestTargetedMessageRejectsInvalidDeliveryInputBeforePersisting(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTargetedMessageHandler(t, "")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Targeted input", "before")

	assertRejected := func(label string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", label, response.Code, response.Body.String())
		}
		body := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if body.Code != "MESSAGE_INPUT" {
			t.Fatalf("%s: error=%#v, want MESSAGE_INPUT", label, body)
		}
	}

	cases := []struct {
		name  string
		input map[string]any
	}{
		{
			name:  "missing target",
			input: map[string]any{"body": "Missing target", "delivery": "btw"},
		},
		{
			name:  "invalid target",
			input: map[string]any{"body": "Invalid target", "target": "agent:s1", "delivery": "btw"},
		},
		{
			name:  "invalid delivery",
			input: map[string]any{"body": "Invalid delivery", "target": "session:s1", "delivery": "interrupt"},
		},
		{
			name: "invalid urgency",
			input: map[string]any{
				"body": "Invalid urgency", "target": "session:s1", "delivery": "btw", "urgency": "soon",
			},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			human := apitest.DispatchRequest(
				t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", test.input, "alice",
			)
			assertRejected("human "+test.name, human)

			bearerInput := make(map[string]any, len(test.input)+1)
			for key, value := range test.input {
				bearerInput[key] = value
			}
			bearerInput["actor"] = map[string]any{"kind": "session", "id": "s1"}
			bearer := apitest.BearerRequest(
				t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", bearerInput,
			)
			assertRejected("bearer "+test.name, bearer)
		})
	}

	var messageCount int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comments where issue_key = $1
	`, issue.Key).Scan(&messageCount); err != nil {
		t.Fatalf("count rejected messages: %v", err)
	}
	if messageCount != 0 {
		t.Fatalf("invalid target delivery persisted %d posts, want 0", messageCount)
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if strings.Contains(events.Body.String(), `"type":"comment.created"`) {
		t.Fatalf("invalid target delivery must not append an event: %s", events.Body.String())
	}
}

func TestTargetedMessageRecordsCapabilityAndListenerFailures(t *testing.T) {
	t.Parallel()
	capabilities := []string{"aside", "btw"}
	sendStatus := http.StatusOK
	sendError := ""
	sendCalls := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sendCalls++
			w.WriteHeader(sendStatus)
			if sendError == "" {
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":"` + sendError + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Targeted failures", "before")

	capabilities = []string{}
	missingCapability := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can you receive BTW?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if got := missingCapability.Deliveries; len(got) != 1 || got[0].State != "failed" || got[0].Error == nil {
		t.Fatalf("missing capability delivery = %#v", got)
	}
	unadvertisedSteer := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can you receive a steer?", "target": "session:s1", "delivery": "steer",
	}, "alice")
	if got := unadvertisedSteer.Deliveries; len(got) != 1 || got[0].State != "failed" || got[0].Error == nil {
		t.Fatalf("unadvertised steer delivery = %#v", got)
	}
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+missingCapability.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry unadvertised steer: status=%d body=%s", retry.Code, retry.Body.String())
	}
	retriedSteer := apitest.DecodeBody[model.MessageDelivery](t, retry)
	if retriedSteer.State != "failed" || retriedSteer.Error == nil {
		t.Fatalf("retry unadvertised steer = %#v", retriedSteer)
	}
	if sendCalls != 0 {
		t.Fatalf("missing capability sent %d listener requests", sendCalls)
	}

	capabilities = []string{"aside", "btw"}
	sendStatus = http.StatusBadRequest
	sendError = "message is required"
	listenerFailure := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can you receive now?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if got := listenerFailure.Deliveries; len(got) != 1 || got[0].State != "failed" ||
		got[0].Error == nil || *got[0].Error != "message is required" {
		t.Fatalf("listener 400 delivery = %#v", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTargetedMessagePrefixesUnavailableListenerErrors(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		clock := clocktest.New(time.Now())
		var calls apitest.ListenerCalls
		calls.On(clock)
		handler, database := testserver.NewTargetedMessageHandlerOn(t, "http://127.0.0.1:1", clock)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refused listener", "before")
		message := createIssueMessageWhileHeld(t, clock, &calls, handler, issue.Key, map[string]any{
			"body": "Can you receive?", "target": "session:s1", "delivery": "steer",
		}, "alice")
		testserver.RelayOutOfItsRetries(t, database, message.ID)
		if got := testserver.SettledMessageDelivery(t, database, message.ID, 1); got.State != "failed" ||
			got.Error == nil || !strings.HasPrefix(*got.Error, "envoy listener: ") {
			t.Fatalf("refused delivery = %#v", got)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		cancelled := make(chan struct{})
		var cancelledOnce sync.Once
		var calls apitest.ListenerCalls
		listener := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			defer calls.Took()()
			defer calls.Holding()()
			<-r.Context().Done()
			cancelledOnce.Do(func() { close(cancelled) })
		}))
		defer listener.Close()
		clock := clocktest.New(time.Now())
		calls.On(clock)
		handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Timeout listener", "before")
		message := createIssueMessageWhileHeld(t, clock, &calls, handler, issue.Key, map[string]any{
			"body": "Can you receive?", "target": "session:s1", "delivery": "steer",
		}, "alice")
		relayOutOfItsRetriesOn(t, database, clock, &calls, message.ID)
		if got := testserver.SettledMessageDeliveryOn(t, database, message.ID, 1, clock, &calls); got.State != "failed" ||
			got.Error == nil || !strings.HasPrefix(*got.Error, "envoy listener: ") {
			t.Fatalf("timeout delivery = %#v", got)
		}
		testwait.Receive(t, "the cancel of the listener request once Dispatch's timeout ended it", cancelled)
	})
}

// If this test fails because it is brittle, delete it.
func TestTargetedMessageResolvesRolesAndEnforcesReplyBoundaries(t *testing.T) {
	t.Parallel()
	roleRequests := 0
	roleLive := true
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/legion-planner":
			roleRequests++
			if !roleLive {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role legion-planner"}`))
				return
			}
			_, _ = w.Write([]byte(`{"role":"legion-planner","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener delivery: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if input["target_session"] != "s1" {
				t.Errorf("role delivery target = %v, want s1", input["target_session"])
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Role delivery", "before")

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "role:legion-planner", "delivery": "btw",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].SessionID != "s1" || got[0].State != "sent" {
		t.Fatalf("role delivery = %#v", got)
	}
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry role delivery: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if roleRequests != 2 {
		t.Fatalf("role resolution requests = %d, want one per attempt", roleRequests)
	}

	roleLive = false
	noHolder := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who is planning?", "target": "role:legion-planner", "delivery": "btw",
	}, "alice")
	if got := noHolder.Deliveries; len(got) != 1 || got[0].State != "failed" ||
		got[0].Error == nil || *got[0].Error != "no holder for role legion-planner" {
		t.Fatalf("missing role holder delivery = %#v", got)
	}

	wrongSession := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": "No.",
	})
	if wrongSession.Code != http.StatusForbidden || !strings.Contains(wrongSession.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("wrong session reply: status=%d body=%s", wrongSession.Code, wrongSession.Body.String())
	}

	failedReply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "error": "No active model on session",
	})
	if failedReply.Code != http.StatusOK {
		t.Fatalf("ephemeral failure reply: status=%d body=%s", failedReply.Code, failedReply.Body.String())
	}
	failedAttempt := apitest.DecodeBody[model.MessageDelivery](t, failedReply)
	if failedAttempt.State != "failed" || failedAttempt.Error == nil || *failedAttempt.Error != "No active model on session" ||
		failedAttempt.Delivery != "steer" || failedAttempt.SessionID != "s1" || failedAttempt.CreatedAt.IsZero() {
		t.Fatalf("ephemeral failure attempt = %#v", failedAttempt)
	}
	beforeRepeatedError := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	repeatedError := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "error": "No active model on session",
	})
	repeatedAttempt := apitest.DecodeBody[model.MessageDelivery](t, repeatedError)
	if repeatedError.Code != http.StatusOK || repeatedAttempt.MessageID != failedAttempt.MessageID ||
		repeatedAttempt.Attempt != failedAttempt.Attempt || repeatedAttempt.Delivery != failedAttempt.Delivery ||
		repeatedAttempt.SessionID != failedAttempt.SessionID || repeatedAttempt.Error == nil ||
		*repeatedAttempt.Error != *failedAttempt.Error || !repeatedAttempt.CreatedAt.Equal(failedAttempt.CreatedAt) {
		t.Fatalf("repeated failed reply = %#v, want stored attempt %#v", repeatedAttempt, failedAttempt)
	}
	afterRepeatedError := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if strings.Count(afterRepeatedError.Body.String(), `"type":"comment.delivery"`) != strings.Count(beforeRepeatedError.Body.String(), `"type":"comment.delivery"`) {
		t.Fatalf("repeated failed reply appended an event: before=%s after=%s", beforeRepeatedError.Body.String(), afterRepeatedError.Body.String())
	}
	bodyAfterError := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "Not too late.",
	})
	if bodyAfterError.Code != http.StatusCreated {
		t.Fatalf("body after failed reply: status=%d body=%s", bodyAfterError.Code, bodyAfterError.Body.String())
	}
	for _, path := range []string{
		"/api/v1/messages/5a660655-04ad-4ce0-8a9b-93dd03c412b7/reply",
		"/api/v1/messages/not-a-uuid/reply",
		"/api/v1/messages/" + message.ID + "/reply",
	} {
		attempt := 1
		if strings.HasPrefix(path, "/api/v1/messages/"+message.ID) {
			attempt = 99
		}
		response := apitest.BearerRequest(t, handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt, "body": "Ship it.",
		})
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"MESSAGE_NOT_FOUND"`) {
			t.Fatalf("missing message or attempt %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Ship it.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[model.Message](t, answered)
	before := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	repeated := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "A different retry body.",
	})
	if repeated.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, repeated).ID != answer.ID {
		t.Fatalf("repeated reply: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
	after := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if strings.Count(after.Body.String(), `"type":"comment.answered"`) != strings.Count(before.Body.String(), `"type":"comment.answered"`) {
		t.Fatalf("repeated reply appended an event: before=%s after=%s", before.Body.String(), after.Body.String())
	}

	roleLive = true
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	closedRetry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if closedRetry.Code != http.StatusCreated {
		t.Fatalf("delivery to closed issue: status=%d body=%s", closedRetry.Code, closedRetry.Body.String())
	}
	closedAttempt := apitest.DecodeBody[model.MessageDelivery](t, closedRetry)
	if closedAttempt.Attempt != 3 || closedAttempt.State != "sent" || closedAttempt.SessionID != "s1" {
		t.Fatalf("delivery to closed issue = %#v, want attempt 3 sent to s1", closedAttempt)
	}

	closedReply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": closedAttempt.Attempt, "body": "Answered after the close.",
	})
	if closedReply.Code != http.StatusCreated {
		t.Fatalf("reply to closed issue: status=%d body=%s", closedReply.Code, closedReply.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateMessageAuthenticatesBeforeReadingTheBody(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/messages", strings.NewReader("{"))
	request.Header.Set("Authorization", "Bearer invalid")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized || !strings.Contains(recorder.Body.String(), `"code":"UNAUTHORIZED"`) {
		t.Fatalf("invalid bearer malformed JSON: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestAgentTargetedMessagesNeedThePersonScopeAndKeepTheirOwnConversation(t *testing.T) {
	t.Parallel()
	sendStatus := http.StatusOK
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}]`
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			w.WriteHeader(sendStatus)
			if sendStatus == http.StatusOK {
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":"service starting"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)

	scopeless := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "Can I send this?", "delivery": "btw",
		"actor": map[string]any{"kind": "session", "id": "s2"},
	})
	if scopeless.Code != http.StatusForbidden || !strings.Contains(scopeless.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's creation: status=%d body=%s, want 403 %s", scopeless.Code, scopeless.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}

	first := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "First question", "delivery": "btw",
	}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("first issue-less message: status=%d body=%s", first.Code, first.Body.String())
	}
	firstMessage := apitest.DecodeBody[model.Message](t, first)
	if firstMessage.Target == nil || *firstMessage.Target != "session:s1" ||
		len(firstMessage.Deliveries) != 1 || firstMessage.Deliveries[0].State != "sent" {
		t.Fatalf("first issue-less message = %#v", firstMessage)
	}
	var sequence int
	if err := database.Pool.QueryRow(context.Background(),
		`select seq from events where issue_key is null order by id limit 1`,
	).Scan(&sequence); err != nil {
		t.Fatalf("read issue-less message event sequence: %v", err)
	}
	if sequence != 0 {
		t.Fatalf("issue-less message event sequence = %d, want 0", sequence)
	}

	sendStatus = http.StatusServiceUnavailable
	failed := answerWhileHeld(t, clock, &calls, func() *httptest.ResponseRecorder {
		return apitest.PostAgentMessage(t, handler, "s1", map[string]any{
			"body": "Second question", "delivery": "btw",
		}, "alice")
	})
	if failed.Code != http.StatusCreated {
		t.Fatalf("failed issue-less message: status=%d body=%s", failed.Code, failed.Body.String())
	}
	failedMessage := apitest.DecodeBody[model.Message](t, failed)
	testserver.RelayOutOfItsRetries(t, database, failedMessage.ID)
	settledFailure := testserver.SettledMessageDelivery(t, database, failedMessage.ID, 1)
	if settledFailure.State != "failed" || settledFailure.Error == nil ||
		!strings.HasPrefix(*settledFailure.Error, conversations.ListenerUnreachablePrefixForTest) {
		t.Fatalf("failed issue-less delivery = %#v", settledFailure)
	}

	sendStatus = http.StatusOK
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failedMessage.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry issue-less delivery: status=%d body=%s", retry.Code, retry.Body.String())
	}
	retried := apitest.DecodeBody[model.MessageDelivery](t, retry)
	if retried.Attempt != 2 {
		t.Fatalf("retried issue-less delivery = %#v, want its own attempt 2", retried)
	}
	if got := testserver.SettledMessageDelivery(t, database, failedMessage.ID, 2); got.State != "sent" {
		t.Fatalf("retried issue-less delivery settled %#v, want it sent", got)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+failedMessage.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": retried.Attempt, "body": "It is ready.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to issue-less message: status=%d body=%s", reply.Code, reply.Body.String())
	}

	if _, err := database.Pool.Exec(context.Background(),
		`update comments set created_at = created_at + interval '1 second' where id = $1`, failedMessage.ID,
	); err != nil {
		t.Fatalf("order issue-less messages: %v", err)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list agent messages: status=%d body=%s", listed.Code, listed.Body.String())
	}
	messages := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, listed)
	if len(messages) != 2 || messages[0].Message.ID != failedMessage.ID ||
		len(messages[0].Message.Deliveries) != 2 || len(messages[0].Replies) != 1 ||
		messages[0].Replies[0].Body != "It is ready." || messages[1].Message.ID != firstMessage.ID {
		t.Fatalf("agent messages = %#v", messages)
	}
}

func TestAgentConversationReplyStaysInThatAgentsConversation(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner",` +
		`"capabilities":["aside","btw","steer"]},{"session_id":"s2","title":"reviewer",` +
		`"capabilities":["aside","btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
			apitest.WriteSessionRecord(t, w, sessions, "s2")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Issue message", "before")

	root := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "First question", "delivery": "btw",
	}, "alice"))
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "First answer.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[model.Message](t, answered)

	followUp := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Thanks - one more thing.", "delivery": "steer", "in_reply_to": answer.ID,
	}, "alice")
	if followUp.Code != http.StatusCreated {
		t.Fatalf("follow-up: status=%d body=%s", followUp.Code, followUp.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, followUp); got.InReplyTo == nil || *got.InReplyTo != answer.ID ||
		len(got.Deliveries) != 1 || got.Deliveries[0].SessionID != "s1" {
		t.Fatalf("follow-up = %#v", got)
	}

	crossAgent := apitest.PostAgentMessage(t, handler, "s2", map[string]any{
		"body": "Hijack", "delivery": "steer", "in_reply_to": answer.ID,
	}, "alice")
	if crossAgent.Code != http.StatusBadRequest || !strings.Contains(crossAgent.Body.String(), `"code":"MESSAGE_INPUT"`) {
		t.Fatalf("cross-agent reply: status=%d body=%s", crossAgent.Code, crossAgent.Body.String())
	}
	issueMessage := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "On the issue"}, "alice")
	crossIssue := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Wrong conversation", "delivery": "steer", "in_reply_to": issueMessage.ID,
	}, "alice")
	if crossIssue.Code != http.StatusBadRequest || !strings.Contains(crossIssue.Body.String(), `"code":"MESSAGE_INPUT"`) {
		t.Fatalf("issue parent for agent reply: status=%d body=%s", crossIssue.Code, crossIssue.Body.String())
	}
}

type deliveryFrame struct {
	Event struct {
		Type    string      `json:"type"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			ID           string  `json:"id"`
			ReplyTo      *string `json:"reply_to"`
			Answers      *string `json:"answers"`
			ThreadRootID string  `json:"thread_root_id"`
		} `json:"payload"`
	} `json:"event"`
	Delivery struct {
		Attempt int    `json:"attempt"`
		Mode    string `json:"mode"`
	} `json:"delivery"`
}

func decodeDeliveryFrame(t *testing.T, send map[string]any) deliveryFrame {
	t.Helper()
	payload, ok := send["payload"].(string)
	if !ok {
		t.Fatalf("listener payload = %#v, want a JSON string", send)
	}
	var frame deliveryFrame
	if err := json.Unmarshal([]byte(payload), &frame); err != nil {
		t.Fatalf("decode delivery frame %s: %v", payload, err)
	}
	return frame
}

// If this test fails because it is brittle, delete it.
func TestReplyOnFailedAttemptRecordsTheAnswer(t *testing.T) {
	t.Parallel()
	live := false
	sent := []map[string]any{}
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	serve := apitest.SessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		serve(w, r)
	}))
	defer listener.Close()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, NoAgentPublisher: true, Clock: clock})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Failed then answered", "before")

	message := createIssueMessageWhileHeld(t, clock, &calls, handler, issue.Key, map[string]any{
		"body": "Did you get this?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	second := createIssueMessageWhileHeld(t, clock, &calls, handler, issue.Key, map[string]any{
		"body": "Did you get this one too?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	for _, post := range []string{message.ID, second.ID} {
		settled := testserver.SettledMessageDelivery(t, database, post, 1)
		var pinned *string
		if err := database.Pool.QueryRow(context.Background(),
			`select session_id from comment_deliveries where comment_id = $1 and attempt = 1`, post,
		).Scan(&pinned); err != nil {
			t.Fatalf("read the session of %s's attempt: %v", post, err)
		}
		if settled.State != "failed" || pinned == nil || *pinned != "s1" {
			t.Fatalf("the attempt of %s = %#v pinned to %v, want it failed and pinned to s1, the session its target names", post, settled, pinned)
		}
	}

	written := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from comments where reply_to::text = any($1::text[]) or answers::text = any($1::text[]))
			     + (select count(*) from events where payload->>'comment_id' = any($1::text[]) or payload->>'reply_to' = any($1::text[]))
		`, []string{message.ID, second.ID}).Scan(&count); err != nil {
			t.Fatalf("count what the answers wrote: %v", err)
		}
		return count
	}
	before := written()
	for _, path := range []string{
		"/api/v1/messages/" + message.ID + "/reply", "/api/v1/comments/" + message.ID + "/reply",
		"/api/v1/messages/" + second.ID + "/reply", "/api/v1/comments/" + second.ID + "/reply",
	} {
		refused := apitest.BearerRequest(t, handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": "Not mine.",
		})
		if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "REPLY_FORBIDDEN" {
			t.Fatalf("s2's answer at %s: status=%d body=%s, want 403 REPLY_FORBIDDEN", path, refused.Code, refused.Body.String())
		}
	}
	if after := written(); after != before {
		t.Fatalf("s2's refused answers wrote %d rows and events, want none", after-before)
	}

	viaComment := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+second.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Loud and clear, at the comment route.",
	})
	if viaComment.Code != http.StatusCreated {
		t.Fatalf("s1's answer at the comment reply route: status=%d body=%s", viaComment.Code, viaComment.Body.String())
	}
	if got := testserver.ReadMessageDelivery(t, database, second.ID, 1); got.ReplyID == nil || *got.ReplyID != apitest.DecodeBody[model.Comment](t, viaComment).ID {
		t.Fatalf("the attempt answered at the comment reply route = %#v, want it to record the answer", got)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Loud and clear.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply on failed attempt: status=%d body=%s", reply.Code, reply.Body.String())
	}
	answer := apitest.DecodeBody[model.Message](t, reply)
	if answer.InReplyTo == nil || *answer.InReplyTo != message.ID || answer.Body != "Loud and clear." {
		t.Fatalf("answer = %#v", answer)
	}
	if got := postEventCount(t, database, "comment.answered", answer.ID); got != 1 {
		t.Fatalf("the answer appended %d comment.answered events, want one", got)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+message.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("get message: status=%d body=%s", read.Code, read.Body.String())
	}
	stored := apitest.DecodeBody[conversations.MessageReadForTest](t, read)
	if len(stored.Message.Deliveries) != 1 {
		t.Fatalf("deliveries = %#v", stored.Message.Deliveries)
	}
	if attempt := stored.Message.Deliveries[0]; attempt.State != "sent" || attempt.Error != nil ||
		attempt.ReplyID == nil || *attempt.ReplyID != answer.ID {
		t.Fatalf("answered attempt = %#v, want sent with reply %s and no error", attempt, answer.ID)
	}
	if len(stored.Replies) != 1 || stored.Replies[0].ID != answer.ID {
		t.Fatalf("replies = %#v, want [%s]", stored.Replies, answer.ID)
	}

	repeated := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Loud and clear.",
	})
	if repeated.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, repeated).ID != answer.ID {
		t.Fatalf("repeated reply: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
}

func TestHumanReplyInheritsTheThreadTarget(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Threaded follow-up", "before")

	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Once the build is green.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[model.Message](t, answered)

	sendsBefore := len(sent)
	followUp := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "It is green now - ship it.", "in_reply_to": answer.ID,
	}, "alice")
	if followUp.InReplyTo == nil || *followUp.InReplyTo != answer.ID {
		t.Fatalf("follow-up = %#v", followUp)
	}
	if followUp.Target == nil || *followUp.Target != "session:s1" {
		t.Fatalf("follow-up target = %v, want session:s1 inherited from the thread root", followUp.Target)
	}
	if len(followUp.Deliveries) != 1 || followUp.Deliveries[0].Delivery != "btw" ||
		followUp.Deliveries[0].State != "sent" || followUp.Deliveries[0].SessionID != "s1" {
		t.Fatalf("follow-up deliveries = %#v, want one sent btw attempt to s1", followUp.Deliveries)
	}
	if len(sent) != sendsBefore+1 || sent[sendsBefore]["target_session"] != "s1" {
		t.Fatalf("listener sends = %#v, want one more to s1", sent[sendsBefore:])
	}
	frame := decodeDeliveryFrame(t, sent[sendsBefore])
	if frame.Event.Type != "comment.created" || frame.Event.Payload.ID != followUp.ID ||
		frame.Event.Payload.Answers == nil || *frame.Event.Payload.Answers != answer.ID ||
		frame.Event.Payload.ThreadRootID != root.ID {
		t.Fatalf("follow-up frame = %s, want the reply's id, the answer it answers, and the thread's root %s", sent[sendsBefore]["payload"], root.ID)
	}

	second := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+followUp.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Shipping.",
	})
	if second.Code != http.StatusCreated {
		t.Fatalf("answer to follow-up: status=%d body=%s", second.Code, second.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, second); got.InReplyTo == nil || *got.InReplyTo != followUp.ID {
		t.Fatalf("second answer = %#v", got)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+root.ID, nil, "alice")
	chain := apitest.DecodeBody[conversations.MessageReadForTest](t, read)
	if len(chain.Replies) != 3 || chain.Replies[1].ID != followUp.ID ||
		len(chain.Replies[1].Deliveries) != 1 || chain.Replies[1].Deliveries[0].State != "sent" {
		t.Fatalf("reply chain = %#v, want answer, delivered follow-up, second answer", chain.Replies)
	}

	explicit := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Actually, one more thing.", "in_reply_to": answer.ID, "target": "session:s1", "delivery": "steer",
	}, "alice")
	if len(explicit.Deliveries) != 1 || explicit.Deliveries[0].Delivery != "steer" {
		t.Fatalf("explicit delivery = %#v, want steer", explicit.Deliveries)
	}

	sendsBefore = len(sent)
	agentReply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Noted.", "in_reply_to": followUp.ID, "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if agentReply.Code != http.StatusCreated {
		t.Fatalf("agent reply: status=%d body=%s", agentReply.Code, agentReply.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, agentReply); got.Target != nil || len(got.Deliveries) != 0 {
		t.Fatalf("agent reply = %#v, want no target and no delivery", got)
	}
	plainRoot := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A note."}, "bob")
	plainReply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Seen.", "in_reply_to": plainRoot.ID}, "alice")
	if plainReply.Target != nil || len(plainReply.Deliveries) != 0 || len(sent) != sendsBefore {
		t.Fatalf("plain reply = %#v (sends=%d, want %d)", plainReply, len(sent), sendsBefore)
	}
}

// A session answering an issue message through POST /issues/{key}/messages names no target -
// the target would be itself - so the event's own `target` names no conversation. The Agents
// page groups the reply under the thread root it answers, so the event has to name that root's
// target or the open card never refreshes.
// If this test fails because it is brittle, delete it.
func TestUntargetedSessionReplyNamesItsThreadTarget(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Untargeted session reply", "before")

	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Once the build is green.", "in_reply_to": root.ID,
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("session reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	stored := apitest.DecodeBody[model.Message](t, reply)
	if stored.Target != nil {
		t.Fatalf("session reply target = %#v, want none", stored.Target)
	}

	conversation := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice")
	if conversation.Code != http.StatusOK || !strings.Contains(conversation.Body.String(), "Once the build is green.") {
		t.Fatalf("agent conversation: status=%d body=%s", conversation.Code, conversation.Body.String())
	}

	if got := postEventCount(t, database, "comment.created", stored.ID) + postEventCount(t, database, "comment.answered", stored.ID); got != 1 {
		t.Fatalf("the session reply appended %d comment.created or comment.answered events, want one", got)
	}
	payload := postEventPayload(t, database, stored.ID)
	if mentions, _ := payload["mentions"].([]any); len(mentions) != 0 {
		t.Fatalf("the session reply's event mentions %v, want nobody", mentions)
	}
	if payload["thread_root_id"] != root.ID {
		t.Fatalf("the session reply's event thread_root_id = %#v, want the root %s", payload["thread_root_id"], root.ID)
	}
}

func postEventPayload(t *testing.T, database *store.Store, id string) map[string]any {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events
		where type in ('comment.created', 'comment.answered') and payload->>'id' = $1
	`, id).Scan(&raw); err != nil {
		t.Fatalf("read the event of post %s: %v", id, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode the event payload of post %s: %v", id, err)
	}
	return payload
}

func eventThreadRootOf(t *testing.T, database *store.Store, id string) (string, bool) {
	t.Helper()
	root, named := postEventPayload(t, database, id)["thread_root_id"].(string)
	return root, named
}

func TestReplyEventsNameTheirThreadRootTarget(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Thread targets", "before")
	requireRoot := func(what, id, want string) {
		t.Helper()
		if root, named := eventThreadRootOf(t, database, id); !named || root != want {
			t.Fatalf("%s thread_root_id = %q (named=%v), want %s", what, root, named, want)
		}
	}

	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if named, ok := eventThreadRootOf(t, database, root.ID); ok {
		t.Fatalf("root thread_root_id = %q, want none - a root message is its own thread", named)
	}
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Once the build is green.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer the root: status=%d body=%s", answered.Code, answered.Body.String())
	}
	requireRoot("answer", apitest.DecodeBody[model.Message](t, answered).ID, root.ID)

	midway := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Working on it.", "in_reply_to": root.ID, "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if midway.Code != http.StatusCreated {
		t.Fatalf("session reply to the root: status=%d body=%s", midway.Code, midway.Body.String())
	}
	midwayReply := apitest.DecodeBody[model.Message](t, midway)
	if midwayReply.Target != nil {
		t.Fatalf("session reply target = %#v, want none", midwayReply.Target)
	}
	deep := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Still working.", "in_reply_to": midwayReply.ID, "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if deep.Code != http.StatusCreated {
		t.Fatalf("deep session reply: status=%d body=%s", deep.Code, deep.Body.String())
	}
	requireRoot("deep reply", apitest.DecodeBody[model.Message](t, deep).ID, root.ID)

	followUp := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "It is green now - ship it.", "in_reply_to": midwayReply.ID,
	}, "alice")
	if followUp.Target == nil || *followUp.Target != "session:s1" {
		t.Fatalf("follow-up target = %v, want session:s1 inherited from the root", followUp.Target)
	}
	requireRoot("inheriting follow-up", followUp.ID, root.ID)

	deepAnswered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+followUp.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Shipping.",
	})
	if deepAnswered.Code != http.StatusCreated {
		t.Fatalf("answer below the root: status=%d body=%s", deepAnswered.Code, deepAnswered.Body.String())
	}
	requireRoot("deep answer", apitest.DecodeBody[model.Message](t, deepAnswered).ID, root.ID)

	plainRoot := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A note."}, "alice")
	plain := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Seen.", "in_reply_to": plainRoot.ID, "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if plain.Code != http.StatusCreated {
		t.Fatalf("untargeted reply: status=%d body=%s", plain.Code, plain.Body.String())
	}
	requireRoot("reply under an untargeted root", apitest.DecodeBody[model.Message](t, plain).ID, plainRoot.ID)
	if mentions, _ := postEventPayload(t, database, plainRoot.ID)["mentions"].([]any); len(mentions) != 0 {
		t.Fatalf("the untargeted root's event mentions %v, want nobody", mentions)
	}

	agentRoot := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "First question", "delivery": "btw",
	}, "alice"))
	agentAnswered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+agentRoot.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "First answer.",
	})
	if agentAnswered.Code != http.StatusCreated {
		t.Fatalf("answer in the agent conversation: status=%d body=%s", agentAnswered.Code, agentAnswered.Body.String())
	}
	agentAnswer := apitest.DecodeBody[model.Message](t, agentAnswered)
	agentFollowUp := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "One more thing.", "delivery": "steer", "in_reply_to": agentAnswer.ID,
	}, "alice")
	if agentFollowUp.Code != http.StatusCreated {
		t.Fatalf("agent conversation follow-up: status=%d body=%s", agentFollowUp.Code, agentFollowUp.Body.String())
	}
	followUpMessage := apitest.DecodeBody[model.Message](t, agentFollowUp)
	requireRoot("agent conversation follow-up", followUpMessage.ID, agentRoot.ID)
	agentSecond := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+followUpMessage.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Done.",
	})
	if agentSecond.Code != http.StatusCreated {
		t.Fatalf("second answer in the agent conversation: status=%d body=%s", agentSecond.Code, agentSecond.Body.String())
	}
	requireRoot("agent conversation second answer", apitest.DecodeBody[model.Message](t, agentSecond).ID, agentRoot.ID)
}

// A session reads the thread a message belongs to off the delivery frame it is woken with,
// not off the issue event log, so the frame has to name the same thread root the stored
// event does - on the first attempt and on a retry, which derives it from the stored row.
func TestReplyDeliveryFrameNamesItsThreadTarget(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delivery frame thread", "before")

	threadRootOfSend := func(step string, sendsBefore int) string {
		t.Helper()
		if len(sent) != sendsBefore+1 {
			t.Fatalf("%s listener sends = %d, want %d", step, len(sent), sendsBefore+1)
		}
		return decodeDeliveryFrame(t, sent[sendsBefore]).Event.Payload.ThreadRootID
	}

	sendsBefore := len(sent)
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if named := threadRootOfSend("root", sendsBefore); named != "" {
		t.Fatalf("root frame thread_root_id = %q, want none - a root message is its own thread", named)
	}
	midway := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Once the build is green.", "in_reply_to": root.ID,
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if midway.Code != http.StatusCreated {
		t.Fatalf("session reply to the root: status=%d body=%s", midway.Code, midway.Body.String())
	}
	midwayReply := apitest.DecodeBody[model.Message](t, midway)
	if midwayReply.Target != nil {
		t.Fatalf("session reply target = %#v, want none", midwayReply.Target)
	}

	sendsBefore = len(sent)
	followUp := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "It is green now - ship it.", "in_reply_to": midwayReply.ID,
	}, "alice")
	if named := threadRootOfSend("follow-up", sendsBefore); named != root.ID {
		t.Fatalf("follow-up frame thread_root_id = %q, want the root %s", named, root.ID)
	}

	sendsBefore = len(sent)
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+followUp.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the follow-up: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if named := threadRootOfSend("retry", sendsBefore); named != root.ID {
		t.Fatalf("retry frame thread_root_id = %q, want the root %s", named, root.ID)
	}
}

// A targeted message's attempt is committed as pending before the listener is called and
// settled by a second transaction afterwards, so no Envoy send runs with a transaction open.
// A sender that dies in between leaves the attempt pending: a retry records its own attempt,
// and the session's own reply still lands on the pending one. The server's clock is held, so
// the listener client's window on the send never ends while the stand-in reads the attempt's
// row: the send answers once that read is done, however long it takes. The database judges a
// claim on a lease of the row's own that outlasts the row (lapsedStore), so the claim the test
// writes at the database's now() is live whenever the retry reads it, however late in the run
// that comes.
func TestTargetedMessageAttemptIsPendingAcrossItsSend(t *testing.T) {
	t.Parallel()
	var database *store.Store
	stateDuringSend := "not observed"
	envelopeDuringSend := "not observed"
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode targeted delivery frame: %v", err)
			}
			var state string
			var envelope *string
			err := database.Pool.QueryRow(context.Background(), `
				select state, envelope_id from comment_deliveries where comment_id = $1 and attempt = 1
			`, frame.Event.Payload.ID).Scan(&state, &envelope)
			if err != nil {
				stateDuringSend = err.Error()
			} else {
				stateDuringSend = state
				envelopeDuringSend = "null"
				if envelope != nil {
					envelopeDuringSend = *envelope
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	lapsed, _ := lapsedStore(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: lapsed, EnvoyURL: listener.URL, Clock: clocktest.Held(), Relay: true,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Durable targeted attempt", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "This attempt must be durable before its send.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	if stateDuringSend != "pending" || envelopeDuringSend != "null" {
		t.Fatalf("attempt during send = %q/%q, want a pending row with no envelope", stateDuringSend, envelopeDuringSend)
	}
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" ||
		message.Deliveries[0].EnvelopeID == nil || *message.Deliveries[0].EnvelopeID != "target-envelope" {
		t.Fatalf("settled attempt = %#v, want one sent attempt carrying its envelope", message.Deliveries)
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = now()
		where comment_id = $1 and attempt = 1
	`, message.ID); err != nil {
		t.Fatalf("strand attempt 1: %v", err)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+message.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read stranded message: status=%d body=%s", read.Code, read.Body.String())
	}
	stranded := apitest.DecodeBody[conversations.MessageReadForTest](t, read).Message
	if len(stranded.Deliveries) != 1 || stranded.Deliveries[0].State != "pending" {
		t.Fatalf("stranded attempt = %#v, want it reported pending", stranded.Deliveries)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry stranded message: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 || attempt.State != "sent" {
		t.Fatalf("retry beside a live claim = %#v, want its own attempt 2", attempt)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It arrived.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to the stranded attempt: status=%d body=%s", reply.Code, reply.Body.String())
	}
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select state from comment_deliveries where comment_id = $1 and attempt = 1
	`, message.ID).Scan(&state); err != nil {
		t.Fatalf("read answered attempt: %v", err)
	}
	if state != "sent" {
		t.Fatalf("answered stranded attempt = %q, want sent", state)
	}
}

// A send that lands on the listener and then misses the listener client's window is recorded
// failed, and a person's Retry of it is a request of its own: it goes under the key of attempt 2,
// so the listener delivers it although the first send landed, and its row names its envelope. The
// listener client's window and the take-over's tries run on the server's clock, a fake the test
// moves through each held call's window (answerWhileCallsAreHeld), so the stand-in's lookups,
// which it answers at once, are never cut by a window a loaded machine ran out. The first send's
// window ends CallWindow past its start on that clock, past the test server's take-over window
// (testTakeoverWindow), so the take-over makes no second try under the same key and the attempt
// is recorded failed at once (TestAListenerTakeOverIsWaitedOutAndARefusalSettlesAtOnce covers the
// same-key tries).
func TestARetryOfAMessageThatLandedIsDeliveredAgain(t *testing.T) {
	t.Parallel()
	var calls apitest.ListenerCalls
	var listenerState struct {
		sync.Mutex
		keys      []string
		delivered map[string]struct{}
		answering bool
	}
	listenerState.delivered = map[string]struct{}{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	clock := clocktest.New(time.Now())
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			listenerState.Lock()
			listenerState.keys = append(listenerState.keys, request.IdempotencyKey)
			missing := !listenerState.answering
			key := request.IdempotencyKey + "@" + request.TargetSession
			_, held := listenerState.delivered[key]
			listenerState.delivered[key] = struct{}{}
			listenerState.Unlock()
			if missing {
				done := calls.Holding()
				<-r.Context().Done()
				done()
			}
			if held {
				_, _ = w.Write([]byte(`{"event_id":"target-envelope-2","recipient":"s1","duplicate":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	calls.On(clock)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A send that landed then timed out", "before")

	created := answerWhileHeld(t, clock, &calls, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The send landed; the answer did not.", "target": "session:s1", "delivery": "steer",
		}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create targeted message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	relayOutOfItsRetriesOn(t, database, clock, &calls, message.ID)
	first := testserver.SettledMessageDeliveryOn(t, database, message.ID, 1, clock, &calls)
	if first.State != "failed" {
		t.Fatalf("first attempt = %#v, want one attempt recorded failed once every try missed its receipt", first)
	}
	if failure := first.Error; failure == nil || !strings.Contains(*failure, "may already have been delivered") {
		t.Fatalf("receipt-timeout error = %v, want it to say that the message may have been delivered", failure)
	}
	listenerState.Lock()
	listenerState.answering = true
	listenerState.Unlock()

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the failed attempt: status=%d body=%s", retry.Code, retry.Body.String())
	}
	resumed := apitest.DecodeBody[model.MessageDelivery](t, retry)
	if resumed.State != "sent" || resumed.Duplicate || resumed.EnvelopeID == nil {
		t.Fatalf("retry = %#v, want it sent under an envelope of its own", resumed)
	}

	listenerState.Lock()
	keys := append([]string(nil), listenerState.keys...)
	delivered := len(listenerState.delivered)
	listenerState.Unlock()
	tries, last := keys[:len(keys)-1], keys[len(keys)-1]
	original := model.CommentMentionIdempotencyKey(message.ID, "session:s1", "steer", 1)
	if len(tries) == 0 || slices.ContainsFunc(tries, func(key string) bool { return key != original }) ||
		last != model.CommentMentionIdempotencyKey(message.ID, "session:s1", "steer", 2) {
		t.Fatalf("send keys = %#v, want each try of attempt 1 under %q and the Retry under attempt 2's", keys, original)
	}
	if delivered != 2 {
		t.Fatalf("the listener delivered %d distinct keys %#v, want the message and its Retry", delivered, keys)
	}
	if got := readMessageAttemptHistory(t, database, message.ID); !reflect.DeepEqual(got, []attemptRow{
		{Attempt: 1, State: "failed", Duplicate: false},
		{Attempt: 2, State: "sent", Duplicate: false},
	}) {
		t.Fatalf("attempt history = %#v", got)
	}
}

type attemptRow struct {
	Attempt   int
	State     string
	Duplicate bool
}

func readMessageAttemptHistory(t *testing.T, database *store.Store, messageID string) []attemptRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select attempt, state, duplicate from comment_deliveries where comment_id = $1 order by attempt
	`, messageID)
	if err != nil {
		t.Fatalf("read the attempt history: %v", err)
	}
	defer rows.Close()
	history := []attemptRow{}
	for rows.Next() {
		var row attemptRow
		if err := rows.Scan(&row.Attempt, &row.State, &row.Duplicate); err != nil {
			t.Fatalf("scan the attempt history: %v", err)
		}
		history = append(history, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempt history: %v", err)
	}
	return history
}

// The control for the test above: an attempt that failed WITHOUT landing carries nothing the
// listener has seen, so its retry must reach the agent. A fix that collapses every retry of a
// message onto one key has to keep this green. A refusal is a listener take-over's failure, tried
// again inside the take-over window (intentShouldRetry) under the same key, so the attempt is recorded
// failed only when every try of that window was refused; this listener refuses every one until
// the message's own request has answered. The take-over's backoffs run on the server's clock, a
// fake the test moves through each of them while that request runs (answerWhileCallsAreHeld),
// and the stand-in counts every call it serves, so no move cuts one short.
func TestSendThatFailedBeforeLandingStillDeliversOnRetry(t *testing.T) {
	t.Parallel()
	var calls apitest.ListenerCalls
	var listenerState struct {
		sync.Mutex
		answering bool
		delivered map[string]struct{}
	}
	listenerState.delivered = map[string]struct{}{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			listenerState.Lock()
			refusing := !listenerState.answering
			if !refusing {
				listenerState.delivered[request.IdempotencyKey+"@"+request.TargetSession] = struct{}{}
			}
			listenerState.Unlock()
			if refusing {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"listener refused the send"}`))
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	clock := clocktest.New(time.Now())
	calls.On(clock)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A send that never landed", "before")

	created := answerWhileHeld(t, clock, &calls, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Nothing reached the listener.", "target": "session:s1", "delivery": "steer",
		}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create targeted message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	testserver.RelayOutOfItsRetries(t, database, message.ID)
	if settled := testserver.SettledMessageDelivery(t, database, message.ID, 1); settled.State != "failed" {
		t.Fatalf("first attempt = %#v, want one attempt recorded failed once every try was refused", settled)
	}
	listenerState.Lock()
	listenerState.answering = true
	listenerState.Unlock()

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the failed attempt: status=%d body=%s", retry.Code, retry.Body.String())
	}
	resumed := apitest.DecodeBody[model.MessageDelivery](t, retry)
	if resumed.State != "sent" {
		t.Fatalf("retry of an attempt that never landed = %#v, want it delivered", resumed)
	}
	listenerState.Lock()
	delivered := len(listenerState.delivered)
	listenerState.Unlock()
	if delivered != 1 {
		t.Fatalf("the listener delivered %d distinct keys, want the retry to reach the agent once", delivered)
	}
	if got := readMessageAttemptHistory(t, database, message.ID); !reflect.DeepEqual(got, []attemptRow{
		{Attempt: 1, State: "failed", Duplicate: false},
		{Attempt: 2, State: "sent", Duplicate: false},
	}) {
		t.Fatalf("attempt history = %#v", got)
	}
}

// A Retry through a message route in another mode, of a post to a session and of one to a role
// whose stranded attempt names its session or none, opens an attempt of its own and leaves the
// stranded one's row and mode as they were. Once the Retry was sent, the relay settles the stranded
// attempt failed with its own comment.delivery receipt, and sends nothing for it.
func TestAMessageRoutesRetryLeavesTheStrandedAttemptUnsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, target string
		unnamed      bool
	}{
		{name: "session:s1", target: "session:s1"},
		{name: "role:planner", target: "role:planner"},
		{name: "role:planner, whose attempt names no session", target: "role:planner", unnamed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var listenerState struct {
				sync.Mutex
				sends []struct{ key, session string }
			}
			const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer","btw","aside"]}]`
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
					apitest.WriteSessionRecord(t, w, sessions, "s1")
				case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
					_, _ = w.Write([]byte(sessions))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/planner":
					_, _ = w.Write([]byte(`{"role":"planner","holder":"s1","title":"planner","capabilities":["steer","btw","aside"]}`))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var request struct {
						TargetSession  string `json:"target_session"`
						IdempotencyKey string `json:"idempotency_key"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Errorf("decode targeted send: %v", err)
					}
					listenerState.Lock()
					listenerState.sends = append(listenerState.sends, struct{ key, session string }{
						request.IdempotencyKey, request.TargetSession,
					})
					listenerState.Unlock()
					_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer listener.Close()
			handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A retry in another mode", "before")

			body := "Steer first, then ask about it instead (" + row.target + ")."
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": body, "target": row.target, "delivery": "steer",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create targeted message: status=%d body=%s", created.Code, created.Body.String())
			}
			message := apitest.DecodeBody[model.Message](t, created)

			strandMessageAttempt(t, database, message.ID)
			if row.unnamed {
				apitest.SeedExec(t, database, "the attempt before its send named a session", `
					update comment_deliveries set session_id = null where comment_id = $1
				`, message.ID)
			}

			retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{
				"delivery": "btw",
			}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry in another mode: status=%d body=%s", retry.Code, retry.Body.String())
			}
			opened := apitest.DecodeBody[model.MessageDelivery](t, retry)
			if opened.Attempt != 2 || opened.Delivery != "btw" || opened.State != "sent" {
				t.Fatalf("mode-change retry = %#v, want a second attempt sent as btw", opened)
			}
			if opened.SessionID != "s1" {
				t.Fatalf("mode-change retry session = %q, want s1", opened.SessionID)
			}

			apitest.StrandIntentsOf(t, database, message.ID)
			testserver.SettledMessageDelivery(t, database, message.ID, 1)
			superseded := testserver.ReadMessageDelivery(t, database, message.ID, 1)
			if superseded.State != "failed" {
				t.Fatalf("stranded attempt = %#v, want it settled failed as superseded", superseded)
			}
			if superseded.Error == nil || !strings.Contains(*superseded.Error, "superseded") {
				t.Fatalf("stranded attempt error = %v, want it to say it was superseded", superseded.Error)
			}
			if superseded.Delivery != "steer" {
				t.Fatalf("stranded attempt mode = %q, want its own mode kept", superseded.Delivery)
			}

			if receipts := apitest.MessageDeliveryReceiptRows(t, database, message.ID); !reflect.DeepEqual(
				receipts, []apitest.DeliveryReceipt{{Attempt: 2, State: "sent"}, {Attempt: 1, State: "failed"}},
			) {
				t.Fatalf("comment.delivery receipts = %#v, want exactly one per attempt stating its outcome", receipts)
			}

			listenerState.Lock()
			sends := append([]struct{ key, session string }(nil), listenerState.sends...)
			listenerState.Unlock()
			if len(sends) != 2 {
				t.Fatalf("sends = %#v, want the message's and the Retry's", sends)
			}
			if sends[0].key != model.CommentMentionIdempotencyKey(message.ID, row.target, "steer", 1) || sends[1].key != model.CommentMentionIdempotencyKey(message.ID, row.target, "steer", 2) {
				t.Fatalf("send keys = %#v, want one key per attempt", sends)
			}
			if sends[1].session != "s1" {
				t.Fatalf("mode-change send went to %q, want s1", sends[1].session)
			}
		})
	}
}

func strandMessageAttempt(t *testing.T, database *store.Store, messageID string) time.Time {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		delete from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1
		  and (payload ->> 'attempt')::int = 1
	`, messageID); err != nil {
		t.Fatalf("drop the stranded attempt's receipt: %v", err)
	}
	var claimedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, duplicate = false,
		    claimed_at = now() - interval '5 minutes'
		where comment_id = $1 and attempt = 1
		returning claimed_at
	`, messageID).Scan(&claimedAt); err != nil {
		t.Fatalf("strand attempt 1: %v", err)
	}
	strandMessageIntent(t, database, messageID, 1)
	return claimedAt
}

func strandMessageIntent(t *testing.T, database *store.Store, messageID string, attempt int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update delivery_intents i
		set state = 'pending', settled_at = null, last_error = null,
		    next_attempt_at = now() + interval '1 hour',
		    attempt_count = 0, claimed_at = d.claimed_at
		from comment_deliveries d
		where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		  and i.post_kind = $1 and i.post_id = $2 and i.attempt = $3
	`, model.IntentPostComment, messageID, attempt); err != nil {
		t.Fatalf("strand the delivery intent of attempt %d of %s: %v", attempt, messageID, err)
	}
}

// The attempt row is committed pending before its send, so the session can answer the frame
// while it is still in flight. The answer appends comment.answered and no receipt of its own,
// so the settle transaction still owes the attempt its comment.delivery: without it the
// conversation has a delivered, answered attempt no delivery event ever describes.
// If this test fails because it is brittle, delete it.
func TestReplyDuringASendStillRecordsTheDeliveryReceipt(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	replied := 0
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Attempt int `json:"attempt"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode targeted delivery frame: %v", err)
			}
			reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+frame.Event.Payload.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
				"body": "Answered before the send returned.",
			})
			if reply.Code != http.StatusCreated {
				t.Errorf("reply from inside the send: status=%d body=%s", reply.Code, reply.Body.String())
			}
			replied++
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var database *store.Store
	handler, database = testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered mid-send", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Answer this while it is still in flight.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	testserver.AwaitIntentsSettled(t, database, message.ID)
	if replied != 1 {
		t.Fatalf("the session answered %d times, want exactly one reply from inside the send", replied)
	}

	var receipts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 and (payload ->> 'attempt')::int = 1
	`, message.ID).Scan(&receipts); err != nil {
		t.Fatalf("count delivery receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("comment.delivery events for attempt 1 = %d, want exactly one receipt", receipts)
	}
	var answers int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'comment.answered'
	`).Scan(&answers); err != nil {
		t.Fatalf("count answers: %v", err)
	}
	if answers != 1 {
		t.Fatalf("comment.answered events = %d, want the session's one reply", answers)
	}
}

// TestReplyDuringASendThatErrorsStillRecordsTheOwedReceiptAsSent is the message twin of the
// owed-receipt-from-row rule: a send that errors after the session has already replied leaves
// the row "sent" (the reply's own write, which always wins over whatever the send reports), so
// the one receipt this attempt owes must say "sent" too - built from that row, not from the
// send's own failed outcome. The receipt as the relay's send reported it already
// reads "failed" with the send's error text at the point the settle discovers the row was
// answered first; only receiptOf, built from the row settleDeliveryAttempt just read, gets this
// right.
// If this test fails because it is brittle, delete it.
func TestReplyDuringASendThatErrorsStillRecordsTheOwedReceiptAsSent(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	replied := 0
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Attempt int `json:"attempt"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode targeted delivery frame: %v", err)
			}
			reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+frame.Event.Payload.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
				"body": "Answered before the send errored.",
			})
			if reply.Code != http.StatusCreated {
				t.Errorf("reply from inside the send: status=%d body=%s", reply.Code, reply.Body.String())
			}
			replied++
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var database *store.Store
	handler, database = testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered before an erroring send returns", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Answer this before the send errors.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	testserver.AwaitIntentsSettled(t, database, message.ID)
	if replied != 1 {
		t.Fatalf("the session answered %d times, want exactly one reply from inside the send", replied)
	}

	row := messageAttemptRow(t, database, message.ID, 1)
	if !strings.HasPrefix(row, "sent/") {
		t.Fatalf("attempt row = %q, want the reply's sent state kept over the send's own error", row)
	}
	if receipts := messageDeliveryReceipts(t, database, message.ID, 1); receipts != row {
		t.Fatalf("comment.delivery events for attempt 1 = %q, want the one receipt %q the answered row owes", receipts, row)
	}
}

// The same window, answered the other way: the answer's error branch records the refusal and
// appends the attempt's own comment.delivery, so the settle transaction owes no receipt. One
// appended anyway would say "sent" over a row that says "failed", and every reader of the
// receipts - the conversation card, the issue log, a NATS consumer - would show the refused
// delivery as delivered.
// If this test fails because it is brittle, delete it.
func TestErrorReplyDuringASendLeavesOneReceiptAgreeingWithTheAttempt(t *testing.T) {
	t.Parallel()
	const refusal = "the session could not accept this steer"
	var handler http.Handler
	replied := 0
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Attempt int `json:"attempt"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode targeted delivery frame: %v", err)
			}
			reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+frame.Event.Payload.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
				"error": refusal,
			})
			if reply.Code != http.StatusOK {
				t.Errorf("refusal from inside the send: status=%d body=%s", reply.Code, reply.Body.String())
			}
			replied++
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var database *store.Store
	handler, database = testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refused mid-send", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Refuse this while it is still in flight.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	testserver.AwaitIntentsSettled(t, database, message.ID)
	if replied != 1 {
		t.Fatalf("the session refused %d times, want exactly one refusal from inside the send", replied)
	}

	var receipts []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(
			(payload ->> 'state') || '/' || coalesce(payload ->> 'error', '') order by id
		), '{}')
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 and (payload ->> 'attempt')::int = 1
	`, message.ID).Scan(&receipts); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	var attempt string
	if err := database.Pool.QueryRow(context.Background(), `
		select state || '/' || coalesce(error, '') from comment_deliveries where comment_id = $1 and attempt = 1
	`, message.ID).Scan(&attempt); err != nil {
		t.Fatalf("read attempt row: %v", err)
	}
	if attempt != "failed/"+refusal {
		t.Fatalf("attempt row = %q, want the refusal the session reported", attempt)
	}
	if len(receipts) != 1 || receipts[0] != attempt {
		t.Fatalf("comment.delivery events for attempt 1 = %#v, want the one receipt %q the refusal left", receipts, attempt)
	}
}

// A resumed attempt keeps the recipient its row names, even when the message is targeted at a
// role whose holder has moved since. The attempt the listener already deduplicated under the
// mention's key belongs to the session that frame was sent to: re-pointing it at the new holder
// sends one attempt number to two sessions under one key and leaves the first unable to answer
// the frame it is holding. A retry that wants the new holder takes an attempt of its own. The
// role's new holder, live, may still answer an attempt sent for the role
// (lookUpRoleHolderReply); once the original recipient has answered, its reply is the attempt's,
// and the new holder is answered with it.
func TestAResumedRoleMessageKeepsItsOriginalRecipient(t *testing.T) {
	t.Parallel()
	roleHolder := "s1"
	roleLookups := 0
	sends := []map[string]any{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]},` +
		`{"session_id":"s2","title":"reviewer","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			roleLookups++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": "reviewer", "holder": roleHolder, "title": roleHolder, "capabilities": []string{"steer"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
			apitest.WriteSessionRecord(t, w, sessions, "s2")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			sends = append(sends, request)
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Role message stranded mid-send", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The holder moves while this attempt is stranded.", "target": "role:reviewer", "delivery": "steer",
	}, "alice")
	if settled := testserver.SettledMessageDelivery(t, database, message.ID, 1); settled.SessionID != "s1" {
		t.Fatalf("the role message's first attempt settled %#v, want it sent to s1", settled)
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, claimed_at = now() - interval '2 minutes'
		where comment_id = $1 and attempt = 1
	`, message.ID); err != nil {
		t.Fatalf("strand attempt 1 past its lease: %v", err)
	}
	roleHolder = "s2"
	sends = nil
	apitest.StrandIntentsOf(t, database, message.ID)
	if settled := testserver.SettledMessageDelivery(t, database, message.ID, 1); settled.SessionID != "s1" || settled.State != "sent" {
		t.Fatalf("resumed attempt = %#v, want attempt 1 still recorded against s1", settled)
	}
	if len(sends) != 1 || sends[0]["target_session"] != "s1" || sends[0]["idempotency_key"] != model.CommentMentionIdempotencyKey(message.ID, "role:reviewer", "steer", 1) {
		t.Fatalf("resumed send = %#v, want the original key delivered to s1", sends)
	}
	if roleLookups != 1 {
		t.Fatalf("role lookups = %d, want only the one the message's creation made", roleLookups)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It reached me.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the original recipient's reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	first := apitest.DecodeBody[model.Message](t, reply)
	second := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": "I hold the role now.",
	})
	if second.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, second).ID != first.ID {
		t.Fatalf("the new holder's reply after the first: status=%d body=%s, want 200 with the first reply %s", second.Code, second.Body.String(), first.ID)
	}
}

func messageDeliveryReceipts(t *testing.T, database *store.Store, messageID string, attempt int) string {
	t.Helper()
	var receipts string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(
			(payload ->> 'state') || '/' || coalesce(payload ->> 'error', ''), ' | ' order by id
		), '')
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 and (payload ->> 'attempt')::int = $2
	`, messageID, attempt).Scan(&receipts); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	return receipts
}

func messageAttemptRow(t *testing.T, database *store.Store, messageID string, attempt int) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select state || '/' || coalesce(error, '')
		from comment_deliveries where comment_id = $1 and attempt = $2
	`, messageID, attempt).Scan(&row); err != nil {
		t.Fatalf("read attempt row: %v", err)
	}
	return row
}

func issueMessageRows(t *testing.T, handler http.Handler, issueKey string) []conversations.MessageReadForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/messages", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list issue messages: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]conversations.MessageReadForTest](t, response)
}

// An issue's message list holds each post that was a message, and each post to a recipient that came
// through a message route, one row per thread root, oldest first: a reply belongs inside its root's
// thread rather than beside it, a targeted root carries its delivery attempts, and each row is what
// the per-message read hands back. A comment of the issue is not listed, with a mention or without,
// nor is another issue's message, nor a thread whose first post a message route wrote to nobody: a
// page of the release before draws the comment list beside this one, and showed such a thread
// twice. The issue's comment list holds every one of these threads, at both versions.
func TestIssueMessageListCarriesEachRootWithItsThreadAndDeliveries(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1",` +
		`"roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Issue message list", "before")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Another issue", "before")
	oldMessage := func(key, body string) (message struct{ ID string }) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			insert into messages (issue_key, author, body) values ($1, '{"kind": "user", "id": "alice"}', $2) returning id::text
		`, key, body).Scan(&message.ID); err != nil {
			t.Fatalf("write a message on %s as the release before does: %v", key, err)
		}
		return message
	}

	root := oldMessage(issue.Key, "Ship the build tonight")
	reply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Once the build is green.", "in_reply_to": root.ID,
	}, "bob")
	targeted := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	elsewhere := oldMessage(other.Key, "On another issue")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The rollout waits on the canary."}, "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Can you look?", "mentions": []map[string]any{{"target": "session:s1", "delivery": "steer"}},
	}, "alice")
	answer := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "It can, once the canary is green.", "in_reply_to": targeted.ID,
	}, "bob")
	toNobody := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The canary takes an hour."}, "alice")
	underIt := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Two, with the smoke run.", "in_reply_to": toNobody.ID,
	}, "bob")
	testserver.AwaitIntentsSettled(t, database, targeted.ID, answer.ID)

	rows := issueMessageRows(t, handler, issue.Key)
	if len(rows) != 2 {
		t.Fatalf("issue message rows = %#v, want one per root (%s and %s)", rows, root.ID, targeted.ID)
	}
	if rows[0].Message.ID != root.ID || rows[1].Message.ID != targeted.ID {
		t.Fatalf("listed ids = %s, %s; want %s then %s, oldest first", rows[0].Message.ID, rows[1].Message.ID, root.ID, targeted.ID)
	}
	if len(rows[0].Replies) != 1 || rows[0].Replies[0].ID != reply.ID {
		t.Fatalf("plain root replies = %#v, want the one reply %s inside its root", rows[0].Replies, reply.ID)
	}
	if len(rows[0].Message.Deliveries) != 0 {
		t.Fatalf("untargeted root deliveries = %#v, want none", rows[0].Message.Deliveries)
	}
	if got := rows[1].Message.Deliveries; len(got) != 1 || got[0].Attempt != 1 ||
		got[0].SessionID != "s1" || got[0].State != "sent" {
		t.Fatalf("targeted root deliveries = %#v, want its one sent attempt to s1", got)
	}
	if len(rows[1].Replies) != 1 || rows[1].Replies[0].ID != answer.ID {
		t.Fatalf("targeted root replies = %#v, want the one reply %s inside its root", rows[1].Replies, answer.ID)
	}
	for _, row := range rows {
		if row.Message.ID == elsewhere.ID {
			t.Fatalf("message %s on %s is listed on %s", elsewhere.ID, other.Key, issue.Key)
		}
	}

	for index, id := range []string{root.ID, targeted.ID} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+id, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read message %s: status=%d body=%s", id, read.Code, read.Body.String())
		}
		if expected := apitest.DecodeBody[conversations.MessageReadForTest](t, read); !reflect.DeepEqual(rows[index], expected) {
			t.Fatalf("listed row for %s = %#v, want the message read's %#v", id, rows[index], expected)
		}
	}

	path, leftOut := "/issues/"+issue.Key, []string{toNobody.ID, underIt.ID}
	for target, absent := range map[string][]string{
		"/api/v1" + path + "/messages":                leftOut,
		"/api/v1" + path + "/messages?order=activity": leftOut,
		"/api/v2" + path + "/messages":                leftOut,
		"/api/v1" + path + "/comments":                nil,
		"/api/v2" + path + "/comments":                nil,
	} {
		body := string(apitest.GetRaw(t, handler, target))
		for _, id := range []string{root.ID, reply.ID, targeted.ID, answer.ID, toNobody.ID, underIt.ID} {
			if held, want := strings.Contains(body, id), !slices.Contains(absent, id); held != want {
				t.Errorf("GET %s holds post %s: %t, want %t", target, id, held, want)
			}
		}
	}

	if otherRows := issueMessageRows(t, handler, other.Key); len(otherRows) != 1 ||
		otherRows[0].Message.ID != elsewhere.ID {
		t.Fatalf("other issue rows = %#v, want its own message %s alone", otherRows, elsewhere.ID)
	}
}

func TestIssueMessageListWithoutMessagesIsAnEmptyArray(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "No messages", "before")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages", nil, "alice")
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "[]" {
		t.Fatalf("list an issue with no messages: status=%d body=%s, want []", response.Code, response.Body.String())
	}
}
