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

// ExpiryOutcome is the outcome of an expiry decision or of a record loss decision.
type ExpiryOutcome string

// The expiry outcomes. Decided commits the floor and the pending notice, or a loss's notice.
// NotDue is a copy before its deadline; SlotBusy a project whose pending slot holds another
// decision, which is drained first; CompleteFirst a copy whose admission record is still
// accepting; Settled a copy already decided; LossPending a record whose lost notice the slot
// already holds, so its record end follows; Owed a copy whose record holds an owed decision, which
// DecideOwed finishes. None of these writes.
const (
	ExpiryDecided       ExpiryOutcome = "decided"
	ExpiryNotDue        ExpiryOutcome = "not_due"
	ExpirySlotBusy      ExpiryOutcome = "slot_busy"
	ExpiryCompleteFirst ExpiryOutcome = "complete_first"
	ExpirySettled       ExpiryOutcome = "settled"
	ExpiryLossPending   ExpiryOutcome = "loss_pending"
	ExpiryOwed          ExpiryOutcome = "owed"
	ExpiryNoLease       ExpiryOutcome = "no_lease"
	ExpiryUnavailable   ExpiryOutcome = "unavailable"
)

// ExpiryDecision is an expiry decision: its outcome, the compare-and-set on the revision read
// (nil when it writes nothing) with the record that it commits, and the pending notice that the
// write installs.
type ExpiryDecision struct {
	Outcome ExpiryOutcome
	Write   *Batch
	Lease   *Lease
	Notice  *PendingNotice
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
// project's settled bound, on a read of the role's lease, with record, the copy's admission
// record. It requires the fixed deadline, an empty pending slot of the project and a record that
// is not accepting and owes no decision; it waits for neither E, O nor quiescence. One
// compare-and-set raises only the expiry floor to the copy and installs its pending notice: the
// publication with its digest and id-hash, the reason expired, the read state frozen by
// ReadStateOf, a random 128-bit nonce and the copy's stream identity. The handled position never
// moves, and a concurrent receipt invalidates the revision.
func DecideExpiry(read LeaseRead, c MailboxCopy, record SendRecord, now time.Time) (ExpiryDecision, error) {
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
	if record.Role != current.Role || record.Project != project || record.PublicationID != c.PublicationID {
		return ExpiryDecision{}, fmt.Errorf("%w: the record of %q is not the copy's at %d", ErrInvalidRequest, record.PublicationID, c.Sequence)
	}
	digest, idHash, err := sendIdentity(record)
	if err != nil {
		return ExpiryDecision{}, err
	}
	end := func(outcome ExpiryOutcome) (ExpiryDecision, error) {
		return ExpiryDecision{Outcome: outcome, Lease: &current}, nil
	}
	a := current.Active
	state, held := a.Projects[project]
	switch {
	case held && (c.Sequence <= state.SettledThrough() || state.Retention.Covers(c.Sequence)):
		return end(ExpirySettled)
	case state.Pending != nil:
		return end(ExpirySlotBusy)
	case record.owed(c.Sequence):
		return end(ExpiryOwed)
	case record.State == SendAccepting:
		return end(ExpiryCompleteFirst)
	case now.Before(ExpiryDeadline(c, &record)):
		return end(ExpiryNotDue)
	}
	notice := PendingNotice{
		PublicationID: c.PublicationID, Digest: digest, IDHash: idHash, Sequence: c.Sequence, Reason: NoticeExpired,
		ReadState: ReadStateOf(a, project, c.StreamID, c.Sequence, &record), Nonce: newNonce(), EvidenceStreamID: c.StreamID,
	}
	kinds := []WriteKind{WriteFloor, WritePendingSlot}
	if !held {
		state = ProjectState{StreamID: c.StreamID}
		kinds = append(kinds, WriteLeaseGrowth)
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

// DecideRecordLoss decides the lost notice of record, an open SEND record that stored no copy and
// that its caller ends by the old-record rule: a canonical record that DecidePass ends, or an open
// legacy action that a move's case 5 ends. The notice goes through the project's pending slot as
// an expiry's does, so the project keeps one pending notice at a time: a slot that holds another
// decision answers SlotBusy. Otherwise one compare-and-set on the revision read installs a lost
// notice that names no sequence: the record's publication id, the reason lost, unknown read
// state, a random 128-bit nonce and streamID, the identity of the current mailbox history that
// holds its lost marker. The record ends only after the install, and NextNoticeStep sends no
// notice while the record is open; a slot that already holds the record's lost notice answers
// LossPending, so the end follows after a crash.
func DecideRecordLoss(read LeaseRead, record SendRecord, streamID string) (ExpiryDecision, error) {
	if !isStreamID(streamID) {
		return ExpiryDecision{}, fmt.Errorf("%w: %q is no stream identity", ErrInvalidRequest, streamID)
	}
	if record.State != SendAccepting && !openAction(record) {
		return ExpiryDecision{}, fmt.Errorf("%w: the record is %s, not open", ErrRecordState, record.State)
	}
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
	if record.Role != current.Role {
		return ExpiryDecision{}, fmt.Errorf("%w: the record of %q is of role %q, not %q", ErrInvalidRequest, record.PublicationID, record.Role, current.Role)
	}
	a := current.Active
	state, held := a.Projects[record.Project]
	if p := state.Pending; p != nil {
		if n := p.Notice; n != nil && n.Sequence == 0 && n.Reason == NoticeLost && n.PublicationID == record.PublicationID {
			return ExpiryDecision{Outcome: ExpiryLossPending, Lease: &current, Notice: n}, nil
		}
		return ExpiryDecision{Outcome: ExpirySlotBusy, Lease: &current}, nil
	}
	digest, idHash, err := sendIdentity(record)
	if err != nil {
		return ExpiryDecision{}, err
	}
	notice := PendingNotice{PublicationID: record.PublicationID, Digest: digest, IDHash: idHash, Reason: NoticeLost, ReadState: ReadUnknown, Nonce: newNonce(), EvidenceStreamID: streamID}
	kinds := []WriteKind{WritePendingSlot}
	if !held {
		state = ProjectState{StreamID: streamID}
		kinds = append(kinds, WriteLeaseGrowth)
	}
	state.Pending = &PendingSlot{Notice: &notice}
	next := a.clone()
	next.Projects[record.Project] = state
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

// StoredAs reports whether stored, the stream leader's read of the sequence that a publication's
// answer named, a duplicate answer's included, is that publication: its subject, its message id
// and, where it carries one, its publication digest. Only then is the answer evidence of a store.
func StoredAs(p Publish, stored MailboxCopy) bool {
	if stored.Subject != p.Subject || stored.MsgID != p.MsgID {
		return false
	}
	digest := headerValue(p.Headers, native.HeaderPublicationDigest)
	return digest == "" || headerValue(stored.Headers, native.HeaderPublicationDigest) == digest
}

// NoticeStart is a notice pass's read of the send's admission record, made when the pass starts
// and before it sends any wake again: whether the read answered, whether the record's wake mark
// was pending, whether it was still open, before the end that a loss's notice follows, whether a
// receipt had settled it, so that it owes no notice, whether the send names no session, so that a
// refusal's dead letter has no sender to route to, and whether the record is gone. Gone is a send
// that a recovery lost with its copy: its evidence is stored from the slot, and it owes a notice
// only where a dead letter names its sender.
type NoticeStart struct {
	Read        bool
	WakePending bool
	Open        bool
	Settled     bool
	Unroutable  bool
	Gone        bool
}

// NoticeStartOf returns the pass's start read of the record that slot names, from the read of the
// slot's AdmissionKey: a record, or err, which is ErrNotFound only once the leader confirmed that
// the key holds none. A record that is not the slot's send, such as one that a same-id retry wrote
// after a recovery lost the first, leaves the slot's send gone.
func NoticeStartOf(slot PendingSlot, record SendRecord, err error) NoticeStart {
	switch {
	case errors.Is(err, ErrNotFound), err == nil && !slotNames(&slot, record):
		return NoticeStart{Read: true, Gone: true}
	case err != nil:
		return NoticeStart{}
	}
	_, routable := record.SenderRouting()
	return NoticeStart{Read: true, WakePending: record.WakePending, Open: record.State == SendAccepting || record.State == SendUncertain, Settled: record.received(), Unroutable: !routable}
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
// record's state, since the clear completes the record. A send that is gone names no sender, so its
// slot clears once its marker is stored.
func NextNoticeStep(slot *PendingSlot, p NoticeProgress) NoticeStep {
	switch {
	case slot == nil || slot.Notice == nil:
		return NoticeNone
	case p.Marker == nil:
		return NoticeStoreMarker
	case p.Start.WakePending || p.Start.Open || !p.Start.Read && p.Notice == nil:
		return NoticeHold
	case p.Notice != nil || p.Start.Settled || p.Start.Gone:
		return NoticeClear
	}
	return NoticePublish
}

// ReplacePendingNonce is the compare-and-set that draws a new 128-bit nonce for project's pending
// decision, a notice or a recipient refusal, whose notice id another message pre-empted, before
// another publish. It writes nothing when the slot no longer holds nonce.
func ReplacePendingNonce(read LeaseRead, project, nonce string) (*Batch, *PendingSlot, error) {
	r, err := read.activeRecord()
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
	return write, &slot, err
}

// DecidedRecord is what a slot clear reads of the send whose decision the slot holds: Key, the
// slot's AdmissionKey in the lease's generation; Read, the leader read of that key, a Deleted entry
// at the revision read, 0 for a key never written, once the leader confirmed that it holds no
// record; and Stored, the leader-stored message at the record's sequence, nil where the stream
// holds none there.
type DecidedRecord struct {
	Key    string
	Read   Entry
	Stored *MailboxCopy
}

// ClearPendingNotice clears project's pending notice, only while the slot still holds that notice,
// and only once its gap marker and its sender notice are stored: the marker under the notice's
// marker id, an expiry marker naming its sequence or a lost marker, which a recovery stores under
// the expiry's own id for an original that vanished, and the notice under its NoticeMsgID. One
// atomic batch, conditioned on the revisions of both reads, clears the slot and writes the decision
// into the send's record, which settles a stored record and leaves an ended or settled one in its
// state, so no crash leaves a decision that neither the slot nor the record holds. While the
// record's wake is pending, or the record is still open, it refuses with ErrRecordState and the
// slot stays. A record that a receipt settled needs no notice and gets no decision, and neither
// does a send that is gone (NoticeStart): the batch clears the slot alone, conditioned on that
// read of the send's key.
func ClearPendingNotice(read LeaseRead, project string, notice PendingNotice, p NoticeProgress, decided DecidedRecord) (*Batch, error) {
	r, err := read.activeRecord()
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
	gap, ok := gapOf(*p.Marker, notice.Digest)
	if !ok || gap.id != notice.Reason || gap.covers != 0 && gap.covers != notice.Sequence {
		return nil, fmt.Errorf("%w: the message at %d is not the marker of %s", ErrRecordState, p.Marker.Sequence, notice.PublicationID)
	}
	decision := state.Pending.decision()
	if notice.Reason == NoticeLost {
		decision.Evidence = gap.stored()
	}
	return r.clearSlot(WritePendingSlot, project, decision, p.Notice, false, decided)
}

func (r RoleRecord) clearSlot(kind WriteKind, project string, decision SendDecision, notice *MailboxCopy, addressed bool, decided DecidedRecord) (*Batch, error) {
	state := r.Lease.Active.Projects[project]
	slot := *state.Pending
	key, err := slot.AdmissionKey(r.Lease.Generation)
	if err != nil {
		return nil, err
	}
	if decided.Key != key || decided.Read.Key != key {
		return nil, fmt.Errorf("%w: %s is not %s, the key of the send that project %s's slot names", ErrInvalidRequest, decided.Key, key, project)
	}
	next := r.Lease.Active.clone()
	state.Pending = nil
	next.Projects[project] = state
	cleared, err := r.write(kind, r.with(next))
	if err != nil {
		return nil, err
	}
	send, gone, err := slot.send(decided.Read)
	if err != nil {
		return nil, err
	}
	alone := gone || send.received()
	if msgID := NoticeMsgID(slot.publicationID(), decision.Nonce); (!alone || gone && addressed) && (notice == nil || notice.MsgID != msgID) {
		return nil, fmt.Errorf("%w: the notice %s is not stored", ErrRecordState, msgID)
	}
	op, record := UpdateOp(key, decided.Read.Value, decided.Read.Revision), WriteAdmissionTransition
	switch {
	case decided.Read.Deleted:
		op, record = DeleteOp(key, decided.Read.Revision), WriteAdmissionPurge
	case !gone && (send.WakePending || send.State == SendAccepting):
		return nil, fmt.Errorf("%w: the record of %s is %s, with a wake pending %t", ErrRecordState, send.PublicationID, send.State, send.WakePending)
	case !alone:
		if send.State == SendStored {
			if err := settle(&send, r.with(next), decided.Stored); err != nil {
				return nil, err
			}
		}
		if held := send.Decision; held != nil && held.Evidence != nil {
			decision.Evidence = held.Evidence
		}
		send.Decision = &decision
		if op, err = sendOp(key, decided.Read.Revision, send); err != nil {
			return nil, err
		}
	}
	batch := NewBatch(LeaseBucket, append(cleared.Kinds, record), append(cleared.Ops, op)...)
	return &batch, nil
}

func (p PendingSlot) publicationID() string {
	if p.Notice != nil {
		return p.Notice.PublicationID
	}
	return p.Refusal.PublicationID
}

func (p PendingSlot) send(read Entry) (SendRecord, bool, error) {
	if read.Deleted {
		return SendRecord{}, true, nil
	}
	send, err := readSend(read.Key, read)
	return send, err == nil && !slotNames(&p, send), err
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
// stored.
func SettleSendRecord(key string, read Entry, lease Lease, stored *MailboxCopy) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if record.Decision != nil {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the record owes its %s decision", ErrRecordState, record.Decision.Reason)
	}
	if err := settle(&record, lease, stored); err != nil {
		return SendRecord{}, Batch{}, err
	}
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

func settle(record *SendRecord, lease Lease, stored *MailboxCopy) error {
	if lease.Active == nil || lease.Role != record.Role {
		return fmt.Errorf("%w: the lease is not the record's role's Active lease", ErrInvalidRequest)
	}
	state := lease.Active.Projects[record.Project]
	switch {
	case record.State != SendStored || record.Copy == nil:
		return fmt.Errorf("%w: the record is %s, not stored", ErrRecordState, record.State)
	case record.WakePending:
		return fmt.Errorf("%w: the record's wake is pending", ErrRecordState)
	case stored != nil && (stored.Sequence != record.Copy.Sequence || storedStreamID(*stored) != record.Copy.StreamID || stored.PublicationID != record.PublicationID) && !boundTo(*record, *stored):
		return fmt.Errorf("%w: the copy at %d is another message than the record's", ErrRecordState, record.Copy.Sequence)
	case state.Pending.names(record.Copy.Sequence) || record.Copy.Sequence > state.SettledThrough() && !state.Retention.Covers(record.Copy.Sequence):
		return fmt.Errorf("%w: the copy at %d is not decided", ErrRecordState, record.Copy.Sequence)
	}
	record.State = SendSettled
	return nil
}
