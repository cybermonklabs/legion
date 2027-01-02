package githubapi

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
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
}

type pendingResponse struct{ stale bool }

type absentInstallation struct {
	until     time.Time
	suspended bool
}

type responseCache struct {
	mu          sync.Mutex
	entries     map[responseKey]*list.Element
	lru         list.List
	bytes       int
	reads       connwait.Group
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
	c.mu.Lock()
	answer, fresh := c.freshLocked(key)
	c.mu.Unlock()
	if fresh {
		return answer, nil
	}
	if err := ctx.Err(); err != nil {
		return proxyRead{}, err
	}
	answers, joined, leave := c.reads.DoChan(ctx, fmt.Sprintf("%p %s", key.client, key.path), func(shared context.Context) (any, error) {
		return c.fetchResponse(shared, key, stales, fetch)
	})
	defer leave()
	select {
	case <-joined.Done():
		return proxyRead{}, joined.Err()
	case result := <-answers:
		return result.Val.(proxyRead), result.Err
	}
}

func (c *responseCache) freshLocked(key responseKey) (proxyRead, bool) {
	element := c.entries[key]
	if element == nil {
		return proxyRead{}, false
	}
	entry := element.Value.(*cachedResponse)
	c.lru.MoveToFront(element)
	return proxyRead{proxyResponse: entry.answer}, !entry.stale && c.clock().Sub(entry.validated) < proxyFreshWindow
}

func (c *responseCache) fetchResponse(ctx context.Context, key responseKey, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	ctx, cancel := context.WithTimeout(ctx, c.readTimeout)
	defer cancel()
	c.mu.Lock()
	if answer, fresh := c.freshLocked(key); fresh {
		c.mu.Unlock()
		return answer, nil
	}
	pending := &pendingResponse{}
	c.pending[key] = pending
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
	if c.pending[key] == pending {
		delete(c.pending, key)
	}
	if refused := connwait.EndedOnRefusal(ctx); err != nil && refused != nil {
		return proxyRead{}, refused
	}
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
	return result, err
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
