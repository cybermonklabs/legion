package githubtest

import (
	"net/http"
	"testing"
)

// HTTPClient is a client on a transport of t's own, for a test's App client
// (githubapp.WithHTTPClient(githubtest.HTTPClient(t))). On http.DefaultTransport, another
// parallel test's server Close (httptest.Server.Close) closes the connection a bodiless answer,
// such as an artifact's redirect or a dispatch's 204, has just put back in the idle pool, and the
// request fails with "CloseIdleConnections called"
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md). The transport
// is a clone of http.DefaultTransport, and t's cleanup closes its idle connections.
//
// It is an *http.Client, and not a githubapp.Option, because githubapp's own tests (package
// githubapp, client_test.go) import this package: an Option here would make this package import
// githubapp, and those tests an import cycle.
func HTTPClient(t testing.TB) *http.Client {
	t.Helper()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}
