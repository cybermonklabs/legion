package apirefusal

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// AgentError is the refusal an agent socket answers for code: the name of a frame code, or the
// /api/v2 name of any other code, with no HTTP status. A code with neither name is the server's own
// mistake: it is answered INTERNAL with a fixed message and no reason, and the site that wrote it
// is logged, so no text of a refusal that cannot be sent reaches the socket or the log line.
func AgentError(code apicode.Code, message, reason string) *agentwire.Error {
	name := code.FrameName()
	if name == "" {
		name = code.Name()
	}
	if name == "" {
		slog.Error("dispatch: an agent refusal was written with a code the agent socket does not answer",
			"code", code.String(), "site", CallerSite())
		name, message, reason = apicode.InternalError.Name(), internalMessage, ""
	}
	return &agentwire.Error{Code: name, Message: message, Reason: reason}
}

// AgentBody is the body a refused plan row keeps in its landing: AgentError's code and message as
// compact JSON with no trailing newline.
func AgentBody(code apicode.Code, message string) json.RawMessage {
	body, _ := json.Marshal(AgentError(code, message, ""))
	return body
}

// AgentFrame is the payload of one answer on an agent socket, before the transport frames it: the
// answer of refusal, or else of body encoded as JSON. A body that does not encode is answered
// INTERNAL, and an answer longer than limit is replaced by TOO_LARGE, which the limit also holds
// the transport to.
func AgentFrame(body any, refusal *agentwire.Error, limit int) ([]byte, error) {
	answer := agentwire.Answer{Error: refusal}
	if refusal == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			answer.Error = AgentError(apicode.InternalError, "encode the agent answer", "")
		} else {
			answer.Body = encoded
		}
	}
	frame, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	if len(frame) > limit {
		return json.Marshal(agentwire.Answer{Error: AgentError(apicode.AgentTooLarge, fmt.Sprintf("answer exceeds %d bytes", limit), "")})
	}
	return frame, nil
}
