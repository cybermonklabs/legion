//go:build testhooks

package issues_test

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestServiceTokenRoutingLeavesAdmissionToTheListedRoutes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		route  core.ServiceListForTest
		served bool
	}{
		{"a route with no list", core.ServiceListNoneForTest, false},
		{"the repositories route", core.ServiceListProjectRepositoryReadersForTest, true},
		{"an access answer", core.ServiceListAccessAccountsForTest, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := core.ServesServiceTokenForTest(c.route); got != c.served {
				t.Errorf("servesServiceToken(%d) = %t, want %t", c.route, got, c.served)
			}
		})
	}
	t.Run("a request with no API mount", func(t *testing.T) {
		t.Parallel()
		if got := core.ServesServiceTokenForTest(core.MountedServiceList(t.Context())); got {
			t.Errorf("servesServiceToken(mountedServiceList(a request with no API mount)) = %t, want false", got)
		}
	})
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

const walkRepositoriesRoute = "GET /api/v2/access/projects/{key}/repositories"

var walkAccessAnswerRoutes = []string{
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v1/access/person",
	"GET /api/v2/access/person",
}

// Whether or not DISPATCH_PROJECT_REPOSITORY_READERS and DISPATCH_ACCESS_ACCOUNTS list a subject, a
// verified service-account token is accepted only where its settings list it, each entry a subject
// of its issuer: a reader's on the project repositories route, an access account's on the two
// access answers at both versions, a subject both list on all five, and an unlisted subject's
// nowhere. Each reads a stored project through the routes it is admitted to, 200, and is refused
// on the others of the five: 403 PROJECT_REPOSITORY_READER_REQUIRED at the repositories route and
// 403 ACCESS_ACCOUNT_REQUIRED at the access answers. Sent to every other route the table mounts,
// test hooks and public routes included, GET /api/v1/whoami among them, and to the live socket,
// each token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not know gets, before the
// route reads anything. In a deployment the reader is cipherd and the access account the secrets
// broker's, two subjects. Control: name serviceListAccessAccounts on another caller kind, and the
// walk finds a route it does not list taking the access account's token.
func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
	)
	issuer := apitest.NewServiceTokenIssuer(t)
	readers := []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}, {Subject: bothRoles}}
	accounts := []core.ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}}
	callers := []struct{ name, token string }{
		{"reader", issuer.MintAs(t, apitest.ProjectRepositoryReader)},
		{"access-account", issuer.MintAs(t, accessAccount)},
		{"unlisted", issuer.MintMethod(t, apitest.ServiceTokenAudience)},
	}
	reads := map[string]string{
		walkRepositoriesRoute:                   "/api/v2/access/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership": "/api/v1/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v2/projects/{key}/membership": "/api/v2/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v1/access/person":             "/api/v1/access/person?person=" + apitest.AccessFull,
		"GET /api/v2/access/person":             "/api/v2/access/person?person=" + apitest.AccessFull,
	}
	for _, lists := range []struct {
		name              string
		readers, accounts []core.ServiceSubject
	}{
		{"no-lists", nil, nil},
		{"readers-only", readers, nil},
		{"access-accounts-only", nil, accounts},
		{"both-lists", readers, accounts},
	} {
		t.Run(lists.name, func(t *testing.T) {
			options := testserver.TestServerOptions{TestHooks: true}
			options.Oidc = issuer.Verifier(t)
			options.ProjectRepositoryReaders = lists.readers
			options.AccessAccounts = lists.accounts
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
			apitest.CreateTestProject(t, handler, "SEEN")
			testserver.SeedMember(t, database, deps, apitest.AccessFull, "full", "")
			routes := api.ServerRoutesForTest(served)
			walk := func(t *testing.T, token string, admitted []string) {
				t.Helper()
				check := func(method, target string, status int, want string) {
					t.Helper()
					response := apitest.AgentRequest(t, handler, method, target, nil, token)
					if code := apitest.RefusalCode(response.Body.Bytes()); response.Code != status || code != want {
						t.Fatalf("%s %s answered %d %s, want %d %s", method, target, response.Code, apitest.FirstLine(response.Body.String()), status, want)
					}
				}
				check(http.MethodGet, "/api/v1/whoami", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				listed := 0
				for _, route := range routes {
					name := route.Method + " " + route.Pattern
					target, hasList := reads[name]
					if hasList {
						listed++
					} else {
						target = walkTarget(route.Pattern)
					}
					status, want := serviceTokenListRefusal(name, core.ApiRouteRefusalFormForTest(route))
					if slices.Contains(admitted, name) {
						status, want = http.StatusOK, ""
					}
					check(route.Method, target, status, want)
					if name == walkRepositoriesRoute && status == http.StatusOK {
						check(route.Method, walkTarget(route.Pattern), http.StatusNotFound, apicode.ProjectNotFound.Name())
					}
				}
				if listed != len(reads) || len(routes)-listed < 500 {
					t.Fatalf("walked %d routes with an account-list rule and %d others, want %d and the table's hundreds of others", listed, len(routes)-listed, len(reads))
				}
				check(http.MethodGet, "/ws/live", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				t.Logf("walked %d routes and /ws/live", len(routes))
			}
			for _, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					var admitted []string
					switch {
					case caller.name == "reader" && len(lists.readers) != 0:
						admitted = []string{walkRepositoriesRoute}
					case caller.name == "access-account" && len(lists.accounts) != 0:
						admitted = walkAccessAnswerRoutes
					}
					walk(t, caller.token, admitted)
				})
			}
			if len(lists.readers) != 0 && len(lists.accounts) != 0 {
				walk(t, issuer.MintAs(t, bothRoles), append([]string{walkRepositoriesRoute}, walkAccessAnswerRoutes...))
			}
		})
	}
}

func serviceTokenListRefusal(route string, form apirefusal.Form) (int, string) {
	switch {
	case route == walkRepositoriesRoute:
		return http.StatusForbidden, apicode.ProjectRepositoryReaderRequired.Name()
	case slices.Contains(walkAccessAnswerRoutes, route):
		return http.StatusForbidden, apicode.AccessAccountRequired.Name()
	default:
		want, _, _ := apirefusal.VersionPair(form, apicode.Unauthorized)
		return http.StatusUnauthorized, want
	}
}
