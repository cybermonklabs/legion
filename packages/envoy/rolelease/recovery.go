package rolelease

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
// record of the role mailbox whose exact copy, the same sequence, publication id and stored time at
// or below T, the current history holds names that history's identity; one whose copy it lacks
// keeps its old coordinates as diagnostics and loses its index key, so the old sequence becomes no
// new index, position or predecessor. A lossy recovery marks every copied unsettled SEND record
// read_state unknown and moves an unswitched fwd barrier to the recovery start.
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
	retained := true
	if basis.Lossy && (send.State == SendAccepting || send.State == SendStored || send.State == SendUncertain) {
		send.ReadUnknown = true
	}
	if roleMailCopy(send) {
		if c := dataCopyAt(copies, basis, send.Role, send.Project, send.Copy.Sequence); c != nil && c.PublicationID == send.PublicationID && c.StoredAt.Equal(send.Copy.StoredAt) {
			copied := *send.Copy
			copied.StreamID = basis.StreamID
			send.Copy = &copied
		} else {
			retained = false
		}
	}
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

// RecoveryInput is what the recovery decision reads of one role after its move's copy: the basis,
// the role key, the read of the role's lease in the recovery generation, a leader listing of the
// lease bucket that holds the recovery generation's keys and the earlier generations' admission
// records, the leader-stored records of the role's mailbox subjects in sequence order, and the
// leader-stored sender notices that the service read under the ids of the role's notices. Origin
// returns the subject on which a record's send reached the role service, which the record does not
// keep, for the publication digest of its marker. AdmissionKey returns the admission key in the
// recovery generation of a stored-role wrapper's publication.
type RecoveryInput struct {
	Basis        RecoveryBasis
	Role         string
	Lease        LeaseRead
	Keys         Listing
	Copies       []MailboxCopy
	Notices      []MailboxCopy
	Origin       func(SendRecord) (string, error)
	AdmissionKey func(StoredRoleWrapper) (string, error)
}

// RecoveryAction is what one step of a recovery does.
type RecoveryAction string

// The steps of a recovery, in the order that DecideRecovery takes them. Lease creates the vacant
// lease of a role whose lease the recovery lost, with every recovered project, which fences the
// role from the legacy fallback before anything is rebuilt; Projects adds the recovered projects
// that a restored lease lacks. Range stores the current-history lost marker of a descriptor that
// ends above T, and Rebase moves a descriptor onto the current history. Forward creates a missing
// fwd record at the recovery start. Evidence stores the one lost marker of a pending decision whose
// original vanished, Notice sends that decision's notice under its id, Wake lands its record's
// pending wake first, and Settle clears its slot and settles its record. Drain asks the regular
// notice pass to drain a project's slot, and Loss installs the one lost decision of a stored record
// whose copy the current history lacks and ends that record. Rebuild creates a missing stored
// admission from its copy's wrapper. RepairMarker and RepairNotice store again, under their ids, an
// expired copy's missing marker and notice. LossMarker stores the marker of a lost notice before
// readiness. Ready is a recovery with nothing left before serving.
const (
	RecoverLease        RecoveryAction = "create_lease"
	RecoverProjects     RecoveryAction = "grow_projects"
	RecoverRange        RecoveryAction = "range_marker"
	RecoverRebase       RecoveryAction = "rebase_descriptor"
	RecoverForward      RecoveryAction = "forward"
	RecoverEvidence     RecoveryAction = "evidence_marker"
	RecoverNotice       RecoveryAction = "evidence_notice"
	RecoverWake         RecoveryAction = "wake"
	RecoverSettle       RecoveryAction = "settle_evidence"
	RecoverDrain        RecoveryAction = "drain"
	RecoverLoss         RecoveryAction = "loss"
	RecoverRebuild      RecoveryAction = "rebuild"
	RecoverRepairMarker RecoveryAction = "repair_marker"
	RecoverRepairNotice RecoveryAction = "repair_notice"
	RecoverLossMarker   RecoveryAction = "loss_marker"
	RecoverReady        RecoveryAction = "ready"
)

// RecoveryStep is one step of a recovery: its action and the project it concerns, with the batch to
// apply, the marker to publish in the mailbox stream, the pending slot whose sender notice the role
// service builds and publishes with SenderNotice, or the admission key whose wake lands first. Lost
// holds, as diagnostics only, the old coordinates of a lost copy.
type RecoveryStep struct {
	Action  RecoveryAction
	Project string
	Write   *Batch
	Publish *Publish
	Slot    *PendingSlot
	Key     string
	Lost    *StoredCopy
}

type recoveredRecord struct {
	key        string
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

// DecideRecovery decides the next step of one role's recovery after its move's copy; the caller
// applies it, reads again and decides again until Ready, and only then completes the move and
// serves. Each step is conditioned on the revisions read or stored under a stable id, so a crash
// repeats or finds it. The order: the lease and its recovered projects; each descriptor rebased
// onto the current history, through a lost marker where it ends above T, before any other marker;
// fwd; each pending decision whose original vanished, kept with its committed reason and notice id
// and evidenced by one current-history lost marker before its slot clears; each surviving stored
// record whose exact copy the current history lacks, given one lost decision and notice through its
// project's slot; each retained role data copy through T that no record names, rebuilt from its
// wrapper with the wrapper's verified sending caller and read_state unknown; each expired copy's
// missing marker or notice, stored again under its stable id; and each lost notice's marker. A copy
// whose wrapper does not decode or attribute refuses readiness with its sequence.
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
	for _, decide := range []func() (*RecoveryStep, error){r.growProjects, r.rebaseDescriptors, r.createForward, r.reconcilePending, r.decideLosses, r.rebuildOrphans, r.repairEvidence, r.storeLossMarkers} {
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
	case in.Origin == nil || in.AdmissionKey == nil:
		return nil, fmt.Errorf("%w: the recovery input lacks its origin or admission key function", ErrInvalidRequest)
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
				r.records = append(r.records, recoveredRecord{key: e.Key, revision: e.Revision, generation: info.Generation, send: *record.Send})
			}
		}
	}
	slices.SortFunc(r.records, func(x, y recoveredRecord) int {
		return cmp.Or(cmp.Compare(y.generation, x.generation), cmp.Compare(x.key, y.key))
	})
	for _, c := range in.Copies {
		if project, ok := CopyProject(c); ok && c.StreamID == b.StreamID {
			if subject, err := roleMailbox(in.Role, project); err == nil && subject == c.Subject {
				r.copies = append(r.copies, c)
			}
		}
	}
	slices.SortFunc(r.copies, func(x, y MailboxCopy) int { return cmp.Compare(x.Sequence, y.Sequence) })
	return r, nil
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

type rangeMarkerBody struct {
	RangeID  string `json:"range_id"`
	StreamID string `json:"stream_id"`
	From     uint64 `json:"from"`
	Through  uint64 `json:"through"`
	Tail     uint64 `json:"recovered_tail"`
}

func rangeMarkerID(rangeID, streamID string) string { return "role-gap:" + rangeID + ":" + streamID }

func (r *recovery) rebaseDescriptors() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		d := state.Retention
		if d == nil {
			continue
		}
		subject, err := roleMailbox(r.in.Role, project)
		if err != nil {
			return nil, err
		}
		if d.StreamID == b.StreamID && (d.Through <= b.Tail || r.lostMarkerAt(subject, d.Through)) {
			continue
		}
		from, through := d.From, d.Through
		if m := findCopy(r.copies, subject, rangeMarkerID(d.RangeID, b.StreamID)); m != nil {
			var body rangeMarkerBody
			if err := json.Unmarshal(m.Body, &body); err != nil || body.RangeID != d.RangeID || m.Sequence <= body.Tail {
				return nil, &RecoveryRefusal{Sequence: m.Sequence, Err: fmt.Errorf("the lost marker of descriptor %s does not decode: %v", d.RangeID, err)}
			}
			from, through = min(d.From, body.Tail), m.Sequence
		} else if d.Through > b.Tail {
			body, err := json.Marshal(rangeMarkerBody{RangeID: d.RangeID, StreamID: d.StreamID, From: d.From, Through: d.Through, Tail: b.Tail})
			if err != nil {
				return nil, err
			}
			id := rangeMarkerID(d.RangeID, b.StreamID)
			headers := native.Headers{
				{Name: native.HeaderNatsMsgID, Value: id},
				{Name: native.HeaderMarker, Value: native.MarkerGap},
				{Name: native.HeaderGapKind, Value: native.GapKindLost},
				{Name: native.HeaderMailboxStreamID, Value: b.StreamID},
			}
			p := NewPublish(WriteLossMarker, subject, id, headers, body)
			return &RecoveryStep{Action: RecoverRange, Project: project, Publish: &p}, nil
		}
		rangeID, err := native.GapRangeDigest(subject, b.StreamID, from, through)
		if err != nil {
			return nil, err
		}
		state.Retention = &RetentionDescriptor{From: from, Through: through, StreamID: b.StreamID, RangeID: rangeID}
		next := r.active().clone()
		next.Projects[project] = state
		write, err := r.lease.write(WriteDescriptor, r.lease.with(next))
		return &RecoveryStep{Action: RecoverRebase, Project: project, Write: write}, err
	}
	return nil, nil
}

func (r *recovery) lostMarkerAt(subject string, seq uint64) bool {
	for _, c := range r.copies {
		if c.Subject == subject && c.Sequence == seq {
			return seq > r.in.Basis.Tail && isMarker(c) && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindLost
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

func (r *recovery) reconcilePending() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		if state.Pending == nil || state.Pending.Notice == nil {
			continue
		}
		n := *state.Pending.Notice
		if n.Sequence == 0 {
			continue
		}
		if c := dataCopyAt(r.copies, b, r.in.Role, project, n.Sequence); c != nil && c.PublicationID == n.PublicationID {
			continue
		}
		record, marker, err := r.lossMarker(project, n)
		if err != nil {
			return nil, err
		}
		progress := NoticeProgress{Marker: findStored(r.copies, marker), Notice: findCopy(r.in.Notices, "", NoticeMsgID(n.PublicationID, n.Nonce)), Start: NoticeStartOf(record.send, nil)}
		current := record.generation == b.Generation
		switch NextNoticeStep(state.Pending, progress) {
		case NoticeStoreMarker:
			return &RecoveryStep{Action: RecoverEvidence, Project: project, Publish: &marker}, nil
		case NoticePublish:
			return &RecoveryStep{Action: RecoverNotice, Project: project, Slot: state.Pending}, nil
		case NoticeClear:
			if current && record.send.State == SendStored && record.send.WakePending {
				return &RecoveryStep{Action: RecoverWake, Project: project, Key: record.key}, nil
			}
			return r.settleEvidence(project, state, record)
		}
		if current && record.send.WakePending {
			return &RecoveryStep{Action: RecoverWake, Project: project, Key: record.key}, nil
		}
		return nil, &RecoveryRefusal{PublicationID: n.PublicationID, Err: fmt.Errorf("its notice waits on a record in state %s", record.send.State)}
	}
	return nil, nil
}

func (r *recovery) lossMarker(project string, n PendingNotice) (recoveredRecord, Publish, error) {
	record, ok := r.recordOf(n.PublicationID)
	if !ok {
		return recoveredRecord{}, Publish{}, &RecoveryRefusal{PublicationID: n.PublicationID, Err: errors.New("no surviving record names its publication")}
	}
	origin, err := r.in.Origin(record.send)
	if err != nil {
		return recoveredRecord{}, Publish{}, err
	}
	digest, err := RecordDigest(record.send, origin)
	if err != nil {
		return recoveredRecord{}, Publish{}, err
	}
	evidence := n
	evidence.Reason, evidence.EvidenceStreamID = NoticeLost, r.in.Basis.StreamID
	marker, err := GapMarker(r.in.Role, project, evidence, digest)
	return record, marker, err
}

func (r *recovery) settleEvidence(project string, state ProjectState, record recoveredRecord) (*RecoveryStep, error) {
	state.Pending = nil
	next := r.active().clone()
	next.Projects[project] = state
	value, err := EncodeLease(r.lease.with(next))
	if err != nil {
		return nil, err
	}
	kinds, ops := []WriteKind{WritePendingSlot}, []KeyOp{UpdateOp(r.lease.Key, value, r.lease.Revision)}
	if record.generation == r.in.Basis.Generation && record.send.State == SendStored {
		settled := record.send
		settled.State = SendSettled
		op, err := sendOp(record.key, record.revision, settled)
		if err != nil {
			return nil, err
		}
		kinds, ops = append(kinds, WriteAdmissionTransition), append(ops, op)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return &RecoveryStep{Action: RecoverSettle, Project: project, Write: &batch}, nil
}

func (r *recovery) decideLosses() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, record := range r.records {
		s := record.send
		if record.generation != b.Generation || s.State != SendStored || !roleMailCopy(s) || s.Copy.StreamID == b.StreamID && r.exactCopy(s) {
			continue
		}
		state, held := r.active().Projects[s.Project]
		if p := state.Pending; p != nil {
			if p.Notice != nil && p.Notice.PublicationID == s.PublicationID {
				continue
			}
			return &RecoveryStep{Action: RecoverDrain, Project: s.Project}, nil
		}
		notice := PendingNotice{PublicationID: s.PublicationID, Reason: NoticeLost, ReadState: ReadUnknown, Nonce: newNonce(), EvidenceStreamID: b.StreamID}
		kinds := []WriteKind{WritePendingSlot}
		if !held {
			state = ProjectState{StreamID: b.StreamID}
			kinds = append(kinds, WriteLeaseGrowth)
		}
		state.Pending = &PendingSlot{Notice: &notice}
		next := r.active().clone()
		next.Projects[s.Project] = state
		value, err := EncodeLease(r.lease.with(next))
		if err != nil {
			return nil, err
		}
		ended := s
		ended.State, ended.Copy, ended.Message, ended.Answer = SendEnded, nil, "", &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonLost}
		op, err := sendOp(record.key, record.revision, ended)
		if err != nil {
			return nil, err
		}
		batch := NewBatch(LeaseBucket, append(kinds, WriteAdmissionTransition), UpdateOp(r.lease.Key, value, r.lease.Revision), op)
		old := *s.Copy
		return &RecoveryStep{Action: RecoverLoss, Project: s.Project, Write: &batch, Lost: &old}, nil
	}
	return nil, nil
}

func (r *recovery) exactCopy(s SendRecord) bool {
	c := dataCopyAt(r.copies, r.in.Basis, s.Role, s.Project, s.Copy.Sequence)
	return c != nil && c.PublicationID == s.PublicationID && c.StoredAt.Equal(s.Copy.StoredAt)
}

func (r *recovery) rebuildOrphans() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > b.Tail || CopyDecided(r.active().Projects[project], c.Sequence) {
			continue
		}
		if record, ok := r.recordOf(c.PublicationID); ok && record.generation == b.Generation {
			continue
		}
		write, err := r.rebuild(project, c)
		if err != nil {
			return nil, &RecoveryRefusal{Sequence: c.Sequence, Err: err}
		}
		return &RecoveryStep{Action: RecoverRebuild, Project: project, Write: write}, nil
	}
	return nil, nil
}

func (r *recovery) rebuild(project string, c MailboxCopy) (*Batch, error) {
	envelope, wrapper, err := DecodeStoredRoleCopy(c.Body)
	if err != nil {
		return nil, err
	}
	switch {
	case wrapper.Role != r.in.Role || wrapper.Project != project:
		return nil, fmt.Errorf("the wrapper names role %q and project %q, and the copy lies on %s", wrapper.Role, wrapper.Project, c.Subject)
	case wrapper.PublicationID != c.PublicationID:
		return nil, fmt.Errorf("the wrapper names publication %q, and the copy carries %q", wrapper.PublicationID, c.PublicationID)
	}
	origin, originProject := headerValue(c.Headers, native.HeaderOriginSubject), headerValue(c.Headers, native.HeaderOriginProject)
	if (project == contracts.NoProject && originProject != "") || (project != contracts.NoProject && originProject != project) {
		return nil, fmt.Errorf("the copy's origin project %q is not the wrapper's %q", originProject, project)
	}
	stated := native.StatedSender(envelope)
	digest, err := native.ComputePublicationDigest(stated, native.MsgIDPublicationID(wrapper.PublicationID), origin)
	if err != nil {
		return nil, err
	}
	if digest != c.Digest || c.MsgID != native.RoleCopyMsgIDPrefix+digest.String() {
		return nil, fmt.Errorf("the copy's id %q and digest are not those of the wrapper's publication from %q", c.MsgID, origin)
	}
	record := SendRecord{
		State: SendStored, PublicationID: wrapper.PublicationID, StatedSender: stated, SenderKind: wrapper.SenderKind,
		Route: wrapper.Route, Caller: wrapper.Caller, Role: wrapper.Role, Project: wrapper.Project, Path: PathCanonical,
		Copy: &StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, CreatedAt: c.StoredAt,
		ReadUnknown: true, Anchor: wrapper.Anchor,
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
			return nil, fmt.Errorf("the daemon's canonical envelope does not decode: %w", err)
		}
		record.Notice = &DaemonNotice{Topic: wrapper.DaemonTopic, Summary: fields.Summary, Payload: fields.Payload, DedupeKey: fields.DedupeKey}
	}
	key, err := r.in.AdmissionKey(wrapper)
	if err != nil {
		return nil, err
	}
	if info, err := keyOf(KindAdmission, key); err != nil || info.Generation != r.in.Basis.Generation {
		return nil, fmt.Errorf("the admission key %q is not of the recovery generation %d: %v", key, r.in.Basis.Generation, err)
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &record})
	if err != nil {
		return nil, err
	}
	index, err := IndexWrite(key, record, *record.Copy)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationCopy}, index.Ops[0], CreateOp(key, value))
	return &batch, nil
}

func (r *recovery) repairEvidence() (*RecoveryStep, error) {
	b := r.in.Basis
	for _, c := range r.copies {
		project, ok := copyProjectOf(r.in.Role, c)
		if !ok || c.Sequence > b.Tail {
			continue
		}
		state := r.active().Projects[project]
		if c.Sequence <= state.Handled || c.Sequence > state.Floor || state.Retention.Covers(c.Sequence) || state.Pending.names(c.Sequence) {
			continue
		}
		probe := PendingNotice{PublicationID: c.PublicationID, Sequence: c.Sequence, Reason: NoticeExpired, ReadState: ReadUnknown, Nonce: newNonce(), EvidenceStreamID: b.StreamID}
		marker, err := GapMarker(r.in.Role, project, probe, c.Digest)
		if err != nil {
			return nil, err
		}
		found := findStored(r.copies, marker)
		if found == nil {
			return &RecoveryStep{Action: RecoverRepairMarker, Project: project, Publish: &marker}, nil
		}
		var body markerBody
		if err := json.Unmarshal(found.Body, &body); err != nil || !isNonce(body.Nonce) {
			return nil, &RecoveryRefusal{Sequence: found.Sequence, Err: fmt.Errorf("the marker of %q holds no nonce: %v", c.PublicationID, err)}
		}
		probe.Nonce = body.Nonce
		if findCopy(r.in.Notices, "", NoticeMsgID(probe.PublicationID, probe.Nonce)) == nil {
			return &RecoveryStep{Action: RecoverRepairNotice, Project: project, Slot: &PendingSlot{Notice: &probe}}, nil
		}
	}
	return nil, nil
}

func (r *recovery) storeLossMarkers() (*RecoveryStep, error) {
	for _, project := range slices.Sorted(maps.Keys(r.active().Projects)) {
		state := r.active().Projects[project]
		if state.Pending == nil || state.Pending.Notice == nil || state.Pending.Notice.Sequence != 0 {
			continue
		}
		_, marker, err := r.lossMarker(project, *state.Pending.Notice)
		if err != nil {
			return nil, err
		}
		if findStored(r.copies, marker) == nil {
			return &RecoveryStep{Action: RecoverLossMarker, Project: project, Publish: &marker}, nil
		}
	}
	return nil, nil
}

func (r *recovery) recordOf(publicationID string) (recoveredRecord, bool) {
	for _, record := range r.records {
		if record.send.PublicationID == publicationID {
			return record, true
		}
	}
	return recoveredRecord{}, false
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
