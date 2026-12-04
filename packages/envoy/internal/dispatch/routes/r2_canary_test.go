package routes

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

func TestASignInFailureAnswersAFixedMessage(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	const canary = "ghs_INFRA7638canary0123456789abcdef"
	const exchangeText = "issuer rejected the exchange"
	const callbackText = "issuer rejected the callback"
	const noTokenText = "issuer-only diagnostic"
	var exchangeMessage string
	for _, row := range []struct {
		name, code, upstream, wantMessage string
		status                            int
		callback                          func(*testing.T, *signInRig) *httptest.ResponseRecorder
	}{
		{
			name: "issuer callback parameters", status: http.StatusBadRequest, code: "AUTH_PARAMS_INVALID", upstream: callbackText,
			callback: func(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
				t.Helper()
				q := url.Values{"error": {"issuer_only_denial_" + canary}, "error_description": {callbackText + ": " + canary}}
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?"+q.Encode(), nil))
				return response
			},
		},
		{
			name: "issuer refused the exchange", status: http.StatusBadGateway, code: "SIGNIN_FAILED", upstream: exchangeText,
			callback: func(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
				t.Helper()
				rig.issuer.FailToken(http.StatusBadRequest, exchangeText+": "+canary)
				return rig.signIn(t, personClaims(rigGroup))
			},
		},
		{
			name: "issuer did not answer", status: http.StatusServiceUnavailable, code: "SIGNIN_UNAVAILABLE",
			wantMessage: "the sign-in issuer cannot be reached; try again in a minute",
			callback: func(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
				t.Helper()
				rig.issuer.DropToken()
				return rig.signIn(t, personClaims(rigGroup))
			},
		},
		{
			name: "issuer answered 200 with no token", status: http.StatusBadGateway, code: "SIGNIN_FAILED", upstream: noTokenText,
			callback: func(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
				t.Helper()
				return r2CallbackWithoutToken(t, rig, noTokenText+": "+canary)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSignInRig(t, "")
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			response := row.callback(t, rig)
			var answer struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("callback answered %d with non-JSON body %q: %v", response.Code, response.Body, err)
			}
			if response.Code != row.status || answer.Code != row.code || sessionCookie(response) != nil {
				t.Errorf("callback answered %d %s, want %d %s and no session", response.Code, response.Body, row.status, row.code)
			}
			if body := response.Body.String(); answer.Error == "" || strings.Contains(body, canary) ||
				strings.Contains(body, "issuer_only_denial_") || (row.upstream != "" && strings.Contains(body, row.upstream)) {
				t.Errorf("callback did not replace the issuer's message: %q", answer.Error)
			}
			if row.wantMessage != "" && answer.Error != row.wantMessage {
				t.Errorf("callback message = %q, want %q", answer.Error, row.wantMessage)
			}
			if row.code == "SIGNIN_FAILED" {
				if exchangeMessage == "" {
					exchangeMessage = answer.Error
				} else if answer.Error != exchangeMessage {
					t.Errorf("the two exchange failures answered different messages: %q and %q", exchangeMessage, answer.Error)
				}
			}
			if logs := logged.String(); strings.Contains(logs, canary) ||
				strings.Contains(logs, "issuer_only_denial_") || (row.upstream != "" && strings.Contains(logs, row.upstream)) {
				t.Errorf("callback logged the issuer's message: %s", logs)
			}
		})
	}
}

// This token endpoint answers a well-formed object with neither a token nor an OAuth error.
func r2CallbackWithoutToken(t *testing.T, rig *signInRig, message string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	issuer := httptest.NewServer(mux)
	t.Cleanup(issuer.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q,"token_endpoint_auth_methods_supported":["client_secret_post"]}`,
			issuer.URL, issuer.URL+"/authorize", issuer.URL+"/token", issuer.URL+"/keys")
	})
	var asked atomic.Bool
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		asked.Store(true)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"message":%q}`, message)
	})
	rig.options.SignIn = oidc.NewCodeFlow(issuer.URL, rigClientID, "dispatch-secret", "")
	handler := rig.process(t, rig.ctx.SigningKey)
	location, cookie := rig.startOn(t, handler, rig.ctx.SigningKey, "http://dispatch.test/auth/start")
	response := callbackOn(handler, "no-token", location.Query().Get("state"), cookie)
	if !asked.Load() {
		t.Fatal("Dispatch did not reach the issuer's token endpoint")
	}
	return response
}
