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
	proxyFreshWindow        = 15 * time.Second
	proxyStaleIfError       = 10 * time.Minute
	proxyCacheEntries       = 256
	proxyCacheBodyLimit     = 256 << 10
	proxyCacheBytes         = 16 << 20
	proxySharedReadTimeout  = 30 * time.Second
	proxyAbsentWindow       = time.Minute
	proxyAbsentRepositories = 256
)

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

type proxyRead struct {
	proxyResponse
	keptAge      time.Duration
	failedStatus int
	failedErr    error
}

type cachedResponse struct {
	key       responseKey
	answer    proxyResponse
	validated time.Time
	stale     bool
	// revision is the revision of the stored facts under which the read that validated answer was
	// asked (readKept), "" for none.
	revision string
}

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

func newResponseCache() *responseCache {
	return &responseCache{
		entries:     map[responseKey]*list.Element{},
		pending:     map[responseKey]*pendingResponse{},
		absent:      map[responseKey]absentInstallation{},
		clock:       time.Now,
		readTimeout: proxySharedReadTimeout,
	}
}

func (c *responseCache) read(ctx context.Context, key responseKey, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	return c.readKept(ctx, key, "", stales, fetch)
}

// readKept is read, and where revision is not empty, it also answers an entry that a read under the
// same revision validated, however old, with no request: the stored facts name a revision where only
// receipts that the listener stored before their copies hold a head (HeldHeadFacts), and each receipt
// or copy that changes the head replaces it, so GitHub's answer is kept until then. A stale entry (a
// changed answer of the same commit, stales) is read again, as read reads it.
func (c *responseCache) readKept(ctx context.Context, key responseKey, revision string, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	c.mu.Lock()
	if element := c.entries[key]; element != nil {
		entry := element.Value.(*cachedResponse)
		c.lru.MoveToFront(element)
		if !entry.stale && (c.clock().Sub(entry.validated) < proxyFreshWindow || revision != "" && entry.revision == revision) {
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
		go c.fetchResponse(context.WithoutCancel(ctx), key, revision, pending, stales, fetch)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return proxyRead{}, ctx.Err()
	case <-pending.done:
		return pending.answer, pending.err
	}
}

func (c *responseCache) fetchResponse(ctx context.Context, key responseKey, revision string, pending *pendingResponse, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) {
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
			entry.answer, entry.validated, entry.stale, entry.revision = answer, now, pending.stale, revision
			c.lru.MoveToFront(element)
		} else {
			c.entries[key] = c.lru.PushFront(&cachedResponse{key: key, answer: answer, validated: now, stale: pending.stale, revision: revision})
			c.bytes += len(answer.body)
		}
		for c.lru.Len() > proxyCacheEntries || c.bytes > proxyCacheBytes {
			c.remove(c.lru.Back())
		}
	} else if element != nil {
		upstreamFailure := answer.status/100 == 5
		var failedErr error
		if _, rateLimited := githubapp.AsRateLimit(err); rateLimited || githubapp.NoAnswer(err) {
			failedErr = err
		}
		if !upstreamFailure && failedErr == nil {
			c.remove(element)
		} else {
			entry := element.Value.(*cachedResponse)
			if age := now.Sub(entry.validated); !entry.stale && age <= proxyStaleIfError {
				result = proxyRead{proxyResponse: entry.answer, keptAge: age, failedStatus: answer.status, failedErr: failedErr}
				err = nil
			}
		}
	}
	pending.answer, pending.err = result, err
	delete(c.pending, key)
	close(pending.done)
}

func (c *responseCache) remove(element *list.Element) {
	entry := element.Value.(*cachedResponse)
	delete(c.entries, entry.key)
	c.lru.Remove(element)
	c.bytes -= len(entry.answer.body)
}

func (c *responseCache) knownAbsent(repository responseKey) (suspended, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.absent[repository]
	return entry.suspended, ok && c.clock().Before(entry.until)
}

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
