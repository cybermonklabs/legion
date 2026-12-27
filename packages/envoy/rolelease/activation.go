package rolelease

import (
	"errors"
	"fmt"
	"time"
)

// ActivationWindow is the one deadline of every move, first-use or cohort: the Activating value
// that a prepare creates cannot commit at or after its prepare's time plus this window. Its
// passage requests the move's abort; it grants and deletes nothing by itself.
const ActivationWindow = 30 * time.Second

// The refusals of the activation decisions. None of them writes or grants anything.
var (
	ErrNotMover               = errors.New("rolelease: the mover is neither the operator's cut nor the role service's first-use move")
	ErrConflictingPreparation = errors.New("rolelease: another move holds the role")
	ErrRoleLeased             = errors.New("rolelease: the role holds an Active lease")
	ErrActivationMismatch     = errors.New("rolelease: the lease holds no Activating value of this move")
	ErrNotQuiesced            = errors.New("rolelease: the move is prepared, not quiesced")
	ErrIncompleteEvidence     = errors.New("rolelease: the quiesced evidence is incomplete")
	ErrDeadlinePassed         = errors.New("rolelease: the move's Activating deadline has passed")
)

// KeyRead is one leader read of a key: its version, with Found false when the key holds no value.
type KeyRead struct {
	Entry Entry
	Found bool
}

func (r KeyRead) valueUnder(key string) ([]byte, bool) {
	if r.Entry.Key != key {
		return nil, false
	}
	return r.value()
}

func (r KeyRead) value() ([]byte, bool) {
	if !r.Found || r.Entry.Deleted {
		return nil, false
	}
	return r.Entry.Value, true
}

// HeadRead is one read of a role's CONTROL head ctl.<generation>.<role>: the decoded head and its
// revision, with Found false when the key holds no value.
type HeadRead struct {
	Head     ControlHead
	Revision uint64
	Found    bool
}

// PrepareRequest is one mover's prepare of a move of Role in Generation, whose recovery id is
// RecoveryID: the move's activation id, its time, the leader reads of accounts.moved and of
// dropped.rebuilt.<generation>, the activation-aware read of the lease key and the read of the
// role's CONTROL head.
type PrepareRequest struct {
	Generation    uint64
	RecoveryID    string
	Role          string
	ActivationID  string
	Mover         Mover
	At            time.Time
	AccountsMoved KeyRead
	Rebuilt       KeyRead
	Lease         RoleRecord
	Head          HeadRead
}

// Prepared is a prepare's decision: the Activating value that holds the role, and the batch that
// creates it, nil for a matching retry, which keeps the deadline that its first prepare recorded.
type Prepared struct {
	Activating Activating
	Batch      *Batch
}

// DecidePrepare decides a prepare by either mover. The account-move gate and then the rebuild gate
// decide first, on the decoded values of their own keys, the rebuild gate's of r's generation: a read
// of any other key opens no gate. The prepare is then a conditional create of the absent
// lease key holding the prepared Activating value, with the deadline ActivationWindow after At, in
// one atomic batch with the compare-and-set of the CONTROL head that sets closed to the activation
// id. A role that another move or a recovery's guard holds, or that an undecided mark closes, with a lease
// or without one, refuses with ErrConflictingPreparation, and a leased role with ErrRoleLeased.
func DecidePrepare(r PrepareRequest) (Prepared, error) {
	if !validMover(r.Mover) {
		return Prepared{}, ErrNotMover
	}
	if err := CheckAccountMoveGate(r.AccountsMoved.valueUnder(AccountsMovedKey)); err != nil {
		return Prepared{}, err
	}
	rebuiltKey, err := FormatKey(KeyInfo{Kind: KindRebuilt, Generation: r.Generation})
	if err != nil {
		return Prepared{}, err
	}
	rebuilt, found := r.Rebuilt.valueUnder(rebuiltKey)
	if err := CheckRebuildGate(r.Generation, r.RecoveryID, rebuilt, found); err != nil {
		return Prepared{}, err
	}
	key, err := LeaseKey(r.Generation, r.Role)
	if err != nil {
		return Prepared{}, err
	}
	if r.Lease.Key != key {
		return Prepared{}, fmt.Errorf("rolelease: the prepare of %s read the record of %q", key, r.Lease.Key)
	}
	if r.Lease.Lease.Undecided != nil {
		return Prepared{}, ErrConflictingPreparation
	}
	switch r.Lease.State {
	case RecordActive:
		return Prepared{}, ErrRoleLeased
	case RecordGuarded, RecordUnleased:
		return Prepared{}, ErrConflictingPreparation
	case RecordPrepared, RecordQuiesced:
		held := *r.Lease.Lease.Activating
		if held.ActivationID != r.ActivationID || held.Mover != r.Mover {
			return Prepared{}, ErrConflictingPreparation
		}
		return Prepared{Activating: held}, nil
	case RecordAbsent:
	default:
		return Prepared{}, fmt.Errorf("rolelease: the prepare of %s read no record", key)
	}
	var head *ControlHead
	if r.Head.Found {
		head = &r.Head.Head
	}
	closed, err := PrepareControlHead(head, r.ActivationID)
	if err != nil {
		return Prepared{}, err
	}
	activating := Activating{ActivationID: r.ActivationID, Deadline: RecordTime(r.At.Add(ActivationWindow)), Mover: r.Mover, Phase: PhasePrepared}
	value, err := EncodeLease(Lease{Generation: r.Generation, Role: r.Role, Activating: &activating})
	if err != nil {
		return Prepared{}, err
	}
	op, err := headOp(r.Generation, r.Role, closed, r.Head)
	if err != nil {
		return Prepared{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteMovePrepare}, CreateOp(key, value), op)
	return Prepared{Activating: activating, Batch: &batch}, nil
}

// QuiesceRequest is a move's quiesce: the activation-aware read of its lease key, its activation
// id, the time, the quiesced evidence that the move's driver certifies and the move's scan of the old
// lanes. Drain is the drain read again after its last delete, and the listener drain's DrainAnswer is
// the revision of its head; the listener-free arm has no drain.
type QuiesceRequest struct {
	Lease        RoleRecord
	ActivationID string
	At           time.Time
	Evidence     Quiesced
	Scan         MoveScan
	Drain        DrainState
}

// DecideQuiesce decides the compare-and-set, at the revision read, that moves the move's prepared
// Activating value to quiesced with complete evidence, before its deadline. It refuses a scan that ends
// before the move's own fence, whether an action is open or not, since the old path can have written up
// to the fence. On a listener drain it refuses a drain that left an operation and a legacy base other
// than the claim reset of the drain's deletes, and writes the head that the drain read again at its
// revision, so no other write of the head stands between the read and the quiesce. The batch is nil
// for a matching retry over the same quiesced evidence.
func DecideQuiesce(r QuiesceRequest) (*Batch, error) {
	activating, err := thisMove(r.Lease, r.ActivationID)
	if err != nil {
		return nil, err
	}
	if !r.At.Before(time.Time(activating.Deadline)) {
		return nil, ErrDeadlinePassed
	}
	if err := checkQuiesced(&r.Evidence); err != nil {
		return nil, err
	}
	if err := r.Scan.covers(&r.Evidence); err != nil {
		return nil, err
	}
	if activating.Phase == PhaseQuiesced {
		if activating.Quiesced != nil && quiescedEqual(*activating.Quiesced, r.Evidence) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: the move is quiesced on other evidence", ErrActivationMismatch)
	}
	if drain := r.Evidence.ListenerDrain; drain != nil && drain.DrainAnswer != r.Drain.Head.Revision {
		return nil, fmt.Errorf("%w: the listener drain names the answer at %d, and the head read is at %d", ErrIncompleteEvidence, drain.DrainAnswer, r.Drain.Head.Revision)
	}
	drained, err := drainedHeadOps(r.Lease.Lease, r.ActivationID, &r.Evidence, r.Drain)
	if err != nil {
		return nil, err
	}
	evidence := r.Evidence
	activating.Phase, activating.Quiesced = PhaseQuiesced, &evidence
	lease := r.Lease.Lease
	lease.Activating = &activating
	value, err := EncodeLease(lease)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteMoveQuiesce}, append(drained, UpdateOp(r.Lease.Key, value, r.Lease.Revision))...)
	return &batch, nil
}

func drainedHeadOps(lease Lease, activationID string, evidence *Quiesced, drain DrainState) ([]KeyOp, error) {
	if evidence.ListenerDrain == nil {
		return nil, nil
	}
	if err := drain.empty(activationID); err != nil {
		return nil, err
	}
	if drain.Reset != evidence.LegacyBase {
		return nil, fmt.Errorf("%w: the drain names the claim reset %+v, and the move quiesces on %+v", ErrIncompleteEvidence, drain.Reset, evidence.LegacyBase)
	}
	op, err := headOp(lease.Generation, lease.Role, drain.Head.Head, drain.Head)
	if err != nil {
		return nil, err
	}
	return []KeyOp{op}, nil
}

// ClaimSnapshot is the role's claim as the move froze it: the claim key's reference at that read, and
// the holder that its value names there, nil for none and where the key is absent.
type ClaimSnapshot struct {
	Base   LegacyBase
	Holder *ClaimHolder
}

// ClaimHolder is the holder that an old claim names: its session, its process identity, empty where the
// claim names none, and the claim's pair. The old claim names no context, so the lease states
// UnknownContext.
type ClaimHolder struct {
	Session          string
	ClientInstanceID string
	Pair             Pair
}

// CommitRequest is a mover's commit: the activation-aware read of the lease key, the activation
// id, the mover, the time, the role's complete import scan with its id, the frozen claim snapshot, the
// leader read of the role's stages and mailbox, made after the move's last import and disposal, and,
// on a listener drain, the drain read again after the quiesce.
type CommitRequest struct {
	Lease        RoleRecord
	ActivationID string
	Mover        Mover
	At           time.Time
	ScanID       string
	Scan         MoveScan
	Claim        ClaimSnapshot
	Stages       ImportStageRead
	Drain        DrainState
}

// Committed is a commit's decision: the first Active lease and its compare-and-set.
type Committed struct {
	Lease Lease
	Batch Batch
}

// DecideCommit decides the one compare-and-set, at the revision read, from the move's quiesced
// Activating value to the first Active lease: the first pair of the key's generation, the frozen
// snapshot's holder, whose ClaimedAt is the commit's time, or none, the listener side under
// legacy conservatism, and the pending import descriptor that binds the activation id, boundary
// B, legacy-base reference and scan. It admits the operator's cut and the role service's
// first-use move under the same conditions: the matching activation id, quiesced state with B, the
// legacy-base reference, the fence's acknowledgement and one complete kind of quiesced evidence, the
// complete scan through that fence at least, and a deadline that has not passed. It refuses every other
// mover, a claim snapshot of another reference than the one that the move quiesced on, and a holder
// over an absent one. No result of an open legacy action blocks it, but each one that the read shows
// must have this move's staged decision, and each such decision must fit its own action
// (StageMoveDecision). On a listener drain it refuses a drain that left an operation or names another
// claim reset, and conditions on the head, as DecideQuiesce does.
//
// The batch clears the debt of each stage whose past is unknown at the revision read, so the commit
// and the loss decision of one stage have one winner (ImportCommitOps); more of them than one batch
// holds refuse the commit. A stage or copy that the move did not take refuses it until DecideDisposal
// has removed it: with no lease the copy had no effect, and under one it would be mail. The lease
// starts with the sweep watermark at the highest predecessor that a kept copy names and the stream
// lacks, so a removed copy leaves no unexplained gap.
func DecideCommit(r CommitRequest) (Committed, error) {
	if !validMover(r.Mover) {
		return Committed{}, ErrNotMover
	}
	activating, err := thisMove(r.Lease, r.ActivationID)
	if err != nil {
		return Committed{}, err
	}
	if activating.Phase != PhaseQuiesced {
		return Committed{}, ErrNotQuiesced
	}
	if !r.At.Before(time.Time(activating.Deadline)) {
		return Committed{}, ErrDeadlinePassed
	}
	q := activating.Quiesced
	if err := checkQuiesced(q); err != nil {
		return Committed{}, err
	}
	if err := r.Scan.covers(q); err != nil {
		return Committed{}, err
	}
	if r.Claim.Base != q.LegacyBase {
		return Committed{}, fmt.Errorf("%w: the claim snapshot is of %+v, and the move quiesced on %+v", ErrInvalidRequest, r.Claim.Base, q.LegacyBase)
	}
	if r.Claim.Holder != nil && q.LegacyBase.Absent {
		return Committed{}, fmt.Errorf("%w: the claim snapshot is absent at revision %d, and the commit names holder %s", ErrInvalidRequest, q.LegacyBase.Revision, r.Claim.Holder.Session)
	}
	if !isNonce(r.ScanID) {
		return Committed{}, fmt.Errorf("%w: no complete scan", ErrIncompleteEvidence)
	}
	generation, holder := r.Lease.Lease.Generation, r.Claim.Holder
	if holder != nil {
		current, err := CheckOldClaimPair(holder.Pair, generation)
		if err != nil {
			return Committed{}, fmt.Errorf("the claim snapshot's holder %s: %w", holder.Session, err)
		}
		if !current {
			holder = nil
		}
	}
	lease := Lease{Generation: generation, Role: r.Lease.Lease.Role, Active: &Active{
		Pair:               FirstPair(generation, holder != nil),
		Side:               SideListener,
		LegacyConservative: true,
		PendingImport:      &ImportDescriptor{ActivationID: activating.ActivationID, Boundary: q.Boundary, LegacyBase: q.LegacyBase, ScanID: r.ScanID},
		Projects:           map[string]ProjectState{},
	}}
	if holder != nil {
		lease.Active.Holder = &Holder{
			Session: holder.Session, ClientInstanceID: holder.ClientInstanceID, LivePushContext: UnknownContext, ClaimedAt: RecordTime(r.At),
		}
	}
	snapshot, err := readImportStages(r.Lease, r.Stages)
	if err != nil {
		return Committed{}, err
	}
	if err := snapshot.undecided(r.ActivationID); err != nil {
		return Committed{}, err
	}
	stages, err := importCommitOps(r.Lease, r.ActivationID, r.Stages, snapshot)
	if err != nil {
		return Committed{}, err
	}
	ops, err := drainedHeadOps(r.Lease.Lease, r.ActivationID, q, r.Drain)
	if err != nil {
		return Committed{}, err
	}
	if len(ops)+len(stages) >= MaxBatchOps {
		return Committed{}, fmt.Errorf("%w: %d stages owe a report", ErrBatchTooLarge, len(stages))
	}
	watermark, err := ImportSweepWatermark(r.Stages)
	if err != nil {
		return Committed{}, err
	}
	if watermark.Sequence != 0 {
		lease.Active.SweepWatermark = &watermark
	}
	value, err := EncodeLease(lease)
	if err != nil {
		return Committed{}, err
	}
	ops = append(ops, UpdateOp(r.Lease.Key, value, r.Lease.Revision))
	return Committed{Lease: lease, Batch: NewBatch(LeaseBucket, []WriteKind{WriteMoveCommit}, append(ops, stages...)...)}, nil
}

// AbortRequest is a move's abort: the activation-aware read of the lease key, the activation id,
// the read of the role's CONTROL head and the abort's time.
type AbortRequest struct {
	Lease        RoleRecord
	ActivationID string
	Head         HeadRead
	At           time.Time
}

// DecideAbort decides the abort of the move's Activating value, in either phase and at any time:
// one settling batch that deletes the value at the revision read and, by a compare-and-set of the
// CONTROL head, clears closed and writes reopened_at. It never deletes Active, with a pending
// import or not, and answers ErrRoleLeased instead. The batch is nil when the key holds no value,
// so a repeated abort writes nothing.
func DecideAbort(r AbortRequest) (*Batch, error) {
	if r.Lease.State == RecordAbsent {
		return nil, nil
	}
	if _, err := thisMove(r.Lease, r.ActivationID); err != nil {
		return nil, err
	}
	if !r.Head.Found {
		return nil, fmt.Errorf("rolelease: the CONTROL head of %s is absent under an Activating value", r.Lease.Key)
	}
	reopened, err := AbortControlHead(r.Head.Head, r.ActivationID, r.At)
	if err != nil {
		return nil, err
	}
	op, err := headOp(r.Lease.Lease.Generation, r.Lease.Lease.Role, reopened, r.Head)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteMoveAbort}, DeleteOp(r.Lease.Key, r.Lease.Revision), op)
	return &batch, nil
}

func headOp(generation uint64, role string, head ControlHead, read HeadRead) (KeyOp, error) {
	key, err := FormatKey(KeyInfo{Kind: KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return KeyOp{}, err
	}
	value, err := EncodeControlHead(key, head)
	if err != nil {
		return KeyOp{}, err
	}
	if !read.Found {
		return CreateOp(key, value), nil
	}
	return UpdateOp(key, value, read.Revision), nil
}

func validMover(m Mover) bool { return m == MoverOperator || m == MoverFirstUse }

func thisMove(record RoleRecord, activationID string) (Activating, error) {
	switch record.State {
	case RecordActive:
		return Activating{}, ErrRoleLeased
	case RecordPrepared, RecordQuiesced:
		if record.Lease.Activating.ActivationID == activationID {
			return *record.Lease.Activating, nil
		}
	}
	return Activating{}, ErrActivationMismatch
}

func checkQuiesced(q *Quiesced) error {
	switch {
	case q == nil:
		return fmt.Errorf("%w: the quiesced state holds no evidence", ErrIncompleteEvidence)
	case !isStreamID(q.Boundary.StreamID):
		return fmt.Errorf("%w: no source-complete boundary B", ErrIncompleteEvidence)
	case q.LegacyBase.Revision == 0:
		return fmt.Errorf("%w: the legacy-base reference names no leader revision", ErrIncompleteEvidence)
	case !isStreamID(q.FenceAck.StreamID) || q.FenceAck.Sequence == 0:
		return fmt.Errorf("%w: the move's fence is not acknowledged", ErrIncompleteEvidence)
	case (q.ListenerDrain == nil) == (q.NoWriter == nil):
		return fmt.Errorf("%w: the evidence is not of exactly one kind", ErrIncompleteEvidence)
	case q.ListenerDrain != nil && q.ListenerDrain.DrainAnswer == 0:
		return fmt.Errorf("%w: the listener drain names no complete drain answer", ErrIncompleteEvidence)
	case q.NoWriter != nil && q.NoWriter.LegacyRoleRoute:
		return fmt.Errorf("%w: legacyRoleRoute is true", ErrIncompleteEvidence)
	case q.NoWriter != nil && !q.NoWriter.RoundsCertified:
		return fmt.Errorf("%w: the claim snapshot is not certified after both new termination rounds", ErrIncompleteEvidence)
	}
	return nil
}

func quiescedEqual(a, b Quiesced) bool {
	if a.Boundary != b.Boundary || a.LegacyBase != b.LegacyBase || a.FenceAck != b.FenceAck || (a.ListenerDrain == nil) != (b.ListenerDrain == nil) || (a.NoWriter == nil) != (b.NoWriter == nil) {
		return false
	}
	return (a.ListenerDrain == nil || *a.ListenerDrain == *b.ListenerDrain) && (a.NoWriter == nil || *a.NoWriter == *b.NoWriter)
}
