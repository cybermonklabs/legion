package api

import (
	"net/http"
	"strings"

	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiharness "github.com/sjawhar/envoy/internal/dispatch/api/harness"
)

type servedMux struct {
	RouteMux
	agentReads, goingWrites *http.ServeMux
	// harness holds the routes the tools of Dispatch's MCP server call (core.ServerHarnessState).
	harness *http.ServeMux
}

func (mux servedMux) Handle(pattern string, handler http.Handler) {
	mux.RouteMux.Handle(pattern, handler)
	method, path, _ := strings.Cut(pattern, " ")
	if method == http.MethodGet && apigoing.GoingAgentReadRoute(path) {
		mux.agentReads.Handle(pattern, apigoing.AgentRead(path, handler))
	}
	if apigoing.GoingWriteRoute(method, path) {
		mux.goingWrites.Handle(pattern, handler)
	}
	apiharness.RegisterRead(mux.harness, pattern, handler)
}

func (mux servedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}
