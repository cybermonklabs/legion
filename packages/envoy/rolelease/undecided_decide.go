package rolelease

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNotServing refuses the decision of a marked role where the generation object and the stamp do not both
// say that the same generation serves. A recovery decides the role then.
var ErrNotServing = errors.New("rolelease: the generation does not serve")

const (
	unreadOfRole  = 16
	unreadOfStack = 256
)

// UndecidedInput is what the decision of a role with an undecided mark reads while its generation serves.
// Object is the leader's copy of the generation object, which the caller reads again directly before it
// applies the step's write: where it changed, the step is dropped. History is the mailbox stream's identity
// with its recovery records. Reads is the evidence of a recovery, by the same rules, but for Basis and Pin,
// which stay zero: no recovery runs. Mailbox was read before Copies, and so before any marker that a step of
// this decision stores.
type UndecidedInput struct {
	Object  GenerationCopy
	History StreamHistory
	Reads   RecoveryInput
}

type servingHold struct {
	history StreamHistory
	stamp   Entry
}

// DecideUndecided decides the next step of a role that a recovery marked Undecided, as DecideRecovery would
// have decided it had it read every message. The caller applies the step, reads again and decides again until
// Ready. The role is then decided where the lease read holds no mark, and waits for a later read where it does.
//
// No stamp says moving any more, so each write to the lease bucket rests on the revision of the role's own
// lease key: of two replicas that decide the role one writes, and a helper from before the decision writes
// nothing. The mark falls last. A proved role that has no lease gets one under the mark, and its commit mark
// is on the fence subject before the mark is cleared; of a role that nothing proves the fence is released
// before the bare mark is deleted. So a crash leaves the role closed, never open on both paths.
//
// The mark is cleared only where no message of either stream that the role needs is left unread: each copy of
// the mailbox is readable or has a record of its own, and the look at the old lanes, where a staged copy or an
// imported one that no record names needs it, met none. Where another such message stands, the mark moves to
// it and keeps its possible loss. While the mark stands, each readable copy that is due and that no position,
// floor or decision covers is ended by itself. The decision imports no original.
//
// A coordinate from before a recovery of the mailbox stream says nothing above the lowest end that a recovery
// left. What the role's own copies now show lies at or above it, and nobody stored one while it was closed.
func DecideUndecided(in UndecidedInput) (RecoveryStep, error) {
	reads := in.Reads
	switch {
	case !reads.Read:
		return RecoveryStep{Action: RecoverStages}, nil
	case reads.Basis != (RecoveryBasis{}) || reads.Pin != (RecoveryPin{}):
		return RecoveryStep{}, fmt.Errorf("%w: a decision while the generation serves has no recovery's basis or pin", ErrInvalidRequest)
	case in.Object.Body.State != GenerationServing:
		return RecoveryStep{}, fmt.Errorf("%w: the generation object is %s", ErrNotServing, in.Object.Body.State)
	case in.History.StreamID != reads.Mailbox.StreamID:
		return RecoveryStep{}, fmt.Errorf("%w: the history is of stream %q, and the mailbox read of %q", ErrIncompleteEvidence, in.History.StreamID, reads.Mailbox.StreamID)
	}
	generation := in.Object.Body.Generation
	lease, err := reads.roleLease(generation)
	if err != nil {
		return RecoveryStep{}, err
	}
	if err := reads.Keys.whole(RecoveryFilters(generation, reads.Role)...); err != nil {
		return RecoveryStep{}, err
	}
	if err := reads.listsLease(lease); err != nil {
		return RecoveryStep{}, err
	}
	stamp := reads.Keys.live(StampKey)
	if stamp == nil {
		return RecoveryStep{}, fmt.Errorf("%w: the listing holds no stamp", ErrReadBehind)
	}
	served, err := DecodeStamp(StampKey, stamp.Value)
	switch {
	case err != nil:
		return RecoveryStep{}, err
	case served.State != GenerationServing || !sameStamp(in.Object, served):
		return RecoveryStep{}, fmt.Errorf("%w: the stamp is %s, and the object is of generation %d", ErrNotServing, served, generation)
	case served.Streams.Mailbox != reads.Mailbox.StreamID:
		return RecoveryStep{}, fmt.Errorf("%w: the generation serves over %q, and the mailbox read is of %q", ErrStreamReplaced, served.Streams.Mailbox, reads.Mailbox.StreamID)
	}
	b := RecoveryBasis{
		Generation: served.Generation, RecoveryID: in.Object.Body.RecoveryID, LeaseStreamID: served.Streams.Lease, StreamID: reads.Mailbox.StreamID,
		Tail: reads.Mailbox.Sequence, Start: reads.Now.UTC(),
	}
	ref := storedRecovery(lease.Lease)
	b.Lossy = lease.Lease.Undecided != nil && lease.Lease.Undecided.PossibleLoss || b.names(ref) && !ref.Kept
	if len(in.History.Recoveries) > 0 {
		b.Tail = slices.MinFunc(in.History.Recoveries, func(x, y StreamRecovery) int { return cmp.Compare(x.RestoredThrough, y.RestoredThrough) }).RestoredThrough
		for _, c := range roleCopies(reads.Role, b, reads.Copies) {
			if _, ok := copyProjectOf(reads.Role, c); ok {
				b.Tail = max(b.Tail, c.Sequence)
			}
		}
	}
	reads.Basis = b
	r, err := newRecovery(reads, lease)
	if err != nil {
		return RecoveryStep{}, err
	}
	r.serving = &servingHold{history: in.History, stamp: *stamp}
	return r.decide(r.holdLease)
}

func (r *recovery) servingOrder(ordinary []func() (*RecoveryStep, error)) ([]func() (*RecoveryStep, error), error) {
	first := []func() (*RecoveryStep, error){r.checkActivation, r.readFence, r.clampLease, r.closeOverBadCopies}
	switch {
	case r.lease.Lease.Undecided == nil:
		return nil, nil
	case r.lease.State == RecordUndecided:
		return append(first, r.lookAtLanes, r.keepNoLease, r.giveLease), nil
	case r.pendingImport() != "":
		return append(first, r.fenceRole, r.markCommit, r.completeImport), nil
	}
	return slices.Concat(first, []func() (*RecoveryStep, error){r.lookAtLanes}, ordinary, []func() (*RecoveryStep, error){r.decideActions, r.markLast, r.openRole}), nil
}

func (r *recovery) holdLease(step *RecoveryStep) (RecoveryStep, error) {
	if step.Write == nil || step.Write.Bucket != LeaseBucket || slices.ContainsFunc(step.Write.Ops, func(op KeyOp) bool { return op.Key == r.lease.Key }) {
		return *step, nil
	}
	value, err := EncodeLease(r.lease.Lease)
	if err != nil {
		return RecoveryStep{}, err
	}
	batch := *step.Write
	batch.Ops = append(slices.Clone(batch.Ops), UpdateOp(r.lease.Key, value, r.lease.Revision))
	if len(batch.Ops) > MaxBatchOps {
		return RecoveryStep{}, fmt.Errorf("%w: the step %s needs %d", ErrBatchTooLarge, step.Action, len(batch.Ops))
	}
	step.Write = &batch
	return *step, nil
}

// clampLease moves the positions of a lease that still counts in an earlier identity of the mailbox stream
// onto the present one, each clamped to the lowest end that a recovery since then left.
func (r *recovery) clampLease() (*RecoveryStep, error) {
	a := r.active()
	if a == nil {
		return nil, nil
	}
	basis, stale := r.in.Basis, false
	for _, state := range a.Projects {
		end, recovered, err := r.serving.history.LowestEnd(state.StreamID)
		if err != nil {
			return nil, err
		}
		if recovered && (!stale || end < basis.Tail) {
			basis.Tail, stale = end, true
		}
	}
	if !stale {
		return nil, nil
	}
	value, err := EncodeLease(r.lease.Lease)
	if err == nil {
		value, err = reconcileLease(r.lease.Key, value, basis, r.in.Copies)
	}
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteUndecided}, UpdateOp(r.lease.Key, value, r.lease.Revision))
	return &RecoveryStep{Action: RecoverClamp, Write: &batch}, nil
}

func (r *recovery) readCopies() error {
	records, err := ReadCopyRecords(r.in.Basis.Generation, r.in.Role, r.in.Keys)
	if err != nil {
		return err
	}
	r.own = records
	for _, e := range r.in.Keys.Entries {
		if info, err := ParseKey(e.Key); err != nil || e.Deleted || info.Kind != KindCopyRecord || info.Generation != r.in.Basis.Generation {
			continue
		}
		record, err := DecodeCopyRecord(e.Key, e.Value)
		if err != nil {
			return err
		}
		if record.State == CopyUnread {
			r.unread++
		}
	}
	for _, c := range r.in.Copies {
		if rest, ok := strings.CutPrefix(c.Subject, native.RoleMailboxPrefix); ok {
			if project, role, ok := strings.Cut(rest, "."); !ok || project == "" || role == "" || strings.Contains(role, ".") {
				return &RecoveryRefusal{Sequence: c.Sequence, Err: fmt.Errorf("the subject %q names no role", c.Subject)}
			}
		}
	}
	for _, c := range roleCopies(r.in.Role, r.in.Basis, r.in.Copies) {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok {
			r.copies = append(r.copies, c)
			continue
		}
		held, err := r.own.Of(c)
		if err != nil {
			return err
		}
		if held != nil {
			r.apart = append(r.apart, c)
		} else if _, _, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c); err != nil {
			r.bad = append(r.bad, c)
		} else {
			r.copies = append(r.copies, c)
		}
	}
	return nil
}

func (r *recovery) setApart(at *StoredCopy) bool {
	return at != nil && slices.ContainsFunc(r.apart, func(c MailboxCopy) bool {
		return c.Sequence == at.Sequence && (at.StoredAt.IsZero() || c.StoredAt.Equal(at.StoredAt))
	})
}

func (r *recovery) writeCopyRecord(record CopyRecord) (*RecoveryStep, error) {
	op, kind, err := CopyRecordWrite(r.own, record)
	if err != nil {
		return nil, err
	}
	ops := []KeyOp{op}
	if r.serving != nil && record.State == CopyUnread {
		ops = append(ops, UpdateOp(StampKey, r.serving.stamp.Value, r.serving.stamp.Revision))
	}
	batch := NewBatch(LeaseBucket, []WriteKind{kind}, ops...)
	return &RecoveryStep{Action: RecoverCopyRecord, Write: &batch}, nil
}

// renewCopyRecords writes the records of an earlier generation again for the copies that a restored mailbox
// still holds, under the stream's present identity and with the same nonces: without them a position could
// pass a copy whose sender was never told. A told copy whose own marker the restore took owes it again.
func (r *recovery) renewCopyRecords() (*RecoveryStep, error) {
	older, from := map[uint64]CopyRecord{}, map[uint64]uint64{}
	for _, e := range r.in.Keys.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		if e.Deleted || info.Kind != KindCopyRecord || info.Role != r.in.Role || info.Generation >= r.in.Basis.Generation || info.Generation < from[info.Sequence] {
			continue
		}
		record, err := DecodeCopyRecord(e.Key, e.Value)
		if err != nil {
			return nil, err
		}
		older[info.Sequence], from[info.Sequence] = record, info.Generation
	}
	for _, c := range slices.Concat(r.bad, r.copies) {
		record, ok := older[c.Sequence]
		if !ok || isMarker(c) || !record.StoredAt.Equal(c.StoredAt) {
			continue
		}
		record.StreamID = c.StreamID
		if end := record.EndedBy; end != nil {
			marker := slices.IndexFunc(r.in.Copies, func(m MailboxCopy) bool {
				gap, ok := gapOf(m, c.Digest.String())
				return ok && m.Subject == c.Subject && gap.covers == c.Sequence && (end.Stream != native.MailboxStream || end.Sequence == m.Sequence)
			})
			switch {
			case marker < 0:
				record.State, record.EndedBy = CopyPending, nil
			case end.Stream == native.MailboxStream:
				record.EndedBy = &DebtEnd{Stream: end.Stream, StreamID: c.StreamID, Sequence: end.Sequence}
			}
		}
		return r.writeCopyRecord(record)
	}
	return nil, nil
}

func (r *recovery) closeOverBadCopies() (*RecoveryStep, error) {
	if len(r.bad) == 0 {
		return nil, nil
	}
	held, err := r.own.All()
	if err != nil {
		return nil, err
	}
	unread := 0
	for _, record := range held {
		if record.State == CopyUnread {
			unread++
		}
	}
	for _, c := range r.bad {
		if unread < unreadOfRole && r.unread < unreadOfStack && !r.in.Now.Before(c.StoredAt.Add(ExpiryWindow)) {
			return r.writeCopyRecord(CopyRecord{State: CopyUnread, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt.UTC(), Nonce: newNonce()})
		}
	}
	return r.closeRole(StreamPosition{StreamID: r.bad[0].StreamID, Sequence: r.bad[0].Sequence})
}

func (r *recovery) closeOverBadLanes() (*RecoveryStep, error) {
	unread := r.in.Lanes.Unreadable
	if len(unread) == 0 || !r.needsLook() {
		return nil, nil
	}
	return r.closeRole(slices.MinFunc(unread, func(a, b StreamPosition) int { return cmp.Compare(a.Sequence, b.Sequence) }))
}

func (r *recovery) closeRole(at StreamPosition) (*RecoveryStep, error) {
	mark, held := Undecided{StreamID: at.StreamID, Sequence: at.Sequence, PossibleLoss: r.in.Basis.Lossy}, r.lease.Lease.Undecided
	if held != nil {
		mark.PossibleLoss = mark.PossibleLoss || held.PossibleLoss
	}
	if held != nil && *held == mark {
		if r.serving != nil {
			if step, err := r.expireDueCopies(); err != nil || step != nil {
				return step, err
			}
		}
		return &RecoveryStep{Action: RecoverReady}, nil
	}
	kinds := []WriteKind{WriteUndecided}
	if r.lease.State == RecordGuarded {
		kinds = append(kinds, WriteRecoveryGuard)
	}
	value, err := EncodeLease(Lease{Generation: r.in.Basis.Generation, Role: r.in.Role, Active: r.active(), Undecided: &mark})
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, kinds, UpdateOp(r.lease.Key, value, r.lease.Revision))
	return &RecoveryStep{Action: RecoverUndecided, Write: &batch}, nil
}

// guardAgain takes a bare mark that an earlier generation left and that nothing unreadable supports any more
// back into a guard, under which the recovery decides the role. The guard keeps the mark's possible loss.
func (r *recovery) guardAgain() (*RecoveryStep, error) {
	return r.writeGuard(func(key string, value []byte) KeyOp { return UpdateOp(key, value, r.lease.Revision) }, r.ref())
}

func (r *recovery) needsLook() bool {
	if r.leftStages || slices.ContainsFunc(r.copies, func(c MailboxCopy) bool { return r.disposed[c.Sequence] }) {
		return true
	}
	return slices.ContainsFunc(r.copies, func(c MailboxCopy) bool {
		project, ok := copyProjectOf(r.in.Role, c)
		if _, stored, _ := native.ParseRoleCopyMsgID(c.MsgID); !ok || stored != "" && stored == r.activation() {
			return false
		}
		if r.active() != nil && (r.named(c, false) || importPassed(r.lease, project, c.Sequence)) {
			return false
		}
		_, record, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c)
		return err == nil && record.Anchor != nil
	})
}

func (r *recovery) lookAtLanes() (*RecoveryStep, error) {
	if !r.needsLook() && !slices.ContainsFunc(r.latest(), func(record recoveredRecord) bool { return openAction(record.send) }) {
		return nil, nil
	}
	for _, decide := range []func() (*RecoveryStep, error){r.fenceRole, r.readLanes, r.closeOverBadLanes} {
		if step, err := decide(); err != nil || step != nil {
			return step, err
		}
	}
	if r.active() == nil {
		return nil, nil
	}
	return r.disposeStages()
}

// expireDueCopies ends each due copy of a role without a lease that serves by itself, in stored order, through
// a record of its own: no floor and no position moves for it. Of a role whose lease the mark closes, a copy
// that a position, a floor, a descriptor or a decision covers owes nothing here.
func (r *recovery) expireDueCopies() (*RecoveryStep, error) {
	copies := slices.Concat(r.copies, r.apart)
	slices.SortFunc(copies, func(a, b MailboxCopy) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for _, c := range copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok {
			continue
		}
		held, err := r.own.Of(c)
		if err != nil {
			return nil, err
		}
		key, send, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c)
		if err != nil || held != nil && held.State != CopyPending {
			continue
		}
		if at := slices.IndexFunc(r.records, func(record recoveredRecord) bool {
			return record.generation == r.in.Basis.Generation && record.send.Copy != nil && record.send.Copy.Sequence == c.Sequence && record.send.PublicationID == c.PublicationID
		}); at >= 0 {
			key, send = r.records[at].key, r.records[at].send
		} else if send.Anchor != nil {
			continue
		}
		if held == nil && (r.in.Now.Before(ExpiryDeadline(c, &send)) || send.State == SendSettled && send.Decision == nil ||
			r.active() != nil && (send.Decision != nil || CopyDecided(r.active().Projects[project], c.Sequence))) {
			continue
		}
		if r.in.CopyExpiry == nil {
			return nil, fmt.Errorf("%w: the due copy at %d has no decision of its expiry", ErrInvalidRequest, c.Sequence)
		}
		step, err := r.in.CopyExpiry(CopyExpiryInput{
			Lease: r.lease, Records: r.own, Copy: c, Mailbox: r.in.Mailbox, Send: r.keyRead(key), Now: r.in.Now,
			Copies:  slices.DeleteFunc(slices.Clone(r.in.Copies), func(other MailboxCopy) bool { return other.Subject != c.Subject || other.StreamID != c.StreamID }),
			Notices: NoticeRead{Read: r.in.Read, History: r.in.NoticeHistory, Sent: r.in.Notices},
		})
		switch {
		case err != nil:
			return nil, err
		case step.Write != nil:
			return &RecoveryStep{Action: RecoverCopyRecord, Project: project, Key: key, Write: step.Write}, nil
		case step.Publish != nil && step.Publish.Kind == WriteSenderNotice:
			return &RecoveryStep{Action: RecoverCopyNotice, Project: project, Key: key, Publish: step.Publish}, nil
		case step.Publish != nil:
			return &RecoveryStep{Action: RecoverCopyMarker, Project: project, Key: key, Publish: step.Publish}, nil
		case !step.Told:
			return nil, fmt.Errorf("%w: the expiry of the copy at %d gives no step and no end", ErrRecordState, c.Sequence)
		}
	}
	return nil, nil
}

func (r *recovery) keyRead(key string) LeaseRead {
	if entry := r.in.Keys.live(key); entry != nil {
		return LeaseRead{Key: key, Found: true, Entry: *entry}
	}
	return LeaseRead{Key: key, Absent: true, UpTo: r.in.Keys.LastSequence}
}

// keepStageDebt keeps the debts of staged copies under the role's guard. A bare mark is no guard, so the
// debt is decided under one that is not stored, and its batch rests on the mark's own revision.
func (r *recovery) keepStageDebt() (*RecoveryStep, error) {
	lease := r.lease
	if lease.State == RecordUndecided {
		lease.State, lease.Lease = RecordGuarded, Lease{Generation: r.in.Basis.Generation, Role: r.in.Role, Activating: &Activating{
			ActivationID: r.in.Activation, Phase: PhaseGuard, GuardedAt: RecordTime(r.in.Now), Recovery: r.ref(),
		}}
	}
	debt, err := DecideStageDebt(lease, r.activation(), r.stageRead(r.copies), r.in.Lanes.LostNothingSince, r.in.Now)
	if err != nil || debt == nil {
		return nil, err
	}
	if r.lease.State == RecordUndecided {
		debt.Ops = slices.DeleteFunc(debt.Ops, func(op KeyOp) bool { return op.Key == r.lease.Key })
	}
	return &RecoveryStep{Action: RecoverStageDebt, Write: debt}, nil
}

// releaseRole opens the old path of a role that nothing proves: first the release on its fence subject, then,
// once that is read there, the delete of the bare mark.
func (r *recovery) releaseRole() (*RecoveryStep, error) {
	release, err := releaseFence(r.in.Fence)
	if err != nil || release != nil {
		return &RecoveryStep{Action: RecoverRelease, Publish: release}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteUndecided}, DeleteOp(r.lease.Key, r.lease.Revision))
	return &RecoveryStep{Action: RecoverOpen, Write: &batch}, nil
}

// releaseFence describes the release of the last fence or unknown mark on log, nil where none stands or one
// is released already. A last-hour turn and its own release can lie above what it releases, so it is
// conditioned on the subject's last sequence and not on that one.
func releaseFence(log FenceLog) (*Publish, error) {
	for _, m := range slices.Backward(log.Messages) {
		if m.Kind != TurnFence && m.Kind != TurnUnknown {
			continue
		}
		if slices.ContainsFunc(log.Messages, func(after StoredTurn) bool { return after.Kind == TurnRelease && after.Releases == m.Sequence }) {
			return nil, nil
		}
		release, err := RoleTurnWrite(log.Subject, RoleTurn{Kind: TurnRelease, Writer: "role-service", Releases: m.Sequence}, m.Sequence)
		if err != nil {
			return nil, err
		}
		release = release.WithExpectedLastSubjectSequence(log.Last().Sequence)
		return &release, nil
	}
	return nil, nil
}

// giveLease gives a proved role its lease under the mark that closes it: vacant, or with the holder that a
// suspend record keeps.
func (r *recovery) giveLease() (*RecoveryStep, error) {
	read := r.stageRead(r.in.Copies)
	if unread := unreadPredecessor(read); unread != 0 {
		return &RecoveryStep{Action: RecoverSequence, Sequence: unread}, nil
	}
	watermark, err := ImportSweepWatermark(read)
	if err != nil {
		return nil, err
	}
	b := r.in.Basis
	active := &Active{Pair: FirstPair(b.Generation, false), Side: SideListener, LegacyConservative: true, Recovered: r.ref(), Projects: map[string]ProjectState{}}
	for _, project := range r.recoveredProjects() {
		active.Projects[project] = ProjectState{StreamID: b.StreamID}
	}
	if watermark.Sequence > 0 {
		active.SweepWatermark = &watermark
	}
	after, err := r.holderAfterLoss(nil)
	if err != nil {
		return nil, err
	}
	if step, err := r.keepInRecords(after); err != nil || step != nil {
		return step, err
	}
	if after.Holder != nil {
		active.Holder, active.Pair = after.Holder, FirstPair(b.Generation, true)
	}
	write, err := r.lease.write(WriteUndecided, r.lease.with(active))
	return &RecoveryStep{Action: RecoverLease, Write: write}, err
}

func (r *recovery) openRole() (*RecoveryStep, error) {
	if r.lease.Lease.Undecided == nil {
		return nil, nil
	}
	write, err := r.lease.write(WriteUndecided, Lease{Generation: r.in.Basis.Generation, Role: r.in.Role, Active: r.active()})
	return &RecoveryStep{Action: RecoverOpen, Write: write}, err
}

// restoreHolder gives a lease of the recovery the holder that the suspend records keep, compared by the pair
// that the source generation's lease held before the move wrote its own into it. The lease comes first: a
// record that says lost no longer tells that its session held the role.
func (r *recovery) restoreHolder() (*RecoveryStep, error) {
	if _, read := (SuspendEvidence{Records: r.in.Suspended}).names(r.in.Role); !read {
		return &RecoveryStep{Action: RecoverSuspendRead}, nil
	}
	source, err := r.sourceLease()
	if err != nil {
		return nil, err
	}
	after, err := r.holderAfterLoss(source)
	if err != nil || !after.Proved && len(after.Lost) == 0 {
		return nil, err
	}
	held, next := r.active(), r.active().clone()
	next.Holder, next.Pair = after.Holder, FirstPair(r.in.Basis.Generation, after.Holder != nil)
	if held.Holder == nil || next.Holder == nil || held.Holder.Session != next.Holder.Session || held.Holder.ClientInstanceID != next.Holder.ClientInstanceID {
		for project, state := range next.Projects {
			state.Owner = nil
			next.Projects[project] = state
		}
	}
	before, err := EncodeLease(r.lease.Lease)
	if err != nil {
		return nil, err
	}
	write, err := r.lease.write(WriteRecoveryGuard, r.lease.with(next))
	if err != nil || !bytes.Equal(write.Ops[0].Value, before) {
		return &RecoveryStep{Action: RecoverHolder, Write: write}, err
	}
	return r.keepInRecords(after)
}

func (r *recovery) sourceLease() (*Active, error) {
	var from uint64
	for _, e := range r.in.Keys.Entries {
		if info, err := ParseKey(e.Key); err == nil && !e.Deleted && info.Kind == KindComplete && info.Generation < r.in.Basis.Generation {
			from = max(from, info.Generation)
		}
	}
	if from == 0 {
		return nil, nil
	}
	key, err := LeaseKey(from, r.in.Role)
	if err != nil {
		return nil, err
	}
	entry := r.in.Keys.live(key)
	if entry == nil {
		return nil, nil
	}
	lease, err := DecodeLease(key, entry.Value)
	return lease.Active, err
}

func (r *recovery) holderAfterLoss(restored *Active) (HolderAfterLoss, error) {
	records, err := r.in.Suspended.All()
	switch {
	case err != nil || len(records) == 0:
		return HolderAfterLoss{}, err
	case r.in.HolderAfterLoss == nil:
		return HolderAfterLoss{}, fmt.Errorf("%w: the suspend records have no decision of the holder", ErrInvalidRequest)
	}
	return r.in.HolderAfterLoss(HolderAfterLossInput{Role: r.in.Role, Restored: restored, Records: r.in.Suspended})
}

func (r *recovery) keepInRecords(after HolderAfterLoss) (*RecoveryStep, error) {
	records, err := r.in.Suspended.All()
	if err != nil {
		return nil, err
	}
	for _, held := range records {
		next, changed := held.SuspendRecord, false
		if slices.Contains(after.Lost, held.Session) && held.State != SuspendLost {
			next.State, changed = SuspendLost, true
		}
		if after.Holder != nil && after.Holder.Session == held.Session {
			changed = next.setPair(r.in.Role, FirstPair(r.in.Basis.Generation, true)) || changed
		}
		if !changed {
			continue
		}
		value, err := EncodeSuspendRecord(held.Key, next)
		if err != nil {
			return nil, err
		}
		batch := NewBatch(SuccessionBucket, []WriteKind{WriteSuspendRecord}, UpdateOp(held.Key, value, held.Revision))
		return &RecoveryStep{Action: RecoverSuspendRecord, Key: held.Key, Write: &batch}, nil
	}
	return nil, nil
}

func (r *SuspendRecord) setPair(role string, pair Pair) bool {
	changed := false
	set := func(form SuspendForm) SuspendForm {
		form.Roles = slices.Clone(form.Roles)
		for n, held := range form.Roles {
			if held.Role == role && held.Pair != pair {
				form.Roles[n].Pair, changed = pair, true
			}
		}
		return form
	}
	r.Form = set(r.Form)
	if r.Last != nil {
		last := set(*r.Last)
		r.Last = &last
	}
	return changed
}

// NoticeRead is the leader's whole read of the sender notices on the notification stream, with that stream's
// identity and recovery records.
type NoticeRead struct {
	Read    bool
	History StreamHistory
	Sent    []SentNotice
}

// CopyExpiryInput is what the expiry of one readable copy by itself is decided from.
type CopyExpiryInput struct {
	Lease   RoleRecord
	Records CopyRecords
	Copy    MailboxCopy
	Mailbox StreamPosition
	Copies  []MailboxCopy
	Send    LeaseRead
	Notices NoticeRead
	Now     time.Time
}

// CopyExpiryStep is one step of such an expiry: a write, a message or, with neither, its end.
type CopyExpiryStep struct {
	Write   *Batch
	Publish *Publish
	Told    bool
}

// HolderAfterLossInput is what a role's holder after a loss of the leases is decided from: the lease that the
// source generation held, nil for none, and the suspend records.
type HolderAfterLossInput struct {
	Role     string
	Restored *Active
	Records  SuspendRecords
}

// HolderAfterLoss is that holder, nil for a vacant lease, with the pair that the stores held it under. Proved
// says that the last complete form of a record names the role, and Lost are the sessions whose record is lost.
type HolderAfterLoss struct {
	Proved bool
	Holder *Holder
	Pair   Pair
	Lost   []string
}
