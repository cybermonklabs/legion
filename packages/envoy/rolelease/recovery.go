package rolelease

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrRecoveryRefused refuses a recovery's readiness: a retained copy whose subject names no role, or a message
// under a gap marker's id that is not that marker. A copy that does not decode closes its role instead.
var ErrRecoveryRefused = errors.New("rolelease: the recovery refuses readiness")

// RecoveryRefusal is a refusal of a recovery's readiness at the leader-stored role copy or marker of
// Sequence, and why.
type RecoveryRefusal struct {
	Sequence uint64
	Err      error
}

func (e *RecoveryRefusal) Error() string {
	return fmt.Sprintf("rolelease: the recovery refuses readiness at the role copy %d: %v", e.Sequence, e.Err)
}

func (e *RecoveryRefusal) Unwrap() []error { return []error{ErrRecoveryRefused, e.Err} }

// RecoveryBasis is what a recovery into Generation captures while role-service admission is held
// and before it stores any loss marker: the recovery id of the generation's object, the lease bucket's
// stream identity, the mailbox stream's current identity, its recovered tail T (the stream's last
// sequence at the capture), whether the recovery can have lost a record, and the recovery's start.
type RecoveryBasis struct {
	Generation    uint64
	RecoveryID    string
	LeaseStreamID string
	StreamID      string
	Tail          uint64
	Lossy         bool
	Start         time.Time
}

func (b RecoveryBasis) streams() StreamIdentities {
	return StreamIdentities{Lease: b.LeaseStreamID, Mailbox: b.StreamID}
}

func (b RecoveryBasis) names(ref *RecoveryRef) bool {
	return ref != nil && ref.Generation == b.Generation && ref.RecoveryID == b.RecoveryID
}

// RecoveryEvidence is what the streams themselves show of the writes that a recovery's cause kept. The
// command that recovers a stream gives it a new identity, with a recovery record, whenever the recovery
// can have lost an acknowledged write of it. A recovery can have lost a record unless three facts hold:
//
//   - The generation before it completed: the object's from names it, and Complete, the leader's read of
//     its complete key, holds the value. A recovery that stopped early left work undone.
//   - The mailbox stream is the one that was recovered: its present identity is another than the one that
//     Complete kept, and it is MailboxRecord, the identity that the stream's recovery record says it was
//     given. The record alone shows nothing, since an older recovery can have left it.
//   - The lease bucket still has the identity that Complete kept: LeaseStreamID, as its leader gives it.
//
// A field that could not be read stays empty, and a Complete that does not decode proves nothing either.
// So the zero value proves none of the facts, and the recovery counts as one that can have lost records.
// An advance of the generation is no evidence. LeaseStreamID is needed in any case, since PinRecovery
// refuses a basis without it.
type RecoveryEvidence struct {
	Complete      KeyRead
	LeaseStreamID string
	MailboxRecord string
}

func (e RecoveryEvidence) kept(copy GenerationCopy, mailbox string) bool {
	before := copy.Body.Generation - 1
	if before == 0 || *copy.Body.From != before || e.MailboxRecord != mailbox {
		return false
	}
	complete, err := readComplete(before, e.Complete)
	return err == nil && complete != nil && complete.StreamID == e.LeaseStreamID && complete.MailboxStreamID != mailbox
}

func readComplete(generation uint64, read KeyRead) (*Complete, error) {
	key, err := CompleteKey(generation)
	if err != nil {
		return nil, err
	}
	value, ok := read.valueUnder(key)
	if !ok {
		return nil, nil
	}
	complete, err := DecodeComplete(key, value)
	if err != nil {
		return nil, err
	}
	return &complete, nil
}

// CaptureRecovery captures the basis of the recovery of copy, the object's copy that MoveRaise returned,
// from info, the leader's read of the mailbox stream. The caller reads info after it holds admission and
// before the recovery stores any marker, so no marker lies at or below the tail. It decides once, from
// evidence, whether the recovery can have lost a record. The guard, the pending import and the lease of
// each role that the recovery imports keep that result with the recovery's name (RecoveryRef), and
// DecideRecovery turns it to a possible loss where the bucket was lost since, or where another helper
// stored it so, but never back.
func CaptureRecovery(copy GenerationCopy, info MailboxInfo, evidence RecoveryEvidence, start time.Time) (RecoveryBasis, error) {
	if err := checkMoveCopy(copy); err != nil {
		return RecoveryBasis{}, err
	}
	generation := copy.Body.Generation
	switch {
	case generation == 0 || generation > MaxGeneration:
		return RecoveryBasis{}, fmt.Errorf("%w: %d is no generation", ErrInvalidRequest, generation)
	case !isRecoveryID(copy.Body.RecoveryID):
		return RecoveryBasis{}, fmt.Errorf("%w: the recovery id of generation %d is not 1 to %d bytes of plain text", ErrInvalidRequest, generation, MaxRecoveryIDBytes)
	case !isStreamID(info.StreamID):
		return RecoveryBasis{}, fmt.Errorf("%w: %q is no stream identity", ErrInvalidRequest, info.StreamID)
	case info.LastSequence > MaxCounter:
		return RecoveryBasis{}, fmt.Errorf("%w: the tail %d is above 2^53-1", ErrInvalidRequest, info.LastSequence)
	case !RecordTime(start).valid():
		return RecoveryBasis{}, fmt.Errorf("%w: the recovery start %s is no record time", ErrInvalidRequest, start)
	}
	return RecoveryBasis{
		Generation: generation, RecoveryID: copy.Body.RecoveryID, LeaseStreamID: evidence.LeaseStreamID, StreamID: info.StreamID, Tail: info.LastSequence,
		Lossy: !evidence.kept(copy, info.StreamID), Start: start.UTC(),
	}, nil
}

// ReconcileCopy rewrites plan, the copy of a move that recovers the lease bucket, before any of its
// batches lands; copies are the leader-stored records of the copied roles' mailbox subjects. Each
// project of a copied Active lease clamps its handled position and its expiry floor, each on its
// own, to min(value, T), and E and K the same way; it moves its exposure, its input owner, its
// pending notice's evidence and a captured boundary L onto the current stream identity, and drops
// an owner whose claimed copy the current history does not hold at or below T. A copied record of
// the role mailbox whose exact copy the current history holds at or below T, the copy whose stored
// stream identity (its Envoy-Mailbox-Stream-Id header), sequence, publication id and stored time
// are the record's, keeps its coordinates and its index key, whatever the stream's current
// identity. Any other loses its index key here, and DecideRecovery writes that key again only where
// the record keeps its coordinates, so an old sequence becomes no new index, position or
// predecessor. A lossy recovery marks every copied unsettled SEND record read_state unknown and
// moves an unswitched fwd barrier to the recovery start.
func ReconcileCopy(plan CopyPlan, basis RecoveryBasis, copies []MailboxCopy) (CopyPlan, error) {
	out := plan
	out.Batches = nil
	for _, batch := range plan.Batches {
		ops, err := reconcileOps(batch.Ops, basis, copies)
		if err != nil {
			return CopyPlan{}, err
		}
		if len(ops) > 0 {
			out.Batches = append(out.Batches, NewBatch(batch.Bucket, batch.Kinds, ops...))
		}
	}
	return out, nil
}

func reconcileOps(ops []KeyOp, basis RecoveryBasis, copies []MailboxCopy) ([]KeyOp, error) {
	lost := map[string]bool{}
	out := make([]KeyOp, 0, len(ops))
	for _, op := range ops {
		info, err := ParseKey(op.Key)
		if err != nil {
			return nil, err
		}
		switch info.Kind {
		case KindLease:
			op.Value, err = reconcileLease(op.Key, op.Value, basis, copies)
		case KindAdmission:
			var retained bool
			op.Value, retained, err = reconcileAdmission(op.Key, op.Value, basis, copies)
			lost[op.Key] = !retained
		case KindForward:
			op.Value, err = reconcileForward(op.Key, op.Value, basis)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return slices.DeleteFunc(out, func(op KeyOp) bool {
		info, err := ParseKey(op.Key)
		if err != nil || info.Kind != KindIndex {
			return false
		}
		entry, err := DecodeIndexEntry(op.Key, op.Value)
		return err != nil || lost[entry.Admission] || dataCopyAt(copies, basis, info.Role, info.Project, info.Sequence) == nil
	}), nil
}

func reconcileLease(key string, value []byte, basis RecoveryBasis, copies []MailboxCopy) ([]byte, error) {
	lease, err := DecodeLease(key, value)
	if err != nil || lease.Active == nil {
		return value, err
	}
	a := lease.Active.clone()
	for project, s := range a.Projects {
		s = ClampPositions(s, basis.Tail)
		s.ExposedThrough, s.UncertainThrough = min(s.ExposedThrough, basis.Tail), min(s.UncertainThrough, basis.Tail)
		if o := s.Owner; o != nil {
			if c := dataCopyAt(copies, basis, lease.Role, project, o.Sequence); c == nil || c.PublicationID != o.PublicationID {
				s.Owner = nil
			} else {
				owner := *o
				owner.StreamID = basis.StreamID
				s.Owner = &owner
			}
		}
		if p := s.Pending; p != nil && p.Notice != nil {
			notice := *p.Notice
			notice.EvidenceStreamID = basis.StreamID
			s.Pending = &PendingSlot{Notice: &notice}
		}
		s.StreamID = basis.StreamID
		a.Projects[project] = s
	}
	if b := a.PendingBoundary; b != nil && b.Captured != nil {
		boundary := *b
		boundary.Captured = &StreamPosition{StreamID: basis.StreamID, Sequence: min(b.Captured.Sequence, basis.Tail)}
		a.PendingBoundary = &boundary
	}
	lease.Active = a
	return EncodeLease(lease)
}

func reconcileAdmission(key string, value []byte, basis RecoveryBasis, copies []MailboxCopy) ([]byte, bool, error) {
	record, err := DecodeAdmissionRecord(key, value)
	if err != nil || record.Send == nil {
		return value, true, err
	}
	send := *record.Send
	if basis.Lossy && (send.State == SendAccepting || send.State == SendStored || send.State == SendUncertain) {
		send.ReadUnknown = true
	}
	retained := !roleMailCopy(send) || exactCopy(copies, basis, send, *send.Copy)
	record.Send = &send
	value, err = EncodeAdmissionRecord(key, record)
	return value, retained, err
}

func reconcileForward(key string, value []byte, basis RecoveryBasis) ([]byte, error) {
	record, err := DecodeForwardRecord(key, value)
	if err != nil || !basis.Lossy || record.Switched() {
		return value, err
	}
	record.Barrier = basis.Start
	return EncodeForwardRecord(key, record)
}

// SentNotice is a leader-stored sender notice with the reason that its body states, as the service's
// notice decoder reads it: expired, lost or recipient_refused, and Original, the position of the
// send's own copy that the body states, nil where it states none.
type SentNotice struct {
	MailboxCopy
	Reason   NoticeReason
	Original *StreamPosition
}

// SequenceRead is the stream leader's complete read of one sequence of the mailbox stream StreamID,
// whatever the subject: Empty is a sequence that holds no message at all.
type SequenceRead struct {
	StreamID string
	Sequence uint64
	Empty    bool
}

// The refusals of a recovery whose view of the generation is over. ErrRecoveryOver is a generation
// that has left its move: it serves, or a later move began. The helper stops, since a step of it could
// then change what a served caller was already told. ErrPinLost is a pin that another helper's write
// passed, or whose own write got no answer: the helper starts again with a new pin, new reads and
// scans, and every role.
var (
	ErrRecoveryOver = errors.New("rolelease: the recovery's generation has left its move")
	ErrPinLost      = errors.New("rolelease: another write has passed the recovery's pin")
)

// RecoveryPin is a helper's hold on the key stamp through its move and recovery of a generation. PinRecovery
// takes it from a read that says moving for the generation over the streams of the helper's basis, and
// every other read of the copy and the recovery is made after that one. Each batch of the copy
// (CopyPlan.Take) and of a recovery step writes the stamp again, with its own bytes, at the pin's revision,
// and only the helper's own acknowledged batch moves the pin (Advance). So while a pin holds, no other helper
// has written a copy or a step of any role and the generation has not served, and MoveComplete and
// MoveServingStamp write at the pin once every role was found ready under it. A lost condition or a lost
// answer ends the pin.
type RecoveryPin struct {
	generation uint64
	streams    StreamIdentities
	stamp      string
	taken      uint64
	revision   uint64
}

// PinRecovery takes the pin of the recovery of basis from a leader read of the key stamp. A moving stamp
// of its generation that names another stream than basis is ErrStreamReplaced: the leases that were copied
// under it can hold positions of the stream that is gone.
func PinRecovery(basis RecoveryBasis, read KeyRead) (RecoveryPin, error) {
	value, ok := read.valueUnder(StampKey)
	if !ok {
		return RecoveryPin{}, fmt.Errorf("%w: the read holds no stamp", ErrIncompleteEvidence)
	}
	stamp, err := movingStamp(basis.Generation, value)
	streams := basis.streams()
	switch {
	case err != nil:
		return RecoveryPin{}, err
	case !streams.known():
		return RecoveryPin{}, fmt.Errorf("%w: the basis names the streams %q and %q", ErrIncompleteEvidence, streams.Lease, streams.Mailbox)
	case stamp.Streams != streams:
		return RecoveryPin{}, fmt.Errorf("%w: the stamp is %s, and the recovery began on %q and %q", ErrStreamReplaced, stamp, streams.Lease, streams.Mailbox)
	}
	return RecoveryPin{generation: basis.Generation, streams: streams, stamp: string(value), taken: read.Entry.Revision, revision: read.Entry.Revision}, nil
}

func movingStamp(generation uint64, value []byte) (Stamp, error) {
	stamp, err := DecodeStamp(StampKey, value)
	switch {
	case err != nil:
		return Stamp{}, err
	case stamp.Generation < generation:
		return Stamp{}, fmt.Errorf("%w: the stamp %s is older than generation %d", ErrReadBehind, stamp, generation)
	case stamp.Generation > generation || stamp.State != GenerationMoving:
		return Stamp{}, fmt.Errorf("%w: the stamp is %s", ErrRecoveryOver, stamp)
	}
	return stamp, nil
}

// Advance moves the pin past batch, a recovery step's own write, by the store's answer to it.
func (p RecoveryPin) Advance(batch Batch, applied Applied) (RecoveryPin, error) {
	at := slices.IndexFunc(batch.Ops, func(op KeyOp) bool { return op.Key == StampKey })
	if at < 0 || batch.Ops[at].Revision != p.revision || len(applied.Revisions) != len(batch.Ops) {
		return RecoveryPin{}, fmt.Errorf("%w: the batch did not carry the pin at %d", ErrInvalidRequest, p.revision)
	}
	p.revision = applied.Revisions[at]
	return p, nil
}

func (p RecoveryPin) op() KeyOp { return UpdateOp(StampKey, []byte(p.stamp), p.revision) }

func (p RecoveryPin) of(copy GenerationCopy) error {
	if p.generation != copy.Body.Generation {
		return fmt.Errorf("%w: the pin is of generation %d, and the move goes to %d", ErrInvalidRequest, p.generation, copy.Body.Generation)
	}
	put, err := EncodeStamp(MovingStamp(copy.Body.Generation, copy.Token, p.streams))
	switch {
	case err != nil:
		return err
	case p.stamp != string(put):
		return fmt.Errorf("%w: %s, and the move put %s", ErrStampChanged, p.stamp, put)
	}
	return nil
}

func (p RecoveryPin) hold(step *RecoveryStep) (RecoveryStep, error) {
	if step.Write == nil || step.Write.Bucket != LeaseBucket {
		return *step, nil
	}
	batch, err := p.with(*step.Write)
	if err != nil {
		return RecoveryStep{}, fmt.Errorf("the step %s: %w", step.Action, err)
	}
	step.Write = &batch
	return *step, nil
}

func (p RecoveryPin) with(batch Batch) (Batch, error) {
	batch.Ops = append(slices.Clone(batch.Ops), p.op())
	if len(batch.Ops) > MaxBatchOps {
		return Batch{}, fmt.Errorf("%w: with the stamp the batch of %v needs %d", ErrBatchTooLarge, batch.Kinds, len(batch.Ops))
	}
	return batch, nil
}

func (p RecoveryPin) holds(listing Listing) error {
	entry := listing.live(StampKey)
	if entry == nil {
		return fmt.Errorf("%w: the listing holds no stamp", ErrReadBehind)
	}
	if _, err := movingStamp(p.generation, entry.Value); err != nil {
		return err
	}
	if entry.Revision != p.revision {
		return fmt.Errorf("%w: the listing holds the stamp at %d, and the pin is at %d", ErrPinLost, entry.Revision, p.revision)
	}
	return nil
}

func (l Listing) live(key string) *Entry {
	for i, e := range l.Entries {
		if e.Key == key && !e.Deleted {
			return &l.Entries[i]
		}
	}
	return nil
}

// RecoveryFilters are the filters of a listing that RecoveryInput.Keys takes: the key stamp, every key
// of role in generation (RoleFilters), the generation's forward record and complete key, the admission
// records of every generation, since a terminal record stays in the generation that ended it, the
// role's import groups of every generation, and the complete key of every generation. An aborted stage's group
// stays in its own generation, and it can be all that names an attempt which has left the old lanes. The
// object's from still names the generation below after a loss of the bucket inside the present move, and its
// key is then gone: without it a recovery counts as one that can have lost records. The highest complete
// generation below is the one that the move copied from.
// The leases and the copy records of the role in every generation are there too: the pair of the source's
// lease, before the move wrote its own generation into it, is what a suspend record is compared with, and
// a copy record that the move drops with its stream names the nonce under which a sender was told. The copy
// records of every role in generation are there for the bound of a whole stack.
func RecoveryFilters(generation uint64, role string) []string {
	g := strconv.FormatUint(generation, 10)
	return append(RoleFilters(generation, role), StampKey, "fwd."+g, "complete.*", "adm.>", "kimp.*."+role+".*", "copy.*."+role+".*", CopyRecordFilter(generation), "lease.*."+role)
}

// RecoveryInput is what the recovery decisions read of one role after its move's copy: the basis,
// the role key, the read of the role's lease in the recovery generation, a leader listing of the
// lease bucket (RecoveryFilters), the leader-stored records of the role's mailbox subjects in
// sequence order, the leader-stored role dead letters of its projects, and the leader-stored sender
// notices of the role's sends. Read certifies that each of these lists was read whole; without it no
// recovery decides or is ready, and the step is RecoverStages, since a copy that a partial list omits
// reads as lost, and an absent marker, dead letter or notice is stored again. Sequences holds the
// reads that RecoverSequence steps asked for, and starts empty.
//
// Pin is the helper's pin, taken before every one of these reads. Keys holds the stamp too, at the
// pin's revision, so it shows no write of the serving generation, and the version of the lease that
// Lease reads. The caller reads the mailbox, the dead letters and the notices after Keys: a read from
// before a send that Keys shows would take what that send stored for lost. Mailbox is the mailbox
// stream's identity and last sequence, as its leader gave both before Copies were read. An index key is
// written with the record of a stored copy, and the move drops the index key of a copy that the current
// history lacks, so one above Mailbox can only mean a mailbox read older than Keys (ErrReadBehind). A
// record above it can also name a copy that the stream lost, which no later read reaches.
//
// The rest is of the role's old path, and a recovery that can lose acknowledged writes, or that finds
// no lease or a pending import, needs it. Activation is the activation id that the recovery is given for
// the role: a retry and another replica of the same recovery give the same one, and every other recovery
// another. The recovery imports a role under it where a restore brought the lease back. A role with no
// lease is imported under the id that its guard drew, which is another one after each loss of the bucket,
// so that what the import before the loss stored, or still deletes, is never taken for the new one's.
// Fence is the read of the role's fence subject, Lanes the scan of its old lanes, Actions the evidence
// that RecoverActionRead steps asked for, and Now the recovery's time.
//
// Suspended are the suspend records, which a RecoverSuspendRead step asks for, and NoticeHistory the
// notification stream's identity and recovery records, which say whether a notice that a single copy's expiry
// finds still stands. HolderAfterLoss and CopyExpiry are the decisions that take them.
type RecoveryInput struct {
	Basis           RecoveryBasis
	Role            string
	Pin             RecoveryPin
	Lease           LeaseRead
	Keys            Listing
	Mailbox         StreamPosition
	Copies          []MailboxCopy
	DeadLetters     []MailboxCopy
	Notices         []SentNotice
	NoticeHistory   StreamHistory
	Sequences       []SequenceRead
	Read            bool
	Activation      string
	Fence           FenceLog
	Lanes           RecoveryLanes
	Actions         []RecoveryActionRead
	Suspended       SuspendRecords
	HolderAfterLoss func(HolderAfterLossInput) (HolderAfterLoss, error)
	CopyExpiry      func(CopyExpiryInput) (CopyExpiryStep, error)
	Now             time.Time
}

func (in RecoveryInput) current(lease RoleRecord) error {
	b := in.Basis
	if in.Pin.generation != b.Generation || in.Pin.streams != b.streams() {
		return fmt.Errorf("%w: the pin is of generation %d over %+v, and the recovery of %d over %+v", ErrInvalidRequest, in.Pin.generation, in.Pin.streams, b.Generation, b.streams())
	}
	if err := in.Keys.whole(RecoveryFilters(b.Generation, in.Role)...); err != nil {
		return err
	}
	if err := in.Pin.holds(in.Keys); err != nil {
		return err
	}
	if err := in.listsLease(lease); err != nil {
		return err
	}
	if in.Mailbox.StreamID != b.StreamID {
		return fmt.Errorf("%w: the mailbox read is of stream %q, and the basis of %q", ErrIncompleteEvidence, in.Mailbox.StreamID, b.StreamID)
	}
	return in.Mailbox.reached(b.Tail)
}

func (in RecoveryInput) listsLease(lease RoleRecord) error {
	var listed uint64
	if entry := in.Keys.live(lease.Key); entry != nil {
		listed = entry.Revision
	}
	if listed != lease.Revision {
		return fmt.Errorf("%w: the lease was read at %d, and the listing holds it at %d", ErrReadBehind, lease.Revision, listed)
	}
	return nil
}

func (in RecoveryInput) roleLease(generation uint64) (RoleRecord, error) {
	if !isRoleKeyToken(in.Role) {
		return RoleRecord{}, fmt.Errorf("%w: %q is no role key", ErrInvalidRequest, in.Role)
	}
	info, err := keyOf(KindLease, in.Lease.Key)
	if err != nil {
		return RoleRecord{}, err
	}
	if info.Generation != generation || info.Role != in.Role {
		return RoleRecord{}, fmt.Errorf("%w: the lease read %s is not of role %s in generation %d", ErrInvalidRequest, in.Lease.Key, in.Role, generation)
	}
	return in.Lease.Record()
}

func (in RecoveryInput) lossy(lease RoleRecord) (bool, error) {
	if ref := storedRecovery(lease.Lease); in.Basis.Lossy || in.Basis.names(ref) && !ref.Kept || lease.Lease.Undecided != nil && lease.Lease.Undecided.PossibleLoss {
		return true, nil
	}
	key, err := CompleteKey(in.Basis.Generation - 1)
	if err != nil {
		return false, err
	}
	var read KeyRead
	if entry := in.Keys.live(key); entry != nil {
		read = KeyRead{Entry: *entry, Found: true}
	}
	complete, err := readComplete(in.Basis.Generation-1, read)
	return complete == nil || complete.StreamID != in.Basis.LeaseStreamID, err
}

func storedRecovery(lease Lease) *RecoveryRef {
	switch a := lease.Active; {
	case lease.Activating != nil:
		return lease.Activating.Recovery
	case a != nil && a.PendingImport != nil:
		return a.PendingImport.Recovery
	case a != nil:
		return a.Recovered
	}
	return nil
}

// RecoveryAction is what one step of a recovery does.
type RecoveryAction string

// The steps that repair what the role's lease, records and mailbox show, all before serving, in this
// order. Projects adds the recovered projects that a restored lease lacks. Range stores the
// current-history lost marker of a descriptor that ends above T, and Rebase moves a descriptor onto
// the current history. Forward creates a missing fwd record at the recovery start. Evidence stores
// the marker of a pending decision whose original vanished, and EvidenceSlot records a lost marker
// in the slot and in the send's record. RepairMarker and LossMarker store the marker of a decision
// that a record holds or that the recovery makes: of an expiry or a refusal whose original
// vanished, and of a loss. Decision writes an identified decision into its record, owed where a
// write of it is missing, and Loss ends a record refused lost with its owed decision. Index writes
// again the index key of a record that keeps its coordinates. Rebuild creates a missing admission
// from its copy's wrapper. Sequence asks for the read of one mailbox sequence. Ready is a role that
// can serve, that keeps no lease, or whose undecided mark stands; DecideOwed finishes what its records owe.
const (
	RecoverProjects     RecoveryAction = "grow_projects"
	RecoverRange        RecoveryAction = "range_marker"
	RecoverRebase       RecoveryAction = "rebase_descriptor"
	RecoverForward      RecoveryAction = "forward"
	RecoverEvidence     RecoveryAction = "evidence_marker"
	RecoverEvidenceSlot RecoveryAction = "evidence_slot"
	RecoverRepairMarker RecoveryAction = "repair_marker"
	RecoverLossMarker   RecoveryAction = "loss_marker"
	RecoverDecision     RecoveryAction = "decision"
	RecoverLoss         RecoveryAction = "loss"
	RecoverIndex        RecoveryAction = "index"
	RecoverRebuild      RecoveryAction = "rebuild"
	RecoverSequence     RecoveryAction = "read_sequence"
	RecoverReady        RecoveryAction = "ready"
)

// The steps that reconcile the role's old path. Stages, FenceRead, Lanes and ActionRead ask for a
// read that the input lacks: the bucket's and the mailbox's lists, the fence subject, the scan and
// the evidence of the open legacy SEND at Key. Guard stores the admission guard of a role with no
// lease, and Fence the recovery's own fence. StageDebt records the report that a staged copy with an
// unknown past can owe its sender, and Unleased stores in the guard that the role keeps no lease. Disposal
// removes a stage that the scan does not take: the copy that Delete names, then its keys. ImportCopy
// stores an original's canonical copy, Import and Coverage stage its records, and Lease, for a guard,
// or Commit, for a restored lease, commits them. Mark stores the commit mark of the lease's pending
// import, or the recovery's own where none is last on the fence subject of a role with a lease. Action decides
// an open legacy SEND, Retire ends an original's old transport, and
// ImportCompletion clears one stage and, last, the pending import.
const (
	RecoverStages           RecoveryAction = "read_stages"
	RecoverFenceRead        RecoveryAction = "read_fence"
	RecoverLanes            RecoveryAction = "read_lanes"
	RecoverActionRead       RecoveryAction = "read_action"
	RecoverGuard            RecoveryAction = "guard"
	RecoverFence            RecoveryAction = "fence"
	RecoverStageDebt        RecoveryAction = "stage_debt"
	RecoverUnleased         RecoveryAction = "decide_unleased"
	RecoverDisposal         RecoveryAction = "dispose_stage"
	RecoverImportCopy       RecoveryAction = "import_copy"
	RecoverImport           RecoveryAction = "import"
	RecoverCoverage         RecoveryAction = "import_coverage"
	RecoverLease            RecoveryAction = "create_lease"
	RecoverCommit           RecoveryAction = "commit_import"
	RecoverMark             RecoveryAction = "commit_mark"
	RecoverAction           RecoveryAction = "decide_action"
	RecoverRetire           RecoveryAction = "retire_original"
	RecoverImportCompletion RecoveryAction = "complete_import"
)

// The steps of a role that an unreadable message closes, and of copies with a record of their own.
// SuspendRead asks for the suspend records. SuspendRecord writes into the holder's record the pair that the
// lease gets, or that a role of the record has no known holder; it is a batch of the succession bucket on the
// record's own revision, which the pin cannot hold. Holder writes the holder that those records give into the
// lease. CopyRecord writes a copy's own record, CopyNotice publishes a single copy's one notice, and
// CopyMarker its gap marker. Undecided sets the mark or moves it to another message, Release releases the
// fence of a role that keeps no lease, and Open clears the mark or deletes the bare one.
const (
	RecoverSuspendRead   RecoveryAction = "read_suspend_records"
	RecoverSuspendRecord RecoveryAction = "suspend_record"
	RecoverHolder        RecoveryAction = "restore_holder"
	RecoverCopyRecord    RecoveryAction = "copy_record"
	RecoverCopyNotice    RecoveryAction = "copy_notice"
	RecoverCopyMarker    RecoveryAction = "copy_marker"
	RecoverUndecided     RecoveryAction = "mark_undecided"
	RecoverRelease       RecoveryAction = "release_fence"
	RecoverOpen          RecoveryAction = "open_role"
	// Clamp moves the positions of a marked lease onto the mailbox stream's present identity.
	RecoverClamp RecoveryAction = "clamp_positions"
)

// RecoveryStep is one step of a recovery: its action and the project it concerns, with the batch to
// apply, the message to publish or the mailbox copy to delete. The batch holds the recovery's pin, and
// its answer moves the pin (RecoveryPin.Advance). A Fence, a Mark, a Release and a CopyNotice are published on
// the notification stream, and every other message in the mailbox stream; an ImportCopy keeps the condition that it
// states, and one that is refused is planned again from a new read; a marker is bound by
// BindRoleGapPredecessor. A step that names none of them asks for a read. Lost holds, as diagnostics
// only, the old coordinates of a lost copy. Sequence is the one that a RecoverSequence step asks for,
// and Key the admission key that a step of the old path concerns.
type RecoveryStep struct {
	Action   RecoveryAction
	Project  string
	Key      string
	Write    *Batch
	Publish  *Publish
	Delete   *StoredCopy
	Lost     *StoredCopy
	Sequence uint64
}

type recoveredRecord struct {
	key        string
	idHash     string
	revision   uint64
	generation uint64
	value      []byte
	send       SendRecord
}

// copies are the role's messages that a decision may go by: apart holds the copies with a record of their
// own, about which positions, floors and descriptors say nothing, and bad those that no build reads.
type recovery struct {
	in         RecoveryInput
	lease      RoleRecord
	proved     bool
	completed  bool
	records    []recoveredRecord
	inactive   map[string]bool
	leftStages bool
	disposed   map[uint64]bool
	forward    *ForwardRead
	copies     []MailboxCopy
	apart      []MailboxCopy
	bad        []MailboxCopy
	own        CopyRecords
	unread     int
	serving    *servingHold
}

// DecideRecovery decides the next step of one role's recovery before it serves, after its move's
// copy; the caller applies it, reads again and decides again until Ready, and only when every role is
// ready under one pin does it complete the move and serve. Each step is conditioned on the pin and on
// the revisions read, or stored under a stable id, so a crash repeats or finds it. Readiness waits for
// no notice.
//
// The caller decides every role of the recovery's census: each role that a lease or an undecided record
// names, an admission record, a message on a role mailbox subject, any message on a fence subject F(R), or a
// suspended.<sid> record. A fence can be all that is left of a role: a move with nothing to import leaves no
// more once the bucket is lost. Without the recovery's own fence above it, that move's late commit mark still
// lands, and it closes the old path of a role that has no lease for good.
//
// A recovery that can lose acknowledged writes first closes the role's old path and takes its mail,
// since a lost lease let that path accept messages, and a restored one does not show them. A role
// with no lease gets the recovery's guard, and every role its own fence; only then are its old lanes
// scanned, so no old-path write follows the scan. A guarded role had a lease where ProveLease says so. Without
// that proof the role keeps no lease: each canonical copy, which is then past its deadline, gets its one notice
// and a record of its own, each staged copy that is not known to be uncommitted leaves its debt in its record, and the guard
// then stores the decision itself (PhaseUnleased), so that another helper or a later pass reads it and
// scans nothing again. The guard stands until the move has its complete key (MoveFinish). So an absent
// lease key shows the decision only beside that key. Without it nothing was decided, or the bucket was
// lost since, and the role is guarded and decided behind the new guard's own fence. No role whose fence
// subject holds a commit mark ends without a lease.
//
// With the proof, and for every restored lease, the recovery imports each eligible original as a first
// move does, joins one whose message has a canonical copy or record, commits them by one compare-and-set
// of the lease, stores its own commit mark, and only then retires the originals. The guard, the pending
// import and, once that import is complete, the lease itself name the recovery (RecoveryRef), and only
// that stored name shows that an import is this recovery's or that its work on the role is done. An
// import that a restored lease already holds and that names no recovery, or another one, is finished
// first, under the activation id that the lease names, with its own staged decisions; the recovery
// stores its commit mark behind its own fence where none is stored, and then does its own work. The
// role's own repairs precede the new copies, so no marker, floor or descriptor of the repair passes one.
// Open legacy SENDs take a move's decision, and an imported copy past its original deadline is decided
// expired, so it is never delivered.
//
// A copy that no build reads closes its role and no other. Once it is ExpiryWindow old it gets a record of its
// own in the state unread, and every decision passes over it. Until then, and where no more such records may
// stand, the role gets the mark Undecided before anything else of it is decided, and is Ready so: an import or
// a record made now could store again what that copy already holds. DecideUndecided decides it later. A message
// on the old lanes that no build reads closes the role only where a staged copy, or an imported one that no
// record names, needs the look at them. Before a role with a lease is Ready, a commit mark is the last message
// of its fence subject.
//
// The repairs need, in order, the recovered projects; each descriptor rebased onto the current
// history, through a lost marker where it ends above T, before any other marker; and fwd.
//
// Then every decision that a surviving write names is kept, never made again. A pending slot, a
// record's own decision facts, a marker under the publication's expiry id, the dead letter of the
// exact original copy, and a sender notice of the exact publication name one, in that order; a
// record's position alone names none, and evidence older than the send is of an earlier send under
// its publication id. Each is written into the send's record, with the nonce of its
// slot, record, notice or marker and a new one only where none survives, and is owed while its
// notice, its dead letter, its marker or its place in the lease is missing. A stored record of a
// copy that the current history lacks and that no decision names was received, where the handled
// position passes the copy's sequence and no message stands there; otherwise it is lost: it gets
// its lost marker and ends refused lost.
//
// A decision whose original vanished gets one piece of current-history evidence. A bound lost marker
// that survives stays. While the project keeps an undecided copy, which came after the decision,
// an expiry keeps its own sequence under an ordinary marker and a refusal keeps its own sequence
// with none, so neither the floor nor the position passes that copy; otherwise one lost marker,
// under the expiry's own id for an expiry, becomes the decision's coordinate. A loss always gets its
// lost marker and moves nothing. The slot's own digest gives the marker of a send whose record and
// copy are both gone.
//
// Last, each retained role data copy through T that no receipt handled and no record names gets its
// record rebuilt from its wrapper, with read_state unknown and the origin subject of the copy's
// Envoy-Origin-Subject header, under the key of the wrapper's verified sending caller, or under the
// key of its publication id alone for an imported copy's wrapper, which keeps no caller. An imported
// copy gets one only in a recovery that can have lost one, and only where the copy is not settled: it
// lies above the positions of its project, or its pending slot names it; no disposal claimed it; no
// eligible original of its message stands on the old lanes; no canonical copy and no effective record
// holds the message; and it is the highest such copy. The message is the publication id, the stated
// sender and the original event, since the digests of a canonical and an imported copy cover other
// origin subjects. Every other imported copy with no record is told to nobody and delivered to nobody.
// An ordinary recovery can have lost one only for a role that it guarded and gave a lease again. A purged
// admission record is no record, also while its delete marker still stands. A copy whose subject names no role,
// or a message under a marker's id that is not that marker, refuses readiness with its sequence. A rebuilt
// record says so (SendRecord.Rebuilt) until MoveFinish gives it the time from which it counts as answered:
// nobody knows whether its sender was, and a sender that never asks again would keep it for ever.
func DecideRecovery(in RecoveryInput) (RecoveryStep, error) {
	if !in.Read {
		return RecoveryStep{Action: RecoverStages}, nil
	}
	r, err := readRecovery(in)
	if err != nil {
		return RecoveryStep{}, err
	}
	return r.decide(in.Pin.hold)
}

func (r *recovery) decide(hold func(*RecoveryStep) (RecoveryStep, error)) (RecoveryStep, error) {
	decisions, err := r.order()
	if err != nil {
		return RecoveryStep{}, err
	}
	for _, decide := range decisions {
		step, err := decide()
		if err != nil {
			return RecoveryStep{}, err
		}
		if step != nil {
			return hold(step)
		}
	}
	return RecoveryStep{Action: RecoverReady}, nil
}

func readRecovery(in RecoveryInput) (*recovery, error) {
	b := in.Basis
	if b.Generation == 0 || b.Generation > MaxGeneration || !isStreamID(b.StreamID) || !isRecoveryID(b.RecoveryID) {
		return nil, fmt.Errorf("%w: the recovery basis %+v is not captured", ErrInvalidRequest, b)
	}
	lease, err := in.roleLease(b.Generation)
	if err != nil {
		return nil, err
	}
	if err := in.current(lease); err != nil {
		return nil, err
	}
	if in.Basis.Lossy, err = in.lossy(lease); err != nil {
		return nil, err
	}
	return newRecovery(in, lease)
}

func newRecovery(in RecoveryInput, lease RoleRecord) (*recovery, error) {
	b := in.Basis
	r := &recovery{in: in, lease: lease, proved: lease.State == RecordActive, inactive: map[string]bool{}, disposed: map[uint64]bool{}}
	for _, e := range in.Keys.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		switch {
		case e.Deleted:
		case info.Kind == KindIndex && info.Generation == b.Generation && info.Role == in.Role:
			if err := in.Mailbox.reached(info.Sequence); err != nil {
				return nil, err
			}
			index, err := DecodeIndexEntry(e.Key, e.Value)
			if err != nil {
				return nil, err
			}
			r.disposed[info.Sequence] = index.Disposed
		case info.Kind == KindForward && info.Generation == b.Generation:
			record, err := DecodeForwardRecord(e.Key, e.Value)
			if err != nil {
				return nil, err
			}
			r.forward = &ForwardRead{Record: record, Revision: e.Revision}
		case info.Kind == KindComplete && info.Generation == b.Generation:
			r.completed = true
		case info.Kind == KindAdmission:
			record, err := DecodeAdmissionRecord(e.Key, e.Value)
			if err != nil {
				return nil, err
			}
			switch send := record.Send; {
			case send == nil || send.Role != in.Role:
			case ImportRecordEffective(lease, *send):
				r.records = append(r.records, recoveredRecord{key: e.Key, idHash: info.IDHash, revision: e.Revision, generation: info.Generation, value: e.Value, send: *send})
			default:
				r.inactive[e.Key] = true
				r.leftStages = r.leftStages || send.StagedBy != r.activation()
			}
		}
	}
	slices.SortFunc(r.records, func(x, y recoveredRecord) int {
		return cmp.Or(cmp.Compare(y.generation, x.generation), cmp.Compare(x.key, y.key))
	})
	return r, r.readCopies()
}

func roleCopies(role string, basis RecoveryBasis, copies []MailboxCopy) []MailboxCopy {
	var out []MailboxCopy
	for _, c := range copies {
		if project, ok := CopyProject(c); ok && c.StreamID == basis.StreamID {
			if subject, err := roleMailbox(role, project); err == nil && subject == c.Subject {
				out = append(out, c)
			}
		}
	}
	slices.SortFunc(out, func(x, y MailboxCopy) int { return cmp.Compare(x.Sequence, y.Sequence) })
	return out
}

func (r *recovery) recoveredProjects() []string {
	projects := map[string]bool{}
	for _, c := range slices.Concat(r.copies, r.apart) {
		if project, ok := copyProjectOf(r.in.Role, c); ok && c.Sequence <= r.in.Basis.Tail {
			projects[project] = true
		}
	}
	return slices.Sorted(maps.Keys(projects))
}

func (r *recovery) active() *Active { return r.lease.Lease.Active }

func (r *recovery) growProjects() (*RecoveryStep, error) {
	var next *Active
	for _, project := range r.recoveredProjects() {
		if _, held := r.active().Projects[project]; held {
			continue
		}
		if next == nil {
			next = r.active().clone()
		}
		next.Projects[project] = ProjectState{StreamID: r.in.Basis.StreamID}
	}
	if next == nil {
		return nil, nil
	}
	write, err := r.lease.write(WriteLeaseGrowth, r.lease.with(next))
	return &RecoveryStep{Action: RecoverProjects, Write: write}, err
}

func (r *recovery) rebaseDescriptors() (*RecoveryStep, error) {
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		basis := r.in.Basis
		if d := r.active().Projects[project].Retention; r.serving != nil && d != nil {
			end, recovered, err := r.serving.history.LowestEnd(d.StreamID)
			switch {
			case err != nil:
				return nil, err
			case !recovered:
				continue
			}
			basis.Tail = end
		}
		marker, write, err := rebaseDescriptor(r.lease, project, basis, r.copies)
		switch {
		case err != nil:
			return nil, err
		case marker != nil:
			return &RecoveryStep{Action: RecoverRange, Project: project, Publish: marker}, nil
		case write != nil:
			return &RecoveryStep{Action: RecoverRebase, Project: project, Write: write}, nil
		}
	}
	return nil, nil
}

type rangeMarkerBody struct {
	RangeID  string `json:"range_id"`
	StreamID string `json:"stream_id"`
	From     uint64 `json:"from"`
	Through  uint64 `json:"through"`
	Tail     uint64 `json:"recovered_tail"`
}

func rangeMarkerID(rangeID, streamID string) string { return "role-gap:" + rangeID + ":" + streamID }

// RebaseDescriptor decides the move of project's retention descriptor onto the current stream
// history that basis captured, with copies, the leader-stored records of the project's role
// mailbox subject. A descriptor that ends at or below T keeps its interval under the current
// stream identity and its new range identity. One that ends above T first needs a current-history
// lost marker, which RebaseDescriptor returns as a template, keyed by the old range identity and
// current stream identity and carrying T. BindRoleGapPredecessor binds it before storage.
// Once that marker is stored at its actual sequence L, the compare-and-set rebases the descriptor
// to (min(old from, T), L] with its new range identity, so it covers the retained expired prefix
// and the marker, and no old coordinate. A crash before the
// compare-and-set finds the same marker. Restored originals inside the interval stay gaps, and no
// sender notice is sent again. It returns neither for a descriptor already on the current history.
func RebaseDescriptor(read LeaseRead, project string, basis RecoveryBasis, copies []MailboxCopy) (*Publish, *Batch, error) {
	r, err := read.activeRecord()
	if err != nil {
		return nil, nil, err
	}
	return rebaseDescriptor(r, project, basis, roleCopies(r.Lease.Role, basis, copies))
}

func rebaseDescriptor(r RoleRecord, project string, basis RecoveryBasis, copies []MailboxCopy) (*Publish, *Batch, error) {
	state := r.Lease.Active.Projects[project]
	d := state.Retention
	if d == nil {
		return nil, nil, nil
	}
	subject, err := roleMailbox(r.Lease.Role, project)
	if err != nil {
		return nil, nil, err
	}
	if d.StreamID == basis.StreamID && (d.Through <= basis.Tail || lostMarkerAt(copies, subject, d.Through)) {
		return nil, nil, nil
	}
	from, through := d.From, d.Through
	id := rangeMarkerID(d.RangeID, basis.StreamID)
	if m := findCopy(copies, subject, id); m != nil {
		var body rangeMarkerBody
		if err := json.Unmarshal(m.Body, &body); err != nil || body.RangeID != d.RangeID || m.Sequence <= body.Tail {
			return nil, nil, &RecoveryRefusal{Sequence: m.Sequence, Err: fmt.Errorf("the lost marker of descriptor %s does not decode: %v", d.RangeID, err)}
		}
		from, through = min(d.From, body.Tail), m.Sequence
	} else if d.Through > basis.Tail {
		body, err := json.Marshal(rangeMarkerBody{RangeID: d.RangeID, StreamID: d.StreamID, From: d.From, Through: d.Through, Tail: basis.Tail})
		if err != nil {
			return nil, nil, err
		}
		headers := native.Headers{
			{Name: native.HeaderNatsMsgID, Value: id},
			{Name: native.HeaderMarker, Value: native.MarkerGap},
			{Name: native.HeaderGapKind, Value: native.GapKindLost},
			{Name: native.HeaderMailboxStreamID, Value: basis.StreamID},
			{Name: native.HeaderNatsTTL, Value: native.RoleCopyTTL},
		}
		p := NewPublish(WriteLossMarker, subject, id, headers, body)
		return &p, nil, nil
	}
	rangeID, err := native.GapRangeDigest(subject, basis.StreamID, from, through)
	if err != nil {
		return nil, nil, err
	}
	state.Retention = &RetentionDescriptor{From: from, Through: through, StreamID: basis.StreamID, RangeID: rangeID}
	next := r.Lease.Active.clone()
	next.Projects[project] = state
	write, err := r.write(WriteDescriptor, r.with(next))
	return nil, write, err
}

func lostMarkerAt(copies []MailboxCopy, subject string, seq uint64) bool {
	for _, c := range copies {
		if c.Subject == subject && c.Sequence == seq {
			return isMarker(c) && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindLost && headerValue(c.Headers, native.HeaderGapSeq) == ""
		}
	}
	return false
}

func (r *recovery) createForward() (*RecoveryStep, error) {
	if r.forward != nil || !r.in.Basis.Lossy {
		return nil, nil
	}
	outstanding := uint64(0)
	for _, record := range r.latest() {
		if openLegacyForward(record.send) {
			outstanding++
		}
	}
	_, batch, err := RebuildForward(ForwardRebuild{Generation: r.in.Basis.Generation, Outstanding: outstanding, Lossy: true, RecoveryStart: r.in.Basis.Start})
	return &RecoveryStep{Action: RecoverForward, Write: &batch}, err
}

func (r *recovery) evidencePending() (*RecoveryStep, error) {
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		if state.Pending == nil {
			continue
		}
		slot := *state.Pending
		record := r.slotRecord(project, slot)
		n := r.slotEvidence(slot)
		if r.setApart(&StoredCopy{Sequence: n.Sequence}) {
			continue
		}
		if n.Reason != NoticeLost && (passed(state, n.Sequence) || r.slotOriginal(project, &slot) != nil) {
			if step, err := r.keepIndex(record); err != nil || step != nil {
				return step, err
			}
			continue
		}
		var since time.Time
		var send *SendRecord
		if record != nil {
			send, since = &record.send, begun(record.send, record.send.OriginalCopy())
		}
		publish, bound, err := r.place(project, state, n, send, since)
		switch {
		case err != nil:
			return nil, err
		case publish != nil:
			return &RecoveryStep{Action: RecoverEvidence, Project: project, Publish: publish}, nil
		case bound == nil || n.Reason == NoticeLost || record == nil && bound.Sequence == n.Sequence || record != nil && bound.same(*record.send.Copy):
			if step, err := r.keepIndex(record); err != nil || step != nil {
				return step, err
			}
			continue
		}
		return r.bindSlot(project, state, record, *bound)
	}
	return nil, nil
}

func (r *recovery) slotRecord(project string, slot PendingSlot) *recoveredRecord {
	for i, record := range r.records {
		if record.generation == r.in.Basis.Generation && record.send.Project == project && slotNames(&slot, record.send) {
			return &r.records[i]
		}
	}
	return nil
}

func (r *recovery) slotEvidence(slot PendingSlot) PendingNotice {
	n := PendingNotice{}
	if slot.Notice != nil {
		n = *slot.Notice
	} else {
		f := slot.Refusal
		n = PendingNotice{PublicationID: f.PublicationID, Digest: f.Digest, IDHash: f.IDHash, Sequence: f.movesTo(), Reason: NoticeRefused, Nonce: f.Nonce}
	}
	n.EvidenceStreamID = r.in.Basis.StreamID
	return n
}

func (r *recovery) slotOriginal(project string, slot *PendingSlot) *MailboxCopy {
	var digest, streamID string
	var seq uint64
	switch {
	case slot == nil:
		return nil
	case slot.Notice != nil:
		digest, seq = slot.Notice.Digest, slot.Notice.Sequence
	default:
		digest, streamID, seq = slot.Refusal.Digest, slot.Refusal.StreamID, slot.Refusal.Sequence
	}
	c := dataCopyAt(r.copies, r.in.Basis, r.in.Role, project, seq)
	if c == nil || c.Digest.String() != digest || streamID != "" && storedStreamID(*c) != streamID {
		return nil
	}
	return c
}

func (r *recovery) place(project string, state ProjectState, n PendingNotice, s *SendRecord, since time.Time) (*Publish, *StoredCopy, error) {
	id := n.Reason
	if id == NoticeRefused {
		id = NoticeLost
	}
	if window := r.in.Basis.Start.Add(-contracts.DeliveryDuplicateWindow); window.Before(since) {
		since = window
	}
	marker, err := r.marker(project, n.Digest, id, since)
	if err != nil {
		return nil, nil, err
	}
	keep := n.Reason != NoticeLost && n.Sequence > 0 && n.Sequence <= r.in.Basis.Tail && r.undecided(project, state)
	switch {
	case marker != nil && (n.Sequence == 0 || s != nil && boundTo(*s, marker.copy) || marker.covers == 0 && (!keep || marker.copy.Sequence == n.Sequence)):
		return nil, marker.stored(), nil
	case marker != nil && marker.covers != 0 && marker.covers != n.Sequence:
		return nil, nil, &RecoveryRefusal{Sequence: marker.copy.Sequence, Err: fmt.Errorf("the expiry marker of %s names the copy at %d, not the one at %d", n.PublicationID, marker.covers, n.Sequence)}
	case marker != nil, keep && n.Reason == NoticeRefused:
		return nil, nil, nil
	}
	build := lostMarker
	if keep {
		build = func(role, project string, n PendingNotice, _ NoticeReason) (Publish, error) {
			return GapMarker(role, project, n)
		}
	}
	publish, err := build(r.in.Role, project, n, id)
	return &publish, nil, err
}

func begun(s SendRecord, original *StoredCopy) time.Time {
	if original == nil {
		return s.CreatedAt
	}
	return original.StoredAt
}

func (r *recovery) marker(project, digest string, id NoticeReason, since time.Time) (*scalarGap, error) {
	subject, err := roleMailbox(r.in.Role, project)
	if err != nil {
		return nil, err
	}
	for _, c := range slices.Backward(r.copies) {
		if c.Subject != subject || c.MsgID != markerID(digest, id) || headerValue(c.Headers, native.HeaderPublicationDigest) != digest || c.StoredAt.Before(since) {
			continue
		}
		g, ok := gapOf(c, digest)
		if !ok {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: errors.New("the message under a gap marker's id is not that marker")}
		}
		return &g, nil
	}
	return nil, nil
}

func (r *recovery) bindSlot(project string, state ProjectState, record *recoveredRecord, at StoredCopy) (*RecoveryStep, error) {
	kinds := []WriteKind{WritePendingSlot}
	if n := state.Pending.Notice; n != nil {
		notice := *n
		notice.Sequence, notice.EvidenceStreamID = at.Sequence, r.in.Basis.StreamID
		state.Pending, state.Floor = &PendingSlot{Notice: &notice}, max(state.Floor, at.Sequence)
		kinds = append(kinds, WriteFloor)
	} else {
		refusal := *state.Pending.Refusal
		refusal.Evidence = StreamPosition{StreamID: at.StreamID, Sequence: at.Sequence}
		state.Pending = &PendingSlot{Refusal: &refusal}
	}
	next := r.active().clone()
	next.Projects[project] = state
	value, err := EncodeLease(r.lease.with(next))
	if err != nil {
		return nil, err
	}
	ops := []KeyOp{UpdateOp(r.lease.Key, value, r.lease.Revision)}
	if record != nil {
		s := record.send
		s.Original, s.Copy = s.OriginalCopy(), &at
		more, writes, err := r.recordOps(*record, s)
		if err != nil {
			return nil, err
		}
		ops, kinds = append(ops, more...), append(kinds, writes...)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return &RecoveryStep{Action: RecoverEvidenceSlot, Project: project, Write: &batch}, nil
}

func (r *recovery) keepIndex(record *recoveredRecord) (*RecoveryStep, error) {
	if record == nil {
		return nil, nil
	}
	return r.write(RecoverIndex, *record, record.send)
}

func (r *recovery) write(action RecoveryAction, record recoveredRecord, want SendRecord) (*RecoveryStep, error) {
	ops, kinds, err := r.recordOps(record, want)
	if err != nil || len(ops) == 0 {
		return nil, err
	}
	if len(kinds) == 1 && kinds[0] == WriteIndexKey {
		action = RecoverIndex
	} else if want.Decision != nil && want.Decision.Owed {
		value, err := EncodeLease(r.lease.Lease)
		if err != nil {
			return nil, err
		}
		ops = append([]KeyOp{UpdateOp(r.lease.Key, value, r.lease.Revision)}, ops...)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	batch.UnknownSender = want.Unaddressed() && want.Decision != nil && !want.Decision.Owed &&
		(record.send.Decision == nil || record.send.Decision.Owed)
	return &RecoveryStep{Action: action, Project: want.Project, Write: &batch}, nil
}

func (r *recovery) recordOps(record recoveredRecord, want SendRecord) ([]KeyOp, []WriteKind, error) {
	key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: r.in.Basis.Generation, IDHash: record.idHash})
	if err != nil {
		return nil, nil, err
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &want})
	if err != nil {
		return nil, nil, err
	}
	open := want.State == SendStored || want.Decision != nil && want.Decision.Owed
	var ops []KeyOp
	var kinds []WriteKind
	if open && roleMailCopy(want) {
		index, err := IndexWrite(key, want, *want.Copy)
		if err != nil {
			return nil, nil, err
		}
		if !slices.ContainsFunc(r.in.Keys.Entries, func(e Entry) bool {
			return e.Key == index.Ops[0].Key && !e.Deleted && bytes.Equal(e.Value, index.Ops[0].Value)
		}) {
			ops, kinds = append(ops, index.Ops[0]), append(kinds, WriteIndexKey)
		}
	}
	switch current := record.generation == r.in.Basis.Generation; {
	case current && !bytes.Equal(value, record.value):
		ops, kinds = append(ops, UpdateOp(key, value, record.revision)), append(kinds, WriteAdmissionTransition)
	case !current && (open || !bytes.Equal(value, record.value)):
		ops, kinds = append(ops, CreateOp(key, value)), append(kinds, WriteGenerationCopy)
	}
	return ops, kinds, nil
}

func passed(state ProjectState, seq uint64) bool {
	return seq <= state.Handled || state.Retention.Covers(seq)
}

type recordTurn int

const (
	turnRetained recordTurn = iota
	turnRefusal
	turnRest
)

func (r *recovery) decideRetained() (*RecoveryStep, error) { return r.decideRecords(turnRetained) }

func (r *recovery) decideRefusals() (*RecoveryStep, error) { return r.decideRecords(turnRefusal) }

func (r *recovery) decideRest() (*RecoveryStep, error) { return r.decideRecords(turnRest) }

func (r *recovery) decideRecords(turn recordTurn) (*RecoveryStep, error) {
	for _, record := range r.latest() {
		if step, err := r.decideRecord(record, turn); err != nil || step != nil {
			return step, err
		}
	}
	return nil, nil
}

func (r *recovery) latest() []recoveredRecord {
	seen := map[string]bool{}
	var latest []recoveredRecord
	for _, record := range r.records {
		if seen[record.idHash] {
			continue
		}
		seen[record.idHash] = true
		if record.generation != r.in.Basis.Generation && record.send.State != SendSettled && record.send.State != SendEnded {
			continue
		}
		latest = append(latest, record)
	}
	slices.SortFunc(latest, func(x, y recoveredRecord) int { return cmp.Compare(x.idHash, y.idHash) })
	return latest
}

func (r *recovery) decideRecord(record recoveredRecord, turn recordTurn) (*RecoveryStep, error) {
	s := record.send
	state := r.active().Projects[s.Project]
	switch {
	case s.State == SendRefused, openAction(s), s.State != SendAccepting && s.State != SendEnded && !roleMailCopy(s), slotNames(state.Pending, s), r.toldAtItsStage(s), r.setApart(s.OriginalCopy()):
		return nil, nil
	}
	original := s.OriginalCopy()
	if s.State == SendAccepting {
		original = r.acceptedCopy(s)
	}
	retained := original != nil && r.holds(s, *original)
	d, err := r.identify(s, original, retained)
	due := turnRest
	switch {
	case err != nil:
		return nil, err
	case d != nil && retained:
		due = turnRetained
	case d != nil && d.Reason == NoticeRefused:
		due = turnRefusal
	}
	if due != turn {
		return nil, nil
	}
	if d == nil {
		if retained || s.State == SendAccepting || s.State == SendSettled {
			return nil, nil
		}
		switch received, known := r.received(state, *original); {
		case !known:
			return &RecoveryStep{Action: RecoverSequence, Project: s.Project, Sequence: original.Sequence}, nil
		case received:
			return r.keepIndex(&record)
		}
		d = &SendDecision{Reason: NoticeLost, Origin: LossRecovery, Nonce: newNonce(), ReadState: ReadUnknown}
	}
	digest, idHash, err := sendIdentity(s)
	if err != nil {
		return nil, err
	}
	n := PendingNotice{PublicationID: s.PublicationID, Digest: digest, IDHash: idHash, Reason: d.Reason, ReadState: d.ReadState, Nonce: d.Nonce, EvidenceStreamID: r.in.Basis.StreamID}
	if d.Reason == NoticeLost {
		return r.endLost(record, state, original, n, *d)
	}
	want := s
	if s.State == SendAccepting {
		if err := want.dropMessage(); err != nil {
			return nil, err
		}
		want.State, want.Copy, want.MarkerOnly = SendStored, original, original == nil
	}
	if original != nil {
		n.Sequence = want.Copy.Sequence
	}
	if !retained && (want.Copy == nil || !passed(state, want.Copy.Sequence)) {
		publish, bound, err := r.place(s.Project, state, n, &want, begun(s, original))
		if err != nil {
			return nil, err
		}
		if publish != nil {
			return &RecoveryStep{Action: RecoverRepairMarker, Project: s.Project, Publish: publish}, nil
		}
		if bound != nil && (want.Copy == nil || !bound.same(*want.Copy)) {
			want.Original, want.Copy = original, bound
		}
	}
	if d.Owed, err = r.owes(want, *d, n, retained); err != nil {
		return nil, err
	}
	if !d.Owed {
		want.State = SendSettled
	}
	want.Decision = d
	return r.write(RecoverDecision, record, want)
}

func (r *recovery) toldAtItsStage(s SendRecord) bool {
	d := s.Decision
	return s.Anchor != nil && d != nil && d.Reason == NoticeLost && !d.Owed && d.Evidence == nil && !s.Unaddressed() &&
		!slices.ContainsFunc(r.in.Lanes.Candidates, func(c ImportCandidate) bool {
			_, _, _, err := importOccurrences(c.Evidence)
			return err == nil && candidateAnchor(c.Evidence, s.Anchor)
		})
}

func (r *recovery) endLost(record recoveredRecord, state ProjectState, original *StoredCopy, n PendingNotice, d SendDecision) (*RecoveryStep, error) {
	want, lost := record.send, original
	if want.State == SendEnded {
		lost = nil
	}
	since := begun(want, original)
	if d.Evidence == nil || !passed(state, d.Evidence.Sequence) {
		publish, bound, err := r.place(want.Project, state, n, &want, since)
		if err != nil {
			return nil, err
		}
		if publish != nil {
			return &RecoveryStep{Action: RecoverLossMarker, Project: want.Project, Publish: publish, Lost: lost}, nil
		}
		d.Evidence = bound
	}
	d.Owed = !want.Unaddressed() && r.told(n, original, since, NoticeLost, d.Nonce) == nil
	action := RecoverDecision
	if want.State != SendEnded {
		action = RecoverLoss
		if want.State == SendAccepting {
			if err := want.dropMessage(); err != nil {
				return nil, err
			}
		}
		want.State, want.Copy, want.Original = SendEnded, nil, original
		want.Answer = &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonLost}
	}
	want.Decision = &d
	step, err := r.write(action, record, want)
	if step != nil {
		step.Lost = lost
	}
	return step, err
}

func (r *recovery) identify(s SendRecord, original *StoredCopy, retained bool) (*SendDecision, error) {
	digest, _, err := sendIdentity(s)
	if err != nil {
		return nil, err
	}
	since := begun(s, original)
	expired, err := r.marker(s.Project, digest, NoticeExpired, since)
	if err != nil {
		return nil, err
	}
	lost, err := r.marker(s.Project, digest, NoticeLost, since)
	if err != nil {
		return nil, err
	}
	letter, err := r.deadLetter(s, original)
	if err != nil {
		return nil, err
	}
	var nonces []string
	for _, marker := range []*scalarGap{expired, lost} {
		if marker != nil {
			nonces = append(nonces, marker.nonce)
		}
	}
	n := PendingNotice{PublicationID: s.PublicationID, Digest: digest}
	sent := r.told(n, original, since, "", nonces...)
	state := r.active().Projects[s.Project]
	d := SendDecision{ReadState: ReadUnknown}
	switch {
	case s.Decision != nil:
		d = *s.Decision
	case s.State == SendSettled:
		return nil, nil
	case expired != nil && (original == nil || expired.covers == 0 || expired.covers == original.Sequence):
		d.Reason = NoticeExpired
	case letter != nil:
		d.Reason = NoticeRefused
	case sent != nil && (sent.Reason != NoticeLost || !retained):
		d.Reason, d.Nonce = sent.Reason, noticeNonce(*sent)
	case lost != nil && !retained:
		d.Reason = NoticeLost
	case original != nil && state.Retention.Covers(original.Sequence), retained && original.Sequence <= state.Floor && !passed(state, original.Sequence):
		d.Reason = NoticeExpired
	default:
		return nil, nil
	}
	if d.Reason == NoticeLost && d.Origin == "" {
		d.Origin = LossRecovery
	}
	if d.Reason == NoticeRefused {
		if letter == nil && original == nil && sent != nil && sent.Original != nil {
			if letter, err = r.deadLetter(s, &StoredCopy{StreamID: sent.Original.StreamID, Sequence: sent.Original.Sequence}); err != nil {
				return nil, err
			}
		}
		facts := RefusalFacts{}
		if d.Refusal != nil {
			facts = *d.Refusal
		}
		if facts.Holder == "" && letter != nil {
			facts = refusalOf(*letter)
		}
		d.Refusal, d.ReadState = &facts, ""
	}
	marker := lost
	if d.Reason == NoticeExpired {
		marker = expired
	}
	if d.Nonce == "" || r.told(n, original, since, d.Reason, d.Nonce) == nil {
		switch same := r.told(n, original, since, d.Reason, nonces...); {
		case same != nil:
			d.Nonce = noticeNonce(*same)
		case d.Nonce == "" && marker != nil:
			d.Nonce = marker.nonce
		case d.Nonce == "":
			d.Nonce = newNonce()
		}
	}
	return &d, nil
}

func (r *recovery) owes(s SendRecord, d SendDecision, n PendingNotice, retained bool) (bool, error) {
	original := s.OriginalCopy()
	state, told := r.active().Projects[s.Project], s.Unaddressed() || r.told(n, original, begun(s, original), d.Reason, d.Nonce) != nil
	switch {
	case state.Retention.Covers(s.Copy.Sequence), s.MarkerOnly && (told || d.Reason == NoticeRefused):
		return false, nil
	case d.Owed, s.State == SendStored, !CopyDecided(state, s.Copy.Sequence), !told:
		return true, nil
	case d.Reason == NoticeRefused:
		letter, err := r.deadLetter(s, original)
		return d.Refusal.Holder != "" && letter == nil, err
	case !retained || passed(state, s.Copy.Sequence):
		return false, nil
	}
	marker, err := r.marker(s.Project, n.Digest, NoticeExpired, begun(s, original))
	return marker == nil, err
}

func (r *recovery) told(n PendingNotice, original *StoredCopy, since time.Time, reason NoticeReason, nonces ...string) *SentNotice {
	var placed *SentNotice
	for _, sent := range r.in.Notices {
		nonce := noticeNonce(sent)
		if !isNonce(nonce) || sent.MsgID != NoticeMsgID(n.PublicationID, nonce) || headerValue(sent.Headers, native.HeaderPublicationDigest) != n.Digest ||
			reason != "" && sent.Reason != reason {
			continue
		}
		if slices.Contains(nonces, nonce) {
			return &sent
		}
		if at := sent.Original; placed == nil && at != nil &&
			(original == nil && !sent.StoredAt.Before(since) || original != nil && at.StreamID == original.StreamID && at.Sequence == original.Sequence) {
			placed = &sent
		}
	}
	return placed
}

func noticeNonce(sent SentNotice) string {
	return sent.MsgID[strings.LastIndexByte(sent.MsgID, ':')+1:]
}

func (r *recovery) deadLetter(s SendRecord, original *StoredCopy) (*native.DeadLetter, error) {
	if original == nil {
		return nil, nil
	}
	c, letter, err := deadLetterOf(s.Role, s.Project, *original, r.in.DeadLetters, s.sentBy)
	if err != nil || c == nil {
		return nil, err
	}
	return &letter, nil
}

func (r *recovery) acceptedCopy(s SendRecord) *StoredCopy {
	digest, err := RecordDigest(s)
	if err != nil {
		return nil
	}
	for _, c := range r.copies {
		project, ok := copyProjectOf(s.Role, c)
		if ok && project == s.Project && c.Sequence <= r.in.Basis.Tail && c.isRoleCopy(digest, false) {
			return &StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt}
		}
	}
	return nil
}

func (r *recovery) holds(s SendRecord, original StoredCopy) bool {
	if exactCopy(r.copies, r.in.Basis, s, original) {
		return true
	}
	c := importCopyAt(r.copies, original)
	if c == nil || original.Sequence <= r.in.Basis.Tail || original.StreamID != r.in.Basis.StreamID || c.PublicationID != s.PublicationID {
		return false
	}
	project, ok := copyProjectOf(s.Role, *c)
	return ok && project == s.Project
}

func (r *recovery) received(state ProjectState, at StoredCopy) (received, known bool) {
	if at.Sequence > state.Handled {
		return false, true
	}
	for _, read := range r.in.Sequences {
		if read.StreamID == r.in.Basis.StreamID && read.Sequence == at.Sequence {
			return read.Empty, true
		}
	}
	return false, false
}

func (r *recovery) undecided(project string, state ProjectState) bool {
	return slices.ContainsFunc(r.copies, func(c MailboxCopy) bool {
		p, ok := copyProjectOf(r.in.Role, c)
		return ok && p == project && c.Sequence <= r.in.Basis.Tail && copyUndecided(state, c.Sequence, r.recordAt(c))
	})
}

func (r *recovery) recordAt(c MailboxCopy) *SendRecord {
	for i, held := range r.records {
		if s := held.send; held.generation == r.in.Basis.Generation && s.Copy != nil && s.Copy.Sequence == c.Sequence && s.PublicationID == c.PublicationID {
			return &r.records[i].send
		}
	}
	return nil
}

func storedStreamID(c MailboxCopy) string {
	return headerValue(c.Headers, native.HeaderMailboxStreamID)
}

func exactCopy(copies []MailboxCopy, basis RecoveryBasis, s SendRecord, at StoredCopy) bool {
	c := dataCopyAt(copies, basis, s.Role, s.Project, at.Sequence)
	return c != nil && storedStreamID(*c) == at.StreamID && c.PublicationID == s.PublicationID && c.StoredAt.Equal(at.StoredAt)
}

func (r *recovery) rebuildOrphans() (*RecoveryStep, error) {
	b := r.in.Basis
	counts, err := r.countingImports()
	if err != nil {
		return nil, err
	}
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > b.Tail {
			continue
		}
		state := r.active().Projects[project]
		pending := r.slotOriginal(project, state.Pending)
		slotted := pending != nil && pending.Sequence == c.Sequence
		open := slotted || !CopyDecided(state, c.Sequence)
		if r.named(c, open) {
			continue
		}
		key, record, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c)
		if err != nil {
			return nil, err
		}
		idHash := admissionIDHash(AdmissionRecord{Send: &record})
		if slices.ContainsFunc(r.records, func(held recoveredRecord) bool {
			return held.key == key || !open && held.idHash == idHash
		}) {
			continue
		}
		if r.inactive[key] {
			continue
		}
		if record.Anchor != nil && !counts[c.Sequence] {
			continue
		}
		if record.Rebuilt = r.serving == nil; !record.Rebuilt {
			record.AnsweredAt = r.in.Now.UTC()
		}
		value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &record})
		if err != nil {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: err}
		}
		index, err := IndexWrite(key, record, *record.Copy)
		if err != nil {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: err}
		}
		batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationCopy}, index.Ops[0], CreateOp(key, value))
		return &RecoveryStep{Action: RecoverRebuild, Project: project, Write: &batch}, nil
	}
	return nil, nil
}

type importedMessage struct {
	publicationID, statedSender    string
	eventID, source, sourceEventID string
}

func messageOf(s SendRecord) (importedMessage, bool) {
	source, err := s.NoticeInputs()
	return importedMessage{
		publicationID: s.PublicationID, statedSender: s.StatedSender,
		eventID: source.EventID, source: source.Source, sourceEventID: source.SourceEventID,
	}, err == nil
}

func (r *recovery) countingImports() (map[uint64]bool, error) {
	counts := map[uint64]bool{}
	if !r.in.Basis.Lossy && !r.imported() && r.lease.Lease.Undecided == nil {
		return counts, nil
	}
	held, named := map[importedMessage]bool{}, map[StreamPosition]bool{}
	for _, record := range r.records {
		s := record.send
		if original := s.OriginalCopy(); original != nil {
			named[StreamPosition{StreamID: original.StreamID, Sequence: original.Sequence}] = true
		}
		if message, ok := messageOf(s); ok && (s.Path != PathAction || s.Converted) {
			held[message] = true
		}
	}
	highest := map[importedMessage]uint64{}
	for _, c := range r.apart {
		if project, ok := copyProjectOf(r.in.Role, c); ok {
			if _, send, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c); err == nil && send.Anchor == nil {
				if message, ok := messageOf(send); ok {
					held[message] = true
				}
			}
		}
	}
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > r.in.Basis.Tail {
			continue
		}
		_, send, err := readRoleCopy(r.in.Basis.Generation, r.in.Role, project, c)
		if err != nil {
			return nil, err
		}
		message, ok := messageOf(send)
		if ok && send.Anchor == nil {
			held[message] = true
		}
		if !ok || send.Anchor == nil || named[StreamPosition{StreamID: storedStreamID(c), Sequence: c.Sequence}] || r.disposed[c.Sequence] ||
			importPassed(r.lease, project, c.Sequence) {
			continue
		}
		stands, err := originalStands(r.in.Lanes.Candidates, send)
		if err != nil {
			return nil, err
		}
		if !stands {
			highest[message] = max(highest[message], c.Sequence)
		}
	}
	for message, sequence := range highest {
		if !held[message] {
			counts[sequence] = true
		}
	}
	return counts, nil
}

func (r *recovery) named(c MailboxCopy, current bool) bool {
	return slices.ContainsFunc(r.records, func(held recoveredRecord) bool {
		at := held.send.OriginalCopy()
		return (!current || held.generation == r.in.Basis.Generation) && held.send.PublicationID == c.PublicationID && at != nil &&
			at.Sequence == c.Sequence && at.StreamID == storedStreamID(c)
	})
}

func markerNonce(c MailboxCopy) (string, error) {
	var body markerBody
	if err := json.Unmarshal(c.Body, &body); err != nil || !isNonce(body.Nonce) {
		return "", &RecoveryRefusal{Sequence: c.Sequence, Err: fmt.Errorf("the marker holds no nonce: %v", err)}
	}
	return body.Nonce, nil
}

func roleMailCopy(s SendRecord) bool {
	return (s.State == SendStored || s.State == SendSettled) && s.Copy != nil && (s.Path == PathCanonical || s.Converted)
}

func dataCopyAt(copies []MailboxCopy, basis RecoveryBasis, role, project string, seq uint64) *MailboxCopy {
	subject, err := roleMailbox(role, project)
	if err != nil || seq > basis.Tail {
		return nil
	}
	for _, c := range copies {
		if c.StreamID == basis.StreamID && c.Subject == subject && c.Sequence == seq && !isMarker(c) {
			return &c
		}
	}
	return nil
}

func findCopy(copies []MailboxCopy, subject, msgID string) *MailboxCopy {
	for _, c := range copies {
		if (subject == "" || c.Subject == subject) && c.MsgID == msgID {
			return &c
		}
	}
	return nil
}

// LossGapDigest returns the scalar GapDigest of a lost gap marker that the current history of basis
// holds on the role mailbox subject of role and project: the subject, the current stream identity
// and the marker's own actual sequence, with no reason and no old coordinate. It refuses a copy that
// is no lost gap marker of that subject and history, or that names a covered sequence or interval.
func LossGapDigest(role, project string, marker MailboxCopy, basis RecoveryBasis) (string, error) {
	subject, err := roleMailbox(role, project)
	if err != nil {
		return "", err
	}
	switch {
	case marker.Subject != subject || marker.StreamID != basis.StreamID:
		return "", fmt.Errorf("%w: the copy at %d is not on %s in the current history %s", ErrInvalidRequest, marker.Sequence, subject, basis.StreamID)
	case !isMarker(marker) || headerValue(marker.Headers, native.HeaderGapKind) != native.GapKindLost:
		return "", fmt.Errorf("%w: the copy at %d is no lost gap marker", ErrInvalidRequest, marker.Sequence)
	case headerValue(marker.Headers, native.HeaderGapSeq) != "" || headerValue(marker.Headers, native.HeaderGapFrom) != "" || headerValue(marker.Headers, native.HeaderGapThrough) != "":
		return "", fmt.Errorf("%w: the lost marker at %d names a covered sequence", ErrInvalidRequest, marker.Sequence)
	}
	return native.GapDigest(subject, basis.StreamID, marker.Sequence)
}
