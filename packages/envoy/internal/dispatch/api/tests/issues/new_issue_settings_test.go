//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// A deployment that configured neither setting answers both empty, so the bar files an issue
// with no label and starts no conversation on it; one that configured both answers both.
func TestTheNewIssueSettingsReadAnswersWhatTheDeploymentConfigured(t *testing.T) {
	t.Parallel()
	bare := testserver.NewTestHandler(t)
	if read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, bare, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read.Label != "" || read.Session != "" {
		t.Fatalf("a deployment that configured neither = %+v, want both empty", read)
	}

	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{NewIssueLabel: "from-the-bar", NewIssueSession: "sess-1"})
	read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice"))
	if read.Label != "from-the-bar" || read.Session != "sess-1" {
		t.Fatalf("configured settings read = %+v, want the label and the session", read)
	}
}

// A session id that is no session id, and a label longer than one an issue may carry, refuse
// startup rather than being carried as configuration no issue can ever take.
// If this test fails because it is brittle, delete it.
func TestNewDepsRefusesNewIssueSettingsNoIssueCouldTake(t *testing.T) {
	t.Parallel()
	if _, err := api.NewDeps(api.DepsInput{NewIssueSession: "two words"}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_SESSION") {
		t.Fatalf("a session that is no session id = %v, want it named", err)
	}
	if _, err := api.NewDeps(api.DepsInput{NewIssueLabel: strings.Repeat("x", contracts.IssueLabelMax+1)}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_LABEL") {
		t.Fatalf("a label no issue may carry = %v, want it named", err)
	}
	deps, err := api.NewDeps(testserver.WithDocumentService(t, api.DepsInput{NewIssueLabel: " from-the-bar ", NewIssueSession: " sess-1 "}))
	if err != nil || deps.NewIssueLabel != "from-the-bar" || deps.NewIssueSession != "sess-1" {
		t.Fatalf("settings with blanks around them = %q, %q, %v; want them trimmed", deps.NewIssueLabel, deps.NewIssueSession, err)
	}
}

func TestNewIssueSettingsRefuseUnavailableDatabase(t *testing.T) {
	t.Parallel()
	s := &api.ServerForTest{Server: &core.Server{}}
	for _, tc := range []struct {
		name, method, body string
		handler            http.HandlerFunc
	}{
		{"read", http.MethodGet, "", api.ServerGetNewIssueSettingsFuncForTest(s)},
		{"write", http.MethodPut, `{"label":"intake","session":""}`, api.ServerPutNewIssueSettingsFuncForTest(s)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, "/api/v1/settings/new-issue", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})))
			if tc.method == http.MethodPut {
				request = api.WithDecodedV2ForTest(request, core.NewV2RequestForTest(core.V2RequestFieldsForTest{
					Body: issues.PutNewIssueSettingsInputForTest{Label: "intake", Session: ""}, BodyRead: true,
					Members: map[string]json.RawMessage{"label": []byte(`"intake"`), "session": []byte(`""`)},
				}))
			}
			answer := httptest.NewRecorder()
			tc.handler(answer, request)
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("%s: status=%d body=%s, want DATABASE_UNAVAILABLE", tc.name, answer.Code, answer.Body.String())
			}
		})
	}
}

func TestSettingsWriteHandlersUseDecodedBody(t *testing.T) {
	t.Parallel()
	s := &api.ServerForTest{Server: &core.Server{}}
	for _, tc := range []struct {
		name    string
		body    any
		handler http.HandlerFunc
	}{
		{"new-issue", issues.PutNewIssueSettingsInputForTest{Label: "intake", Session: ""}, api.ServerPutNewIssueSettingsFuncForTest(s)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/api/v2/settings/test", strings.NewReader("not JSON"))
			request.Header.Set("Content-Type", "application/json")
			request.SetPathValue("key", "CORE")
			request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})))
			request = api.WithDecodedV2ForTest(request, core.NewV2RequestForTest(core.V2RequestFieldsForTest{
				Body: tc.body, BodyRead: true,
				Members: map[string]json.RawMessage{"label": []byte(`"intake"`), "session": []byte(`""`)},
			}))
			answer := httptest.NewRecorder()
			tc.handler(answer, request)
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("%s: status=%d body=%s, want decoded request to reach DATABASE_UNAVAILABLE", tc.name, answer.Code, answer.Body.String())
			}
		})
	}
}

func TestNewIssueSettingsWritesAreSharedAndValidateInput(t *testing.T) {
	t.Parallel()
	first, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{NewIssueLabel: "environment", NewIssueSession: "env-session"})
	second, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, NewIssueLabel: "environment", NewIssueSession: "env-session"})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		if got := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, second, http.MethodGet, path, nil, "alice")); got.Label != "environment" || got.Session != "env-session" {
			t.Fatalf("%s fallback: %+v", version, got)
		}
		response := apitest.DispatchRequest(t, first, http.MethodPut, path,
			map[string]any{"label": "written-" + version, "session": "session-2"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s write: %d %s", version, response.Code, response.Body.String())
		}
		got := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, second, http.MethodGet, path, nil, "alice"))
		if got.Label != "written-"+version || got.Session != "session-2" {
			t.Fatalf("%s second server read: %+v", version, got)
		}
		restarted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, NewIssueLabel: "different-environment", NewIssueSession: "other-session"})
		if read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, restarted, http.MethodGet, path, nil, "alice")); read != got {
			t.Fatalf("%s restarted server did not use stored values: %+v", version, read)
		}
		for _, bad := range []map[string]any{
			{"label": "x", "session": "not a session"},
			{"label": strings.Repeat("x", contracts.IssueLabelMax+1), "session": ""},
			{"label": "missing-session"},
			{"session": "session-2"},
			{"label": nil, "session": ""},
			{"label": "", "session": nil},
			{"Label": "x", "session": ""},
			{"label": "x", "Session": ""},
		} {
			refused := apitest.DispatchRequest(t, first, http.MethodPut, path, bad, "alice")
			if refused.Code != http.StatusBadRequest {
				t.Fatalf("%s invalid write: %d %s", version, refused.Code, refused.Body.String())
			}
			if read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read != got {
				t.Fatalf("%s refused write changed value: %+v", version, read)
			}
		}
		cleared := apitest.DispatchRequest(t, first, http.MethodPut, path, map[string]any{"label": "", "session": ""}, "alice")
		if cleared.Code != http.StatusOK {
			t.Fatalf("%s clear: %d %s", version, cleared.Code, cleared.Body.String())
		}
		if read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read.Label != "" || read.Session != "" {
			t.Fatalf("%s clear restored environment: %+v", version, read)
		}
		reset := apitest.DispatchRequest(t, first, http.MethodDelete, path, nil, "alice")
		if reset.Code != http.StatusNoContent {
			t.Fatalf("%s reset: %d %s", version, reset.Code, reset.Body.String())
		}
		if read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read.Label != "environment" || read.Session != "env-session" {
			t.Fatalf("%s reset did not restore environment: %+v", version, read)
		}
		if again := apitest.DispatchRequest(t, first, http.MethodDelete, path, nil, "alice"); again.Code != http.StatusNoContent {
			t.Fatalf("%s reset absent row: %d %s", version, again.Code, again.Body.String())
		}

		writer := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
		withoutActor := apitest.AgentRequest(t, first, http.MethodDelete, path, nil, writer)
		if code, _ := testserver.RefusalOf(t, withoutActor); withoutActor.Code != http.StatusBadRequest || code != "ACTOR_KIND" {
			t.Fatalf("%s reset without actor: %d %s", version, withoutActor.Code, withoutActor.Body.String())
		}
		withActor := apitest.AgentRequest(t, first, http.MethodDelete, path, map[string]any{"actor": map[string]string{"kind": "session", "id": "session-2"}}, writer)
		if withActor.Code != http.StatusNoContent {
			t.Fatalf("%s reset with actor: %d %s", version, withActor.Code, withActor.Body.String())
		}
	}
}

// A credential named for one project holds no settings scope, so the gate refuses it the
// deployment's new-issue defaults before the project check would: 403 OAUTH_SCOPE_REQUIRED naming
// settings, and nothing is written.
func TestNewIssueSettingsRefuseProjectScopedCredentials(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		before := apitest.DecodeBody[core.NewIssueSettingsForTest](t, rig.AsPerson(t, http.MethodGet, path, nil))
		response := rig.Send(t, apitest.ScopedToken, http.MethodPut, path, map[string]any{"label": "x", "session": ""})
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
			t.Fatalf("%s scoped write: %d %s", version, response.Code, response.Body.String())
		}
		deleted := rig.Send(t, apitest.ScopedToken, http.MethodDelete, path, nil)
		if code, _ := testserver.RefusalOf(t, deleted); deleted.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() {
			t.Fatalf("%s scoped delete: %d %s", version, deleted.Code, deleted.Body.String())
		}
		if after := apitest.DecodeBody[core.NewIssueSettingsForTest](t, rig.AsPerson(t, http.MethodGet, path, nil)); after != before {
			t.Fatalf("%s scoped writes changed the defaults from %+v to %+v", version, before, after)
		}
	}
}

func storedNewIssueSettings(t *testing.T, database *store.Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `
		select to_jsonb(s) || jsonb_build_object('xmin', s.xmin::text) from new_issue_settings s
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored new-issue settings: %v", err)
	}
	return stored
}

func TestAnEqualPutOfTheNewIssueSettingsWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	type record struct {
		UpdatedBy model.Actor `json:"updated_by"`
		UpdatedAt time.Time   `json:"updated_at"`
	}
	for _, version := range []string{"v1", "v2"} {
		put := func(login string) (string, record) {
			t.Helper()
			answer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/"+version+"/settings/new-issue",
				map[string]any{"label": "intake", "session": "session-2"}, login)
			apitest.RequireTaken(t, version+": save as "+login, answer, http.StatusOK)
			if got := apitest.DecodeBody[core.NewIssueSettingsForTest](t, answer); got.Label != "intake" || got.Session != "session-2" {
				t.Fatalf("%s: a save as %s answers %+v", version, login, got)
			}
			stored := storedNewIssueSettings(t, database)
			var row record
			if err := json.Unmarshal([]byte(stored), &row); err != nil {
				t.Fatalf("decode the stored settings %s: %v", stored, err)
			}
			return stored, row
		}
		stored, alices := put("alice")
		if again, _ := put("alice"); again != stored {
			t.Errorf("%s: alice's equal save leaves %s, want %s as before it", version, again, stored)
		}
		stored, bobs := put("bob")
		if bobs.UpdatedBy.ID != "bob" || !bobs.UpdatedAt.After(alices.UpdatedAt) {
			t.Errorf("%s: bob's save of alice's values is stored as %s, want it by bob and later than %s", version, stored, alices.UpdatedAt)
		}
		if again, _ := put("bob"); again != stored {
			t.Errorf("%s: bob's equal save leaves %s, want %s as before it", version, again, stored)
		}
	}
}

func TestNewIssueSettingsKeyedWritesSurviveLostAnswers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const path = "/api/v2/settings/new-issue"
	firstValue := map[string]any{"label": "first", "session": ""}
	laterValue := map[string]any{"label": "later", "session": ""}
	for _, tc := range []struct {
		method string
		body   any
		status int
	}{
		{http.MethodPut, firstValue, http.StatusOK},
		{http.MethodDelete, nil, http.StatusNoContent},
	} {
		t.Run(tc.method, func(t *testing.T) {
			if seeded := apitest.DispatchRequest(t, handler, http.MethodPut, path, firstValue, "alice"); seeded.Code != http.StatusOK {
				t.Fatalf("seed: %d %s", seeded.Code, seeded.Body.String())
			}
			key := "new-issue-" + tc.method
			first := apitest.KeyedRequest(t, handler, tc.method, path, tc.body, "alice", key)
			if first.Code != tc.status {
				t.Fatalf("first: %d %s", first.Code, first.Body.String())
			}
			if !apitest.CommittedAt(t, database, key) {
				t.Fatal("the setting write committed without marking its key")
			}
			apitest.LoseAnswer(t, database, key)
			if later := apitest.DispatchRequest(t, handler, http.MethodPut, path, laterValue, "alice"); later.Code != http.StatusOK {
				t.Fatalf("later write: %d %s", later.Code, later.Body.String())
			}
			again := apitest.KeyedRequest(t, handler, tc.method, path, tc.body, "alice", key)
			if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
				t.Fatalf("retry: %d %s, want KEY_COMMITTED", again.Code, again.Body.String())
			}
			read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
			if read.Label != "later" || read.Session != "" {
				t.Fatalf("retry changed later setting: %+v", read)
			}
		})
	}
}

func TestNewIssueSettingsWritesLogTheActor(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	handler, database := testserver.NewTestHandlerWithStore(t)
	writer := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
	logged := apitest.CaptureLog(t)
	for _, tc := range []struct {
		version, method, actorKind, actorID string
		bearer                              bool
	}{
		{"v1", http.MethodPut, "user", "alice", false},
		{"v1", http.MethodDelete, "user", "alice", false},
		{"v2", http.MethodPut, "session", "session-2", true},
		{"v2", http.MethodDelete, "session", "session-2", true},
	} {
		t.Run(tc.version+"/"+tc.method, func(t *testing.T) {
			body := map[string]any{"actor": map[string]string{"kind": "session", "id": "session-2"}}
			if tc.method == http.MethodPut {
				body["label"], body["session"] = "private-label", ""
			}
			before := len(apitest.AccessLines(t, logged))
			path := "/api/" + tc.version + "/settings/new-issue"
			var response *httptest.ResponseRecorder
			if tc.bearer {
				response = apitest.AgentRequest(t, handler, tc.method, path, body, writer)
			} else {
				response = apitest.DispatchRequest(t, handler, tc.method, path, body, "alice")
			}
			if response.Code != http.StatusOK && response.Code != http.StatusNoContent {
				t.Fatalf("write: %d %s", response.Code, response.Body.String())
			}
			line := apitest.OneAccessLogLine(t, logged, before)
			apitest.Carries(t, line, "method="+tc.method, "route="+path, "caller_kind="+tc.actorKind, "caller="+tc.actorID)
			if strings.Contains(line, "private-label") {
				t.Fatalf("audit log exposes the setting value: %q", line)
			}
		})
	}
}

func TestNewIssueSettingsIgnoreCaseVariantMembers(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{
			`{"label":"canonical","session":"","Label":"overridden","Session":"session-other"}`,
			`{"label":"canonical","session":"","Label":123,"Session":false}`,
		} {
			t.Run(version+"/"+body, func(t *testing.T) {
				path := "/api/" + version + "/settings/new-issue"
				request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("write: %d %s", response.Code, response.Body.String())
				}
				got := apitest.DecodeBody[core.NewIssueSettingsForTest](t, response)
				if got.Label != "canonical" || got.Session != "" {
					t.Fatalf("case-variant members changed canonical values: %+v", got)
				}
				read := apitest.DecodeBody[core.NewIssueSettingsForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
				if read != got {
					t.Fatalf("stored value = %+v, want %+v", read, got)
				}
			})
		}
	}
}

func TestNewIssueSettingsTypeErrorsNameTheMember(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		for _, tc := range []struct {
			member string
			body   map[string]any
		}{
			{"label", map[string]any{"label": 123, "session": ""}},
			{"session", map[string]any{"label": "x", "session": 123}},
			{"actor", map[string]any{"label": "x", "session": "", "actor": 123}},
		} {
			t.Run(version+"/"+tc.member, func(t *testing.T) {
				path := "/api/" + version + "/settings/new-issue"
				response := apitest.DispatchRequest(t, handler, http.MethodPut, path, tc.body, "alice")
				code, message := testserver.RefusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "INVALID_JSON" || !strings.Contains(message, tc.member+":") {
					t.Fatalf("response %d %s, want INVALID_JSON naming %s", response.Code, response.Body.String(), tc.member)
				}
			})
		}
	}
}
