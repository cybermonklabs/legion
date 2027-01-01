package routes

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func TestTheRUMForwardAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	var taken []string
	intakeStatus := http.StatusAccepted
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Errorf("the intake could not read its batch: %v", err)
		}
		taken = append(taken, req.Method+" "+req.RequestURI+" "+req.Header.Get("Content-Type")+" "+string(body))
		w.WriteHeader(intakeStatus)
	}))
	t.Cleanup(capture.Close)
	routerWith := func(configured *RUMConfig) http.Handler {
		handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
			sessions := &memorySessionStore{generations: map[string]int64{testRUMPerson: 0}}
			options.Sessions = sessions
			options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
			options.AgentTokens = sharedAgentTokens(t, "agent-token")
			options.RUM = configured
			options.ServerURL = testRUMDispatchOrigin
		})
		return handler
	}
	on, off := routerWith(rumFixtureConfig(t, capture)), routerWith(nil)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(testRUMPerson, 0, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	batch := []byte("{\"type\":\"view\"}\n{\"type\":\"action\"}")
	const target = "/api/v2/rum?ddsource=browser&batch_time=123"
	asThePublic := strings.NewReplacer("/api/internal/rum/forward", "/api/v2/rum/forward",
		"GET /api/internal/openapi describes every call", "GET /api/v2 lists every route")
	for _, sent := range []struct {
		name, method, query, origin, site, code string
		status, intake, batches                 int
		guest, bearer, unconfigured             bool
		body                                    []byte
	}{
		{name: "the page of a person", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, status: 202, batches: 1},
		{name: "the same batch again", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, status: 202, batches: 1},
		{name: "a page that sends no origin", query: rumForwardTarget(target), site: "same-origin", status: 202, batches: 1},
		{name: "nobody", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, guest: true, code: "NO_IDENTITY", status: 401},
		{name: "an agent's token alone", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, guest: true, bearer: true, code: "NO_IDENTITY", status: 401},
		{name: "another site", query: rumForwardTarget(target), origin: "https://elsewhere.example", code: "ORIGIN_REFUSED", status: 403},
		{name: "another site with a token", query: rumForwardTarget(target), origin: "https://elsewhere.example", bearer: true, code: "ORIGIN_REFUSED", status: 403},
		{name: "no origin with a token", query: rumForwardTarget(target), bearer: true, code: "ORIGIN_REFUSED", status: 403},
		{name: "no target", origin: testRUMDispatchOrigin, code: "INVALID_QUERY", status: 400},
		{name: "the forward as its own target", query: rumForwardTarget("/api/internal/rum/forward"), origin: testRUMDispatchOrigin, code: "INVALID_QUERY", status: 400},
		{name: "too long a batch", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, body: make([]byte, maxRUMBodyBytes+1), code: "REQUEST_TOO_LARGE", status: 413},
		{name: "another method", method: http.MethodGet, query: rumForwardTarget(target), origin: testRUMDispatchOrigin, code: "NO_ROUTE", status: 404},
		{name: "a batch that the intake refuses", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, intake: 403, code: "RUM_INTAKE_REFUSED", status: 403, batches: 1},
		{name: "a server with no RUM settings", query: rumForwardTarget(target), origin: testRUMDispatchOrigin, unconfigured: true, code: "RUM_DISABLED", status: 503},
	} {
		t.Run(sent.name, func(t *testing.T) {
			send := func(path string) (*httptest.ResponseRecorder, []string) {
				taken, intakeStatus = nil, max(sent.intake, http.StatusAccepted)
				method, body := http.MethodPost, batch
				if sent.method != "" {
					method = sent.method
				}
				if sent.body != nil {
					body = sent.body
				}
				req := httptest.NewRequest(method, testRUMDispatchOrigin+path+sent.query, bytes.NewReader(body))
				req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
				for header, value := range map[string]string{"Origin": sent.origin, "Sec-Fetch-Site": sent.site} {
					if value != "" {
						req.Header.Set(header, value)
					}
				}
				if !sent.guest {
					req.AddCookie(cookie)
				}
				if sent.bearer {
					req.Header.Set("Authorization", "Bearer agent-token")
				}
				response := httptest.NewRecorder()
				if sent.unconfigured {
					off.ServeHTTP(response, req)
				} else {
					on.ServeHTTP(response, req)
				}
				return response, taken
			}
			public, sentByPublic := send("/api/v2/rum/forward")
			internal, sentByInternal := send("/api/internal/rum/forward")
			if public.Code != sent.status || len(sentByPublic) != sent.batches {
				t.Errorf("the public address answered %d %s and sent %d batches, want %d and %d", public.Code, public.Body.String(), len(sentByPublic), sent.status, sent.batches)
			}
			if sent.code != "" {
				requireCodedRefusal(t, sent.name, public, sent.status, sent.code)
			}
			if got := asThePublic.Replace(internal.Body.String()); internal.Code != public.Code || got != public.Body.String() {
				t.Errorf("the internal address answered %d %s, want %d %s", internal.Code, internal.Body.String(), public.Code, public.Body.String())
			}
			for _, header := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
				if got, want := internal.Header().Values(header), public.Header().Values(header); !slices.Equal(got, want) {
					t.Errorf("the internal address answered %s %q, want %q", header, got, want)
				}
			}
			if !slices.Equal(sentByInternal, sentByPublic) {
				t.Errorf("the internal address sent the intake %q, want %q", sentByInternal, sentByPublic)
			}
		})
	}
}
