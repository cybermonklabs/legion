// Package scratchmodule is a scratch module of the negative control: the module list names it, it
// serves no route, and its source declares one route that breaks the guards' rules.
package scratchmodule

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// Bindings serves no route.
func Bindings(api.Deps) []api.Route { return nil }

type routeDecl struct {
	Method, Pattern string
	Handler         func(http.ResponseWriter, *http.Request)
}

func declareRoute(routeDecl) int { return 0 }

func readsTheRawQuery(w http.ResponseWriter, r *http.Request) {
	_, _ = w.Write([]byte(r.URL.RawQuery))
}
