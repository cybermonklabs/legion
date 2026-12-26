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
// fields that it carries.
type ImportedOccurrence struct {
	ImportOccurrence
	Fields ImportFields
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
// is no proof of the historical first: a restored store can lack an earlier occurrence.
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
	if !isRoleKeyToken(evidence.Role) || !isRecordText(evidence.EventID) || len(evidence.Occurrences) == 0 {
		return ImportDecision{}, fmt.Errorf("%w: role %q, event id %q, %d occurrences", ErrUnusableIdentity, evidence.Role, evidence.EventID, len(evidence.Occurrences))
	}
	fields := evidence.Occurrences[0].Fields
	earliest := evidence.Occurrences[0].ImportOccurrence
	occurrences := make([]ImportOccurrence, len(evidence.Occurrences))
	for i, o := range evidence.Occurrences {
		switch {
		case o.StoredAt.IsZero():
			return ImportDecision{}, fmt.Errorf("%w: occurrence %d", ErrMissingTimeEvidence, i)
		case !isStreamID(o.StreamID) || o.Sequence == 0 || o.Sequence > MaxCounter || !isRecordText(o.Subject):
			return ImportDecision{}, fmt.Errorf("%w: occurrence %d names no stream position and subject", ErrUnusableIdentity, i)
		case len(o.Identities) == 0 || slices.ContainsFunc(o.Identities, func(id string) bool { return !isRecordText(id) }):
			return ImportDecision{}, fmt.Errorf("%w: occurrence %d preserves no original identity", ErrUnusableIdentity, i)
		case o.Fields != fields:
			return ImportDecision{}, fmt.Errorf("%w: occurrence %d carries %+v, occurrence 0 %+v", ErrImmutableConflict, i, o.Fields, fields)
		}
		if o.StoredAt.Before(earliest.StoredAt) {
			earliest = o.ImportOccurrence
		}
		occurrences[i] = o.ImportOccurrence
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
	if err := record.dropMessage(); err != nil {
		return SendRecord{}, err
	}
	target, anchor := d.Group.Target, d.Anchor
	record.State, record.Answer, record.OriginSubject = SendStored, nil, d.OriginSubject
	record.Copy, record.Anchor, record.Caller, record.ReadUnknown = &target, &anchor, nil, true
	return record, nil
}

// Batch is the move's import of the group and of its canonical target's SEND record, stored at
// key, the record's id-alone admission key, of ImportedKeyHash of its publication id, in the
// group's generation: one ordinary atomic batch that creates the group, the target's index key and
// the record that ImportedRecord makes of record, each only where its key holds no value. Like
// every write of the move before its commit, the imported record has no effect until the commit.
func (d ImportDecision) Batch(key string, record SendRecord) (Batch, error) {
	group, err := keyOf(KindImportGroup, d.GroupKey)
	if err != nil {
		return Batch{}, err
	}
	admission, err := keyOf(KindAdmission, key)
	if err != nil {
		return Batch{}, err
	}
	imported, err := d.ImportedRecord(record)
	if err != nil {
		return Batch{}, err
	}
	switch {
	case admission.Generation != group.Generation:
		return Batch{}, fmt.Errorf("%w: the record's key %s is not of the group's generation %d", ErrInvalidRequest, key, group.Generation)
	case imported.Role != d.Group.Role:
		return Batch{}, fmt.Errorf("%w: the record is of role %q, the group of %q", ErrInvalidRequest, imported.Role, d.Group.Role)
	}
	groupValue, err := EncodeImportGroup(d.GroupKey, d.Group)
	if err != nil {
		return Batch{}, err
	}
	index, err := IndexWrite(key, imported, *imported.Copy)
	if err != nil {
		return Batch{}, err
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &imported})
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteMoveImport}, CreateOp(d.GroupKey, groupValue), index.Ops[0], CreateOp(key, value)), nil
}

// RetirementRequest is the retirement of legacy SEND P, stored at Key and read at Revision, to the
// durable canonical target that the import bound: the activation-aware read of the role's lease,
// the committed import group that holds P's copy among its occurrences, and Target, the
// durable-target evidence that the driver read.
type RetirementRequest struct {
	Key      string
	Record   AdmissionRecord
	Revision uint64
	Lease    RoleRecord
	Group    ImportGroup
	Target   StoredCopy
}

// DecideRetirement decides P's retirement after the move's commit: one settling compare-and-set of
// P's record at the revision read that records Target as the copy its old transport retired to,
// which stops only that transport and its notice. P keeps its state, its copy and its terminal
// answer, so its retry answers as before; the target and the lease are not written, so the target
// keeps its position, floor, receipt state, pending notice, read state and deadline, and the
// retirement supplies no handled progress or settlement. A retirement to the same target is nil. A
// CONTROL record and any record but a stored or settled legacy SEND action refuse, and so do a
// target that the group does not bind or that P did not retire to, a copy of P that the group does
// not hold, and a role whose lease is not Active with its pending import.
func DecideRetirement(r RetirementRequest) (*Batch, error) {
	send := r.Record.Send
	if send == nil || send.Path != PathAction || (send.State != SendStored && send.State != SendSettled) || send.Copy == nil {
		return nil, ErrNotRetirable
	}
	if active := r.Lease.Authority(); active == nil || active.PendingImport == nil {
		return nil, ErrNotCommitted
	}
	if r.Target != r.Group.Target || !slices.ContainsFunc(r.Group.Occurrences, func(o ImportOccurrence) bool {
		return o.StreamID == send.Copy.StreamID && o.Sequence == send.Copy.Sequence
	}) {
		return nil, ErrWrongTarget
	}
	if send.Retired != nil {
		if *send.Retired != r.Target {
			return nil, ErrWrongTarget
		}
		return nil, nil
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
