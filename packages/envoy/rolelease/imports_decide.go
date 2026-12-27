package rolelease

import (
	"errors"
	"fmt"
	"slices"
)

// The refusals of the import decisions. A refused import binds no group and no target.
var (
	ErrUnusableIdentity    = errors.New("rolelease: the import evidence holds no usable identity")
	ErrImmutableConflict   = errors.New("rolelease: the import evidence's occurrences disagree on an immutable field")
	ErrMissingTimeEvidence = errors.New("rolelease: an occurrence of the import evidence holds no stored time")
	ErrNotRetirable        = errors.New("rolelease: the record is no stored or settled legacy SEND action, so it has no transport to retire")
	ErrWrongTarget         = errors.New("rolelease: the retirement names another canonical target than the import binds")
	ErrNotCommitted        = errors.New("rolelease: the role's move has not committed its pending import")
	ErrNoImportOccurrence  = errors.New("rolelease: the import has no eligible original occurrence")
)

// ImportFields are the immutable equality fields of an imported message as one source occurrence
// carries them.
type ImportFields struct {
	Source        string
	SourceEventID string
	IssuedAt      int64
	Payload       string
	Summary       string
}

// ImportedOccurrence is one source occurrence of the canonical import evidence, with the equality
// fields that it carries, and what the old path did with it. Both sequences are places on the notification
// stream. EndSequence is the exact end notice's, set where Left says that the old path ended it.
// DeliverySequence is the message that shows it handed over: the write that moved its lane's cursor past
// it, or a forward's own place. It is 0 while the occurrence still waits. EndRead and DeliveryRead say that
// each was looked for: without one of them nobody can tell, and a look that needs it is incomplete.
type ImportedOccurrence struct {
	ImportOccurrence
	Fields           ImportFields
	EndRead          bool
	Left             ImportExclusion
	EndSequence      uint64
	DeliveryRead     bool
	DeliverySequence uint64
}

// ImportEvidence is the canonical import evidence that the role service's import driver supplies
// for one role and one original event: the stable (role, event id), the origin subject that the
// original carries in its Envoy-Origin-Subject header ("" where it carries none), and every source
// occurrence that its scan through the move's boundary found, derived forwards included.
type ImportEvidence struct {
	Role          string
	EventID       string
	OriginSubject string
	Occurrences   []ImportedOccurrence
}

// ImportDecision is an import's decision for one role and event: its group, the group's key in
// the generation, the anchor of the target's deadline, the earliest retained occurrence, and the
// origin subject that the imported record keeps and its canonical copy's digest covers. The anchor
// is no proof of the historical first: a restored store can lack an earlier occurrence. DecideImport
// leaves its Fence empty: Batch takes that from the stored copy, whose body nobody can change.
type ImportDecision struct {
	Group         ImportGroup
	GroupKey      string
	Anchor        ImportAnchor
	OriginSubject string
}

// DecideImport checks the canonical import evidence and binds its group to target, the canonical
// copy of the earliest retained occurrence. It refuses a missing or unusable identity or origin
// subject, occurrences that disagree on an immutable field, and an occurrence with no stored time.
// The group keeps every occurrence as the evidence gives it; its deadline is the earliest retained
// occurrence's stored time plus CopyWindow, never the import's time; and its recorded outcome is
// stored. The imported record's origin subject is the original's where it carries one, and
// otherwise the subject on which the earliest retained occurrence was published.
func DecideImport(generation uint64, evidence ImportEvidence, target StoredCopy) (ImportDecision, error) {
	fields, earliest, occurrences, err := importOccurrences(evidence)
	if err != nil {
		return ImportDecision{}, err
	}
	group := ImportGroup{
		Role: evidence.Role, Source: fields.Source, EventID: evidence.EventID, SourceEventID: fields.SourceEventID,
		IssuedAt: fields.IssuedAt, Payload: fields.Payload, Summary: fields.Summary,
		Occurrences: occurrences, Target: target, Deadline: earliest.StoredAt.Add(CopyWindow),
		Outcome: ImportOutcome{Answer: SelectedAnswer{Outcome: OutcomeStored}},
	}
	key, err := FormatKey(KeyInfo{Kind: KindImportGroup, Generation: generation, Role: group.Role, GroupID: ImportGroupID(group.Role, group.Source, group.EventID, group.SourceEventID)})
	if err != nil {
		return ImportDecision{}, err
	}
	if _, err := EncodeImportGroup(key, group); err != nil {
		return ImportDecision{}, err
	}
	origin := evidence.OriginSubject
	if origin == "" {
		origin = earliest.Subject
	}
	if !isOriginSubject(origin) {
		return ImportDecision{}, fmt.Errorf("%w: %q is no origin subject", ErrUnusableIdentity, origin)
	}
	return ImportDecision{Group: group, GroupKey: key, Anchor: ImportAnchor{StreamID: earliest.StreamID, Sequence: earliest.Sequence, StoredAt: earliest.StoredAt}, OriginSubject: origin}, nil
}

// ImportedRecord returns record, the canonical target's SEND record that the import driver built
// from the earliest retained occurrence's envelope, as the import stores it: stored at the group's
// target, anchored at the earliest retained occurrence, with the decision's origin subject, with no
// verified sending caller and with read_state unknown, since no lease saw the message read or
// unread before the import. The target starts unread: no handled position of the first lease
// passes it. record's Message is that occurrence's envelope, which the stored record replaces with
// what its notice prints of it.
func (d ImportDecision) ImportedRecord(record SendRecord) (SendRecord, error) {
	if record.Decision != nil || record.State == SendEnded {
		return SendRecord{}, ErrRecordState
	}
	if err := record.dropMessage(); err != nil {
		return SendRecord{}, err
	}
	target, anchor := d.Group.Target, d.Anchor
	record.State, record.Answer, record.OriginSubject = SendStored, nil, d.OriginSubject
	record.Copy, record.Anchor, record.Caller, record.ReadUnknown = &target, &anchor, nil, true
	return record, nil
}

// Batch stages an import at the exact lease, group, index and admission revisions read.
// Join writes the group alone for a target that already has canonical authority.
func (d ImportDecision) Batch(in ImportBatchInput) (Batch, error) {
	return d.stageBatch(in)
}

// RetirementRequest is the retirement of legacy SEND P, stored at Key and read at Revision, to the
// canonical target that the import bound: the activation-aware read of the role's lease, the
// committed import group that holds P's copy among its occurrences, Target, and Reads, the read of
// the role's stages, mailbox and fence that shows the target kept.
type RetirementRequest struct {
	Key          string
	Record       AdmissionRecord
	Revision     uint64
	Lease        RoleRecord
	Group        ImportGroup
	Target       StoredCopy
	ActivationID string
	Reads        ImportStageRead
}

// DecideRetirement decides P's retirement after the move's commit: one settling compare-and-set of
// P's record at the revision read that records Target as the copy its old transport retired to,
// which stops only that transport and its notice. P keeps its state, its copy and its terminal
// answer, so its retry answers as before; the target and the lease are not written, so the target
// keeps its position, floor, receipt state, pending notice, read state and deadline, and the
// retirement supplies no handled progress or settlement. A retirement to the same target is nil. A
// CONTROL record and any record but a stored or settled legacy SEND action refuse, and so do a
// target that the group does not bind or that P did not retire to, a copy of P that the group does
// not hold, and a role whose lease is not Active with its pending import. It refuses with
// ErrCopyUnverified a target that is neither stored nor ended by its own record: the original is then
// the last copy of the message.
func DecideRetirement(r RetirementRequest) (*Batch, error) {
	send := r.Record.Send
	if send == nil || send.Path != PathAction || (send.State != SendStored && send.State != SendSettled) || send.Copy == nil {
		return nil, ErrNotRetirable
	}
	if !r.Lease.Commits(r.ActivationID) || !importMark(r.Lease, r.ActivationID, r.Reads.Fence) {
		return nil, ErrNotCommitted
	}
	if r.Group.StagedBy != "" && r.Group.StagedBy != r.ActivationID {
		return nil, ErrNotCommitted
	}
	if !r.Target.same(r.Group.Target) || !slices.ContainsFunc(r.Group.Occurrences, func(o ImportOccurrence) bool {
		return o.Sequence == send.Copy.Sequence && o.StoredAt.Equal(send.Copy.StoredAt)
	}) {
		return nil, ErrWrongTarget
	}
	if send.Retired != nil {
		if !send.Retired.same(r.Target) {
			return nil, ErrWrongTarget
		}
		return nil, nil
	}
	snapshot, err := readImportStages(r.Lease, r.Reads)
	if err != nil {
		return nil, err
	}
	if err := snapshot.keepsTarget(r.Lease, r.Reads, r.Target); err != nil {
		return nil, err
	}
	retired := *send
	target := r.Target
	retired.Retired = &target
	value, err := EncodeAdmissionRecord(r.Key, AdmissionRecord{Send: &retired})
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteAdmissionTransition}, UpdateOp(r.Key, value, r.Revision))
	return &batch, nil
}
