package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func mailboxSubject(record rolelease.SendRecord) (string, error) {
	claim, err := contracts.RoleClaimOf(record.Role)
	if err != nil {
		return "", err
	}
	return native.RoleMailboxSubject(record.Project, claim.Role)
}

func (e *Engine) completeCanonical(ctx context.Context, started generation.Result, key string, read rolelease.Entry, record rolelease.SendRecord) rolelease.SendCondition {
	ctx = e.retryAdmission(ctx, started, key, false)
	subject, err := mailboxSubject(record)
	if err != nil {
		return rolelease.ConditionPending
	}
	info, err := e.cfg.Mailbox.Info(ctx)
	if err != nil {
		return rolelease.ConditionPending
	}
	var copy rolelease.StoredCopy
	found, err := e.findCanonicalCopy(ctx, record, subject, info.StreamID)
	if err != nil {
		return rolelease.ConditionPending
	}
	decision, err := rolelease.DecidePass(record, found, e.cfg.Clock.Now())
	if err != nil {
		return rolelease.ConditionPending
	}
	switch decision.Step {
	case rolelease.PassComplete:
		copy = decision.Copy
	case rolelease.PassStore:
		var ack rolelease.Published
		for range 3 {
			last, err := e.cfg.Mailbox.Last(ctx, subject)
			if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
				return rolelease.ConditionPending
			}
			publish, err := rolelease.SendCopy(record, info.StreamID, last.Sequence)
			if err != nil {
				return rolelease.ConditionPending
			}
			if err := e.right(ctx, started, read.Revision); err != nil {
				return rolelease.ConditionPending
			}
			ack, err = e.publish(ctx, e.cfg.Mailbox, native.MailboxStream, publish)
			if err == nil {
				break
			}
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			if errors.Is(err, rolelease.ErrStoreFull) {
				return rolelease.ConditionMailboxFull
			}
			return rolelease.ConditionPending
		}
		if ack.Sequence == 0 {
			return rolelease.ConditionPending
		}
		stored, err := e.cfg.Mailbox.Get(ctx, ack.Sequence)
		if err != nil {
			return rolelease.ConditionPending
		}
		copy, err = rolelease.VerifyRoleCopy(record, ack, stored)
		if err != nil {
			return rolelease.ConditionPending
		}
	case rolelease.PassEnd:
		if err := e.endCanonical(ctx, started, key, read, record, info.StreamID); err != nil {
			return rolelease.ConditionPending
		}
		return ""
	default:
		return rolelease.ConditionPending
	}
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return rolelease.ConditionPending
	}
	err = e.apply(ctx, started, index)
	if err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
		if errors.Is(err, rolelease.ErrStoreFull) {
			return rolelease.ConditionLeaseStoreFull
		}
		return rolelease.ConditionPending
	}
	storedIndex, foundIndex, err := e.get(ctx, index.Ops[0].Key)
	if err != nil || !foundIndex {
		return rolelease.ConditionPending
	}
	wake, err := randomID()
	if err != nil {
		return rolelease.ConditionPending
	}
	_, batch, err := rolelease.MarkStored(key, read, copy, storedIndex, wake)
	if err != nil {
		return rolelease.ConditionPending
	}
	if err := e.apply(ctx, started, batch); err != nil {
		if errors.Is(err, rolelease.ErrConditionFailed) {
			return ""
		}
		if errors.Is(err, rolelease.ErrStoreFull) {
			return rolelease.ConditionLeaseStoreFull
		}
		return rolelease.ConditionPending
	}
	_ = e.wake(ctx, started, key)
	return ""
}

func (e *Engine) findCanonicalCopy(ctx context.Context, record rolelease.SendRecord, subject, stream string) ([]rolelease.MailboxCopy, error) {
	const pageSize = 64
	var after uint64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := e.cfg.Attempt.Err(); err != nil {
			return nil, err
		}
		page, err := e.cfg.Mailbox.Copies(ctx, subject, after, pageSize)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := e.cfg.Attempt.Err(); err != nil {
			return nil, err
		}
		if len(page) > pageSize {
			return nil, rolelease.ErrCopyUnverified
		}
		for _, copy := range page {
			if copy.Subject != subject || copy.StreamID != stream || copy.Sequence <= after || copy.Sequence > native.JSONSequenceMax {
				return nil, rolelease.ErrCopyUnverified
			}
			after = copy.Sequence
		}
		copy, ok, err := rolelease.FindRoleCopy(record, page)
		if err != nil {
			return nil, err
		}
		if ok {
			for i := range page {
				if page[i].Sequence == copy.Sequence {
					return page[i : i+1], nil
				}
			}
		}
		if len(page) < pageSize {
			return nil, nil
		}
	}
}

func (e *Engine) wake(ctx context.Context, started generation.Result, key string) error {
	ctx = e.retryAdmission(ctx, started, key, false)
	read, found, err := e.get(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		return rolelease.ErrNotFound
	}
	record, err := admission(read)
	if err != nil || !record.WakePending {
		return err
	}
	subject, body, err := e.cfg.Wake(ctx, record)
	if err != nil {
		return err
	}
	publish, err := rolelease.RoleWake(record, subject, body)
	if err != nil {
		return err
	}
	if err := e.right(ctx, started, read.Revision); err != nil {
		return err
	}
	ack, err := e.publish(ctx, e.cfg.Notifications, bus.Stream, publish)
	if err != nil {
		return err
	}
	if ack.Duplicate {
		stored, err := e.cfg.Notifications.Get(ctx, ack.Sequence)
		if err != nil {
			return err
		}
		if !rolelease.StoredAs(publish, stored) {
			return rolelease.ErrCopyUnverified
		}
	}
	_, batch, err := rolelease.ClearWake(key, read)
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}

func (e *Engine) endCanonical(ctx context.Context, started generation.Result, key string, read rolelease.Entry, record rolelease.SendRecord, stream string) error {
	ctx = e.retryAdmission(ctx, started, key, false)
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return err
	}
	lease, err := e.leaseRead(ctx, info.Generation, record.Role)
	if err != nil {
		return err
	}
	loss, err := rolelease.DecideRecordLoss(lease, record, stream)
	if err != nil {
		return err
	}
	if loss.Write != nil {
		if err := e.apply(ctx, started, *loss.Write); err != nil {
			return err
		}
	}
	if loss.Outcome != rolelease.ExpiryDecided && loss.Outcome != rolelease.ExpiryLossPending {
		return ErrUnavailable
	}
	if loss.Notice == nil {
		return ErrUnavailable
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return err
	}
	publish, marker, err := e.pendingMarker(ctx, record, rolelease.PendingSlot{Notice: loss.Notice}, digest, nil)
	if err != nil {
		return err
	}
	if marker == nil {
		if err := e.right(ctx, started, read.Revision); err != nil {
			return err
		}
		if _, err := e.pendingPublish(ctx, e.cfg.Mailbox, publish); err != nil {
			return err
		}
	}
	_, batch, err := rolelease.EndRecord(key, read, e.cfg.Clock.Now())
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}
