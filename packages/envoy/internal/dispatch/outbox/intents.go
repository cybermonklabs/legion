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
	"github.com/sjawhar/envoy/poolguard"
)

// intentSubjectPrefix prefixes the destination subject of a delivery intent inside an event's
// destinations list, keeping each intent distinct from the session's other copies in
// destinations.seen and in events.published_destinations.
const intentSubjectPrefix = "intent:"

// intentClaimRenewEvery is both the holder's renewal period for the claims of pending delivery
// intents and the age at which one is renewed, so a claim is never older than two of them
// (Decision 1, plan v9 W4: at least every model.DeliveryClaimLapse / 3).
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

// intentRole returns the role token if intent targets a role ("role:<name>"), or "".
func intentRole(intent model.DeliveryIntent) string {
	role, ok := strings.CutPrefix(intent.Target, "role:")
	if !ok {
		return ""
	}
	return role
}

// intentKey is the ordering destination key of intent: the addressee's agent subject for a
// session target, or the resolved holder's agent subject for a role target (falling back to the
// role topic when no holder is named).
func intentKey(intent model.DeliveryIntent, roleHolder string) string {
	if role := intentRole(intent); role != "" {
		if roleHolder != "" {
			return contracts.LegacyAgentSubject(roleHolder)
		}
		return contracts.RoleTopicPrefix + role
	}
	return contracts.LegacyAgentSubject(intent.Addressee)
}

// intentSelectColumns are the delivery_intents columns scanIntent reads, in model.DeliveryIntent's
// order.
const intentSelectColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error,
	created_at, settled_at`

// scanIntent reads one delivery_intents row selected by intentSelectColumns, and after it the
// columns extra points at, which a reader that selects more of its own hands in (loadEventIntents).
func scanIntent(row pgx.Row, extra ...any) (model.DeliveryIntent, error) {
	var intent model.DeliveryIntent
	into := []any{
		&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
		&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery,
		&intent.ConnectedOnly, &intent.DedupeID, &intent.State, &intent.AttemptCount,
		&intent.NextAttemptAt, &intent.ClaimedAt, &intent.FirstTriedAt, &intent.LastError,
		&intent.CreatedAt, &intent.SettledAt,
	}
	return intent, row.Scan(append(into, extra...)...)
}

func scanIntentRow(row pgx.CollectableRow) (model.DeliveryIntent, error) {
	return scanIntent(row)
}

// newerPendingIntentOf is D2's newest rule over the delivery_intents row named row: a newer
// pending comment intent of the same (post_id, target) exists, or, for a message or a broadcast
// copy that a build before release 1 sent, one of the same post_kind and dedupe_id, so this one is
// held behind it. A Retry of an old message is a comment intent, and holds the message's own. The
// batch reads it to leave an older attempt out of its event's destinations
// (loadEventIntents), and the pass to skip it (loadDuePassIntents) and to let an earlier intent
// it holds hold back no lane (earlierUnreadIntentSQL); each reads it here so none can come to a
// different answer.
func newerPendingIntentOf(row string) string {
	return `exists (
		      select 1 from delivery_intents newer
		      where newer.post_kind in ('comment', ` + row + `.post_kind)
		        and newer.post_id = ` + row + `.post_id
		        and newer.target = ` + row + `.target
		        and (newer.post_kind = 'comment' or newer.dedupe_id = ` + row + `.dedupe_id)
		        and newer.state = 'pending'
		        and newer.attempt > ` + row + `.attempt
		  )`
}

// newerPendingIntentSQL is D2's newest rule over the delivery_intents row named d
// (newerPendingIntentOf).
var newerPendingIntentSQL = newerPendingIntentOf("d")

// earlierUnreadIntentSQL keeps the owner's order (R2) for the delivery_intents row named d, across
// the intent pass's passes and across events recorded published out of their order: d waits while
// its lane has an earlier pending intent that this pass cannot read. That is one waiting out a
// back-off (next_attempt_at in the future), or, where an outbox publishes events (relayOnly false),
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
// The earlier intent is of d's owner (event_owner, an owner neither names counting as one, as the
// pass's order and its lanes read it) and of d's target, and comes before d in the order the pass
// reads (event_seq, event_id, created_at, id). One this same pass reads holds nothing back: the
// lane relays the two in its order, side by side (chainRelayWindow). That is also every earlier
// intent past its bound (intentPastBoundOf), which the pass reads whatever its back-off or its
// event and settles failed without a send, so an earlier intent that can never be sent holds its
// lane back until its bound (model.IntentBoundSQL) and no longer. An intent held behind a
// newer pending attempt of its own delivery (newerPendingIntentOf) holds back nothing either: it
// waits for that attempt, not for its back-off or its event, and a person's Retry, which comes
// after it in that order, is sent at once beside it. Nor does an intent left to a process of a
// build before release 1 (leftToEarlierBuildOf): that build sends it, not this pass.
//
// It compares targets, not the destination keys the pass splits its lanes by (intentKey): a role
// target's key is its holder's, which the pass resolves after this read. So each target keeps its
// own order - each role's, and the session's own - but a role's intents and a session's intents
// bound for that same holder are not ordered against each other across passes: neither this read
// nor the lane split, which orders only the intents one pass read, holds one of them behind an
// intent of the other that the pass cannot read. The candidates are the pending rows, which the
// partial index delivery_intents_pending serves.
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
		        and not ` + leftToEarlierBuildOf("earlier") + `
		  )`
}

// intentPastBoundOf is whether the delivery_intents row named row is past the relay's bound
// (model.IntentBoundSQL) on the database's clock, whether or not the relay ever tried it: the
// rule the relay's own check before a send and its retry rule read (model.DeliveryIntent.Bound),
// so the two cannot differ.
func intentPastBoundOf(row string) string {
	return `(` + model.IntentBoundSQL(row) + ` <= now())`
}

// leftToEarlierBuildOf is whether release 1 leaves the delivery_intents row named row to the
// message senders of a build before it, while a live process of such a build still writes
// messages ($2, Deps.EarlierCommentPosts): a direct message's or a broadcast copy's intent,
// committed less than 48 h ago, whose attempt no comment-kind intent names. The guard keeps that
// build off an attempt a comment-kind intent names, so such an attempt is release 1's whatever
// that build's liveness; past 48 h release 1 sends it under its bound (model.IntentBoundSQL), so
// an intent that build never sent is not lost.
func leftToEarlierBuildOf(row string) string {
	return `($2::boolean and ` + row + `.post_kind in ('message', 'broadcast')
		      and ` + row + `.created_at > now() - interval '` + strconv.FormatInt(int64(earlierBuildHold/time.Second), 10) + ` seconds'
		      and not exists (
		          select 1 from comment_deliveries matched
		          join delivery_intents twin on twin.post_kind = 'comment'
		            and ` + model.IntentAttemptSQL("twin", "matched") + `
		          where ` + model.IntentAttemptSQL(row, "matched") + `
		      ))`
}

// earlierBuildHold is how long release 1 leaves an intent, or an attempt with no intent, to a live
// process of a build before it (leftToEarlierBuildOf, adoptableAtSQL): past it release 1 sends it
// itself, within the duplicate window, so the listener still drops a repeat of that build's send.
const earlierBuildHold = 48 * time.Hour

// earlierBuildRecheck is the longest the intent pass waits before it reads again whether a live
// process of a build before release 1 writes messages, while it leaves that build an intent or a
// carried attempt (leftToEarlierBuildOf, readOwedAttempts). Nothing notifies the pass when that
// build's last process ends, and the read stops counting a process a live window
// (processes.LiveWindow) after its last heartbeat, so the pass takes what it left at most one live
// window after that rather than at earlierBuildHold.
const earlierBuildRecheck = 15 * time.Second

// loadEventIntents reads the intents of the batch's events, their bound on the database's clock,
// and whether a newer pending intent holds each back (newerPendingIntentOf).
// An event's intents map is populated for every event_id that has at least one delivery_intents
// row (pending or settled), so destinations.hasIntents distinguishes new-build events from
// old-build events with no intents.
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

// eventIntent is one delivery_intents row loaded for an event in a batch, with whether D2's
// newest rule currently holds it behind a newer pending intent of the same dedupe_id.
type eventIntent struct {
	intent         model.DeliveryIntent
	waitingOnNewer bool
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
// (intentPasses) and as the only pass of the relay-only loop when Deps.Publisher == nil:
//  1. Where adopt, it runs the W6 adoption hook (adoptOldBuildAttempts): the hold's first pass
//     runs it, and so does the pass the adoption's own timer starts, and no other - an ordinary
//     pass, one a notice or a batch woke, would read both attempt tables to find nothing
//     (intentPasses).
//  2. It relays each pending, due intent that is not its event's to send - or every pending, due
//     intent when relayOnly (Deps.Publisher == nil) - read in (event_owner, event_seq, event_id)
//     order, under D2's newest rule, behind every earlier pending intent of its owner and target
//     that the pass cannot read (earlierUnreadIntentSQL) and, where an outbox publishes events,
//     under the copy rule (copyrule.Holder); and every pending intent past its bound
//     (model.IntentBoundSQL), which settles failed without a send.
//
// The intents it read, one per attempt (the one committed first, where it read two), are split
// into their lanes, one per (event_owner, destination key), and the lanes are relayed side by
// side, intentPassWorkers at a time, each lane's sends one after another, in its order, with up
// to chainRelayWindow of its intents relaying at once (relayIntentLane): a send a listener holds
// for its window holds back the key it is for and nothing else, and two sends to one session
// never cross. Every worker reads the hold's deadline before each relay it starts, and the first
// fence that refuses cancels the others, so the pass reports fenced and the holder gives the hold
// up.
//
// The claims of pending intents are renewed by keepIntentClaimsRenewed on its own ticker and not
// here: a pass waiting on a send would let them lapse.
//
// The fleet reading must stay the same through adoption, selection and scheduling: a base
// departure between those steps sends no intent wake to recover work the selection left out.
func (o *Outbox) relayDueIntents(
	ctx context.Context, hold fence, adopt bool,
) (full, failed, fenced bool, pass intentPassState) {
	if o.deps.Intents == nil || ctx.Err() != nil {
		return false, false, false, pass
	}
	if o.pastDeadline(hold) {
		return false, false, true, pass
	}
	var err error
	pass.earlier, err = o.deps.earlierCommentPosts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read the intent pass's fleet", "instance", o.instance, "error", err)
		}
		return false, true, false, pass
	}

	if adopt {
		done, lost, err := o.adoptOldBuildAttempts(ctx, hold, pass.earlier)
		pass = done
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: adopt old-build delivery attempts", "instance", o.instance, "error", err)
			}
			return false, true, false, pass
		}
		if lost {
			return false, false, true, pass
		}
	}

	relayOnly := o.deps.Publisher == nil
	intents, err := o.loadDuePassIntents(ctx, relayOnly, pass.earlier)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read due delivery intents", "instance", o.instance, "error", err)
		}
		return false, true, false, pass
	}
	if len(intents) == 0 {
		return false, false, false, pass
	}

	// One resolution of the roles this pass's intents name, which their destination keys and
	// their copy-rule reads share.
	roleHolders := o.resolveIntentPassRoles(ctx, intents)
	var lanes []intentLane
	at := map[string]int{}
	// A relay of either intent of an attempt that holds two publishes the one committed first and
	// settles the other with its outcome (relayFirstOfPair in internal/dispatch/api), so the pass
	// relays the first alone and leaves the other to a later pass, which the first's settle makes
	// due at once. Relayed side by side, the later one's take of the first intent meets the
	// first's own relay (Deps.relaying) and is refused, and where the later one is ahead in the
	// lane, its turn, released as not sent, stops the first's too: nothing is sent, and with no
	// back-off written no timer is armed for either.
	firstOfAttempt := make(map[intentAttempt]int, len(intents))
	for i, intent := range intents {
		attempt := attemptOf(intent)
		if j, read := firstOfAttempt[attempt]; !read || committedBefore(intent, intents[j]) {
			firstOfAttempt[attempt] = i
		}
	}
	for i, intent := range intents {
		if firstOfAttempt[attemptOf(intent)] != i {
			continue
		}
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
	workers, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	queue := make(chan intentLane)
	var mu sync.Mutex
	settledAny := false
	var wg sync.WaitGroup
	for range min(intentPassWorkers, len(lanes)) {
		wg.Go(func() {
			// A transaction-tracking mark of its own, so two lanes settling side by side never
			// trip poolguard.ErrNestedAcquire.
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
		return false, failed, true, pass
	}
	// A pass that filled its batch, or settled an intent that may free an older one of the same
	// dedupe_id (D2) or the rest of its lane, is due again at once.
	return len(intents) >= batchSize || settledAny, failed, false, pass
}

// intentAttempt is the attempt row a delivery intent settles, which each intent of that attempt
// names: one intent of each post kind at most (delivery_intents_attempt).
type intentAttempt struct {
	post, target string
	unmatched    string
	attempt      int
}

func attemptOf(intent model.DeliveryIntent) intentAttempt {
	if intent.CommentAttempt == 0 {
		return intentAttempt{unmatched: intent.ID}
	}
	return intentAttempt{post: intent.PostID, target: intent.Target, attempt: intent.CommentAttempt}
}

// committedBefore reports whether a was committed before b, in the order relayFirstOfPair (in
// internal/dispatch/api) takes a pair's first intent by: created_at, then id.
func committedBefore(a, b model.DeliveryIntent) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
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
				fenced, stopped = true, true
				break
			}

			// The copy rule, where an outbox publishes this deployment's events and the intent
			// names one of them: the intent waits while an earlier unpublished event of its owner
			// still owes this key, so a pass never reaches a session before that owner's earlier
			// sends to it (F-dispatch-server-386). It is read before the intent's relay starts,
			// which writes nothing the rule reads. An expired intent sends nothing, so the rule,
			// which orders sends, does not hold it.
			if !relayOnly && intent.EventID != nil && !intent.GivesUp() {
				var holds func(context.Context, string) bool
				if sessionID, ok := strings.CutPrefix(lane.key, contracts.AgentTopicPrefix); ok {
					holds = func(ctx context.Context, role string) bool {
						res, rErr := resolveRole(ctx, o.deps, role)
						if rErr != nil {
							return true
						}
						return res.Holder == sessionID
					}
				}
				by, err := copyrule.Holder(ctx, o.deps.intentStore().Pool, *intent.EventID, lane.key, holds)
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
			// An intent before it did not settle, which stopped the lane already: this one made
			// no send and left its intent as it found it.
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

// intentPassEligibleOf keeps the pass off the intents an event's own batch sends, over the
// delivery_intents row named row: it takes a Retry's intent (attempt > 1) whatever its event's
// state, an adopted one (no event), and one whose event is published or gone. An attempt-1 intent
// of an unpublished event is its batch's to send, on the chain that keeps its owner's order. The
// pass asks it of each intent it reads (intentPassEligibleSQL), and of the earlier pending intents
// of that intent's lane: an earlier one the rule keeps the pass off leaves the later one unread
// too (earlierUnreadIntentSQL).
//
// The event's state is read as a scalar subquery, one probe of events_pkey per row asked: no
// event row (gone) reads null, which counts as published. A not-exists test in its place, inside
// the or, is one the planner may answer from a hashed set of every unpublished event, which it
// builds by reading the whole events table (a parallel seq scan of 300k events in the pass's read).
func intentPassEligibleOf(row string) string {
	return `(
		      ` + row + `.attempt > 1
		      or ` + row + `.event_id is null
		      or coalesce((select e.published_at is not null from events e where e.id = ` + row + `.event_id), true)
		  )`
}

// intentPassEligibleSQL is the pass's eligibility rule over the delivery_intents row named d
// (intentPassEligibleOf), which the pass's read (loadDuePassIntents) and its timer's read
// (nextIntentPass) both ask.
var intentPassEligibleSQL = intentPassEligibleOf("d")

// loadDuePassIntents reads up to batchSize pending delivery_intents for the intent pass, in
// (event_owner, event_seq, event_id) order: every intent past its bound, and the due intents
// eligible for the pass.
//   - the bound (intentPastBoundOf): an intent past its bound (model.IntentBoundSQL) on the
//     database's clock is read whatever its back-off, its event's state, D2's newest rule or the
//     intents ahead of it in its lane, and carries PastBound: the relay settles it failed with no
//     send, and the lane's later intents go on behind it;
//   - an intent left to a live process of a build before release 1 (leftToEarlierBuildOf, read
//     once per pass through Deps.EarlierCommentPosts) is read by neither arm and holds back no
//     lane: that build sends it, and settles it at its bound;
//   - D2's newest rule: skips any other intent while a newer pending intent holds it back
//     (newerPendingIntentOf);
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
// (delivery_intents_pending), the second reading the past-bound rows the first leaves out. Written
// as an or beside the first's not-exists tests, the bound would keep the planner from turning
// them into anti-joins, and each would run again for every pending row.
func (o *Outbox) loadDuePassIntents(ctx context.Context, relayOnly, earlier bool) ([]model.DeliveryIntent, error) {
	eligibility := ""
	if !relayOnly {
		eligibility = `
		      and ` + intentPassEligibleSQL
	}
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		select `+intentSelectColumns+`, past_bound,
		       case when d.post_kind = 'comment' then d.attempt else
		         coalesce((select canonical.attempt from comment_deliveries canonical
		                   where `+model.IntentAttemptSQL("d", "canonical")+`), 0) end
		from (
		    select d.*, false as past_bound
		    from delivery_intents d
		    where d.state = 'pending'
		      and not `+intentPastBoundOf("d")+`
		      and (d.next_attempt_at is null or d.next_attempt_at <= now())
		      and not `+newerPendingIntentSQL+`
		      and not `+leftToEarlierBuildOf("d")+`
		      and not `+earlierUnreadIntentSQL(relayOnly)+eligibility+`
		    union all
		    select d.*, true
		    from delivery_intents d
		    where d.state = 'pending' and `+intentPastBoundOf("d")+`
		      and not `+leftToEarlierBuildOf("d")+`
		) d
		order by coalesce(d.event_owner, ''), coalesce(d.event_seq, 0), coalesce(d.event_id, 0), d.created_at, d.id
		limit $1
	`, batchSize, earlier)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var pastBound bool
		var canonical int
		intent, err := scanIntent(row, &pastBound, &canonical)
		intent.CommentAttempt = canonical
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

// intentPassDue is when the holder's intent pass is next worth running, as nextIntentPass reads
// it: relay, the wait until the back-off of the earliest pending intent the pass can take runs
// out, and adopt, the wait until the earliest attempt an older build left becomes one the
// adoption can take, each at most earlierBuildRecheck while the pass leaves a build before
// release 1 an intent or an attempt of that kind. Each is set only while something waits on it,
// and the pass arms a timer of its own for each, so the pass the adoption's moment starts is the
// one that adopts (intentPasses).
type intentPassDue struct {
	relay    time.Duration
	relaying bool
	adopt    time.Duration
	adopting bool
}

// nextIntentPass reads, in one statement on the database's clock, the moments nothing notifies
// the intent pass of: the earliest back-off of a pending delivery intent the pass can take, the
// earliest attempt an older build left becoming one the adoption can take, which is its sender's
// claim lapsing (nextAdoptableAttemptSQL, R3: the relay finishes once each attempt an old build
// left), and the end of the last live process of a build before release 1, while the pass leaves
// that build an intent or a carried attempt: it caps the relay's and the adoption's wait at
// earlierBuildRecheck then, since no notice comes when that process ends. A pass that failed is
// tried again retry.BaseDelay later and reads none of them.
//
// A back-off already past is no wait at all, and the pass arms retry.BaseDelay for it instead: a
// pass reads those intents and may settle none of them - an attempt another sender holds, a key
// the copy rule holds behind an earlier event - and records no new back-off for either, so a
// pass armed for the moment it just read would run again at once, and again, over the same rows
// until something else moved.
//
// An attempt that is adoptable already is read against pass.at, the database's clock as
// this pass's own adoption began (the zero time where it ran none): one owed after that moment
// is still waiting to be taken - an ordinary pass found it, or its claim lapsed while this
// pass's adoption was reading - and the next pass is armed retry.BaseDelay out to take it; one
// owed before it has been read by that adoption and passed over under the full rule, and
// nothing is armed for it, or every pass would run the adoption again over a row it will never
// take.
//
// The claims' renewal is no part of it: keepIntentClaimsRenewed renews on a ticker of its own,
// and an intent whose claim cannot be renewed - its attempt answered by a reply, settled by a
// delete, or taken by another sender - would be read here as due at once, pass after pass.
func (o *Outbox) nextIntentPass(ctx context.Context, failed bool, pass intentPassState) intentPassDue {
	if failed {
		return intentPassDue{relay: retry.BaseDelay, relaying: true}
	}
	eligibility := ""
	if o.deps.Publisher != nil {
		eligibility = `
			  and ` + intentPassEligibleSQL
	}
	var since *time.Time
	if !pass.at.IsZero() {
		since = &pass.at
	}
	var relayMicros, adoptMicros *int64
	var relayLeft, adoptLeft bool
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `
		select
			(extract(epoch from (
				select min(d.next_attempt_at) from delivery_intents d
				where d.state = 'pending' and d.next_attempt_at is not null
				  and not `+leftToEarlierBuildOf("d")+eligibility+`
			) - now()) * 1000000)::bigint,
			(extract(epoch from (`+nextAdoptableAttemptSQL+`
			) - now()) * 1000000)::bigint,
			exists (select 1 from delivery_intents d where d.state = 'pending' and `+leftToEarlierBuildOf("d")+`),
			exists (
				select 1 from comment_deliveries d
				join comments c on c.id = d.comment_id
				where $2::boolean and d.state = 'pending' and c.moved and d.post_attempt is not null
				  and d.created_at > now() - make_interval(secs => $3)
				  and not `+attemptHasIntentSQL+`
			)
	`, since, pass.earlier, earlierBuildHold.Seconds()).Scan(&relayMicros, &adoptMicros, &relayLeft, &adoptLeft); err != nil {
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
	if adoptMicros != nil {
		due.adopting = true
		if due.adopt = time.Duration(*adoptMicros) * time.Microsecond; due.adopt <= 0 {
			due.adopt = retry.BaseDelay
		}
	}
	if relayLeft && (!due.relaying || due.relay > earlierBuildRecheck) {
		due.relay, due.relaying = earlierBuildRecheck, true
	}
	if adoptLeft && (!due.adopting || due.adopt > earlierBuildRecheck) {
		due.adopt, due.adopting = earlierBuildRecheck, true
	}
	return due
}

// intentPasses runs the intent pass beside the holder's scan, under the same hold, until ctx ends
// or the hold is lost (publish starts it for either loop, and stops it before the hold goes
// back). A pass at once, then one on each wake - a dispatch_delivery_intents notice, every batch
// that got as far as its record, a new LISTEN connection (Outbox.signalIntents) - and one on
// each of its own two timers, armed to the moments nothing notifies it of (nextIntentPass): a
// pending intent's back-off running out, an attempt an older build left becoming one the
// adoption can take, and the end of a build before release 1 that the pass leaves work to. It is
// a goroutine of its own so that a send a listener holds for its window delays no event publish,
// and no scan delays a direct message's or a Retry's relay, which a person's request waits a
// second for (spec R5).
//
// The adoption runs in the pass of this hold's first turn, where what an older build left is
// already there to be found, and in the pass its own timer starts - the moment an attempt
// becomes one it can take, retry.BaseDelay after an ordinary pass read one already waiting, or
// earlierBuildRecheck while it leaves a build before release 1 a carried attempt - and in no
// other. A pass a notice or a batch woke runs it not at all: its read goes over the pending rows
// of both attempt tables and the posts behind them, and a write of this build leaves nothing for
// it to find (relayDueIntents, adoptOldBuildAttempts, nextIntentPass).
//
// A pass whose fence was refused closes lost, which the holder's loop answers by giving the hold
// up (serve, serveRelayOnly).
func (o *Outbox) intentPasses(ctx context.Context, hold *duty.Hold, lost chan<- struct{}) {
	if o.deps.Intents == nil {
		return
	}
	// The pass's own transaction-tracking mark: its reads are no part of the publisher's. Its
	// statements run on the relay's own pool (store.OnRelayPool), the pool each relay the pass
	// calls writes on, so neither the pass's reads nor its adoptions wait behind a request.
	ctx = store.OnRelayPool(poolguard.ForConcurrentWorker(ctx))
	var relayTimer, adoptTimer clock.Timer
	var relayDue, adoptDue <-chan time.Time
	stopTimers := func() {
		if relayTimer != nil {
			relayTimer.Stop()
			relayTimer, relayDue = nil, nil
		}
		if adoptTimer != nil {
			adoptTimer.Stop()
			adoptTimer, adoptDue = nil, nil
		}
	}
	defer stopTimers()
	due, adopt := true, true
	for {
		if due {
			full, failedPass, fenced, pass := o.relayDueIntents(ctx, hold, adopt)
			if ctx.Err() != nil {
				return
			}
			if fenced {
				close(lost)
				return
			}
			// An adoption that took one attempt may have left more behind its batch.
			adopt = pass.took > 0
			due = full || adopt
			stopTimers()
			if due {
				// More is due at once: what it is next due for is read when nothing is, so a
				// pass that read a full batch costs no statement to say so.
				continue
			}
			next := o.nextIntentPass(ctx, failedPass, pass)
			if next.relaying {
				relayTimer = o.clock.NewTimer(next.relay)
				relayDue = relayTimer.C()
				if o.afterIntentPassArmed != nil {
					o.afterIntentPassArmed(next.relay)
				}
			}
			if next.adopting {
				adoptTimer = o.clock.NewTimer(next.adopt)
				adoptDue = adoptTimer.C()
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
		case <-relayDue:
			relayTimer, relayDue = nil, nil
			due = true
		case <-adoptDue:
			adoptTimer, adoptDue = nil, nil
			due, adopt = true, true
		}
	}
}

// serveRelayOnly runs the holder loop when Deps.Publisher == nil (NATS off, plan v9 W4 "No
// NATS"): the intent pass that publish runs beside it is the whole of this hold's work, so this
// loop holds the hold and waits for its end - the process stopping, the hold lost or found
// another's, or the pass's fence refused - and publishes no event. It takes the wakes an event's
// insert gives, which nothing here reads, so that a reading of the holder at rest
// (afterServeWait) is not left behind by a wake nobody took.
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
