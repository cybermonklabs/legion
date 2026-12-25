package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type sink interface {
	send(w http.ResponseWriter)
}

type listenerDeps struct {
	refusals *registrationRefusals
	store    map[string]string
	last     http.ResponseWriter
	sink     sink
	reply    func(w http.ResponseWriter)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func readBody(w http.ResponseWriter, r *http.Request, into any) int {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(into); err != nil {
		return http.StatusBadRequest
	}
	return 0
}

func asWriter(w http.ResponseWriter) (int, io.Writer) {
	return 0, w
}

func subscribeHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusTeapot, "control") // want `writeJSONError is handed the writer here and can write an answer of the registration route \(POST /v1/interests/subscribe\) around the registration refusal writer: w.WriteHeader \(a method of the writer other than Header\) at api.go:25; json.NewEncoder handed the writer \(code of another package\) at api.go:26; the route reaches this call through subscribeHandler \(api.go:95\)`
		(*registrationRefusals)(nil).writeError(w, r, refusedMethod, http.StatusTeapot, "control")
		controlRefusal := http.Error
		controlRefusal(w, "control", http.StatusTeapot) // want `controlRefusal handed the writer \(a function value the rule cannot resolve to functions of the package\) can write an answer`
		controlWrite := w.WriteHeader                   // want `w.WriteHeader \(a method of the writer other than Header, taken as a method value\) can write an answer`
		controlWrite(http.StatusTeapot)

		http.NotFoundHandler().ServeHTTP(w, r) // want `http.NotFoundHandler\(\).ServeHTTP handed the writer \(http.NotFoundHandler\(\), a handler made by net/http.NotFoundHandler, code of another package`
		_, out := beginMessageRoute(w, r)
		out.WriteHeader(http.StatusTeapot) // want `out.WriteHeader \(a method of the writer other than Header\) can write an answer`
		_, raw := asWriter(w)
		_, _ = raw.Write(nil) // want `raw.Write \(a method of the writer other than Header\) can write an answer`

		_ = []http.ResponseWriter{w} // want `the writer stored into a slice or array \(where the rule cannot follow it\)`
		answers := map[string]http.ResponseWriter{}
		answers["control"] = w     // want `the writer stored into a map \(where the rule cannot follow it\)`
		d.last = w                 // want `the writer stored into a struct field \(where the rule cannot follow it\)`
		fmt.Fprintln(w, "control") // want `fmt.Fprintln handed the writer \(code of another package\)`
		d.sink.send(w)             // want `d.sink.send handed the writer \(an interface method\)`
		d.reply(w)                 // want `d.reply handed the writer \(a function value the rule cannot resolve to functions of the package\)`

		d.refusals.writeError(w, r, "inline", http.StatusBadRequest, "inline") // want `"inline", a refusal cause written as "inline", is the value of no constant registrationRefusalCauses names`

		d.refusals.writeError(w, r, registrationRefusal(r.URL.Query().Get("cause")), http.StatusBadRequest, "made") // want `registrationRefusal\(r.URL.Query\(\).Get\("cause"\)\) makes a registrationRefusal from a value that is no constant`

		if r.Method != http.MethodPost {
			d.refusals.writeError(w, r, refusedMethod, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body struct{ SessionID string }
		if status := readBody(w, r, &body); status != 0 {
			d.refusals.count(r, refusedInvalidJSON)
			writeJSONError(w, status, "invalid json")
			return
		}
		if r.URL.Path == "/v1/interests/unsubscribe" {
			writeJSONError(w, http.StatusGone, "another route's answer")
			return
		}
		if _, stored := d.store[body.SessionID]; !stored {
			d.refusals.writeError(w, r, refusedStore, http.StatusServiceUnavailable, "store unavailable")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"session_id": body.SessionID})
	}
}

func registerV1Routes(v1 *http.ServeMux, d *listenerDeps) {
	v1.Handle(subscribeRoute, http.TimeoutHandler(subscribeHandler(d), time.Second, "slow")) // want `http.TimeoutHandler is handed subscribeHandler\(d\), a handler of the registration route \(POST /v1/interests/subscribe\), and code of another package can write an answer of its own there`

	v1.Handle("api.example.com/v1/interests/subscribe", http.StripPrefix("/api", subscribeHandler(d))) // want `http.StripPrefix is handed subscribeHandler\(d\), a handler of the registration route`

	v1.Handle("POST internal.example.com/v1/", http.MaxBytesHandler(subscribeHandler(d), 1<<20)) // want `http.MaxBytesHandler is handed subscribeHandler\(d\), a handler of the registration route`

	v1.HandleFunc("/v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusBadRequest, "session_id is required")
	})
	v1.HandleFunc("/v1/{kind}/subscribe", func(w http.ResponseWriter, r *http.Request) { // want `the route pattern "/v1/\{kind\}/subscribe" holds a wildcard that can serve the registration route`
		writeJSONError(w, http.StatusNotFound, "no kind")
	})
	v1.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
}
