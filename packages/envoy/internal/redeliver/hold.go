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
	// (githubapp.RateLimitError.Stated), which Dispatch holds the App until, plus a second
	// (AppHoldEnd), on the database's clock; absent for a limit GitHub stated no end for.
	DispatchStated map[githubrate.Cause]time.Time `json:"dispatch_stated,omitempty"`
	// DispatchRecorded is, for a limit in Dispatch whose end GitHub did not state, the end a
	// Dispatch process recorded for it on the database's clock while it left the limit owed, which
	// every later record of the limit holds the App until, so that its end is computed once, at its
	// first record, as main's Dispatch computed it at the refusal (CarryAppHolds, forwardAppHolds).
	DispatchRecorded map[githubrate.Cause]time.Time `json:"dispatch_recorded,omitempty"`
}

func (h hold) struck(now time.Time, wait, backoff time.Duration) hold {
	strikes := h.Strikes
	if h.StruckAt.IsZero() || now.Sub(h.Until) > strikeReset {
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
	now := s.now()
	strikeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), strikeWriteBound)
	defer cancel()
	// The sweep owes Dispatch the limit under its end on the sweep's clock, which names it, with the
	// end GitHub stated on its own clock (githubapp.RateLimitError.Stated), which Dispatch holds the
	// App until, so no clock of the sweep's enters Dispatch's hold; with no stated end, the wait the
	// sweep's client read, from when the sweep met it.
	forwardUntil := limited.Until
	owe := func(next hold) hold {
		if !forward || !forwardUntil.After(next.Dispatch[cause]) {
			return next
		}
		owed, at, stated, recorded := maps.Clone(next.Dispatch), maps.Clone(next.DispatchAt), maps.Clone(next.DispatchStated), maps.Clone(next.DispatchRecorded)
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
		// The end recorded for the limit this one replaces is not this one's.
		delete(recorded, cause)
		if len(recorded) == 0 {
			recorded = nil
		}
		next.Dispatch, next.DispatchAt, next.DispatchStated, next.DispatchRecorded = owed, at, stated, recorded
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
			}
			s.unstoredAppHolds[cause], s.unstoredAppStarts[cause], s.unstoredAppStated[cause] = forwardUntil, now, limited.Stated
		}
		s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes",
			append(s.hookAttrs(), "until", next.Until.Format(time.RFC3339), "error", bucketErr(err))...)
	case !dryRun:
		s.reportHold(next, now, githubrate.CauseOwnBackoff, next.Strikes)
	}
	if forward {
		if err := s.forwardAppHolds(context.WithoutCancel(ctx), next); err != nil {
			s.Logger.Error("webhook redelivery App hold not recorded in Dispatch", append(s.hookAttrs(), "error", err)...)
		}
	}
	return next
}

const appHoldForwardBound = 3 * time.Second

// forwardAppHolds forwards each App limit stored owes Dispatch, or the sweep could not store: the
// end GitHub stated for it on GitHub's own clock, which Dispatch holds the App until (AppHoldEnd),
// or, where GitHub stated none, the end a Dispatch process recorded for it before, or else its wait
// from now on the sweep's clock; and its start and end on the sweep's clock, which name it and
// which Dispatch reports for a limit that has run out. A limit it leaves owed (OwedAppHoldKeeper)
// keeps the end Dispatch recorded for it, so that no later record moves that end.
func (s *Sweeper) forwardAppHolds(ctx context.Context, stored hold) error {
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		until, start, stated, recorded := stored.Dispatch[cause], stored.DispatchAt[cause], stored.DispatchStated[cause], stored.DispatchRecorded[cause]
		if unstored := s.unstoredAppHolds[cause]; unstored.After(until) {
			until, start, stated, recorded = unstored, s.unstoredAppStarts[cause], s.unstoredAppStated[cause], time.Time{}
		}
		if until.IsZero() {
			continue
		}
		forwardCtx, cancel := context.WithTimeout(ctx, appHoldForwardBound)
		answer, err := s.Dispatch.RequestDispatchRedelivery(forwardCtx, bus.DispatchRedeliveryRequest{
			Operation: bus.RedeliveryHold, Hook: s.Hook, Until: until, Start: start, Wait: until.Sub(s.now()),
			Primary: cause == githubrate.CausePrimaryLimit, Stated: stated, Recorded: recorded,
		})
		cancel()
		if err != nil {
			return fmt.Errorf("forward the App's rate limit to Dispatch: %w", err)
		}
		delete(s.unstoredAppHolds, cause)
		delete(s.unstoredAppStated, cause)
		delete(s.unstoredAppStarts, cause)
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
	delete(h.DispatchRecorded, cause)
	return h, true
}

// recordedEnd keeps end, the end a Dispatch process recorded on the database's clock for the limit
// of cause that ends at until on the sweep's clock and whose end GitHub did not state, so that every
// later record of the limit holds the App until that end (DispatchRecorded); false where h no
// longer owes that limit, or where it keeps a stated or recorded end for it already.
func (h hold) recordedEnd(cause githubrate.Cause, until, end time.Time) (hold, bool) {
	if !h.Dispatch[cause].Equal(until) || !h.DispatchStated[cause].IsZero() || !h.DispatchRecorded[cause].IsZero() {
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

// StatedEndMargin is what Dispatch adds to the end GitHub stated for an App limit (AppHoldEnd):
// GitHub's Date names whole seconds, so its answer came up to a second after the Date it names.
const StatedEndMargin = time.Second

// AppHoldEnd is when Dispatch holds the App until for an App limit whose end GitHub stated as
// stated, on GitHub's own clock (githubapp.RateLimitError.Stated): that end plus StatedEndMargin.
// Dispatch writes it to its rate limits as a moment and holds it on the database's clock
// (ratelimit.Store.RecordUntil), so no clock of the sweep's enters it, however late the forward or
// the carry. Main's Dispatch ran the sweep and held the App for GitHub's wait from the refusal on
// the database's clock. The limit this leaves: a carried App hold ends within 1 s plus the database
// clock's difference from GitHub's of GitHub's stated end; if early, each App-JWT call sent in that
// window may be refused (no code bounds calls in flight); if late, calls wait up to that long; on
// Dispatch's App JWT.
func AppHoldEnd(stated time.Time) time.Time {
	return stated.Add(StatedEndMargin)
}

// CarriedAppHold is an App limit a sweep owes Dispatch, as CarryAppHolds hands it to its store.
type CarriedAppHold struct {
	// Primary is whether it is GitHub's primary REST limit.
	Primary bool
	// End is when Dispatch holds the App until, on the database's clock: the end GitHub stated,
	// plus StatedEndMargin (AppHoldEnd), or, where GitHub stated none, the end a Dispatch process
	// recorded for the limit before (hold.DispatchRecorded). It may have passed. Zero where neither
	// is known.
	End time.Time
	// Wait is, where End is zero, GitHub's wait as the sweep measured it (Until less At, which no
	// clock offset changes), which Dispatch holds the App for from when it first records it: never
	// before GitHub's end, and later than it by as long as the limit waited in the bucket. That first
	// record's end is kept (the store's answer), so a later record holds no longer. GitHub sends a
	// Date with every refusal (RFC 9110 section 6.6.1), so only a refusal with neither a Date nor an
	// end it names comes here. A limit with no At (an earlier build) holds for a minute, GitHub's
	// wait where it names none (githubrate.LimitWait).
	Wait time.Duration
	// At is when the sweep met it, on the sweep's clock as Until is; zero where the limit holds no
	// start (an earlier build). Dispatch reports a limit that has run out as the one from At to
	// Until, as main's Dispatch reported the limit it met at the refusal.
	At time.Time
	// Until is its end on the sweep's clock, which names it: a limit the bucket still owes is
	// handed again with the same Until, and a later limit of its cause with a later one.
	Until time.Time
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
// computed once.
func CarryAppHolds(ctx context.Context, kv bus.KeyValue, hook string, store func(CarriedAppHold) (time.Time, error), acknowledge bool) error {
	s := &Sweeper{Hook: hook, state: bucket{KeyValue: kv}}
	current, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current, false })
	if err != nil {
		return fmt.Errorf("read the App limits the redelivery hold owes Dispatch: %w", bucketErr(err))
	}
	for _, cause := range []githubrate.Cause{githubrate.CausePrimaryLimit, githubrate.CauseSecondaryLimit} {
		until := current.Dispatch[cause]
		if until.IsZero() {
			continue
		}
		carried := CarriedAppHold{Primary: cause == githubrate.CausePrimaryLimit, Until: until, At: current.DispatchAt[cause]}
		switch stated, recorded := current.DispatchStated[cause], current.DispatchRecorded[cause]; {
		case !stated.IsZero():
			carried.End = AppHoldEnd(stated)
		case !recorded.IsZero():
			carried.End = recorded
		case carried.At.IsZero():
			carried.Wait = time.Minute
		default:
			carried.Wait = until.Sub(carried.At)
		}
		end, err := store(carried)
		if err != nil {
			return err
		}
		if !acknowledge {
			if !carried.End.IsZero() || end.IsZero() {
				continue
			}
			if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.recordedEnd(cause, until, end) }); err != nil {
				return fmt.Errorf("keep the end Dispatch recorded for the App limit: %w", bucketErr(err))
			}
			continue
		}
		if _, err := s.strikeHold(ctx, func(current hold) (hold, bool) { return current.acknowledged(cause, until) }); err != nil {
			return fmt.Errorf("clear the App limit Dispatch stored: %w", bucketErr(err))
		}
	}
	return nil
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

func (s *Sweeper) strikeHold(ctx context.Context, revise func(hold) (hold, bool)) (hold, error) {
	key := s.key(holdKey)
	var err error
	for range stateWriteTries {
		var current hold
		var revision uint64
		_, err = overReconnectsWithin(ctx, s.state, connectionLost, func() (struct{}, error) {
			current, revision, err = readLeaderState[hold](ctx, s.state.KeyValue, key, "hold")
			return struct{}{}, err
		})
		if err != nil {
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

func (s *Sweeper) updateHold(revise func(hold) (hold, bool)) (hold, error) {
	return updateState(s, holdKey, "hold", revise)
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
