package conflicts

import "testing"

// SetMaintainEvery makes each repository run a maintenance pass after every n fetches,
// comparisons and forward-merge answers until t ends. A test that calls it stays serial:
// maintainEvery is the package's.
func SetMaintainEvery(t testing.TB, n int64) {
	t.Helper()
	old := maintainEvery
	maintainEvery = n
	t.Cleanup(func() { maintainEvery = old })
}

// SetKeepFetchedRefs makes a maintenance pass keep n fetched refs until t ends. A test that calls
// it stays serial: keepFetchedRefs is the package's.
func SetKeepFetchedRefs(t testing.TB, n int) {
	t.Helper()
	old := keepFetchedRefs
	keepFetchedRefs = n
	t.Cleanup(func() { keepFetchedRefs = old })
}
