package conflicts

import (
	"context"
	"net/http"
	"sync"
	"testing"
)

// SetMaintainEvery makes each repository start a maintenance pass after every n fetches,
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

// PauseRepack makes each maintenance pass stop just before its repack, where it holds no lock,
// until release is called or t ends. A pass that stops sends on reached, when reached has room.
// A test that calls it stays serial: the pause is the package's.
func PauseRepack(t testing.TB) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := repackPause
	repackPause = func() {
		select {
		case stopped <- struct{}{}:
		default:
		}
		<-gate
	}
	t.Cleanup(func() {
		release()
		repackPause = old
	})
	return stopped, release
}

// PauseBaseMove makes each enterBase about to move a repository's base to base stop there, where
// it holds no lock, until release is called or t ends. A call that stops sends on reached, when
// reached has room. A test that calls it stays serial: the pause is the package's.
func PauseBaseMove(t testing.TB, base string) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := baseMovePause
	baseMovePause = func(to string) {
		if to != base {
			return
		}
		select {
		case stopped <- struct{}{}:
		default:
		}
		<-gate
	}
	t.Cleanup(func() {
		release()
		baseMovePause = old
	})
	return stopped, release
}

// EnterBase readies the base of the repository repo of h for a request at base, with ctx, as a
// request does once the clone holds its commits (enterBase).
func EnterBase(ctx context.Context, t testing.TB, h http.Handler, repo, base string) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.enterBase(ctx, base)
}

// RecordedBase answers the base whose results the repository repo of h keeps, "" before the
// first.
func RecordedBase(t testing.TB, h http.Handler, repo string) string {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	return r.recordedBase()
}

// CollectTrashInPlace runs a maintenance pass's trash collection on the repository repo of h as
// a pass that could make no trash directory runs it: with trash "", under the fetch lock
// (collectTrash).
func CollectTrashInPlace(t testing.TB, h http.Handler, repo string) error {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.fetch.Lock()
	defer r.fetch.Unlock()
	return r.collectTrash("")
}

// HoldObjectStore acquires the object-store read lock for repo on h (the same lock a running
// comparison holds) and returns an idempotent release function, also registered with t.Cleanup.
func HoldObjectStore(t testing.TB, h http.Handler, repo string) func() {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.objects.RLock()
	var once sync.Once
	release := func() { once.Do(r.objects.RUnlock) }
	t.Cleanup(release)
	return release
}

// RollCount exposes rollCount: how many of the lightest packs, of object counts sorted ascending,
// a maintenance pass rolls into one.
func RollCount(weights []int64) int { return rollCount(weights) }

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

// KeptLandingChange answers the change commit of the landing of (base, below, head) that the
// repository repo of h keeps, a loose object the landing wrote, and false where it keeps no such
// landing or the landing names no commit. It counts no miss and moves no entry of the cache.
func KeptLandingChange(t testing.TB, h http.Handler, repo, base, below, head string) (string, bool) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	c := r.landings
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.items[landingKey{base: base, below: below, head: head}]
	if e == nil {
		return "", false
	}
	l := e.Value.(memoEntry[landingKey, landing]).val
	return l.change, l.change != ""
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
