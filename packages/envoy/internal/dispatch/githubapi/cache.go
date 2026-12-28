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
	// final is where GitHub's redirects ended (githubapp.Client.ReadConditionalWithin). An entry keeps
	// it, so each reader of the entry is judged by the repository that its body came from.
	final string
}

type proxyRead struct {
	proxyResponse
	keptAge      time.Duration
	failedStatus int
	// failedFinal is where the read that failed ended. The kept answer's own address can be another one.
	failedFinal string
	failedErr   error
	limited     *githubapp.RateLimitError
}

type cachedResponse struct {
	key       responseKey
	answer    proxyResponse
	validated time.Time
	stale     bool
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
	return c.shared(ctx, key, true, stales, fetch)
}

func (c *responseCache) ask(ctx context.Context, key responseKey, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	answer, err := c.shared(ctx, key, false, stales, fetch)
	failed := proxyRead{proxyResponse: proxyResponse{status: answer.failedStatus, final: answer.failedFinal}}
	switch {
	case answer.limited != nil:
		return failed, answer.limited
	case answer.failedErr != nil:
		return failed, answer.failedErr
	case answer.failedStatus != 0:
		return failed, nil
	}
	return answer, err
}

func (c *responseCache) shared(ctx context.Context, key responseKey, freshAnswers bool, stales func(path string) bool, fetch func(context.Context, string) (proxyResponse, error)) (proxyRead, error) {
	c.mu.Lock()
	if element := c.entries[key]; element != nil {
		entry := element.Value.(*cachedResponse)
		c.lru.MoveToFront(element)
		if freshAnswers && !entry.stale && c.clock().Sub(entry.validated) < proxyFreshWindow {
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
		nextETag, final := answer.etag, answer.final
		answer = *held
		answer.final = final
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
		for c.lru.Len() > proxyCacheEntries || c.bytes > proxyCacheBytes {
			c.remove(c.lru.Back())
		}
	} else if element != nil {
		upstreamFailure := answer.status/100 == 5
		limited, rateLimited := githubapp.AsRateLimit(err)
		var failedErr error
		if githubapp.NoAnswer(err) {
			failedErr = err
		}
		if !upstreamFailure && !rateLimited && failedErr == nil {
			c.remove(element)
		} else {
			entry := element.Value.(*cachedResponse)
			if age := now.Sub(entry.validated); !entry.stale && age <= proxyStaleIfError {
				result = proxyRead{proxyResponse: entry.answer, keptAge: age, failedStatus: answer.status, failedFinal: answer.final, failedErr: failedErr, limited: limited}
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
