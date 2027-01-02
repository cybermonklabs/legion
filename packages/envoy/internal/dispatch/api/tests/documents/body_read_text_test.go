//go:build testhooks

package documents_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type bodyCutMidway struct {
	start   string
	started bool
	cause   error
}

func (b *bodyCutMidway) Read(p []byte) (int, error) {
	if !b.started {
		b.started = true
		return copy(p, b.start), nil
	}
	return 0, b.cause
}

func holdUnreadableBody(t *testing.T, logged *apitest.LogBuffer, handler http.Handler, request *http.Request, canary, operation string, fields ...string) {
	t.Helper()
	before := logged.Len()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var problem struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
		t.Fatalf("the refusal %s is no JSON: %v", response.Body.String(), err)
	}
	if response.Code != http.StatusBadRequest || problem.Code != apicode.RequestBodyUnreadable.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("answered %d %s under %q, want 400 REQUEST_BODY_UNREADABLE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if problem.Error != "could not read the request body" || problem.Detail != problem.Error {
		t.Errorf("the refusal reads %q (detail %q), want the fixed words could not read the request body", problem.Error, problem.Detail)
	}
	logs := logged.String()[before:]
	for _, leaked := range []string{canary, "10.0.0.7", "10.0.0.9", "connection reset"} {
		if strings.Contains(response.Body.String(), leaked) {
			t.Errorf("the refusal names %q of the failed read: %s", leaked, response.Body.String())
		}
		if strings.Contains(logs, leaked) {
			t.Errorf("the API's log names %q of the failed read: %s", leaked, logs)
		}
	}
	apitest.RequireConversionLog(t, logs, "", "dispatch: a request body could not be read", apicode.RequestBodyUnreadable.Name(), []string{operation}, fields...)
}

// A JSON body whose read fails partway is refused 400 REQUEST_BODY_UNREADABLE on a route in the
// problem form, in fixed words, as a problem. Neither the answer nor the API's log names the failed
// read's words, and the log records the code and the operation.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAProblemFormRouteRefusesAnUnreadableBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedBodyRead"
	logged := apitest.CaptureDebugLog(t)
	mux := http.NewServeMux()
	served := apptest.RegisterModules(mux, t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })

	request := httptest.NewRequest(http.MethodPost, "/api/v2/markdown-round-trips", &bodyCutMidway{
		start: `{"markdown":`, cause: errors.New("read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary),
	})
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	holdUnreadableBody(t, logged, mux, request, canary, "POST /api/v2/markdown-round-trips")
}

// A multipart upload whose body read fails partway, or whose body the client cuts short, is refused
// 400 REQUEST_BODY_UNREADABLE on a route in the problem form, in fixed words, as a problem, not as
// an invalid multipart body, wherever in the body the read ends.
// Neither the answer nor the API's log names the failed read's words, and the log records the code
// and the operation.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAProblemFormUploadRefusesAnInterruptedMultipartBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedUploadRead"
	logged := apitest.CaptureDebugLog(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "UPLD", "name": "Uploads",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	const boundary = "interrupted-upload"
	fields := "--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"name\"\r\n\r\nnotes.md\r\n" +
		"--" + boundary + "\r\n"
	for place, start := range map[string]string{
		"inside the name of a part's header":  "--" + boundary + "\r\nContent-Dispo",
		"inside the value of a part's header": fields + "Content-Disposition: form-data; na",
		"inside the file": fields + "Content-Disposition: form-data; name=\"file\"; filename=\"notes.md\"\r\n" +
			"Content-Type: text/markdown\r\n\r\n# Notes\n",
	} {
		for name, cause := range map[string]error{
			"the read fails":           errors.New("read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary),
			"the client cuts it short": io.ErrUnexpectedEOF,
		} {
			t.Run(name+" "+place, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, "/api/v2/projects/UPLD/artifacts", &bodyCutMidway{start: start, cause: cause})
				request.Header = apitest.AsUser("alice")
				request.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
				holdUnreadableBody(t, logged, handler, request, canary, "POST /api/v2/projects/{key}/artifacts")
			})
		}
	}
}

// A keyed write reads its whole body before its route does, and refuses one whose read fails
// partway in the same fixed words.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAKeyedProblemFormWriteRefusesAnUnreadableBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedKeyedRead"
	logged := apitest.CaptureDebugLog(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	request := httptest.NewRequest(http.MethodPost, "/api/v2/issues", &bodyCutMidway{
		start: `{"project":`, cause: errors.New("read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary),
	})
	request.Header = apitest.AsUser("alice")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.IdempotencyKeyHeader, "unreadable-body")
	holdUnreadableBody(t, logged, handler, request, canary, "POST /api/v2/issues")
}

// A write of the delivery settings or of a project's Legion daemon, and a Rewrite without a key, read
// their body in their handler. Each refuses one whose read fails in the same fixed words, whatever
// came before the failure. A write on /api/v1 keeps INVALID_JSON with the read's own words.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAHandlersOwnReadRefusesAnUnreadableBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedSettingsRead"
	logged := apitest.CaptureDebugLog(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CUTS", "name": "Cut bodies",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.CreateIssueAsk(t, handler, testserver.CreateTestIssue(t, handler, "TEST", "An issue with a question"), "Which store keeps the records?")
	cut := errors.New("read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary)
	const daemon = "/api/v2/projects/{key}/legion/daemon"
	for _, write := range []struct {
		method, route, reader string
		caller                http.Header
	}{
		{http.MethodPut, "/api/v2/settings/delivery", "/api/delivery/settings_delivery.go:", apitest.AsUser("alice")},
		{http.MethodPut, daemon, "/api/legion/settings_legion.go:", apitest.AsUser("alice")},
		{http.MethodDelete, daemon, "/api/legion/settings_legion.go:", apitest.WithBearer(testserver.PersonalTokenHolding(t, database, model.ScopeSettings))},
		{http.MethodPost, "/api/v2/asks/{id}/rewrites", "/asks/routes/rewriting.go:", apitest.AsUser("alice")},
	} {
		for place, start := range map[string]string{"inside its JSON": `{"actor":`, "after its JSON": `{} `, "behind a syntax error": `{] `} {
			t.Run(write.method+" "+write.route+" "+place, func(t *testing.T) {
				request := httptest.NewRequest(write.method, strings.NewReplacer("{key}", "CUTS", "{id}", ask).Replace(write.route), &bodyCutMidway{start: start, cause: cut})
				request.Header = write.caller.Clone()
				request.Header.Set("Content-Type", "application/json")
				holdUnreadableBody(t, logged, handler, request, canary, write.method+" "+write.route, write.reader)
			})
		}
	}
	t.Run("a write on /api/v1", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/projects", &bodyCutMidway{start: `{"key":`, cause: errors.New("connection reset by peer")})
		request.Header = apitest.AsUser("alice")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		const want = `{"code":"INVALID_JSON","error":"invalid JSON body: connection reset by peer"}` + "\n"
		if response.Code != http.StatusBadRequest || response.Body.String() != want {
			t.Errorf("answered %d %s, want 400 %s", response.Code, response.Body.String(), want)
		}
	})
}
