package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

// intentClaimRenewEvery is how often the holder renews the claims of pending delivery intents
// (Decision 1, plan v9 W4: at least every model.DeliveryClaimLapse / 3).
const intentClaimRenewEvery = model.DeliveryClaimLapse / 3

// intentRetryError wraps a retryable intent failure so sendChains treats it as an ordinary
// destination failure (never a bus.* sentinel, which would probe NATS, resend a stand-in or give
// up the hold).
type intentRetryError struct {
	text string
}

func (e intentRetryError) Error() string { return e.text }

// intentFencedError reports that the publisher hold was lost when the relay's settle transaction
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

// intentSelectColumns are the delivery_intents columns scanned by scanIntentRow.
const intentSelectColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, last_error, created_at, settled_at`

func scanIntentRow(row pgx.CollectableRow) (model.DeliveryIntent, error) {
	var intent model.DeliveryIntent
	err := row.Scan(
		&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
		&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery,
		&intent.ConnectedOnly, &intent.DedupeID, &intent.State, &intent.AttemptCount,
		&intent.NextAttemptAt, &intent.ClaimedAt, &intent.LastError, &intent.CreatedAt, &intent.SettledAt,
	)
	return intent, err
}

// loadEventIntents reads every delivery_intents row associated with the batch's events in one
// query, plus whether a newer pending intent shares the same (post_kind, post_id, target,
// dedupe_id) so D2's newest rule can leave an older attempt out of its event's destinations.
// An event's intents map is populated for every event_id that has at least one delivery_intents
// row (pending or settled), so eventHasIntents distinguishes new-build events from old-build
// events with no intents.
func loadEventIntents(ctx context.Context, db queryer, eventIDs []int64, found *lookups) error {
	if len(eventIDs) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select `+intentSelectColumns+`,
		       exists (
		           select 1 from delivery_intents newer
		           where newer.post_kind = d.post_kind
		             and newer.post_id = d.post_id
		             and newer.target = d.target
		             and newer.dedupe_id = d.dedupe_id
		             and newer.state = 'pending'
		             and newer.attempt > d.attempt
		       ) as waiting_on_newer
		from delivery_intents d
		where d.event_id = any($1::bigint[])
		order by d.event_id, d.created_at, d.id
	`, eventIDs)
	if err != nil {
		return fmt.Errorf("load the batch's delivery intents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var intent model.DeliveryIntent
		var waitingOnNewer bool
		if err := rows.Scan(
			&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
			&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery,
			&intent.ConnectedOnly, &intent.DedupeID, &intent.State, &intent.AttemptCount,
			&intent.NextAttemptAt, &intent.ClaimedAt, &intent.LastError, &intent.CreatedAt, &intent.SettledAt,
			&waitingOnNewer,
		); err != nil {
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
// checks the hold's deadline first, runs Deps.Intents.Relay in a goroutine answering on a
// buffered channel (as roleForward.forward does), invokes afterIntentSend from the fence callback
// (after the listener answered and before the settle writes), and invokes afterIntentSettle once
// Relay returns a settled outcome and before recordBatch runs.
func relayIntentDestination(
	ctx context.Context,
	deps Deps,
	hold fence,
	holder uuid.UUID,
	intent model.DeliveryIntent,
) <-chan error {
	answer := make(chan error, 1)
	if deps.Intents == nil {
		answer <- intentRetryError{text: "delivery intent relay is not configured"}
		return answer
	}
	if hold != nil && !time.Now().Before(hold.Deadline()) {
		answer <- bus.ErrWindowDeadline
		return answer
	}
	go func() {
		if hold != nil && !time.Now().Before(hold.Deadline()) {
			answer <- bus.ErrWindowDeadline
			return
		}
		// Give each concurrent intent goroutine its own transaction-tracking mark so two intents
		// settling on different chains in the same batch never trip ErrNestedAcquire.
		workerCtx := store.ForConcurrentWorker(ctx)
		outcome, err := deps.Intents.Relay(workerCtx, intent, intentFence(deps, holder, intent))
		if err != nil {
			if errors.Is(err, errIntentFenced) {
				answer <- bus.ErrWindowDeadline
				return
			}
			answer <- err
			return
		}
		if outcome.Settled {
			if deps.afterIntentSettle != nil {
				deps.afterIntentSettle(intent)
			}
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

// intentFence builds the settle-transaction fence passed to Deps.Intents.Relay: it fires
// afterIntentSend (when set, once the listener has answered and before the settle locks the hold
// or writes) and then locks the publisher hold for share (lockPublisherHold).
func intentFence(deps Deps, holder uuid.UUID, intent model.DeliveryIntent) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if deps.afterIntentSend != nil {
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

// decidePostIntentCopy evaluates D4's mention rule for a copy of an event whose comment has
// delivery intents, right before that copy is sent on the chain behind its mention intent(s).
// It reads the comment's mention attempts as they stand after the intent(s) on this chain have
// settled:
//   - if any attempt of a mention of commentID ended sent or queued naming sessionID, returns
//     skip = true (the session already got the comment through the mention);
//   - if the newest attempt of a mention of commentID naming sessionID (or a session:<sessionID>
//     target) ended failed, returns dedupeKey = contracts.AgentSendDedupeKey(sessionID, mentionKey)
//     so a host that already holds the mention drops the copy;
//   - otherwise returns skip = false, dedupeKey = "" (the copy goes under the event's own key).
func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string,
) (skip bool, dedupeKey string, err error) {
	var rows pgx.Rows
	err = deps.lanes.statement(func() error {
		var qErr error
		rows, qErr = deps.Store.Pool.Query(ctx, `
			select d.target,
			       coalesce(m.delivery, d.delivery),
			       d.state,
			       d.attempt
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			where d.comment_id = $1
			  and (d.session_id = $2 or (d.session_id is null and d.target = 'session:' || $2))
			order by d.target, d.attempt desc
		`, commentID, sessionID)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		seenNewest := map[string]bool{}
		var failedTarget, failedMode string
		for rows.Next() {
			var target, mode, state string
			var attempt int
			if scanErr := rows.Scan(&target, &mode, &state, &attempt); scanErr != nil {
				return scanErr
			}
			if model.DeliveryTaken(state) {
				skip = true
				return nil
			}
			if !seenNewest[target] {
				seenNewest[target] = true
				if state == model.DeliveryStateFailed && (failedTarget == "" || target < failedTarget) {
					failedTarget, failedMode = target, mode
				}
			}
		}
		if rows.Err() != nil {
			return rows.Err()
		}
		if failedTarget != "" {
			mentionKey := model.CommentMentionIdempotencyKey(commentID, failedTarget, failedMode)
			dedupeKey = contracts.AgentSendDedupeKey(sessionID, mentionKey)
		}
		return nil
	})
	return skip, dedupeKey, err
}

// renewPendingIntentClaims renews claimed_at on every pending delivery_intent whose claim is due
// for renewal (older than intentClaimRenewEvery) and on its matching comment_deliveries or
// message_deliveries row, to the exact same now() value, in one statement fenced by the
// publisher hold (Decision 1, plan v9 W4).
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) (fenced bool, err error) {
	var mine bool
	err = o.deps.Store.Pool.QueryRow(ctx, `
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
		return false, fmt.Errorf("renew pending delivery intent claims: %w", err)
	}
	return !mine, nil
}

// keepIntentClaimsRenewed periodically renews pending intent claims while this process holds the
// publisher hold, so an intent whose send is slow or held at the listener still keeps its claim
// alive across model.DeliveryClaimLapse without waiting for the current batch to finish.
func (o *Outbox) keepIntentClaimsRenewed(ctx context.Context, hold *duty.Hold) {
	if o.deps.Intents == nil {
		return
	}
	workerCtx := store.ForConcurrentWorker(ctx)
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
			if _, err := o.renewPendingIntentClaims(workerCtx, o.instance); err != nil && ctx.Err() == nil {
				slog.Error("dispatch outbox: background renew delivery intent claims", "instance", o.instance, "error", err)
			}
		}
	}
}

// adoptOldBuildAttempts is the W6 hook in the intent pass (plan v9 W4 step 2): W6 replaces this
// no-op with adoption of pending attempts an older build left behind without a delivery_intents
// row.
func (o *Outbox) adoptOldBuildAttempts(_ context.Context, _ fence) (bool, error) {
	return false, nil
}

// relayDueIntents is the holder's intent pass (plan v9 W4), run after each scan (and on each
// dispatch_delivery_intents notice), and as the sole pass in the relay-only loop when
// Deps.Publisher == nil:
//  1. Renews the claims of pending intents (renewPendingIntentClaims).
//  2. Runs the W6 adoption hook (adoptOldBuildAttempts).
//  3. Relays each pending, due intent that is not its event's to send — or every pending, due
//     intent when relayOnly (Deps.Publisher == nil) — in (event_owner, event_seq, event_id) order,
//     one at a time per destination key, applying D2's newest rule and (when !relayOnly) the copy
//     rule (copyrule.Holder).
//
// Returns full (more intents may be due immediately), failed (a database read or relay error
// occurred), fenced (the publisher hold was lost or its deadline passed).
func (o *Outbox) relayDueIntents(ctx context.Context, hold fence) (full, failed, fenced bool) {
	if o.deps.Intents == nil {
		return false, false, false
	}
	if ctx.Err() != nil {
		return false, false, false
	}
	if o.pastDeadline(hold) {
		return false, false, true
	}

	if lost, err := o.renewPendingIntentClaims(ctx, o.instance); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: renew delivery intent claims", "instance", o.instance, "error", err)
		}
		return false, true, false
	} else if lost {
		return false, false, true
	}

	if lost, err := o.adoptOldBuildAttempts(ctx, hold); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: adopt old-build delivery attempts", "instance", o.instance, "error", err)
		}
		return false, true, false
	} else if lost {
		return false, false, true
	}

	relayOnly := o.deps.Publisher == nil
	intents, err := o.loadDuePassIntents(ctx, relayOnly)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read due delivery intents", "instance", o.instance, "error", err)
		}
		return false, true, false
	}
	if len(intents) == 0 {
		return false, false, false
	}

	// Resolve role holders once for any role intents in this pass, so destination keys and
	// copy-rule checks share one resolution.
	roleHolders := o.resolveIntentPassRoles(ctx, intents)

	// Walk in (event_owner, event_seq, event_id) order; a key that fails or is held by the copy
	// rule holds back later intents of the same (owner, key) in this pass without holding back
	// unrelated keys.
	blockedKey := map[string]bool{}
	settledAny := false
	for _, intent := range intents {
		if ctx.Err() != nil {
			return false, false, false
		}
		if o.pastDeadline(hold) {
			return false, false, true
		}
		holder := ""
		if role := intentRole(intent); role != "" {
			holder = roleHolders[role]
		}
		key := intentKey(intent, holder)
		laneKey := intent.EventOwner + "\x00" + key
		if blockedKey[laneKey] {
			continue
		}

		// Apply the copy rule when an outbox publishes events (not in relay-only mode) and the
		// intent names an event: wait while an earlier unpublished event of its owner still owes
		// this key.
		if !relayOnly && intent.EventID != nil {
			var holds func(context.Context, string) bool
			if sessionID, ok := strings.CutPrefix(key, contracts.AgentTopicPrefix); ok {
				holds = func(ctx context.Context, role string) bool {
					res, rErr := resolveRole(ctx, o.deps, role)
					if rErr != nil {
						return true
					}
					return res.Holder == sessionID
				}
			}
			by, err := copyrule.Holder(ctx, o.deps.Store.Pool, *intent.EventID, key, holds)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("dispatch outbox: read copy rule for delivery intent",
						"instance", o.instance, "intent_id", intent.ID, "error", err)
				}
				failed = true
				blockedKey[laneKey] = true
				continue
			}
			if by != nil {
				blockedKey[laneKey] = true
				continue
			}
		}

		passDeps := o.deps
		passDeps.afterIntentSend = o.afterIntentSend
		passDeps.afterIntentSettle = o.afterIntentSettle
		outcome, err := o.deps.Intents.Relay(ctx, intent, intentFence(passDeps, o.instance, intent))
		if err != nil {
			if errors.Is(err, errIntentFenced) {
				return false, false, true
			}
			if ctx.Err() == nil {
				slog.Error("dispatch outbox: relay delivery intent",
					"instance", o.instance, "intent_id", intent.ID, "error", err)
			}
			failed = true
			blockedKey[laneKey] = true
			continue
		}
		if outcome.Settled {
			if o.afterIntentSettle != nil {
				o.afterIntentSettle(intent)
			}
			settledAny = true
			continue
		}
		// Retryable failure or held by another sender: hold this (owner, key) for the rest of
		// this pass; next_attempt_at was already recorded by Relay (for Retry) or will be tried
		// again on the next wake.
		if outcome.Retry {
			blockedKey[laneKey] = true
		} else {
			// Held by another sender: back off briefly by leaving blocked for this pass.
			blockedKey[laneKey] = true
		}
	}

	// If this pass filled its batch or settled an intent that may unblock an older intent sharing
	// its dedupe_id (D2), signal full so the holder runs another pass right away when due.
	return len(intents) >= batchSize || settledAny, failed, false
}

// loadDuePassIntents reads up to batchSize pending, due delivery_intents eligible for the intent
// pass, in (event_owner, event_seq, event_id) order:
//   - D2's newest rule: skips any intent while a newer pending intent of the same (post_kind,
//     post_id, target, dedupe_id) exists;
//   - when relayOnly is true (Deps.Publisher == nil): every pending, due intent whatever its
//     event's state;
//   - when relayOnly is false: every pending, due intent that is NOT an unpublished event's
//     attempt-1 intent (so: every Retry intent with attempt > 1 whatever its event's state, every
//     adopted intent with event_id is null, and every intent whose event is already published or
//     missing).
func (o *Outbox) loadDuePassIntents(ctx context.Context, relayOnly bool) ([]model.DeliveryIntent, error) {
	eligibility := ""
	if !relayOnly {
		eligibility = `
		  and (
		      d.attempt > 1
		      or d.event_id is null
		      or not exists (
		          select 1 from events e where e.id = d.event_id and e.published_at is null
		      )
		  )`
	}
	rows, err := o.deps.Store.Pool.Query(ctx, `
		select `+intentSelectColumns+`
		from delivery_intents d
		where d.state = 'pending'
		  and (d.next_attempt_at is null or d.next_attempt_at <= now())
		  and not exists (
		      select 1 from delivery_intents newer
		      where newer.post_kind = d.post_kind
		        and newer.post_id = d.post_id
		        and newer.target = d.target
		        and newer.dedupe_id = d.dedupe_id
		        and newer.state = 'pending'
		        and newer.attempt > d.attempt
		  )`+eligibility+`
		order by coalesce(d.event_owner, ''), coalesce(d.event_seq, 0), coalesce(d.event_id, 0), d.created_at, d.id
		limit $1
	`, batchSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanIntentRow)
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
	for role, res := range resolved {
		if res.err == nil && res.resolution.Holder != "" {
			holders[role] = res.resolution.Holder
		}
	}
	return holders
}

// nextIntentRetry returns how long until the earliest pending delivery intent's next_attempt_at
// or claim renewal falls due, for the relay-only loop (Deps.Publisher == nil).
func (o *Outbox) nextIntentRetry(ctx context.Context, failed bool) (time.Duration, bool) {
	if failed {
		return retry.BaseDelay, true
	}
	var micros *int64
	if err := o.deps.Store.Pool.QueryRow(ctx, `
		select (extract(epoch from least(
			(select min(next_attempt_at) from delivery_intents
			 where state = 'pending' and next_attempt_at is not null),
			(select min(claimed_at) + make_interval(secs => $1) from delivery_intents
			 where state = 'pending' and claimed_at is not null)
		) - now()) * 1000000)::bigint
	`, intentClaimRenewEvery.Seconds()).Scan(&micros); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read the next intent retry", "instance", o.instance, "error", err)
		}
		return retry.BaseDelay, true
	}
	if micros == nil {
		return 0, false
	}
	return max(time.Duration(*micros)*time.Microsecond, 0), true
}

// serveRelayOnly runs the holder loop when Deps.Publisher == nil (NATS off, plan v9 W4 "No
// NATS"): it holds the publisher hold, runs relayDueIntents on start and on each wake or timer,
// and publishes no event.
func (o *Outbox) serveRelayOnly(ctx context.Context, hold *duty.Hold) holdEnd {
	var retryTimer clock.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	var retryDue <-chan time.Time
	due := true
	for {
		if due {
			due = false
			full, failedPass, fenced := o.relayDueIntents(ctx, hold)
			switch {
			case ctx.Err() != nil:
				return stopping
			case fenced:
				return holdLost
			}
			due = full
			if retryTimer != nil {
				retryTimer.Stop()
				retryTimer, retryDue = nil, nil
			}
			if wait, ok := o.nextIntentRetry(ctx, failedPass); ok {
				retryTimer = o.clock.NewTimer(wait)
				retryDue = retryTimer.C()
				if o.afterRetryArmed != nil {
					o.afterRetryArmed(wait)
				}
			}
			continue
		}
		if o.afterServeWait != nil {
			o.afterServeWait()
		}
		select {
		case <-ctx.Done():
			return stopping
		case <-hold.Lost():
			return holdLost
		case <-o.wake:
			due = true
		case <-retryDue:
			retryTimer, retryDue = nil, nil
			due = true
		}
	}
}
