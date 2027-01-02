package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const keptExpiryReadEvery = 30 * time.Second

const expiryUndelivered = "undelivered"

func (o *Outbox) passKeptExpiries(ctx context.Context, hold fence) (full, failed bool) {
	ctx = store.WithBackgroundPass(ctx)
	readFull, readFailed := o.readKeptExpiries(ctx, hold)
	endsFull, endsFailed := o.settleRecordedKeptEnds(ctx, hold)
	leftFull, leftFailed := o.endLeftCopies(ctx, hold)
	postFull, postFailed := o.postUndeliveredNotes(ctx, hold)
	pruneFailed := o.pruneKeptDeliveryExpiries(ctx, hold)
	return readFull || endsFull || leftFull || postFull, readFailed || endsFailed || leftFailed || postFailed || pruneFailed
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
	var how store.KeptDeliveryEnd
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
		if how, found, err = store.ReadKeptDeliveryExpiry(ctx, tx, end); err != nil || !found {
			return holderWrite{}, err
		}
		settled, written, err = attempts.failCarried(ctx, deps, tx, end, how)
		return written, err
	}); err != nil {
		return err
	}
	slog.Info("dispatch outbox: the end of a kept copy an earlier build recorded and left is settled; its unanswered attempts are settled undelivered",
		"post", end.PostID, "role", end.Role, "envelope_id", end.EnvelopeID, "forward_unconfirmed", how.ForwardUnconfirmed, "settled", settled)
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
		select coalesce(bool_or(x.outcome = $3 and x.keep_attempt <> $4), false), coalesce(bool_or(`+rolesend.CopyTryReasonSQL("x")+` = $5), false),
		       coalesce(max(x.last_try_reason) filter (where x.keep_attempt = $4), ''),
		       (array_agg(case when not first_try_unknown then coalesce(first_tried_at, kept_at) end order by keep_attempt))[1]
		from outbox_role_copy_expiries x where event_id = $1 and role = $2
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

func (o *Outbox) endLeftCopies(ctx context.Context, hold fence) (full, failed bool) {
	deps := o.deps
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	rows, err := deps.Store.Pool.Query(ctx, `
		select event_id, role, max(keep_attempt) from outbox_role_copy_expiries
		where settled_at is null group by event_id, role order by min(received_at) limit $1
	`, batchSize)
	if err == nil {
		var left []undeliveredCopy
		left, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (undeliveredCopy, error) {
			end := undeliveredCopy{tell: endedAfterItsHour}
			return end, row.Scan(&end.eventID, &end.role, &end.keeps)
		})
		for _, end := range left {
			if err = o.endLeftCopy(ctx, end); err != nil {
				break
			}
		}
		full = len(left) == batchSize
	}
	switch {
	case err == nil:
		return full, false
	case errors.Is(err, errNotTheHolder):
		slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the copies left for a role are left to the hold's next pass")
	case !lostToContextEnd(ctx, err):
		slog.Error("dispatch outbox: end the copies left for a role", "error", err)
	}
	return false, true
}

func (o *Outbox) endLeftCopy(ctx context.Context, end undeliveredCopy) error {
	record, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	return inHolderTransaction(record, o.deps, o.instance, roleCopySubject(end.eventID, end.role), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		commit, err := endRoleDelivery(ctx, o.deps, tx, end)
		return holderWrite{commitComment: commit}, err
	})
}
