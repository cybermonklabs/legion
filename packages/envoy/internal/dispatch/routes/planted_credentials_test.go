package routes

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

//nolint:paralleltest // it swaps the default logger and access output (logtest.SetDefault, accesslog.SetOutput).
func TestASignInFailureAnswersAFixedMessage(t *testing.T) {
	const canary = "ghs_PLANTED00canary0123456789abcdef"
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
			name: "issuer callback description under a registered code", status: http.StatusBadRequest, code: "AUTH_PARAMS_INVALID", upstream: callbackText,
			callback: func(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
				t.Helper()
				q := url.Values{"error": {"access_denied"}, "error_description": {callbackText + ": " + canary}}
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
				return callbackWithoutToken(t, rig, noTokenText+": "+canary)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSignInRig(t, "")
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			t.Cleanup(accesslog.SetOutput(&logged))
			response := row.callback(t, rig)
			answer := requireCodedRefusal(t, "callback", response, row.status, row.code)
			if sessionCookie(response) != nil {
				t.Errorf("callback answered %d %s, want no session", response.Code, response.Body)
			}
			if body := response.Body.String(); strings.Contains(body, canary) ||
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
	t.Run("GitHub link callback and exchange", func(t *testing.T) {
		github := &linkGitHub{refusal: canary}
		rig := newLinkCompletionRig(t, github)
		flow := rig.startAt(t, linkOrigin, rig.cookies)
		var logged logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
		t.Cleanup(accesslog.SetOutput(&logged))
		for _, refused := range []struct {
			name     string
			response *httptest.ResponseRecorder
			status   int
			code     string
		}{
			{
				"GitHub's error at the callback",
				rig.callback(url.Values{"error": {"issuer_only_denial_" + canary}, "error_description": {callbackText + ": " + canary}, "state": {flow.state}}),
				http.StatusBadRequest, apicode.GitHubLinkParamsInvalid.ServerName(),
			},
			{
				"GitHub's refusal of the code",
				rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state),
				http.StatusBadRequest, apicode.GitHubLinkRefused.ServerName(),
			},
		} {
			answer := requireCodedRefusal(t, refused.name, refused.response, refused.status, refused.code)
			if body := refused.response.Body.String(); strings.Contains(body, canary) || strings.Contains(body, "issuer_only_denial_") ||
				strings.Contains(body, callbackText) {
				t.Errorf("%s did not replace GitHub's message: %q", refused.name, answer.Error)
			}
		}
		if exchanges := github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 1 {
			t.Errorf("GitHub was asked for %d exchanges, want the completion's one", len(exchanges))
		}
		if logs := logged.String(); strings.Contains(logs, canary) || strings.Contains(logs, "issuer_only_denial_") ||
			strings.Contains(logs, callbackText) {
			t.Errorf("the GitHub link logged GitHub's message: %s", logs)
		}
	})
}

func callbackWithoutToken(t *testing.T, rig *signInRig, message string) *httptest.ResponseRecorder {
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
