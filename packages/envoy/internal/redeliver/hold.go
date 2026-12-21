package redeliver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// holdKey keeps the hook's hold (hold), beside its cursor and its records.
const holdKey = "hold"

// strikeReset is how long the sweep must go, free to send GitHub requests and meeting no rate
// limit, before its next limit starts the doubling again at one minute. The quiet is counted from
// the end of the hold, not from the strike that set it: a sweep sends nothing while the hold is
// in force, so a 64-minute hold would otherwise be an hour of its own and every run would reset
// to one minute as the longest hold ran out. The doubling is for a request that keeps failing on
// one secondary limit, as GitHub asks of a client that meets one; it is not a record of the
// hook's whole history, so a limit an hour after the hold before it ended is a new run.
const strikeReset = time.Hour

// hold is the sweep's own backoff after GitHub rate-limits it, kept in the sweep's bucket so that
// every sweep of the hook waits it out, whichever process runs it and after a restart. Until is
// when the sweep may send GitHub a request again; Strikes counts the limits met in the current run
// of them, and StruckAt is the last of those.
type hold struct {
	Until    time.Time `json:"until"`
	Strikes  int       `json:"strikes"`
	StruckAt time.Time `json:"struck_at"`
}

// struck is the hold after one more rate-limited answer that named wait, at now: the later of the
// hold already kept and now plus GitHub's wait or one minute doubled for each strike of the run
// before this one, up to 64 minutes, as GitHub asks of a request that keeps failing on a secondary
// limit. A run whose hold ended more than strikeReset before now starts again at one minute.
func (h hold) struck(now time.Time, wait time.Duration) hold {
	strikes := h.Strikes
	if h.StruckAt.IsZero() || now.Sub(h.Until) > strikeReset {
		strikes = 0
	}
	next := hold{Until: now.Add(max(wait, time.Minute<<min(strikes, 6))), Strikes: strikes + 1, StruckAt: now}
	if h.Until.After(next.Until) {
		next.Until = h.Until
	}
	return next
}

// heldLimit is a request the hold kept the sweep from sending.
type heldLimit struct{ until time.Time }

func (e *heldLimit) Error() string {
	return "GitHub rate-limited the App until " + e.until.Format(time.RFC3339)
}

func (s *Sweeper) readHold() (hold, uint64, error) {
	return readState[hold](s.state, s.key(holdKey), "hold")
}

// limitHeld reads the hold right before every request to GitHub, since another sweep may have
// struck it after this one started. It is a *heldLimit while the hold is in force by the
// sweeper's clock. A request already sent when another sweep strikes is not recalled.
func (s *Sweeper) limitHeld(context.Context) error {
	current, _, err := s.readHold()
	if err != nil {
		return err
	}
	if s.now().Before(current.Until) {
		return &heldLimit{until: current.Until}
	}
	return nil
}

// rateLimited ends a sweep at a rate-limited answer and strikes the hold (hold.struck), keeping a
// later hold another sweep wrote meanwhile (updateHold).
func (s *Sweeper) rateLimited(_ context.Context, report *Report, limited *githubapp.RateLimitError) {
	now := s.now()
	next, err := s.updateHold(func(current hold) (hold, bool) { return current.struck(now, limited.Wait), true })
	if err != nil {
		next = hold{}.struck(now, limited.Wait)
		s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes",
			append(s.hookAttrs(), "until", next.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
	report.Complete, report.RateLimitedUntil = false, next.Until
	s.Logger.Warn("webhook redelivery rate-limited by GitHub", append(s.hookAttrs(), "status", limited.Status, "until", next.Until.Format(time.RFC3339), "strikes", next.Strikes, "error", limited.Error())...)
}

// stateWriteTries is how many times updateState reads a key again after another sweep wrote over
// the value it read, before it gives up.
const stateWriteTries = 5

// updateState writes revise's value of key over the one the bucket holds, what naming it in an
// error. A sweep that wrote between this one's read and its write makes the write a conflict, and
// the value is read again and revised again, so neither sweep's change is lost: two requests in
// flight at once can come back with different waits, and the later hold must stand whichever lands
// first (hold.struck and holdUntil keep the later), and a widening of the look-back must outlive a
// cursor another sweep wrote meanwhile (widenedTo). revise answers false when there is nothing to
// write. The value answered is the one written, or the one the bucket holds when there was nothing
// to write.
func updateState[T any](s *Sweeper, key, what string, revise func(T) (T, bool)) (T, error) {
	var zero T
	var err error
	for range stateWriteTries {
		var current T
		var revision uint64
		if current, revision, err = readState[T](s.state, s.key(key), what); err != nil {
			return zero, err
		}
		next, write := revise(current)
		if !write {
			return current, nil
		}
		if _, err = writeState(s.state, s.key(key), next, revision); !bus.IsCASConflict(err) {
			return next, err
		}
	}
	return zero, err
}

// updateHold is updateState of the hold (holdKey).
func (s *Sweeper) updateHold(revise func(hold) (hold, bool)) (hold, error) {
	return updateState(s, holdKey, "hold", revise)
}

// holdUntil is updateHold's revise for a hold with no strike until until: the hold the bucket holds
// when it already ends at or after until, which stands, and otherwise that hold ending at until.
func holdUntil(until time.Time) func(hold) (hold, bool) {
	return func(current hold) (hold, bool) {
		if !until.After(current.Until) {
			return current, false
		}
		current.Until = until
		return current, true
	}
}

// clearHold forgets the hold a sweep read at its start once the sweep has finished clear of it, so
// the next limit starts again at one minute. The delete names the revision read, so a strike
// another sweep wrote meanwhile stands.
func (s *Sweeper) clearHold(revision uint64) {
	err := s.state.Delete(s.key(holdKey), nats.LastRevision(revision))
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		s.Logger.Warn("webhook redelivery rate limit not cleared", append(s.hookAttrs(), "error", bucketErr(err))...)
	}
}

// Hold is the hook's hold (hold) as another store carries it. Until is when a sweep may send
// GitHub a request again; Strikes counts the limits met in the current run of them, and StruckAt
// is the last of those, zero where no strike set the hold. Dispatch carries it between this bucket
// and the GitHub rate limits it keeps in Postgres (cmd/dispatch, redelivery_hold.go), where a build
// of Dispatch that ran the sweep itself kept its hold, so that neither sweep asks GitHub inside a
// limit the other met while the sweep moves from Dispatch to the listener, or back after a rollback.
type Hold struct {
	Until    time.Time
	Strikes  int
	StruckAt time.Time
}

// CarryHold carries from into hook's hold in kv (hold.carried) and answers the hold kv keeps after
// it, and whether the carry wrote it. The write is the compare-and-set every hold write is, read
// again at a conflict (updateHold), so a strike a sweep writes meanwhile stands. It judges no
// deadline: its caller carries only a limit still in force.
func CarryHold(kv bus.KeyValue, hook string, from Hold) (Hold, bool, error) {
	wrote := false
	kept, err := (&Sweeper{Hook: hook, state: kv}).updateHold(func(current hold) (hold, bool) {
		next, changed := current.carried(hold(from))
		wrote = changed
		return next, changed
	})
	if err != nil {
		return Hold{}, false, fmt.Errorf("carry the redelivery hold: %w", bucketErr(err))
	}
	return Hold(kept), wrote, nil
}

// carried is h with from carried into it, and whether that changed it: the later Until of the two,
// so a carry never shortens a hold, and the Strikes and StruckAt of the later strike, so it never
// takes a run of strikes back to an older one. A from no later in either leaves h as it is.
func (h hold) carried(from hold) (hold, bool) {
	next := h
	if from.Until.After(next.Until) {
		next.Until = from.Until
	}
	if from.StruckAt.After(next.StruckAt) {
		next.Strikes, next.StruckAt = from.Strikes, from.StruckAt
	}
	return next, !next.Until.Equal(h.Until) || !next.StruckAt.Equal(h.StruckAt)
}
