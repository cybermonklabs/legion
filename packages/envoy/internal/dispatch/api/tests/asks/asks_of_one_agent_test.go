//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

// TestTheListOfAsksKeepsTheAsksOfOneAgent reads the list by agent= and by its older name, now and at a past
// time.
func TestTheListOfAsksKeepsTheAsksOfOneAgent(t *testing.T) {
	t.Parallel()
	const asker, other, silent = "ses_e5e5e5e5e5e5", "ses_f6f6f6f6f6f6", "ses_a7a7a7a7a7a7"
	world, takeCut := testserver.NewAsOfThreadWorld(t, "AGASKS")
	asked := []string{
		testserver.OpenAskAs(t, world.Handler, world.Issue, asker, "Which day?"),
		testserver.OpenAskAs(t, world.Handler, world.Issue, asker, "Which hour?"),
	}
	slices.Sort(asked)
	of := map[string][]string{asker: asked, other: {testserver.OpenAskAs(t, world.Handler, world.Issue, other, "Which room?")}, silent: {}}
	cut := takeCut()
	for agent, want := range of {
		for _, name := range []string{"agent", "author_session"} {
			for _, past := range []bool{false, true} {
				target := "/api/v2/asks?sort=created_at&" + name + "=" + agent
				if past {
					target = testserver.WithAsOf(t, target, cut)
				}
				answer := apitest.DispatchRequest(t, world.Handler, http.MethodGet, target, nil, "alice")
				apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
				if page := apitest.DecodeBody[askroutes.AskListV2](t, answer); page.Total != len(want) || !slices.Equal(idsOfAsks(page), want) {
					t.Errorf("GET %s lists %v of %d, want %v", target, idsOfAsks(page), page.Total, want)
				}
			}
		}
	}
	both := "/api/v2/asks?sort=created_at&agent=" + asker + "&author_session=" + other
	apitest.RequireRefused(t, apitest.DispatchRequest(t, world.Handler, http.MethodGet, both, nil, "alice"), http.StatusBadRequest, "INVALID_QUERY", "agent", "author_session")
	scoped := testserver.WithAsOf(t, "/api/v2/asks?sort=created_at&project=AGASKS&agent="+asker, cut)
	apitest.RequireRefused(t, apitest.DispatchRequest(t, world.Handler, http.MethodGet, scoped, nil, "alice"), http.StatusBadRequest, contracts.DispatchAsOfNotServed, "project", "agent")
}
