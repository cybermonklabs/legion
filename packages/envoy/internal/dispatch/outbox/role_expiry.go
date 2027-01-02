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
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
<<<<<<< HEAD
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
=======
	endsFull, endsFailed := o.settleRecordedKeptEnds(ctx, hold)
	keepFull, keepFailed := o.keepExpiredCopiesAgain(ctx, hold)
	postFull, postFailed := o.postUndeliveredNotes(ctx, hold)
	pruneFailed := o.pruneKeptDeliveryExpiries(ctx, hold)
	return readFull || endsFull || keepFull || postFull, readFailed || endsFailed || keepFailed || postFailed || pruneFailed
}

const recordedKeptEndsQuery = `
	select k.envelope_id, k.role, k.post_kind, k.post_id::text from kept_delivery_expiries k
	where exists (select 1 from comment_deliveries d where ` + store.KeptAttemptQueuedSQL + `)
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
		if forward, found, err = store.ReadKeptDeliveryExpiry(ctx, tx, end); err != nil || !found {
			return holderWrite{}, err
		}
		settled, written, err = attempts.failCarried(ctx, deps, tx, end, forward)
		return written, err
	}); err != nil {
		return err
	}
	slog.Info("dispatch outbox: the end of a kept copy an earlier build recorded and left is settled; its unanswered attempts are settled undelivered",
		"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID, "forward_unconfirmed", forward, "settled", settled)
	return nil
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
	markedID  int64

	controllerFeed            bool
	deferredForOrdinaryHolder bool
	triedFor                  float64
	readAt                    time.Time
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
			fail(held, nil)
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
			release(held, keptExpiryReadEvery, nil)
			return false
		}
		suppressed, err := routineRoleCopyToController(ctx, deps, forward.holder, keep.item)
		switch {
		case err != nil:
			slog.Warn("dispatch outbox: could not check the recipient of an expired role copy", "event_id", held.eventID, "role", held.role, "error", err)
			fail(held, nil)
		case suppressed:
			release(held, keptExpiryReadEvery, nil)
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
		return keep.forward.send(ctx, deps, sender, item, handed)
	}
	sendStandIn := func(keep *sentKeep) bool {
		if !mayReissueFeed(keep.held, keep.item) || !maySend(*keep) {
			return false
		}
		keep.standIn = true
		if keep.held.pastRoleLimit(deps.now()) {
			keep.answer = failedAnswer(errPastRoleLimit)
			return true
		}
		keep.answer = send(*keep, standInEnvelope(keep.item))
		return true
	}
	var sent []sentKeep
	turns := map[string]<-chan bool{}
	for _, held := range claimed {
		if ctx.Err() != nil {
			release(held, 0, nil)
			continue
		}
		resolution, resolveErr := resolveRole(ctx, deps, held.role)
		event, forward, taken, err := eventKeptAgain(ctx, deps, held, roleResolution{resolution: resolution, err: resolveErr, at: deps.now()})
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
		if !mayReissueFeed(held, event.item) {
			continue
		}
		forward.settledKeys, forward.keepAttempt = event.item.MentionDedupeKeys, held.attempt+1
<<<<<<< HEAD
		if forward.skip != "" && resolution.State == roles.Unclaimed {
=======
		switch {
		case forward.skip != "" && resolution.State == roleresolution.Unclaimed:
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			cannot = append(cannot, cannotKeep{held: held, tell: endedInOwnWords("no session holds this role, and its name is too long for a new claim")})
			continue
		}
		if forward.skip == "" && held.pastRoleLimit(deps.now()) {
			cannot = append(cannot, cannotKeep{held: held, tell: rolesend.TellCopyPastLimit, logged: errPastRoleLimit.Error()})
			continue
		}
		if forward.err != nil {
			deps.countRoleForwardHeld(forward.heldState)
			slog.Info("dispatch outbox: an expired copy waits for its role's holder",
				"event_id", held.eventID, "role", held.role, "holder", forward.holder, "holder_state", forward.heldState, "error", forward.err)
			fail(held, forward.failedTry(forward.err))
			continue
		}
		keep := sentKeep{held: held, item: event.item, forward: forward}
		if forward.service != nil {
			keep.answer, turns[held.role] = forward.keepAgainInTurn(ctx, deps, held, keep.item, turns[held.role], attrsOf(held))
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
			// Sent before the next event, so that the role reads its events in order.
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
			release(item.held, keptExpiryReadEvery, nil)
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
				release(item.held, keptExpiryReadEvery, nil)
			case kept:
				records = append(records, expiryRecord{held: item.held, outcome: expiryKept})
			default:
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
	held   expiredCopy
	tell   tellCopy
	logged string
}

func (c cannotKeep) why() string { return cmp.Or(c.logged, c.tell(false, "").Why) }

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
	event.item.Payload = event.protected.AddTo(event.item.Payload)
	event.item.Topic = subjectnames.RoleTopic(held.role)
	if event.event.Type != model.ControllerFeedEventType {
		event.item.DedupeKey = held.dedupeKey
	}
	event.item = classifyOutboxRoleCopy(event.item, event.event, held.role)
	if held.deferredForOrdinaryHolder && !resolved.live() {
		deps.RoleSender, deps.RolesAtService = nil, false
	}
	forward = eventRoleForward(deps, event, held.role, resolved)
	holder := ""
	if deps.atService() {
		holder = resolved.resolution.Holder
	}
	if forward.service != nil && held.deferredForOrdinaryHolder {
		forward.service.connectedOnly = true
	}
	if !mayCarryIntents(event.event) {
		return event, forward, false, nil
	}
	found := &lookups{eventIntents: map[int64][]eventIntent{}}
	if err := loadEventIntents(ctx, deps.Store.Pool, deps.relaying, []int64{held.eventID}, found); err != nil {
		return nil, nil, false, err
	}
	intents := found.intentsOfEvent(held.eventID)
	if comment := intentCommentOf(intents); comment != "" {
		taken, event.item.MentionDedupeKeys, err = decideRoleIntentCopy(ctx, deps, comment, held.eventID, held.role, holder, intentTargetsOf(intents), lostAnswersOf(intents))
	}
	return event, forward, taken, err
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
			 order by first.keep_attempt limit 1), 0::bigint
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
			returning id, event_id, role, keep_attempt, copy_sequence, dedupe_key, attempt_count, next_attempt_at, received_at, kept_at
		)
		select c.event_id, c.role, c.keep_attempt, c.copy_sequence, c.dedupe_key, c.attempt_count, c.next_attempt_at, false,
			extract(epoch from now() - coalesce(r.first_tried_at, c.kept_at))::float8, c.id
		from claimed c
		left join event_recipients r on r.event_id = c.event_id and r.addressee_kind = '` + model.RecipientKindRole + `'
		  and md5(r.addressee) = md5(c.role) and r.addressee = c.role
		order by c.received_at, c.copy_sequence, c.id
	`

const markedExpiryRecordQuery = `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $9 and holder = $8 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($1::bigint[], $2::text[], $3::int[], $4::timestamptz[], $5::text[], $6::interval[], $7::bool[], $10::bigint[], $11::bool[])
				as o(event_id, role, keep_attempt, claim, outcome, retry_after, counted, marked_id, ends)
		), recorded as (
			update outbox_marked_role_copy_expiries x set
				settled_at = case when o.outcome is not null then now() end,
				outcome = o.outcome,
				attempt_count = x.attempt_count + case when o.counted then 1 else 0 end,
				next_attempt_at = case when o.outcome is null then now() + o.retry_after end
			from outcome o
			cross join hold h
			where x.id = o.marked_id
				and x.settled_at is null and x.next_attempt_at = o.claim and h.mine and not o.ends
		)
		select mine from hold
	`

func markedExpiryTries(ctx context.Context, tx pgx.Tx, held expiredCopy, keptAt time.Time) (first time.Time, doubt bool, reason string, err error) {
	var tried pgtype.Timestamptz
	err = tx.QueryRow(ctx, `
		select case when not coalesce(r.first_try_unknown, t.earlier) then coalesce(r.first_tried_at, $4) end,
		       coalesce(r.first_try_unknown, t.earlier) or coalesce(r.last_try_reason = $3, false) or r.open_try_at is not null
		           or exists (select from outbox_role_copy_expiries x where x.event_id = $1 and x.role = $2
		               and (x.last_try_reason = $3 or x.open_try_at is not null)),
		       coalesce(r.last_try_reason, '')
		from (select coalesce((select e.attempt_count <> 0 or coalesce(cardinality(e.published_destinations), 0) <> 0
		                           or coalesce(e.refused_destinations, '{}'::jsonb) <> '{}'::jsonb
		                       from event_delivery e where e.id = $1), false) as earlier) t
		left join event_recipients r on r.event_id = $1 and r.addressee_kind = '`+model.RecipientKindRole+`'
		  and md5(r.addressee) = md5($2) and r.addressee = $2
	`, held.eventID, held.role, rolesend.MaybeStored, keptAt).Scan(&tried, &doubt, &reason)
	return tried.Time, doubt, reason, err
}

func claimExpiredCopies(ctx context.Context, deps Deps, instance uuid.UUID, marked bool) ([]expiredCopy, error) {
	readAt := deps.now()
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
		held := expiredCopy{readAt: readAt}
		var sequence int64
		if err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey,
			&held.failures, &held.claim, &held.controllerFeed, &held.triedFor, &held.markedID); err != nil {
			return expiredCopy{}, err
		}
		held.deferredForOrdinaryHolder = held.markedID != 0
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
			update %s x set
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
	tryReasons := make([]*string, 0, len(records))
	missed := make([]bool, 0, len(records))
	ends := make([]bool, 0, len(records))
	for _, record := range records {
		eventIDs = append(eventIDs, record.held.eventID)
		roles = append(roles, record.held.role)
		attempts = append(attempts, record.held.attempt)
		claims = append(claims, record.held.claim)
		counted = append(counted, record.failed)
		markedIDs = append(markedIDs, record.held.markedID)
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
	query := fmt.Sprintf(expiryRecordQuery, "outbox_role_copy_expiries")
	args := []any{eventIDs, roles, attempts, claims, outcomes, retryAfter, counted, instance, publisherHold, tryReasons, missed, ends}
	if marked {
		query, args = markedExpiryRecordQuery, append(args[:9:9], markedIDs, ends)
	}
	if err := deps.Store.Pool.QueryRow(ctx, query, args...).Scan(&holds); err != nil {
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
				"event_id", held.eventID, "role", held.role, "attempt", held.attempt, "sequence", held.sequence, "reason", row.why())
			return holderWrite{}, nil
		}
		commit, err := endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: held.eventID, role: held.role, keeps: held.attempt, tell: row.tell})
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
	first, doubt, reason, err := markedExpiryTries(ctx, tx, held, keptAt)
	if err != nil {
		return holderWrite{}, err
	}
	commit, err := deps.Undelivered.Queue(ctx, tx, rolesend.End{Role: held.role, Known: row.tell(doubt, reason), EventID: held.eventID, FirstTried: first})
	return holderWrite{commitComment: commit}, err
}
