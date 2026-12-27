package roleservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/rolelease"
)

// Start verifies the generation's forward state and resumes its accepted SEND work.
func (e *Engine) Start(ctx context.Context) error {
	started, err := e.serving(ctx)
	if err != nil {
		return err
	}
	if _, err := e.forward(ctx, started.Copy.Body.Generation); err != nil {
		return err
	}
	return e.Pass(ctx)
}

// Pass resumes accepted SEND work and conditionally deletes only retention-eligible SEND records.
func (e *Engine) Pass(ctx context.Context) error {
	ctx, cancel := e.operation(ctx, 30*time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil {
		return err
	}
	var failures []error
	if err := e.passOwnerMarks(ctx, started); err != nil {
		failures = append(failures, err)
	}
	listing, err := e.cfg.Store.List(ctx, fmt.Sprintf("adm.%d.*", started.Copy.Body.Generation))
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	starts := make(map[string]pendingAdmissionStart, len(listing.Entries))
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		starts[entry.Key] = e.pendingStart(ctx, entry.Key)
	}
	if err := e.passPending(ctx, started, starts); err != nil {
		failures = append(failures, err)
	}
	startOf := func(ctx context.Context, key string) pendingAdmissionStart {
		if start, ok := starts[key]; ok {
			return start
		}
		start := e.pendingStart(ctx, key)
		starts[key] = start
		return start
	}
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err == nil && record.Send != nil && record.Send.Decision != nil && record.Send.Decision.Owed {
			workCtx := e.retryAdmission(ctx, started, entry.Key, false)
			if _, err := e.finishOwed(workCtx, started, entry.Key, startOf); err != nil {
				failures = append(failures, err)
			}
		}
	}
	for _, entry := range listing.Entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if entry.Deleted {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if record.Send == nil {
			continue
		}
		send := *record.Send
		workCtx := e.retryAdmission(ctx, started, entry.Key, false)
		if send.WakePending {
			if err := e.wake(workCtx, started, entry.Key); err != nil {
				failures = append(failures, err)
			}
		}
		switch {
		case openAction(send):
			err := e.resumeAction(workCtx, started, entry.Key, send)
			if err != nil {
				failures = append(failures, err)
			}
		case send.State == rolelease.SendAccepting:
			if e.cfg.Clock.Now().Sub(send.CreatedAt) >= e.cfg.StoreTimeout {
				e.completeCanonical(workCtx, started, entry.Key, entry, send)
			}
		case send.State == rolelease.SendStored:
			if err := e.settle(workCtx, started, entry.Key); err != nil {
				failures = append(failures, err)
			}
		case send.State == rolelease.SendSettled || send.State == rolelease.SendRefused || send.State == rolelease.SendEnded:
			if err := e.purge(workCtx, started, entry.Key); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) passPending(ctx context.Context, started generation.Result, starts map[string]pendingAdmissionStart) error {
	gen := started.Copy.Body.Generation
	leases, err := e.cfg.Store.List(ctx, fmt.Sprintf("lease.%d.>", gen))
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range leases.Entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if entry.Deleted {
			continue
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil || info.Kind != rolelease.KindLease || info.Generation != gen {
			continue
		}
		lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if lease.Active == nil {
			continue
		}
		for project, state := range lease.Active.Projects {
			if state.Pending == nil {
				continue
			}
			key, err := state.Pending.AdmissionKey(gen)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			start, ok := starts[key]
			if !ok {
				start = e.pendingStart(ctx, key)
			}
			if err := e.drainPending(ctx, started, lease.Role, project, start); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) settle(ctx context.Context, started generation.Result, key string) error {
	ctx = e.retryAdmission(ctx, started, key, false)
	read, found, err := e.get(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	record, err := admission(read)
	if err != nil {
		return err
	}
	if record.Path == rolelease.PathAction && !record.Converted {
		return e.settleAction(ctx, started, key, read, record)
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return err
	}
	lease, err := rolelease.ReadRoleRecord(ctx, e.cfg.Store, info.Generation, record.Role)
	if err != nil {
		return err
	}
	if lease.Authority() == nil {
		return nil
	}
	var stored *rolelease.MailboxCopy
	if pendingRoleMailCopy(record) {
		copy, err := e.cfg.Mailbox.Get(ctx, record.Copy.Sequence)
		if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
			return err
		}
		if err == nil {
			stored = &copy
		}
	}
	_, batch, err := rolelease.SettleSendRecord(key, read, lease.Lease, stored)
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}

func (e *Engine) purge(ctx context.Context, started generation.Result, key string) error {
	ctx = e.retryAdmission(ctx, started, key, false)
	read, found, err := e.get(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	record, err := admission(read)
	if err != nil {
		return err
	}
	if record.AnsweredAt.IsZero() || e.cfg.Clock.Now().Before(record.AnsweredAt.Add(rolelease.AnswerWindow)) {
		return nil
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return err
	}
	lease, err := e.leaseRead(ctx, info.Generation, record.Role)
	if err != nil {
		return err
	}
	var index *rolelease.Entry
	if record.Copy != nil && (record.Path == rolelease.PathCanonical || record.Converted) {
		write, err := rolelease.IndexWrite(key, record, *record.Copy)
		if err != nil {
			return err
		}
		entry, found, err := e.get(ctx, write.Ops[0].Key)
		if err != nil {
			return err
		}
		if found {
			index = &entry
		}
	}
	batch, err := rolelease.PurgeSendRecord(key, read, index, lease, e.cfg.Clock.Now())
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}

func (e *Engine) finishOwed(ctx context.Context, started generation.Result, key string, startOf func(context.Context, string) pendingAdmissionStart) (bool, error) {
	var scan rolelease.PrefixScan
	progressed := false
	for {
		entry, found, err := e.get(ctx, key)
		if err != nil || !found {
			return progressed, err
		}
		record, err := admission(entry)
		if err != nil {
			return progressed, err
		}
		if record.Decision == nil || !record.Decision.Owed {
			return progressed, nil
		}
		read, err := e.positionedLeaseRead(ctx, started.Copy.Body.Generation, record.Role)
		if err != nil {
			return progressed, err
		}
		held, err := read.Record()
		if err != nil {
			return progressed, err
		}
		if held.State == rolelease.RecordAbsent {
			err := e.dischargeActionNotice(ctx, started, key, entry, read, record)
			return progressed, err
		}
		if held.Authority() == nil {
			return progressed, nil
		}
		info, err := e.cfg.Mailbox.Info(ctx)
		if err != nil {
			return progressed, err
		}
		decision, err := rolelease.DecideOwed(read, key, entry, scan, info.StreamID)
		if err != nil {
			return progressed, err
		}
		switch decision.Step {
		case rolelease.OwedScan:
			scan, err = rolelease.ScanPrefix(ctx, e.cfg.Mailbox, decision.Scan, scanPage)
			if err != nil {
				return progressed, err
			}
		case rolelease.OwedInstall:
			if err := e.apply(ctx, started, *decision.Write); errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
				continue
			} else if err != nil {
				return progressed, err
			}
			progressed = true
		case rolelease.OwedDrain:
			drained, err := e.drainPendingSlot(ctx, started, record.Role, record.Project, startOf)
			if err != nil || !drained {
				return progressed, err
			}
			progressed = true
		default:
			return progressed, nil
		}
	}
}
