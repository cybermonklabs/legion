package conflicts

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var maintainEvery int64 = 32768

var storeBudget int64 = 2 << 30

var storePackLimit = 1024

var clonePackLimit = 256

var storeCheckEvery int64 = 128

const comparisonStore = "comparison-objects"
const landingCacheSize = 8192

const beforeCacheSize = 8192

const renameCacheSize = 8192

const blobHashCacheSize = 65536

const conflictMergeCacheSize = 8192

const maxHaveCommits = 100_000

const maintainTimeout = 30 * time.Minute

const maintenanceTrash = "maintenance-trash"

var repackPause func()

var removeAll = os.RemoveAll

var moveTrash = os.Rename

var packFileFault func(path string) error

var baseMovePause func(base string)

var remergePause func(merge string)

var gitWaitDelay = 10 * time.Second

const defaultStall = 30 * time.Second
const fetchedRefs = "refs/fetched/"

var keepFetchedRefs = 1024

type repository struct {
	gitSpace         func() error
	fetch            sync.Mutex
	parallel         int
	fetchQueueMu     sync.Mutex
	fetchOwner       *fetchDemand
	fetchHead        *fetchDemand
	fetchTail        *fetchDemand
	objects          sync.RWMutex
	sweepOwed        atomic.Bool
	packsOwed        atomic.Bool
	owedPacks        map[string]listedPack
	owedTrash        []string
	reclaims         atomic.Int64
	work             atomic.Int64
	maintainAt       atomic.Int64
	maintaining      atomic.Bool
	maintenance      sync.WaitGroup
	dir              string
	scratch          string
	home             string
	url              string
	fileOrigin       bool
	httpOrigin       bool
	stall            time.Duration
	haveCommits      map[string]bool
	compMu           sync.Mutex
	compPool         []string
	landings         *memoCache[landingKey, landing]
	landingCommits   *memoCache[landingCommitKey, string]
	commitTrees      *memoCache[string, string]
	befores          *memoCache[beforeKey, beforeEntry]
	renames          *memoCache[renameKey, map[string]string]
	unlabelledHashes *memoCache[string, [32]byte]
	conflictMerges   *memoCache[string, bool]
	changeDiffs      *memoCache[changeDiffKey, *diffSummary]
	protMeta         *memoCache[beforeKey, *protSummary]
	shortCircuits    atomic.Int64
	base             atomic.Pointer[string]
	olderBase        atomic.Pointer[baseOrder]
	statsMu          sync.Mutex
	gitStats         map[string]GitCommandStats
	passes           []MaintenancePass
	baseMoves        []BaseMove
	format           atomic.Pointer[string]
}

func (r *repository) store() string {
	return filepath.Join(r.dir, comparisonStore)
}
func (r *repository) objectFormat() string {
	if format := r.format.Load(); format != nil {
		return *format
	}
	return "sha1"
}

func objectFormatOf(sha string) string {
	switch {
	case !shaRule.MatchString(sha):
		return ""
	case len(sha) == 64:
		return "sha256"
	default:
		return "sha1"
	}
}

type gitRunner struct {
	repo      *repository
	dir       string
	via       remote
	shared    bool
	unchanged bool
}

type remote struct {
	token string
	proxy *Proxy
}

type memoEntry[K comparable, V any] struct {
	key K
	val V
}

type memoFlight[V any] struct {
	done chan struct{}
	val  V
	err  error
}

type memoCache[K comparable, V any] struct {
	mu       sync.Mutex
	maxSize  int
	items    map[K]*list.Element
	lru      list.List
	inflight map[K]*memoFlight[V]
	misses   atomic.Int64
}

func newMemoCache[K comparable, V any](maxSize int) *memoCache[K, V] {
	return &memoCache[K, V]{
		maxSize:  maxSize,
		items:    make(map[K]*list.Element),
		inflight: make(map[K]*memoFlight[V]),
	}
}

func (c *memoCache[K, V]) get(ctx context.Context, key K, compute func() (V, error)) (V, error) {
	var call *memoFlight[V]
	for {
		c.mu.Lock()
		if e := c.items[key]; e != nil {
			c.lru.MoveToFront(e)
			val := e.Value.(memoEntry[K, V]).val
			c.mu.Unlock()
			return val, nil
		}
		existing := c.inflight[key]
		if existing == nil {
			call = &memoFlight[V]{done: make(chan struct{})}
			c.inflight[key] = call
			c.mu.Unlock()
			break
		}
		c.mu.Unlock()
		val, err, retry := waitFlight(ctx, existing)
		if !retry {
			return val, err
		}
	}

	c.misses.Add(1)
	completed := false
	defer func() {
		if !completed {
			c.mu.Lock()
			delete(c.inflight, key)
			call.err = errors.New("cached computation panicked")
			close(call.done)
			c.mu.Unlock()
		}
	}()
	val, err := compute()
	completed = true

	c.mu.Lock()
	delete(c.inflight, key)
	if err == nil {
		c.putLocked(key, val)
	}
	call.val = val
	call.err = err
	close(call.done)
	c.mu.Unlock()
	return val, err
}

func waitFlight[V any](ctx context.Context, call *memoFlight[V]) (val V, err error, retry bool) {
	select {
	case <-call.done:
		if call.err == nil {
			return call.val, nil, false
		}
		if ctx.Err() != nil {
			return val, ctx.Err(), false
		}
		if errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded) {
			return val, nil, true
		}
		return val, call.err, false
	case <-ctx.Done():
		return val, ctx.Err(), false
	}
}

func (c *memoCache[K, V]) putLocked(key K, val V) {
	if e := c.items[key]; e != nil {
		e.Value = memoEntry[K, V]{key: key, val: val}
		c.lru.MoveToFront(e)
		return
	}
	c.items[key] = c.lru.PushFront(memoEntry[K, V]{key: key, val: val})
	if len(c.items) > c.maxSize {
		old := c.lru.Back()
		delete(c.items, old.Value.(memoEntry[K, V]).key)
		c.lru.Remove(old)
	}
}

func (c *memoCache[K, V]) lookupBatch(keys []K) (map[K]V, []K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := make(map[K]V, len(keys))
	var missing []K
	var seenMissing map[K]bool
	for _, key := range keys {
		if _, ok := found[key]; ok {
			continue
		}
		if e := c.items[key]; e != nil {
			c.lru.MoveToFront(e)
			found[key] = e.Value.(memoEntry[K, V]).val
			continue
		}
		if seenMissing == nil {
			seenMissing = make(map[K]bool)
		}
		if !seenMissing[key] {
			seenMissing[key] = true
			missing = append(missing, key)
		}
	}
	return found, missing
}

func (c *memoCache[K, V]) putBatch(entries map[K]V) {
	if len(entries) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, val := range entries {
		c.putLocked(key, val)
	}
}

func (c *memoCache[K, V]) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.items)
	c.lru.Init()
}

func (h *handler) repository(repo string) (*repository, error) {
	repo, err := ParseRepo(repo)
	if err != nil {
		return nil, err
	}
	h.reposMu.Lock()
	defer h.reposMu.Unlock()
	if r := h.repos[repo]; r != nil {
		return r, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	rel, err := filepath.Rel(h.gitDir, filepath.Join(h.gitDir, owner, name))
	if err != nil || !filepath.IsLocal(rel) || rel != filepath.Join(owner, name) {
		return nil, errors.New("repo's clone directory would leave the worker's git directory")
	}
	dir := filepath.Join(h.gitDir, rel)
	r := &repository{
		gitSpace:         h.gitSpace,
		parallel:         h.parallel,
		dir:              dir,
		scratch:          filepath.Join(h.gitDir, ".comparisons"),
		home:             filepath.Join(h.gitDir, ".home"),
		url:              h.origin + "/" + repo + ".git",
		fileOrigin:       strings.HasPrefix(h.origin, "file://"),
		httpOrigin:       strings.HasPrefix(h.origin, "http://"),
		stall:            h.stall,
		haveCommits:      make(map[string]bool),
		owedPacks:        make(map[string]listedPack),
		landings:         newMemoCache[landingKey, landing](landingCacheSize),
		landingCommits:   newMemoCache[landingCommitKey, string](landingCacheSize),
		commitTrees:      newMemoCache[string, string](landingCacheSize),
		befores:          newMemoCache[beforeKey, beforeEntry](beforeCacheSize),
		renames:          newMemoCache[renameKey, map[string]string](renameCacheSize),
		unlabelledHashes: newMemoCache[string, [32]byte](blobHashCacheSize),
		conflictMerges:   newMemoCache[string, bool](conflictMergeCacheSize),
		changeDiffs:      newMemoCache[changeDiffKey, *diffSummary](landingCacheSize),
		protMeta:         newMemoCache[beforeKey, *protSummary](beforeCacheSize),
		gitStats:         make(map[string]GitCommandStats),
	}
	h.repos[repo] = r
	return r, nil
}

func (r *repository) prepareAll(ctx context.Context, via remote, groups [][]string) []error {
	errs := make([]error, len(groups))
	err := r.prepare(ctx, via, slices.Concat(groups...))
	if err == nil {
		return errs
	}
	if len(groups) == 1 || errors.Is(err, errGitDiskPressure) {
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	for i, group := range groups {
		errs[i] = r.prepare(ctx, via, group)
	}
	return errs
}

func (r *repository) prepare(ctx context.Context, via remote, shas []string) error {
	_, err := r.fetchMissing(ctx, via, shas)
	return err
}

func (r *repository) recordHaveCommit(sha string) {
	if r.haveCommits[sha] {
		return
	}
	if len(r.haveCommits) >= maxHaveCommits {
		clear(r.haveCommits)
	}
	r.haveCommits[sha] = true
}

type fetchCompatKey struct {
	token    string
	proxyURL string
	proxyCA  string
	hasProxy bool
	format   string
}

type fetchDemand struct {
	key      fetchCompatKey
	ctx      context.Context
	shas     []string
	prev     *fetchDemand
	next     *fetchDemand
	queued   bool
	claimed  bool
	turn     chan struct{}
	done     chan struct{}
	fetched  bool
	err      error
	fallback bool
}

type fetchSelection struct {
	demand *fetchDemand
	shas   []string
}

func (d *fetchDemand) clear() {
	d.key = fetchCompatKey{}
	d.ctx = nil
	d.shas = nil
}

func fetchKey(via remote, shas []string) (fetchCompatKey, []string) {
	key := fetchCompatKey{token: via.token}
	if via.proxy != nil {
		key.hasProxy = true
		key.proxyURL, key.proxyCA = via.proxy.URL, via.proxy.CA
	}
	var unique []string
	seen := make(map[string]bool, len(shas))
	for _, sha := range shas {
		if sha == "" {
			continue
		}
		format := objectFormatOf(sha)
		if format == "" || (key.format != "" && key.format != format) {
			return fetchCompatKey{}, nil
		}
		key.format = format
		if !seen[sha] {
			seen[sha] = true
			unique = append(unique, sha)
		}
	}
	return key, unique
}

func (r *repository) unlinkFetchLocked(d *fetchDemand) {
	if d.prev != nil {
		d.prev.next = d.next
	} else {
		r.fetchHead = d.next
	}
	if d.next != nil {
		d.next.prev = d.prev
	} else {
		r.fetchTail = d.prev
	}
	d.prev, d.next, d.queued = nil, nil, false
}

func (r *repository) handoffFetchLocked() {
	r.fetchOwner = nil
	for r.fetchHead != nil {
		d := r.fetchHead
		r.unlinkFetchLocked(d)
		if d.ctx.Err() != nil {
			d.clear()
			continue
		}
		r.fetchOwner = d
		close(d.turn)
		return
	}
}

func (r *repository) fetchMissing(ctx context.Context, via remote, shas []string) (bool, error) {
	if r.parallel <= 1 || len(shas) == 0 {
		return r.fetchMissingSingle(ctx, via, shas)
	}
	key, unique := fetchKey(via, shas)
	if len(unique) == 0 {
		return r.fetchMissingSingle(ctx, via, shas)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	d := &fetchDemand{key: key, ctx: ctx, shas: unique, turn: make(chan struct{}), done: make(chan struct{})}
	r.fetchQueueMu.Lock()
	owner := r.fetchOwner == nil
	if owner {
		r.fetchOwner = d
	} else {
		d.queued, d.prev = true, r.fetchTail
		if r.fetchTail != nil {
			r.fetchTail.next = d
		} else {
			r.fetchHead = d
		}
		r.fetchTail = d
	}
	r.fetchQueueMu.Unlock()
	if !owner {
		select {
		case <-d.turn:
			owner = true
		case <-d.done:
		case <-ctx.Done():
			r.fetchQueueMu.Lock()
			if d.queued {
				r.unlinkFetchLocked(d)
			} else if r.fetchOwner == d && !d.claimed {
				r.handoffFetchLocked()
			}
			d.clear()
			r.fetchQueueMu.Unlock()
			return false, ctx.Err()
		}
	}
	if owner {
		r.runFetchOwner(ctx, via, key, d)
	}
	if err := ctx.Err(); err != nil {
		if !owner {
			return false, err
		}
		return d.fetched, err
	}
	if d.fallback {
		return r.fetchMissingSingle(ctx, via, shas)
	}
	return d.fetched, d.err
}

func (r *repository) runFetchOwner(ctx context.Context, via remote, key fetchCompatKey, owner *fetchDemand) {
	r.fetchQueueMu.Lock()
	ownerSHAs := owner.shas
	owner.claimed = true
	owner.clear()
	r.fetchQueueMu.Unlock()
	var selected []fetchSelection
	var err error
	finished := false
	defer func() {
		var work int64
		for _, selection := range selected {
			if selection.demand.fetched {
				work++
			}
		}
		r.workedN(ctx, work)
		r.fetchQueueMu.Lock()
		owner.clear()
		r.handoffFetchLocked()
		r.fetchQueueMu.Unlock()
		fallback := !finished || (err != nil && len(selected) > 1 && !errors.Is(err, errGitDiskPressure))
		if len(selected) == 0 {
			owner.err = err
			return
		}
		for _, selection := range selected {
			d := selection.demand
			d.fallback = fallback
			if !fallback {
				d.err = err
			}
			close(d.done)
		}
	}()
	func() {
		r.fetch.Lock()
		defer r.releaseFetch()
		if err = ctx.Err(); err != nil {
			return
		}
		r.fetchQueueMu.Lock()
		selected = append(selected, fetchSelection{demand: owner, shas: ownerSHAs})
		for d := r.fetchHead; d != nil && len(selected) < r.parallel; {
			next := d.next
			if d.ctx.Err() != nil {
				r.unlinkFetchLocked(d)
				d.clear()
			} else if d.key == key {
				r.unlinkFetchLocked(d)
				selected = append(selected, fetchSelection{demand: d, shas: d.shas})
				d.claimed = true
				d.clear()
			}
			d = next
		}
		r.fetchQueueMu.Unlock()
		union := selected[0].shas
		if len(selected) > 1 {
			total := 0
			for _, selection := range selected {
				total += len(selection.shas)
			}
			union = make([]string, 0, total)
			for _, selection := range selected {
				union = append(union, selection.shas...)
			}
		}
		_, err = r.fetchMissingLocked(ctx, via, union, func(toFetch []string) {
			if len(selected) == 1 {
				selected[0].demand.fetched = true
				return
			}
			missing := make(map[string]bool, len(toFetch))
			for _, sha := range toFetch {
				missing[sha] = true
			}
			for _, selection := range selected {
				for _, sha := range selection.shas {
					if missing[sha] {
						selection.demand.fetched = true
						break
					}
				}
			}
		})
	}()
	finished = true
}

func (r *repository) fetchMissingSingle(ctx context.Context, via remote, shas []string) (fetched bool, err error) {
	r.fetch.Lock()
	defer func() {
		r.releaseFetch()
		if fetched {
			r.worked(ctx)
		}
	}()
	return r.fetchMissingLocked(ctx, via, shas, nil)
}

func (r *repository) fetchMissingLocked(ctx context.Context, via remote, shas []string, beforeFetch func([]string)) (bool, error) {
	if r.gitSpace != nil {
		if err := r.gitSpace(); err != nil {
			if !r.maintaining.Load() && (r.storeOver() || r.reclaimable()) {
				r.startMaintenance(ctx)
			}
			return false, err
		}
	}
	named := ""
	for _, sha := range shas {
		if named = objectFormatOf(sha); named != "" {
			break
		}
	}
	if err := r.create(ctx, named); err != nil {
		return false, err
	}
	var unknown []string
	var seen map[string]bool
	for _, sha := range shas {
		if sha == "" || r.haveCommits[sha] || seen[sha] {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool, len(shas))
		}
		seen[sha] = true
		unknown = append(unknown, sha)
	}
	if len(unknown) == 0 {
		return false, nil
	}

	g := gitRunner{repo: r, dir: r.dir, via: via}
	stamp := fmt.Sprintf("%s%020d/", fetchedRefs, time.Now().UnixNano())
	var stdin bytes.Buffer
	stdin.Grow(len(unknown) * 50)
	for _, sha := range unknown {
		stdin.WriteString(sha)
		stdin.WriteString("^{commit}\n")
	}

	var refspecs []string
	var toFetch []string
	out, err := g.execute(ctx, stdin.Bytes(), false, "cat-file", "--batch-check=%(objecttype)")
	if err == nil {
		trimmed := strings.TrimSuffix(string(out), "\n")
		var lines []string
		if trimmed != "" {
			lines = strings.Split(trimmed, "\n")
		}
		if len(lines) == len(unknown) {
			for i, sha := range unknown {
				if strings.TrimSpace(lines[i]) == "commit" {
					r.recordHaveCommit(sha)
				} else {
					refspecs = append(refspecs, sha+":"+stamp+sha)
					toFetch = append(toFetch, sha)
				}
			}
		} else {
			err = fmt.Errorf("unexpected cat-file --batch-check line count: got %d, want %d", len(lines), len(unknown))
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		for _, sha := range unknown {
			if _, checkErr := g.local(ctx, "cat-file", "-e", "--", sha+"^{commit}"); checkErr != nil {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				refspecs = append(refspecs, sha+":"+stamp+sha)
				toFetch = append(toFetch, sha)
			} else {
				r.recordHaveCommit(sha)
			}
		}
	}
	if len(refspecs) == 0 {
		return false, nil
	}
	if beforeFetch != nil {
		beforeFetch(toFetch)
	}
	_, err = g.run(ctx, nil, append([]string{"fetch", "--no-tags", "--no-write-fetch-head", "--filter=blob:none", "--", "origin"}, refspecs...)...)
	if err == nil {
		for _, sha := range toFetch {
			r.recordHaveCommit(sha)
		}
	}
	return true, err
}

func (r *repository) create(ctx context.Context, named string) error {
	for _, dir := range []string{r.home, r.scratch, filepath.Dir(r.dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare the worker's git directories: %w", err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.dir, "HEAD")); err == nil {
		if r.format.Load() == nil {
			out, err := (&gitRunner{repo: r, dir: r.dir}).local(ctx, "rev-parse", "--show-object-format")
			if err != nil {
				return fmt.Errorf("read the clone's object format: %w", err)
			}
			kept := strings.TrimSpace(string(out))
			r.format.Store(&kept)
		}
		if named == "" || named == r.objectFormat() {
			return r.ensureStore()
		}
		if held, err := r.holdsObjects(ctx); err != nil {
			return err
		} else if held {
			return r.ensureStore()
		}
		r.objects.Lock()
		defer r.objects.Unlock()
		r.compMu.Lock()
		for _, dir := range r.compPool {
			_ = os.RemoveAll(dir)
		}
		r.compPool = nil
		r.compMu.Unlock()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	format := named
	if format == "" {
		format = r.objectFormat()
	}
	r.format.Store(&format)
	clear(r.haveCommits)
	r.landings.clear()
	r.landingCommits.clear()
	r.commitTrees.clear()
	r.befores.clear()
	r.renames.clear()
	r.unlabelledHashes.clear()
	r.conflictMerges.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
	r.base.Store(nil)
	r.olderBase.Store(nil)
	r.sweepOwed.Store(false)
	r.packsOwed.Store(false)
	clear(r.owedPacks)
	r.owedTrash = nil
	if err := os.RemoveAll(r.dir); err != nil {
		return err
	}
	made, err := os.MkdirTemp(r.scratch, "clone-")
	if err != nil {
		return err
	}
	g := gitRunner{repo: r, dir: made}
	if err := g.initBare(ctx); err != nil {
		_ = os.RemoveAll(made)
		return err
	}
	if err := os.Rename(made, r.dir); err != nil {
		_ = os.RemoveAll(made)
		return err
	}
	return r.ensureStore()
}

func (r *repository) ensureStore() error {
	if err := os.MkdirAll(r.store(), 0o700); err != nil {
		return fmt.Errorf("make the comparison store: %w", err)
	}
	return nil
}

func (r *repository) holdsObjects(ctx context.Context) (bool, error) {
	out, err := (&gitRunner{repo: r, dir: r.dir}).local(ctx, "count-objects", "-v")
	if err != nil {
		return false, fmt.Errorf("count the clone's objects: %w", err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if name, value, ok := strings.Cut(line, ": "); ok && (name == "count" || name == "in-pack") && value != "0" {
			return true, nil
		}
	}
	return false, nil
}

func (r *repository) worked(ctx context.Context) {
	r.workedN(ctx, 1)
}

func (r *repository) workedN(ctx context.Context, n int64) {
	if n <= 0 {
		return
	}
	after := r.work.Add(n)
	if at := r.maintainAt.Load(); at > 0 {
		if after >= at && r.maintainAt.CompareAndSwap(at, 0) {
			r.startMaintenance(ctx)
			return
		}
	} else if every := maintainEvery; every > 0 && (after-n)/every != after/every {
		r.startMaintenance(ctx)
		return
	}
	if every := storeCheckEvery; every > 0 && (after-n)/every != after/every && !r.maintaining.Load() && (r.storeOver() || r.clonePacksOver()) {
		r.startMaintenance(ctx)
	}
}

var errGitDiskPressure = errors.New("merge window git disk pressure")

func checkGitVolume(dir string, statfs func(string, *syscall.Statfs_t) error) error {
	var volume syscall.Statfs_t
	for {
		err := statfs(dir, &volume)
		if err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return fmt.Errorf("%w: cannot read Git volume capacity: %w", errGitDiskPressure, err)
		}
		dir = parent
	}
	if volume.Blocks == 0 || volume.Bsize == 0 {
		return fmt.Errorf("%w: Git volume reported no capacity", errGitDiskPressure)
	}
	blockSize := uint64(volume.Bsize)
	reserveBlocks := min(volume.Blocks/5, (4<<30)/blockSize)
	if volume.Bavail <= reserveBlocks {
		return fmt.Errorf("%w: refusing to start Git work with %d bytes available (%.1f%%); need more than %d bytes",
			errGitDiskPressure, volume.Bavail*blockSize, 100*float64(volume.Bavail)/float64(volume.Blocks), reserveBlocks*blockSize)
	}
	return nil
}

var errOverBudget = errors.New("over the store budget")

func (r *repository) storeOver() bool {
	if packCount(filepath.Join(r.store(), "pack")) > storePackLimit {
		return true
	}
	var volume syscall.Statfs_t
	if syscall.Statfs(r.dir, &volume) == nil && int64(volume.Blocks-volume.Bfree)*int64(volume.Bsize) <= storeBudget {
		return false
	}
	used := int64(0)
	for _, dir := range []string{comparisonStore, maintenanceTrash} {
		n, over := diskUse(filepath.Join(r.dir, dir), storeBudget-used)
		if over {
			return true
		}
		used += n
	}
	return false
}

func diskUse(dir string, limit int64) (used int64, over bool) {
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if used += (info.Size() + 4095) &^ 4095; limit >= 0 && used > limit {
			return errOverBudget
		}
		return nil
	})
	return used, errors.Is(err, errOverBudget)
}

func (r *repository) clonePacksOver() bool {
	return packCount(filepath.Join(r.dir, "objects", "pack")) > clonePackLimit
}

func packCount(dir string) int {
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			n++
		}
	}
	return n
}

func (r *repository) startMaintenance(ctx context.Context) {
	if !r.maintaining.CompareAndSwap(false, true) {
		slog.Info("merge window: a maintenance pass is due while another runs, so none starts", "repository", r.dir)
		return
	}
	started := time.Now()
	r.maintenance.Go(func() {
		defer func() {
			r.maintaining.Store(false)
			r.reclaim()
		}()
		maintainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maintainTimeout)
		defer cancel()
		held, droppedStore, err := r.maintain(maintainCtx)
		pass := MaintenancePass{Started: started, HeldSeconds: held.Seconds(), TotalSeconds: time.Since(started).Seconds(), DroppedStore: droppedStore}
		if err != nil {
			pass.Error = err.Error()
			slog.Warn("merge window: a maintenance pass failed", "repository", r.dir, "error", err, "held_seconds", pass.HeldSeconds, "total_seconds", pass.TotalSeconds, "dropped_store", droppedStore)
		} else {
			slog.Info("merge window: maintenance pass", "repository", r.dir, "held_seconds", pass.HeldSeconds, "total_seconds", pass.TotalSeconds, "dropped_store", droppedStore)
		}
		r.recordPass(pass)
	})
}

func (r *repository) enterBase(ctx context.Context, base string) {
	for {
		recorded := r.recordedBase()
		if base == recorded {
			return
		}
		if recorded != "" {
			known := r.olderBase.Load()
			if known != nil && known.older == base && known.newer == recorded {
				return
			}
			older, err := r.precedes(ctx, base, recorded)
			if err != nil && ctx.Err() == nil {
				slog.Warn("merge window: kept the base, since git could not tell whether the request's base precedes it", "repository", r.dir, "error", err)
			}
			if err == nil && older {
				r.olderBase.Store(&baseOrder{older: base, newer: recorded})
			}
			if err != nil || older {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		if pause := baseMovePause; pause != nil {
			pause(base)
		}
		if r.moveBase(recorded, base) {
			return
		}
	}
}

func (r *repository) recordedBase() string {
	if base := r.base.Load(); base != nil {
		return *base
	}
	return ""
}

func (r *repository) precedes(ctx context.Context, base, recorded string) (bool, error) {
	defer r.readObjects()()
	g := gitRunner{repo: r, dir: r.dir}
	_, err := g.local(ctx, "merge-base", "--is-ancestor", "--", base, recorded)
	if err == nil {
		return true, nil
	}
	if exitOne(err) {
		return false, nil
	}
	return false, err
}

func (r *repository) moveBase(recorded, base string) bool {
	started := time.Now()
	r.fetch.Lock()
	defer r.releaseFetch()
	if r.recordedBase() != recorded {
		return false
	}
	r.recordBaseMove(BaseMove{Started: started})
	r.base.Store(&base)
	r.sweepOwed.Store(true)
	asked := time.Now()
	if !r.lockObjects(func() bool { return r.storeOver() || r.clonePacksOver() }) {
		slog.Info("merge window: base move", "repository", r.dir, "held_seconds", 0.0, "sweep_owed", true)
		return true
	}
	err := r.sweepBase("")
	r.objects.Unlock()
	r.settleBaseMove(time.Since(asked), err)
	return true
}

func (r *repository) newTrash(prefix string) string {
	trashes := filepath.Join(r.dir, maintenanceTrash)
	if err := os.Mkdir(trashes, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return ""
	}
	trash, err := os.MkdirTemp(trashes, prefix)
	if err != nil {
		return ""
	}
	return trash
}

func (r *repository) sweepBase(trash string) error {
	r.clearKept()
	store := r.store()
	loose, err := looseDirs(store)
	if err != nil {
		return fmt.Errorf("list the comparison store: %w", err)
	}
	if trash == "" && len(loose) > 0 {
		trash = r.newTrash("base-")
	}
	for _, name := range loose {
		dir := filepath.Join(store, name)
		if trash != "" && os.Rename(dir, filepath.Join(trash, name)) == nil {
			continue
		}
		if err := removeAll(dir); err != nil {
			return err
		}
	}
	r.sweepOwed.Store(false)
	return nil
}

func (r *repository) lockObjects(enforce func() bool) bool {
	if r.objects.TryLock() {
		return true
	}
	if !enforce() {
		return false
	}
	r.objects.Lock()
	return true
}

func (r *repository) readObjects() func() {
	r.objects.RLock()
	return func() {
		r.objects.RUnlock()
		r.reclaim()
	}
}

func (r *repository) releaseFetch() {
	r.fetch.Unlock()
	r.reclaim()
}

func (r *repository) reclaim() {
	if !r.sweepOwed.Load() && !r.packsOwed.Load() {
		return
	}
	if r.reclaims.Add(1) > 1 {
		return
	}
	for {
		asked := r.reclaims.Load()
		r.trySweep()
		r.tryRetire()
		if r.reclaims.CompareAndSwap(asked, 0) {
			return
		}
	}
}

func (r *repository) trySweep() {
	if !r.sweepOwed.Load() || !r.objects.TryLock() {
		return
	}
	if !r.sweepOwed.Load() {
		r.objects.Unlock()
		return
	}
	asked := time.Now()
	err := r.sweepBase("")
	r.objects.Unlock()
	r.settleBaseMove(time.Since(asked), err)
}

func (r *repository) tryRetire() {
	if !r.packsOwed.Load() || !r.fetch.TryLock() {
		return
	}
	defer r.fetch.Unlock()
	if r.maintaining.Load() || !r.packsOwed.Load() || !r.objects.TryLock() {
		return
	}
	started := time.Now()
	if len(r.owedTrash) == 0 {
		if trash := r.newTrash("packs-"); trash != "" {
			r.owedTrash = append(r.owedTrash, trash)
		}
	}
	err := r.retirePacks(cmp.Or(r.owedTrash...))
	r.objects.Unlock()
	held := time.Since(started)
	err = errors.Join(err, r.removeOwedTrash())
	r.packsOwed.Store(err != nil)
	r.settlePass(held, time.Since(started), err)
}

func (r *repository) removeOwedTrash() error {
	var err error
	r.owedTrash = slices.DeleteFunc(r.owedTrash, func(trash string) bool {
		removeErr := removeAll(trash)
		err = errors.Join(err, removeErr)
		return removeErr == nil
	})
	return err
}

func (r *repository) reclaimable() bool {
	if r.sweepOwed.Load() {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(r.dir, maintenanceTrash))
	return len(entries) > 0 || err != nil && !errors.Is(err, os.ErrNotExist)
}

func looseDirs(objects string) ([]string, error) {
	entries, err := os.ReadDir(objects)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var loose []string
	for _, entry := range entries {
		if ok, _ := filepath.Match("[0-9a-f][0-9a-f]", entry.Name()); ok {
			loose = append(loose, entry.Name())
		}
	}
	return loose, nil
}

func (r *repository) clearKept() {
	r.landings.clear()
	r.landingCommits.clear()
	r.commitTrees.clear()
	r.befores.clear()
	r.renames.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
}

func (r *repository) dropStore(trash string) error {
	r.clearKept()
	store := r.store()
	if trash == "" || os.Rename(store, filepath.Join(trash, comparisonStore)) != nil {
		if err := os.RemoveAll(store); err != nil {
			return fmt.Errorf("delete the comparison store: %w", err)
		}
	}
	r.sweepOwed.Store(false)
	return r.ensureStore()
}

func (r *repository) borrowComparison(ctx context.Context) (string, error) {
	r.compMu.Lock()
	if n := len(r.compPool); n > 0 {
		dir := r.compPool[n-1]
		r.compPool = r.compPool[:n-1]
		r.compMu.Unlock()
		return dir, nil
	}
	r.compMu.Unlock()

	if err := os.MkdirAll(r.scratch, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", err
	}
	g := gitRunner{repo: r, dir: dir}
	if err := g.initBare(ctx); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "refs", "heads"), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func (r *repository) returnComparison(dir string) {
	r.compMu.Lock()
	r.compPool = append(r.compPool, dir)
	r.compMu.Unlock()
}

func (r *repository) landOne(ctx context.Context, token string, key landingKey) {
	defer r.readObjects()()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}
	_, _ = r.land(ctx, g, key.base, key.below, key.head)
}

func (r *repository) landBatch(ctx context.Context, token string, keys []landingKey) {
	defer r.readObjects()()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}
	var stdin bytes.Buffer
	stdin.Grow(len(keys) * 130)
	for _, key := range keys {
		stdin.WriteString(key.base)
		stdin.WriteByte(' ')
		stdin.WriteString(key.head)
		stdin.WriteByte('\n')
	}
	if len(keys) == 0 || ctx.Err() != nil {
		return
	}
	merged, ok := g.mergeTreeFullBatch(ctx, stdin.Bytes())
	if !ok {
		return
	}
	trees := make([]string, 0, len(merged))
	for i, result := range merged {
		if ctx.Err() != nil {
			return
		}
		if result.conflicted {
			continue
		}
		key := keys[i]
		_, _ = r.landings.get(ctx, key, func() (landing, error) {
			return landing{parent: key.base, tree: result.tree}, nil
		})
		trees = append(trees, result.tree)
	}
	r.prepareLandingDiffs(ctx, g, keys[0].base, trees)
}

func (r *repository) judgeBatch(ctx context.Context, token, base string, questions []Question, finish func(i int, res judgeResult)) {
	defer r.workedN(ctx, int64(len(questions)))
	defer r.readObjects()()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		for i := range questions {
			finish(i, judgeResult{err: err})
		}
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}

	toCheck := make([]pendingStep, 0, len(questions))
	for i, q := range questions {
		if err := ctx.Err(); err != nil {
			finish(i, judgeResult{err: err})
			continue
		}
		l, err := r.land(ctx, g, base, q.Below, q.Head)
		if err != nil {
			finish(i, judgeResult{err: err})
			continue
		}
		if l.stale {
			finish(i, judgeResult{err: errStackNotUpToDate})
			continue
		}
		if l.conflicted {
			finish(i, judgeResult{verdict: VerdictChangeConflictsBase, files: l.conflicts})
			continue
		}
		toCheck = append(toCheck, pendingStep{index: i, parent: l.parent, change: l.tree})
	}
	if len(toCheck) == 0 {
		return
	}

	needMerge := make([]pendingStep, 0, len(toCheck))
	for _, item := range toCheck {
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		if cd, err := r.changeDiff(ctx, g, item.parent, item.change); err == nil && cd.eligible {
			if ps, err := r.protSummary(ctx, g, item.parent, questions[item.index].Protected); err == nil && canShortCircuitClean(cd, ps) {
				r.shortCircuits.Add(1)
				finish(item.index, judgeResult{verdict: VerdictClean, files: []string{}})
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		item.change, err = r.landingCommit(ctx, g, item.parent, item.change)
		if err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		needMerge = append(needMerge, item)
	}
	if len(needMerge) == 0 {
		return
	}
	if err := ctx.Err(); err != nil {
		for _, item := range needMerge {
			finish(item.index, judgeResult{err: err})
		}
		return
	}

	var step1Stdin bytes.Buffer
	step1Stdin.Grow(len(needMerge) * 82)
	for _, item := range needMerge {
		step1Stdin.WriteString(item.change)
		step1Stdin.WriteByte(' ')
		step1Stdin.WriteString(questions[item.index].Protected)
		step1Stdin.WriteByte('\n')
	}
	oursList, ok := g.mergeTreeFullBatch(ctx, step1Stdin.Bytes())
	var fallbacks []pendingStep
	if !ok {
		fallbacks = needMerge
	}

	type pendingStep3 struct {
		item   pendingStep
		ours   mergeResult
		before beforeEntry
	}
	var step3Items []pendingStep3
	for i, ours := range oursList {
		item := needMerge[i]
		prot := questions[item.index].Protected
		if !ours.conflicted {
			finish(item.index, judgeResult{verdict: VerdictClean, files: []string{}})
			continue
		}
		if hasMovedAsideSuffix(ours, item.change, prot) {
			fallbacks = append(fallbacks, item)
			continue
		}
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		b, err := r.beforeStep(ctx, g, item.parent, prot)
		if err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		if !b.before.conflicted {
			finish(item.index, judgeResult{verdict: VerdictConflict, files: normalNames(ours.paths)})
			continue
		}
		step3Items = append(step3Items, pendingStep3{item: item, ours: ours, before: b})
	}

	if len(step3Items) > 0 {
		var step3Stdin bytes.Buffer
		step3Stdin.Grow(len(step3Items) * 126)
		for _, s := range step3Items {
			step3Stdin.WriteString(s.item.parent)
			step3Stdin.WriteString(" -- ")
			step3Stdin.WriteString(s.item.change)
			step3Stdin.WriteByte(' ')
			step3Stdin.WriteString(s.before.landed)
			step3Stdin.WriteByte('\n')
		}
		appliedList, step3OK := g.mergeTreeFullBatch(ctx, step3Stdin.Bytes())
		for i, s := range step3Items {
			if !step3OK || appliedList[i].conflicted {
				fallbacks = append(fallbacks, s.item)
				continue
			}
			caused, err := (&comparison{g: g}).compare(ctx, s.item.parent, s.item.change, s.ours, s.before.before, appliedList[i])
			if err == nil && len(caused) == 0 {
				finish(s.item.index, judgeResult{verdict: VerdictClean, files: []string{}})
				continue
			}
			fallbacks = append(fallbacks, s.item)
		}
	}

	for _, item := range fallbacks {
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		v, files, err := g.steps(ctx, item.parent, item.change, questions[item.index].Protected)
		finish(item.index, judgeResult{verdict: v, files: files, err: err})
	}
}

func (r *repository) judgeUnchanged(ctx context.Context, token, base string, q Question) (Verdict, []string, error) {
	defer r.worked(ctx)
	defer r.readObjects()()
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true, unchanged: true}
	if err := g.initBare(ctx); err != nil {
		return "", nil, err
	}
	return g.judge(ctx, base, q)
}

func (r *repository) forwardMergeOnly(ctx context.Context, via remote, base string, pair ForwardMergePair) (ForwardMergeAnswer, error) {
	defer r.worked(ctx)
	defer r.readObjects()()
	g := gitRunner{repo: r, dir: r.dir, via: via, shared: true}
	baseOnly, err := g.isAncestor(ctx, pair.From, pair.To)
	if err != nil {
		return ForwardMergeAnswer{}, err
	}
	out, err := g.run(ctx, nil, "rev-list", "--no-commit-header", "--format=%H %T %P", "--end-of-options", pair.From+".."+pair.To, "^"+base, "--")
	if err != nil {
		return ForwardMergeAnswer{}, fmt.Errorf("read the commits that %s adds: %w", pair.To, err)
	}
	merges := []string{}
	var added map[string]bool
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		commit := strings.Fields(line)
		if len(commit) == 0 {
			continue
		}
		if len(commit) != 4 {
			baseOnly = false
		}
		if len(commit) < 4 {
			continue
		}
		if added == nil {
			list, err := g.run(ctx, nil, "rev-list", "--end-of-options", pair.To, "^"+base, "--")
			if err != nil {
				return ForwardMergeAnswer{}, fmt.Errorf("read the commits that %s adds to the base: %w", pair.To, err)
			}
			shas := strings.Fields(string(list))
			added = make(map[string]bool, len(shas))
			for _, sha := range shas {
				added[sha] = true
			}
		}
		baseMerge := false
		for _, parent := range commit[2:] {
			if !added[parent] {
				baseMerge = true
				break
			}
		}
		if !baseMerge {
			baseOnly = false
			continue
		}
		if len(commit) > 4 {
			merges = append(merges, commit[0])
			continue
		}
		conflict, err := r.conflictMerges.get(ctx, commit[0], func() (bool, error) {
			if pause := remergePause; pause != nil {
				pause(commit[0])
			}
			out, err := g.run(ctx, nil, "merge-tree", "--write-tree", "--", commit[2], commit[3])
			if exitOne(err) {
				return true, nil
			}
			if err != nil {
				return false, fmt.Errorf("merge the parents of %s again: %w", commit[0], err)
			}
			tree := strings.TrimSpace(string(out))
			if !shaRule.MatchString(tree) {
				return false, fmt.Errorf("git merge-tree returned no tree for the parents of %s", commit[0])
			}
			return tree != commit[1], nil
		})
		if err != nil {
			return ForwardMergeAnswer{}, err
		}
		if conflict {
			merges = append(merges, commit[0])
			if baseOnly {
				adds, err := g.addsBaseAncestry(ctx, added, commit[2], commit[3])
				if err != nil {
					return ForwardMergeAnswer{}, err
				}
				baseOnly = adds
			}
		}
	}
	return ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: baseOnly && len(merges) == 0, BaseMergesOnly: baseOnly, ConflictMerges: merges}, nil
}

func (g *gitRunner) addsBaseAncestry(ctx context.Context, added map[string]bool, first, second string) (bool, error) {
	for _, parents := range [][2]string{{first, second}, {second, first}} {
		if added[parents[0]] {
			continue
		}
		held, err := g.isAncestor(ctx, parents[0], parents[1])
		if err != nil {
			return false, err
		}
		if !held {
			return true, nil
		}
	}
	return false, nil
}

func (r *repository) maintain(ctx context.Context) (held time.Duration, droppedStore bool, err error) {
	droppedStore = r.storeOver()
	if droppedStore {
		storeBytes, _ := diskUse(r.store(), -1)
		trashBytes, _ := diskUse(filepath.Join(r.dir, maintenanceTrash), -1)
		slog.Info("merge window: a maintenance pass drops the comparison store", "repository", r.dir, "store_bytes", storeBytes, "trash_bytes", trashBytes, "store_packs", packCount(filepath.Join(r.store(), "pack")))
	}
	trash := r.newTrash("pass-")
	if trash != "" {
		defer func() {
			if removeErr := removeAll(trash); removeErr != nil {
				err = errors.Join(err, removeErr)
				r.fetch.Lock()
				defer r.fetch.Unlock()
				r.owedTrash = append(r.owedTrash, trash)
				r.packsOwed.Store(true)
			}
		}()
	}
	g := gitRunner{repo: r, dir: r.dir}
	var output string
	var rolled []listedPack
	packs, err := r.pruneFetchedRefs(ctx, g, trash)
	if err == nil {
		if pause := repackPause; pause != nil {
			pause()
		}
		output, rolled, err = r.writeRollUp(ctx, g, trash, packs)
	}
	held, dropErr := r.dropRolled(trash, output, rolled, droppedStore)
	return held, droppedStore, errors.Join(err, dropErr)
}

func (r *repository) writeRollUp(ctx context.Context, g gitRunner, trash string, packs []listedPack) (output string, rolled []listedPack, err error) {
	rolled = rollUp(packs)
	if len(rolled) == 0 {
		return "", nil, nil
	}
	picked := make(map[string]bool, len(rolled))
	for _, p := range rolled {
		picked[p.base] = true
	}
	var stdin bytes.Buffer
	for _, p := range packs {
		if !picked[p.base] {
			stdin.WriteByte('^')
		}
		stdin.WriteString(filepath.Base(p.base))
		stdin.WriteString(".pack\n")
	}
	if trash == "" {
		return "", nil, fmt.Errorf("the pass could make no folder in %s", filepath.Join(r.dir, maintenanceTrash))
	}
	tmp, err := os.MkdirTemp(trash, "roll-up-")
	if err != nil {
		return "", nil, err
	}
	out, err := g.execute(ctx, stdin.Bytes(), false, "pack-objects", "--stdin-packs", "--delta-base-offset", "-q", "--", filepath.Join(tmp, "pack"))
	if err != nil {
		return "", nil, err
	}
	hash := strings.TrimSpace(string(out))
	if !shaRule.MatchString(hash) {
		return "", nil, fmt.Errorf("git pack-objects named no pack it wrote: %q", hash)
	}
	name := "pack-" + hash
	installed := filepath.Join(r.dir, "objects", "pack", name)
	finished := true
	for _, ext := range []string{".pack", ".idx"} {
		if _, statErr := os.Stat(installed + ext); errors.Is(statErr, os.ErrNotExist) {
			finished = false
		} else if statErr != nil {
			return "", nil, statErr
		}
	}
	if finished {
		if f, mkErr := os.OpenFile(installed+".promisor", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); mkErr == nil {
			if closeErr := f.Close(); closeErr != nil {
				return "", nil, closeErr
			}
		} else if !errors.Is(mkErr, os.ErrExist) {
			return "", nil, mkErr
		}
		return installed, slices.DeleteFunc(rolled, func(p listedPack) bool { return p.base == installed }), nil
	}
	written := filepath.Join(tmp, name)
	if err := os.WriteFile(written+".promisor", nil, 0o600); err != nil {
		return "", nil, err
	}
	var renamed []string
	for _, ext := range []string{".pack", ".rev", ".promisor", ".idx"} {
		if ext == ".rev" {
			if _, statErr := os.Stat(written + ext); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
		}
		if renameErr := os.Rename(written+ext, installed+ext); renameErr != nil {
			for _, path := range renamed {
				renameErr = errors.Join(renameErr, os.Remove(path))
			}
			return "", nil, renameErr
		}
		renamed = append(renamed, installed+ext)
	}
	return installed, rolled, nil
}

func (r *repository) pruneFetchedRefs(ctx context.Context, g gitRunner, trash string) ([]listedPack, error) {
	r.fetch.Lock()
	defer r.releaseFetch()
	if err := r.collectTrash(trash); err != nil {
		return nil, err
	}
	r.owedTrash = nil
	out, err := g.run(ctx, nil, "for-each-ref", "--sort=-refname", "--format=%(refname)", "--", fetchedRefs)
	if err != nil {
		return nil, err
	}
	if refs := strings.Fields(string(out)); len(refs) > keepFetchedRefs {
		var deletes bytes.Buffer
		for _, ref := range refs[keepFetchedRefs:] {
			fmt.Fprintf(&deletes, "delete %s\n", ref)
		}
		if _, err := g.run(ctx, deletes.Bytes(), "update-ref", "--stdin"); err != nil {
			return nil, err
		}
	}
	if _, err := g.run(ctx, nil, "pack-refs", "--all", "--prune"); err != nil {
		return nil, err
	}
	packs, err := r.listPacks()
	return slices.DeleteFunc(packs, func(p listedPack) bool {
		_, owed := r.owedPacks[p.base]
		return owed
	}), err
}

func (r *repository) collectTrash(trash string) error {
	trashes := filepath.Join(r.dir, maintenanceTrash)
	entries, err := os.ReadDir(trashes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if trash == "" {
			if err := os.RemoveAll(filepath.Join(trashes, name)); err != nil {
				return err
			}
		} else if name != filepath.Base(trash) {
			if err := moveTrash(filepath.Join(trashes, name), filepath.Join(trash, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *repository) dropRolled(trash, output string, rolled []listedPack, store bool) (time.Duration, error) {
	r.fetch.Lock()
	defer r.releaseFetch()
	for _, pack := range rolled {
		r.owedPacks[pack.base] = pack
	}
	delete(r.owedPacks, output)
	r.packsOwed.Store(true)
	asked := time.Now()
	if !r.lockObjects(func() bool { return store || r.clonePacksOver() }) {
		return 0, nil
	}
	err := r.retirePacks(trash)
	r.packsOwed.Store(err != nil || len(r.owedTrash) > 0)
	switch {
	case store:
		err = errors.Join(err, r.dropStore(trash))
	case r.sweepOwed.Load():
		err = errors.Join(err, r.sweepBase(trash))
	}
	r.objects.Unlock()
	return time.Since(asked), err
}

func (r *repository) retirePacks(trash string) error {
	var err error
	for _, base := range slices.Sorted(maps.Keys(r.owedPacks)) {
		retirable, packErr := r.owedPacks[base].retirable()
		if retirable {
			for _, ext := range packExtensions {
				packErr = errors.Join(packErr, discardPackFile(base+ext, trash))
			}
		}
		if packErr != nil {
			err = errors.Join(err, packErr)
			continue
		}
		delete(r.owedPacks, base)
	}
	remnants, listErr := r.packRemnants()
	err = errors.Join(err, listErr)
	for _, path := range remnants {
		err = errors.Join(err, discardPackFile(path, trash))
	}
	return err
}

func discardPackFile(path, trash string) error {
	if fault := packFileFault; fault != nil {
		if err := fault(path); err != nil {
			return err
		}
	}
	if trash != "" && os.Rename(path, filepath.Join(trash, filepath.Base(path))) == nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (g *gitRunner) execute(ctx context.Context, stdin []byte, withRemote bool, args ...string) ([]byte, error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "merge.renormalize=false", "-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-c", "credential.helper=", "-c", "core.attributesFile=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if withRemote {
		config = append(config, "-c", "protocol.https.allow=always", "-c", "remote.origin.url="+g.repo.url, "-c", "remote.origin.promisor=true", "-c", "remote.origin.partialclonefilter=blob:none")
		if g.repo.fileOrigin {
			config = append(config, "-c", "protocol.file.allow=always")
		}
		if g.repo.httpOrigin {
			config = append(config, "-c", "protocol.http.allow=always")
		}
		if sub := gitSubcommand(args); sub != "fetch" && sub != "push" && g.repo.stall > 0 {
			config = append(config, "-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime="+strconv.Itoa(max(1, int(g.repo.stall/time.Second))))
		}
	}
	cmd := exec.CommandContext(ctx, "git", append(config, args...)...)
	cmd.Dir = g.dir
	cmd.WaitDelay = gitWaitDelay
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + g.repo.home, "XDG_CONFIG_HOME=" + g.repo.home, "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C", "GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
	if g.shared {
		env = append(env, "GIT_OBJECT_DIRECTORY="+g.repo.store(), "GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(g.repo.dir, "objects"))
	}
	var auth string
	if withRemote && g.via.token != "" {
		auth = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.via.token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	var proxyPassword string
	if withRemote && g.via.proxy != nil {
		authority, err := g.repo.proxyAuthority(g.via.proxy.CA)
		if err != nil {
			return nil, err
		}
		env = append(env, "HTTPS_PROXY="+g.via.proxy.URL, "GIT_SSL_CAINFO="+authority, "GIT_HTTP_PROXY_AUTHMETHOD=basic")
		proxyPassword = g.via.proxy.password()
	}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	started := time.Now()
	err := cmd.Run()
	g.repo.recordGit(gitSubcommand(args), time.Since(started))
	if err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		message := strings.TrimSpace(stderr.String())
		for _, secret := range []string{g.via.token, auth, proxyPassword} {
			if secret != "" {
				message = strings.ReplaceAll(message, secret, "[redacted]")
			}
		}
		if len(message) > 2048 {
			message = message[:2048]
		}
		return stdout.Bytes(), &gitError{cause: err, message: message}
	}
	return stdout.Bytes(), nil
}

func (g *gitRunner) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return g.execute(ctx, stdin, true, args...)
}

func (g *gitRunner) local(ctx context.Context, args ...string) ([]byte, error) {
	return g.execute(ctx, nil, false, args...)
}

func (g *gitRunner) isAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := g.run(ctx, nil, "merge-base", "--is-ancestor", "--", ancestor, commit)
	if err == nil {
		return true, nil
	}
	if exitOne(err) {
		return false, nil
	}
	return false, err
}

func (g *gitRunner) initBare(ctx context.Context) error {
	_, err := g.local(ctx, "init", "--bare", "--quiet", "--template=", "--object-format="+g.repo.objectFormat(), "--", g.dir)
	return err
}

type gitError struct {
	cause   error
	message string
}

func (e *gitError) Error() string {
	if e.message == "" {
		return "git: " + e.cause.Error()
	}
	return "git: " + e.message
}

func (e *gitError) Unwrap() error { return e.cause }

func exitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func (r *repository) proxyAuthority(ca string) (string, error) {
	sum := sha256.Sum256([]byte(ca))
	path := filepath.Join(r.home, "proxy-authority-"+hex.EncodeToString(sum[:16])+".pem")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	temp, err := os.CreateTemp(r.home, ".proxy-authority-*")
	if err != nil {
		return "", fmt.Errorf("write the proxy's authority: %w", err)
	}
	_, err = temp.WriteString(ca)
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return "", fmt.Errorf("write the proxy's authority: %w", err)
	}
	return path, nil
}
