package conflicts

import (
	"net/http"
	"testing"
)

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

// LandingMisses returns how many landings h computed across all repositories (excluding hits
// served from the per-repository kept-landing cache).
func LandingMisses(h http.Handler) int64 {
	wh := h.(*handler)
	wh.reposMu.Lock()
	defer wh.reposMu.Unlock()
	var total int64
	for _, r := range wh.repos {
		total += r.landings.misses.Load()
	}
	return total
}

// BeforeMisses returns how many step-2 base merges h computed across all repositories (excluding
// hits served from the per-repository kept-before cache).
func BeforeMisses(h http.Handler) int64 {
	wh := h.(*handler)
	wh.reposMu.Lock()
	defer wh.reposMu.Unlock()
	var total int64
	for _, r := range wh.repos {
		total += r.befores.misses.Load()
	}
	return total
}

// ParseMergeTreeStdin exposes parseMergeTreeStdin for unit tests.
var ParseMergeTreeStdin = parseMergeTreeStdin
