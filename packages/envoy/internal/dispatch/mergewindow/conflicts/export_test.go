package conflicts

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type RelaySettings struct {
	Hello, Connect, Answer time.Duration
	Dial                   func(ctx context.Context, network, address string) (net.Conn, error)
	Log                    *slog.Logger
}

func (s RelaySettings) settings() relaySettings {
	settings := relaySettings{helloBound: s.Hello, connectBound: s.Connect, answerBound: s.Answer, dial: s.Dial, log: s.Log}
	if settings.dial == nil {
		settings.dial = new(net.Dialer).DialContext
	}
	if settings.log == nil {
		settings.log = slog.New(slog.DiscardHandler)
	}
	return settings
}

type TestRelay struct {
	URL     string
	Stopped <-chan error
	Close   func() error
	Break   func() error
}

func StartRelayWithin(origin string, s RelaySettings) (TestRelay, error) {
	parsed, err := url.Parse(origin)
	if err != nil {
		return TestRelay{}, err
	}
	r, err := startRelay(parsed, s.settings())
	if err != nil {
		return TestRelay{}, err
	}
	return TestRelay{URL: r.url, Stopped: r.stopped, Close: r.close, Break: r.listener.Close}, nil
}

func ReachOriginThroughRelayWithin(h http.Handler, s RelaySettings) (stop func() error, stopped <-chan error, err error) {
	return reachOriginThroughRelay(h, s.settings())
}

func SetGitVolumeStat(h http.Handler, statfs func(string, *syscall.Statfs_t) error) {
	worker := h.(*handler)
	worker.gitSpace = func() error { return checkGitVolume(worker.gitDir, statfs) }
}

func SetMaintainEvery(t testing.TB, n int64) {
	t.Helper()
	old := maintainEvery
	maintainEvery = n
	t.Cleanup(func() { maintainEvery = old })
}

func SetKeepFetchedRefs(t testing.TB, n int) {
	t.Helper()
	old := keepFetchedRefs
	keepFetchedRefs = n
	t.Cleanup(func() { keepFetchedRefs = old })
}

func SetStoreBudget(t testing.TB, bytes int64) {
	t.Helper()
	old := storeBudget
	storeBudget = bytes
	t.Cleanup(func() { storeBudget = old })
}

func SetStoreCheckEvery(t testing.TB, n int64) {
	t.Helper()
	old := storeCheckEvery
	storeCheckEvery = n
	t.Cleanup(func() { storeCheckEvery = old })
}

func SetPackLimits(t testing.TB, store, clone int) {
	t.Helper()
	oldStore, oldClone := storePackLimit, clonePackLimit
	storePackLimit, clonePackLimit = store, clone
	t.Cleanup(func() { storePackLimit, clonePackLimit = oldStore, oldClone })
}

func StoreBudget() int64 { return storeBudget }

func StoreCheckEvery() int64 { return storeCheckEvery }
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
		select {
		case <-stopped:
		default:
		}
		remergePause = old
	})
	return stopped, release
}

func NewHandlerOn(gitDir, origin string, parallel int, c clock.Clock, observe func(k int, kept bool)) http.Handler {
	h := newHandler(gitDir, origin, parallel, false)
	h.clock, h.observePut = c, observe
	return h
}

func SetGitWaitDelay(t testing.TB, delay time.Duration) {
	t.Helper()
	old := gitWaitDelay
	gitWaitDelay = delay
	t.Cleanup(func() { gitWaitDelay = old })
}

func WaitDeadlineWork(h http.Handler) {
	h.(*handler).deadlineWork.Wait()
}

func ForwardAnswers(work context.Context, n int) (put func(k int, a ForwardMergeAnswer), take func(pairs []ForwardMergePair, deadline time.Time) []ForwardMergeAnswer) {
	c := &deadlineAnswers[ForwardMergeAnswer]{work: work, answers: make([]ForwardMergeAnswer, n), answered: make([]bool, n)}
	return c.put, func(pairs []ForwardMergePair, deadline time.Time) []ForwardMergeAnswer {
		return c.take(deadline, "pair", func(k int, err error) ForwardMergeAnswer { return forwardErrorAnswer(pairs[k], err) })
	}
}

func EnterBase(ctx context.Context, t testing.TB, h http.Handler, repo, base string) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.enterBase(ctx, base)
}

func RecordedBase(t testing.TB, h http.Handler, repo string) string {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	return r.recordedBase()
}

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

func RollCount(weights []int64) int { return rollCount(weights) }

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

func LandingMisses(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.landings.misses.Load() })
}

func BeforeMisses(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.befores.misses.Load() })
}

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

func ShortCircuitHits(h http.Handler) int64 {
	return sumRepos(h, func(r *repository) int64 { return r.shortCircuits.Load() })
}

type ParsedMergeResult struct {
	Tree       string
	Conflicted bool
	Paths      map[string]bool
	Marked     map[string]bool
	Stages     map[string][]string
}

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
