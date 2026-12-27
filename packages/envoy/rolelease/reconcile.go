package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecoveryLanes is the scan of a role's old lanes that a recovery decides on: a first move's scan,
// of the role's kept lanes and both agent-subject forms of every session, with the exact end-notice
// read of each kept occurrence. Scan is not Complete where the scan was not made, failed or was cut
// off; a complete scan with no Candidates found no original. Boundary is its captured upper position
// in the notification stream, at or above the recovery's own fence, so no old-path write lands
// after it. First is the first sequence that the role's kept subject still held, or the one after
// Boundary where it held none. LostNothingSince is the start of the time over which the recovery
// record and the manifest of that stream prove that it lost no write, zero where either is missing
// or unreadable. Unreadable are the messages of the role's lanes that no build reads, in stream order: a
// look that met one cannot say that a message is gone. Pin is the helper's pin when it made the scan: a scan from before the present pin can
// hold a message that has left the lanes since, so it is made again.
type RecoveryLanes struct {
	Scan             MoveScan
	ScanID           string
	Pin              RecoveryPin
	First            uint64
	Boundary         StreamPosition
	LegacyBase       LegacyBase
	Candidates       []ImportCandidate
	Unreadable       []StreamPosition
	LostNothingSince time.Time
}

// RecoveryActionRead is the scan's complete evidence for the open legacy SEND whose record is at
// Key, with the lease's holder read beside it, nil for a vacant lease. A SEND without one was not
// read.
type RecoveryActionRead struct {
	Key      string
	Evidence MoveSendEvidence
	Holder   *HolderSnapshot
}

// RecoveryMoveAuthority is what gives a recovery the right to a move's decisions on open legacy
// actions, in place of a quiesced move: its Active lease, the complete read of the role's fence
// subject that holds the recovery's own fence, and the scan's boundary at or above that fence. While
// the lease holds a pending import, it is the recovery's own and its commit mark is stored.
type RecoveryMoveAuthority struct {
	Lease    RoleRecord
	Fence    FenceLog
	Boundary StreamPosition
}

func (a *RecoveryMoveAuthority) check(activationID string, scan MoveScan) error {
	active := a.Lease.Authority()
	if active == nil {
		return fmt.Errorf("%w: the recovery holds no Active lease", ErrMoveRefused)
	}
	if err := a.Fence.check(a.Lease.Lease.Role); err != nil {
		return fmt.Errorf("%w: %w", ErrMoveRefused, err)
	}
	fence := a.Fence.Find(TurnFence, activationID)
	switch {
	case fence == nil || a.Boundary.StreamID != a.Fence.StreamID || a.Boundary.Sequence < fence.Sequence:
		return fmt.Errorf("%w: the scan does not follow the recovery's own fence", ErrMoveRefused)
	case !scan.Complete:
		return fmt.Errorf("%w: it lacks the scan's complete coverage", ErrMoveRefused)
	case active.PendingImport != nil && (!a.Lease.Commits(activationID) || a.Fence.Find(TurnCommit, activationID) == nil):
		return fmt.Errorf("%w: the pending import has no commit mark of the recovery", ErrMoveRefused)
	}
	return nil
}

func (r *recovery) pendingImport() string {
	if a := r.lease.Authority(); a != nil && a.PendingImport != nil {
		return a.PendingImport.ActivationID
	}
	return ""
}

func (r *recovery) ref() *RecoveryRef {
	return &RecoveryRef{Generation: r.in.Basis.Generation, RecoveryID: r.in.Basis.RecoveryID, Kept: !r.in.Basis.Lossy}
}

func (r *recovery) ownImport() bool {
	a := r.lease.Authority()
	return a != nil && a.PendingImport != nil && r.in.Basis.names(a.PendingImport.Recovery)
}

func (r *recovery) activation() string {
	if guard := r.lease.Lease.Activating; guard != nil {
		return guard.ActivationID
	}
	if r.ownImport() {
		return r.pendingImport()
	}
	return r.in.Activation
}

func (r *recovery) imported() bool {
	a := r.lease.Authority()
	return a != nil && a.PendingImport == nil && r.in.Basis.names(a.Recovered)
}

func (r *recovery) order() ([]func() (*RecoveryStep, error), error) {
	ordinary := []func() (*RecoveryStep, error){
		r.growProjects, r.rebaseDescriptors, r.createForward, r.rebuildOrphans, r.decideRetained, r.evidencePending, r.decideRefusals, r.decideRest, r.expireImports,
	}
	if r.serving != nil {
		return r.servingOrder(ordinary)
	}
	switch r.lease.State {
	case RecordAbsent:
		return []func() (*RecoveryStep, error){r.guardRole}, nil
	case RecordGuarded, RecordUnleased:
		if by := r.lease.Lease.Activating.Recovery; !r.in.Basis.names(by) {
			return nil, fmt.Errorf("%w: the role's guard is of the recovery %q into generation %d", ErrActivationMismatch, by.RecoveryID, by.Generation)
		}
		if r.lease.State == RecordUnleased {
			return nil, nil
		}
		return []func() (*RecoveryStep, error){
			r.checkActivation, r.fenceRole, r.renewCopyRecords, r.closeOverBadCopies, r.readLanes, r.closeOverBadLanes, r.keepNoLease, r.disposeStages, r.importOriginals,
		}, nil
	case RecordUndecided:
		return []func() (*RecoveryStep, error){r.checkActivation, r.readFence, r.renewCopyRecords, r.closeOverBadCopies, r.lookAtLanes, r.guardAgain}, nil
	case RecordActive:
		first := []func() (*RecoveryStep, error){r.readFence, r.renewCopyRecords, r.restoreHolder, r.closeOverBadCopies}
		last := []func() (*RecoveryStep, error){r.markLast, r.openRole}
		switch pending := r.pendingImport(); {
		case r.ownImport():
			return append(first, r.checkActivation, r.fenceRole, r.readLanes, r.markCommit, r.decideActions, r.completeImport), nil
		case pending != "" && r.in.Basis.Lossy:
			return append(first, r.checkActivation, r.fenceRole, r.markCommit, r.completeImport), nil
		case !r.in.Basis.Lossy && r.lease.Lease.Undecided == nil || r.imported():
			return slices.Concat(first, ordinary, last), nil
		}
		return slices.Concat(first,
			[]func() (*RecoveryStep, error){r.checkActivation, r.fenceRole, r.readLanes, r.closeOverBadLanes, r.disposeStages},
			ordinary,
			[]func() (*RecoveryStep, error){r.importOriginals, r.decideActions},
			last,
		), nil
	}
	return nil, fmt.Errorf("%w: the role's lease in the recovery generation is %s", ErrRecordState, r.lease.State)
}

func (r *recovery) checkActivation() (*RecoveryStep, error) {
	if !isNonce(r.in.Activation) || !RecordTime(r.in.Now).valid() {
		return nil, fmt.Errorf("%w: the recovery has activation id %q and time %s", ErrInvalidRequest, r.in.Activation, r.in.Now)
	}
	return nil, nil
}

func (r *recovery) readFence() (*RecoveryStep, error) {
	if !r.in.Fence.Read {
		return &RecoveryStep{Action: RecoverFenceRead}, nil
	}
	return nil, r.in.Fence.check(r.in.Role)
}

func (r *recovery) marked() bool {
	return slices.ContainsFunc(r.in.Fence.Messages, func(m StoredTurn) bool { return m.Kind == TurnCommit })
}

func (r *recovery) guardRole() (*RecoveryStep, error) {
	if step, err := r.readFence(); err != nil || step != nil {
		return step, err
	}
	last := r.in.Fence.Last().Message
	switch {
	case r.marked():
	case r.completed:
		return nil, nil
	case !r.in.Basis.Lossy && len(r.recoveredProjects()) == 0 && len(r.bad) == 0 && (last == nil || last.Kind != TurnUnknown):
		named, read := (SuspendEvidence{Records: r.in.Suspended}).names(r.in.Role)
		switch {
		case !read:
			return &RecoveryStep{Action: RecoverSuspendRead}, nil
		case !named:
			return nil, nil
		}
	}
	if _, err := r.checkActivation(); err != nil {
		return nil, err
	}
	return r.writeGuard(CreateOp, r.ref())
}

func (r *recovery) writeGuard(op func(key string, value []byte) KeyOp, by *RecoveryRef) (*RecoveryStep, error) {
	guard := Activating{ActivationID: newNonce(), Phase: PhaseGuard, GuardedAt: RecordTime(r.in.Now), Recovery: by}
	value, err := EncodeLease(Lease{Generation: r.in.Basis.Generation, Role: r.in.Role, Activating: &guard})
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, op(r.lease.Key, value))
	return &RecoveryStep{Action: RecoverGuard, Write: &batch}, nil
}

func (r *recovery) fenceRole() (*RecoveryStep, error) {
	if step, err := r.readFence(); err != nil || step != nil {
		return step, err
	}
	log, activation := r.in.Fence, r.activation()
	if log.Find(TurnFence, activation) != nil {
		return nil, nil
	}
	if r.lease.State != RecordUndecided && !DecideFence(log.Last(), &r.lease.Lease, activation, FenceRecovery).Admit {
		return nil, ErrActivationMismatch
	}
	publish, err := RoleTurnWrite(log.Subject, RoleTurn{Kind: TurnFence, ActivationID: activation}, log.Last().Sequence)
	return &RecoveryStep{Action: RecoverFence, Publish: &publish}, err
}

func (r *recovery) readLanes() (*RecoveryStep, error) {
	lanes, fence := r.in.Lanes, r.in.Fence.Find(TurnFence, r.activation())
	if !lanes.Scan.Complete || lanes.Pin.generation != r.in.Pin.generation || lanes.Pin.taken != r.in.Pin.taken ||
		lanes.Boundary.StreamID != r.in.Fence.StreamID || lanes.Boundary.Sequence < fence.Sequence {
		return &RecoveryStep{Action: RecoverLanes}, nil
	}
	if !isNonce(lanes.ScanID) || lanes.Scan.CapturedAt.IsZero() || lanes.LegacyBase.Revision == 0 || lanes.First == 0 || lanes.First > lanes.Boundary.Sequence+1 {
		return nil, fmt.Errorf("%w: the scan %q names no capture time, legacy base or first held sequence", ErrIncompleteEvidence, lanes.ScanID)
	}
	for _, c := range lanes.Candidates {
		if c.Evidence.Role != r.in.Role {
			return nil, fmt.Errorf("%w: the scan of role %s holds a message of role %q", ErrInvalidRequest, r.in.Role, c.Evidence.Role)
		}
		if _, _, _, err := importOccurrences(c.Evidence); err != nil && !errors.Is(err, ErrNoImportOccurrence) {
			return nil, err
		}
	}
	return nil, nil
}

func (r *recovery) stageRead(copies []MailboxCopy) ImportStageRead {
	return ImportStageRead{
		Read: r.in.Read, Proved: r.proved, Lanes: r.in.Lanes.Candidates, Fence: r.in.Fence,
		Listing: r.in.Keys, Mailbox: r.in.Mailbox, Copies: copies, Sequences: r.in.Sequences,
	}
}

func (r *recovery) keepNoLease() (*RecoveryStep, error) {
	evidence := LeaseProofInput{
		Generation: r.in.Basis.Generation, Role: r.in.Role, Lease: r.in.Lease, Fence: r.in.Fence, Mailbox: r.in.Mailbox, CopiesRead: r.in.Read, Copies: r.in.Copies,
		Records: r.own, Lanes: r.in.Lanes, Suspended: SuspendEvidence{Records: r.in.Suspended}, Now: r.in.Now,
	}
	if _, read := evidence.Suspended.names(r.in.Role); !read {
		return &RecoveryStep{Action: RecoverSuspendRead}, nil
	}
	switch proof, err := ProveLease(evidence); {
	case err != nil:
		return nil, err
	case proof == LeaseProved:
		r.proved = true
		return nil, nil
	case proof != LeaseUnproved:
		return nil, fmt.Errorf("%w: the proof of the role's lease is %s", ErrIncompleteEvidence, proof)
	}
	if step, err := r.expireDueCopies(); err != nil || step != nil {
		return step, err
	}
	if step, err := r.keepStageDebt(); err != nil || step != nil {
		return step, err
	}
	if r.serving != nil {
		return r.releaseRole()
	}
	decided := *r.lease.Lease.Activating
	decided.Phase = PhaseUnleased
	value, err := EncodeLease(Lease{Generation: r.in.Basis.Generation, Role: r.in.Role, Activating: &decided})
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, UpdateOp(r.lease.Key, value, r.lease.Revision))
	return &RecoveryStep{Action: RecoverUnleased, Write: &batch}, nil
}

func (s importSnapshot) staged(activation string) bool {
	return slices.ContainsFunc(s.groups, func(g importGroupEntry) bool { return g.group.StagedBy == activation }) ||
		slices.ContainsFunc(s.sends, func(e importSendEntry) bool { return e.send.StagedBy == activation }) ||
		slices.ContainsFunc(s.coverage, func(c importCoverageEntry) bool { return c.coverage.StagedBy == activation })
}

func (r *recovery) disposeStages() (*RecoveryStep, error) {
	disposal, err := DecideDisposal(r.lease, r.activation(), r.stageRead(r.copies))
	switch {
	case err != nil:
		return nil, err
	case len(disposal.Copies) > 0:
		return &RecoveryStep{Action: RecoverDisposal, Delete: &disposal.Copies[0]}, nil
	case disposal.Write != nil:
		return &RecoveryStep{Action: RecoverDisposal, Write: disposal.Write}, nil
	}
	return nil, nil
}

func (r *recovery) importOriginals() (*RecoveryStep, error) {
	plans, err := PlanImports(ImportPlanInput{
		Generation: r.in.Basis.Generation, ActivationID: r.activation(), Lease: r.lease, Restored: r.lease.State == RecordActive,
		Candidates: r.in.Lanes.Candidates, Records: r.in.Keys, Copies: r.copies,
	})
	if err != nil {
		return nil, err
	}
	for n, plan := range plans {
		for _, c := range r.in.Copies {
			if subject, err := roleMailbox(r.in.Role, plan.Candidate.Send.Project); err == nil && subject == c.Subject {
				plans[n].Predecessor = max(plans[n].Predecessor, c.Sequence)
			}
		}
	}
	for _, plan := range plans {
		if step, err := r.stageImport(plan); err != nil || step != nil {
			return step, err
		}
	}
	snapshot, err := readImportStages(r.lease, r.stageRead(r.copies))
	if err != nil {
		return nil, err
	}
	if r.lease.State == RecordActive && len(plans) == 0 && !snapshot.staged(r.activation()) {
		return nil, nil
	}
	if step, err := r.stageCoverage(snapshot); err != nil || step != nil {
		return step, err
	}
	return r.commitImport()
}

func (r *recovery) stageImport(plan PlannedImport) (*RecoveryStep, error) {
	if plan.Join && plan.Existing.Copy == nil {
		return nil, nil
	}
	record := plan.Candidate.Send
	if plan.Existing != nil {
		record = *plan.Existing
	}
	if plan.Target == nil {
		publish, err := plan.Copy(r.in.Basis.StreamID)
		if err != nil {
			return nil, err
		}
		return &RecoveryStep{Action: RecoverImportCopy, Project: record.Project, Key: plan.Key, Publish: &publish}, nil
	}
	rebuild := plan.Existing != nil && !plan.Join
	if rebuild {
		record.Copy = plan.Target
	}
	decision, err := DecideImport(r.in.Basis.Generation, plan.Candidate.Evidence, *plan.Target)
	if err != nil {
		return nil, err
	}
	batch, err := decision.Batch(ImportBatchInput{
		Lease: r.lease, ActivationID: plan.ActivationID, Key: plan.Key, Record: record, Join: plan.Join, Rebuild: rebuild, Reads: r.stageRead(r.copies),
	})
	if err != nil || len(batch.Ops) == 0 {
		return nil, err
	}
	return &RecoveryStep{Action: RecoverImport, Project: record.Project, Key: plan.Key, Write: &batch}, nil
}

func (r *recovery) stageCoverage(snapshot importSnapshot) (*RecoveryStep, error) {
	key, err := FormatKey(KeyInfo{Kind: KindImportCoverage, Generation: r.in.Basis.Generation, Role: r.in.Role})
	if err != nil {
		return nil, err
	}
	lanes, activation := r.in.Lanes, r.activation()
	coverage := ImportCoverage{StreamID: lanes.Boundary.StreamID, First: lanes.First, Upper: lanes.Boundary.Sequence, StagedBy: activation}
	for _, held := range snapshot.coverage {
		old := held.coverage
		if (old.StagedBy == "" || old.StagedBy == activation) && old.StreamID == coverage.StreamID && coverage.First <= old.Upper+1 {
			coverage.First = min(coverage.First, old.First)
		}
	}
	value, err := EncodeImportCoverage(key, coverage)
	if err != nil || sameStageValue(snapshot, key, value) {
		return nil, err
	}
	guard, err := importLeaseGuard(r.lease, activation)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteMoveImport}, guard, importWriteAt(snapshot, key, value))
	return &RecoveryStep{Action: RecoverCoverage, Write: &batch}, nil
}

func (r *recovery) commitImport() (*RecoveryStep, error) {
	read := r.stageRead(r.in.Copies)
	if unread := unreadPredecessor(read); unread != 0 {
		return &RecoveryStep{Action: RecoverSequence, Sequence: unread}, nil
	}
	stages, err := ImportCommitOps(r.lease, r.activation(), r.stageRead(r.copies))
	if err != nil {
		return nil, err
	}
	watermark, err := ImportSweepWatermark(read)
	if err != nil {
		return nil, err
	}
	b, lanes := r.in.Basis, r.in.Lanes
	action := RecoverLease
	active := &Active{Pair: FirstPair(b.Generation, false), Side: SideListener, LegacyConservative: true, Projects: map[string]ProjectState{}}
	if held := r.lease.Authority(); held != nil {
		action, active = RecoverCommit, held.clone()
	}
	for _, c := range r.in.Copies {
		if project, ok := copyProjectOf(r.in.Role, c); ok {
			if _, held := active.Projects[project]; !held {
				active.Projects[project] = ProjectState{StreamID: b.StreamID}
			}
		}
	}
	active.PendingImport = &ImportDescriptor{ActivationID: r.activation(), Boundary: lanes.Boundary, LegacyBase: lanes.LegacyBase, ScanID: lanes.ScanID, Recovery: r.ref()}
	if watermark.Sequence > active.SweepWatermarkFor(watermark.StreamID) {
		active.SweepWatermark = &watermark
	}
	value, err := EncodeLease(r.lease.with(active))
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, append([]KeyOp{UpdateOp(r.lease.Key, value, r.lease.Revision)}, stages...)...)
	return &RecoveryStep{Action: action, Write: &batch}, nil
}

func unreadPredecessor(read ImportStageRead) uint64 {
	for _, c := range read.Copies {
		predecessor, ok := native.ParseSequence(headerValue(c.Headers, native.HeaderRolePredecessor))
		if !ok || predecessor == 0 {
			continue
		}
		if !slices.ContainsFunc(read.Copies, func(p MailboxCopy) bool { return p.StreamID == c.StreamID && p.Sequence == predecessor }) &&
			!slices.ContainsFunc(read.Sequences, func(p SequenceRead) bool { return p.StreamID == c.StreamID && p.Sequence == predecessor }) {
			return predecessor
		}
	}
	return 0
}

func (r *recovery) markCommit() (*RecoveryStep, error) {
	log, activation := r.in.Fence, r.pendingImport()
	if log.Find(TurnCommit, activation) != nil {
		return nil, nil
	}
	fence := log.Find(TurnFence, r.activation())
	if slices.ContainsFunc(log.Messages, func(m StoredTurn) bool { return m.Sequence > fence.Sequence && m.Kind != TurnCommit }) {
		return nil, ErrLeaseLost
	}
	mark, err := RoleTurnWrite(log.Subject, RoleTurn{Kind: TurnCommit, ActivationID: activation}, log.Last().Sequence)
	return &RecoveryStep{Action: RecoverMark, Publish: &mark}, err
}

// markLast stores the recovery's own commit mark where none is the last message on the role's fence subject,
// so that the old path stays closed also after a later loss of the lease.
func (r *recovery) markLast() (*RecoveryStep, error) {
	last := r.in.Fence.Last()
	if last.Message != nil && last.Message.Kind == TurnCommit {
		return nil, nil
	}
	mark, err := RoleTurnWrite(r.in.Fence.Subject, RoleTurn{Kind: TurnCommit, Generation: r.in.Basis.Generation}, last.Sequence)
	return &RecoveryStep{Action: RecoverMark, Publish: &mark}, err
}

func (r *recovery) applyStaged(owed StagedDecision) (*RecoveryStep, error) {
	key := owed.Action.Key
	record, err := DecodeAdmissionRecord(key, owed.Action.Value)
	if err != nil {
		return nil, err
	}
	apply := MoveApply{Lease: r.lease, Stage: KeyRead{Entry: owed.Stage, Found: true}}
	if record.Send == nil {
		write, err := ApplyMoveControl(key, owed.Action, apply)
		return &RecoveryStep{Action: RecoverAction, Key: key, Write: write}, err
	}
	read := r.actionRead(key)
	if read == nil {
		return &RecoveryStep{Action: RecoverActionRead, Project: record.Send.Project, Key: key}, nil
	}
	if step, err := r.createForward(); err != nil || step != nil {
		return step, err
	}
	apply.Holder, apply.Forward = read.Holder, r.forward
	write, err := ApplyMoveSend(key, owed.Action, apply)
	return &RecoveryStep{Action: RecoverAction, Project: record.Send.Project, Key: key, Write: write}, err
}

func (r *recovery) decideActions() (*RecoveryStep, error) {
	for _, record := range r.latest() {
		if !openAction(record.send) {
			continue
		}
		read := r.actionRead(record.key)
		if read == nil {
			return &RecoveryStep{Action: RecoverActionRead, Project: record.send.Project, Key: record.key}, nil
		}
		if step, err := r.createForward(); err != nil || step != nil {
			return step, err
		}
		authority := &RecoveryMoveAuthority{Lease: r.lease, Fence: r.in.Fence, Boundary: r.in.Lanes.Boundary}
		decision, err := DecideMoveSend(MoveInput{ActivationID: r.activation(), Scan: r.in.Lanes.Scan, Recovery: authority}, record.send, read.Evidence)
		if err != nil {
			return nil, err
		}
		write, err := applyMoveSend(record.key, record.revision, record.send, decision, read.Holder, r.forward)
		return &RecoveryStep{Action: RecoverAction, Project: record.send.Project, Key: record.key, Write: write}, err
	}
	return nil, nil
}

func (r *recovery) actionRead(key string) *RecoveryActionRead {
	holder, pair := r.active().Holder, r.active().Pair
	for _, read := range r.in.Actions {
		if read.Key == key && (holder == nil && read.Holder == nil || holder != nil && read.Holder != nil && read.Holder.Session == holder.Session && read.Holder.Pair == pair) {
			return &read
		}
	}
	return nil
}

func (r *recovery) completeImport() (*RecoveryStep, error) {
	activation, reads := r.pendingImport(), r.stageRead(r.in.Copies)
	completion, err := DecideImportCompletion(r.lease, activation, reads, r.in.Now)
	switch {
	case err != nil:
		return nil, err
	case completion.Apply != nil:
		return r.applyStaged(*completion.Apply)
	case completion.Retire == nil:
		return &RecoveryStep{Action: RecoverImportCompletion, Write: completion.Write}, nil
	}
	original := completion.Retire
	write, err := DecideRetirement(RetirementRequest{
		Key: original.Entry.Key, Record: AdmissionRecord{Send: &original.Record}, Revision: original.Entry.Revision, Lease: r.lease,
		Group: original.Group, Target: original.Group.Target, ActivationID: activation, Reads: reads,
	})
	return &RecoveryStep{Action: RecoverRetire, Project: original.Record.Project, Key: original.Entry.Key, Write: write}, err
}

func (r *recovery) expireImports() (*RecoveryStep, error) {
	for _, record := range r.latest() {
		s := record.send
		if s.Anchor == nil || s.StagedBy != "" || s.State != SendStored || s.Decision != nil || r.in.Now.Before(s.Anchor.StoredAt.Add(CopyWindow)) ||
			r.setApart(s.Copy) || CopyDecided(r.active().Projects[s.Project], s.Copy.Sequence) {
			continue
		}
		s.Decision = &SendDecision{Reason: NoticeExpired, Nonce: newNonce(), ReadState: ReadUnknown, Owed: true}
		return r.write(RecoverDecision, record, s)
	}
	return nil, nil
}
