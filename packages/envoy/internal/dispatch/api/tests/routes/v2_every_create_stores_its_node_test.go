//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// v2CreatesBesidePosts names the /api/v2 writes that are no POST and can still create a row, apart
// from their requests, so that the walk misses the route whose request is deleted.
var v2CreatesBesidePosts = []string{"PATCH /api/v2/issues/{key}", "PUT /api/v2/comments/{id}/state", "PUT /api/v2/issues/{key}/state"}

func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	createsStoreTheirNodes(t, v2CreateCalls, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodPost && route.Version == core.ApiV2ForTest && !route.AtSecondAddress() || slices.Contains(v2CreatesBesidePosts, apptest.RouteName(route))
	})
}

type createCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
}

func (c createCall) sendAs(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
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

var v2CreateCalls = map[string]createCall{
	"POST /api/internal/issues/{key}/search-intake": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			apitest.SeedExec(t, rig.Database, "configure the search intake session", `
				insert into new_issue_settings (label, session, updated_by) values ('', 's1', '{}')
				on conflict (singleton) do update set session = excluded.session`)
			apitest.SeedExec(t, rig.Database, "hold the outbox as a relay that reads search intakes", `
				insert into duty_holds (name, holder, token, expires_at) values ('dispatch-outbox', gen_random_uuid(), $1, now() + interval '1 day')
				on conflict (name) do update set token = excluded.token, expires_at = excluded.expires_at`,
				model.SearchIntakeRelayTokenPrefix+"every-create")
			return apitest.DispatchRequest(t, rig.Handler, method, fixture.Path(pattern),
				map[string]any{"body": "A search whose message names its project.", "session": "s1"}, "alice")
		},
	},
}
