package rolelease

import "fmt"

// OwedStep is what a pass does next with the owed decision of a send's record.
type OwedStep string

// The steps of an owed decision. None is a record that owes nothing. Drain is a project whose
// pending slot holds a decision, this one or another, which the ordinary drain of the slot
// finishes first. Scan continues the read of the project's earlier copies. Wait is a decision
// behind an earlier copy that is undecided: it takes no slot and no position until that copy is
// decided. Install writes the decision into the free slot. Record is a decision about a copy with a record of
// its own, which finishes through that record and never through the slot (DecideCopyRead).
const (
	OwedNone    OwedStep = "none"
	OwedDrain   OwedStep = "drain"
	OwedScan    OwedStep = "scan"
	OwedWait    OwedStep = "wait"
	OwedInstall OwedStep = "install"
	OwedRecord  OwedStep = "record"
)

// OwedDecision is the next step of an owed decision: the scan to continue, the earlier copy that
// it waits behind, or the compare-and-set that installs it with the lease that it commits.
type OwedDecision struct {
	Step    OwedStep
	Scan    PrefixScan
	Blocker *MailboxCopy
	Write   *Batch
	Lease   *Lease
}

// DecideOwed decides the next step of the owed decision that a send's admission record holds, on
// entry, the leader read of its key in the lease's generation, and on a read of the role's lease. It
// is the one write that puts a recorded decision into a slot. The start pass and the minute pass
// call it for each record that owes a decision, in the order of the copies' sequences or not: an
// earlier owed copy is an earlier undecided copy to a later one, so the project's decisions take
// the slot one at a time in their order. Install puts the decision back into the project's pending
// slot as it was committed, with its reason, nonce, read state and refusal facts and the record's
// original copy, and raises the expiry floor to an undecided expired copy; the ordinary drain then
// stores what is missing and clears the slot, which ends the debt. Its batch is conditioned on both
// revisions read, so a pass that read the record before another one finished, purged or replaced the
// decision installs nothing. A loss names no sequence and waits for no copy. streamID is the
// identity of the current mailbox history. scan starts zero and continues with ScanPrefix, as a
// receipt's does. copies are the own records of the role's copies, listed no earlier than the lease.
func DecideOwed(read LeaseRead, key string, entry Entry, copies CopyRecords, scan PrefixScan, streamID string) (OwedDecision, error) {
	record, err := readSend(key, entry)
	if err != nil {
		return OwedDecision{}, err
	}
	d := record.Decision
	if d == nil || !d.Owed {
		return OwedDecision{Step: OwedNone}, nil
	}
	r, err := read.activeRecord()
	if err != nil {
		return OwedDecision{}, err
	}
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return OwedDecision{}, err
	}
	if info.Generation != r.Lease.Generation {
		return OwedDecision{}, fmt.Errorf("%w: %s is not of the lease's generation %d", ErrInvalidRequest, key, r.Lease.Generation)
	}
	if record.Role != r.Lease.Role {
		return OwedDecision{}, fmt.Errorf("%w: the record of %q is of role %q, not %q", ErrInvalidRequest, record.PublicationID, record.Role, r.Lease.Role)
	}
	own, err := copies.ofSend(record, r.Lease.Generation, r.Revision)
	if err != nil {
		return OwedDecision{}, err
	}
	state, held := r.Lease.Active.Projects[record.Project]
	switch {
	case state.Pending != nil:
		return OwedDecision{Step: OwedDrain}, nil
	case own != nil:
		return OwedDecision{Step: OwedRecord}, nil
	}
	kinds := []WriteKind{WritePendingSlot}
	if !held {
		state = ProjectState{StreamID: streamID}
		kinds = append(kinds, WriteLeaseGrowth)
	}
	undecided := record.Copy != nil && !CopyDecided(state, record.Copy.Sequence, nil)
	if undecided {
		if scan, err = scan.resume(r.Lease, record.Project, state, record.Copy.Sequence, copies); err != nil {
			return OwedDecision{}, err
		}
		switch {
		case scan.Blocker != nil:
			return OwedDecision{Step: OwedWait, Blocker: scan.Blocker}, nil
		case !scan.Complete():
			return OwedDecision{Step: OwedScan, Scan: scan}, nil
		}
	}
	slot, err := owedSlot(record, streamID)
	if err != nil {
		return OwedDecision{}, err
	}
	state.Pending = &slot
	if undecided && d.Reason == NoticeExpired {
		state.Floor = record.Copy.Sequence
		kinds = append(kinds, WriteFloor)
	}
	next := r.Lease.Active.clone()
	next.Projects[record.Project] = state
	lease := r.with(next)
	value, err := EncodeLease(lease)
	if err != nil {
		return OwedDecision{}, err
	}
	write := NewBatch(LeaseBucket, append(kinds, WriteAdmissionTransition), UpdateOp(r.Key, value, r.Revision), UpdateOp(key, entry.Value, entry.Revision))
	return OwedDecision{Step: OwedInstall, Write: &write, Lease: &lease}, nil
}

func owedSlot(record SendRecord, streamID string) (PendingSlot, error) {
	digest, idHash, err := sendIdentity(record)
	if err != nil {
		return PendingSlot{}, err
	}
	d := *record.Decision
	if d.Reason != NoticeRefused {
		n := PendingNotice{PublicationID: record.PublicationID, Digest: digest, IDHash: idHash, Reason: d.Reason, ReadState: d.ReadState, Nonce: d.Nonce, EvidenceStreamID: streamID}
		if record.Copy != nil {
			n.Sequence = record.Copy.Sequence
		}
		return PendingSlot{Notice: &n}, nil
	}
	subject, err := roleMailbox(record.Role, record.Project)
	if err != nil {
		return PendingSlot{}, err
	}
	original := *record.OriginalCopy()
	f := PendingRefusal{
		PublicationID: record.PublicationID, Digest: digest, IDHash: idHash, StreamID: original.StreamID, Subject: subject, Sequence: original.Sequence,
		Reason: d.Refusal.Reason, Nonce: d.Nonce, Holder: d.Refusal.Holder, Pair: d.Refusal.Pair,
	}
	if record.Original != nil {
		f.Evidence = StreamPosition{StreamID: record.Copy.StreamID, Sequence: record.Copy.Sequence}
	}
	return PendingSlot{Refusal: &f}, nil
}
