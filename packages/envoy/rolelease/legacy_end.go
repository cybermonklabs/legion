package rolelease

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrActionUnread refuses to end a legacy action whose evidence read is not complete, was captured
// before the action's deadline, or found where the action landed.
var ErrActionUnread = errors.New("rolelease: the action's evidence does not show that it stored nothing")

// ActionRead is a leader-verified read of everywhere an open legacy action can have landed: its
// binding, the copies found, whether the read covered every such place, and when it was captured.
type ActionRead struct {
	Binding    *FenceBinding
	Copies     []EvidenceCopy
	Complete   bool
	CapturedAt time.Time
}

// EndAction is the old-record end of an open legacy action of a role with no lease, as lease, the
// read of the role's lease key, confirms: a move decides the action of any other role
// (DecideMoveSend). It waits while an undecided mark stands: the message that no build reads can be the
// action's own, and the decision of the role decides the action too. At or past OldRecordAge of its
// creation, and only on a complete read that was captured at or after the action's deadline, when no act
// can still land, and that found neither a binding nor a copy, the record ends refused lost. The same write
// takes a counted legacy-form forward off its count, and records the loss as an owed decision, so that its
// lost marker and its sender's notice survive a restart and a full store, and no purge comes before them
// (DischargeNotice). A record that is no longer open changes nothing (nil).
func EndAction(key string, read Entry, lease LeaseRead, found ActionRead, forward *ForwardRead, now time.Time) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	if !openAction(record) {
		return nil, nil
	}
	if err := unleased(key, record, read, lease, false); err != nil {
		return nil, err
	}
	digest, err := RecordDigest(record)
	if err != nil {
		return nil, err
	}
	own, other := actionCopies(*record.Action, digest.String(), found.Copies)
	switch {
	case now.Sub(record.CreatedAt) < OldRecordAge:
		return nil, fmt.Errorf("%w: the record is younger than %v", ErrRecordState, OldRecordAge)
	case !found.Complete || found.CapturedAt.Before(LegacyActionDeadline(record.CreatedAt)):
		return nil, fmt.Errorf("%w: captured at %s, complete %t", ErrActionUnread, found.CapturedAt, found.Complete)
	case found.Binding != nil || own != nil || other != nil:
		return nil, fmt.Errorf("%w: the action settles on what the read found", ErrActionUnread)
	}
	ended := record
	ended.endLost(LossOldRecord)
	return terminalBatch(key, read.Revision, record, ended, forward, nil)
}

func unleased(key string, record SendRecord, read Entry, lease LeaseRead, undecided bool) error {
	info, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return err
	}
	own, err := keyOf(KindAdmission, key)
	if err != nil {
		return err
	}
	held, err := lease.Record()
	switch {
	case err != nil:
		return err
	case info.Role != record.Role || info.Generation != own.Generation:
		return fmt.Errorf("%w: the lease read %s is not of role %s in generation %d", ErrInvalidRequest, lease.Key, record.Role, own.Generation)
	case held.State != RecordAbsent && !(undecided && held.State == RecordUndecided):
		return fmt.Errorf("%w: role %s has a lease or a mark, which takes over the record", ErrRecordState, record.Role)
	case lease.reflects() < read.Revision:
		return fmt.Errorf("%w: the absence of %s reflects sequence %d, before the record's revision %d", ErrAbsenceUnconfirmed, lease.Key, lease.reflects(), read.Revision)
	}
	return nil
}

// NoticeSlot returns the pending decision that record owes, for a record whose role has no lease to
// hold it, so that GapMarker, NextNoticeStep, SenderNotice and the notice's builder take it as they
// take a lease's slot. streamID is the identity of the current mailbox history, which the lost
// marker names.
func NoticeSlot(record SendRecord, streamID string) (PendingSlot, error) {
	if record.Decision == nil || !record.Decision.Owed {
		return PendingSlot{}, fmt.Errorf("%w: the record owes no decision", ErrRecordState)
	}
	return owedSlot(record, streamID)
}

func readOwed(key string, read Entry, lease LeaseRead) (SendRecord, bool, error) {
	record, err := readSend(key, read)
	if err != nil || record.Decision == nil || !record.Decision.Owed {
		return record, false, err
	}
	return record, true, unleased(key, record, read, lease, true)
}

// ReplaceOwedNonce draws a new nonce for the decision that the record at key owes, for a role that
// lease confirms has no lease, where another message pre-empted the notice id of nonce. It is
// ReplacePendingNonce for a decision that no slot holds. An undecided mark alone is no lease, and what was
// decided before it is finished under it. A lease that takes the decision over rewrites the record in the
// same batch (DecideOwed), so an absence, or a mark, that is older than the record is no confirmation: it
// refuses with ErrAbsenceUnconfirmed, and the lease is read again. A record that owes nothing, or whose
// decision has another nonce by now, changes nothing (nil).
func ReplaceOwedNonce(key string, read Entry, lease LeaseRead, nonce string) (*Batch, error) {
	record, owed, err := readOwed(key, read, lease)
	if err != nil || !owed || record.Decision.Nonce != nonce {
		return nil, err
	}
	replaced := *record.Decision
	replaced.Nonce = newNonce()
	record.Decision = &replaced
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return &batch, err
}

// DischargeNotice takes the owed loss of a send off its record while the role has no lease, which
// lease confirms as ReplaceOwedNonce needs it: of a legacy action that EndAction ended, or of an
// imported stage that DecideStageLoss ended. Both messages of NoticeSlot's decision must be stored:
// marker, its own lost marker on the project's role mailbox in the current mailbox history streamID,
// by the rule of StoredAs, which the record keeps as the loss's evidence, and notice, its sender
// notice. A send that nobody can be told of (Unaddressed) needs its marker alone, and its batch is
// marked UnknownSender. Where the role takes a lease first, DecideOwed finishes the decision under
// the same ids instead. Both writes are conditioned on the record's revision, so only one of them
// lands. A record that owes nothing changes nothing (nil).
func DischargeNotice(key string, read Entry, lease LeaseRead, streamID string, marker, notice MailboxCopy) (*Batch, error) {
	record, owed, err := readOwed(key, read, lease)
	if err != nil || !owed {
		return nil, err
	}
	d := record.Decision
	digest, err := RecordDigest(record)
	if err != nil {
		return nil, err
	}
	subject, err := roleMailbox(record.Role, record.Project)
	if err != nil {
		return nil, err
	}
	gap, ok := PendingNotice{Digest: digest.String(), Reason: NoticeLost, EvidenceStreamID: streamID}.markedBy(marker, subject, &record)
	switch {
	case record.Path != PathAction && !(record.StageDebt && record.Anchor != nil && d.Reason == NoticeLost && d.Origin == LossRecovery) || record.Converted || record.State != SendEnded:
		return nil, fmt.Errorf("%w: a %s record of the %s path is finished through its project's slot", ErrRecordState, record.State, record.Path)
	case !ok:
		return nil, fmt.Errorf("%w: the message at %d is not the lost marker of %s", ErrRecordState, marker.Sequence, record.PublicationID)
	case !record.Unaddressed() && (notice.MsgID != NoticeMsgID(record.PublicationID, d.Nonce) || headerValue(notice.Headers, native.HeaderPublicationDigest) != digest.String()):
		return nil, fmt.Errorf("%w: the message at %d is not the notice %s", ErrRecordState, notice.Sequence, NoticeMsgID(record.PublicationID, d.Nonce))
	}
	discharged := *d
	discharged.Evidence, discharged.Owed = gap.stored(), false
	record.Decision = &discharged
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	batch.UnknownSender = record.Unaddressed()
	return &batch, err
}

// LaneCursor is a leader read of a kept lane's cursor: the lane's stream identity, the last
// sequence that the lane passed, and whether a claim of the lane is in flight.
type LaneCursor struct {
	StreamID string
	Passed   uint64
	Claimed  bool
}

// ActionDone is the evidence that a stored legacy action needs nothing more: for a forward its
// stored occurrence, as a leader read verified it; for a keep the kept lane's cursor, or a leader
// read that found the kept copy Gone. A keep that the first import retired needs neither.
type ActionDone struct {
	Forwarded *EvidenceCopy
	Lane      *LaneCursor
	Gone      bool
}

// SettleAction settles a stored legacy action that no move converted, whose copy lies outside the
// role mailbox, so no lease settles it. A forward settles on its verified stored copy; a keep once
// the first import retired it, once its lane's cursor passed the copy with no claim in flight, or
// once the copy is gone at or past its keep deadline. Without that evidence, or while the
// record's wake is pending, it refuses with ErrRecordState and the record stays stored. It keeps
// the record's answer and first-answer time, so the purge still waits for both.
func SettleAction(key string, read Entry, done ActionDone, now time.Time) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	switch {
	case record.Path != PathAction || record.Converted || record.State != SendStored:
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the record is a %s record of the %s path, no stored legacy action", ErrRecordState, record.State, record.Path)
	case record.WakePending:
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the record's wake is pending", ErrRecordState)
	case !done.shows(record, now):
		return SendRecord{}, Batch{}, fmt.Errorf("%w: nothing shows that the %s at %d is done", ErrRecordState, record.Action.Kind, record.Copy.Sequence)
	}
	record.State = SendSettled
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

func (d ActionDone) shows(record SendRecord, now time.Time) bool {
	copy := *record.Copy
	if record.Action.Kind == ActionForward {
		c := d.Forwarded
		return c != nil && c.SubjectOK && c.DigestOK && c.Copy.StreamID == copy.StreamID && c.Copy.Sequence == copy.Sequence
	}
	until := copy.KeepUntil
	if until.IsZero() {
		until = copy.StoredAt.Add(ExpiryWindow)
	}
	lane := d.Lane
	return record.Retired != nil || d.Gone && !now.Before(until) ||
		lane != nil && lane.StreamID == copy.StreamID && lane.Passed >= copy.Sequence && !lane.Claimed
}
