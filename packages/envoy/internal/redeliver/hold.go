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
// of them, and StruckAt is the last of those. Owed names each redelivery request sent whose
// outcome no write has recorded yet, by its delivery's GUID, with when it was claimed: a sweep
// writes it before the request (owe) and removes it in the write that records the request's limit
// (strike) or, for any other answer, right after it (paid). One a failed write left owed is
// settled as a strike at its claim, the shortest hold a strike sets (settled): by a sweep once its
// claim is void (claimDeadline), and by a hand-back, after which no request is in flight
// (SettleOwed). So a limit whose strike the bucket refused still holds an earlier Dispatch's sweep.
type hold struct {
	Until    time.Time            `json:"until"`
	Strikes  int                  `json:"strikes"`
	StruckAt time.Time            `json:"struck_at"`
	Owed     map[string]time.Time `json:"owed,omitempty"`
}

// struck is the hold after one more rate-limited answer that named wait, at now: the later of the
// hold already kept and now plus GitHub's wait or one minute doubled for each strike of the run
// before this one, up to 64 minutes, as GitHub asks of a request that keeps failing on a secondary
// limit. A run whose hold ended more than strikeReset before now starts again at one minute. It
// keeps what the hold owes.
func (h hold) struck(now time.Time, wait time.Duration) hold {
	strikes := h.Strikes
	if h.StruckAt.IsZero() || now.Sub(h.Until) > strikeReset {
		strikes = 0
	}
	next := hold{Until: now.Add(max(wait, time.Minute<<min(strikes, 6))), Strikes: strikes + 1, StruckAt: now, Owed: h.Owed}
	if h.Until.After(next.Until) {
		next.Until = h.Until
	}
	return next
}

// owing is h owing the request for guid claimed at.
func (h hold) owing(guid string, at time.Time) hold {
	owed := maps.Clone(h.Owed)
	if owed == nil {
		owed = map[string]time.Time{}
	}
	owed[guid] = at
	h.Owed = owed
	return h
}

// paying is h no longer owing the request for guid.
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

// settled is h holding at least a minute past the claim of every request it owes that was claimed
// at or before through, the shortest hold a strike sets, and no longer owing it, and whether any
// was. It counts no strike: the answer may have been no limit at all (a sweeper that died before it
// sent the request, or a payment the bucket refused), so it holds the deadline a limit would have
// set and leaves the run of strikes as it was.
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

// heldLimit is a request the hold kept the sweep from sending, or, with gateClosed, one the gate
// (gateKey) kept back, which names no time it opens again.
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

// limitHeld reads the hold and then, for a sweeper that waits for it (Sweeper.Gate), the gate right
// before every request to GitHub, since another sweep may have struck the hold, or Dispatch closed
// the gate, after this sweep started. The gate is read last, so nothing but the request's own start
// comes between its check and the request: the moment a hand-back waits from (GateState.
// LastStrikeBy) holds however long the hold's read took. It reads both from the leader of the
// bucket's stream (readLeaderState): a direct get may be answered by a copy a write behind, which
// would answer a hold another sweep struck as none, or a gate Dispatch closed as open. It is a
// *heldLimit while the hold is in force, or while the gate does not stay open for more than
// gateSendBound, by the sweeper's clock. A request already sent when another sweep strikes or the
// gate closes is not recalled.
func (s *Sweeper) limitHeld(ctx context.Context) error {
	current, _, err := readLeaderState[hold](ctx, s.state, s.key(holdKey), "hold")
	if err != nil {
		return err
	}
	if s.now().Before(current.Until) {
		return &heldLimit{until: current.Until}
	}
	if s.Gate {
		gate, _, err := readLeaderState[GateState](ctx, s.state, s.key(gateKey), "gate")
		if err != nil {
			return err
		}
		if !s.now().Add(gateSendBound()).Before(gate.Until) {
			s.Logger.Info("webhook redelivery gate closed: no Dispatch of the release that moved the sweep here holds the lease of the sweep Dispatch ran before, so this sweep sends GitHub nothing",
				append(s.hookAttrs(), "gate_until", gate.Until.Format(time.RFC3339Nano), "gate_holder", gate.Holder)...)
			return &heldLimit{gateClosed: true}
		}
	}
	return nil
}

// readLeaderState is readState's value of key and the revision a write over it names, read from
// the leader of the bucket's stream (bus.KeyValue.NewestFromLeader), which holds every write the
// bucket took: an absent key is the zero value at revision zero, and a key whose newest message is
// a delete or purge marker the zero value at the marker's revision. what names the value in an
// error.
func readLeaderState[T any](ctx context.Context, kv bus.KeyValue, key, what string) (T, uint64, error) {
	var value T
	entry, err := kv.NewestFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return value, 0, nil
	}
	if err != nil {
		return value, 0, fmt.Errorf("read the redelivery %s from its stream's leader: %w", what, bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return value, entry.Revision(), nil
	}
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		return value, 0, fmt.Errorf("decode the redelivery %s: %w", what, err)
	}
	return value, entry.Revision(), nil
}

// strikeWriteBound is how long after GitHub's limited answer a sweep may take to write the strike
// into the hold: every read and write of the strike (strikeHold) runs under a context that ends
// then, so the strike lands within it or is given up, logged as not recorded, and never lands
// after it. A hand-back waits past it (GateState.LastStrikeBy), so it reads the hold after every
// strike a request under the gate called for.
const strikeWriteBound = 3 * time.Second

// gateKey keeps the hook's gate (GateState), beside its hold. A Dispatch of the release that moved
// the sweep from Dispatch to the listener writes it (cmd/dispatch, redelivery_gate.go) while it
// holds the lease every sweep of a Dispatch before that release took, so that while a sweep that
// waits for the gate (Sweeper.Gate) sends GitHub requests, no Dispatch before that release sweeps,
// and every limit such a Dispatch met has been carried into the hold. No sweep writes it.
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

// gateSendBound is how far ahead of the gate's Until a sweep that waits for the gate stops
// sending: githubapp.RequestTimeout bounds one request and the read of its answer, and five
// seconds more cover the hold that answer may strike and the offset between Dispatch's clock and
// the sweeper's. So every request sent under a gate has ended, and struck the hold it was going to,
// before the gate's Until.
func gateSendBound() time.Duration {
	return githubapp.RequestTimeout + 5*time.Second
}

// ReadGate answers hook's gate in kv and the revision it was read at, the zero GateState at
// revision zero where kv holds none.
func ReadGate(kv bus.KeyValue, hook string) (GateState, uint64, error) {
	gate, revision, err := readState[GateState](kv, (&Sweeper{Hook: hook}).key(gateKey), "gate")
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
	written, err := writeState(kv, (&Sweeper{Hook: hook}).key(gateKey), gate, revision)
	if err != nil {
		return 0, fmt.Errorf("write the redelivery gate: %w", bucketErr(err))
	}
	return written, nil
}

// rateLimited ends a sweep at a rate-limited answer of a listing and strikes the hold (strike).
func (s *Sweeper) rateLimited(ctx context.Context, report *Report, limited *githubapp.RateLimitError) {
	s.reportStruck(report, limited, s.strike(ctx, limited, ""))
}

// reportStruck ends a sweep at limited, struck into next.
func (s *Sweeper) reportStruck(report *Report, limited *githubapp.RateLimitError, next hold) {
	report.Complete, report.RateLimitedUntil = false, next.Until
	s.Logger.Warn("webhook redelivery rate-limited by GitHub", append(s.hookAttrs(), "status", limited.Status, "until", next.Until.Format(time.RFC3339), "strikes", next.Strikes, "error", limited.Error())...)
}

// strike strikes the hold at a rate-limited answer (hold.struck), keeping a later hold another
// sweep wrote meanwhile, and in the same write pays the request for guid (hold.paying), "" for a
// listing, which owes nothing; within strikeWriteBound of the answer or not at all (strikeHold): a
// strike the bound cut short is logged at ERROR as not recorded, as one the bucket refused is, and
// what the hold owes for the request stays, for a hand-back or a later sweep to settle. The bound
// runs on a context the sweep's end does not cancel, so a shutdown does not cut a strike short. It
// answers the hold struck, or the strike alone where none was written.
func (s *Sweeper) strike(ctx context.Context, limited *githubapp.RateLimitError, guid string) hold {
	now := s.now()
	strikeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	next, err := s.strikeHold(strikeCtx, func(current hold) (hold, bool) { return current.struck(now, limited.Wait).paying(guid), true })
	if err != nil {
		next = hold{}.struck(now, limited.Wait)
		s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes",
			append(s.hookAttrs(), "until", next.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
	return next
}

// struckLimit is a redelivery request's rate-limited answer whose strike decide has already made
// (strike), before it undid the request's claim, so the sweep that stops at it strikes nothing
// again (stoppedAtLimit).
type struckLimit struct {
	limited *githubapp.RateLimitError
	hold    hold
}

func (e *struckLimit) Error() string { return e.limited.Error() }
func (e *struckLimit) Unwrap() error { return e.limited }

// owe writes the request for guid, claimed at, into what the hold owes before it is sent, within
// strikeWriteBound (strikeHold); a request it could not write is not sent.
func (s *Sweeper) owe(ctx context.Context, guid string, at time.Time) error {
	oweCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	_, err := s.strikeHold(oweCtx, func(current hold) (hold, bool) { return current.owing(guid, at), true })
	return err
}

// paid removes the request for guid from what the hold owes once its answer was not a limit,
// within strikeWriteBound. A removal that fails is logged and leaves the request owed, settled
// later as a strike (hold.settled): a minute's hold more than the answer asked for, never a limit
// lost.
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

// settleVoid settles, as strikes, the requests the hold owes whose claims are void by now
// (claimDeadline): no answer will pay them, since their sweeps ended or died. A settle that fails is
// logged; the next sweep tries again.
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
	kept, err := (&Sweeper{Hook: hook, state: kv}).strikeHold(ctx, func(current hold) (hold, bool) {
		return current.settled(time.Now().Add(time.Hour))
	})
	if err != nil {
		return Hold{}, fmt.Errorf("settle the requests the redelivery hold owes: %w", bucketErr(err))
	}
	return Hold(kept), nil
}

// strikeHold is updateHold under ctx: each read of the hold from the leader of the bucket's stream
// (readLeaderState) and each compare-and-set write of it under ctx, read again at a conflict, so
// the strike lands before ctx ends or not at all. A revision that leaves the hold empty, paying the
// last request it owed with no strike in it, deletes the key at the revision read, so a sweep that
// meets no limit leaves no hold behind.
func (s *Sweeper) strikeHold(ctx context.Context, revise func(hold) (hold, bool)) (hold, error) {
	key := s.key(holdKey)
	var err error
	for range stateWriteTries {
		var current hold
		var revision uint64
		if current, revision, err = readLeaderState[hold](ctx, s.state, key, "hold"); err != nil {
			return hold{}, err
		}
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
			err = s.state.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
		case revision == 0:
			_, err = s.state.CreateWithin(ctx, key, data)
		default:
			_, err = s.state.UpdateWithin(ctx, key, data, revision)
		}
		if !bus.IsCASConflict(err) {
			return next, err
		}
	}
	return hold{}, err
}

// empty reports whether h holds nothing: no deadline, no strike and nothing owed.
func (h hold) empty() bool {
	return h.Until.IsZero() && h.Strikes == 0 && h.StruckAt.IsZero() && len(h.Owed) == 0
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

// clearHold forgets the hold a sweep read at its start (start) once the sweep has finished clear of
// it, so the next limit starts again at one minute. It reads the hold from the stream's leader and
// deletes it at the revision read only while it is still start's deadline and strike and owes
// nothing, so a strike or a carry another process wrote meanwhile stands, and so does a request
// another sweep owes; what this sweep owed and paid meanwhile moved the revision but not those.
func (s *Sweeper) clearHold(ctx context.Context, start hold) {
	current, revision, err := readLeaderState[hold](ctx, s.state, s.key(holdKey), "hold")
	if err == nil && (revision == 0 || current.empty() || !current.Until.Equal(start.Until) || !current.StruckAt.Equal(start.StruckAt) ||
		current.Strikes != start.Strikes || len(current.Owed) > 0) {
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

// CarryHold carries from's Until, Strikes and StruckAt into hook's hold in kv (hold.carried) and
// answers the hold kv keeps after it, and whether the carry wrote it. The hold is read from the
// leader of the bucket's stream and written by compare-and-set within ctx, read again at a conflict
// (strikeHold), so a strike a sweep writes meanwhile stands, and a copy a write behind, which a
// direct read may reach, never answers a hold the leader has replaced: a carry that answers no
// error answers the newest hold. It judges no deadline: its caller carries a limit in force, or one
// whose run of strikes still counts.
func CarryHold(ctx context.Context, kv bus.KeyValue, hook string, from Hold) (Hold, bool, error) {
	wrote := false
	from.Owed = nil
	kept, err := (&Sweeper{Hook: hook, state: kv}).strikeHold(ctx, func(current hold) (hold, bool) {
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
