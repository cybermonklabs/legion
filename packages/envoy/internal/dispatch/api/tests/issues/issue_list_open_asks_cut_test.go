//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestAListAtACutCountsTheAsksOpenThen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with asks", nil)
	first := apitest.CreatePartAsk(t, rig.Handler, issue, "Which gate opens first?")
	apitest.CreatePartAsk(t, rig.Handler, issue, "Which gate opens last?")
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.AnswerPartAsk(t, rig.Handler, first, apitest.BrokerTestPerson, []string{}, "The north gate.")

	list := "/api/v1/issues?project=" + apitest.BrokerTestProject
	require := func(stage string) {
		t.Helper()
		for _, login := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
			for path, open := range map[string]int{list: 1, testserver.WithAsOf(t, list, cut): 2} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
				apitest.RequireTaken(t, login+" lists "+path, response, http.StatusOK)
				issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
				if len(issues) != 1 || issues[0].OpenAsks != open {
					t.Errorf("%s, %s reads %s, want one issue with %d open asks: %s", stage, login, path, open, response.Body)
				}
			}
		}
	}
	require("while every project is public")
	rig.MakePrivate(t)
	require("beside a private project")
}
