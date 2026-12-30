//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	sharedReceiver   = "session-that-bob-and-dave-used"
	copyReceiver     = "session-that-got-another-copy"
	bobsOtherSession = "another-session-of-bob"

	bobAsShared  = "a-token-of-bob-for-the-shared-session"
	daveAsShared = "a-token-of-dave-for-the-shared-session"
	bobAsOther   = "a-token-of-bob-for-his-other-session"

	receiverReply = "The answer of the session that got the message."
	receiverError = "The session could not run the message."
)

type receiverCall struct {
	method, suffix string
	body           map[string]any
}

func (call receiverCall) path(version, message string) string {
	return "/api/" + version + "/messages/" + message + call.suffix
}

func (call receiverCall) bodyOf(session string) map[string]any {
	body := maps.Clone(call.body)
	body["actor"] = model.Actor{Kind: "session", ID: session}
	return body
}

func receiverCalls(version string) map[string]receiverCall {
	accept, replies := receiverCall{http.MethodPost, "/deliveries/1/accept", map[string]any{}}, "/reply"
	if version == "v2" {
		accept, replies = receiverCall{http.MethodPut, "/deliveries/1/state", map[string]any{"state": "accepted"}}, "/replies"
	}
	return map[string]receiverCall{
		"accept": accept,
		"reply":  {http.MethodPost, replies, map[string]any{"attempt": 1, "body": receiverReply}},
		"error":  {http.MethodPost, replies, map[string]any{"attempt": 1, "error": receiverError}},
	}
}

func newReceiverRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	listener := apitest.NewRoleRouteListener(t)
	listener.Claim("shared", sharedReceiver, true)
	listener.Claim("copy", copyReceiver, true)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, "dave", "full", "")
	for _, held := range []struct{ token, person, session string }{
		{bobAsShared, "bob", sharedReceiver}, {daveAsShared, "dave", sharedReceiver}, {bobAsOther, "bob", bobsOtherSession},
	} {
		answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		answer.Person, answer.Session = held.person, held.session
		rig.Broker.Says(held.token, answer)
		apitest.RequireTaken(t, held.person+" uses "+held.session, rig.Send(t, held.token, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	}
	var shared bool
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select person is null and project_key is null from agent_sessions where id = $1`, sharedReceiver).Scan(&shared); err != nil || !shared {
		t.Fatalf("the session has no one person and no project: %t (%v), want true", shared, err)
	}
	return rig
}

func deliverToShared(t *testing.T, rig *testserver.PrivateProjectRig, words string) string {
	t.Helper()
	id := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/agents/"+sharedReceiver+"/messages",
		map[string]any{"body": words, "delivery": "aside"}))
	if state := testserver.AwaitAttemptSettled(t, rig.Database, id, "", 1); state != model.DeliveryStateSent {
		t.Fatalf("the message to %s is %s, want it sent", sharedReceiver, state)
	}
	return id
}

func sendAsReceiver(t *testing.T, rig *testserver.PrivateProjectRig, token, session, key, version, message string, call receiverCall) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.Caller.Presenting(t, call.method, call.path(version, message), token, call.bodyOf(session))
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.Serve(request)
}

func requireAnsweredAsMissing(t *testing.T, what, message string, send func(message string) *httptest.ResponseRecorder) {
	t.Helper()
	requireOneRefusal(t, what, message, http.StatusNotFound, send)
}

func requireOneRefusal(t *testing.T, what, message string, status int, send func(message string) *httptest.ResponseRecorder) {
	t.Helper()
	hidden, missing := send(message), send(apitest.MissingResult)
	if hidden.Code != status || missing.Code != status ||
		hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), apitest.MissingResult, message) {
		t.Errorf("%s = %d %s; of a missing message = %d %s, want one %d", what, hidden.Code, hidden.Body, missing.Code, missing.Body, status)
	}
}

func requireNoneOf(t *testing.T, what, body string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Errorf("%s discloses %q: %s", what, secret, body)
		}
	}
}

func requireReplyCheck(t *testing.T, rig *testserver.PrivateProjectRig, token, session, message, reason, code string) {
	t.Helper()
	response := rig.Send(t, token, http.MethodPost, "/api/v2/me/capability-checks", map[string]any{
		"command": "dispatch_message", "targets": map[string]any{"in_reply_to": message},
		"policy": map[string]any{"body": receiverReply, "actor": model.Actor{Kind: "session", ID: session}},
	})
	apitest.RequireTaken(t, session+" asks whether it may reply", response, http.StatusOK)
	for _, step := range apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response).Steps {
		if strings.HasSuffix(step.Route, "/replies") {
			if step.Verdict != "at-call" || string(step.Reason) != reason || step.Code != code {
				t.Errorf("%s's reply is judged %s %s %s, want at-call %s %s", session, step.Verdict, step.Reason, step.Code, reason, code)
			}
			return
		}
	}
	t.Errorf("the check of %s's reply judges no reply: %s", session, response.Body)
}

// TestASessionAnswersAMessageThatItsPersonMayNotRead holds the three writes to the credential that proves the
// receiving session, and every read to the rule of the session's person.
func TestASessionAnswersAMessageThatItsPersonMayNotRead(t *testing.T) {
	t.Parallel()
	rig := newReceiverRig(t)
	named := apitest.MintPersonalToken(t, rig.Handler, "bob", "names-the-session-in-its-body", nil, apitest.BrokerTestProject).Token
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			words := "The question that alice asked over " + version + "."
			asked, failing := deliverToShared(t, rig, words), deliverToShared(t, rig, words)
			calls, keys := receiverCalls(version), map[string]string{}
			for name := range calls {
				keys[name] = uuid.NewString()
			}
			send := func(name, message string) *httptest.ResponseRecorder {
				t.Helper()
				return sendAsReceiver(t, rig, bobAsShared, sharedReceiver, keys[name], version, message, calls[name])
			}
			requireOthersRefused := func(when string) {
				t.Helper()
				for name, call := range calls {
					requireOneRefusal(t, when+", "+name+" from bob's browser", asked, http.StatusForbidden, func(message string) *httptest.ResponseRecorder {
						return apitest.DispatchRequest(t, rig.Handler, call.method, call.path(version, message), call.bodyOf(sharedReceiver), "bob")
					})
					requireAnsweredAsMissing(t, when+", "+name+" from bob's other session under the same key", asked, func(message string) *httptest.ResponseRecorder {
						return sendAsReceiver(t, rig, bobAsOther, bobsOtherSession, keys[name], version, message, call)
					})
					requireAnsweredAsMissing(t, when+", "+name+" where only the body names the session", asked, func(message string) *httptest.ResponseRecorder {
						return apitest.AgentRequest(t, rig.Handler, call.method, call.path(version, message), call.bodyOf(sharedReceiver), named)
					})
				}
				requireAnsweredAsMissing(t, when+", the receiving session's read of the message", asked, func(message string) *httptest.ResponseRecorder {
					return rig.Send(t, bobAsShared, http.MethodGet, "/api/"+version+"/messages/"+message, nil)
				})
			}

			requireOthersRefused("before the answer")

			if version == "v2" {
				requireReplyCheck(t, rig, bobAsShared, sharedReceiver, asked, "RULE_AT_CALL", "MESSAGE_NOT_FOUND")
				requireReplyCheck(t, rig, bobAsOther, bobsOtherSession, asked, "TARGET_NOT_READABLE", "")
			}

			accepted := send("accept", asked)
			apitest.RequireTaken(t, "accept the delivery", accepted, http.StatusOK)
			if attempt := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted); attempt.AcceptedAt == nil || attempt.SessionID != sharedReceiver || attempt.Body != words {
				t.Errorf("the accepted attempt is %+v, want it accepted by %s with the words it was sent", attempt, sharedReceiver)
			}
			repeated := send("accept", asked)
			apitest.RequireTaken(t, "repeat the accept under its key", repeated, http.StatusOK)
			if !apitest.Replayed(repeated) || repeated.Body.String() != accepted.Body.String() {
				t.Errorf("the repeated accept answers %s (replayed: %t), want the first answer %s", repeated.Body, apitest.Replayed(repeated), accepted.Body)
			}

			answered := send("reply", asked)
			reply := testserver.CreatedID(t, answered)
			if !strings.Contains(answered.Body.String(), `"in_reply_to":null`) {
				t.Errorf("the reply's answer names the hidden message: %s", answered.Body)
			}
			repeated = send("reply", asked)
			if id := testserver.CreatedID(t, repeated); id != reply || !apitest.Replayed(repeated) {
				t.Errorf("the repeat under the reply's key answers %s (replayed: %t), want reply %s", id, apitest.Replayed(repeated), reply)
			}
			unkeyed := sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, asked, calls["reply"])
			apitest.RequireTaken(t, "send the stored reply again without a key", unkeyed, http.StatusOK)
			for _, want := range []string{`"id":"` + reply + `"`, `"duplicate":true`, `"in_reply_to":null`} {
				if !strings.Contains(unkeyed.Body.String(), want) {
					t.Errorf("the stored reply lacks %s: %s", want, unkeyed.Body)
				}
			}
			for what, response := range map[string]*httptest.ResponseRecorder{"the reply": answered, "its repeat": repeated, "the stored reply": unkeyed} {
				requireNoneOf(t, what, response.Body.String(), words, asked)
			}

			reported := send("error", failing)
			apitest.RequireTaken(t, "report an error on the delivery", reported, http.StatusOK)
			if attempt := apitest.DecodeBody[model.MessageDelivery](t, reported); attempt.State != model.DeliveryStateFailed || core.Deref(attempt.Error) != receiverError {
				t.Errorf("the reported attempt is %+v, want it failed with the session's error", attempt)
			}

			requireOthersRefused("after the answer")

			for message, want := range map[string]string{asked: receiverReply, failing: receiverError} {
				read := rig.AsPerson(t, http.MethodGet, "/api/"+version+"/messages/"+message, nil)
				apitest.RequireTaken(t, "the sender reads their message", read, http.StatusOK)
				if !strings.Contains(read.Body.String(), want) {
					t.Errorf("the sender's message lacks %q: %s", want, read.Body)
				}
			}

			events := "/api/v1/events/log"
			if version == "v2" {
				events = "/api/v2/events"
			}
			for _, path := range []string{"/api/" + version + "/messages/" + reply, events} {
				body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
					response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
					apitest.RequireTaken(t, "bob reads "+path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, `"id":"`+reply+`"`) }, func(body string) string { return body })
				requireNoneOf(t, "bob's "+path, body, words, asked, failing)
			}
			conversation := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/agents/"+sharedReceiver+"/messages", nil, "bob")
			apitest.RequireTaken(t, "bob reads the session's conversation", conversation, http.StatusOK)
			requireNoneOf(t, "bob's conversation with the session", conversation.Body.String(), words, asked)
		})
	}
}

// TestAReplysNodeNamesNoMessageThatItsReaderMayNotRead reads the node of a reply in a direct conversation: it names the
// message that it answers as its parent, to a reader of that message alone. An address names a message by its id, and
// the issue in it is not compared.
func TestAReplysNodeNamesNoMessageThatItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	rig := newReceiverRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue in the address", nil)
	asked := deliverToShared(t, rig, "Which day is it?")
	reply := testserver.CreatedID(t, sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", "v1", asked, receiverCalls("v1")["reply"]))
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/references?to=dispatch://" + issue + "/message/" + reply
		read := func(login string) string {
			t.Helper()
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
			apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
			if !strings.Contains(response.Body.String(), reply) {
				t.Fatalf("%s's %s lacks the reply %s: %s", login, path, reply, response.Body)
			}
			return response.Body.String()
		}
		requireNoneOf(t, "bob's "+path, read("bob"), asked)
		if sender := read(apitest.BrokerTestPerson); !strings.Contains(sender, asked) {
			t.Errorf("the sender's %s does not name the message %s that the reply answers: %s", path, asked, sender)
		}
	}
}

// TestASessionIsNotShownWhatAnotherPersonAnsweredThroughIt sends bob's reply after dave answered the same
// attempt through the same session: a repeat answers the reply that is stored, which is dave's.
func TestASessionIsNotShownWhatAnotherPersonAnsweredThroughIt(t *testing.T) {
	t.Parallel()
	rig := newReceiverRig(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			asked := deliverToShared(t, rig, "Who can answer this over "+version+"?")
			calls := receiverCalls(version)
			davesWords := "Dave answered over " + version + "."
			daves := receiverCall{http.MethodPost, calls["reply"].suffix, map[string]any{"attempt": 1, "body": davesWords}}
			first := testserver.CreatedID(t, sendAsReceiver(t, rig, daveAsShared, sharedReceiver, "", version, asked, daves))

			for _, name := range []string{"reply", "error"} {
				requireAnsweredAsMissing(t, "bob's "+name+" to the answered attempt", asked, func(message string) *httptest.ResponseRecorder {
					return sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, message, calls[name])
				})
			}
			stored := sendAsReceiver(t, rig, daveAsShared, sharedReceiver, "", version, asked, daves)
			apitest.RequireTaken(t, "dave sends his stored reply again", stored, http.StatusOK)
			if !strings.Contains(stored.Body.String(), davesWords) {
				t.Errorf("dave's repeat lacks his own words: %s", stored.Body)
			}

			followUp := receiverCall{http.MethodPost, calls["reply"].suffix + "?follow_up=true", map[string]any{"attempt": 1, "body": receiverReply}}
			added := sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, asked, followUp)
			apitest.RequireTaken(t, "bob's session adds a follow-up", added, http.StatusCreated)
			if !strings.Contains(added.Body.String(), `"in_reply_to":null`) {
				t.Errorf("the follow-up's answer names dave's reply: %s", added.Body)
			}
			requireNoneOf(t, "the follow-up's answer", added.Body.String(), davesWords, first, asked)
		})
	}
}

// TestASessionAnswersItsOwnCopyOfABroadcastAlone holds a session to the message that a broadcast made for it.
func TestASessionAnswersItsOwnCopyOfABroadcastAlone(t *testing.T) {
	t.Parallel()
	rig := newReceiverRig(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			sent := apitest.PostBroadcast(t, rig.Handler, map[string]any{
				"body": "Report your status over " + version + ".", "delivery": "steer", "session_ids": []string{sharedReceiver, copyReceiver},
			}, apitest.BrokerTestPerson)
			apitest.RequireTaken(t, "send the broadcast", sent, http.StatusCreated)
			copies := map[string]string{}
			for _, recipient := range apitest.DecodeBody[apitest.BroadcastResponse](t, sent).Recipients {
				copies[recipient.SessionID] = recipient.Message.ID
			}
			if copies[sharedReceiver] == "" || copies[copyReceiver] == "" {
				t.Fatalf("the broadcast went to %v, want %s and %s: %s", copies, sharedReceiver, copyReceiver, sent.Body)
			}
			if state := testserver.AwaitAttemptSettled(t, rig.Database, copies[sharedReceiver], "", 1); state != model.DeliveryStateSent {
				t.Fatalf("the session's copy is %s, want it sent", state)
			}

			calls := receiverCalls(version)
			for name, call := range calls {
				requireAnsweredAsMissing(t, name+" on the copy of another session", copies[copyReceiver], func(message string) *httptest.ResponseRecorder {
					return sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, message, call)
				})
			}
			accepted := sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, copies[sharedReceiver], calls["accept"])
			if accepted.Code != http.StatusConflict || apitest.ResponseCode(t, accepted) != "ACCEPT_NOT_DIRECT" {
				t.Errorf("accept on the session's own copy = %d %s, want 409 ACCEPT_NOT_DIRECT as for every broadcast", accepted.Code, accepted.Body)
			}
			reply := sendAsReceiver(t, rig, bobAsShared, sharedReceiver, "", version, copies[sharedReceiver], calls["reply"])
			apitest.RequireTaken(t, "reply on the session's own copy", reply, http.StatusCreated)
			requireNoneOf(t, "the reply's answer", reply.Body.String(), copies[sharedReceiver])
		})
	}
}

// TestADelegatedReplyAnswersAMessageThatItsSubjectsPersonMayNotRead holds the check of a delegated write, which
// reads the message too, to the same rule.
func TestADelegatedReplyAnswersAMessageThatItsSubjectsPersonMayNotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated text answers")
	testserver.SeedMember(t, rig.Database, rig.Deps, rig.Person, "restricted", "ACME")
	versions := []string{"v1", "v2"}
	wordsOver := func(version string) string { return "The conversation question over " + version + "." }
	received := map[string]string{}
	for _, version := range versions {
		received[version] = rig.DeliveredMessage(t, func() string {
			return testserver.CreatedID(t, apitest.PostAgentMessage(t, rig.Handler, rig.Subject, map[string]any{"body": wordsOver(version), "delivery": "btw"}, apitest.BrokerTestPerson))
		})
	}
	for _, version := range versions {
		t.Run(version, func(t *testing.T) {
			words, asked := wordsOver(version), received[version]
			requireAnsweredAsMissing(t, "the subject's read of the message", asked, func(message string) *httptest.ResponseRecorder {
				return rig.Send(t, http.MethodGet, "/api/"+version+"/messages/"+message, nil, "")
			})
			call := receiverCalls(version)["reply"]
			reply := rig.Send(t, call.method, call.path(version, asked), call.body, "")
			apitest.RequireDelegationStatus(t, "the subject's delegated reply", reply, http.StatusCreated)
			requireNoneOf(t, "the delegated reply's answer", reply.Body.String(), words, asked)
		})
	}
}
