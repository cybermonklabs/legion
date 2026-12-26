//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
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

var RoleCopyExpiryOutcomes = []string{expiryKept, expiryForwarded, expirySkipped, expiryCarried, expiryUndelivered}

func (o *Outbox) passKeptExpiries(ctx context.Context, hold fence) (full, failed bool) {
	readFull, readFailed := o.readKeptExpiries(ctx, hold)
	endsFull, endsFailed := o.settleRecordedKeptEnds(ctx, hold)
	keepFull, keepFailed := o.keepExpiredCopiesAgain(ctx, hold)
	postFull, postFailed := o.postUndeliveredNotes(ctx, hold)
	pruneFailed := o.pruneKeptDeliveryExpiries(ctx, hold)
	return readFull || endsFull || keepFull || postFull, readFailed || endsFailed || keepFailed || postFailed || pruneFailed
}

const recordedKeptEndsQuery = `
	select k.envelope_id, k.role, k.post_kind, k.post_id::text from kept_delivery_expiries k
	where k.post_kind = 'comment' and exists (select 1 from comment_deliveries d where ` + store.KeptAttemptQueuedSQL + `)
	order by k.recorded_at, k.envelope_id, k.role, k.post_id
	limit $1`

func (o *Outbox) settleRecordedKeptEnds(ctx context.Context, hold fence) (full, failed bool) {
	if o.deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	read, cancel := context.WithTimeout(ctx, recordTimeout)
	rows, err := o.deps.Store.Pool.Query(read, recordedKeptEndsQuery, batchSize)
	var ends []store.KeptDeliveryExpiry
	if err == nil {
		ends, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.KeptDeliveryExpiry, error) {
			var end store.KeptDeliveryExpiry
			return end, row.Scan(&end.EnvelopeID, &end.Role, &end.PostKind, &end.PostID)
		})
	}
	cancel()
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the ends of kept copies an earlier build recorded and left", "error", err)
		}
		return false, true
	}
	for _, end := range ends {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, false
		}
		if err := settleRecordedKeptEnd(ctx, o.deps, o.instance, end); err != nil {
			if errors.Is(err, errNotTheHolder) {
				slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the ends of kept copies an earlier build recorded are left to the hold's next pass",
					"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID)
				return false, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: settle the attempts under the end of a kept copy an earlier build recorded",
					"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID, "error", err)
			}
			return false, true
		}
	}
	return len(ends) == batchSize, false
}

func settleRecordedKeptEnd(ctx context.Context, deps Deps, instance uuid.UUID, end store.KeptDeliveryExpiry) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	post := listenerwire.DispatchPost{Kind: end.PostKind, ID: end.PostID}
	var settled int
	var forward bool
	if err := inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+end.Role)
		if err != nil || !held {
			return nil, err
		}
		if err := attempts.enterUpdate(ctx, deps, tx); err != nil {
			return nil, err
		}
		var found bool
		if forward, found, err = store.ReadKeptDeliveryExpiry(ctx, tx, end); err != nil || !found {
			return nil, err
		}
		var receipts []model.Event
		settled, receipts, err = attempts.failCarried(ctx, deps, tx, post, end.EnvelopeID, forward)
		return receipts, err
	}); err != nil {
		return err
	}
	slog.Info("dispatch outbox: the end of a kept copy an earlier build recorded and left is settled; its unanswered attempts are settled undelivered",
		"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID, "forward_unconfirmed", forward, "settled", settled)
	return nil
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
	pruned, err := store.PruneKeptDeliveryExpiries(prune, o.deps.Store.Pool, publisherHold, o.instance)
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

func inHolderTransaction(ctx context.Context, deps Deps, instance uuid.UUID, write func(pgx.Tx) ([]model.Event, error)) error {
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if mine, err := holdsPublisherHold(ctx, tx, instance); err != nil {
		return err
	} else if !mine {
		return errNotTheHolder
	}
	if deps.holdRead != nil {
		deps.holdRead()
	}
	appended, err := write(tx)
	if err != nil {
		return err
	}
	if mine, err := lockPublisherHold(ctx, tx, instance); err != nil {
		return err
	} else if !mine {
		return errNotTheHolder
	}
	if deps.holdLocked != nil {
		deps.holdLocked()
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range appended {
		deps.Broker.Publish(event)
	}
	return nil
}

func oneEvent(appended *model.Event, err error) ([]model.Event, error) {
	if err != nil || appended == nil {
		return nil, err
	}
	return []model.Event{*appended}, nil
}

func endRoleDelivery(ctx context.Context, deps Deps, tx pgx.Tx, record model.RoleUndeliveredEventPayload) (*model.Event, error) {
	var ended bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from outbox_role_copy_expiries where event_id = $1 and role = $2 and outcome = $3 and keep_attempt <> $4)
	`, record.EventID, record.Role, expiryUndelivered, record.Keeps).Scan(&ended); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		update outbox_role_copy_expiries set settled_at = now(), outcome = $3
		where event_id = $1 and role = $2 and settled_at is null
	`, record.EventID, record.Role, expiryUndelivered); err != nil {
		return nil, err
	}
	if ended {
		slog.Info("dispatch outbox: an event already recorded undelivered to a role ended again; it keeps its one record",
			"event_id", record.EventID, "role", record.Role, "keeps", record.Keeps, "reason", record.Reason)
		return nil, nil
	}
	return appendUndelivered(ctx, deps, tx, record)
}

func appendUndelivered(ctx context.Context, deps Deps, tx pgx.Tx, record model.RoleUndeliveredEventPayload) (*model.Event, error) {
	event := model.Event{Type: model.RoleUndeliveredEventType, Actor: graphWriter}
	var about undeliveredEvent
	err := tx.QueryRow(ctx, `
		select e.issue_key, e.artifact_id::text, e.project_key, e.type, coalesce(e.payload ->> 'id', ''),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false)
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		where e.id = $1
	`, record.EventID).Scan(&event.IssueKey, &event.ArtifactID, &event.ProjectKey, &record.EventType, &about.postID,
		&about.documentID, &about.documentIssue, &about.documentProject, &about.documentSession, &about.documentSlug,
		&about.documentKind, &about.documentPrimary)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && event.IssueKey == nil && event.ArtifactID == nil && event.ProjectKey == nil {
		slog.Error("dispatch outbox: an event's copy for a role reached no session, and the event names no owner to record it on",
			"event_id", record.EventID, "role", record.Role, "keeps", record.Keeps, "reason", record.Reason)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	event.Payload = record
	appended, err := deps.Broker.Append(ctx, tx, event)
	if err != nil {
		return nil, fmt.Errorf("append the role.undelivered record of event %d: %w", record.EventID, err)
	}
	slog.Warn("dispatch outbox: an event's copy for a role reached no session; it is recorded undelivered",
		"event_id", record.EventID, "event_type", record.EventType, "role", record.Role, "keeps", record.Keeps,
		"reason", record.Reason, "record_id", appended.ID)
	about.issueKey = event.IssueKey
	if err := noteUndelivered(ctx, tx, record, about); err != nil {
		return nil, err
	}
	return &appended, nil
}

type expiredCopy struct {
	eventID   int64
	role      string
	attempt   int
	sequence  uint64
	dedupeKey string
	keptAt    time.Time
	droppedAt time.Time
	failures  int
	claim     time.Time

	controllerFeed bool
}

type expiryRecord struct {
	held    expiredCopy
	outcome string
	failed  bool
	delay   time.Duration
}

func (o *Outbox) keepExpiredCopiesAgain(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	claimed, err := claimExpiredCopies(ctx, deps, instance)
	if err != nil {
		slog.Error("dispatch outbox: claim the expired copies owed a keep", "error", err)
		return false, true
	}
	if len(claimed) == 0 {
		return false, false
	}
	full = len(claimed) == batchSize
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
					"event_id", row.held.eventID, "role", row.held.role, "reason", row.reason)
			case err != nil:
				slog.Error("dispatch outbox: record an expired copy that cannot be kept again", "event_id", row.held.eventID, "role", row.held.role, "reason", row.reason, "error", err)
			}
		}
	}()
	release := func(held expiredCopy, delay time.Duration) {
		records = append(records, expiryRecord{held: held, delay: delay})
	}
	fail := func(held expiredCopy) {
		if ctx.Err() != nil {
			release(held, 0)
			return
		}
		failedAttempt(held.failures+1, "expired copy", "event_id", held.eventID, "role", held.role, "keep_attempt", held.attempt)
		records = append(records, expiryRecord{held: held, failed: true})
	}
	type sentKeep struct {
		held    expiredCopy
		forward *roleForward
		answer  <-chan error
	}
	sender := deps.Publisher.WindowUntil(hold.Deadline)
	handed := newKeptHandovers()
	var sent []sentKeep
	for _, held := range claimed {
		if ctx.Err() != nil {
			release(held, 0)
			continue
		}
		item, ok, err := readExpiredCopy(ctx, deps, held)
		if err == nil && !ok && held.controllerFeed {
			item, err = rebuildControllerFeedCopy(ctx, deps, held)
			ok = err == nil
		}
		switch {
		case err != nil:
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: read an expired copy back", "event_id", held.eventID, "role", held.role, "sequence", held.sequence, "error", err)
			}
			fail(held)
			continue
		case !ok:
			cannot = append(cannot, cannotKeep{held: held, reason: model.RoleUndeliveredCopyGone})
			continue
		}
		resolution, err := resolveRole(ctx, deps, held.role)
		read := roleResolution{resolution: resolution, err: err, at: time.Now()}
		var forward *roleForward
		if held.controllerFeed {
			forward = eventRoleForward(model.ControllerFeedEventType, held.role, item, read)
		} else {
			forward = forwardOf(held.role, item, read.resolution, read.err, read.at)
		}
		forward.settledKeys, forward.keepAttempt = item.MentionDedupeKeys, held.attempt+1
		switch {
		case forward.skip != "":
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
		case forward.err != nil:
			deps.countRoleForwardHeld(forward.heldState)
			slog.Info("dispatch outbox: an expired copy waits for its role's holder",
				"event_id", held.eventID, "role", held.role, "holder", forward.holder, "holder_state", forward.heldState, "error", forward.err)
			fail(held)
		default:
			sent = append(sent, sentKeep{held: held, forward: forward, answer: forward.send(ctx, deps, sender, item, handed)})
		}
	}
	for _, item := range sent {
		err := awaitAnswer(ctx, item.answer)
		verdict := judgeSend(ctx, deps, err, item.forward, "expired copy",
			"event_id", item.held.eventID, "role", item.held.role, "next_attempt", item.held.attempt+1)
		switch verdict.outcome {
		case sendReached:
			if item.forward.keptFor != "" {
				records = append(records, expiryRecord{held: item.held, outcome: expiryKept})
			} else {
				records = append(records, expiryRecord{held: item.held, outcome: expiryForwarded})
			}
		case sendRefused:
			if item.held.controllerFeed {
				fail(item.held)
				continue
			}
			cannot = append(cannot, cannotKeep{held: item.held, reason: model.RoleUndeliveredExpired})
		case sendReleased:
			release(item.held, verdict.delay)
		default:
			fail(item.held)
		}
	}
	return full, false
}

type cannotKeep struct {
	held   expiredCopy
	reason string
}

func readExpiredCopy(ctx context.Context, deps Deps, held expiredCopy) (contracts.Envelope, bool, error) {
	read, err := laneCopyAt(ctx, deps.KeptLanes, held.role, held.sequence, bus.KeptCopyOutbox, strconv.FormatInt(held.eventID, 10), held.dedupeKey)
	if err != nil {
		return contracts.Envelope{}, false, err
	}
	switch read.state {
	case laneCopyUndecodable:
		slog.Error("dispatch outbox: the stream holds a message no read can decode at the expired copy's sequence, which only a stream created again since the notice's record holds there; the expired copy is gone",
			"event_id", held.eventID, "role", held.role, "sequence", held.sequence, "error", read.decodeErr)
	case laneCopyOther:
		slog.Error("dispatch outbox: the stream holds another copy than the expired one at its sequence; the expired copy is gone",
			"event_id", held.eventID, "role", held.role, "sequence", held.sequence, "dedupe_key", held.dedupeKey,
			"held_source", read.item.Source, "held_event_id", read.item.SourceEventID, "held_dedupe_key", read.item.DedupeKey)
	}
	return read.item, read.state == laneCopyOfEvent, nil
}

func rebuildControllerFeedCopy(ctx context.Context, deps Deps, held expiredCopy) (contracts.Envelope, error) {
	event := model.Event{ID: held.eventID, Type: model.ControllerFeedEventType}
	var actor, payload []byte
	err := deps.Store.Pool.QueryRow(ctx, `
		select project_key, seq, actor, payload, notify, created_at
		from events where id = $1 and type = $2
	`, event.ID, event.Type).Scan(&event.Project, &event.Seq, &actor, &payload, &event.Notify, &event.CreatedAt)
	if err != nil {
		return contracts.Envelope{}, err
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		return contracts.Envelope{}, err
	}
	event.ProjectKey = &event.Project
	if err := json.Unmarshal(payload, &event.Payload); err != nil {
		return contracts.Envelope{}, err
	}
	item, err := envelope(event, "", nil)
	if err != nil {
		return contracts.Envelope{}, err
	}
	item.Topic = contracts.RoleTopicPrefix + held.role
	item.DedupeKey = held.dedupeKey
	return item, nil
}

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
			returning event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, attempt_count, next_attempt_at
		)
		select c.event_id, c.role, c.keep_attempt, c.copy_sequence, c.dedupe_key, c.kept_at, c.dropped_at, c.attempt_count, c.next_attempt_at,
			coalesce(e.type = '` + model.ControllerFeedEventType + `', false)
		from claimed c left join events e on e.id = c.event_id
	`

func claimExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID) ([]expiredCopy, error) {
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	rows, err := deps.Store.Pool.Query(claim, expiryClaimQuery, batchSize, fallbackClaim, publisherHold, instance, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredCopy, error) {
		var held expiredCopy
		var sequence int64
		if err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey, &held.keptAt, &held.droppedAt,
			&held.failures, &held.claim, &held.controllerFeed); err != nil {
			return expiredCopy{}, err
		}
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
			select * from unnest($1::bigint[], $2::text[], $3::int[], $4::timestamptz[], $5::text[], $6::interval[], $7::bool[])
				as o(event_id, role, keep_attempt, claim, outcome, retry_after, counted)
		), recorded as (
			update outbox_role_copy_expiries x set
				settled_at = case when o.outcome is not null then now() end,
				outcome = o.outcome,
				attempt_count = x.attempt_count + case when o.counted then 1 else 0 end,
				next_attempt_at = case when o.outcome is null then now() + o.retry_after end
			from outcome o
			cross join hold h
			where x.event_id = o.event_id and x.role = o.role and x.keep_attempt = o.keep_attempt
				and x.settled_at is null and x.next_attempt_at = o.claim and h.mine
		)
		select mine from hold
	`

func recordExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID, records []expiryRecord) (bool, error) {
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
	for _, record := range records {
		eventIDs = append(eventIDs, record.held.eventID)
		roles = append(roles, record.held.role)
		attempts = append(attempts, record.held.attempt)
		claims = append(claims, record.held.claim)
		counted = append(counted, record.failed)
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
	if err := deps.Store.Pool.QueryRow(ctx, expiryRecordQuery,
		eventIDs, roles, attempts, claims, outcomes, retryAfter, counted, instance, publisherHold).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

func recordCannotKeep(ctx context.Context, deps Deps, instance uuid.UUID, row cannotKeep) error {
	held := row.held
	return inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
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
			return nil, err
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
			return nil, err
		}
		if carried {
			slog.Info("dispatch outbox: an expired copy that cannot be kept again is settled carried; another copy of the event carries its delivery to the role",
				"event_id", held.eventID, "role", held.role, "attempt", held.attempt, "sequence", held.sequence, "reason", row.reason)
			return nil, nil
		}
		return oneEvent(endRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
			EventID: held.eventID, Role: held.role, Keeps: held.attempt, KeptAt: held.keptAt, DroppedAt: held.droppedAt, Reason: row.reason,
		}))
	})
}
