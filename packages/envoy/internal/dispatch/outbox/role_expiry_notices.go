//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7486
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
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

// ExpiryNoticeRefusal is the outbox's judgement of stored, a message on the listener's expiry
// notice lane (bus.KeptExpiredSubjectPrefix), made before the outbox's transaction: the notice's
// decode and its kind, its role and the subject it was stored on, and the kept-lane copy it names,
// which it reads through reader, in that order. A notice with a final reason names a copy in the store
// of Envoy's role service, so its dedupe key is checked in place of the lane, and its sequence never. It
// answers the reason the outbox passes the notice over at one of those checks, or "" for a notice that
// passes them all. The transaction can still
// pass over a notice this answers "" for: a delivery's notice when the store holds no delivery of
// its post to the notice's role (settleKeptDelivery), and an outbox copy's notice when its event was
// never routed to that role (routedEventToRole). An error is a failed read of the kept lane, on which
// the outbox records nothing and reads the notice again on its next pass.
func ExpiryNoticeRefusal(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage) (string, error) {
	read, err := readExpiryNotice(ctx, reader, stored)
	if err != nil || read.refusal == nil {
		return "", err
	}
	return read.refusal.Error(), nil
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
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	case notice.FinalReason != "":
		if own := events.EnvelopeEventID(read.eventID); notice.CopyKind() == bus.KeptCopyOutbox && notice.DedupeKey != own {
			read.refusal = fmt.Errorf("its dedupe key %q is not that of its event, %q", notice.DedupeKey, own)
		}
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
	notice, kind, post, eventID, refusal := read.KeptCopyExpiry, read.CopyKind(), read.post, read.eventID, read.refusal
	return inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) (holderWrite, error) {
		var written holderWrite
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
				} else if written.commitComment, err = recordExpiry(ctx, deps, tx, eventID, notice, eventType == model.ControllerFeedEventType); err != nil {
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
	receiptType  string
	fail         func(ctx context.Context, tx pgx.Tx, envelopeID, failure string, final bool) ([]settledAttempt, error)
}

type settledAttempt struct {
	attempt int
	session string
	failure string
	payload any
}

func keptDeliveryAttemptsOf(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	if post.Kind == listenerwire.DispatchPostComment {
		return keptCommentAttempts(ctx, tx, post, target)
	}
	return keptMessageAttempts(ctx, tx, post, target)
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
		receiptType:  "comment.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string, final bool) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries d set state = 'failed', envelope_id = null, error = coalesce((
					select i.last_error from delivery_intents i
					where not $7 and i.post_kind = $5 and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt and i.last_error = any($6)
				), $4)
				where comment_id = $1 and target = $2 and envelope_id = $3 and reply_id is null
				  and (state = 'queued' and session_id is null or $7 and state in `+model.DeliveryTakenStatesSQL+`)
				returning attempt, delivery, session_id, duplicate, error
			`, post.ID, target, envelopeID, failure, model.IntentPostComment, rolesend.PossiblyDeliveredCauses, final)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error)
				ended := settledAttempt{attempt: payload.Attempt, failure: payload.Error, payload: payload}
				if payload.SessionID != nil {
					ended.session = *payload.SessionID
				}
				return ended, err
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
		owner:       owner,
		receiptType: "message.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string, final bool) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries d set state = 'failed', envelope_id = null,
				  role_send_ended = case when $7 then true else d.role_send_ended end, error = coalesce((
					select i.last_error from delivery_intents i
					where not $7 and i.post_kind = $4 and i.post_id = d.message_id and i.target = $5 and i.attempt = d.attempt and i.last_error = any($6)
				), $3)
				where message_id = $1 and envelope_id = $2 and reply_id is null
				  and (state = 'queued' and session_id = '' or $7 and state in `+model.DeliveryTakenStatesSQL+`)
				returning attempt, delivery, session_id, duplicate, error
			`, post.ID, envelopeID, failure, model.IntentPostMessage, target, rolesend.PossiblyDeliveredCauses, final)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error)
				return settledAttempt{attempt: payload.Attempt, session: payload.SessionID, failure: payload.Error, payload: payload}, err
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
	final, failure := notice.FinalReason != "", model.KeptDeliveryExpiredError(notice.ForwardUnconfirmed)
	if final {
		failure = rolesend.TellFinalNotice(notice.FinalReason).Failure
	}
	settled, err := attempts.fail(ctx, tx, notice.EventID, failure, final)
	if err != nil {
		return holderWrite{}, false, err
	}
	ended, kept := rolesend.End{Role: notice.Role, Post: post}, ""
	for _, one := range settled {
		kept = cmp.Or(kept, rolesend.LastingCause(one.failure))
		receipt := attempts.owner
		receipt.Type, receipt.Actor, receipt.Payload = attempts.receiptType, graphWriter, one.payload
		appended, err := deps.Broker.Append(ctx, tx, receipt)
		if err != nil {
			return holderWrite{}, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", attempts.receiptType, post.Kind, post.ID, one.attempt, err)
		}
		written.appended = append(written.appended, appended)
		ended.Attempts, ended.SentTo = append(ended.Attempts, one.attempt), cmp.Or(ended.SentTo, one.session)
	}
	if len(settled) != 0 {
		ended.Known = rolesend.TellExpiry(kept, notice.ForwardUnconfirmed)
		if final {
			ended.Known = rolesend.TellFinalNotice(notice.FinalReason)
		}
		if written.commitComment, err = deps.QueueUndelivered(ctx, tx, ended); err != nil {
			return holderWrite{}, false, err
		}
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it; its unanswered attempts are settled undelivered",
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
	stored, err := reader.NextStoredMessage(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), keptMessages, seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return laneCopy{state: laneCopyNone}, nil
	}
	if err != nil {
		return laneCopy{}, fmt.Errorf("read role %s's kept lane at %d: %w", role, seq, err)
	}
	if owner, _, kept := bus.ParseKeptRoleSubject(stored.Subject); stored.Sequence != seq || !kept || owner != role {
		return laneCopy{state: laneCopyNone}, nil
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
			exists (select 1 from unnest(published_destinations) as d(topic) where `+subjectnames.RoleClaimSQL("d.topic")+` = $2)
			or exists (select 1 from comment_fallback_copies f
				where f.comment_id = `+store.CastableUUID("payload ->> 'id'")+`
					and f.event_id = $1 and `+subjectnames.RoleClaimSQL("f.destination")+` = $2)
		from events where id = $1
	`, eventID, role).Scan(&eventType, &routed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry, controllerFeed bool) (model.CommitComment, error) {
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
	final := notice.FinalReason != ""
	if repeat && !final {
		slog.Info("dispatch outbox: an expiry notice repeats one already recorded", attempts)
		return nil, nil
	}
	if ended {
		slog.Info("dispatch outbox: an expiry notice names an event already recorded undelivered to the role; nothing is kept again", attempts)
		return nil, nil
	}
	// A keep whose answer was lost stays in the stream after its retry forwarded or skipped the event. A
	// takeover's copy has a dedupe key of its own, and is owed a keep.
	if over && !final {
		slog.Info("dispatch outbox: an expiry notice names a copy of an event the role is owed no more: it was forwarded to the holder or skipped; nothing is kept again", attempts)
		return nil, nil
	}
	undelivered := final || !controllerFeed && attempt >= maxRoleKeeps
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome,
			 first_tried_at, last_try_reason, first_try_unknown)
		select $1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end,
			r.first_tried_at, case when $10 or r.last_try_reason = $11 then $11 end, coalesce(r.first_try_unknown, true)
		from `+roleRowSQL+` and $3 = 1
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered, expiryUndelivered,
		notice.ForwardUnconfirmed, rolesend.MaybeStored)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	if !undelivered {
		if _, err := tx.Exec(ctx, `
			update event_recipients r set publication_number = greatest(r.publication_number, $3)
			where `+roleRowsSQL("$1", "$2::text")+`
		`, eventID, notice.Role, int64(notice.Attempt)); err != nil {
			return nil, err
		}
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	tell := endedAfterEveryKeep
	if final {
		tell = func(bool, string) rolesend.Account { return rolesend.TellFinalNotice(notice.FinalReason) }
	}
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, tell: tell})
}
