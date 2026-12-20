package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
)

// spellingTries serves a request whose transaction writes a document (docs.Service.SpellingTries):
// prelock, where given, builds and spells the tree the write stores before the transaction begins,
// holding no lock and no connection, and try runs the request's transaction from its begin to its
// commit and answers it. A try that finds, under its owner lock, a tree other than the one spelled
// rolls back and runs again once that tree is spelled, so each try answers into a buffer of its
// own, and the request answers what its last try answered. The request's body is read before
// spellingTries, since a try cannot read it again. A server built with no documents service writes
// no document, so its try runs once, as it is.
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

// spellingTriesOf runs try, a transaction a caller of the server owns from its begin to its commit
// that writes a document, as spellingTries runs a request's: once more for each tree it found
// changed under its owner lock, answering what its last run answered.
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

// triedAnswer is one try's answer (spellingTries): its header, status and body, held until the
// try is known to be the request's last. A value the try answers through WriteJSON is held as the
// value and written through WriteJSON again on the request's own writer, so a writer that adds to
// the value (writeRecipientWriter, which names the write's recipients once it committed) sees it.
// Unwrap is the request's own writer, which the access log marks a request its client closed on
// (accesslog.ClosedByClient).
type triedAnswer struct {
	under  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
	json   *triedJSON
}

// triedJSON is the status and value a try answered through WriteJSON.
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

// writeJSON holds the value of a try that answers nothing else; one that already answered a
// status takes the value encoded after it, as WriteJSON writes it on any writer.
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

// answer writes the try's answer to w, its header in place of w's.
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
