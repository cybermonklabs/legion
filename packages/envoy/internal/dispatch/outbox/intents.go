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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// IntentRelay relays one delivery intent (model.DeliveryIntent): it sends the intent's post to its
// addressee through the Envoy listener and settles the intent and its attempt row on the answer.
// fence is the outbox's lock of its publisher hold, which the relay's settle transaction calls
// before it writes, so a process that lost the hold settles nothing. The outbox calls it through
// Deps.Intents; cmd/dispatch passes the API server's relay (api.Background.RelayIntent).
type IntentRelay interface {
	Relay(ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error) (model.IntentOutcome, error)
}

// IntentRelayFunc is a function that is an IntentRelay: its Relay calls it.
type IntentRelayFunc func(ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error) (model.IntentOutcome, error)

// Relay calls f.
func (f IntentRelayFunc) Relay(
	ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	return f(ctx, intent, fence)
}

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

// errIntentFenced reports that the publisher hold was lost when the relay's settle transaction
// tried to fence its write.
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
// pending intent of the same (post_kind, post_id, target, dedupe_id) exists, so this one is held
// behind it. The batch reads it to leave an older attempt out of its event's destinations
// (loadEventIntents), and the pass to skip it (loadDuePassIntents) and to let an earlier intent
// it holds hold back no lane (earlierUnreadIntentSQL); each reads it here so none can come to a
// different answer.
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
// event, and which the relay settles failed with no send where it never tried it
// (model.DeliveryIntent.GivesUpUntried) and tries once more where it did, so an earlier intent
// that can never be sent - one whose event the outbox never publishes - holds its lane back for
// model.IntentMaxRetryAge from its commit and no longer. One that D2's newest rule holds behind a
// newer pending attempt of its own delivery (newerPendingIntentOf) holds back nothing either: it
// waits for that attempt, not for its back-off or its event, and a person's Retry, which comes
// after it in that order, is sent at once beside it.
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
		  )`
}

// intentPastBoundOf is whether the delivery_intents row named row is past the relay's bound: its
// commit lies model.IntentMaxRetryAge or more behind the database's clock, whether or not the
// relay ever tried it. The interval is written from that constant, which the relay's give-up on a
// retried failure reads too (intentShouldRetry in internal/dispatch/api), so the two cannot
// differ.
func intentPastBoundOf(row string) string {
	return `(` + row + `.created_at <= now() - interval '` +
		strconv.FormatInt(int64(model.IntentMaxRetryAge/time.Second), 10) + ` seconds')`
}

// loadEventIntents reads every delivery_intents row associated with the batch's events in one
// query, plus whether a newer pending intent shares the same (post_kind, post_id, target,
// dedupe_id) so D2's newest rule can leave an older attempt out of its event's destinations
// (newerPendingIntentSQL).
// An event's intents map is populated for every event_id that has at least one delivery_intents
// row (pending or settled), so destinations.hasIntents distinguishes new-build events from
// old-build events with no intents.
func loadEventIntents(ctx context.Context, db store.Queryer, eventIDs []int64, found *lookups) error {
	if len(eventIDs) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select `+intentSelectColumns+`,
		       `+newerPendingIntentSQL+` as waiting_on_newer
		from delivery_intents d
		where d.event_id = any($1::bigint[])
		order by d.event_id, d.created_at, d.id
	`, eventIDs)
	if err != nil {
		return fmt.Errorf("load the batch's delivery intents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var waitingOnNewer bool
		intent, err := scanIntent(rows, &waitingOnNewer)
		if err != nil {
			return fmt.Errorf("scan a delivery intent for the batch: %w", err)
		}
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

// relayIntentDestination relays one intent destination inside an event batch (sendChains): it
// checks the hold's deadline first, then relays the intent with turn - its turn on its chain
// (model.SendTurn), nil where no turn applies - in a goroutine (relayWithTurn) answering on a
// buffered channel (as roleForward.forward does). afterIntentSend fires from the fence callback
// (after the listener answered and before the settle writes), and afterIntentSettle once Relay
// returns a settled outcome, before the answer is sent and so before recordBatch runs. Every path
// that runs no Relay releases turn as not sent, so the intents behind it on its chain send
// nothing; a relay its turn stopped (model.ErrSendTurnStopped) made no send, and answers the
// retryable failure an intent that did not settle answers.
func relayIntentDestination(
	ctx context.Context,
	deps Deps,
	hold fence,
	holder uuid.UUID,
	intent model.DeliveryIntent,
	turn *model.SendTurn,
) <-chan error {
	if deps.Intents == nil {
		turn.Release(false)
		return failedAnswer(intentRetryError{text: "delivery intent relay is not configured"})
	}
	if hold != nil && !time.Now().Before(hold.Deadline()) {
		turn.Release(false)
		return failedAnswer(bus.ErrWindowDeadline)
	}
	answer := make(chan error, 1)
	go func() {
		if hold != nil && !time.Now().Before(hold.Deadline()) {
			turn.Release(false)
			answer <- bus.ErrWindowDeadline
			return
		}
		outcome, err := relayWithTurn(ctx, deps, holder, intent, turn)
		if err != nil {
			switch {
			case errors.Is(err, errIntentFenced):
				answer <- bus.ErrWindowDeadline
			case errors.Is(err, model.ErrSendTurnStopped):
				answer <- intentRetryError{text: err.Error()}
			default:
				answer <- err
			}
			return
		}
		if outcome.Settled {
			answer <- nil
			return
		}
		if outcome.Retry {
			answer <- intentRetryError{text: outcome.Error}
			return
		}
		// Another sender holds the attempt's claim after a lapse; retry on back-off without
		// treating it as a NATS failure.
		answer <- intentRetryError{text: "delivery intent attempt is held by another sender"}
	}()
	return answer
}

// relayWithTurn runs deps.Intents.Relay for intent, with the fence of holder's hold (intentFence)
// and, on Relay's context, turn - the intent's turn on its chain or lane (model.SendTurn) - and a
// transaction-tracking mark of its own (poolguard.ForConcurrentWorker), so relays settling side by
// side, on two chains or on one, never trip ErrNestedAcquire. Once Relay returns it releases turn:
// as sent where Relay settled the intent, as not sent otherwise, which stops every turn behind
// it. A relay that sent hands its turn on itself before its settle (api's relayIntent), and this
// release then does nothing; every other turn is released here, a Relay's that returned without
// reaching the API's relay among them - cmd/dispatch's, before the API server registered - whose
// turn would otherwise hold every relay behind it until its context ends. It then fires
// afterIntentSettle, when set, for a settled intent, before its caller answers.
//
// An intent another relay of this outbox runs for now (Deps.relaying) is not relayed a second
// time: this one makes no send, releases turn as not sent and answers the intent unsettled, as a
// relay that finds the attempt's claim another sender's does, so the batch backs its event off
// and the pass stops the lane until that relay has settled the intent.
func relayWithTurn(
	ctx context.Context, deps Deps, holder uuid.UUID, intent model.DeliveryIntent, turn *model.SendTurn,
) (model.IntentOutcome, error) {
	if !deps.relaying.take(intent.ID) {
		turn.Release(false)
		return model.IntentOutcome{}, nil
	}
	defer deps.relaying.release(intent.ID)
	relayCtx := model.WithSendTurn(poolguard.ForConcurrentWorker(ctx), turn)
	outcome, err := deps.Intents.Relay(relayCtx, intent, intentFence(deps, holder, intent))
	settled := err == nil && outcome.Settled
	turn.Release(settled)
	if settled && deps.afterIntentSettle != nil {
		deps.afterIntentSettle(intent)
	}
	return outcome, err
}

// relayingIntents is Deps.relaying: the ids of the delivery intents a relay of this outbox runs
// for now (relayWithTurn). An event's batch and the intent pass each relay intents, and both can
// reach one intent at once: the pass reads an intent past its bound whatever its event's state
// (loadDuePassIntents), while that event's batch relays the same intent. Two relays of one intent
// each re-take its claim (intentClaimHeldHere in internal/dispatch/api), so both send it, and the
// first settle wins: for a message queued for a session the listener has no record of, that can
// be the second publish, which the stream reports as a duplicate with no envelope. The publisher
// hold keeps every other process's outbox from relaying (intentFence), so this set is the one
// place two relays of one intent meet.
type relayingIntents struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// take marks id relaying and reports whether no other relay of this outbox held it. A nil set -
// a batch run with no outbox, as this package's tests run one - takes every id.
func (r *relayingIntents) take(id string) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.ids[id]; held {
		return false
	}
	if r.ids == nil {
		r.ids = map[string]struct{}{}
	}
	r.ids[id] = struct{}{}
	return true
}

// release ends the relay of id that take admitted.
func (r *relayingIntents) release(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.ids, id)
}

// intentFence builds the settle-transaction fence passed to Deps.Intents.Relay: it fires
// afterIntentSend (when set, and only in a transaction the relay runs after a listener call it
// has an answer to, which the relay marks on its context: model.WithIntentSendAnswered) and then
// locks the publisher hold for share (lockPublisherHold). A settle with no send - a deleted
// post, a mention an edit removed, an attempt another sender finished - fires nothing.
func intentFence(deps Deps, holder uuid.UUID, intent model.DeliveryIntent) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if deps.afterIntentSend != nil && model.IntentSendAnswered(ctx) {
			deps.afterIntentSend(intent)
		}
		if holder == uuid.Nil {
			return nil
		}
		mine, err := lockPublisherHold(ctx, tx, holder)
		if err != nil {
			return err
		}
		if !mine {
			return errIntentFenced
		}
		return nil
	}
}

// errIntentCopyWaits is what a copy of an event whose comment has delivery intents answers while
// one of those mentions is still pending for the session that copy is bound for
// (decidePostIntentCopy). Its send makes no call at all: sendChains reads this error as the
// sendState waiting, which settleEvent settles blocked, counting no attempt, and the copy is
// decided again on the next try, when the mention has settled. It is an error of the relay's
// own, never a bus.* sentinel.
var errIntentCopyWaits = intentRetryError{text: "the comment's mention intent is still pending"}

// decidePostIntentCopy evaluates D4's mention rule for a copy of an event whose comment has
// delivery intents, right before that copy is sent on the chain behind its mention intent(s).
// targets are the targets of that event's own intents - the mentions this event carries, and no
// other of the comment, so an edit that adds one decides on that one alone - and sessionID the
// session the copy is bound for. It reads those mentions' attempts as they stand after the
// intent(s) on this chain have settled:
//   - if any attempt of one of them ended sent or queued naming sessionID, returns skip = true
//     (the session already got the comment through the mention);
//   - if one of them is still pending for sessionID - an attempt naming it, or an unpinned
//     attempt of a role target this session may hold (copyWaitsForIntentAttempt) - returns
//     errIntentCopyWaits, so the copy waits for the mention's outcome rather than going under
//     the event's own key;
//   - if the newest attempt of one of them naming sessionID (or a session:<sessionID> target)
//     ended failed, returns dedupeKey = contracts.AgentSendDedupeKey(sessionID, mentionKey) so a
//     host that already holds the mention drops the copy;
//   - otherwise returns skip = false, dedupeKey = "" (the copy goes under the event's own key).
//
// A copy no mention of the event can name reads nothing at all (intentCopyTargets): the read
// takes the pool's one-statement-at-a-time lock, which holds up this batch's other sends and the
// statements of the batches running beside it, and on an issue with N followers all but one or
// two of those reads could match no row.
func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string, targets []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	var attempts []intentCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select d.target,
			       coalesce(m.delivery, d.delivery),
			       d.state,
			       d.session_id is null and d.target like 'role:%',
			       `+model.MentionAbandonedSQL("d")+`
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			where d.comment_id = $1
			  and d.target = any($3)
			  and (`+model.MentionSessionSQL("d")+` = $2
			       or (d.session_id is null and d.target like 'role:%'))
			order by d.target, d.attempt desc
		`, commentID, sessionID, named)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (intentCopyAttempt, error) {
			var read intentCopyAttempt
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.unpinnedRole, &read.abandoned)
		})
		return qErr
	}); err != nil {
		return false, "", err
	}
	// The role reads below are made with no statement lane and no cursor held, and only for a
	// role whose newest attempt is pending: a settled one decides the copy on its own.
	seenNewest := map[string]bool{}
	taken, pending := false, false
	var failedTarget, failedMode string
	for _, read := range attempts {
		if model.DeliveryTaken(read.state) {
			taken = true
		}
		if seenNewest[read.target] {
			continue
		}
		seenNewest[read.target] = true
		switch read.state {
		case model.DeliveryStatePending:
			if copyWaitsForIntentAttempt(ctx, deps, read, sessionID) {
				pending = true
			}
		case model.DeliveryStateFailed:
			if failedTarget == "" || read.target < failedTarget {
				failedTarget, failedMode = read.target, read.mode
			}
		}
	}
	switch {
	case taken:
		return true, "", nil
	case pending:
		return false, "", errIntentCopyWaits
	case failedTarget != "":
		mentionKey := model.CommentMentionIdempotencyKey(commentID, failedTarget, failedMode)
		return false, contracts.AgentSendDedupeKey(sessionID, mentionKey), nil
	}
	return false, "", nil
}

// intentCopyAttempt is one comment_deliveries row the copy decision read: its mention's target
// and mode, the attempt's state, whether it is an attempt of a role target that names no session
// yet, and whether it reads abandoned (model.MentionAbandonedSQL), which bounds the wait on one
// whose role the batch cannot resolve.
type intentCopyAttempt struct {
	target       string
	mode         string
	state        string
	unpinnedRole bool
	abandoned    bool
}

// intentCopyTargets are the targets among targets whose attempts can name sessionID: the
// session's own target, and every role target, whose attempt the relay pins to the holder it
// resolves when it sends. An attempt of session:<Y> only ever names Y - the listener answers the
// session that route names (resolveDeliveryTarget in internal/dispatch/api) - so no other
// session target can decide this copy, and a copy none of them names reads nothing.
func intentCopyTargets(sessionID string, targets []string) []string {
	var named []string
	for _, target := range targets {
		if target == "session:"+sessionID || strings.HasPrefix(target, "role:") {
			named = append(named, target)
		}
	}
	return named
}

// copyWaitsForIntentAttempt is whether a copy bound for sessionID waits for the pending attempt
// read (D4). An attempt that names sessionID, or whose target is session:<sessionID>, is the
// mention on its way to it, and the copy waits for its outcome.
//
// An attempt of a role target that names no session yet is on its way to that role's holder
// alone, which the batch resolves here (resolveRole, the claim store the outbox reads, not the
// listener the relay resolves through): only the holder's copy waits for it. Were every session's
// copy to wait, each comment that mentions a role would cost one extra batch, and a relay whose
// role lookup keeps failing would hold every session's copy - and the owner's later events to
// those sessions - for as long as the intent retries (model.IntentMaxRetryAge, a day).
//
// A role whose holder cannot be read may be held by sessionID, so the copy waits; that wait is
// bounded as the base bounded it, by the attempt reading abandoned
// (model.MentionAbandonedSQL): past it no send is coming for the attempt while it reads so, and
// the copy goes out rather than waiting on a holder nothing can name.
func copyWaitsForIntentAttempt(
	ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string,
) bool {
	if !read.unpinnedRole {
		return true
	}
	resolved, err := resolveRole(ctx, deps, strings.TrimPrefix(read.target, "role:"))
	if err != nil {
		return !read.abandoned
	}
	return resolved.Holder == sessionID
}

// decideIntentCopy evaluates D4's rule for one send of a copy of an event whose comment has
// delivery intents (sendChains), and marks the send decided. It answers skipped or waiting where
// the decision settles the copy itself and no call is made, and unsent where the copy goes out,
// by then carrying the dedupe key the decision gave it (chainSend.intentKey). A copy bound for
// no session at all - a role route with no holder, a topic - is sent under the event's own key.
func decideIntentCopy(ctx context.Context, deps Deps, send *chainSend) (sendState, error) {
	sessionID := ""
	if send.dest.forward != nil {
		sessionID = send.dest.forward.holder
	} else if id, ok := strings.CutPrefix(send.dest.subject, contracts.AgentTopicPrefix); ok {
		sessionID = id
	}
	if sessionID == "" {
		send.intentDecided = true
		return unsent, nil
	}
	skip, key, err := decidePostIntentCopy(ctx, deps, send.dest.postIntentComment, sessionID, send.dest.postIntentTargets)
	switch {
	case errors.Is(err, errIntentCopyWaits):
		return waiting, nil
	case err != nil:
		return unsent, err
	case skip:
		return skipped, nil
	}
	send.intentKey = key
	send.intentDecided = true
	return unsent, nil
}

// renewPendingIntentClaims renews claimed_at on every pending delivery_intent whose claim is due
// for renewal (older than intentClaimRenewEvery) and on its matching comment_deliveries or
// message_deliveries row, to the exact same now() value, in one statement fenced by the
// publisher hold (Decision 1, plan v9 W4). Its caller marks it for the relay's own pool
// (keepIntentClaimsRenewed, store.OnRelayPool), where the relay writes, so it takes no connection
// of the outbox's two and waits behind no request.
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	var mine bool
	err := o.deps.intentStore().Pool.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		stamp as (select now() as at),
		due as (
			select id, post_kind, post_id, target, attempt, claimed_at
			from delivery_intents, hold
			where hold.mine
			  and state = 'pending'
			  and claimed_at is not null
			  and claimed_at < now() - make_interval(secs => $3)
		),
		upd_comments as (
			update comment_deliveries d
			set claimed_at = (select at from stamp)
			from due
			where due.post_kind = 'comment'
			  and d.comment_id = due.post_id
			  and d.target = due.target
			  and d.attempt = due.attempt
			  and d.state = 'pending'
			  and d.claimed_at = due.claimed_at
			returning due.id
		),
		upd_messages as (
			update message_deliveries d
			set claimed_at = (select at from stamp)
			from due
			where due.post_kind in ('message', 'broadcast')
			  and d.message_id = due.post_id
			  and d.attempt = due.attempt
			  and d.state = 'pending'
			  and d.claimed_at = due.claimed_at
			returning due.id
		),
		upd_intents as (
			update delivery_intents i
			set claimed_at = (select at from stamp)
			where i.id in (select id from upd_comments union all select id from upd_messages)
			  and i.state = 'pending'
		)
		select mine from hold
	`, publisherHold, holder, intentClaimRenewEvery.Seconds()).Scan(&mine)
	if err != nil {
		return fmt.Errorf("renew pending delivery intent claims: %w", err)
	}
	return nil
}

// keepIntentClaimsRenewed renews pending intent claims every intentClaimRenewEvery
// (model.DeliveryClaimLapse / 6) while this process holds the publisher hold, so a claim is
// never older than two of those ticks - a third of the lapse, as Decision 1 asks - whatever a
// slow send or a long batch is doing meanwhile. It renews on a ticker of its own, and the intent
// pass renews none: a pass waiting on a listener's window would let them lapse. Its statements
// run on the relay's own pool (store.OnRelayPool), where the relay writes, so a renewal waits
// for no request's connection.
func (o *Outbox) keepIntentClaimsRenewed(ctx context.Context, hold *duty.Hold) {
	if o.deps.Intents == nil {
		return
	}
	workerCtx := store.OnRelayPool(poolguard.ForConcurrentWorker(ctx))
	ticker := time.NewTicker(intentClaimRenewEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hold.Lost():
			return
		case <-ticker.C:
			if o.pastDeadline(hold) {
				return
			}
			if err := o.renewPendingIntentClaims(workerCtx, o.instance); err != nil && ctx.Err() == nil {
				slog.Error("dispatch outbox: background renew delivery intent claims", "instance", o.instance, "error", err)
			}
		}
	}
}

// owedAttempt is one pending attempt a build before the delivery intents left with no intent of
// its own, as readOwedAttempts reads it: everything the intent it owes is written from. mode is
// the mention's own mode, which keys every send of a mention (empty for a message), and
// eventOwner is the ordering owner key of the post's event, "" where that event names no owner
// or was not found (an ownerless event's intents are ordered under agent:<addressee>, as the
// writers order them).
type owedAttempt struct {
	postKind      string
	postID        string
	target        string
	attempt       int
	delivery      string
	mode          string
	connectedOnly bool
	eventID       *int64
	eventSeq      *int64
	eventOwner    *string
}

// intent is the delivery_intents row the attempt owes: its post, target and attempt, the
// addressee and reason its target and kind name, and the dedupe id every send of it goes under
// at the base - the mention's one key (model.CommentMentionIdempotencyKey) or the message's id
// and the attempt's mode - so a send an older build already made is a repeat the recipient's
// host drops (plan v9, D2).
func (a owedAttempt) intent() (model.DeliveryIntent, error) {
	route, err := model.ParseRoute(a.target)
	if err != nil {
		return model.DeliveryIntent{}, fmt.Errorf("the attempt's target %q is no route: %w", a.target, err)
	}
	owner := ""
	if a.eventOwner != nil {
		owner = *a.eventOwner
	} else if a.eventID != nil {
		// The post's event names no owner of its own - a direct message's, a broadcast copy's -
		// and its intents are ordered under their addressee, as a writer of one orders them
		// (messageEventOwnerKey in internal/dispatch/api).
		owner = "agent:" + route.ID
	}
	intent := model.DeliveryIntent{
		PostKind: a.postKind, PostID: a.postID, Target: a.target, Attempt: a.attempt,
		EventID: a.eventID, EventOwner: owner, Addressee: route.ID,
		Delivery: a.delivery, ConnectedOnly: a.connectedOnly,
		DedupeID: model.MessageIdempotencyKey(a.postID, a.delivery),
	}
	if a.eventSeq != nil {
		intent.EventSeq = *a.eventSeq
	}
	switch a.postKind {
	case model.IntentPostComment:
		intent.Reason, intent.DedupeID = model.IntentReasonMention,
			model.CommentMentionIdempotencyKey(a.postID, a.target, a.mode)
	case model.IntentPostBroadcast:
		intent.Reason = model.IntentReasonBroadcast
	default:
		intent.Reason = model.IntentReasonDirect
	}
	return intent, nil
}

// adoptOldBuildAttempts gives an intent to each pending attempt a build before the delivery
// intents left behind, so that the relay finishes it (dispatch://INFRA-7343, R3; plan v9, W6).
// It is the first step of the passes that run it - the hold's first pass, and the pass the
// adoption's own timer starts once an attempt has become one it can take (intentPasses,
// nextAdoptableAttemptSQL) - and the attempts it adopts are read as due by that same pass. An
// ordinary pass, one a notice or a batch woke, does not run it: it would find nothing, and its
// read goes over the pending rows of both attempt tables.
//
// An attempt is adopted when the sweep of the build before this one would have sent it - owed
// (model.OwedMentionAttemptSQL for a mention, owedMessageAttemptSQL for a message or a broadcast
// copy: pending, its claim lapsed, opened more than a lease and less than the duplicate window
// ago, with no later attempt standing in its place) - and it has no delivery_intents row of its
// own. An attempt that sweep would settle rather than send is left to the settle passes that
// stayed with it (resumeOwedDeliveries in internal/dispatch/api): a mention its comment no
// longer holds, one whose document is gone, and one a later attempt superseded, which is no
// longer the attempt that stands.
//
// Each adoption is one statement, fenced by the publisher hold as every write of this pass is:
// it claims the attempt row and writes the intent under that same claim, so an older build's
// sweep, Retry and keyed repeat read the attempt as held from the moment it is adopted
// (Decision 1), and does neither where the hold is no longer this process's. It reports
// lost = true then, and the pass gives the hold up.
//
// It answers what it did (adoptionPass): the database's clock as it began, which the pass's own
// timer counts from, and how many attempts it took.
func (o *Outbox) adoptOldBuildAttempts(ctx context.Context, hold fence) (done adoptionPass, lost bool, err error) {
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `select now()`).Scan(&done.at); err != nil {
		return done, false, fmt.Errorf("read the database's clock for the adoption: %w", err)
	}
	owed, err := o.readOwedAttempts(ctx)
	if err != nil || len(owed) == 0 {
		return done, false, err
	}
	for _, attempt := range owed {
		if ctx.Err() != nil {
			return done, false, nil
		}
		if o.pastDeadline(hold) {
			return done, true, nil
		}
		intent, err := attempt.intent()
		if err != nil {
			// A target no route parses is no attempt the relay could send either; it is left to
			// the settle passes rather than failing the pass for every other attempt.
			slog.Error("dispatch outbox: adopt an old build's delivery attempt",
				"instance", o.instance, "post", attempt.postID, "attempt", attempt.attempt, "error", err)
			continue
		}
		mine, took, err := o.adoptAttempt(ctx, intent)
		if err != nil {
			return done, false, err
		}
		if !mine {
			return done, true, nil
		}
		if took {
			done.took++
		}
	}
	return done, false, nil
}

// adoptionPass is what one pass's adoption did: at, the database's clock as it began, before it
// read what an older build left, and took, how many attempts it adopted. A pass that did not run
// the adoption leaves at zero, which nextIntentPass reads as "every attempt waiting for it is
// still waiting".
type adoptionPass struct {
	at   time.Time
	took int
}

// readOwedAttempts reads, oldest first, up to batchSize of the pending attempts an older build
// left with no delivery intent: the owed mention attempts and the owed message and broadcast
// copy attempts in one statement, each with the post's own event where there is one
// (events_comment_created_id and events_message_state serve those two reads). In the common
// case - every attempt of this build carrying the intent its write committed - it reads nothing,
// and it is the one statement the adoption costs, which the passes that adopt pay and no other.
func (o *Outbox) readOwedAttempts(ctx context.Context) ([]owedAttempt, error) {
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		(
			select 'comment', d.comment_id::text, d.target, d.attempt, d.delivery, m.delivery,
			       false, ev.id, ev.seq, ev.owner, d.created_at
			from comment_deliveries d
			join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			join comments c on c.id = d.comment_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type = 'comment.created' and e.payload ->> 'id' = d.comment_id::text
				order by e.id
				limit 1
			) ev on true
			where d.state = 'pending'
			  and `+model.OwedMentionAttemptSQL("d")+`
			  and (
			      c.issue_key is not null
			      or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
			  )
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind = 'comment' and i.post_id = d.comment_id
			        and i.target = d.target and i.attempt = d.attempt
			  )
			order by d.created_at
			limit $2
		)
		union all
		(
			select case when m.broadcast_id is null then 'message' else 'broadcast' end,
			       m.id::text, m.target, d.attempt, d.delivery, '',
			       `+model.ConnectedOnlySQL+`, ev.id, ev.seq, ev.owner, d.created_at
			from message_deliveries d
			join messages m on m.id = d.message_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type in ('message.created', 'message.answered') and e.payload ->> 'id' = m.id::text
				order by e.id
				limit 1
			) ev on true
			where m.target is not null
			  and `+owedMessageAttemptSQL+`
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind in ('message', 'broadcast') and i.post_id = m.id and i.attempt = d.attempt
			  )
			order by d.created_at
			limit $2
		)
		order by 11
		limit $2
	`, contracts.DeliveryDuplicateWindow.Seconds(), batchSize)
	if err != nil {
		return nil, fmt.Errorf("read the delivery attempts an older build left: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedAttempt, error) {
		var owed owedAttempt
		var created time.Time
		err := row.Scan(&owed.postKind, &owed.postID, &owed.target, &owed.attempt, &owed.delivery, &owed.mode,
			&owed.connectedOnly, &owed.eventID, &owed.eventSeq, &owed.eventOwner, &created)
		return owed, err
	})
}

// intentEventOwnerSQL is the ordering owner key of the event read as e, as the delivery writers
// write it on an intent (commentEventOwnerKey and messageEventOwnerKey in internal/dispatch/api):
// issue:<key> for an issue's posts and artifact:<id> for a project document's comments. An event
// with neither - a direct message's, a broadcast copy's - answers null, and its intent is
// ordered under its addressee instead (owedAttempt.intent).
const intentEventOwnerSQL = `case
			when e.issue_key is not null then 'issue:' || e.issue_key
			when e.artifact_id is not null then 'artifact:' || e.artifact_id::text
		end as owner`

// owedMessageAttemptSQL is what an owed attempt of a targeted message is, read as d, with $1
// contracts.DeliveryDuplicateWindow in seconds: model.OwedMessageAttemptSQL, the one spelling
// the delivery sweep of the build before this one reads it by too - its message's latest
// attempt, pending, no sender holding it, opened more than model.DeliveryClaimLapse ago and
// less than the duplicate window ago.
var owedMessageAttemptSQL = model.OwedMessageAttemptSQL("d", "$1")

// adoptAttempt writes one adopted intent and the claim it is held under, in one statement fenced
// by the publisher hold: the attempt row's claim is moved to this process's now() and the intent
// is inserted carrying that same claim, so the attempt and its intent never differ (Decision 1)
// and every sender of an older build reads the attempt as held. It writes nothing when the
// attempt is no longer owed, when another pass adopted it first, or when the hold is no longer
// this process's, which mine = false reports; took says whether this call wrote the intent.
func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent) (mine, took bool, err error) {
	where, claimed := `d.comment_id = $4 and d.target = $5 and d.attempt = $6`, `comment_deliveries`
	if intent.PostKind != model.IntentPostComment {
		where, claimed = `d.message_id = $4 and d.attempt = $6`, `message_deliveries`
	}
	var adopted bool
	err = o.deps.intentStore().Pool.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		claim as (
			update `+claimed+` d
			set claimed_at = now()
			where `+where+`
			  and d.state = 'pending'
			  and `+model.DeliveryClaimFreeRowSQL("d")+`
			  and (select mine from hold)
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind = $3 and i.post_id = $4 and i.target = $5 and i.attempt = $6
			  )
			returning d.claimed_at
		),
		adopted as (
			insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
			select $3, $4, $5, $6, $7, nullif($8::text, ''), $9, $10, $11, $12, $13, $14, claim.claimed_at
			from claim
			on conflict (post_kind, post_id, target, attempt) do nothing
			returning 1
		)
		select (select mine from hold), exists (select 1 from adopted)
	`,
		publisherHold, o.instance,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt,
		intent.EventID, intent.EventOwner, intent.EventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID,
	).Scan(&mine, &adopted)
	if err != nil {
		return false, false, fmt.Errorf("adopt the delivery attempt %s %s/%d an older build left: %w",
			intent.PostKind, intent.PostID, intent.Attempt, err)
	}
	if adopted {
		slog.Info("dispatch outbox: adopted a delivery attempt an older build left",
			"instance", o.instance, "post_kind", intent.PostKind, "post", intent.PostID,
			"target", intent.Target, "attempt", intent.Attempt)
	}
	return mine, adopted, nil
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
//     (model.IntentMaxRetryAge from its commit), which holds nothing back: the relay settles one
//     it never tried failed with no send, and tries one it did try once more.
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
// publisher hold was lost or its deadline passed) and adoption, what this pass's adoption did
// (adoptionPass, the zero value where it did not run).
func (o *Outbox) relayDueIntents(
	ctx context.Context, hold fence, adopt bool,
) (full, failed, fenced bool, adoption adoptionPass) {
	if o.deps.Intents == nil || ctx.Err() != nil {
		return false, false, false, adoption
	}
	if o.pastDeadline(hold) {
		return false, false, true, adoption
	}

	if adopt {
		done, lost, err := o.adoptOldBuildAttempts(ctx, hold)
		adoption = done
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: adopt old-build delivery attempts", "instance", o.instance, "error", err)
			}
			return false, true, false, adoption
		}
		if lost {
			return false, false, true, adoption
		}
	}

	relayOnly := o.deps.Publisher == nil
	intents, err := o.loadDuePassIntents(ctx, relayOnly)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read due delivery intents", "instance", o.instance, "error", err)
		}
		return false, true, false, adoption
	}
	if len(intents) == 0 {
		return false, false, false, adoption
	}

	// One resolution of the roles this pass's intents name, which their destination keys and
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
		return false, failed, true, adoption
	}
	// A pass that filled its batch, or settled an intent that may free an older one of the same
	// dedupe_id (D2) or the rest of its lane, is due again at once.
	return len(intents) >= batchSize || settledAny, failed, false, adoption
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
// that intent is past its bound. An intent past its bound that the relay never tried
// (model.DeliveryIntent.GivesUpUntried) is launched without the copy rule's read, since the relay
// settles it failed with no send, and its turn, released as sent, lets the lane's later intents go
// on behind it; one past its bound that the relay did try is tried once more as any other intent
// is, under the copy rule. An intent already relaying behind one that did not settle is stopped by
// its turn before its send and leaves its intent pending, with no try counted. The answers are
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
			// which writes nothing the rule reads. An intent the relay gives up untried sends
			// nothing, so the rule, which orders sends, does not hold it.
			if !relayOnly && intent.EventID != nil && !intent.GivesUpUntried() {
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
//   - the bound (intentPastBoundOf): an intent whose commit lies model.IntentMaxRetryAge or more
//     behind the database's clock is read whatever its back-off, its event's state, D2's newest
//     rule or the intents ahead of it in its lane, and carries PastBound: the relay settles one it
//     never tried failed with no send (model.DeliveryIntent.GivesUpUntried) and tries one it did
//     try once more, and the lane's later intents go on behind it;
//   - D2's newest rule: skips any other intent while a newer pending intent of the same
//     (post_kind, post_id, target, dedupe_id) exists;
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

// adoptableAtSQL is when a pending attempt named d stops being its opener's and becomes one the
// adoption can take: a lease after the later of its creation and its sender's claim, the moment
// model.OwedMentionAttemptSQL and owedMessageAttemptSQL first hold of it.
var adoptableAtSQL = `greatest(d.created_at, coalesce(d.claimed_at, d.created_at)) + ` +
	model.DeliveryClaimLapseInterval

// nextAdoptableAttemptSQL reads the earliest moment a pending attempt that holds no delivery
// intent of its own becomes one the adoption can take (adoptableAtSQL). An attempt with no
// intent is the one shape a build before the delivery intents leaves, since every writer of this
// build commits an attempt and its intent in the one transaction (Decision 1), so this is a read
// of what an older build left and of nothing else.
//
// It is the pass's own timer and no part of what the adoption judges: the adoption reads the
// full rule when it runs (readOwedAttempts), so an attempt this read names that the rule passes
// over - a mention its comment no longer holds, a message a later attempt stands for - costs
// one pass of the adoption and no more.
//
// Its moment may be in the past, and $1 is what tells a moment worth arming for from one that is
// not: the database's clock as the asking pass's own adoption began, or null where that pass ran
// no adoption. An attempt owed before that clock is one the adoption has read and passed over
// under its full rule, and arming for it would run the adoption again over a row it will never
// take; one owed after it - an ordinary pass's find, or an attempt whose claim lapsed while the
// adoption of this very pass was reading - is still waiting to be taken. Each table is read
// through its partial index of the pending rows (comment_deliveries_pending and
// message_deliveries_pending, migration 0138), so the read is over the deliveries in flight
// rather than over either table, and each row is answered by one probe of
// delivery_intents_attempt.
var nextAdoptableAttemptSQL = `
			select min(owed) from (
				(
					select ` + adoptableAtSQL + ` as owed
					from comment_deliveries d
					where d.state = 'pending'
					  and not exists (
					      select 1 from delivery_intents i
					      where i.post_kind = 'comment' and i.post_id = d.comment_id
					        and i.target = d.target and i.attempt = d.attempt
					  )
				)
				union all
				(
					select ` + adoptableAtSQL + ` as owed
					from message_deliveries d
					where d.state = 'pending'
					  and not exists (
					      select 1 from delivery_intents i
					      where i.post_kind in ('message', 'broadcast') and i.post_id = d.message_id
					        and i.attempt = d.attempt
					  )
				)
			) adoptable
			where $1::timestamptz is null or owed > $1`

// intentPassDue is when the holder's intent pass is next worth running, as nextIntentPass reads
// it: relay, the wait until the back-off of the earliest pending intent the pass can take runs
// out, and adopt, the wait until the earliest attempt an older build left becomes one the
// adoption can take. Each is set only while something waits on it, and the pass arms a timer of
// its own for each, so the pass the adoption's moment starts is the one that adopts
// (intentPasses).
type intentPassDue struct {
	relay    time.Duration
	relaying bool
	adopt    time.Duration
	adopting bool
}

// nextIntentPass reads, in one statement on the database's clock, the two moments nothing
// notifies the intent pass of: the earliest back-off of a pending delivery intent the pass can
// take, and the earliest attempt an older build left becoming one the adoption can take, which
// is its sender's claim lapsing (nextAdoptableAttemptSQL, R3: the relay finishes once each
// attempt an old build left). A pass that failed is tried again retry.BaseDelay later and reads
// neither.
//
// A back-off already past is no wait at all, and the pass arms retry.BaseDelay for it instead: a
// pass reads those intents and may settle none of them - an attempt another sender holds, a key
// the copy rule holds behind an earlier event - and records no new back-off for either, so a
// pass armed for the moment it just read would run again at once, and again, over the same rows
// until something else moved.
//
// An attempt that is adoptable already is read against adoptedSince, the database's clock as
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
func (o *Outbox) nextIntentPass(ctx context.Context, failed bool, adoptedSince time.Time) intentPassDue {
	if failed {
		return intentPassDue{relay: retry.BaseDelay, relaying: true}
	}
	eligibility := ""
	if o.deps.Publisher != nil {
		eligibility = `
			  and ` + intentPassEligibleSQL
	}
	var since *time.Time
	if !adoptedSince.IsZero() {
		since = &adoptedSince
	}
	var relayMicros, adoptMicros *int64
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `
		select
			(extract(epoch from (
				select min(d.next_attempt_at) from delivery_intents d
				where d.state = 'pending' and d.next_attempt_at is not null`+eligibility+`
			) - now()) * 1000000)::bigint,
			(extract(epoch from (`+nextAdoptableAttemptSQL+`
			) - now()) * 1000000)::bigint
	`, since).Scan(&relayMicros, &adoptMicros); err != nil {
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
	return due
}

// intentPasses runs the intent pass beside the holder's scan, under the same hold, until ctx ends
// or the hold is lost (publish starts it for either loop, and stops it before the hold goes
// back). A pass at once, then one on each wake - a dispatch_delivery_intents notice, every batch
// that got as far as its record, a new LISTEN connection (Outbox.signalIntents) - and one on
// each of its own two timers, armed to the moments nothing notifies it of (nextIntentPass): a
// pending intent's back-off running out, and an attempt an older build left becoming one the
// adoption can take. It is a goroutine of its own so that a send a listener holds for its window
// delays no event publish, and no scan delays a direct message's or a Retry's relay, which a
// person's request waits a second for (spec R5).
//
// The adoption runs in the pass of this hold's first turn, where what an older build left is
// already there to be found, and in the pass its own timer starts - the moment an attempt
// becomes one it can take, or retry.BaseDelay after an ordinary pass read one already waiting -
// and in no other. A pass a notice or a batch woke runs it not at all: its read goes over the
// pending rows of both attempt tables and the posts behind them, and a write of this build
// leaves nothing for it to find (relayDueIntents, adoptOldBuildAttempts, nextIntentPass).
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
			due = false
			full, failedPass, fenced, adoption := o.relayDueIntents(ctx, hold, adopt)
			if ctx.Err() != nil {
				return
			}
			if fenced {
				close(lost)
				return
			}
			// An adoption that took one attempt may have left more behind its batch.
			adopt = adoption.took > 0
			due = full || adopt
			stopTimers()
			if due {
				// More is due at once: what it is next due for is read when nothing is, so a
				// pass that read a full batch costs no statement to say so.
				continue
			}
			next := o.nextIntentPass(ctx, failedPass, adoption.at)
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
