//go:build testhooks

package routes_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func everyEventStreamIsAsked(t *testing.T, routes []core.ApiRouteForTest) {
	t.Helper()
	declared := map[string]bool{}
	for _, route := range routes {
		if route.Kind == routing.KindStream || slices.Contains(core.ApiRouteShapeForTest(route).OpaqueContentTypes, "text/event-stream") {
			declared[strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")] = true
		}
	}
	asked := slices.Sorted(maps.Values(apitest.EventStreamsAsked))
	if served := slices.Sorted(maps.Keys(declared)); !slices.Equal(served, asked) {
		t.Errorf("the routes declare the event streams %q, and TestAnEventStreamEndsOnceItsCallersSignInDoes has rows for %q", served, asked)
	}
}
