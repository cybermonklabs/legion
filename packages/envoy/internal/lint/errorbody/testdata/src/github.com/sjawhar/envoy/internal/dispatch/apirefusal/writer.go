package apirefusal

import (
	"encoding/json"
	"net/http"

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
