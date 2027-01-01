package api

import (
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func registerGoingRunEvents(s *server, deps core.Deps) {
	s.GoingRunEvents = deps.GoingRunEvents
	if s.GoingRunEvents == nil {
		s.GoingRunEvents = apigoing.NewGoingRunEventSignal()
	}
}

func registerGoingState(s *server, routes []core.ApiRoute) {
	going, err := buildGoingCatalogue(routes)
	if err != nil {
		panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
	}
	s.GoingV2 = going
}

func buildGoingCatalogue(routes []core.ApiRoute) (core.GoingCatalogue, error) {
	return apigoing.BuildGoingCatalogueWith(routes, goingtools.WritesV2())
}

type goingAPITable struct {
	registries core.RouteRegistries
	routes     int
}

var goingAPIs sync.Map

func goingAPIOf(registries core.RouteRegistries, v2Routes []core.ApiRoute) (goingapi.Catalogue, error) {
	built, _ := goingAPIs.LoadOrStore(goingAPITable{registries: registries, routes: len(v2Routes)},
		sync.OnceValues(func() (goingapi.Catalogue, error) { return buildGoingAPI(v2Routes) }))
	return built.(func() (goingapi.Catalogue, error))()
}

func registerGoingAPI(s *server, v2Routes []core.ApiRoute) {
	catalogue, err := goingAPIOf(s.Registries(), v2Routes)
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
