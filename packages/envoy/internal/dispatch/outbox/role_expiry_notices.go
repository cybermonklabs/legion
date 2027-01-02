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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

const keptNoticeBatch = 20

// maxNoticedRoleBytes is the longest role name whose kept notice the outbox handles: an expiry
// notice (recordKeptExpiry) or a given-up notice (recordKeptGivenUp). A notice's row keys the
// name: outbox_role_copy_expiries by (event_id, role, keep_attempt), kept_delivery_expiries by the
// delivery and the role, and outbox_role_given_up_notes by (stream_id, role, keep_for,
// from_sequence, through_sequence). A btree entry holds at most 2,704 bytes, the rest of its key
// included. A refused row fails the transaction that records the notice, and takeKeptNotices gives
// the notice back to Dispatch's durable, which delivers it again with no limit, so it would stop
// the notices of every role.
const maxNoticedRoleBytes = 2600

// shortName is name as a log line carries it: whole, or its start where it is too long to read.
func shortName(name string) string {
	const most = 300
	if len(name) <= most {
		return name
	}
	return name[:most] + "…"
}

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
		if deps.runBeforeKeptNoticeAck(message.StreamSeq) != nil {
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

// finalReasonOf is the final reason an expiry notice stored on the notification stream carries:
// the role service writes one on each of its notices (internal/roleservice), and a listener none.
// An undecodable notice answers an error, so the expiry pass records it as refused, as it does an
// undecodable notice on the kept-notices stream.
func finalReasonOf(data []byte) (string, error) {
	var notice struct {
		FinalReason string `json:"final_reason"`
	}
	err := json.Unmarshal(data, &notice)
	return notice.FinalReason, err
}

// takeKeptExpired takes the expiry notices stored on the notification stream through Dispatch's
// durable there (bus.DispatchKeptExpiredDurable). It records each notice that carries a final
// reason, the role service's, as takeKeptNotices records a listener's expiry notice, and
// acknowledges every other one unrecorded: a listener stores each of its expiry notices there and
// on the kept-notices stream (bus.Client.PublishKeptCopyExpiry), and takeKeptNotices records it from
// the kept-notices stream. A durable Dispatch cannot create fails no pass: a failed pass backs the
// holder off (passKeptExpiriesWhileNATSAnswers), which would hold up the publisher on every pass
// while the durable stays missing. Each pass tries the create again and logs its error, and the
// durable, once made, delivers every notice the stream still holds (bus.DispatchKeptExpiredDurableConfig),
// so a missing durable loses only the notices the stream drops by its age before the create.
func (o *Outbox) takeKeptExpired(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	taken, err := deps.KeptLanes.TakeKeptExpired(ctx, keptNoticeBatch)
	if err != nil {
		giveBackKeptNotices(taken)
	}
	if errors.Is(err, natsgo.ErrNoResponders) {
		// The durable is missing. Whatever stops its create, the pass does not fail on it: the
		// error is logged on every pass, and the next pass tries the create again.
		if err := deps.KeptLanes.EnsureKeptExpiredDurable(ctx); err != nil && !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: Dispatch's durable on the notification stream is missing and its create failed; the next pass tries again, and no expiry notice of the role service's is recorded until it exists",
				"durable", bus.DispatchKeptExpiredDurable, "error", err)
		}
		return false, false
	}
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: take the expiry notices from Dispatch's durable on the notification stream", "error", err)
		}
		return false, true
	}
	for i, message := range taken {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			giveBackKeptNotices(taken[i:])
			return false, false
		}
		if reason, decodeErr := finalReasonOf(message.Data); reason != "" || decodeErr != nil {
			err := recordKeptExpiry(ctx, deps, instance, keptNotice{subject: message.Subject, data: message.Data, sequence: message.StreamSeq})
			if errors.Is(err, errNotTheHolder) {
				slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the expiry notices are left to the hold's next pass",
					"sequence", message.StreamSeq)
				giveBackKeptNotices(taken[i:])
				return false, false
			}
			if err != nil {
				if !lostToContextEnd(ctx, err) {
					slog.Error("dispatch outbox: record an expiry notice of the notification stream", "sequence", message.StreamSeq, "subject", message.Subject, "error", err)
				}
				giveBackKeptNotices(taken[i:])
				return false, true
			}
			if deps.runBeforeKeptNoticeAck(message.StreamSeq) != nil {
				return false, true
			}
		}
		if err := message.Ack(); err != nil {
			slog.Error("dispatch outbox: acknowledge an expiry notice of the notification stream; the durable delivers it again", "sequence", message.StreamSeq, "error", err)
			giveBackKeptNotices(taken[i+1:])
			return false, true
		}
	}
	return len(taken) == keptNoticeBatch, false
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
	case len(notice.Role) > maxNoticedRoleBytes:
		read.refusal = fmt.Errorf("its role's name is %d bytes long, past the %d a notice's rows hold", len(notice.Role), maxNoticedRoleBytes)
	case !roleresolution.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.subject != bus.KeptNoticeExpiredSubject(notice.Role) && stored.subject != bus.KeptExpiredSubject(notice.Role):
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
	notice, kind, post, eventID := read.KeptCopyExpiry, read.CopyKind(), read.post, read.eventID
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("expiry notice %d", stored.sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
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
				} else if written.commitComment, err = recordExpiry(ctx, deps, tx, eventID, notice, eventType == model.ControllerFeedEventType); err != nil {
					return holderWrite{}, err
				}
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.sequence, "subject", shortName(stored.subject), "event_id", notice.EventID,
				"source_event_id", notice.SourceEventID, "role", shortName(notice.Role), "copy_sequence", notice.Sequence, "error", refusal)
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
		from event_delivery where id = $1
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
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome,
			 first_tried_at, last_try_reason, first_try_unknown)
		select $1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end,
			r.first_tried_at, case when $10 or r.last_try_reason = $11 or r.open_try_at is not null or $3 = 1 and coalesce(r.first_try_unknown, true) then $11 end,
			coalesce(r.first_try_unknown, true)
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
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, tell: endedAfterEveryKeep})
}
