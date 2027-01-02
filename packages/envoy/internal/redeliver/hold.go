package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"sync"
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
	// DispatchAt is when the sweep met each limit in Dispatch: its client's reading at the
	// refusal, the Until less the wait, on the sweep's clock as the Untils in Dispatch are, so that
	// an Until less its DispatchAt is the wait the sweep's client read, which no offset between the
	// sweep's clock and Dispatch's, and no step of the sweep's clock before the strike, changes;
	// Dispatch holds the App for that wait (appLimitWait).
	DispatchAt map[githubrate.Cause]time.Time `json:"dispatch_at,omitempty"`
	// DispatchStated is the end GitHub stated for each limit in Dispatch, on GitHub's own clock
	// (githubapp.RateLimitError.Stated). With GitHub's Date (DispatchDate), Dispatch holds the App
	// for no longer than GitHub's wait as GitHub's clock reads it, the one less the other; with
	// none, until this end plus a second (AppHoldEnd), on the database's clock. Absent for a limit
	// GitHub stated no end for.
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
	// DispatchID names each limit in Dispatch: a random number the strike that met the limit drew,
	// which no clock moves, so an acknowledgement or a clear removes that limit and no other
	// (hold.names). Absent for a limit an earlier build wrote, which its Until names.
	DispatchID map[githubrate.Cause]uint64 `json:"dispatch_id,omitempty"`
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
	current, _, err := readLeaderState[hold](ctx, s.state.KeyValue, s.key(holdKey), "hold")
	if err != nil {
		return err
	}
	if s.Dispatch != nil {
		if err := s.forwardAppHolds(ctx, current); err != nil {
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
	// The sweep owes Dispatch the limit under its end on the sweep's clock, with its start there,
	// whose difference is the wait the sweep's client read (githubrate.LimitWait), and the end
	// GitHub stated and GitHub's Date, both on GitHub's own clock (githubapp.RateLimitError), whose
	// difference is GitHub's wait (appLimitWait). The start is the client's own reading at the
	// refusal, the end less the wait, not now: a step of the wall clock between the two readings
	// would shorten the wait. id names the limit wherever it is owed, whatever any clock reads
	// (hold.names); each try of the write below owes the same one. A limit replaces the one of
	// its cause that the hold owes where it ends later on the sweep's clock, or, where this
	// process met that one too, where it ends later on the sweep's monotonic clock
	// (endsLaterHere), so a step of the wall clock drops no later limit.
	forwardUntil, forwardAt := limited.Until, now
	if !forwardUntil.IsZero() {
		forwardAt = forwardUntil.Add(-limited.Wait)
	}
	id := newLimitID()
	owe := func(next hold) hold {
		if !forward || !(forwardUntil.After(next.Dispatch[cause]) || s.endsLaterHere(next, cause, met, limited.Wait)) {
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
		owed[cause], at[cause] = forwardUntil, forwardAt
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
		ids := maps.Clone(next.DispatchID)
		if ids == nil {
			ids = make(map[githubrate.Cause]uint64)
		}
		ids[cause] = id
		next.Dispatch, next.DispatchAt, next.DispatchStated, next.DispatchRecorded = owed, at, stated, recorded
		next.DispatchDate, next.DispatchWritten, next.DispatchID = dates, written, ids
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
			return owed, owed.DispatchID[cause] != current.DispatchID[cause]
		}
		return owe(current.struck(now, limited.Wait, s.holdBackoff()).paying(guid)), true
	})
	if dryRun && err == nil {
		next.Until, next.Strikes, next.StruckAt = preview.Until, preview.Strikes, preview.StruckAt
	}
	switch {
	case err != nil:
		next = hold{}.struck(now, limited.Wait, s.holdBackoff())
		if u, ok := s.unstoredApp[cause]; forward && (!ok || forwardUntil.After(u.until) || met.Add(limited.Wait).After(u.met.Add(u.wait))) {
			if s.unstoredApp == nil {
				s.unstoredApp = make(map[githubrate.Cause]owedAppHold)
			}
			s.unstoredApp[cause] = owedAppHold{
				until: forwardUntil, at: forwardAt, stated: limited.Stated, date: limited.Date, met: met, wait: limited.Wait, id: id,
			}
		}
		s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes",
			append(s.hookAttrs(), "until", next.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	case !dryRun:
		s.reportHold(next, now, githubrate.CauseOwnBackoff, next.Strikes)
	}
	if forward && next.DispatchID[cause] == id {
		// This process stored the limit, so it knows when it met it.
		if s.appMet == nil {
			s.appMet = make(map[githubrate.Cause]appMet)
		}
		s.appMet[cause] = appMet{id: id, at: met, wait: limited.Wait}
	}
	if forward {
		if err := s.forwardAppHolds(context.WithoutCancel(ctx), next); err != nil {
			s.Logger.Error("webhook redelivery App hold not recorded in Dispatch", append(s.hookAttrs(), "error", err)...)
		}
	}
	return next
}

const appHoldForwardBound = 3 * time.Second

// appMet is an App limit this process of the sweep met and stored in the hold: id, its DispatchID;
// at, the sweep's clock's own reading when the sweep met it, which a step of the wall clock does
// not move (sinceMet); and wait, the wait the sweep's client read then
// (githubapp.RateLimitError.Wait).
type appMet struct {
	id   uint64
	at   time.Time
	wait time.Duration
}

// owedAppHold is an App limit the sweep owes Dispatch, as a forward hands it on (forwardAppHold):
// until, at, stated, date and recorded as the hold keeps them (hold.Dispatch, DispatchAt,
// DispatchStated, DispatchDate, DispatchRecorded), id as DispatchID, and met and wait as appMet
// keeps them, met zero for a limit another process of the sweep met.
type owedAppHold struct {
	until, at, stated, date, recorded, met time.Time
	wait                                   time.Duration
	id                                     uint64
}

// newLimitID draws the ID of an App limit a strike owes Dispatch (hold.DispatchID): random, and
// never zero, which stands for a limit an earlier build wrote.
func newLimitID() uint64 {
	for {
		// #nosec G404 -- a name for a limit, not a secret.
		if id := rand.Uint64(); id != 0 {
			return id
		}
	}
}

// endsLaterHere reports whether an App limit of cause that this process met at met, on the
// sweep's clock's own reading, for wait, ends later on that reading than the one of cause h owes,
// which this process met too (appMet). A step of the sweep's wall clock between the two can put
// the later limit's Until before the earlier one's; the reading of the real clock is monotonic.
func (s *Sweeper) endsLaterHere(h hold, cause githubrate.Cause, met time.Time, wait time.Duration) bool {
	owed, ok := s.appMet[cause]
	return ok && owed.id != 0 && owed.id == h.DispatchID[cause] && met.Add(wait).After(owed.at.Add(owed.wait))
}

// sinceMet answers how long ago the sweep met an App limit, with no reading of the sweep's wall
// clock: from met, the sweep's clock's own reading when this process met it (appMet, unstoredApp),
// which a step of the wall clock does not move. It answers zero for a limit another process of the
// sweep met (a listener before its restart): no clock of this process read that limit earlier, so
// its forward holds Dispatch longer by the limit's age, never shorter (the late limit of a cold
// carry, CarriedAppHold.Wait).
func (s *Sweeper) sinceMet(met time.Time) time.Duration {
	if met.IsZero() {
		return 0
	}
	return max(s.clock().Now().Sub(met), 0)
}

// githubWait is GitHub's wait for an App limit as GitHub's own clock reads it: the end it stated
// less its Date, plus StatedEndMargin for the Date's whole second. GitHub's Date is its clock when
// it answered, rounded down to the second, so GitHub's limit ends at most this long after GitHub's
// answer, whatever any reader's clock reads.
func githubWait(stated, date time.Time) time.Duration {
	return stated.Sub(date) + StatedEndMargin
}

// appLimitWait is how long Dispatch holds the App for an owed App limit, from when the sweep met
// it, where Dispatch holds the limit for a wait (AppHoldEnd names the one exception): the wait the
// sweep's client read at the refusal, until less at, both on the sweep's clock, as main's Dispatch,
// which met the refusal, read it (githubrate.LimitWait); where GitHub sent its Date, no longer than
// GitHub's wait as GitHub's clock reads it (githubWait). For a wait GitHub gave in seconds, the
// stated end less the Date is those seconds (githubrate.StatedEnd), so the cap leaves the wait as
// main read it; for an end GitHub named (a reset, or a Retry-After date), the cap keeps a sweep's
// clock that is behind GitHub's from holding longer than GitHub asks, and a sweep's clock ahead of
// GitHub's by d ends the hold up to d early, as main's clock ahead did (the clock limit,
// CarriedAppHold.Wait). A limit with no at (an earlier build) holds for GitHub's wait where GitHub
// sent its Date, or else for a minute, GitHub's wait where it names none; known is false for that
// minute, which no age shortens.
func appLimitWait(until, at, stated, date time.Time) (wait time.Duration, known bool) {
	dated := !stated.IsZero() && !date.IsZero()
	switch {
	case !at.IsZero() && dated:
		return min(until.Sub(at), githubWait(stated, date)), true
	case !at.IsZero():
		return until.Sub(at), true
	case dated:
		return githubWait(stated, date), true
	default:
		return time.Minute, false
	}
}

// forwardAppHolds forwards each App limit stored owes Dispatch (forwardAppHold), then clears it
// from the hold once Dispatch acknowledges it, by its ID; a limit it leaves owed
// (OwedAppHoldKeeper) keeps the end Dispatch recorded for it, so that no later record moves that
// end. It then forwards each App limit the sweep could neither store nor forward (unstoredApp),
// and forgets it once Dispatch acknowledges it. Each forward is one request to Dispatch over NATS.
func (s *Sweeper) forwardAppHolds(ctx context.Context, stored hold) error {
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		id := stored.DispatchID[cause]
		if until := stored.Dispatch[cause]; !until.IsZero() {
			owed := owedAppHold{
				until: until, at: stored.DispatchAt[cause], stated: stored.DispatchStated[cause], date: stored.DispatchDate[cause],
				recorded: stored.DispatchRecorded[cause], id: id,
			}
			if stores, ok := s.appMet[cause]; ok && id != 0 && stores.id == id {
				owed.met = stores.at
			}
			answer, err := s.forwardAppHold(ctx, cause, owed)
			if err != nil {
				return err
			}
			switch {
			case !keepsOwedAppHolds(s.Dispatch):
				clearCtx, cancel := context.WithTimeout(ctx, strikeWriteBound)
				_, err = s.strikeHold(clearCtx, func(current hold) (hold, bool) { return current.acknowledged(cause, until, id) })
				cancel()
				if err != nil {
					return fmt.Errorf("clear the acknowledged App hold: %w", bucketErr(err))
				}
			case !answer.Recorded.IsZero():
				keepCtx, cancel := context.WithTimeout(ctx, strikeWriteBound)
				_, err = s.strikeHold(keepCtx, func(current hold) (hold, bool) { return current.recordedEnd(cause, until, id, answer.Recorded) })
				cancel()
				if err != nil {
					return fmt.Errorf("keep the end Dispatch recorded for the App hold: %w", bucketErr(err))
				}
			}
		}
		unstored, ok := s.unstoredApp[cause]
		if !ok {
			continue
		}
		// A write the sweep saw fail may have landed; the limit it owes is then forwarded above.
		if unstored.id != id {
			if _, err := s.forwardAppHold(ctx, cause, unstored); err != nil {
				return err
			}
		}
		delete(s.unstoredApp, cause)
	}
	return nil
}

// forwardAppHold forwards owed, an App limit of cause, to Dispatch, within appHoldForwardBound, as
// a wait left now, which Dispatch holds the App for from when it records it, on the database's
// clock, as main's Dispatch recorded the wait at the refusal: the limit's wait (appLimitWait) less
// the time since the sweep met it (sinceMet). Where GitHub sent no Date but named an end, it
// forwards that end (Stated), which Dispatch holds the App until (AppHoldEnd); and where a Dispatch
// process recorded an end for the limit before, that end (Recorded), which Dispatch holds the App
// until. It forwards the limit's start and end on the sweep's clock, which Dispatch reports for a
// limit that has run out. It answers Dispatch's answer.
func (s *Sweeper) forwardAppHold(ctx context.Context, cause githubrate.Cause, owed owedAppHold) (bus.DispatchRedeliveryAnswer, error) {
	var left time.Duration
	stated := owed.stated
	if stated.IsZero() || !owed.date.IsZero() {
		var known bool
		left, known = appLimitWait(owed.until, owed.at, stated, owed.date)
		stated = time.Time{}
		if known && owed.recorded.IsZero() {
			left -= s.sinceMet(owed.met)
		}
	}
	forwardCtx, cancel := context.WithTimeout(ctx, appHoldForwardBound)
	defer cancel()
	answer, err := s.Dispatch.RequestDispatchRedelivery(forwardCtx, bus.DispatchRedeliveryRequest{
		Operation: bus.RedeliveryHold, Hook: s.Hook, Until: owed.until, Start: owed.at, Wait: left,
		Primary: cause == githubrate.CausePrimaryLimit, Stated: stated, Recorded: owed.recorded,
	})
	if err != nil {
		return answer, fmt.Errorf("forward the App's rate limit to Dispatch: %w", err)
	}
	return answer, nil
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

// names reports whether the App limit of cause that h owes is the one id names; where h keeps no
// ID for it and id is zero (a limit an earlier build wrote and forwarded), whether it is the one
// that ends at until on the sweep's clock.
func (h hold) names(cause githubrate.Cause, until time.Time, id uint64) bool {
	kept := h.Dispatch[cause]
	if kept.IsZero() {
		return false
	}
	if owed := h.DispatchID[cause]; owed != 0 || id != 0 {
		return owed == id
	}
	return kept.Equal(until)
}

// acknowledged clears the App limit of cause that h owes Dispatch once Dispatch has stored it: the
// one id names (names), not a later limit of that cause that replaced it meanwhile.
func (h hold) acknowledged(cause githubrate.Cause, until time.Time, id uint64) (hold, bool) {
	if !h.names(cause, until, id) {
		return h, false
	}
	delete(h.Dispatch, cause)
	delete(h.DispatchAt, cause)
	delete(h.DispatchStated, cause)
	delete(h.DispatchDate, cause)
	delete(h.DispatchRecorded, cause)
	delete(h.DispatchWritten, cause)
	delete(h.DispatchID, cause)
	return h, true
}

// recordedEnd keeps end, the end a Dispatch process recorded on the database's clock for the limit
// of cause that id names (names) and that Dispatch holds for a wait, so that every later record of
// the limit holds the App until that end (DispatchRecorded); false where h no longer owes that
// limit, where Dispatch holds it until the end GitHub named with no Date (AppHoldEnd), or where it
// keeps a recorded end for it already.
func (h hold) recordedEnd(cause githubrate.Cause, until time.Time, id uint64, end time.Time) (hold, bool) {
	named := !h.DispatchStated[cause].IsZero() && h.DispatchDate[cause].IsZero()
	if !h.names(cause, until, id) || named || !h.DispatchRecorded[cause].IsZero() {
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
// Every other App limit Dispatch holds for a wait (appLimitWait, CarriedAppHold.Wait), which no
// offset of the database's, a NATS server's or a Dispatch process's clock moves (B2): on a correct
// sweep's clock it ends never before GitHub's end, and never more than
// githubapp.LimitRecordTimeout (5 s) before main's end, which came main's record latency after
// GitHub's answer. GitHub accepts calls in that window: an accepted App-JWT call up to 5 s earlier
// than main, and 0 refused App-JWT requests an hour. The clock limit, on Dispatch's App JWT: for an
// end GitHub named (a reset, or a Retry-After date) with its Date, a sweep's clock ahead of GitHub's
// by d ends the hold up to d early, as main's Dispatch's clock ahead did; the first App call GitHub
// refuses then holds its Dispatch process at once, from its memory (cmd/dispatch,
// listenerAppHolds.refused).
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
	// Wait is how long the limit holds from Measured: the limit's wait (appLimitWait), less the
	// limit's age. Zero where End holds the limit alone (no Date). Dispatch records what is left of
	// it when its record's statement begins, as main recorded a wait: now() plus it, on the
	// database's clock; a process holds it in its memory from Measured, on its monotonic clock.
	//
	// The age is a lower bound on the time since the write that put the limit in the bucket: the
	// shorter of that time as the stream's leaders stamped it, from the write (hold.DispatchWritten)
	// to a probe write of the carry (Sweeper.bucketNow), and the time from the first read of the
	// limit in the carrier's process (Sightings) to the probe's answer, on the carrier's monotonic
	// clock. That read came after the write, so the age is never longer than the limit's own age,
	// whatever NATS server stamped the write, and the hold ends never before the limit's wait from
	// the write, which came after the sweep met the limit. So a carried App limit ends never before
	// GitHub's end on a correct sweep's clock (B2, AppHoldEnd), and at most these after it (F1):
	// StatedEndMargin (1 s) where GitHub named its end with its Date; the sweep's write latency,
	// from At to the write, at most strikeWriteBound (3 s) for a write the sweep sees land; the
	// probe's write and read, at most bucketClockProbeBound (2 s); and the record's residual, from
	// Measured to its statement's now(), at most githubapp.LimitRecordTimeout (5 s), which bounds
	// the record (cmd/dispatch, recordAppHold). That first record's end is kept (the store's answer,
	// DispatchRecorded), so a later record holds no longer. A limit with no At (an earlier build)
	// holds for a minute, GitHub's wait where it names none (githubrate.LimitWait).
	//
	// The late limit of a cold carry (F1b), on Dispatch's App JWT: a carry in a process that had
	// not read the limit before (a Dispatch process that starts, or the server's carry where the
	// process's watch did not read the limit; or a restarted listener's forward of a limit the
	// process before it met, Sweeper.sinceMet) takes an age near 0, so it holds the limit longer
	// than main by the limit's age, at most its whole wait, and the App calls main sent in that time
	// are held and not sent. A limit stays owed only while no Dispatch process has carried it, and
	// the listener's sweep sends GitHub a request only while the gate a Dispatch of this release
	// keeps is open (Sweeper.Gate); that Dispatch's watch reads a limit as it lands.
	Wait time.Duration
	// Measured is when Wait was measured, on the monotonic clock of the process that reads it: when
	// the carry's probe answered, or when it read the hold. Zero where Wait is not known (End
	// alone).
	Measured time.Time
	// At is when the sweep met it, on the sweep's clock as Until is; zero where the limit holds no
	// start (an earlier build). Dispatch reports a limit that has run out as the one from At to
	// Until, as main's Dispatch reported the limit it met at the refusal.
	At time.Time
	// Until is its end on the sweep's clock, which names a limit with no ID.
	Until time.Time
	// ID names the limit (hold.DispatchID): a limit the bucket still owes is handed again with the
	// same ID, and a later limit of its cause with another. Zero for a limit an earlier build wrote.
	ID uint64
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

// Sightings keeps, for each App limit a hold owes Dispatch, when a carry in this process first read
// it (CarryAppHolds), on the process's monotonic clock: the moment the read of the hold that found
// it returned, which came after the write that put the limit there. So the time since it is a
// lower bound on the limit's age on one clock, whichever NATS server stamped the write. A process
// shares one Sightings between its carries; the zero value is ready, and a nil one keeps nothing.
// It forgets a sighting sightingsKept after it, past the longest wait GitHub asks for (an hour).
type Sightings struct {
	mu   sync.Mutex
	seen map[sightedLimit]time.Time
}

// sightedLimit names a limit in Sightings: by its ID, or, for a limit an earlier build wrote with
// none, by its cause and its Until.
type sightedLimit struct {
	id      uint64
	primary bool
	until   int64
}

const sightingsKept = 2 * time.Hour

// sighted answers when a carry in this process first read carried, or read where none did before,
// which it keeps as that first reading.
func (s *Sightings) sighted(carried CarriedAppHold, read time.Time) time.Time {
	if s == nil {
		return read
	}
	name := sightedLimit{id: carried.ID}
	if name.id == 0 {
		name.primary, name.until = carried.Primary, carried.Until.UnixNano()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for kept, at := range s.seen {
		if read.Sub(at) > sightingsKept {
			delete(s.seen, kept)
		}
	}
	if at, ok := s.seen[name]; ok {
		return at
	}
	if s.seen == nil {
		s.seen = make(map[sightedLimit]time.Time)
	}
	s.seen[name] = read
	return read
}

// CarryAppHolds hands store each App limit that hook's hold in kv still owes Dispatch: a limit a
// sweep met whose forward Dispatch did not acknowledge (forwardAppHolds). It hands store a limit
// that has run out too, so that Dispatch reports it in the App's github_rate message as main's
// Dispatch, which ran the sweep, reported it at the refusal. Where acknowledge is true it then
// clears each limit store kept, by its ID, not a later limit of that cause that replaced it, so a
// limit stays owed until Dispatch holds the App for it, whether or not a sweep runs again. store
// commits each limit before CarryAppHolds clears it, so a process that reads the bucket and then
// Dispatch's rate limits finds a limit another process carries meanwhile in one or the other. A
// process that cannot report the limit in the App's github_rate message passes acknowledge false
// and leaves it owed for the server (OwedAppHoldKeeper). store answers the end it recorded for a
// limit with no End, on the database's clock, zero where it recorded none; a limit left owed keeps
// that end (DispatchRecorded), which every later carry hands on as its End, so that the end is
// computed once. For a limit it holds for a wait, it probes the NATS server's clock once per
// carry (bucketNow) and hands store the wait less the limit's age (CarriedAppHold.Wait), no longer
// than the time since the first read of the limit in the process (sightings). It hands store
// every limit whatever store answers for another; an error that wraps ErrOwedAppHoldsUnread says
// it handed store none.
func CarryAppHolds(ctx context.Context, kv bus.KeyValue, hook string, sightings *Sightings, store func(CarriedAppHold) (time.Time, error),
	acknowledge bool) error {
	s := &Sweeper{Hook: hook, state: bucket{KeyValue: kv}}
	var current hold
	var stored time.Time
	_, err := overReconnectsWithin(ctx, s.state, connectionLost, func() (struct{}, error) {
		var err error
		current, _, stored, err = readLeaderStamped[hold](ctx, s.state.KeyValue, s.key(holdKey), "hold")
		return struct{}{}, err
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOwedAppHoldsUnread, bucketErr(err))
	}
	// The read returned after the write of each limit it found.
	read := time.Now()
	// A limit with no write moment of its own is one this revision put there (hold.stamped).
	current = current.stamped(stored)
	var owed []CarriedAppHold
	var probed, answered time.Time
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		until := current.Dispatch[cause]
		if until.IsZero() {
			continue
		}
		carried := CarriedAppHold{
			Primary: cause == githubrate.CausePrimaryLimit, Until: until, At: current.DispatchAt[cause], ID: current.DispatchID[cause],
		}
		stated, date := current.DispatchStated[cause], current.DispatchDate[cause]
		if !stated.IsZero() && date.IsZero() {
			// The limit this leaves is B2b (AppHoldEnd).
			carried.End = AppHoldEnd(stated)
			owed = append(owed, carried)
			continue
		}
		// The limits this leaves are B2 (AppHoldEnd), F1 and F1b (CarriedAppHold.Wait).
		first := sightings.sighted(carried, read)
		var known bool
		carried.Wait, known = appLimitWait(until, carried.At, stated, date)
		carried.End, carried.Measured = current.DispatchRecorded[cause], time.Now()
		if written := current.DispatchWritten[cause]; !written.IsZero() && known {
			if probed.IsZero() {
				if probed, err = s.bucketNow(ctx); err != nil {
					return fmt.Errorf("%w: %w", ErrOwedAppHoldsUnread, err)
				}
				answered = time.Now()
			}
			age := max(min(probed.Sub(written), answered.Sub(first)), 0)
			carried.Wait, carried.Measured = max(carried.Wait-age, 0), answered
		}
		owed = append(owed, carried)
	}
	var errs []error
	for _, carried := range owed {
		cause, until, id := githubrate.CauseSecondaryLimit, carried.Until, carried.ID
		if carried.Primary {
			cause = githubrate.CausePrimaryLimit
		}
		end, err := store(carried)
		switch {
		case err != nil:
			errs = append(errs, err)
		case !acknowledge && (!carried.End.IsZero() || end.IsZero()):
		case !acknowledge:
			if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.recordedEnd(cause, until, id, end) }); err != nil {
				errs = append(errs, fmt.Errorf("keep the end Dispatch recorded for the App limit: %w", bucketErr(err)))
			}
		default:
			if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.acknowledged(cause, until, id) }); err != nil {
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
