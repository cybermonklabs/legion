// Package roomwork runs the work a process owes its document rooms, with one entry for each key
// however often the key is put, and a limit on the keys it holds.
package roomwork

import (
	"context"
	"sync"
)

const workers = 8

// Queue holds at most its limit of keys: the keys that wait for a run, and the keys whose run is
// active or suspended in Wait. A key never runs twice at once.
type Queue[K comparable, W any] struct {
	merge   func(waiting, next W) W
	perform func(ctx context.Context, key K, work W)
	limit   int
	wake    chan struct{}

	mu      sync.Mutex
	entries map[K]*entry[W]
	ready   []K
	space   chan struct{}
}

type entry[W any] struct {
	work    W
	waiting bool
	running bool
}

// New makes a queue of at most limit keys. It reserves nothing for them, because a deployment can
// set a limit of any size. merge joins the work that waits for a key with the next work put for it.
func New[K comparable, W any](limit int, merge func(waiting, next W) W, perform func(ctx context.Context, key K, work W)) *Queue[K, W] {
	return &Queue[K, W]{
		merge:   merge,
		perform: perform,
		limit:   limit,
		wake:    make(chan struct{}, 1),
		entries: map[K]*entry[W]{},
	}
}

// Put never blocks. It reports false, and keeps nothing, for a new key past the limit.
func (q *Queue[K, W]) Put(key K, work W) (kept bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.putLocked(key, work)
}

// PutWait is Put for a caller that can wait: a new key past the limit waits until a held key ends.
// It fails only with ctx. Work must not call it on its own queue, whose keys can all be waiting.
func (q *Queue[K, W]) PutWait(ctx context.Context, key K, work W) error {
	for {
		q.mu.Lock()
		if q.putLocked(key, work) {
			q.mu.Unlock()
			return nil
		}
		if q.space == nil {
			q.space = make(chan struct{})
		}
		space := q.space
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-space:
		}
	}
}

func (q *Queue[K, W]) putLocked(key K, work W) bool {
	held := q.entries[key]
	if held == nil {
		if len(q.entries) >= q.limit {
			return false
		}
		held = &entry[W]{}
		q.entries[key] = held
	}
	if held.waiting {
		held.work = q.merge(held.work, work)
		return true
	}
	held.work, held.waiting = work, true
	if !held.running {
		q.addReadyLocked(key)
	}
	return true
}

func (q *Queue[K, W]) addReadyLocked(key K) {
	q.ready = append(q.ready, key)
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue[K, W]) takeReady() (key K, found bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 {
		return key, false
	}
	key = q.ready[0]
	clear(q.ready[:1])
	q.ready = q.ready[1:]
	if len(q.ready) == 0 {
		q.ready = nil
	}
	return key, true
}

// Run performs the work of at most eight keys at once, not counting the runs suspended in Wait. It
// returns once ctx has ended and every run has returned, the suspended ones included.
func (q *Queue[K, W]) Run(ctx context.Context) {
	places := make(chan struct{}, workers)
	var running sync.WaitGroup
	defer running.Wait()
	for ctx.Err() == nil {
		key, found := q.takeReady()
		if !found {
			select {
			case <-ctx.Done():
			case <-q.wake:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case places <- struct{}{}:
		}
		running.Go(func() {
			run := &activeRun{places: places, ended: ctx.Done(), active: true}
			defer run.leave()
			q.run(context.WithValue(ctx, activeRunKey{}, run), key)
		})
	}
}

type activeRunKey struct{}

type activeRun struct {
	places chan struct{}
	ended  <-chan struct{}
	active bool
}

func (r *activeRun) leave() {
	if r.active {
		r.active = false
		<-r.places
	}
}

// Wait calls wait, and returns its error, with the calling run suspended: another key takes its
// place until wait returns. Outside a run it only calls wait. A run that holds a pooled connection
// must not call it, because only the queue's limit bounds the suspended runs.
func Wait(ctx context.Context, wait func() error) error {
	run, _ := ctx.Value(activeRunKey{}).(*activeRun)
	if run == nil || !run.active {
		return wait()
	}
	run.leave()
	err := wait()
	select {
	case run.places <- struct{}{}:
		run.active = true
	case <-run.ended:
	}
	return err
}

// Outside is ctx for work that goes on after the calling run has returned: Wait gives back no place
// for it and takes none.
func Outside(ctx context.Context) context.Context {
	return context.WithValue(ctx, activeRunKey{}, (*activeRun)(nil))
}

func (q *Queue[K, W]) run(ctx context.Context, key K) {
	q.mu.Lock()
	held := q.entries[key]
	work := held.work
	*held = entry[W]{running: true}
	q.mu.Unlock()
	q.perform(ctx, key, work)
	q.mu.Lock()
	defer q.mu.Unlock()
	held.running = false
	if held.waiting {
		q.addReadyLocked(key)
		return
	}
	delete(q.entries, key)
	if q.space != nil {
		close(q.space)
		q.space = nil
	}
}
