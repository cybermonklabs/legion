package envoytest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// Hold names session as the holder of role. An empty session ends the claim.
func (e *Envoy) Hold(role, session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.roles[role] = session
}

// AnswerRole has answer tell who holds role, in place of what Hold set.
func (e *Envoy) AnswerRole(role string, answer http.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.answers[role] = answer
}

// AnswerPublish has answer take each publish to a role's topic.
func (e *Envoy) AnswerPublish(answer http.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.publish = answer
}

// AnswerRoleSend has answer be the answer of the listener to each send for a role, which is recorded as sent.
func (e *Envoy) AnswerRoleSend(answer http.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.roleSend = answer
}

// AnswerEachRole is AnswerRole for every role that has no answer of its own.
func (e *Envoy) AnswerEachRole(answer http.HandlerFunc) { e.AnswerRole("", answer) }

func (e *Envoy) serveListener(w http.ResponseWriter, r *http.Request) {
	defer e.serving()()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	e.mu.Lock()
	publish := e.publish
	e.mu.Unlock()
	role, aboutRole := strings.CutPrefix(r.URL.Path, "/v1/roles/")
	var send listenerwire.SendRequest
	sends := r.URL.Path == "/v1/messages/send"
	if sends {
		if err := json.Unmarshal(body, &send); err != nil {
			e.t.Errorf("decode a send for a role: %v", err)
		}
	}
	switch {
	case sends && send.Role == "", strings.HasPrefix(r.URL.Path, "/v1/sessions"), strings.HasPrefix(r.URL.Path, "/v1/registry/"), strings.HasPrefix(r.URL.Path, "/v1/interests/"):
		e.t.Errorf("Dispatch asked the listener %s %s, a session route: at DISPATCH_SESSION_DELIVERY=envoy it asks Envoy's public interfaces alone", r.Method, r.URL)
		http.NotFound(w, r)
	case sends:
		e.takeRoleSend(w, r, send)
	case publish != nil && r.URL.Path == "/v1/messages/publish":
		publish(w, r)
	case aboutRole && r.Method == http.MethodGet:
		e.answerRole(w, r, role)
	default:
		http.NotFound(w, r)
	}
}

func (e *Envoy) answerRole(w http.ResponseWriter, r *http.Request, role string) {
	if err := e.begin(r.Context(), Call{Ask: AskRole, Role: role}); err != nil {
		WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: err.Error()})
		return
	}
	e.mu.Lock()
	holder, answer := e.roles[role], e.answers[role]
	if answer == nil {
		answer = e.answers[""]
	}
	e.mu.Unlock()
	if answer != nil {
		answer(w, r)
		return
	}
	session, known := e.session(holder)
	if holder == "" || !known {
		WriteJSON(w, http.StatusNotFound, listenerwire.RoleRefusal{Error: "no holder for role " + role, Reason: roleholder.Unclaimed})
		return
	}
	WriteJSON(w, http.StatusOK, listenerwire.RoleHolder{
		Role: role, Holder: holder, HolderState: listenerwire.SessionState(session.Probe), Title: session.Title, Dir: session.Dir,
		MachineID: session.MachineID, Host: session.Host, Capabilities: session.Capabilities,
	})
}

func (e *Envoy) takeRoleSend(w http.ResponseWriter, r *http.Request, request listenerwire.SendRequest) {
	send := Send{
		Session: request.TargetSession, Role: request.Role, Source: request.Source, Key: request.IdempotencyKey, Text: request.Message,
		ConnectedOnly: request.ConnectedOnly, Direct: request.DirectSend,
	}
	if request.Payload != nil {
		send.Payload = *request.Payload
	}
	if request.Urgency != nil {
		send.Urgency = *request.Urgency
	}
	if len(request.ExpectsReply) > 0 {
		_ = json.Unmarshal(request.ExpectsReply, &send.ExpectsReply)
	}
	err := e.begin(r.Context(), Call{Ask: AskRoleSend, Sessions: []string{send.Session}, Send: &send})
	if refused := (outcomeError{}); errors.As(err, &refused) {
		status := http.StatusForbidden
		if refused.answer.Outcome == listenerwire.DispatchOutcomeUnknown {
			status = http.StatusNotFound
		}
		WriteJSON(w, status, listenerwire.APIError{Error: refused.answer.Error})
		return
	}
	if err != nil {
		WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: err.Error()})
		return
	}
	id := contracts.AgentSendDedupeKey(send.Session, send.Key)
	e.mu.Lock()
	send.Duplicate = e.stored[id]
	e.stored[id] = true
	send.EventID = cmp.Or(send.EventID, "event-of-"+send.Key)
	e.sends = append(e.sends, send)
	landed, answer := e.landed, e.roleSend
	e.mu.Unlock()
	if answer != nil {
		answer(w, r)
		return
	}
	if landed != nil {
		if err := landed(r.Context(), send); err != nil {
			WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: err.Error(), Code: listenerwire.CodeMaybeStored})
			return
		}
	}
	WriteJSON(w, http.StatusOK, listenerwire.SendResponse{
		Envelope: listenerwire.Envelope{EventID: send.EventID}, Recipient: send.Session, State: listenerwire.SendConnected, Duplicate: send.Duplicate,
	})
}

// WriteJSON answers body at status, for a handler of AnswerRole or AnswerPublish.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
