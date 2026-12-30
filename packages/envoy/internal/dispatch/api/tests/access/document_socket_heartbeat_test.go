//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func serverReadsAhead(ahead time.Duration) func(*apitest.DocumentSocketRigConfig) {
	return func(config *apitest.DocumentSocketRigConfig) { config.Ahead = ahead }
}

const poolMarkSocketPath = "/ws/doc/1d1d1d1d-0000-4000-8000-000000000001"

func TestASocketHeartbeatTakesAPoolMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	served := testserver.DirectServer(deps)
	held, release := poolguard.HoldsConnection(t.Context())
	defer release()
	requestContext, cancel := context.WithCancel(held)
	testcleanup.Add(t, cancel)
	checked := make(chan error, 1)
	handler := api.ServerWhileCallerResolvesForTest(served, func(check *http.Request) error {
		select {
		case checked <- poolguard.Check(check.Context()):
		default:
		}
		return nil
	}, nil, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(requestContext, http.MethodGet, poolMarkSocketPath, nil))
	first := opened.Add(deps.CredentialCheck)
	fake.AwaitArmedAt(t, "the socket's first check", first)
	fake.Set(first)
	if err := testwait.Receive(t, "the check to read its own pool mark", checked); err != nil {
		t.Fatalf("the check found its pool mark holding a connection (%v) while the request's mark held one: it shares the request's mark", err)
	}
}

func TestOnlyAnExpiredCredentialRotatesASocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"an expired credential", identity.ErrCredentialExpired, core.ErrCredentialExpiredForTest},
		{"no identity", identity.ErrNoIdentity, context.Canceled},
		{"the sign-in issuer down", identity.ErrSignInUnavailable, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
			served := testserver.DirectServer(deps)
			cause := make(chan error, 1)
			handler := api.ServerWhileCallerResolvesForTest(served, func(*http.Request) error { return tc.err }, nil, func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				cause <- context.Cause(r.Context())
			})
			go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws/live", nil))
			first := opened.Add(deps.CredentialCheck)
			fake.AwaitArmedAt(t, "the socket's first check", first)
			fake.Set(first)
			if got := testwait.Receive(t, "the check's refusal to end the socket's request, with its cause", cause); !errors.Is(got, tc.want) {
				t.Fatalf("the check's refusal %v cancelled the socket with %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
