package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func seedLegionProjects(t *testing.T, handler http.Handler, keys ...string) {
	t.Helper()
	for _, key := range keys {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
		}
	}
}

// TestALegionSettingRoundTripsAndIsRemoved: a project that names no daemon reads null, a PUT names
// its daemon, the GET reads it with the actor that set it, a second PUT moves the URL and keeps
// that actor, and the DELETE removes it, leaving every other project's alone.
func TestALegionSettingRoundTripsAndIsRemoved(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "INFRA", "CORE")

	read := func(project string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/daemon", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s's daemon: status=%d body=%s", project, response.Code, response.Body.String())
		}
		return response
	}
	if none := strings.TrimSpace(read("INFRA").Body.String()); none != "null" {
		t.Fatalf("a project with no daemon read %s, want null", none)
	}

	written := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "http://legion-infra.internal:8080/"}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("set INFRA's daemon: status=%d body=%s", written.Code, written.Body.String())
	}
	setting := decodeBody[legionSettingResponse](t, written)
	if setting.StateURL != "http://legion-infra.internal:8080" {
		t.Errorf("state_url = %q, want the trailing slash trimmed", setting.StateURL)
	}
	if setting.CreatedBy.Kind != "user" || setting.CreatedBy.ID != "alice" {
		t.Errorf("created_by = %+v, want the person who set it", setting.CreatedBy)
	}

	if moved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "https://legion-infra.internal"}, "bob"); moved.Code != http.StatusOK {
		t.Fatalf("move INFRA's daemon: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if again := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/legion/daemon",
		map[string]any{"state_url": "https://legion-core.internal"}, "alice"); again.Code != http.StatusOK {
		t.Fatalf("set CORE's daemon: status=%d body=%s", again.Code, again.Body.String())
	}

	infra := decodeBody[legionSettingResponse](t, read("INFRA"))
	if infra.Project != "INFRA" || infra.StateURL != "https://legion-infra.internal" {
		t.Errorf("INFRA reads %+v, want its moved URL", infra)
	}
	if infra.CreatedBy.ID != "alice" {
		t.Errorf("INFRA's created_by = %q, want the actor that first set it", infra.CreatedBy.ID)
	}
	if core := decodeBody[legionSettingResponse](t, read("CORE")); core.StateURL != "https://legion-core.internal" {
		t.Errorf("CORE reads %+v, want its own URL", core)
	}

	removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("remove INFRA's daemon: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if again := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice"); again.Code != http.StatusNotFound {
		t.Errorf("removing it twice: status=%d body=%s, want 404", again.Code, again.Body.String())
	}
	if none := strings.TrimSpace(read("INFRA").Body.String()); none != "null" {
		t.Errorf("INFRA read %s after the delete, want null", none)
	}
	if core := decodeBody[legionSettingResponse](t, read("CORE")); core.Project != "CORE" {
		t.Errorf("CORE reads %+v after INFRA's delete, want its daemon untouched", core)
	}
}

func TestLegionDaemonDeletePreservesSessionBoundLegacyBodies(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-session-bound-token"
	rig.broker.Says(token, consentedToken(caller.jkt, model.ScopePerson+" "+model.ScopeSettings))
	seedProject(t, rig, brokerTestProject, "Broker")
	logged := captureLog(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/" + brokerTestProject + "/legion/daemon"
		for _, tc := range []struct{ name, contentType, body string }{
			{"plain", "text/plain", "legacy payload"},
			{"actor string", "application/json", `{"actor":"legacy"}`},
			{"user actor", "application/json", `{"actor":{"kind":"user","id":"legacy"}}`},
			{"matching session", "application/json", `{"actor":{"kind":"session","id":"` + brokerTestSession + `","origin":{"host":"forged-host"}}}`},
			{"matching session unknown length", "application/json", `{"actor":{"kind":"session","id":"` + brokerTestSession + `"}}`},
			{"oversized legacy", "application/json", strings.Repeat("x", int(maxJSONRequestBytes)+1)},
			{"conflicting session", "application/json", `{"actor":{"kind":"session","id":"different-session"}}`},
			{"no actor", "application/json", `{"legacy":"value"}`},
			{"no body", "application/json", ""},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				written := rig.asPerson(t, http.MethodPut, path, map[string]any{"state_url": "https://daemon.internal.example"})
				if written.Code != http.StatusOK {
					t.Fatalf("set: status=%d body=%s", written.Code, written.Body.String())
				}
				before := len(logged.String())
				request := caller.presenting(t, http.MethodDelete, path, token, nil)
				request.Body = io.NopCloser(strings.NewReader(tc.body))
				request.ContentLength = int64(len(tc.body))
				if tc.name == "matching session unknown length" {
					request.ContentLength = -1
				}
				request.Header.Set("Content-Type", tc.contentType)
				answer := rig.serve(request)
				if answer.Code != http.StatusNoContent {
					t.Fatalf("delete: status=%d body=%s", answer.Code, answer.Body.String())
				}
				log := logged.String()[before:]
				warnings := strings.Count(log, "ignored legacy daemon DELETE body")
				wantWarnings := 1
				if tc.body == "" || strings.HasPrefix(tc.name, "matching session") {
					wantWarnings = 0
				}
				if warnings != wantWarnings || !strings.Contains(log, "caller="+brokerTestSession) || !strings.Contains(log, "caller_kind=session") {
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
	server := &server{}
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
			req = req.WithContext(context.WithValue(req.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: scopelessCredential}}))
			res := httptest.NewRecorder()
			server.deleteLegionSetting(res, req)
			if res.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, res).Code != tc.code {
				t.Fatalf("status=%d body=%s, want 400 %s", res.Code, res.Body.String(), tc.code)
			}
		})
	}
}

func TestLegionDaemonDeleteUnboundBearerUsesBodyLimit(t *testing.T) {
	t.Parallel()
	server := &server{}
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", strings.NewReader(strings.Repeat(" ", int(maxJSONRequestBytes)+1)))
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("key", "bad")
	request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: scopelessCredential}}))
	answer := httptest.NewRecorder()
	server.deleteLegionSetting(answer, request)
	if code := decodeBody[refusalAnswer](t, answer).Code; answer.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
		t.Fatalf("status=%d body=%s, want REQUEST_TOO_LARGE", answer.Code, answer.Body.String())
	}
}

// Legacy DELETE bodies remain accepted; the warning identifies callers who need to update.
func TestLegionDaemonDeleteWarnsAndAcceptsNonJSONBodies(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "CORE")
	logged := captureLog(t)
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
			written := dispatchRequest(t, handler, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, "alice")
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
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "CORE")
	logged := captureLog(t)
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{"", "legacy"} {
			t.Run(version+"/"+body, func(t *testing.T) {
				path := "/api/" + version + "/projects/CORE/legion/daemon"
				written := dispatchRequest(t, handler, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, "alice")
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
	logged := captureLog(t)
	server := &server{}
	for _, body := range []string{
		`{"actor":"legacy"}`,
		`{"actor":{"kind":"session","id":"bad\u0000id"}}`,
	} {
		before := len(logged.String())
		request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.SetPathValue("key", "bad")
		request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}, human: true}))
		answer := httptest.NewRecorder()
		server.deleteLegionSetting(answer, request)
		if code := decodeBody[refusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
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
	server := &server{}
	for _, contentType := range []string{"text/plain", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			body := &observedDeleteBody{}
			request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", nil)
			request.Body, request.ContentLength = body, 1
			request.Header.Set("Content-Type", contentType)
			request.SetPathValue("key", "bad")
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}, human: true}))
			answer := httptest.NewRecorder()
			server.deleteLegionSetting(answer, request)
			if body.read {
				t.Fatal("DELETE read the person's legacy body")
			}
			if code := decodeBody[refusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
				t.Fatalf("status=%d body=%s, want the request to reach project validation", answer.Code, answer.Body.String())
			}
		})
	}
}

func TestLegionDaemonDeleteReadsBoundSessionBodyForWarning(t *testing.T) {
	t.Parallel()
	server := &server{}
	body := &observedDeleteBody{}
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/bad/legion/daemon", nil)
	request.Body, request.ContentLength = body, 1
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("key", "bad")
	request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "session", ID: "proved", Credential: scopelessCredential}}))
	answer := httptest.NewRecorder()
	server.deleteLegionSetting(answer, request)
	if !body.read {
		t.Fatal("DELETE did not inspect the session-bound caller's body")
	}
	if code := decodeBody[refusalAnswer](t, answer).Code; answer.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
		t.Fatalf("status=%d body=%s, want the request to reach project validation", answer.Code, answer.Body.String())
	}
}

// A bearer that proves no session, a personal token holding the settings scope alone, names its
// acting session in the DELETE's actor: one with none is 400 ACTOR_KIND and leaves the daemon set.
func TestLegionDaemonBearerRoundTripsThroughDatabase(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "CONFIG")
	token := personalTokenHolding(t, database, model.ScopeSettings)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/CONFIG/legion/daemon"
			actor := map[string]string{"kind": "session", "id": "config-session"}
			written := agentRequest(t, handler, http.MethodPut, path, map[string]any{
				"state_url": "https://daemon.internal.example", "actor": actor,
			}, token)
			if written.Code != http.StatusOK {
				t.Fatalf("set: status=%d body=%s", written.Code, written.Body.String())
			}
			refused := agentRequest(t, handler, http.MethodDelete, path, map[string]any{}, token)
			if refused.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, refused).Code != "ACTOR_KIND" {
				t.Fatalf("delete without actor: status=%d body=%s", refused.Code, refused.Body.String())
			}
			still := agentRequest(t, handler, http.MethodGet, path, nil, token)
			if still.Code != http.StatusOK || decodeBody[legionSettingResponse](t, still).StateURL != "https://daemon.internal.example" {
				t.Fatalf("read after refused delete: status=%d body=%s", still.Code, still.Body.String())
			}
			removed := agentRequest(t, handler, http.MethodDelete, path, map[string]any{"actor": actor}, token)
			if removed.Code != http.StatusNoContent {
				t.Fatalf("delete with actor: status=%d body=%s", removed.Code, removed.Body.String())
			}
			after := agentRequest(t, handler, http.MethodGet, path, nil, token)
			if after.Code != http.StatusOK || strings.TrimSpace(after.Body.String()) != "null" {
				t.Fatalf("read after delete: status=%d body=%s", after.Code, after.Body.String())
			}
		})
	}
}

func TestSettingsPersonWritesRecordNamedSession(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createDefaultAssigneeProject(t, handler, "CONFIG", "Config")
	token := personalTokenHolding(t, database, model.ScopePerson, model.ScopeSettings)
	actor := map[string]string{"kind": "session", "id": "config-session"}

	without := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/default-assignee",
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
	with := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/default-assignee?session=config-session",
		map[string]any{"assignee": "alice", "actor": actor}, token)
	if with.Code != http.StatusOK {
		t.Fatalf("default with session: status=%d body=%s", with.Code, with.Body.String())
	}
	if got := readSession("settings.project_default_assignee.updated"); got != "config-session" {
		t.Fatalf("default actor session = %q, want config-session", got)
	}
	on := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CONFIG/proven-sessions",
		map[string]any{"actor": actor}, token)
	if on.Code != http.StatusOK {
		t.Fatalf("turn on: status=%d body=%s", on.Code, on.Body.String())
	}
	off := agentRequest(t, handler, http.MethodDelete, "/api/v1/projects/CONFIG/proven-sessions?session=config-session",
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
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "INFRA")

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
				body = map[string]any{"state_url": "https://legion.internal"}
			}
			response := dispatchRequest(t, handler, method, "/api/v1/projects/"+refused.project+"/legion/daemon", body, "alice")
			if code, _ := refusalOf(t, response); response.Code != refused.status || code != refused.code {
				t.Errorf("a %s naming %q: status=%d body=%s, want %d %s",
					method, refused.project, response.Code, response.Body.String(), refused.status, refused.code)
			}
		}
	}

	for name, value := range map[string]string{
		"nothing":      "",
		"no scheme":    "legion.internal:8080",
		"a path":       "https://legion.internal/legion",
		"a query":      "https://legion.internal?token=secret",
		"a credential": "https://user:pass@legion.internal",
	} {
		refused := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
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
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-that-may-not-point-dispatch-at-a-daemon"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedProject(t, rig, brokerTestProject, "Broker")
	path := "/api/v1/projects/" + brokerTestProject + "/legion/daemon"

	for _, write := range []struct {
		method string
		body   any
	}{
		{http.MethodPut, map[string]any{"state_url": "https://legion.internal"}},
		{http.MethodDelete, nil},
	} {
		refused := rig.serve(caller.presenting(t, write.method, path, token, write.body))
		if refused.Code != http.StatusForbidden {
			t.Fatalf("%s %s under a project-scoped token: status=%d body=%s, want 403",
				write.method, path, refused.Code, refused.Body.String())
		}
		refusal := decodeBody[refusalAnswer](t, refused)
		if refusal.Code != apicode.OAuthScopeRequired.V1Name() || refused.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
			t.Errorf("%s %s refusal = %+v under %q, want %s naming settings", write.method, path, refusal,
				refused.Header().Get("WWW-Authenticate"), apicode.OAuthScopeRequired.V1Name())
		}
	}
	if read := rig.asPerson(t, http.MethodGet, path, nil); read.Code != http.StatusOK || strings.TrimSpace(read.Body.String()) != "null" {
		t.Fatalf("read after the refused writes: status=%d body=%s, want null", read.Code, read.Body.String())
	}
}

func TestRestoredLegionMetadataRunsUnderActualRequestRowSecurity(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for _, project := range []string{brokerTestProject, privateTestProject} {
		issue := rig.issue(t, project, project+" restored metadata marker", nil)
		requireTaken(t, "name "+project+"'s daemon", rig.asPerson(t, http.MethodPut,
			"/api/v1/projects/"+project+"/legion/daemon",
			map[string]any{"state_url": "http://legion-" + strings.ToLower(project) + ".internal:13370"}), http.StatusOK)
		seedLegionObservation(t, rig.database, project, "", legion.FieldSettings, `{"marker":"project-level observation"}`, at)
		seedLegionObservation(t, rig.database, project, issue, legion.FieldPhase, `"implementing"`, at)
		seedLegionRead(t, rig.database, project, at, "")
		seedExec(t, rig.database, "keep the cursor that an event part belongs to", `
			insert into legion_event_cursors (project, state_url) values ($1, 'http://legion.invalid')`, project)
		seedExec(t, rig.database, "record an event part", `
			insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events)
			values ($1, 1, 1, 'restored-run', 'restored-state', $2, 2, '[]')`, project, at)
		requireTaken(t, "publish "+project+"'s design gates", rig.asPerson(t, http.MethodPut,
			"/api/v1/issues/"+issue+"/design-gates", map[string]any{
				"gates": []map[string]any{{"step": "spec", "artifact_id": project + "-gate-marker"}},
			}), http.StatusOK)
		seedExec(t, rig.database, "record an outage item", `
			insert into core_outage_items (project, item, assignee, dispatch_issue)
			values ($1, 1, $2, $3)`, project, brokerTestPerson, issue)
		seedExec(t, rig.database, "record an outage effect", `
			insert into core_outage_effects (project, item, effect, operation, subject, last_error)
			values ($1, 1, 1, 'join', $2, $3)`, project, issue, project+" outage marker")
		requireTaken(t, "mark "+project+"'s issue", rig.asPerson(t, http.MethodPut,
			"/api/v1/me/issues/"+issue+"/state", map[string]any{"pinned": true}), http.StatusOK)
	}
	rig.makePrivate(t)
	for _, table := range []struct{ name, project string }{
		{"legion_current", "project"},
		{"legion_event_cursors", "project"},
		{"legion_event_parts", "project"},
		{"legion_observations", "project"},
		{"legion_reads", "project"},
		{"legion_settings", "project"},
		{"design_gate_changes", "project_key"},
		{"design_gate_publications", "project_key"},
		{"design_gates", "project_key"},
		{"core_outage_items", "project"},
		{"core_outage_effects", "project"},
		{"user_issue_state", "project_key"},
	} {
		t.Run(table.name, func(t *testing.T) {
			for _, reader := range []struct {
				name   string
				viewer store.Viewer
				want   string
			}{
				{"visible project", store.Viewer{Open: true, Person: brokerTestPerson, Sees: []string{brokerTestProject}}, brokerTestProject},
				{"both projects", store.Viewer{Open: true, Person: brokerTestPerson, Sees: []string{brokerTestProject, privateTestProject}}, brokerTestProject + "," + privateTestProject},
				{"no viewer", store.Viewer{}, ""},
			} {
				ctx := store.WithViewer(t.Context(), reader.viewer)
				var role, projects string
				statement := `select current_user::text, coalesce(string_agg(distinct ` + table.project + `, ',' order by ` + table.project + `), '')
					from ` + table.name + ` where ` + table.project + ` = any($1::text[])`
				if err := rig.served.deps.Store.Pool.QueryRow(ctx, statement,
					[]string{brokerTestProject, privateTestProject}).Scan(&role, &projects); err != nil {
					t.Fatalf("%s raw read: %v", reader.name, err)
				}
				if role != store.RequestRole || projects != reader.want {
					t.Errorf("%s raw read: role=%q projects=%q, want %s %q", reader.name, role, projects, store.RequestRole, reader.want)
				}
			}
		})
	}
	for _, version := range []string{"v1", "v2"} {
		for _, project := range []string{brokerTestProject, privateTestProject} {
			path := "/api/" + version + "/projects/" + project + "/legion/daemon"
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "authorized daemon read", inside, http.StatusOK)
			if !strings.Contains(inside.Body.String(), "legion-"+strings.ToLower(project)+".internal") {
				t.Errorf("authorized daemon read lacks its marker: %s", inside.Body)
			}
		}
		path := "/api/" + version + "/projects/" + privateTestProject + "/legion/daemon"
		hidden := rig.send(t, scopedToken, http.MethodGet, path, nil)
		missing := rig.send(t, scopedToken, http.MethodGet,
			"/api/"+version+"/projects/"+missingProject+"/legion/daemon", nil)
		requireTaken(t, "hide daemon read", hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, privateTestProject, missingProject)
		query := "/legion/observations?from=2026-12-20T08:00:00Z&to=2026-12-20T10:00:00Z&issue="
		visible := rig.send(t, scopedToken, http.MethodGet,
			"/api/"+version+"/projects/"+brokerTestProject+query, nil)
		requireTaken(t, "read project-wide observation", visible, http.StatusOK)
		if !strings.Contains(visible.Body.String(), "project-level observation") || !strings.Contains(visible.Body.String(), `"issue":""`) {
			t.Errorf("project-wide observation was lost: %s", visible.Body)
		}
		hidden = rig.send(t, scopedToken, http.MethodGet,
			"/api/"+version+"/projects/"+privateTestProject+query, nil)
		missing = rig.send(t, scopedToken, http.MethodGet,
			"/api/"+version+"/projects/"+missingProject+query, nil)
		requireTaken(t, "hide project-wide observation", hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, privateTestProject, missingProject)
	}
}
