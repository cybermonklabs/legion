//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALimitedMembersImportReadsTheDefaultRepositoryInItsObservedAuthTime imports a pull request of a project's default
// repository as a limited member. The import reads twice whether the repository is the default one: as it reads the request,
// and before the server asks GitHub. The test holds each read in turn, and the access time of the request holds it.
func TestALimitedMembersImportReadsTheDefaultRepositoryInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	const project, repository, member = "RELL", "acme/widgets", apitest.AccessRestricted
	for nth, what := range []string{"the read of the request", "the read before GitHub is asked"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int64
			registry, held := metrics.New(), apitest.NewHeldStatement(t, "p.default_repo = $2::text)")
			held.When = func(context.Context, *pgx.Conn) bool { return held.Armed.Load() && reads.Add(1) == int64(nth+1) }
			linked := &apitest.LinkedGitHub{Held: map[string][]string{}, Pulls: map[string]string{repository + "#7": "open"}, Heads: map[string]int{}}
			handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, linked, testserver.TestServerOptions{Metrics: registry, Tracer: held})
			testserver.IssueInRepository(t, handler, project, repository, "An issue of a full member")
			testserver.SetDefaultRepository(t, handler, project, repository)
			testserver.SeedMember(t, database, deps, member, "restricted", project)
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": project, "title": "An import", "external": "https://github.com/" + repository + "/pull/7", "force": true,
			}, member)
			spent := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
			held.Armed.Store(true)
			answered := apitest.StartResultRequest(handler, request)
			testwait.Receive(t, what, held.Reached)
			testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			held.Let()
			if response := testwait.Receive(t, "the import's answer", answered); response.Code != http.StatusCreated {
				t.Fatalf("the import answers %d %s, want 201", response.Code, response.Body)
			}
			if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() {
				t.Errorf("the import observed %.3f s of access time, want at least the %s that the test held %s", observed, apitest.AccessHeld, what)
			}
		})
	}
}
