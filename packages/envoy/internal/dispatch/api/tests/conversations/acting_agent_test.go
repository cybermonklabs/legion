//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAnAgentsAnswerReviewAndSnoozeAreRecordedAsThePersonWithItsActBesideThem(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ACT", "Recording who acted", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	named := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option, with a session named?")
	if answered := apitest.AnswerAsToken(t, handler, named, token.Token, apitest.ActingSession, map[string]any{
		"selected": []string{"Yes"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("answer with a personal token: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.StoredAskAnswer(t, database, named)
	if answer.User != "alice" {
		t.Fatalf("the stored answer's user = %q, want the person alice", answer.User)
	}
	apitest.RequireActingToken(t, "the stored answer's", answer.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
	event := apitest.LatestAskEventActor(t, database, named, "ask.answered")
	apitest.RequirePersonActor(t, "the ask.answered event's", event, "alice")
	apitest.RequireActingToken(t, "the ask.answered event's", event.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)

	unnamed := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option, with no session named?")
	if answered := apitest.AnswerAsToken(t, handler, unnamed, token.Token, "", map[string]any{
		"selected": []string{"No"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("answer naming no session: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.RequireActingToken(t, "the answer of a caller that named no session", apitest.StoredAskAnswer(t, database, unnamed).Act,
		"", token, model.ScopePerson, model.ScopeApprove)

	reviewed := apitest.AgentRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+apitest.ActingSession,
		map[string]any{"state": "approved"}, token.Token)
	if reviewed.Code != http.StatusCreated {
		t.Fatalf("review with a personal token: status=%d body=%s", reviewed.Code, reviewed.Body.String())
	}
	review := apitest.DecodeBody[model.ArtifactReview](t, reviewed)
	apitest.RequirePersonActor(t, "the review's", review.Actor, "alice")
	apitest.RequireActingToken(t, "the review's", review.Actor.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)

	snoozed := apitest.AgentRequest(t, handler, http.MethodPatch,
		"/api/v2/me/marks/ask/"+named+"?session="+apitest.ActingSession,
		map[string]any{"snoozed_until": testserver.DatabaseNow(t, database.Pool).Add(apitest.PastTheRun).UTC().Format(time.RFC3339)}, token.Token)
	if snoozed.Code != http.StatusOK {
		t.Fatalf("snooze with a personal token: status=%d body=%s", snoozed.Code, snoozed.Body.String())
	}
	snooze := apitest.ScanEventActor(t, database, `select actor from events where type = 'user_state.updated' order by id desc limit 1`)
	apitest.RequirePersonActor(t, "the snooze's", snooze, "alice")
	apitest.RequireActingToken(t, "the snooze's", snooze.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
}

func TestABrokerTokensAnswerActsAsTheSessionTheBrokerProved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-dev-box-token-that-answers"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))

	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "BRK", "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BRK", "title": "Answered under a broker token", "spec": "# Spec",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	askID := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which option?")

	answered := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
	}))
	if answered.Code != http.StatusOK {
		t.Fatalf("answer under a broker token: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.StoredAskAnswer(t, rig.Database, askID)
	if answer.User != apitest.BrokerTestPerson {
		t.Fatalf("the stored answer's user = %q, want the person %q", answer.User, apitest.BrokerTestPerson)
	}
	if answer.Act == nil || answer.Act.Session != apitest.BrokerTestSession || answer.Act.TokenID != "" {
		t.Fatalf("the stored answer's act = %+v, want the session the broker proved and no token row", answer.Act)
	}
	if !slices.Equal(answer.Act.Scopes, []string{model.ScopePerson}) {
		t.Fatalf("the stored answer's act scopes = %v, want person alone", answer.Act.Scopes)
	}
}

// TestAnActsSessionIsProvenOnlyWhereTheCredentialProvedIt also checks whom each answer is charged
// to and how its access line names it: a session the request names (in ?session= or the body)
// under a personal token, and a session a broker-issued token proves, are charged to that session
// and logged as it, with the token as the line's credential; a personal token that names none is
// charged to its own id and logged as its owner.
func TestAnActsSessionIsProvenOnlyWhereTheCredentialProvedIt(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	shares, charged := apitest.NewObservedShares(metrics.New(), clock.Real())
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: apitest.FlooredStore(t), Logger: logger, Shares: shares})
	caller := testserver.NewBrokerCaller(t)
	const brokerToken = "a-dev-box-token-whose-session-is-proven"
	rig.Broker.Says(brokerToken, apitest.PersonScopedTokenAnswer(caller.Jkt))
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, apitest.ActingTokenName, nil)
	presenting := func(t *testing.T, askID, query string, body map[string]any) *httptest.ResponseRecorder {
		body["expected_edited_at"] = nil
		return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer"+query, brokerToken, body))
	}
	namesTheTokensSession := []string{"caller_kind=session caller=" + apitest.ActingSession + " ", "credential=token:" + apitest.BrokerTestPerson}
	namesTheBrokersSession := []string{"caller_kind=session caller=" + apitest.BrokerTestSession + " ", "credential=broker-token:"}

	for _, answer := range []struct {
		name          string
		send          func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder
		session       string
		sessionProven bool
		charge        accesslogtest.Charge
		line          []string
	}{
		{"a personal token naming its session in ?session=", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.AnswerAsToken(t, rig.Handler, askID, personal.Token, apitest.ActingSession, body)
		}, apitest.ActingSession, false, accesslogtest.Charge{Kind: "session", Key: apitest.ActingSession}, namesTheTokensSession},
		{"a personal token naming its session in the body", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": apitest.ActingSession}
			return apitest.AnswerAsToken(t, rig.Handler, askID, personal.Token, "", body)
		}, apitest.ActingSession, false, accesslogtest.Charge{Kind: "session", Key: apitest.ActingSession}, namesTheTokensSession},
		{"a personal token whose body says its session is proven", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{
				"kind": "session", "id": apitest.ActingSession, "proven": true,
				"act": map[string]any{"session": apitest.ActingSession, "session_proven": true},
			}
			return apitest.AnswerAsToken(t, rig.Handler, askID, personal.Token, "", body)
		}, apitest.ActingSession, false, accesslogtest.Charge{Kind: "session", Key: apitest.ActingSession}, namesTheTokensSession},
		{"a personal token naming no session", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.AnswerAsToken(t, rig.Handler, askID, personal.Token, "", body)
		}, "", false, accesslogtest.Charge{Kind: "token", Key: personal.ID}, []string{"caller_kind=token caller=" + apitest.BrokerTestPerson + " "}},
		{"a broker-issued token naming no session", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return presenting(t, askID, "", body)
		}, apitest.BrokerTestSession, true, accesslogtest.Charge{Kind: "session", Key: apitest.BrokerTestSession}, namesTheBrokersSession},
		{"a broker-issued token naming its own session in ?session=", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return presenting(t, askID, "?session="+apitest.BrokerTestSession, body)
		}, apitest.BrokerTestSession, true, accesslogtest.Charge{Kind: "session", Key: apitest.BrokerTestSession}, namesTheBrokersSession},
		{"a broker-issued token naming its own session in the body", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
			return presenting(t, askID, "", body)
		}, apitest.BrokerTestSession, true, accesslogtest.Charge{Kind: "session", Key: apitest.BrokerTestSession}, namesTheBrokersSession},
	} {
		t.Run(answer.name, func(t *testing.T) {
			askID := testserver.OpenAskAs(t, rig.Handler, fixture.Issue, "session-asking", "Which option for "+answer.name+"?")
			lines, charges := len(apitest.AccessLines(t, logged)), len(charged.All())
			answered := answer.send(t, askID, map[string]any{"selected": []string{"Yes"}})
			if answered.Code != http.StatusOK {
				t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
			}
			made := charged.All()[charges:]
			if len(made) != 1 || made[0].Kind != answer.charge.Kind || made[0].Key != answer.charge.Key {
				t.Errorf("the answer made the charges %+v, want one to %s %s", made, answer.charge.Kind, answer.charge.Key)
			}
			written := apitest.AccessLines(t, logged)[lines:]
			if len(written) != 1 {
				t.Fatalf("the answer wrote %d access-log lines, want 1:\n%s", len(written), strings.Join(written, "\n"))
			}
			for _, want := range answer.line {
				if !strings.Contains(written[0], want) {
					t.Errorf("the answer's access line does not carry %q: %s", want, written[0])
				}
			}
			event := apitest.LatestAskEventActor(t, rig.Database, askID, "ask.answered")
			apitest.RequirePersonActor(t, "the ask.answered event's", event, apitest.BrokerTestPerson)
			if !event.Proven {
				t.Fatalf("the ask.answered event's actor = %+v, want its person proven", event)
			}
			for what, act := range map[string]*model.ActorAct{
				"the ask.answered event's act": event.Act,
				"the stored answer's act":      apitest.StoredAskAnswer(t, rig.Database, askID).Act,
			} {
				if act == nil || act.Session != answer.session || act.SessionProven != answer.sessionProven {
					t.Fatalf("%s = %+v, want session %q with session_proven %t", what, act, answer.session, answer.sessionProven)
				}
			}
		})
	}
}

func TestTheBodysActorNamesTheActingSessionWhereTheCredentialProvedNone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ACT", "The body names the acting session", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	answered := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
		"actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
	}, token.Token)
	if answered.Code != http.StatusOK {
		t.Fatalf("answer with the session in the body: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.RequireActingToken(t, "the answer of a caller that named its session in the body",
		apitest.StoredAskAnswer(t, database, askID).Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)

	state := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"pinned": true, "actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
	}, token.Token)
	if state.Code != http.StatusOK {
		t.Fatalf("pin the issue with the session in the body: status=%d body=%s", state.Code, state.Body.String())
	}
	pinned := apitest.ScanEventActor(t, database, `select actor from events where type = 'user_state.updated' order by id desc limit 1`)
	apitest.RequirePersonActor(t, "the pin's", pinned, "alice")
	apitest.RequireActingToken(t, "the pin's", pinned.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
}

func TestABodyActorNamingAnotherSessionThanTheCredentialProvedIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-dev-box-token-whose-body-lies"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "A body that names another session", "spec": "# Spec",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key

	refused := rig.Serve(caller.Presenting(t, http.MethodPost,
		"/api/v1/asks/"+testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Whose session?")+"/answer", token, map[string]any{
			"selected": []string{"Yes"}, "expected_edited_at": nil,
			"actor": map[string]any{"kind": "session", "id": "session-someone-else"},
		}))
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("answer naming another session: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH", refused.Code, refused.Body.String())
	}
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
	if !strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, apitest.BrokerTestSession) {
		t.Fatalf("refusal = %+v, want a pointer to whoami without naming %s", refusal, apitest.BrokerTestSession)
	}

	agreed := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "The same session?")
	answered := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+agreed+"/answer", token, map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
		"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession},
	}))
	if answered.Code != http.StatusOK {
		t.Fatalf("answer naming the session the broker proved: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if act := apitest.StoredAskAnswer(t, rig.Database, agreed).Act; act == nil || act.Session != apitest.BrokerTestSession {
		t.Fatalf("the stored answer's act = %+v, want the session the broker proved", act)
	}
}

func TestThePersonChangesTheAnswerTheirAgentMadeAndEveryReaderStillSeesThem(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ACT", "Changing an agent's answer", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	if answered := apitest.AnswerAsToken(t, handler, askID, token.Token, apitest.ActingSession, map[string]any{
		"selected": []string{"Yes"}, "text": "The agent's answer.",
	}); answered.Code != http.StatusOK {
		t.Fatalf("the agent answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	agentAnswer := apitest.StoredAskAnswer(t, database, askID)

	changed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"No"}, "text": "The person's own answer.",
		"expected_answer_at": agentAnswer.At.UTC().Format(time.RFC3339Nano),
	}, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("alice changes the answer her agent made: status=%d body=%s", changed.Code, changed.Body.String())
	}
	if current := apitest.StoredAskAnswer(t, database, askID); current.Act != nil || current.User != "alice" {
		t.Fatalf("the person's own answer = %+v, want alice's with no act", current)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
	}
	history := apitest.DecodeBody[struct {
		Answers []model.AskAnswer `json:"answers"`
	}](t, read).Answers
	if len(history) != 2 {
		t.Fatalf("the ask's answer history = %+v, want the agent's answer and the person's", history)
	}
	apitest.RequireActingToken(t, "the first answer in the history", history[0].Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
	if history[1].Act != nil {
		t.Fatalf("the person's own answer in the history carries act %+v, want none", history[1].Act)
	}

	mine := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if mine.Code != http.StatusOK {
		t.Fatalf("read my answers: status=%d body=%s", mine.Code, mine.Body.String())
	}
	rows := apitest.DecodeBody[displaymodel.MyAnswersResponse](t, mine).Rows
	if len(rows) != 2 || rows[0].Answer == nil || rows[1].Answer == nil {
		t.Fatalf("my answers = %+v, want both answers", rows)
	}
	if rows[0].Answer.Act != nil {
		t.Fatalf("my answers' newest row carries act %+v, want none", rows[0].Answer.Act)
	}
	apitest.RequireActingToken(t, "my answers' older row", rows[1].Answer.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)

	var notified []bool
	rowsOfEvents, err := database.Pool.Query(context.Background(), `
		select notify from events where type = 'ask.answered' and payload->>'id' = $1 order by id
	`, askID)
	if err != nil {
		t.Fatalf("read the ask.answered events: %v", err)
	}
	defer rowsOfEvents.Close()
	for rowsOfEvents.Next() {
		var notify bool
		if err := rowsOfEvents.Scan(&notify); err != nil {
			t.Fatalf("scan an ask.answered event: %v", err)
		}
		notified = append(notified, notify)
	}
	if !slices.Equal(notified, []bool{true, true}) {
		t.Fatalf("the ask.answered events notify = %v, want both to notify as a browser's answer does", notified)
	}
}

func TestTheSessionsAnswersListCarriesTheActOfAnAnswerMadeForThePerson(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	token := apitest.MintPersonalToken(t, f.Handler, "alice", apitest.ActingTokenName, nil)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	if answered := apitest.AnswerAsToken(t, f.Handler, askID, token.Token, apitest.ActingSession, map[string]any{
		"selected": []string{"Postgres"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("the agent answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	apitest.RequirePersonActor(t, "the listed answer's author", item.Author, "alice")
	apitest.RequireActingToken(t, "the listed answer's author", item.Author.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
}

func TestAMessageAnAgentSentForItsPersonIsRecordedWithItsActAndRefusedByTheAccept(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	created := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages?session="+apitest.ActingSession, map[string]any{
		"body": "Where is the dashboard?", "delivery": "aside",
	}, token.Token)
	if created.Code != http.StatusCreated {
		t.Fatalf("send a direct message with a personal token: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	apitest.RequirePersonActor(t, "the message's author", message.Author, "alice")
	apitest.RequireActingToken(t, "the message's author", message.Author.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)

	refused := apitest.AcceptDelivery(t, handler, message.ID, 1, "s1")
	if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ACCEPT_WRITTEN_BY_AGENT" {
		t.Fatalf("accept a message an agent wrote: status=%d body=%s, want 409 ACCEPT_WRITTEN_BY_AGENT", refused.Code, refused.Body.String())
	}
	if len(apitest.AcceptedEvents(t, database, message.ID)) != 0 {
		t.Fatal("the refused accept appended a message.accepted event")
	}

	own := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "And where are the logs?", "delivery": "aside",
	}, "alice")
	if own.Code != http.StatusCreated {
		t.Fatalf("send the same message in a browser: status=%d body=%s", own.Code, own.Body.String())
	}
	typed := apitest.DecodeBody[model.Message](t, own)
	if typed.Author.Act != nil {
		t.Fatalf("a browser's message carries act %+v, want none", typed.Author.Act)
	}
	if accepted := apitest.AcceptDelivery(t, handler, typed.ID, 1, "s1"); accepted.Code != http.StatusOK {
		t.Fatalf("accept the message the person typed: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

func TestACommentUnderAPersonalTokenIsStillTheSessionsOwnWrite(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ACT", "Comments are unchanged", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	commented := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The session's own comment.", "actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
	}, token.Token)
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment with a personal token: status=%d body=%s", commented.Code, commented.Body.String())
	}
	commentID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID

	author := apitest.StoredAuthor(t, database, commentID)
	if author.Kind != "session" || author.ID != apitest.ActingSession {
		t.Fatalf("the comment's author = %s:%s, want the session it named", author.Kind, author.ID)
	}
	if author.Owner == nil || *author.Owner != "alice" {
		t.Fatalf("the comment's owner = %v, want the token's owner alice", author.Owner)
	}
	if author.Act != nil {
		t.Fatalf("the comment's author carries act %+v, want none: a comment is the session's own write", author.Act)
	}
}

func TestAMachineLoginDecisionNamesTheActingAgentOnItsAccessLogLine(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		session string
		want    []string
	}{
		{name: "a caller that names its session", session: apitest.ActingSession, want: []string{
			"caller_kind=session", "caller=" + apitest.ActingSession, "credential=token:alice",
		}},
		{name: "a caller that names none", session: "", want: []string{
			"caller_kind=token", "caller=alice",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			broker := apitest.NewFakeBrokerRig(t)
			logged, logger := apitest.ServerLog()
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL, Logger: logger})
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			before := len(apitest.AccessLines(t, logged))

			target := "/api/v1/credential-requests/rec1/approve"
			if test.session != "" {
				target += "?session=" + test.session
			}
			approved := apitest.AgentRequest(t, handler, http.MethodPost, target, map[string]any{"code": "123456"}, token.Token)
			if approved.Code != http.StatusOK {
				t.Fatalf("approve a machine login with a personal token: status=%d body=%s", approved.Code, approved.Body.String())
			}
			if want := `{"approver":"alice","code":"123456"}`; broker.LastBody != want {
				t.Fatalf("the approve sent the secrets broker %s, want %s: the token's owner is the approver", broker.LastBody, want)
			}
			lines := apitest.AccessLines(t, logged)[before:]
			if len(lines) != 1 {
				t.Fatalf("the approve wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			apitest.Carries(t, lines[0], test.want...)
		})
	}
}

// TestACommandRunATokenStartsForItsSessionIsLoggedAsTheSessionAndKeepsItsPersonAsTheOrigin: a
// personal token that names its session in ?session= when it starts a command run is logged, and
// charged, as that session with the token as the line's credential, while the run's origin, which
// its answerer's search records carry, keeps the token and its person (accesslog.Caller).
func TestACommandRunATokenStartsForItsSessionIsLoggedAsTheSessionAndKeepsItsPersonAsTheOrigin(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	before := len(apitest.AccessLines(t, logged))

	started := apitest.AgentRequest(t, handler, http.MethodPost, apitest.CommandBarRuns+"?session="+apitest.ActingSession, map[string]any{"words": "What changed?"}, token.Token)
	if started.Code != http.StatusCreated {
		t.Fatalf("start a run with a personal token naming its session: status=%d body=%s", started.Code, started.Body.String())
	}
	run := apitest.DecodeBody[struct{ ID string }](t, started).ID
	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the start wrote %d access-log lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, want := range []string{"caller_kind=session caller=" + apitest.ActingSession + " ", "credential=token:alice"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the start's access line does not carry %q: %s", want, lines[0])
		}
	}
	var kind, id string
	if err := database.Pool.QueryRow(context.Background(), `select caller_kind, caller_id from going_runs where id = $1::uuid`, run).Scan(&kind, &id); err != nil {
		t.Fatalf("read run %s's origin: %v", run, err)
	}
	if kind != "token" || id != "alice" {
		t.Errorf("run %s's origin is %s %q, want token %q: the token's person, which its search records' visibility reads", run, kind, id, "alice")
	}
}

func TestAnsweringAnApprovalAskNeedsTheApproveScope(t *testing.T) {
	t.Parallel()
	for _, credential := range []struct {
		name    string
		approve bool
		holding func(t *testing.T, rig *testserver.BrokerTokenRig) func(askID string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a personal token narrowed to person", false, func(t *testing.T, rig *testserver.BrokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			narrow := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "planner", []string{model.ScopePerson})
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				return apitest.AnswerAsToken(t, rig.Handler, askID, narrow.Token, apitest.ActingSession, body)
			}
		}},
		{"a broker-issued token acting for its person", false, func(t *testing.T, rig *testserver.BrokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			const token = "a-dev-box-token-that-would-answer-an-approval"
			rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["expected_edited_at"] = nil
				return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, body))
			}
		}},
		{"a broker-issued token acting for its person, on /api/v2", false, func(t *testing.T, rig *testserver.BrokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			const token = "a-dev-box-token-that-would-answer-an-approval-on-v2"
			rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["state"], body["expected_edited_at"] = "answered", nil
				return rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body))
			}
		}},
		{"a confirmed box sign-in, on /api/v1", true, func(t *testing.T, rig *testserver.BrokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			const token = "confirmed-box-answer-v1"
			rig.Broker.Says(token, apitest.SignInApproveAnswer(caller.Jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["expected_edited_at"] = nil
				return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, body))
			}
		}},
		{"a confirmed box sign-in, on /api/v2", true, func(t *testing.T, rig *testserver.BrokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			const token = "confirmed-box-answer-v2"
			rig.Broker.Says(token, apitest.SignInApproveAnswer(caller.Jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["state"], body["expected_edited_at"] = "answered", nil
				return rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body))
			}
		}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			rig := testserver.NewBrokerTokenRig(t)
			answer := credential.holding(t, rig)
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "ACT", "Approving needs approve", "A spec")

			requested := apitest.SessionRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
			if requested.Code != http.StatusCreated {
				t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
			}
			approvalAsk := apitest.DecodeBody[struct {
				Ask struct {
					ID string `json:"id"`
				} `json:"ask"`
			}](t, requested).Ask.ID

			refused := answer(approvalAsk, map[string]any{"selected": []string{docs.ApprovalOptionApprove}})
			if credential.approve {
				if refused.Code != http.StatusOK {
					t.Fatalf("answer an approval ask with the confirmed box sign-in: status=%d body=%s, want 200", refused.Code, refused.Body.String())
				}
				if got := apitest.StoredAskAnswer(t, rig.Database, approvalAsk); !slices.Equal(got.Selected, []string{docs.ApprovalOptionApprove}) {
					t.Fatalf("stored approval ask answer = %+v, want the approve option", got)
				}
				return
			}
			if refused.Code != http.StatusForbidden {
				t.Fatalf("answer an approval ask without approve: status=%d body=%s, want 403", refused.Code, refused.Body.String())
			}
			body := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
			if body.Code != apicode.OAuthScopeRequired.V1Name() || !strings.Contains(body.Error, model.ScopeApprove) {
				t.Fatalf("the refusal = %+v, want %s naming the approve scope", body, apicode.OAuthScopeRequired.V1Name())
			}
			if got, want := refused.Header().Get("WWW-Authenticate"), core.InsufficientScopeChallengeForTest(model.ScopeApprove); got != want {
				t.Fatalf("the refusal's challenge = %q, want %q", got, want)
			}
			var state string
			if err := rig.Database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, approvalAsk).Scan(&state); err != nil {
				t.Fatalf("read the approval ask's state: %v", err)
			}
			if state != "open" {
				t.Fatalf("the approval ask is %q after the refusal, want it still open", state)
			}

			question := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
			if answered := answer(question, map[string]any{"selected": []string{"Yes"}}); answered.Code != http.StatusOK {
				t.Fatalf("answer an ordinary question with the same credential: status=%d body=%s", answered.Code, answered.Body.String())
			}
		})
	}
}

func TestTheV2NoOpAnswerOfAnApprovalAskNeedsTheApproveScope(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, database := rig.Handler, rig.Database
	issue := apitest.CreateInteractionIssue(t, handler, "ACT", "Approving again needs approve", "A spec")
	approver := apitest.MintPersonalToken(t, handler, apitest.BrokerTestPerson, apitest.ActingTokenName, []string{model.ScopePerson, model.ScopeApprove})
	narrow := apitest.MintPersonalToken(t, handler, apitest.BrokerTestPerson, "planner", []string{model.ScopePerson})
	caller := testserver.NewBrokerCaller(t)
	const brokerToken = "a-dev-box-token-that-would-approve-again"
	rig.Broker.Says(brokerToken, apitest.PersonScopedTokenAnswer(caller.Jkt))
	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approvalAsk := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID

	state := "/api/v2/asks/" + approvalAsk + "/state"
	target := state + "?session=" + apitest.ActingSession
	answer := map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}
	if approved := apitest.AgentRequest(t, handler, http.MethodPut, target, answer, approver.Token); approved.Code != http.StatusOK {
		t.Fatalf("approve with a token holding approve: status=%d body=%s", approved.Code, approved.Body.String())
	}
	stored := apitest.StoredAskAnswer(t, database, approvalAsk)
	answered := func() int {
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from events where issue_key = $1 and type = 'ask.answered'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count ask.answered events: %v", err)
		}
		return count
	}
	events := answered()

	testserver.AssertScopeRefused(t, "the same approval sent again by alice's token without approve",
		apitest.AgentRequest(t, handler, http.MethodPut, target, answer, narrow.Token), model.ScopeApprove)
	testserver.AssertScopeRefused(t, "the same approval sent again by alice's broker token",
		rig.Serve(caller.Presenting(t, http.MethodPut, state, brokerToken, answer)), model.ScopeApprove)
	again := apitest.AgentRequest(t, handler, http.MethodPut, target, answer, approver.Token)
	if again.Code != http.StatusOK {
		t.Fatalf("the same approval sent again by the token that gave it: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if after := answered(); after != events {
		t.Fatalf("the approval sent again appended %d ask.answered events, want none", after-events)
	}
	if now := apitest.StoredAskAnswer(t, database, approvalAsk); !now.At.Equal(stored.At) {
		t.Fatalf("the approval sent again rewrote the answer at %v, want it kept at %v", now.At, stored.At)
	}
}

func TestAnAgentsOwnRewordAndFollowAreStillTheSessionsOwnAct(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OWN", "An agent's own acts", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, apitest.ActingSession, "Which option?")

	reworded := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		map[string]any{
			"question": "Which option, as the agent rewords its own?",
			"actor":    map[string]any{"kind": "session", "id": apitest.ActingSession},
		}, token.Token)
	if reworded.Code != http.StatusOK {
		t.Fatalf("the agent rewords its own ask: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	if actor := apitest.NewestEventActor(t, handler, issue.Key, "ask.edited"); actor.Kind != "session" || actor.ID != apitest.ActingSession || actor.Act != nil {
		t.Fatalf("ask.edited actor = %#v, want the session %s acting for its owner with no act", actor, apitest.ActingSession)
	}

	otherAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-somebody-else", "Which other option?")
	followed := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+otherAsk+"/followers/"+apitest.ActingSession,
		map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.ActingSession}}, token.Token)
	if followed.Code != http.StatusNoContent {
		t.Fatalf("the agent follows an ask for itself: status=%d body=%s", followed.Code, followed.Body.String())
	}
	if actor := apitest.NewestEventActor(t, handler, issue.Key, "ask.follower_added"); actor.Kind != "session" || actor.ID != apitest.ActingSession || actor.Act != nil {
		t.Fatalf("ask.follower_added actor = %#v, want the session %s acting for its owner with no act", actor, apitest.ActingSession)
	}
}

func TestAnAgentsActOnAnotherSessionIsRecordedAsThePerson(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OTH", "An act for the person", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-somebody-else", "Which option?")

	reworded := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		map[string]any{
			"question": "Which option, as her agent words it for her?",
			"actor":    map[string]any{"kind": "session", "id": apitest.ActingSession},
		}, token.Token)
	if reworded.Code != http.StatusOK {
		t.Fatalf("the agent rewords another session's ask: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	actor := apitest.NewestEventActor(t, handler, issue.Key, "ask.edited")
	if actor.Kind != "user" || actor.ID != "alice" || actor.Act == nil || actor.Act.Session != apitest.ActingSession {
		t.Fatalf("ask.edited actor = %#v, want alice acting through session %s", actor, apitest.ActingSession)
	}

	followed := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/followers/session-watching",
		map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.ActingSession}}, token.Token)
	if followed.Code != http.StatusNoContent {
		t.Fatalf("the agent follows the ask for another session: status=%d body=%s", followed.Code, followed.Body.String())
	}
	added := apitest.NewestEventActor(t, handler, issue.Key, "ask.follower_added")
	if added.Kind != "user" || added.ID != "alice" || added.Act == nil || added.Act.Session != apitest.ActingSession {
		t.Fatalf("ask.follower_added actor = %#v, want alice acting through session %s", added, apitest.ActingSession)
	}
}
