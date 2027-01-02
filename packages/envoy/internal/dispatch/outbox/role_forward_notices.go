//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

const keptForwardNotices = bus.KeptForwardedSubjectPrefix + ">"

func (o *Outbox) readKeptForwards(ctx context.Context, hold fence) (full, failed bool) {
	return o.readKeptNotices(ctx, hold, keptNoticeRead{
		cursorTable:  keptForwardCursor,
		subjects:     keptForwardNotices,
		record:       recordKeptForward,
		readFailed:   "dispatch outbox: read the forward notices",
		notTheHolder: "dispatch outbox: the publisher hold is no longer this process's, so the forward notices are left to the hold's next pass",
		recordFailed: "dispatch outbox: record a forward notice",
	})
}

func recordKeptForward(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptCopyForwarded
	refusal := json.Unmarshal(stored.Data, &notice)
	post, delivers := bus.ParseDispatchPostEventID(notice.SourceEventID)
	pastBound := keptIdentityPastItsBound(
		keptIdentity{"role", notice.Role, native.RoleMaxBytes},
		keptIdentity{"session", notice.Session, native.NativeSessionIDMaxBytes},
		keptIdentity{"envelope id", notice.EventID, keptEnvelopeIDMaxBytes},
		keptIdentity{"dedupe key", notice.DedupeKey, keptDedupeKeyMaxBytes},
	)
	switch {
	case refusal != nil:
	case notice.CopyKind() != bus.KeptCopyDispatchDelivery || !delivers:
		refusal = fmt.Errorf("its dedupe key %q and its source event id %q name no delivery's copy", notice.DedupeKey, notice.SourceEventID)
	case pastBound != nil:
		refusal = pastBound
	case !roleresolution.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case strings.TrimSpace(notice.Session) == "":
		refusal = errors.New("it names no session")
	case !text.Storable(notice.Session) || !text.Storable(notice.EventID):
		refusal = fmt.Errorf("its session %q or its envelope id %q holds text PostgreSQL does not store", notice.Session, notice.EventID)
	case stored.Subject != bus.KeptForwardedSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's forward subject", stored.Subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, deps.KeptLanes, stored, notice.NoticedCopy)
		if err != nil {
			return err
		}
		if reason != "" {
			refusal = errors.New(reason)
		}
	}
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("forward notice %d", stored.Sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		var written holderWrite
		if refusal == nil {
			refused, err := inKeptNoticeSavepoint(ctx, tx, func() error {
				receipts, held, err := settleKeptForward(ctx, deps, tx, post, notice)
				if err != nil {
					return err
				}
				if !held {
					refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
				}
				written.appended = receipts
				return nil
			})
			if err != nil {
				return holderWrite{}, err
			}
			if refused != nil {
				written, refusal = holderWrite{}, refused
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: a forward notice names no copy of Dispatch's delivery for a role; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "event_id", notice.EventID, "role", notice.Role,
				"session", notice.Session, "copy_sequence", notice.Sequence, "error", refusal)
		}
		if err := moveKeptNoticeCursor(ctx, tx, keptForwardCursor, stored.Sequence, streamID); err != nil {
			return holderWrite{}, err
		}
		return written, nil
	})
}

func settleKeptForward(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyForwarded) ([]model.Event, bool, error) {
	forwarded := attempts.KeptCopy{PostID: post.ID, Role: notice.Role, EnvelopeID: notice.EventID}
	delivery, held, err := keptDeliveryOf(ctx, tx, post, forwarded)
	if err != nil || !held {
		return nil, false, err
	}
	if err := deps.Broker.LockOwners(ctx, tx, delivery.owner); err != nil {
		return nil, false, err
	}
	record, err := attempts.RecordKeptForward(ctx, tx, forwarded, notice.Session)
	if err != nil {
		return nil, false, fmt.Errorf("record the forward of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	if record.Session == "" {
		return nil, false, nil
	}
	settled, err := attempts.DeliverKeptCopy(ctx, tx, forwarded, record.Session)
	if err != nil {
		return nil, false, err
	}
	var receipts []model.Event
	if len(settled) > 0 {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			for _, attempt := range settled {
				if err := deps.Broker.QueueAppend(b, delivery.receipt(attempt), func(written model.Event) { receipts = append(receipts, written) }); err != nil {
					return err
				}
				if err := graphstore.QueueReached(b, model.DeliveryStateSent, record.Session, graphWriter, attempt.CreatedAt, graphstore.LatestEvent); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, false, fmt.Errorf("append the %s receipts of %s %s's attempts and record the session %s they reached: %w",
				model.CommentDeliveryEvent.Type(), post.Kind, post.ID, record.Session, err)
		}
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role reached the role's session; its unanswered attempts are settled delivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "session", record.Session, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "settled", len(receipts))
	return receipts, true, nil
}
