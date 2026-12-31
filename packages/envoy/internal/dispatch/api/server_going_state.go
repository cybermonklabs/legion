package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func registerGoingRunEvents(s *server, deps core.Deps) {
	s.GoingRunEvents = deps.GoingRunEvents
	if s.GoingRunEvents == nil {
		s.GoingRunEvents = NewGoingRunEventSignal()
	}
}

func registerGoingState(s *server, routes []core.ApiRoute) {
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == core.ApiV2 {
			s.GoingV2 = going
		} else {
			s.Going = going
		}
	}
}

func registerGoingAPI(s *server, v2Routes []core.ApiRoute) {
	catalogue, err := buildGoingAPI(v2Routes)
	if err != nil {
		panic("api.Register: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	s.GoingAPI, s.GoingMounts = catalogue, catalogue.Mounts()
}

func registerGoingAgentReads(s *server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.AgentReads, s.AgentReadRoutes = agentReads, agentReads
	s.GoingReadSources = goingReadSources()
	return agentReads
}

func registerGoingAgentRead(mounts map[[2]string]bool, agentReads *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet && mounts[[2]string{route.Method, route.Pattern}] {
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

func registerGoingWrite(mounts map[[2]string]bool, goingWrites *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet {
		return
	}
	if mounts[[2]string{route.Method, route.Pattern}] {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
