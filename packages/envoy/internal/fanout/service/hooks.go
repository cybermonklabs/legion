package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// StandingMark is one standing mark.<sid>, as the replica's registered standing-mark reader
// answers it (RegisterStandingMark): the marked session and when it was marked.
type StandingMark struct {
	SID      string
	MarkedAt time.Time
}

// MoveOps is fan-out's part of the move-back endpoint, which the replica's registered move-back
// handler calls (RegisterMoveBack).
type MoveOps interface {
	// Retire retires session sid on each partition that holds a context of it, and reports done
	// once each has published its contexts' retirement requests, holds them retired in its heads
	// view and has its retire-end hook report done.
	Retire(ctx context.Context, sid string) (bool, error)
}

// ErrHookRegistered is the error of a hook registered a second time, or after the replica's first
// partition activated: it fails the service's start, or stops the running service, and never
// replaces the hook registered first or the built-in answer the partitions run with.
var ErrHookRegistered = errors.New("service: a hook registered twice, or after the replica's first partition activated")

type hooks struct {
	mu           sync.Mutex
	frozen       bool
	failed       error
	standingMark func() ([]StandingMark, error)
	moveBack     func(ctx context.Context, req []byte, ops MoveOps) ([]byte, error)
	retireEnd    func(ctx context.Context, sid string) (bool, error)
	batchBound   func(sid string)
}

// RegisterStandingMark registers the replica's reader of every standing mark, which the hold
// gauges call from the scrape goroutine, so the reader answers from a snapshot its own loop
// publishes and never reads a partition's state; until it is registered, the reader answers no
// standing mark. It registers once per replica, before the replica's first partition activates: a
// second registration, or one after that, returns ErrHookRegistered and stops the service.
func (s *Service) RegisterStandingMark(read func() ([]StandingMark, error)) error {
	return s.register("RegisterStandingMark", read == nil, func(h *hooks) bool {
		if h.standingMark != nil {
			return false
		}
		h.standingMark = read
		return true
	})
}

// RegisterMoveBack registers the replica's handler of envoy.fanout.v1.moveback, which the
// endpoint's subscription calls with each request it accepts and fan-out's MoveOps; until it is
// registered, the replica subscribes no such subject. It registers once per replica, before the
// replica's first partition activates: a second registration, or one after that, returns
// ErrHookRegistered and stops the service.
func (s *Service) RegisterMoveBack(handle func(ctx context.Context, req []byte, ops MoveOps) ([]byte, error)) error {
	return s.register("RegisterMoveBack", handle == nil, func(h *hooks) bool {
		if h.moveBack != nil {
			return false
		}
		h.moveBack = handle
		return true
	})
}

// RegisterRetireEnd registers the replica's retire-end hook, which each partition's retire step
// calls on the partition's goroutine with the session, once the partition's heads view holds the
// session's contexts retired, whether or not the session is pending (scan.Partition.Retire);
// until it is registered, the hook answers done. It registers once per replica, before the
// replica's first partition activates: a second registration, or one after that, returns
// ErrHookRegistered and stops the service.
func (s *Service) RegisterRetireEnd(end func(ctx context.Context, sid string) (bool, error)) error {
	return s.register("RegisterRetireEnd", end == nil, func(h *hooks) bool {
		if h.retireEnd != nil {
			return false
		}
		h.retireEnd = end
		return true
	})
}

// RegisterBatchBoundReached registers the replica's batch-bound hook, which each partition calls on
// the partition's goroutine with each pending session (scan.Partition.SetPending) whose mark's
// source the batch bound lets the partition's checkpoint pass before EndPending, once for each
// pending view; the session stays pending until EndPending. Until it is registered, the hook does
// nothing. It registers once per replica, before the replica's first partition activates: a second
// registration, or one after that, returns ErrHookRegistered and stops the service.
func (s *Service) RegisterBatchBoundReached(reached func(sid string)) error {
	return s.register("RegisterBatchBoundReached", reached == nil, func(h *hooks) bool {
		if h.batchBound != nil {
			return false
		}
		h.batchBound = reached
		return true
	})
}

func (s *Service) register(name string, missing bool, set func(*hooks) bool) error {
	s.hooks.mu.Lock()
	var err error
	switch {
	case missing:
		err = fmt.Errorf("service: %s registers no hook", name)
	case s.hooks.frozen:
		err = fmt.Errorf("%w: %s after the replica's first partition activated", ErrHookRegistered, name)
	case !set(&s.hooks):
		err = fmt.Errorf("%w: %s a second time", ErrHookRegistered, name)
	}
	if err != nil && s.hooks.failed == nil {
		s.hooks.failed = err
	}
	s.hooks.mu.Unlock()
	if err != nil {
		s.failRun(err)
	}
	return err
}

func (h *hooks) freeze() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.frozen = true
	return h.failed
}

func (h *hooks) moveBackHandler() func(ctx context.Context, req []byte, ops MoveOps) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.moveBack
}

func (h *hooks) standingMarks() ([]StandingMark, error) {
	h.mu.Lock()
	read := h.standingMark
	h.mu.Unlock()
	if read == nil {
		return nil, nil
	}
	return read()
}

func (h *hooks) retire(ctx context.Context, sid string) (bool, error) {
	h.mu.Lock()
	end := h.retireEnd
	h.mu.Unlock()
	if end == nil {
		return true, nil
	}
	return end(ctx, sid)
}

func (h *hooks) batchBoundReached(sid string) {
	h.mu.Lock()
	reached := h.batchBound
	h.mu.Unlock()
	if reached != nil {
		reached(sid)
	}
}
