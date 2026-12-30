//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func privacyTestRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || apitest.GateRefusalOf(response).Code != code {
		t.Errorf("privacy refusal = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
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
	for _, version := range []string{"/api/v1", "/api/v2"} {
		prefix := version + "/projects/"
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
		privacyTestRefusal(t, f.Send(t, http.MethodGet, open, nil, apitest.AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, read(open, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		body := map[string]any{"revision": 8, "held": "held"}
		for _, token := range []string{broker, unlisted} {
			apitest.WantAccess(t, "an unlisted service cannot acknowledge", apitest.AgentRequest(t, f.Handler, http.MethodPut, open+"/acks/archive", body, token),
				http.StatusUnauthorized, apicode.Unauthorized)
		}
		privacyTestRefusal(t, f.Send(t, http.MethodPut, open+"/acks/archive", body, apitest.AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, apitest.AgentRequest(t, f.Handler, http.MethodPut, open+"/acks/archive", body, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		for _, path := range []string{hidden, missing} {
			apitest.WantAccess(t, "person cannot see the project", f.Send(t, http.MethodGet, path, nil, apitest.AccessFull), http.StatusNotFound, apicode.ProjectNotFound)
			apitest.WantAccess(t, "agent cannot see the project", read(path, agent), http.StatusNotFound, apicode.ProjectNotFound)
			apitest.WantAccess(t, "person cannot acknowledge for an unseen project", f.Send(t, http.MethodPut, path+"/acks/archive", body, apitest.AccessFull),
				http.StatusNotFound, apicode.ProjectNotFound)
			apitest.WantAccess(t, "agent cannot acknowledge for an unseen project", apitest.AgentRequest(t, f.Handler, http.MethodPut, path+"/acks/archive", body, agent),
				http.StatusNotFound, apicode.ProjectNotFound)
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
		for _, version := range []string{"/api/v1", "/api/v2"} {
			response := apitest.AgentRequest(t, control.Handler, http.MethodGet, version+"/projects/PHASE/privacy-state", nil, broker)
			privacyTestState(t, response, "PHASE", "preparing", 8)
		}
	})
}

func TestAnAcknowledgementRecordsOnlyItsOwnStoreAtTheOpenRevision(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "OPEN")
	f.Project(t, "OTHER")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	ack := func(version, project, store, held string, revision int64) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Handler, http.MethodPut, version+"/projects/"+project+"/privacy-state/acks/"+store,
			map[string]any{"revision": revision, "held": held}, listed)
	}
	first := ack("/api/v2", "OPEN", "archive", "held", 8)
	if first.Code != http.StatusConflict {
		t.Fatalf("ack with no open preparation: %d %s, want 409", first.Code, first.Body.String())
	}
	const stale = "PRIVACY_REVISION_STALE"
	privacyTestRefusal(t, first, http.StatusConflict, stale)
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
	for _, version := range []string{"/api/v1", "/api/v2"} {
		privacyTestRefusal(t, ack(version, "OPEN", "transcripts", "held", 8), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, ack(version, "OPEN", "archive", "held", 7), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "OTHER", "archive", "held", 8), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "ABSENT", "archive", "held", 8), http.StatusConflict, stale)
		apitest.WantAccess(t, "an invalid hold is refused", ack(version, "OPEN", "archive", "unknown", 8), http.StatusBadRequest, apicode.InvalidBody)
	}
	wantRows(0)
	apitest.WantAccess(t, "v1 records the store's hold", ack("/api/v1", "OPEN", "archive", "held", 8), http.StatusOK, apicode.Code{})
	wantRows(1)
	apitest.WantAccess(t, "v2 records the same store's acknowledgement", ack("/api/v2", "OTHER", "archive", "none", 9), http.StatusOK, apicode.Code{})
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
	privacyTestRefusal(t, retry(), http.StatusConflict, stale)
	testserver.SeedPrivacyPreparation(t, f, "OTHER", "committed", 10)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		privacyTestRefusal(t, ack(version, "OPEN", "archive", "held", 9), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "OTHER", "archive", "held", 10), http.StatusConflict, stale)
	}
	wantRows(2)
}

func TestNoRouteWritesAPreparationBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), TestHooks: true, PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "TEST")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	read := func() *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/TEST/privacy-state", nil, listed)
	}
	privacyTestState(t, read(), "TEST", "public", 0)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		apitest.WantAccess(t, "owner's switch stays disabled", f.Send(t, http.MethodPut, version+"/projects/TEST/access",
			map[string]any{"visibility": "private"}, apitest.AccessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
	}
	seen := 0
	for _, route := range api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: f.Deps}))) {
		path := testserver.ReadOnlyProbePath(route.Pattern)
		if strings.HasSuffix(path, "/privacy-state/acks/x") {
			path = strings.TrimSuffix(path, "/x") + "/archive"
		}
		request := apitest.NewDispatchRequest(t, route.Method, path, testserver.RouteProbePayload(route), apitest.AccessOwner)
		ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
		f.Handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(ctx))
		cancel()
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

func TestAStoreAcknowledgesForAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "OPEN")
	f.Project(t, "HIDDEN")
	listed := privacyTestToken(t, issuer, apitest.PrivacyTestStoreSubject)
	acknowledge := func(project string, revision int64) {
		t.Helper()
		for version, held := range map[string]string{"/api/v1": "held", "/api/v2": "none"} {
			response := apitest.AgentRequest(t, f.Handler, http.MethodPut, version+"/projects/"+project+"/privacy-state/acks/archive",
				map[string]any{"revision": revision, "held": held}, listed)
			apitest.RequireTaken(t, "acknowledge "+project+" at "+version, response, http.StatusOK)
			var recorded string
			if err := f.Database.Pool.QueryRow(t.Context(), `
				select held from project_privacy_acks where project_key = $1 and revision = $2 and store = 'archive'
			`, project, revision).Scan(&recorded); err != nil || recorded != held {
				t.Errorf("%s's acknowledgement at %s is recorded as %q (%v), want %q", project, version, recorded, err, held)
			}
		}
	}
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "preparing", 8)
	acknowledge("OPEN", 8)

	f.MakePrivate(t, "HIDDEN")
	var switched int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select max(revision) from project_privacy_preparations where project_key = 'HIDDEN'`).Scan(&switched); err != nil {
		t.Fatalf("read the switch that made HIDDEN private: %v", err)
	}
	testserver.SeedPrivacyPreparation(t, f, "HIDDEN", "preparing", switched+1)
	acknowledge("HIDDEN", switched+1)
}
