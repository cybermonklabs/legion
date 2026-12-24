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

// leaseRenewAfter is how long a holder goes before it writes its lease again: a check that finds
// more than LeaseFor less leaseRenewAfter left of it writes nothing, so a sweep's requests do not
// each cost a write.
const leaseRenewAfter = 30 * time.Second

// leaseReleaseBound bounds the read and the write of a stopping holder's release (releaseLease),
// which its ended context no longer bounds.
const leaseReleaseBound = 3 * time.Second

// lease is the hook's lease (leaseKey): Holder names the sweeper that holds it (Sweeper.Holder),
// and Until is when it lapses, on that sweeper's clock.
type lease struct {
	Holder string    `json:"holder"`
	Until  time.Time `json:"until"`
}

// lostLease stops a sweep whose sweeper no longer holds the lease (leased): another sweeper took it
// after it lapsed, so this one sends GitHub no more requests.
type lostLease struct {
	holder string
	until  time.Time
}

func (e *lostLease) Error() string {
	return "the webhook redelivery lease is " + e.holder + "'s until " + e.until.Format(time.RFC3339)
}

// leased says whether s holds its hook's lease, taking it when it is free or has lapsed on s's
// clock and writing it again when less than LeaseFor less leaseRenewAfter is left of it. The lease
// is read from the stream's leader and written by compare-and-set over the revision read, read
// again at a conflict, so two sweepers that find it lapsed at once cannot both take it. It answers
// the lease the bucket holds. Each time the holder it finds changes, it logs one INFO line: this
// sweeper took the lease, lost it, or waits for another's.
func (s *Sweeper) leased(ctx context.Context) (lease, bool, error) {
	key := s.key(leaseKey)
	var err error
	for range stateWriteTries {
		var current lease
		var revision uint64
		if current, revision, err = readLeaderState[lease](ctx, s.state, key, "lease"); err != nil {
			return lease{}, false, err
		}
		now := s.now()
		mine := current.Holder == s.Holder
		if !mine && now.Before(current.Until) {
			s.sayLease(current, lease{})
			return current, false, nil
		}
		if mine && !current.Until.Before(now.Add(LeaseFor-leaseRenewAfter)) {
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

// releaseLease ends the lease of a holder that stops (Run, once its ctx ends): it writes until as
// now on its own clock, by compare-and-set over the revision it read from the stream's leader, so
// another sweeper takes the lease at its next sweep instead of LeaseFor after this one's last
// write. It writes nothing unless the lease it reads is still its own, and it is bounded by
// leaseReleaseBound apart from ctx, which has ended; a release the bucket refuses is logged, and
// the lease then lapses as a dead holder's does.
func (s *Sweeper) releaseLease(ctx context.Context) {
	if s.Holder == "" || s.leaseSaid != s.Holder {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseBound)
	defer cancel()
	key := s.key(leaseKey)
	current, revision, err := readLeaderState[lease](releaseCtx, s.state, key, "lease")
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
		// Another sweeper wrote the lease after this read: it is no longer this one's to release.
	default:
		s.Logger.Warn("webhook redelivery lease not released: another sweeper takes it once it lapses",
			append(s.hookAttrs(), "holder", s.Holder, "lease_until", current.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

// sayLease logs the lease's holder when it is not the one this sweeper last logged: held is the
// lease the bucket holds now, and was the one it replaced when this sweeper wrote it.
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
