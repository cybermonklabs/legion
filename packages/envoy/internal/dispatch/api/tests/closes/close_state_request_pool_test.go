//go:build testhooks

package closes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const closeStateRoute = "GET /api/v2/issues/{key}/close"

// TestTheCloseStateAnswersTheSameOnBothPools reads the closes of six issues of a public project. They are held by an open child of a
// private project, by an open child of each project, after a close that was refused, by a result that an issue of the private project
// recorded, by nothing, and by a check of the repository that the issue has from one of the private project. The sixth is closed. Each
// reader gets from the request pool, in each state of row security, what the server's own pool answers. Somebody outside the
// private project learns that a close is held, and no name of what holds it. At the end the relationships, the stored pull requests
// among them, and the requests to close are hidden from the role of requests, and every answer stays the same.
func TestTheCloseStateAnswersTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	const agent, limited, hiddenRepo = "an agent", "carol@example.com", "acme/other-tools"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true, hiddenRepo: true}, nil, "main",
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
	above := rig.Issue(t, apitest.PrivateTestProject, "Has a repository of its own", nil)
	apitest.ChangeIssue(t, rig.Handler, above, map[string]any{"repo": hiddenRepo}, apitest.BrokerTestPerson)
	below := rig.Issue(t, apitest.BrokerTestProject, "Has the repository of a hidden issue", map[string]any{
		"parent": above, "external_links": []map[string]string{{"url": "https://github.com/" + hiddenRepo + "/pull/7"}},
	})
	apitest.CloseCheckDocument(t, rig.Handler, below, apitest.CheckStatesBlock("k2", `when="after_merge"`, "The merge holds it."))
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{Repo: hiddenRepo, Number: 7, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	secret = append(secret, above)
	closed := rig.Issue(t, apitest.BrokerTestProject, "Closed", nil)
	apitest.SetIssueStatus(t, rig.Handler, closed, "done")
	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+both+"/close",
		map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, both)}, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "a close that the children hold", refused, http.StatusConflict)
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
	}{{hidden, child, nil}, {both, child, []string{seen}}, {failed.owner, check, []string{"k1"}}, {free, "", nil}, {below, "", nil}, {closed, "", nil}}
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

	for table, class := range store.RowSecurityClasses {
		if class.Surface == "relationships" && !class.View || table == "issue_close_requests" {
			storetest.HideFromRequests(t, rig.Database, table, "true")
		}
	}
	for _, person := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson, limited, agent} {
		for _, want := range wants {
			if got, beside := read(rig.Handler, person, want.issue), read(system, person, want.issue); got.Body.String() != beside.Body.String() {
				t.Errorf("%s reads the close of %s, with the relationships hidden from the role of requests: %s, want what the server's own pool answers: %s", person, want.issue, got.Body, beside.Body)
			}
		}
	}
}

// TestTheCloseStateIsKeptFromWhoLosesTheIssueWhileItIsRead makes the issue's project private once the read has asked GitHub. On both
// pools somebody outside that project gets the answer of an issue that isn't there, and a member gets the close.
func TestTheCloseStateIsKeptFromWhoLosesTheIssueWhileItIsRead(t *testing.T) {
	t.Parallel()
	for name, onPool := range map[string]func(*testing.T, *api.ServerForTest, ...string) http.Handler{
		"the request pool": testserver.OnTheRequestPool, "the server's own pool": testserver.OnTheServersPool,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.Register = testserver.BesideRequests(t, func() *storetest.RequestRoles { return &storetest.RequestRoles{} }, storetest.Request, api.RegisterForTest)
			rig := testserver.NewPrivateProjectRig(t, options)
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
			issue := rig.Issue(t, apitest.BrokerTestProject, "Closed by its checks", nil)
			apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			testserver.AwaitSettledDocuments(t, rig.Database)
			apitest.CloseCheckStoredMerge(t, rig.Database, issue)
			hide := sync.OnceFunc(func() { rig.MakeProjectPrivate(t, apitest.BrokerTestProject) })
			*api.ServerResultsPrefetchedForTest(rig.Served) = hide
			read := func(person, issue string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, onPool(t, rig.Served, closeStateRoute), http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, person)
			}
			lost := read(apitest.UnlistedPerson, issue)
			if lost.Code != http.StatusNotFound || apitest.ResponseCode(t, lost) != "ISSUE_NOT_FOUND" {
				t.Errorf("the close read by who loses the issue meanwhile: %d %s, want 404 ISSUE_NOT_FOUND", lost.Code, lost.Body)
			}
			apitest.RequireTaken(t, "the close read by a member", read(apitest.BrokerTestPerson, issue), http.StatusOK)
		})
	}
}
