package main

import "net/http"

type registrationRefusal string

const (
	refusedNotReady     registrationRefusal = "not_ready"
	refusedUnauthorized registrationRefusal = "unauthorized"
	refusedMethod       registrationRefusal = "method"
	refusedInvalidJSON  registrationRefusal = "invalid_json"
	refusedStore        registrationRefusal = "store_unavailable"
)

var registrationRefusalCauses = []registrationRefusal{
	refusedNotReady,
	refusedUnauthorized,
	refusedMethod,
	refusedInvalidJSON,
	refusedStore,
}

const subscribeRoute = "/v1/interests/subscribe"

type registrationRefusals struct {
	refused map[registrationRefusal]int
}

func isRegistration(r *http.Request) bool {
	return r.URL.Path == subscribeRoute
}

func (c *registrationRefusals) count(r *http.Request, cause registrationRefusal) {
	if c == nil || !isRegistration(r) {
		return
	}
	c.refused[cause]++
}

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string) {
	c.count(r, cause)
	writeJSONError(w, status, message)
}
