//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
)

func TestAKeyedSourceWriteThatMetGitHubsLimitRunsOnceUnderItsKeyLater(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	fake.Limited = true
	options := testserver.ArchitectureAppOptions(t, fake)
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE")
	put := func(what string, handler http.Handler) *httptest.ResponseRecorder {
		t.Helper()
		const key = "limited-source"
		answer := apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/projects/CORE/architecture-sources/legion/arch", map[string]string{"branch": "main"}, "alice", key)
		t.Logf("%s: status=%d replayed=%t body=%s", what, answer.Code, apitest.Replayed(answer), answer.Body.String())
		if echoed := answer.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
			t.Fatalf("%s answers the Idempotency-Key %q, want %q: the route takes no key", what, echoed, key)
		}
		return answer
	}
	requireStored := func(when string, want int64) {
		t.Helper()
		sources := apitest.CountRows(t, database, `select count(*) from architecture_sources`)
		events := apitest.CountRows(t, database, `select count(*) from events where type = 'settings.architecture_source.updated'`)
		if sources != want || events != want {
			t.Fatalf("%s the database holds %d sources and %d of their events, want %d of each", when, sources, events, want)
		}
	}

	limited := put("the request that met the limit", handler)
	limit, found, err := ratelimit.New(database.Pool).Get(t.Context(), githubapp.InstallationScope(77))
	if err != nil || !found || !limit.RESTOnly || limit.Cause != githubrate.CausePrimaryLimit {
		t.Fatalf("the installation's limit = %+v, found %t, %v; want a primary limit of REST alone", limit, found, err)
	}
	if limited.Code != http.StatusInternalServerError {
		t.Errorf("the request that met the limit: status=%d, want 500", limited.Code)
	}
	requireStored("after the limited request", 0)

	fake.Limited = false
	apitest.SeedExec(t, database, "the end of the hold", `delete from github_rate_limits`)
	options.Store = database
	// The client of the first server remembers the hold.
	later, _, _ := testserver.NewTestServer(t, options)
	saved := put("the repeat after the limit", later)
	if saved.Code != http.StatusOK || apitest.Replayed(saved) {
		t.Fatalf("the repeat after the limit: status=%d replayed=%t body=%s, want the write made now", saved.Code, apitest.Replayed(saved), saved.Body.String())
	}
	requireStored("after the repeat", 1)
	again := put("a further repeat", later)
	if again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != saved.Body.String() {
		t.Fatalf("a further repeat: status=%d replayed=%t body=%s, want the answer %s again", again.Code, apitest.Replayed(again), again.Body.String(), saved.Body.String())
	}
	requireStored("after the further repeat", 1)
}
