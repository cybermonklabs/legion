package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

type servedMux struct {
	RouteMux
	agentReads, goingWrites *http.ServeMux
	ended                   map[string]bool
	unserved                http.Handler
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	if mux.ended[pattern] {
		mux.serveTests(pattern, handler)
	} else {
		mux.RouteMux.Handle(pattern, handler)
	}
	method, path, _ := strings.Cut(pattern, " ")
	if method == http.MethodGet && apigoing.GoingAgentReadRoute(path) {
		mux.agentReads.Handle(pattern, apigoing.AgentRead(path, handler))
	}
	if apigoing.GoingWriteRoute(method, path) {
		mux.goingWrites.Handle(pattern, handler)
	}
}

func endedRoutes(routes []core.ApiRoute) map[string]bool {
	ended := map[string]bool{}
	for index := range routes {
		if route := &routes[index]; route.HasEnded() {
			ended[route.Method+" "+route.Pattern] = true
		}
	}
	return ended
}

func (mux servedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}
