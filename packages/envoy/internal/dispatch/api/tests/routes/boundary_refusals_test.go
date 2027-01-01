//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

type identityThatFails struct{ fail func(context.Context) error }

func (i *identityThatFails) Login(r *http.Request) (string, error) { return "", i.fail(r.Context()) }

// TestTheBoundarysRefusalsHoldToTheDocument has one real route of /api/v2 panic and run past its
// read bound. The answer boundary writes both refusals, and each is the problem that the route's
// committed document declares. The access-log line names the code sent.
func TestTheBoundarysRefusalsHoldToTheDocument(t *testing.T) {
	t.Parallel()
	identity := &identityThatFails{}
	fake := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Identity: identity, Logger: logger})
	contract := testserver.NewTourContract(t)
	routes := api.OpenAPIRoutesForTest(core.ApiV2ForTest)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodGet && route.Pattern == "/api/v2/me"
	})
	if index < 0 {
		t.Fatal("the /api/v2 table has no GET /api/v2/me")
	}
	for _, refusal := range []struct {
		code    apicode.Code
		headers map[string]string
		fail    func(context.Context) error
	}{
		{apicode.InternalError, map[string]string{"Cache-Control": "no-store", "Retry-After": ""},
			func(context.Context) error { panic("the identity broke") }},
		{apicode.RequestTimeout, map[string]string{"Cache-Control": "no-store", "Retry-After": "1"},
			func(ctx context.Context) error {
				fake.Advance(20 * time.Second)
				<-ctx.Done()
				return context.Cause(ctx)
			}},
	} {
		t.Run(refusal.code.Name(), func(t *testing.T) {
			identity.fail = refusal.fail
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/me", nil)
			request.Header.Set("X-Dispatch-User", "alice")
			before := len(apitest.AccessLines(t, logged))
			answer := apitest.ReadOnClock(handler, fake, request)
			if got := answer.Header().Get("Content-Type"); answer.Code != refusal.code.Status() || got != apirefusal.ProblemContentType {
				t.Errorf("GET /api/v2/me answered %d as %q, want %d as %q: %s", answer.Code, got, refusal.code.Status(), apirefusal.ProblemContentType, answer.Body)
			}
			apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), "code="+refusal.code.Name())
			if got := answer.Header().Get("Content-Length"); got != strconv.Itoa(answer.Body.Len()) {
				t.Errorf("GET /api/v2/me answered Content-Length %q with %d bytes", got, answer.Body.Len())
			}
			for name, want := range refusal.headers {
				if got := answer.Header().Get(name); got != want {
					t.Errorf("GET /api/v2/me answered %s %q, want %q", name, got, want)
				}
			}
			contract.HoldRefusalAnswer(t, routes[index], answer, refusal.code)
		})
	}
}
