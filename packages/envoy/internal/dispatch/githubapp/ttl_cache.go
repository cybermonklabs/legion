package githubapp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ttlCache[K comparable, V any] struct {
	ttl   time.Duration
	now   func() time.Time
	bound func(ctx context.Context, calls int) (context.Context, context.CancelFunc)
	mu    sync.Mutex
	items map[K]ttlCacheEntry[V]
	group connwait.Group
}

type ttlCacheEntry[V any] struct {
	value V
	at    time.Time
}

func newTTLCache[K comparable, V any](ttl time.Duration, now func() time.Time, bound func(ctx context.Context, calls int) (context.Context, context.CancelFunc)) *ttlCache[K, V] {
	return &ttlCache[K, V]{ttl: ttl, now: now, bound: bound, items: map[K]ttlCacheEntry[V]{}}
}

func (c *ttlCache[K, V]) fresh(key K) (V, bool) {
	c.mu.Lock()
	entry, ok := c.items[key]
	c.mu.Unlock()
	if ok && c.now().Sub(entry.at) < c.ttl {
		return entry.value, true
	}
	var zero V
	return zero, false
}

func (c *ttlCache[K, V]) remember(key K, value V) {
	c.mu.Lock()
	c.items[key] = ttlCacheEntry[V]{value: value, at: c.now()}
	c.mu.Unlock()
}

func (c *ttlCache[K, V]) get(ctx context.Context, key K, calls int, fetch func(context.Context) (V, error)) (V, error) {
	var zero V
	for {
		if value, ok := c.fresh(key); ok {
			return value, nil
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		led := false
		attempt := store.RoomAttemptFrom(ctx)
		source := githubrate.WithCallerSource(ctx)
		results, joined, leave := c.group.DoChan(source, fmt.Sprintf("%t:%v", restRequestPermit(ctx) != nil, key), func(source context.Context) (any, error) {
			led = true
			defer attempt.StartRead()()
			if value, ok := c.fresh(key); ok {
				return value, nil
			}
			shared, cancel := c.bound(source, calls)
			defer cancel()
			fetched, err := fetch(shared)
			if err != nil {
				if shared.Err() != nil {
					err = fmt.Errorf("the shared GitHub lookup %v ran past its own deadline: %w", key, err)
				}
				return nil, err
			}
			c.remember(key, fetched)
			return fetched, nil
		})
		select {
		case <-joined.Done():
			leave()
			return zero, joined.Err()
		case result := <-results:
			leave()
			var refused *restPermitRefusal
			if !led && errors.As(result.Err, &refused) {
				continue
			}
			if result.Err != nil {
				return zero, result.Err
			}
			return result.Val.(V), nil
		}
	}
}

func (c *ttlCache[K, V]) forget(key K) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}
