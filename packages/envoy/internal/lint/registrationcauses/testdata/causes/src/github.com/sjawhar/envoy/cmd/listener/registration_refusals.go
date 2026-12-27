package main

import "net/http"

type registrationRefusal string

const (
	refusedMethod      registrationRefusal = "method"
	refusedInvalidJSON registrationRefusal = "invalid_json"
	refusedRepeated    registrationRefusal = "method"
	refusedOther       registrationRefusal = "other"
	refusedLeftOut     registrationRefusal = "left_out" // want `refusedLeftOut is a refusal cause that registrationRefusalCauses does not name`
)

var registrationRefusalCauses = []registrationRefusal{
	refusedMethod,
	refusedInvalidJSON,
	refusedRepeated,               // want `refusedRepeated holds "method", which an earlier element of registrationRefusalCauses holds`
	refusedOther,                  // want `refusedOther holds "other", the label envoy_registrations_refused_total keeps for a cause outside registrationRefusalCauses`
	registrationRefusal("ad_hoc"), // want `an element of registrationRefusalCauses that is no identifier of a registrationRefusal constant`
}

type registrationRefusals struct {
	refused map[registrationRefusal]int
}

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string) {
	c.refused[cause]++
	http.Error(w, message, status)
}

func subscribe(c *registrationRefusals, w http.ResponseWriter, r *http.Request) {
	const refusedLocal registrationRefusal = "local_only"        // want `refusedLocal is a refusal cause that registrationRefusalCauses does not name`
	c.writeError(w, r, refusedLocal, http.StatusTeapot, "local") // want `"local_only", a refusal cause written as refusedLocal, is the value of no constant registrationRefusalCauses names`

	const refusedUntyped = "untyped_local"
	c.writeError(w, r, refusedUntyped, http.StatusTeapot, "untyped") // want `"untyped_local", a refusal cause written as refusedUntyped, is the value of no constant registrationRefusalCauses names`

	c.writeError(w, r, "inline", http.StatusBadRequest, "inline") // want `"inline", a refusal cause written as "inline", is the value of no constant registrationRefusalCauses names`

	c.writeError(w, r, registrationRefusal(r.URL.Query().Get("cause")), http.StatusBadRequest, "made") // want `registrationRefusal\(r.URL.Query\(\).Get\("cause"\)\) makes a registrationRefusal from a value that is no constant`

	suffixed := refusedMethod
	suffixed += "_again" // want `a sum that makes a registrationRefusal from a value that is no constant`
	c.writeError(w, r, suffixed, http.StatusBadRequest, "again")

	c.writeError(w, r, refusedInvalidJSON+registrationRefusal(r.Method), http.StatusBadRequest, "joined") // want `refusedInvalidJSON \+ registrationRefusal\(r.Method\) makes a registrationRefusal from a value that is no constant`
}

func main() {}
