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

// wrapPlain calls the next layer it is passed, which the census reads as no call.
func (s *server) wrapPlain(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
	}
}

func (s *server) wrapUnkeyed(route apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) wrapNoJudge(route apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

// strayLayer is a row no table holds, so routeLayers never runs its wrap, though the summary
// stores wrapStray in a row's wrap.
var strayLayer = routeLayer{applies: everyRoute, wrap: (*server).wrapStray, judge: (*server).judgesNothing}

func (s *server) wrapStray(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Claim") == "held" {
			writeError(w, r, apicode.IssueClaimed, "another session claimed this issue")
			return
		}
		next(w, r)
	}
}

// wrapNamedNext assigns its next-layer parameter a declared function, which the census can name.
func (s *server) wrapNamedNext(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Fallback") == "on" {
			next = answerFallback
		}
		next(w, r)
	}
}

func answerFallback(w http.ResponseWriter, r *http.Request) {}

// relayed holds a next layer by name.
var relayed = map[string]http.HandlerFunc{}

// wrapRelay hands relay the next layer it is passed.
func (s *server) wrapRelay(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.relay(next)
}

// relay assigns the next layer its caller passes it a value read from a map, then calls it.
func (s *server) relay(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Relay"); key != "" {
			next = relayed[key]
		}
		next(w, r)
	}
}

// keptWrap takes wrapTaken as a value besides its row, so the census cannot list its calls.
var keptWrap = (*server).wrapTaken

func (s *server) wrapTaken(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Taken"); key != "" {
			next = relayed[key]
		}
		next(w, r)
	}
}

// wrapDirect is called by mountDirect with a handler of its own besides routeLayers' loop.
func (s *server) wrapDirect(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Direct"); key != "" {
			next = relayed[key]
		}
		next(w, r)
	}
}

func (s *server) mountDirect(serve http.HandlerFunc) http.HandlerFunc {
	return s.wrapDirect(apiRoute{}, serve)
}

// wrapUnjudged refuses what no judge decides: a rule judgeStep reaches nowhere, which the census
// reports once, as a rule from routeLayers.
func (s *server) wrapUnjudged(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Parent") == "contended" {
			writeError(w, r, apicode.ParentContended, "another write holds the parent")
			return
		}
		next(w, r)
	}
}

// firstLayer reads routeLayerTable outside the loops of routeLayers and judgeStep.
func firstLayer() routeLayer { return routeLayerTable[0] }

// wrapOf reads a row's wrap but to call it.
func wrapOf(layer routeLayer) func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc {
	return layer.wrap
}

// wrapShared hands its next layer to shareHandler, which a mount beside routeLayers calls too, with
// a handler of its own that refuses: the layers' walk runs the next layer it hands on, never the
// mount's handler, which no route's walk runs.
func (s *server) wrapShared(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.shareHandler(next)
}

// shareHandler serves the handler it is given, in a literal that captures it.
func (s *server) shareHandler(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}
}

// mountShared mounts socketOnly beside routeLayers.
func (s *server) mountShared(mux *http.ServeMux) {
	mux.HandleFunc("GET /socket", s.shareHandler(s.socketOnly))
}

func (s *server) socketOnly(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Socket") == "closed" {
		writeError(w, r, apicode.IssueClosed, "the socket is closed")
	}
}
