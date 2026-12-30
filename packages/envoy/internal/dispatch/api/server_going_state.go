package api

import (
	"net/http"
	"sync"
	"sync/atomic"
)

type serverGoingState struct {
	going              GoingCatalogue
	goingV2            GoingCatalogue
	goingRunEvents     *GoingRunEventSignal
	agentReads         http.Handler
	agentReadRoutes    *http.ServeMux
	goingWrites        *http.ServeMux
	goingReaders       goingRunReaders
	shortCardSlotsOnce sync.Once
	shortCardSlots     chan struct{}
	agentSockets       atomic.Int64
	// goingCallsInUse is how many command-bar calls hold one of an AgentListener's call slots now
	// (callWith): in production, the slots of the server's planner.
	goingCallsInUse atomic.Int64
	agentReading    agentReadQueue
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
	s.agentReads, s.agentReadRoutes = agentReads, agentReads
	return agentReads
}

func registerGoingAgentRead(agentReads *http.ServeMux, route apiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet && goingAgentReadRoute(route.Pattern) {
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

func registerGoingWrite(goingWrites *http.ServeMux, route apiRoute, handler http.HandlerFunc) {
	if goingWriteRoute(route.Method, route.Pattern) {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
