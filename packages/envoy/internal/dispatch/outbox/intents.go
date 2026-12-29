package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/poolguard"
)

const intentSubjectPrefix = "intent:"

const intentClaimRenewEvery = model.DeliveryClaimLapse / 6

type intentRetryError struct {
	text string
}

func (e intentRetryError) Error() string { return e.text }

var errIntentFenced = errors.New("delivery intent relay: publisher hold lost")

func intentSubject(intentID string) string {
	return intentSubjectPrefix + intentID
}

func sessionHoldsRole(deps Deps, key string) func(context.Context, string) bool {
	sessionID, ok := subjectnames.AgentSession(key)
	if !ok {
		return nil
	}
	return func(ctx context.Context, role string) bool {
		res, err := resolveRole(ctx, deps, role)
		if err != nil {
			return true
		}
		return res.Holder == sessionID
	}
}

func intentRole(intent model.DeliveryIntent) string {
	role, ok := strings.CutPrefix(intent.Target, "role:")
	if !ok {
		return ""
	}
	return role
}

func intentKey(intent model.DeliveryIntent, roleHolder string) string {
	if role := intentRole(intent); role != "" {
		if roleHolder != "" {
			return contracts.LegacyAgentSubject(roleHolder)
		}
		return contracts.RoleTopicPrefix + role
	}
	return contracts.LegacyAgentSubject(intent.Addressee)
}

const intentSelectColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error,
	created_at, settled_at, (select e.created_at from events e where e.id = d.event_id) as event_created_at`

func scanIntent(row pgx.Row, extra ...any) (model.DeliveryIntent, error) {
	var intent model.DeliveryIntent
	into := []any{
		&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
		&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery,
		&intent.ConnectedOnly, &intent.DedupeID, &intent.State, &intent.AttemptCount,
		&intent.NextAttemptAt, &intent.ClaimedAt, &intent.FirstTriedAt, &intent.LastError,
		&intent.CreatedAt, &intent.SettledAt, &intent.EventCreatedAt,
	}
	return intent, row.Scan(append(into, extra...)...)
}

func scanIntentRow(row pgx.CollectableRow) (model.DeliveryIntent, error) {
	return scanIntent(row)
}

func newerPendingIntentOf(row string) string {
	return `exists (
		      select 1 from delivery_intents newer
		      where newer.post_kind = ` + row + `.post_kind
		        and newer.post_id = ` + row + `.post_id
		        and newer.target = ` + row + `.target
		        and newer.dedupe_id = ` + row + `.dedupe_id
		        and newer.state = 'pending'
		        and newer.attempt > ` + row + `.attempt
		  )`
}

var newerPendingIntentSQL = newerPendingIntentOf("d")

func earlierUnreadIntentSQL(relayOnly bool) string {
	unread := `earlier.next_attempt_at > now()`
	if !relayOnly {
		unread = `(earlier.next_attempt_at > now() or not ` + intentPassEligibleOf("earlier") + `)`
	}
	return `exists (
		      select 1 from delivery_intents earlier
		      where earlier.state = 'pending'
		        and ` + unread + `
		        and not ` + intentPastBoundOf("earlier") + `
		        and earlier.target = d.target
		        and coalesce(earlier.event_owner, '') = coalesce(d.event_owner, '')
		        and (coalesce(earlier.event_seq, 0), coalesce(earlier.event_id, 0), earlier.created_at, earlier.id)
		          < (coalesce(d.event_seq, 0), coalesce(d.event_id, 0), d.created_at, d.id)
		        and not ` + newerPendingIntentOf("earlier") + `
		  )`
}

func intentPastBoundOf(row string) string {
	return `(` + row + `.created_at <= now() - interval '` +
		strconv.FormatInt(int64(model.IntentMaxRetryAge/time.Second), 10) + ` seconds')`
}

// loadEventIntents reads the intents of the batch's events, their bound on the database's clock,
// and whether a newer pending intent shares the same (post_kind, post_id, target, dedupe_id).
// An event's intents map is populated for every event_id that has at least one delivery_intents
// row (pending or settled), so an event with none is one of a build that wrote no intents, or one
// that names nobody.
func loadEventIntents(ctx context.Context, db store.Queryer, eventIDs []int64, found *lookups) error {
	if len(eventIDs) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select `+intentSelectColumns+`,
		       `+newerPendingIntentSQL+` as waiting_on_newer, `+intentPastBoundOf("d")+` as past_bound
		from delivery_intents d
		where d.event_id = any($1::bigint[])
		order by d.event_id, d.created_at, d.id
	`, eventIDs)
	if err != nil {
		return fmt.Errorf("load the batch's delivery intents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var waitingOnNewer, pastBound bool
		intent, err := scanIntent(rows, &waitingOnNewer, &pastBound)
		if err != nil {
			return fmt.Errorf("scan a delivery intent for the batch: %w", err)
		}
		intent.PastBound = pastBound
		if intent.EventID == nil {
			continue
		}
		eid := *intent.EventID
		found.eventIntents[eid] = append(found.eventIntents[eid], eventIntent{
			intent:         intent,
			waitingOnNewer: waitingOnNewer,
		})
	}
	return rows.Err()
}

type eventIntent struct {
	intent         model.DeliveryIntent
	waitingOnNewer bool
}

const intentPassWorkers = concurrentBatches

type intentLane struct {
	key     string
	intents []model.DeliveryIntent
}

// relayDueIntents is the holder's intent pass (plan v9 W4), run beside the scan under the hold
// (intentPasses) and as the only pass of the relay-only loop when Deps.Publisher == nil:
//  1. Where adopt, it runs the adoption (adoptOldBuildAttempts), which intentPasses asks for once
//     in adoptEvery and not in every pass: it reads both attempt tables, mostly to find nothing.
//  2. It relays each pending, due intent that is not its event's to send - or every pending, due
//     intent when relayOnly (Deps.Publisher == nil) - read in (event_owner, event_seq, event_id)
//     order, under D2's newest rule, behind every earlier pending intent of its owner and target
//     that the pass cannot read (earlierUnreadIntentSQL) and, where an outbox publishes events,
//     under the copy rule (copyrule.Holder); and every pending intent past its bound
//     (model.IntentMaxRetryAge from its commit), which settles failed without a send.
//
// The intents it read are split into their lanes, one per (event_owner, destination key), and
// the lanes are relayed side by side, intentPassWorkers at a time, each lane's sends one after
// another, in its order, with up to chainRelayWindow of its intents relaying at once
// (relayIntentLane): a send a listener holds for its window holds back the key it is for and
// nothing else, and two sends to one session never cross. Every worker reads the hold's deadline
// before each relay it starts, and the first fence that refuses cancels the others, so the pass
// reports fenced and the holder gives the hold up.
//
// The claims of pending intents are renewed by keepIntentClaimsRenewed on its own ticker and not
// here: a pass waiting on a send would let them lapse.
//
// Returns full (more intents may be due at once), failed (a read or a relay failed), fenced (the
// publisher hold was lost or its deadline passed) and adopted, what its adoption did.
func (o *Outbox) relayDueIntents(
	ctx context.Context, hold fence, adopt bool,
) (full, failed, fenced bool, adopted adoption) {
	if o.deps.Intents == nil || ctx.Err() != nil {
		return false, false, false, adopted
	}
	if o.pastDeadline(hold) {
		return false, false, true, adopted
	}

	if adopt {
		var lost bool
		var err error
		adopted.took, lost, err = o.adoptOldBuildAttempts(ctx, hold)
		if err != nil {
			adopted.failed = true
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: adopt old-build delivery attempts", "instance", o.instance, "error", err)
			}
			return false, true, false, adopted
		}
		if lost {
			return false, false, true, adopted
		}
	}

	relayOnly := o.deps.Publisher == nil
	intents, err := o.loadDuePassIntents(ctx, relayOnly)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read due delivery intents", "instance", o.instance, "error", err)
		}
		return false, true, false, adopted
	}
	if len(intents) == 0 {
		return false, false, false, adopted
	}

	roleHolders := o.resolveIntentPassRoles(ctx, intents)
	var lanes []intentLane
	at := map[string]int{}
	for _, intent := range intents {
		holder := ""
		if role := intentRole(intent); role != "" {
			holder = roleHolders[role]
		}
		key := intentKey(intent, holder)
		index, ok := at[intent.EventOwner+"\x00"+key]
		if !ok {
			index = len(lanes)
			at[intent.EventOwner+"\x00"+key] = index
			lanes = append(lanes, intentLane{key: key})
		}
		lanes[index].intents = append(lanes[index].intents, intent)
	}

	passDeps := o.deps
	passDeps.afterIntentSend = o.afterIntentSend
	passDeps.afterIntentSettle = o.afterIntentSettle
	passDeps.holdDeadline = hold.Deadline
	workers, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	queue := make(chan intentLane)
	var mu sync.Mutex
	settledAny := false
	var wg sync.WaitGroup
	for range min(intentPassWorkers, len(lanes)) {
		wg.Go(func() {
			workerCtx := poolguard.ForConcurrentWorker(workers)
			for lane := range queue {
				laneFailed, laneFenced, laneSettled := o.relayIntentLane(workerCtx, hold, passDeps, lane, relayOnly)
				mu.Lock()
				failed, fenced = failed || laneFailed, fenced || laneFenced
				settledAny = settledAny || laneSettled
				mu.Unlock()
				if laneFenced {
					stopWorkers()
				}
			}
		})
	}
	for _, lane := range lanes {
		select {
		case queue <- lane:
		case <-workers.Done():
		}
	}
	close(queue)
	wg.Wait()
	if fenced {
		return false, failed, true, adopted
	}
	return len(intents) >= batchSize || settledAny, failed, false, adopted
}

// relayIntentLane relays one lane's intents in the lane's order, up to chainRelayWindow of them at
// once: each relay waits for its turn (model.SendTurn) before its listener send, so the lane's
// sends go one after another, in order, while each intent's reads, claim, resolution and settle
// overlap the sends beside it. It launches no further intent once one did not settle - a
// retryable failure whose next try the relay recorded, an attempt another sender holds - or once
// the copy rule holds the key back, the hold's deadline passed or ctx ended, so the lane's later
// intents never pass it: a later pass reads the intent that stopped the lane first where it is
// still due, and none of the lane's later intents while it, or any earlier pending intent of the
// lane's owner and target, is one the pass cannot read - waiting out a back-off, or an attempt-1
// intent whose event is not published yet (loadDuePassIntents, earlierUnreadIntentSQL), unless
// that intent is past its bound. An expired intent is launched without the copy rule's read,
// since it settles failed without a send; its turn then lets the lane's later intents go on.
// An intent already relaying behind one that did not settle is stopped by its turn before its send
// and leaves its intent pending, with no try counted. The answers are
// read in the lane's order: a settled intent sets settledAny, a relay error or a failed copy-rule
// read sets failed, a refused fence or a passed deadline sets fenced, and a relay its turn stopped
// counts nothing; every relay the lane started has answered before it returns. deps carries the
// kill seams the relay's fence fires.
func (o *Outbox) relayIntentLane(
	ctx context.Context, hold fence, deps Deps, lane intentLane, relayOnly bool,
) (failed, fenced, settledAny bool) {
	var relaying []<-chan laneAnswer
	var last *model.SendTurn
	next, stopped := 0, false
	for {
		for !stopped && next < len(lane.intents) && len(relaying) < chainRelayWindow {
			intent := lane.intents[next]
			if ctx.Err() != nil {
				stopped = true
				break
			}
			if o.pastDeadline(hold) {
				fenced, stopped = true, true
				break
			}

			if !relayOnly && intent.EventID != nil && !intent.GivesUp() {
				by, err := copyrule.Holder(ctx, o.deps.intentStore().Pool, *intent.EventID, lane.key, sessionHoldsRole(o.deps, lane.key))
				if err != nil {
					if ctx.Err() == nil {
						slog.Error("dispatch outbox: read copy rule for delivery intent",
							"instance", o.instance, "intent_id", intent.ID, "error", err)
					}
					failed, stopped = true, true
					break
				}
				if by != nil {
					stopped = true
					break
				}
			}

			last = model.NewSendTurn(last)
			relaying = append(relaying, o.relayLaneIntent(ctx, deps, intent, last))
			next++
		}
		if len(relaying) == 0 {
			return failed, fenced, settledAny
		}
		answer := <-relaying[0]
		relaying = relaying[1:]
		switch {
		case errors.Is(answer.err, model.ErrSendTurnStopped):
		case errors.Is(answer.err, errIntentFenced):
			fenced, stopped = true, true
		case answer.err != nil:
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: relay delivery intent",
					"instance", o.instance, "intent_id", answer.intent.ID, "error", answer.err)
			}
			failed, stopped = true, true
		case answer.outcome.Settled:
			settledAny = true
		default:
			stopped = true
		}
	}
}

type laneAnswer struct {
	intent  model.DeliveryIntent
	outcome model.IntentOutcome
	err     error
}

func (o *Outbox) relayLaneIntent(ctx context.Context, deps Deps, intent model.DeliveryIntent, turn *model.SendTurn) <-chan laneAnswer {
	answer := make(chan laneAnswer, 1)
	go func() {
		outcome, err := relayWithTurn(ctx, deps, o.instance, intent, turn)
		answer <- laneAnswer{intent: intent, outcome: outcome, err: err}
	}()
	return answer
}

func intentPassEligibleOf(row string) string {
	return `(
		      ` + row + `.attempt > 1
		      or ` + row + `.event_id is null
		      or coalesce((select e.published_at is not null from events e where e.id = ` + row + `.event_id), true)
		  )`
}

var intentPassEligibleSQL = intentPassEligibleOf("d")

func (o *Outbox) loadDuePassIntents(ctx context.Context, relayOnly bool) ([]model.DeliveryIntent, error) {
	eligibility := ""
	if !relayOnly {
		eligibility = `
		      and ` + intentPassEligibleSQL
	}
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		select `+intentSelectColumns+`, past_bound
		from (
		    select d.*, false as past_bound
		    from delivery_intents d
		    where d.state = 'pending'
		      and not `+intentPastBoundOf("d")+`
		      and (d.next_attempt_at is null or d.next_attempt_at <= now())
		      and not `+newerPendingIntentSQL+`
		      and not `+earlierUnreadIntentSQL(relayOnly)+eligibility+`
		    union all
		    select d.*, true
		    from delivery_intents d
		    where d.state = 'pending' and `+intentPastBoundOf("d")+`
		) d
		order by coalesce(d.event_owner, ''), coalesce(d.event_seq, 0), coalesce(d.event_id, 0), d.created_at, d.id
		limit $1
	`, batchSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var pastBound bool
		intent, err := scanIntent(row, &pastBound)
		intent.PastBound = pastBound
		return intent, err
	})
}

func (o *Outbox) resolveIntentPassRoles(ctx context.Context, intents []model.DeliveryIntent) map[string]string {
	var names []string
	for _, intent := range intents {
		if role := intentRole(intent); role != "" && !slices.Contains(names, role) {
			names = append(names, role)
		}
	}
	if len(names) == 0 || o.deps.RoleClaims == nil || o.deps.Sessions == nil {
		return nil
	}
	resolved := resolveRoles(ctx, o.deps, names)
	holders := make(map[string]string, len(resolved))
	for role := range resolved {
		if holder := holderOf(resolved, role); holder != "" {
			holders[role] = holder
		}
	}
	return holders
}

// intentPassDue is how long until the back-off of the earliest pending intent the intent pass can
// take runs out, as nextIntentPass reads it. relaying is false while no intent waits on one.
type intentPassDue struct {
	relay    time.Duration
	relaying bool
}

// nextIntentPass reads, on the database's clock, the moment nothing notifies the intent pass of:
// the earliest back-off of a pending delivery intent the pass can take. A pass that failed is
// tried again retry.BaseDelay later and does not read it.
//
// A back-off already past is no wait at all, and the pass arms retry.BaseDelay for it instead: a
// pass reads those intents and may settle none of them - an attempt another sender holds, a key
// the copy rule holds behind an earlier event - and records no new back-off for either, so a
// pass armed for the moment it just read would run again at once, and again, over the same rows
// until something else moved.
//
// The claims' renewal is no part of it: keepIntentClaimsRenewed renews on a ticker of its own,
// and an intent whose claim cannot be renewed - its attempt answered by a reply, settled by a
// delete, or taken by another sender - would be read here as due at once, pass after pass.
func (o *Outbox) nextIntentPass(ctx context.Context, failed bool) intentPassDue {
	if failed {
		return intentPassDue{relay: retry.BaseDelay, relaying: true}
	}
	eligibility := ""
	if o.deps.Publisher != nil {
		eligibility = `
			  and ` + intentPassEligibleSQL
	}
	var relayMicros *int64
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `
		select
			(extract(epoch from (
				select min(d.next_attempt_at) from delivery_intents d
				where d.state = 'pending' and d.next_attempt_at is not null`+eligibility+`
			) - now()) * 1000000)::bigint
	`).Scan(&relayMicros); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read when the intent pass is next due", "instance", o.instance, "error", err)
		}
		return intentPassDue{relay: retry.BaseDelay, relaying: true}
	}
	due := intentPassDue{}
	if relayMicros != nil {
		due.relaying = true
		if due.relay = time.Duration(*relayMicros) * time.Microsecond; due.relay <= 0 {
			due.relay = retry.BaseDelay
		}
	}
	return due
}

// adoptEvery is how often the intent pass runs the adoption. A claim that was live at one adoption
// and whose sender is gone has lapsed by the next.
const adoptEvery = model.DeliveryClaimLapse

// adoptRetry is how long after an adoption failed the next one runs. A pass whose adoption fails
// relays nothing, so the wait counts from the end of that pass, however long the failure took, and
// leaves room for one that only relays (nextIntentPass, after retry.BaseDelay).
const adoptRetry = 2 * retry.BaseDelay

// adoption is what the adoption of one pass did: how many attempts it took, and whether it failed.
// It is the zero value where the pass ran none.
type adoption struct {
	took   int
	failed bool
}

// intentPasses runs the intent pass beside the holder's scan, under the same hold, until ctx ends
// or the hold is lost (publish starts it for either loop, and stops it before the hold goes
// back). A pass at once, then one on each wake - a dispatch_delivery_intents notice, every batch
// that got as far as its record, a new LISTEN connection (Outbox.signalIntents) - and one when
// its own timer ends: at the earliest back-off of a pending intent (nextIntentPass), or when the
// next adoption is due. It is a goroutine of its own so that a send a listener holds for its
// window delays no event publish, and no scan delays a direct message's or a Retry's relay, which
// a person's request waits a second for (spec R5).
//
// The first pass adopts, and so does each pass that starts adoptEvery or more after the last one
// that did, whatever started it: neither steady wakes nor full batches can put the adoption off.
// An adoption that took an attempt is followed by another at once, since its batch is bounded, and
// one that failed by another after adoptRetry.
//
// A pass whose fence was refused closes lost, which the holder's loop answers by giving the hold
// up (serve, serveRelayOnly).
func (o *Outbox) intentPasses(ctx context.Context, hold *duty.Hold, lost chan<- struct{}) {
	if o.deps.Intents == nil {
		return
	}
	ctx = store.OnRelayPool(poolguard.ForConcurrentWorker(ctx))
	var timer clock.Timer
	var elapsed <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer, elapsed = nil, nil
		}
	}
	defer stopTimer()
	due := true
	var adoptAt time.Time
	for {
		if due {
			now := o.clock.Now()
			adopt := !now.Before(adoptAt)
			if adopt {
				adoptAt = now.Add(adoptEvery)
			}
			full, failedPass, fenced, adopted := o.relayDueIntents(ctx, hold, adopt)
			if ctx.Err() != nil {
				return
			}
			if fenced {
				close(lost)
				return
			}
			switch {
			case adopted.took > 0:
				adoptAt = time.Time{}
			case adopted.failed:
				adoptAt = o.clock.Now().Add(adoptRetry)
			}
			due = full || adopted.took > 0
			stopTimer()
			if due {
				continue
			}
			next := o.nextIntentPass(ctx, failedPass)
			wait := adoptAt.Sub(o.clock.Now())
			if next.relaying {
				wait = min(wait, next.relay)
			}
			timer = o.clock.NewTimer(wait)
			elapsed = timer.C()
			if next.relaying && o.afterIntentPassArmed != nil {
				o.afterIntentPassArmed(next.relay)
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-hold.Lost():
			return
		case <-o.intentWake:
			due = true
		case <-elapsed:
			timer, elapsed = nil, nil
			due = true
		}
	}
}

func (o *Outbox) serveRelayOnly(ctx context.Context, hold *duty.Hold, passLost <-chan struct{}) holdEnd {
	for {
		if o.afterServeWait != nil {
			o.afterServeWait()
		}
		select {
		case <-ctx.Done():
			return stopping
		case <-hold.Lost():
			return holdLost
		case <-passLost:
			return holdLost
		case <-o.wake:
		}
	}
}

func (o *Outbox) startIntentWork(ctx context.Context, hold *duty.Hold) (passLost <-chan struct{}, stop func()) {
	besideCtx, stopBeside := context.WithCancel(ctx)
	beside := make(chan struct{})
	lost := make(chan struct{})
	go func() {
		defer close(beside)
		var wg sync.WaitGroup
		wg.Go(func() { o.keepIntentClaimsRenewed(besideCtx, hold) })
		wg.Go(func() { o.intentPasses(besideCtx, hold, lost) })
		wg.Wait()
	}()
	return lost, func() {
		stopBeside()
		<-beside
	}
}

func (o *Outbox) signalIntents() {
	select {
	case o.intentWake <- struct{}{}:
	default:
	}
}
