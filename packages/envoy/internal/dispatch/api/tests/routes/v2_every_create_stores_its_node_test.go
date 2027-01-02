//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var v2CreatesBesidePosts = []string{"PATCH /api/v2/issues/{key}", "PUT /api/v2/comments/{id}/state", "PUT /api/v2/issues/{key}/state"}

func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	everyV2CreateStoresItsNode(t, tableInventory(t, apptest.ReadOnlyTable()))
}

func everyV2CreateStoresItsNode(t *testing.T, inventory routeInventory) {
	createsStoreTheirNodes(t, inventory, inventory.v2Creates, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodPost && route.Version == core.ApiV2ForTest && !route.AtSecondAddress() || slices.Contains(v2CreatesBesidePosts, apptest.RouteName(route))
	})
}

type createCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
}

func (c createCall) sendAs(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	if c.sendPrepared != nil {
		return c.sendPrepared(t, rig, fixture, method, pattern)
	}
	path := fixture.Path(pattern)
	if c.daemon {
		return rig.AsProjectDaemon(t, method, path, fixture.project, c.body)
	}
	if method == http.MethodPost {
		return c.Send(t, rig.Handler, path)
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
}

var v2CreateCalls = map[string]createCall{}
