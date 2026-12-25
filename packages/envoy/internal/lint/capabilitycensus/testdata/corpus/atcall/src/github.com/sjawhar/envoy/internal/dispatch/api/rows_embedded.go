package api

import "net/http"

func init() {
	declareCapabilityJudge("POST /api/v2/atcall/transit-embedded", (*server).judgeEmbeddedTransit)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-embedded", Handler: s.handleEmbeddedTransit, Versions: onlyV2}
})

type embeddedTransit struct{ Apply func(name string) error }

type embeddingTransit struct{ embeddedTransit }

// runEmbeddedTransit calls the Apply of the transition it is handed through a struct that embeds a
// copy of it.
// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) runEmbeddedTransit(name string, t embeddedTransit) error {
	held := embeddingTransit{embeddedTransit: fallbackEmbedded()}
	if name == "" {
		return held.Apply(name)
	}
	return t.Apply(name)
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func fallbackEmbedded() embeddedTransit {
	return embeddedTransit{Apply: func(name string) error { return store.Stamp(name) }}
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) embeddedTransitClose(name string) error {
	return s.runEmbeddedTransit(name, embeddedTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) embeddedTransitPlain(name string) error {
	return s.runEmbeddedTransit(name, embeddedTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) handleEmbeddedTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.embeddedTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.embeddedTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) judgeEmbeddedTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeEmbeddedTransitClose(input)
	}
	return s.judgeEmbeddedTransitPlain(input)
}

// corpus: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) judgeEmbeddedTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-executor-reads-through-an-embedding
func (s *server) judgeEmbeddedTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}
