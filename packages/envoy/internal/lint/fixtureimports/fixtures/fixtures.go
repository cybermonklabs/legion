// Package fixtures identifies shared test helpers whose ordinary-source imports fixtureimports forbids.
package fixtures

// TestOnly reports whether path names a registered shared test fixture package.
// Go cannot share _test.go files across packages; fixtureimports enforces this boundary instead.
func TestOnly(path string) bool {
	return path == "github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
}
