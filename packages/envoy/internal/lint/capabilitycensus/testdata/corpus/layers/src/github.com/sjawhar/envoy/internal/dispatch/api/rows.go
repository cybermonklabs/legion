package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleLayered(w http.ResponseWriter, r *http.Request) {
	if err := refuseLayeredWrite(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeLayered(input string) (*ruleAtCall, error) {
	if err := refuseLayeredWrite(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func refuseLayeredWrite(state string) error {
	if state == "settled" {
		return errorf(apicode.PreconditionFailed, "the write is settled")
	}
	return nil
}

// corpus: layers/admitted
func (s *server) wrapAdmitted(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := refuseAdmittedLayer(r.Header.Get("Project")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) judgeAdmittedLayer(input string) error { return refuseAdmittedLayer(input) }

func refuseAdmittedLayer(project string) error {
	if project == "foreign" {
		return errorf(apicode.ProjectScope, "the request names another project")
	}
	return nil
}

// wrapRefusal makes a refusal of its own beside the one its row's judge decides.
//
// corpus: layers/wrapper-refusal
func (s *server) wrapRefusal(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := refuseWrapperDecided(r.Header.Get("Session")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if r.Header.Get("Parent") == "contended" {
			writeError(w, r, apicode.ParentContended, "another write holds the parent")
			return
		}
		next(w, r)
	}
}

func (s *server) judgeWrapperRefusal(input string) error { return refuseWrapperDecided(input) }

func refuseWrapperDecided(session string) error {
	if session == "foreign" {
		return errorf(apicode.ActorSessionMismatch, "the request names another session")
	}
	return nil
}

// wrapMissed refuses, and its row's judge (judgesNothing) does not decide that refusal.
//
// corpus: layers/judge-misses-wrap
func (s *server) wrapMissed(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Claim") == "held" {
			writeError(w, r, apicode.IssueClaimed, "another session claimed this issue")
			return
		}
		next(w, r)
	}
}

// wrapSwappedA's row names wrapSwappedB's judge, and wrapSwappedB's row names this one's.
//
// corpus: layers/judges-swapped
func (s *server) wrapSwappedA(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := refuseSwappedA(r.Header.Get("Issue")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

// wrapSwappedB's row names wrapSwappedA's judge, and wrapSwappedA's row names this one's.
//
// corpus: layers/judges-swapped-pair
func (s *server) wrapSwappedB(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := refuseSwappedB(r.Header.Get("Document")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) judgeSwappedA(input string) error { return refuseSwappedA(input) }

func (s *server) judgeSwappedB(input string) error { return refuseSwappedB(input) }

func refuseSwappedA(issue string) error {
	if issue == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

func refuseSwappedB(document string) error {
	if document == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

func (s *server) wrapAppliesLiteral(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := refuseAppliesLiteral(r.Header.Get("Schema")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) judgeAppliesLiteral(input string) error { return refuseAppliesLiteral(input) }

func refuseAppliesLiteral(schema string) error {
	if schema == "stale" {
		return errorf(apicode.DocSchema, "the document's schema is stale")
	}
	return nil
}

// nextLayers holds a next layer by name.
var nextLayers = map[string]http.HandlerFunc{}

// wrapNextReassigned assigns its next-layer parameter from a map, then calls it.
//
// corpus: layers/next-reassigned
func (s *server) wrapNextReassigned(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Next-Layer"); key != "" {
			next = nextLayers[key]
		}
		next(w, r)
	}
}

// layerFallbacks holds a fallback answer by name.
var layerFallbacks = map[string]http.HandlerFunc{}

// adaptFallback is withFallback's row: it hands withFallback the fallback answer a map holds.
func (s *server) adaptFallback(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.withFallback(next, layerFallbacks["moved"])
}

// withFallback calls its second HandlerFunc parameter, a func value read from a map, on a condition.
//
// corpus: unread/next-other-param
func (s *server) withFallback(next, fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Fallback") == "on" {
			fallback(w, r)
			return
		}
		next(w, r)
	}
}
