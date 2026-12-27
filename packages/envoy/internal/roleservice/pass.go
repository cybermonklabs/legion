package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	passBound        = 30 * time.Second
	publicRetryFirst = 500 * time.Millisecond
	publicRetryMax   = 5 * time.Second
)

// Start verifies the generation's forward state and resumes its accepted SEND work. It asks Dispatch
// for PublicProbeProject once, and leaves a missing answer to the next Pass.
func (e *Engine) Start(ctx context.Context) error {
	started, err := e.serving(ctx)
	if err != nil {
		return err
	}
	if _, err := e.forward(ctx, started.Copy.Body.Generation); err != nil {
		return err
	}
	return e.pass(ctx, false)
}

// Pass resumes accepted SEND work and conditionally deletes only retention-eligible SEND records.
// Outside the named-only mode it asks Dispatch for PublicProbeProject, and for the project of each
// message that waits for a marked holder and that no record names. It repeats a read with no answer
// until the pass's 30 seconds end, and then wakes the owner of each suspended session whose presence
// has expired, whether or not a message waits.
func (e *Engine) Pass(ctx context.Context) error { return e.pass(ctx, true) }

func (e *Engine) pass(parent context.Context, repeat bool) error {
	ctx, cancel := e.operation(parent, passBound)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil {
		return err
	}
	reads := &publicReads{open: make(map[string]error), sessions: make(map[string]bool)}
	if e.cfg.IsPublicProject != nil {
		if _, err := e.cfg.IsPublicProject(ctx, PublicProbeProject); err != nil {
			reads.open[PublicProbeProject] = err
		}
	}
	marked, marksErr := e.passOwnerMarks(ctx, started, reads)
	failures := []error{marksErr, e.passSends(ctx, started)}
	if repeat {
		failures = append(failures, e.repeatPublicReads(ctx, started, reads))
		if len(reads.open) > 0 {
			failures = append(failures, e.wakeUnmatched(parent, started, marked))
		}
	}
	for _, project := range slices.Sorted(maps.Keys(reads.open)) {
		failures = append(failures, fmt.Errorf("%w: Dispatch did not classify project %s: %w", ErrUnavailable, project, reads.open[project]))
	}
	return errors.Join(failures...)
}

func (e *Engine) repeatPublicReads(ctx context.Context, started generation.Result, reads *publicReads) error {
	timer := e.cfg.RetryClock
	if timer == nil {
		timer = clock.Real()
	}
	var failures []error
	for delay := publicRetryFirst; len(reads.open) > 0; delay = min(2*delay, publicRetryMax) {
		if timer.Sleep(ctx, delay) != nil {
			break
		}
		for _, project := range slices.Sorted(maps.Keys(reads.open)) {
			if _, err := e.cfg.IsPublicProject(ctx, project); err != nil {
				reads.open[project] = err
			} else {
				delete(reads.open, project)
			}
		}
		if len(reads.open) == 0 && len(reads.sessions) > 0 {
			again := e.owedOwners(reads.sessions)
			clear(reads.sessions)
			failures = append(failures, e.decideOwners(ctx, started, again, reads))
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) passSends(ctx context.Context, started generation.Result) error {
	var failures []error
	listing, err := e.cfg.Store.List(ctx, fmt.Sprintf("adm.%d.*", started.Copy.Body.Generation))
	if err != nil {
		return err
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
		case send.State == rolelease.SendSettled || send.State == rolelease.SendRefused || send.State == rolelease.SendEnded || send.State == rolelease.SendBound:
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
	var err error
	for range 4 {
		if err = e.purgeRead(ctx, started, key); !errors.Is(err, rolelease.ErrConditionFailed) && !errors.Is(err, rolelease.ErrReadBehind) {
			return err
		}
	}
	return err
}

func (e *Engine) purgeRead(ctx context.Context, started generation.Result, key string) error {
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
	var batch rolelease.Batch
	if record.State == rolelease.SendBound {
		batch, err = e.boundPurge(ctx, key, read, lease)
	} else {
		batch, err = e.sendPurge(ctx, key, read, record, lease)
	}
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}

func (e *Engine) boundPurge(ctx context.Context, key string, read rolelease.Entry, lease rolelease.LeaseRead) (rolelease.Batch, error) {
	held, err := lease.Record()
	if err != nil {
		return rolelease.Batch{}, err
	}
	owner, err := rolelease.ReadOwner(ctx, e.cfg.Store, held, key, read)
	if err != nil {
		return rolelease.Batch{}, err
	}
	return rolelease.PurgeBoundRecord(key, read, owner, e.cfg.Clock.Now())
}

func (e *Engine) sendPurge(ctx context.Context, key string, read rolelease.Entry, record rolelease.SendRecord, lease rolelease.LeaseRead) (rolelease.Batch, error) {
	var index *rolelease.Entry
	if record.Copy != nil && (record.Path == rolelease.PathCanonical || record.Converted) {
		write, err := rolelease.IndexWrite(key, record, *record.Copy)
		if err != nil {
			return rolelease.Batch{}, err
		}
		entry, found, err := e.get(ctx, write.Ops[0].Key)
		if err != nil {
			return rolelease.Batch{}, err
		}
		if found {
			index = &entry
		}
	}
	group, err := rolelease.ReadTargetGroup(ctx, e.cfg.Store, lease, key, read)
	if err != nil {
		return rolelease.Batch{}, err
	}
	return rolelease.PurgeSendRecord(key, read, index, group, lease, e.cfg.Clock.Now())
}

func (e *Engine) scanPrefix(ctx context.Context, lease rolelease.RoleRecord, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
	var err error
	for range 4 {
		if scan, err = rolelease.ScanPrefix(ctx, e.cfg.Store, lease, e.cfg.Mailbox, scan, scanPage); !errors.Is(err, rolelease.ErrReadBehind) {
			return scan, err
		}
	}
	return scan, err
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
			scan, err = e.scanPrefix(ctx, held, decision.Scan)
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
