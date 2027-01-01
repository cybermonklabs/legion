package conflicts

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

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
