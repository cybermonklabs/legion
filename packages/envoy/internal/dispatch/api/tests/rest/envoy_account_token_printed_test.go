//go:build testhooks

package rest_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAPastedAccountTokenPrintsInNeitherTheAnswerNorTheLog(t *testing.T) {
	t.Parallel()
	const pasted = "madeUpEnvoyAccountToken0123456789abcdefXYZ"
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	testcleanup.Add(t, listener.Close)
	var logs logtest.Buffer
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithAccountTokenFile(pasted),
		envoy.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))}})

	response := httptest.NewRecorder()
	api.ServerSubscribersOfForTest(s, response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issues.IssueSubjectsForTest("", "TEST-1")...)
	body := response.Body.String()
	const why = "ENVOY_ACCOUNT_TOKEN_FILE names: its file cannot be read: it does not exist"
	const unanswered = `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}`
	if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != unanswered {
		t.Fatalf("a subscriber list on a pasted token = %d %s, want 503 %s", response.Code, body, unanswered)
	}
	if strings.Contains(body, why) || strings.Contains(body, "ENVOY_ACCOUNT_TOKEN_FILE") {
		t.Fatalf("the 503 answer %s holds the client's error", body)
	}
	if !strings.Contains(logs.String(), why) {
		t.Fatalf("the log holds no line saying %q:\n%s", why, logs.String())
	}
	for _, printed := range []struct{ where, text string }{{"the 503 answer", body}, {"the log", logs.String()}} {
		for i := 0; i+10 <= len(pasted); i++ {
			if strings.Contains(printed.text, pasted[i:i+10]) {
				t.Fatalf("%s holds %q of the pasted token:\n%s", printed.where, pasted[i:i+10], printed.text)
			}
		}
	}
	if got := asked.Load(); got != 0 {
		t.Fatalf("the listener was asked %d times, want none: no token could be presented", got)
	}
}
