package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
)

type codedRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	Hint  string `json:"hint"`
}

func requireCodedRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) codedRefusal {
	t.Helper()
	var body codedRefusal
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != status || body.Code != code || body.Error == "" {
		t.Fatalf("%s: status=%d body=%s, want %d {code: %s, error}", what, response.Code, response.Body.String(), status, code)
	}
	return body
}

type failingSignIns struct{ *memoryPeopleStore }

func (failingSignIns) SignIn(context.Context, string, string, string) error {
	return errors.New("the people store is down")
}

type failingSessions struct{ *memorySessionStore }

func (failingSessions) EnsureSession(context.Context, string) (int64, error) {
	return 0, errors.New("the session store is down")
}

func (failingSessions) RevokeSessions(context.Context, string) error {
	return errors.New("the session store is down")
}

func (r *signInRig) rebuilt(t *testing.T, change func(*AppContextOptions)) http.Handler {
	t.Helper()
	options := r.options
	change(&options)
	ctx, err := BuildAppContext(withDocuments(t, options))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	standInEventLog(ctx, 0)
	handler, _ := New(ctx, api.Register, roles.All)
	return handler
}

func TestAuthAndOriginRefusalsCarryACode(t *testing.T) {
	t.Parallel()
	t.Run("a callback with an expired state", func(t *testing.T) {
		rig := newSignInRig(t, "")
		rig.issuer.SignInAs(personClaims(rigGroup))
		started := time.Now()
		authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		signed, ok := verifyOAuthState(testSigningKey, stateCookie.Value, started)
		if !ok {
			t.Fatalf("the start's state cookie %q does not verify", stateCookie.Value)
		}
		signed.Exp = time.Now().Add(-time.Second).Unix()
		expired, err := signOAuthState(testSigningKey, signed)
		if err != nil {
			t.Fatalf("sign the expired state: %v", err)
		}
		stateCookie.Value = expired
		requireCodedRefusal(t, "expired state", callbackOn(rig.handler, code, state, stateCookie), http.StatusBadRequest, apicode.AuthStateInvalid.ServerName())
	})

	t.Run("a callback with no state cookie", func(t *testing.T) {
		rig := newSignInRig(t, "")
		requireCodedRefusal(t, "no state cookie", callbackOn(rig.handler, "a-code", "a-state", nil), http.StatusBadRequest, apicode.AuthStateInvalid.ServerName())
	})

	t.Run("a callback missing its code and state", func(t *testing.T) {
		rig := newSignInRig(t, "")
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback", nil))
		requireCodedRefusal(t, "no code or state", response, http.StatusBadRequest, apicode.AuthParamsInvalid.ServerName())
	})

	t.Run("a code the issuer refuses", func(t *testing.T) {
		rig := newSignInRig(t, "")
		rig.issuer.SignInAs(personClaims(rigGroup))
		authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start")
		callback := callbackOn(rig.handler, "a-code-the-issuer-never-issued", authURL.Query().Get("state"), stateCookie)
		requireCodedRefusal(t, "refused exchange", callback, http.StatusBadGateway, apicode.SigninFailed.ServerName())
	})

	t.Run("a sign-in the people store cannot record", func(t *testing.T) {
		rig := newSignInRig(t, "")
		handler := rig.rebuilt(t, func(options *AppContextOptions) { options.People = failingSignIns{rig.people} })
		rig.issuer.SignInAs(personClaims(rigGroup))
		authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		requireCodedRefusal(t, "unrecorded sign-in", callbackOn(handler, code, state, stateCookie), http.StatusInternalServerError, apicode.SigninRecordFailed.ServerName())
	})

	t.Run("a sign-in whose session cannot be ensured", func(t *testing.T) {
		rig := newSignInRig(t, "")
		handler := rig.rebuilt(t, func(options *AppContextOptions) { options.Sessions = failingSessions{rig.sessions} })
		rig.issuer.SignInAs(personClaims(rigGroup))
		authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		requireCodedRefusal(t, "no session generation", callbackOn(handler, code, state, stateCookie), http.StatusInternalServerError, apicode.SessionFailed.ServerName())
	})

	t.Run("a logout whose sessions cannot be revoked", func(t *testing.T) {
		people := newMemoryPeople()
		if err := people.SignIn(context.Background(), "sami@d.example", "refresh-token", ""); err != nil {
			t.Fatalf("record sign-in: %v", err)
		}
		sessions := failingSessions{&memorySessionStore{generations: map[string]int64{"sami@d.example": 0}}}
		ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
			SigningKey: testSigningKey,
			People:     people,
			Sessions:   sessions,
			Identity:   identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
			Lifetime:   t.Context(),
		}))
		if err != nil {
			t.Fatalf("build context: %v", err)
		}
		standInEventLog(ctx, 0)
		handler, _ := New(ctx, api.Register, roles.All)
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("sami@d.example", 0, testSigningKey, true))
		if err != nil {
			t.Fatalf("parse session cookie: %v", err)
		}
		logout := httptest.NewRequest(http.MethodPost, "http://dispatch.test/auth/logout", nil)
		logout.Header.Set("Origin", "http://dispatch.test")
		logout.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, logout)
		requireCodedRefusal(t, "unrevoked logout", response, http.StatusInternalServerError, apicode.SessionFailed.ServerName())
	})

	t.Run("an anonymous whoami and logout", func(t *testing.T) {
		handler, _, _ := cookieRouter(t, "")
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			path := map[string]string{http.MethodGet: "/auth/whoami", http.MethodPost: "/auth/logout"}[method]
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, "http://dispatch.test"+path, nil))
			requireCodedRefusal(t, method+" "+path, response, http.StatusUnauthorized, "NO_IDENTITY")
		}
	})

	t.Run("a sign-in on a server with none configured", func(t *testing.T) {
		handler, _ := newTestRouter(t)
		for _, target := range []string{"/auth/start", "/auth/callback?code=c&state=s"} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+target, nil))
			requireCodedRefusal(t, target, response, http.StatusServiceUnavailable, "SIGNIN_UNCONFIGURED")
		}
	})

	t.Run("a cross-origin cookie write", func(t *testing.T) {
		handler, cookie, _ := cookieRouter(t, "https://dispatch.example")
		for _, path := range []string{"/auth/logout", "/api/v1/issues", "/api/v2/issues"} {
			request := httptest.NewRequest(http.MethodPost, "https://dispatch.example"+path, strings.NewReader(`{}`))
			request.AddCookie(cookie)
			request.Header.Set("Origin", "https://other.dispatch.example")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			requireCodedRefusal(t, "foreign-origin POST "+path, response, http.StatusForbidden, "ORIGIN_REFUSED")
		}
	})

	t.Run("an unknown path outside /api/v1", func(t *testing.T) {
		handler, _ := newTestRouter(t)
		const index = "GET /api/v2 lists every route"
		for _, test := range []struct{ path, code, hint string }{
			{"/api/v2/does-not-exist", "NO_ROUTE", index},
			{"/api/internal/does-not-exist", "NO_ROUTE", "GET /api/internal/openapi describes every call"},
			{"/v1/issues", "NOT_FOUND", index},
		} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+test.path, nil))
			body := requireCodedRefusal(t, "GET "+test.path, response, http.StatusNotFound, test.code)
			if body.Error != "no route for GET "+test.path || body.Hint != test.hint {
				t.Fatalf("GET %s: body=%s, want error %q and hint %q", test.path, response.Body.String(), "no route for GET "+test.path, test.hint)
			}
		}
	})
}

func TestABrowserCheckWithoutAnOriginIsRefused(t *testing.T) {
	t.Parallel()
	handler, cookie, _ := cookieRouter(t, "https://dispatch.example")
	answer := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "https://dispatch.example"+path,
			strings.NewReader(`{"command":"dispatch_issue_update","targets":{"issue":"ACME-1"},"policy":{"title":"Renamed"}}`))
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	check, write := answer("/api/v2/me/capability-checks"), answer("/api/v2/issues")
	requireCodedRefusal(t, "a browser's capability check without an Origin", check, http.StatusForbidden, "ORIGIN_REFUSED")
	if check.Code != write.Code || check.Body.String() != write.Body.String() {
		t.Fatalf("the check without an Origin answered %d %s, and a write without one %d %s; want the same refusal",
			check.Code, check.Body, write.Code, write.Body)
	}
}
