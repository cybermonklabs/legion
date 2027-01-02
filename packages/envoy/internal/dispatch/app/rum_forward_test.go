//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/deployment"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const (
	testRUMDispatchOrigin = "https://dispatch.example"
	testRUMPerson         = "rum-fixture@d.example"
)

func rumFixtureConfig(t *testing.T, capture *httptest.Server) *routes.RUMConfig {
	t.Helper()
	origin, err := url.Parse(capture.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &routes.RUMConfig{
		ApplicationID: "fixture-app",
		ClientToken:   "fixture-token",
		Site:          "us3.datadoghq.com",
		Env:           "fixture",
		IntakeOrigin:  *origin,
	}
}

func rumForwardTarget(target string) string {
	return "?ddforward=" + url.QueryEscape(target)
}

var (
	rumBatchBytes = int(deployment.RUMBatchLimit.Bytes)
	rumSigningKey = auth.SingleSigningKey("rum-signing-key")
)

func rumRouter(t *testing.T, change func(*routes.AppContextOptions)) http.Handler {
	t.Helper()
	return apptest.NewHandler(t, apptest.WithRouter(func(options *routes.AppContextOptions) {
		options.SigningKey = rumSigningKey
		change(options)
	}))
}

func atEachRUMForward(t *testing.T, test func(t *testing.T, forward string)) {
	for _, path := range []string{"/api/v2/rum/forward", "/api/internal/rum/forward"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			test(t, testRUMDispatchOrigin+path)
		})
	}
}

func requireRUMRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	ofTheForward := !slices.Contains([]string{apicode.OriginRefused.Name(), apicode.NoRoute.Name(), apicode.NoIdentity.Name()}, code)
	if stated := slices.ContainsFunc(deployment.ForwardRUM.Policy.Refusals, func(stated apicode.Refusal) bool { return stated.Code.Name() == code }); stated != ofTheForward {
		t.Errorf("%s: the operation states %s: %t, want %t", what, code, stated, ofTheForward)
	}
	var problem dispatchwire.Problem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil || response.Code != status ||
		problem.Type != dispatchwire.ProblemType(code) || problem.Status != status || response.Header().Get("Content-Type") != refusalform.ProblemContentType {
		t.Fatalf("%s: %d %s %s, want the problem of %s at %d", what, response.Code, response.Header().Get("Content-Type"), response.Body, code, status)
	}
	return response.Body.String()
}

type signIns struct{ generation atomic.Int64 }

func (s *signIns) EnsureSession(context.Context, string) (int64, error) {
	return s.generation.Load(), nil
}

func (s *signIns) CurrentSessionGeneration(context.Context, string) (int64, bool, error) {
	return s.generation.Load(), true, nil
}

func (s *signIns) RevokeSessions(context.Context, string) error {
	s.generation.Add(1)
	return nil
}

type cancelRUMBodyAtEOF struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body cancelRUMBodyAtEOF) Read(p []byte) (int, error) {
	n, err := body.ReadCloser.Read(p)
	if err == io.EOF {
		body.cancel()
	}
	return n, err
}

func TestRUMForwardKeepsOnlyIntakeRequest(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, keepsOnlyIntakeRequest)
}

func keepsOnlyIntakeRequest(t *testing.T, forward string) {
	type intakeRequest struct {
		method, uri, host string
		headers           http.Header
		body              []byte
		err               error
	}
	requests := make(chan intakeRequest, 1)
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		select {
		case requests <- intakeRequest{r.Method, r.RequestURI, r.Host, r.Header.Clone(), body, err}:
		default:
			t.Error("the intake received another request before the previous capture was checked")
			http.Error(w, "unexpected extra intake request", http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Intake-Only", "must not be relayed")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "must not be relayed")
	}))
	t.Cleanup(capture.Close)
	handler := rumRouter(t, func(options *routes.AppContextOptions) {
		options.RUM = rumFixtureConfig(t, capture)
		options.ServerURL = testRUMDispatchOrigin
	})

	const target = "/api/v2/rum?ddsource=browser&dd-api-key=fixture-token&dd-evp-origin-version=7.3.0%2bfixture&" +
		"dd-evp-origin=browser&dd-request-id=sample&application.id=fixture-app&batch_time=123&" +
		"_dd.api=fetch&_dd.retry_count=1&_dd.retry_after=503"
	pattern := []byte{0x00, 0x80, '\n', 0xff}
	for _, test := range []struct {
		name        string
		body        []byte
		cancelAtEOF bool
	}{
		{name: "raw body", body: pattern},
		{name: "body at the limit", body: bytes.Repeat(pattern, rumBatchBytes/len(pattern)+1)[:rumBatchBytes]},
		{name: "client disconnects after body", body: []byte("{\"type\":\"view\"}\n{\"type\":\"action\"}"), cancelAtEOF: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget(target)+
				"&ddforwardSubdomain=not-the-intake&ddsource=not-the-source", bytes.NewReader(test.body))
			if test.cancelAtEOF {
				ctx, cancel := context.WithCancel(req.Context())
				defer cancel()
				req = req.WithContext(ctx)
				req.Body = cancelRUMBodyAtEOF{ReadCloser: req.Body, cancel: cancel}
			}
			req.Header.Set("Origin", testRUMDispatchOrigin)
			req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
			req.Header.Set("User-Agent", "fixture-browser")
			private := []string{"Cookie", "Authorization", "X-Forwarded-For", "Forwarded", "X-Forwarded-Host", "X-Real-IP",
				identity.IAPAssertionHeader, "X-Goog-Authenticated-User-Email", "X-Arbitrary"}
			for _, header := range private {
				req.Header.Set(header, "fixture-private")
			}
			req.Header.Set(identity.UserHeader, testRUMPerson)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if test.cancelAtEOF && req.Context().Err() != context.Canceled {
				t.Error("the request context was not canceled at EOF")
			}
			if response.Code != http.StatusAccepted || response.Body.Len() != 0 || response.Header().Get("X-Intake-Only") != "" {
				t.Errorf("forward response = %d with %d body bytes, want only the intake's 202", response.Code, response.Body.Len())
			}
			select {
			case got := <-requests:
				if got.method != http.MethodPost || got.uri != target || got.host != strings.TrimPrefix(capture.URL, "http://") {
					t.Errorf("the capture received the wrong method, target or host")
				}
				if got.err != nil || !bytes.Equal(got.body, test.body) {
					t.Errorf("intake read %d bytes (%v), want the original %d bytes unchanged", len(got.body), got.err, len(test.body))
				}
				if got.headers.Get("Content-Type") != req.Header.Get("Content-Type") || got.headers.Get("User-Agent") == req.Header.Get("User-Agent") {
					t.Error("the forward must preserve the SDK's media type, not the browser user agent")
				}
				for _, header := range append(private, "Origin", identity.UserHeader) {
					if got.headers.Get(header) != "" {
						t.Errorf("intake received browser header %s", header)
					}
				}
			default:
				t.Fatal("the forward answered without contacting the intake")
			}
		})
	}
}

func TestRUMForwardRejectsWithoutContactingIntake(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, rejectsWithoutContactingIntake)
}

func rejectsWithoutContactingIntake(t *testing.T, forward string) {
	var calls atomic.Int32
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(capture.Close)
	handler := rumRouter(t, func(options *routes.AppContextOptions) {
		sessions := &signIns{}
		options.Sessions = sessions
		options.Identity = identity.CookieIdentity{SigningKey: rumSigningKey, Sessions: sessions}
		tokens, err := auth.ParseSharedAgentTokens("agent-token")
		if err != nil {
			t.Fatal(err)
		}
		options.AgentTokens = tokens
		options.RUM = rumFixtureConfig(t, capture)
		options.ServerURL = testRUMDispatchOrigin
	})
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(testRUMPerson, 0, rumSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	valid := rumForwardTarget("/api/v2/rum")
	oversized := make([]byte, rumBatchBytes+1)
	for _, test := range []struct {
		name, query, code                                  string
		status                                             int
		guest, bearer, crossOrigin, tooLarge, chunked, get bool
	}{
		{name: "no person", query: valid, code: "NO_IDENTITY", status: 401, guest: true},
		{name: "agent token only", query: valid, code: "NO_IDENTITY", status: 401, guest: true, bearer: true},
		{name: "foreign origin with cookie", query: valid, code: "ORIGIN_REFUSED", status: 403, crossOrigin: true},
		{name: "foreign origin with cookie and bearer", query: valid, code: "ORIGIN_REFUSED", status: 403, crossOrigin: true, bearer: true},
		{name: "not a POST", query: valid, code: "NO_ROUTE", status: 404, get: true},
		{name: "missing ddforward", code: "INVALID_QUERY", status: 400},
		{name: "duplicate ddforward", query: valid + "&ddforward=" + url.QueryEscape("/api/v2/rum"), code: "INVALID_QUERY", status: 400},
		{name: "malformed ddforward", query: "?ddforward=%XX", code: "INVALID_QUERY", status: 400},
		{name: "replay", query: rumForwardTarget("/api/v2/replay"), code: "INVALID_QUERY", status: 400},
		{name: "the forward itself", query: rumForwardTarget("/api/internal/rum/forward"), code: "INVALID_QUERY", status: 400},
		{name: "child endpoint", query: rumForwardTarget("/api/v2/rum/other"), code: "INVALID_QUERY", status: 400},
		{name: "absolute URL", query: rumForwardTarget(capture.URL + "/api/v2/rum"), code: "INVALID_QUERY", status: 400},
		{name: "network path with userinfo", query: rumForwardTarget("//user@" + strings.TrimPrefix(capture.URL, "http://") + "/api/v2/rum"), code: "INVALID_QUERY", status: 400},
		{name: "encoded path", query: rumForwardTarget("/api/v2/%72um"), code: "INVALID_QUERY", status: 400},
		{name: "fragment", query: rumForwardTarget("/api/v2/rum?ddsource=browser#"), code: "INVALID_QUERY", status: 400},
		{name: "over length limit", query: valid, code: "REQUEST_TOO_LARGE", status: 413, tooLarge: true},
		{name: "over limit with unknown length", query: valid, code: "REQUEST_TOO_LARGE", status: 413, tooLarge: true, chunked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			method := http.MethodPost
			if test.get {
				method = http.MethodGet
			}
			var body io.Reader
			if test.tooLarge {
				body = bytes.NewReader(oversized)
			}
			req := httptest.NewRequest(method, forward+test.query, body)
			if test.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			if !test.guest {
				req.AddCookie(cookie)
			}
			if test.bearer {
				req.Header.Set("Authorization", "Bearer agent-token")
			}
			origin := testRUMDispatchOrigin
			if test.crossOrigin {
				origin = "https://elsewhere.example"
			}
			req.Header.Set("Origin", origin)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			refusal := requireRUMRefusal(t, test.name, response, test.status, test.code)
			if test.tooLarge && !strings.Contains(refusal, strconv.Itoa(rumBatchBytes)) {
				t.Error("size refusal did not explain the body limit")
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("refused requests reached the intake %d times", n)
			}
		})
	}
}

// An address that reads a sign-in alone runs as the cookie's person, whatever token stands beside it, so a token
// takes none of these from the origin rule (enforceCookieOrigin).
func TestAWriteOfASignInAloneFromAnotherOriginIsRefusedBesideAToken(t *testing.T) {
	t.Parallel()
	handler := rumRouter(t, func(options *routes.AppContextOptions) { options.ServerURL = testRUMDispatchOrigin })
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(testRUMPerson, 0, rumSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, route := range apptest.Table(false) {
		if route.Method == http.MethodGet || !core.CallerKindFactsOf(route.Caller.Kind).SignInAlone {
			continue
		}
		asked++
		request := httptest.NewRequest(route.Method, testRUMDispatchOrigin+route.Pattern, nil)
		request.AddCookie(cookie)
		request.Header.Set("Authorization", "Bearer any-token")
		request.Header.Set("Origin", "https://elsewhere.example")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireRUMRefusal(t, route.Method+" "+route.Pattern, response, http.StatusForbidden, apicode.OriginRefused.Name())
	}
	if asked == 0 {
		t.Error("no write of the table reads a sign-in alone, so the test asked nothing")
	}
}

type meanwhile func()

func (happens meanwhile) Read([]byte) (int, error) {
	happens()
	return 0, io.EOF
}

// A forward judges its person once their body is in: one whose body ends after their sign-in did is
// refused and reaches no intake, and the same body as late under a live sign-in reaches it.
//
// Control: the person judged before the body alone is forwarded in both rows.
func TestRUMForwardJudgesItsPersonAfterItsBody(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, judgesItsPersonAfterItsBody)
}

func judgesItsPersonAfterItsBody(t *testing.T, forward string) {
	for _, row := range []struct {
		name            string
		ends            func(auth.SessionStore, auth.PeopleStore) error
		status, batches int
	}{
		{"signed in", nil, http.StatusAccepted, 1},
		{"signed out", func(sessions auth.SessionStore, _ auth.PeopleStore) error {
			return sessions.RevokeSessions(context.Background(), testRUMPerson)
		}, http.StatusUnauthorized, 0},
		{"membership ended", func(_ auth.SessionStore, people auth.PeopleStore) error {
			return people.End(context.Background(), testRUMPerson)
		}, http.StatusUnauthorized, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusAccepted)
			}))
			t.Cleanup(capture.Close)
			sessions := &signIns{}
			var people auth.PeopleStore
			handler := rumRouter(t, func(options *routes.AppContextOptions) {
				people = options.People
				if err := people.SignIn(t.Context(), testRUMPerson, "refresh-token", ""); err != nil {
					t.Fatal(err)
				}
				options.Sessions = sessions
				options.Identity = identity.CookieIdentity{SigningKey: rumSigningKey, Sessions: sessions, Membership: &identity.Membership{People: people}}
				options.RUM = rumFixtureConfig(t, capture)
				options.ServerURL = testRUMDispatchOrigin
			})
			cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(testRUMPerson, 0, rumSigningKey, false))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget("/api/v2/rum"), io.MultiReader(strings.NewReader(`{"type":"view"`), meanwhile(func() {
				if row.ends != nil {
					if err := row.ends(sessions, people); err != nil {
						t.Error(err)
					}
				}
			}), strings.NewReader("}")))
			request.Header.Set("Origin", testRUMDispatchOrigin)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != row.status || int(calls.Load()) != row.batches {
				t.Errorf("the forward: %d %s and %d requests at the intake, want %d and %d", response.Code, response.Body, calls.Load(), row.status, row.batches)
			}
			if named := response.Header().Values(callerheadertest.Header); (len(named) == 0) != (row.ends != nil) {
				t.Errorf("the forward's answer names the caller %v, want one only while the sign-in lives", named)
			}
		})
	}
}

// Dispatch keeps no record of a batch, so one that a browser sends again goes to the intake again, under
// one Idempotency-Key too.
func TestRUMForwardSendsARepeatedBatchAgain(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, func(t *testing.T, forward string) {
		var calls atomic.Int32
		capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusAccepted)
		}))
		t.Cleanup(capture.Close)
		handler := rumRouter(t, func(options *routes.AppContextOptions) { options.RUM = rumFixtureConfig(t, capture) })
		for sent := int32(1); sent <= 2; sent++ {
			request := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget("/api/v2/rum"), strings.NewReader("fixture"))
			request.Header.Set(identity.UserHeader, testRUMPerson)
			request.Header.Set("Idempotency-Key", "one-batch")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusAccepted || response.Body.Len() != 0 || calls.Load() != sent {
				t.Errorf("send %d of one batch: %d %s and %d requests at the intake, want 202 and %d", sent, response.Code, response.Body, calls.Load(), sent)
			}
		}
	})
}

func TestRUMForwardReturnsRedirectWithoutFollowingIt(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, returnsARedirectWithoutFollowingIt)
}

func returnsARedirectWithoutFollowingIt(t *testing.T, forward string) {
	var calls atomic.Int32
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/api/v2/rum" {
			w.Header().Set("Location", "/other")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(capture.Close)
	handler := rumRouter(t, func(options *routes.AppContextOptions) {
		options.RUM = rumFixtureConfig(t, capture)
	})
	req := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget("/api/v2/rum"), strings.NewReader("fixture"))
	req.Header.Set(identity.UserHeader, testRUMPerson)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusTemporaryRedirect || response.Header().Get("Location") != "" || response.Body.Len() != 0 || calls.Load() != 1 {
		t.Fatalf("got status %d and %q after %d intake calls; want 307 with no body, without redirecting the forward or browser", response.Code, response.Body.String(), calls.Load())
	}
}

func TestRUMForwardAnswersTheIntakesRefusalAsItsOwnProblem(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, answersTheIntakesRefusalAsItsOwnProblem)
}

func answersTheIntakesRefusalAsItsOwnProblem(t *testing.T, forward string) {
	const status, words = http.StatusServiceUnavailable, "the intake's own words"
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, words, status)
	}))
	t.Cleanup(capture.Close)
	handler := rumRouter(t, func(options *routes.AppContextOptions) {
		options.RUM = rumFixtureConfig(t, capture)
	})
	req := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget("/api/v2/rum"), strings.NewReader("fixture"))
	req.Header.Set(identity.UserHeader, testRUMPerson)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	requireRUMRefusal(t, "a batch the intake refuses", response, status, "RUM_INTAKE_REFUSED")
	if strings.Contains(response.Body.String(), words) {
		t.Errorf("the refusal repeats the intake's text: %s", response.Body)
	}
}

func TestRUMForwardIsDisabledWithoutSettings(t *testing.T) {
	t.Parallel()
	atEachRUMForward(t, isDisabledWithoutSettings)
}

func isDisabledWithoutSettings(t *testing.T, forward string) {
	handler := rumRouter(t, func(*routes.AppContextOptions) {})
	req := httptest.NewRequest(http.MethodPost, forward+rumForwardTarget("/api/v2/rum"), nil)
	req.Header.Set(identity.UserHeader, testRUMPerson)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	requireRUMRefusal(t, "no RUM settings", response, http.StatusServiceUnavailable, "RUM_DISABLED")
}
