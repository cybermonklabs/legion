package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// LeaseProof is what the stores show of a role's past: whether it had a lease.
type LeaseProof string

// The answers of ProveLease. Undecidable is a role that nothing proves while a message that no build reads
// could: a mailbox copy that is younger than ExpiryWindow, or a message on the old lanes where an imported
// copy needs their look. Unknown is a read that is missing or incomplete, which decides nothing: the caller
// makes it again.
const (
	LeaseProved       LeaseProof = "proved"
	LeaseUnproved     LeaseProof = "unproved"
	LeaseUndecidable  LeaseProof = "undecidable"
	LeaseProofUnknown LeaseProof = "unknown"
)

// SuspendEvidence is the read of the suspend records. NotRead says that the caller reads none by design, as
// the held command does. Records that were never read, without it, are an incomplete read.
type SuspendEvidence struct {
	NotRead bool
	Records SuspendRecords
}

func (e SuspendEvidence) names(role string) (named, read bool) {
	if e.NotRead {
		return false, true
	}
	records, err := e.Records.All()
	return slices.ContainsFunc(records, func(r HeldSuspendRecord) bool {
		form := r.LastComplete()
		return form != nil && slices.ContainsFunc(form.Roles, func(held SuspendedRole) bool { return held.Role == role })
	}), err == nil
}

// LeaseProofInput is what one role's proof is decided from: the leader's read of its lease in Generation, the
// complete read of its fence subject, the mailbox stream's identity and end as its leader gave both before
// Copies, every stored message of the role's mailbox subjects, the records of those copies, the look at its
// old lanes and the suspend records. CopiesRead certifies that Copies is whole. The look may be missing where
// no imported copy needs it.
type LeaseProofInput struct {
	Generation uint64
	Role       string
	Lease      LeaseRead
	Fence      FenceLog
	Mailbox    StreamPosition
	CopiesRead bool
	Copies     []MailboxCopy
	Records    CopyRecords
	Lanes      RecoveryLanes
	Suspended  SuspendEvidence
	Now        time.Time
}

// ProveLease decides whether a role is proved to have had a lease, for the held command and for the role
// service alike. An Active lease proves it, and so do a commit mark on the role's fence subject, a canonical
// copy before its deadline, an imported copy before its original's deadline whose original is gone, and the
// last complete form of a suspend record. An original is gone only where a complete look from before its
// deadline lacks it and the notification stream lost nothing since it was stored.
//
// A copy at its deadline, a gap marker and a copy with a record of its own prove nothing: nobody gets such a
// message, so it needs no lease. Neither does a stage, a send record or a dead letter: what a loss of the
// bucket leaves of them must not decide the role in another way than a loss that takes them too.
func ProveLease(in LeaseProofInput) (LeaseProof, error) {
	key, err := LeaseKey(in.Generation, in.Role)
	switch {
	case err != nil:
		return "", err
	case in.Lease.Key != key:
		return "", fmt.Errorf("%w: the lease read %q is not %s", ErrInvalidRequest, in.Lease.Key, key)
	case !RecordTime(in.Now).valid():
		return "", fmt.Errorf("%w: the proof has the time %s", ErrInvalidRequest, in.Now)
	}
	whole := in.CopiesRead && in.Fence.Read
	switch lease, err := in.Lease.Record(); {
	case errors.Is(err, ErrAbsenceUnconfirmed) || errors.Is(err, ErrUnreadableSubject):
		whole = false
	case err != nil:
		return "", err
	case lease.State == RecordActive:
		return LeaseProved, nil
	}
	if in.Fence.Read {
		if err := in.Fence.check(in.Role); err != nil {
			return "", err
		}
		if slices.ContainsFunc(in.Fence.Messages, func(m StoredTurn) bool { return m.Kind == TurnCommit }) {
			return LeaseProved, nil
		}
	}
	named, read := in.Suspended.names(in.Role)
	if named {
		return LeaseProved, nil
	}
	whole = whole && read
	undecidable := false
	for _, c := range in.Copies {
		switch proof, err := in.copyProof(c); {
		case err != nil:
			return "", err
		case proof == LeaseProved:
			return LeaseProved, nil
		case proof == LeaseProofUnknown:
			whole = false
		case proof == LeaseUndecidable:
			undecidable = true
		}
	}
	switch {
	case !whole:
		return LeaseProofUnknown, nil
	case undecidable:
		return LeaseUndecidable, nil
	}
	return LeaseUnproved, nil
}

func (in LeaseProofInput) copyProof(c MailboxCopy) (LeaseProof, error) {
	project, ok := copyProjectOf(in.Role, c)
	if !ok {
		return LeaseUnproved, nil
	}
	if c.StreamID != in.Mailbox.StreamID {
		return "", fmt.Errorf("%w: the copy at %d is of stream %q, and the mailbox read of %q", ErrIncompleteEvidence, c.Sequence, c.StreamID, in.Mailbox.StreamID)
	}
	switch held, err := in.Records.Of(c); {
	case errors.Is(err, ErrIncompleteEvidence):
		return LeaseProofUnknown, nil
	case err != nil:
		return "", err
	case held != nil:
		return LeaseUnproved, nil
	}
	_, record, err := readRoleCopy(in.Generation, in.Role, project, c)
	switch {
	case err != nil && !in.Now.Before(c.StoredAt.Add(ExpiryWindow)):
		return LeaseUnproved, nil
	case err != nil:
		return LeaseUndecidable, nil
	case !in.Now.Before(ExpiryDeadline(c, &record)):
		return LeaseUnproved, nil
	case record.Anchor == nil:
		return LeaseProved, nil
	case !in.Lanes.Scan.Complete:
		return LeaseProofUnknown, nil
	case len(in.Lanes.Unreadable) > 0:
		return LeaseUndecidable, nil
	case in.Lanes.gone(*record.Anchor):
		return LeaseProved, nil
	}
	return LeaseUnproved, nil
}

func (l RecoveryLanes) gone(anchor ImportAnchor) bool {
	return l.Scan.CapturedAt.Before(anchor.StoredAt.Add(CopyWindow)) && !l.LostNothingSince.IsZero() && !anchor.StoredAt.Before(l.LostNothingSince) &&
		!slices.ContainsFunc(l.Candidates, func(c ImportCandidate) bool { return candidateAnchor(c.Evidence, &anchor) })
}
