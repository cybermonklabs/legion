package api

// (writeStatusChangeRefusal, refuseStatusChangeKey). Every layer register puts outside the keyed

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
)

func addChangedToRefusals(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &changedRefusalWriter{ResponseWriter: w}
		handler(answer, r)
		answer.finish()
	}
}

type changedRefusalWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

// WriteHeader holds the answer's first final status and drops every status after it, as net/http
// drops one after the answer's own.
func (w *changedRefusalWriter) WriteHeader(status int) {
	switch {
	case w.status != 0:
		return
	case status < http.StatusOK:
		w.ResponseWriter.WriteHeader(status)
	default:
		w.status = status
	}
}

// Write holds body as the answer's; a first Write without WriteHeader holds a 200, as net/http
// answers it with 200.
func (w *changedRefusalWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

// Unwrap gives http.ResponseController the writer this one holds answers for, so the drain sets
// its read deadline on the connection through this wrapper (readFor, drainingWriter.Unwrap).
func (w *changedRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *changedRefusalWriter) finish() {
	if w.status == 0 {
		return
	}
	header := w.ResponseWriter.Header()
	body := w.body.Bytes()
	if w.status >= http.StatusBadRequest && w.status < 600 {
		if refusal, added := withEmptyChanged(body); added {
			body = refusal
			header.Set("Content-Length", strconv.Itoa(len(body)))
		}
	}
	if contentType := header.Get("Content-Type"); contentType != "" {
		header.Set("Content-Type", contentType)
	}
	w.ResponseWriter.WriteHeader(w.status)
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
}

func withEmptyChanged(body []byte) ([]byte, bool) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return nil, false
	}
	if _, has := members["changed"]; has {
		return nil, false
	}
	member := `,"changed":[]`
	if len(members) == 0 {
		member = `"changed":[]`
	}
	closing := bytes.LastIndexByte(body, '}')
	return slices.Concat(body[:closing], []byte(member), body[closing:]), true
}
