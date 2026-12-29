package api

import (
	"net/http"
	"strings"
	"sync"
)

type serverGoingState struct {
	going              GoingCatalogue
	goingV2            GoingCatalogue
	goingRunEvents     *GoingRunEventSignal
	agentReads         http.Handler
	goingWrites        *http.ServeMux
	goingReaders       goingRunReaders
	shortCardSlotsOnce sync.Once
	shortCardSlots     chan struct{}
}

func registerGoingRunEvents(s *server, deps Deps) {
	s.goingRunEvents = deps.GoingRunEvents
	if s.goingRunEvents == nil {
		s.goingRunEvents = NewGoingRunEventSignal()
	}
}

func registerGoingState(s *server, routes []apiRoute) {
	for _, version := range []apiVersion{apiV1, apiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			// A catalogue entry naming a row this table does not hold at its version or does not
			// class as a write, a placeholder no argument of the tool fills, or a relation named in
			// neither edge family, is refused rather than mounted (going_catalogue.go).
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == apiV2 {
			s.goingV2 = going
		} else {
			s.going = going
		}
	}
}

func registerGoingAgentReads(s *server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.agentReads = agentReads
	return agentReads
}

func registerGoingWrites(s *server) *http.ServeMux {
	goingWrites := http.NewServeMux()
	s.goingWrites = goingWrites
	return goingWrites
}

// servedMux is the mux the server registers its routes on, the operations of its modules among
// them. One registration puts a route that a going run calls on the inner router that takes the
// run's calls too, since the going catalogue offers the run that route either way.
//
// The inner routers hold no other handler: a run's call carries the caller its grant decided, and
// the document socket, for one, would resolve the caller again.
type servedMux struct {
	RouteMux
	agentReads, goingWrites *http.ServeMux
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	mux.RouteMux.Handle(pattern, handler)
	method, path, _ := strings.Cut(pattern, " ")
	if method == http.MethodGet && goingAgentReadRoute(path) {
		mux.agentReads.Handle(pattern, handler)
	}
	if goingWriteRoute(method, path) {
		mux.goingWrites.Handle(pattern, handler)
	}
}

func (mux servedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}
