//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const s1RepositoriesRoute = "GET /api/v2/access/projects/{key}/repositories"

var s1AccessAnswerRoutes = []string{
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
	issuer := newS1ServiceIssuer(t)
	readers := []core.ServiceSubject{{Subject: s1RepositoryReader}, {Subject: bothRoles}}
	accounts := []core.ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}}
	callers := []struct{ name, token string }{
		{"reader", issuer.mint(t, s1RepositoryReader)},
		{"access-account", issuer.mint(t, accessAccount)},
		{"unlisted", issuer.mint(t, s1ServiceTokenSubject)},
	}
	reads := map[string]string{
		s1RepositoriesRoute:                     "/api/v2/access/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership": "/api/v1/projects/SEEN/membership?person=" + s1AccessFull,
		"GET /api/v2/projects/{key}/membership": "/api/v2/projects/SEEN/membership?person=" + s1AccessFull,
		"GET /api/v1/access/person":             "/api/v1/access/person?person=" + s1AccessFull,
		"GET /api/v2/access/person":             "/api/v2/access/person?person=" + s1AccessFull,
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
			f := newS1AccessFixture(t, issuer, ProjectsDepsInput{
				ProjectRepositoryReaders: lists.readers,
				AccessAccounts:           lists.accounts,
			}, core.TestHooks{Enabled: true})
			if response := f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEEN", "name": "SEEN"}, s1AccessOwner); response.Code != http.StatusCreated {
				t.Fatalf("create SEEN: %d %s", response.Code, response.Body.String())
			}
			routes := f.served.routes()
			if !slices.ContainsFunc(routes, f.served.isTestHook) {
				t.Fatal("the mounted routes include no test hook to check")
			}
			walk := func(t *testing.T, token string, admitted []string) {
				t.Helper()
				check := func(method, target string, status int, want string) {
					t.Helper()
					response := s1ServiceRequest(t, f.handler, method, target, nil, token)
					if code := s1ServiceRefusalCode(response); response.Code != status || code != want {
						line, _, _ := strings.Cut(response.Body.String(), "\n")
						t.Fatalf("%s %s answered %d %s, want %d %s", method, target, response.Code, line, status, want)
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
						target = s1RouteTarget(route.Pattern)
					}
					status, want := s1ServiceTokenListRefusal(name)
					if slices.Contains(admitted, name) {
						status, want = http.StatusOK, ""
					}
					check(route.Method, target, status, want)
					if name == s1RepositoriesRoute && status == http.StatusOK {
						check(route.Method, s1RouteTarget(route.Pattern), http.StatusNotFound, apicode.ProjectNotFound.Name())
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
						admitted = []string{s1RepositoriesRoute}
					case caller.name == "access-account" && len(lists.accounts) != 0:
						admitted = s1AccessAnswerRoutes
					}
					walk(t, caller.token, admitted)
				})
			}
			if len(lists.readers) != 0 && len(lists.accounts) != 0 {
				walk(t, issuer.mint(t, bothRoles), append([]string{s1RepositoriesRoute}, s1AccessAnswerRoutes...))
			}
		})
	}
}

func s1ServiceTokenListRefusal(route string) (int, string) {
	switch {
	case route == s1RepositoriesRoute:
		return http.StatusForbidden, apicode.ProjectRepositoryReaderRequired.Name()
	case slices.Contains(s1AccessAnswerRoutes, route):
		return http.StatusForbidden, apicode.AccessAccountRequired.Name()
	default:
		return http.StatusUnauthorized, apicode.Unauthorized.Name()
	}
}
