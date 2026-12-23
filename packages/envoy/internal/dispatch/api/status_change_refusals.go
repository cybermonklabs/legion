package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func (w *changedRefusalWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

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

func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	if changed == nil {
		changed = []statusChangeEntry{}
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		body := conflict.body(code)
		WriteJSON(w, status, statusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &errorAnswer{outer: w, header: http.Header{}, status: http.StatusOK}
	s.writeAuthenticationError(refused, r, err)
	var body errorBody
	if decodeErr := json.Unmarshal(refused.body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.header)
	WriteJSON(w, refused.status, statusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
}

func (s *server) refuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point statusChangeRecovery
	if recovery != nil {
		if decodeErr := json.Unmarshal(recovery, &point); decodeErr != nil {
			s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the recovery point of a status change: %w", decodeErr), nil)
			return
		}
	}
	s.writeStatusChangeRefusal(w, r, err, point.Changed)
}
