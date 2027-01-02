//go:build testhooks

package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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
	for _, row := range []struct{ name, open, hidden, missing string }{
		{"public", open, hidden, missing},
		{"internal", "/api/internal/projects/PHASE/privacy", "/api/internal/projects/HIDDEN/privacy", "/api/internal/projects/MISSING/privacy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			privacyTestState(t, read(row.open, listed), "PHASE", "preparing", 8)
			privacyTestState(t, read(row.hidden, listed), "HIDDEN", "private", switched)
			apitest.WantAccess(t, "listed store reads an unknown project", read(row.missing, listed), http.StatusNotFound, apicode.ProjectNotFound)
			apitest.WantAccess(t, "access-account credential is refused", read(row.open, broker), http.StatusUnauthorized, apicode.Unauthorized)
			apitest.WantAccess(t, "unlisted service credential is refused", read(row.open, unlisted), http.StatusUnauthorized, apicode.Unauthorized)
		})
	}
	apitest.WantAccess(t, "listed store cannot read membership", read(prefix+"PHASE/membership", listed), http.StatusForbidden, apicode.AccessAccountRequired)
	apitest.WantAccess(t, "access account can read membership", read(prefix+"PHASE/membership", broker), http.StatusOK, apicode.Code{})
	apitest.RequireRefused(t, f.Send(t, http.MethodGet, open, nil, apitest.AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	apitest.RequireRefused(t, read(open, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	body := map[string]any{"revision": 8, "held": "held"}
	for _, token := range []string{broker, unlisted} {
		apitest.WantAccess(t, "an unlisted service cannot acknowledge",
			apitest.AgentRequest(t, f.Handler, http.MethodPut, open+"/acks/archive", body, token),
			http.StatusUnauthorized, apicode.Unauthorized)
	}
	apitest.RequireRefused(t, f.Send(t, http.MethodPut, open+"/acks/archive", body, apitest.AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	apitest.RequireRefused(t, apitest.AgentRequest(t, f.Handler, http.MethodPut, open+"/acks/archive", body, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	for _, path := range []string{hidden, missing} {
		apitest.WantAccess(t, "person cannot see the project", f.Send(t, http.MethodGet, path, nil, apitest.AccessFull), http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, "agent cannot see the project", read(path, agent), http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, "person cannot acknowledge for an unseen project", f.Send(t, http.MethodPut, path+"/acks/archive", body, apitest.AccessFull),
			http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, "agent cannot acknowledge for an unseen project", apitest.AgentRequest(t, f.Handler, http.MethodPut, path+"/acks/archive", body, agent),
			http.StatusNotFound, apicode.ProjectNotFound)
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

func TestAnAcknowledgementRecordsOnlyItsOwnStoreAtTheOpenRevision(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "OPEN")
	f.Project(t, "OTHER")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	ack := func(project, store, held string, revision int64) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Handler, http.MethodPut, "/api/v2/projects/"+project+"/privacy-state/acks/"+store,
			map[string]any{"revision": revision, "held": held}, listed)
	}
	first := ack("OPEN", "archive", "held", 8)
	if first.Code != http.StatusConflict {
		t.Fatalf("ack with no open preparation: %d %s, want 409", first.Code, first.Body.String())
	}
	const stale = "PRIVACY_REVISION_STALE"
	apitest.RequireRefused(t, first, http.StatusConflict, stale)
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "preparing", 8)
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "preparing", 7)
	testserver.SeedPrivacyPreparation(t, f, "OTHER", "preparing", 9)
	wantRows := func(count int) {
		t.Helper()
		var got int
		if err := f.Database.Pool.QueryRow(context.Background(), `SELECT count(*) FROM project_privacy_acks`).Scan(&got); err != nil || got != count {
			t.Fatalf("acknowledgements = %d (%v), want %d", got, err, count)
		}
	}
	apitest.RequireRefused(t, ack("OPEN", "transcripts", "held", 8), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
	apitest.RequireRefused(t, ack("OPEN", "archive", "held", 7), http.StatusConflict, stale)
	apitest.RequireRefused(t, ack("OTHER", "archive", "held", 8), http.StatusConflict, stale)
	apitest.RequireRefused(t, ack("ABSENT", "archive", "held", 8), http.StatusConflict, stale)
	apitest.WantAccess(t, "an invalid hold is refused", ack("OPEN", "archive", "unknown", 8), http.StatusBadRequest, apicode.InvalidBody)
	wantRows(0)
	apitest.WantAccess(t, "the store's hold is recorded", ack("OPEN", "archive", "held", 8), http.StatusOK, apicode.Code{})
	wantRows(1)
	apitest.WantAccess(t, "the same store's acknowledgement for another project is recorded", ack("OTHER", "archive", "none", 9), http.StatusOK, apicode.Code{})
	wantRows(2)
	var held string
	if err := f.Database.Pool.QueryRow(context.Background(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OPEN' AND revision = 8 AND store = 'archive'`).Scan(&held); err != nil || held != "held" {
		t.Errorf("OPEN revision 8 archive acknowledgement = %q (%v), want held", held, err)
	}
	if err := f.Database.Pool.QueryRow(context.Background(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OTHER' AND revision = 9 AND store = 'archive'`).Scan(&held); err != nil || held != "none" {
		t.Errorf("OTHER revision 9 archive acknowledgement = %q (%v), want none", held, err)
	}
	retry := func() *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/projects/OPEN/privacy-state/acks/archive",
			map[string]any{"revision": 8, "held": "held"}, "")
		request.Header.Set("Authorization", "Bearer "+listed)
		request.Header.Set("Idempotency-Key", "archive-revision-8")
		reply := httptest.NewRecorder()
		f.Handler.ServeHTTP(reply, request)
		return reply
	}
	apitest.WantAccess(t, "a repeat at the open revision", retry(), http.StatusOK, apicode.Code{})
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "cancelled", 9)
	privacyTestState(t, apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/OPEN/privacy-state", nil, listed), "OPEN", "public", 9)
	apitest.RequireRefused(t, retry(), http.StatusConflict, stale)
	testserver.SeedPrivacyPreparation(t, f, "OTHER", "committed", 10)
	apitest.RequireRefused(t, ack("OPEN", "archive", "held", 9), http.StatusConflict, stale)
	apitest.RequireRefused(t, ack("OTHER", "archive", "held", 10), http.StatusConflict, stale)
	wantRows(2)
}

func TestAnAcknowledgementAtEachAddressWritesTheStoresOneRecord(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "OPEN")
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "preparing", 8)
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	const public, internal = "/api/v2/projects/OPEN/privacy-state/acks/archive", "/api/internal/projects/OPEN/privacy/acks/archive"
	for _, sent := range []struct{ path, held string }{{public, "held"}, {internal, "none"}, {public, "held"}} {
		apitest.WantAccess(t, sent.held+" at "+sent.path, apitest.AgentRequest(t, f.Handler, http.MethodPut, sent.path,
			map[string]any{"revision": 8, "held": sent.held}, listed), http.StatusOK, apicode.Code{})
		var stored string
		if err := f.Database.Pool.QueryRow(t.Context(), `
			SELECT string_agg(held, ' ') FROM project_privacy_acks WHERE project_key = 'OPEN'`).Scan(&stored); err != nil || stored != sent.held {
			t.Errorf("after %s at %s the project's acknowledgements hold %q (%v), want one record that holds %s", sent.held, sent.path, stored, err, sent.held)
		}
	}
}

func TestTheInternalAcknowledgementAnswersAsThePublicOne(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{
		Oidc:           issuer.Verifier(t),
		AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}},
		PrivacyStores:  testserver.PrivacyTestStores(),
	})
	for _, row := range []struct {
		name, project, store, token string
		status                      int
		code                        apicode.Code
	}{
		{"unlisted account", "UNLISTED", "archive", privacyTestToken(t, issuer, "system:serviceaccount:stores:unlisted"), http.StatusUnauthorized, apicode.Unauthorized},
		{"access account", "ACCESS", "archive", issuer.MintMethod(t, apitest.ServiceTokenAudience), http.StatusUnauthorized, apicode.Unauthorized},
		{"another store", "OTHER", "transcripts", privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject), http.StatusForbidden, apicode.PrivacyStoreRequired},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.Project(t, row.project)
			const revision = 8
			testserver.SeedPrivacyPreparation(t, f, row.project, "preparing", revision)
			path := "/api/internal/projects/" + row.project + "/privacy/acks/" + row.store
			response := apitest.AgentRequest(t, f.Handler, http.MethodPut, path, map[string]any{"revision": revision, "held": "held"}, row.token)
			apitest.WantAccess(t, path, response, row.status, row.code)

			var count int
			if err := f.Database.Pool.QueryRow(t.Context(), `SELECT count(*) FROM project_privacy_acks WHERE project_key = $1`, row.project).Scan(&count); err != nil {
				t.Fatalf("read acknowledgements for %s: %v", row.project, err)
			}
			if count != 0 {
				t.Errorf("acknowledgements for %s = %d, want 0", row.project, count)
			}
		})
	}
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
		if strings.HasSuffix(path, "/privacy-state/acks/x") {
			path = strings.TrimSuffix(path, "/x") + "/archive"
		}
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
