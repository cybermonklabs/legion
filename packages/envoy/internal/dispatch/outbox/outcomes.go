package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// fence is what a batch checks before each act it may make only while this process holds the
// publisher hold: the hold's loss deadline (duty.Hold.Deadline), and the id of the take it holds by
// (duty.Hold.TakeID).
type fence interface {
	Deadline() time.Time
	TakeID() uuid.UUID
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

// lostToContextEnd reports whether err is ctx's own end rather than a failure of the work that
// met it: this process stopping, or a window that ran out of time. It is the one test the batch
// makes of a send that came back with nothing of NATS in it (sendChains), that an event's
// destination resolution makes of a read that did not answer (resolveDestinations), and that the
// handover behind a keep makes before it logs a read or a forward that failed (handOverKept),
// since what the stop cut short is the batch's to say and not each of theirs.
func lostToContextEnd(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}

// lateProbe is a probe that had not answered when the batch that made it ended. replaced reports
// whether the client has another connection by now, so that a failed answer says nothing of NATS.
type lateProbe struct {
	answer   <-chan error
	replaced func() bool
}

// probeFails reports whether any of the probes a scan's batches left unanswered finds NATS lost. The
// probes run side by side, so reading them in turn waits no longer than the last one takes.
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

// settlement is what one settle-and-record (publishBatch's settleAndRecord) came to: how many of
// its events it marked published, the owners of those it released - any one of which blocks the batch
// whichever settle it came from (batchResult.blocked) - the owners it recorded, and whether a
// statement of it found the hold another's. It records no owner of a fenced batch
// (result.fenced): a batch a send of which met the publisher hold's deadline is left unrecorded.
type settlement struct {
	published int
	released  map[string]struct{}
	recorded  map[string]struct{}
	lostHold  bool
}

type ownerOutcomes struct {
	owner    string
	events   []*batchEvent
	outcomes []outcome
}

func (d Deps) logRefusedRecord(part *ownerOutcomes, err error) {
	ids := make([]int64, len(part.events))
	for index, event := range part.events {
		ids[index] = event.event.ID
	}
	d.log().Error("dispatch outbox: the database refused the record of an owner's events for its data, so they are sent again",
		"owner", part.owner, "event_ids", ids, "error", err)
}

func refusedForItsData(err error) bool {
	state := store.ReadSQLState(err)
	return state.CardinalityViolation() || state.DataException() || state.IntegrityConstraintViolation() ||
		state.ProgramLimitExceeded() || state.Is(pgerrcode.RaiseException)
}

type outcomeState string

const (
	// published: every destination of the event is reached, or refused for good (sendState
	// refused), so no retry is left to make.
	published outcomeState = "published"
	backedOff outcomeState = "backed_off"
	// blocked: the event reached what it could, and a destination of it waits on an earlier event
	// of its owner that has not reached it, or a copy of it waits on a mention still being sent
	// (sendState waiting), or both. It falls due when the earliest of its blockers does, and
	// mentionPendingDelay after the record at the latest when a copy waits on a mention, with no
	// attempt counted, and its sends then follow its blockers'. Nothing failed, so waiting on a
	// mention cannot run the event to its dead-letter count.
	blocked outcomeState = "blocked"
	// released: the event was not tried to the end, because NATS was unreachable, the
	// connection was replaced or the process is stopping, so it is due again at once. It counts an
	// attempt only where the role service's answer was lost.
	released outcomeState = "released"
	// owedAgain: the event was not due, and the batch read its destinations only to hold its
	// owner's later events back (planChains); the record writes what it owes now (owed_keys) and
	// the owner's last_seq the batch read (owed_seq), and nothing of its schedule or its attempts.
	// A write since its last record already holds a mention's copy, by moving the owner's last_seq
	// past that record's owed_seq (model.MentionCopyHolderSQL); this record ends that hold. An
	// event with no mark can gain a destination by such a write, a route that moved or a follower
	// added, and the record then names it, so that it holds the copy as it holds the owner's later
	// events.
	owedAgain outcomeState = "owed_again"
)

type outcome struct {
	id    int64
	state outcomeState
	// reached is every destination the batch reached, in the order of the event's destinations,
	// and refused every one NATS refused for good, with its error (sendState refused).
	reached []string
	refused []refusedDestination
	// unrecorded are those of reached that the record leaves out of published_destinations
	// (unrecordedCopies).
	unrecorded []unrecordedCopy
	batched    []string
	// attempts and failure are the backed-off event's attempt count and why it failed.
	attempts int
	failure  string
	// delay is how long after the record a backed-off event falls due, or a blocked one whose
	// blocker was backed off by the same batch or whose mention is still being sent; until is when
	// a blocked one whose blocker was not due falls due, on the database's clock. A blocked event
	// falls due at the earlier of the two.
	delay            *time.Duration
	until            *time.Time
	owed             []string
	owedKnown        bool
	owedSeq          int
	accountedIntents []string

	recipients []eventRecipient
	// unmarked is that the batch read the event with no mark. Another holder can have settled the
	// event's recipients since, and the record then leaves it open for them (recordBatch).
	unmarked bool

	earlierTrace bool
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
		if !event.owes(dest, reached, refused) {
			continue
		}
		if key := dest.owedKey(); !slices.Contains(owed, key) {
			owed = append(owed, key)
		}
	}
	return owed
}

func (e *batchEvent) owes(dest destination, reached []string, refused []refusedDestination) bool {
	if e.delivered.has(dest.subject) || slices.Contains(reached, dest.subject) {
		return false
	}
	if slices.ContainsFunc(refused, func(r refusedDestination) bool { return r.subject == dest.subject }) {
		return false
	}
	return (dest.forward == nil || dest.forward.skip == "") && !e.skippedSubject(dest.subject)
}

func (d destination) owedKey() string {
	key := d.key()
	switch {
	case d.intent != nil:
		return intentKey(*d.intent, "")
	case d.role != "":
		return subjectnames.OldForm(d.subject)
	case key == ownerTopicKey:
		return model.OwedTopicFamily
	default:
		return key
	}
}

func (o outcome) marks(holds bool) bool {
	return o.state == published && (holds || len(o.batched) == 0)
}

type refusedDestination struct {
	subject string
	err     string
}

// settleEvent returns what event, sent by its batch, came to. An event that could not be read is
// backed off. One with a send that met a lost connection or the process stopping is released, and
// so is one whose destinations could not all be resolved because the process is stopping
// (batchEvent.resolveLost); releaseUnacknowledged releases one whose sends NATS did not acknowledge
// too. One with a send that met the hold's deadline settles as released as well, but its batch is
// left unrecorded, not released (scanBatch): that outcome is never written. One whose destinations
// could not all be resolved otherwise, or a send of which NATS answered with a failure, is backed
// off - below ERROR when every failure behind it is a role forward its holder's resolution held
// pending (waitForHolders), since such an event is waiting for a session, not failing. Otherwise
// one with a destination held back, or a copy held back for a mention still being sent (sendState
// waiting), is blocked: on its blockers (holdBack), and for mentionPendingDelay at most when a copy
// of it waits on a mention; and one with neither is published. A destination NATS refused for good
// (sendState refused) is neither a failure nor a hold: the outcome carries it, with its error, for
// refused_destinations, so an event whose sends all reached their destinations or were refused is
// published and never sent again. A copy the batch made no send to at all is neither of the two
// either: one D4 skipped, the comment its mention's intent having delivered it (sendState skipped),
// is recorded nowhere and the event is published with that subject in neither list; one waiting for
// a mention still being sent blocks the event with no attempt counted and nothing logged as a
// failure. A held-back copy so blocks the event only when no send of it failed or was lost: a
// denied or failed send backs the event off with its attempt counted, and a lost one releases it,
// as they would without the mention.
func (d Deps) settleEvent(event *batchEvent, releaseUnacknowledged bool) (result outcome) {
	result = outcome{id: event.event.ID}
	if event.failure != nil {
		return d.backOff(result, event.pendingEvent, event.failureLog, event.failure)
	}
	defer func() { writeRoleSends(event, result.state) }()
	for subject := range event.directRefusals {
		if event.refused[subject] != invalidDirectSubject {
			result.refused = append(result.refused, refusedDestination{subject: subject, err: invalidDirectSubject})
		}
	}
	var failures []error
	// holds are the forwards behind those failures that are a holder's hold and nothing else: an
	// event all of whose failures are holds is a wait rather than a failure.
	var holds []*roleForward
	if event.resolveErr != nil {
		failures = append(failures, event.resolveErr)
	}
	release := event.resolveLost
	awaitService, awaitWindow := 0, 0
	// waits is a copy of this event that waits for a mention of its comment still being sent, or for a
	// running controller (sendState waiting): it blocks the event and costs it no attempt.
	waits, waitsOn := false, "a mention's delivery"
	blockers := slices.Clone(event.held)
	answerLost := false
	for _, send := range event.sends {
		answerLost = answerLost || send.dest.forward.answerLost()
		switch send.state {
		case reached:
			result.reached = append(result.reached, send.dest.subject)
			if send.batched || send.dest.forward.storedByRoleService() {
				result.batched = append(result.batched, send.dest.subject)
			}
		case refused:
			result.refused = append(result.refused, refusedDestination{subject: send.dest.subject, err: send.err.Error()})
		case failed:
			if releaseUnacknowledged && send.connection {
				release = true
				continue
			}
			if hold := send.heldByHolder(); hold != nil {
				holds = append(holds, hold)
			} else if send.awaitsRoleService() {
				awaitService++
			} else if errors.As(send.err, new(sendWindowWait)) {
				awaitWindow++
			}
			failures = append(failures, fmt.Errorf("%s %q: %w", send.dest.label, send.dest.id, send.err))
		case held:
			// A copy held behind another copy of this event is settled by that one, which failed
			// or waits: this event's outcome, still unwritten, would read as a release (holdBack).
			if send.heldBy != event {
				blockers = append(blockers, blocker{event: send.heldBy})
			}
		case skipped:
			// Sent to nobody and recorded nowhere: the mention's own intent delivered this comment
			// to that session (D4, decidePostIntentCopy). The subject goes into neither
			// published_destinations nor refused_destinations - that record is what says the
			// session was sent the event (deliveryaudit, deliveredGraph) - and the
			// event is published all the same, this copy being nothing it still owes (owedKeys).
		case waiting:
			// Sent to nobody yet: a mention of this comment is still being sent to that session,
			// so the copy behind it is decided again on the next try (decidePostIntentCopy). It
			// is no failure of the bus and no destination reached, so the event is blocked on it
			// and the subject stays owed (owedKeys).
			waits = true
			if errors.Is(send.err, errNoRunningController) {
				waitsOn = "a running controller"
			}
		default:
			release = true
		}
	}
	if release {
		d.log().Info("dispatch outbox: event released", "event_id", event.event.ID, "error", errors.Join(failures...))
		result.state = released
		if answerLost {
			result.attempts = d.countAttempt(event.pendingEvent)
		}
		return result
	}
	switch {
	case len(failures) > 0:
		switch cause := errors.Join(failures...); {
		case len(holds) == len(failures):
			return d.waitForHolders(result, event.pendingEvent, holds, cause)
		case len(holds)+awaitWindow == len(failures):
			d.log().Info(eventAwaitsSendWindow, "event_id", event.event.ID, "error", cause)
			return d.backOffAttempt(result, event.pendingEvent, cause)
		case len(holds)+awaitService+awaitWindow == len(failures):
			d.log().Info(eventAwaitsRoleService, "event_id", event.event.ID, "error", cause)
			return d.backOffAttempt(result, event.pendingEvent, cause)
		}
		return d.backOff(result, event.pendingEvent, "dispatch outbox: publish event", errors.Join(failures...))
	case len(blockers) > 0 || waits:
		if len(blockers) > 0 {
			result = holdBack(result, blockers)
		} else {
			d.log().Debug("dispatch outbox: event waits on "+waitsOn, "event_id", event.event.ID)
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

// backOff logs the event's failure at ERROR under what, to the outbox's logger (Deps.Logger), and
// backs it off (backOffAttempt).
func (d Deps) backOff(result outcome, item pendingEvent, what string, cause error) outcome {
	d.log().Error(what, "event_id", item.event.ID, "error", cause)
	return d.backOffAttempt(result, item, cause)
}

// waitForHolders reports an event every failure of which is a role forward its holder's
// resolution held pending, and backs it off exactly as backOff does. Nothing was sent and nothing
// failed: the event is waiting for each holder to answer, so the line is below ERROR and names
// the holders and the states they were held on, and an operator who greps ERROR or alerts on the
// publish-failure counter is not paged for an agent that stopped typing (dispatch://INFRA-392).
// An event with one hold and one real failure is a failure and goes through backOff.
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

func (d Deps) countAttempt(item pendingEvent) int {
	attempts := item.attempts + 1
	if attempts == retry.DeadLetterAttempts {
		d.log().Error("dispatch outbox: event reached dead-letter threshold", "event_id", item.event.ID, "attempts", attempts)
	}
	return attempts
}

// backOffAttempt returns result backed off by retry.Delay of the attempt it now counts, which the
// record adds to the database's clock.
func (d Deps) backOffAttempt(result outcome, item pendingEvent, cause error) outcome {
	result.state = backedOff
	result.attempts = d.countAttempt(item)
	result.delay = new(retry.Delay(result.attempts))
	result.failure = cause.Error()
	return result
}

// holdBack returns result blocked on blockers: due when the earliest of them is, so that it is read
// again beside its blocker and sent after it, rather than read at every wake while the blocker
// waits out a back-off. A blocker of the same batch that was released releases it too. Every
// blocker that carries an event is an earlier event of the same owner, settled before this one
// in the owner's own id order (publishBatch), and never the held event itself (planChains), so
// the outcome read of it is one the batch has written: an event's own unwritten outcome would
// read released here, on its zero state.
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

// deferPastWindow returns the outcomes of the due events a batch chose but did not read: those of
// an owner with more than batchSize unpublished events whose first batchSize, every one read, are
// none of them due. Such an event waits on the earliest back-off of that window, the first moment
// the owner's window can move, rather than leave its owner chosen at every wake with nothing to
// send. An owner whose window the batch's cap cut short is left alone: the rest of its window is
// the next batch's.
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

type closedEvents struct {
	ids               []int64
	unaccountedIntent []int64
}

type recordedEvents struct {
	closed  closedEvents
	updated []int64
}

// recordBatch's row of a role also takes the end of the try that the batch opened (openRoleTries), which $34 names by
// its time. Another time there is a later holder's open try, and stays. A copy that the batch did not try has its first
// try taken back. Where the write fails, the batch's tries stay open, and count as doubts.
func recordBatch(ctx context.Context, deps Deps, outcomes []outcome, holder uuid.UUID, reached graphWrite) (holds bool, events recordedEvents, err error) {
	if len(outcomes) == 0 {
		return true, recordedEvents{}, nil
	}
	ids := make([]int64, 0, len(outcomes))
	states := make([]string, 0, len(outcomes))
	attempts := make([]*int32, 0, len(outcomes))
	delays := make([]*float64, 0, len(outcomes))
	until := make([]*time.Time, 0, len(outcomes))
	failures := make([]*string, 0, len(outcomes))
	owedKnown := make([]bool, 0, len(outcomes))
	batched := make([]bool, 0, len(outcomes))
	owedSeqs := make([]int32, 0, len(outcomes))
	var reachedIDs []int64
	var reachedTopics []string
	var reachedBatched []bool
	var owedIDs []int64
	var owed []string
	var refusedIDs []int64
	var refusedSubjects, refusedErrors []string
	accounted := []string{}
	var recipientIDs, recipientPlaces []int64
	var recipientKinds, recipientAddressees, recipientReasons []string
	var recipientFollows, recipientBatched []bool
	var closing []int64
	var recipientTries []*float64
	var recipientTryReasons []string
	var recipientTryUnknown []bool
	for _, result := range outcomes {
		ids = append(ids, result.id)
		if result.unmarked && result.state == published {
			closing = append(closing, result.id)
		}
		states = append(states, string(result.state))
		var attempt *int32
		var failure *string
		if result.attempts > 0 {
			attempt = new(int32(result.attempts))
		}
		if result.state == backedOff {
			failure = new(result.failure)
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
			if slices.ContainsFunc(result.unrecorded, func(left unrecordedCopy) bool { return left.subject == topic }) {
				continue
			}
			reachedIDs = append(reachedIDs, result.id)
			reachedTopics = append(reachedTopics, topic)
			reachedBatched = append(reachedBatched, slices.Contains(result.batched, topic))
		}
		owedKnown = append(owedKnown, result.owedKnown)
		batched = append(batched, len(result.batched) != 0)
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
		accounted = append(accounted, result.accountedIntents...)
		for _, row := range result.recipients {
			recipientIDs = append(recipientIDs, result.id)
			recipientKinds = append(recipientKinds, row.Kind)
			recipientAddressees = append(recipientAddressees, row.Addressee)
			recipientReasons = append(recipientReasons, row.Reason)
			recipientPlaces = append(recipientPlaces, int64(row.Place))
			recipientFollows = append(recipientFollows, row.Follows)
			recipientBatched = append(recipientBatched, row.Batched)
			recipientTryUnknown = append(recipientTryUnknown, result.earlierTrace)
			var ago *float64
			reason := ""
			if row.try != nil {
				ago, reason = new(row.try.ago.Seconds()), row.try.reason
			}
			recipientTries = append(recipientTries, ago)
			recipientTryReasons = append(recipientTryReasons, reason)
		}
	}
	args := []any{publisherHold, holder, ids, states, attempts, delays, until, failures, reachedIDs, reachedTopics,
		owedKnown, owedIDs, owed, owedSeqs, refusedIDs, refusedSubjects, refusedErrors, invalidDirectSubject, batched, reachedBatched, deps.take,
		recipientIDs, recipientKinds, recipientAddressees, recipientReasons, recipientPlaces, recipientFollows, recipientBatched, closing,
		recipientTries, recipientTryReasons, rolesend.MaybeStored, recipientTryUnknown, deps.triesOpenedAt, accounted}
	arms, stored, err := graphstore.WriteArmsWhere(len(args)+1, reached.nodes, reached.tuples, reached.claims,
		graphstore.ConditionalTuples{Where: `(select mine from event_record_hold)`, Tuples: reached.batched})
	if err != nil {
		return false, recordedEvents{}, fmt.Errorf("record the batch's outcome: %w", err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	args = append(args, stored...)
	var recordedWarnings, leftOpen []int64
	batch := &pgx.Batch{}
	batch.Queue(`select from events where id = any($1::bigint[]) order by id for no key update`, ids)
	batch.Queue(`
		with event_record_hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and token_write = $21 and expires_at > now()
			) as mine
		), outcome as (
			select o.id, settled.state, o.attempts, o.delay, o.until, o.failure, o.owed_known, o.owed_seq,
			       settled.state = 'published' and (h.mine or not o.batched) as marked
			from unnest($3::bigint[], $4::text[], $5::int[], $6::float8[], $7::timestamptz[], $8::text[], $11::bool[], $14::int[], $19::bool[])
				as o(id, state, attempts, delay, until, failure, owed_known, owed_seq, batched)
			cross join event_record_hold h
			cross join lateral (select case
				when o.id = any($29::bigint[]) and exists (select from event_recipients_written w where w.event_id = o.id) then 'released'
				else o.state end as state) settled
		), reached as (
			select id, array_agg(topic order by position) as topics
			from unnest($9::bigint[], $10::text[], $20::bool[]) with ordinality as r(id, topic, batched, position)
			cross join event_record_hold h
			where h.mine or not batched
			group by id
		), owed as (
			select id, array_agg(key order by position) as keys
			from unnest($12::bigint[], $13::text[]) with ordinality as w(id, key, position)
			group by id
		), refused as (
			select id, jsonb_object_agg(subject, reason) as subjects
			from unnest($15::bigint[], $16::text[], $17::text[]) as f(id, subject, reason)
			group by id
		), recipient as (
			select r.*
			from unnest($22::bigint[], $23::text[], $24::text[], $25::text[], $26::bigint[], $27::boolean[], $28::boolean[],
				$30::float8[], $31::text[], $33::boolean[])
				as r(id, kind, addressee, reason, place, follows_thread, batched, tried_ago, try_reason, first_try_unknown)
			cross join event_record_hold h
			where h.mine or not r.batched
		), ordered as materialized (
			select o.*, h.mine, r.topics, w.keys, f.subjects
			from outcome o
			cross join event_record_hold h
			left join reached r on r.id = o.id
			left join owed w on w.id = o.id
			left join refused f on f.id = o.id
			order by o.id offset 0
		), recorded as materialized (
			select o.id as event_id, s.closed, case when s.warning then o.id end as warning_id
			from ordered o
			cross join lateral event_delivery_record(o.id, o.state, o.attempts, o.delay, o.until, o.failure,
				o.topics, o.subjects, o.owed_known, o.keys, o.owed_seq, o.marked, o.mine,
				o.id in (select id from recipient), $18) s
			where s.recorded
		), recipients as (
			insert into event_recipients as held (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread,
				first_tried_at, last_try_reason, first_try_unknown)
			select e.id, r.kind, r.addressee, r.reason, r.place,
			       `+model.PersonWordsSQL("e")+`, false, e.created_at, r.follows_thread,
			       now() - make_interval(secs => r.tried_ago), nullif(r.try_reason, ''), r.first_try_unknown
			from recipient r
			join events e on e.id = r.id
			where r.tried_ago is not null or r.id in (select event_id from recorded)
			order by r.id, r.kind, r.addressee
			on conflict (event_id, addressee_kind, md5(addressee)) do update set
				first_tried_at = case
					when excluded.first_tried_at is null then nullif(held.first_tried_at, $34)
					else coalesce(held.first_tried_at, excluded.first_tried_at)
				end,
				last_try_reason = case
					when excluded.first_tried_at is null or held.last_try_reason = $32 then held.last_try_reason
					else excluded.last_try_reason
				end,
				open_try_at = nullif(held.open_try_at, $34)
			where excluded.first_tried_at is not null or held.open_try_at = $34
		)`+arms+`
		select mine, (select array_agg(event_id) from recorded where closed),
			(select array_agg(recorded.event_id) from recorded where recorded.closed and exists (
				select 1 from delivery_intents i where i.event_id = recorded.event_id and i.id <> all($35::text[]::uuid[])
			)),
			(select array_agg(warning_id) from recorded where warning_id is not null),
			(select array_agg(id) from outcome where id = any($29::bigint[]) and state = 'released'),
			(select array_agg(event_id) from recorded)
		from event_record_hold
	`, args...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&holds, &events.closed.ids, &events.closed.unaccountedIntent, &recordedWarnings, &leftOpen, &events.updated)
	})
	if err := deps.lanes.statement(func() error {
		if deadline, ok := ctx.Deadline(); ok {
			left := store.AtLeastMilliseconds(max(time.Until(deadline), time.Millisecond))
			batch.QueuedQueries = slices.Insert(batch.QueuedQueries, 0, &pgx.QueuedQuery{
				SQL: `select set_config('transaction_timeout', $1, true)`, Arguments: []any{strconv.FormatInt(left, 10)},
			})
		}
		return deps.Store.Pool.SendBatch(ctx, batch).Close()
	}); err != nil {
		return false, recordedEvents{}, fmt.Errorf("record the batch's outcome: %w", err)
	}
	deps.EventsPublished.Add(int64(len(events.closed.ids)))
	for index := range outcomes {
		if slices.Contains(leftOpen, outcomes[index].id) {
			outcomes[index].state = released
		}
	}
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session destination", "event_id", id)
	}
	for _, result := range outcomes {
		// Logged whatever the event's state: the batch that publishes it may send that subject nothing.
		for _, left := range result.unrecorded {
			deps.log().Warn("dispatch outbox: a subject is too long for published_destinations, so the event's record leaves it out",
				"event_id", result.id, "kind", left.kind, "reason", left.reason, "bytes", len(left.subject), "copy", left.copied)
		}
	}
	return holds, events, nil
}
