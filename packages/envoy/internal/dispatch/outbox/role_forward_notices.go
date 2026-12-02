// The half of the expiry pass (passKeptExpiries, role_expiry.go) that reads the listeners' forward
// notices and, for each copy of Dispatch's delivery of a post that a listener forwarded to the
// session that holds the role, settles the attempts that copy carried as delivered to that session.

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

// keptForwardNotices is the filter every forward notice matches (bus.KeptForwardedSubject).
const keptForwardNotices = bus.KeptForwardedSubjectPrefix + ">"

// readKeptForwards reads the forward notices the stream holds past the outbox's cursor
// (outbox_kept_forward_cursor, keptNoticeStart), batchSize of them at most, in stream order, and
// records each with the cursor's move past it in one transaction (recordKeptForward), so a notice
// is recorded once however often the read is made and whichever process makes it. It reports full
// when it read a whole batch, so the holder reads again at once, and failed when a read or a
// record failed: the cursor stands before that notice, and the next read takes it up again. It is
// the expiry notices' read (readKeptExpiries) over the forward subject, under the same publisher
// hold and the same stream identity (Outbox.keptStream).
func (o *Outbox) readKeptForwards(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance, stream := o.deps, o.instance, &o.keptStream
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	after, proceed, failed := keptNoticeStart(ctx, deps, instance, stream, keptForwardCursor)
	if !proceed {
		return false, failed
	}
	for range batchSize {
		stored, err := deps.KeptLanes.NextStoredMessage(ctx, keptForwardNotices, after+1)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, false
		}
		if err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: read the forward notices", "after", after, "error", err)
			}
			return false, true
		}
		if err := recordKeptForward(ctx, deps, instance, stored, stream.id); err != nil {
			if errors.Is(err, errNotTheHolder) {
				slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the forward notices are left to the hold's next pass",
					"sequence", stored.Sequence)
				return false, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: record a forward notice", "sequence", stored.Sequence, "error", err)
			}
			return false, true
		}
		after = stored.Sequence
	}
	return true, false
}

// recordKeptForward records the forward notice stored, and moves the cursor past it in the stream
// whose identity is streamID, in one holder transaction (inHolderTransaction) under recordTimeout,
// which publishes the receipts the record appended once it has committed, and writes nothing and
// answers errNotTheHolder while the publisher hold is not instance's. A forward notice names a copy
// of Dispatch's delivery of a post that the listener's publish route kept for a role's next holder
// (bus.KeptCopyDispatchDelivery) and that a walk forwarded to the session holding the role, or
// found that session had taken already (tellDispatchForwarded in cmd/listener/role_keep.go): it is
// recorded in kept_delivery_forwards and settles every attempt of that post the copy carried that
// is still queued for the role, sent to that session (settleKeptForward).
//
// A notice is passed over with one Error line, and only the cursor moves, when it names no such
// copy: its body does not decode; its dedupe key and its source event id do not name a delivery's
// copy (bus.KeptCopyForwarded.CopyKind); its role is no role name (roles.Valid); it names no
// session; it was stored on another role's forward subject than the one its role names; the stream
// holds something else than that copy at the sequence the notice names, or holds that copy under
// another envelope than the notice names (noticedCopy); or the post it names is one the store holds
// no delivery of to that role. No read of such a notice will ever name one. Only a NATS user on the
// listener's grant can store a notice at all, so this guards the post whose attempts it settles,
// not a door.
func recordKeptForward(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptCopyForwarded
	refusal := json.Unmarshal(stored.Data, &notice)
	post, delivers := bus.ParseDispatchPostEventID(notice.SourceEventID)
	switch {
	case refusal != nil:
	case notice.CopyKind() != bus.KeptCopyDispatchDelivery || !delivers:
		refusal = fmt.Errorf("its dedupe key %q and its source event id %q name no delivery's copy", notice.DedupeKey, notice.SourceEventID)
	case !roles.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case strings.TrimSpace(notice.Session) == "":
		refusal = errors.New("it names no session")
	case stored.Subject != bus.KeptForwardedSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's forward subject", stored.Subject, notice.Role)
	default:
		// Read before the transaction, which holds no lock across a read of NATS.
		reason, err := noticedCopy(ctx, deps.KeptLanes, stored, forwardedCopyRef(notice))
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
			receipts, held, err := settleKeptForward(ctx, deps, tx, post, notice)
			if err != nil {
				return nil, err
			}
			if !held {
				refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
			}
			appended = receipts
		}
		if refusal != nil {
			slog.Error("dispatch outbox: a forward notice names no copy of Dispatch's delivery for a role; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "event_id", notice.EventID, "role", notice.Role,
				"session", notice.Session, "copy_sequence", notice.Sequence, "error", refusal)
		}
		if err := moveKeptNoticeCursor(ctx, tx, keptForwardCursor, stored.Sequence, streamID); err != nil {
			return nil, err
		}
		return appended, nil
	})
}

// settleKeptForward records, in tx, that the copy notice names reached notice.Session, and settles
// the attempts of post that the copy carried and that nobody answered as sent to that session: the
// copy the listener's publish route kept for the role's next holder (Dispatch's publishForRole,
// internal/dispatch/api) was forwarded to the session holding the role, or that session had taken
// it already. It reports false, and writes nothing, for a post the store holds no delivery of to
// the role (keptDeliveryAttemptsOf). The post's owner is locked first (events.Broker.LockOwners),
// then the forward is recorded and the attempts are updated, the order every writer of these rows
// that appends a receipt takes (settleKeptDelivery).
//
// An attempt the copy carried records the copy's envelope, notice.EventID, which publishForRole
// recorded on it, so every attempt still queued under that envelope with no session pinned and no
// reply is settled: sent, naming the session, with its envelope kept, since the session took that
// copy. An attempt a holder answered, one already failed - its copy's end read before this notice -
// and one under another envelope are left as they are, so a repeated notice settles nothing twice.
// Each settled attempt gets the comment.delivery or message.delivery receipt the API writes for a
// sent attempt, appended in tx and published by the caller once it has committed, by the outbox's
// own system actor (graphWriter), as settleKeptDelivery's receipts are, and the node of the session
// it reached, in the same transaction and under that receipt, as the API's settle states a sent
// attempt's (graphstore.QueueReached): a sent attempt names a session, which the graph census holds
// to a node.
//
// The forward is recorded whether or not an attempt is queued under the envelope yet
// (store.RecordKeptDeliveryForward): the API records an attempt queued when its send reports, in a
// transaction that takes the same owner lock, and a notice read before that finds the attempt
// still pending and settles nothing. The API's transaction then reads the record and settles the
// attempt sent to the session instead of queued (keptDeliveryEnded), so the attempt ends settled in
// either order.
func settleKeptForward(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyForwarded) ([]model.Event, bool, error) {
	attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+notice.Role)
	if err != nil || !held {
		return nil, false, err
	}
	if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
		return nil, false, err
	}
	forwarded := store.KeptDeliveryCopy{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	if err := store.RecordKeptDeliveryForward(ctx, tx, forwarded, notice.Session); err != nil {
		return nil, false, fmt.Errorf("record the forward of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	settled, err := attempts.deliver(ctx, tx, notice.EventID, notice.Session)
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
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return graphstore.QueueReached(b, model.DeliveryStateSent, notice.Session, graphWriter, one.createdAt, appended.ID)
		}); err != nil {
			return nil, false, fmt.Errorf("record the session %s %s %s's attempt %d reached: %w", notice.Session, post.Kind, post.ID, one.attempt, err)
		}
		receipts = append(receipts, appended)
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role reached the role's session; its unanswered attempts are settled delivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "session", notice.Session, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "settled", len(receipts))
	return receipts, true, nil
}
