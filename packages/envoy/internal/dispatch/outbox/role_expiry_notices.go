package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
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
)

const keptNoticeBatch = 20

type keptNotice struct {
	subject  string
	data     []byte
	sequence uint64
}

func (o *Outbox) takeKeptNotices(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	taken, err := deps.KeptLanes.TakeKeptNotices(ctx, keptNoticeBatch)
	if err != nil {
		// A take that ends with an error can hold the notices delivered before it, as a pull whose
		// context runs out of time between two deliveries (bus.Client.FetchCIFrom): none of them is
		// recorded here, so each is given back for the next pass to take at once, not after the
		// durable's AckWait.
		giveBackKeptNotices(taken)
	}
	if errors.Is(err, natsgo.ErrNoResponders) {
		err = deps.KeptLanes.EnsureKeptNoticesDurable(ctx)
		if err == nil {
			return false, false
		}
	}
	if errors.Is(err, bus.ErrKeptNoticesUnavailable) {
		// The hub holds no kept-notices stream, as before the topology Job of a release that declares
		// it has run. No listener can store a notice there either (bus.ErrKeptNoticesUnavailable), so
		// there is nothing to take. The pass is no failure: a failed pass probes the connection and
		// backs the holder off (passKeptExpiriesWhileNATSAnswers, serve), which would repeat on every
		// pass while the stream stays missing and hold up the publisher's scans and its handover.
		if o.keptStreamAbsent.CompareAndSwap(false, true) {
			slog.Warn("dispatch outbox: the hub holds no kept-notices stream, so no kept notice is taken until the topology Job makes it",
				"error", err)
		}
		return false, false
	}
	if errors.Is(err, bus.ErrKeptNoticesDurableUncreatable) {
		if o.keptDurableUncreatable.CompareAndSwap(false, true) {
			slog.Error("dispatch outbox: Dispatch's kept-notices durable is missing and Dispatch cannot create it, as under the containment layout, where the stream is in STORE; run the topology Job to make it. No kept notice is recorded until it exists",
				"error", err)
		}
		return false, true
	}
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: take the listeners' kept notices from Dispatch's durable", "error", err)
		}
		return false, true
	}
	o.keptDurableUncreatable.Store(false)
	o.keptStreamAbsent.Store(false)
	for i, message := range taken {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			giveBackKeptNotices(taken[i:])
			return false, false
		}
		notice := keptNotice{subject: message.Subject, data: message.Data, sequence: message.StreamSeq}
		switch {
		case strings.HasPrefix(message.Subject, bus.KeptNoticeExpiredSubject("")):
			err = recordKeptExpiry(ctx, deps, instance, notice)
		case strings.HasPrefix(message.Subject, bus.KeptNoticeGivenUpSubject("")):
			err = recordKeptGivenUp(ctx, deps, instance, notice)
		default:
			err = nil
			slog.Error("dispatch outbox: a kept notice is stored on a subject that names no kind of notice; it is passed over",
				"sequence", message.StreamSeq, "subject", message.Subject)
		}
		if errors.Is(err, errNotTheHolder) {
			slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the kept notices are left to the hold's next pass",
				"sequence", message.StreamSeq)
			giveBackKeptNotices(taken[i:])
			return false, false
		}
		if err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: record a kept notice", "sequence", message.StreamSeq, "subject", message.Subject, "error", err)
			}
			giveBackKeptNotices(taken[i:])
			return false, true
		}
		if deps.beforeKeptNoticeAck != nil && deps.beforeKeptNoticeAck(message.StreamSeq) != nil {
			return false, true
		}
		if err := message.Ack(); err != nil {
			slog.Error("dispatch outbox: acknowledge a recorded kept notice; the durable delivers it again", "sequence", message.StreamSeq, "error", err)
			giveBackKeptNotices(taken[i+1:])
			return false, true
		}
	}
	return len(taken) == keptNoticeBatch, false
}

func giveBackKeptNotices(taken []bus.CIMessage) {
	for _, message := range taken {
		if err := message.Nak(); err != nil {
			slog.Warn("dispatch outbox: give a kept notice back to Dispatch's durable; it comes again after the durable's AckWait",
				"sequence", message.StreamSeq, "error", err)
		}
	}
}

// ExpiryNoticeRefusal is the outbox's judgement of stored, an expiry notice it took from the kept
// notices stream (bus.KeptNoticeExpiredSubject), made before the outbox's transaction: the notice's
// decode and its kind, its role and the subject it was stored on, and the kept-lane copy it names,
// which it reads through reader, in that order. It answers the reason the outbox passes the notice
// over at one of those checks, or "" for a notice that passes them all. The transaction can still
// pass over a notice this answers "" for: a delivery's notice when the store holds no delivery of
// its post to the notice's role (settleKeptDelivery), and an outbox copy's notice when its event was
// never routed to that role (routedEventToRole). An error is a failed read of the kept lane, on which
// the outbox records nothing and takes the notice again after its durable's AckWait.
// The notice's sequence is from ENVOY_KEPT_NOTICES and its copy's sequence is from
// ENVOY_NOTIFICATIONS. Comparing those counters can reject a valid copy, so the bound comes
// from a stream-info read of ENVOY_NOTIFICATIONS.
func ExpiryNoticeRefusal(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage) (string, error) {
	read, err := readExpiryNotice(ctx, reader, keptNotice{subject: stored.Subject, data: stored.Data, sequence: stored.Sequence})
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

func readExpiryNotice(ctx context.Context, reader KeptLaneReader, stored keptNotice) (expiryNotice, error) {
	var read expiryNotice
	decodeErr := json.Unmarshal(stored.data, &read.KeptCopyExpiry)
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
	case !roles.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.subject != bus.KeptNoticeExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, reader, notice)
		if err != nil {
			return expiryNotice{}, err
		}
		if reason != "" {
			read.refusal = errors.New(reason)
		}
	}
	return read, nil
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored keptNotice) error {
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
				"sequence", stored.sequence, "subject", stored.subject, "event_id", notice.EventID, "role", notice.Role,
				"copy_sequence", notice.Sequence, "error", refusal)
		}
		return written, nil
	})
}

type keptDeliveryAttempts struct {
	laterRelease bool
	owner        model.Event
	fail         func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error)
}

type settledAttempt struct {
	attempt int
	receipt model.Event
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
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries set state = 'failed', error = $4, envelope_id = null
				where comment_id = $1 and target = $2 and envelope_id = $3 and state = 'queued' and session_id is null and reply_id is null
				returning attempt, delivery, duplicate
			`, post.ID, target, envelopeID, failure)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, receipt: model.CommentDeliveryEvent.New(owner, graphWriter, payload)}, err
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
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries set state = 'failed', error = $3, envelope_id = null
				where message_id = $1 and envelope_id = $2 and state = 'queued' and session_id = '' and reply_id is null
				returning attempt, delivery, duplicate
			`, post.ID, envelopeID, failure)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, receipt: model.MessageDeliveryEvent.New(owner, graphWriter, payload)}, err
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
	settled, err := attempts.fail(ctx, tx, notice.EventID, model.KeptDeliveryExpiredError(notice.ForwardUnconfirmed))
	if err != nil {
		return holderWrite{}, false, err
	}
	ended := rolesend.End{Role: notice.Role, Known: rolesend.TellExpiry(notice.ForwardUnconfirmed), Post: post}
	for _, one := range settled {
		appended, err := deps.Broker.Append(ctx, tx, one.receipt)
		if err != nil {
			return holderWrite{}, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", one.receipt.Type, post.Kind, post.ID, one.attempt, err)
		}
		written.appended = append(written.appended, appended)
		ended.Attempts = append(ended.Attempts, one.attempt)
	}
	if len(settled) != 0 {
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
	if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, notice.ForwardUnconfirmed); err != nil {
		return fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	return nil
}

func noticedCopy(ctx context.Context, reader KeptLaneReader, notice bus.KeptCopyExpiry) (string, error) {
	_, first, last, _, err := reader.StreamEnd(ctx)
	if err != nil {
		return "", fmt.Errorf("read the stream's first and last sequences: %w", err)
	}
	if notice.Sequence == 0 || notice.Sequence > last {
		return fmt.Sprintf("it names the copy at sequence %d, which the stream, ending at %d, never stored", notice.Sequence, last), nil
	}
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
	if notice.Sequence < first {
		return "", nil
	}
	// The server's removal by age passes over a message it cannot read, which stays the stream's
	// first (bus.Client.StoredMessageAt), so a copy at or past the stream's first sequence can have
	// left all the same: the first message the server can read tells.
	readable, firstErr := reader.NextStoredMessage(ctx, ">", 1)
	switch {
	case firstErr != nil && !errors.Is(firstErr, natsgo.ErrMsgNotFound):
		return "", fmt.Errorf("read the first message the server can read: %w", firstErr)
	case firstErr != nil || notice.Sequence < readable.Sequence:
		return "", nil
	case err != nil:
		return "", err
	}
	return fmt.Sprintf("role %s's kept lane holds nothing at sequence %d, which is at or past the first message the server can read (%d), so no copy of the lane's was dropped there",
		notice.Role, notice.Sequence, readable.Sequence), nil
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
	decodeErr error
	subject   string
}

func laneCopyAt(ctx context.Context, reader KeptLaneReader, role string, seq uint64, want bus.KeptCopyKind, sourceEventID, dedupeKey string) (laneCopy, error) {
	stored, err := reader.StoredMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), bus.KeptFilter(), seq)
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
	return laneCopy{state: laneCopyOfEvent, item: item}, nil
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
	known := rolesend.Account{Arrival: rolesend.NotDelivered, Why: undeliveredAfterEveryKeep, Own: true}
	if notice.ForwardUnconfirmed {
		known = rolesend.Account{Arrival: rolesend.MayHaveArrived, Why: undeliveredLastKeepUnproven, Own: true}
	}
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, known: known})
}
