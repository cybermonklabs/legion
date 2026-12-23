package conflicts

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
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

// SetStoreBudget makes a pass drop a repository's comparison store where it and maintenanceTrash
// take more than bytes (storeBudget) until t ends. A test that calls it stays serial: storeBudget
// is the package's.
func SetStoreBudget(t testing.TB, bytes int64) {
	t.Helper()
	old := storeBudget
	storeBudget = bytes
	t.Cleanup(func() { storeBudget = old })
}

// SetStoreCheckEvery makes each repository measure its comparison store and maintenanceTrash
// after every n units of work (storeCheckEvery) until t ends. A test that calls it stays serial:
// storeCheckEvery is the package's.
func SetStoreCheckEvery(t testing.TB, n int64) {
	t.Helper()
	old := storeCheckEvery
	storeCheckEvery = n
	t.Cleanup(func() { storeCheckEvery = old })
}

// SetPackLimits makes a pass drop a repository's comparison store where it holds more than store
// packs (storePackLimit), and the store check start a pass where the clone holds more than clone
// packs (clonePackLimit), until t ends. A test that calls it stays serial: both are the package's.
func SetPackLimits(t testing.TB, store, clone int) {
	t.Helper()
	oldStore, oldClone := storePackLimit, clonePackLimit
	storePackLimit, clonePackLimit = store, clone
	t.Cleanup(func() { storePackLimit, clonePackLimit = oldStore, oldClone })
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

// PauseRemerge makes each re-merge of the merge commit merge that a forward-merge answer runs
// stop just before its git merge-tree, holding the store's read lock and the merge's flight in
// the re-merge memo (forwardMergeOnly), until release is called or t ends. A re-merge that stops
// sends on reached, when reached has room. A test that calls it stays serial: the pause is the
// package's.
func PauseRemerge(t testing.TB, merge string) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := remergePause
	remergePause = func(at string) {
		if at != merge {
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
		// A stop the test did not take is taken here, so the read of remergePause before it
		// happens before the write below.
		select {
		case <-stopped:
		default:
		}
		remergePause = old
	})
	return stopped, release
}

// DeadlineMargin is deadlineMargin: how long before a forward-merge request's deadline the worker
// writes its response.
const DeadlineMargin = deadlineMargin

// NewHandlerOn is NewHandler whose forward-merge requests read their arrival on c and make the
// context of their pair work, which ends at the moment to answer by, on c too (forwardBy): a
// clocktest.Fake, which reaches that moment only where the test moves it. Where observe is not nil,
// the collector of the answers of a request with a deadline (forwardAnswers.put) tells it the index
// of each pair it was handed an answer for and whether it kept that answer, once it has let its
// lock go. observe runs on the goroutine of that pair's work, which waits for it, so it must return
// at once. Both are set before the handler serves.
func NewHandlerOn(gitDir, origin string, parallel int, c clock.Clock, observe func(k int, kept bool)) http.Handler {
	h := newHandler(gitDir, origin, parallel, false)
	h.clock, h.observePut = c, observe
	return h
}

// SetGitWaitDelay bounds a git command's wait for output after its context ends or it exits by
// delay until t ends. A test that calls it stays serial: gitWaitDelay is the package's, and each
// git command of every handler reads it (execute). Its restore runs after each cleanup the test
// registers after this call, so the test registers there the cleanups that end every goroutine of
// its handlers that can still run git, in this order: server.Close (httptest.Server), which waits
// for each request the server still answers, whose comparisons and forward merges with no deadline
// run git on the request's own goroutine; then WaitForwardMerges, for the pair work that a
// forward-merge request with a deadline left running past its response; then WaitMaintenance, for
// the maintenance passes that a request or that pair work started, which neither of the others
// waits for.
func SetGitWaitDelay(t testing.TB, delay time.Duration) {
	t.Helper()
	old := gitWaitDelay
	gitWaitDelay = delay
	t.Cleanup(func() { gitWaitDelay = old })
}

// WaitForwardMerges waits for the pair work of every forward-merge request with a deadline that h,
// a handler NewHandler or NewHandlerOn made, has answered to end, the work that ran on after its
// response among it (forwardBy). Its caller calls it while h answers no request. It waits for no
// maintenance pass that work started (WaitMaintenance).
func WaitForwardMerges(h http.Handler) {
	h.(*handler).forwarding.Wait()
}

// ForwardAnswers answers the put and the take of the collector forwardBy makes for the answers of
// n forward-merge pairs whose work runs under work (forwardAnswers).
func ForwardAnswers(work context.Context, n int) (put func(k int, a ForwardMergeAnswer), take func(pairs []ForwardMergePair, deadline time.Time) []ForwardMergeAnswer) {
	c := &forwardAnswers{work: work, answers: make([]ForwardMergeAnswer, n), answered: make([]bool, n)}
	return c.put, c.take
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

// HoldFetch acquires the fetch lock of repo on h (the lock a fetch and a maintenance pass's first
// stage hold) and returns an idempotent release function, also registered with t.Cleanup.
func HoldFetch(t testing.TB, h http.Handler, repo string) func() {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.fetch.Lock()
	var once sync.Once
	release := func() { once.Do(r.fetch.Unlock) }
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
