package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func registerGoingRunEvents(s *server, deps core.Deps) {
	s.GoingRunEvents = deps.GoingRunEvents
	if s.GoingRunEvents == nil {
		s.GoingRunEvents = apigoing.NewGoingRunEventSignal()
	}
}

func registerGoingState(s *server, routes []core.ApiRoute) {
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			// A catalogue entry naming a row this table does not hold at its version or does not
			// class as a write, a placeholder no argument of the tool fills, or a relation named in
			// neither edge family, is refused rather than mounted (going_catalogue.go).
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == core.ApiV2 {
			s.GoingV2 = going
		} else {
			s.Going = going
		}
	}
}

func registerGoingAgentReads(s *server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.AgentReads = agentReads
	return agentReads
}

func registerGoingWrites(s *server) *http.ServeMux {
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.GoingWrites = goingWrites
	return goingWrites
}

type servedMux struct {
	RouteMux
	agentReads, goingWrites *http.ServeMux
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	mux.RouteMux.Handle(pattern, handler)
	method, path, _ := strings.Cut(pattern, " ")
	if method == http.MethodGet && apigoing.GoingAgentReadRoute(path) {
		mux.agentReads.Handle(pattern, handler)
	}
	if apigoing.GoingWriteRoute(method, path) {
		mux.goingWrites.Handle(pattern, handler)
	}
}

func (mux servedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}
