package roleservice

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/rolelease"
)

type retryWork struct {
	id  string
	run func(context.Context) error
}

type retryPermit struct {
	store string
	used  bool
}

type retryContext struct {
	work   retryWork
	first  bool
	permit *retryPermit
}

type retryContextKey struct{}

type waitingWrite struct {
	work retryWork
	stop time.Time
}

type storeHold struct {
	queue    []waitingWrite
	mark     int64
	marked   bool
	room     int64
	known    bool
	readAt   time.Time
	next     time.Time
	delay    time.Duration
	baseline bool
	active   bool
	busy     bool
	running  string
}

type storeRetries struct {
	attempt  context.Context
	clock    clock.Clock
	bound    time.Duration
	capacity func(context.Context, string) (int64, error)
	mu       sync.Mutex
	stores   map[string]*storeHold
	changed  chan struct{}
	workers  sync.WaitGroup
}

func newStoreRetries(attempt context.Context, clk clock.Clock, bound time.Duration, capacity func(context.Context, string) (int64, error)) *storeRetries {
	return &storeRetries{attempt: attempt, clock: clk, bound: bound, capacity: capacity, stores: map[string]*storeHold{}, changed: make(chan struct{}, 1)}
}

func (r *storeRetries) signal() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func queuedWork(ctx context.Context, work retryWork) retryWork {
	if work.id == "" {
		if state, ok := ctx.Value(retryContextKey{}).(*retryContext); ok {
			return state.work
		}
	}
	return work
}

func (r *storeRetries) enqueue(hold *storeHold, work retryWork, stop time.Time) {
	if work.id == "" || work.run == nil {
		return
	}
	for i := range hold.queue {
		if hold.queue[i].work.id == work.id {
			hold.queue[i] = waitingWrite{work: work, stop: stop}
			return
		}
	}
	hold.queue = append(hold.queue, waitingWrite{work: work, stop: stop})
}

func (r *storeRetries) allow(ctx context.Context, store string, work retryWork, first bool, stop time.Time) error {
	if err := r.attempt.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !stop.IsZero() && !r.clock.Now().Before(stop) {
		return rolelease.ErrCopyStopped
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.stores[store]
	if hold == nil || !hold.active {
		return nil
	}
	state, _ := ctx.Value(retryContextKey{}).(*retryContext)
	if state != nil && state.permit != nil && state.permit.store == store && !state.permit.used {
		state.permit.used = true
		return nil
	}
	if state != nil && state.permit != nil && state.permit.store == store {
		r.enqueue(hold, queuedWork(ctx, work), stop)
		r.signal()
		return rolelease.ErrStoreFull
	}
	work = queuedWork(ctx, work)
	if first || state != nil && state.first {
		queued := hold.running == work.id && work.id != "" || slices.ContainsFunc(hold.queue, func(write waitingWrite) bool { return write.work.id == work.id })
		if !queued {
			return nil
		}
	}
	r.enqueue(hold, work, stop)
	r.signal()
	return rolelease.ErrStoreFull
}

func (r *storeRetries) refused(ctx context.Context, store string, work retryWork, stop time.Time) {
	if r.attempt.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.stores[store]
	if hold == nil {
		hold = &storeHold{}
		r.stores[store] = hold
	}
	if !hold.active {
		hold.active, hold.baseline, hold.marked, hold.delay = true, true, false, time.Second
		hold.next = r.clock.Now()
		if !hold.readAt.IsZero() && hold.next.Before(hold.readAt.Add(time.Second)) {
			hold.next = hold.readAt.Add(time.Second)
		}
	} else if state, ok := ctx.Value(retryContextKey{}).(*retryContext); ok && state.permit != nil && state.permit.store == store {
		hold.mark, hold.marked = hold.room, hold.known
	}
	r.enqueue(hold, queuedWork(ctx, work), stop)
	r.signal()
}

func (r *storeRetries) prune(hold *storeHold, now time.Time) {
	hold.queue = slices.DeleteFunc(hold.queue, func(write waitingWrite) bool {
		return !write.stop.IsZero() && !now.Before(write.stop)
	})
}

func (r *storeRetries) run() {
	defer r.workers.Wait()
	for {
		if r.attempt.Err() != nil {
			return
		}
		r.mu.Lock()
		now := r.clock.Now()
		var next time.Time
		for store, hold := range r.stores {
			if !hold.active || hold.busy {
				continue
			}
			r.prune(hold, now)
			if !hold.baseline && len(hold.queue) == 0 {
				continue
			}
			if !hold.next.After(now) {
				hold.busy = true
				r.workers.Add(1)
				go func() {
					defer r.workers.Done()
					r.period(store, hold)
				}()
			} else if next.IsZero() || hold.next.Before(next) {
				next = hold.next
			}
		}
		r.mu.Unlock()
		var timer clock.Timer
		var tick <-chan time.Time
		if !next.IsZero() {
			timer = r.clock.NewTimerAt(next)
			tick = timer.C()
		}
		select {
		case <-r.attempt.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-r.changed:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (r *storeRetries) period(store string, hold *storeHold) {
	ctx, cancel := r.clock.WithTimeout(r.attempt, r.bound)
	room, err := r.capacity(ctx, store)
	if err == nil {
		err = ctx.Err()
	}
	cancel()
	r.mu.Lock()
	now := r.clock.Now()
	hold.readAt, hold.room, hold.known = now, room, err == nil
	baseline := hold.baseline
	initial := hold.baseline
	hold.baseline = false
	if !hold.marked {
		if err == nil {
			hold.mark, hold.marked = room, true
		}
		baseline = true
	}
	r.prune(hold, now)
	var selected *waitingWrite
	if !baseline && err == nil && room > 0 && room > hold.mark && len(hold.queue) > 0 && r.attempt.Err() == nil {
		write := hold.queue[0]
		selected = &write
		hold.queue = hold.queue[1:]
		hold.running = write.work.id
	}
	if initial {
		hold.next = now.Add(time.Second)
	} else {
		hold.delay = min(2*hold.delay, 10*time.Second)
		hold.next = now.Add(hold.delay)
	}
	r.mu.Unlock()
	var runErr error
	permit := &retryPermit{store: store}
	if selected != nil && r.attempt.Err() == nil {
		workCtx, done := r.clock.WithTimeout(r.attempt, 30*time.Second)
		workCtx = context.WithValue(workCtx, retryContextKey{}, &retryContext{work: selected.work, permit: permit})
		runErr = selected.work.run(workCtx)
		done()
	}
	r.mu.Lock()
	if selected != nil {
		if i := slices.IndexFunc(hold.queue, func(write waitingWrite) bool { return write.work.id == selected.work.id }); i >= 0 {
			queued := hold.queue[i]
			hold.queue = slices.Delete(hold.queue, i, i+1)
			hold.queue = append(hold.queue, waitingWrite{})
			copy(hold.queue[1:], hold.queue[:len(hold.queue)-1])
			hold.queue[0] = queued
		} else if runErr != nil && !permit.used {
			r.enqueue(hold, selected.work, selected.stop)
		} else if len(hold.queue) == 0 {
			hold.active = false
		}
	}
	hold.running, hold.busy = "", false
	r.mu.Unlock()
	r.signal()
}

// RunRetries runs the full-store continuations until this engine's serving attempt ends.
func (e *Engine) RunRetries() {
	if e.retries != nil {
		e.retries.run()
	}
}

func (e *Engine) retrying(ctx context.Context, work retryWork, first bool) context.Context {
	state := &retryContext{work: work, first: first}
	if current, ok := ctx.Value(retryContextKey{}).(*retryContext); ok {
		if current.work.id == work.id {
			return ctx
		}
		state.permit = current.permit
	}
	return context.WithValue(ctx, retryContextKey{}, state)
}

func (e *Engine) retryAdmission(ctx context.Context, started generation.Result, key string, first bool) context.Context {
	return e.retrying(ctx, retryWork{id: "admission:" + key, run: func(ctx context.Context) error {
		return e.resumeAdmission(ctx, started, key)
	}}, first)
}

func (e *Engine) resumeAdmission(ctx context.Context, started generation.Result, key string) error {
	current, err := e.serving(ctx)
	if err != nil {
		return err
	}
	if current.Copy.Token != started.Copy.Token {
		return ErrUnavailable
	}
	read, found, err := e.get(ctx, key)
	if err != nil || !found {
		return err
	}
	record, err := admission(read)
	if err != nil {
		return err
	}
	if record.Decision != nil && record.Decision.Owed {
		start := e.pendingStart(ctx, key)
		startOf := func(ctx context.Context, named string) pendingAdmissionStart {
			if named == key {
				return start
			}
			return e.pendingStart(ctx, named)
		}
		if _, err := e.finishOwed(ctx, started, key, startOf); err != nil {
			return err
		}
	}
	if record.WakePending {
		if err := e.wake(ctx, started, key); err != nil {
			return err
		}
	}
	switch {
	case openAction(record):
		return e.resumeAction(ctx, started, key, record)
	case record.State == rolelease.SendAccepting:
		if e.completeCanonical(ctx, started, key, read, record) != "" {
			return ErrUnavailable
		}
	case record.State == rolelease.SendStored:
		return e.settle(ctx, started, key)
	case record.State == rolelease.SendSettled || record.State == rolelease.SendRefused || record.State == rolelease.SendEnded || record.State == rolelease.SendBound:
		return e.purge(ctx, started, key)
	}
	return nil
}

func (e *Engine) retryUncertain(ctx context.Context, started generation.Result, key string) context.Context {
	return e.retrying(ctx, retryWork{id: "uncertain:" + key, run: func(ctx context.Context) error {
		return e.resumeUncertain(ctx, started, key)
	}}, true)
}

func (e *Engine) resumeUncertain(ctx context.Context, started generation.Result, key string) error {
	read, found, err := e.get(ctx, key)
	if err != nil || !found {
		return err
	}
	record, err := admission(read)
	if err != nil {
		return err
	}
	if record.State != rolelease.SendAccepting || !openAction(record) {
		return nil
	}
	_, batch, err := rolelease.RecordUncertain(key, read)
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}

func (e *Engine) writeAllowed(ctx context.Context, store string, class rolelease.Class, stop time.Time) error {
	if e.retries == nil || class != rolelease.Settling {
		return nil
	}
	return e.retries.allow(ctx, store, retryWork{}, false, stop)
}

func (e *Engine) writeResult(ctx context.Context, store string, class rolelease.Class, stop time.Time, err error) {
	if errors.Is(err, rolelease.ErrConditionFailed) {
		if state, ok := ctx.Value(retryContextKey{}).(*retryContext); ok && state.permit != nil && state.permit.store == store {
			state.permit.used = false
		}
	}
	if e.retries == nil || class == "" || !errors.Is(err, rolelease.ErrStoreFull) {
		return
	}
	if class == rolelease.Settling {
		e.retries.refused(ctx, store, retryWork{}, stop)
	} else {
		e.retries.refused(context.Background(), store, retryWork{}, time.Time{})
	}
}

func (e *Engine) publish(ctx context.Context, mailbox Mailbox, store string, publish rolelease.Publish) (rolelease.Published, error) {
	class := rolelease.ClassOf(publish.Kind)
	if err := e.writeAllowed(ctx, store, class, publish.StopAt); err != nil {
		return rolelease.Published{}, err
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return rolelease.Published{}, err
	}
	if err := ctx.Err(); err != nil {
		return rolelease.Published{}, err
	}
	if !publish.StopAt.IsZero() && !e.cfg.Clock.Now().Before(publish.StopAt) {
		return rolelease.Published{}, rolelease.ErrCopyStopped
	}
	ack, err := mailbox.Publish(ctx, publish)
	e.writeResult(ctx, store, class, publish.StopAt, err)
	return ack, err
}
