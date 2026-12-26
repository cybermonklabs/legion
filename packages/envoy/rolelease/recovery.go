package rolelease

import (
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
// does not decode or attribute, or a pending decision whose evidence no surviving record names.
var ErrRecoveryRefused = errors.New("rolelease: the recovery refuses readiness")

// RecoveryRefusal is a refusal of a recovery's readiness at the leader-stored role copy of
// Sequence, or, where Sequence is 0, at the pending decision of PublicationID, and why.
type RecoveryRefusal struct {
	Sequence      uint64
	PublicationID string
	Err           error
}

func (e *RecoveryRefusal) Error() string {
	if e.Sequence > 0 {
		return fmt.Sprintf("rolelease: the recovery refuses readiness at the role copy %d: %v", e.Sequence, e.Err)
	}
	return fmt.Sprintf("rolelease: the recovery refuses readiness at the pending decision of %q: %v", e.PublicationID, e.Err)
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
// an owner whose claimed copy the current history does not hold at or below T. A copied stored
// record of the role mailbox whose exact copy the current history holds at or below T, the copy
// whose stored stream identity (its Envoy-Mailbox-Stream-Id header), sequence, publication id and
// stored time are the record's, keeps its coordinates and its index key, whatever the stream's
// current identity; one whose copy it lacks keeps its old coordinates as diagnostics and loses its
// index key, so the old sequence becomes no new index, position or predecessor. A lossy recovery
// marks every copied unsettled SEND record read_state unknown and moves an unswitched fwd barrier
// to the recovery start.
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
	retained := !roleMailCopy(send) || exactCopy(copies, basis, send)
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

// RecoveryInput is what the recovery decisions read of one role after its move's copy: the basis,
// the role key, the read of the role's lease in the recovery generation, a leader listing of the
// lease bucket that holds the recovery generation's keys and the earlier generations' admission
// records, the leader-stored records of the role's mailbox subjects in sequence order, and the
// leader-stored sender notices that the service read under the ids of the role's notices.
type RecoveryInput struct {
	Basis   RecoveryBasis
	Role    string
	Lease   LeaseRead
	Keys    Listing
	Copies  []MailboxCopy
	Notices []MailboxCopy
}

// RecoveryAction is what one step of a recovery does.
type RecoveryAction string

// The steps of a recovery. DecideRecovery takes the steps before serving, in this order. Lease
// creates the vacant lease of a role whose lease the recovery lost, with every recovered project,
// which fences the role from the legacy fallback before anything is rebuilt; Projects adds the
// recovered projects that a restored lease lacks. Range stores the current-history lost marker of
// a descriptor that ends above T, and Rebase moves a descriptor onto the current history. Forward
// creates a missing fwd record at the recovery start. Evidence stores the one current-history lost
// marker of a pending notice or recipient refusal whose original vanished, and EvidenceSlot records
// that marker in the slot. LossMarker stores the lost marker of a stored record whose copy the
// current history lacks, of a restored lost notice, or of a record that a recovery ended refused
// lost whose marker a later restore dropped, and Loss ends that stored record refused lost.
// Rebuild creates a missing stored admission from its copy's wrapper, and RepairMarker stores an
// expired copy's missing marker again under its id. Ready is a role that can serve. After serving,
// DecideRecoveryNotices takes the rest: LossNotice installs an ended record's lost notice in its
// project's slot, Drain names a project whose slot the ordinary pass drains first, RepairNotice
// sends an expired copy's missing notice under its id, and Done is a recovery with nothing left.
const (
	RecoverLease        RecoveryAction = "create_lease"
	RecoverProjects     RecoveryAction = "grow_projects"
	RecoverRange        RecoveryAction = "range_marker"
	RecoverRebase       RecoveryAction = "rebase_descriptor"
	RecoverForward      RecoveryAction = "forward"
	RecoverEvidence     RecoveryAction = "evidence_marker"
	RecoverEvidenceSlot RecoveryAction = "evidence_slot"
	RecoverLossMarker   RecoveryAction = "loss_marker"
	RecoverLoss         RecoveryAction = "loss"
	RecoverRebuild      RecoveryAction = "rebuild"
	RecoverRepairMarker RecoveryAction = "repair_marker"
	RecoverReady        RecoveryAction = "ready"
	RecoverLossNotice   RecoveryAction = "loss_notice"
	RecoverDrain        RecoveryAction = "drain"
	RecoverRepairNotice RecoveryAction = "repair_notice"
	RecoverDone         RecoveryAction = "done"
)

// RecoveryStep is one step of a recovery: its action and the project it concerns, with the batch to
// apply, the marker to publish in the mailbox stream, or the pending slot whose sender notice the
// role service builds and publishes with SenderNotice. Lost holds, as diagnostics only, the old
// coordinates of a lost copy.
type RecoveryStep struct {
	Action  RecoveryAction
	Project string
	Write   *Batch
	Publish *Publish
	Slot    *PendingSlot
	Lost    *StoredCopy
}

type recoveredRecord struct {
	key        string
	idHash     string
	revision   uint64
	generation uint64
	send       SendRecord
}

type recovery struct {
	in      RecoveryInput
	lease   RoleRecord
	records []recoveredRecord
	forward bool
	copies  []MailboxCopy
}

// DecideRecovery decides the next step of one role's recovery before it serves, after its move's
// copy; the caller applies it, reads again and decides again until Ready, and only then completes
// the move and serves. Each step is conditioned on the revisions read or stored under a stable id,
// so a crash repeats or finds it. Readiness needs every current-history lost marker stored and
// recorded, and no notice: the lease and its recovered projects; each descriptor rebased onto the
// current history, through a lost marker where it ends above T, before any other marker; fwd; each
// pending notice or recipient refusal whose original vanished, kept with its committed reason and
// nonce and evidenced by one current-history lost marker that its slot records; each surviving
// stored record whose exact copy, matched by the stream identity stored with the copy and never by
// the stream's current identity, the current history lacks, given its lost marker and ended
// refused lost; each retained role data copy through T whose key holds no record in the recovery
// generation, rebuilt from its wrapper with read_state unknown and the origin subject of the
// copy's Envoy-Origin-Subject header, under the key of the wrapper's verified sending caller, or
// under the key of its publication id alone for an imported copy's wrapper, which keeps no caller;
// each expired copy's missing marker, stored again under its stable id; each restored lost
// notice's marker; and the marker of each publication whose latest record, in the recovery
// generation or an earlier one that the move did not carry it from, a recovery ended refused lost,
// which the current history lacks while no notice of the record is stored, again under its stable
// id. A copy whose wrapper does not decode or attribute refuses readiness with its sequence.
func DecideRecovery(in RecoveryInput) (RecoveryStep, error) {
	r, err := readRecovery(in)
	if err != nil {
		return RecoveryStep{}, err
	}
	switch r.lease.State {
	case RecordAbsent:
		projects := r.recoveredProjects()
		if len(projects) == 0 {
			return RecoveryStep{Action: RecoverReady}, nil
		}
		return r.createLease(projects)
	case RecordPrepared, RecordQuiesced:
		return RecoveryStep{}, fmt.Errorf("%w: the role's lease in the recovery generation is Activating", ErrRecordState)
	}
	for _, decide := range []func() (*RecoveryStep, error){r.growProjects, r.rebaseDescriptors, r.createForward, r.evidencePending, r.decideLosses, r.rebuildOrphans, r.repairMarkers, r.storeLossMarkers} {
		step, err := decide()
		if err != nil || step != nil {
			return derefStep(step), err
		}
	}
	return RecoveryStep{Action: RecoverReady}, nil
}

// DecideRecoveryNotices decides the next step of a role's recovery after it serves: the notices
// that readiness does not wait for. A publication whose latest record, in the recovery generation
// or an earlier one, a recovery ended refused lost, whose lost marker stands and whose notice under
// the marker's nonce is not stored, gets its lost notice installed with that nonce once its
// project's slot is free, and the ordinary pending-notice pass sends it; a busy slot answers
// Drain. An expired copy whose marker stands with no notice under the marker's nonce gets that
// notice. Done is a recovery with nothing left.
func DecideRecoveryNotices(in RecoveryInput) (RecoveryStep, error) {
	r, err := readRecovery(in)
	if err != nil || r.lease.State != RecordActive {
		return RecoveryStep{Action: RecoverDone}, err
	}
	b := in.Basis
	busy := ""
	for _, record := range r.latestEnded() {
		s := record.send
		marker, err := r.lossMarker(s.Project, s, newNonce(), NoticeLost)
		if err != nil {
			return RecoveryStep{}, err
		}
		found := findStored(r.copies, marker)
		if found == nil {
			continue
		}
		nonce, err := markerNonce(*found)
		if err != nil {
			return RecoveryStep{}, err
		}
		if findCopy(in.Notices, "", NoticeMsgID(s.PublicationID, nonce)) != nil {
			continue
		}
		state, held := r.active().Projects[s.Project]
		if state.Pending != nil {
			if !r.owns(state.Pending, record) && busy == "" {
				busy = s.Project
			}
			continue
		}
		kinds := []WriteKind{WritePendingSlot}
		if !held {
			state = ProjectState{StreamID: b.StreamID}
			kinds = append(kinds, WriteLeaseGrowth)
		}
		state.Pending = &PendingSlot{Notice: &PendingNotice{PublicationID: s.PublicationID, Reason: NoticeLost, ReadState: ReadUnknown, Nonce: nonce, EvidenceStreamID: b.StreamID}}
		next := r.active().clone()
		next.Projects[s.Project] = state
		value, err := EncodeLease(r.lease.with(next))
		if err != nil {
			return RecoveryStep{}, err
		}
		batch := NewBatch(LeaseBucket, kinds, UpdateOp(r.lease.Key, value, r.lease.Revision))
		return RecoveryStep{Action: RecoverLossNotice, Project: s.Project, Write: &batch}, nil
	}
	for _, c := range r.expiredCopies() {
		project, _ := copyProjectOf(in.Role, c)
		probe, marker, err := r.expiryMarker(project, c)
		if err != nil {
			return RecoveryStep{}, err
		}
		found := findStored(r.copies, marker)
		if found == nil {
			continue
		}
		if probe.Nonce, err = markerNonce(*found); err != nil {
			return RecoveryStep{}, err
		}
		if findCopy(in.Notices, "", NoticeMsgID(probe.PublicationID, probe.Nonce)) == nil {
			return RecoveryStep{Action: RecoverRepairNotice, Project: project, Slot: &PendingSlot{Notice: &probe}}, nil
		}
	}
	if busy != "" {
		return RecoveryStep{Action: RecoverDrain, Project: busy}, nil
	}
	return RecoveryStep{Action: RecoverDone}, nil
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
	r := &recovery{in: in, lease: lease}
	for _, e := range in.Keys.Entries {
		if e.Deleted {
			continue
		}
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		switch {
		case info.Kind == KindForward && info.Generation == b.Generation:
			r.forward = true
		case info.Kind == KindAdmission:
			record, err := DecodeAdmissionRecord(e.Key, e.Value)
			if err != nil {
				return nil, err
			}
			if record.Send != nil && record.Send.Role == in.Role {
				r.records = append(r.records, recoveredRecord{key: e.Key, idHash: info.IDHash, revision: e.Revision, generation: info.Generation, send: *record.Send})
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

func (r *recovery) createLease(projects []string) (RecoveryStep, error) {
	b := r.in.Basis
	active := &Active{Pair: Pair{Generation: b.Generation}, Side: SideListener, LegacyConservative: true, Projects: map[string]ProjectState{}}
	for _, project := range projects {
		active.Projects[project] = ProjectState{StreamID: b.StreamID}
	}
	value, err := EncodeLease(Lease{Generation: b.Generation, Role: r.in.Role, Active: active})
	if err != nil {
		return RecoveryStep{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationCopy}, CreateOp(r.lease.Key, value))
	return RecoveryStep{Action: RecoverLease, Write: &batch}, nil
}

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

func isLostMarker(c MailboxCopy) bool {
	return isMarker(c) && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindLost && headerValue(c.Headers, native.HeaderGapSeq) == ""
}

func lostMarkerAt(copies []MailboxCopy, subject string, seq uint64) bool {
	for _, c := range copies {
		if c.Subject == subject && c.Sequence == seq {
			return isLostMarker(c)
		}
	}
	return false
}

func evidenceAt(copies []MailboxCopy, subject string, seq uint64, nonce string) bool {
	for _, c := range copies {
		if c.Subject == subject && c.Sequence == seq {
			got, err := markerNonce(c)
			return isLostMarker(c) && err == nil && got == nonce
		}
	}
	return false
}

func (r *recovery) createForward() (*RecoveryStep, error) {
	if r.forward || !r.in.Basis.Lossy {
		return nil, nil
	}
	_, batch, err := RebuildForward(ForwardRebuild{Generation: r.in.Basis.Generation, Lossy: true, RecoveryStart: r.in.Basis.Start})
	return &RecoveryStep{Action: RecoverForward, Write: &batch}, err
}

func (r *recovery) evidencePending() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		subject, err := roleMailbox(r.in.Role, project)
		if err != nil {
			return nil, err
		}
		var publication, nonce string
		reason := NoticeLost
		switch slot := state.Pending; {
		case slot == nil:
			continue
		case slot.Notice != nil:
			n := slot.Notice
			if n.Sequence == 0 || r.retained(project, n.Sequence, n.PublicationID) || state.Floor >= n.Sequence && evidenceAt(r.copies, subject, n.Sequence, n.Nonce) {
				continue
			}
			publication, nonce, reason = n.PublicationID, n.Nonce, n.Reason
		case slot.Refusal != nil:
			f := slot.Refusal
			if r.retained(project, f.Sequence, f.PublicationID) || f.Evidence.StreamID == b.StreamID && evidenceAt(r.copies, subject, f.Evidence.Sequence, f.Nonce) {
				continue
			}
			publication, nonce = f.PublicationID, f.Nonce
		}
		record, ok := r.slotOwner(state.Pending)
		if !ok {
			return nil, &RecoveryRefusal{PublicationID: publication, Err: errors.New("no surviving record names its publication")}
		}
		marker, err := r.lossMarker(project, record.send, nonce, reason)
		if err != nil {
			return nil, err
		}
		found := findStored(r.copies, marker)
		if found == nil {
			return &RecoveryStep{Action: RecoverEvidence, Project: project, Publish: &marker}, nil
		}
		kinds := []WriteKind{WritePendingSlot}
		if n := state.Pending.Notice; n != nil {
			notice := *n
			notice.Sequence, notice.EvidenceStreamID = found.Sequence, b.StreamID
			state.Pending = &PendingSlot{Notice: &notice}
			state.Floor = max(state.Floor, found.Sequence)
			kinds = append(kinds, WriteFloor)
		} else {
			refusal := *state.Pending.Refusal
			refusal.Evidence = StreamPosition{StreamID: b.StreamID, Sequence: found.Sequence}
			state.Pending = &PendingSlot{Refusal: &refusal}
		}
		return r.recordEvidence(project, state, record, *found, kinds)
	}
	return nil, nil
}

func (r *recovery) recordEvidence(project string, state ProjectState, record recoveredRecord, marker MailboxCopy, kinds []WriteKind) (*RecoveryStep, error) {
	next := r.active().clone()
	next.Projects[project] = state
	value, err := EncodeLease(r.lease.with(next))
	if err != nil {
		return nil, err
	}
	ops := []KeyOp{UpdateOp(r.lease.Key, value, r.lease.Revision)}
	if s := record.send; record.generation == r.in.Basis.Generation && s.State == SendStored && roleMailCopy(s) {
		s.Copy = &StoredCopy{StreamID: marker.StreamID, Sequence: marker.Sequence, StoredAt: marker.StoredAt}
		index, err := IndexWrite(record.key, s, *s.Copy)
		if err != nil {
			return nil, err
		}
		op, err := sendOp(record.key, record.revision, s)
		if err != nil {
			return nil, err
		}
		kinds, ops = append(kinds, WriteIndexKey, WriteAdmissionTransition), append(ops, index.Ops[0], op)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return &RecoveryStep{Action: RecoverEvidenceSlot, Project: project, Write: &batch}, nil
}

func (r *recovery) retained(project string, seq uint64, publicationID string) bool {
	c := dataCopyAt(r.copies, r.in.Basis, r.in.Role, project, seq)
	return c != nil && c.PublicationID == publicationID
}

func (r *recovery) lossMarker(project string, record SendRecord, nonce string, reason NoticeReason) (Publish, error) {
	digest, err := RecordDigest(record)
	if err != nil {
		return Publish{}, err
	}
	marker, err := GapMarker(r.in.Role, project, PendingNotice{PublicationID: record.PublicationID, Reason: NoticeLost, ReadState: ReadUnknown, Nonce: nonce, EvidenceStreamID: r.in.Basis.StreamID}, digest)
	if err != nil {
		return Publish{}, err
	}
	id := MarkerMsgID(digest, reason)
	marker.MsgID = id
	marker.Headers = slices.Clone(marker.Headers)
	for i, h := range marker.Headers {
		if h.Name == native.HeaderNatsMsgID {
			marker.Headers[i].Value = id
		}
	}
	return marker, nil
}

func (r *recovery) decideLosses() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, record := range r.records {
		s := record.send
		if record.generation != b.Generation || s.State != SendStored || !roleMailCopy(s) || exactCopy(r.copies, b, s) {
			continue
		}
		if r.owns(r.active().Projects[s.Project].Pending, record) {
			continue
		}
		old := *s.Copy
		marker, err := r.lossMarker(s.Project, s, newNonce(), NoticeLost)
		if err != nil {
			return nil, err
		}
		if findStored(r.copies, marker) == nil {
			return &RecoveryStep{Action: RecoverLossMarker, Project: s.Project, Publish: &marker, Lost: &old}, nil
		}
		ended := s
		ended.State, ended.Copy, ended.Message, ended.Answer = SendEnded, nil, "", &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonLost}
		op, err := sendOp(record.key, record.revision, ended)
		if err != nil {
			return nil, err
		}
		batch := NewBatch(LeaseBucket, []WriteKind{WriteAdmissionTransition}, op)
		return &RecoveryStep{Action: RecoverLoss, Project: s.Project, Write: &batch, Lost: &old}, nil
	}
	return nil, nil
}

func (r *recovery) owns(slot *PendingSlot, record recoveredRecord) bool {
	owner, ok := r.slotOwner(slot)
	return ok && owner.key == record.key
}

func (r *recovery) slotOwner(slot *PendingSlot) (recoveredRecord, bool) {
	var publication, nonce string
	var names func(c *StoredCopy) bool
	switch {
	case slot == nil:
		return recoveredRecord{}, false
	case slot.Notice != nil:
		n := slot.Notice
		publication, nonce = n.PublicationID, n.Nonce
		names = func(c *StoredCopy) bool {
			return n.Sequence == 0 && c == nil || n.Sequence > 0 && c != nil && c.Sequence == n.Sequence
		}
	default:
		f := slot.Refusal
		publication = f.PublicationID
		names = func(c *StoredCopy) bool {
			return c != nil && (c.Sequence == f.Sequence && c.StreamID == f.StreamID || f.Evidence.Sequence > 0 && c.Sequence == f.Evidence.Sequence && c.StreamID == f.Evidence.StreamID)
		}
	}
	var owner *recoveredRecord
	for i, record := range r.records {
		if record.send.PublicationID != publication || !names(record.send.Copy) {
			continue
		}
		if owner == nil {
			owner = &r.records[i]
		}
		if nonce != "" && record.send.Copy == nil && r.lostMarkerNonce(record.send) == nonce {
			return record, true
		}
	}
	if owner == nil {
		return recoveredRecord{}, false
	}
	return *owner, true
}

func (r *recovery) lostMarkerNonce(s SendRecord) string {
	digest, err := RecordDigest(s)
	if err != nil {
		return ""
	}
	marker := findCopy(r.copies, "", MarkerMsgID(digest, NoticeLost))
	if marker == nil {
		return ""
	}
	nonce, err := markerNonce(*marker)
	if err != nil {
		return ""
	}
	return nonce
}

func storedStreamID(c MailboxCopy) string {
	return headerValue(c.Headers, native.HeaderMailboxStreamID)
}

func exactCopy(copies []MailboxCopy, basis RecoveryBasis, s SendRecord) bool {
	c := dataCopyAt(copies, basis, s.Role, s.Project, s.Copy.Sequence)
	return c != nil && storedStreamID(*c) == s.Copy.StreamID && c.PublicationID == s.PublicationID && c.StoredAt.Equal(s.Copy.StoredAt)
}

func (r *recovery) rebuildOrphans() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > b.Tail || CopyDecided(r.active().Projects[project], c.Sequence) || r.named(c) {
			continue
		}
		key, record, err := r.orphanRecord(project, c)
		if err != nil {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: err}
		}
		if slices.ContainsFunc(r.records, func(held recoveredRecord) bool { return held.key == key }) {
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

func (r *recovery) named(c MailboxCopy) bool {
	return slices.ContainsFunc(r.records, func(held recoveredRecord) bool {
		s := held.send
		return held.generation == r.in.Basis.Generation && s.PublicationID == c.PublicationID && s.Copy != nil &&
			s.Copy.Sequence == c.Sequence && s.Copy.StreamID == storedStreamID(c)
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
		CreatedAt: c.StoredAt, ReadUnknown: true, Anchor: wrapper.Anchor,
	}
	if wrapper.Answer.Outcome != OutcomeStored || wrapper.Answer.Holder != nil {
		answer := wrapper.Answer
		record.Answer = &answer
	}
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

func (r *recovery) expiredCopies() []MailboxCopy {
	var expired []MailboxCopy
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > r.in.Basis.Tail {
			continue
		}
		state := r.active().Projects[project]
		if c.Sequence > state.Handled && c.Sequence <= state.Floor && !state.Retention.Covers(c.Sequence) && !state.Pending.names(c.Sequence) {
			expired = append(expired, c)
		}
	}
	return expired
}

func (r *recovery) expiryMarker(project string, c MailboxCopy) (PendingNotice, Publish, error) {
	probe := PendingNotice{PublicationID: c.PublicationID, Sequence: c.Sequence, Reason: NoticeExpired, ReadState: ReadUnknown, Nonce: newNonce(), EvidenceStreamID: r.in.Basis.StreamID}
	marker, err := GapMarker(r.in.Role, project, probe, c.Digest)
	return probe, marker, err
}

func (r *recovery) repairMarkers() (*RecoveryStep, error) {
	for _, c := range r.expiredCopies() {
		project, _ := copyProjectOf(r.in.Role, c)
		_, marker, err := r.expiryMarker(project, c)
		if err != nil {
			return nil, err
		}
		if findStored(r.copies, marker) == nil {
			return &RecoveryStep{Action: RecoverRepairMarker, Project: project, Publish: &marker}, nil
		}
	}
	return nil, nil
}

func markerNonce(c MailboxCopy) (string, error) {
	var body markerBody
	if err := json.Unmarshal(c.Body, &body); err != nil || !isNonce(body.Nonce) {
		return "", &RecoveryRefusal{Sequence: c.Sequence, Err: fmt.Errorf("the marker holds no nonce: %v", err)}
	}
	return body.Nonce, nil
}

func (r *recovery) storeLossMarkers() (*RecoveryStep, error) {
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		if state.Pending == nil || state.Pending.Notice == nil || state.Pending.Notice.Sequence != 0 {
			continue
		}
		n := state.Pending.Notice
		record, ok := r.slotOwner(state.Pending)
		if !ok {
			return nil, &RecoveryRefusal{PublicationID: n.PublicationID, Err: errors.New("no surviving record names its publication")}
		}
		marker, err := r.lossMarker(project, record.send, n.Nonce, NoticeLost)
		if err != nil {
			return nil, err
		}
		if findStored(r.copies, marker) == nil {
			return &RecoveryStep{Action: RecoverLossMarker, Project: project, Publish: &marker}, nil
		}
	}
	for _, record := range r.latestEnded() {
		s := record.send
		if r.owns(r.active().Projects[s.Project].Pending, record) || r.noticeStored(s.PublicationID) {
			continue
		}
		marker, err := r.lossMarker(s.Project, s, newNonce(), NoticeLost)
		if err != nil {
			return nil, err
		}
		if findStored(r.copies, marker) == nil {
			return &RecoveryStep{Action: RecoverLossMarker, Project: s.Project, Publish: &marker}, nil
		}
	}
	return nil, nil
}

func (r *recovery) noticeStored(publicationID string) bool {
	prefix := NoticeMsgID(publicationID, "")
	return slices.ContainsFunc(r.in.Notices, func(c MailboxCopy) bool { return strings.HasPrefix(c.MsgID, prefix) })
}

func (r *recovery) latestEnded() []recoveredRecord {
	seen := map[string]bool{}
	var ended []recoveredRecord
	for _, record := range r.records {
		if record.generation > r.in.Basis.Generation || seen[record.idHash] {
			continue
		}
		seen[record.idHash] = true
		if record.send.State == SendEnded {
			ended = append(ended, record)
		}
	}
	return ended
}

func roleMailCopy(s SendRecord) bool {
	return (s.State == SendStored || s.State == SendSettled) && s.Copy != nil && (s.Path == PathCanonical || s.Converted())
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

func findStored(copies []MailboxCopy, p Publish) *MailboxCopy {
	for _, c := range copies {
		if StoredAs(p, c) {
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
