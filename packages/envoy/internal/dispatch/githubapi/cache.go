package githubapi

import (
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
	// The cache keeps at most 256 answers, each at most 256 KiB as forwarded, and at most 16 MiB
	// of bodies together. A larger answer is still forwarded, but must not displace many small
	// ones. The common answers are far smaller: on cybermonklabs/legion a pull request read
	// 22,390 bytes, an issue 8,790, and a trimmed page of 62 check runs 9,468, so 256 pull
	// requests take about 5.6 MB. 16 MiB leaves room for 256 answers of 64 KiB, a pull request
	// with a long description among them, while answers near the per-answer bound can hold only
	// 64 entries, a quarter of the 64 MiB the first two bounds alone would allow.
	proxyCacheEntries   = 256
	proxyCacheBodyLimit = 256 << 10
	proxyCacheBytes     = 16 << 20
	// Preserve the client's ordinary 1 MiB read limit for an answer forwarded as GitHub sent it;
	// a trimmed answer has its larger bound (trimmedResponseLimit).
	proxyResponseLimit = 1 << 20
	// A shared read ends here whatever its readers do. No reader's cancellation ends it, since
	// others may wait on it, and the client bounds only the GitHub call: a read stalled before
	// that call (the shared rate-limit read on a database connection that stopped answering)
	// would otherwise hold its path for every later reader. Thirty seconds is the web app's
	// request deadline, which ended the first reader's read before reads were shared, and lies
	// past the client's own bound on the GitHub call (githubapp.RequestTimeout).
	proxySharedReadTimeout = 30 * time.Second
)

// Every signed-in person reads the same App data, so all of them share this process's cache.
// The path includes its query; the client namespaces it so another App/API client cannot reuse
// an answer read with different credentials. The server uses one client for all these reads.
var proxyResponses responseCache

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

type cachedResponse struct {
	key       responseKey
	answer    proxyResponse
	validated time.Time
}

type pendingResponse struct {
	done   chan struct{}
	answer proxyResponse
	err    error
}

// Entries and in-flight reads share a lock, so a miss cannot race a just-completed fetch. Bodies
// and headers are immutable once published; neither serving nor coalescing copies a body.
// bytes is the length of every kept body together, which proxyCacheBytes bounds.
// clock is nil in production (time.Now); tests advance it without real sleeps. readTimeout is
// zero in production (proxySharedReadTimeout); a test shortens it.
type responseCache struct {
	mu          sync.Mutex
	entries     map[responseKey]*list.Element
	lru         list.List
	bytes       int
	pending     map[responseKey]*pendingResponse
	clock       func() time.Time
	readTimeout time.Duration
}

func (c *responseCache) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// read answers key from its fresh entry, else from key's one shared fetch, which it starts when
// none runs. That fetch serves every reader that joins it, so, as the client's own shared reads
// do (githubapp's ttlCache.get), it keeps ctx's values but not its cancellation or deadline, and
// ends at the cache's own bound (proxySharedReadTimeout). Each reader, the one that started the
// fetch included, stops waiting when its own ctx ends, with ctx's error; the fetch still serves
// the others and the cache.
func (c *responseCache) read(ctx context.Context, key responseKey, fetch func(context.Context, string) (proxyResponse, error)) (proxyResponse, error) {
	c.mu.Lock()
	var previous *cachedResponse
	if element := c.entries[key]; element != nil {
		previous = element.Value.(*cachedResponse)
		c.lru.MoveToFront(element)
		if c.now().Sub(previous.validated) < proxyFreshWindow {
			c.mu.Unlock()
			return previous.answer, nil
		}
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return proxyResponse{}, err
	}
	pending := c.pending[key]
	if pending == nil {
		pending = &pendingResponse{done: make(chan struct{})}
		if c.pending == nil {
			c.pending = make(map[responseKey]*pendingResponse)
		}
		c.pending[key] = pending
		go c.fetchResponse(context.WithoutCancel(ctx), key, pending, previous, fetch)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return proxyResponse{}, ctx.Err()
	case <-pending.done:
		return pending.answer, pending.err
	}
}

// fetchResponse runs key's shared fetch under the cache's bound, sending previous's ETag when
// there is one, and publishes the answer to pending's readers and, when it may be kept, the cache.
func (c *responseCache) fetchResponse(ctx context.Context, key responseKey, pending *pendingResponse, previous *cachedResponse, fetch func(context.Context, string) (proxyResponse, error)) {
	timeout := c.readTimeout
	if timeout == 0 {
		timeout = proxySharedReadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	etag := ""
	if previous != nil {
		etag = previous.answer.etag
	}
	answer, err := fetch(ctx, etag)
	if err == nil && answer.status == http.StatusNotModified && previous != nil {
		// GitHub may omit ETag on a 304; keep the old validator in that case. Content-Type
		// belongs to the stored representation, not to the empty 304 response.
		nextETag := answer.etag
		answer = previous.answer
		if nextETag != "" {
			answer.etag = nextETag
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.entries[key]
	if err == nil && answer.status == http.StatusOK && len(answer.body) <= proxyCacheBodyLimit {
		if element != nil {
			entry := element.Value.(*cachedResponse)
			c.bytes += len(answer.body) - len(entry.answer.body)
			entry.answer, entry.validated = answer, c.now()
			c.lru.MoveToFront(element)
		} else {
			if c.entries == nil {
				c.entries = make(map[responseKey]*list.Element)
			}
			c.entries[key] = c.lru.PushFront(&cachedResponse{key: key, answer: answer, validated: c.now()})
			c.bytes += len(answer.body)
		}
		// The answer just kept, at the front, never leaves here: alone it is at most
		// proxyCacheBodyLimit, below proxyCacheBytes.
		for c.lru.Len() > proxyCacheEntries || c.bytes > proxyCacheBytes {
			c.remove(c.lru.Back())
		}
	} else if element != nil {
		c.remove(element)
	}
	pending.answer, pending.err = answer, err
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
