package rolelease

import (
	"context"
	"errors"
)

// RecordState is what the activation-aware read of a lease key found: no lease value, an
// Activating value in one of its two phases, or an Active value.
type RecordState string

// The states of a role record.
const (
	RecordAbsent   RecordState = "absent"
	RecordPrepared RecordState = "prepared"
	RecordQuiesced RecordState = "quiesced"
	RecordActive   RecordState = "active"
)

// ErrAbsenceUnconfirmed is a not-found answer for a lease key that the leader's check of a reading
// of absence does not confirm. It is no absence: the read is made again.
var ErrAbsenceUnconfirmed = errors.New("rolelease: the leader does not confirm the not-found answer as absence")

// RoleRecord is the internal activation-aware read of lease.<generation>.<role>: its key, the state
// found, the revision of the value read (0 for an absent key) and the lease of a present value. It
// is kept apart from the public answer, which Public gives. Only an Active record grants a holder,
// an epoch pair or positions.
type RoleRecord struct {
	Key      string
	State    RecordState
	Revision uint64
	Lease    Lease
}

// ReadRoleRecord reads lease.<generation>.<role> from the bucket's leader. A not-found answer is
// absence only where the leader's check of a reading of absence confirms it, and
// ErrAbsenceUnconfirmed otherwise; a delete marker, which an aborted activation leaves, is absence.
// A stored but unreadable subject answers ErrUnreadableSubject and a malformed value its
// *DecodeError: neither is a record.
func ReadRoleRecord(ctx context.Context, bucket Bucket, generation uint64, role string) (RoleRecord, error) {
	key, err := LeaseKey(generation, role)
	if err != nil {
		return RoleRecord{}, err
	}
	entry, err := bucket.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		absent, err := bucket.Absent(ctx, key)
		switch {
		case err != nil:
			return RoleRecord{}, err
		case !absent:
			return RoleRecord{}, ErrAbsenceUnconfirmed
		}
		return RoleRecord{Key: key, State: RecordAbsent}, nil
	}
	if err != nil {
		return RoleRecord{}, err
	}
	return RoleRecordOf(entry)
}

// RoleRecordOf is the record of one read version of a lease key: a delete marker is absence, and a
// value decodes strictly.
func RoleRecordOf(entry Entry) (RoleRecord, error) {
	if entry.Deleted {
		return RoleRecord{Key: entry.Key, State: RecordAbsent}, nil
	}
	lease, err := DecodeLease(entry.Key, entry.Value)
	if err != nil {
		return RoleRecord{}, err
	}
	record := RoleRecord{Key: entry.Key, Revision: entry.Revision, Lease: lease, State: RecordActive}
	if lease.Activating != nil {
		record.State = RecordPrepared
		if lease.Activating.Phase == PhaseQuiesced {
			record.State = RecordQuiesced
		}
	}
	return record, nil
}

// Authority returns the Active lease, the only state that grants a holder, an epoch pair and
// positions; nil for an absent key and for either Activating phase.
func (r RoleRecord) Authority() *Active {
	if r.State != RecordActive {
		return nil
	}
	return r.Lease.Active
}

// PublicAnswer is the public compatibility answer of a role's lease read.
type PublicAnswer string

// The public answers. no_lease carries no epoch, so a reader keeps its legacy fallback.
const (
	PublicNoLease PublicAnswer = "no_lease"
	PublicLeased  PublicAnswer = "leased"
)

// Public returns the public answer of the record: no_lease for an absent key and for either
// Activating phase, and leased with the Active lease. A record that no read returned has no answer.
func (r RoleRecord) Public() (PublicAnswer, *Active) {
	switch r.State {
	case RecordAbsent, RecordPrepared, RecordQuiesced:
		return PublicNoLease, nil
	case RecordActive:
		return PublicLeased, r.Lease.Active
	}
	return "", nil
}

// Mutation is the gate of a new mutation of a role: a claim, a release, a control or a new send.
type Mutation string

// The gates. A leased role's lease decides the mutation; a role with no lease takes the no-lease
// decision, the legacy bridge or the role's first-use move; a role whose move is preparing answers
// unavailable and records nothing.
const (
	MutationLeased      Mutation = "leased"
	MutationNoLease     Mutation = "no_lease"
	MutationUnavailable Mutation = "unavailable"
)

// Mutation returns the gate of a new mutation of the record's role. Work accepted before a move
// and the replay of a durable terminal answer are no new mutation.
func (r RoleRecord) Mutation() Mutation {
	switch r.State {
	case RecordActive:
		return MutationLeased
	case RecordAbsent:
		return MutationNoLease
	}
	return MutationUnavailable
}
