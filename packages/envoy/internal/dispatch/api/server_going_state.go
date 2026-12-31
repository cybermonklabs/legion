package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apigoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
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

func registerGoingAgentRead(agentReads *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet && apigoing.GoingAgentReadRoute(route.Pattern) {
		agentReads.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}

func registerGoingWrites(s *server) *http.ServeMux {
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.GoingWrites = goingWrites
	return goingWrites
}

func registerGoingWrite(goingWrites *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if apigoing.GoingWriteRoute(route.Method, route.Pattern) {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
