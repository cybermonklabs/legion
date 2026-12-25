package main

import (
	"encoding/json"
	"net/http"
)

type listenerDeps struct {
	refusals *registrationRefusals
	store    map[string]string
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

func subscribeHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
	v1.HandleFunc(subscribeRoute, subscribeHandler(d))
	v1.HandleFunc("/v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusBadRequest, "session_id is required")
	})
	v1.HandleFunc("/v1/sessions/{session}/relay", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "no relay")
	})
	v1.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
}
