package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/poolguard"
)

const intentSubjectPrefix = "intent:"

// intentClaimRenewEvery is both the holder's renewal period for the claims of pending delivery
// intents and the age at which one is renewed, so a claim is due again before it is as old as two of
// them. The renewals before it in the same pass come on top, and so does a wait for an attempt that
// another transaction holds: the rest of model.DeliveryClaimLapse is for them.
const intentClaimRenewEvery = model.DeliveryClaimLapse / 6

// intentRetryError wraps a retryable intent failure so sendChains treats it as an ordinary
// destination failure (never a bus.* sentinel, which would probe NATS, resend a stand-in or give
// up the hold).
type intentRetryError struct {
	text string
}

func (e intentRetryError) Error() string { return e.text }

// errIntentFenced reports that the publisher hold's deadline passed or that the relay's
// transaction found the hold lost while fencing its write.
var errIntentFenced = errors.New("delivery intent relay: publisher hold lost")

// intentSubject is the unique destination subject of intent in an event's destination list.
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

// intentRole returns the role token if intent targets a role ("role:<name>"), or "".
func intentRole(intent model.DeliveryIntent) string {
	role, ok := strings.CutPrefix(intent.Target, "role:")
	if !ok {
		return ""
	}
	return role
}

// intentKey is the ordering destination key of intent: the addressee's agent subject for a
// session target, or the resolved holder's agent subject for a role target (falling back to the old
// form of the role's topic, which names no project, when no holder is named).
func intentKey(intent model.DeliveryIntent, roleHolder string) string {
	if role := intentRole(intent); role != "" {
		if roleHolder != "" {
			return contracts.LegacyAgentSubject(roleHolder)
		}
		return contracts.RoleTopic(role)
	}
	return contracts.LegacyAgentSubject(strings.TrimPrefix(intent.Target, "session:"))
}

// earlierUnreadIntentSQL keeps the owner's order (R2) for the attempt in the row d, across
// the intent pass's passes and across events recorded published out of their order: d waits while
// its lane has an earlier pending intent that this pass cannot read. That is one waiting out a
// back-off (send_next_try_at in the future), or, where an outbox publishes events (relayOnly false),
// one not yet the pass's to take (intentPassEligibleOf): an attempt-1 intent whose event is not
// published yet. Under relayOnly (Deps.Publisher == nil) the pass reads every pending, due intent
// whatever its event's state, so only a back-off leaves one unread.
//
// A lane's relay stops at an intent that did not settle (relayIntentLane), which keeps the order
// among the intents one pass read, and no further. Were d read while an earlier intent waits for
// its retry, the next pass would relay d first. And a direct message's or a broadcast copy's event
// has no owner, so no batch chain orders it: the batches running side by side record such events
// published at their own ends, so a later message's event can be recorded published while an
// earlier message's is not yet. Were d read then, the later message would reach the session before
// the earlier one.
//
// The earlier intent is of d's owner (send_event_owner, an owner neither names counting as one, as the
// pass's order and its lanes read it) and of d's target, and comes before d in the order the pass
// reads (attempts.PlaceSQL). One this same pass reads holds nothing back: the
// lane relays the two in its order, side by side (chainRelayWindow). That is also every earlier
// intent past its bound (intentPastBoundOf), which the pass reads whatever its back-off or its
// event. The relay confirms that bound from its claim before settling without a send, since an
// unsent try may have cleared the first-try time. An intent held behind a newer pending attempt of its
// own delivery (attempts.ReplacedSQL) holds back nothing either: it waits for that attempt, not
// for its back-off or its event, and a person's Retry, which comes after it in that order, is
// sent at once beside it. Nor does one a later attempt delivered in the
// place of (model.MentionAttemptDeliveredLaterSQL), which stays pending until its back-off ends.
//
// It compares targets, not the destination keys the pass splits its lanes by (intentKey): a role
// target's key is its holder's, which the pass resolves after this read. So each target keeps its
// own order - each role's, and the session's own - but a role's intents and a session's intents
// bound for that same holder are not ordered against each other across passes: neither this read
// nor the lane split, which orders only the intents one pass read, holds one of them behind an
// intent of the other that the pass cannot read. The candidates are the pending rows, which the
// partial index comment_deliveries_send_due serves.
//
// readsOn is whether the pass reads on behind a batch that settled nothing. An earlier intent at or
// before that batch's last is then one it does not read again, though the event it waited for is
// published or its back-off has ended since.
func earlierUnreadIntentSQL(relayOnly, readsOn bool) string {
	unread := `earlier.send_next_try_at > now()`
	if !relayOnly {
		unread += ` or not ` + intentPassEligibleOf("earlier")
	}
	if readsOn {
		unread += ` or ` + attempts.PlaceSQL("earlier") + ` <= ` + intentPassCursorSQL
	}
	return `exists (
		      select 1 from comment_deliveries earlier
		      where ` + attempts.WaitsSQL("earlier") + `
		        and (` + unread + `)
		        and not ` + intentPastBoundOf("earlier") + `
		        and earlier.target = d.target
		        and coalesce(earlier.send_event_owner, '') = coalesce(d.send_event_owner, '')
		        and ` + attempts.PlaceSQL("earlier") + ` < ` + attempts.PlaceSQL("d") + `
		        and not ` + attempts.ReplacedSQL("earlier") + `
		        and (select not ` + model.MentionAttemptDeliveredLaterSQL("earlier") + `)
		  )`
}

// intentPassCursorSQL is the place of the last intent that the pass read, over the arguments
// loadDuePassIntents passes from $2 on (attempts.PlaceArgs).
var intentPassCursorSQL = attempts.PlaceParamsSQL(2)

func intentPastBoundOf(row string) string {
	return `(` + model.SendBoundSQL(row) + ` <= now())`
}

// loadEventIntents reads the intents of the batch's events, their bound on the database's clock,
// and whether a later attempt has the place of each: a newer pending one, which holds it back
// (attempts.ReplacedSQL), or one that delivered its post (model.MentionAttemptDeliveredLaterSQL).
// The relay settles an intent of the latter kind with no send, so it owes its addressee nothing.
// An event that put no attempt into the queue, pending or settled, has no entry: a build that wrote
// no intents wrote it, or it names nobody.
//
// It also reads which intents had a try whose answer nobody knows (eventIntent.answerLost). One that a
// stopped process left looks in its row as one that is on its way. So the batch reads this before
// its own tries, and an intent that relaying holds, which the intent pass sends now, counts as it was
// before that send.
func loadEventIntents(ctx context.Context, db store.Queryer, relaying *relayingIntents, eventIDs []int64) (map[int64][]eventIntent, error) {
	found := map[int64][]eventIntent{}
	if len(eventIDs) == 0 {
		return found, nil
	}
	sending := map[string]model.DeliveryIntent{}
	relaying.addTo(sending)
	rows, err := db.Query(ctx, `
		select `+attempts.SendColumnsOf("d")+`,
		       (`+attempts.ReplacedSQL("d")+` or `+model.MentionAttemptDeliveredLaterSQL("d")+`) as left_to_later, `+intentPastBoundOf("d")+` as past_bound
		from comment_deliveries d
		where d.send_event_id = any($1::bigint[])
		order by d.send_event_id, d.send_queued_at, d.comment_id, d.target, d.attempt
	`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("load the batch's delivery intents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var leftToLater, pastBound bool
		intent, err := attempts.ScanSend(rows, &leftToLater, &pastBound)
		if err != nil {
			return nil, fmt.Errorf("scan a delivery intent for the batch: %w", err)
		}
		intent.PastBound = pastBound
		if intent.EventID == nil {
			continue
		}
		eid := *intent.EventID
		found[eid] = append(found[eid], eventIntent{
			intent:      intent,
			leftToLater: leftToLater,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	relaying.addTo(sending)
	for _, id := range eventIDs {
		for index := range found[id] {
			one := &found[id][index]
			before, sent := sending[one.intent.ID]
			if !sent {
				before = one.intent
			}
			one.answerLost = before.State == model.IntentPending && rolesend.EarlierCause(before) == rolesend.UnconfirmedCause
		}
	}
	return found, nil
}

// readIntents reads the intents of those of events that can have one (loadEventIntents).
func readIntents(ctx context.Context, db store.Queryer, relaying *relayingIntents, events []*batchEvent) error {
	var carrying []int64
	for _, item := range events {
		if mayCarryIntents(item.event) || targetedMessage(item.event) {
			carrying = append(carrying, item.event.ID)
		}
	}
	found, err := loadEventIntents(ctx, db, relaying, carrying)
	if err != nil {
		return err
	}
	for _, item := range events {
		item.intents = found[item.event.ID]
	}
	return nil
}

// eventIntent is one intent loaded for an event in a batch, with whether a later
// attempt has its place, so that the batch sends nothing for it and the pass settles it.
type eventIntent struct {
	intent      model.DeliveryIntent
	leftToLater bool
	// answerLost is whether a try before this read may have arrived: its answer was lost, or the
	// process stopped before it recorded one.
	answerLost bool
}

// intentPassWorkers bounds how many lanes the intent pass relays side by side: concurrentBatches,
// the bound the scan runs its batches under, so the pass puts no more lanes in flight at once
// than a scan puts batches. The relay's own pool is sized from this bound (store.relayPoolSize),
// so a change here moves that constant too; the relays one lane runs side by side
// (chainRelayWindow) share that pool, each holding a connection only for one statement or one
// short transaction at a time.
const intentPassWorkers = concurrentBatches

// intentLane is the due intents of one (event owner, destination key), in the order the pass read
// them, and key is that destination key: the lane's sends go one at a time, in that order, so a
// key's later intent never passes the one before it, while up to chainRelayWindow of its intents
// relay side by side (relayIntentLane), and the lanes are relayed side by side
// (relayDueIntents). Nor does it pass an earlier intent the pass did not read: the read leaves out
// every intent while an earlier pending one of its owner and target, inside its bound, is one the
// pass cannot read (earlierUnreadIntentSQL).
type intentLane struct {
	key     string
	intents []model.DeliveryIntent
}

// relayDueIntents is the holder's intent pass (plan v9 W4), run beside the scan under the hold
// (intentPasses) and as the only pass of the relay-only loop when Deps.Publisher == nil. It relays
// each pending, due intent that is not its event's to send - or every pending, due intent when
// relayOnly (Deps.Publisher == nil) - read in the order of attempts.PlaceSQL, under D2's newest
// rule, behind every earlier pending intent of its owner and target that the pass cannot read
// (earlierUnreadIntentSQL) and, where an outbox publishes events, under the copy rule
// (copyrule.Holder); and every pending intent read past its bound (intentPastBoundOf), whose relay
// confirms expiry from its claim before settling without a send.
//
// The intents it read are split into their lanes, one per (event owner, destination key), and the
// lanes are relayed side by side, intentPassWorkers at a time, each lane's sends one after another,
// in its order, with up to chainRelayWindow of its intents relaying at once (relayIntentLane): a
// send a listener holds for its window holds back the key it is for and nothing else, and two sends
// to one session never cross. Every worker reads the hold's deadline before each relay it starts,
// and the first fence that refuses cancels the others, so the pass reports fenced and the holder
// gives the hold up.
//
// The claims of pending intents are renewed by keepIntentClaimsRenewed on its own ticker and not
// here: a pass waiting on a send would let them lapse.
//
// It reads batchSize intents at a time and, where none of them settled, reads on behind the last:
// they can all wait for one event that stays unpublished, and an intent of another owner behind them
// waits for none. An intent that an earlier read of the pass left pending holds back its lane's later
// ones for the rest of the pass, whatever changed since (earlierUnreadIntentSQL). Once one settled,
// the pass ends and is due again at once, since that may free an older intent that it held back (D2)
// or the rest of its lane.
func (o *Outbox) relayDueIntents(ctx context.Context, hold fence) intentPassEnd {
	if o.deps.Intents == nil || ctx.Err() != nil {
		return intentPassEnd{}
	}
	if o.pastDeadline(hold) {
		return intentPassEnd{fenced: true}
	}
	relayOnly := o.deps.Publisher == nil
	var pass intentPassEnd
	var last *model.DeliveryIntent
	for {
		intents, err := o.loadDuePassIntents(ctx, relayOnly, last)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: read due delivery intents", "instance", o.instance, "error", err)
			}
			pass.failed = true
			return pass
		}
		pass.join(o.relayPassIntents(ctx, hold, intents, relayOnly))
		if pass.fenced || pass.settled || len(intents) < batchSize || ctx.Err() != nil {
			return pass
		}
		last = &intents[len(intents)-1]
	}
}

// intentPassEnd is how an intent pass, one read of it or one lane ended. settled says that an intent settled, so the
// pass is due at once, failed that a read or a relay failed, and fenced that the publisher hold was lost or its deadline
// passed. leftWaiting says that a relay left its intent waiting and recorded no time for the next try: its send limit
// passed before the send, its bound proved not passed yet, or another sender holds the attempt. Nothing tells the pass
// when such an intent can go on, so it comes back for it as it does after a failure.
type intentPassEnd struct {
	settled, failed, leftWaiting, fenced bool
}

func (end *intentPassEnd) join(other intentPassEnd) {
	end.settled = end.settled || other.settled
	end.failed = end.failed || other.failed
	end.leftWaiting = end.leftWaiting || other.leftWaiting
	end.fenced = end.fenced || other.fenced
}

// relayPassIntents relays the intents one read of the intent pass answered, in their lanes, and
// answers how those ended together.
func (o *Outbox) relayPassIntents(
	ctx context.Context, hold fence, intents []model.DeliveryIntent, relayOnly bool,
) (read intentPassEnd) {
	// One resolution of the roles these intents name, which their destination keys and
	// their copy-rule reads share.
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
	passDeps.holdDeadline = hold.Deadline
	workers, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	queue := make(chan intentLane)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range min(intentPassWorkers, len(lanes)) {
		wg.Go(func() {
			// A transaction-tracking mark of its own, so two lanes settling side by side never
			// trip poolguard.ErrNestedAcquire.
			workerCtx := poolguard.ForConcurrentWorker(workers)
			for lane := range queue {
				end := o.relayIntentLane(workerCtx, hold, passDeps, lane, relayOnly)
				mu.Lock()
				read.join(end)
				mu.Unlock()
				if end.fenced {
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
	return read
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
// that intent is past its selected bound. It is launched without the copy rule's read and the relay
// confirms expiry from its claim. A settled failure lets the lane continue; a stale bound leaves the
// intent pending and stops the lane.
// An intent already relaying behind one that did not settle is stopped by its turn before its send
// and leaves its intent pending, with no try counted. The answers are
// read in the lane's order: a settled intent sets settled, a relay error or a failed copy-rule
// read sets failed, a refused fence or a passed deadline sets fenced, an intent left waiting with no
// time for its next try sets leftWaiting, and a relay its turn stopped counts nothing; every relay
// the lane started has answered before it returns. deps carries the kill seams the relay's fence fires.
func (o *Outbox) relayIntentLane(
	ctx context.Context, hold fence, deps Deps, lane intentLane, relayOnly bool,
) (end intentPassEnd) {
	// relaying are the answers of the relays in flight, in the lane's order; last is the turn of
	// the latest relay launched, which the next one waits on.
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
				end.fenced, stopped = true, true
				break
			}

			// The copy rule, where an outbox publishes this deployment's events and the intent
			// names one of them: the intent waits while an earlier unpublished event of its owner
			// still owes this key, so a pass never reaches a session before that owner's earlier
			// sends to it (F-dispatch-server-386). It is read before the intent's relay starts,
			// which writes nothing the rule reads. An expired intent sends nothing, so the rule,
			// which orders sends, does not hold it.
			if !relayOnly && intent.EventID != nil && !intent.GivesUp() {
				by, err := copyrule.Holder(ctx, o.deps.intentStore().Pool, *intent.EventID, lane.key, sessionHoldsRole(o.deps, lane.key))
				if err != nil {
					if ctx.Err() == nil {
						slog.Error("dispatch outbox: read copy rule for delivery intent",
							"instance", o.instance, "intent_id", intent.ID, "error", err)
					}
					end.failed, stopped = true, true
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
			return end
		}
		answer := <-relaying[0]
		relaying = relaying[1:]
		switch {
		case errors.Is(answer.err, model.ErrSendTurnStopped):
			// An intent before it did not settle, which stopped the lane already: this one made
			// no send and left its intent as it found it.
		case errors.Is(answer.err, errIntentFenced):
			end.fenced, stopped = true, true
		case answer.err != nil:
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: relay delivery intent",
					"instance", o.instance, "intent_id", answer.intent.ID, "error", answer.err)
			}
			end.failed, stopped = true, true
		case answer.outcome.Settled:
			end.settled = true
		default:
			stopped = true
			end.leftWaiting = end.leftWaiting || !answer.outcome.Retry || answer.outcome.SendWindowPassed
		}
	}
}

// laneAnswer is what the relay of one intent of a lane answered (relayLaneIntent).
type laneAnswer struct {
	intent  model.DeliveryIntent
	outcome model.IntentOutcome
	err     error
}

// relayLaneIntent relays intent with turn, its turn on its lane, on a goroutine of its own
// (relayWithTurn), and answers on a buffered channel, which relayIntentLane reads in the lane's
// order.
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
		      or ` + row + `.send_event_id is null
		      or coalesce((select e.published_at is not null from event_delivery e where e.id = ` + row + `.send_event_id), true)
		  )`
}

// intentPassEligibleSQL is the pass's eligibility rule over the attempt in the row d
// (intentPassEligibleOf), which the pass's read (loadDuePassIntents) and its timer's read
// (nextIntentPass) both ask.
var intentPassEligibleSQL = intentPassEligibleOf("d")

// loadDuePassIntents reads up to batchSize pending intents for the intent pass, in
// the order of attempts.PlaceSQL, from the first behind last on, or from the first of all
// where last is nil: every intent past its bound, and the due intents eligible for the pass.
//   - the bound (intentPastBoundOf): an intent past it is read whatever its back-off, its event's
//     state, D2's newest rule or the intents ahead of it in its lane, and carries PastBound.
//     The relay confirms the bound from its claim, since an unsent try may have cleared the first-try time;
//   - D2's newest rule: skips any other intent while a newer pending intent holds it back
//     (attempts.ReplacedSQL);
//   - the owner's order across passes and across events recorded published out of their order:
//     skips any other intent while an earlier pending intent of its owner and target, inside its
//     bound, is one this read leaves out - one waiting out a back-off, or, when relayOnly is
//     false, an attempt-1 intent whose event is not published yet (earlierUnreadIntentSQL) - so a
//     pass never relays a lane's later intents ahead of the retry of the one that stopped the
//     lane, nor a later direct message's intent ahead of an earlier one's whose event a batch
//     beside it has not recorded yet;
//   - when relayOnly is true (Deps.Publisher == nil): every pending, due intent whatever its
//     event's state, since no outbox there ever publishes one;
//   - when relayOnly is false: intentPassEligibleSQL's intents alone.
//
// The two reads are the two arms of one union, each over the pending rows
// (comment_deliveries_send_due), the second reading the past-bound rows the first leaves out. Written
// as an or beside the first's not-exists tests, the bound would keep the planner from turning
// them into anti-joins, and each would run again for every pending row.
func (o *Outbox) loadDuePassIntents(ctx context.Context, relayOnly bool, last *model.DeliveryIntent) ([]model.DeliveryIntent, error) {
	eligibility := ""
	if !relayOnly {
		eligibility = `
		      and ` + intentPassEligibleSQL
	}
	behind, args := "", []any{batchSize}
	if last != nil {
		behind = `
		where ` + attempts.PlaceSQL("d") + ` > ` + intentPassCursorSQL
		args = append(args, attempts.PlaceArgs(*last)...)
	}
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		select `+attempts.SendColumnsOf("d")+`, past_bound
		from (
		    select d.*, false as past_bound
		    from comment_deliveries d
		    where `+attempts.WaitsSQL("d")+`
		      and not `+intentPastBoundOf("d")+`
		      and (d.send_next_try_at is null or d.send_next_try_at <= now())
		      and not `+attempts.ReplacedSQL("d")+`
		      and not `+earlierUnreadIntentSQL(relayOnly, last != nil)+eligibility+`
		    union all
		    select d.*, true
		    from comment_deliveries d
		    where `+attempts.WaitsSQL("d")+` and `+intentPastBoundOf("d")+`
		) d`+behind+`
		order by `+attempts.PlaceSQL("d")+`
		limit $1
	`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var pastBound bool
		intent, err := attempts.ScanSend(row, &pastBound)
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
// the earliest back-off of a pending delivery intent the pass can take. A pass that failed, or that
// left an intent waiting with no time for its next try (intentPassEnd), is tried again
// retry.BaseDelay later and does not read it.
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
func (o *Outbox) nextIntentPass(ctx context.Context, pass intentPassEnd) intentPassDue {
	if pass.failed || pass.leftWaiting {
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
				select min(d.send_next_try_at) from comment_deliveries d
				where `+attempts.WaitsSQL("d")+` and d.send_next_try_at is not null`+eligibility+`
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

// intentPasses runs the intent pass beside the holder's scan, under the same hold, until ctx ends
// or the hold is lost (publish starts it for either loop, and stops it before the hold goes
// back). A pass at once, then one on each wake - a dispatch_delivery_intents notice, every batch
// that got as far as its record, a new LISTEN connection, and with no publisher every new event
// (Outbox.signalIntents) - and one when its own timer ends, at the earliest back-off of a pending
// intent (nextIntentPass). It is a goroutine of its own so that a send a listener holds for its
// window delays no event publish, and no scan delays a direct message's or a Retry's relay, which a
// person's request waits a second for.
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
	for {
		if due {
			pass := o.relayDueIntents(ctx, hold)
			if ctx.Err() != nil {
				return
			}
			if pass.fenced {
				close(lost)
				return
			}
			due = pass.settled
			stopTimer()
			if due {
				continue
			}
			next := o.nextIntentPass(ctx, pass)
			if next.relaying {
				timer = o.clock.NewTimer(next.relay)
				elapsed = timer.C()
			}
			o.runAfterIntentPassArmed(next)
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

// serveRelayOnly runs the holder loop when Deps.Publisher == nil (NATS off, plan v9 W4 "No
// NATS"): the intent pass that publish runs beside it is the whole of this hold's work, so this
// loop holds the hold and waits for its end - the process stopping, the hold lost or found
// another's, or the pass's fence refused - and publishes no event. It passes each wake that a new
// event gives on to the pass: no batch runs here to wake the pass for the attempts of that event, and
// such an attempt notifies nobody (intentsChannel).
func (o *Outbox) serveRelayOnly(ctx context.Context, hold *duty.Hold, passLost <-chan struct{}) holdEnd {
	for {
		o.runBeforeServeWait()
		select {
		case <-ctx.Done():
			return stopping
		case <-hold.Lost():
			return holdLost
		case <-passLost:
			return holdLost
		case <-o.wake:
			o.signalIntents()
		}
	}
}

// startIntentWork starts the intent pass (intentPasses) and the renewal of the claims it holds
// (keepIntentClaimsRenewed) beside the loop that serves hold (serve, serveRelayOnly). passLost is
// closed by a pass whose fence was refused: the hold is another's, and that loop gives it up.
// stop stops both and waits for them, before the loop goes back.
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

// signalIntents wakes the intent pass (Outbox.intentWake), dropping the wake where one is waiting.
func (o *Outbox) signalIntents() {
	select {
	case o.intentWake <- struct{}{}:
	default:
	}
}
