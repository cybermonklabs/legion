package envoy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
)

// The listener reads its issuer in the background from its start (oidc.LazyVerifier.Run) and the
// key set at the first token, so a call at a new pod's readiness can meet an identity_unchecked 503,
// which the client tries again (Client.do) inside its own window of 5 s.
func TestAFreshListenerAcceptsDispatchsIdentityTokenAtReadinessInsideItsWindow(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	client := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t)))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := client.ListInterests(ctx, "")
	took := time.Since(server.ReadyAt)
	t.Logf("the first identity call at readiness was accepted %s after /healthz first answered 200", took.Round(time.Millisecond))
	const readinessWindow = 60 * time.Second
	if ready := server.ReadyAt.Sub(server.StartedAt); ready >= readinessWindow {
		t.Fatalf("the listener's /healthz first answered 200 after %s, want it within %s:\n%s", ready, readinessWindow, server.Output())
	}
	if err != nil {
		t.Fatalf("Dispatch's first call at readiness = %v after %s, want it answered 200 on its identity token\n%s", err, took, server.Output())
	}
	if window := 5 * time.Second; took >= window {
		t.Fatalf("Dispatch's first call at readiness took %s, want it inside the client's window of %s", took, window)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/metrics", nil)
	if err != nil {
		t.Fatalf("build the /metrics request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	defer response.Body.Close()
	metrics, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of /metrics: %v", err)
	}
	if !strings.Contains(string(metrics), `envoy_listener_requests_total{credential="oidc",`) {
		t.Fatalf("/metrics counts no admission on the identity token:\n%s", metrics)
	}
}
