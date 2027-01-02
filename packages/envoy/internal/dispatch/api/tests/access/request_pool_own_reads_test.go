//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAReadWithoutAStatementAsksTheRequestPoolNothing sends the reads that answer from the caller's credential, from the
// secrets broker or from the process's memory, as a full member and as one who is limited in two of the three states. The
// broker answers here, which it doesn't for the drives of TestAllPublicDeploymentUnchanged. No handler asks the request pool,
// none asks any pool after the broker's answer, and each caller's answer changes with their member kind alone. These are all
// the reads that set RunsNoStatement, and no other.
func TestAReadWithoutAStatementAsksTheRequestPoolNothing(t *testing.T) {
	t.Parallel()
	const full, limited = "alice", "carol@example.com"
	broker := apitest.NewFakeBrokerRig(t)
	trace := &apitest.PoolStatements{}
	var beforeItsAnswer atomic.Int64
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		beforeItsAnswer.Store(int64(trace.Count()))
		broker.Server.Config.Handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	client := cipher.New(front.URL, apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken))
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	beside := testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Tracer: trace,
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			deps.AgentSecrets = client
			return beside(mux, lifetime, deps)
		},
	})
	for _, person := range []string{full, limited} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	reads := []struct {
		pattern    string
		status     int
		fromBroker bool
	}{
		{"/api/v2/me", http.StatusOK, false},
		{"/api/v1/whoami", http.StatusOK, false},
		{"/api/v2/me/signins", http.StatusOK, true},
		{"/api/v2/machine-logins", http.StatusOK, true},
		{"/api/v2/credential-grants", http.StatusOK, true},
		{"/api/v2/request-keys/{key}/received", http.StatusNotFound, false},
	}
	var sent []string
	for _, read := range reads {
		sent = append(sent, http.MethodGet+" "+read.pattern)
	}
	requireEachRouteWithoutStatement(t, true, sent)
	first := map[string]string{}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, read := range reads {
			path := strings.Replace(read.pattern, "{key}", "no-upload", 1)
			state.RequireNoStatement(t, path, func() {
				for _, person := range []string{full, limited} {
					asked := broker.Calls
					request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, person)
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
					if answer.Code != read.status || (broker.Calls > asked) != read.fromBroker {
						t.Errorf("while %s, %s at %s: %d %s after %d calls of the broker, want %d", state.Name, person, path, answer.Code, answer.Body, broker.Calls-asked, read.status)
					}
					if read.fromBroker {
						for _, statement := range trace.Since(int(beforeItsAnswer.Load())) {
							if statement.Marked {
								t.Errorf("while %s, %s at %s: after the broker was asked the server ran %.200s", state.Name, person, path, statement.Sql)
							}
						}
					}
					body := answer.Body.String()
					if person == limited && state.Policies {
						body = strings.Replace(body, `"`+string(model.MemberRestricted)+`"`, `"`+string(model.MemberFull)+`"`, 1)
					}
					if want, seen := first[person+path]; seen && body != want {
						t.Errorf("while %s, %s at %s: %s, want %s", state.Name, person, path, body, want)
					}
					first[person+path] = body
				}
			})
		}
	})
}

// TestAgentTokensAnswerTheSameInEachStateOfRowSecurity reads a person's tokens at their own sign-in and with two of those
// tokens, beside a request pool. In each state of row security a person gets their own tokens and nobody else's. A token that
// doesn't list the private project leaves out the one that does, and that one gets both. The one statement runs on the request
// pool under the owner rule that the route declares.
func TestAgentTokensAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const full, limited = apitest.BrokerTestPerson, "carol@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "full", apitest.BrokerTestProject)
	mint := func(person, name, project string) string {
		return apitest.MintListingToken(t, rig.Handler, person, name, []string{project})
	}
	public, private := mint(full, "for the public project", apitest.BrokerTestProject), mint(full, "for the private project", apitest.PrivateTestProject)
	limitedOwn := mint(limited, "of the limited member", apitest.BrokerTestProject)
	rig.MakePrivate(t)

	atSignIn := func(person string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, apitest.AgentTokensPath, nil, person)
		}
	}
	byToken := func(token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, apitest.AgentTokensPath, nil, token)
		}
	}
	all := []string{"for the public project", "for the private project", "of the limited member"}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireOwnerRules(t, "the agent tokens", func() {
			for _, caller := range []struct {
				name string
				send func() *httptest.ResponseRecorder
				gets []string
			}{
				{"a full member", atSignIn(full), all[:2]},
				{"their token for the public project", byToken(public), all[:1]},
				{"their token for the private project", byToken(private), all[:2]},
				{"the other member", atSignIn(limited), all[2:]},
				{"the other member's token", byToken(limitedOwn), all[2:]},
			} {
				answer := caller.send()
				apitest.RequireTaken(t, caller.name+" while "+state.Name, answer, http.StatusOK)
				for _, name := range all {
					wanted := false
					for _, own := range caller.gets {
						wanted = wanted || own == name
					}
					if got := strings.Contains(answer.Body.String(), `"`+name+`"`); got != wanted {
						t.Errorf("while %s, %s gets the token %q: %t, want %t: %s", state.Name, caller.name, name, got, wanted, answer.Body)
					}
				}
			}
		})
	})
}

func requireEachRouteWithoutStatement(t *testing.T, reads bool, sent []string) {
	t.Helper()
	var declared []string
	for _, route := range core.RoutesAndEntries(apptest.ReadOnlyTable()) {
		if route.RunsNoStatement && (route.Method == http.MethodGet) == reads {
			declared = append(declared, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(declared)
	slices.Sort(sent)
	if !slices.Equal(declared, sent) {
		t.Errorf("the routes that set RunsNoStatement are %q, and this test sends %q", declared, sent)
	}
}
