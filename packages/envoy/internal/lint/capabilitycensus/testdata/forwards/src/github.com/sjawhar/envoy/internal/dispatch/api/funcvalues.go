package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// The interface calls and the func values the census follows to their reads: a call of a method
// of an interface whose only value is a type of the module, one a type outside the module can be
// the value of, and a step reached through a call's result, a receiver, a capture, a field, a
// slice a method appends a parameter to, and a field also written from a map's element.

func (s *server) handleTitler(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.NewTitler(rowPool).Title(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeTitler(input string) (*ruleAtCall, error) { return nil, indexer.StrikeOne(nil) }

func (s *server) handleFlusher(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.NewFlusher(rowPool, r.Header.Get("Buffered") != "").Flush())
}

func (s *server) judgeFlusher(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleReturnedStep(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.ReturnedStep(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeReturnedStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleReceiverStep(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.ReceiverStep(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeReceiverStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleCapturedStep(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.UsesCaptured(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeCapturedStep(input string) (*ruleAtCall, error) { return nil, nil }

// capturedHere calls, in a literal of package api, the step it is given.
func capturedHere(ctx context.Context, step func(ctx context.Context) error) error {
	run := func() error { return step(ctx) }
	return run()
}

func (s *server) handleCapturedHere(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, capturedHere(r.Context(), indexer.TitleStep(rowPool, r.Header.Get("Key"))))
}

func (s *server) judgeCapturedHere(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleStoredStep(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.StoredStep(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeStoredStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleQueuedStep(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.QueuedStep(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeQueuedStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleOpenStep(w http.ResponseWriter, r *http.Request) {
	steps := map[string]func(ctx context.Context) error{"title": indexer.TitleStep(rowPool, r.Header.Get("Key"))}
	if err := indexer.OpenedStep(r.Context(), rowPool); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeHandlerError(w, r, indexer.OpenStep(r.Context(), steps, "title"))
}

func (s *server) judgeOpenStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleKindStep(w http.ResponseWriter, r *http.Request) {
	if err := indexer.NewNotes(func() error { return nil }).Run(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := indexer.KeyNotes(rowPool, r.Header.Get("Key")).Run(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := indexer.RunGated(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeHandlerError(w, r, indexer.KindStep(r.Context(), r.Header.Get("Kind")))
}

func (s *server) judgeKindStep(input string) (*ruleAtCall, error) { return nil, nil }

// ringUnwalked is the one call of indexer.RingAll, and no route, layer or judge reaches it.
func ringUnwalked() error { return indexer.RingAll(nil) }

// getChime serves a GET no row of goingToolRoutesV2 binds, which no walk of the census runs.
func (s *server) getChime(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.ChimeAll(nil))
}
