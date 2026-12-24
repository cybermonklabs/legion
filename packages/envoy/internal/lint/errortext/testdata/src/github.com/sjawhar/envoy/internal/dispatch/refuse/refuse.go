package refuse

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// Refuse passes message on to the shared writer, so a call from another package is checked as a
// call to the shared writer is.
func Refuse(w http.ResponseWriter, r *http.Request, message string) { // want Refuse:"writes a refusal from its parameters"
	apirefusal.Write(w, r, apirefusal.V1, apicode.Refused, message)
}

// Reject passes its parameter on to Refuse, which makes it a wrapper of the same kind.
func Reject(w http.ResponseWriter, r *http.Request, detail string) { // want Reject:"writes a refusal from its parameters"
	Refuse(w, r, "rejected: "+detail)
}

// Fixed gives Refuse a message of its own: it takes none from its caller, so it is no wrapper.
func Fixed(w http.ResponseWriter, r *http.Request) {
	Refuse(w, r, "fixed")
}
