package conflicts

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// maintainEvery is how many fetches, comparisons and forward-merge answers a repository runs
// between two maintenance passes. Each fetch arrives from the promisor remote as a pack of its
// own, and holds commits and trees the clone already has as well as new ones, so without a pass
// the volume and the pack count grow with the worker's uptime. A pass rolls the small packs, those
// that came in since the packs above them were written, into one while fetches and comparisons go
// on, and holds questions off only for its third stage, when it moves the rolled packs aside,
// renames alone (maintain). A question the answer cache holds is no work, so the count runs slow
// while the comparisons write fast: on 2026-12-22 the pod dispatch-merge-window-749fbf46d-wh6vl
// ran no cybermonklabs/legion pass in its 97 minutes. So the passes also fall where the store
// check finds the comparison store, the trash or the packs over their bounds (storeOver,
// clonePacksOver).
var maintainEvery int64 = 32768

// storeBudget is how many bytes of the volume a repository's comparison store (comparisonStore) and
// maintenanceTrash may take before a maintenance pass drops the store and deletes them all, base
// move or none (maintain, dropStore). Each question the worker judges, each landing, staging and
// forward-merge re-merge writes the trees, conflict blobs and squash commits of its merges into
// the store, and the blobs its merges lack arrive there from the promisor remote. On 2026-12-22
// (INFRA-7964) the worker's 20 GiB volume went from 8.7% at 20:22Z to 99.9% at 21:52Z, 4.4 to 7.9
// GiB per 30 minutes, about 270 MiB a minute at most, while cybermonklabs/legion's base stayed at
// one commit; on the next pod, the base move of 23:13:46Z moved the 71 minutes of loose objects
// before it into maintenanceTrash, which held 11.2 GiB at 23:38Z, since no pass came to delete it,
// beside 3.0 GB of packs. A replay of 910 of its questions put 1,355 KiB of loose objects and 846
// KiB of lazily fetched blobs in the store per question and 299 KiB of fetched commits and trees in
// the clone's own packs, so the store and trash take about 240 MiB a minute of that at most: 2 GiB
// is about eight minutes of it, which makes a pass for the store no more often than that, and
// holds a clone's store and trash to about 2 GiB and what arrives while a pass runs.
var storeBudget int64 = 2 << 30

// storePackLimit is how many packs the comparison store may hold before a maintenance pass drops
// it, as over storeBudget. Each lazy fetch of the blobs a merge lacks is a pack of its own: the
// legion clone of 2026-12-22 held 3,203 packs of 0.9 MiB each on average after 97 minutes, about
// 33 a minute, and every git that looks for an object the clone lacks reads the index of each.
// 1024 is about half an hour of them, and about 1 GiB beside the budget's 2.
var storePackLimit = 1024

// clonePackLimit is how many packs the clone's own objects may hold before the store check starts
// a maintenance pass, which rolls the small ones into one (rollUp). Each fetch of a request's new
// commits is a pack of its own; a pass leaves a few, the geometric progression of rollCount.
var clonePackLimit = 256

// storeCheckEvery is how many units of work (workedN) a repository runs between two checks of its
// comparison store, maintenanceTrash and packs (storeOver, clonePacksOver). A unit is a question
// git judges, a fetch or a forward-merge answer; an answer from the cache is none, so the peak of
// 2026-12-22 was about 110 units a minute beside about 240 MiB a minute of store growth. 128 then
// checks about every 70 seconds, while the store grows by about 280 MiB, so the store and trash
// reach storeBudget and about 0.3 GiB before a check starts the pass that drops them. A check
// reads the volume's use first (statfs) and walks the store and trash only where the volume uses
// more than the budget.
var storeCheckEvery int64 = 128

// comparisonStore is the clone's comparison store, an object directory beside its own objects that
// every git of a comparison, a landing, a staging and a forward-merge answer writes into, with the
// clone's objects as its alternate (execute): the trees, conflict blobs and squash commits of their
// merges as loose objects, and the packs of the blobs those merges lack, which git fetches from the
// promisor remote into it. So the clone's own objects are only what its fetches brought, and what
// is derived from them is in the store: a base move moves its loose objects aside (moveBase), and a
// pass that finds it or the trash over its bounds drops it whole (storeOver, dropStore). It is on the
// clone's volume, so moving it into maintenanceTrash is a rename. git ignores a directory it does
// not know in a bare repository, and create's RemoveAll of the clone takes it too.
const comparisonStore = "comparison-objects"

// landingCacheSize bounds how many kept landings a repository retains in memory until its base
// moves (enterBase).
const landingCacheSize = 8192

// beforeCacheSize bounds how many kept step-2 base merges a repository retains in memory until its
// base moves (enterBase).
const beforeCacheSize = 8192

// renameCacheSize bounds how many kept (base, change) rename maps a repository retains in memory
// until its base moves (enterBase).
const renameCacheSize = 8192

// blobHashCacheSize bounds how many unlabelled blob hashes a repository retains in memory.
// Blob OIDs are immutable content hashes, so entries never go stale, and a base move keeps them.
const blobHashCacheSize = 65536

// conflictMergeCacheSize bounds the re-merge verdicts kept per repository. Each verdict
// depends only on its merge commit and names no object of the comparison store, so base moves keep
// it.
const conflictMergeCacheSize = 8192

// maxHaveCommits bounds how many known-present commit SHAs a repository caches in memory.
const maxHaveCommits = 100_000

// maintainTimeout bounds one maintenance pass, which no request's deadline governs. A pass holds
// the questions off only during its third stage, while it moves the rolled packs aside, so a long
// roll-up costs them nothing, while a pass the bound stops removes no pack and leaves the clone to
// grow. A pass rolls what came in since the last pass and, where that holds more than half the
// object count of a larger pack, that pack too (rollCount): most passes rewrite only the small
// packs, a pass that takes in the largest pack rewrites the whole clone, and an object is
// rewritten about log2 of the clone's growth times.
const maintainTimeout = 30 * time.Minute

// maintenanceTrash is the directory in a clone that holds the trash of each maintenance pass and
// of each base move: on the clone's volume, so moving a pack file or a comparison store there is a
// rename. git ignores a directory it does not know in a bare repository, and create's RemoveAll of
// the clone takes it too.
const maintenanceTrash = "maintenance-trash"

// repackPause is nil in production. A test sets it (export_test.go's PauseRepack) to stop each
// maintenance pass just before its roll-up (writeRollUp), where the pass holds no lock.
var repackPause func()

// baseMovePause is nil in production. A test sets it (export_test.go's PauseBaseMove) to stop
// each enterBase just before it moves the base to base (moveBase), where it holds no lock.
var baseMovePause func(base string)

// remergePause is nil in production. A test sets it (export_test.go's PauseRemerge) to stop each
// re-merge of a forward-merge answer, of the merge commit merge, just before its git merge-tree
// (forwardMergeOnly), where it holds the store's read lock and the merge's flight in the re-merge
// memo.
var remergePause func(merge string)

// gitWaitDelay bounds how long a git command takes to return once its context has ended, which
// kills git, or once git has exited on its own (exec.Cmd.WaitDelay). A process git started, such
// as the fetch of a lazy promisor blob read and that fetch's upload-pack, can live on holding
// git's output pipes, and execute would otherwise wait for it to exit while its caller holds the
// store's read lock, which keeps a base move and a maintenance pass's third stage, and then every
// question, waiting. Once the delay has run, os/exec closes those pipes, whether or not that
// process still runs, and execute returns what it read; a git that had exited with success then
// answers an error that wraps exec.ErrWaitDelay, since its output may be cut short. A serial test
// shortens it through export_test.go's SetGitWaitDelay.
var gitWaitDelay = 10 * time.Second

// fetchedRefs holds a ref for each commit the clone fetched, refs/fetched/<stamp>/<sha>, where
// <stamp> is the fetch's time in nanoseconds since 1970, in 20 digits. git's fetch offers the
// server the commits its refs reach, so with them a fetch transfers only what the clone lacks;
// with none, every fetch would bring the whole history of what it asks for again.
const fetchedRefs = "refs/fetched/"

// keepFetchedRefs is how many fetched refs a maintenance pass keeps: those of the latest fetches,
// by their stamps. A commit's own dates are its author's to choose, so they order nothing here.
var keepFetchedRefs = 1024

// A repository is one owner/name's bare, blobless clone. fetch serializes fetches, a maintenance
// pass's trash collection, ref pruning and pack listing, and a base move's renames, and is taken
// before objects for the pass's third stage and for a base move, so no fetch runs while they move
// files aside. objects lets comparisons read and write the comparison store together, and gives a
// maintenance pass the clone alone while it moves the rolled packs aside, with the comparison
// store where it or the trash is over its bounds (storeOver), and a base move while it clears the
// kept results and moves the comparison store's loose objects aside. base is the base whose results the kept landings,
// step-2 merges, renames, change diffs and protected-head summaries hold, nil before the first
// (enterBase). Comparisons borrow bare repositories from compPool under
// scratch, so simultaneous questions cannot move each other's change, priority and landed names,
// which also label conflict markers. maintaining is set while a pass runs, and maintenance counts
// the running passes; maintainAt is the work count MaintainAfter placed the next pass at, 0 for
// none. statsMu guards gitStats, passes and baseMoves, what the repository did for Stats.
type repository struct {
	fetch            sync.Mutex
	objects          sync.RWMutex
	work             atomic.Int64
	maintainAt       atomic.Int64
	maintaining      atomic.Bool
	maintenance      sync.WaitGroup
	dir              string
	scratch          string
	home             string
	url              string
	fileOrigin       bool
	haveCommits      map[string]bool
	compMu           sync.Mutex
	compPool         []string
	landings         *memoCache[landingKey, landing]
	befores          *memoCache[beforeKey, beforeEntry]
	renames          *memoCache[renameKey, map[string]string]
	unlabelledHashes *memoCache[string, [32]byte]
	conflictMerges   *memoCache[string, bool]
	changeDiffs      *memoCache[changeDiffKey, *diffSummary]
	protMeta         *memoCache[beforeKey, *protSummary]
	shortCircuits    atomic.Int64
	base             atomic.Pointer[string]
	statsMu          sync.Mutex
	gitStats         map[string]GitCommandStats
	passes           []MaintenancePass
	baseMoves        []BaseMove
	// format is the object format the repository's clone is made in, sha1 or sha256: the format
	// of the commits a fetch names (objectFormatOf), else what the clone on disk reads as, recorded
	// by create; nil before the first clone. Every comparison repository is made in it, since git
	// fetches into no repository of another format. Written under r.fetch.
	format atomic.Pointer[string]
}

// store is the clone's comparison store (comparisonStore).
func (r *repository) store() string {
	return filepath.Join(r.dir, comparisonStore)
}

// objectFormat is the object format the repository's clone and comparisons are made in: the one
// create recorded, else sha1.
func (r *repository) objectFormat() string {
	if format := r.format.Load(); format != nil {
		return *format
	}
	return "sha1"
}

// objectFormatOf is the object format a whole commit id is spelled in: sha256 for 64 hex digits,
// sha1 for 40, and "" for anything else (shaRule).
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

// A gitRunner runs git in dir. A shared runner's git reads the clone's objects and writes into its
// comparison store (repository.store), as do the promisor fetches of the blobs its merges lack:
// its dir is a comparison repository, or the clone for a forward-merge answer. via is how its
// remote calls reach the origin.
type gitRunner struct {
	repo      *repository
	dir       string
	via       remote
	shared    bool
	unchanged bool
}

// remote is how one request's git reaches the origin: the token its Basic credential carries, and
// the proxy it goes through, nil for none.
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

// memoCache is a bounded LRU cache with per-key singleflight deduplication. Successful values are
// kept; transient errors remove the in-flight entry so later callers retry.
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

// lookupBatch returns cached values for keys already present in c (updating LRU order) and
// the deduplicated list of keys not found in c.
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

// putBatch stores all entries in c under one lock acquisition.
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

// repository answers the clone of repo, refusing a repo that is not exactly <owner>/<name>
// (parseRepo) or whose directory would leave the git root. An owner never starts with a dot, so
// the clones cannot meet the worker's own .home and .comparisons directories.
func (h *handler) repository(repo string) (*repository, error) {
	repo, err := parseRepo(repo)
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
	// dir is built from rel, which the check above holds equal to owner/name, so it is the same
	// path. CodeQL's go/path-injection query takes rel as sanitized once filepath.IsLocal(rel)
	// holds (its IsLocalCheck), and every path of the clone, the maintenance pass's trash and the
	// comparison store among them, is built from dir.
	dir := filepath.Join(h.gitDir, rel)
	r := &repository{
		dir:              dir,
		scratch:          filepath.Join(h.gitDir, ".comparisons"),
		home:             filepath.Join(h.gitDir, ".home"),
		url:              h.origin + "/" + repo + ".git",
		fileOrigin:       strings.HasPrefix(h.origin, "file://"),
		haveCommits:      make(map[string]bool),
		landings:         newMemoCache[landingKey, landing](landingCacheSize),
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

// prepareAll makes the clone on first use and fetches, in one fetch, each commit of groups that
// the clone lacks, with its history and no file contents. Where that fetch fails, it fetches each
// group's commits on their own, so a commit the origin no longer serves fails only the groups that
// name it. It answers one error per group, nil where the clone holds the group's commits.
func (r *repository) prepareAll(ctx context.Context, via remote, groups [][]string) []error {
	errs := make([]error, len(groups))
	err := r.prepare(ctx, via, slices.Concat(groups...))
	if err == nil {
		return errs
	}
	if len(groups) == 1 {
		errs[0] = err
		return errs
	}
	for i, group := range groups {
		errs[i] = r.prepare(ctx, via, group)
	}
	return errs
}

// prepare makes the clone on first use and fetches, in one fetch, each of shas the clone lacks.
func (r *repository) prepare(ctx context.Context, via remote, shas []string) error {
	fetched, err := r.fetchMissing(ctx, via, shas)
	if fetched {
		r.worked(ctx)
	}
	return err
}

// recordHaveCommit remembers that sha exists in the clone. Callers must hold r.fetch.
func (r *repository) recordHaveCommit(sha string) {
	if r.haveCommits[sha] {
		return
	}
	if len(r.haveCommits) >= maxHaveCommits {
		clear(r.haveCommits)
	}
	r.haveCommits[sha] = true
}

func (r *repository) fetchMissing(ctx context.Context, via remote, shas []string) (bool, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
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
	_, err = g.run(ctx, nil, append([]string{"fetch", "--no-tags", "--no-write-fetch-head", "--filter=blob:none", "--", "origin"}, refspecs...)...)
	if err == nil {
		for _, sha := range toFetch {
			r.recordHaveCommit(sha)
		}
	}
	return true, err
}

// create makes the clone when it has none, in the object format named, the format of the commits
// the request names, or with none named the format already recorded, else sha1. It initialises a
// repository beside the clone and renames it into place, so a setup that stops part of the way
// leaves no clone; a directory with no HEAD is no clone and is replaced, and what the repository
// kept of it, its known commits, its kept results and its base, goes with it. An empty clone of the
// other format than named, which a request that named no commit (a staging-ref delete) made before
// the format was known, is replaced too, since git fetches into no repository of another format:
// under the objects lock, which callers take after r.fetch as moveBase does, so no question reads
// it, and with the pooled comparison repositories, made in its format. A clone that holds objects
// is kept, and the request fails at its fetch, as for a commit the origin lacks: the worker's API
// takes a whole commit of either length from its caller, and one of the wrong length must not wipe
// the clone's commits and kept results. The clone's remote lives in no file: every git call names
// it (execute). It then makes the comparison store where the clone has none (ensureStore). Callers
// must hold r.fetch.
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
	r.befores.clear()
	r.renames.clear()
	r.unlabelledHashes.clear()
	r.conflictMerges.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
	r.base.Store(nil)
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

// ensureStore makes the clone's comparison store where it has none: in a new clone, and after a
// pass dropped the store and could not make the next (dropStore).
func (r *repository) ensureStore() error {
	if err := os.MkdirAll(r.store(), 0o700); err != nil {
		return fmt.Errorf("make the comparison store: %w", err)
	}
	return nil
}

// holdsObjects answers whether the clone holds an object, loose or packed (git count-objects): one
// its fetches brought, since what comparisons write is in the comparison store.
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

// worked counts one fetch, comparison or forward-merge answer, and starts a maintenance pass after
// every maintainEvery of them, or where the store check finds the comparison store, the trash or
// the clone's packs over their bounds.
func (r *repository) worked(ctx context.Context) {
	r.workedN(ctx, 1)
}

// workedN counts n worked operations and starts a maintenance pass when the counter reaches the
// count MaintainAfter placed or, with none placed, crosses a multiple of maintainEvery. Where it
// starts none and the counter crosses a multiple of storeCheckEvery, it checks the comparison
// store, maintenanceTrash and the clone's packs while no pass runs, and starts a pass where the
// store or trash is over its bounds (storeOver), which then drops the store and deletes the trash
// (maintain), or where the clone holds more than clonePackLimit packs (clonePacksOver), which the
// pass rolls. Its callers hold no lock of r.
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

// errOverBudget stops a walk of diskUse once it has counted more than its limit.
var errOverBudget = errors.New("over the store budget")

// storeOver answers whether the clone's comparison store holds more than storePackLimit packs, or
// it and maintenanceTrash take more than storeBudget bytes of the volume (diskUse). Where the
// volume as a whole uses no more than storeBudget (statfs), they cannot either, and it walks
// neither. It takes no lock.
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

// diskUse answers how many bytes of the volume the files and directories under dir take, each its
// size rounded up to whole 4 KiB blocks, as the volume's blocks hold them, and whether that is
// more than limit, where it stops counting; a negative limit counts everything. An entry it cannot
// read counts nothing.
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

// clonePacksOver answers whether the clone's own objects hold more than clonePackLimit packs.
func (r *repository) clonePacksOver() bool {
	return packCount(filepath.Join(r.dir, "objects", "pack")) > clonePackLimit
}

// packCount answers how many packs the pack directory dir holds: its .pack files, none where it
// cannot read dir.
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

// startMaintenance starts a maintenance pass in a goroutine of its own, which r.maintenance
// counts, so the work that made the pass due waits for none of it. It starts none while a pass of
// r runs. The pass keeps ctx's values but not its cancellation: maintainTimeout bounds it. The
// pass's Started is the moment this call starts it, inside the work that made it due, and not the
// later moment its goroutine first runs, so a replay that times that work counts the pass in it.
func (r *repository) startMaintenance(ctx context.Context) {
	if !r.maintaining.CompareAndSwap(false, true) {
		slog.Info("merge window: a maintenance pass is due while another runs, so none starts", "repository", r.dir)
		return
	}
	started := time.Now()
	r.maintenance.Go(func() {
		defer r.maintaining.Store(false)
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

// enterBase readies r's kept results for a comparison request at base, once prepareAll has
// fetched the request's commits and before anything lands or is judged; a forward-merge request
// reads no kept result and does not call it (forwardAll). The kept landings, step-2 merges,
// renames, change diffs and protected-head summaries hold the results of r.base, and name objects
// the comparisons wrote into the comparison store. A request at that base keeps them, and so does
// a request at an older base, one the recorded base descends from: its heads land again beside the
// newer base's results, which the requests after it still use. Any other base, a newer one, the
// first r sees, or one with no tie to the recorded base, as after a force-push, moves the base: no
// question asks the old base's results again, since their keys carry the base, so the move clears
// them, records base, and moves the comparison store's loose objects aside for the next
// maintenance pass to delete, keeping its packs
// (moveBase). Stats lists each move.
//
// It moves nothing where precedes answers an error, as when ctx has ended or git fails, or where
// ctx has ended before the move: a move then could take the base back from a newer one and clear
// the results the requests after it still use. Where another request moves the base between its
// read and its move (moveBase answers moved false), it reads the base that request recorded and
// decides again, so a request at a base newer than both still records its own, and its heads land
// once.
func (r *repository) enterBase(ctx context.Context, base string) {
	for {
		recorded := r.recordedBase()
		if base == recorded {
			return
		}
		if recorded != "" {
			older, err := r.precedes(ctx, base, recorded)
			if err != nil && ctx.Err() == nil {
				slog.Warn("merge window: kept the base, since git could not tell whether the request's base precedes it", "repository", r.dir, "error", err)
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
		started := time.Now()
		held, moved, err := r.moveBase(recorded, base)
		if !moved {
			continue
		}
		move := BaseMove{Started: started, HeldSeconds: held.Seconds()}
		if err != nil {
			move.Error = err.Error()
			slog.Warn("merge window: a base move failed", "repository", r.dir, "error", err, "held_seconds", move.HeldSeconds)
		} else {
			slog.Info("merge window: base move", "repository", r.dir, "held_seconds", move.HeldSeconds)
		}
		r.recordBaseMove(move)
		return
	}
}

// recordedBase answers the base whose results r keeps, "" before the first.
func (r *repository) recordedBase() string {
	if base := r.base.Load(); base != nil {
		return *base
	}
	return ""
}

// precedes answers whether base is an ancestor of recorded, which differs from it: true where
// git's merge-base --is-ancestor exits 0, false where it exits with status 1, and the error of any
// other end, a ctx that has ended among them, on which enterBase keeps the recorded base. git
// reads it with no remote, so it fetches nothing, under the store's read lock, as a forward-merge
// answer's git runs, so no pass's third stage moves a pack under it.
func (r *repository) precedes(ctx context.Context, base, recorded string) (bool, error) {
	r.objects.RLock()
	defer r.objects.RUnlock()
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

// moveBase moves r's base from recorded to base. It acquires r.fetch first and then r.objects's
// write lock, as a maintenance pass's third stage does, so no git process runs in the repository
// meanwhile. Where another request moved the base while it waited for them, it does nothing and
// answers moved false, and enterBase decides again from the base that request recorded. Else it
// clears the kept results (clearKept), records base, and moves each loose-object directory of the
// comparison store into a new base- directory of maintenanceTrash, or deletes it under the lock
// where it cannot move it or make that directory, so no kept result names a moved loose object
// after. It keeps the store's packs, the blobs its merges fetched, which the heads still asked
// about read again. It deletes nothing else, and the next pass collects its trash (collectTrash).
// It answers how long it held r.objects, from asking for its lock to releasing it.
func (r *repository) moveBase(recorded, base string) (held time.Duration, moved bool, err error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	asked := time.Now()
	r.objects.Lock()
	defer func() {
		r.objects.Unlock()
		held = time.Since(asked)
	}()
	if r.recordedBase() != recorded {
		return 0, false, nil
	}
	r.clearKept()
	r.base.Store(&base)
	store := r.store()
	loose := looseDirs(store)
	if len(loose) == 0 {
		return 0, true, nil
	}
	trash := ""
	trashes := filepath.Join(r.dir, maintenanceTrash)
	if os.MkdirAll(trashes, 0o700) == nil {
		if made, mkErr := os.MkdirTemp(trashes, "base-"); mkErr == nil {
			trash = made
		}
	}
	for _, name := range loose {
		dir := filepath.Join(store, name)
		if trash != "" && os.Rename(dir, filepath.Join(trash, name)) == nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return 0, true, err
		}
	}
	return 0, true, nil
}

// looseDirs answers the loose-object directories of the object directory objects, objects/<xx>
// for two hex digits xx, none where it cannot read objects.
func looseDirs(objects string) []string {
	entries, _ := os.ReadDir(objects)
	var loose []string
	for _, entry := range entries {
		if ok, _ := filepath.Match("[0-9a-f][0-9a-f]", entry.Name()); ok {
			loose = append(loose, entry.Name())
		}
	}
	return loose
}

// clearKept clears the kept landings, step-2 merges, renames, change diffs and protected-head
// summaries, which name objects the comparisons wrote into the comparison store. Kept blob hashes,
// known commits and conflict-merge verdicts name objects of the clone's own packs, or no object at
// all, so they stay. Its caller holds r.objects's write lock, which every git that reads or writes
// the store runs under with a read lock for as long as it uses a kept result, so a question after
// it finds no kept result and lands again.
func (r *repository) clearKept() {
	r.landings.clear()
	r.befores.clear()
	r.renames.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
}

// dropStore clears the kept results (clearKept), moves the whole comparison store into trash, or
// deletes it where trash is "" or it cannot move it there, and makes an empty one in its place
// (ensureStore). Every object in the store is one a comparison, landing, staging or re-merge wrote,
// which the next that needs it writes again, or a blob the promisor remote serves, which the next
// merge that lacks it fetches again. Its caller holds r.fetch, which every fetch runs under, and
// r.objects's write lock, so no git reads or writes the store while it moves it. Where it cannot
// make the empty store, each question fails until a request's fetch makes it (create).
func (r *repository) dropStore(trash string) error {
	r.clearKept()
	store := r.store()
	if trash == "" || os.Rename(store, filepath.Join(trash, comparisonStore)) != nil {
		if err := os.RemoveAll(store); err != nil {
			return fmt.Errorf("delete the comparison store: %w", err)
		}
	}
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

// landOne keeps the landing of key in r's kept landings, landing it as judgeBatch does: under the
// store's read lock, in a pooled comparison repository. It answers nothing, since a landing that
// fails is not kept and the judgeBatch that asks for it lands it again and answers its error, and
// counts no work for maintenance, which that judgeBatch counts per question.
func (r *repository) landOne(ctx context.Context, token string, key landingKey) {
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}
	_, _ = r.land(ctx, g, key.base, key.below, key.head)
}

// judgeBatch answers a sub-batch of questions using a pooled comparison repository, kept landings
// per (base, below, head), exact disjoint-path short-circuiting, batched full Step-1 and Step-3
// merge-tree --stdin calls, and kept step-2 base merges per (parent, protected).
func (r *repository) judgeBatch(ctx context.Context, token, base string, questions []Question) []judgeResult {
	results := make([]judgeResult, len(questions))
	defer r.workedN(ctx, int64(len(questions)))
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		for i := range results {
			results[i].err = err
		}
		return results
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}

	toCheck := make([]pendingStep, 0, len(questions))
	for i, q := range questions {
		if err := ctx.Err(); err != nil {
			results[i].err = err
			continue
		}
		l, err := r.land(ctx, g, base, q.Below, q.Head)
		if err != nil {
			results[i].err = err
			continue
		}
		if l.stale {
			results[i].err = errStackNotUpToDate
			continue
		}
		if l.conflicted {
			results[i] = judgeResult{verdict: VerdictChangeConflictsBase, files: l.conflicts}
			continue
		}
		toCheck = append(toCheck, pendingStep{index: i, parent: l.parent, change: l.change})
	}
	if len(toCheck) == 0 {
		return results
	}

	// Step A: Disjoint-path short-circuit (canShortCircuitClean). It skips the change's own Step-1
	// merge and Step 3, from raw-diff summaries kept per (parent, change) and per
	// (parent, protected); the kept Step-2 merge of (parent, protected) still runs once per pair.
	needMerge := make([]pendingStep, 0, len(toCheck))
	for _, item := range toCheck {
		if err := ctx.Err(); err != nil {
			results[item.index].err = err
			continue
		}
		if cd, err := r.changeDiff(ctx, g, item.parent, item.change); err == nil && cd.eligible {
			if ps, err := r.protSummary(ctx, g, item.parent, questions[item.index].Protected); err == nil && canShortCircuitClean(cd, ps) {
				r.shortCircuits.Add(1)
				results[item.index] = judgeResult{verdict: VerdictClean, files: []string{}}
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			results[item.index].err = err
			continue
		}
		needMerge = append(needMerge, item)
	}
	if len(needMerge) == 0 {
		return results
	}
	if err := ctx.Err(); err != nil {
		for _, item := range needMerge {
			results[item.index].err = err
		}
		return results
	}

	// Step B: Full Step-1 batch via merge-tree --write-tree -z --stdin. A failed batch sends every
	// question to Step D.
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
			results[item.index] = judgeResult{verdict: VerdictClean, files: []string{}}
			continue
		}
		if hasMovedAsideSuffix(ours, item.change, prot) {
			fallbacks = append(fallbacks, item)
			continue
		}
		if err := ctx.Err(); err != nil {
			results[item.index].err = err
			continue
		}
		b, err := r.beforeStep(ctx, g, item.parent, prot)
		if err != nil {
			results[item.index] = judgeResult{err: err}
			continue
		}
		if !b.before.conflicted {
			results[item.index] = judgeResult{verdict: VerdictConflict, files: normalNames(ours.paths)}
			continue
		}
		step3Items = append(step3Items, pendingStep3{item: item, ours: ours, before: b})
	}

	// Step C: Batched Step-3 attempt 0 via merge-tree --write-tree -z --stdin. A step-3 conflict,
	// a non-empty or failed step-3 comparison or a batch error falls back to Step D, as does a
	// moved-aside path in Step B.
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
				results[s.item.index] = judgeResult{verdict: VerdictClean, files: []string{}}
				continue
			}
			// Any non-empty caused set (or compare error) falls back to exact named-ref g.steps()
			// (covering attempt 1 find-renames=1%, custom conflict-marker-size, etc.).
			fallbacks = append(fallbacks, s.item)
		}
	}

	// Step D: Exact named-ref fallback for any remaining items.
	for _, item := range fallbacks {
		if err := ctx.Err(); err != nil {
			results[item.index].err = err
			continue
		}
		v, files, err := g.steps(ctx, item.parent, item.change, questions[item.index].Protected)
		results[item.index] = judgeResult{verdict: v, files: files, err: err}
	}
	return results
}

// judgeUnchanged answers q in a fresh comparison repository of its own using the original
// uncached, unbatched method.
func (r *repository) judgeUnchanged(ctx context.Context, token, base string, q Question) (Verdict, []string, error) {
	defer r.worked(ctx)
	r.objects.RLock()
	defer r.objects.RUnlock()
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

// forwardMergeOnly returns both carry rules as a ForwardMergeAnswer for pair. Both require From
// to be an ancestor of To and every added commit that base lacks to be a merge of the base: a
// commit of exactly two parents, at least one of which base holds, in either order.
// BaseMergesOnly holds whatever tree each merge of the base records: a clean merge, a conflict's
// resolution, or a merge that adds an edit. ForwardMergeOnly holds only where each such merge's
// parents also merge again cleanly to the tree it records. A commit beside a base commit its other
// parent already holds brings no base commit in (addsBaseAncestry): it counts only where it
// records that other parent's tree, so it hides no edit, as git merge --no-ff with the base first
// or jj new main@origin @ makes it before the base moves.
// It also lists every conflict merge among From..To that base lacks, even when From is not an
// ancestor or another new commit prevents carry: a merge of the base that has more than two
// parents or cannot be re-merged cleanly to its recorded tree.
// Re-merges can fetch blobs under token and write objects into the comparison store, which the
// next comparison's base move moves aside, as loose objects (moveBase), or a pass that finds the store over its bounds
// (dropStore). The range reads only the requested base, not r's recorded base, and the memo keeps
// each re-merge's verdict by merge SHA. Moving the recorded base
// invalidates neither, so forwardAll need not enterBase. A re-merge whose context ends answers
// that error (execute), which the memo does not keep, so the next request re-merges it again.
func (r *repository) forwardMergeOnly(ctx context.Context, via remote, base string, pair ForwardMergePair) (ForwardMergeAnswer, error) {
	defer r.worked(ctx)
	r.objects.RLock()
	defer r.objects.RUnlock()
	g := gitRunner{repo: r, dir: r.dir, via: via, shared: true}
	baseOnly, err := g.isAncestor(ctx, pair.From, pair.To)
	if err != nil {
		return ForwardMergeAnswer{}, err
	}
	// Each commit as its SHA, its tree and its parents, one line each.
	out, err := g.run(ctx, nil, "rev-list", "--no-commit-header", "--format=%H %T %P", "--end-of-options", pair.From+".."+pair.To, "^"+base, "--")
	if err != nil {
		return ForwardMergeAnswer{}, fmt.Errorf("read the commits that %s adds: %w", pair.To, err)
	}
	merges := []string{}
	// What To adds to base, read at the first commit with a parent to place: every parent of a
	// commit To reaches is reached from To, so base holds such a parent exactly when it is not
	// among them.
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
		// A merge of the base: base holds one of its parents, the first (commit[2]) or a later one.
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
			// Merging a parent the other holds never conflicts, so a conflict merge beside such a
			// parent records another tree than the other parent's: an edit no base commit brought.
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

// addsBaseAncestry answers whether a commit of the parents first and second brings base commits
// in: whether a parent the base holds, one that added lacks, is not an ancestor of the other
// parent.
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

// maintain rolls the clone's small promisor packs into one, keeps keepFetchedRefs fetched refs,
// those of the latest fetches, and deletes what the repository's base moves and earlier passes
// left in maintenanceTrash. The roll-up keeps every object of the packs it rolls, whether a ref
// reaches it or not. The clone's own objects are only what its fetches brought, since a fetch from
// a promisor remote always keeps its pack: what comparisons, landings, stagings and the re-merges
// of forward-merge answers write, and the blobs their merges fetch, go into the comparison store
// (comparisonStore), whose loose objects the kept results name. Those live until a comparison
// request moves the repository's base (enterBase), which moves them into maintenanceTrash, where
// the next pass deletes them; the store's packs, the fetched blobs, stay. The whole store lives
// until a pass finds, as it starts, that the store holds more than storePackLimit packs or it and
// maintenanceTrash take more than storeBudget (storeOver): that pass drops the store and the kept
// results in its third stage (dropStore), and deletes them in its fourth, so the store stays
// bounded while the base stays still. A pass that finds them within their bounds keeps the store
// and every kept result. It makes
// its own trash directory in maintenanceTrash, then runs in four stages, and holds comparisons off
// in only the third:
//   - under the fetch lock alone, which a base move holds while it renames into maintenanceTrash,
//     it moves into its trash directory, or deletes where it has none, every other entry of
//     maintenanceTrash (collectTrash), prunes the fetched refs, packs the refs (since fetches
//     write refs), and lists the clone's finished, non-.keep packs with their object counts
//     (pruneFetchedRefs);
//   - with no lock, while comparisons and fetches go on, it picks the packs to roll up as git's
//     geometric repack does (rollUp), writes their objects into one new promisor pack with
//     `git pack-objects --stdin-packs` and installs it, deleting nothing (writeRollUp);
//   - under the fetch lock (taken first, so waiting for a fetch blocks no question) and then the
//     store's write lock, with no git process running in the repository, it moves into its trash
//     directory the rolled packs' files, the files of any pack with no .idx and no .keep, git's
//     temporary pack files, and, over the store's bounds, the comparison store (dropRolled);
//   - with no lock, it deletes its trash directory, which it also does when a stage fails.
//
// Where the first or second stage fails, the pass ends there, unless it found the stores over the
// budget: then it still runs the third stage, rolling nothing, so a volume that a failed roll-up
// finds full still frees the store.
//
// The order of its renames leaves a clone git reads wherever a pass stops: the new pack's .idx is
// installed last, so until it is there git sees no new pack, and a rolled pack is moved aside only
// in the third stage, its .idx first, after the new pack holding its objects is installed. git
// does not read the files of a pack with no .idx, which a stopped pass leaves, or git's temporary
// pack files (tmp_pack_, tmp_idx_, tmp_rev_), which a stopped pass or fetch leaves, and the next
// pass's third stage moves both aside (packRemnants).
//
// A pass rolls the packs that came in since the last pass and, where those hold more than half
// the objects of the next larger pack, that pack too, and so on up (rollCount), leaving the packs
// above as they are: a pass costs what came in since the last pass and the larger packs it takes
// in with it, and an object is rewritten about log2 of the clone's growth times. git's own ways to
// do this do not serve a promisor clone: `git repack --geometric=2` and `git multi-pack-index
// repack` (git maintenance's incremental-repack) both write the rolled promisor packs' objects
// into a pack with no .promisor, so once the rolled packs are gone `git fsck --connectivity-only`
// finds trees that link to blobs the clone lacks and may not fetch; `git repack -a` writes every
// promisor object again whatever --keep-pack keeps.
//
// It answers how long the third stage held the store, from asking for its lock to releasing it:
// how long the pass held the questions off; and whether it dropped the comparison store.
func (r *repository) maintain(ctx context.Context) (held time.Duration, droppedStore bool, err error) {
	droppedStore = r.storeOver()
	if droppedStore {
		storeBytes, _ := diskUse(r.store(), -1)
		trashBytes, _ := diskUse(filepath.Join(r.dir, maintenanceTrash), -1)
		slog.Info("merge window: a maintenance pass drops the comparison store", "repository", r.dir, "store_bytes", storeBytes, "trash_bytes", trashBytes, "store_packs", packCount(filepath.Join(r.store(), "pack")))
	}
	// Without a trash directory, dropRolled deletes the rolled packs and the comparison store
	// under the lock instead, and collectTrash deletes the entries of maintenanceTrash in place.
	trashes := filepath.Join(r.dir, maintenanceTrash)
	trash := ""
	if os.MkdirAll(trashes, 0o700) == nil {
		if made, mkErr := os.MkdirTemp(trashes, "pass-"); mkErr == nil {
			trash = made
		}
	}
	if trash != "" {
		defer func() { err = errors.Join(err, os.RemoveAll(trash)) }()
	}
	g := gitRunner{repo: r, dir: r.dir}
	var rolled []listedPack
	packs, err := r.pruneFetchedRefs(ctx, g, trash)
	if err == nil {
		if pause := repackPause; pause != nil {
			pause()
		}
		rolled, err = r.writeRollUp(ctx, g, trashes, packs)
	}
	if err != nil && !droppedStore {
		return 0, false, err
	}
	held, dropErr := r.dropRolled(trash, rolled, droppedStore)
	return held, droppedStore, errors.Join(err, dropErr)
}

// writeRollUp is a maintenance pass's second stage, which holds no lock. It writes the objects of
// the packs rollUp picks from packs into one new pack with `git pack-objects --stdin-packs`, which
// reads the picked packs' names and, each after a ^, those of the other listed packs, whose
// objects it leaves out. git runs with no remote, so it fetches nothing. It writes the pack into a
// directory of trashes, on the clone's volume, beside an empty .promisor, since each of its
// objects came from the promisor remote, and renames the files into objects/pack: the .pack, its
// .rev where git wrote one, the .promisor, and the .idx last, since git finds a pack by its .idx
// and reads its .promisor then. It deletes nothing, so a comparison or lazy fetch reading a rolled
// pack meanwhile still reads it, and runs no prune-packed. Where objects/pack already holds an
// .idx of the new pack's name, that pack holds the same objects: it installs nothing, marks that
// pack .promisor where no .promisor marks it, since its objects came from the promisor remote, and
// leaves it out of its answer. Where a rename fails, it removes what it renamed and answers the
// error, so the pass removes no rolled pack. It answers the rolled packs, none where rollUp picks
// none.
func (r *repository) writeRollUp(ctx context.Context, g gitRunner, trashes string, packs []listedPack) (rolled []listedPack, err error) {
	rolled = rollUp(packs)
	if len(rolled) == 0 {
		return nil, nil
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
	tmp, err := os.MkdirTemp(trashes, "roll-up-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	out, err := g.execute(ctx, stdin.Bytes(), false, "pack-objects", "--stdin-packs", "--delta-base-offset", "-q", "--", filepath.Join(tmp, "pack"))
	if err != nil {
		return nil, err
	}
	hash := strings.TrimSpace(string(out))
	if !shaRule.MatchString(hash) {
		return nil, fmt.Errorf("git pack-objects named no pack it wrote: %q", hash)
	}
	name := "pack-" + hash
	installed := filepath.Join(r.dir, "objects", "pack", name)
	if _, err := os.Stat(installed + ".idx"); err == nil {
		if f, mkErr := os.OpenFile(installed+".promisor", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); mkErr == nil {
			if closeErr := f.Close(); closeErr != nil {
				return nil, closeErr
			}
		} else if !errors.Is(mkErr, os.ErrExist) {
			return nil, mkErr
		}
		return slices.DeleteFunc(rolled, func(p listedPack) bool { return p.base == installed }), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	written := filepath.Join(tmp, name)
	if err := os.WriteFile(written+".promisor", nil, 0o600); err != nil {
		return nil, err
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
			return nil, renameErr
		}
		renamed = append(renamed, installed+ext)
	}
	return rolled, nil
}

// pruneFetchedRefs is a maintenance pass's first stage, under the fetch lock alone. It moves into
// trash, or deletes where trash is "", every other entry of maintenanceTrash (collectTrash), keeps
// keepFetchedRefs fetched refs, those of the latest fetches, and packs the refs (fetches write
// refs), then lists the clone's finished, non-.keep packs (listPacks), of which writeRollUp rolls
// up the small ones.
func (r *repository) pruneFetchedRefs(ctx context.Context, g gitRunner, trash string) ([]listedPack, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	if err := r.collectTrash(trash); err != nil {
		return nil, err
	}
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
	return r.listPacks()
}

// collectTrash moves into trash, a maintenance pass's own trash directory in maintenanceTrash,
// every other entry there: the base- directories of the base moves since the last pass, which
// hold the loose objects of the comparison store they moved aside (moveBase), and what a pass that
// stopped before deleting
// its trash left. With trash "", as where the pass could make no trash directory (a full volume),
// it deletes each entry in place, as dropRolled deletes the rolled packs, so the space they hold
// frees and a later pass can make its trash directory again. Its caller holds r.fetch, which a
// base move holds while it renames into maintenanceTrash, and one pass runs at a time
// (startMaintenance), so nothing renames into or reads an entry it moves or deletes.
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
			if err := os.Rename(filepath.Join(trashes, name), filepath.Join(trash, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropRolled is a maintenance pass's third stage. It moves the files of each pack of rolled whose
// .pack is still the file the pass listed into trash, its .idx first so no git that reads
// objects/pack again meets an .idx whose .pack is gone, then the files of each pack with no .idx
// and no .keep, which a stopped pass left, and git's temporary pack files (tmp_pack_, tmp_idx_,
// tmp_rev_), which a stopped pass or fetch left (packRemnants). Moving a file is a rename, which
// takes no time that grows with the file, so the pass deletes the files in its fourth stage, with
// no lock. It acquires r.fetch first (waiting for any running fetch blocks no question) and then
// r.objects's write lock, so no git process runs in the repository meanwhile: neither a fetch nor
// a comparison or lazy promisor fetch reads what it moves or writes a pack that has no .idx yet.
// Packs the pass did not roll, those added during its second stage among them, stay. Where it
// cannot move a pack's file, or trash is "", it deletes it under the lock. Each object of a pack it
// moves is in the pack the pass installed. With store, which the pass sets where it found the
// comparison store or trash over their bounds (storeOver), it then drops the kept results and
// moves the comparison store into trash (dropStore); without, it keeps the store and every kept
// result, which stay until the base moves (enterBase) or a later pass finds them over the bounds. It
// answers how long it held r.objects, from asking for its lock to releasing it.
func (r *repository) dropRolled(trash string, rolled []listedPack, store bool) (time.Duration, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	asked := time.Now()
	r.objects.Lock()
	var err error
	for _, pack := range rolled {
		cur, statErr := os.Stat(pack.base + ".pack")
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			err = errors.Join(err, statErr)
			continue
		}
		if !os.SameFile(pack.info, cur) {
			continue
		}
		for _, ext := range packExtensions {
			err = errors.Join(err, discardPackFile(pack.base+ext, trash))
		}
	}
	remnants, listErr := r.packRemnants()
	err = errors.Join(err, listErr)
	for _, path := range remnants {
		err = errors.Join(err, discardPackFile(path, trash))
	}
	if store {
		err = errors.Join(err, r.dropStore(trash))
	}
	r.objects.Unlock()
	return time.Since(asked), err
}

// discardPackFile moves the pack file at path into trash, or deletes it where it cannot or trash
// is "". A file that is not there is no error.
func discardPackFile(path, trash string) error {
	if trash != "" && os.Rename(path, filepath.Join(trash, filepath.Base(path))) == nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// execute is the only entry to git. No token is in argv, persisted config, or
// error output. Lazy promisor blob reads inherit the same per-request header.
// git's environment is this function's alone, none of the worker's own: no variable of the process
// (a GIT_DIR, a HOME, a locale, a proxy) changes what git reads, runs or prints, and Dispatch reads
// its environment only through cmd/dispatch's settings table (internal/textcheck). git finds its
// own helpers through its exec path. Remote calls name their origin without storing it.
// A git whose ctx ends is killed, and execute then answers ctx.Err() whatever git's exit was, so
// no caller reads a killed git's exit status as git's answer (exitOne). It returns within
// gitWaitDelay of that end, or of git's own exit, even where a process git started still holds
// git's output open; a git that exited with success then answers an error that wraps
// exec.ErrWaitDelay (gitWaitDelay).
func (g *gitRunner) execute(ctx context.Context, stdin []byte, withRemote bool, args ...string) ([]byte, error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "merge.renormalize=false", "-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-c", "credential.helper=", "-c", "core.attributesFile=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if withRemote {
		config = append(config, "-c", "protocol.https.allow=always", "-c", "remote.origin.url="+g.repo.url, "-c", "remote.origin.promisor=true", "-c", "remote.origin.partialclonefilter=blob:none")
		if g.repo.fileOrigin {
			config = append(config, "-c", "protocol.file.allow=always")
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
		// The token is a placeholder only the proxy can swap, so git reaches the origin through it
		// alone, trusting the one authority the proxy's certificate chains to, and sends the
		// proxy's password before the proxy asks for it.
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

// local runs git with no remote, so the call can fetch nothing: a commit the clone lacks fails it,
// where under the promisor remote git would fetch the commit lazily, with its whole history and no
// fetched ref (fetchMissing's probe reads absence this way).
func (g *gitRunner) local(ctx context.Context, args ...string) ([]byte, error) {
	return g.execute(ctx, nil, false, args...)
}

// isAncestor answers whether ancestor is an ancestor of commit, or the error of a git that could
// not tell.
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

// initBare makes the runner's directory an empty bare repository in its repository's object
// format (repository.objectFormat).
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

// proxyAuthority is the file GIT_SSL_CAINFO names for ca, a request's proxy authority: one file
// per certificate under the worker's git home, which every git call reads its configuration from
// and the clones cannot meet, written whole under a name of its own before it takes its name.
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
