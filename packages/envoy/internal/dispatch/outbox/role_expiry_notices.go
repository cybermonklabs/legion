package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

var (
	keptExpiryNotices = bus.KeptExpiredSubject(">")
	keptMessages      = bus.KeptFilter()
)

// maxNoticedRoleBytes is the longest role name whose expiry notice recordKeptExpiry handles. A
// notice's row keys the name: outbox_role_copy_expiries by (event_id, role, keep_attempt), and
// kept_delivery_expiries by the delivery and the role. A btree entry holds at most 2,704 bytes, the
// rest of its key included. A refused row fails the transaction that moves the notices' cursor, so
// it would stop the notices of every role.
const maxNoticedRoleBytes = 2600

// shortName is name as a log line carries it: whole, or its start where it is too long to read.
func shortName(name string) string {
	const most = 300
	if len(name) <= most {
		return name
	}
	return name[:most] + "…"
}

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
		stored, searched, err := deps.KeptLanes.NextKeptMessage(ctx, keptExpiryNotices, after, stream.searched)
		further := searched.Through != stream.searched.Through
		stream.searched = searched
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, false
		}
		if err != nil {
			if further && ctx.Err() == nil && !errors.Is(err, bus.ErrUnreadableSubject) {
				return true, false
			}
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

func (o *Outbox) readMarkedExpiries(ctx context.Context, hold fence) (full, failed bool) {
	deps := o.deps
	if deps.ReadMarkedExpiries == nil || deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	pull, cancel := context.WithTimeout(ctx, probeTimeout)
	deliveries, err := deps.ReadMarkedExpiries(pull, batchSize)
	cancel()
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read marked expiry notices", "error", err)
		}
		return false, true
	}
	for _, delivery := range deliveries {
		if o.pastDeadline(hold) {
			return false, false
		}
		if err := recordMarkedExpiryNotice(ctx, deps, o.instance, delivery.Notice); err != nil {
			if errors.Is(err, errNotTheHolder) {
				return false, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: commit marked expiry without acknowledging it", "sequence", delivery.Notice.Sequence, "error", err)
			}
			return false, true
		}
		ack, cancel := context.WithTimeout(ctx, probeTimeout)
		err := delivery.Ack(ack)
		cancel()
		if err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: acknowledge committed marked expiry", "sequence", delivery.Notice.Sequence, "error", err)
			}
			return false, true
		}
	}
	return len(deliveries) == batchSize, false
}

func recordMarkedExpiryNotice(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	read, err := readExpiryNotice(ctx, deps.KeptLanes, stored)
	if err != nil {
		return err
	}
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("marked expiry notice %d", stored.Sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		refusal := read.refusal
		if refusal == nil {
			eventType, routed, err := routedEventToRole(ctx, tx, read.eventID, read.Role)
			if err != nil {
				return holderWrite{}, err
			}
			if routed && eventType != model.ControllerFeedEventType {
				return holderWrite{}, storeMarkedExpiry(ctx, tx, read)
			}
			refusal = fmt.Errorf("event %d is no ordinary copy routed to role %s", read.eventID, read.Role)
		}
		slog.Error("dispatch outbox: refused a marked expiry notice", "sequence", stored.Sequence, "error", refusal)
		return holderWrite{}, nil
	})
}

func storeMarkedExpiry(ctx context.Context, tx pgx.Tx, read expiryNotice) error {
	_, err := tx.Exec(ctx, `
		insert into outbox_marked_role_copy_expiries
			(source_stream_id, event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		select $1, $2, $3, $4, $5, $6, $7, $8
		where not exists (
			select from outbox_marked_role_copy_expiries legacy
			where legacy.source_stream_id is null and legacy.event_id = $2 and legacy.role = $3
			  and legacy.copy_sequence = $5 and legacy.dedupe_key = $6
		)
		on conflict (source_stream_id, event_id, role, keep_attempt, copy_sequence) do nothing
	`, read.SourceStreamID, read.eventID, read.Role, read.Attempt, int64(read.Sequence), read.DedupeKey,
		time.UnixMilli(read.KeptAt).UTC(), time.UnixMilli(read.DroppedAt).UTC())
	return err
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
	id       string
	at       time.Time
	searched bus.KeptSearch
}

func (r *keptStreamRead) refresh(ctx context.Context, reader KeptLaneReader, force bool) error {
	if !force && !r.at.IsZero() && time.Since(r.at) < keptExpiryReadEvery {
		return nil
	}
	id, err := reader.StreamID(ctx)
	if err != nil {
		return err
	}
	r.id, r.at = id, time.Now()
	return nil
}

type expiryNotice struct {
	bus.KeptCopyExpiry
	post    listenerwire.DispatchPost
	eventID int64
	refusal error
}

func readExpiryNotice(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage) (expiryNotice, error) {
	var read expiryNotice
	decodeErr := json.Unmarshal(stored.Data, &read.KeptCopyExpiry)
	notice := read.KeptCopyExpiry
	var kindErr error
	switch notice.CopyKind() {
	case bus.KeptCopyDispatchDelivery:
		read.post, _ = bus.ParseDispatchPostEventID(notice.SourceEventID)
	case bus.KeptCopyOutbox:
		read.eventID, kindErr = strconv.ParseInt(notice.SourceEventID, 10, 64)
	default:
		kindErr = fmt.Errorf("its dedupe key %q, its source event id %q and its keep_for %q name neither an outbox event's copy nor a delivery's", notice.DedupeKey, notice.SourceEventID, notice.KeepFor)
	}
	read.refusal = errors.Join(decodeErr, kindErr)
	switch {
	case read.refusal != nil:
	case len(notice.Role) > maxNoticedRoleBytes:
		read.refusal = fmt.Errorf("its role's name is %d bytes long, past the %d a notice's rows hold", len(notice.Role), maxNoticedRoleBytes)
	case !roles.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject == topology.MarkedExpirySubject:
		reason, err := markedCopyRefusal(ctx, reader, notice, read.eventID)
		if err != nil {
			return expiryNotice{}, err
		}
		if reason != "" {
			read.refusal = errors.New(reason)
		}
	case notice.DeferredForOrdinaryHolder:
		read.refusal = errors.New("marked expiry is on the legacy notification stream")
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, reader, stored, notice)
		if err != nil {
			return expiryNotice{}, err
		}
		if reason != "" {
			read.refusal = errors.New(reason)
		}
	}
	return read, nil
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	read, err := readExpiryNotice(ctx, deps.KeptLanes, stored)
	if err != nil {
		return err
	}
	notice, kind, post, eventID := read.KeptCopyExpiry, read.CopyKind(), read.post, read.eventID
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("expiry notice %d", stored.Sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		var written holderWrite
		refusal := read.refusal
		if refusal == nil {
			switch kind {
			case bus.KeptCopyDispatchDelivery:
				var held bool
				var err error
				if written, held, err = settleKeptDelivery(ctx, deps, tx, post, notice); err != nil {
					return holderWrite{}, err
				}
				if !held {
					refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
				}
			case bus.KeptCopyOutbox:
				eventType, routed, err := routedEventToRole(ctx, tx, eventID, notice.Role)
				if err != nil {
					return holderWrite{}, err
				}
				if !routed {
					refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
				} else if written.commitComment, err = recordExpiry(ctx, deps, tx, eventID, streamID, notice, eventType == model.ControllerFeedEventType); err != nil {
					return holderWrite{}, err
				}
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.Sequence, "subject", shortName(stored.Subject), "event_id", notice.EventID,
				"source_event_id", notice.SourceEventID, "role", shortName(notice.Role), "copy_sequence", notice.Sequence, "error", refusal)
		}
		if _, err := tx.Exec(ctx, `
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, $2)
			on conflict (id) do update set
				sequence = case when outbox_kept_expiry_cursor.stream_id = excluded.stream_id
					then greatest(outbox_kept_expiry_cursor.sequence, excluded.sequence) else excluded.sequence end,
				stream_id = excluded.stream_id
		`, int64(stored.Sequence), streamID); err != nil {
			return holderWrite{}, err
		}
		return written, nil
	})
}

type keptDeliveryAttempts struct {
	laterRelease bool
	owner        model.Event
	// fail ends each attempt that the copy envelopeID carried and that has no reply: one that waits for a holder
	// with the failure unheld, and one that was sent to a session with the failure sent.
	fail func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string) ([]settledAttempt, error)
}

type settledAttempt struct {
	attempt int
	sent    bool
	failure string
	receipt model.Event
}

func keptDeliveryAttemptsOf(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	if post.Kind == listenerwire.DispatchPostComment {
		return keptCommentAttempts(ctx, tx, post, target)
	}
	return keptMessageAttempts(ctx, tx, post, target)
}

// lostAnswerCauseSQL is the cause that the intent of the attempt in row d keeps of a try that may have
// arrived, one of causes, and null where it keeps none.
func lostAnswerCauseSQL(kind, post, target, causes string) string {
	cause := model.LastRetryFailureSQL("i.last_error")
	return `(select ` + cause + ` from delivery_intents i
		where i.post_kind = ` + kind + ` and i.post_id = ` + post + ` and i.target = ` + target + `
		  and i.attempt = d.attempt and ` + cause + ` = any(` + causes + `))`
}

func keptCommentAttempts(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	var owner model.Event
	var askID *string
	var laterRelease bool
	err := tx.QueryRow(ctx, `
		select issue_key, artifact_id::text, ask_id::text, `+model.LaterReleasePostSQL("comments.id")+` from comments
		where id = $1 and exists (select 1 from comment_deliveries where comment_id = $1 and target = $2)
	`, post.ID, target).Scan(&owner.IssueKey, &owner.ArtifactID, &askID, &laterRelease)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	return keptDeliveryAttempts{
		laterRelease: laterRelease,
		owner:        owner,
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries d set state = 'failed', envelope_id = null,
					error = coalesce(`+lostAnswerCauseSQL("$6", "d.comment_id", "d.target", "$7")+`, case d.state when 'sent' then $5 else $4 end)
				from comment_deliveries was
				where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3 and d.reply_id is null
				  and (d.state = 'sent' or d.state = 'queued' and d.session_id is null)
				  and was.comment_id = d.comment_id and was.target = d.target and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, was.state = 'sent'
			`, post.ID, target, envelopeID, unheld, sent, model.IntentPostComment, rolesend.PossiblyDeliveredCauses)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed,
				}
				var wasSent bool
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error, &wasSent)
				return settledAttempt{attempt: payload.Attempt, sent: wasSent, failure: payload.Error, receipt: model.CommentDeliveryEvent.New(owner, graphWriter, payload)}, err
			})
		},
	}, true, nil
}

func keptMessageAttempts(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	var issueKey *string
	err := tx.QueryRow(ctx, `select issue_key from messages where id = $1 and target = $2`, post.ID, target).Scan(&issueKey)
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
		owner: owner,
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries d set state = 'failed', envelope_id = null,
					error = coalesce(`+lostAnswerCauseSQL("$5", "d.message_id", "$6", "$7")+`, case d.state when 'sent' then $4 else $3 end)
				from message_deliveries was
				where d.message_id = $1 and d.envelope_id = $2 and d.reply_id is null
				  and (d.state = 'sent' or d.state = 'queued' and d.session_id = '')
				  and was.message_id = d.message_id and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, was.state = 'sent'
			`, post.ID, envelopeID, unheld, sent, model.IntentPostMessage, target, rolesend.PossiblyDeliveredCauses)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed,
				}
				var wasSent bool
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error, &wasSent)
				return settledAttempt{attempt: payload.Attempt, sent: wasSent, failure: payload.Error, receipt: model.MessageDeliveryEvent.New(owner, graphWriter, payload)}, err
			})
		},
	}, true, nil
}

func settleKeptDelivery(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) (written holderWrite, held bool, err error) {
	attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+notice.Role)
	if err != nil || !held {
		return holderWrite{}, false, err
	}
	if attempts.laterRelease {
		if err := recordKeptDeliveryEnd(ctx, tx, post, notice); err != nil {
			return holderWrite{}, false, err
		}
		slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it; the later release wrote the post, so its end is recorded and its attempts are left to that release",
			"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
			"copy_sequence", notice.Sequence, "forward_unconfirmed", notice.ForwardUnconfirmed)
		return holderWrite{}, true, nil
	}
	if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
		return holderWrite{}, false, err
	}
	if err := recordKeptDeliveryEnd(ctx, tx, post, notice); err != nil {
		return holderWrite{}, false, err
	}
	unheld := rolesend.KeptEnd{ForwardUnconfirmed: notice.ForwardUnconfirmed}
	sent := rolesend.KeptEnd{Sent: true, ForwardUnconfirmed: notice.ForwardUnconfirmed}
	settled, err := attempts.fail(ctx, tx, notice.EventID, unheld.Failure(), sent.Failure())
	if err != nil {
		return holderWrite{}, false, err
	}
	ended, end, kept := rolesend.End{Role: notice.Role, Post: post}, unheld, ""
	for _, one := range settled {
		if one.sent {
			end = sent
		}
		kept = cmp.Or(kept, rolesend.LastingCause(one.failure))
		appended, err := deps.Broker.Append(ctx, tx, one.receipt)
		if err != nil {
			return holderWrite{}, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", one.receipt.Type, post.Kind, post.ID, one.attempt, err)
		}
		written.appended = append(written.appended, appended)
		ended.Attempts = append(ended.Attempts, one.attempt)
	}
	if len(settled) != 0 {
		ended.Known = end.Tell(kept)
		if written.commitComment, err = deps.Undelivered.Queue(ctx, tx, ended); err != nil {
			return holderWrite{}, false, err
		}
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it from there; its attempts without a reply are settled undelivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "forward_unconfirmed", notice.ForwardUnconfirmed, "settled", len(settled))
	return written, true, nil
}

func markedCopyRefusal(ctx context.Context, reader KeptLaneReader, notice bus.KeptCopyExpiry, eventID int64) (string, error) {
	if !notice.DeferredForOrdinaryHolder || notice.SourceStreamID == "" || eventID <= 0 ||
		notice.Sequence == 0 || notice.Sequence > math.MaxInt64 || notice.Attempt <= 0 || notice.Attempt > math.MaxInt32 ||
		notice.SourceEventID != strconv.FormatInt(eventID, 10) || notice.EventID != "dispatch-"+notice.SourceEventID ||
		notice.DedupeKey == "" || notice.KeptAt <= 0 || notice.DroppedAt < notice.KeptAt {
		return "marked notice has no valid original outbox copy identity", nil
	}
	streamID, err := reader.StreamID(ctx)
	if err != nil {
		return "", err
	}
	if streamID != notice.SourceStreamID {
		return "", nil
	}
	return checkNoticedCopy(ctx, reader, notice)
}

func recordKeptDeliveryEnd(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) error {
	end := store.KeptDeliveryExpiry{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, notice.ForwardUnconfirmed); err != nil {
		return fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	return nil
}

func noticedCopy(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage, notice bus.KeptCopyExpiry) (string, error) {
	if notice.Sequence == 0 || notice.Sequence >= stored.Sequence {
		return fmt.Sprintf("it names the copy at sequence %d, which is not below its own %d", notice.Sequence, stored.Sequence), nil
	}
	return checkNoticedCopy(ctx, reader, notice)
}

func checkNoticedCopy(ctx context.Context, reader KeptLaneReader, notice bus.KeptCopyExpiry) (string, error) {
	held, err := laneCopyAt(ctx, reader, notice.Role, notice.Sequence, notice.CopyKind(), notice.SourceEventID, notice.DedupeKey)
	if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
		return "", err
	}
	switch held.state {
	case laneCopyOfEvent:
		if held.item.EventID != notice.EventID {
			return fmt.Sprintf("role %s's kept lane holds at sequence %d event %s's copy under dedupe key %s as envelope %q, not the notice's envelope %q",
				notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.EventID, notice.EventID), nil
		}
		if notice.DeferredForOrdinaryHolder && held.attempt != notice.Attempt {
			return fmt.Sprintf("the marked notice names keep attempt %d, but original sequence %d holds attempt %d", notice.Attempt, notice.Sequence, held.attempt), nil
		}
		return "", nil
	case laneCopyUndecodable:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d a message no read can decode, which is no copy Dispatch's outbox kept: %v",
			notice.Role, notice.Sequence, held.decodeErr), nil
	case laneCopyOther:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d another copy than event %s's under dedupe key %s (event %q, source %q, dedupe key %q)",
			notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.SourceEventID, held.item.Source, held.item.DedupeKey), nil
	case laneCopyElsewhere:
		return fmt.Sprintf("the stream holds at sequence %d a message on %s, which is no kept lane of role %s", notice.Sequence, held.subject, notice.Role), nil
	}
	first, firstErr := reader.NextStoredMessage(ctx, ">", 1)
	switch {
	case firstErr != nil && !errors.Is(firstErr, natsgo.ErrMsgNotFound):
		return "", fmt.Errorf("read the first message the server can read: %w", firstErr)
	case firstErr != nil || notice.Sequence < first.Sequence:
		return "", nil
	case err != nil:
		return "", err
	}
	return fmt.Sprintf("role %s's kept lane holds nothing at sequence %d, which is at or past the first message the server can read (%d), so no copy of the lane's was dropped there",
		notice.Role, notice.Sequence, first.Sequence), nil
}

type laneCopyState int

const (
	laneCopyNone laneCopyState = iota
	laneCopyElsewhere
	laneCopyUndecodable
	laneCopyOther
	laneCopyOfEvent
)

type laneCopy struct {
	state     laneCopyState
	item      contracts.Envelope
	attempt   int
	decodeErr error
	subject   string
}

func laneCopyAt(ctx context.Context, reader KeptLaneReader, role string, seq uint64, want bus.KeptCopyKind, sourceEventID, dedupeKey string) (laneCopy, error) {
	stored, err := reader.StoredMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), keptMessages, seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return laneCopy{state: laneCopyNone}, nil
	}
	if err != nil {
		return laneCopy{}, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	if owner, _, kept := bus.ParseKeptRoleSubject(stored.Subject); !kept || owner != role {
		return laneCopy{state: laneCopyElsewhere, subject: stored.Subject}, nil
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return laneCopy{state: laneCopyUndecodable, decodeErr: err}, nil
	}
	if !copyOfEvent(item, cmp.Or(stored.Keep.Key, item.DedupeKey), want, sourceEventID, dedupeKey) {
		return laneCopy{state: laneCopyOther, item: item}, nil
	}
	return laneCopy{state: laneCopyOfEvent, item: item, attempt: bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role)}, nil
}

func copyOfEvent(item contracts.Envelope, key string, want bus.KeptCopyKind, sourceEventID, dedupeKey string) bool {
	return bus.ClassifyKeptCopy(item) == want && item.SourceEventID == sourceEventID && key == dedupeKey
}

func routedEventToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (eventType string, routed bool, err error) {
	err = tx.QueryRow(ctx, `
		select type,
			exists (select 1 from unnest(published_destinations) as d(topic) where `+subjectnames.RoleClaimSQL("d.topic")+` = $2)
			or exists (select 1 from comment_fallback_copies f
				where f.comment_id = `+store.CastableUUID("payload ->> 'id'")+`
					and f.event_id = $1 and `+subjectnames.RoleClaimSQL("f.destination")+` = $2)
		from event_delivery where id = $1
	`, eventID, role).Scan(&eventType, &routed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, streamID string, notice bus.KeptCopyExpiry, controllerFeed bool) (model.CommitComment, error) {
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	attempts := slog.Group("expiry", "event_id", eventID, "role", notice.Role, "notice_attempt", notice.Attempt,
		"copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey)
	var repeat, ended, over bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(copy_sequence = $3), false), coalesce(bool_or(outcome = $4), false),
		       coalesce(bool_or(outcome = any($5) and dedupe_key = $6), false), coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, int64(notice.Sequence), expiryUndelivered, []string{expiryForwarded, expirySkipped}, notice.DedupeKey).
		Scan(&repeat, &ended, &over, &attempt); err != nil {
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
	// A keep whose answer was lost stays in the stream after its retry forwarded or skipped the event. A
	// takeover's copy has a dedupe key of its own, and is owed a keep.
	if over {
		slog.Info("dispatch outbox: an expiry notice names a copy of an event the role is owed no more: it was forwarded to the holder or skipped; nothing is kept again", attempts)
		return nil, nil
	}
	replaced, err := historicalKeptCopyReplaced(ctx, tx, streamID, notice)
	if err != nil {
		return nil, err
	}
	undelivered := !controllerFeed && attempt >= maxRoleKeeps && !replaced
	outcome := expiryUndelivered
	if replaced {
		outcome = expiryForwarded
	}
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome,
			 first_tried_at, last_try_reason, first_try_unknown)
		select $1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end,
			r.first_tried_at, case when $10 or r.last_try_reason = $11 or r.open_try_at is not null or $3 = 1 and coalesce(r.first_try_unknown, true) then $11 end,
			coalesce(r.first_try_unknown, true)
		from `+roleRowSQL+` and $3 = 1
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered || replaced, outcome,
		notice.ForwardUnconfirmed, rolesend.MaybeStored)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	if replaced {
		slog.Info("dispatch outbox: an expiry notice names a historical kept copy that custody replaced and delivered; nothing is kept again",
			attempts, "keeps", attempt)
		return nil, nil
	}
	if !undelivered {
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, tell: endedAfterEveryKeep})
}

func historicalKeptCopyReplaced(ctx context.Context, tx pgx.Tx, streamID string, notice bus.KeptCopyExpiry) (bool, error) {
	var subject string
	err := tx.QueryRow(ctx, `
		select subject from public.historical_dispatch_mail
		where stream_id = $1 and stream_sequence = $2 and delivered_sequence is not null
	`, streamID, int64(notice.Sequence)).Scan(&subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	role, kept := bus.HistoricalKeptDispatchRole(subject)
	return kept && role == notice.Role, nil
}
