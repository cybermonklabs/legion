//go:build testhooks

package routes_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func madeUpGadgetRows() []core.RouteRowForTest {
	put, remove, create := testserver.MadeUpRow(), testserver.MadeUpRow(), testserver.MadeUpRow()
	put.Method, put.Pattern, put.Kind, put.Resource = http.MethodPut, "/gadgets/{id}", core.KindItemForTest, "gadgets"
	put.Body = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: apitest.WidgetBody{}}
	remove.Method, remove.Pattern, remove.Kind, remove.Resource = http.MethodDelete, "/gadgets/{id}", core.KindItemForTest, "gadgets"
	create.Method, create.Pattern, create.Resource = http.MethodPost, "/gadgets", "gadgets"
	create.Body = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: apitest.WidgetBody{}}
	rows := []core.RouteRowForTest{put, remove, create}
	for index := range rows {
		rows[index].Scope = core.ScopeDeploymentForTest
	}
	return rows
}

func TestAV2PutAndDeleteAreKeyedAndAV1OneIsNot(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var runs atomic.Int32
	handler := testserver.MountMadeUpRows(served, &runs, madeUpGadgetRows()...)
	body := map[string]any{"title": "A gadget"}

	for _, write := range []struct {
		method string
		body   any
	}{{http.MethodPut, body}, {http.MethodDelete, nil}} {
		before := runs.Load()
		first := apitest.KeyedRequest(t, handler, write.method, "/api/v2/gadgets/g1", write.body, "alice", "gadget-v2-"+write.method)
		again := apitest.KeyedRequest(t, handler, write.method, "/api/v2/gadgets/g1", write.body, "alice", "gadget-v2-"+write.method)
		if first.Code != http.StatusOK || again.Code != http.StatusOK || apitest.Replayed(first) || !apitest.Replayed(again) ||
			again.Body.String() != first.Body.String() {
			t.Errorf("/api/v2 %s twice under one key: %d %s then %d %s (replayed %v), want the second the first's replay",
				write.method, first.Code, first.Body.String(), again.Code, again.Body.String(), apitest.Replayed(again))
		}
		if ran := runs.Load() - before; ran != 1 {
			t.Errorf("/api/v2 %s twice under one key ran %d times, want once", write.method, ran)
		}

		before = runs.Load()
		first = apitest.KeyedRequest(t, handler, write.method, "/api/v1/gadgets/g1", write.body, "alice", "gadget-v1-"+write.method)
		again = apitest.KeyedRequest(t, handler, write.method, "/api/v1/gadgets/g1", write.body, "alice", "gadget-v1-"+write.method)
		if first.Code != http.StatusOK || again.Code != http.StatusOK || apitest.Replayed(again) {
			t.Errorf("/api/v1 %s twice under one key: %d then %d (replayed %v), want both run unkeyed",
				write.method, first.Code, again.Code, apitest.Replayed(again))
		}
		if ran := runs.Load() - before; ran != 2 {
			t.Errorf("/api/v1 %s twice under one key ran %d times, want twice: a /api/v1 %s takes no key", write.method, ran, write.method)
		}
	}

	if v1 := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/gadgets", body, "alice", "gadget-both"); v1.Code != http.StatusOK {
		t.Fatalf("the /api/v1 POST: %d %s", v1.Code, v1.Body.String())
	}
	v2 := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/gadgets", body, "alice", "gadget-both")
	if code, _ := testserver.RefusalOf(t, v2); v2.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("the /api/v1 POST's key sent to its /api/v2 route: %d %s, want 422 KEY_REUSED", v2.Code, v2.Body.String())
	}
}
