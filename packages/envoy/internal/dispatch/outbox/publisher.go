//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7486
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	batchSize           = 100
	dispatchTopicPrefix = bus.DispatchTopicPrefix
	documentTopicPrefix = dispatchTopicPrefix + "document."
	mentionPendingDelay = 2 * time.Second
	recordTimeout       = 5 * time.Second
	claimTimeout        = recordTimeout
)

type Publisher interface {
	WindowUntil(deadline func() time.Time) bus.Sender
	Connected() bool
	ConnectionChanged() <-chan struct{}
}

type Deps struct {
	Store              *store.Store
	UnsentReads        *store.Pool
	Publisher          Publisher
	Broker             *events.Broker
	Listen             func(ctx context.Context) (*pgx.Conn, error)
	RunRankOrders      func(context.Context, <-chan struct{})
	TaskPlanDependents func(ctx context.Context, q store.Queryer, source string) ([]string, error)
	StoodBy            func()
	RoleClaims         roles.ClaimStore
	Sessions           roles.SessionLookup
	KeptLanes          KeptLaneReader
	QueueUndelivered   func(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error)
	PostIssueMessage   func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)
	Intents            model.RelayFunc
	IntentStore        *store.Store
	PublishFailures    *metrics.Counter
	RoleForwardsHeld   *metrics.Counter
	SendTimes          *SendTimes
	EventsPublished    *metrics.Counter
	Metrics            *metrics.Registry
	Clock              clock.Clock
	Logger             *slog.Logger
	clock              func() time.Time
	holdRead           func()
	holdLocked         func()
	lanes              *lanes
	relaying           *relayingIntents
	afterIntentSend    func(model.DeliveryIntent)
	afterIntentSettle  func(model.DeliveryIntent)
	wakeIntents        func()
}

func (d Deps) intentStore() *store.Store {
	if d.IntentStore != nil {
		return d.IntentStore
	}
	return d.Store
}

func (d Deps) now() time.Time {
	if d.clock != nil {
		return d.clock()
	}
	return time.Now()
}

func (d Deps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

func (d Deps) countPublishFailure(reason string) {
	if d.PublishFailures == nil {
		return
	}
	d.PublishFailures.Inc([2]string{"reason", reason})
}

func (d Deps) countRoleForwardHeld(holderState string) {
	if d.RoleForwardsHeld == nil {
		return
	}
	d.RoleForwardsHeld.Inc([2]string{"holder_state", holderState})
}

type fence interface {
	Deadline() time.Time
}

func failedAnswer(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

func probeInBackground(sender bus.Sender) <-chan error {
	answer := make(chan error, 1)
	go func() { answer <- sender.Probe(probeTimeout) }()
	return answer
}

func lostToContextEnd(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}

type lateProbe struct {
	answer   <-chan error
	replaced func() bool
}

func probeFails(ctx context.Context, unanswered []*lateProbe) bool {
	for _, probe := range unanswered {
		select {
		case err := <-probe.answer:
			if err != nil && !probe.replaced() {
				slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer", "error", err)
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
	return false
}

func scanBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID) (batchResult, error) {
	pending, stopped, excluded, err := readBatch(ctx, deps)
	if err != nil {
		return batchResult{}, err
	}
	result, err := publishBatch(ctx, deps, hold, holder, pending, stopped)
	result.excluded = excluded
	return result, err
}

func publishBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, pending []pendingEvent, stopped bool) (batchResult, error) {
	result := batchResult{}
	events := make([]*batchEvent, len(pending))
	for index := range pending {
		delivered := recordedSetOf(pending[index].destinations)
		for subject := range pending[index].refused {
			delivered.add(subject)
		}
		events[index] = &batchEvent{pendingEvent: pending[index], delivered: delivered}
		if pending[index].due {
			result.sendable++
		}
	}
	var owners []string
	byOwner := map[string][]*batchEvent{}
	lanesHeld := map[string]struct{}{}
	for _, event := range events {
		if event.owner == "" {
			continue
		}
		if _, ok := byOwner[event.owner]; !ok {
			owners = append(owners, event.owner)
			lanesHeld[event.owner] = struct{}{}
		}
		byOwner[event.owner] = append(byOwner[event.owner], event)
	}
	defer func() {
		for owner := range lanesHeld {
			deps.lanes.release(owner)
		}
	}()
	if err := resolveDestinations(ctx, deps, events); err != nil {
		return batchResult{}, err
	}
	resolveRoleHolders(ctx, deps, events)
	chains := planChains(events)

	changed := deps.Publisher.ConnectionChanged()
	window := deps.Publisher.WindowUntil(hold.Deadline)
	result.started = time.Now()
	settled := map[string]struct{}{}
	var recordErr error
	lostHold := false
	releasedEarly := false
	settleAndRecord := func(owned []*batchEvent, releaseUnacknowledged bool) (settlement, error) {
		var outcomes []outcome
		var settled []*batchEvent
		var done settlement
		for _, event := range owned {
			if !event.due {
				outcomes = append(outcomes, outcome{
					id: event.event.ID, state: owedAgain, owed: owedKeys(event, nil, nil), owedKnown: true, owedSeq: event.ownerSeq,
				})
				continue
			}
			event.outcome = deps.settleEvent(event, releaseUnacknowledged)
			event.outcome.owed, event.outcome.owedKnown, event.outcome.owedSeq = owedKeys(event, event.outcome.reached, event.outcome.refused), true, event.ownerSeq
			outcomes = append(outcomes, event.outcome)
			settled = append(settled, event)
			switch event.outcome.state {
			case published:
				done.published++
			case released:
				done.released = true
			}
		}
		if !stopped {
			outcomes = append(outcomes, deferPastWindow(owned)...)
		}
		if done.released && !result.fenced && ctx.Err() == nil {
			slog.Error("dispatch outbox: NATS is unreachable, so the batch's released events wait for the next scan")
		}
		if result.fenced {
			slog.Error("dispatch outbox: a send met the publisher hold's deadline, so the batch is left unrecorded",
				"events", len(outcomes))
			return done, nil
		}
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		inARole, err := sessionsInARole(record, deps, settled)
		if err != nil {
			return done, fmt.Errorf("record the batch's outcome: %w", err)
		}
		reached := deliveredGraph(settled, inARole, time.Now())
		holds, err := recordBatch(record, deps, outcomes, holder, reached)
		done.holds = holds
		return done, err
	}
	settleOwner := func(owner string) {
		if ctx.Err() != nil {
			return
		}
		for _, event := range byOwner[owner] {
			for _, send := range event.sends {
				if send.connection || send.fenced || send.state == unsent || send.state == lost || send.launchedAhead {
					return
				}
			}
		}
		done, err := settleAndRecord(byOwner[owner], false)
		settled[owner] = struct{}{}
		releasedEarly = releasedEarly || done.released
		switch {
		case err != nil:
			recordErr = err
		case !done.holds:
			slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the owner's back-offs and releases were not written",
				"holder", holder, "owner", owner)
			lostHold = true
		default:
			result.published += done.published
			if done.released {
				return
			}
			delete(lanesHeld, owner)
			deps.lanes.releaseEarly(owner)
		}
	}
	sending := map[string]struct{}{}
	for _, c := range chains {
		sending[c.owner] = struct{}{}
	}
	for _, owner := range owners {
		if _, ok := sending[owner]; !ok {
			settleOwner(owner)
		}
	}
	sendChains(ctx, deps, hold, holder, window, chains, settleOwner)

	connectionFailed := false
	var probeFailed error
	for _, event := range events {
		sent := false
		for _, send := range event.sends {
			switch {
			case send.fenced:
				result.fenced = true
			case send.connection:
				connectionFailed = true
				if probeFailed == nil && errors.Is(send.err, errHandoverProbeFailed) {
					probeFailed = send.err
				}
			}
			if send.sent() {
				sent = true
			}
		}
		if sent {
			if result.sent == 0 || event.event.ID < result.firstID {
				result.firstID = event.event.ID
			}
			result.lastID = max(result.lastID, event.event.ID)
			result.sent++
		}
	}
	releaseUnacknowledged := false
	replaced := func() bool { return connectionReplaced(changed) && deps.Publisher.Connected() }
	if connectionFailed && !result.fenced && ctx.Err() == nil {
		switch {
		case replaced():
			slog.Info("dispatch outbox: the batch's connection was replaced, so the sends it failed are released for the resend on the new one")
			releaseUnacknowledged = true
		case probeFailed != nil:
			slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer the probe a keep's handover made of it",
				"error", probeFailed)
			result.natsLost = true
			releaseUnacknowledged = true
		default:
			var err error
			answer := probeInBackground(window)
			select {
			case <-ctx.Done():
				select {
				case err = <-answer:
				default:
					result.unansweredProbe = &lateProbe{answer: answer, replaced: replaced}
				}
				releaseUnacknowledged = true
			case err = <-answer:
			}
			if err != nil {
				slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer", "error", err)
				result.natsLost = true
				releaseUnacknowledged = true
			}
		}
	}

	var rest []*batchEvent
	for _, event := range events {
		if _, ok := settled[event.owner]; !ok {
			rest = append(rest, event)
		}
	}
	done, err := settleAndRecord(rest, releaseUnacknowledged)
	result.published += done.published
	if deps.wakeIntents != nil {
		deps.wakeIntents()
	}
	if err != nil {
		result.blocked = true
		return result, err
	}
	if result.fenced {
		return result, nil
	}
	if !done.holds {
		slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the batch's back-offs and releases were not written",
			"holder", holder)
		lostHold = true
	}
	result.fenced = result.fenced || lostHold
	result.blocked = stopped || done.released || releasedEarly
	if recordErr != nil {
		result.blocked = true
		return result, recordErr
	}
	return result, nil
}

func connectionReplaced(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}

type batchResult struct {
	sendable, sent, published int
	firstID, lastID           int64
	started                   time.Time
	blocked, fenced           bool
	natsLost                  bool
	excluded                  bool
	unansweredProbe           *lateProbe
}

type settlement struct {
	published       int
	released, holds bool
}

type outcomeState string

const (
	published outcomeState = "published"
	backedOff outcomeState = "backed_off"
	blocked   outcomeState = "blocked"
	released  outcomeState = "released"
	owedAgain outcomeState = "owed_again"
)

type outcome struct {
	id        int64
	state     outcomeState
	reached   []string
	refused   []refusedDestination
	attempts  int
	failure   string
	delay     *time.Duration
	until     *time.Time
	owed      []string
	owedKnown bool
	owedSeq   int
}

func owedKeys(event *batchEvent, reached []string, refused []refusedDestination) []string {
	owed := []string{}
	if event.failure != nil {
		return owed
	}
	if event.incomplete {
		owed = append(owed, model.OwedAnySession)
	}
	for _, dest := range event.destinationsOf {
		if event.delivered.has(dest.subject) || slices.Contains(reached, dest.subject) {
			continue
		}
		if slices.ContainsFunc(refused, func(r refusedDestination) bool { return r.subject == dest.subject }) {
			continue
		}
		if (dest.forward != nil && dest.forward.skip != "") || event.skippedSubject(dest.subject) {
			continue
		}
		key := dest.key()
		switch {
		case dest.intent != nil:
			if role := intentRole(*dest.intent); role != "" {
				key = contracts.RoleTopicPrefix + role
			}
		case dest.role != "":
			key = subjectnames.OldForm(dest.subject)
		case key == ownerTopicKey:
			key = model.OwedTopicFamily
		}
		if !slices.Contains(owed, key) {
			owed = append(owed, key)
		}
	}
	return owed
}

type refusedDestination struct {
	subject string
	err     string
}

func (d Deps) settleEvent(event *batchEvent, releaseUnacknowledged bool) outcome {
	result := outcome{id: event.event.ID}
	if event.failure != nil {
		return d.backOff(result, event.pendingEvent, event.failureLog, event.failure)
	}
	for subject := range event.directRefusals {
		if event.refused[subject] != invalidDirectSubject {
			result.refused = append(result.refused, refusedDestination{subject: subject, err: invalidDirectSubject})
		}
	}
	var failures []error
	var holds []*roleForward
	if event.resolveErr != nil {
		failures = append(failures, event.resolveErr)
	}
	release := event.resolveLost
	waits := false
	blockers := slices.Clone(event.held)
	for _, send := range event.sends {
		switch send.state {
		case reached:
			result.reached = append(result.reached, send.dest.subject)
		case refused:
			result.refused = append(result.refused, refusedDestination{subject: send.dest.subject, err: send.err.Error()})
		case failed:
			if releaseUnacknowledged && send.connection {
				release = true
				continue
			}
			if hold := send.heldByHolder(); hold != nil {
				holds = append(holds, hold)
			}
			failures = append(failures, fmt.Errorf("%s %q: %w", send.dest.label, send.dest.id, send.err))
		case held:
			if send.heldBy != event {
				blockers = append(blockers, blocker{event: send.heldBy})
			}
		case skipped:
		case waiting:
			waits = true
		default:
			release = true
		}
	}
	for _, send := range event.sends {
		if send.dest.role != "" && (send.state == reached || send.state == refused) {
			writeRoleSend(event.event, send.dest.role)
		}
	}
	if release {
		d.log().Info("dispatch outbox: event released", "event_id", event.event.ID, "error", errors.Join(failures...))
		result.state = released
		return result
	}
	for _, send := range event.sends {
		if send.dest.role != "" && (send.state == failed || send.state == skipped) {
			writeRoleSend(event.event, send.dest.role)
		}
	}
	switch {
	case len(failures) > 0:
		if len(holds) == len(failures) {
			return d.waitForHolders(result, event.pendingEvent, holds, errors.Join(failures...))
		}
		return d.backOff(result, event.pendingEvent, "dispatch outbox: publish event", errors.Join(failures...))
	case len(blockers) > 0 || waits:
		if len(blockers) > 0 {
			result = holdBack(result, blockers)
		} else {
			d.log().Debug("dispatch outbox: event waits on a mention's delivery", "event_id", event.event.ID)
			result.state = blocked
		}
		if waits && result.state == blocked && (result.delay == nil || mentionPendingDelay < *result.delay) {
			result.delay = new(mentionPendingDelay)
		}
		return result
	}
	result.state = published
	return result
}

func (d Deps) backOff(result outcome, item pendingEvent, what string, cause error) outcome {
	d.log().Error(what, "event_id", item.event.ID, "error", cause)
	return d.backOffAttempt(result, item, cause)
}

func (d Deps) waitForHolders(result outcome, item pendingEvent, holds []*roleForward, cause error) outcome {
	holders := make([]string, 0, len(holds))
	states := make([]string, 0, len(holds))
	for _, hold := range holds {
		holders = append(holders, hold.holder)
		states = append(states, hold.heldState)
	}
	d.log().Info("dispatch outbox: event waits for its role's holder", "event_id", item.event.ID,
		"holder", strings.Join(holders, ","), "holder_state", strings.Join(states, ","), "error", cause)
	return d.backOffAttempt(result, item, cause)
}

func (d Deps) backOffAttempt(result outcome, item pendingEvent, cause error) outcome {
	result.state = backedOff
	result.attempts = item.attempts + 1
	if result.attempts == retry.DeadLetterAttempts {
		d.log().Error("dispatch outbox: event reached dead-letter threshold", "event_id", item.event.ID, "attempts", result.attempts)
	}
	result.delay = new(retry.Delay(result.attempts))
	result.failure = cause.Error()
	return result
}

func holdBack(result outcome, blockers []blocker) outcome {
	result.state = blocked
	earlierDelay := func(delay *time.Duration) {
		if delay != nil && (result.delay == nil || *delay < *result.delay) {
			result.delay = delay
		}
	}
	earlierUntil := func(until *time.Time) {
		if until != nil && (result.until == nil || until.Before(*result.until)) {
			result.until = until
		}
	}
	for _, by := range blockers {
		if by.event == nil {
			earlierUntil(by.until)
			continue
		}
		switch by.event.outcome.state {
		case backedOff, blocked:
			earlierDelay(by.event.outcome.delay)
			earlierUntil(by.event.outcome.until)
		default:
			result.state, result.delay, result.until = released, nil, nil
			return result
		}
	}
	if result.delay == nil && result.until == nil {
		result.state = released
	}
	return result
}

func deferPastWindow(events []*batchEvent) []outcome {
	type window struct {
		read       map[int64]struct{}
		size       int
		due        bool
		earliest   *time.Time
		candidates []int64
	}
	windows := map[string]*window{}
	var owners []string
	for _, event := range events {
		if event.owner == "" {
			continue
		}
		w := windows[event.owner]
		if w == nil {
			w = &window{read: map[int64]struct{}{}, size: event.windowSize, candidates: event.candidates}
			windows[event.owner] = w
			owners = append(owners, event.owner)
		}
		w.read[event.event.ID] = struct{}{}
		if event.due {
			w.due = true
		} else if event.nextAttempt != nil && (w.earliest == nil || event.nextAttempt.Before(*w.earliest)) {
			w.earliest = event.nextAttempt
		}
	}
	var past []outcome
	for _, owner := range owners {
		w := windows[owner]
		if w.due || w.earliest == nil || len(w.read) < w.size {
			continue
		}
		for _, id := range w.candidates {
			if _, ok := w.read[id]; !ok {
				past = append(past, outcome{id: id, state: blocked, until: w.earliest})
			}
		}
	}
	return past
}

func recordBatch(ctx context.Context, deps Deps, outcomes []outcome, holder uuid.UUID, reached graphWrite) (bool, error) {
	if len(outcomes) == 0 {
		return true, nil
	}
	ids := make([]int64, 0, len(outcomes))
	states := make([]string, 0, len(outcomes))
	attempts := make([]*int32, 0, len(outcomes))
	delays := make([]*float64, 0, len(outcomes))
	until := make([]*time.Time, 0, len(outcomes))
	failures := make([]*string, 0, len(outcomes))
	owedKnown := make([]bool, 0, len(outcomes))
	owedSeqs := make([]int32, 0, len(outcomes))
	var reachedIDs []int64
	var reachedTopics []string
	var owedIDs []int64
	var owed []string
	var refusedIDs []int64
	var refusedSubjects, refusedErrors []string
	for _, result := range outcomes {
		ids = append(ids, result.id)
		states = append(states, string(result.state))
		var attempt *int32
		var failure *string
		if result.state == backedOff {
			attempt, failure = new(int32(result.attempts)), new(result.failure)
		}
		attempts = append(attempts, attempt)
		failures = append(failures, failure)
		var delay *float64
		if result.delay != nil {
			delay = new(result.delay.Seconds())
		}
		delays = append(delays, delay)
		until = append(until, result.until)
		for _, topic := range result.reached {
			reachedIDs = append(reachedIDs, result.id)
			reachedTopics = append(reachedTopics, topic)
		}
		owedKnown = append(owedKnown, result.owedKnown)
		owedSeqs = append(owedSeqs, int32(result.owedSeq))
		for _, key := range result.owed {
			owedIDs = append(owedIDs, result.id)
			owed = append(owed, key)
		}
		for _, destination := range result.refused {
			refusedIDs = append(refusedIDs, result.id)
			refusedSubjects = append(refusedSubjects, destination.subject)
			refusedErrors = append(refusedErrors, destination.err)
		}
	}
	args := []any{publisherHold, holder, ids, states, attempts, delays, until, failures, reachedIDs, reachedTopics,
		owedKnown, owedIDs, owed, owedSeqs, refusedIDs, refusedSubjects, refusedErrors, invalidDirectSubject}
	arms, stored, err := graphstore.WriteArms(len(args)+1, reached.nodes, reached.tuples, reached.claims)
	if err != nil {
		return false, fmt.Errorf("record the batch's outcome: %w", err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	args = append(args, stored...)
	var holds bool
	var recordedWarnings []int64
	var closed int64
	if err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, `
		with event_record_hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($3::bigint[], $4::text[], $5::int[], $6::float8[], $7::timestamptz[], $8::text[], $11::bool[], $14::int[])
				as o(id, state, attempts, delay, until, failure, owed_known, owed_seq)
		), reached as (
			select id, array_agg(topic order by position) as topics
			from unnest($9::bigint[], $10::text[]) with ordinality as r(id, topic, position)
			group by id
		), owed as (
			select id, array_agg(key order by position) as keys
			from unnest($12::bigint[], $13::text[]) with ordinality as w(id, key, position)
			group by id
		), refused as (
			select id, jsonb_object_agg(subject, reason) as subjects, bool_or(reason = $18) as direct
			from unnest($15::bigint[], $16::text[], $17::text[]) as f(id, subject, reason)
			group by id
		), first_direct_refusal as (
			select e.id
			from refused f join events e on e.id = f.id
			where f.direct and e.published_at is null
			  and not exists (
				select 1 from jsonb_each_text(e.refused_destinations) as previous(subject, reason)
				where previous.reason = $18
			  )
			order by e.id
			for no key update of e
		), recorded as (
			update events e set
				published_destinations = e.published_destinations || array(
					select t.topic from unnest(r.topics) with ordinality as t(topic, position)
					where t.topic <> all(e.published_destinations)
					order by t.position
				),
				refused_destinations = case
					when f.id is null then e.refused_destinations
					else coalesce(e.refused_destinations, '{}'::jsonb) || f.subjects
				end,
				published_at = case when o.state = 'published' then now() end,
				publish_error = case
					when o.state = 'published' then null
					when o.state = 'backed_off' and h.mine then o.failure
					else e.publish_error
				end,
				attempt_count = case when o.state = 'backed_off' and h.mine then o.attempts else e.attempt_count end,
				next_attempt_at = case
					when o.state = 'published' then null
					when not h.mine then e.next_attempt_at
					when o.state = 'backed_off' then now() + make_interval(secs => o.delay)
					when o.state = 'blocked' then least(now() + make_interval(secs => o.delay), o.until)
					when o.state = 'owed_again' then e.next_attempt_at
					else null
				end,
				owed_keys = case when o.owed_known and h.mine then coalesce(w.keys, '{}') else e.owed_keys end,
				owed_seq = case when o.owed_known and h.mine then o.owed_seq else e.owed_seq end
			from outcome o
			cross join event_record_hold h
			left join reached r on r.id = o.id
			left join owed w on w.id = o.id
			left join refused f on f.id = o.id
			left join first_direct_refusal d on d.id = o.id
			where e.id = o.id and e.published_at is null
			  and (o.state = 'published' or h.mine or r.id is not null or f.id is not null)
			  and (o.state <> 'owed_again' or e.owed_keys is distinct from coalesce(w.keys, '{}') or e.owed_seq is distinct from o.owed_seq)
			returning o.state = 'published' as closed, d.id as warning_id
		)`+arms+`
		select mine, (select count(*) from recorded where closed),
			(select array_agg(warning_id) from recorded where warning_id is not null)
		from event_record_hold
	`, args...).Scan(&holds, &closed, &recordedWarnings)
	}); err != nil {
		return false, fmt.Errorf("record the batch's outcome: %w", err)
	}
	deps.EventsPublished.Add(closed)
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session destination", "event_id", id)
	}
	return holds, nil
}

func resolveDestinations(ctx context.Context, deps Deps, events []*batchEvent) error {
	var resolvable []*batchEvent
	dependencySources := make(map[string]struct{})
	ownSources := make(map[string]struct{})
	var taskChanges, finalized []int64
	want := newWanted()
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		item, err := envelope(event.event, event.slug, event.record)
		if err == nil {
			if err = item.Validate(); err != nil {
				err = fmt.Errorf("validate envelope: %w", err)
			}
		}
		if err != nil {
			event.resolveErr = err
			continue
		}
		event.item = item
		resolvable = append(resolvable, event)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			dependencySources[source] = struct{}{}
			if own {
				ownSources[source] = struct{}{}
			}
			switch event.event.Type {
			case report.TaskChangedEvent:
				taskChanges = append(taskChanges, event.event.ID)
			case "pull_request.finalized":
				finalized = append(finalized, event.event.ID)
			}
		}
		_, _ = eventDestinations(event, want)
	}
	var found *lookups
	var dependentIssues map[string][]taskDependentIssue
	var grantTargets map[int64]taskDependentIssue
	var joinedTargets map[int64][]taskDependentIssue
	var dependencyErr error
	if err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, deps.Store.Pool, want)
		if err != nil {
			return err
		}
		if len(dependencySources) != 0 {
			dependentIssues, dependencyErr = readTaskDependentIssues(ctx, deps.Store.Pool, slices.Sorted(maps.Keys(dependencySources)),
				slices.Sorted(maps.Keys(ownSources)), deps.TaskPlanDependents)
		}
		if dependencyErr == nil && len(taskChanges) != 0 {
			grantTargets, dependencyErr = readTaskGrantWakeTargets(ctx, deps.Store.Pool, taskChanges)
		}
		if dependencyErr == nil && len(finalized) != 0 {
			joinedTargets, dependencyErr = readTaskJoinedWakeTargets(ctx, deps.Store.Pool, finalized)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, event := range resolvable {
		to, err := eventDestinations(event, found)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			if dependencyErr != nil {
				err = errors.Join(err, dependencyErr)
			} else {
				for _, target := range dependentIssues[source] {
					if target.issue == source && !own {
						continue
					}
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						break
					}
					to.addDestination(dest)
				}
				if target, held := grantTargets[event.event.ID]; held {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
					} else {
						to.addDestination(dest)
					}
				}
				for _, target := range joinedTargets[event.event.ID] {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						break
					}
					to.addDestination(dest)
				}
			}
		}
		event.destinationsOf, event.resolveErr = to.list, err
		event.directRefusals = to.directRefusals
		event.resolveLost = lostToContextEnd(ctx, event.resolveErr)
		var unanswered *unansweredRecipients
		event.incomplete = errors.As(event.resolveErr, &unanswered)
	}
	return nil
}

func taskDependencySource(event model.Event, record *recordIssue) (source string, wakes, own bool) {
	if event.ArtifactID != nil {
		return "", false, false
	}
	if event.IssueKey == nil {
		if record != nil && event.Type == model.PlanRecordedEventType {
			return record.key, true, true
		}
		return "", false, false
	}
	switch event.Type {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, report.Event, model.PlanRecordedEventType, "issue.closed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		return *event.IssueKey, true, false
	case "issue.updated":
		changed := payloadStrings(event.Payload, "changed")
		if !slices.Contains(changed, "status") && !slices.Contains(changed, "blocked_by") {
			return "", false, false
		}
		return *event.IssueKey, true, false
	default:
		return "", false, false
	}
}

type taskDependentIssue struct {
	project string
	issue   string
}

func readTaskGrantWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select e.id, team.project_key, team.key
		from events e
		join issues source on source.key = e.issue_key
		join projects project on project.key = source.project_key
		cross join lateral (
			select s.attempt, s.closed_at, s.cancelled from workflow_task_slots s
			where s.issue_key = e.issue_key and (s.task_key = e.payload->>'task' or s.task_id = e.payload->>'task')
			order by (s.task_key = e.payload->>'task') desc, s.task_key limit 1
		) slot
		join workflow_task_attempts a on a.issue_key = e.issue_key and a.id = slot.attempt
		join issues team on team.key = a.task->>'team_issue' and team.project_key = a.team_project
		where e.id = any($1::bigint[]) and slot.closed_at is null and not slot.cancelled
		  and team.key <> source.key and (team.project_key = source.project_key or project.visibility <> 'private')
	`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read task grant wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[int64]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = target
	}
	return targets, rows.Err()
}

func readTaskJoinedWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64][]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select distinct e.id, source.project_key, source.key
		from events e
		join pull_request_heads h on lower(h.repo) = lower(e.payload->>'repository') and h.base_ref = e.payload->>'base'
		`+store.AttributedPullRequestMergeTargetJoin+`
		join issues source on source.key = h.issue_key
		where e.id = any($1::bigint[]) and e.payload->>'state' = 'merged'
		  and landed.issue_key = e.issue_key and landed.issue_key <> source.key
		  and lower(landed.repo) = lower(e.payload->>'repository')
		  and landed.number::text = e.payload->>'number'
		  and landed.head_sha = e.payload->>'head' and landed.merge_commit_sha = e.payload->>'merge'
		order by e.id, source.project_key, source.key`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read joined delivery wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[int64][]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = append(targets[id], target)
	}
	return targets, rows.Err()
}

func readTaskDependentIssues(ctx context.Context, db store.Queryer, sources, own []string,
	selectedPlanDependents func(context.Context, store.Queryer, string) ([]string, error),
) (map[string][]taskDependentIssue, error) {
	var planSources, planIssues []string
	if selectedPlanDependents != nil {
		for _, source := range sources {
			issues, err := selectedPlanDependents(ctx, db, source)
			if err != nil {
				return nil, fmt.Errorf("read selected task plan dependents of %s: %w", source, err)
			}
			for _, issue := range issues {
				planSources = append(planSources, source)
				planIssues = append(planIssues, issue)
			}
		}
	}
	rows, err := db.Query(ctx, `
		with recursive ancestry(source, issue_key, parent_key) as (
			select i.key, i.key, i.parent_key
			from unnest($1::text[]) as source(key)
			cross join lateral (
				select key, parent_key from issues where key = source.key limit 1
			) i
			union
			select a.source, parent.key, parent.parent_key
			from ancestry a cross join lateral (
				select key, parent_key from issues where key = a.parent_key limit 1
			) parent
		), affected(source, issue_key) as (
			select source, issue_key from ancestry where issue_key <> source
			union
			select a.source, l.issue_key from ancestry a
			cross join lateral (
				select issue_key from issue_links where target_key = a.issue_key and kind = 'blocked_by'
				offset 0
			) l
			union
			select source, issue_key from unnest($2::text[], $3::text[]) as plan(source, issue_key)
			union
			select key, key from unnest($4::text[]) as own(key)
		)
		select a.source, i.project_key, i.key
		from affected a cross join lateral (
			select key, project_key from issues where key = a.issue_key limit 1
		) i
		where a.source <> i.key or a.source = any($4::text[])
		order by a.source, i.key
	`, sources, planSources, planIssues, own)
	if err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[string][]taskDependentIssue)
	for rows.Next() {
		var source string
		var target taskDependentIssue
		if err := rows.Scan(&source, &target.project, &target.issue); err != nil {
			return nil, fmt.Errorf("read task dependency wake destination: %w", err)
		}
		targets[source] = append(targets[source], target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	return targets, nil
}

func taskDependentDestination(source contracts.Envelope, sourceID int64, target taskDependentIssue) (destination, error) {
	typeName := report.TaskDependencyChangedEvent
	payload, err := json.Marshal(report.TaskDependencyWake{ID: sourceID, IssueKey: target.issue, Project: target.project, Type: typeName})
	if err != nil {
		return destination{}, fmt.Errorf("encode task dependency wake for %s: %w", target.issue, err)
	}
	item := contracts.Envelope{
		EventID:        source.EventID,
		Source:         source.Source,
		SourceEventID:  source.SourceEventID,
		Topic:          contracts.DispatchIssueSubject(target.project, target.issue, typeName),
		DedupeKey:      source.DedupeKey + ":dependency:" + target.issue,
		IssuedAt:       source.IssuedAt,
		Payload:        string(payload),
		PayloadSummary: target.issue + " task dependency changed",
		TraceID:        source.TraceID,
	}
	return destination{subject: item.Topic, label: "publish task dependency wake", id: target.issue, envelope: &item}, nil
}

type destinations struct {
	list           []destination
	seen           map[string]struct{}
	directRefusals map[string]struct{}
	intentTargets  []string
	commentID      string
	followers      map[string]bool
}

func (d *destinations) markPostIntentCopy(dest *destination) {
	if d.commentID != "" {
		dest.postIntentComment = d.commentID
		dest.postIntentTargets = d.intentTargets
	}
}

func (d *destinations) add(subject, label, id string) {
	d.addDestination(destination{subject: subject, label: label, id: id})
}

func (d *destinations) addDestination(dest destination) {
	if _, ok := d.seen[dest.subject]; ok {
		return
	}
	d.seen[dest.subject] = struct{}{}
	d.list = append(d.list, dest)
}

const invalidDirectSubject = "session ID is not one literal NATS subject token"

func (d *destinations) addDirectSession(sessionID, label, id string) {
	if !native.ValidSubjectToken(sessionID) {
		if d.directRefusals == nil {
			d.directRefusals = make(map[string]struct{})
		}
		d.directRefusals[contracts.LegacyAgentSubject(sessionID)] = struct{}{}
		return
	}
	dest := destination{subject: contracts.LegacyAgentSubject(sessionID), label: label, id: id}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

func (d *destinations) mentionDecidesCopy(sessionID string) bool {
	return slices.Contains(d.intentTargets, "session:"+sessionID)
}

func (d *destinations) addSessions(sessionIDs []string, label string) {
	for _, sessionID := range sessionIDs {
		d.addDirectSession(sessionID, label, sessionID)
	}
}

func eventDestinations(item *batchEvent, look lookup) (*destinations, error) {
	event := item.event
	d := &destinations{seen: map[string]struct{}{}}
	if event.Type == model.ControllerFeedEventType {
		role := contracts.ControllerRoleToken(strings.ToLower(event.Project))
		d.addRole(role, "controller feed", role)
		return d, nil
	}
	targeted := (event.Type == "message.created" || event.Type == "message.answered") &&
		payloadString(event.Payload, "target") != ""
	var eventIntents []eventIntent
	if targeted || carriesMentionIntents(event) {
		eventIntents = look.intentsOfEvent(event.ID)
	}
	d.intentTargets = intentTargetsOf(eventIntents)
	if len(eventIntents) > 0 && !targeted {
		d.commentID = payloadString(event.Payload, "id")
	}
	if _, collecting := look.(*wanted); !collecting {
		for _, subject := range ownerSubjects(event, item.item) {
			d.add(subject, "publish owner topic", subject)
		}
	}
	routing := item.routing
	for _, ei := range eventIntents {
		if ei.intent.Attempt != 1 || ei.intent.State != model.IntentPending || ei.waitingOnNewer {
			continue
		}
		intentCopy := ei.intent
		d.addDestination(destination{
			subject: intentSubject(intentCopy.ID),
			label:   "relay delivery intent",
			id:      intentCopy.ID,
			intent:  &intentCopy,
		})
	}
	if event.Notify && !targeted {
		if err := addRoute(d, routing.route); err != nil {
			return d, err
		}
		addClaimantRoute(event, routing.claimant, d)
		credited := len(d.list)
		if err := addPrimaryDocumentAuthors(event, routing, look, d); err != nil {
			return d, err
		}
		if err := addAuthorRoutes(event, routing, look, d); err != nil {
			return d, err
		}
		for index := credited; index < len(d.list); index++ {
			d.list[index].followsThread = d.followers[d.list[index].id]
		}
	}
	if sessionID := payloadString(event.Payload, "session_id"); item.asksUnfollow && sessionID != "" {
		d.addDirectSession(sessionID, "publish unsubscribe request to", sessionID)
	}
	if err := addFollowerRoutes(event, look, d); err != nil {
		return d, err
	}
	addAnswerParties(event, d)
	addPreviousClaimant(event, d)
	return d, nil
}

func addRoute(d *destinations, route *string) error {
	if route == nil || *route == "" {
		return nil
	}
	parsed, err := model.ParseRoute(*route)
	if err != nil {
		return fmt.Errorf("parse route %q: %w", *route, err)
	}
	switch parsed.Kind {
	case "role":
		d.addRole(parsed.ID, "publish route", *route)
	case "session":
		d.addDirectSession(parsed.ID, "publish route", *route)
	default:
		return fmt.Errorf("unsupported route %q", *route)
	}
	return nil
}

func (d *destinations) addRole(role, label, id string) {
	dest := destination{subject: subjectnames.RoleTopic(role), label: label, id: id, role: role}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

func addClaimantRoute(event model.Event, claimant string, d *destinations) {
	if !takesClaimantRoute(event, claimant) {
		return
	}
	d.addDirectSession(claimant, "publish claimant route to", claimant)
}

func addPreviousClaimant(event model.Event, d *destinations) {
	if event.Type != "issue.claimed" && event.Type != "issue.released" {
		return
	}
	sessionID := payloadPreviousClaimSession(event.Payload)
	if sessionID == "" || event.Actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return
	}
	d.addSessions([]string{sessionID}, "publish claim change to")
}

func payloadPreviousClaimSession(payload any) string {
	values, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	claim, ok := values["previous_claim"].(map[string]any)
	if !ok {
		return ""
	}
	actor, ok := claim["actor"].(map[string]any)
	if !ok {
		return ""
	}
	if kind, _ := actor["kind"].(string); kind != "session" {
		return ""
	}
	id, _ := actor["id"].(string)
	return id
}

func addFollowerRoutes(event model.Event, look lookup, d *destinations) error {
	var askID string
	switch event.Type {
	case "ask.edited", "ask.resolved":
		if !payloadBool(event.Payload, "quiet") {
			askID = payloadString(event.Payload, "id")
		}
	case "ask.answered", "ask.handed_back":
		askID = payloadString(event.Payload, "id")
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		askID = payloadString(event.Payload, "ask_id")
	}
	if askID == "" {
		return nil
	}
	followers, err := look.followers(askID)
	if err != nil {
		return err
	}
	var sessionIDs []string
	for _, follower := range followers {
		if event.Actor.SameAs(model.Actor{Kind: "session", ID: follower}) {
			continue
		}
		sessionIDs = append(sessionIDs, follower)
	}
	d.addSessions(sessionIDs, "publish follower route to")
	return nil
}

func addAnswerParties(event model.Event, d *destinations) {
	if event.Type != "ask.answered" {
		return
	}
	for _, target := range payloadStrings(event.Payload, "named_targets") {
		route, err := model.ParseRoute(target)
		if err != nil {
			continue
		}
		switch route.Kind {
		case "session":
			d.addSessions([]string{route.ID}, "publish answer party route to")
		case "role":
			d.addRole(route.ID, "publish answer party route to", target)
		}
	}
}

func addPrimaryDocumentAuthors(event model.Event, routing routing, look lookup, d *destinations) error {
	if !takesPrimaryAuthors(event, routing) {
		return nil
	}
	authors, err := look.primaryDocumentAuthors(*event.IssueKey)
	if err != nil {
		return err
	}
	leave, err := readThreadLeave(event, look, d, func() ([]string, error) {
		return failedMentionsOf(event, look)
	})
	if err != nil {
		return err
	}
	filter := newRecipientFilter(event)
	var targets []string
	for _, sessionID := range authors {
		if leave.keeps(sessionID) && filter.keep(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	d.addSessions(targets, "publish primary document author route to")
	return nil
}

func failedMentionsOf(event model.Event, look lookup) ([]string, error) {
	if event.Type != "comment.edited" || !payloadHasMentions(event.Payload) {
		return nil, nil
	}
	return look.failedMentionSessions(payloadString(event.Payload, "id"))
}

func eventThread(event model.Event) string {
	if payloadString(event.Payload, "ask_id") != "" {
		return ""
	}
	if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
		return replyTo
	}
	switch event.Type {
	case "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened":
		return payloadString(event.Payload, "id")
	}
	return ""
}

type threadLeave struct {
	left           map[string]bool
	failedMentions []string
	dests          *destinations
}

func (leave threadLeave) keeps(sessionID string) bool {
	if !leave.left[sessionID] {
		return true
	}
	return slices.Contains(leave.failedMentions, sessionID) || leave.dests.mentionDecidesCopy(sessionID)
}

func readThreadLeave(event model.Event, look lookup, d *destinations, failed func() ([]string, error)) (threadLeave, error) {
	thread := eventThread(event)
	if thread == "" {
		return threadLeave{}, nil
	}
	sessions, err := look.threadLeaves(thread)
	if err != nil {
		return threadLeave{}, err
	}
	failedMentions, err := failed()
	if err != nil {
		return threadLeave{}, err
	}
	leave := threadLeave{left: make(map[string]bool, len(sessions)), failedMentions: failedMentions, dests: d}
	for _, sessionID := range sessions {
		leave.left[sessionID] = true
	}
	return leave, nil
}

func addAuthorRoutes(event model.Event, routing routing, look lookup, d *destinations) error {
	filter := newRecipientFilter(event)
	var claimed bool
	var failedMentions []string
	var targets []string
	consider := func(sessionID string) {
		if filter.keep(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	considerLoaded := func(author model.Actor, found bool, err error) error {
		if err != nil {
			return err
		}
		if found && author.Kind == "session" {
			consider(author.ID)
		}
		return nil
	}
	var mentionsRead bool
	readFailedMentions := func() ([]string, error) {
		if !mentionsRead {
			sessions, err := failedMentionsOf(event, look)
			if err != nil {
				return nil, err
			}
			failedMentions, mentionsRead = sessions, true
		}
		return failedMentions, nil
	}
	askTheClaim := func() error {
		claimed = takesClaimantRoute(event, routing.claimant)
		if !claimed {
			return nil
		}
		_, err := readFailedMentions()
		return err
	}
	mentionDecides := func(sessionID string) bool {
		return slices.Contains(failedMentions, sessionID) || d.mentionDecidesCopy(sessionID)
	}
	considerCredit := func(sessionID string) {
		if claimed && !mentionDecides(sessionID) {
			return
		}
		consider(sessionID)
	}
	addEach := func(sessionIDs []string, add func(string)) {
		for _, sessionID := range sessionIDs {
			add(sessionID)
		}
	}

	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		switch replyTo := payloadString(event.Payload, "reply_to"); {
		case payloadString(event.Payload, "ask_id") != "":
		case replyTo != "":
			recipients, err := look.commentRecipients(replyTo)
			if err != nil {
				return err
			}
			if err := askTheClaim(); err != nil {
				return err
			}
			leave, err := readThreadLeave(event, look, d, readFailedMentions)
			if err != nil {
				return err
			}
			for _, recipient := range recipients {
				switch {
				case !leave.keeps(recipient.sessionID):
				case recipient.fromThread:
					if !leave.left[recipient.sessionID] {
						if d.followers == nil {
							d.followers = map[string]bool{}
						}
						d.followers[recipient.sessionID] = true
					}
					consider(recipient.sessionID)
				default:
					considerCredit(recipient.sessionID)
				}
			}
		default:
			if document := commentedDocument(event); document != "" {
				credited, err := look.documentAuthors(document)
				if err != nil {
					return err
				}
				if err := askTheClaim(); err != nil {
					return err
				}
				leave, err := readThreadLeave(event, look, d, readFailedMentions)
				if err != nil {
					return err
				}
				addEach(credited, func(sessionID string) {
					if leave.keeps(sessionID) {
						considerCredit(sessionID)
					}
				})
			}
		}
	case "comment.resolved", "comment.reopened":
		if commentID := payloadString(event.Payload, "id"); commentID != "" {
			leave, err := readThreadLeave(event, look, d, readFailedMentions)
			if err != nil {
				return err
			}
			author, found, err := look.rootCommentAuthor(commentID)
			if err != nil {
				return err
			}
			if found && author.Kind == "session" && leave.keeps(author.ID) {
				consider(author.ID)
			}
		}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		if inReplyTo := payloadString(event.Payload, "in_reply_to"); inReplyTo != "" {
			if err := considerLoaded(look.messageAuthor(inReplyTo)); err != nil {
				return err
			}
		}
	case "subscription.removed", "ask.follower_added", "ask.follower_removed",
		"thread.follower_added", "thread.follower_removed":
		if sessionID := payloadString(event.Payload, "session_id"); sessionID != "" {
			consider(sessionID)
		}
	case "artifact.human_edited":
		if document := payloadString(event.Payload, "artifact_id"); document != "" {
			authors, err := look.documentAuthors(document)
			if err != nil {
				return err
			}
			addEach(authors, consider)
		}
	default:
		return nil
	}

	d.addSessions(targets, "publish author route to")
	return nil
}

func commentedDocument(event model.Event) string {
	document := ""
	if values, ok := event.Payload.(map[string]any); ok {
		document = payloadString(values["anchor"], "artifact_id")
	}
	if document == "" && event.ArtifactID != nil {
		document = *event.ArtifactID
	}
	return document
}

// Envelope is the envelope the outbox publishes event under and each subject it publishes it on
// for whoever follows its owner (ownerSubjects), slug naming the document of a document's event.
// A reader of the bus that must be handed what the outbox sends, the event store's tests
// (internal/dispatch/telemetry), builds both here rather than copy the outbox's rule. event is as
// the bus carries it: a Legion record (a type of model.RecordEventTypes) names the issue its
// payload names and that issue's project, which its row leaves null and readBatchSQL joins, so
// Envelope takes them off as the row holds them. A record that names no issue has no envelope, as
// a row whose issue the join cannot find has none.
// An unsubscribe request, a subscription.remove_requested without pending: true, goes out as
// subscription.removed, the form in which a session's program takes it.
func Envelope(event model.Event, slug string) (contracts.Envelope, []string, error) {
	event, _ = asPublished(event)
	var record *recordIssue
	if slices.Contains(model.RecordEventTypes, event.Type) {
		if event.IssueKey == nil {
			return contracts.Envelope{}, nil, fmt.Errorf("a %s names no issue, which its envelope carries", event.Type)
		}
		record = &recordIssue{key: *event.IssueKey, project: event.Project}
		event.IssueKey, event.Project = nil, ""
	}
	item, err := envelope(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, nil, err
	}
	return item, ownerSubjects(event, item), nil
}

func asPublished(event model.Event) (published model.Event, asksUnfollow bool) {
	if event.Type != "subscription.remove_requested" || payloadBool(event.Payload, "pending") {
		return event, false
	}
	event.Type = "subscription.removed"
	return event, true
}

func ownerSubjects(event model.Event, item contracts.Envelope) []string {
	if event.Type == model.ControllerFeedEventType {
		return nil
	}
	if event.Type == model.RoleUndeliveredEventType {
		sourceType := payloadString(event.Payload, "event_type")
		if payload, ok := event.Payload.(model.RoleUndeliveredEventPayload); ok {
			sourceType = payload.EventType
		}
		if sourceType == model.ControllerFeedEventType {
			return nil
		}
	}
	if event.IssueKey != nil && event.ArtifactID == nil && event.Project != "" {
		return []string{item.Topic, contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)}
	}
	return []string{item.Topic}
}

func topicPayload(payload any) (any, error) {
	const key = "thread_logins"
	if fields, object := payload.(map[string]any); object {
		if _, present := fields[key]; !present {
			return payload, nil
		}
		kept := maps.Clone(fields)
		delete(kept, key)
		return kept, nil
	}
	raw, encoded := payload.(json.RawMessage)
	if !encoded {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if _, present := fields[key]; !present {
		return payload, nil
	}
	delete(fields, key)
	return fields, nil
}

func envelope(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	carried := event
	var err error
	carried.Payload, err = topicPayload(event.Payload)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode the topic event payload: %w", err)
	}
	if record != nil {
		carried.IssueKey, carried.Project = &record.key, record.project
	}
	payload, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: carried, Quiet: events.Quiet(event)})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode event: %w", err)
	}
	var topic string
	if record != nil {
		if !slices.Contains(model.RecordEventTypes, event.Type) {
			return contracts.Envelope{}, fmt.Errorf("a record row of type %s, which is no record type", event.Type)
		}
		topic = contracts.DispatchRecordSubject(record.project, record.key, event.Type)
	} else if event.ArtifactID != nil {
		if event.Project == "" || slug == "" {
			return contracts.Envelope{}, fmt.Errorf("document event requires project and slug")
		}
		topic = documentTopicPrefix + event.Project + "." + slug + "." + event.Type
	} else if event.IssueKey != nil {
		topic = contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type)
	} else if event.Project != "" {
		topic = dispatchTopicPrefix + "project." + event.Project + "." + event.Type
	} else {
		return contracts.Envelope{}, fmt.Errorf("event requires an owner")
	}
	eventID := events.EnvelopeEventID(event.ID)
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         "dispatch",
		SourceEventID:  fmt.Sprint(event.ID),
		Topic:          topic,
		DedupeKey:      eventID,
		IssuedAt:       event.CreatedAt.UnixMilli(),
		PayloadSummary: payloadSummary(carried, slug),
		Payload:        string(payload),
		TraceID:        eventID,
	}
	if event.Actor.Kind == "session" {
		item.SourceSession = event.Actor.ID
	}
	if event.Type == "ask.answered" || event.Type == "ask.resolved" {
		item.InReplyTo = payloadString(event.Payload, "id")
	}
	if event.Type == "comment.created" || event.Type == "comment.answered" {
		if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
			item.InReplyTo = replyTo
		}
		if askID := payloadString(event.Payload, "ask_id"); askID != "" {
			item.InReplyTo = askID
		}
	}
	if event.Type == "message.created" || event.Type == "message.answered" {
		if inReplyTo := payloadString(event.Payload, "in_reply_to"); inReplyTo != "" {
			item.InReplyTo = inReplyTo
		}
	}
	if strings.HasPrefix(event.Type, "ask.") {
		item.Urgency = payloadString(event.Payload, "urgency")
	}
	return item, nil
}

const deliveryRankCutoverSummary = "delivery rank: one board order across projects"

func payloadSummary(event model.Event, slug string) string {
	if event.Type == model.ControllerFeedEventType {
		body := payloadString(event.Payload, "text")
		if payload, ok := event.Payload.(model.ControllerFeedEventPayload); ok {
			body = payload.Text
		}
		first, _, _ := strings.Cut(body, "\n")
		if first == "" {
			return contracts.DispatchPayloadSummary(event.Project, event.Type+":", "")
		}
		return contracts.DispatchPayloadSummary(event.Project, event.Type, first)
	}
	detail := ""
	switch {
	case event.Type == "ask.answered":
		detail = text.HeadRunes(askAnswerText(event.Payload), 120)
	case event.Type == "subscription.removed", event.Type == "ask.follower_added", event.Type == "ask.follower_removed",
		event.Type == "thread.follower_added", event.Type == "thread.follower_removed":
		detail = payloadString(event.Payload, "session_id")
	case event.Type == "issue.claimed", event.Type == "issue.released":
		detail = payloadString(event.Payload, "reason")
	case event.Type == "handoff.recorded":
		values, _ := event.Payload.(map[string]any)
		detail = fmt.Sprintf("%v version %v", values["phase"], values["version"])
	case event.Type == "step.recorded":
		detail = stepSummary(event.Payload)
	case event.Type == "plan.recorded":
		values, _ := event.Payload.(map[string]any)
		detail = fmt.Sprintf("generation %v %v", values["generation"], values["source"])
		if version, holds := values["version"]; holds && version != nil {
			detail += fmt.Sprintf(" version %v", version)
		}
	case strings.HasPrefix(event.Type, "ask."):
		detail = text.HeadRunes(payloadString(event.Payload, "question"), 120)
	case event.Type == "message.created", event.Type == "message.answered",
		event.Type == "message.edited", event.Type == "message.deleted":
		detail = payloadString(event.Payload, "body")
	case strings.HasPrefix(event.Type, "comment."), strings.HasPrefix(event.Type, "suggestion."):
		detail = payloadString(event.Payload, "body")
	case event.Type == "project.updated" && event.Actor.SameAs(model.DeliveryRankCutoverActor):
		detail = deliveryRankCutoverSummary
	}
	owner := ""
	if event.ArtifactID != nil {
		owner = event.Project + "/" + slug
	} else if event.IssueKey != nil {
		owner = *event.IssueKey
	}
	return contracts.DispatchPayloadSummary(owner, event.Type, detail)
}

func stepSummary(payload any) string {
	values, _ := payload.(map[string]any)
	run := fmt.Sprintf("%v step %v", values["role"], values["step"])
	if kind, _ := values["kind"].(string); kind != "step" {
		run = kind
	}
	changed, _ := values["changed"].([]any)
	switch {
	case slices.Contains(changed, any("result")):
		run += fmt.Sprintf(" %v", values["result"])
		if back, holds := values["returned_to"]; holds && back != nil {
			run += fmt.Sprintf(", back to step %v", back)
		}
	case slices.Contains(changed, any("started_at")):
		run += " started"
	}
	return run
}

func payloadHasMentions(payload any) bool {
	values, _ := payload.(map[string]any)
	mentions, _ := values["mentions"].([]any)
	return len(mentions) > 0
}

func carriesMentionIntents(event model.Event) bool {
	return (event.Type == "comment.created" || event.Type == "comment.edited") && payloadHasMentions(event.Payload)
}

func intentTargetsOf(intents []eventIntent) []string {
	var targets []string
	for _, one := range intents {
		if !slices.Contains(targets, one.intent.Target) {
			targets = append(targets, one.intent.Target)
		}
	}
	return targets
}

func payloadString(payload any, key string) string {
	values, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	value, _ := values[key].(string)
	return value
}

func payloadBool(payload any, key string) bool {
	values, ok := payload.(map[string]any)
	if !ok {
		return false
	}
	value, _ := values[key].(bool)
	return value
}

func payloadStrings(payload any, key string) []string {
	values, _ := payload.(map[string]any)
	items, _ := values[key].([]any)
	found := make([]string, 0, len(items))
	for _, item := range items {
		if value, ok := item.(string); ok {
			found = append(found, value)
		}
	}
	return found
}

func askAnswerText(payload any) string {
	values, _ := payload.(map[string]any)
	answer := values["answer"]
	written := payloadString(answer, "text")
	return model.AskAnswer{Selected: payloadStrings(answer, "selected"), Text: &written}.Line()
}
