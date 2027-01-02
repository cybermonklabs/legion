//go:build testhooks

package closes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const closeStateRoute = "GET /api/v2/issues/{key}/close"

// TestTheCloseStateAnswersTheSameOnBothPools reads what holds the closes of four issues of a public project: an open child of a
// private project, an open child of each project, a result that an issue of the private project recorded, and nothing. Each
// reader gets from the request pool, in each state of row security, what the server's own pool answers. Somebody outside the
// private project learns that a close is held, and no name of what holds it.
func TestTheCloseStateAnswersTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	const agent, limited = "an agent", "carol@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Register = testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest)
	rig := testserver.NewPrivateProjectRig(t, options)
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	for _, person := range []string{apitest.UnlistedPerson, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}

	hidden := rig.Issue(t, apitest.BrokerTestProject, "Held by a hidden child", nil)
	both := rig.Issue(t, apitest.BrokerTestProject, "Held by a child of each project", nil)
	failed := &hiddenResultsClose{PrivateProjectRig: rig, owner: rig.Issue(t, apitest.BrokerTestProject, "Held by a hidden result", nil)}
	free := rig.Issue(t, apitest.BrokerTestProject, "Held by nothing", nil)
	var secret []string
	for _, parent := range []string{hidden, both} {
		secret = append(secret, rig.Issue(t, apitest.PrivateTestProject, "A hidden child of "+parent, map[string]any{"parent": parent}))
	}
	seen := rig.Issue(t, apitest.BrokerTestProject, "A child that everybody sees", map[string]any{"parent": both})
	apitest.CloseCheckDocument(t, rig.Handler, failed.owner, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.AwaitSettledDocuments(t, rig.Database)
	failed.hidden = rig.Issue(t, apitest.PrivateTestProject, "Ran the check", map[string]any{"parent": failed.owner})
	failed.head = apitest.CloseCheckStoredMerge(t, rig.Database, failed.owner)
	failed.record(t, failed.owner, "pass")
	secret = append(secret, failed.hidden, failed.record(t, failed.hidden, "fail"))
	apitest.SetIssueStatus(t, rig.Handler, failed.hidden, "done")
	rig.MakePrivate(t)
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session = apitest.BrokerTestSession
	rig.Broker.Says(agent, answer)

	system := testserver.OnTheServersPool(t, rig.Served, closeStateRoute)
	read := func(handler http.Handler, person, issue string) *httptest.ResponseRecorder {
		path := "/api/v2/issues/" + issue + "/close"
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, person)
		if person == agent {
			request = rig.Caller.Presenting(t, http.MethodGet, path, agent, nil)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		apitest.RequireTaken(t, person+" reads the close of "+issue, response, http.StatusOK)
		return response
	}
	child, check := apicode.CloseChildOpen.Name(), apicode.CloseCheckPending.Name()
	wants := []struct {
		issue, rule string
		keys        []string
	}{{hidden, child, nil}, {both, child, []string{seen}}, {failed.owner, check, []string{"k1"}}, {free, "", nil}}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, closeStateRoute, func() {
			for _, person := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson, limited, agent} {
				for _, want := range wants {
					what := person + " reads the close of " + want.issue + " while " + state.Name
					got, beside := read(rig.Handler, person, want.issue), read(system, person, want.issue)
					if got.Body.String() != beside.Body.String() {
						t.Errorf("%s: %s, want what the server's own pool answers: %s", what, got.Body, beside.Body)
					}
					if person == apitest.BrokerTestPerson {
						continue
					}
					held := apitest.DecodeBody[struct {
						Blockers []issuekit.IssueCloseBlockerForTest `json:"blockers"`
					}](t, got)
					at := slices.IndexFunc(held.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool { return blocker.Rule == want.rule })
					if want.rule != "" && (at < 0 || !slices.Equal(held.Blockers[at].Keys, want.keys)) {
						t.Errorf("%s: %s, want it held by %s with the keys %v", what, got.Body, want.rule, want.keys)
					}
					for _, name := range secret {
						if strings.Contains(got.Body.String(), name) {
							t.Errorf("%s: it names %s: %s", what, name, got.Body)
						}
					}
				}
			}
		})
	})
}
