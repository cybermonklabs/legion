// Package testtransport keeps the requests a test binary sends on http.DefaultTransport out of
// reach of every other test server's Close
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
//
// The package is not internal, so a package of any module that requires this one (such as the
// daemon module) installs the same guard.
package testtransport

import "net/http"

type shared struct{ http.RoundTripper }

// Install puts http.DefaultTransport under a type whose one method is RoundTrip. A TestMain calls
// it before m.Run. httptest.Server.Close closes the idle connections of http.DefaultTransport only
// when it has a CloseIdleConnections method (net/http/httptest's Server.Close), so after Install no
// test server's Close reaches a request on the default transport.
//
// The default transport is then no *http.Transport, which has two effects. Code that reads
// http.DefaultTransport as one after Install panics: the daemon module's internal/workspace
// bucketClient and k8s.io/apimachinery's util/net read it so in a package variable's initializer,
// which Go runs before TestMain, and cloud.google.com/go/auth reads it so when it loads a GDCH or
// an X.509 workload credential, which no test binary that calls Install does (the daemon module's
// cmd/legion and internal/daemon, this module's internal/cipher/oauth). And a client with a Timeout
// and no transport of its own times out through net/http's Request.Cancel path (net/http's
// knownRoundTripperImpl), so its error reads "net/http: request canceled (Client.Timeout exceeded
// ...)", not "context deadline exceeded (Client.Timeout exceeded ...)".
func Install() { http.DefaultTransport = shared{http.DefaultTransport} }
