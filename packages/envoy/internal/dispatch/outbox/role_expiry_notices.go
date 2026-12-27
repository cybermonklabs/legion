//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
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
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

const keptExpiryNotices = bus.KeptExpiredSubjectPrefix + ">"

func (o *Outbox) readKeptExpiries(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance, stream := o.deps, o.instance, &o.keptStream
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	after, proceed, failed := keptExpiryStart(ctx, deps, instance, stream)
	if !proceed {
		return false, failed
	}
	for range batchSize {
		stored, err := deps.KeptLanes.NextStoredMessage(ctx, keptExpiryNotices, after+1)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, false
		}
		if err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: read the expiry notices", "after", after, "error", err)
			}
			return false, true
		}
		if err := recordKeptExpiry(ctx, deps, instance, stored, stream.id); err != nil {
			if errors.Is(err, errNotTheHolder) {
				slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the expiry notices are left to the hold's next pass",
					"sequence", stored.Sequence)
				return false, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: record an expiry notice", "sequence", stored.Sequence, "error", err)
			}
			return false, true
		}
		after = stored.Sequence
	}
	return true, false
}

func keptExpiryStart(ctx context.Context, deps Deps, instance uuid.UUID, stream *keptStreamRead) (after uint64, proceed, failed bool) {
	var cursor int64
	var cursorStream string
	err := deps.Store.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream)
	written := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the expiry notices' cursor", "error", err)
		}
		return 0, false, true
	}
	if err := stream.refresh(ctx, deps.KeptLanes, written && cursorStream != stream.id); err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the stream's identity for the expiry notices' cursor", "error", err)
		}
		return 0, false, true
	}
	if !written || cursorStream == stream.id {
		return uint64(cursor), true, false
	}
	tag, err := deps.Store.Pool.Exec(ctx, `
		update outbox_kept_expiry_cursor set sequence = 0, stream_id = $3
		where sequence = $1 and stream_id = $2
		  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
	`, cursor, cursorStream, stream.id, publisherHold, instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: set the expiry notices' cursor back to the stream's start", "error", err)
		}
		return 0, false, true
	}
	if tag.RowsAffected() == 0 {
		return 0, false, false
	}
	slog.Error("dispatch outbox: the expiry notices' cursor counts in a stream created again since; it is set back to this stream's start, and its notices are read from the first it holds",
		"cursor", cursor, "cursor_stream_id", cursorStream, "stream_id", stream.id)
	return 0, true, false
}

type keptStreamRead struct {
	id string
	at time.Time
}

func (r *keptStreamRead) refresh(ctx context.Context, reader KeptLaneReader, force bool) error {
	if !force && !r.at.IsZero() && time.Since(r.at) < keptExpiryReadEvery {
		return nil
	}
	id, err := reader.StreamID(ctx)
	if err != nil {
		return err
	}
	*r = keptStreamRead{id: id, at: time.Now()}
	return nil
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptCopyExpiry
	decodeErr := json.Unmarshal(stored.Data, &notice)
	kind := notice.CopyKind()
	var post listenerwire.DispatchPost
	var eventID int64
	var kindErr error
	switch kind {
	case bus.KeptCopyDispatchDelivery:
		post, _ = bus.ParseDispatchPostEventID(notice.SourceEventID)
	case bus.KeptCopyOutbox:
		eventID, kindErr = strconv.ParseInt(notice.SourceEventID, 10, 64)
	default:
		kindErr = fmt.Errorf("its dedupe key %q, its source event id %q and its keep_for %q name neither an outbox event's copy nor a delivery's", notice.DedupeKey, notice.SourceEventID, notice.KeepFor)
	}
	refusal := errors.Join(decodeErr, kindErr)
	switch {
	case refusal != nil:
	case !roles.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, deps.KeptLanes, stored, notice)
		if err != nil {
			return err
		}
		if reason != "" {
			refusal = errors.New(reason)
		}
	}
	return inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		var appended []model.Event
		if refusal == nil {
			switch kind {
			case bus.KeptCopyDispatchDelivery:
				receipts, held, err := settleKeptDelivery(ctx, deps, tx, post, notice)
				if err != nil {
					return nil, err
				}
				if !held {
					refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
				}
				appended = receipts
			case bus.KeptCopyOutbox:
				eventType, routed, err := routedEventToRole(ctx, tx, eventID, notice.Role)
				if err != nil {
					return nil, err
				}
				if !routed {
					refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
				} else if appended, err = oneEvent(recordExpiry(ctx, deps, tx, eventID, notice, eventType == model.ControllerFeedEventType)); err != nil {
					return nil, err
				}
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "event_id", notice.EventID, "role", notice.Role,
				"copy_sequence", notice.Sequence, "error", refusal)
		}
		if _, err := tx.Exec(ctx, `
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, $2)
			on conflict (id) do update set
				sequence = case when outbox_kept_expiry_cursor.stream_id = excluded.stream_id
					then greatest(outbox_kept_expiry_cursor.sequence, excluded.sequence) else excluded.sequence end,
				stream_id = excluded.stream_id
		`, int64(stored.Sequence), streamID); err != nil {
			return nil, err
		}
		return appended, nil
	})
}

type keptDeliveryAttempts struct {
	left        bool
	owner       model.Event
	receiptType string
	fail        func(ctx context.Context, tx pgx.Tx, notice bus.KeptCopyExpiry, failure string) ([]settledAttempt, error)
}

type settledAttempt struct {
	attempt int
	payload any
}

func keptDeliveryAttemptsOf(
	ctx context.Context, tx pgx.Tx, w model.AttemptWitness, post listenerwire.DispatchPost, target string,
) (keptDeliveryAttempts, bool, error) {
	if post.Kind == listenerwire.DispatchPostComment {
		return keptCommentAttempts(ctx, tx, w, post, target)
	}
	return keptMessageAttempts(ctx, tx, w, post, target)
}

func keptCommentAttempts(
	ctx context.Context, tx pgx.Tx, w model.AttemptWitness, post listenerwire.DispatchPost, target string,
) (keptDeliveryAttempts, bool, error) {
	var owner model.Event
	var askID *string
	var left bool
	err := tx.QueryRow(ctx, `
		select c.issue_key, c.artifact_id::text, c.ask_id::text,
		       num_nonnulls(c.issue_key, c.artifact_id) = 0 or coalesce(attempts.left_alone, false)
		from comments c
		cross join lateral (
			select count(*) as held,
			       bool_and(`+model.LaterReleaseCommentAttemptSQL(w, "d")+`) filter (where d.state in ('pending', 'queued')) as left_alone
			from comment_deliveries d where d.comment_id = c.id and d.target = $2
		) attempts
		where c.id = $1 and attempts.held > 0
	`, post.ID, target).Scan(&owner.IssueKey, &owner.ArtifactID, &askID, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	return keptDeliveryAttempts{
		left:        left,
		owner:       owner,
		receiptType: "comment.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, notice bus.KeptCopyExpiry, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries d set state = 'failed', error = $5, envelope_id = null, kept_sequence = null
				where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3
				  and (d.kept_sequence is null or d.kept_sequence <= $4)
				  and d.state = 'queued' and d.session_id is null and d.reply_id is null
				  and not `+model.LaterReleaseCommentAttemptSQL(w, "d")+`
				returning d.attempt, d.delivery, d.duplicate
			`, post.ID, target, notice.EventID, int64(notice.Sequence), failure)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, payload: payload}, err
			})
		},
	}, true, nil
}

func keptMessageAttempts(
	ctx context.Context, tx pgx.Tx, w model.AttemptWitness, post listenerwire.DispatchPost, target string,
) (keptDeliveryAttempts, bool, error) {
	var issueKey *string
	err := tx.QueryRow(ctx, `
		select m.issue_key from messages m
		where m.id = $1 and (m.target = $2 or exists (
			select 1 from message_deliveries d where d.message_id = $1 and `+model.MessageAttemptTargetSQL(w, "d")+` = $2))
	`, post.ID, target).Scan(&issueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	owner := model.Event{IssueKey: issueKey}
	if issueKey == nil {
		owner.Payload = model.MessageDeliveryEventPayload{Target: target}
	}
	return keptDeliveryAttempts{
		owner:       owner,
		receiptType: "message.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, notice bus.KeptCopyExpiry, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries d set state = 'failed', error = $4, envelope_id = null
				where d.message_id = $1 and `+model.MessageAttemptTargetSQL(w, "d")+` = $2 and d.envelope_id = $3
				  and d.state = 'queued' and d.session_id = '' and d.reply_id is null
				  and not `+model.LaterReleaseMessageAttemptSQL(w, "d")+`
				returning d.attempt, d.delivery, d.duplicate
			`, post.ID, target, notice.EventID, failure)
			if err != nil {
				return nil, err
			}
			settled, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, payload: payload}, err
			})
			if err != nil || !bool(w) || len(settled) == 0 {
				return settled, err
			}
			attempts := make([]int, len(settled))
			for index, one := range settled {
				attempts[index] = one.attempt
			}
			_, err = tx.Exec(ctx, `
				update comment_deliveries c set kept_sequence = null
				from message_deliveries d
				where d.message_id = $1 and d.attempt = any($2)
				  and c.comment_id = d.message_id and c.target = d.comment_target and c.attempt = d.comment_attempt
				  and c.kept_sequence is not null
			`, post.ID, attempts)
			return settled, err
		},
	}, true, nil
}

func settleKeptDelivery(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) ([]model.Event, bool, error) {
	w, err := readWitness(ctx, deps.Store, tx)
	if err != nil {
		return nil, false, err
	}
	attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, w, post, "role:"+notice.Role)
	if err != nil || !held {
		return nil, false, err
	}
	if attempts.left {
		if err := recordKeptDeliveryEnd(ctx, tx, post, notice); err != nil {
			return nil, false, err
		}
		slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it; its end is recorded and its attempts are left to the later release",
			"post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
			"copy_sequence", notice.Sequence, "forward_unconfirmed", notice.ForwardUnconfirmed)
		return nil, true, nil
	}
	if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
		return nil, false, err
	}
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return nil, false, err
	}
	if err := recordKeptDeliveryEnd(ctx, tx, post, notice); err != nil {
		return nil, false, err
	}
	settled, err := attempts.fail(ctx, tx, notice, model.KeptDeliveryExpiredError(notice.ForwardUnconfirmed))
	if err != nil {
		return nil, false, err
	}
	var receipts []model.Event
	for _, one := range settled {
		receipt := attempts.owner
		receipt.Type, receipt.Actor, receipt.Payload = attempts.receiptType, graphWriter, one.payload
		appended, err := deps.Broker.Append(ctx, tx, receipt)
		if err != nil {
			return nil, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", attempts.receiptType, post.Kind, post.ID, one.attempt, err)
		}
		receipts = append(receipts, appended)
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it; its unanswered attempts that this build sends are settled undelivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "forward_unconfirmed", notice.ForwardUnconfirmed, "settled", len(receipts))
	return receipts, true, nil
}

func recordKeptDeliveryEnd(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) error {
	end := store.KeptDeliveryExpiry{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	if err := errors.Join(
		store.RecordKeptDeliveryExpiry(ctx, tx, end, notice.ForwardUnconfirmed),
		store.RecordKeptDeliveryCopyExpiry(ctx, tx, end, notice.Sequence, notice.ForwardUnconfirmed),
	); err != nil {
		return fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	return nil
}

func noticedCopy(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage, notice bus.KeptCopyExpiry) (string, error) {
	if notice.Sequence == 0 || notice.Sequence >= stored.Sequence {
		return fmt.Sprintf("it names the copy at sequence %d, which is not below its own %d", notice.Sequence, stored.Sequence), nil
	}
	held, err := laneCopyAt(ctx, reader, notice.Role, notice.Sequence, notice.CopyKind(), notice.SourceEventID, notice.DedupeKey)
	if err != nil {
		return "", err
	}
	switch held.state {
	case laneCopyOfEvent:
		if held.item.EventID != notice.EventID {
			return fmt.Sprintf("role %s's kept lane holds at sequence %d event %s's copy under dedupe key %s as envelope %q, not the notice's envelope %q",
				notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.EventID, notice.EventID), nil
		}
		return "", nil
	case laneCopyUndecodable:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d a message no read can decode, which is no copy Dispatch's outbox kept: %v",
			notice.Role, notice.Sequence, held.decodeErr), nil
	case laneCopyOther:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d another copy than event %s's under dedupe key %s (event %q, source %q, dedupe key %q)",
			notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.SourceEventID, held.item.Source, held.item.DedupeKey), nil
	}
	first, err := reader.NextStoredMessage(ctx, ">", 1)
	switch {
	case errors.Is(err, natsgo.ErrMsgNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the first message the stream holds: %w", err)
	case notice.Sequence < first.Sequence:
		return "", nil
	}
	return fmt.Sprintf("role %s's kept lane holds nothing at sequence %d, which is at or past the first message the stream holds (%d), so no copy of the lane's was dropped there",
		notice.Role, notice.Sequence, first.Sequence), nil
}

type laneCopyState int

const (
	laneCopyNone laneCopyState = iota
	laneCopyUndecodable
	laneCopyOther
	laneCopyOfEvent
)

type laneCopy struct {
	state     laneCopyState
	item      contracts.Envelope
	decodeErr error
}

func laneCopyAt(ctx context.Context, reader KeptLaneReader, role string, seq uint64, want bus.KeptCopyKind, sourceEventID, dedupeKey string) (laneCopy, error) {
	stored, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) || err == nil && stored.Sequence != seq {
		return laneCopy{state: laneCopyNone}, nil
	}
	if err != nil {
		return laneCopy{}, fmt.Errorf("read role %s's kept lane at %d: %w", role, seq, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return laneCopy{state: laneCopyUndecodable, decodeErr: err}, nil
	}
	if !copyOfEvent(item, want, sourceEventID, dedupeKey) {
		return laneCopy{state: laneCopyOther, item: item}, nil
	}
	return laneCopy{state: laneCopyOfEvent, item: item}, nil
}

func copyOfEvent(item contracts.Envelope, want bus.KeptCopyKind, sourceEventID, dedupeKey string) bool {
	return bus.ClassifyKeptCopy(item) == want && item.SourceEventID == sourceEventID && item.DedupeKey == dedupeKey
}

func routedEventToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (eventType string, routed bool, err error) {
	err = tx.QueryRow(ctx, `
		select type,
			$2 = any(published_destinations) or exists (
				select 1 from comment_fallback_copies where event_id = $1 and destination = $2
			)
		from events where id = $1
	`, eventID, contracts.RoleTopicPrefix+role).Scan(&eventType, &routed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry, controllerFeed bool) (*model.Event, error) {
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	attempts := slog.Group("expiry", "event_id", eventID, "role", notice.Role, "notice_attempt", notice.Attempt,
		"copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey)
	var repeat, ended bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(copy_sequence = $3), false), coalesce(bool_or(outcome = $4), false),
		       coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, int64(notice.Sequence), expiryUndelivered).Scan(&repeat, &ended, &attempt); err != nil {
		return nil, err
	}
	if repeat {
		slog.Info("dispatch outbox: an expiry notice repeats one already recorded", attempts)
		return nil, nil
	}
	if ended {
		slog.Info("dispatch outbox: an expiry notice names an event already recorded undelivered to the role; nothing is kept again", attempts)
		return nil, nil
	}
	undelivered := !controllerFeed && attempt >= maxRoleKeeps
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
		values ($1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end)
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	if !undelivered {
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	return endRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
		EventID: eventID, Role: notice.Role, Keeps: attempt, KeptAt: keptAt, DroppedAt: droppedAt, Reason: model.RoleUndeliveredExpired,
	})
}
