package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
)

const holdKey = "hold"

const strikeReset = time.Hour

const HoldBackoff = time.Minute

type hold struct {
	Until    time.Time                      `json:"until"`
	Strikes  int                            `json:"strikes"`
	StruckAt time.Time                      `json:"struck_at"`
	Owed     map[string]time.Time           `json:"owed,omitempty"`
	Dispatch map[githubrate.Cause]time.Time `json:"dispatch,omitempty"`
	// DispatchAt is when the sweep met each limit in Dispatch, on the sweep's clock as the Untils in
	// Dispatch are, so that an Until less its DispatchAt is GitHub's wait, which no offset between
	// the sweep's clock and Dispatch's changes; Dispatch holds the App for that wait where GitHub
	// stated no end (CarryAppHolds).
	DispatchAt map[githubrate.Cause]time.Time `json:"dispatch_at,omitempty"`
	// DispatchStated is the end GitHub stated for each limit in Dispatch, on GitHub's own clock
	// (githubapp.RateLimitError.Stated). With GitHub's Date (DispatchDate), Dispatch holds the App
	// for GitHub's wait as GitHub's clock reads it, the one less the other; with none, until this
	// end plus a second (AppHoldEnd), on the database's clock. Absent for a limit GitHub stated no
	// end for.
	DispatchStated map[githubrate.Cause]time.Time `json:"dispatch_stated,omitempty"`
	// DispatchDate is GitHub's Date on the refusal that set each limit in DispatchStated, on
	// GitHub's own clock; absent where GitHub sent no Date. DispatchStated less DispatchDate is
	// GitHub's wait, which no offset between GitHub's clock and another moves (githubWait).
	DispatchDate map[githubrate.Cause]time.Time `json:"dispatch_date,omitempty"`
	// DispatchRecorded is, for a limit in Dispatch that Dispatch holds for a wait (all but a no-Date
	// limit with a named end, AppHoldEnd), the end a Dispatch process recorded for it on the
	// database's clock while it left the limit owed, which every later record of the limit holds
	// the App until, so that its end is computed once, at its first record, as main's Dispatch
	// computed it at the refusal (CarryAppHolds, forwardAppHolds).
	DispatchRecorded map[githubrate.Cause]time.Time `json:"dispatch_recorded,omitempty"`
	// DispatchWritten is, for a limit in Dispatch, when the stream's leader stored the write that
	// put the limit there, on the NATS server's clock: the Created of that revision. A carry
	// measures the limit's age from it, on the same clock (CarryAppHolds, Sweeper.bucketNow).
	// Later writes of the hold move the revision's Created, so each write keeps this moment, and
	// fills it from the revision it read for a limit that holds none (hold.stamped): a limit with
	// no moment here is one the revision read put there.
	DispatchWritten map[githubrate.Cause]time.Time `json:"dispatch_written,omitempty"`
}

// stamped is h, read at a revision that the stream's leader stored at written on the NATS server's
// clock, with that moment kept for each limit in Dispatch that keeps none (DispatchWritten). So
// each write keeps the moment of the write that put a limit there, whatever writes came after it.
// A writer of an earlier build drops the moment; a later reader then takes its own revision's
// moment, which is later, so a carry reads a shorter age and holds longer, never shorter.
func (h hold) stamped(written time.Time) hold {
	if written.IsZero() {
		return h
	}
	var kept map[githubrate.Cause]time.Time
	for cause := range h.Dispatch {
		if !h.DispatchWritten[cause].IsZero() {
			continue
		}
		if kept == nil {
			kept = maps.Clone(h.DispatchWritten)
			if kept == nil {
				kept = make(map[githubrate.Cause]time.Time)
			}
		}
		kept[cause] = written
	}
	if kept != nil {
		h.DispatchWritten = kept
	}
	return h
}

// struck is h after a limit the sweep met at now, for which GitHub asks wait: one strike more, and
// a hold until the later of its end and now plus wait, or backoff doubled for each strike before
// this one (up to 64 times). A run whose last strike is more than strikeReset before now starts
// again at one strike, as main's ledger counted from struck_at (ratelimit.StrikeReset).
func (h hold) struck(now time.Time, wait, backoff time.Duration) hold {
	strikes := h.Strikes
	if h.StruckAt.IsZero() || now.Sub(h.StruckAt) > strikeReset {
		strikes = 0
	}
	h.Until = later(h.Until, now.Add(max(wait, backoff<<min(strikes, 6))))
	h.Strikes, h.StruckAt = strikes+1, now
	return h
}

func (h hold) owing(guid string, at time.Time) hold {
	owed := maps.Clone(h.Owed)
	if owed == nil {
		owed = map[string]time.Time{}
	}
	owed[guid] = at
	h.Owed = owed
	return h
}

func (h hold) paying(guid string) hold {
	if _, owes := h.Owed[guid]; !owes {
		return h
	}
	owed := maps.Clone(h.Owed)
	delete(owed, guid)
	if len(owed) == 0 {
		owed = nil
	}
	h.Owed = owed
	return h
}

func (h hold) settled(through time.Time) (hold, bool) {
	next, any := h, false
	for guid, at := range h.Owed {
		if at.After(through) {
			continue
		}
		if until := at.Add(time.Minute); until.After(next.Until) {
			next.Until = until
		}
		next = next.paying(guid)
		any = true
	}
	return next, any
}

type heldLimit struct {
	until      time.Time
	gateClosed bool
}

func (e *heldLimit) Error() string {
	if e.gateClosed {
		return "the webhook redelivery gate is closed until a Dispatch of the release that moved the sweep to the listener opens it"
	}
	return "GitHub rate-limited the App until " + e.until.Format(time.RFC3339)
}

func (s *Sweeper) readHold() (hold, uint64, error) {
	return readState[hold](s.state, s.key(holdKey), "hold")
}

func (s *Sweeper) mayAsk(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := overReconnectsWithin(ctx, s.state, connectionLost, func() (struct{}, error) {
		return struct{}{}, s.limitHeld(ctx)
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Sweeper) limitHeld(ctx context.Context) error {
	if s.Holder != "" {
		held, holding, err := s.leased(ctx)
		if err != nil {
			return err
		}
		if !holding {
			return &lostLease{holder: held.Holder, until: held.Until}
		}
	}
	current, _, written, err := readLeaderStamped[hold](ctx, s.state.KeyValue, s.key(holdKey), "hold")
	if err != nil {
		return err
	}
	if s.Dispatch != nil {
		// A limit with no write moment of its own is one this revision put there (hold.stamped): a
		// forward of a limit another process met measures its age from it (sinceMet).
		if err := s.forwardAppHolds(ctx, current.stamped(written)); err != nil {
			return err
		}
	}
	if s.now().Before(current.Until) {
		return &heldLimit{until: current.Until}
	}
	if err := s.redeliveryGate(ctx); err != nil {
		return err
	}
	if s.Dispatch != nil {
		if s.now().Before(s.dispatchHeldUntil) {
			return &heldLimit{until: s.dispatchHeldUntil}
		}
		answer, err := s.Dispatch.RequestDispatchRedelivery(ctx, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryAdmit, Hook: s.Hook})
		if err != nil {
			return err
		}
		if answer.Held {
			s.dispatchHeldUntil = s.now().Add(answer.Wait)
			return &heldLimit{until: s.dispatchHeldUntil}
		}
		return s.redeliveryGate(ctx)
	}
	return nil
}

func (s *Sweeper) redeliveryGate(ctx context.Context) error {
	if s.Gate {
		gate, _, err := readLeaderState[GateState](ctx, s.state.KeyValue, s.key(gateKey), "gate")
		if err != nil {
			return err
		}
		if !gate.Open(s.now()) {
			s.Logger.Info("webhook redelivery gate closed: no Dispatch of the release that moved the sweep here holds the lease of the sweep Dispatch ran before, so this sweep sends GitHub nothing",
				append(s.hookAttrs(), "gate_until", gate.Until.Format(time.RFC3339Nano), "gate_holder", gate.Holder)...)
			return &heldLimit{gateClosed: true}
		}
	}
	return nil
}

func readLeaderState[T any](ctx context.Context, kv bus.KeyValue, key, what string) (T, uint64, error) {
	value, revision, _, err := readLeaderStamped[T](ctx, kv, key, what)
	return value, revision, err
}

// readLeaderStamped is readLeaderState with the time the stream's leader stored the message it
// read, on the NATS server's clock; zero where the key holds none.
func readLeaderStamped[T any](ctx context.Context, kv bus.KeyValue, key, what string) (T, uint64, time.Time, error) {
	var value T
	entry, err := kv.NewestFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return value, 0, time.Time{}, nil
	}
	if err != nil {
		return value, 0, time.Time{}, fmt.Errorf("read the redelivery %s from its stream's leader: %w", what, bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return value, entry.Revision(), entry.Created(), nil
	}
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		return value, 0, time.Time{}, fmt.Errorf("decode the redelivery %s: %w", what, err)
	}
	return value, entry.Revision(), entry.Created(), nil
}

const strikeWriteBound = 3 * time.Second

const gateKey = "gate"

// GateKey is the key of hook's gate in the bucket: gate for the App hook, <hook>.gate for another.
// A Dispatch writes the key its DISPATCH_REDELIVERY_HOOK names, and a listener's sweep waits on the
// one its ENVOY_WEBHOOK_REDELIVERY_HOOK names, so the two must name the same hook; each logs the
// key at its start.
func GateKey(hook string) string {
	return (&Sweeper{Hook: hook}).key(gateKey)
}

// GateState is the hook's gate as Dispatch writes it: Until is when the gate closes, the zero time
// for a gate Dispatch closed; LastUntil is the latest Until any write of this gate opened it to,
// which every write keeps, a close too, so a hand-back after any close still knows how long a
// request sent under the gate and its strike can run (LastStrikeBy); Holder names the Dispatch
// process that wrote it; and Epoch is the database's clock, in microseconds, when that process took
// the lease, which grows with every take, a take after a restore or a move of the database too, so
// a writer that finds a later Epoch knows another process took the lease after it and writes
// nothing. A sweep reads Until alone.
type GateState struct {
	Until     time.Time `json:"until"`
	LastUntil time.Time `json:"last_until"`
	Holder    string    `json:"holder"`
	Epoch     int64     `json:"epoch"`
}

// LastStrikeBy is the moment by which every request a sweep that waits for the gate started under
// any Until this gate was opened to has ended and the strike its answer called for has landed or
// been given up, on the clock of the writers that wrote those Untils; the zero time for a gate
// never opened. A sweep starts a request at s only while s + gateSendBound < Until for an Until it
// read, the last thing it does before the request (limitHeld), however long that read took;
// githubapp.RequestTimeout bounds the request and the read of its answer; and the strike lands
// within strikeWriteBound of the answer or not at all. So it is Until - gateSendBound +
// RequestTimeout + strikeWriteBound, two seconds before that Until, for the latest Until: LastUntil
// once a close has written the gate, else Until. It leaves out the offset between the sweep's clock
// and the writer's: the caller adds it.
func (g GateState) LastStrikeBy() time.Time {
	latest := g.Until
	if g.LastUntil.After(latest) {
		latest = g.LastUntil
	}
	if latest.IsZero() {
		return time.Time{}
	}
	return latest.Add(githubapp.RequestTimeout + strikeWriteBound - gateSendBound())
}

// Open reports whether a sweep that waits for the gate (Sweeper.Gate) may start a request at now
// under g: whether now plus the longest a request it starts can take to end is before g.Until.
func (g GateState) Open(now time.Time) bool {
	return now.Add(gateSendBound()).Before(g.Until)
}

func gateSendBound() time.Duration {
	return githubapp.RequestTimeout + 5*time.Second
}

// ReadGate answers hook's gate in kv and the revision it was read at, the zero GateState at
// revision zero where kv holds none.
func ReadGate(kv bus.KeyValue, hook string) (GateState, uint64, error) {
	gate, revision, err := readState[GateState](bucket{KeyValue: kv}, (&Sweeper{Hook: hook}).key(gateKey), "gate")
	if err != nil {
		return GateState{}, 0, fmt.Errorf("read the redelivery gate: %w", bucketErr(err))
	}
	return gate, revision, nil
}

// WriteGate writes gate as hook's gate in kv over revision, the compare-and-set every write of
// the sweep's state is (writeState): revision zero creates the key. A write that another writer
// beat answers an error bus.IsCASConflict reads true of, so a Dispatch that lost the lease cannot
// open a gate its successor wrote after it. It answers the revision written.
func WriteGate(kv bus.KeyValue, hook string, gate GateState, revision uint64) (uint64, error) {
	written, err := writeState(bucket{KeyValue: kv}, (&Sweeper{Hook: hook}).key(gateKey), gate, revision)
	if err != nil {
		return 0, fmt.Errorf("write the redelivery gate: %w", bucketErr(err))
	}
	return written, nil
}

func (s *Sweeper) holdBackoff() time.Duration {
	if s.HoldBackoff > 0 {
		return s.HoldBackoff
	}
	return HoldBackoff
}

func (s *Sweeper) rateLimited(ctx context.Context, report *Report, limited *githubapp.RateLimitError) {
	s.reportStruck(report, limited, s.strike(ctx, limited, ""))
}

func (s *Sweeper) reportStruck(report *Report, limited *githubapp.RateLimitError, next hold) {
	report.Complete, report.RateLimitedUntil = false, next.Until
	s.Logger.Warn("webhook redelivery rate-limited by GitHub", append(s.hookAttrs(), "status", limited.Status, "until", next.Until.Format(time.RFC3339), "strikes", next.Strikes, "error", limited.Error())...)
}

func (s *Sweeper) strike(ctx context.Context, limited *githubapp.RateLimitError, guid string) hold {
	primary, appLimited := limited.AppRESTLimit()
	forward := s.Dispatch != nil && appLimited
	cause := githubrate.CauseSecondaryLimit
	if primary {
		cause = githubrate.CausePrimaryLimit
	}
	// met is the clock's own reading, which a step of the sweep's wall clock does not move, so a
	// forward measures the time since the refusal on it (sinceMet).
	now, met := s.now(), s.clock().Now()
	strikeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	// The sweep owes Dispatch the limit under its end on the sweep's clock, which names it, with the
	// end GitHub stated and GitHub's Date, both on GitHub's own clock (githubapp.RateLimitError),
	// whose difference is GitHub's wait, so no offset between the sweep's clock and another enters
	// Dispatch's hold; with no stated end, the wait the sweep's client read, from when the sweep met
	// it.
	forwardUntil := limited.Until
	owe := func(next hold) hold {
		if !forward || !forwardUntil.After(next.Dispatch[cause]) {
			return next
		}
		owed, at, stated, recorded := maps.Clone(next.Dispatch), maps.Clone(next.DispatchAt), maps.Clone(next.DispatchStated), maps.Clone(next.DispatchRecorded)
		dates := maps.Clone(next.DispatchDate)
		if owed == nil {
			owed = make(map[githubrate.Cause]time.Time)
		}
		if at == nil {
			at = make(map[githubrate.Cause]time.Time)
		}
		owed[cause], at[cause] = forwardUntil, now
		if limited.Stated.IsZero() {
			delete(stated, cause)
		} else {
			if stated == nil {
				stated = make(map[githubrate.Cause]time.Time)
			}
			stated[cause] = limited.Stated
		}
		if len(stated) == 0 {
			stated = nil
		}
		if limited.Stated.IsZero() || limited.Date.IsZero() {
			delete(dates, cause)
		} else {
			if dates == nil {
				dates = make(map[githubrate.Cause]time.Time)
			}
			dates[cause] = limited.Date
		}
		if len(dates) == 0 {
			dates = nil
		}
		// The end recorded for the limit this one replaces is not this one's, nor is the moment it
		// was written: this write's own revision holds that (hold.stamped).
		delete(recorded, cause)
		if len(recorded) == 0 {
			recorded = nil
		}
		written := maps.Clone(next.DispatchWritten)
		delete(written, cause)
		if len(written) == 0 {
			written = nil
		}
		next.Dispatch, next.DispatchAt, next.DispatchStated, next.DispatchRecorded = owed, at, stated, recorded
		next.DispatchDate, next.DispatchWritten = dates, written
		return next
	}
	dryRun := isDryRun(ctx)
	var preview hold
	next, err := s.strikeHold(strikeCtx, func(current hold) (hold, bool) {
		if dryRun {
			// A dry run writes no backoff and no strike, as main's previewed its strike in a
			// transaction it rolled back (Limits.PreviewStrike); it keeps only the App limit it owes
			// Dispatch, which main's dry run recorded as any App call's.
			preview = current.struck(now, limited.Wait, s.holdBackoff())
			owed := owe(current)
			return owed, len(owed.Dispatch) != len(current.Dispatch) || !owed.Dispatch[cause].Equal(current.Dispatch[cause]) ||
				!owed.DispatchStated[cause].Equal(current.DispatchStated[cause])
		}
		return owe(current.struck(now, limited.Wait, s.holdBackoff()).paying(guid)), true
	})
	if dryRun && err == nil {
		next.Until, next.Strikes, next.StruckAt = preview.Until, preview.Strikes, preview.StruckAt
	}
	switch {
	case err != nil:
		next = hold{}.struck(now, limited.Wait, s.holdBackoff())
		if forward && forwardUntil.After(s.unstoredAppHolds[cause]) {
			if s.unstoredAppHolds == nil {
				s.unstoredAppHolds = make(map[githubrate.Cause]time.Time)
				s.unstoredAppStarts = make(map[githubrate.Cause]time.Time)
				s.unstoredAppStated = make(map[githubrate.Cause]time.Time)
				s.unstoredAppDates = make(map[githubrate.Cause]time.Time)
				s.unstoredAppMet = make(map[githubrate.Cause]time.Time)
			}
			s.unstoredAppHolds[cause], s.unstoredAppStarts[cause], s.unstoredAppStated[cause] = forwardUntil, now, limited.Stated
			s.unstoredAppDates[cause], s.unstoredAppMet[cause] = limited.Date, met
		}
		s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes",
			append(s.hookAttrs(), "until", next.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	case !dryRun:
		s.reportHold(next, now, githubrate.CauseOwnBackoff, next.Strikes)
	}
	if forward && next.Dispatch[cause].Equal(forwardUntil) {
		// This process stored the limit, so it knows when it met it.
		if s.appMet == nil {
			s.appMet = make(map[githubrate.Cause]appMet)
		}
		s.appMet[cause] = appMet{until: forwardUntil, at: met}
	}
	if forward {
		if err := s.forwardAppHolds(context.WithoutCancel(ctx), next); err != nil {
			s.Logger.Error("webhook redelivery App hold not recorded in Dispatch", append(s.hookAttrs(), "error", err)...)
		}
	}
	return next
}

const appHoldForwardBound = 3 * time.Second

// appMet is the sweep's clock's own reading (at) when the sweep met the App limit that ends at
// until on the sweep's clock (Sweeper.sinceMet).
type appMet struct{ until, at time.Time }

// sinceMet answers how long ago the sweep met an App limit, with no reading of the sweep's wall
// clock: from met, the sweep's clock's own reading when this process met it (appMet,
// unstoredAppMet), which a step of the wall clock does not move; or else, for a limit another
// process of the sweep met (a listener before its restart), the limit's age in the bucket, as a
// carry measures it (CarryAppHolds): from written, when the stream's leader stored the write that
// put the limit there (hold.DispatchWritten), to a probe of the NATS server's clock (bucketNow),
// both on the NATS server's clock. A forward probes once (probed), and only for such a limit. A
// limit with no write moment (an earlier build's) has no age, so it holds longer, never shorter.
// The age leaves the limits F1 and F1b (CarriedAppHold.Wait), as the server's carry does.
func (s *Sweeper) sinceMet(ctx context.Context, met, written time.Time, probed *time.Time) (time.Duration, error) {
	switch {
	case !met.IsZero():
		return s.clock().Now().Sub(met), nil
	case written.IsZero():
		return 0, nil
	}
	if probed.IsZero() {
		now, err := s.bucketNow(ctx)
		if err != nil {
			return 0, err
		}
		*probed = now
	}
	return max(probed.Sub(written), 0), nil
}

// githubWait is GitHub's wait for an App limit as GitHub's own clock reads it: the end it stated
// less its Date, plus StatedEndMargin for the Date's whole second. GitHub's Date is its clock when
// it answered, rounded down to the second, so GitHub's limit ends at most this long after GitHub's
// answer, whatever any reader's clock reads.
func githubWait(stated, date time.Time) time.Duration {
	return stated.Sub(date) + StatedEndMargin
}

// forwardAppHolds forwards each App limit stored owes Dispatch, or the sweep could not store, as a
// wait left now, which Dispatch holds the App for from when it records it, on the database's clock,
// as main's Dispatch recorded the wait at the refusal: GitHub's wait as GitHub's clock reads it
// (githubWait) where GitHub sent its Date, or else the wait the sweep's client read (Until less
// start), less the time since the sweep met the limit (sinceMet). Where GitHub sent no Date but
// named an end, it forwards that end (Stated), which Dispatch holds the App until (AppHoldEnd); and
// where a Dispatch process recorded an end for the limit before, that end, which Dispatch holds the
// App until. It forwards the limit's start and end on the sweep's clock, which name it and which
// Dispatch reports for a limit that has run out. A limit it leaves owed (OwedAppHoldKeeper) keeps
// the end Dispatch recorded for it, so that no later record moves that end. stored carries the
// moment each of its limits was written (hold.stamped).
func (s *Sweeper) forwardAppHolds(ctx context.Context, stored hold) error {
	var probed time.Time
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		until, start, stated, recorded := stored.Dispatch[cause], stored.DispatchAt[cause], stored.DispatchStated[cause], stored.DispatchRecorded[cause]
		date, written := stored.DispatchDate[cause], stored.DispatchWritten[cause]
		var met time.Time
		if stores := s.appMet[cause]; stores.until.Equal(until) {
			met = stores.at
		}
		if unstored := s.unstoredAppHolds[cause]; unstored.After(until) {
			until, start, stated, recorded = unstored, s.unstoredAppStarts[cause], s.unstoredAppStated[cause], time.Time{}
			date, written, met = s.unstoredAppDates[cause], time.Time{}, s.unstoredAppMet[cause]
		}
		if until.IsZero() {
			continue
		}
		var left time.Duration
		measure := recorded.IsZero()
		switch {
		case !stated.IsZero() && !date.IsZero():
			// Dispatch holds for GitHub's wait, not until a moment on any clock.
			left, stated = githubWait(stated, date), time.Time{}
		case !stated.IsZero():
			measure = false
		case !start.IsZero():
			left = until.Sub(start)
		default:
			// A limit an earlier build wrote with no start holds for a minute, as a carry holds it.
			left, measure = time.Minute, false
		}
		if measure {
			since, err := s.sinceMet(ctx, met, written, &probed)
			if err != nil {
				return fmt.Errorf("measure the age of the App's rate limit before its forward to Dispatch: %w", err)
			}
			left -= since
		}
		forwardCtx, cancel := context.WithTimeout(ctx, appHoldForwardBound)
		answer, err := s.Dispatch.RequestDispatchRedelivery(forwardCtx, bus.DispatchRedeliveryRequest{
			Operation: bus.RedeliveryHold, Hook: s.Hook, Until: until, Start: start, Wait: left,
			Primary: cause == githubrate.CausePrimaryLimit, Stated: stated, Recorded: recorded,
		})
		cancel()
		if err != nil {
			return fmt.Errorf("forward the App's rate limit to Dispatch: %w", err)
		}
		delete(s.unstoredAppHolds, cause)
		delete(s.unstoredAppStated, cause)
		delete(s.unstoredAppStarts, cause)
		delete(s.unstoredAppDates, cause)
		delete(s.unstoredAppMet, cause)
		if stored.Dispatch[cause].IsZero() {
			continue
		}
		if keepsOwedAppHolds(s.Dispatch) {
			if answer.Recorded.IsZero() || !stored.Dispatch[cause].Equal(until) {
				continue
			}
			keepCtx, cancel := context.WithTimeout(ctx, strikeWriteBound)
			_, err = s.strikeHold(keepCtx, func(current hold) (hold, bool) { return current.recordedEnd(cause, until, answer.Recorded) })
			cancel()
			if err != nil {
				return fmt.Errorf("keep the end Dispatch recorded for the App hold: %w", bucketErr(err))
			}
			continue
		}
		clearCtx, cancel := context.WithTimeout(ctx, strikeWriteBound)
		_, err = s.strikeHold(clearCtx, func(current hold) (hold, bool) { return current.acknowledged(cause, until) })
		cancel()
		if err != nil {
			return fmt.Errorf("clear the acknowledged App hold: %w", bucketErr(err))
		}
	}
	return nil
}

// OwedAppHoldKeeper is a DispatchService that records the App limits a sweep forwards but cannot
// report them in the App's github_rate message, as Dispatch's server does (envoy-dispatch
// redeliver-webhooks, which runs with no server). Where KeepsOwedAppHolds is true, a sweep leaves
// each limit it forwarded owed in its hold, so that the server's carry (CarryAppHolds) records it
// again, reports it and clears it, as main's server reported the limit its sweep met.
type OwedAppHoldKeeper interface {
	KeepsOwedAppHolds() bool
}

func keepsOwedAppHolds(dispatch DispatchService) bool {
	keeper, ok := dispatch.(OwedAppHoldKeeper)
	return ok && keeper.KeepsOwedAppHolds()
}

// acknowledged clears the App limit of cause that h owes Dispatch once Dispatch has stored it until
// until, unless a later limit of that cause replaced it meanwhile.
func (h hold) acknowledged(cause githubrate.Cause, until time.Time) (hold, bool) {
	if kept := h.Dispatch[cause]; kept.IsZero() || kept.After(until) {
		return h, false
	}
	delete(h.Dispatch, cause)
	delete(h.DispatchAt, cause)
	delete(h.DispatchStated, cause)
	delete(h.DispatchDate, cause)
	delete(h.DispatchRecorded, cause)
	delete(h.DispatchWritten, cause)
	return h, true
}

// recordedEnd keeps end, the end a Dispatch process recorded on the database's clock for the limit
// of cause that ends at until on the sweep's clock and that Dispatch holds for a wait, so that every
// later record of the limit holds the App until that end (DispatchRecorded); false where h no
// longer owes that limit, where Dispatch holds it until the end GitHub named with no Date
// (AppHoldEnd), or where it keeps a recorded end for it already.
func (h hold) recordedEnd(cause githubrate.Cause, until, end time.Time) (hold, bool) {
	named := !h.DispatchStated[cause].IsZero() && h.DispatchDate[cause].IsZero()
	if !h.Dispatch[cause].Equal(until) || named || !h.DispatchRecorded[cause].IsZero() {
		return h, false
	}
	recorded := maps.Clone(h.DispatchRecorded)
	if recorded == nil {
		recorded = make(map[githubrate.Cause]time.Time)
	}
	recorded[cause] = end
	h.DispatchRecorded = recorded
	return h, true
}

// StatedEndMargin is what Dispatch adds to GitHub's wait for an App limit (githubWait), or to the
// end GitHub named with no Date (AppHoldEnd): GitHub's Date names whole seconds, so its answer came
// up to a second after the Date it names.
const StatedEndMargin = time.Second

// AppHoldEnd is when Dispatch holds the App until for an App limit whose end GitHub named as
// stated, on GitHub's own clock, in an answer with no Date (X-RateLimit-Reset, or a Retry-After
// date): that end plus StatedEndMargin. With no Date, GitHub's clock names the end alone, so no
// wait can be read without a reader's clock. Dispatch writes the end to its rate limits as a moment
// and holds it on the database's clock (ratelimit.Store.RecordUntil); a Dispatch process holds it
// in its memory until it on its own clock (cmd/dispatch, listenerAppHolds.carried), as main's
// Dispatch, which met the refusal, read the reset on its own clock (githubrate.LimitWait at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa). The limit this leaves (B2b), on Dispatch's App JWT:
// the hold ends early or late by the offset of the clock that reads it from GitHub's, as main's
// did. While a process's watch of the hold is not current, its App calls go one at a time, so a
// clock ahead by d adds at most d divided by GitHub's answer time, plus one, refused App-JWT
// requests per process for each such refusal; while it is current, its calls go together, as
// main's did. GitHub sends a Date with every answer (RFC 9110 section 6.6.1), so only an answer
// whose Date something on the way dropped comes here.
//
// Every other App limit Dispatch holds for a wait (githubWait, CarriedAppHold.Wait), which no
// offset between two clocks moves (B2): it ends never before GitHub's end, and never more than
// githubapp.LimitRecordTimeout (5 s) before main's end, which came main's record latency after
// GitHub's answer; GitHub accepts calls in that window, so it holds no refusal: 0 refused App-JWT
// requests an hour, where fb10's B2 held an early window of up to 25 s once per GitHub refusal.
func AppHoldEnd(stated time.Time) time.Time {
	return stated.Add(StatedEndMargin)
}

// CarriedAppHold is an App limit a sweep owes Dispatch, as CarryAppHolds hands it to its store.
type CarriedAppHold struct {
	// Primary is whether it is GitHub's primary REST limit.
	Primary bool
	// End is when Dispatch holds the App until, on the database's clock, where that is a moment:
	// the end a Dispatch process recorded for the limit before (hold.DispatchRecorded), or, where
	// GitHub sent no Date but named an end, that end plus StatedEndMargin (AppHoldEnd). It may have
	// passed. Zero where neither is known; Dispatch then records Wait.
	End time.Time
	// Wait is how long the limit holds from Measured: GitHub's wait as GitHub's clock reads it
	// (githubWait) where GitHub sent its Date, or else the wait the sweep's client read (Until less
	// At, both on the sweep's clock), less the limit's age: the time from the write that put the
	// limit in the bucket (hold.DispatchWritten) to a probe write of the carry (Sweeper.bucketNow),
	// both on the NATS server's clock. Zero where End holds the limit alone (no Date). Dispatch
	// records what is left of it when its record's statement begins, as main recorded a wait:
	// now() plus it, on the database's clock; a process holds it in its memory from Measured, on
	// its monotonic clock. So no offset between the clocks of GitHub, the database, the NATS
	// servers or the processes moves the hold, only their rates.
	//
	// The limit this leaves (F1), on Dispatch's App JWT: a carried App limit ends never before
	// GitHub's end, and at most these after it: StatedEndMargin (1 s) where GitHub sent its Date;
	// the sweep's write latency, from At to the write, at most strikeWriteBound (3 s) for a write
	// the sweep sees land; the probe's write and read, at most bucketClockProbeBound (2 s); and the
	// record's residual, from Measured to its statement's now(), at most
	// githubapp.LimitRecordTimeout (5 s), which bounds the record (cmd/dispatch, recordAppHold).
	// Main's end came its record latency, up to 5 s, after GitHub's answer plus its wait, so this
	// end can come up to that much before main's, while GitHub accepts calls. That first record's
	// end is kept (the store's answer, DispatchRecorded), so a later record holds no longer. A limit
	// with no At (an earlier build) holds for a minute, GitHub's wait where it names none
	// (githubrate.LimitWait); a limit whose write moment a writer of an earlier build dropped is
	// measured from a later write, so it holds longer, never shorter.
	//
	// The age compares two moments that the stream's leader stored. Where leadership moves between
	// the write and the probe, they are two servers' clocks, and the age is off by their offset.
	// Where the carrier knows a moment on its own monotonic clock after which the limit's write came
	// (WrittenAfter: a read of the stream's leader that answered an older revision than the one
	// that put the limit), the age is at most the time from that moment to the probe's answer, so
	// an age that a leader's clock makes too long is cut to it. The limit this leaves (F1b), on
	// Dispatch's App JWT: where leadership moved during the limit's age and the probe's leader's
	// clock is ahead of the write's by d, the hold ends up to d early where the carrier knows no
	// such moment (the server's carry every 30 s; a watch's carry of a limit a revision before the
	// one it read put there; the first carry after a watch starts; or a listener's forward of a
	// limit another listener process met, Sweeper.sinceMet), and never early where it
	// knows one. A revision names neither the server that stored it nor that server's clock offset,
	// so no reader can tell which clock stamped it; the late side, an age of 0, would hold a limit
	// that Dispatch first carries long after its write (after Dispatch was down) for its whole wait
	// from the carry, up to an hour late for a primary limit, and fail calls main sent. Worst case:
	// GitHub refuses each App-JWT request sent in that early window, at most 6.1 a second (the peak
	// App-JWT rate) times d, once for each such carry of a limit; NATS servers that keep their
	// clocks within 1 s of each other leave at most 7 such refusals a carry.
	Wait time.Duration
	// Measured is when Wait was measured, on the monotonic clock of the process that reads it: when
	// the carry's probe answered, or when it read the hold. Zero where Wait is not known (End
	// alone).
	Measured time.Time
	// At is when the sweep met it, on the sweep's clock as Until is; zero where the limit holds no
	// start (an earlier build). Dispatch reports a limit that has run out as the one from At to
	// Until, as main's Dispatch reported the limit it met at the refusal.
	At time.Time
	// Until is its end on the sweep's clock, which names it: a limit the bucket still owes is
	// handed again with the same Until, and a later limit of its cause with a later one.
	Until time.Time
}

// ErrOwedAppHoldsUnread wraps the failure of a carry (CarryAppHolds) that did not hand its store
// every App limit the hold owes: its read of the hold, or its probe of the NATS server's clock,
// failed. A carry that fails otherwise handed store each limit the hold owes.
var ErrOwedAppHoldsUnread = errors.New("the App limits the redelivery hold owes Dispatch were not read")

// clockProbeKey is the key a carry writes to read the NATS server's clock (Sweeper.bucketNow). It
// is under the hold's own token, which no hook can be (ValidHook), so it names no hook's key.
const clockProbeKey = holdKey + ".clock"

// bucketClockProbeBound bounds a carry's probe of the NATS server's clock (Sweeper.bucketNow): its
// write of clockProbeKey and its read of that write from the stream's leader, together.
const bucketClockProbeBound = 2 * time.Second

// bucketNow answers the NATS server's clock now: it writes clockProbeKey and reads back when the
// stream's leader stored that write, within bucketClockProbeBound.
func (s *Sweeper) bucketNow(ctx context.Context) (time.Time, error) {
	probeCtx, cancel := context.WithTimeout(ctx, bucketClockProbeBound)
	defer cancel()
	key := s.key(clockProbeKey)
	revision, err := s.state.PutWithin(probeCtx, key, []byte("{}"))
	if err != nil {
		return time.Time{}, fmt.Errorf("write the probe of the NATS server's clock: %w", bucketErr(err))
	}
	entry, err := s.state.GetRevisionFromLeader(probeCtx, key, revision)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the probe of the NATS server's clock: %w", bucketErr(err))
	}
	return entry.Created(), nil
}

// HoldKey is the key of hook's hold in the bucket: hold for the App hook, <hook>.hold for another.
func HoldKey(hook string) string {
	return (&Sweeper{Hook: hook}).key(holdKey)
}

// OwesAppHolds reports whether entry, a revision of a hold as a watch of HoldKey delivers it, owes
// Dispatch an App limit (CarryAppHolds): false for a delete or a purge; true for a value it cannot
// decode, whose carry then says why.
func OwesAppHolds(entry jetstream.KeyValueEntry) bool {
	if entry.Operation() != jetstream.KeyValuePut {
		return false
	}
	var stored hold
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		return true
	}
	return len(stored.Dispatch) > 0
}

// WrittenAfter is a carrier's evidence of when revisions of a hold were written (CarryAppHolds):
// each revision after Revision was written after At, a moment on the carrier's monotonic clock. A
// read of the stream's leader sent at At that answered Revision as the hold's newest gives it. The
// zero value is no evidence.
type WrittenAfter struct {
	Revision uint64
	At       time.Time
}

// CarryAppHolds hands store each App limit that hook's hold in kv still owes Dispatch: a limit a
// sweep met whose forward Dispatch did not acknowledge (forwardAppHolds). It hands store a limit
// that has run out too, so that Dispatch reports it in the App's github_rate message as main's
// Dispatch, which ran the sweep, reported it at the refusal. Where acknowledge is true it then
// clears each limit store kept, unless a later limit of that cause replaced it meanwhile, so a
// limit stays owed until Dispatch holds the App for it, whether or not a sweep runs again. store
// commits each limit before CarryAppHolds clears it, so a process that reads the bucket and then
// Dispatch's rate limits finds a limit another process carries meanwhile in one or the other. A
// process that cannot report the limit in the App's github_rate message passes acknowledge false
// and leaves it owed for the server (OwedAppHoldKeeper). store answers the end it recorded for a
// limit with no End, on the database's clock, zero where it recorded none; a limit left owed keeps
// that end (DispatchRecorded), which every later carry hands on as its End, so that the end is
// computed once. For a limit it holds for a wait, it probes the NATS server's clock once per
// carry (bucketNow) and hands store the wait less the limit's age (CarriedAppHold.Wait); where
// the revision it reads put the limit there and is later than after.Revision, the age is at most
// the time from after.At to the probe's answer. It hands store every limit whatever store answers
// for another; an error that wraps ErrOwedAppHoldsUnread says it handed store none.
func CarryAppHolds(ctx context.Context, kv bus.KeyValue, hook string, after WrittenAfter, store func(CarriedAppHold) (time.Time, error),
	acknowledge bool) error {
	s := &Sweeper{Hook: hook, state: bucket{KeyValue: kv}}
	var current hold
	var revision uint64
	var stored time.Time
	_, err := overReconnectsWithin(ctx, s.state, connectionLost, func() (struct{}, error) {
		var err error
		current, revision, stored, err = readLeaderStamped[hold](ctx, s.state.KeyValue, s.key(holdKey), "hold")
		return struct{}{}, err
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOwedAppHoldsUnread, bucketErr(err))
	}
	// A limit with no write moment of its own is one this revision put there (hold.stamped).
	current = current.stamped(stored)
	evidence := !after.At.IsZero() && revision > after.Revision
	var owed []CarriedAppHold
	var probed, answered time.Time
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		until := current.Dispatch[cause]
		if until.IsZero() {
			continue
		}
		carried := CarriedAppHold{Primary: cause == githubrate.CausePrimaryLimit, Until: until, At: current.DispatchAt[cause]}
		stated, date := current.DispatchStated[cause], current.DispatchDate[cause]
		if !stated.IsZero() && date.IsZero() {
			// The limit this leaves is B2b (AppHoldEnd).
			carried.End = AppHoldEnd(stated)
			owed = append(owed, carried)
			continue
		}
		// The limit this leaves is B2 (AppHoldEnd), with F1 and F1b (CarriedAppHold.Wait).
		carried.End, carried.Measured = current.DispatchRecorded[cause], time.Now()
		switch {
		case !stated.IsZero():
			carried.Wait = githubWait(stated, date)
		case carried.At.IsZero():
			carried.Wait = time.Minute
		default:
			carried.Wait = until.Sub(carried.At)
		}
		if written := current.DispatchWritten[cause]; !written.IsZero() && (!stated.IsZero() || !carried.At.IsZero()) {
			if probed.IsZero() {
				if probed, err = s.bucketNow(ctx); err != nil {
					return fmt.Errorf("%w: %w", ErrOwedAppHoldsUnread, err)
				}
				answered = time.Now()
			}
			age := max(probed.Sub(written), 0)
			if evidence && written.Equal(stored) {
				age = min(age, max(answered.Sub(after.At), 0))
			}
			carried.Wait, carried.Measured = max(carried.Wait-age, 0), answered
		}
		owed = append(owed, carried)
	}
	var errs []error
	for _, carried := range owed {
		cause, until := githubrate.CauseSecondaryLimit, carried.Until
		if carried.Primary {
			cause = githubrate.CausePrimaryLimit
		}
		end, err := store(carried)
		switch {
		case err != nil:
			errs = append(errs, err)
		case !acknowledge && (!carried.End.IsZero() || end.IsZero()):
		case !acknowledge:
			if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.recordedEnd(cause, until, end) }); err != nil {
				errs = append(errs, fmt.Errorf("keep the end Dispatch recorded for the App limit: %w", bucketErr(err)))
			}
		default:
			if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.acknowledged(cause, until) }); err != nil {
				errs = append(errs, fmt.Errorf("clear the App limit Dispatch stored: %w", bucketErr(err)))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Sweeper) reportHold(next hold, now time.Time, cause githubrate.Cause, struck int) {
	limit := limitstate.Limit{
		Scope: s.key(holdKey), Until: next.Until, Wait: next.Until.Sub(now),
		Strikes: next.Strikes, StruckAt: next.StruckAt, StartedAt: now, Cause: cause,
	}
	if s.ReportHold != nil {
		s.ReportHold(limit, struck)
	}
	if s.reportedHolds != nil {
		s.reportedHolds.hold(limit, struck)
	}
}

type struckLimit struct {
	limited *githubapp.RateLimitError
	hold    hold
}

func (e *struckLimit) Error() string { return e.limited.Error() }
func (e *struckLimit) Unwrap() error { return e.limited }

func (s *Sweeper) owe(ctx context.Context, guid string, at time.Time) error {
	oweCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	_, err := s.strikeHold(oweCtx, func(current hold) (hold, bool) { return current.owing(guid, at), true })
	return err
}

func (s *Sweeper) paid(ctx context.Context, guid string) {
	payCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	_, err := s.strikeHold(payCtx, func(current hold) (hold, bool) {
		next := current.paying(guid)
		return next, len(next.Owed) != len(current.Owed)
	})
	if err != nil {
		s.Logger.Warn("webhook redelivery request left owed in the hold; it is settled as a strike once its claim is void",
			append(s.hookAttrs(), "error", bucketErr(err))...)
	}
}

func (s *Sweeper) settleVoid(ctx context.Context, now time.Time) {
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	_, err := s.strikeHold(settleCtx, func(current hold) (hold, bool) { return current.settled(now.Add(-claimDeadline())) })
	if err != nil {
		s.Logger.Warn("webhook redelivery requests owed in the hold not settled", append(s.hookAttrs(), "error", bucketErr(err))...)
	}
}

// SettleOwed settles, as strikes, every request hook's hold in kv owes an outcome for (hold.settled),
// read from the stream's leader and written by compare-and-set within ctx (strikeHold), and
// answers the hold kv keeps after it. A hand-back calls it once no request sent under the gate can
// still be in flight, so a limit whose strike the bucket refused still holds the sweep it hands to.
func SettleOwed(ctx context.Context, kv bus.KeyValue, hook string) (Hold, error) {
	kept, err := (&Sweeper{Hook: hook, state: bucket{KeyValue: kv}}).strikeHold(ctx, func(current hold) (hold, bool) {
		return current.settled(time.Now().Add(time.Hour))
	})
	if err != nil {
		return Hold{}, fmt.Errorf("settle the requests the redelivery hold owes: %w", bucketErr(err))
	}
	return kept.portable(), nil
}

// strikeHold writes revise's change of the hold, read from the stream's leader, by compare-and-set
// within ctx, reading it again at a conflict. revise gets the hold stamped with the moment its
// revision was stored (hold.stamped), so each write keeps when each App limit was written.
func (s *Sweeper) strikeHold(ctx context.Context, revise func(hold) (hold, bool)) (hold, error) {
	key := s.key(holdKey)
	var err error
	for range stateWriteTries {
		var current hold
		var revision uint64
		var written time.Time
		_, err = overReconnectsWithin(ctx, s.state, connectionLost, func() (struct{}, error) {
			current, revision, written, err = readLeaderStamped[hold](ctx, s.state.KeyValue, key, "hold")
			return struct{}{}, err
		})
		if err != nil {
			return hold{}, err
		}
		current = current.stamped(written)
		next, write := revise(current)
		if !write {
			return current, nil
		}
		data, marshalErr := json.Marshal(next)
		if marshalErr != nil {
			return hold{}, marshalErr
		}
		switch {
		case next.empty() && revision != 0:
			_, err = overReconnectsWithin(ctx, s.state, neverSent, func() (struct{}, error) {
				return struct{}{}, s.state.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
			})
		case revision == 0:
			_, err = overReconnectsWithin(ctx, s.state, neverSent, func() (uint64, error) {
				return s.state.CreateWithin(ctx, key, data)
			})
		default:
			_, err = overReconnectsWithin(ctx, s.state, neverSent, func() (uint64, error) {
				return s.state.UpdateWithin(ctx, key, data, revision)
			})
		}
		if !bus.IsCASConflict(err) {
			return next, err
		}
	}
	return hold{}, err
}

func (h hold) empty() bool {
	return h.Until.IsZero() && h.Strikes == 0 && h.StruckAt.IsZero() && len(h.Owed) == 0 && len(h.Dispatch) == 0
}

const stateWriteTries = 5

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

// updateHold is updateState for the hold, whose revise gets the hold stamped with the moment its
// revision was stored (hold.stamped), as strikeHold's does.
func (s *Sweeper) updateHold(revise func(hold) (hold, bool)) (hold, error) {
	var err error
	for range stateWriteTries {
		var current hold
		var revision uint64
		var written time.Time
		if current, revision, written, err = readStateStamped[hold](s.state, s.key(holdKey), "hold"); err != nil {
			return hold{}, err
		}
		current = current.stamped(written)
		next, write := revise(current)
		if !write {
			return current, nil
		}
		if _, err = writeState(s.state, s.key(holdKey), next, revision); !bus.IsCASConflict(err) {
			return next, err
		}
	}
	return hold{}, err
}

func holdUntil(until time.Time) func(hold) (hold, bool) {
	return func(current hold) (hold, bool) {
		if !until.After(current.Until) {
			return current, false
		}
		current.Until = until
		return current, true
	}
}

func (s *Sweeper) clearHold(ctx context.Context, start hold) {
	current, revision, err := readLeaderState[hold](ctx, s.state.KeyValue, s.key(holdKey), "hold")
	if err == nil && (revision == 0 || current.empty() || !current.Until.Equal(start.Until) || !current.StruckAt.Equal(start.StruckAt) ||
		current.Strikes != start.Strikes || len(current.Owed) > 0 || len(current.Dispatch) > 0) {
		return
	}
	if err == nil {
		err = s.state.DeleteWithin(ctx, s.key(holdKey), jetstream.LastRevision(revision))
	}
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		s.Logger.Warn("webhook redelivery rate limit not cleared", append(s.hookAttrs(), "error", bucketErr(err))...)
	}
}

// Hold is the hook's hold (hold) as another store carries it. Until is when a sweep may send
// GitHub a request again; Strikes counts the limits met in the current run of them, and StruckAt
// is the last of those, zero where no strike set the hold; Owed is what the hold owes (hold.Owed),
// which no carry writes. Dispatch carries it between this bucket and the GitHub rate limits it
// keeps in Postgres (cmd/dispatch, redelivery_hold.go), where a build of Dispatch that ran the
// sweep itself kept its hold, so that neither sweep asks GitHub inside a limit the other met while
// the sweep moves from Dispatch to the listener, or back after a rollback.
type Hold struct {
	Until    time.Time
	Strikes  int
	StruckAt time.Time
	Owed     map[string]time.Time
}

func (h hold) portable() Hold {
	return Hold{Until: h.Until, Strikes: h.Strikes, StruckAt: h.StruckAt, Owed: h.Owed}
}

// CarryHold carries from's Until, Strikes and StruckAt into hook's hold in kv (hold.carried) and
// answers the hold kv keeps after it, and whether the carry wrote it. The hold is read from the
// leader of the bucket's stream and written by compare-and-set within ctx, read again at a conflict
// (strikeHold), so a strike a sweep writes meanwhile stands, and a copy a write behind, which a
// direct read may reach, never answers a hold the leader has replaced: a carry that answers no
// error answers the newest hold. It judges no deadline: its caller carries a limit in force, or one
// whose run of strikes still counts.
func CarryHold(ctx context.Context, kv bus.KeyValue, hook string, from Hold) (Hold, bool, error) {
	wrote := false
	kept, err := (&Sweeper{Hook: hook, state: bucket{KeyValue: kv}}).strikeHold(ctx, func(current hold) (hold, bool) {
		next, changed := current.carried(from)
		wrote = changed
		return next, changed
	})
	if err != nil {
		return Hold{}, false, fmt.Errorf("carry the redelivery hold: %w", bucketErr(err))
	}
	return kept.portable(), wrote, nil
}

func (h hold) carried(from Hold) (hold, bool) {
	next := h
	if from.Until.After(next.Until) {
		next.Until = from.Until
	}
	if from.StruckAt.After(next.StruckAt) {
		next.Strikes, next.StruckAt = from.Strikes, from.StruckAt
	}
	return next, !next.Until.Equal(h.Until) || !next.StruckAt.Equal(h.StruckAt)
}
