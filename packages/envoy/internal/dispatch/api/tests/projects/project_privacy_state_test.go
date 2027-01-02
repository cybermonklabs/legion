//go:build testhooks

package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func privacyTestToken(t *testing.T, issuer *apitest.ServiceTokenIssuer, subject string) string {
	t.Helper()
	return issuer.Mint(t, issuer.Signing, issuer.Claims(subject, apitest.ServiceTokenAudience))
}

func privacyTestState(t *testing.T, response *httptest.ResponseRecorder, project, state string, revision int64) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: %d %s, want 200", project, response.Code, response.Body.String())
	}
	type answer struct {
		Project  string `json:"project"`
		State    string `json:"state"`
		Revision int64  `json:"revision"`
	}
	if got, want := apitest.DecodeBody[answer](t, response), (answer{project, state, revision}); got != want {
		t.Errorf("privacy state = %+v, want %+v", got, want)
	}
}

func TestThePrivacyStateAnswersOnlyListedStores(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	options := testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}, PrivacyStores: testserver.PrivacyTestStores(),
	}
	f := testserver.NewAccessFixture(t, options)
	f.Project(t, "PHASE")
	f.Project(t, "HIDDEN")
	f.MakePrivate(t, "HIDDEN")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	read := func(path, token string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Handler, http.MethodGet, path, nil, token)
	}
	privacyTestState(t, read("/api/v2/projects/PHASE/privacy-state", listed), "PHASE", "public", 0)
	testserver.SeedPrivacyPreparation(t, f, "PHASE", "preparing", 8)
	var switched int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select revision from project_privacy_preparations where project_key = 'HIDDEN'`).Scan(&switched); err != nil {
		t.Fatalf("read the switch that made HIDDEN private: %v", err)
	}
	broker := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	unlisted := privacyTestToken(t, issuer, "system:serviceaccount:stores:unlisted")
	mint := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "privacy state probe", "scopes": []string{model.ScopePerson}, "projects": []string{"PHASE"},
	}, apitest.AccessFull)
	apitest.WantAccess(t, "mint a person-scoped agent token", mint, http.StatusCreated, apicode.Code{})
	agent := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, mint).Token
	const prefix = "/api/v2/projects/"
	open := prefix + "PHASE/privacy-state"
	hidden := prefix + "HIDDEN/privacy-state"
	missing := prefix + "MISSING/privacy-state"
	privacyTestState(t, read(open, listed), "PHASE", "preparing", 8)
	privacyTestState(t, read(hidden, listed), "HIDDEN", "private", switched)
	apitest.WantAccess(t, "listed store reads an unknown project", read(missing, listed), http.StatusNotFound, apicode.ProjectNotFound)
	apitest.WantAccess(t, "access-account credential is not a store credential", read(open, broker), http.StatusUnauthorized, apicode.Unauthorized)
	apitest.WantAccess(t, "unlisted service credential cannot read privacy state", read(open, unlisted), http.StatusUnauthorized, apicode.Unauthorized)
	apitest.WantAccess(t, "listed store cannot read membership", read(prefix+"PHASE/membership", listed), http.StatusUnauthorized, apicode.Unauthorized)
	apitest.WantAccess(t, "access account can read membership", read(prefix+"PHASE/membership", broker), http.StatusOK, apicode.Code{})
	apitest.RequireRefused(t, f.Send(t, http.MethodGet, open, nil, apitest.AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	apitest.RequireRefused(t, read(open, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	for _, path := range []string{hidden, missing} {
		apitest.WantAccess(t, "person cannot see the project", f.Send(t, http.MethodGet, path, nil, apitest.AccessFull), http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, "agent cannot see the project", read(path, agent), http.StatusNotFound, apicode.ProjectNotFound)
	}
	for project, public := range map[string]string{"PHASE": open, "HIDDEN": hidden, "MISSING": missing} {
		for who, send := range map[string]func(path string) *httptest.ResponseRecorder{
			"a listed store":      func(path string) *httptest.ResponseRecorder { return read(path, listed) },
			"an unlisted service": func(path string) *httptest.ResponseRecorder { return read(path, unlisted) },
			"the access account":  func(path string) *httptest.ResponseRecorder { return read(path, broker) },
			"an agent":            func(path string) *httptest.ResponseRecorder { return read(path, agent) },
			"a full member": func(path string) *httptest.ResponseRecorder {
				return f.Send(t, http.MethodGet, path, nil, apitest.AccessFull)
			},
		} {
			want, got := send(public), send(core.InternalPrefix+"/projects/"+project+"/privacy")
			if got.Code != want.Code || got.Body.String() != want.Body.String() || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
				t.Errorf("%s reads %s's state at the internal address: %d %s, want the public address's answer %d %s",
					who, project, got.Code, got.Body.String(), want.Code, want.Body.String())
			}
		}
	}
	testserver.SeedPrivacyPreparation(t, f, "PHASE", "cancelled", 9)
	privacyTestState(t, read(open, listed), "PHASE", "public", 9)
	empty := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	empty.Project(t, "PHASE")
	apitest.WantAccess(t, "a service token with no configured store", apitest.AgentRequest(t, empty.Handler, http.MethodGet,
		"/api/v2/projects/PHASE/privacy-state", nil, listed), http.StatusUnauthorized, apicode.Unauthorized)

	t.Run("the access account reads when listed as a store", func(t *testing.T) {
		options.PrivacyStores = testserver.PrivacyTestStores()
		options.PrivacyStores[core.ServiceSubject{Subject: apitest.ServiceTokenSubject}] = "broker"
		control := testserver.NewAccessFixture(t, options)
		control.Project(t, "PHASE")
		testserver.SeedPrivacyPreparation(t, control, "PHASE", "preparing", 8)
		response := apitest.AgentRequest(t, control.Handler, http.MethodGet, "/api/v2/projects/PHASE/privacy-state", nil, broker)
		privacyTestState(t, response, "PHASE", "preparing", 8)
	})
}

func TestNoRouteWritesAPreparationBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), TestHooks: true, PrivacyStores: testserver.PrivacyTestStores(), Register: apptest.RegisterModules})
	f.Project(t, "TEST")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	read := func() *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/TEST/privacy-state", nil, listed)
	}
	privacyTestState(t, read(), "TEST", "public", 0)
	apitest.WantAccess(t, "owner's switch stays disabled", f.Send(t, http.MethodPut, "/api/v2/projects/TEST/access",
		map[string]any{"visibility": "private"}, apitest.AccessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
	seen := 0
	visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
	table := apptest.Table(true)
	for _, route := range core.RoutesAndEntries(table) {
		path := testserver.ReadOnlyProbePath(route.Pattern)
		asked := testserver.AtPublicAddress(t, table, route, path, testserver.RouteProbePayload(route))
		request := apitest.NewDispatchRequest(t, asked.Method, asked.Target, asked.Body, apitest.AccessOwner)
		ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
		f.Handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(ctx))
		cancel()
		visits.Add(route)
		seen++
		var count int
		if err := f.Database.Pool.QueryRow(context.Background(), `SELECT count(*) FROM project_privacy_preparations`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("after %s %s: %d preparations (%v), want zero", route.Method, path, count, err)
		}
	}
	if seen == 0 {
		t.Fatal("no mounted routes probed")
	}
	testserver.SeedPrivacyPreparation(t, f, "TEST", "preparing", 1)
	privacyTestState(t, read(), "TEST", "preparing", 1)
}
