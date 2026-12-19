package api

import "encoding/json"

// testHookFailure writes a hook's refusal with no request, so it builds its own body.
func testHookFailure(status int, code, message string) (int, []byte) {
	encode := func() []byte {
		body, _ := json.Marshal(errorBody{Code: code, Error: message}) // allowed: the test hooks' writer, its function literals included
		return body
	}
	return status, encode()
}
