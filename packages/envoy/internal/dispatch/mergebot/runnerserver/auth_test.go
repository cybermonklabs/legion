package runnerserver

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runnerAudience  = "https://merge-bot-runner-x86-64.dispatch.svc.cluster.local:8790"
	dispatchAccount = "system:serviceaccount:dispatch:dispatch"
)

// admission is admit in front of a stand-in for the API that answers 204, over a test issuer
// whose tokens it verifies for the runner's audience, with Dispatch's account listed.
type admission struct {
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	handler http.Handler
	reached atomic.Int32
}

func newAdmission(t *testing.T) *admission {
	t.Helper()
	issuer := oidctest.New(t)
	a := &admission{issuer: issuer, key: issuer.PublishKey(t, "runner-test-key")}
	verifier := oidc.NewLazyVerifier(issuer.URL(), runnerAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	a.handler = admit(verifier, []string{dispatchAccount}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	return a
}

func (a *admission) token(t *testing.T, subject, audience string) string {
	t.Helper()
	return a.issuer.Mint(t, a.key, a.issuer.Claims(subject, audience))
}

// send is the answer to a GET of /v1/health with that Authorization header, none for "".
func (a *admission) send(authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	answer := httptest.NewRecorder()
	a.handler.ServeHTTP(answer, req)
	return answer
}

// codeOf is the error code of an answer's body, "" for a body that is no refusal.
func codeOf(answer *httptest.ResponseRecorder) string {
	var refusal runner.APIError
	_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
	return refusal.Code
}

// A projected token of Dispatch's account, for the runner's audience, from the cluster's issuer
// reaches the API.
func TestAuthAdmitsDispatchsToken(t *testing.T) {
	t.Parallel()
	a := newAdmission(t)
	if answer := a.send("Bearer " + a.token(t, dispatchAccount, runnerAudience)); answer.Code != http.StatusNoContent || a.reached.Load() != 1 {
		t.Fatalf("Dispatch's token answered %d %s, and reached the API %d times; want 204 from the API", answer.Code, answer.Body.String(), a.reached.Load())
	}
}

// No token, a token of another audience, another account's token for the runner's audience, and
// a token the issuer did not sign each answer 401 and never reach the API.
func TestAuthRefusesACallerItDoesNotAdmit(t *testing.T) {
	t.Parallel()
	a := newAdmission(t)
	foreign := oidctest.NewKey(t, "runner-test-key")
	for name, authorization := range map[string]string{
		"no token":                                 "",
		"a bearer that is no token of an issuer":   "Bearer " + "not-a-jwt",
		"a token of another audience":              "Bearer " + a.token(t, dispatchAccount, "https://envoy-listener.envoy.svc.cluster.local"),
		"another account's token for the audience": "Bearer " + a.token(t, "system:serviceaccount:dispatch:merge-window", runnerAudience),
		"a token the issuer did not sign":          "Bearer " + a.issuer.Mint(t, foreign, a.issuer.Claims(dispatchAccount, runnerAudience)),
	} {
		answer := a.send(authorization)
		if answer.Code != http.StatusUnauthorized || codeOf(answer) != runner.CodeUnauthorized {
			t.Errorf("%s: answered %d %s, want 401 %s", name, answer.Code, answer.Body.String(), runner.CodeUnauthorized)
		}
	}
	if reached := a.reached.Load(); reached != 0 {
		t.Fatalf("a refused caller reached the API %d times", reached)
	}
}

// An issuer whose discovery cannot be read leaves the token unchecked: 503 with Retry-After, so
// the caller tries again, rather than a 401 that says its token was refused.
func TestAuthAnswers503WhenTheIssuerCannotBeRead(t *testing.T) {
	t.Parallel()
	a := newAdmission(t)
	token := a.token(t, dispatchAccount, runnerAudience)
	a.issuer.FailDiscovery(http.StatusInternalServerError)
	answer := a.send("Bearer " + token)
	if answer.Code != http.StatusServiceUnavailable || codeOf(answer) != runner.CodeIdentityUnchecked || answer.Header().Get("Retry-After") != "1" {
		t.Fatalf("a token of an issuer that cannot be read answered %d %s with Retry-After %q, want 503 %s with Retry-After 1",
			answer.Code, answer.Body.String(), answer.Header().Get("Retry-After"), runner.CodeIdentityUnchecked)
	}
	if reached := a.reached.Load(); reached != 0 {
		t.Fatalf("an unchecked caller reached the API %d times", reached)
	}
}

// A refusal logs why, and the account a verified token names, and never the token.
func TestAuthLogsTheReasonAndNeverTheToken(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	a := newAdmission(t)
	other := "system:serviceaccount:dispatch:merge-window"
	token := a.token(t, other, runnerAudience)
	if answer := a.send("Bearer " + token); answer.Code != http.StatusUnauthorized {
		t.Fatalf("another account's token answered %d, want 401", answer.Code)
	}
	if !strings.Contains(logs.String(), `"reason":"not_listed"`) || !strings.Contains(logs.String(), `"account":"`+other+`"`) {
		t.Fatalf("the refusal's log names no reason not_listed and account %s:\n%s", other, logs.String())
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("the refusal's log holds the token:\n%s", logs.String())
	}
}
