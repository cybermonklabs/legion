package conflicts

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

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

func FailRemoveAll(t testing.TB, err error, only ...string) (restore func()) {
	t.Helper()
	old := removeAll
	removeAll = func(path string) error {
		if len(only) == 0 || slices.Contains(only, path) {
			return err
		}
		return old(path)
	}
	restore = func() { removeAll = old }
	t.Cleanup(restore)
	return restore
}

func FailMoveTrash(t testing.TB, err error) (restore func()) {
	t.Helper()
	old := moveTrash
	moveTrash = func(string, string) error { return err }
	restore = func() { moveTrash = old }
	t.Cleanup(restore)
	return restore
}

func FailRemovePackFile(t testing.TB, err error, stuck ...string) (restore func()) {
	t.Helper()
	packFileFault = func(path string) error {
		if slices.Contains(stuck, path) {
			return err
		}
		return nil
	}
	restore = func() { packFileFault = nil }
	t.Cleanup(restore)
	return restore
}

func ObjectsWriterWaits(t testing.TB, h http.Handler, repo string) bool {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !r.objects.TryRLock() {
		return true
	}
	r.objects.RUnlock()
	return false
}

func OwedPacks(t testing.TB, h http.Handler, repo string) []string {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.fetch.Lock()
	defer r.fetch.Unlock()
	var packs []string
	for base := range r.owedPacks {
		packs = append(packs, base+".pack")
	}
	return packs
}

func KeepAsRollUp(t testing.TB, h http.Handler, repo, pack string) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.dropRolled("", strings.TrimSuffix(pack, ".pack"), nil, false); err != nil {
		t.Fatal(err)
	}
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

func LandingBatchWork(ctx context.Context, t testing.TB, h http.Handler, req Request) func() {
	t.Helper()
	r, err := heldRepository(h, req.Repo)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]landingKey, len(req.Questions))
	for i, q := range req.Questions {
		keys[i] = landingKey{base: req.Base, head: q.Head}
	}
	return func() { r.landBatch(ctx, req.FetchToken, keys) }
}

func LandingKept(t testing.TB, h http.Handler, repo, base, head string) bool {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	_, missing := r.landings.lookupBatch([]landingKey{{base: base, head: head}})
	return len(missing) == 0
}

func KeptLandingChange(t testing.TB, h http.Handler, repo, base, below, head string) (string, bool) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	key := landingKey{base: base, below: below, head: head}
	landings, _ := r.landings.lookupBatch([]landingKey{key})
	l, ok := landings[key]
	if !ok {
		return "", false
	}
	made := landingCommitKey{parent: l.parent, tree: l.tree}
	commits, _ := r.landingCommits.lookupBatch([]landingCommitKey{made})
	change, ok := commits[made]
	if !ok {
		t.Fatal("the kept landing has no materialized commit")
	}
	return change, true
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
