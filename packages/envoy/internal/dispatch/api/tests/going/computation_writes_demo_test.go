//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestDemoAComputationThatWritesIsServedAsARead(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	added := goingRouteNamed(t, served, goingIssueComment)
	added.Pattern, added.Kind, added.Going = "/api/v2/_test/ferry-fares", core.KindComputationForTest, goingapi.Declared{}
	catalogue, err := api.BuildGoingAPIForTest(append(slices.Clone(served), added))
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	fares, offered := catalogue.Named("POST /api/v2/_test/ferry-fares")
	t.Logf("DEMO catalogue: offered %t, Writes() %t, Computes %t, Waits %q", offered, fares.Writes(), fares.Computes, fares.Waits())

	handler, db, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "DEMO", "Ferry fares")
	(*api.ServerAgentReadsForTest(server)).(*http.ServeMux).HandleFunc("POST /api/v2/_test/ferry-fares", func(w http.ResponseWriter, r *http.Request) {
		if _, err := db.Pool.Exec(r.Context(), `update issues set title = 'Written by a read' where key = $1`, issue); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		routing.WriteJSON(w, http.StatusOK, map[string]any{"fares": 3})
	})
	signedIn := httptest.NewRequest(http.MethodGet, "/api/v2/me", nil)
	signedIn.Header.Set("X-Dispatch-User", "alice")
	actor, human, err := api.ServerOptionalActorForTest(server, signedIn)
	if err != nil {
		t.Fatal(err)
	}
	caller := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})
	answer := api.ServerServeAgentReadForTest(server, t.Context(), caller, "POST /api/v2/_test/ferry-fares {}")
	title := apitest.StoredText(t, db, "the title", `select title from issues where key = $1`, issue)
	t.Logf("DEMO run: status %d body %s; the issue's title is now %q", answer.Status, answer.Body, title)
}
