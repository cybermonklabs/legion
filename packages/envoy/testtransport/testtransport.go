// Package testtransport keeps the requests a test binary sends on http.DefaultTransport out of
// reach of every other test server's Close
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
//
// The package is not internal, so a package of any module that requires this one (such as the
// daemon module) installs the same guard.
package testtransport

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type shared struct{ http.RoundTripper }

// Install puts http.DefaultTransport under a type whose one method is RoundTrip. A TestMain calls
// it before m.Run. httptest.Server.Close closes the idle connections of http.DefaultTransport only
// when it has a CloseIdleConnections method (net/http/httptest's Server.Close), so after Install no
// test server's Close reaches a request on the default transport (RequireCloseLeavesConnectionOpen).
//
// The default transport is then no *http.Transport, which has two effects. Code that reads
// http.DefaultTransport as one after Install panics: the daemon module's internal/workspace
// bucketClient and k8s.io/apimachinery's util/net read it so in a package variable's initializer,
// which Go runs before TestMain, and cloud.google.com/go/auth reads it so when it loads a GDCH or
// an X.509 workload credential, which no test binary that calls Install does (the daemon module's
// cmd/legion and internal/daemon, this module's internal/cipher/oauth). And a client with a Timeout
// and no transport of its own gets two causes set for the same instant, a context deadline and the
// Request.Cancel timer (net/http's setRequestCancel, for a transport knownRoundTripperImpl does not
// know), and the first to fire is the error. So its error can read "context deadline exceeded
// (Client.Timeout exceeded ...)" or "net/http: request canceled (Client.Timeout exceeded ...)", and
// the first can lack the parenthesis; errors.Is(err, context.DeadlineExceeded) holds for each.
func Install() { http.DefaultTransport = shared{http.DefaultTransport} }

// RequireCloseLeavesConnectionOpen fails t unless a request on http.DefaultTransport keeps its
// connection when another server of this process closes. httptest.Server.Close also closes the
// idle connections of http.DefaultTransport, and a request that is about to reuse one of them then
// fails with "http: CloseIdleConnections called". That instant is too short for a test to meet at
// will, so this holds what the failure needs: after another server's Close, the next request goes
// out on the connection the first one left open, not on a new one. Each answer is a 204, which has
// no body, so the connection is idle again before the request returns. Install is what keeps the
// connection open.
func RequireCloseLeavesConnectionOpen(t testing.TB) {
	t.Helper()
	var mu sync.Mutex
	var from []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		from = append(from, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	get := func() {
		t.Helper()
		response, err := http.DefaultClient.Get(server.URL)
		if err != nil {
			t.Fatalf("GET %s: %v", server.URL, err)
		}
		_ = response.Body.Close()
	}

	get()
	// Another test's server, as that test ends.
	httptest.NewServer(http.NotFoundHandler()).Close()
	get()

	mu.Lock()
	defer mu.Unlock()
	if len(from) != 2 || from[0] != from[1] {
		t.Fatalf("the two requests came from %v, want both from one connection: another server's Close closed the connection", from)
	}
}
