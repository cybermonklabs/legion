package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/roleholder"
)

const maxRoleKeeps = roleholder.MaxRoleKeeps

const keptExpiryReadEvery = 30 * time.Second

const (
	expiryKept        = "kept"
	expiryForwarded   = "forwarded"
	expirySkipped     = "skipped"
	expiryCarried     = "carried"
	expiryUndelivered = "undelivered"
)

func (o *Outbox) passKeptExpiries(ctx context.Context, hold fence) (full, failed bool) {
	readFull, readFailed := o.readKeptExpiries(ctx, hold)
	var marked, markedFull, markedFailed bool
	if o.deps.ReadMarkedExpiries != nil && ctx.Err() == nil && !o.pastDeadline(hold) {
		if err := o.deps.Store.Pool.QueryRow(ctx, `select to_regclass('public.outbox_marked_role_copy_expiries') is not null`).Scan(&marked); err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: inspect marked expiry storage", "error", err)
			}
			markedFailed = true
		} else if marked {
			markedFull, markedFailed = o.readMarkedExpiries(ctx, hold)
		}
	}
	keepFull, keepFailed := o.keepExpiredCopiesAgain(ctx, hold, marked)
	postFull, postFailed := o.postUndeliveredNotes(ctx, hold)
	pruneFailed := o.pruneKeptDeliveryExpiries(ctx, hold)
	return readFull || markedFull || keepFull || postFull, readFailed || markedFailed || keepFailed || postFailed || pruneFailed
}

func (o *Outbox) pruneKeptDeliveryExpiries(ctx context.Context, hold fence) (failed bool) {
	if o.deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false
	}
	if !o.keptDeliveriesPrunedAt.IsZero() && time.Since(o.keptDeliveriesPrunedAt) < keptExpiryReadEvery {
		return false
	}
	prune, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	pruned, err := deleteKeptDeliveryExpiries(prune, o.deps.Store.Pool, o.instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: prune the records of ended kept deliveries", "error", err)
		}
		return true
	}
	o.keptDeliveriesPrunedAt = time.Now()
	if pruned > 0 {
		slog.Info("dispatch outbox: pruned the records of ended kept deliveries past their retention",
			"pruned", pruned, "retention", store.KeptDeliveryExpiryRetention)
	}
	return false
}

func deleteKeptDeliveryExpiries(ctx context.Context, pool *store.Pool, holder uuid.UUID) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from kept_delivery_expiries
		where recorded_at < now() - make_interval(secs => $1)
		  and not (post_kind = 'comment' and `+model.LaterReleasePostSQL("kept_delivery_expiries.post_id")+`)
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
	`, store.KeptDeliveryExpiryRetention.Seconds(), publisherHold, holder)
	return tag.RowsAffected(), err
}

var errNotTheHolder = errors.New("the publisher hold is not this process's")

func holdsPublisherHold(ctx context.Context, tx pgx.Tx, instance uuid.UUID) (bool, error) {
	var mine bool
	err := tx.QueryRow(ctx, `
		select exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
	`, publisherHold, instance).Scan(&mine)
	return mine, err
}

func lockPublisherHold(ctx context.Context, tx pgx.Tx, instance uuid.UUID) (bool, error) {
	var mine bool
	err := tx.QueryRow(ctx, `
		select holder = $2 and expires_at > now() from duty_holds where name = $1 for share
	`, publisherHold, instance).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return mine, err
}

func roleCopySubject(eventID int64, role string) string {
	return fmt.Sprintf("event %d to %s", eventID, role)
}

type holderWrite struct {
	appended      []model.Event
	commitComment model.CommitComment
}

func inHolderTransaction(ctx context.Context, deps Deps, instance uuid.UUID, subject string, write func(context.Context, pgx.Tx) (holderWrite, error)) error {
	if deps.Undelivered == nil {
		return inHolderTransactionUnderSchema(ctx, deps, instance, subject, write)
	}
	return deps.Undelivered.UnderSchema(ctx, func(ctx context.Context) error {
		return inHolderTransactionUnderSchema(ctx, deps, instance, subject, write)
	})
}

func inHolderTransactionUnderSchema(ctx context.Context, deps Deps, instance uuid.UUID, subject string, write func(context.Context, pgx.Tx) (holderWrite, error)) error {
	var written holderWrite
	var fenced pgx.Tx
	err := deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "role-copies", Subject: subject,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			fenced = tx
			if deps.Undelivered != nil {
				fenced = deps.Undelivered.Fence(ctx, tx)
			}
			if mine, err := holdsPublisherHold(ctx, fenced, instance); err != nil {
				return err
			} else if !mine {
				return errNotTheHolder
			}
			deps.runAfterHoldRead()
			var err error
			written, err = write(ctx, fenced)
			return err
		},
		Work: func(ctx context.Context, _ pgx.Tx) error {
			keepHold := func(ctx context.Context, tx pgx.Tx) error {
				if mine, err := lockPublisherHold(ctx, tx, instance); err != nil {
					return err
				} else if !mine {
					return errNotTheHolder
				}
				deps.runAfterHoldLocked()
				return nil
			}
			if written.commitComment != nil {
				return written.commitComment(ctx, keepHold)
			}
			if err := keepHold(ctx, fenced); err != nil {
				return err
			}
			return fenced.Commit(ctx)
		},
	})
	if err != nil {
		return err
	}
	for _, event := range written.appended {
		deps.Broker.Publish(event)
	}
	return nil
}

func endRoleDelivery(ctx context.Context, deps Deps, tx pgx.Tx, end undeliveredCopy) (model.CommitComment, error) {
	var ended bool
	var firstKept time.Time
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(outcome = $3 and keep_attempt <> $4), false), (array_agg(kept_at order by keep_attempt))[1]
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, end.eventID, end.role, expiryUndelivered, end.keeps).Scan(&ended, &firstKept); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		update outbox_role_copy_expiries set settled_at = now(), outcome = $3
		where event_id = $1 and role = $2 and settled_at is null
	`, end.eventID, end.role, expiryUndelivered); err != nil {
		return nil, err
	}
	if ended {
		slog.Info("dispatch outbox: an event that already ended undelivered to a role ended again; nothing more is written about it",
			"event_id", end.eventID, "role", end.role, "keeps", end.keeps, "reason", end.known.Why)
		return nil, nil
	}
	return deps.Undelivered.Queue(ctx, tx, rolesend.End{Role: end.role, Known: end.known, EventID: end.eventID, FirstKept: firstKept})
}

type expiredCopy struct {
	eventID   int64
	role      string
	attempt   int
	sequence  uint64
	dedupeKey string
	failures  int
	claim     time.Time
	markedID  int64

	controllerFeed            bool
	deferredForOrdinaryHolder bool
	triedInVain               bool
}

const failedTrySQL = `(exists (select 1 from events tried where tried.id = c.event_id and tried.attempt_count > 0)
			or exists (select 1 from outbox_role_copy_expiries tried
				where tried.event_id = c.event_id and tried.role = c.role and tried.attempt_count > 0))`

type expiryRecord struct {
	held    expiredCopy
	outcome string
	failed  bool
	delay   time.Duration
}

func (o *Outbox) keepExpiredCopiesAgain(ctx context.Context, hold fence, marked bool) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	claimed, err := claimExpiredCopies(ctx, deps, instance, false)
	if err != nil {
		slog.Error("dispatch outbox: claim ordinary expired copies", "error", err)
		failed = true
	}
	full = len(claimed) == batchSize
	if marked && !o.pastDeadline(hold) {
		isolated, err := claimExpiredCopies(ctx, deps, instance, true)
		if err != nil {
			slog.Error("dispatch outbox: claim marked expired copies", "error", err)
			failed = true
		}
		full = full || len(isolated) == batchSize
		claimed = append(claimed, isolated...)
	}
	if len(claimed) == 0 {
		return full, failed
	}
	var records []expiryRecord
	var cannot []cannotKeep
	defer func() {
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		switch recorded, err := recordExpiredCopies(record, deps, instance, records); {
		case err != nil:
			slog.Error("dispatch outbox: record the expired copies' keeps", "error", err)
		case !recorded:
			slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the expiry pass was not recorded and the rows it claimed are left to the hold's next pass",
				"copies", len(records))
		}
		for _, row := range cannot {
			switch err := recordCannotKeep(record, deps, instance, row); {
			case errors.Is(err, errNotTheHolder):
				slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so a copy that cannot be kept again is left to the hold's next pass",
					"event_id", row.held.eventID, "role", row.held.role, "reason", row.known.Why)
			case err != nil:
				slog.Error("dispatch outbox: record an expired copy that cannot be kept again", "event_id", row.held.eventID, "role", row.held.role, "reason", row.known.Why, "error", err)
			}
		}
	}()
	release := func(held expiredCopy, delay time.Duration) {
		records = append(records, expiryRecord{held: held, delay: delay})
	}
	fail := func(held expiredCopy, answerLost bool) {
		if ctx.Err() != nil && !answerLost {
			release(held, 0)
			return
		}
		failedAttempt(held.failures+1, "expired copy", "event_id", held.eventID, "role", held.role, "keep_attempt", held.attempt)
		records = append(records, expiryRecord{held: held, failed: true})
	}
	type sentKeep struct {
		held    expiredCopy
		item    contracts.Envelope
		forward *roleForward
		answer  <-chan error
		standIn bool
		guarded bool
	}
	attrsOf := func(held expiredCopy) []any {
		return []any{"event_id", held.eventID, "role", held.role, "next_attempt", held.attempt + 1}
	}
	deps.holdDeadline = hold.Deadline
	deps.automaticOrder = &subjectTurns{}
	sender := deps.Publisher.WindowUntil(hold.Deadline)
	handed := newKeptHandovers()
	mayReissueFeed := func(held expiredCopy, item contracts.Envelope) bool {
		if !held.controllerFeed {
			return true
		}
		accepted, err := acceptedControllerFeedForExpiry(ctx, deps, held.eventID, item)
		switch {
		case err != nil:
			slog.Warn("dispatch outbox: read the receipt before reissuing an expired feed", "event_id", held.eventID, "role", held.role, "error", err)
			fail(held, false)
		case accepted:
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
		default:
			return true
		}
		return false
	}
	maySend := func(keep sentKeep) bool {
		held, forward := keep.held, keep.forward
		if held.deferredForOrdinaryHolder && forward.keptFor != "" {
			release(held, keptExpiryReadEvery)
			return false
		}
		suppressed, err := routineRoleCopyToController(ctx, deps, forward.holder, keep.item)
		switch {
		case err != nil:
			slog.Warn("dispatch outbox: could not check the recipient of an expired role copy", "event_id", held.eventID, "role", held.role, "error", err)
			fail(held, false)
		case suppressed:
			release(held, keptExpiryReadEvery)
		default:
			return true
		}
		return false
	}
	send := func(keep sentKeep, item contracts.Envelope) <-chan error {
		if keep.guarded {
			if check, ok := deps.Publisher.(interface {
				FirstCopyTooLarge(contracts.Envelope, string, bus.Keep) error
			}); ok {
				forwarded := item
				forwarded.DedupeKey = contracts.RoleForwardDedupeKey(item, keep.forward.holder)
				subject := contracts.LegacyAgentSubject(keep.forward.holder)
				if err := check.FirstCopyTooLarge(forwarded, bus.ForwardMsgID(forwarded.DedupeKey, subject), bus.Keep{}); err != nil {
					return failedAnswer(err)
				}
			}
		}
		if keep.forward.keptFor != "" {
			return keep.forward.keep(ctx, deps, sender, item, handed)
		}
		return keep.forward.forwardWithin(ctx, deps, sender, item)
	}
	sendStandIn := func(keep *sentKeep) bool {
		if !mayReissueFeed(keep.held, keep.item) || !maySend(*keep) {
			return false
		}
		keep.standIn, keep.answer = true, send(*keep, standInEnvelope(keep.item))
		return true
	}
	var sent []sentKeep
	turns := map[string]<-chan bool{}
	for _, held := range claimed {
		if ctx.Err() != nil {
			release(held, 0)
			continue
		}
		resolution, resolveErr := resolveRole(ctx, deps, held.role)
		event, forward, taken, err := eventKeptAgain(ctx, deps, held, roleResolution{resolution: resolution, err: resolveErr, at: deps.now()})
		switch {
		case errors.Is(err, errIntentCopyWaits):
			release(held, mentionPendingDelay)
			continue
		case err != nil:
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: build an expired copy again from its event", "event_id", held.eventID, "role", held.role, "error", err)
			}
			fail(held, false)
			continue
		case event == nil:
			cannot = append(cannot, cannotKeep{held: held, known: rolesend.Account{Arrival: rolesend.NotDelivered, Why: "the event's row is gone"}})
			continue
		case taken:
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
			continue
		}
		if !mayReissueFeed(held, event.item) {
			continue
		}
		forward.settledKeys, forward.keepAttempt = event.item.MentionDedupeKeys, held.attempt+1
		if forward.skip != "" && resolution.State == roles.Unclaimed {
			cannot = append(cannot, cannotKeep{held: held, known: rolesend.Account{
				Arrival: rolesend.NotDelivered, Own: true,
				Why: "no session holds this role, and its name is too long for a new claim",
			}})
			continue
		}
		if forward.err != nil {
			deps.countRoleForwardHeld(forward.heldState)
			slog.Info("dispatch outbox: an expired copy waits for its role's holder",
				"event_id", held.eventID, "role", held.role, "holder", forward.holder, "holder_state", forward.heldState, "error", forward.err)
			fail(held, false)
			continue
		}
		keep := sentKeep{held: held, item: event.item, forward: forward}
		if forward.service != nil {
			keep.answer, turns[held.role] = forward.keepAgainInTurn(ctx, deps, keep.item, turns[held.role], attrsOf(held))
			sent = append(sent, keep)
			continue
		}
		keep.guarded = deps.ControllerDeliveryGate && forward.keptFor == "" && ordinaryOutboxDelivery(event.item)
		if (forward.skip == "" || held.deferredForOrdinaryHolder) && !maySend(keep) {
			continue
		}
		if forward.skip != "" {
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
			continue
		}
		var refusal error
		if refusal, keep.answer = refusedAtOnce(send(keep, keep.item)); refusal != nil {
			judgeSend(ctx, deps, refusal, "expired copy", attrsOf(held)...)
			if !sendStandIn(&keep) {
				continue
			}
		}
		sent = append(sent, keep)
	}
	for _, item := range sent {
		attrs := attrsOf(item.held)
		err := awaitExpirySend(ctx, item.forward, item.answer, item.guarded)
		if errors.Is(err, bus.ErrAutomaticDeliveryIneligible) || errors.Is(err, bus.ErrDeliveryPermitLost) {
			release(item.held, keptExpiryReadEvery)
			continue
		}
		var verdict sendVerdict
		if !item.standIn {
			if verdict = judgeSend(ctx, deps, err, "expired copy", attrs...); verdict.outcome == sendRefused && item.forward.service == nil {
				if !sendStandIn(&item) {
					continue
				}
				err = awaitExpirySend(ctx, item.forward, item.answer, item.guarded)
			}
		}
		switch {
		case !item.standIn:
		case errors.Is(err, bus.ErrAutomaticDeliveryIneligible), errors.Is(err, bus.ErrDeliveryPermitLost):
			verdict = sendVerdict{outcome: sendReleased, delay: keptExpiryReadEvery}
		case err == nil:
			slog.Warn("dispatch outbox: the stand-in of an expired copy went out with the payload left out", attrs...)
			verdict = sendVerdict{outcome: sendReached}
		case errors.Is(err, bus.ErrRefused):
			slog.Error("dispatch outbox: the stand-in of an expired copy was refused too", append(attrs, "error", err)...)
			verdict = sendVerdict{outcome: sendRefused}
		default:
			verdict = judgeSend(ctx, deps, err, "the stand-in of an expired copy", attrs...)
		}
		switch verdict.outcome {
		case sendReached:
			kept := item.forward.keptFor != "" || item.forward.storedByRoleService()
			switch {
			case kept && item.held.deferredForOrdinaryHolder:
				release(item.held, keptExpiryReadEvery)
			case kept:
				records = append(records, expiryRecord{held: item.held, outcome: expiryKept})
			default:
				records = append(records, expiryRecord{held: item.held, outcome: expiryForwarded})
			}
		case sendRefused:
			if item.held.controllerFeed {
				fail(item.held, false)
				continue
			}
			cannot = append(cannot, cannotKeep{held: item.held, known: rolesend.Account{Arrival: rolesend.NotDelivered, Why: undeliveredRefused(err)}})
		case sendEnded:
			answer, _ := endedForGood(err)
			cannot = append(cannot, cannotKeep{held: item.held, known: rolesend.TellAnswer(deps.earlierTryCause(item.held.triedInVain), answer)})
		case sendReleased:
			if item.forward.answerLost() {
				fail(item.held, true)
				continue
			}
			release(item.held, verdict.delay)
		default:
			fail(item.held, item.forward.answerLost())
		}
	}
	return full, failed
}

func awaitExpirySend(ctx context.Context, forward *roleForward, answer <-chan error, guarded bool) error {
	err := awaitForward(ctx, forward, answer)
	var refused *natsgo.APIError
	if guarded && errors.As(err, &refused) && refused.ErrorCode == natsgo.ErrorCode(jetstream.JSErrCodeStreamMessageExceedsMaximum) {
		return errors.Join(bus.ErrTooLarge, err)
	}
	return err
}

type cannotKeep struct {
	held  expiredCopy
	known rolesend.Account
}

func eventKeptAgain(ctx context.Context, deps Deps, held expiredCopy, resolved roleResolution) (event *batchEvent, forward *roleForward, taken bool, err error) {
	read, err := readEvents(ctx, deps, []int64{held.eventID})
	if err != nil || len(read) == 0 {
		return nil, nil, false, err
	}
	event = read[0]
	if event.item, err = envelope(event.event, event.slug, nil); err != nil {
		return nil, nil, false, err
	}
	var notices placedNotices
	if err := notices.add(event); err != nil {
		return nil, nil, false, err
	}
	notices.hideOrigins(ctx, deps)
	event.item.Topic = subjectnames.RoleTopic(held.role)
	if event.event.Type != model.ControllerFeedEventType {
		event.item.DedupeKey = held.dedupeKey
	}
	event.item = classifyOutboxRoleCopy(event.item, event.event, held.role)
	if held.deferredForOrdinaryHolder && !resolved.live() {
		deps.RoleSender = nil
	}
	forward = eventRoleForward(deps, event, held.role, resolved)
	holder := ""
	if forward.service != nil {
		holder = forward.holder
		if held.deferredForOrdinaryHolder {
			forward.service.connectedOnly = true
		}
	}
	if !carriesMentionIntents(event.event) {
		return event, forward, false, nil
	}
	found := &lookups{eventIntents: map[int64][]eventIntent{}}
	if err := loadEventIntents(ctx, deps.Store.Pool, deps.relaying, []int64{held.eventID}, found); err != nil {
		return nil, nil, false, err
	}
	intents := found.intentsOfEvent(held.eventID)
	if targets := intentTargetsOf(intents); len(targets) > 0 {
		comment, _ := commentOf(event.event)
		taken, event.item.MentionDedupeKeys, err = decideRoleIntentCopy(ctx, deps, comment.ID, held.eventID, held.role, holder, targets, lostAnswersOf(intents))
	}
	return event, forward, taken, err
}

// expiryClaim is how long a pass's claim keeps an expired copy's row out of every other pass: the
// claim is a next_attempt_at of its own, so a pass that dies before it records its rows leaves them
// claimed for no longer than this.
const expiryClaim = time.Minute

// The last order by is what keeps a role's events in order: an update returns its rows in any order.
const expiryClaimQuery = `
		with claimed as (
			update outbox_role_copy_expiries set next_attempt_at = now() + $2
			where (event_id, role, keep_attempt) in (
				select pending.event_id, pending.role, pending.keep_attempt from outbox_role_copy_expiries pending
				where pending.settled_at is null and (pending.next_attempt_at is null or pending.next_attempt_at <= now())
				  and exists (select 1 from duty_holds where name = $3 and holder = $4 and expires_at > now())
				  and not exists (
					select 1 from outbox_role_copy_expiries ended
					where ended.event_id = pending.event_id and ended.role = pending.role and ended.outcome = $5
				  )
				order by pending.received_at
				limit $1
				for update of pending skip locked
			)
			returning event_id, role, keep_attempt, copy_sequence, dedupe_key, attempt_count, next_attempt_at, received_at
		)
		select c.event_id, c.role, c.keep_attempt, c.copy_sequence, c.dedupe_key, c.attempt_count, c.next_attempt_at,
			coalesce(e.type = '` + model.ControllerFeedEventType + `', false), ` + failedTrySQL + `, 0::bigint
		from claimed c left join events e on e.id = c.event_id
		order by c.received_at, c.copy_sequence
	`

const markedExpiryClaimQuery = `
		with claimed as (
			update outbox_marked_role_copy_expiries set next_attempt_at = now() + $2
			where id in (
				select pending.id from outbox_marked_role_copy_expiries pending
				where pending.settled_at is null and (pending.next_attempt_at is null or pending.next_attempt_at <= now())
				  and exists (select 1 from duty_holds where name = $3 and holder = $4 and expires_at > now())
				order by pending.received_at, pending.id
				limit $1
				for update of pending skip locked
			)
			returning id, event_id, role, keep_attempt, copy_sequence, dedupe_key, attempt_count, next_attempt_at, received_at
		)
		select c.event_id, c.role, c.keep_attempt, c.copy_sequence, c.dedupe_key, c.attempt_count, c.next_attempt_at, false,
			` + failedTrySQL + `, c.id
		from claimed c order by c.received_at, c.copy_sequence, c.id
	`

func claimExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID, marked bool) ([]expiredCopy, error) {
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	query := markedExpiryClaimQuery
	args := []any{batchSize, expiryClaim, publisherHold, instance}
	if !marked {
		query, args = expiryClaimQuery, append(args, expiryUndelivered)
	}
	rows, err := deps.Store.Pool.Query(claim, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredCopy, error) {
		var held expiredCopy
		var sequence int64
		if err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey,
			&held.failures, &held.claim, &held.controllerFeed, &held.triedInVain, &held.markedID); err != nil {
			return expiredCopy{}, err
		}
		held.deferredForOrdinaryHolder = held.markedID != 0
		held.sequence = uint64(sequence)
		return held, nil
	})
}

const expiryRecordQuery = `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $9 and holder = $8 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($1::bigint[], $2::text[], $3::int[], $4::timestamptz[], $5::text[], $6::interval[], $7::bool[], $10::bigint[])
				as o(event_id, role, keep_attempt, claim, outcome, retry_after, counted, marked_id)
		), recorded as (
			update %s x set
				settled_at = case when o.outcome is not null then now() end,
				outcome = o.outcome,
				attempt_count = x.attempt_count + case when o.counted then 1 else 0 end,
				next_attempt_at = case when o.outcome is null then now() + o.retry_after end
			from outcome o
			cross join hold h
			where %s
				and x.settled_at is null and x.next_attempt_at = o.claim and h.mine
		)
		select mine from hold
	`

func recordExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID, records []expiryRecord) (bool, error) {
	var ordinary, marked []expiryRecord
	for _, record := range records {
		if record.held.markedID == 0 {
			ordinary = append(ordinary, record)
		} else {
			marked = append(marked, record)
		}
	}
	heldOrdinary, ordinaryErr := recordExpiryBatch(ctx, deps, instance, ordinary, false)
	heldMarked, markedErr := recordExpiryBatch(ctx, deps, instance, marked, true)
	return heldOrdinary && heldMarked, errors.Join(ordinaryErr, markedErr)
}

func recordExpiryBatch(ctx context.Context, deps Deps, instance uuid.UUID, records []expiryRecord, marked bool) (bool, error) {
	if len(records) == 0 {
		return true, nil
	}
	eventIDs := make([]int64, 0, len(records))
	roles := make([]string, 0, len(records))
	attempts := make([]int, 0, len(records))
	claims := make([]time.Time, 0, len(records))
	outcomes := make([]*string, 0, len(records))
	retryAfter := make([]*time.Duration, 0, len(records))
	counted := make([]bool, 0, len(records))
	markedIDs := make([]int64, 0, len(records))
	for _, record := range records {
		eventIDs = append(eventIDs, record.held.eventID)
		roles = append(roles, record.held.role)
		attempts = append(attempts, record.held.attempt)
		claims = append(claims, record.held.claim)
		counted = append(counted, record.failed)
		markedIDs = append(markedIDs, record.held.markedID)
		if record.outcome != "" {
			outcomes = append(outcomes, new(record.outcome))
		} else {
			outcomes = append(outcomes, nil)
		}
		switch {
		case record.failed:
			retryAfter = append(retryAfter, new(retry.Delay(record.held.failures+1)))
		case record.delay > 0:
			retryAfter = append(retryAfter, new(record.delay))
		default:
			retryAfter = append(retryAfter, nil)
		}
	}
	var holds bool
	table := "outbox_role_copy_expiries"
	match := "x.event_id = o.event_id and x.role = o.role and x.keep_attempt = o.keep_attempt"
	if marked {
		table, match = "outbox_marked_role_copy_expiries", "x.id = o.marked_id"
	}
	if err := deps.Store.Pool.QueryRow(ctx, fmt.Sprintf(expiryRecordQuery, table, match),
		eventIDs, roles, attempts, claims, outcomes, retryAfter, counted, instance, publisherHold, markedIDs).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

func recordCannotKeep(ctx context.Context, deps Deps, instance uuid.UUID, row cannotKeep) error {
	held := row.held
	return inHolderTransaction(ctx, deps, instance, roleCopySubject(held.eventID, held.role), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if held.markedID != 0 {
			return endMarkedRoleDelivery(ctx, deps, tx, row)
		}
		var carried bool
		if err := tx.QueryRow(ctx, `
			select exists (
				select 1 from outbox_role_copy_expiries other, outbox_role_copy_expiries ending
				where ending.event_id = $1 and ending.role = $2 and ending.keep_attempt = $3
				  and other.event_id = $1 and other.role = $2 and other.keep_attempt <> $3
				  and (other.settled_at is null
				       or (other.outcome = any($4) and other.settled_at >= ending.received_at))
			)
		`, held.eventID, held.role, held.attempt, []string{expiryKept, expiryForwarded, expirySkipped}).Scan(&carried); err != nil {
			return holderWrite{}, err
		}
		outcome := expiryUndelivered
		if carried {
			outcome = expiryCarried
		}
		tag, err := tx.Exec(ctx, `
			update outbox_role_copy_expiries set settled_at = now(), outcome = $5
			where event_id = $1 and role = $2 and keep_attempt = $3 and settled_at is null and next_attempt_at = $4
		`, held.eventID, held.role, held.attempt, held.claim, outcome)
		if err != nil || tag.RowsAffected() == 0 {
			return holderWrite{}, err
		}
		if carried {
			slog.Info("dispatch outbox: an expired copy that cannot be kept again is settled carried; another copy of the event carries its delivery to the role",
				"event_id", held.eventID, "role", held.role, "attempt", held.attempt, "sequence", held.sequence, "reason", row.known.Why)
			return holderWrite{}, nil
		}
		commit, err := endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: held.eventID, role: held.role, keeps: held.attempt, known: row.known})
		return holderWrite{commitComment: commit}, err
	})
}

func endMarkedRoleDelivery(ctx context.Context, deps Deps, tx pgx.Tx, row cannotKeep) (holderWrite, error) {
	held := row.held
	var keptAt time.Time
	err := tx.QueryRow(ctx, `
		update outbox_marked_role_copy_expiries set settled_at = now(), outcome = $3
		where id = $1 and settled_at is null and next_attempt_at = $2
		returning kept_at
	`, held.markedID, held.claim, expiryUndelivered).Scan(&keptAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return holderWrite{}, nil
	}
	if err != nil {
		return holderWrite{}, err
	}
	var ended bool
	if err := tx.QueryRow(ctx, `
		select exists (select from outbox_role_copy_expiries
			where event_id = $1 and role = $2 and outcome = $3)
			or exists (select from outbox_marked_role_copy_expiries
			where event_id = $1 and role = $2 and outcome = $3 and id <> $4)
	`, held.eventID, held.role, expiryUndelivered, held.markedID).Scan(&ended); err != nil || ended {
		return holderWrite{}, err
	}
	commit, err := deps.Undelivered.Queue(ctx, tx, rolesend.End{Role: held.role, Known: row.known, EventID: held.eventID, FirstKept: keptAt})
	return holderWrite{commitComment: commit}, err
}
