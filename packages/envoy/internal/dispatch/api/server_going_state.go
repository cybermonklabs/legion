package api

import (
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type serverGoingState struct {
	goingAPI           goingapi.Catalogue
	goingRunEvents     *GoingRunEventSignal
	agentReads         http.Handler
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

func registerGoingAPI(s *server, v2Routes []apiRoute) {
	catalogue, err := buildGoingAPI(v2Routes)
	if err != nil {
		panic("api.Register: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	s.goingAPI = catalogue
}

func registerGoingAgentReads(s *server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.agentReads = agentReads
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
