package outbox

import (
	"cmp"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

var keptExpiryNotices = bus.KeptExpiredSubject(">")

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

// KeptLaneReader reads the notices that Envoy writes of a message that ended with no session taking it
// (bus.KeptExpiredSubjectPrefix), and the identity of the stream that holds them, which tells the notices' cursor to
// start again in a stream created again since it was written (keptExpiryStart). It is bus.ErrNoStreamID for a stream
// that carries none.
type KeptLaneReader interface {
	NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error)
	StreamID(ctx context.Context) (string, error)
}

// boundedKeptLanes ends each read of Deps.KeptLanes after probeTimeout. Its deadline shows in the context, since a read
// whose context shows none waits out a longer one of the bus.
type boundedKeptLanes struct {
	reader KeptLaneReader
	clock  *timerClock
}

func (b boundedKeptLanes) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextKeptMessage(ctx, subject, after, searched)
}

func (b boundedKeptLanes) StreamID(ctx context.Context) (string, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.StreamID(ctx)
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

func readExpiryNotice(stored bus.StoredMessage) expiryNotice {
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
	case !roleresolution.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	case notice.FinalReason != "" && notice.CopyKind() == bus.KeptCopyOutbox:
		if own := events.EnvelopeEventID(read.eventID); notice.DedupeKey != own {
			read.refusal = fmt.Errorf("its dedupe key %q is not that of its event, %q", notice.DedupeKey, own)
		}
	}
	return read
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	read := readExpiryNotice(stored)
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
				routed, err := routedEventToRole(ctx, tx, eventID, notice.Role)
				if err != nil {
					return holderWrite{}, err
				}
				if !routed {
					refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
				} else if written.commitComment, err = recordExpiry(ctx, deps, tx, eventID, notice); err != nil {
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
	fail         func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string, final bool) ([]settledAttempt, error)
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
	return `(select i.last_error from delivery_intents i
		where i.post_kind = ` + kind + ` and i.post_id = ` + post + ` and i.target = ` + target + `
		  and i.attempt = d.attempt and i.last_error = any(` + causes + `))`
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
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string, final bool) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries d set state = 'failed', envelope_id = null,
					error = coalesce(case when not $8 then `+lostAnswerCauseSQL("$6", "d.comment_id", "d.target", "$7")+` end, case d.state when 'sent' then $5 else $4 end)
				from comment_deliveries was
				where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3 and d.reply_id is null
				  and (d.state = 'sent' or d.state = 'queued' and (d.session_id is null or $8))
				  and was.comment_id = d.comment_id and was.target = d.target and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, was.state = 'sent'
			`, post.ID, target, envelopeID, unheld, sent, model.IntentPostComment, rolesend.PossiblyDeliveredCauses, final)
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
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, unheld, sent string, final bool) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries d set state = 'failed', envelope_id = null, role_send_ended = d.role_send_ended or $8,
					error = coalesce(case when not $8 then `+lostAnswerCauseSQL("$5", "d.message_id", "$6", "$7")+` end, case d.state when 'sent' then $4 else $3 end)
				from message_deliveries was
				where d.message_id = $1 and d.envelope_id = $2 and d.reply_id is null
				  and (d.state = 'sent' or d.state = 'queued' and (d.session_id = '' or $8))
				  and was.message_id = d.message_id and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, was.state = 'sent'
			`, post.ID, envelopeID, unheld, sent, model.IntentPostMessage, target, rolesend.PossiblyDeliveredCauses, final)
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
	final := notice.FinalReason != ""
	unheld := rolesend.KeptEnd{ForwardUnconfirmed: notice.ForwardUnconfirmed, FinalReason: notice.FinalReason}
	sent := rolesend.KeptEnd{Sent: true, ForwardUnconfirmed: notice.ForwardUnconfirmed, FinalReason: notice.FinalReason}
	settled, err := attempts.fail(ctx, tx, notice.EventID, unheld.Failure(), sent.Failure(), final)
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

func recordKeptDeliveryEnd(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) error {
	end := store.KeptDeliveryExpiry{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	record := func() error { return store.RecordKeptDeliveryExpiry(ctx, tx, end, notice.ForwardUnconfirmed) }
	if notice.FinalReason != "" {
		record = func() error { return store.RecordFinalDeliveryEnd(ctx, tx, end, notice.FinalReason) }
	}
	if err := record(); err != nil {
		return fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	return nil
}

func routedEventToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (routed bool, err error) {
	err = tx.QueryRow(ctx, `
		select exists (select 1 from unnest(published_destinations) as d(topic) where `+subjectnames.RoleClaimSQL("d.topic")+` = $2)
			or exists (select 1 from comment_fallback_copies f
				where f.comment_id = `+store.CastableUUID("payload ->> 'id'")+`
					and f.event_id = $1 and `+subjectnames.RoleClaimSQL("f.destination")+` = $2)
		from event_delivery where id = $1
	`, eventID, role).Scan(&routed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry) (model.CommitComment, error) {
	var ended bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(outcome = $3), false), coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, expiryUndelivered).Scan(&ended, &attempt); err != nil {
		return nil, err
	}
	if ended {
		slog.Info("dispatch outbox: an expiry notice names an event already recorded undelivered to the role", slog.Group("expiry",
			"event_id", eventID, "role", notice.Role, "copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey, "final_reason", notice.FinalReason))
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome,
			 first_tried_at, last_try_reason, first_try_unknown)
		select $1, $2, $3, $4, $5, $6, $7, now(), $8,
			r.first_tried_at, case when $9 or `+rolesend.CopyTryReasonSQL("r")+` = $10 or $3 = 1 and coalesce(r.first_try_unknown, true) then $10 end,
			coalesce(r.first_try_unknown, true)
		from `+roleRowSQL+` and $3 = 1
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, time.UnixMilli(notice.KeptAt).UTC(),
		time.UnixMilli(notice.DroppedAt).UTC(), expiryUndelivered, notice.ForwardUnconfirmed, rolesend.MaybeStored); err != nil {
		return nil, err
	}
	tell := endedAfterItsHour
	if notice.FinalReason != "" {
		tell = func(bool, string) rolesend.Account { return rolesend.KeptEnd{FinalReason: notice.FinalReason}.Tell("") }
	}
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, tell: tell})
}
