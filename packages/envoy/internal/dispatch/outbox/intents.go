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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	created_at, settled_at`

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
	return len(intents) >= batchSize || settledAny, failed, false, adoption
}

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

type intentPassDue struct {
	relay    time.Duration
	relaying bool
	adopt    time.Duration
	adopting bool
}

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

func (o *Outbox) intentPasses(ctx context.Context, hold *duty.Hold, lost chan<- struct{}) {
	if o.deps.Intents == nil {
		return
	}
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
			full, failedPass, fenced, adoption := o.relayDueIntents(ctx, hold, adopt)
			if ctx.Err() != nil {
				return
			}
			if fenced {
				close(lost)
				return
			}
			adopt = adoption.took > 0
			due = full || adopt
			stopTimers()
			if due {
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
