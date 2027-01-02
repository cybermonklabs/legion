package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type servedMux struct {
	RouteMux
	agentReads, goingWrites *http.ServeMux
	ended                   map[string]bool
	unserved                http.Handler
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	if mux.ended[pattern] {
		mux.RouteMux.HandleFunc(pattern, mux.answerEnded(handler))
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

func (mux servedMux) answerEnded(served http.Handler) http.HandlerFunc {
	unserved := mux.unserved
	if unserved == nil {
		unserved = http.HandlerFunc(refuseEnded)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if core.ReachesEndedRoutes(r) {
			served.ServeHTTP(w, r)
			return
		}
		unserved.ServeHTTP(w, r)
	}
}

func refuseEnded(w http.ResponseWriter, r *http.Request) {
	code := apicode.APIV1Ended
	if routing.UnderV2(r.URL.Path) {
		code = apicode.APIRouteEnded
	}
	apirefusal.Write(w, r, routing.FormOfPath(r), code, "Dispatch does not serve "+r.Method+" "+r.URL.Path)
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
