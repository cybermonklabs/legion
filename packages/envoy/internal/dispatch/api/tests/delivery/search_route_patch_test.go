//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSearchRouteAssignmentChecksControllerAtPatch(t *testing.T) {
	t.Parallel()
	const session = "search-route-target"
	const target = "session:" + session
	controller := false
	listener := apitest.NewReadAsBeforeListener(t, nil, nil)
	rig := testserver.NewIntentRig(t, "TEST", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) {
				if controller {
					return map[string]struct{}{session: {}}, nil
				}
				return nil, nil
			},
		},
	})
	deps := api.ServerDepsForTest(rig.Served)
	deps.ControllerDeliveryGate = true
	gate := store.NewControllerDeliveryGate(rig.Database.Pool)
	if err := gate.Initialize(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, key string, body any) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		r := apitest.NewDispatchRequest(t, method, path, body, "alice")
		if key != "" {
			r.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		}
		rig.Handler.ServeHTTP(response, r)
		return response
	}
	persistedRoute := func(issue string) string {
		t.Helper()
		var route string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(route, '') from issues where key = $1`, issue).Scan(&route); err != nil {
			t.Fatal(err)
		}
		return route
	}
	create := func(key, title string) string {
		t.Helper()
		response := request(http.MethodPost, "/api/v1/issues", key, map[string]string{
			"project": "TEST", "title": title,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: HTTP %d %s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	late := create("search-route-second", "An issue for the late claim")
	waiting := create("search-route-third", "An issue for the claim during a settings lock wait")
	settings := request(http.MethodGet, "/api/v1/settings/new-issue", "", nil)
	if settings.Code != http.StatusOK || apitest.DecodeBody[core.NewIssueSettings](t, settings).Session != session {
		t.Fatalf("initial settings: HTTP %d %s", settings.Code, settings.Body.String())
	}
	assign := map[string]string{"search_route": session}
	t.Run("no_claim_authority", func(t *testing.T) {
		deps.ControllerDeliveryGate = false
		defer func() { deps.ControllerDeliveryGate = true }()
		response := request(http.MethodPatch, "/api/v1/issues/"+rig.Issue, "unfenced-search-route", assign)
		if response.Code != http.StatusServiceUnavailable || apitest.RefusalCode(response.Body.Bytes()) != "ENVOY_UNAVAILABLE" || persistedRoute(rig.Issue) != "" {
			t.Fatalf("claim authority off: HTTP %d %s, stored %q, want HTTP 503 ENVOY_UNAVAILABLE and no route",
				response.Code, response.Body.String(), persistedRoute(rig.Issue))
		}
	})
	t.Run("ordinary_automatic_assignment", func(t *testing.T) {
		response := request(http.MethodPatch, "/api/v1/issues/"+rig.Issue, "ordinary-search-route", assign)
		if response.Code != http.StatusOK || persistedRoute(rig.Issue) != target {
			t.Fatalf("ordinary Search route: HTTP %d, stored %q, want HTTP 200 and %q", response.Code, persistedRoute(rig.Issue), target)
		}
	})
	t.Run("controller_claim_while_patch_waits_for_settings", func(t *testing.T) {
		ctx := t.Context()
		held, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Rollback(context.Background()) }()
		if _, err := held.Exec(ctx, `lock table new_issue_settings in share row exclusive mode`); err != nil {
			t.Fatal(err)
		}
		patch := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+waiting, assign, "alice")
		patch.Header.Set(contracts.IdempotencyKeyHeader, `"waiting-search-route"`)
		response := httptest.NewRecorder()
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			rig.Handler.ServeHTTP(response, patch)
		}()
		storetest.WaitForLockWaiters(t, held, 1)
		change := listenerwire.ControllerClaimChange{
			ID: "held-patch-claim", Role: "legion-test-controller", Key: "legion-test-controller",
			NewHolder: session, Value: []byte(`{"holder_session_id":"search-route-target"}`),
		}
		if _, err := gate.BeginClaimChange(ctx, change); err != nil {
			t.Fatal(err)
		}
		if err := gate.CompleteClaimChange(ctx, change.Role, change.ID, session); err != nil {
			t.Fatal(err)
		}
		if err := held.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		<-finished
		route := persistedRoute(waiting)
		if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != "PRECONDITION_FAILED" || route != "" {
			t.Fatalf("claim during settings wait: HTTP %d %s, stored %q, want HTTP 409 PRECONDITION_FAILED and no route",
				response.Code, response.Body.String(), route)
		}
	})
	controller = true
	t.Run("late_controller_claim", func(t *testing.T) {
		response := request(http.MethodPatch, "/api/v1/issues/"+late, "late-search-route", assign)
		if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != "PRECONDITION_FAILED" || persistedRoute(late) != "" {
			t.Fatalf("late controller: HTTP %d %s, stored %q, want HTTP 409 PRECONDITION_FAILED and no route",
				response.Code, response.Body.String(), persistedRoute(late))
		}
	})
	t.Run("same_route_still_requires_a_claim_check", func(t *testing.T) {
		response := request(http.MethodPatch, "/api/v1/issues/"+rig.Issue, "same-search-route", assign)
		if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != "PRECONDITION_FAILED" {
			t.Fatalf("existing automatic route to a controller: HTTP %d %s, want HTTP 409 PRECONDITION_FAILED",
				response.Code, response.Body.String())
		}
	})
	t.Run("deliberate_patch_to_same_controller", func(t *testing.T) {
		response := request(http.MethodPatch, "/api/v1/issues/"+late, "deliberate-route", map[string]string{"route": target})
		if response.Code != http.StatusOK || persistedRoute(late) != target {
			t.Fatalf("deliberate route: HTTP %d, stored %q, want HTTP 200 and %q", response.Code, persistedRoute(late), target)
		}
	})
}
