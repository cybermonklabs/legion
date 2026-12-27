package main

import "net/http"

type registrationRefusal string

const (
	refusedMethod      registrationRefusal = "method"
	refusedInvalidJSON registrationRefusal = "invalid_json"
	refusedPort        registrationRefusal = "port"
)

var registrationRefusalCauses = []registrationRefusal{
	refusedMethod,
	refusedInvalidJSON,
	refusedPort,
}

var faultOnlyRefusals = []registrationRefusal{refusedPort}

type registrationRefusals struct {
	refused map[registrationRefusal]int
}

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string) {
	c.refused[cause]++
	http.Error(w, message, status)
}

func subscribe(c *registrationRefusals, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		c.writeError(w, r, refusedMethod, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.ContentLength == 0 {
		c.writeError(w, r, "invalid_json", http.StatusBadRequest, "invalid json")
		return
	}
	cause := refusedPort
	c.writeError(w, r, cause, http.StatusBadRequest, "port")
}

func main() {}
