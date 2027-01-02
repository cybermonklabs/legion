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
		{"no list, one bare issuer: no route", nil, nil, "", account, other, false},
		{"no list, a named issuer: no route", nil, nil, "dispatch", account, other, false},
		{"a listed reader at its route", []core.ServiceSubject{{Subject: reader}}, nil, "", reader, readers, true},
		{"a listed reader at another route", []core.ServiceSubject{{Subject: reader}}, nil, "", reader, other, false},
		{"an access account with no reader listed, at its route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, access, true},
		{"an access account with no reader listed, at another route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, other, false},
		{"the repositories route decides even without a listed reader", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, readers, true},
		{"an unlisted subject of the one bare issuer while only accounts are listed", nil, []core.ServiceSubject{{Subject: account}}, "", reader, other, false},
		{"the access account from another issuer, at its route", nil, []core.ServiceSubject{{Issuer: "dispatch", Subject: account}}, "cipher", account, access, true},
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

func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
		writeLogin    = "POST /api/internal/access/logins"
	)
	issuer := apitest.NewServiceTokenIssuer(t)
	readers := []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}, {Subject: bothRoles}}
	accounts := []core.ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}}
	targets := map[string]string{
		"GET /api/v2/access/projects/{key}/repositories": "/api/v2/access/projects/SEEN/repositories",
		"GET /api/internal/projects/{key}/repositories":  "/api/internal/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership":          "/api/v1/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v2/projects/{key}/membership":          "/api/v2/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/internal/projects/{key}/membership":    "/api/internal/projects/SEEN/membership?person=" + apitest.AccessFull,
		"GET /api/v1/access/person":                      "/api/v1/access/person?person=" + apitest.AccessFull,
		"GET /api/v2/access/person":                      "/api/v2/access/person?person=" + apitest.AccessFull,
		"GET /api/internal/access/person":                "/api/internal/access/person?person=" + apitest.AccessFull,
		writeLogin:                                       "/api/internal/access/logins",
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
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				TestHooks: true, Oidc: issuer.Verifier(t), ProjectRepositoryReaders: lists.readers,
				AccessAccounts: lists.accounts, Register: apptest.RegisterModules,
			})
			apitest.CreateTestProject(t, handler, "SEEN")
			testserver.SeedMember(t, database, deps, apitest.AccessFull, "full", "")
			for _, caller := range []struct {
				name, subject  string
				reader, access bool
			}{
				{"reader", apitest.ProjectRepositoryReader, true, false},
				{"access-account", accessAccount, false, true},
				{"unlisted", apitest.ServiceTokenSubject, false, false},
				{"both", bothRoles, true, true},
			} {
				t.Run(caller.name, func(t *testing.T) {
					token := issuer.MintAs(t, caller.subject)
					visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
					table := testserver.ServedRoutes(served)
					listed := 0
					for _, route := range core.RoutesAndEntries(table) {
						name := route.Method + " " + route.Pattern
						target, hasList := targets[name]
						status, code := http.StatusUnauthorized, apicode.Unauthorized
						var body any
						success := http.StatusOK
						if name == writeLogin {
							body = map[string]any{"session": "the-route-walk-login", "person": apitest.AccessFull, "projects": []string{"SEEN"}, "project_scope": "named"}
							success = http.StatusNoContent
						}
						if hasList {
							listed++
							status, code = http.StatusForbidden, apicode.AccessAccountRequired
							admitted := caller.access && len(lists.accounts) > 0
							if slices.Contains(walkRepositoriesRoutes, name) {
								code = apicode.ProjectRepositoryReaderRequired
								admitted = caller.reader && len(lists.readers) > 0
							}
							if admitted {
								status, code = success, apicode.Code{}
							}
						} else {
							target = walkTarget(route.Pattern)
						}
						asked := testserver.AtPublicAddress(t, table, route, target, body)
						response := apitest.AgentRequest(t, handler, asked.Method, asked.Target, asked.Body, token)
						visits.Add(route)
						want, _, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), code)
						if got := apitest.RefusalCode(response.Body.Bytes()); status != response.Code || got != want {
							t.Errorf("%s at %s answered %d %s, want %d %s", name, asked.Target, response.Code, apitest.FirstLine(response.Body.String()), status, want)
						}
					}
					if listed != len(targets) || len(table) < 500 {
						t.Fatalf("walked %d listed addresses in a table of %d routes, want %d listed addresses and hundreds of other routes", listed, len(table), len(targets))
					}
					apitest.WantAccess(t, "GET /ws/live", apitest.AgentRequest(t, handler, http.MethodGet, "/ws/live", nil, token), http.StatusUnauthorized, apicode.Unauthorized)
				})
			}
		})
	}
}
