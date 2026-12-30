package rolelease

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ExpiryWindow is the fixed time from a role copy's stored time to its expiry deadline.
const ExpiryWindow = 72 * time.Hour

// ExpiryDeadline returns the fixed deadline of a leader-stored role copy: its stored time plus
// ExpiryWindow, or for an imported copy whose record keeps the original anchor, the anchor's
// stored time plus ExpiryWindow, with no fresh wait. The record's creation time, the stream's age,
// and a cut's, a holder's or an import's time play no part.
func ExpiryDeadline(c MailboxCopy, record *SendRecord) time.Time {
	if record != nil && record.Anchor != nil {
		return record.Anchor.StoredAt.Add(ExpiryWindow)
	}
	return c.StoredAt.Add(ExpiryWindow)
}

// ExpiryOutcome is the outcome of an expiry decision.
type ExpiryOutcome string

// The expiry outcomes. Decided commits the floor and the pending notice. NotDue is a copy before
// its deadline; SlotBusy a project whose pending slot holds another decision, which is drained
// first; CompleteFirst a copy whose admission record is still accepting; Settled a copy already
// decided; Owed a copy whose record holds an owed decision, which DecideOwed finishes; Scan a due
// copy whose stored prefix is not scanned to its end, which ScanPrefix continues; Blocked a copy
// behind an earlier undecided one, the scan's blocker, which is decided first. Recorded is a copy with
// a record of its own, which DecideCopyRead finishes. Unavailable is a lease that answers nothing now,
// or a copy of another stream than the project's: both are read again. Only Decided writes.
const (
	ExpiryDecided       ExpiryOutcome = "decided"
	ExpiryNotDue        ExpiryOutcome = "not_due"
	ExpirySlotBusy      ExpiryOutcome = "slot_busy"
	ExpiryCompleteFirst ExpiryOutcome = "complete_first"
	ExpirySettled       ExpiryOutcome = "settled"
	ExpiryOwed          ExpiryOutcome = "owed"
	ExpiryScan          ExpiryOutcome = "scan"
	ExpiryBlocked       ExpiryOutcome = "blocked"
	ExpiryRecorded      ExpiryOutcome = "recorded"
	ExpiryNoLease       ExpiryOutcome = "no_lease"
	ExpiryUnavailable   ExpiryOutcome = "unavailable"
)

// ExpiryDecision is an expiry decision: its outcome, the compare-and-set on the revision read
// (nil when it writes nothing) with the record that it commits, the pending notice that the write
// installs, and the prefix scan that Scan continues and whose blocker Blocked names.
type ExpiryDecision struct {
	Outcome ExpiryOutcome
	Write   *Batch
	Lease   *Lease
	Notice  *PendingNotice
	Scan    PrefixScan
}

// ReadStateOf returns the read state that an expiry decision freezes for a data copy at seq of
// stream streamID: unknown while legacy conservatism holds, while the copy's record keeps unknown
// prior read state, when the project's exposure coordinates belong to another stream history, or
// when seq is at or below E or K; known unread only for an otherwise unexposed copy.
func ReadStateOf(a *Active, project string, streamID string, seq uint64, record *SendRecord) ReadState {
	state, held := a.Projects[project]
	switch {
	case a.LegacyConservative, record != nil && record.ReadUnknown:
		return ReadUnknown
	case held && state.StreamID != streamID && (state.ExposedThrough > 0 || state.UncertainThrough > 0):
		return ReadUnknown
	case held && seq <= max(state.ExposedThrough, state.UncertainThrough):
		return ReadUnknown
	}
	return ReadUnread
}

// DecideExpiry decides the expiry of c, the leader's first data copy of its project above the
// project's settled bound, on a read of the role's lease, with record, the read of the copy's admission
// key, no older than the lease (sendAsOf). It requires the fixed deadline, an empty pending slot of the
// project and a record that is not accepting and owes no decision; it waits for neither E, O nor
// quiescence. The stored-prefix rule applies through scan as it does for a receipt, since the floor
// passes every copy below c: scan starts zero, ScanPrefix continues it, and an earlier data copy blocks
// c. The floor also passes an imported copy that no import committed, with no marker and no notice. One
// compare-and-set raises only the expiry floor to the copy and installs its pending notice: the
// publication with its digest and id-hash, the reason expired, the read state frozen by
// ReadStateOf, a random 128-bit nonce and the copy's stream identity. The handled position never
// moves, and a concurrent receipt invalidates the revision. copies are the own records of the role's copies,
// listed no earlier than the lease.
func DecideExpiry(read LeaseRead, c MailboxCopy, record LeaseRead, copies CopyRecords, scan PrefixScan, now time.Time) (ExpiryDecision, error) {
	r, gate, err := read.gate()
	if err != nil {
		return ExpiryDecision{}, err
	}
	switch gate {
	case MutationNoLease:
		return ExpiryDecision{Outcome: ExpiryNoLease}, nil
	case MutationUnavailable:
		return ExpiryDecision{Outcome: ExpiryUnavailable}, nil
	}
	current := r.Lease
	project, ok := copyProjectOf(current.Role, c)
	if !ok || !isRecordText(c.PublicationID) {
		return ExpiryDecision{}, fmt.Errorf("%w: the copy at %d is no data copy of %s", ErrInvalidRequest, c.Sequence, current.Role)
	}
	if err := copies.since(current.Generation, current.Role, r.Revision); err != nil {
		return ExpiryDecision{}, err
	}
	switch own, err := copies.Of(c); {
	case err != nil:
		return ExpiryDecision{}, err
	case own != nil:
		return ExpiryDecision{Outcome: ExpiryRecorded, Lease: &current, Scan: scan}, nil
	}
	send, err := record.sendAsOf(r.Revision)
	switch {
	case err != nil:
		return ExpiryDecision{}, err
	case send == nil:
		return ExpiryDecision{}, fmt.Errorf("%w: the copy at %d has no admission record", ErrRecordState, c.Sequence)
	}
	digest, idHash, err := recordsCopy(*send, current.Role, project, c)
	if err != nil {
		return ExpiryDecision{}, err
	}
	a := current.Active
	state, held := a.Projects[project]
	kinds := []WriteKind{WriteFloor, WritePendingSlot}
	if !held {
		state = ProjectState{StreamID: c.StreamID}
		kinds = append(kinds, WriteLeaseGrowth)
	}
	if scan, err = scan.resume(current, project, state, c.Sequence, copies); err != nil {
		return ExpiryDecision{}, err
	}
	end := func(outcome ExpiryOutcome) (ExpiryDecision, error) {
		return ExpiryDecision{Outcome: outcome, Lease: &current, Scan: scan}, nil
	}
	switch {
	case c.StreamID != state.StreamID:
		return end(ExpiryUnavailable)
	case c.Sequence <= state.SettledThrough() || state.Retention.Covers(c.Sequence):
		return end(ExpirySettled)
	case state.Pending != nil:
		return end(ExpirySlotBusy)
	case send.owed(c.Sequence):
		return end(ExpiryOwed)
	case send.State == SendAccepting:
		return end(ExpiryCompleteFirst)
	case now.Before(ExpiryDeadline(c, send)):
		return end(ExpiryNotDue)
	case scan.Blocker != nil:
		return end(ExpiryBlocked)
	case !scan.Complete():
		return end(ExpiryScan)
	}
	notice := PendingNotice{
		PublicationID: c.PublicationID, Digest: digest, IDHash: idHash, Sequence: c.Sequence, Reason: NoticeExpired,
		ReadState: ReadStateOf(a, project, c.StreamID, c.Sequence, send), Nonce: newNonce(), EvidenceStreamID: c.StreamID,
	}
	state.Floor = c.Sequence
	state.Pending = &PendingSlot{Notice: &notice}
	next := a.clone()
	next.Projects[project] = state
	lease := r.with(next)
	value, err := EncodeLease(lease)
	if err != nil {
		return ExpiryDecision{}, err
	}
	write := NewBatch(LeaseBucket, kinds, UpdateOp(r.Key, value, r.Revision))
	return ExpiryDecision{Outcome: ExpiryDecided, Write: &write, Lease: &lease, Notice: &notice}, nil
}

// RecordDigest returns the publication digest that record's canonical copy carries, or would
// have carried, from the record's origin subject. The lost marker of a record with no copy is
// stored under it.
func RecordDigest(record SendRecord) (native.PublicationDigest, error) {
	return native.ComputePublicationDigest(record.StatedSender, native.MsgIDPublicationID(record.PublicationID), record.OriginSubject)
}

// MarkerMsgID returns the message id of the gap marker of a publication: role-gap:<publication
// digest>:<reason>. Every retry of the marker reuses it.
func MarkerMsgID(digest native.PublicationDigest, reason NoticeReason) string {
	return markerID(digest.String(), reason)
}

func markerID(digest string, reason NoticeReason) string {
	return "role-gap:" + digest + ":" + string(reason)
}

// NoticeMsgID returns the message id of a pending decision's sender notice:
// role-expired:<publication id>:<nonce>. The role service's notice builder takes it as input, and
// every retry under the same nonce reuses it.
func NoticeMsgID(publicationID, nonce string) string {
	return "role-expired:" + publicationID + ":" + nonce
}

type markerBody struct {
	Nonce string `json:"nonce"`
}

// GapMarker describes the gap marker of a pending notice on its project's role mailbox subject,
// under MarkerMsgID of the notice's publication digest, with the evidence stream identity and the
// notice's nonce in its body: an expiry marker naming the covered sequence, or a recovery-loss
// marker for a lost notice, which names no sequence and covers its own stored one, as a role
// frame's lost gap does. It needs neither the send's record nor its copy. BindRoleGapPredecessor
// binds the template to a fresh leader-observed subject predecessor before storage.
func GapMarker(role, project string, notice PendingNotice) (Publish, error) {
	if notice.Reason == NoticeLost {
		return lostMarker(role, project, notice, NoticeLost)
	}
	return gapMarker(role, project, notice, WriteExpiryMarker, NoticeExpired, native.Headers{
		{Name: native.HeaderGapKind, Value: native.GapKindExpired},
		{Name: native.HeaderGapSeq, Value: strconv.FormatUint(notice.Sequence, 10)},
	})
}

func lostMarker(role, project string, notice PendingNotice, id NoticeReason) (Publish, error) {
	return gapMarker(role, project, notice, WriteLossMarker, id, native.Headers{{Name: native.HeaderGapKind, Value: native.GapKindLost}})
}

func gapMarker(role, project string, notice PendingNotice, kind WriteKind, id NoticeReason, gap native.Headers) (Publish, error) {
	if !isLowerHex(notice.Digest, 64) {
		return Publish{}, fmt.Errorf("%w: %q is no publication digest", ErrInvalidRequest, notice.Digest)
	}
	subject, err := roleMailbox(role, project)
	if err != nil {
		return Publish{}, err
	}
	body, err := json.Marshal(markerBody{Nonce: notice.Nonce})
	if err != nil {
		return Publish{}, err
	}
	headers := slices.Concat(native.Headers{
		{Name: native.HeaderNatsMsgID, Value: markerID(notice.Digest, id)},
		{Name: native.HeaderMarker, Value: native.MarkerGap},
	}, gap, native.Headers{
		{Name: native.HeaderPublicationDigest, Value: notice.Digest},
		{Name: native.HeaderMailboxStreamID, Value: notice.EvidenceStreamID},
		{Name: native.HeaderNatsTTL, Value: native.RoleCopyTTL},
	})
	p := NewPublish(kind, subject, markerID(notice.Digest, id), headers, body)
	p.PublicationID = notice.PublicationID
	return p, nil
}

// SenderNotice describes the sender notice of a project's pending decision, an expiry or loss
// notice or a recipient refusal's notice, on subject with the headers and body that the role
// service's notice builder made from NoticeMsgID, under that id, and with the publication digest
// of the decided send, which tells the notices of two callers' sends under one publication id
// apart.
func SenderNotice(slot PendingSlot, subject string, headers native.Headers, body []byte) (Publish, error) {
	var publication, digest, nonce string
	switch {
	case slot.Notice != nil:
		publication, digest, nonce = slot.Notice.PublicationID, slot.Notice.Digest, slot.Notice.Nonce
	case slot.Refusal != nil:
		publication, digest, nonce = slot.Refusal.PublicationID, slot.Refusal.Digest, slot.Refusal.Nonce
	default:
		return Publish{}, fmt.Errorf("%w: the pending slot is empty", ErrInvalidRequest)
	}
	headers = slices.DeleteFunc(slices.Clone(headers), func(h native.HeaderField) bool { return h.Name == native.HeaderPublicationDigest })
	headers = append(headers, native.HeaderField{Name: native.HeaderPublicationDigest, Value: digest})
	p := NewPublish(WriteSenderNotice, subject, NoticeMsgID(publication, nonce), headers, body)
	p.PublicationID = publication
	return p, nil
}

// NoticeOriginal returns the position of the decided send's own copy that the notice of slot states,
// or nil where neither the slot nor send, the record of its admission key or nil, holds it. A
// recovery takes a notice for a decision by this position, so a marker's is never given for it.
func NoticeOriginal(slot PendingSlot, send *SendRecord) *StreamPosition {
	if f := slot.Refusal; f != nil {
		return &StreamPosition{StreamID: f.StreamID, Sequence: f.Sequence}
	}
	if send == nil || !slotNames(&slot, *send) {
		return nil
	}
	original := send.OriginalCopy()
	if original == nil {
		return nil
	}
	return &StreamPosition{StreamID: original.StreamID, Sequence: original.Sequence}
}

// StoredAs reports whether stored, the stream leader's read of the sequence that a publication's
// answer named, a duplicate answer's included, is that publication: its subject, its message id
// and, where it carries one, its publication digest. A gap marker must also lie in the stream
// history that p names, and be this decision's own, since a later send under the same id reuses the
// marker's id and digest: an expiry marker covers the copy that p names, or is the record that a
// recovery moved the decision to, and a lost marker, which covers only itself, is the one that the
// send's decision keeps as evidence or was stored since the send began. start, the pass's start read
// of the slot's record, gives that send; a gone one tells no two lost markers apart. Only then is the
// answer evidence of a store.
func StoredAs(p Publish, stored MailboxCopy, start NoticeStart) bool {
	if stored.Subject != p.Subject || stored.MsgID != p.MsgID {
		return false
	}
	digest := headerValue(p.Headers, native.HeaderPublicationDigest)
	switch {
	case digest == "":
		return true
	case headerValue(p.Headers, native.HeaderMarker) == "":
		return headerValue(stored.Headers, native.HeaderPublicationDigest) == digest
	}
	n := PendingNotice{Digest: digest, Reason: NoticeExpired, EvidenceStreamID: headerValue(p.Headers, native.HeaderMailboxStreamID)}
	if p.MsgID == markerID(digest, NoticeLost) {
		n.Reason = NoticeLost
	}
	if covers := headerValue(p.Headers, native.HeaderGapSeq); covers != "" {
		seq, err := strconv.ParseUint(covers, 10, 64)
		if err != nil {
			return false
		}
		n.Sequence = seq
	}
	_, own := n.markedBy(stored, p.Subject, start.send)
	return own
}

// NoticeStart is a notice pass's read of the send's admission record, made when the pass starts
// and before it sends any wake again: whether the read answered, whether the record's wake mark
// was pending, whether it was still open, before the end that a loss's notice follows, whether a
// receipt had settled it, so that it owes no notice, and whether the record is gone. Gone is a send
// that a recovery lost with its copy: its evidence is stored from the slot, and it owes a notice
// only where a dead letter names its sender. Unaddressed is a send that nobody can be told of
// (SendRecord.Unaddressed), which owes its evidence and no notice. A start that NoticeStartOf made
// also knows the send, so StoredAs tells its marker from an earlier send's. A start chooses the
// pass's next step and holds it for a wake; it can be older than the slot, so it authorizes no
// write: each write decides from the DecidedRecord that it is conditioned on.
type NoticeStart struct {
	Read        bool
	WakePending bool
	Open        bool
	Settled     bool
	Gone        bool
	Unaddressed bool

	send *SendRecord
}

// NoticeStartOf returns the pass's start read of the send that slot, the pending slot of project in
// role's lease, names, from the read of the slot's AdmissionKey: a record, or err, which is
// ErrNotFound only once the leader confirmed that the key holds none. The key holds neither the
// project nor the stated sender, so a later send of the same caller under the same publication id has
// it too. A record that is not the slot's send, by its role, project, publication digest, decision or
// copy, leaves the slot's send gone, and gives the slot neither a sender nor a state.
func NoticeStartOf(role, project string, slot PendingSlot, record SendRecord, err error) NoticeStart {
	switch {
	case errors.Is(err, ErrNotFound), err == nil && (record.Role != role || record.Project != project || !slotNames(&slot, record)):
		return NoticeStart{Read: true, Gone: true}
	case err != nil:
		return NoticeStart{}
	}
	return NoticeStart{Read: true, WakePending: record.WakePending, Open: record.State == SendAccepting || record.State == SendUncertain, Settled: record.received(), Unaddressed: record.Unaddressed(), send: &record}
}

// NoticeProgress is what a pass found of a pending notice's evidence: the gap marker and the
// sender notice that leader reads verified with StoredAs, nil where none is stored, and the
// pass's start read of the record.
type NoticeProgress struct {
	Marker *MailboxCopy
	Notice *MailboxCopy
	Start  NoticeStart
}

// NoticeStep is the next step of a pending notice.
type NoticeStep string

// The steps of a pending notice, in order: store the gap marker, then the sender notice, then
// clear the slot. Hold waits for a later pass: the pass's start read showed the send's wake pending
// or the record still open, or it failed and no notice is stored. None is a slot that holds no
// notice.
const (
	NoticeStoreMarker NoticeStep = "store_marker"
	NoticeHold        NoticeStep = "hold"
	NoticePublish     NoticeStep = "publish"
	NoticeClear       NoticeStep = "clear"
	NoticeNone        NoticeStep = "none"
)

// NextNoticeStep returns the next step of the pending notice in slot. The marker is stored even
// while the wake is pending or the record is open. The notice is sent only when the pass's start
// read shows the wake mark clear and the record no longer open, so a record's loss is its answer
// before its notice goes out, and not at all for a record that a receipt settled. The slot clears
// only once both stores have their evidence, and never while the wake is pending, whatever the
// record's state, since the clear completes the record. A send that is gone names no sender, and one
// that is Unaddressed has none to tell, so the slot of either clears once its marker is stored.
func NextNoticeStep(slot *PendingSlot, p NoticeProgress) NoticeStep {
	switch {
	case slot == nil || slot.Notice == nil:
		return NoticeNone
	case p.Marker == nil:
		return NoticeStoreMarker
	case p.Start.WakePending || p.Start.Open || !p.Start.Read && p.Notice == nil:
		return NoticeHold
	case p.Notice != nil || p.Start.Settled || p.Start.Gone || p.Start.Unaddressed:
		return NoticeClear
	}
	return NoticePublish
}

// ReplacePendingNonce is the compare-and-set that draws a new 128-bit nonce for project's pending
// decision, a notice or a recipient refusal, whose notice id another message pre-empted, before
// another publish. The nonce ties the slot of a loss to its record, so where decided's record owes
// the slot's decision the same batch gives it the new nonce, and the batch is conditioned on that
// read either way. It writes nothing when the slot no longer holds nonce.
func ReplacePendingNonce(read LeaseRead, project, nonce string, decided DecidedRecord) (*Batch, *PendingSlot, error) {
	r, err := read.markedRecord()
	if err != nil {
		return nil, nil, err
	}
	state := r.Lease.Active.Projects[project]
	if state.Pending == nil {
		return nil, nil, nil
	}
	slot := *state.Pending
	switch {
	case slot.Notice != nil && slot.Notice.Nonce == nonce:
		notice := *slot.Notice
		notice.Nonce = newNonce()
		slot.Notice = &notice
	case slot.Refusal != nil && slot.Refusal.Nonce == nonce:
		refusal := *slot.Refusal
		refusal.Nonce = newNonce()
		slot.Refusal = &refusal
	default:
		return nil, state.Pending, nil
	}
	state.Pending = &slot
	next := r.Lease.Active.clone()
	next.Projects[project] = state
	write, err := r.write(WritePendingSlot, r.with(next))
	if err != nil {
		return nil, nil, err
	}
	send, err := r.decidedSend(project, decided)
	if err != nil {
		return nil, nil, err
	}
	op, kind := decided.unchanged()
	if send != nil && send.Decision != nil && send.Decision.Owed {
		owed := *send.Decision
		owed.Nonce = slot.decision().Nonce
		send.Decision = &owed
		if op, err = sendOp(decided.Key, decided.Read.Revision, *send); err != nil {
			return nil, nil, err
		}
	}
	batch := NewBatch(LeaseBucket, append(write.Kinds, kind), append(write.Ops, op)...)
	return &batch, &slot, nil
}

// DecidedRecord is what a refusal's position move and a slot clear read of the send whose decision
// the slot holds: Key, the slot's AdmissionKey in the lease's generation; Read, the leader read of
// that key, a Deleted entry at the revision read, 0 for a key never written, once the leader
// confirmed that it holds no record. The write decides from Read whether the slot's send is gone and
// is conditioned on its revision, so an older read loses the compare-and-set. The message stored at
// the slot's sequence is no part of it: a new stream history can put another message there.
type DecidedRecord struct {
	Key  string
	Read Entry
}

func (d DecidedRecord) unchanged() (KeyOp, WriteKind) {
	if d.Read.Deleted {
		return DeleteOp(d.Key, d.Read.Revision), WriteAdmissionPurge
	}
	return UpdateOp(d.Key, d.Read.Value, d.Read.Revision), WriteAdmissionTransition
}

func (r RoleRecord) decidedSend(project string, decided DecidedRecord) (*SendRecord, error) {
	slot := r.Lease.Active.Projects[project].Pending
	key, err := slot.AdmissionKey(r.Lease.Generation)
	if err != nil {
		return nil, err
	}
	if decided.Key != key || decided.Read.Key != key {
		return nil, fmt.Errorf("%w: %s is not %s, the key of the send that project %s's slot names", ErrInvalidRequest, decided.Key, key, project)
	}
	if decided.Read.Deleted {
		return nil, nil
	}
	send, err := readSend(key, decided.Read)
	if err != nil || send.Role != r.Lease.Role || send.Project != project || !slotNames(slot, send) {
		return nil, err
	}
	return &send, nil
}

// ClearPendingNotice clears project's pending notice, only while the slot still holds that notice,
// and only once its gap marker and its sender notice are stored: the marker on the project's role
// mailbox in the notice's evidence stream, under the notice's marker id, and its own by the rule of
// StoredAs, and the notice under its NoticeMsgID. One atomic batch, conditioned on the revisions of
// both reads, clears the slot and writes the decision into the send's record, which settles a stored
// record and leaves an ended or settled one in its state, so no crash leaves a decision that neither
// the slot nor the record holds. While the record's wake is pending, or the record is still open, it
// refuses with ErrRecordState and the slot stays. A record that a receipt settled needs no notice and
// gets no decision, and neither does a send that decided shows gone, a new send's record under the
// same id included: the batch clears the slot alone, conditioned on that read of the send's key. A
// send that nobody can be told of gets its decision and needs no notice; its batch is marked
// UnknownSender.
func ClearPendingNotice(read LeaseRead, project string, notice PendingNotice, p NoticeProgress, decided DecidedRecord) (*Batch, error) {
	r, err := read.markedRecord()
	if err != nil {
		return nil, err
	}
	state := r.Lease.Active.Projects[project]
	if state.Pending == nil || !ptrEqual(state.Pending.Notice, &notice) {
		return nil, nil
	}
	if p.Marker == nil {
		return nil, fmt.Errorf("%w: the marker of %s is not stored", ErrRecordState, notice.PublicationID)
	}
	send, err := r.decidedSend(project, decided)
	if err != nil {
		return nil, err
	}
	subject, err := roleMailbox(r.Lease.Role, project)
	if err != nil {
		return nil, err
	}
	gap, ok := notice.markedBy(*p.Marker, subject, send)
	if !ok {
		return nil, fmt.Errorf("%w: the message at %d is not the marker of %s", ErrRecordState, p.Marker.Sequence, notice.PublicationID)
	}
	decision := state.Pending.decision()
	if notice.Reason == NoticeLost {
		decision.Evidence = gap.stored()
	}
	return r.clearSlot(WritePendingSlot, project, decision, p.Notice, false, false, send, decided)
}

func (r RoleRecord) clearSlot(kind WriteKind, project string, decision SendDecision, notice *MailboxCopy, addressed, unknown bool, send *SendRecord, decided DecidedRecord) (*Batch, error) {
	state := r.Lease.Active.Projects[project]
	msgID := NoticeMsgID(state.Pending.publicationID(), decision.Nonce)
	next := r.Lease.Active.clone()
	state.Pending = nil
	next.Projects[project] = state
	cleared, err := r.write(kind, r.with(next))
	if err != nil {
		return nil, err
	}
	gone := send == nil
	alone := gone || send.received()
	untold := gone && unknown || !alone && send.Unaddressed()
	if (!alone || gone && addressed) && !untold && (notice == nil || notice.MsgID != msgID) {
		return nil, fmt.Errorf("%w: the notice %s is not stored", ErrRecordState, msgID)
	}
	op, record := decided.unchanged()
	switch {
	case !gone && (send.WakePending || send.State == SendAccepting):
		return nil, fmt.Errorf("%w: the record of %s is %s, with a wake pending %t", ErrRecordState, send.PublicationID, send.State, send.WakePending)
	case !alone:
		if send.State == SendStored {
			if err := settle(send, r.with(next), nil); err != nil {
				return nil, err
			}
		}
		if held := send.Decision; held != nil {
			decision.Origin = held.Origin
			if decision.Evidence == nil {
				decision.Evidence = held.Evidence
			}
		}
		send.Decision = &decision
		if op, err = sendOp(decided.Key, decided.Read.Revision, *send); err != nil {
			return nil, err
		}
	}
	batch := NewBatch(LeaseBucket, append(cleared.Kinds, record), append(cleared.Ops, op)...)
	batch.UnknownSender = untold
	return &batch, nil
}

func (p PendingSlot) publicationID() string {
	if p.Notice != nil {
		return p.Notice.PublicationID
	}
	return p.Refusal.PublicationID
}

// SettleSendRecord is the record end of a stored SEND record at key, read at read, whose copy a
// receipt handled: the compare-and-set that moves it to settled once lease shows its copy decided,
// at or below the project's settled bound or inside its descriptor, with no pending decision of
// the project naming it and none owed, and once its wake has landed. An expiry, a loss and a
// refusal settle their record with the clear of the pending slot instead. stored is the
// leader-stored copy at the record's sequence, nil where the stream holds none there: a copy whose
// stored stream identity (its Envoy-Mailbox-Stream-Id header) or publication id is not the
// record's is another message at a reused sequence, and the record's copy is not decided; the
// stream's current identity is never compared. A gap marker names no publication id, so the lost
// marker that a recovery moved the record's coordinates to is told by its stable id and digest. A
// record whose wake is pending, or whose copy is undecided, refuses with ErrRecordState and stays
// stored, and so does a legacy action that no move converted: its copy lies outside the role
// mailbox, so the project's positions say nothing about it (SettleAction). copies are the own records of the
// role's copies: where one binds the send's copy, it alone says whether the copy is decided.
func SettleSendRecord(key string, read Entry, lease Lease, stored *MailboxCopy, copies CopyRecords) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if record.Decision != nil {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the record owes its %s decision", ErrRecordState, record.Decision.Reason)
	}
	if c := record.Copy; c != nil && stored != nil && (stored.Sequence != c.Sequence || storedStreamID(*stored) != c.StreamID || stored.PublicationID != record.PublicationID) && !boundTo(record, *stored) {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the copy at %d is another message than the record's", ErrRecordState, c.Sequence)
	}
	own, err := copies.ofSend(record, lease.Generation, read.Revision)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if err := settle(&record, lease, own); err != nil {
		return SendRecord{}, Batch{}, err
	}
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

func settle(record *SendRecord, lease Lease, own *CopyRecord) error {
	if lease.Active == nil || lease.Role != record.Role {
		return fmt.Errorf("%w: the lease is not the record's role's Active lease", ErrInvalidRequest)
	}
	state := lease.Active.Projects[record.Project]
	switch {
	case record.State != SendStored || record.Copy == nil:
		return fmt.Errorf("%w: the record is %s, not stored", ErrRecordState, record.State)
	case record.Path == PathAction && !record.Converted:
		return fmt.Errorf("%w: the copy of the unconverted %s lies outside the role mailbox", ErrRecordState, record.Action.Kind)
	case record.WakePending:
		return fmt.Errorf("%w: the record's wake is pending", ErrRecordState)
	case state.Pending.names(record.Copy.Sequence) || !CopyDecided(state, record.Copy.Sequence, own):
		return fmt.Errorf("%w: the copy at %d is not decided", ErrRecordState, record.Copy.Sequence)
	}
	record.State = SendSettled
	return nil
}
