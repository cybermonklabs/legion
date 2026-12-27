package rolelease

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrRecoveryRefused refuses a recovery's readiness: a retained role copy whose stored-role wrapper
// does not decode or attribute, or a message under a gap marker's id that is not that marker.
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
// and before it stores any loss marker: the mailbox stream's current identity, its recovered tail T
// (the stream's last sequence at the capture), whether the recovery can lose acknowledged lease
// writes, and the recovery's start.
type RecoveryBasis struct {
	Generation uint64
	StreamID   string
	Tail       uint64
	Lossy      bool
	Start      time.Time
}

// CaptureRecovery captures the basis of a recovery into generation from info, the leader's read of
// the mailbox stream. The caller reads info after it holds admission and before the recovery stores
// any marker, so no marker lies at or below the tail.
func CaptureRecovery(generation uint64, info MailboxInfo, lossy bool, start time.Time) (RecoveryBasis, error) {
	switch {
	case generation == 0 || generation > MaxCounter:
		return RecoveryBasis{}, fmt.Errorf("%w: %d is no generation", ErrInvalidRequest, generation)
	case !isStreamID(info.StreamID):
		return RecoveryBasis{}, fmt.Errorf("%w: %q is no stream identity", ErrInvalidRequest, info.StreamID)
	case info.LastSequence > MaxCounter:
		return RecoveryBasis{}, fmt.Errorf("%w: the tail %d is above 2^53-1", ErrInvalidRequest, info.LastSequence)
	case !RecordTime(start).valid():
		return RecoveryBasis{}, fmt.Errorf("%w: the recovery start %s is no record time", ErrInvalidRequest, start)
	}
	return RecoveryBasis{Generation: generation, StreamID: info.StreamID, Tail: info.LastSequence, Lossy: lossy, Start: start.UTC()}, nil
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
	out := CopyPlan{Aborted: plan.Aborted}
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

// RecoveryInput is what the recovery decisions read of one role after its move's copy: the basis,
// the role key, the read of the role's lease in the recovery generation, a leader listing of the
// lease bucket that holds the recovery generation's keys and the earlier generations' admission
// records, the leader-stored records of the role's mailbox subjects in sequence order, the
// leader-stored role dead letters of its projects, and the leader-stored sender notices of the
// role's sends. Read certifies that each of these lists was read whole; without it no recovery
// decides or is ready, and the step is RecoverStages, since a copy that a partial list omits reads as
// lost, and an absent marker, dead letter or notice is stored again. Sequences holds the reads that
// RecoverSequence steps asked for, and starts empty.
//
// The rest is of the role's old path, and a recovery that can lose acknowledged writes or that finds
// no lease needs it. Activation is the
// recovery's own activation id for the role: a retry and another replica of the same recovery
// give the same one, and every other recovery another. Fence is the read of the role's fence
// subject, Lanes the scan of its old lanes, Actions the evidence that RecoverActionRead steps asked
// for, and Now the recovery's time.
type RecoveryInput struct {
	Basis       RecoveryBasis
	Role        string
	Lease       LeaseRead
	Keys        Listing
	Copies      []MailboxCopy
	DeadLetters []MailboxCopy
	Notices     []SentNotice
	Sequences   []SequenceRead
	Read        bool
	Activation  string
	Fence       FenceLog
	Lanes       RecoveryLanes
	Actions     []RecoveryActionRead
	Now         time.Time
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
// can serve, or that keeps no lease; DecideOwed finishes what its records owe.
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
// unknown past can owe its sender, and Unguard ends the guard of a role that keeps no lease. Restage
// binds the stages of the import that a restored lease holds to the recovery. Disposal removes a
// stage that the scan does not take: the copy that Delete names, then its keys. ImportCopy stores an
// original's canonical copy, Import and Coverage stage its records, and Lease, for a guard, or
// Commit, for a restored lease, commits them. Mark stores the recovery's commit mark, Action decides
// an open legacy SEND, Retire ends an original's old transport, and ImportCompletion clears one
// stage and, last, the pending import.
const (
	RecoverStages           RecoveryAction = "read_stages"
	RecoverFenceRead        RecoveryAction = "read_fence"
	RecoverLanes            RecoveryAction = "read_lanes"
	RecoverActionRead       RecoveryAction = "read_action"
	RecoverGuard            RecoveryAction = "guard"
	RecoverFence            RecoveryAction = "fence"
	RecoverStageDebt        RecoveryAction = "stage_debt"
	RecoverUnguard          RecoveryAction = "remove_guard"
	RecoverRestage          RecoveryAction = "restage_import"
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

// RecoveryStep is one step of a recovery: its action and the project it concerns, with the batch to
// apply, the message to publish or the mailbox copy to delete. A Fence and a Mark are published on
// the notification stream, and every other message in the mailbox stream; an ImportCopy keeps the
// condition that it states, and a marker is bound by BindRoleGapPredecessor. A step that names
// none of them asks for a read. Lost holds, as diagnostics only, the old coordinates of a lost copy.
// Sequence is the one that a RecoverSequence step asks for, and Key the admission key that a step of
// the old path concerns.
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
	deleted    bool
	value      []byte
	send       SendRecord
}

type recovery struct {
	in         RecoveryInput
	lease      RoleRecord
	activation string
	proved     bool
	records    []recoveredRecord
	inactive   map[string]bool
	forward    *ForwardRead
	copies     []MailboxCopy
}

// DecideRecovery decides the next step of one role's recovery before it serves, after its move's
// copy; the caller applies it, reads again and decides again until Ready, and only then completes
// the move and serves. Each step is conditioned on the revisions read or stored under a stable id,
// so a crash repeats or finds it. Readiness waits for no notice.
//
// A recovery that can lose acknowledged writes first closes the role's old path and takes its mail,
// since a lost lease let that path accept messages, and a restored one does not show them. A role
// with no lease gets the recovery's guard, and every role its own fence; only then are its old lanes
// scanned, so no old-path write follows the scan. A guarded role had a lease where its fence subject
// holds any commit mark, where a record, a copy, a marker or a dead letter stands that only a leased
// role makes, or where the scan proves the original of an imported copy gone before its deadline; an
// imported copy or a lost marker alone proves nothing. Without that proof the role keeps no lease:
// each staged copy that is not known to be uncommitted leaves its debt in its record, and the guard
// goes. With it, and for every restored lease, the recovery imports each eligible original as a
// first move does, joins one whose message has a canonical copy or record, commits them by one
// compare-and-set of the lease, stores its own commit mark, and only then retires the originals. An
// import that a restored lease already holds is finished first, under the recovery's mark, and the
// role's own repairs precede the new copies, so no marker, floor or descriptor of the repair
// passes one. Open legacy SENDs take a move's decision, and an imported copy past its original
// deadline is decided expired, so it is never delivered.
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
// key of its publication id alone for an imported copy's wrapper, which keeps no caller. A copy
// whose wrapper does not decode or attribute, or a message under a marker's id that is not that
// marker, refuses readiness with its sequence.
func DecideRecovery(in RecoveryInput) (RecoveryStep, error) {
	if !in.Read {
		return RecoveryStep{Action: RecoverStages}, nil
	}
	r, err := readRecovery(in)
	if err != nil {
		return RecoveryStep{}, err
	}
	decisions, err := r.order()
	if err != nil {
		return RecoveryStep{}, err
	}
	for _, decide := range decisions {
		step, err := decide()
		if err != nil || step != nil {
			return derefStep(step), err
		}
	}
	return RecoveryStep{Action: RecoverReady}, nil
}

func derefStep(s *RecoveryStep) RecoveryStep {
	if s == nil {
		return RecoveryStep{}
	}
	return *s
}

func readRecovery(in RecoveryInput) (*recovery, error) {
	b := in.Basis
	switch {
	case b.Generation == 0 || !isStreamID(b.StreamID):
		return nil, fmt.Errorf("%w: the recovery basis %+v is not captured", ErrInvalidRequest, b)
	case !isRoleKeyToken(in.Role):
		return nil, fmt.Errorf("%w: %q is no role key", ErrInvalidRequest, in.Role)
	}
	info, err := keyOf(KindLease, in.Lease.Key)
	if err != nil {
		return nil, err
	}
	if info.Generation != b.Generation || info.Role != in.Role {
		return nil, fmt.Errorf("%w: the lease read %s is not of role %s in generation %d", ErrInvalidRequest, in.Lease.Key, in.Role, b.Generation)
	}
	lease, err := in.Lease.Record()
	if err != nil {
		return nil, err
	}
	r := &recovery{in: in, lease: lease, activation: in.Activation, proved: lease.State == RecordActive, inactive: map[string]bool{}}
	if pending := r.pendingImport(); pending != "" && pending != in.Activation {
		r.activation = RecoveryPriorActivation(in.Activation)
	}
	for _, e := range in.Keys.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		switch {
		case e.Deleted && info.Kind == KindAdmission:
			r.records = append(r.records, recoveredRecord{key: e.Key, idHash: info.IDHash, generation: info.Generation, deleted: true})
		case e.Deleted:
		case info.Kind == KindForward && info.Generation == b.Generation:
			record, err := DecodeForwardRecord(e.Key, e.Value)
			if err != nil {
				return nil, err
			}
			r.forward = &ForwardRead{Record: record, Revision: e.Revision}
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
			}
		}
	}
	slices.SortFunc(r.records, func(x, y recoveredRecord) int {
		return cmp.Or(cmp.Compare(y.generation, x.generation), cmp.Compare(x.key, y.key))
	})
	r.copies = roleCopies(in.Role, b, in.Copies)
	return r, nil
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
	for _, c := range r.copies {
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
		marker, write, err := rebaseDescriptor(r.lease, project, r.in.Basis, r.copies)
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
		record := r.slotRecord(slot)
		n := r.slotEvidence(slot)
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

func (r *recovery) slotRecord(slot PendingSlot) *recoveredRecord {
	for i, record := range r.records {
		if !record.deleted && record.generation == r.in.Basis.Generation && slotNames(&slot, record.send) {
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
		if record.deleted || record.generation != r.in.Basis.Generation && record.send.State != SendSettled && record.send.State != SendEnded {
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
	case s.State == SendRefused, openAction(s), s.State != SendAccepting && s.State != SendEnded && !roleMailCopy(s), slotNames(state.Pending, s):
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
		if ok && project == s.Project && c.Sequence <= r.in.Basis.Tail && c.MsgID == native.RoleCopyMsgIDPrefix+digest.String() && c.Digest == digest {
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
		if s := held.send; !held.deleted && held.generation == r.in.Basis.Generation && s.Copy != nil && s.Copy.Sequence == c.Sequence && s.PublicationID == c.PublicationID {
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
		key, record, err := r.orphanRecord(project, c)
		if err != nil {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: err}
		}
		idHash := admissionIDHash(AdmissionRecord{Send: &record})
		if slices.ContainsFunc(r.records, func(held recoveredRecord) bool {
			return held.key == key && !held.deleted || !open && held.idHash == idHash
		}) {
			continue
		}
		if r.inactive[key] || r.awaitsImport(record.Anchor) {
			continue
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

func (r *recovery) named(c MailboxCopy, current bool) bool {
	return slices.ContainsFunc(r.records, func(held recoveredRecord) bool {
		at := held.send.OriginalCopy()
		return (!current || held.generation == r.in.Basis.Generation) && held.send.PublicationID == c.PublicationID && at != nil &&
			at.Sequence == c.Sequence && at.StreamID == storedStreamID(c)
	})
}

func (r *recovery) orphanRecord(project string, c MailboxCopy) (string, SendRecord, error) {
	envelope, wrapper, err := DecodeStoredRoleCopy(c.Body)
	if err != nil {
		return "", SendRecord{}, err
	}
	switch {
	case wrapper.Role != r.in.Role || wrapper.Project != project:
		return "", SendRecord{}, fmt.Errorf("the wrapper names role %q and project %q, and the copy lies on %s", wrapper.Role, wrapper.Project, c.Subject)
	case wrapper.PublicationID != c.PublicationID:
		return "", SendRecord{}, fmt.Errorf("the wrapper names publication %q, and the copy carries %q", wrapper.PublicationID, c.PublicationID)
	case !isStreamID(storedStreamID(c)):
		return "", SendRecord{}, fmt.Errorf("the copy's stored stream identity %q is not 32 lowercase hex characters", storedStreamID(c))
	}
	origin, originProject := headerValue(c.Headers, native.HeaderOriginSubject), headerValue(c.Headers, native.HeaderOriginProject)
	if (project == contracts.NoProject && originProject != "") || (project != contracts.NoProject && originProject != project) {
		return "", SendRecord{}, fmt.Errorf("the copy's origin project %q is not the wrapper's %q", originProject, project)
	}
	stated := native.StatedSender(envelope)
	digest, err := native.ComputePublicationDigest(stated, native.MsgIDPublicationID(wrapper.PublicationID), origin)
	if err != nil {
		return "", SendRecord{}, err
	}
	if digest != c.Digest || c.MsgID != native.RoleCopyMsgIDPrefix+digest.String() {
		return "", SendRecord{}, fmt.Errorf("the copy's id %q and digest are not those of the wrapper's publication from %q", c.MsgID, origin)
	}
	record := SendRecord{
		State: SendStored, PublicationID: wrapper.PublicationID, StatedSender: stated, SenderKind: wrapper.SenderKind,
		Route: wrapper.Route, Caller: wrapper.Caller, Role: wrapper.Role, Project: wrapper.Project, Path: PathCanonical,
		OriginSubject: origin, Copy: &StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt},
		CreatedAt: c.StoredAt, ReadUnknown: true, Anchor: wrapper.Anchor, Answer: &wrapper.Answer,
	}
	source, err := noticeSourceOf(envelope)
	if err != nil {
		return "", SendRecord{}, err
	}
	record.Source = &source
	if wrapper.SenderKind == CallerDaemon {
		var fields struct {
			Summary   string `json:"payload_summary"`
			Payload   string `json:"payload"`
			DedupeKey string `json:"dedupe_key"`
		}
		if err := json.Unmarshal(envelope, &fields); err != nil {
			return "", SendRecord{}, fmt.Errorf("the daemon's canonical envelope does not decode: %w", err)
		}
		record.Notice = &DaemonNotice{Topic: wrapper.DaemonTopic, Summary: fields.Summary, Payload: fields.Payload, DedupeKey: fields.DedupeKey}
	}
	key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: r.in.Basis.Generation, IDHash: admissionIDHash(AdmissionRecord{Send: &record})})
	return key, record, err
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
