package apirefusal

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// Form is the shape a refusal is written in.
type Form int

// ContentType is the Content-Type of a refusal written in form f.
func (f Form) ContentType() string {
	if f == 1 {
		return "application/problem+json"
	}
	return "application/json"
}

func render(code, message string) ErrorBody {
	return ErrorBody{Code: code, Error: message} // allowed: the shared writer's literal
}

func WriteBody(w http.ResponseWriter, r *http.Request, version int, code apicode.Code, status int, build func(string) any) {
	w.WriteHeader(status) // allowed: the shared writer owns status and serialization
	_ = json.NewEncoder(w).Encode(build(code.Name()))
}

func Relay(w http.ResponseWriter, status int, body []byte) {
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

type AgentRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason,omitempty"`
}

func (e *AgentRefusal) Error() string { return e.Code + ": " + e.Message }

func AgentError(code apicode.Code, message, reason string) *AgentRefusal {
	return &AgentRefusal{Code: code.Name(), Message: message, Reason: reason}
}

func AgentBody(code apicode.Code, message string) json.RawMessage {
	body, _ := json.Marshal(AgentError(code, message, ""))
	return body
}

func AgentFrame(body any, refusal *AgentRefusal, limit int) ([]byte, error) {
	return json.Marshal(struct {
		Error *AgentRefusal `json:"error,omitempty"`
	}{Error: refusal})
}

func LiveError(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	return dispatchwire.LiveError{Type: "error", Sub: sub, Code: code.Name(), Message: message}
}
