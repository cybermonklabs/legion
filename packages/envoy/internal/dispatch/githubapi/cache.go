package githubapi

import (
	"bytes"
	"container/list"
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const (
	// Fifteen seconds absorbs repeated reads from open pages without hiding a changed pull or
	// check result for long. Older entries are validated rather than trusted indefinitely.
	proxyFreshWindow = 15 * time.Second
	// Once due for validation, a kept answer can cover a short GitHub failure or rate limit.
	proxyStaleIfError = 10 * time.Minute
	// The cache keeps at most 256 answers, each at most 256 KiB as forwarded, and at most 16 MiB
	// of bodies together. A larger answer is forwarded but not kept, so it cannot displace many
	// small ones. The common answers are far smaller: on cybermonklabs/legion a pull request read
	// 22,390 bytes, an issue 8,790, and a trimmed page of 62 check runs 9,468, so 256 pull
	// requests take about 5.6 MB. 16 MiB leaves room for 256 answers of 64 KiB, a pull request
	// with a long description among them, while answers near the per-answer bound can hold only
	// 64 entries rather than the 64 MiB the first two bounds alone would allow.
	proxyCacheEntries   = 256
	proxyCacheBodyLimit = 256 << 10
	proxyCacheBytes     = 16 << 20
	// A shared read ends here whatever its readers do. No reader's cancellation ends it, since
	// others may wait on it, and the client bounds only the GitHub call: a read stalled before
	// that call (the shared rate-limit read on a database connection that stopped answering)
	// would otherwise hold its path for every later reader. Thirty seconds is the web app's
	// request deadline, and lies past the client's own bound on the GitHub call
	// (githubapp.RequestTimeout).
	proxySharedReadTimeout = 30 * time.Second
	// A repository with no installation or a suspended one is answered 404 GITHUB_APP_NOT_INSTALLED
	// for this long without a lookup. Each lookup spends the App's own rate limit, which
	// every installation's lookups and mints share. The client caches only an active installation.
	proxyAbsentWindow = time.Minute
	// The absent set keeps at most this many repositories. An entry is a repository's name, a
	// time and a flag, about a hundred bytes, so the set stays under 30 KB. A link names a
	// repository with no active installation far less often than 256 times a minute; past the
	// bound, the entry whose window ends soonest leaves, which costs that repository one more lookup.
	proxyAbsentRepositories = 256
)

// Every signed-in person reads the same App data, so all of them share this process's cache.
// The path includes its query; the client namespaces it so another App/API client cannot reuse
// an answer read with different credentials. The server uses one client for all these reads.
var proxyResponses = newResponseCache()

type responseKey struct {
	client *githubapp.Client
	path   string
}

type proxyResponse struct {
	body        []byte
	status      int
	contentType string
	etag        string
}

// proxyRead holds a response and, if validation failed but the cache served it anyway,
// the answer's age and the cause of the failed validation.
type proxyRead struct {
	proxyResponse
	keptAge      time.Duration
	failedStatus int
	failedErr    error
	limited      *githubapp.RateLimitError
}

type cachedResponse struct {
	key       responseKey
	answer    proxyResponse
	validated time.Time
	stale     bool // A related answer changed; validate without losing the last validation time.
}

// A pendingResponse is one shared fetch in flight. stale is set when a changed answer of another
// read makes what this fetch brings stale before it lands (fetchResponse's stales), so the answer
// is kept already due for validation rather than fresh for proxyFreshWindow.
type pendingResponse struct {
	done   chan struct{}
	answer proxyRead
	err    error
	stale  bool
}

type absentInstallation struct {
	until     time.Time
	suspended bool
}

// Entries and in-flight reads share the lock, so a miss cannot race a just-completed fetch.
// Bodies and headers are immutable once published; neither serving nor coalescing copies a body.
// bytes is the length of every kept body together, which proxyCacheBytes bounds. absent holds
// the cause and expiry of a repository's missing or suspended installation, by client and
// owner/repo. proxyAbsentWindow and proxyAbsentRepositories bound the window and the set.
type responseCache struct {
	mu          sync.Mutex
	entries     map[responseKey]*list.Element
	lru         list.List
	bytes       int
	pending     map[responseKey]*pendingResponse
	absent      map[responseKey]absentInstallation
	clock       func() time.Time
	readTimeout time.Duration
}

// newResponseCache is an empty cache on the real clock with the production read bound; a test
// replaces clock or readTimeout before its first read.
func newResponseCache() *responseCache {
	return &responseCache{
		entries:     map[responseKey]*list.Element{},
		pending:     map[responseKey]*pendingResponse{},
		absent:      map[responseKey]absentInstallation{},
		clock:       time.Now,
		readTimeout: proxySharedReadTimeout,
	}
}

// read answers key from its fresh entry, else from key's one shared fetch, which it starts when
// none runs. That fetch serves every reader that joins it, so, as the client's own shared reads
// do (githubapp's ttlCache.get), it keeps ctx's values but not its cancellation or deadline, and
// ends at the cache's own bound (readTimeout). Each reader, the one that started the fetch
// included, stops waiting when its own ctx ends, with ctx's error; the fetch still serves the
// others and the cache. stales, when set, names by path the entries of the same client that a
// changed 200 for key makes stale (fetchResponse).
func (c *responseCache) read(ctx context.Context, key responseKey, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	c.mu.Lock()
	if element := c.entries[key]; element != nil {
		entry := element.Value.(*cachedResponse)
		c.lru.MoveToFront(element)
		if !entry.stale && c.clock().Sub(entry.validated) < proxyFreshWindow {
			answer := entry.answer
			c.mu.Unlock()
			return proxyRead{proxyResponse: answer}, nil
		}
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return proxyRead{}, err
	}
	pending := c.pending[key]
	if pending == nil {
		pending = &pendingResponse{done: make(chan struct{})}
		c.pending[key] = pending
		go c.fetchResponse(context.WithoutCancel(ctx), key, pending, stales, fetch)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return proxyRead{}, ctx.Err()
	case <-pending.done:
		return pending.answer, pending.err
	}
}

// fetchResponse runs key's shared fetch under the cache's bound and publishes the answer to
// pending's readers and, when it may be kept, the cache. It validates the entry the cache holds
// for key when it starts: its ETag goes as If-None-Match, and a 304 renews its answer. A 200 whose
// body is not that entry's makes stale every entry, and every fetch in flight, that stales names,
// so the next read of each asks GitHub with its ETag rather than answering from before the change.
// A GitHub 5xx, rate limit or read with no answer can serve a non-stale entry without renewing
// its age. A stale entry stays in the cache for conditional validation, not as a fallback.
func (c *responseCache) fetchResponse(ctx context.Context, key responseKey, pending *pendingResponse, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) {
	ctx, cancel := context.WithTimeout(ctx, c.readTimeout)
	defer cancel()
	c.mu.Lock()
	var held *proxyResponse
	if element := c.entries[key]; element != nil {
		answer := element.Value.(*cachedResponse).answer
		held = &answer
	}
	c.mu.Unlock()
	etag := ""
	if held != nil {
		etag = held.etag
	}
	answer, err := fetch(ctx, etag)
	if err == nil && answer.status == http.StatusNotModified && held != nil {
		// GitHub may omit ETag on a 304; keep the old validator in that case. Content-Type
		// belongs to the stored representation, not to the empty 304 response.
		nextETag := answer.etag
		answer = *held
		if nextETag != "" {
			answer.etag = nextETag
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil && answer.status == http.StatusOK && stales != nil && (held == nil || !bytes.Equal(held.body, answer.body)) {
		for _, element := range c.entries {
			if entry := element.Value.(*cachedResponse); entry.key.client == key.client && stales(entry.key.path) {
				entry.stale = true
			}
		}
		for other, fetching := range c.pending {
			if other.client == key.client && stales(other.path) {
				fetching.stale = true
			}
		}
	}
	now := c.clock()
	result := proxyRead{proxyResponse: answer}
	element := c.entries[key]
	if err == nil && answer.status == http.StatusOK && len(answer.body) <= proxyCacheBodyLimit {
		if element != nil {
			entry := element.Value.(*cachedResponse)
			c.bytes += len(answer.body) - len(entry.answer.body)
			entry.answer, entry.validated, entry.stale = answer, now, pending.stale
			c.lru.MoveToFront(element)
		} else {
			c.entries[key] = c.lru.PushFront(&cachedResponse{key: key, answer: answer, validated: now, stale: pending.stale})
			c.bytes += len(answer.body)
		}
		// The answer just kept, at the front, never leaves here: alone it is at most
		// proxyCacheBodyLimit, below proxyCacheBytes.
		for c.lru.Len() > proxyCacheEntries || c.bytes > proxyCacheBytes {
			c.remove(c.lru.Back())
		}
	} else if element != nil {
		upstreamFailure := answer.status/100 == 5
		limited, rateLimited := githubapp.AsRateLimit(err)
		var failedErr error // the error of a read GitHub did not answer
		if githubapp.NoAnswer(err) {
			failedErr = err
		}
		if !upstreamFailure && !rateLimited && failedErr == nil {
			c.remove(element)
		} else {
			entry := element.Value.(*cachedResponse)
			if age := now.Sub(entry.validated); !entry.stale && age <= proxyStaleIfError {
				result = proxyRead{proxyResponse: entry.answer, keptAge: age, failedStatus: answer.status, failedErr: failedErr, limited: limited}
				err = nil
			}
		}
	}
	pending.answer, pending.err = result, err
	delete(c.pending, key)
	close(pending.done)
}

// remove drops element's entry from the cache and its body from the cache's byte count. The caller
// holds c.mu.
func (c *responseCache) remove(element *list.Element) {
	entry := element.Value.(*cachedResponse)
	delete(c.entries, entry.key)
	c.lru.Remove(element)
	c.bytes -= len(entry.answer.body)
}

// knownAbsent reports whether the lookup found no active installation less than
// proxyAbsentWindow ago. If so, suspended distinguishes a suspended installation from none.
func (c *responseCache) knownAbsent(repository responseKey) (suspended, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.absent[repository]
	return entry.suspended, ok && c.clock().Before(entry.until)
}

// rememberAbsent records that a lookup found no active installation. It keeps at most
// proxyAbsentRepositories such repositories: a new one first drops those whose window has passed,
// then, at the bound, the one whose window ends soonest.
func (c *responseCache) rememberAbsent(repository responseKey, suspended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if _, held := c.absent[repository]; !held && len(c.absent) >= proxyAbsentRepositories {
		var soonest responseKey
		var soonestUntil time.Time
		for key, entry := range c.absent {
			until := entry.until
			if !now.Before(until) {
				delete(c.absent, key)
			} else if soonestUntil.IsZero() || until.Before(soonestUntil) {
				soonest, soonestUntil = key, until
			}
		}
		if len(c.absent) >= proxyAbsentRepositories {
			delete(c.absent, soonest)
		}
	}
	c.absent[repository] = absentInstallation{until: now.Add(proxyAbsentWindow), suspended: suspended}
}
