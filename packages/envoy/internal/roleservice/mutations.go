package roleservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func mutationCaller(caller Caller, session, process string) (string, string, error) {
	verified := caller.Effective
	if verified.Kind != native.RoleCallerSession || !native.ValidNativeSessionID(verified.Session) || !verified.Scope.MaySend() {
		return "", "", &RequestError{Status: 403, Message: "a role mutation needs an authenticated session that may write"}
	}
	if session != "" && session != verified.Session {
		return "", "", &RequestError{Status: 403, Message: "the mutation names another session than the authenticated one"}
	}
	if verified.Process != "" {
		if process != "" && process != verified.Process {
			return "", "", &RequestError{Status: 403, Message: "the mutation names another process than the verified one"}
		}
		process = verified.Process
	}
	return verified.Session, process, nil
}

func (e *Engine) mutationProject(ctx context.Context, caller Caller, project string) ([]string, error) {
	allowed, err := e.projects(ctx, caller, project)
	if err != nil {
		return nil, unavailableError(err)
	}
	if !slices.Contains(allowed, project) {
		return nil, &RequestError{Status: 403, Message: "the mutation is outside the verified project scope"}
	}
	return allowed, nil
}

func (e *Engine) mutationRole(ctx context.Context, caller Caller, role string) error {
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return &RequestError{Status: 400, Message: err.Error()}
	}
	project, _ := contracts.ParseRoleClaimKey(role)
	_, err := e.mutationProject(ctx, caller, project)
	return err
}

func (e *Engine) mutationScope(ctx context.Context, caller Caller, project string) (rolelease.ReadScope, error) {
	allowed, err := e.projects(ctx, caller, project)
	if err != nil {
		return rolelease.ReadScope{}, err
	}
	return (rolelease.ReadCaller{Projects: allowed}).Scope()
}

func (e *Engine) claimProjects(ctx context.Context, caller Caller, role string, record rolelease.RoleRecord) ([]string, error) {
	project, _ := contracts.ParseRoleClaimKey(role)
	allowed, err := e.mutationProject(ctx, caller, project)
	if err != nil {
		return nil, err
	}
	active := record.Authority()
	if active == nil {
		return allowed, nil
	}
	for held := range active.Projects {
		if slices.Contains(allowed, held) {
			continue
		}
		reaches, err := e.projects(ctx, caller, held)
		if err != nil {
			return nil, unavailableError(err)
		}
		if slices.Contains(reaches, held) {
			allowed = append(allowed, held)
		}
	}
	return allowed, nil
}

func (e *Engine) mutationApply(ctx context.Context, started generation.Result, read rolelease.LeaseRead, batch *rolelease.Batch) error {
	if batch == nil {
		return e.right(ctx, started, max(read.Entry.Revision, read.Entry.UpTo))
	}
	if len(batch.Ops) == 0 {
		return ErrUnavailable
	}
	return e.apply(ctx, started, *batch)
}

func mutationError(err error) error {
	if errors.Is(err, rolelease.ErrInvalidRequest) {
		return &RequestError{Status: 400, Message: err.Error()}
	}
	return unavailableError(err)
}

func (e *Engine) claimContext(caller Caller, session string) (string, error) {
	if caller.Outer.Kind != native.RoleCallerListener {
		return caller.Outer.ContextID, nil
	}
	scope := caller.Effective.Scope
	return native.ContextID(session, scope.Scope, scope.ReadOnly, scope.Projects, scope.Owner, scope.BindingGeneration)
}

func (e *Engine) claim(ctx context.Context, caller Caller, role string, request rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := rolelease.ClaimDecision{Outcome: rolelease.ClaimUnavailable}
	var err error
	request.Session, request.ClientInstanceID, err = mutationCaller(caller, request.Session, request.ClientInstanceID)
	if err != nil {
		return pending, err
	}
	if err := e.mutationRole(ctx, caller, role); err != nil {
		return pending, err
	}
	if request.Context, err = e.claimContext(caller, request.Session); err != nil {
		return pending, mutationError(err)
	}
	request.NativeSession = caller.Outer.Kind == native.RoleCallerSession
	started, err := e.serving(ctx)
	if err != nil {
		return pending, unavailableError(err)
	}
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			return pending, unavailableError(err)
		}
		record, err := read.Record()
		if err != nil && !errors.Is(err, rolelease.ErrAbsenceUnconfirmed) && !errors.Is(err, rolelease.ErrUnreadableSubject) {
			return pending, mutationError(err)
		}
		if request.Projects, err = e.claimProjects(ctx, caller, role, record); err != nil {
			return pending, err
		}
		now := e.cfg.Clock.Now()
		decision, err := rolelease.DecideClaim(ctx, read, request, e.cfg.Presence, rolelease.MarkEvidence{}, now, false)
		if err == nil && decision.Outcome == rolelease.ClaimUnavailable && decision.Lease != nil && e.cfg.Mark != nil {
			mark := e.markEvidence(ctx, decision.Lease.Active.Holder.Session, true)
			decision, err = rolelease.DecideClaim(ctx, read, request, e.cfg.Presence, mark, now, false)
		}
		if err != nil {
			return pending, mutationError(err)
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		switch {
		case errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil:
			continue
		case errors.Is(err, rolelease.ErrStoreFull):
			return pending, nil
		case err != nil:
			return pending, unavailableError(err)
		}
		return decision, nil
	}
}

// reap vacates a role whose holder is due, only behind this decision's own fence on its suspend mark.
func (e *Engine) reap(ctx context.Context, role string) (rolelease.ReapDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil {
		return rolelease.ReapDecision{}, unavailableError(err)
	}
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			return rolelease.ReapDecision{}, unavailableError(err)
		}
		now := e.cfg.Clock.Now()
		decision, err := rolelease.DecideReap(ctx, read, e.cfg.Presence, rolelease.MarkEvidence{}, now)
		if err == nil && decision.Outcome == rolelease.ReapWithheld && e.cfg.Mark != nil {
			mark := e.markEvidence(ctx, decision.Lease.Active.Holder.Session, true)
			decision, err = rolelease.DecideReap(ctx, read, e.cfg.Presence, mark, now)
		}
		if err != nil {
			return rolelease.ReapDecision{}, mutationError(err)
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		if errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return rolelease.ReapDecision{}, unavailableError(err)
		}
		return decision, nil
	}
}

func (e *Engine) release(ctx context.Context, caller Caller, role string, request rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := rolelease.ReleaseDecision{Outcome: rolelease.ReleaseUnavailable}
	var err error
	request.Session, request.ClientInstanceID, err = mutationCaller(caller, request.Session, request.ClientInstanceID)
	if err != nil {
		return pending, err
	}
	if err := e.mutationRole(ctx, caller, role); err != nil {
		return pending, err
	}
	started, err := e.serving(ctx)
	if err != nil {
		return pending, unavailableError(err)
	}
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			return pending, unavailableError(err)
		}
		decision, err := rolelease.DecideRelease(ctx, read, request, e.cfg.Presence)
		if err != nil {
			return pending, mutationError(err)
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		switch {
		case errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil:
			continue
		case errors.Is(err, rolelease.ErrStoreFull):
			return pending, nil
		case err != nil:
			return pending, unavailableError(err)
		}
		return decision, nil
	}
}

func (e *Engine) releaseAll(ctx context.Context, caller Caller, request rolelease.ReleaseAllRequest) ([]rolelease.ReleaseDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	var err error
	request.Session, request.ClientInstanceID, err = mutationCaller(caller, request.Session, request.ClientInstanceID)
	if err != nil {
		return nil, err
	}
	started, err := e.serving(ctx)
	if err != nil {
		return nil, unavailableError(err)
	}
	for {
		listing, err := e.cfg.Store.List(ctx, fmt.Sprintf("lease.%d.>", started.Copy.Body.Generation))
		if err != nil {
			return nil, unavailableError(err)
		}
		reads := make([]rolelease.LeaseRead, 0, len(listing.Entries))
		for _, entry := range listing.Entries {
			if entry.Deleted {
				continue
			}
			info, err := rolelease.ParseKey(entry.Key)
			if err != nil || info.Kind != rolelease.KindLease || info.Generation != started.Copy.Body.Generation {
				return nil, ErrUnavailable
			}
			project, _ := contracts.ParseRoleClaimKey(info.Role)
			allowed, err := e.projects(ctx, caller, project)
			if err != nil {
				return nil, unavailableError(err)
			}
			if slices.Contains(allowed, project) {
				reads = append(reads, rolelease.LeaseRead{Key: entry.Key, Found: true, Entry: entry})
			}
		}
		decisions, err := rolelease.DecideReleaseAll(reads, request)
		if err != nil {
			return nil, mutationError(err)
		}
		var kinds []rolelease.WriteKind
		var ops []rolelease.KeyOp
		for _, decision := range decisions {
			if decision.Write == nil {
				continue
			}
			if len(decision.Write.Ops) == 0 || decision.Write.Bucket != rolelease.LeaseBucket {
				return nil, ErrUnavailable
			}
			kinds = append(kinds, decision.Write.Kinds...)
			ops = append(ops, decision.Write.Ops...)
		}
		if len(ops) == 0 {
			err = e.right(ctx, started, listing.LastSequence)
		} else {
			err = e.apply(ctx, started, rolelease.NewBatch(rolelease.LeaseBucket, kinds, ops...))
		}
		if errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return nil, unavailableError(err)
		}
		return decisions, nil
	}
}

func (e *Engine) receiptEvidence(ctx context.Context, generation uint64, role, project string, sequence, upTo uint64) (rolelease.CopyEvidence, rolelease.Entry, error) {
	var evidence rolelease.CopyEvidence
	var key string
	var indexed bool
	stored, err := e.cfg.Mailbox.Get(ctx, sequence)
	switch {
	case err != nil && !errors.Is(err, rolelease.ErrNotFound):
		return evidence, rolelease.Entry{}, err
	case err == nil:
		evidence.Stored = &stored
		if slices.ContainsFunc(stored.Headers, func(header native.HeaderField) bool { return header.Name == native.HeaderMarker }) {
			return evidence, rolelease.Entry{}, nil
		}
		copyProject, data := rolelease.CopyProject(stored)
		_, name := contracts.ParseRoleClaimKey(role)
		subject, err := native.RoleMailboxSubject(copyProject, name)
		if !data || err != nil || stored.Subject != subject {
			return evidence, rolelease.Entry{}, nil
		}
		project = copyProject
		if key, indexed, err = e.storedCopyRecord(ctx, generation, role, project, stored); err != nil {
			return evidence, rolelease.Entry{}, err
		}
	default:
		if key, project, err = e.indexedRecord(ctx, generation, role, sequence, upTo); err != nil {
			return evidence, rolelease.Entry{}, err
		}
		indexed = key != ""
	}
	if key == "" {
		return evidence, rolelease.Entry{}, nil
	}
	entry, found, err := e.get(ctx, key)
	if err != nil {
		return evidence, entry, err
	}
	if !found {
		if indexed {
			return evidence, entry, rolelease.ErrIndexMissing
		}
		return evidence, entry, nil
	}
	record, err := admission(entry)
	if err != nil {
		return evidence, entry, err
	}
	switch {
	case record.Role != role, record.Copy != nil && record.Copy.Sequence != sequence:
		return evidence, entry, rolelease.ErrCopyUnverified
	case evidence.Stored != nil && (record.Project != project || record.PublicationID != stored.PublicationID):
		return evidence, entry, rolelease.ErrCopyUnverified
	}
	if indexed && (record.Project != project || evidence.Stored == nil && record.Copy == nil) {
		return evidence, entry, rolelease.ErrCopyUnverified
	}
	if evidence.Stored != nil && record.State == rolelease.SendAccepting {
		published := rolelease.Published{StreamID: stored.StreamID, Sequence: stored.Sequence, StoredAt: stored.StoredAt}
		if _, err := rolelease.VerifyRoleCopy(record, published, stored); err != nil {
			return evidence, entry, err
		}
	}
	evidence.Record = &record
	return evidence, entry, nil
}

func (e *Engine) storedCopyRecord(ctx context.Context, generation uint64, role, project string, stored rolelease.MailboxCopy) (string, bool, error) {
	_, wrapper, err := rolelease.DecodeStoredRoleCopy(stored.Body)
	if err != nil {
		return "", false, err
	}
	if wrapper.Role != role || wrapper.Project != project || wrapper.PublicationID != stored.PublicationID {
		return "", false, rolelease.ErrCopyUnverified
	}
	hash := rolelease.ImportedKeyHash(wrapper.PublicationID)
	if wrapper.Caller != nil {
		hash = rolelease.SendKeyHash(*wrapper.Caller, wrapper.PublicationID)
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: hash})
	if err != nil {
		return "", false, err
	}
	indexKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: generation, Role: role, Project: project, Sequence: stored.Sequence})
	if err != nil {
		return "", false, err
	}
	read, found, err := e.get(ctx, indexKey)
	if err != nil || !found {
		return key, false, err
	}
	index, err := rolelease.DecodeIndexEntry(read.Key, read.Value)
	if err != nil {
		return "", false, err
	}
	if index.Admission != key {
		return "", false, rolelease.ErrCopyUnverified
	}
	return key, true, nil
}

func (e *Engine) indexedRecord(ctx context.Context, generation uint64, role string, sequence, upTo uint64) (string, string, error) {
	listing, err := e.cfg.Store.List(ctx, fmt.Sprintf("seq.%d.%s.*.%d", generation, role, sequence))
	if err != nil {
		return "", "", err
	}
	if listing.LastSequence < upTo {
		return "", "", ErrUnavailable
	}
	var key string
	var project string
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		if key != "" {
			return "", "", rolelease.ErrCopyUnverified
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil || info.Generation != generation || info.Role != role || info.Sequence != sequence {
			return "", "", rolelease.ErrCopyUnverified
		}
		project = info.Project
		index, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
		if err != nil {
			return "", "", err
		}
		key = index.Admission
	}
	return key, project, nil
}

func (e *Engine) completeReceiptRecord(ctx context.Context, started generation.Result, entry rolelease.Entry, record *rolelease.SendRecord) bool {
	if record == nil || record.State != rolelease.SendAccepting {
		return false
	}
	if record.Path != rolelease.PathCanonical && !record.Converted {
		return false
	}
	if condition := e.completeCanonical(ctx, started, entry.Key, entry, *record); condition != "" {
		return false
	}
	current, found, err := e.get(ctx, entry.Key)
	if err != nil || !found {
		return false
	}
	send, err := admission(current)
	return err == nil && send.State != rolelease.SendAccepting
}

func (e *Engine) receipt(ctx context.Context, caller Caller, role string, request rolelease.ReceiptRequest) (rolelease.ReceiptDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := rolelease.ReceiptDecision{Outcome: rolelease.ReceiptRetry}
	var err error
	request.Session, request.ClientInstanceID, err = mutationCaller(caller, request.Session, request.ClientInstanceID)
	if err != nil {
		return pending, err
	}
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return pending, &RequestError{Status: 400, Message: err.Error()}
	}
	if request.Scope, err = e.mutationScope(ctx, caller, request.Project); err != nil {
		return pending, err
	}
	started, err := e.serving(ctx)
	if err != nil {
		return pending, unavailableError(err)
	}
	var scan rolelease.PrefixScan
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			return pending, unavailableError(err)
		}
		authority, err := rolelease.DecideReceipt(read, request, rolelease.CopyEvidence{}, rolelease.PrefixScan{})
		if err != nil {
			return pending, mutationError(err)
		}
		switch authority.Outcome {
		case rolelease.ReceiptOtherHolder, rolelease.ReceiptOtherPair, rolelease.ReceiptRetry:
			if err := e.right(ctx, started, max(read.Entry.Revision, read.Entry.UpTo)); err != nil {
				return pending, unavailableError(err)
			}
			return authority, nil
		}
		evidence, entry, err := e.receiptEvidence(ctx, started.Copy.Body.Generation, role, request.Project, request.Sequence, read.Entry.UpTo)
		if err != nil {
			return pending, unavailableError(err)
		}
		decision, err := rolelease.DecideReceipt(read, request, evidence, scan)
		if err != nil {
			return pending, mutationError(err)
		}
		scan = decision.Scan
		switch decision.Help {
		case rolelease.HelpScan:
			lease, err := read.Record()
			if err != nil {
				return pending, unavailableError(err)
			}
			if scan, err = e.scanPrefix(ctx, lease, scan); err != nil {
				return pending, unavailableError(err)
			}
			continue
		case rolelease.HelpComplete:
			if e.completeReceiptRecord(ctx, started, entry, evidence.Record) {
				continue
			}
		case rolelease.HelpBlocker:
			if e.helpBlocker(ctx, started, role, request.Project, decision.Blocker, read.Entry.UpTo) {
				continue
			}
		case rolelease.HelpDrain:
			progressed, err := e.drainPendingSlot(ctx, started, role, request.Project, unreadPendingStart)
			if err == nil && !progressed && evidence.Record != nil {
				progressed, err = e.finishOwed(ctx, started, entry.Key, unreadPendingStart)
			}
			if err != nil && !errors.Is(err, rolelease.ErrStoreFull) {
				return pending, unavailableError(err)
			}
			if err == nil && progressed {
				continue
			}
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		if errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil {
			continue
		}
		landed, err := decision.Landed(err)
		if err != nil {
			return pending, unavailableError(err)
		}
		return landed, nil
	}
}

const scanPage = 64

func (e *Engine) helpBlocker(ctx context.Context, started generation.Result, role, project string, blocker *rolelease.MailboxCopy, upTo uint64) bool {
	if blocker == nil {
		return false
	}
	evidence, entry, err := e.receiptEvidence(ctx, started.Copy.Body.Generation, role, project, blocker.Sequence, upTo)
	if err != nil {
		return false
	}
	return e.completeReceiptRecord(ctx, started, entry, evidence.Record)
}

func (e *Engine) inputClaim(ctx context.Context, caller Caller, request rolelease.InputClaimRequest) (rolelease.InputClaimDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := rolelease.InputClaimDecision{Outcome: rolelease.InputUnavailable}
	var err error
	request.Session, request.ClientInstanceID, err = mutationCaller(caller, request.Session, request.ClientInstanceID)
	if err != nil {
		return pending, err
	}
	if _, err := rolelease.LeaseKey(1, request.Binding.Role); err != nil {
		return pending, &RequestError{Status: 400, Message: err.Error()}
	}
	if request.Scope, err = e.mutationScope(ctx, caller, request.Binding.Project); err != nil {
		return pending, err
	}
	started, err := e.serving(ctx)
	if err != nil {
		return pending, unavailableError(err)
	}
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, request.Binding.Role)
		if err != nil {
			return pending, unavailableError(err)
		}
		decision, err := rolelease.DecideInputClaim(read, request, nil, nil)
		if err != nil {
			return pending, mutationError(err)
		}
		if decision.Outcome == rolelease.InputUnresolved {
			evidence, _, err := e.receiptEvidence(ctx, started.Copy.Body.Generation, request.Binding.Role, request.Binding.Project, request.Binding.Sequence, read.Entry.UpTo)
			if err != nil {
				return pending, unavailableError(err)
			}
			if evidence.Stored != nil {
				if decision, err = rolelease.DecideInputClaim(read, request, evidence.Stored, evidence.Record); err != nil {
					return pending, mutationError(err)
				}
			}
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		switch {
		case errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil:
			continue
		case errors.Is(err, rolelease.ErrStoreFull):
			return pending, nil
		case err != nil:
			return pending, unavailableError(err)
		}
		return decision, nil
	}
}

func (e *Engine) ownerClear(ctx context.Context, caller Caller, owner rolelease.InputOwner, proof rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := rolelease.OwnerClearDecision{Outcome: rolelease.ClearUnavailable}
	session, process, err := mutationCaller(caller, owner.Session, owner.ClientInstanceID)
	if err != nil {
		return pending, err
	}
	if session != owner.Session || process != owner.ClientInstanceID {
		return pending, &RequestError{Status: 403, Message: "the clear names another owner than the authenticated process"}
	}
	if err := e.mutationRole(ctx, caller, owner.Role); err != nil {
		return pending, err
	}
	if _, err := e.mutationProject(ctx, caller, owner.Project); err != nil {
		return pending, err
	}
	started, err := e.serving(ctx)
	if err != nil {
		return pending, unavailableError(err)
	}
	for {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, owner.Role)
		if err != nil {
			return pending, unavailableError(err)
		}
		decision, err := rolelease.DecideOwnerClear(read, owner, proof)
		if err != nil {
			return pending, mutationError(err)
		}
		err = e.mutationApply(ctx, started, read, decision.Write)
		switch {
		case errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil:
			continue
		case errors.Is(err, rolelease.ErrStoreFull):
			return pending, nil
		case err != nil:
			return pending, unavailableError(err)
		}
		return decision, nil
	}
}
