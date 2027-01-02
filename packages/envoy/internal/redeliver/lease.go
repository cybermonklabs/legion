package redeliver

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const leaseKey = "lease"

// LeaseFor is how long a sweeper holds its hook's lease past the moment it last wrote it
// (Sweeper.Holder). A holder writes the lease again at the start of each sweep and before a
// request to GitHub once less than LeaseFor less leaseRenewAfter is left of it, so a live holder
// goes without writing it for at most the longest stretch between two of those checks: one sweep
// interval (Interval, two minutes; jittered only shorter), the end of a sweep after its last
// request (at most githubapp.RequestTimeout, 20 seconds, for that request, and the bounded bucket
// writes after it), and the start of the next sweep before its first check (opening the bucket).
// That is about three minutes; five leave the holder its lease with two to spare for a slow bucket
// and the clocks of two pods. A holder that stops, at a restart or a rollout, releases its lease
// (releaseLease), so another sweeper takes it at its next sweep; only a holder that dies without
// stopping, or whose release the bucket refused, keeps the others waiting until its lease lapses,
// within five minutes of its last write, about two sweeps, which costs a failed delivery a few
// minutes of its 72 hours. Inside one sweep the holder checks the lease before every request, so
// its lease is never older than that one request's bound when it sends.
const LeaseFor = 5 * time.Minute

const leaseRenewAfter = 30 * time.Second

const leaseReleaseBound = 3 * time.Second

type lease struct {
	Holder string    `json:"holder"`
	Until  time.Time `json:"until"`
	Idle   bool      `json:"idle,omitempty"`
}

type lostLease struct {
	holder string
	until  time.Time
}

func (e *lostLease) Error() string {
	return "the webhook redelivery lease is " + e.holder + "'s until " + e.until.Format(time.RFC3339)
}

func (s *Sweeper) tryLease(ctx context.Context, takeIdle bool) (lease, bool, error) {
	type answer struct {
		lease
		held bool
	}
	got, err := overReconnects(s.state, connectionLost, func() (answer, error) {
		current, held, err := s.acquireLease(ctx, takeIdle)
		return answer{current, held}, err
	})
	return got.lease, got.held, err
}

func (s *Sweeper) leased(ctx context.Context) (lease, bool, error) {
	return s.acquireLease(ctx, false)
}

func (s *Sweeper) acquireLease(ctx context.Context, takeIdle bool) (lease, bool, error) {
	key := s.key(leaseKey)
	var err error
	for range stateWriteTries {
		var current lease
		var revision uint64
		if current, revision, err = readLeaderState[lease](ctx, s.state.KeyValue, key, "lease"); err != nil {
			return lease{}, false, err
		}
		now := s.now()
		mine := current.Holder == s.Holder
		if !mine && now.Before(current.Until) && !(takeIdle && current.Idle) {
			s.sayLease(current, lease{})
			return current, false, nil
		}
		if mine && !current.Idle && !current.Until.Before(now.Add(LeaseFor-leaseRenewAfter)) {
			s.sayLease(current, current)
			return current, true, nil
		}
		next := lease{Holder: s.Holder, Until: now.Add(LeaseFor)}
		data, marshalErr := json.Marshal(next)
		if marshalErr != nil {
			return lease{}, false, marshalErr
		}
		if revision == 0 {
			_, err = s.state.CreateWithin(ctx, key, data)
		} else {
			_, err = s.state.UpdateWithin(ctx, key, data, revision)
		}
		if err == nil {
			s.sayLease(next, current)
			return next, true, nil
		}
		if !bus.IsCASConflict(err) {
			return lease{}, false, bucketErr(err)
		}
	}
	return lease{}, false, bucketErr(err)
}

// An operator can take the lease while the scheduled holder sleeps. Other scheduled
// sweepers still wait. The holder clears Idle by compare-and-set before its next pass.
func (s *Sweeper) markLeaseIdle(ctx context.Context) {
	if s.Holder == "" || s.leaseSaid != s.Holder || ctx.Err() != nil {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, leaseReleaseBound)
	defer cancel()
	key := s.key(leaseKey)
	current, revision, err := readLeaderState[lease](bounded, s.state.KeyValue, key, "lease")
	if err == nil && (revision == 0 || current.Holder != s.Holder || current.Idle || !s.now().Before(current.Until)) {
		return
	}
	if err == nil {
		current.Idle = true
		var data []byte
		if data, err = json.Marshal(current); err == nil {
			_, err = s.state.UpdateWithin(bounded, key, data, revision)
		}
	}
	if err != nil && ctx.Err() == nil && !bus.IsCASConflict(err) {
		s.Logger.Warn("webhook redelivery lease could not be made available to an operator",
			append(s.hookAttrs(), "holder", s.Holder, "error", bucketErr(err))...)
	}
}

// pauseHolding, while ctx runs, runs BeforeLeaseYield and only then marks the hook's lease idle
// (markLeaseIdle), which lets an operator take it and, once the operator releases it, any sweeper;
// so no sweeper that takes it finds the pages this process read unwritten.
func (s *Sweeper) pauseHolding(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.beforeLeaseYield(ctx)
	s.markLeaseIdle(ctx)
}

// stopHolding runs BeforeLeaseYield and only then releases the hook's lease (releaseLease), so a
// sweeper that takes the lease as soon as the release lands finds what BeforeLeaseYield wrote.
func (s *Sweeper) stopHolding(ctx context.Context) {
	s.beforeLeaseYield(ctx)
	s.releaseLease(ctx)
}

// beforeLeaseYield runs BeforeLeaseYield, where set, on a context the end of ctx does not cancel,
// since a stop has ended ctx by then.
func (s *Sweeper) beforeLeaseYield(ctx context.Context) {
	if s.BeforeLeaseYield != nil {
		s.BeforeLeaseYield(context.WithoutCancel(ctx))
	}
}

func (s *Sweeper) releaseLease(ctx context.Context) {
	if s.Holder == "" || s.leaseSaid != s.Holder {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseBound)
	defer cancel()
	key := s.key(leaseKey)
	current, revision, err := readLeaderState[lease](releaseCtx, s.state.KeyValue, key, "lease")
	if err == nil && (revision == 0 || current.Holder != s.Holder) {
		return
	}
	released := lease{Holder: s.Holder, Until: s.now()}
	if err == nil {
		var data []byte
		if data, err = json.Marshal(released); err == nil {
			_, err = s.state.UpdateWithin(releaseCtx, key, data, revision)
		}
	}
	switch {
	case err == nil:
		s.leaseSaid = ""
		s.Logger.Info("webhook redelivery lease released: this sweeper stops, and another sweeper of the hook takes the lease at its next sweep",
			append(s.hookAttrs(), "holder", s.Holder, "lease_until", released.Until.Format(time.RFC3339Nano))...)
	case bus.IsCASConflict(err):
	default:
		s.Logger.Warn("webhook redelivery lease not released: another sweeper takes it once it lapses",
			append(s.hookAttrs(), "holder", s.Holder, "lease_until", current.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

func (s *Sweeper) sayLease(held, was lease) {
	if held.Holder == s.leaseSaid {
		return
	}
	attrs := append(s.hookAttrs(), "holder", s.Holder, "lease_holder", held.Holder, "lease_until", held.Until.Format(time.RFC3339))
	switch {
	case held.Holder == s.Holder:
		attrs = append(attrs, "previous_holder", was.Holder)
		if !was.Until.IsZero() {
			attrs = append(attrs, "previous_until", was.Until.Format(time.RFC3339))
		}
		s.Logger.Info("webhook redelivery lease taken: this sweeper sweeps the hook, and every other sweeper of it waits", attrs...)
	case s.leaseSaid == s.Holder:
		s.Logger.Info("webhook redelivery lease lost: another sweeper took it, so this sweeper sends GitHub nothing until that lease lapses", attrs...)
	default:
		s.Logger.Info("webhook redelivery lease held by another sweeper: this sweeper sends GitHub nothing until that lease lapses", attrs...)
	}
	s.leaseSaid = held.Holder
}
