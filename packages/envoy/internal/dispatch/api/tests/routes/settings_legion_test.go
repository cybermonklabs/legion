//go:build testhooks

package routes_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type legionSettingResponse struct {
	Project   string `json:"project"`
	StateURL  string `json:"state_url"`
	CreatedBy struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"created_by"`
	UpdatedAt string `json:"updated_at"`
}

// TestALegionSettingRoundTripsAndIsRemoved: a project that names no daemon reads null, a PUT names
// its daemon, the GET reads it with the actor that set it, a second PUT moves the URL and keeps
// that actor, and the DELETE removes it, leaving every other project's alone.
func TestALegionSettingRoundTripsAndIsRemoved(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.SeedLegionProjects(t, handler, "INFRA", "CORE")

	read := func(project string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/daemon", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s's daemon: status=%d body=%s", project, response.Code, response.Body.String())
		}
		return response
	}
	if none := strings.TrimSpace(read("INFRA").Body.String()); none != "null" {
		t.Fatalf("a project with no daemon read %s, want null", none)
	}

	written := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "http://legion-infra.invalid:8080/"}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("set INFRA's daemon: status=%d body=%s", written.Code, written.Body.String())
	}
	setting := apitest.DecodeBody[legionSettingResponse](t, written)
	if setting.StateURL != "http://legion-infra.invalid:8080" {
		t.Errorf("state_url = %q, want the trailing slash trimmed", setting.StateURL)
	}
	if setting.CreatedBy.Kind != "user" || setting.CreatedBy.ID != "alice" {
		t.Errorf("created_by = %+v, want the person who set it", setting.CreatedBy)
	}

	if moved := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "https://legion-infra.invalid"}, "bob"); moved.Code != http.StatusOK {
		t.Fatalf("move INFRA's daemon: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if again := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/legion/daemon",
		map[string]any{"state_url": "https://legion-core.invalid"}, "alice"); again.Code != http.StatusOK {
		t.Fatalf("set CORE's daemon: status=%d body=%s", again.Code, again.Body.String())
	}

	infra := apitest.DecodeBody[legionSettingResponse](t, read("INFRA"))
	if infra.Project != "INFRA" || infra.StateURL != "https://legion-infra.invalid" {
		t.Errorf("INFRA reads %+v, want its moved URL", infra)
	}
	if infra.CreatedBy.ID != "alice" {
		t.Errorf("INFRA's created_by = %q, want the actor that first set it", infra.CreatedBy.ID)
	}
	if core := apitest.DecodeBody[legionSettingResponse](t, read("CORE")); core.StateURL != "https://legion-core.invalid" {
		t.Errorf("CORE reads %+v, want its own URL", core)
	}

	removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("remove INFRA's daemon: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if again := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice"); again.Code != http.StatusNotFound {
		t.Errorf("removing it twice: status=%d body=%s, want 404", again.Code, again.Body.String())
	}
	if none := strings.TrimSpace(read("INFRA").Body.String()); none != "null" {
		t.Errorf("INFRA read %s after the delete, want null", none)
	}
	if core := apitest.DecodeBody[legionSettingResponse](t, read("CORE")); core.Project != "CORE" {
		t.Errorf("CORE reads %+v after INFRA's delete, want its daemon untouched", core)
	}
}

func TestLegionDaemonDeletePreservesSessionBoundLegacyBodies(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-session-bound-token"
	rig.Broker.Says(token, apitest.ConsentedToken(caller.Jkt, model.ScopePerson+" "+model.ScopeSettings))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	logged := apitest.CaptureLog(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/" + apitest.BrokerTestProject + "/legion/daemon"
		for _, tc := range []struct{ name, contentType, body string }{
			{"plain", "text/plain", "legacy payload"},
			{"actor string", "application/json", `{"actor":"legacy"}`},
			{"user actor", "application/json", `{"actor":{"kind":"user","id":"legacy"}}`},
			{"matching session", "application/json", `{"actor":{"kind":"session","id":"` + apitest.BrokerTestSession + `","origin":{"host":"forged-host"}}}`},
			{"matching session unknown length", "application/json", `{"actor":{"kind":"session","id":"` + apitest.BrokerTestSession + `"}}`},
			{"oversized legacy", "application/json", strings.Repeat("x", int(apiMoveCore.MaxJSONRequestBytesForTest)+1)},
			{"conflicting session", "application/json", `{"actor":{"kind":"session","id":"different-session"}}`},
			{"no actor", "application/json", `{"legacy":"value"}`},
			{"no body", "application/json", ""},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				written := rig.AsPerson(t, http.MethodPut, path, map[string]any{"state_url": "https://daemon.internal.example"})
				if written.Code != http.StatusOK {
					t.Fatalf("set: status=%d body=%s", written.Code, written.Body.String())
				}
				before := len(logged.String())
				request := caller.Presenting(t, http.MethodDelete, path, token, nil)
				request.Body = io.NopCloser(strings.NewReader(tc.body))
				request.ContentLength = int64(len(tc.body))
				if tc.name == "matching session unknown length" {
					request.ContentLength = -1
				}
				request.Header.Set("Content-Type", tc.contentType)
				answer := rig.Serve(request)
				if answer.Code != http.StatusNoContent {
					t.Fatalf("delete: status=%d body=%s", answer.Code, answer.Body.String())
				}
				log := logged.String()[before:]
				warnings := strings.Count(log, "ignored legacy daemon DELETE body")
				wantWarnings := 1
				if tc.body == "" || strings.HasPrefix(tc.name, "matching session") {
					wantWarnings = 0
				}
				if warnings != wantWarnings || !strings.Contains(log, "caller="+apitest.BrokerTestSession) || !strings.Contains(log, "caller_kind=session") {
					t.Fatalf("warning = %q, want %d warning(s) and the proved caller", log, wantWarnings)
				}
				if strings.Contains(log, "forged-host") || strings.Contains(log, "different-session") {
					t.Fatalf("legacy actor details leaked into log: %q", log)
				}
			})
		}
	}
}

func TestLegionDaemonDeleteReadsBearerActor(t *testing.T) {
	t.Parallel()
	server := &api.ServerForTest{Server: &apiMoveCore.Server{}}
	for _, tc := range []struct {
		name string
		body string
		code string
	}{
		{"missing actor", `{}`, "ACTOR_KIND"},
		{"session actor", `{"actor":{"kind":"session","id":"session-1"}}`, "INVALID_PROJECT"},
		{"unstorable actor", `{"actor":{"kind":"session","id":"bad\u0000id"}}`, "NUL_CHARACTER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("key", "bad")
			req = req.WithContext(context.WithValue(req.Context(), apiMoveCore.AdmittedCallerKeyForTest{}, *apiMoveCore.NewResolvedCallerForTest(apiMoveCore.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: apiMoveCore.ScopelessCredentialForTest}})))
			res := httptest.NewRecorder()
			api.ServerDeleteLegionSettingForTest(server, res, req)
			if res.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, res).Code != tc.code {
				t.Fatalf("status=%d body=%s, want 400 %s", res.Code, res.Body.String(), tc.code)
			}
		})
	}
}

func TestLegionDaemonDeleteUnboundBearerUsesBodyLimit(t *testing.T) {
	t.Parallel()
	server := &api.ServerForTest{Server: &apiMoveCore.Server{}}
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", strings.NewReader(strings.Repeat(" ", int(apiMoveCore.MaxJSONRequestBytesForTest)+1)))
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("key", "bad")
	request = request.WithContext(context.WithValue(request.Context(), apiMoveCore.AdmittedCallerKeyForTest{}, *apiMoveCore.NewResolvedCallerForTest(apiMoveCore.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: apiMoveCore.ScopelessCredentialForTest}})))
	answer := httptest.NewRecorder()
	api.ServerDeleteLegionSettingForTest(server, answer, request)
	if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
		t.Fatalf("status=%d body=%s, want REQUEST_TOO_LARGE", answer.Code, answer.Body.String())
	}
}

// Legacy DELETE bodies remain accepted; the warning identifies callers who need to update.
func TestLegionDaemonDeleteWarnsAndAcceptsNonJSONBodies(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	handler := testserver.NewTestHandler(t)
	apitest.SeedLegionProjects(t, handler, "CORE")
	logged := apitest.CaptureLog(t)
	for _, tc := range []struct {
		name, version, contentType, body string
		warning                          string
	}{
		{"plain text", "v1", "text/plain", "legacy payload", "legacy"},
		{"malformed JSON", "v2", "application/json", "{not-json", "legacy"},
		{"invalid actor", "v1", "application/json", `{"actor":"legacy"}`, "legacy"},
		{"unstorable actor", "v2", "application/json", `{"actor":{"kind":"session","id":"bad\u0000id"}}`, "legacy"},
		{"JSON without actor", "v2", "application/json", `{"legacy":"value"}`, "legacy"},
		{"no body", "v1", "application/json", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/" + tc.version + "/projects/CORE/legion/daemon"
			written := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, "alice")
			if written.Code != http.StatusOK {
				t.Fatalf("set daemon: status=%d body=%s", written.Code, written.Body.String())
			}
			before := len(logged.String())
			request := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", tc.contentType)
			request.Header.Set("X-Dispatch-User", "alice")
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusNoContent {
				t.Fatalf("delete with legacy body: status=%d body=%s", answer.Code, answer.Body.String())
			}
			log := logged.String()[before:]
			if tc.warning != "" && (!strings.Contains(log, "ignored "+tc.warning+" daemon DELETE body") || !strings.Contains(log, "caller=alice")) {
				t.Fatalf("warning = %q, want ignored %s and caller=alice", log, tc.warning)
			}
			if tc.warning == "" && strings.Contains(log, "daemon DELETE body") {
				t.Fatalf("empty body produced warning: %q", log)
			}
		})
	}
}

func TestLegionDaemonDeleteChunkedBodyWarningMatchesContent(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	handler := testserver.NewTestHandler(t)
	apitest.SeedLegionProjects(t, handler, "CORE")
	logged := apitest.CaptureLog(t)
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{"", "legacy"} {
			t.Run(version+"/"+body, func(t *testing.T) {
				path := "/api/" + version + "/projects/CORE/legion/daemon"
				written := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, "alice")
				if written.Code != http.StatusOK {
					t.Fatalf("set daemon: %d %s", written.Code, written.Body.String())
				}
				before := len(logged.String())
				request := httptest.NewRequest(http.MethodDelete, path, nil)
				request.Body = io.NopCloser(strings.NewReader(body))
				request.ContentLength = -1
				request.Header.Set("X-Dispatch-User", "alice")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				if answer.Code != http.StatusNoContent {
					t.Fatalf("delete: %d %s", answer.Code, answer.Body.String())
				}
				log := logged.String()[before:]
				if warned := strings.Contains(log, "ignored legacy daemon DELETE body"); warned != (body != "") {
					t.Fatalf("body %q warning=%t: %q", body, warned, log)
				}
			})
		}
	}
}

func TestLegionDaemonDeleteWarnsAndIgnoresInvalidLegacyActor(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	logged := apitest.CaptureLog(t)
	server := &api.ServerForTest{Server: &apiMoveCore.Server{}}
	for _, body := range []string{
		`{"actor":"legacy"}`,
		`{"actor":{"kind":"session","id":"bad\u0000id"}}`,
	} {
		before := len(logged.String())
		request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.SetPathValue("key", "bad")
		request = request.WithContext(context.WithValue(request.Context(), apiMoveCore.AdmittedCallerKeyForTest{}, *apiMoveCore.NewResolvedCallerForTest(apiMoveCore.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})))
		answer := httptest.NewRecorder()
		api.ServerDeleteLegionSettingForTest(server, answer, request)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
			t.Fatalf("legacy actor %s: status=%d body=%s, want it ignored before project validation", body, answer.Code, answer.Body.String())
		}
		log := logged.String()[before:]
		if !strings.Contains(log, "ignored legacy daemon DELETE body") || !strings.Contains(log, "caller=alice") {
			t.Fatalf("legacy actor warning = %q, want ignored actor and caller=alice", log)
		}
	}
}

type observedDeleteBody struct{ read bool }

func (body *observedDeleteBody) Read([]byte) (int, error) {
	body.read = true
	return 0, io.EOF
}

func (*observedDeleteBody) Close() error { return nil }

func TestLegionDaemonDeleteDoesNotReadPersonBody(t *testing.T) {
	t.Parallel()
	server := &api.ServerForTest{Server: &apiMoveCore.Server{}}
	for _, contentType := range []string{"text/plain", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			body := &observedDeleteBody{}
			request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", nil)
			request.Body, request.ContentLength = body, 1
			request.Header.Set("Content-Type", contentType)
			request.SetPathValue("key", "bad")
			request = request.WithContext(context.WithValue(request.Context(), apiMoveCore.AdmittedCallerKeyForTest{}, *apiMoveCore.NewResolvedCallerForTest(apiMoveCore.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})))
			answer := httptest.NewRecorder()
			api.ServerDeleteLegionSettingForTest(server, answer, request)
			if body.read {
				t.Fatal("DELETE read the person's legacy body")
			}
			if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
				t.Fatalf("status=%d body=%s, want the request to reach project validation", answer.Code, answer.Body.String())
			}
		})
	}
}

func TestLegionDaemonDeleteReadsBoundSessionBodyForWarning(t *testing.T) {
	t.Parallel()
	server := &api.ServerForTest{Server: &apiMoveCore.Server{}}
	body := &observedDeleteBody{}
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", nil)
	request.Body, request.ContentLength = body, 1
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("key", "bad")
	request = request.WithContext(context.WithValue(request.Context(), apiMoveCore.AdmittedCallerKeyForTest{}, *apiMoveCore.NewResolvedCallerForTest(apiMoveCore.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "proved", Credential: apiMoveCore.ScopelessCredentialForTest}})))
	answer := httptest.NewRecorder()
	api.ServerDeleteLegionSettingForTest(server, answer, request)
	if !body.read {
		t.Fatal("DELETE did not inspect the session-bound caller's body")
	}
	if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
		t.Fatalf("status=%d body=%s, want the request to reach project validation", answer.Code, answer.Body.String())
	}
}

// A bearer that proves no session, a personal token holding the settings scope alone, names its
// acting session in the DELETE's actor: one with none is 400 ACTOR_KIND and leaves the daemon set.
func TestLegionDaemonBearerRoundTripsThroughDatabase(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "CONFIG")
	token := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/CONFIG/legion/daemon"
			actor := map[string]string{"kind": "session", "id": "config-session"}
			written := apitest.AgentRequest(t, handler, http.MethodPut, path, map[string]any{
				"state_url": "https://daemon.internal.example", "actor": actor,
			}, token)
			if written.Code != http.StatusOK {
				t.Fatalf("set: status=%d body=%s", written.Code, written.Body.String())
			}
			refused := apitest.AgentRequest(t, handler, http.MethodDelete, path, map[string]any{}, token)
			if refused.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != "ACTOR_KIND" {
				t.Fatalf("delete without actor: status=%d body=%s", refused.Code, refused.Body.String())
			}
			still := apitest.AgentRequest(t, handler, http.MethodGet, path, nil, token)
			if still.Code != http.StatusOK || apitest.DecodeBody[legionSettingResponse](t, still).StateURL != "https://daemon.internal.example" {
				t.Fatalf("read after refused delete: status=%d body=%s", still.Code, still.Body.String())
			}
			removed := apitest.AgentRequest(t, handler, http.MethodDelete, path, map[string]any{"actor": actor}, token)
			if removed.Code != http.StatusNoContent {
				t.Fatalf("delete with actor: status=%d body=%s", removed.Code, removed.Body.String())
			}
			after := apitest.AgentRequest(t, handler, http.MethodGet, path, nil, token)
			if after.Code != http.StatusOK || strings.TrimSpace(after.Body.String()) != "null" {
				t.Fatalf("read after delete: status=%d body=%s", after.Code, after.Body.String())
			}
		})
	}
}

func TestSettingsPersonWritesRecordNamedSession(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CONFIG", "Config")
	token := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeSettings)
	actor := map[string]string{"kind": "session", "id": "config-session"}

	without := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/default-assignee",
		map[string]any{"assignee": "bob", "actor": actor}, token)
	if without.Code != http.StatusOK {
		t.Fatalf("default without query: status=%d body=%s", without.Code, without.Body.String())
	}
	var recorded string
	readSession := func(eventType string) string {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(actor->'act'->>'session', '') from events where project_key = 'CONFIG' and type = $1 order by id desc limit 1`, eventType).Scan(&recorded); err != nil {
			t.Fatalf("read %s actor: %v", eventType, err)
		}
		return recorded
	}
	if got := readSession("settings.project_default_assignee.updated"); got != "" {
		t.Fatalf("the body alone recorded session %q, want none", got)
	}
	with := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/default-assignee?session=config-session",
		map[string]any{"assignee": "alice", "actor": actor}, token)
	if with.Code != http.StatusOK {
		t.Fatalf("default with session: status=%d body=%s", with.Code, with.Body.String())
	}
	if got := readSession("settings.project_default_assignee.updated"); got != "config-session" {
		t.Fatalf("default actor session = %q, want config-session", got)
	}
	on := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/proven-sessions",
		map[string]any{"actor": actor}, token)
	if on.Code != http.StatusOK {
		t.Fatalf("turn on: status=%d body=%s", on.Code, on.Body.String())
	}
	off := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v1/projects/CONFIG/proven-sessions?session=config-session",
		map[string]any{"actor": actor}, token)
	if off.Code != http.StatusOK {
		t.Fatalf("turn off: status=%d body=%s", off.Code, off.Body.String())
	}
	if got := readSession("project.updated"); got != "config-session" {
		t.Fatalf("proven-sessions actor session = %q, want config-session", got)
	}
}

// TestAnUnknownProjectAndABadStateURLAreRefused: a setting names a project that exists, and a URL
// every call can be built from. The project is read as every project route reads its path, so a
// badly spelled key is 400 INVALID_PROJECT and an unknown project loadProject's 404
// PROJECT_NOT_FOUND, whichever of the three daemon routes is called.
func TestAnUnknownProjectAndABadStateURLAreRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")

	for _, refused := range []struct {
		project, code string
		status        int
	}{
		{"NOPE", "PROJECT_NOT_FOUND", http.StatusNotFound},
		{"infra", "INVALID_PROJECT", http.StatusBadRequest},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			var body any
			if method == http.MethodPut {
				body = map[string]any{"state_url": "https://legion.invalid"}
			}
			response := apitest.DispatchRequest(t, handler, method, "/api/v1/projects/"+refused.project+"/legion/daemon", body, "alice")
			if code, _ := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code {
				t.Errorf("a %s naming %q: status=%d body=%s, want %d %s",
					method, refused.project, response.Code, response.Body.String(), refused.status, refused.code)
			}
		}
	}

	for name, value := range map[string]string{
		"nothing":      "",
		"no scheme":    "legion.invalid:8080",
		"a path":       "https://legion.invalid/legion",
		"a query":      "https://legion.invalid?token=secret",
		"a credential": "https://user:pass@legion.invalid",
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
			map[string]any{"state_url": value}, "alice")
		if refused.Code != http.StatusBadRequest {
			t.Errorf("a state_url with %s: status=%d body=%s, want 400", name, refused.Code, refused.Body.String())
		}
	}
}

// TestALegionSettingIsRefusedToAProjectScopedToken: pointing Dispatch at a host is a write of a
// setting that belongs to the deployment, and a credential that names one project holds no settings
// scope, so both writes are refused 403 OAUTH_SCOPE_REQUIRED naming settings, though the path names
// that very project, and the project keeps naming no daemon.
func TestALegionSettingIsRefusedToAProjectScopedToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-may-not-point-dispatch-at-a-daemon"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	path := "/api/v1/projects/" + apitest.BrokerTestProject + "/legion/daemon"

	for _, write := range []struct {
		method string
		body   any
	}{
		{http.MethodPut, map[string]any{"state_url": "https://legion.invalid"}},
		{http.MethodDelete, nil},
	} {
		refused := rig.Serve(caller.Presenting(t, write.method, path, token, write.body))
		if refused.Code != http.StatusForbidden {
			t.Fatalf("%s %s under a project-scoped token: status=%d body=%s, want 403",
				write.method, path, refused.Code, refused.Body.String())
		}
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
		if refusal.Code != apicode.OAuthScopeRequired.V1Name() || refused.Header().Get("WWW-Authenticate") != apiMoveCore.InsufficientScopeChallengeForTest(model.ScopeSettings) {
			t.Errorf("%s %s refusal = %+v under %q, want %s naming settings", write.method, path, refusal,
				refused.Header().Get("WWW-Authenticate"), apicode.OAuthScopeRequired.V1Name())
		}
	}
	if read := rig.AsPerson(t, http.MethodGet, path, nil); read.Code != http.StatusOK || strings.TrimSpace(read.Body.String()) != "null" {
		t.Fatalf("read after the refused writes: status=%d body=%s, want null", read.Code, read.Body.String())
	}
}
