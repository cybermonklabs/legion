//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

// TestAWriteOnTheRequestPoolTakesOneCallMoreAtMost sends seven writes of what belongs to the caller through both forms of their
// routes, beside a request pool. On that pool the server first reads what the caller sees, which is one call. A step as the
// tables' owner shares a call with its statements, and so does the mark that the write committed.
func TestAWriteOnTheRequestPoolTakesOneCallMoreAtMost(t *testing.T) {
	t.Parallel()
	const person, tokens, devices = "alice", apitest.AgentTokensPath, apitest.PushSubscriptionsPath
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/person-signins/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"revoked","tokens_ended":1}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	testcleanup.Add(t, broker.Close)
	client := cipher.New(broker.URL, apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken))
	tracer, roles := &testserver.PoolTracer{}, &storetest.RequestRoles{}
	beside := testserver.BesideRequests(t, func() *storetest.RequestRoles { return roles }, storetest.RequestAsReleased, apptest.RegisterModules)
	_, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		PushPublicKey: apitest.PushTestPublicKey, Tracer: tracer,
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			deps.AgentSecrets = client
			return beside(mux, lifetime, deps)
		},
	})
	testserver.SeedMember(t, database, deps, person, "full", "")
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('CALLS', 'Calls', $1)`, person)
	token := ""
	writes := []struct {
		route, path string
		body        func(round int) any
		status      int
	}{
		{"POST " + tokens, tokens, func(round int) any {
			return map[string]any{"name": fmt.Sprintf("token %d", round), "projects": []string{"CALLS"}, "scopes": []string{model.ScopePerson}}
		}, http.StatusCreated},
		{"PATCH " + tokens + "/{id}", tokens + "/{id}", func(int) any {
			return map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
		}, http.StatusOK},
		{"DELETE " + tokens + "/{id}", tokens + "/{id}", nil, http.StatusNoContent},
		{"DELETE /api/v2/me/signins/{id}", "/api/v2/me/signins/signin1", nil, http.StatusOK},
		{"DELETE /api/v2/machine-logins/{id}", "/api/v2/machine-logins/cred1", nil, http.StatusNoContent},
		{"POST " + devices, devices, func(int) any { return apitest.PushTestBody(apitest.PushTestEndpoint, "Phone") }, http.StatusOK},
		{"DELETE " + devices + "/{id}", devices + "/" + apitest.PushTestEndpointID, nil, http.StatusNoContent},
	}
	type forms struct{ own, onRequests http.Handler }
	mounted := make([]forms, len(writes))
	for at, write := range writes {
		mounted[at].own, mounted[at].onRequests = testserver.BothForms(t, served, write.route)
	}
	round := 0
	send := func(form func(forms) http.Handler) []int64 {
		t.Helper()
		round++
		calls := make([]int64, len(writes))
		for at, write := range writes {
			var body any
			if write.body != nil {
				body = write.body(round)
			}
			request := apitest.NewDispatchRequest(t, strings.Fields(write.route)[0], strings.ReplaceAll(write.path, "{id}", token), body, person)
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("calls-%d-%d", round, at))
			request.Header.Set("Origin", apitest.TestServerURL)
			var answer *httptest.ResponseRecorder
			answer, calls[at] = tracer.CallsOf(form(mounted[at]), request)
			apitest.RequireTaken(t, write.route, answer, write.status)
			if at == 0 {
				token = apitest.DecodeBody[apitest.AgentTokenResponse](t, answer).ID
			}
		}
		return calls
	}
	own, onRequests := func(f forms) http.Handler { return f.own }, func(f forms) http.Handler { return f.onRequests }
	send(own)
	send(onRequests)
	before, now := send(own), send(onRequests)
	for at, write := range writes {
		t.Logf("%s takes %d calls on the server's own pool and %d on the request pool", write.route, before[at], now[at])
		if before[at] == 0 || now[at] > before[at]+1 {
			t.Errorf("%s takes %d calls on the request pool and %d on the server's own, want one more at most", write.route, now[at], before[at])
		}
	}
}
