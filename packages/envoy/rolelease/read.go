package rolelease

import (
	"context"
	"errors"
)

// RecordState is what the activation-aware read of a lease key found: no lease value, an
// Activating value in one of its phases, or an Active value.
type RecordState string

// The states of a role record.
const (
	RecordAbsent   RecordState = "absent"
	RecordPrepared RecordState = "prepared"
	RecordQuiesced RecordState = "quiesced"
	RecordGuarded  RecordState = "guarded"
	RecordUnleased RecordState = "unleased"
	RecordActive   RecordState = "active"
)

// ErrAbsenceUnconfirmed is a not-found answer for a lease key that the leader's check of a reading
// of absence does not confirm, or a confirmed one that is older than the record that a decision
// takes with it. It is no absence: the read is made again.
var ErrAbsenceUnconfirmed = errors.New("rolelease: the leader does not confirm the not-found answer as absence")

// LeaseRead is one read of a role's lease key as a decision takes it. Found reports a version: a
// value, or a delete or purge marker, which proves the key absent. Without one, the read is an
// absence only where Absent reports the leader's check of a reading of absence; a bare "not
// found" answer is no absence. Unreadable is that check's answer that the stream lists the key
// but cannot read its last message. UpTo is the stream's last sequence that the check of an absence
// without a version reflects, 0 where the caller knows none; the Entry of a found version states
// its own. An absence says nothing about a write after that sequence, so a decision that takes a
// record for one of a role with no lease refuses an absence that is older than the record.
type LeaseRead struct {
	Key        string
	Found      bool
	Entry      Entry
	Absent     bool
	Unreadable bool
	UpTo       uint64
}

func (read LeaseRead) reflects() uint64 {
	if read.Found {
		return max(read.Entry.Revision, read.Entry.UpTo)
	}
	return read.UpTo
}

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

// ReadRoleRecord reads lease.<generation>.<role> from the bucket's leader, following a not-found
// answer with the leader's check of a reading of absence, and returns that read's Record. An error
// of either store's answer is returned as it is.
func ReadRoleRecord(ctx context.Context, bucket Bucket, generation uint64, role string) (RoleRecord, error) {
	key, err := LeaseKey(generation, role)
	if err != nil {
		return RoleRecord{}, err
	}
	read := LeaseRead{Key: key}
	entry, err := bucket.Get(ctx, key)
	switch {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, ErrNotFound):
		if read.Absent, err = bucket.Absent(ctx, key); err != nil {
			return RoleRecord{}, err
		}
	default:
		return RoleRecord{}, err
	}
	return read.Record()
}

// Record is the record of the read. A found value decodes strictly and a found delete or purge
// marker, which an aborted activation leaves, is absence. Without a found version, a confirmed
// absence is absence, Unreadable answers ErrUnreadableSubject and any other read
// ErrAbsenceUnconfirmed. A key that is no lease key, or a malformed value, answers its
// *DecodeError. No error is a record.
func (read LeaseRead) Record() (RoleRecord, error) {
	if _, err := keyOf(KindLease, read.Key); err != nil {
		return RoleRecord{}, err
	}
	switch {
	case read.Found && read.Entry.Deleted:
	case read.Found:
		lease, err := DecodeLease(read.Key, read.Entry.Value)
		if err != nil {
			return RoleRecord{}, err
		}
		record := RoleRecord{Key: read.Key, Revision: read.Entry.Revision, Lease: lease, State: RecordActive}
		if lease.Activating != nil {
			record.State = map[ActivationPhase]RecordState{
				PhasePrepared: RecordPrepared, PhaseQuiesced: RecordQuiesced, PhaseGuard: RecordGuarded, PhaseUnleased: RecordUnleased,
			}[lease.Activating.Phase]
		}
		return record, nil
	case read.Unreadable:
		return RoleRecord{}, ErrUnreadableSubject
	case !read.Absent:
		return RoleRecord{}, ErrAbsenceUnconfirmed
	}
	return RoleRecord{Key: read.Key, State: RecordAbsent}, nil
}

// Authority returns the Active lease, the only state that grants a holder, an epoch pair and
// positions; nil for an absent key and for every Activating phase.
func (r RoleRecord) Authority() *Active {
	if r.State != RecordActive {
		return nil
	}
	return r.Lease.Active
}

// Commits reports whether the record's lease commits what the activation stagedBy staged: it is
// Active and its pending import names that activation. A value that no committed lease names has no
// effect, and every reader takes it for absent.
func (r RoleRecord) Commits(stagedBy string) bool {
	a := r.Authority()
	return stagedBy != "" && a != nil && a.PendingImport != nil && a.PendingImport.ActivationID == stagedBy
}

// PublicAnswer is the public compatibility answer of a role's lease read.
type PublicAnswer string

// The public answers. no_lease carries no epoch, so a reader keeps its legacy fallback.
const (
	PublicNoLease PublicAnswer = "no_lease"
	PublicLeased  PublicAnswer = "leased"
)

// Public returns the public answer of the record: no_lease for an absent key and for every
// Activating phase, and leased with the Active lease. A record that no read returned has no answer.
func (r RoleRecord) Public() (PublicAnswer, *Active) {
	switch r.State {
	case RecordAbsent, RecordPrepared, RecordQuiesced, RecordGuarded, RecordUnleased:
		return PublicNoLease, nil
	case RecordActive:
		return PublicLeased, r.Lease.Active
	}
	return "", nil
}

// Mutation is the gate of a new mutation of a role: a claim, a release, a control or a new send.
type Mutation string

// The gates. A leased role's lease decides the mutation; a role with no lease takes the no-lease
// decision, the legacy bridge or the role's first-use move; a role whose move is preparing, or
// that a recovery guards, answers unavailable and records nothing.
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

func (read LeaseRead) gate() (RoleRecord, Mutation, error) {
	record, err := read.Record()
	switch {
	case errors.Is(err, ErrAbsenceUnconfirmed), errors.Is(err, ErrUnreadableSubject):
		return RoleRecord{Key: read.Key}, MutationUnavailable, nil
	case err != nil:
		return RoleRecord{}, "", err
	}
	return record, record.Mutation(), nil
}
