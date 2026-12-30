package api

import (
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type serverGoingState struct {
	going              GoingCatalogue
	goingV2            GoingCatalogue
	goingAPI           goingapi.Catalogue
	goingRunEvents     *GoingRunEventSignal
	agentReads         http.Handler
	agentReadRoutes    *http.ServeMux
	goingWrites        *http.ServeMux
	goingReaders       goingRunReaders
	shortCardSlotsOnce sync.Once
	shortCardSlots     chan struct{}
	agentSockets       atomic.Int64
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

func registerGoingAPI(s *server, v2Routes []apiRoute) {
	catalogue, err := buildGoingAPI(v2Routes)
	if err != nil {
		panic("api.Register: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	s.goingAPI = catalogue
}

func registerGoingAgentReads(s *server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.agentReads, s.agentReadRoutes = agentReads, agentReads
	return agentReads
}

func registerGoingAgentRead(mounts map[[2]string]bool, agentReads *http.ServeMux, route apiRoute, handler http.HandlerFunc) {
	if route.Method != http.MethodGet {
		return
	}
	if goingAgentReadRoute(route.Pattern) || mounts[[2]string{route.Method, route.Pattern}] {
		agentReads.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}

func registerGoingWrites(s *server) *http.ServeMux {
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.goingWrites = goingWrites
	return goingWrites
}

func registerGoingWrite(mounts map[[2]string]bool, goingWrites *http.ServeMux, route apiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet {
		return
	}
	if goingWriteRoute(route.Method, route.Pattern) || mounts[[2]string{route.Method, route.Pattern}] {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
