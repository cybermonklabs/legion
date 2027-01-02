package api

import (
	"net/http"
	"strings"

	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

// servedMux mounts each route of the server on RouteMux and, where the command bar's catalogue mounts
// the route (mounts, core.Server.GoingMounts), on the bar's reads or writes as well.
type servedMux struct {
	RouteMux
	mounts                  map[[2]string]bool
	agentReads, goingWrites *http.ServeMux
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	mux.RouteMux.Handle(pattern, handler)
	method, path, _ := strings.Cut(pattern, " ")
	switch {
	case !mux.mounts[[2]string{method, path}]:
	case method == http.MethodGet:
		mux.agentReads.Handle(pattern, apigoing.AgentRead(path, handler))
	default:
		mux.goingWrites.Handle(pattern, handler)
	}
}

func (mux servedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}
