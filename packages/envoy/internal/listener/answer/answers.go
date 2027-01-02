// Package answer writes what the listener answers over HTTP, reads the bodies it takes, and finds each
// 503 that names none of listenerwire's codes, which are how a client tells the causes of a refusal apart.
package answer

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/listenerwire"
)

// JSON answers with value. A 503 written outside CheckRefusalCodes is judged here by its value.
func JSON(w http.ResponseWriter, status int, value any) {
	if status == http.StatusServiceUnavailable && !refusalCodesChecked(w) {
		requireRefusalCode(value)
	}
	Probe(w, status, value)
}

// Probe answers a probe, whose 503 is no refusal and so needs no code.
func Probe(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// Error refuses with the message, and with the names of the fields that the request had to hold. A 503
// has to name its cause, so it takes Outage.
func Error(w http.ResponseWriter, status int, message string, expected ...string) {
	JSON(w, status, listenerwire.APIError{Error: message, Expected: expected})
}

// Outage refuses with a 503 whose code is one of listenerwire's.
func Outage(w http.ResponseWriter, code, message string) {
	JSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: code, Error: message})
}
