package apirefusal

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// AgentRefusal is the server's agent-socket refusal, with no HTTP status or problem members.
type AgentRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason,omitempty"`
}

func (e *AgentRefusal) Error() string {
	return e.Code + ": " + e.Message
}

// HasCode reports whether e is a refusal of code, as AgentError names it. A nil refusal is of no code.
func (e *AgentRefusal) HasCode(code apicode.Code) bool {
	return e != nil && e.Code != "" && e.Code == agentName(code)
}

// RefusalLogFields names the refusal's code for a log line that holds no refusal's words.
func (e *AgentRefusal) RefusalLogFields() []any { return []any{"refusal_code", e.Code} }

type agentEnvelope struct {
	Error *AgentRefusal   `json:"error,omitempty"`
	Body  json.RawMessage `json:"body,omitempty"`
}

// AgentError is the refusal an agent socket answers for code: the name of a frame code, or the
// /api/v2 name of any other code, with no HTTP status. A code with neither name is the server's own
// mistake: it is answered INTERNAL with a fixed message and no reason, and the site that wrote it
// is logged, so no text of a refusal that cannot be sent reaches the socket or the log line.
func AgentError(code apicode.Code, message, reason string) *AgentRefusal {
	name := agentName(code)
	if name == "" {
		slog.Error("dispatch: an agent refusal was written with a code the agent socket does not answer",
			"code", code.String(), "site", CallerSite())
		name, message, reason = apicode.InternalError.Name(), internalMessage, ""
	}
	return &AgentRefusal{Code: name, Message: message, Reason: reason}
}

func agentName(code apicode.Code) string {
	if name := code.FrameName(); name != "" {
		return name
	}
	return code.Name()
}

// AgentBody is the body a refused plan row keeps in its landing: AgentError's code and message as
// compact JSON with no trailing newline.
func AgentBody(code apicode.Code, message string) json.RawMessage {
	body, _ := json.Marshal(AgentError(code, message, ""))
	return body
}

// AgentFrame is the payload of one answer on an agent socket, before the transport frames it: the
// envelope of refusal, or else of body encoded as JSON. A body that does not encode is answered
// INTERNAL, and an envelope longer than limit is replaced by TOO_LARGE, which the limit also holds
// the transport to.
func AgentFrame(body any, refusal *AgentRefusal, limit int) ([]byte, error) {
	envelope := agentEnvelope{Error: refusal}
	if refusal == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			envelope.Error = AgentError(apicode.InternalError, "encode the agent answer", "")
		} else {
			envelope.Body = encoded
		}
	}
	frame, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	if len(frame) > limit {
		return json.Marshal(agentEnvelope{Error: AgentError(apicode.AgentTooLarge, fmt.Sprintf("answer exceeds %d bytes", limit), "")})
	}
	return frame, nil
}
