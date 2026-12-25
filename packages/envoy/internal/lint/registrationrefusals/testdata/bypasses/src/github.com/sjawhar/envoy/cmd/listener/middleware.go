package main

import (
	"net/http"
	"sync/atomic"
)

type startingGate struct {
	mux      atomic.Pointer[http.ServeMux]
	refusals *registrationRefusals
}

func (g *startingGate) open(mux *http.ServeMux) { g.mux.Store(mux) }

func (g *startingGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := g.mux.Load()
	if mux == nil {
		g.refuse(w, r)
		return
	}
	mux.ServeHTTP(w, r)
}

func (g *startingGate) refuse(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/v1/roles/set" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service starting"})
		return
	}
	g.refusals.writeError(w, r, refusedNotReady, http.StatusServiceUnavailable, "service starting")
}

func (g *startingGate) ahead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.mux.Load() == nil {
			g.refuse(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type listenerAPIAuth struct {
	token    string
	refusals *registrationRefusals
}

func apiAuth(auth listenerAPIAuth, next http.Handler) http.Handler {
	admit := func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+auth.token {
			auth.refusals.writeError(w, r, refusedUnauthorized, http.StatusUnauthorized, "unauthorized")
			return
		}
		admit(w, r)
	})
}

const sendRoute = "/v1/messages/send"

type requestRecord struct {
	route string
}

type recordedResponse struct {
	http.ResponseWriter
	record requestRecord
	status int
}

func (w *recordedResponse) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func beginMessageRoute(w http.ResponseWriter, r *http.Request) (*requestRecord, http.ResponseWriter) {
	if captured, ok := w.(*recordedResponse); ok {
		return &captured.record, captured.ResponseWriter
	}
	return &requestRecord{route: r.URL.Path}, w
}

func recordMessageRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sendRoute {
			next.ServeHTTP(w, r)
			return
		}
		answer := &recordedResponse{ResponseWriter: w, record: requestRecord{route: sendRoute}}
		next.ServeHTTP(answer, r)
	})
}

func v1API(auth listenerAPIAuth, gate *startingGate) http.Handler {
	return recordMessageRequests(gate.ahead(apiAuth(auth, gate)))
}
