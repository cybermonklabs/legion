package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The most records that say unread, for one role and for all roles of the generation that serves. Their
// copies stay until a build reads them, so ENVOY_MAILBOXES is sized for these numbers.
const (
	MaxRoleUnread  = 16
	MaxStackUnread = 256
)

// ErrUnreadFull refuses one more record that says unread. The role stays undecided until there is room or a
// build can read the copy.
var ErrUnreadFull = errors.New("rolelease: no more copies can be recorded as unread")

// NoticeRead is what the notification stream holds of one sender's notices: the stream's whole history, and
// the notices under the message's publication id. Read certifies that they were read whole.
type NoticeRead struct {
	Read    bool
	History StreamHistory
	Sent    []SentNotice
}

// DeadLetterRead is a read of the role's dead letters of one project. Read certifies that it was whole.
type DeadLetterRead struct {
	Read  bool
	Found []MailboxCopy
}

// CopyExpiryInput is what the end of a single copy is decided from. Lease is the role's lease key as read,
// and every batch writes it again at that revision, so a helper that was overtaken writes nothing. Records
// are not older than it. Copy is a data copy of the role as the leader stored it, Mailbox the stream's
// identity and end as read before Copies, and Copies everything on the copy's subject, which shows its
// marker. Send is the copy's admission key: a record, or an absence that the leader confirmed no earlier than
// the lease.
type CopyExpiryInput struct {
	Lease   RoleRecord
	Records CopyRecords
	Copy    MailboxCopy
	Mailbox StreamPosition
	Copies  []MailboxCopy
	Send    LeaseRead
	Notices NoticeRead
	Now     time.Time
}

// CopyExpiryStep is the next step of a copy's end. The zero step leaves the copy to something else: its
// deadline, a decision that covers it, or a build that reads it. Write is the batch of the pending or the told
// record; a recovery adds its pin. Publish is the copy's marker, or its sender's notice as a template: the
// service's notice builder makes the subject, the headers and the body from Slot, the decision, and Send, the
// record that says who is owed (SenderNotice). DeadLetter asks for the dead letter of Slot's refusal first
// (RefusalDeadLetter). Told says that the copy owes nothing more.
type CopyExpiryStep struct {
	Write      *Batch
	Publish    *Publish
	Slot       *PendingSlot
	Send       *SendRecord
	DeadLetter bool
	Told       bool
}

type copyDebt struct {
	in         CopyExpiryInput
	letters    DeadLetterRead
	generation uint64
	role       string
	project    string
	held       *HeldCopyRecord
	readable   bool
	// send is the admission record that names the copy, and owner that record or what the copy's bytes say.
	send  *SendRecord
	owner *SendRecord
}

// DecideCopyExpiry decides the next step of one due copy by itself, in a role that an undecided mark closes
// or that keeps no lease after a recovery, also where an earlier copy still has time. It takes only a copy
// that this build reads and that no position, floor, descriptor or committed decision covers. The steps are:
// the record that says pending, with the decision in the send's record under the same nonce; the one notice,
// with an unknown read state, unless an exact one stands already; the copy's expired marker; and the record
// that says told, with the send's record settled. The marker comes after the notice, since a marker alone
// tells the sender nothing. No step moves a position or a floor or deletes the copy: nobody knows the project
// of the copy that closed the role, and a hole above the sweep watermark would stop the role for good.
func DecideCopyExpiry(in CopyExpiryInput) (CopyExpiryStep, error) {
	d, err := readCopyDebt(in, DeadLetterRead{})
	if err != nil {
		return CopyExpiryStep{}, err
	}
	switch s := in.Lease.State; {
	case in.Lease.Lease.Undecided == nil && s != RecordGuarded && s != RecordUnleased:
		return CopyExpiryStep{}, fmt.Errorf("%w: %s is %s with no undecided mark, and its own expiry decides its copies", ErrRecordState, in.Lease.Key, s)
	case d.held != nil:
		return d.next()
	case !d.readable || d.staged() || d.decided() || d.committed() || d.finished() || in.Now.Before(ExpiryDeadline(in.Copy, d.owner)):
		return CopyExpiryStep{}, nil
	}
	return d.next()
}

// DecideCopyRead decides the next step of a copy whose end its own record keeps, in a role of any state. A
// record that says unread waits until this build reads the copy, or an admission record names it: then the
// sender is told as DecideCopyExpiry tells it, under the record's nonce. A decision that was committed for the
// copy before, an expiry, a refusal or a loss, is finished and not made again, and one that is finished
// already gets the marker alone. While the project's slot holds that decision, the slot finishes it first. A
// record that says pending goes on where it stopped. An unreadable copy that an admission record names needs
// no unread record: at its 72 hours it is told from that record, unless a position already shows it handled
// (SettleSendRecord). A readable copy without a record is left to the role's own expiry. letters are the dead
// letters of the copy's project.
func DecideCopyRead(in CopyExpiryInput, letters DeadLetterRead) (CopyExpiryStep, error) {
	d, err := readCopyDebt(in, letters)
	switch {
	case err != nil:
		return CopyExpiryStep{}, err
	case d.owner == nil || d.staged() && !d.finished():
		return CopyExpiryStep{}, nil
	case d.held == nil && (d.readable || d.decided() && !d.committed() && !d.finished() || in.Now.Before(in.Copy.StoredAt.Add(ExpiryWindow))):
		return CopyExpiryStep{}, nil
	}
	return d.next()
}

func readCopyDebt(in CopyExpiryInput, letters DeadLetterRead) (*copyDebt, error) {
	c := in.Copy
	info, err := keyOf(KindLease, in.Lease.Key)
	if err != nil {
		return nil, err
	}
	project, ok := copyProjectOf(info.Role, c)
	switch {
	case !ok:
		return nil, fmt.Errorf("%w: the copy at %d is no data copy of %s", ErrInvalidRequest, c.Sequence, info.Role)
	case c.StreamID != in.Mailbox.StreamID || c.Sequence > in.Mailbox.Sequence:
		return nil, fmt.Errorf("%w: the copy at %d of stream %s is not in the read of stream %s to %d", ErrIncompleteEvidence, c.Sequence, c.StreamID, in.Mailbox.StreamID, in.Mailbox.Sequence)
	case !slices.ContainsFunc(in.Copies, func(o MailboxCopy) bool { return o.StreamID == c.StreamID && o.Sequence == c.Sequence }):
		return nil, fmt.Errorf("%w: the copies of %s were read without the one at %d", ErrIncompleteEvidence, c.Subject, c.Sequence)
	}
	if a := in.Lease.Lease.Active; a != nil {
		if state, ok := a.Projects[project]; ok && state.StreamID != c.StreamID {
			return nil, fmt.Errorf("%w: the positions of %s count in stream %s, and the copy at %d lies in %s", ErrIncompleteEvidence, project, state.StreamID, c.Sequence, c.StreamID)
		}
	}
	if err := in.Records.since(info.Generation, info.Role, in.Lease.Revision); err != nil {
		return nil, err
	}
	d := &copyDebt{in: in, letters: letters, generation: info.Generation, role: info.Role, project: project}
	if d.held, err = in.Records.Of(c); err != nil {
		return nil, err
	}
	key, own, unread := readRoleCopy(info.Generation, info.Role, project, c)
	if unread == nil {
		d.readable, d.owner = true, &own
		if in.Send.Key != key {
			return nil, fmt.Errorf("%w: %q is not %s, the key of the copy's send", ErrInvalidRequest, in.Send.Key, key)
		}
	}
	return d, d.readSend()
}

func (d *copyDebt) readSend() error {
	read := d.in.Send
	info, err := keyOf(KindAdmission, read.Key)
	if err != nil {
		return err
	}
	if info.Generation != d.generation {
		return fmt.Errorf("%w: %s is not of generation %d", ErrInvalidRequest, read.Key, d.generation)
	}
	send, err := read.sendAsOf(d.in.Lease.Revision)
	switch {
	case err != nil || send == nil:
		return err
	case send.State == SendAccepting:
		return fmt.Errorf("%w: the admission of %s is completed first", ErrRecordState, send.PublicationID)
	case send.Role == d.role && send.Project == d.project && send.namesStored(d.in.Copy):
		d.send, d.owner = send, send
	}
	return nil
}

// namesStored compares the stored identity only where the copy still states one: a copy that no build reads
// can have lost its headers too.
func (r SendRecord) namesStored(c MailboxCopy) bool {
	at, stated := r.OriginalCopy(), storedStreamID(c)
	return at != nil && at.Sequence == c.Sequence && at.StoredAt.Equal(c.StoredAt) && (at.StreamID == stated || !isStreamID(stated))
}

// staged reports an imported copy that no committed import names. What its move can still owe is the stage's
// (DecideStageDebt), so this path tells nobody of it, unless its own record says that somebody is owed.
func (d *copyDebt) staged() bool {
	switch {
	case d.owner == nil:
		return false
	case d.send != nil:
		return d.send.StageDebt || !ImportRecordEffective(d.in.Lease, *d.send)
	}
	return d.owner.Anchor != nil && d.held == nil
}

func (d *copyDebt) decided() bool {
	a := d.in.Lease.Lease.Active
	return a != nil && CopyDecided(a.Projects[d.project], d.in.Copy.Sequence, nil)
}

func (d *copyDebt) slotted() bool {
	a := d.in.Lease.Lease.Active
	return a != nil && a.Projects[d.project].Pending.names(d.in.Copy.Sequence)
}

func (d *copyDebt) committed() bool { return d.send != nil && d.send.Decision != nil }

func (d *copyDebt) finished() bool {
	s := d.send
	return s != nil && (s.received() || s.Decision != nil && !s.Decision.Owed)
}

func (d *copyDebt) next() (CopyExpiryStep, error) {
	pending := d.held != nil && d.held.State == CopyPending
	switch {
	case d.held != nil && d.held.State == CopyTold:
		return CopyExpiryStep{Told: true}, nil
	case d.owner == nil, d.slotted():
		return CopyExpiryStep{}, nil
	case d.send != nil && d.send.WakePending:
		return CopyExpiryStep{}, fmt.Errorf("%w: the wake of %s is pending", ErrRecordState, d.send.PublicationID)
	case !pending && !d.finished():
		return d.pend()
	}
	told, err := d.answered()
	if err != nil {
		return CopyExpiryStep{}, err
	}
	if pending && told == nil && !d.owner.Unaddressed() {
		return d.tell()
	}
	return d.end(told)
}

func (d *copyDebt) nonce() string {
	switch {
	case d.held != nil:
		return d.held.Nonce
	case d.send != nil && d.send.Decision != nil:
		return d.send.Decision.Nonce
	}
	return newNonce()
}

func (d *copyDebt) record(state CopyState, nonce string, end *DebtEnd) CopyRecord {
	c := d.in.Copy
	return CopyRecord{State: state, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, Nonce: nonce, EndedBy: end}
}

func (d *copyDebt) pend() (CopyExpiryStep, error) {
	record := d.record(CopyPending, d.nonce(), nil)
	var owing *SendRecord
	if d.send != nil {
		owing = new(*d.send)
		owing.Decision = new(d.decision(record.Nonce))
		owing.Decision.Owed = true
	}
	return d.write(record, owing)
}

func (d *copyDebt) decision(nonce string) SendDecision {
	if d.send == nil || d.send.Decision == nil {
		return SendDecision{Reason: NoticeExpired, Nonce: nonce, ReadState: ReadUnknown}
	}
	committed := *d.send.Decision
	committed.Nonce = nonce
	return committed
}

func (d *copyDebt) write(record CopyRecord, send *SendRecord) (CopyExpiryStep, error) {
	op, kind, err := CopyRecordWrite(d.in.Records, record)
	if err != nil {
		return CopyExpiryStep{}, err
	}
	ops, err := d.in.Lease.unchanged()
	if err != nil {
		return CopyExpiryStep{}, err
	}
	kinds, ops := []WriteKind{kind}, append(ops, op)
	if send != nil {
		op, err := sendOp(d.in.Send.Key, d.in.Send.Entry.Revision, *send)
		if err != nil {
			return CopyExpiryStep{}, err
		}
		kinds, ops = append(kinds, WriteAdmissionTransition), append(ops, op)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return CopyExpiryStep{Write: &batch}, nil
}

// answered returns the notice that told the sender of this very message, whatever its reason: one under the
// record's nonce, or one that states the copy.
func (d *copyDebt) answered() (*SentNotice, error) {
	read := d.in.Notices
	if !read.Read {
		return nil, fmt.Errorf("%w: the notices of %s were not read whole", ErrIncompleteEvidence, d.owner.PublicationID)
	}
	digest, _, err := sendIdentity(*d.owner)
	if err != nil {
		return nil, err
	}
	nonce := d.nonce()
	for _, sent := range read.Sent {
		n := PendingNotice{PublicationID: d.owner.PublicationID, Digest: digest, Reason: sent.Reason}
		if !n.toldBy(sent, d.owner.OriginalCopy(), nonce) {
			continue
		}
		if sent.StreamID != read.History.StreamID {
			return nil, fmt.Errorf("%w: the notice at %d is of stream %s, and the history of %s", ErrIncompleteEvidence, sent.Sequence, sent.StreamID, read.History.StreamID)
		}
		return &sent, nil
	}
	return nil, nil
}

func (d *copyDebt) tell() (CopyExpiryStep, error) {
	owed := *d.owner
	owed.Decision = new(d.decision(d.held.Nonce))
	slot, err := owedSlot(owed, d.in.Copy.StreamID)
	if err != nil {
		return CopyExpiryStep{}, err
	}
	step := CopyExpiryStep{Slot: &slot, Send: d.owner}
	if f := slot.Refusal; f != nil && f.owesDeadLetter(false) {
		if !d.letters.Read {
			return CopyExpiryStep{}, fmt.Errorf("%w: the dead letters of %s were not read whole", ErrIncompleteEvidence, d.project)
		}
		letter, _, err := deadLetterOf(d.role, d.project, *d.owner.OriginalCopy(), d.letters.Found, d.owner.sentBy)
		if err != nil {
			return CopyExpiryStep{}, err
		}
		if step.DeadLetter = letter == nil; step.DeadLetter {
			return step, nil
		}
	}
	notice, err := SenderNotice(slot, "", nil, nil)
	if err != nil {
		return CopyExpiryStep{}, err
	}
	step.Publish = &notice
	return step, nil
}

func (d *copyDebt) end(told *SentNotice) (CopyExpiryStep, error) {
	digest, _, err := sendIdentity(*d.owner)
	if err != nil {
		return CopyExpiryStep{}, err
	}
	c, nonce := d.in.Copy, d.nonce()
	n := PendingNotice{PublicationID: d.owner.PublicationID, Digest: digest, Sequence: c.Sequence, Reason: NoticeExpired, Nonce: nonce, EvidenceStreamID: c.StreamID}
	at := slices.IndexFunc(d.in.Copies, func(m MailboxCopy) bool {
		_, own := n.markedBy(m, c.Subject, d.send)
		return own
	})
	if at < 0 {
		marker, err := GapMarker(d.role, d.project, n)
		if err != nil {
			return CopyExpiryStep{}, err
		}
		return CopyExpiryStep{Publish: &marker}, nil
	}
	end := DebtEnd{Stream: native.MailboxStream, StreamID: c.StreamID, Sequence: d.in.Copies[at].Sequence}
	if told != nil {
		end = DebtEnd{Stream: NotificationStream, StreamID: told.StreamID, Sequence: told.Sequence}
	}
	var settled *SendRecord
	if d.send != nil && !d.finished() {
		settled = new(*d.send)
		settled.Decision = new(d.decision(nonce))
		settled.Decision.Owed = false
		if settled.State == SendStored {
			settled.State = SendSettled
		}
	}
	step, err := d.write(d.record(CopyTold, nonce, &end), settled)
	if err == nil {
		step.Write.UnknownSender = !d.finished() && d.owner.Unaddressed()
	}
	return step, err
}

// UnreadInput is what the record of a copy that no build reads is decided from. Records is one whole listing
// of every copy record of the generation (CopyRecordFilter), no older than Lease and Stamp. Stamp is the
// serving stamp, whose key the write takes again: the count of a stack has no key of its own, and two
// replicas would otherwise both take the last place. A recovery gives its pin instead, with the stamp in
// Records, and adds it to the batch. NamedBy is the leader read of the copy's index key, or of the admission
// key that it names.
type UnreadInput struct {
	Lease   RoleRecord
	Records Listing
	Stamp   KeyRead
	Pin     *RecoveryPin
	Copy    MailboxCopy
	NamedBy LeaseRead
	Now     time.Time
}

// DecideUnread gives a copy that this build cannot read its record that says unread, once the copy is 72
// hours old by the leader's stored time, so that the role can open again and the copy stays. It writes nothing
// for a younger copy or one that has its record. A copy that an admission record names is refused, since its
// sender is told from that record (DecideCopyRead). It refuses with ErrUnreadFull past MaxRoleUnread and
// MaxStackUnread.
func DecideUnread(in UnreadInput) (*Batch, error) {
	info, err := keyOf(KindLease, in.Lease.Key)
	if err != nil {
		return nil, err
	}
	project, ok := copyProjectOf(info.Role, in.Copy)
	if !ok {
		return nil, fmt.Errorf("%w: the copy at %d is no data copy of %s", ErrInvalidRequest, in.Copy.Sequence, info.Role)
	}
	if err := in.Records.whole(CopyRecordFilter(info.Generation)); err != nil {
		return nil, err
	}
	records, err := ReadCopyRecords(info.Generation, info.Role, in.Records)
	if err != nil {
		return nil, err
	}
	if err := records.since(info.Generation, info.Role, in.Lease.Revision); err != nil {
		return nil, err
	}
	held, err := records.Of(in.Copy)
	if err != nil || held != nil || in.Now.Before(in.Copy.StoredAt.Add(ExpiryWindow)) {
		return nil, err
	}
	if _, _, unread := readRoleCopy(info.Generation, info.Role, project, in.Copy); unread == nil {
		return nil, fmt.Errorf("%w: this build reads the copy at %d", ErrRecordState, in.Copy.Sequence)
	}
	if err := in.unnamed(info, project); err != nil {
		return nil, err
	}
	stamp, err := in.stamped(info.Generation)
	if err != nil {
		return nil, err
	}
	if err := roomForUnread(info, in.Records); err != nil {
		return nil, err
	}
	op, kind, err := CopyRecordWrite(records, CopyRecord{
		State: CopyUnread, StreamID: in.Copy.StreamID, Sequence: in.Copy.Sequence, StoredAt: in.Copy.StoredAt, Nonce: newNonce(),
	})
	if err != nil {
		return nil, err
	}
	ops, err := in.Lease.unchanged()
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{kind}, slices.Concat(ops, []KeyOp{op}, stamp)...)
	return &batch, nil
}

func (in UnreadInput) unnamed(lease KeyInfo, project string) error {
	_, stands, err := in.NamedBy.held(in.NamedBy.Key)
	if err != nil {
		return err
	}
	info, err := ParseKey(in.NamedBy.Key)
	switch {
	case err != nil:
		return err
	case info.Generation != lease.Generation || info.Kind != KindAdmission && info.Kind != KindIndex,
		info.Kind == KindIndex && (info.Role != lease.Role || info.Project != project || info.Sequence != in.Copy.Sequence):
		return fmt.Errorf("%w: %s is not the copy's index key or an admission key of generation %d", ErrInvalidRequest, in.NamedBy.Key, lease.Generation)
	}
	if err := in.NamedBy.notBefore(in.Lease.Revision); err != nil || !stands {
		return err
	}
	if info.Kind == KindAdmission {
		send, err := readSend(in.NamedBy.Key, in.NamedBy.Entry)
		if err != nil || !send.namesStored(in.Copy) {
			return err
		}
	}
	return fmt.Errorf("%w: %s names the copy at %d, whose sender is told from the admission record", ErrRecordState, in.NamedBy.Key, in.Copy.Sequence)
}

func (in UnreadInput) stamped(generation uint64) ([]KeyOp, error) {
	if in.Pin != nil {
		if in.Pin.generation != generation {
			return nil, fmt.Errorf("%w: the pin is of generation %d, and the lease of %d", ErrInvalidRequest, in.Pin.generation, generation)
		}
		return nil, in.Pin.holds(in.Records)
	}
	value, ok := in.Stamp.valueUnder(StampKey)
	if !ok {
		return nil, fmt.Errorf("%w: the read holds no stamp", ErrIncompleteEvidence)
	}
	stamp, err := DecodeStamp(StampKey, value)
	switch {
	case err != nil:
		return nil, err
	case stamp.State != GenerationServing || stamp.Generation != generation:
		return nil, fmt.Errorf("%w: the stamp is %s, and without a recovery's pin only generation %d in service takes the record", ErrIncompleteEvidence, stamp, generation)
	case in.Records.LastSequence < in.Stamp.Entry.Revision:
		return nil, fmt.Errorf("%w: the records were listed at %d, before the stamp's revision %d", ErrReadBehind, in.Records.LastSequence, in.Stamp.Entry.Revision)
	}
	return []KeyOp{UpdateOp(StampKey, value, in.Stamp.Entry.Revision)}, nil
}

func roomForUnread(lease KeyInfo, records Listing) error {
	role, stack := 0, 0
	for _, e := range records.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return err
		}
		if e.Deleted || info.Kind != KindCopyRecord || info.Generation != lease.Generation {
			continue
		}
		record, err := DecodeCopyRecord(e.Key, e.Value)
		if err != nil {
			return err
		}
		if record.State != CopyUnread {
			continue
		}
		stack++
		if info.Role == lease.Role {
			role++
		}
	}
	if role >= MaxRoleUnread || stack >= MaxStackUnread {
		return fmt.Errorf("%w: role %s has %d of %d, and the stack %d of %d", ErrUnreadFull, lease.Role, role, MaxRoleUnread, stack, MaxStackUnread)
	}
	return nil
}

// ToldCopy is what the sweep does with a copy whose record says told: delete it, or write the record back to
// pending. The zero value keeps the copy.
type ToldCopy struct {
	Delete bool
	Write  *Batch
}

// DecideToldCopy decides whether the sweep may delete a copy whose own record says told, once the role's
// sweep watermark has passed it. A role that keeps no lease has no watermark, and an undecided one deletes
// nothing. The notice that ended the debt has to stand still: a recovery of its stream can have taken it, and
// then the record goes back to pending under the same nonce, so that the sender is told again under the same
// id. A marker of the copy lies in the copy's own stream and stands as long as the copy does. notices is the
// history of the notification stream.
func DecideToldCopy(lease RoleRecord, records CopyRecords, c MailboxCopy, notices StreamHistory) (ToldCopy, error) {
	info, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return ToldCopy{}, err
	}
	if err := records.since(info.Generation, info.Role, lease.Revision); err != nil {
		return ToldCopy{}, err
	}
	held, err := records.Of(c)
	switch {
	case err != nil:
		return ToldCopy{}, err
	case held == nil:
		return ToldCopy{}, fmt.Errorf("%w: the copy at %d has no record of its own", ErrRecordState, c.Sequence)
	case held.State != CopyTold, lease.Mutation() != MutationLeased, lease.Lease.Active.SweepWatermarkFor(c.StreamID) < c.Sequence:
		return ToldCopy{}, nil
	case held.EndedBy.Stream != NotificationStream:
		return ToldCopy{Delete: true}, nil
	}
	stands, err := notices.Keeps(StreamPosition{StreamID: held.EndedBy.StreamID, Sequence: held.EndedBy.Sequence})
	if err != nil || stands {
		return ToldCopy{Delete: stands}, err
	}
	back := held.CopyRecord
	back.State, back.EndedBy = CopyPending, nil
	op, kind, err := CopyRecordWrite(records, back)
	if err != nil {
		return ToldCopy{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{kind}, op)
	return ToldCopy{Write: &batch}, nil
}

// DecideCopyRecordDelete deletes the record of a told copy that the sweep has deleted, by read, the leader's
// read of the copy's sequence. It writes nothing where no record of that sequence stands. The record goes
// after the copy: a copy without it would be mail again.
func DecideCopyRecordDelete(records CopyRecords, read SequenceRead) (*Batch, error) {
	if err := records.read(); err != nil {
		return nil, err
	}
	held, ok := records.records[read.Sequence]
	switch {
	case !ok:
		return nil, nil
	case read.StreamID != held.StreamID:
		return nil, fmt.Errorf("%w: %s is of stream %s, and sequence %d was read in %s", ErrIncompleteEvidence, held.Key, held.StreamID, read.Sequence, read.StreamID)
	case held.State != CopyTold || !read.Empty:
		return nil, fmt.Errorf("%w: %s says %s, and its copy is gone %t", ErrRecordState, held.Key, held.State, read.Empty)
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteCopyRecordDelete}, DeleteOp(held.Key, held.Revision))
	return &batch, nil
}

func (r RoleRecord) unchanged() ([]KeyOp, error) {
	if r.State == RecordAbsent {
		return nil, nil
	}
	value, err := EncodeLease(r.Lease)
	if err != nil {
		return nil, err
	}
	return []KeyOp{UpdateOp(r.Key, value, r.Revision)}, nil
}

// since refuses records that can miss one that stood when the lease was read: the write of a first record
// writes the lease too, so a decision on that lease and on records from after it loses to every later one.
func (r CopyRecords) since(generation uint64, role string, revision uint64) error {
	switch err := r.read(); {
	case err != nil:
		return err
	case r.Generation != generation || r.Role != role:
		return fmt.Errorf("%w: the copy records are of role %s in generation %d, not of %s in %d", ErrInvalidRequest, r.Role, r.Generation, role, generation)
	case r.Through < revision:
		return fmt.Errorf("%w: the copy records were listed at %d, before the lease read at %d", ErrIncompleteEvidence, r.Through, revision)
	}
	return nil
}

// at returns the record of the copy at sequence of the present stream, nil where none stands. Of also
// compares the stored time, for a caller that has the copy.
func (r CopyRecords) at(streamID string, sequence uint64) *CopyRecord {
	held, ok := r.records[sequence]
	if !ok || held.StreamID != streamID {
		return nil
	}
	return &held.CopyRecord
}

// ofSend returns the record of the send's own copy. A send keeps the identity that was stored with its copy,
// which a restore replaces, so the stored time tells the copy from a later one at the same sequence.
func (r CopyRecords) ofSend(s SendRecord, generation, revision uint64) (*CopyRecord, error) {
	at := s.OriginalCopy()
	if at == nil || s.Path == PathAction && !s.Converted {
		return nil, nil
	}
	if err := r.since(generation, s.Role, revision); err != nil {
		return nil, err
	}
	held, ok := r.records[at.Sequence]
	if !ok || !held.StoredAt.Equal(at.StoredAt) {
		return nil, nil
	}
	return &held.CopyRecord, nil
}

func (r *HeldCopyRecord) own() *CopyRecord {
	if r == nil {
		return nil
	}
	return &r.CopyRecord
}
