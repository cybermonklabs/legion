//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type dispatchListenerReplyRig struct {
	*dispatchSendRig
	broker *ciphertokentest.StubBroker
	caller *ciphertokentest.Caller
	key    string
}

func newDispatchListenerReplyRig(t *testing.T) *dispatchListenerReplyRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	sends := newDispatchSendRig(t, func(input *api.DepsInput) {
		input.BrokerTokens = apitest.StubBrokerTokens(t, broker)(input.Store)
	}, listenerservertest.WithBroker(broker.Server.URL))
	return &dispatchListenerReplyRig{
		dispatchSendRig: sends, broker: broker, caller: ciphertokentest.NewCaller(t),
		key: sends.issueKey(t, "Dispatch replies after listener delivery"),
	}
}

func (rig *dispatchListenerReplyRig) token(id, person string) string {
	name := "delivery-" + id + "-" + person
	answer := apitest.LiveNamedToken(rig.caller.JKT())
	answer.Session, answer.Person, answer.Projects = id, person, []string{"TEST"}
	rig.broker.Says(name, answer)
	return name
}

func (rig *dispatchListenerReplyRig) present(t *testing.T, token string) func(*http.Request) {
	return func(request *http.Request) {
		maps.Copy(request.Header, rig.caller.Signed(t, request.Method, request.URL.String(), token).Header)
	}
}

func (rig *dispatchListenerReplyRig) receiver(t *testing.T, id, person string) (*listenerservertest.Session, string) {
	t.Helper()
	token := rig.token(id, person)
	return rig.server.RegisterAs(t, rig.present(t, token), id, id, "btw", "steer", "aside"), token
}

type listenerAnswer struct {
	status int
	body   []byte
	err    error
}

func (answer listenerAnswer) requireOK(t *testing.T, what string) {
	t.Helper()
	if answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("%s: the listener answered %d %s (%v), want 200", what, answer.status, answer.body, answer.err)
	}
}

func askListener(request *http.Request) listenerAnswer {
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return listenerAnswer{err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return listenerAnswer{status: response.StatusCode, body: body, err: err}
}

func (rig *dispatchListenerReplyRig) listenerRead(t *testing.T, path, bearer string) listenerAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, rig.server.URL+path, nil)
	if err != nil {
		t.Fatalf("build the read of %s: %v", path, err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	return askListener(request)
}

func (rig *dispatchListenerReplyRig) claimRequest(t *testing.T, id, token, role, previous string) *http.Request {
	t.Helper()
	fields := map[string]string{"session_id": id, "role": role}
	if previous != "" {
		fields["previous_session_id"] = previous
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode %s's claim of %s: %v", id, role, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, rig.server.URL+"/v1/roles/set", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build %s's claim of %s: %v", id, role, err)
	}
	rig.present(t, token)(request)
	request.Header.Set("Content-Type", "application/json")
	return request
}

func (rig *dispatchListenerReplyRig) message(t *testing.T, target, text string) (string, string) {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+rig.key+"/messages", map[string]string{
		"target": target, "delivery": "btw", "body": text,
	})
	apitest.RequireTaken(t, "post the issue message", created, http.StatusCreated)
	message := decodeRigBody[rigMessage](t, created)
	try := rig.awaitTry(t, "the original attempt to settle", messageTry, settled, message.ID)
	if try.attempt.Error != nil || try.attempt.SessionID == nil {
		t.Fatalf("original message attempt: %s, want a settled send", try.String())
	}
	var state string
	var receipt int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select state, receipt_event_id from delivery_intents
		where post_kind = 'message' and post_id = $1 and target = $2 and attempt = 1
	`, message.ID, target).Scan(&state, &receipt); err != nil || receipt <= 0 {
		t.Fatalf("the settled delivery of %s has receipt %d state %q: %v", message.ID, receipt, state, err)
	}
	t.Logf("Dispatch message %s attempt 1 recorded %s for %s at receipt event %d", message.ID, state, *try.attempt.SessionID, receipt)
	return message.ID, *try.attempt.SessionID
}

func (rig *dispatchListenerReplyRig) v2Reply(t *testing.T, message, session, token string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"attempt": 1, "body": "Use release 4.",
		"actor": map[string]string{"kind": "session", "id": session}})
	if err != nil {
		t.Fatalf("encode %s's reply: %v", session, err)
	}
	request := httptest.NewRequest(http.MethodPost, apitest.TestServerURL+"/api/v2/messages/"+message+"/replies", bytes.NewReader(body))
	rig.present(t, token)(request)
	request.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(answer, request)
	return answer
}

func (rig *dispatchListenerReplyRig) requireReply(t *testing.T, message, id string, response *httptest.ResponseRecorder) {
	t.Helper()
	apitest.RequireTaken(t, "the actual receiver replies to the original attempt", response, http.StatusCreated)
	reply := decodeRigBody[model.Message](t, response)
	if reply.Author.ID != id || !reply.Author.Proven {
		t.Fatalf("reply author = %+v, want proven %s", reply.Author, id)
	}
	var held *string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select reply_id::text from message_deliveries where message_id = $1 and attempt = 1
	`, message).Scan(&held); err != nil || held == nil || *held != reply.ID {
		t.Fatalf("original attempt reply = %v, %v, want %s", held, err, reply.ID)
	}
}

func TestDispatchReplyFollowsActualListenerDelivery(t *testing.T) {
	t.Parallel()
	t.Run("role changes before send", func(t *testing.T) {
		rig := newDispatchListenerReplyRig(t)
		const role, text = "reply-parity-role", "Current holder receives the kept issue message"
		old, oldToken := rig.receiver(t, "ses_parity_role_old", "alice")
		next, nextToken := rig.receiver(t, "ses_parity_role_next", "alice")
		other, otherToken := rig.receiver(t, "ses_parity_role_other", "bob")
		askListener(rig.claimRequest(t, old.ID, oldToken, role, "")).requireOK(t, "claim the generic role")
		claim := rig.claimRequest(t, next.ID, nextToken, role, "")
		claimed := make(chan listenerAnswer, 1)
		rig.sends.beforeNextSend(func() { claimed <- askListener(claim) })
		message, pinned := rig.message(t, "role:"+role, text)
		testwait.Receive(t, "move the role between lookup and send", claimed).requireOK(t, "the new role claim")
		if pinned != old.ID {
			t.Fatalf("original attempt was pinned to %q, want %q before the role moved", pinned, old.ID)
		}
		frames := next.Heard(t, []string{text})
		receivedOnce(t, next, role, frames, text)
		if !strings.Contains(frames[text][0].Envelope.Payload, message) {
			t.Fatalf("the role frame carries no original Dispatch message %s", message)
		}
		for _, negative := range []*listenerservertest.Session{old, other} {
			if got := negative.Heard(t, nil, text)[text]; len(got) != 0 {
				t.Errorf("%s received %d copies of the moved role message", negative.ID, len(got))
			}
		}
		apitest.RequireTaken(t, "an unrelated session cannot reply", rig.v2Reply(t, message, other.ID, otherToken), http.StatusForbidden)
		rig.requireReply(t, message, next.ID, rig.v2Reply(t, message, next.ID, nextToken))
	})

	t.Run("principal-checked successor", func(t *testing.T) {
		rig := newDispatchListenerReplyRig(t)
		const role, text = "reply-parity-replaced", "The successor receives this unread issue message"
		old, oldToken := rig.receiver(t, "ses_parity_direct_old", "alice")
		askListener(rig.claimRequest(t, old.ID, oldToken, role, "")).requireOK(t, "claim the role before the source stops")
		rig.server.Crash(t, old)
		testwait.Until(t, "the listener to count "+old.ID+" live no more", func() (string, bool) {
			read := rig.listenerRead(t, "/v1/registry/"+old.ID, listenerservertest.SharedToken)
			return fmt.Sprintf("status %d %s (%v)", read.status, read.body, read.err), read.status == http.StatusNotFound
		})
		message, pinned := rig.message(t, "session:"+old.ID, text)
		if pinned != old.ID {
			t.Fatalf("direct attempt was pinned to %q, want the original %q", pinned, old.ID)
		}
		if oldCopies := rig.server.StoredForSession(t, old.ID, text); oldCopies != 1 {
			t.Fatalf("the original subject has %d copies before handover, want 1", oldCopies)
		}
		next, nextToken := rig.receiver(t, "ses_parity_direct_next", "alice")
		other, otherToken := rig.receiver(t, "ses_parity_direct_other", "bob")
		claim := askListener(rig.claimRequest(t, next.ID, nextToken, role, old.ID))
		claim.requireOK(t, "claim the role with its same-principal predecessor")
		var set struct {
			Warnings []string `json:"warnings"`
		}
		if err := json.Unmarshal(claim.body, &set); err != nil {
			t.Fatalf("decode the listener's answer to the claim %s: %v", claim.body, err)
		}
		for _, warning := range set.Warnings {
			if strings.Contains(warning, old.ID) {
				t.Fatalf("listener warned about handing over %s: %s", old.ID, warning)
			}
		}
		successors := rig.listenerRead(t, "/v1/sessions/"+old.ID+"/successors", rig.server.Token(t, listenerservertest.DispatchPrincipal))
		successors.requireOK(t, "read the listener's successors")
		var read listenerwire.SessionSuccessors
		if err := json.Unmarshal(successors.body, &read); err != nil {
			t.Fatalf("decode the successors of %s %s: %v", old.ID, successors.body, err)
		}
		if !slices.Equal(read.Successors, []string{next.ID}) || read.Principal != "named:TEST:alice" {
			t.Fatalf("the listener proves %+v, want exactly %s under its original principal", read, next.ID)
		}
		frames := next.Heard(t, []string{text})
		receivedOnce(t, next, "", frames, text)
		copy := frames[text][0].Envelope
		if !strings.Contains(copy.Payload, message) || copy.Topic != contracts.LegacyAgentSubject(next.ID) {
			t.Fatalf("the copied frame has subject %q and payload %s, want original message %s on %s", copy.Topic, copy.Payload, message, next.ID)
		}
		if got := other.Heard(t, nil, text)[text]; len(got) != 0 {
			t.Errorf("the unrelated session received %d copies of the direct message", len(got))
		}
		if stored := rig.server.StoredForSession(t, old.ID, copy.DedupeKey); stored != 0 {
			t.Errorf("the original subject of %s also holds the successor's copied frame, %d times", old.ID, stored)
		}
		apitest.RequireTaken(t, "an unrelated session cannot reply", rig.v2Reply(t, message, other.ID, otherToken), http.StatusForbidden)
		wrong := rig.token(next.ID, "bob")
		apitest.RequireTaken(t, "the receiving session's token must hold the original principal", rig.v2Reply(t, message, next.ID, wrong), http.StatusForbidden)
		rig.requireReply(t, message, next.ID, rig.v2Reply(t, message, next.ID, nextToken))
	})
}
