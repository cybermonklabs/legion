package api

import "net/http"

type httpStatus int

type versioned struct{}

func (v *versioned) WriteJSON(version int, status int, body any) {}

type typedStatus struct{}

func (t *typedStatus) WriteHeader(status httpStatus) {}

func refuseAtAnyIntegerParameter(v *versioned, t *typedStatus, body any) {
	v.WriteJSON(2, 403, body) // want "a write of the error status 403 outside apirefusal"
	t.WriteHeader(409)        // want "a write of the error status 409 outside apirefusal"
	v.WriteJSON(2, http.StatusOK, body)
	t.WriteHeader(http.StatusOK)
}
