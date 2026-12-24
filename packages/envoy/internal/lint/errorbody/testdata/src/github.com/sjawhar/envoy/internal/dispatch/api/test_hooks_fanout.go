package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func testHookFailure(status int, code, message string) (int, []byte) {
	encode := func() []byte {
		body, _ := json.Marshal(errorBody{Code: code, Error: message}) // want `^errorbody: an ErrorBody literal outside apirefusal`
		return body
	}
	return status, encode()
}

type server struct{}

func (s *server) runTestHookEverywhere(w http.ResponseWriter, status int, body []byte) {
	apirefusal.Relay(w, status, body) // allowed: relays another Dispatch process's test-hook bytes
}
