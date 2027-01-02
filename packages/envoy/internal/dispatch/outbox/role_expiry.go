package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/roleresolution"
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
	ctx = store.WithBackgroundPass(ctx)
	readFull, readFailed := o.readKeptExpiries(ctx, hold)
	forwardFull, forwardFailed := o.readKeptForwards(ctx, hold)
	endsFull, endsFailed := o.settleRecordedKeptEnds(ctx, hold)
	keepFull, keepFailed := o.keepExpiredCopiesAgain(ctx, hold)
	postFull, postFailed := o.postUndeliveredNotes(ctx, hold)
	pruneFailed := o.pruneKeptDeliveryRecords(ctx, hold)
	return readFull || forwardFull || endsFull || keepFull || postFull, readFailed || forwardFailed || endsFailed || keepFailed || postFailed || pruneFailed
}

const recordedKeptEndsQuery = `
	select k.envelope_id, q.role, k.post_kind, k.post_id::text from kept_delivery_expiries k
	cross join lateral (select substr(d.target, 6) as role from comment_deliveries d where ` + store.KeptAttemptQueuedSQL + ` limit 1) q
	order by k.recorded_at, k.envelope_id, k.role, k.post_id
	limit $1`

func (o *Outbox) settleRecordedKeptEnds(ctx context.Context, hold fence) (full, failed bool) {
	if o.deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	read, cancel := context.WithTimeout(ctx, recordTimeout)
	rows, err := o.deps.Store.Pool.Query(read, recordedKeptEndsQuery, batchSize)
	var ends []store.KeptDeliveryCopy
	if err == nil {
		ends, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.KeptDeliveryCopy, error) {
			var end store.KeptDeliveryCopy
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

func settleRecordedKeptEnd(ctx context.Context, deps Deps, instance uuid.UUID, end store.KeptDeliveryCopy) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	post := listenerwire.DispatchPost{Kind: end.PostKind, ID: end.PostID}
	var settled int
	var recorded store.KeptDeliveryEnd
	if err := inHolderTransaction(ctx, deps, instance, "end of kept copy "+end.EnvelopeID, func(ctx context.Context, tx pgx.Tx) (written holderWrite, err error) {
		attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+end.Role)
		if err != nil || !held {
			return holderWrite{}, err
		}
		if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
			return holderWrite{}, err
		}
		if err := store.LockRoleAttempts(ctx, tx, end.PostID, end.Role); err != nil {
			return holderWrite{}, err
		}
		var found bool
		if recorded, found, err = store.ReadKeptDeliveryExpiry(ctx, tx, end); err != nil || !found {
			return holderWrite{}, err
		}
		settled, written, err = attempts.failCarried(ctx, deps, tx, end, recorded, recorded.KeepFor == model.RoleServiceKeepFor.String())
		return written, err
	}); err != nil {
		return err
	}
	slog.Info("dispatch outbox: the end of a kept copy an earlier build recorded and left is settled; its unanswered attempts are settled undelivered",
		"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID, "forward_unconfirmed", recorded.ForwardUnconfirmed, "settled", settled)
	return nil
}

func (o *Outbox) pruneKeptDeliveryRecords(ctx context.Context, hold fence) (failed bool) {
	if o.deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false
	}
	if !o.keptDeliveriesPrunedAt.IsZero() && time.Since(o.keptDeliveriesPrunedAt) < keptExpiryReadEvery {
		return false
	}
	prune, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	expired, err := store.PruneKeptDeliveryExpiries(prune, o.deps.Store.Pool, publisherHold, o.instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: prune the records of ended kept deliveries", "error", err)
		}
		return true
	}
	forwarded, err := deleteKeptDeliveryForwards(prune, o.deps.Store.Pool, o.instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: prune the records of forwarded kept deliveries", "error", err)
		}
		return true
	}
	o.keptDeliveriesPrunedAt = time.Now()
	if expired > 0 || forwarded > 0 {
		slog.Info("dispatch outbox: pruned the records of ended and forwarded kept deliveries past their retention",
			"ended", expired, "forwarded", forwarded, "retention", store.KeptDeliveryExpiryRetention)
	}
	return false
}

func deleteKeptDeliveryForwards(ctx context.Context, pool *store.Pool, holder uuid.UUID) (int64, error) {
	rows, err := pool.Query(ctx, `
		select k.envelope_id, k.role, k.post_kind, k.post_id::text from kept_delivery_forwards k
		where k.recorded_at < now() - make_interval(secs => $1)
		  and not exists (select 1 from comment_deliveries d where `+store.KeptAttemptQueuedSQL+`)
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
		order by k.recorded_at
	`, store.KeptDeliveryExpiryRetention.Seconds(), publisherHold, holder)
	if err != nil {
		return 0, err
	}
	forwards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.KeptDeliveryCopy])
	if err != nil {
		return 0, err
	}
	var pruned int64
	for _, kept := range forwards {
		deleted, err := deleteKeptDeliveryForward(ctx, pool, holder, kept)
		if err != nil {
			return pruned, err
		}
		pruned += deleted
	}
	return pruned, nil
}

var errKeptCopyBusy = errors.New("another transaction holds an attempt of the kept copy")

func deleteKeptDeliveryForward(ctx context.Context, pool *store.Pool, holder uuid.UUID, kept store.KeptDeliveryCopy) (int64, error) {
	var deleted int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		locked, err := store.TryLockKeptCopyAttempts(ctx, tx, kept)
		if err != nil {
			return err
		}
		if !locked {
			return errKeptCopyBusy
		}
		tag, err := tx.Exec(ctx, `
			delete from kept_delivery_forwards k
			where k.envelope_id = $1 and k.role = $2 and k.post_kind = $3 and k.post_id = $4
			  and k.recorded_at < now() - make_interval(secs => $5)
			  and not exists (select 1 from comment_deliveries d where `+store.KeptAttemptQueuedSQL+`)
			  and exists (select 1 from duty_holds where name = $6 and holder = $7 and expires_at > now())
		`, kept.EnvelopeID, kept.Role, kept.PostKind, kept.PostID, store.KeptDeliveryExpiryRetention.Seconds(), publisherHold, holder)
		deleted = tag.RowsAffected()
		return err
	})
	if errors.Is(err, errKeptCopyBusy) {
		return 0, nil
	}
	return deleted, err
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
	var committed time.Time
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
				var err error
				committed, err = written.commitComment(ctx, keepHold)
				return err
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
	deps.Broker.PublishAt(committed, written.appended...)
	return nil
}

func endRoleDelivery(ctx context.Context, deps Deps, tx pgx.Tx, end undeliveredCopy) (model.CommitComment, error) {
	var ended, doubt bool
	var reason string
	var firstTried pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(outcome = $3 and keep_attempt <> $4), false), coalesce(bool_or(last_try_reason = $5 or open_try_at is not null), false),
		       coalesce(max(last_try_reason) filter (where keep_attempt = $4), ''),
		       (array_agg(case when not first_try_unknown then coalesce(first_tried_at, kept_at) end order by keep_attempt))[1]
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, end.eventID, end.role, expiryUndelivered, end.keeps, rolesend.MaybeStored).Scan(&ended, &doubt, &reason, &firstTried); err != nil {
		return nil, err
	}
	known := end.tell(doubt, reason)
	if _, err := tx.Exec(ctx, `
		update outbox_role_copy_expiries set settled_at = now(), outcome = $3
		where event_id = $1 and role = $2 and settled_at is null
	`, end.eventID, end.role, expiryUndelivered); err != nil {
		return nil, err
	}
	if ended {
		slog.Info("dispatch outbox: an event that already ended undelivered to a role ended again; nothing more is written about it",
			"event_id", end.eventID, "role", end.role, "keeps", end.keeps, "reason", known.Why)
		return nil, nil
	}
	return deps.Undelivered.Queue(ctx, tx, rolesend.End{Role: end.role, Known: known, EventID: end.eventID, FirstTried: firstTried.Time})
}

type expiredCopy struct {
	eventID   int64
	role      string
	attempt   int
	sequence  uint64
	dedupeKey string
	failures  int
	claim     time.Time

	controllerFeed bool
	triedFor       float64
	readAt         time.Time
}

func (c expiredCopy) pastRoleLimit(now time.Time) bool {
	return !c.controllerFeed && pastRoleLimit(c.triedFor, now.Sub(c.readAt))
}

type expiryRecord struct {
	held    expiredCopy
	outcome string
	failed  bool
	delay   time.Duration
	try     *roleTry
	// ends is that recordCannotKeep settles the row: the record then only closes its try.
	ends bool
}

// missed is whether the pass certainly gave the role nothing.
func (r expiryRecord) missed() bool {
	return r.outcome != expiryKept && r.outcome != expiryForwarded && (r.try == nil || r.try.reason != rolesend.MaybeStored)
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
		for _, row := range cannot {
			records = append(records, expiryRecord{held: row.held, ends: true})
		}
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
					"event_id", row.held.eventID, "role", row.held.role, "reason", row.why())
			case err != nil:
				slog.Error("dispatch outbox: record an expired copy that cannot be kept again", "event_id", row.held.eventID, "role", row.held.role, "reason", row.why(), "error", err)
			}
		}
	}()
	release := func(held expiredCopy, delay time.Duration, try *roleTry) {
		records = append(records, expiryRecord{held: held, delay: delay, try: try})
	}
	fail := func(held expiredCopy, try *roleTry) {
		if ctx.Err() != nil {
			release(held, 0, try)
			return
		}
		failedAttempt(held.failures+1, "expired copy", "event_id", held.eventID, "role", held.role, "keep_attempt", held.attempt)
		records = append(records, expiryRecord{held: held, failed: true, try: try})
	}
	type sentKeep struct {
		held    expiredCopy
		item    contracts.Envelope
		forward *roleForward
		answer  <-chan error
		standIn bool
	}
	attrsOf := func(held expiredCopy) []any {
		return []any{"event_id", held.eventID, "role", held.role, "next_attempt", held.attempt + 1}
	}
	deps.holdDeadline = hold.Deadline
	sender := deps.Publisher.WindowUntil(hold.Deadline)
	handed := newKeptHandovers()
	sendStandIn := func(keep *sentKeep) {
		keep.standIn = true
		if keep.held.pastRoleLimit(deps.now()) {
			keep.answer = failedAnswer(errPastRoleLimit)
			return
		}
		keep.answer = keep.forward.send(ctx, deps, sender, standInEnvelope(keep.item), handed)
	}
	var sent []sentKeep
	turns := map[string]<-chan bool{}
	for _, held := range claimed {
		if ctx.Err() != nil {
			release(held, 0, nil)
			continue
		}
		resolution, resolveErr := resolveRole(ctx, deps, held.role)
		holder := ""
		if deps.atService() {
			holder = resolution.Holder
		}
		event, taken, err := eventKeptAgain(ctx, deps, held, holder)
		switch {
		case errors.Is(err, errIntentCopyWaits):
			release(held, mentionPendingDelay, nil)
			continue
		case err != nil:
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: build an expired copy again from its event", "event_id", held.eventID, "role", held.role, "error", err)
			}
			fail(held, nil)
			continue
		case event == nil:
			cannot = append(cannot, cannotKeep{held: held, tell: endedFor("the event's row is gone")})
			continue
		case taken:
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
			continue
		}
		forward := eventRoleForward(deps, event, held.role, roleResolution{resolution: resolution, err: resolveErr, at: time.Now()})
		forward.settledKeys, forward.keepAttempt = event.item.MentionDedupeKeys, held.attempt+1
		switch {
		case forward.skip != "" && resolution.State == roleresolution.Unclaimed:
			cannot = append(cannot, cannotKeep{held: held, tell: endedInOwnWords("no session holds this role, and its name is too long for a new claim")})
		case forward.skip != "":
			records = append(records, expiryRecord{held: held, outcome: expirySkipped})
		case held.pastRoleLimit(deps.now()):
			cannot = append(cannot, cannotKeep{held: held, tell: rolesend.TellCopyPastLimit, logged: errPastRoleLimit.Error()})
		case forward.err != nil:
			deps.countRoleForwardHeld(forward.heldState)
			slog.Info("dispatch outbox: an expired copy waits for its role's holder",
				"event_id", held.eventID, "role", held.role, "holder", forward.holder, "holder_state", forward.heldState, "error", forward.err)
			fail(held, forward.failedTry(forward.err))
		case forward.service != nil:
			keep := sentKeep{held: held, item: event.item, forward: forward}
			keep.answer, turns[held.role] = forward.keepAgainInTurn(ctx, deps, held, keep.item, turns[held.role], attrsOf(held))
			sent = append(sent, keep)
		default:
			keep := sentKeep{held: held, item: event.item, forward: forward}
			var refusal error
			if refusal, keep.answer = refusedAtOnce(forward.send(ctx, deps, sender, keep.item, handed)); refusal != nil {
				judgeSend(ctx, deps, refusal, "expired copy", attrsOf(held)...)
				// Sent before the next event, so that the role reads its events in order.
				sendStandIn(&keep)
			}
			sent = append(sent, keep)
		}
	}
	for _, item := range sent {
		attrs := attrsOf(item.held)
		err := awaitForward(ctx, item.forward, item.answer)
		var verdict sendVerdict
		if !item.standIn {
			if verdict = judgeSend(ctx, deps, err, "expired copy", attrs...); verdict.outcome == sendRefused {
				sendStandIn(&item)
				err = awaitAnswer(ctx, item.answer)
			}
		}
		switch {
		case !item.standIn:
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
			if item.forward.keptFor != "" || item.forward.storedByRoleService() {
				records = append(records, expiryRecord{held: item.held, outcome: expiryKept})
			} else {
				records = append(records, expiryRecord{held: item.held, outcome: expiryForwarded})
			}
		case sendRefused:
			if item.held.controllerFeed {
				fail(item.held, item.forward.failedTry(err))
				continue
			}
			cannot = append(cannot, cannotKeep{held: item.held, tell: endedFor(undeliveredRefused(err))})
		case sendEnded:
			answer, _ := endedForGood(err)
			cannot = append(cannot, cannotKeep{held: item.held, tell: func(doubt bool, _ string) rolesend.Account {
				return rolesend.TellCopyAnswer(doubt, answer)
			}})
		case sendPastLimit:
			cannot = append(cannot, cannotKeep{held: item.held, tell: rolesend.TellCopyPastLimit, logged: errPastRoleLimit.Error()})
		case sendReleased:
			release(item.held, verdict.delay, item.forward.failedTry(err))
		default:
			fail(item.held, item.forward.failedTry(err))
		}
	}
	return full, false
}

type cannotKeep struct {
	held   expiredCopy
	tell   tellCopy
	logged string
}

func (c cannotKeep) why() string { return cmp.Or(c.logged, c.tell(false, "").Why) }

func eventKeptAgain(ctx context.Context, deps Deps, held expiredCopy, holder string) (event *batchEvent, taken bool, err error) {
	read, err := readEvents(ctx, deps, []int64{held.eventID})
	if err != nil || len(read) == 0 {
		return nil, false, err
	}
	event = read[0]
	if event.item, err = envelope(event.event, event.slug, nil); err != nil {
		return nil, false, err
	}
	var notices placedNotices
	if err := notices.add(event); err != nil {
		return nil, false, err
	}
	notices.hideOrigins(ctx, deps)
	event.item.Payload = event.protected.AddTo(event.item.Payload)
	event.item.Topic = subjectnames.RoleTopic(held.role)
	event.item.DedupeKey = held.dedupeKey
	if !mayCarryIntents(event.event) {
		return event, false, nil
	}
	found := &lookups{eventIntents: map[int64][]eventIntent{}}
	if err := loadEventIntents(ctx, deps.Store.Pool, deps.relaying, []int64{held.eventID}, found); err != nil {
		return nil, false, err
	}
	intents := found.intentsOfEvent(held.eventID)
	if comment := intentCommentOf(intents); comment != "" {
		taken, event.item.MentionDedupeKeys, err = decideRoleIntentCopy(ctx, deps, comment, held.eventID, held.role, holder, intentTargetsOf(intents), lostAnswersOf(intents))
	}
	return event, taken, err
}

// expiryClaim is how long a pass's claim keeps an expired copy's row out of every other pass: the
// claim is a next_attempt_at of its own, so a pass that dies before it records its rows leaves them
// claimed for no longer than this.
const expiryClaim = time.Minute

// The claim opens the try that follows it. A process that stops between its send and recordExpiredCopies leaves the
// open try, and the next claim keeps it as the doubt that it is.
//
// The last order by is what keeps a role's events in order: an update returns its rows in any order.
const expiryClaimQuery = `
		with claimed as (
			update outbox_role_copy_expiries set next_attempt_at = now() + $2, open_try_at = now(),
				last_try_reason = case when open_try_at is null then last_try_reason else '` + rolesend.MaybeStored + `' end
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
			coalesce(e.type = '` + model.ControllerFeedEventType + `', false),
			(select extract(epoch from now() - coalesce(first.first_tried_at, first.kept_at))::float8
			 from outbox_role_copy_expiries first where first.event_id = c.event_id and first.role = c.role
			 order by first.keep_attempt limit 1)
		from claimed c left join events e on e.id = c.event_id
		order by c.received_at, c.copy_sequence
	`

func claimExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID) ([]expiredCopy, error) {
	readAt := deps.now()
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	rows, err := deps.Store.Pool.Query(claim, expiryClaimQuery, batchSize, expiryClaim, publisherHold, instance, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredCopy, error) {
		held := expiredCopy{readAt: readAt}
		var sequence int64
		if err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey,
			&held.failures, &held.claim, &held.controllerFeed, &held.triedFor); err != nil {
			return expiredCopy{}, err
		}
		held.sequence = uint64(sequence)
		return held, nil
	})
}

// Each row's claim names the try that it opened, so only the record of that try closes it. A process that lost the
// publisher hold schedules nothing, and still closes a try that certainly gave the role nothing.
const expiryRecordQuery = `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $9 and holder = $8 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($1::bigint[], $2::text[], $3::int[], $4::timestamptz[], $5::text[], $6::interval[], $7::bool[], $10::text[], $11::bool[], $12::bool[])
				as o(event_id, role, keep_attempt, claim, outcome, retry_after, counted, try_reason, missed, ends)
		), recorded as (
			update outbox_role_copy_expiries x set
				settled_at = case when o.outcome is not null then now() end,
				outcome = o.outcome,
				attempt_count = x.attempt_count + case when o.counted then 1 else 0 end,
				next_attempt_at = case when o.outcome is null then now() + o.retry_after end,
				last_try_reason = case
					when o.try_reason is null or x.last_try_reason = '` + rolesend.MaybeStored + `' then x.last_try_reason
					else nullif(o.try_reason, '')
				end,
				open_try_at = null
			from outcome o
			cross join hold h
			where x.event_id = o.event_id and x.role = o.role and x.keep_attempt = o.keep_attempt
				and x.settled_at is null and x.next_attempt_at = o.claim and h.mine and not o.ends
		), closed as (
			update outbox_role_copy_expiries x set open_try_at = null
			from outcome o
			cross join hold h
			where x.event_id = o.event_id and x.role = o.role and x.keep_attempt = o.keep_attempt
				and x.settled_at is null and x.next_attempt_at = o.claim and o.missed and (o.ends or not h.mine)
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
	tryReasons := make([]*string, 0, len(records))
	missed := make([]bool, 0, len(records))
	ends := make([]bool, 0, len(records))
	for _, record := range records {
		eventIDs = append(eventIDs, record.held.eventID)
		roles = append(roles, record.held.role)
		attempts = append(attempts, record.held.attempt)
		claims = append(claims, record.held.claim)
		counted = append(counted, record.failed)
		missed = append(missed, record.missed())
		ends = append(ends, record.ends)
		var tried *string
		if record.try != nil {
			tried = &record.try.reason
		}
		tryReasons = append(tryReasons, tried)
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
		eventIDs, roles, attempts, claims, outcomes, retryAfter, counted, instance, publisherHold, tryReasons, missed, ends).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

func recordCannotKeep(ctx context.Context, deps Deps, instance uuid.UUID, row cannotKeep) error {
	held := row.held
	return inHolderTransaction(ctx, deps, instance, roleCopySubject(held.eventID, held.role), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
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
				"event_id", held.eventID, "role", held.role, "attempt", held.attempt, "sequence", held.sequence, "reason", row.why())
			return holderWrite{}, nil
		}
		commit, err := endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: held.eventID, role: held.role, keeps: held.attempt, tell: row.tell})
		return holderWrite{commitComment: commit}, err
	})
}
