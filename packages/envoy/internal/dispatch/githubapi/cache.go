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
	// Together these bounds keep retained bodies at at most 64 MiB, with room for many open
	// issues. A larger answer is still forwarded, but must not displace that many small ones.
	proxyCacheEntries   = 256
	proxyCacheBodyLimit = 256 << 10
	// Preserve the client's ordinary 1 MiB read limit; workflow runs have their larger bound.
	proxyResponseLimit = 1 << 20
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
	body   []byte
	status int
	header http.Header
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
// clock is nil in production (time.Now); tests advance it without real sleeps.
type responseCache struct {
	mu      sync.Mutex
	entries map[responseKey]*list.Element
	lru     list.List
	pending map[responseKey]*pendingResponse
	clock   func() time.Time
}

func (c *responseCache) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

func (c *responseCache) read(ctx context.Context, key responseKey, fetch func(string) (proxyResponse, error)) (proxyResponse, error) {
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
	if pending := c.pending[key]; pending != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return proxyResponse{}, ctx.Err()
		case <-pending.done:
			return pending.answer, pending.err
		}
	}
	pending := &pendingResponse{done: make(chan struct{})}
	if c.pending == nil {
		c.pending = make(map[responseKey]*pendingResponse)
	}
	c.pending[key] = pending
	c.mu.Unlock()

	etag := ""
	if previous != nil {
		etag = previous.answer.header.Get("ETag")
	}
	answer, err := fetch(etag)
	revalidated := err == nil && answer.status == http.StatusNotModified && previous != nil
	if revalidated {
		// GitHub may omit ETag on a 304; keep the old validator in that case. Content-Type
		// belongs to the stored representation, not to the empty 304 response.
		nextETag := answer.header.Get("ETag")
		answer = previous.answer
		if nextETag != "" && nextETag != etag {
			answer.header = answer.header.Clone()
			answer.header.Set("ETag", nextETag)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.entries[key]
	if err == nil && answer.status == http.StatusOK && len(answer.body) <= proxyCacheBodyLimit {
		if !revalidated {
			// Keep only what is served and the validator, not GitHub's other headers.
			answer.header = http.Header{
				"Content-Type": {answer.header.Get("Content-Type")},
				"Etag":         {answer.header.Get("ETag")},
			}
		}
		if element != nil {
			entry := element.Value.(*cachedResponse)
			entry.answer, entry.validated = answer, c.now()
			c.lru.MoveToFront(element)
		} else {
			if c.entries == nil {
				c.entries = make(map[responseKey]*list.Element)
			}
			c.entries[key] = c.lru.PushFront(&cachedResponse{key: key, answer: answer, validated: c.now()})
			if c.lru.Len() > proxyCacheEntries {
				oldest := c.lru.Back()
				delete(c.entries, oldest.Value.(*cachedResponse).key)
				c.lru.Remove(oldest)
			}
		}
	} else if element != nil {
		delete(c.entries, key)
		c.lru.Remove(element)
	}
	pending.answer, pending.err = answer, err
	delete(c.pending, key)
	close(pending.done)
	return answer, err
}
