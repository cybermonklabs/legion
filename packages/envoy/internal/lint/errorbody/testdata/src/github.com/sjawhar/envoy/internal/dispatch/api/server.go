package api

import (
	"encoding/json"
	"net/http"

	codes "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	refusal "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type errorBody = refusal.ErrorBody

func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.WriteHeader(status) // allowed: calls to this generic encoder are checked
	_ = json.NewEncoder(w).Encode(body)
}

var fallback = errorBody{Code: "INTERNAL"} // want `^errorbody: an ErrorBody literal outside apirefusal`

func madeUp() (codes.Code, *codes.Condition) {
	code := codes.Code{}            // want `^errorbody: an apicode\.Code literal outside apicode`
	return code, &codes.Condition{} // want `^errorbody: an apicode\.Condition literal outside apicode`
}

var callerCodes = []codes.Code{codes.NoRoute} // allowed: a slice of declared codes

type statusChangeRefusal struct {
	Code string `json:"code"`
	Text string `json:"error,omitempty"`
}

type successBody struct {
	Code string `json:"code"`
	Text string `json:"error_note"`
}

func responseShapes(w http.ResponseWriter, r *http.Request, status int) {
	WriteJSON(w, http.StatusBadRequest, "request")       // want `^errorbody: WriteJSON with an error or non-constant status`
	WriteJSON(w, status, "request")                      // want `^errorbody: WriteJSON with an error or non-constant status`
	WriteJSON(w, http.StatusOK, successBody{})           // allowed: an ordinary success response
	WriteJSON(w, http.StatusOK, statusChangeRefusal{})   // want `^errorbody: a struct with code and error JSON fields`
	_ = json.NewEncoder(w).Encode(statusChangeRefusal{}) // want `^errorbody: a struct with code and error JSON fields`
	body, _ := json.Marshal(&statusChangeRefusal{})
	_, _ = w.Write(body)                                     // want `^errorbody: a struct with code and error JSON fields`
	_ = json.Unmarshal([]byte("{}"), &statusChangeRefusal{}) // allowed: only decoded
	refusal.WriteBody(w, r, 1, codes.NoRoute, 0, func(name string) any {
		return statusChangeRefusal{Code: name, Text: "not found"} // allowed: built by WriteBody
	})
	refusal.WriteBody(w, r, 1, codes.NoRoute, 0, func(name string) any {
		return map[string]string{"code": name, "error": "not found"} // allowed: built by WriteBody
	})
}

func directEncode(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadRequest) // want `^errorbody: WriteHeader with an error or non-constant status`
	enc := json.NewEncoder(w)
	_ = enc.Encode("not a request")
}

func marshalAndWrite(w http.ResponseWriter, status int) {
	body, _ := json.Marshal("refused")
	w.WriteHeader(status) // want `^errorbody: WriteHeader with an error or non-constant status`
	_, _ = w.Write(body)
}

type brokerError struct {
	Status int
	Body   []byte
}

func relayBrokerResponse(w http.ResponseWriter, brokerErr brokerError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(brokerErr.Status) // want `^errorbody: WriteHeader with an error or non-constant status`
	_, _ = w.Write(brokerErr.Body)
	_ = codes.Relayed("BROKER", brokerErr.Status) // allowed: this function alone declares relayed broker codes
}

func relayProblem(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status) // want `^errorbody: WriteHeader with an error or non-constant status`
	_, _ = w.Write(body)
}
