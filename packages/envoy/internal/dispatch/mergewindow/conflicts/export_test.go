package conflicts

import "testing"

// SetMaintainEvery makes each repository run a maintenance pass after every n comparisons until
// t ends. A test that calls it stays serial: maintainEvery is the package's.
func SetMaintainEvery(t testing.TB, n int64) {
	t.Helper()
	old := maintainEvery
	maintainEvery = n
	t.Cleanup(func() { maintainEvery = old })
}
