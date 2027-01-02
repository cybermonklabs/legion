//go:build testhooks

package projects_test

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// A verified service-account token is held to the routes of the list that names it whenever any
// list names an entry, whichever list that is, and is a caller on every route only while no list
// names any entry, and then only beside one bare issuer URL. The rows run on two lists: the readers
// list at its route, and a second list at a route of its own, the shape of DISPATCH_ACCESS_ACCOUNTS's
// row in serviceSubjectLists, each route admitting the list its caller kind names
// (callerKindFacts.services). The second list's subject, while the readers list is empty, is
// admitted at its own route alone.
// If this test fails because it is brittle, delete it.
func TestAListedSubjectIsHeldToItsOwnListsRoutes(t *testing.T) {
	t.Parallel()
	const (
		reader  = "system:serviceaccount:cipher:cipherd"
		account = "system:serviceaccount:dispatch:envoy-broker"
		readers = core.ServiceListProjectRepositoryReadersForTest
		access  = core.ServiceListAccessAccountsForTest
		other   = core.ServiceListNoneForTest
	)
	lists := func(readerEntries, accountEntries []core.ServiceSubject) core.ServiceSubjectListsForTest {
		return core.ServiceSubjectListsForTest{readers: *core.NewServiceSubjectListForTest(core.ServiceSubjectListFieldsForTest{Entries: readerEntries}), access: *core.NewServiceSubjectListForTest(core.ServiceSubjectListFieldsForTest{Entries: accountEntries})}
	}
	for _, c := range []struct {
		name              string
		readers, accounts []core.ServiceSubject
		issuer, subject   string
		route             core.ServiceListForTest
		served            bool
	}{
		{"no list, one bare issuer: every route", nil, nil, "", account, other, true},
		{"no list, a named issuer: no route", nil, nil, "dispatch", account, other, false},
		{"a listed reader at its route", []core.ServiceSubject{{Subject: reader}}, nil, "", reader, readers, true},
		{"a listed reader at another route", []core.ServiceSubject{{Subject: reader}}, nil, "", reader, other, false},
		{"an access account with no reader listed, at its route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, access, true},
		{"an access account with no reader listed, at another route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, other, false},
		{"an access account with no reader listed, at the readers' route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, readers, false},
		{"an unlisted subject of the one bare issuer while only accounts are listed", nil, []core.ServiceSubject{{Subject: account}}, "", reader, other, false},
		{"the access account from another issuer, at its route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "cipher", account, access, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := core.ServesServiceTokenForTest(c.route, lists(c.readers, c.accounts), c.issuer, c.subject); got != c.served {
				t.Errorf("servesServiceToken(%d, %s/%s) = %t, want %t", c.route, c.issuer, c.subject, got, c.served)
			}
		})
	}
}

var walkWildcard = regexp.MustCompile(`\{[^}]*\}`)

func walkTarget(pattern string) string {
	return walkWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if wildcard == "{$}" {
			return ""
		}
		return "zz-walk"
	})
}

var walkRepositoriesRoutes = []string{
	"GET /api/v2/access/projects/{key}/repositories",
	"GET /api/internal/projects/{key}/repositories",
}

var walkAccessAccountRoutes = []string{
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/internal/projects/{key}/membership",
	"GET /api/v1/access/person",
	"GET /api/v2/access/person",
	"GET /api/internal/access/person",
	"POST /api/internal/access/logins",
}

// While DISPATCH_PROJECT_REPOSITORY_READERS lists a subject, a verified service-account token is
// accepted only where its settings list it, each entry a subject of its issuer: a reader's on the
// project repositories route, an access account's (DISPATCH_ACCESS_ACCOUNTS) on the two access
// answers at both versions and on the record of a login, a subject both list on all of them, and an
// unlisted subject's nowhere. Each route takes the same subjects at its internal address.
// Each reads a stored project through the routes it is admitted to, 200, and is 401 UNAUTHORIZED on
// the others. Sent to every other route the table mounts, test hooks and public routes included,
// and to the live socket, each token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not
// know gets, before the route reads anything, but at each hosted CI route, which answers the hosted CI
// resolver's refusal, since it reads a GitHub-hosted job's Actions OIDC token alone; the
// repositories route answers a key no project has
// 404 PROJECT_NOT_FOUND. In a deployment the reader is cipherd and the access account the secrets
// broker's, two subjects. Controls: drop the access accounts' row from serviceSubjectLists, and the
// access account's and the overlapping subject's answer reads are 401; name
// serviceListAccessAccounts on another caller kind, and the walk finds a route it does not list
// taking the access account's token. With both settings unset, a verified service-account token
// keeps today's answers, GET /api/v2/me naming its service and the live socket admitting it
// past its credential check.
func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
	)
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks: true, Oidc: issuer.Verifier(t),
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}, {Subject: bothRoles}},
		AccessAccounts:           []core.ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}},
		Register:                 apptest.RegisterModules,
	})
	apitest.CreateTestProject(t, handler, "SEEN")
	testserver.SeedMember(t, database, deps, apitest.AccessFull, "full", "")
	reads := map[string]string{
		"GET /api/v2/access/projects/{key}/repositories": "/api/v2/access/projects/SEEN/repositories",
		"GET /api/internal/projects/{key}/repositories":  "/api/internal/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership":          "/api/v1/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v2/projects/{key}/membership":          "/api/v2/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/internal/projects/{key}/membership":    "/api/internal/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v1/access/person":                      "/api/v1/access/person?person=" + apitest.AccessFull,
		"GET /api/v2/access/person":                      "/api/v2/access/person?person=" + apitest.AccessFull,
		"GET /api/internal/access/person":                "/api/internal/access/person?person=" + apitest.AccessFull,
	}
	for _, caller := range []struct {
		name, token string
		admitted    []string
	}{
		{"a reader alone", issuer.MintAs(t, apitest.ProjectRepositoryReader), walkRepositoriesRoutes},
		{"an access account alone", issuer.MintAs(t, accessAccount), walkAccessAccountRoutes},
		{"a subject both settings list", issuer.MintAs(t, bothRoles), slices.Concat(walkRepositoriesRoutes, walkAccessAccountRoutes)},
		{"an unlisted subject", issuer.MintMethod(t, apitest.ServiceTokenAudience), nil},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for route, target := range reads {
				want := http.StatusUnauthorized
				if slices.Contains(caller.admitted, route) {
					want = http.StatusOK
				}
				if read := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, caller.token); read.Code != want {
					t.Errorf("%s reads %s: %d %s, want %d", caller.name, target, read.Code, apitest.FirstLine(read.Body.String()), want)
				}
			}
			refused, admitted := 0, 0
			visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
			table := testserver.ServedRoutes(served)
			for _, route := range core.RoutesAndEntries(table) {
				name := route.Method + " " + route.Pattern
				asked := testserver.AtPublicAddress(t, table, route, walkTarget(route.Pattern), nil)
				target := asked.Target
				response := apitest.AgentRequest(t, handler, asked.Method, target, asked.Body, caller.token)
				visits.Add(route)
				code := apitest.RefusalCode(response.Body.Bytes())
				if slices.Contains(caller.admitted, name) {
					admitted++
					if slices.Contains(walkRepositoriesRoutes, name) && (response.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name()) {
						t.Errorf("%s at %s answered %d %s, want 404 PROJECT_NOT_FOUND", name, target, response.Code, response.Body.String())
					}
					if response.Code == http.StatusUnauthorized {
						t.Errorf("%s at %s answered %d %s, want the route to take the token", name, target, response.Code, apitest.FirstLine(response.Body.String()))
					}
					continue
				}
				refused++
				if route.Caller.Kind == core.CallerHostedCI {
					if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
						t.Errorf("%s at %s %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, target, why)
					}
				} else if want, _, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), apicode.Unauthorized); response.Code != http.StatusUnauthorized || code != want {
					t.Errorf("%s at %s answered %d %s, want 401 %s", name, target, response.Code, apitest.FirstLine(response.Body.String()), want)
				}
			}
			if admitted != len(caller.admitted) || refused == 0 {
				t.Fatalf("the walk sent %d routes that admit the token and %d others, want %d and the table's others", admitted, refused, len(caller.admitted))
			}
			live := apitest.AgentRequest(t, handler, http.MethodGet, "/ws/live", nil, caller.token)
			if code := apitest.RefusalCode(live.Body.Bytes()); live.Code != http.StatusUnauthorized || code != apicode.Unauthorized.V1Name() {
				t.Errorf("GET /ws/live answered %d %s, want 401 %s", live.Code, apitest.FirstLine(live.Body.String()), apicode.Unauthorized.V1Name())
			}
		})
	}

	t.Run("the control: no subject listed", func(t *testing.T) {
		unset, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
		token := issuer.MintMethod(t, apitest.ServiceTokenAudience)
		me := apitest.AgentRequest(t, unset, http.MethodGet, "/api/v2/me", nil, token)
		if answer := apitest.DecodeBody[apitest.WhoamiAnswer](t, me); me.Code != http.StatusOK || answer.Service == nil || *answer.Service != apitest.ServiceTokenSubject {
			t.Errorf("GET /api/v2/me answered %d %s, want 200 naming its service %s", me.Code, me.Body.String(), apitest.ServiceTokenSubject)
		}
		if live := apitest.AgentRequest(t, unset, http.MethodGet, "/ws/live", nil, token); live.Code == http.StatusUnauthorized {
			t.Errorf("GET /ws/live answered %d %s, want the token past its credential check", live.Code, apitest.FirstLine(live.Body.String()))
		}
	})
}
