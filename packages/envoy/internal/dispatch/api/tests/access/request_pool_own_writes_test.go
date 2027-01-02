//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAgentTokenWritesAnswerTheSameInEachStateOfRowSecurity mints, changes and revokes personal tokens beside a request pool,
// at a person's own sign-in and by a token, as a full member and as one who is limited in two of the three states. Each
// handler works on the request pool alone, and under the owner rule of its route, since a request has no right on the tables
// of the tokens here. A repeat under the same key gives the kept answer, or says that a mint's secret isn't kept, and another
// person's token stays out of reach.
func TestAgentTokenWritesAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const full, limited = apitest.BrokerTestPerson, "carol@example.com"
	const mints, changes, revokes = "POST " + apitest.AgentTokensPath, "PATCH " + apitest.AgentTokensPath + "/{id}", "DELETE " + apitest.AgentTokensPath + "/{id}"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer: tracer, Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "full", apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "close the token tables to requests", `revoke all on agent_tokens, agent_read_tokens from dispatch_app`)
	handler := tracer.HandlersOf(t, rig.Served, roles.Load, mints, changes, revokes)
	both := []string{model.ScopePerson, model.ScopeApprove}
	callers := []struct{ name, person, token string }{
		{"a full member", full, ""},
		{"a full member's token", full, tokenOf(t, rig.Handler, full)},
		{"the other member", limited, ""},
		{"the other member's token", limited, tokenOf(t, rig.Handler, limited)},
	}
	rig.MakePrivate(t)

	send := func(as int, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		caller := callers[as]
		request := apitest.NewDispatchRequest(t, method, path, body, caller.person)
		if caller.token != "" {
			request = apitest.NewAgentRequest(t, method, path, body, caller.token)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	round := 0
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		round++
		minted := make([]apitest.AgentTokenResponse, len(callers))
		key := func(what string, as int) string { return fmt.Sprintf("%s-%d-%d", what, as, round) }
		written := func(route string, writes func()) {
			t.Helper()
			tracer.Take()
			state.RequireRole(t, route, writes)
			tracer.RequireHandlersOnRequests(t, route+" while "+state.Name)
		}
		written(mints, func() {
			for as, caller := range callers {
				body := map[string]any{"name": key("made-by", as), "projects": []string{apitest.BrokerTestProject}, "scopes": []string{model.ScopePerson}}
				answer := send(as, http.MethodPost, apitest.AgentTokensPath, key("mint", as), body)
				apitest.RequireTaken(t, caller.name+" mints while "+state.Name, answer, http.StatusCreated)
				minted[as] = apitest.DecodeBody[apitest.AgentTokenResponse](t, answer)
				apitest.WantAccess(t, caller.name+" repeats the mint while "+state.Name,
					send(as, http.MethodPost, apitest.AgentTokensPath, key("mint", as), body), http.StatusConflict, apicode.KeyCommitted)
				body["projects"] = []string{"NOWHERE"}
				apitest.WantAccess(t, caller.name+" mints for a project that is none while "+state.Name,
					send(as, http.MethodPost, apitest.AgentTokensPath, key("refused", as), body), http.StatusBadRequest, apicode.TokenProjectsInput)
			}
		})
		others := func(as int) string { return apitest.AgentTokensPath + "/" + minted[(as+2)%len(minted)].ID }
		written(changes, func() {
			for as, caller := range callers {
				body := map[string]any{"scopes": both}
				change := func() *httptest.ResponseRecorder {
					return send(as, http.MethodPatch, apitest.AgentTokensPath+"/"+minted[as].ID, key("change", as), body)
				}
				first := change()
				apitest.RequireTaken(t, caller.name+" changes a token while "+state.Name, first, http.StatusOK)
				if got := apitest.DecodeBody[apitest.AgentTokenResponse](t, first); !slices.Equal(got.Scopes, both) {
					t.Errorf("while %s, %s gave the token the scopes %v, want %v", state.Name, caller.name, got.Scopes, both)
				}
				apitest.RequireAnswerAgain(t, caller.name+"'s repeated change while "+state.Name, first, change())
				apitest.WantAccess(t, caller.name+" changes another person's token while "+state.Name,
					send(as, http.MethodPatch, others(as), key("change-of-another", as), body), http.StatusNotFound, apicode.AgentTokenNotFound)
			}
		})
		written(revokes, func() {
			for as, caller := range callers {
				apitest.WantAccess(t, caller.name+" revokes another person's token while "+state.Name,
					send(as, http.MethodDelete, others(as), key("revoke-of-another", as), nil), http.StatusNotFound, apicode.AgentTokenNotFound)
			}
			for as, caller := range callers {
				revoke := func() *httptest.ResponseRecorder {
					return send(as, http.MethodDelete, apitest.AgentTokensPath+"/"+minted[as].ID, key("revoke", as), nil)
				}
				first := revoke()
				apitest.RequireTaken(t, caller.name+" revokes a token while "+state.Name, first, http.StatusNoContent)
				apitest.RequireAnswerAgain(t, caller.name+"'s repeated revoke while "+state.Name, first, revoke())
			}
		})
		for as, caller := range callers {
			if kept := apitest.CountRows(t, rig.Database, `select count(*) from agent_tokens where id = $1 and owner = $2 and scopes = $3
				and revoked_at is not null and revoked_by = $2`, minted[as].ID, caller.person, both); kept != 1 {
				t.Errorf("while %s, the token of %s isn't stored with its scopes as one that %s revoked", state.Name, caller.name, caller.person)
			}
			for what, answerKept := range map[string]bool{"mint": false, "change": true, "revoke": true} {
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2
					and committed_at is not null and (response is not null) = $3`, caller.person, key(what, as), answerKept); rows != 1 {
					t.Errorf("while %s, the key of the %s by %s isn't stored as committed with its answer kept: %t", state.Name, what, caller.name, answerKept)
				}
			}
		}
	})
}

func tokenOf(t *testing.T, handler http.Handler, person string) string {
	t.Helper()
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.AgentTokensPath, map[string]any{
		"name": "of " + person, "projects": []string{apitest.BrokerTestProject}, "scopes": []string{model.ScopePerson, model.ScopeApprove},
	}, person)
	apitest.RequireTaken(t, "mint a token of "+person, minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
}

// TestARevokeAtTheBrokerKeepsItsKeyOnTheServersOwnPool ends a sign-in and a machine login as steps of a named command, beside a
// request pool. Before the secrets broker hears of a step, the row of its key says that a write outside the database began,
// so a server that ends there doesn't let the repeat run as if nothing had happened. That row is written on the server's own
// pool, and neither handler asks the request pool anything.
func TestARevokeAtTheBrokerKeepsItsKeyOnTheServersOwnPool(t *testing.T) {
	t.Parallel()
	const full, limited = "alice", "carol@example.com"
	var heard atomic.Int32
	var began atomic.Bool
	var onArrival func()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard.Add(1)
		onArrival()
		if strings.HasPrefix(r.URL.Path, "/v1/person-signins/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"revoked","tokens_ended":1}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	testcleanup.Add(t, broker.Close)
	client := cipher.New(broker.URL, apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken))
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	beside := testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)
	tracer := &testserver.PoolTracer{}
	_, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Tracer: tracer,
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			deps.AgentSecrets = client
			return beside(mux, lifetime, deps)
		},
	})
	onArrival = func() {
		began.Store(apitest.CountRows(t, database, `select count(*) from request_keys where status is null and recovery ? '`+core.PointOutside+`'`) == 1)
	}
	for _, person := range []string{full, limited} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	routes := map[string]struct {
		path   string
		status int
	}{
		"DELETE /api/v2/me/signins/{id}":     {"/api/v2/me/signins/signin1", http.StatusOK},
		"DELETE /api/v2/machine-logins/{id}": {"/api/v2/machine-logins/cred1", http.StatusNoContent},
	}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	commands := 0
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		for name, route := range routes {
			handler := tracer.HandlersOf(t, served, roles.Load, name)
			for _, person := range []string{full, limited} {
				what := person + " at " + route.path + " while " + state.Name
				commands++
				command := fmt.Sprintf("command-%d", commands)
				send := func() *httptest.ResponseRecorder {
					return apitest.InvocationRequest(t, handler, http.MethodDelete, route.path, nil, person, command, strings.Repeat("a", 64), "revoke")
				}
				tracer.Take()
				heard.Store(0)
				began.Store(false)
				first := send()
				apitest.RequireTaken(t, what, first, route.status)
				if heard.Load() != 1 || !began.Load() {
					t.Errorf("%s: the broker heard %d calls, and the row of the key told of one before: %t", what, heard.Load(), began.Load())
				}
				noted := 0
				for _, statement := range tracer.Take() {
					if !statement.InHandler {
						continue
					}
					switch {
					case statement.OnRequests:
						t.Errorf("%s: the handler sent this on the request pool: %.200s", what, statement.SQL)
					case strings.HasPrefix(statement.SQL, "update request_keys set recovery"):
						noted++
					case !strings.HasPrefix(statement.SQL, "begin") && statement.SQL != "commit":
						t.Errorf("%s: the handler sent this beside the note of its key: %.200s", what, statement.SQL)
					}
				}
				if noted != 1 {
					t.Errorf("%s: the handler noted its write outside the database %d times, want once", what, noted)
				}
				apitest.RequireAnswerAgain(t, what+", repeated", first, send())
				if heard.Load() != 1 {
					t.Errorf("%s: the repeat asked the broker again", what)
				}
			}
		}
	})
}
