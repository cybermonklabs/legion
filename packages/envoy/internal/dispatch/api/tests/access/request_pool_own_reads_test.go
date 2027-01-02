//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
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
// none asks any pool after the broker's answer, and each caller's answer changes with their member kind alone.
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
		path       string
		status     int
		fromBroker bool
	}{
		{"/api/v2/me", http.StatusOK, false},
		{"/api/v1/whoami", http.StatusOK, false},
		{"/api/v2/me/signins", http.StatusOK, true},
		{"/api/v2/machine-logins", http.StatusOK, true},
		{"/api/v2/credential-grants", http.StatusOK, true},
		{"/api/v2/request-keys/no-upload/received", http.StatusNotFound, false},
		{"/api/v1/request-keys/no-upload/received", http.StatusNotFound, false},
	}
	first := map[string]string{}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, read := range reads {
			state.RequireNoStatement(t, read.path, func() {
				for _, person := range []string{full, limited} {
					asked := broker.Calls
					request := apitest.NewDispatchRequest(t, http.MethodGet, read.path, nil, person)
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
					if answer.Code != read.status || (broker.Calls > asked) != read.fromBroker {
						t.Errorf("while %s, %s at %s: %d %s after %d calls of the broker, want %d", state.Name, person, read.path, answer.Code, answer.Body, broker.Calls-asked, read.status)
					}
					if read.fromBroker {
						for _, statement := range trace.Since(int(beforeItsAnswer.Load())) {
							if statement.Marked {
								t.Errorf("while %s, %s at %s: after the broker was asked the server ran %.200s", state.Name, person, read.path, statement.Sql)
							}
						}
					}
					body := answer.Body.String()
					if person == limited && state.Policies {
						body = strings.Replace(body, `"`+string(model.MemberRestricted)+`"`, `"`+string(model.MemberFull)+`"`, 1)
					}
					if want, seen := first[person+read.path]; seen && body != want {
						t.Errorf("while %s, %s at %s: %s, want %s", state.Name, person, read.path, body, want)
					}
					first[person+read.path] = body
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

// TestTheApprovalModeAnswersTheSameInEachStateOfRowSecurity reads the approval mode that each of two people saved, beside a
// request pool. In each state of row security each of them gets their own mode in the role of requests, also the one whom
// two of the states make a restricted member, and a caller who is not signed in gets 401. With every row of people hidden
// from that role, the full member's mode reads as ask, the mode of a person who saved none.
func TestTheApprovalModeAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const full, limited, path = "alice", "carol@example.com", "/api/v2/me/approval-mode"
	type approvalMode struct {
		Mode string `json:"mode"`
	}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	saved := map[string]string{full: "auto_review", limited: "ask"}
	for person, mode := range saved {
		testserver.SeedMember(t, database, deps, person, "full", "")
		apitest.RequireTaken(t, person+" saves "+mode, apitest.DispatchRequest(t, handler, http.MethodPut, path, approvalMode{Mode: mode}, person), http.StatusOK)
	}
	read := func(person string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, person)
		apitest.RequireTaken(t, person+" reads the approval mode", answer, http.StatusOK)
		return apitest.DecodeBody[approvalMode](t, answer).Mode
	}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, path, func() {
			for person, want := range saved {
				if got := read(person); got != want {
					t.Errorf("while %s, %s reads the approval mode %q, want %q", state.Name, person, got, want)
				}
			}
		})
		if answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, ""); answer.Code != http.StatusUnauthorized {
			t.Errorf("while %s, a caller who is not signed in reads the approval mode: %d %s, want 401", state.Name, answer.Code, answer.Body)
		}
	})
	storetest.HideFromRequests(t, database, "people", "true")
	if got := read(full); got != "ask" {
		t.Errorf("%s reads the approval mode %q with every row of people hidden from the role of requests, want ask", full, got)
	}
}
