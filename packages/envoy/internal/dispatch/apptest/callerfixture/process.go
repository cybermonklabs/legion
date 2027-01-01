//go:build testhooks

package callerfixture

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (w *CallerWorld) servedRoute(t *testing.T, mount CallerMount) core.ApiRouteForTest {
	t.Helper()
	routes := api.ServerRoutesForTest(w.Served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method == mount.Method && route.Pattern == mount.Pattern
	})
	if at < 0 {
		t.Fatalf("the served server mounts no %s", mount.Name())
	}
	return routes[at]
}
