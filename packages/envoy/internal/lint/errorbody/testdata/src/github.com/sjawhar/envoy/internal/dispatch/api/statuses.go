package api

import (
	"encoding/json"
	"net/http"

	refusal "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// A status read at run time is a success's where each value the variable can hold is a constant
// 2xx: a local declared with one, assigned nothing else, and whose address is never taken.
func createdOrOK(w http.ResponseWriter, created bool) {
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, status, successBody{}) // allowed: each value of status is a constant 2xx
}

func acceptedOrOK(w http.ResponseWriter, accepted bool) {
	var status, count = http.StatusOK, 0
	switch {
	case accepted:
		status, count = http.StatusAccepted, 1
	}
	w.WriteHeader(status) // allowed: each value of status is a constant 2xx
	_ = json.NewEncoder(w).Encode(count)
}

func notOnlySuccesses(w http.ResponseWriter, missing bool, read int, statusOf func() (int, error)) {
	answer := http.StatusOK
	if missing {
		answer = http.StatusNotFound
	}
	WriteJSON(w, answer, successBody{}) // want `^errorbody: WriteJSON with an error status, or one read at run time that is not always a 2xx: use the shared refusal writer$`

	var zero int
	WriteJSON(w, zero, successBody{}) // want `^errorbody: WriteJSON with an error status`

	copied := http.StatusOK
	copied = read
	WriteJSON(w, copied, successBody{}) // want `^errorbody: WriteJSON with an error status`

	counted := http.StatusOK
	counted++
	WriteJSON(w, counted, successBody{}) // want `^errorbody: WriteJSON with an error status`

	pointed := http.StatusOK
	bump(&pointed)
	WriteJSON(w, pointed, successBody{}) // want `^errorbody: WriteJSON with an error status`

	captured := http.StatusOK
	func() { captured = read }()
	WriteJSON(w, captured, successBody{}) // want `^errorbody: WriteJSON with an error status`

	called, _ := statusOf()
	WriteJSON(w, called, successBody{}) // want `^errorbody: WriteJSON with an error status`

	redirected := http.StatusOK
	if missing {
		redirected = http.StatusFound
	}
	w.WriteHeader(redirected) // want `^errorbody: WriteHeader with an error status, or one read at run time that is not always a 2xx, beside a JSON response: use the shared refusal writer$`
	_ = json.NewEncoder(w).Encode(successBody{})
}

func bump(status *int) { *status = http.StatusTeapot }

var packageStatus = http.StatusOK

func packageLevel(w http.ResponseWriter) {
	WriteJSON(w, packageStatus, successBody{}) // want `^errorbody: WriteJSON with an error status`
}

// A Content-Type a refusal form names is JSON, whichever form, so a raw write after it is judged as
// one after application/json is.
func relayForm(w http.ResponseWriter, form refusal.Form, status int, body []byte) {
	w.Header().Set("Content-Type", form.ContentType())
	w.WriteHeader(status) // want `^errorbody: WriteHeader with an error status`
	_, _ = w.Write(body)
}

func relayDownload(w http.ResponseWriter, contentType string, status int, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status) // allowed: a Content-Type no refusal form names
	_, _ = w.Write(body)
}
