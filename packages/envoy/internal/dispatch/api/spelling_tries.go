package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
)

func (s *server) spellingTries(w http.ResponseWriter, r *http.Request, prelock func(ctx context.Context), try func(w http.ResponseWriter, r *http.Request)) {
	if s.deps.Docs == nil {
		try(w, r)
		return
	}
	var answer *triedAnswer
	err := s.deps.Docs.SpellingTries(r.Context(), prelock, func(ctx context.Context) {
		answer = &triedAnswer{under: w, header: w.Header().Clone()}
		try(answer, r.WithContext(ctx))
	})
	if err != nil || answer == nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.answer(w)
}

func (s *server) spellingTriesOf(ctx context.Context, try func(ctx context.Context) error) error {
	if s.deps.Docs == nil {
		return try(ctx)
	}
	var err error
	if runErr := s.deps.Docs.SpellingTries(ctx, nil, func(ctx context.Context) { err = try(ctx) }); runErr != nil {
		return runErr
	}
	return err
}

type triedAnswer struct {
	under  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
	json   *triedJSON
}

type triedJSON struct {
	status int
	value  any
}

func (a *triedAnswer) Header() http.Header { return a.header }

func (a *triedAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *triedAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.body.Write(p)
}

func (a *triedAnswer) writeJSON(status int, value any) {
	if a.status != 0 {
		a.header.Set("Content-Type", "application/json")
		if err := json.NewEncoder(&a.body).Encode(value); err != nil {
			slog.Warn("dispatch: write json failed", "error", err)
		}
		return
	}
	a.status, a.json = status, &triedJSON{status: status, value: value}
}

func (a *triedAnswer) Unwrap() http.ResponseWriter { return a.under }

func (a *triedAnswer) answer(w http.ResponseWriter) {
	header := w.Header()
	maps.DeleteFunc(header, func(string, []string) bool { return true })
	maps.Copy(header, a.header)
	if a.json != nil {
		WriteJSON(w, a.json.status, a.json.value)
		return
	}
	if a.status == 0 {
		return
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes())
}
