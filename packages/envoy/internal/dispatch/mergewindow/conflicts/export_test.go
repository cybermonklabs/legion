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

// sumRepos adds count over every repository h holds.
func sumRepos(h http.Handler, count func(*repository) int64) int64 {
	wh := h.(*handler)
	wh.reposMu.Lock()
	defer wh.reposMu.Unlock()
	var total int64
	for _, r := range wh.repos {
		total += count(r)
	}
	return total
}

// LandingMisses returns how many landings h computed across all repositories (excluding hits
// served from the per-repository kept-landing cache).
func LandingMisses(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.landings.misses.Load() })
}

// BeforeMisses returns how many step-2 base merges h computed across all repositories (excluding
// hits served from the per-repository kept-before cache).
func BeforeMisses(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.befores.misses.Load() })
}

// ShortCircuitHits returns how many questions h answered via the exact disjoint-path
// short-circuit across all repositories.
func ShortCircuitHits(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.shortCircuits.Load() })
}

// ParsedMergeResult exposes a parsed merge-tree --stdin record for unit tests.
type ParsedMergeResult struct {
	Tree       string
	Conflicted bool
	Paths      map[string]bool
	Marked     map[string]bool
	Stages     map[string][]string
}

// ParseMergeTreeFullStdin exposes parseMergeTreeFullStdin for unit tests.
func ParseMergeTreeFullStdin(out []byte, n int) ([]ParsedMergeResult, bool) {
	raw, ok := parseMergeTreeFullStdin(out, n)
	if !ok {
		return nil, false
	}
	if raw == nil {
		return nil, true
	}
	res := make([]ParsedMergeResult, len(raw))
	for i, r := range raw {
		res[i] = ParsedMergeResult{
			Tree:       r.tree,
			Conflicted: r.conflicted,
			Paths:      r.paths,
			Marked:     r.marked,
			Stages:     r.stages,
		}
	}
	return res, true
}
