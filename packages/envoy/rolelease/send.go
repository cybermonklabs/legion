package rolelease

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OldRecordAge is the age of a SEND record's creation time from which the old-record rule ends an
// accepting record whose copy has not landed. No copy is stored at or after CopyWindow.
const OldRecordAge = 73 * time.Hour

// The refusals of the send decisions. Each leaves its record and the stores as they were.
var (
	ErrRecordState    = errors.New("rolelease: the record is not in a state that the decision takes")
	ErrCopyUnverified = errors.New("rolelease: the leader-stored copy is not the record's copy")
	ErrIndexMissing   = errors.New("rolelease: the copy's index key has not landed")
	ErrAdmissionReuse = errors.New("rolelease: the request reuses an id that another kind, owner or command binds")
	ErrLookupUnbound  = errors.New("rolelease: no lookup after a read of the role's Active lease shows the send new")
)

// CallerListener is the kind of an outer listener's verified caller, the one caller that can
// delegate. A record never keeps it: a delegated send keeps the delegated caller.
const CallerListener CallerKind = "listener"

// VerifiedCaller is one verified caller as the shared authentication adapter gives it: its kind,
// identity, session, process and effective projects.
type VerifiedCaller struct {
	Kind     CallerKind
	Identity string
	Session  string
	Process  string
	Projects []string
}

// VerifiedSender is a send's verified identity: the authenticated caller and, where an outer
// listener delegates, the delegated caller, whose projects already meet the listener's ceiling.
type VerifiedSender struct {
	Caller    VerifiedCaller
	Delegated *VerifiedCaller
}

// SendMode is a send's delivery mode: an ordinary send, or one that requires a running recipient.
type SendMode string

// The delivery modes of a role send.
const (
	ModeOrdinary      SendMode = "ordinary"
	ModeConnectedOnly SendMode = "connected_only"
)

// RoleAuthority is the authority that a role's state gives a new send: an Active lease on either
// adapter side, confirmed no-lease authority, or neither, as while a move holds the role.
type RoleAuthority string

// The authorities of a role for a new send.
const (
	AuthorityLease   RoleAuthority = "lease"
	AuthorityNoLease RoleAuthority = "no_lease"
	AuthorityMoving  RoleAuthority = "moving"
)

// SendAdmissionInput is a new send as the admission decision takes it: its verified sender, the
// message's project and the source session that it states, "" for none, its delivery mode, the
// role's authority, the lease's holder, nil for none, and whether its encoded role copy passes a limit of the mailbox or the server, which the caller
// measures (SendCopy at MaxCounter) only once LookUpSend found no record of the send. ReadsMarked
// is a daemon that takes a stored answer for a marked holder; its ordinary send to a lapsed holder
// needs the holder's mark and, while that stands, whether it applies to the message's project.
type SendAdmissionInput struct {
	Sender        VerifiedSender
	Project       string
	SourceSession string
	Mode          SendMode
	Authority     RoleAuthority
	Holder        *HolderSnapshot
	TooLarge      bool

	ReadsMarked bool
	Mark        MarkEvidence
	MarkApplies MarkApplicability
}

// AdmissionChoice is the path that the admission decision selects for a new send.
type AdmissionChoice string

// A canonical send stores its copy in the role mailbox; an action send records a listener action;
// an admitted refusal is recorded as the record's first write; a rejected send is refused before
// admission and records nothing; an unavailable send records nothing and is retried.
const (
	ChooseCanonical   AdmissionChoice = "canonical"
	ChooseAction      AdmissionChoice = "action"
	ChooseRefusal     AdmissionChoice = "refusal"
	ChooseRejected    AdmissionChoice = "rejected"
	ChooseUnavailable AdmissionChoice = "unavailable"
)

// SendAdmission is the admission decision of a new send: its path, the verified sending caller and
// route that its record keeps, for a canonical send or a refusal its selected answer, and for an
// unavailable one what the decision waits for, if it is mark evidence.
type SendAdmission struct {
	Choice   AdmissionChoice
	Withheld Withheld
	Caller   SendingCaller
	Route    SenderRoute
	Answer   *SelectedAnswer
}

// DecideSendAdmission selects the path of a new send from its verified identity only: a delegation
// by any caller but an outer listener and a caller of no send kind are rejected before admission;
// a role that a move holds is unavailable, whatever else would refuse the send; a sending caller
// whose projects lack the message's project is refused forbidden_caller, and a delivery mode that is
// neither ordinary nor connected_only forbidden_mode; confirmed no-lease authority takes the listener
// action, whose execution applies the holder's rules to the holder that it observes (DecideAct); a
// leased role on either adapter stores canonically with the answer that SelectCanonical gives, apart
// from a daemon's or a connected_only send with no live holder, which is refused unclaimed,
// holder_lapsed or session_stopped, an operator's send that names no source session with no live
// holder, which is refused no_source_session since no notice of its end could go anywhere, and a send
// whose copy is too large, which is refused too_large. A daemon that reads marks gets stored in place
// of holder_lapsed while the holder's mark stands for the project, and unavailable, with no record,
// while either is unknown. A refused send stores no copy.
func DecideSendAdmission(in SendAdmissionInput) (SendAdmission, error) {
	caller, route, ok := SendingCallerOf(in.Sender)
	if !ok {
		return rejected(ReasonForbiddenCaller), nil
	}
	admission := SendAdmission{Caller: caller.sending(), Route: route}
	refused := func(reason RefusalReason) (SendAdmission, error) {
		admission.Choice, admission.Answer = ChooseRefusal, &SelectedAnswer{Outcome: OutcomeRefused, Reason: reason}
		return admission, nil
	}
	switch {
	case in.Authority == AuthorityMoving:
		admission.Choice = ChooseUnavailable
		return admission, nil
	case !visible(in.Project, caller.Projects):
		return refused(ReasonForbiddenCaller)
	case in.Mode != ModeOrdinary && in.Mode != ModeConnectedOnly:
		return refused(ReasonForbiddenMode)
	}
	switch in.Authority {
	case AuthorityNoLease:
		admission.Choice = ChooseAction
	case AuthorityLease:
		if err := leaseHolder(in.Holder); err != nil {
			return SendAdmission{}, err
		}
		answer := selectAnswer(caller.Kind, caller.Kind == CallerOperator && in.SourceSession == "", in.Mode, in.Holder)
		if answer.Reason == ReasonHolderLapsed && in.ReadsMarked {
			if answer, admission.Withheld = in.markedAnswer(answer); admission.Withheld != "" {
				admission.Choice = ChooseUnavailable
				break
			}
		}
		if answer.Outcome != OutcomeRefused && in.TooLarge {
			answer = SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonTooLarge}
		}
		admission.Choice, admission.Answer = ChooseCanonical, &answer
		if answer.Outcome == OutcomeRefused {
			admission.Choice = ChooseRefusal
		}
	default:
		return SendAdmission{}, fmt.Errorf("rolelease: %q is no role authority", in.Authority)
	}
	return admission, nil
}

// SendingCallerOf returns the verified sending caller of sender and its route: the delegated
// caller, by the listener route, where an outer listener delegates, and otherwise the caller,
// directly. ok is false for a delegation by any caller but an outer listener and for a caller of no
// send kind, which admission rejects and no key names.
func SendingCallerOf(sender VerifiedSender) (caller VerifiedCaller, route SenderRoute, ok bool) {
	caller, route = sender.Caller, RouteDirect
	if sender.Delegated != nil {
		if caller.Kind != CallerListener {
			return VerifiedCaller{}, "", false
		}
		caller, route = *sender.Delegated, RouteListener
	}
	if !caller.Kind.sends() || (caller.Kind == CallerSession && caller.Session == "") {
		return VerifiedCaller{}, "", false
	}
	return caller, route, true
}

func (c VerifiedCaller) sending() SendingCaller {
	return SendingCaller{Kind: c.Kind, Identity: c.Identity, Session: c.Session}
}

func rejected(reason RefusalReason) SendAdmission {
	return SendAdmission{Choice: ChooseRejected, Answer: &SelectedAnswer{Outcome: OutcomeRefused, Reason: reason}}
}

func selectAnswer(kind CallerKind, unaddressed bool, mode SendMode, holder *HolderSnapshot) SelectedAnswer {
	if refusal := holderRefusal(kind, unaddressed, mode, holder); refusal != nil {
		return *refusal
	}
	if kind == CallerDaemon || mode == ModeConnectedOnly {
		return SelectedAnswer{Outcome: OutcomeDelivered, Holder: holder}
	}
	return SelectedAnswer{Outcome: OutcomeStored}
}

func leaseHolder(holder *HolderSnapshot) error {
	if holder != nil && holder.Pair.Generation == 0 {
		return fmt.Errorf("%w: the lease's holder %s names no epoch pair", ErrInvalidRequest, holder.Session)
	}
	return nil
}

func holderRefusal(kind CallerKind, unaddressed bool, mode SendMode, holder *HolderSnapshot) *SelectedAnswer {
	switch {
	case holder != nil && holder.State == HolderLive:
		return nil
	case unaddressed:
		return &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonNoSourceSession}
	case kind != CallerDaemon && mode != ModeConnectedOnly:
		return nil
	case mode == ModeConnectedOnly:
		return &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonSessionStopped, Holder: holder}
	case holder == nil:
		return &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonUnclaimed}
	}
	return &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonHolderLapsed, Holder: holder}
}

// CanonicalSend is a send as its admission record keeps it: the publication id, the origin subject
// on which the send was published, the stated sender that the shared stated-sender reader gives,
// the verified sender kind, route and sending caller, the role key and project, the canonical
// envelope, a daemon's notice fields, and the creation time from the service's Clock at the
// record's first write.
type CanonicalSend struct {
	PublicationID string
	OriginSubject string
	StatedSender  string
	SenderKind    CallerKind
	Route         SenderRoute
	Caller        *SendingCaller
	Role          string
	Project       string
	Envelope      []byte
	Notice        *DaemonNotice
	CreatedAt     time.Time
}

func (s CanonicalSend) newRecord(state SendState) SendRecord {
	return SendRecord{
		State: state, PublicationID: s.PublicationID, OriginSubject: s.OriginSubject, StatedSender: s.StatedSender,
		SenderKind: s.SenderKind, Route: s.Route, Caller: s.Caller, Role: s.Role, Project: s.Project, Path: PathCanonical,
		Notice: s.Notice, CreatedAt: s.CreatedAt,
	}
}

// AdmitSend is step 1 of a canonical send: the create-if-absent of its record at lookup's key,
// accepting with its message and answer, the positive answer that DecideSendAdmission selected, so
// that the copy and every retry carry it.
//
// It needs the LookupNew that LookUpSend gave for this send after a read of its role's Active lease,
// and for a keep-again send the JoinNoGroup of JoinKeepAgain on that lookup; anything else is
// ErrLookupUnbound. The batch also writes that lease again at the revision that the lookup followed.
// So it fails where an import was committed since, or where the lookup read an old version of the
// lease, and the send would store a second copy of a message that the import holds. A claim, a receipt
// or another send of the role fails it too. After either refusal the caller reads the lease and looks
// up again. An undecided mark on the lease, Active or not, refuses the send with ErrUndecided beside
// ErrLookupUnbound, and the send is answered unavailable.
func AdmitSend(send CanonicalSend, lookup SendLookup, answer SelectedAnswer) (SendRecord, Batch, error) {
	lease, err := lookup.showsNew(send)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	record := send.newRecord(SendAccepting)
	record.Message, record.Answer = string(send.Envelope), &answer
	return createSend(lookup.Key, record, lease)
}

// AdmitRefusal records an admitted refusal as the record's first write: refused with answer, no
// message and no copy. Under an Active lease it takes the lookup and the lease condition of AdmitSend,
// since a refusal would hide an imported message's answer from every retry. A role with no lease takes
// route, by the rule of AdmitLegacyAction, beside a LookupNew. An undecided mark refuses it as it refuses
// AdmitSend.
func AdmitRefusal(send CanonicalSend, lookup SendLookup, route *LegacyRoute, answer SelectedAnswer) (SendRecord, Batch, error) {
	if err := lookup.open(); err != nil {
		return SendRecord{}, Batch{}, err
	}
	record := send.newRecord(SendRefused)
	record.Answer = &answer
	if route == nil || lookup.Lease.State == RecordActive {
		lease, err := lookup.showsNew(send)
		if err != nil {
			return SendRecord{}, Batch{}, err
		}
		return createSend(lookup.Key, record, lease)
	}
	if lookup.Step != LookupNew {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: it found %q", ErrLookupUnbound, lookup.Step)
	}
	guard, err := route.guard(lookup.Key, send.Role)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	return createSend(lookup.Key, record, guard)
}

func (l SendLookup) showsNew(send CanonicalSend) (KeyOp, error) {
	lease, group, err := l.follows(send)
	if err != nil {
		return KeyOp{}, err
	}
	if group != "" && (l.Join == nil || l.Join.Group != group || l.Join.Case != JoinNoGroup) {
		return KeyOp{}, fmt.Errorf("%w: the keep-again send joined no lookup of %s that found no group", ErrLookupUnbound, group)
	}
	return lease, nil
}

func (l SendLookup) open() error {
	if l.Lease.Lease.Undecided != nil {
		return fmt.Errorf("%w: %s: %w", ErrLookupUnbound, l.Lease.Key, ErrUndecided)
	}
	return nil
}

// follows checks that l is the LookupNew of send under its role's Active lease. It returns the write
// of that lease again at the revision that the lookup followed, and the key of the import group that
// a keep-again send looks for, empty for any other send.
func (l SendLookup) follows(send CanonicalSend) (KeyOp, string, error) {
	if err := l.open(); err != nil {
		return KeyOp{}, "", err
	}
	info, err := keyOf(KindAdmission, l.Key)
	if err != nil {
		return KeyOp{}, "", err
	}
	lease := l.Lease.Lease
	if l.Step != LookupNew || l.Lease.State != RecordActive || lease.Role != send.Role || lease.Generation != info.Generation {
		return KeyOp{}, "", fmt.Errorf("%w: the lookup of %s found %q after the lease of %q in generation %d, read as %s", ErrLookupUnbound, l.Key, l.Step, lease.Role, lease.Generation, l.Lease.State)
	}
	value, err := EncodeLease(lease)
	if err != nil {
		return KeyOp{}, "", err
	}
	unchanged := UpdateOp(l.Lease.Key, value, l.Lease.Revision)
	if send.Caller == nil || send.Caller.Kind != CallerDispatch {
		return unchanged, "", nil
	}
	source, err := noticeSourceOf(send.Envelope)
	if err != nil {
		return KeyOp{}, "", err
	}
	if !isKeepAgainPair(source.Source, source.EventID, source.SourceEventID) {
		return unchanged, "", nil
	}
	group, err := keepAgainGroupKey(info.Generation, send.Role, source.EventID, source.SourceEventID)
	return unchanged, group, err
}

func createSend(key string, record SendRecord, guard KeyOp) (SendRecord, Batch, error) {
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &record})
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteNewAdmission}, CreateOp(key, value), guard), nil
}

// SendCopy is step 2: the wrapped canonical copy of an accepting record's message, canonical or
// converted by a move, on the role mailbox subject under the copy id, conditioned on the subject's
// last sequence predecessor, and stopped at the record's creation time plus CopyWindow. The copy
// carries the record's origin subject, which its publication digest covers, so every store of the
// record, by any later request, names the first copy's id.
func SendCopy(record SendRecord, mailboxStreamID string, predecessor uint64) (Publish, error) {
	return roleCopy(record, "", mailboxStreamID, predecessor)
}

func roleCopy(record SendRecord, activationID, mailboxStreamID string, predecessor uint64) (Publish, error) {
	envelope, err := copyMessage(record)
	if err != nil {
		return Publish{}, err
	}
	subject, headers, err := roleCopyHeaders(record, activationID, mailboxStreamID, predecessor)
	if err != nil {
		return Publish{}, err
	}
	body, err := EncodeStoredRoleCopy(envelope, copyWrapper(record))
	if err != nil {
		return Publish{}, err
	}
	p := NewSendCopy(subject, headerValue(headers, native.HeaderNatsMsgID), headers, body, record.CreatedAt).WithExpectedLastSubjectSequence(predecessor)
	p.PublicationID = record.PublicationID
	return p, nil
}

func (c MailboxCopy) isRoleCopy(digest native.PublicationDigest, imported bool) bool {
	named, activationID, ok := native.ParseRoleCopyMsgID(c.MsgID)
	return ok && named == digest && c.Digest == digest && (activationID != "") == imported
}

// FindRoleCopy returns the first of found, leader-stored copies of the record's mailbox subject,
// that is the record's copy: its subject, copy id and publication digest verify. The copy of an
// imported record, one with an anchor, carries the id of any activation.
func FindRoleCopy(record SendRecord, found []MailboxCopy) (StoredCopy, bool, error) {
	if _, err := copyMessage(record); err != nil {
		return StoredCopy{}, false, err
	}
	for _, c := range found {
		subject, headers, err := roleCopyHeaders(record, "", c.StreamID, 0)
		if err != nil {
			return StoredCopy{}, false, err
		}
		digest, err := native.ParsePublicationDigest(headerValue(headers, native.HeaderPublicationDigest))
		if err != nil {
			return StoredCopy{}, false, err
		}
		if c.Subject == subject && c.isRoleCopy(digest, record.Anchor != nil) {
			stored := StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt}
			if !isStreamID(stored.StreamID) {
				return StoredCopy{}, false, fmt.Errorf("%w: the copy at %d names no stream identity", ErrCopyUnverified, c.Sequence)
			}
			return stored, true, nil
		}
	}
	return StoredCopy{}, false, nil
}

// VerifyRoleCopy is step 3: it reads the record's copy from the leader-stored copy at the sequence
// that the publication's answer names, a duplicate answer's included, and returns that copy with
// its server-stored time. A copy of another subject, digest, id, stream or sequence verifies
// nothing.
func VerifyRoleCopy(record SendRecord, published Published, stored MailboxCopy) (StoredCopy, error) {
	if stored.StreamID != published.StreamID || stored.Sequence != published.Sequence {
		return StoredCopy{}, fmt.Errorf("%w: the answer names %s:%d and the leader read %s:%d", ErrCopyUnverified, published.StreamID, published.Sequence, stored.StreamID, stored.Sequence)
	}
	copy, ok, err := FindRoleCopy(record, []MailboxCopy{stored})
	if err != nil {
		return StoredCopy{}, err
	}
	if !ok {
		return StoredCopy{}, fmt.Errorf("%w: the copy at %d has another subject, id or digest", ErrCopyUnverified, stored.Sequence)
	}
	return copy, nil
}

// IndexWrite is step 4's first write: the create of the index key
// seq.<generation>.<role>.<project>.<sequence> of the copy, naming the admission key key, in key's
// generation.
func IndexWrite(key string, record SendRecord, copy StoredCopy) (Batch, error) {
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return Batch{}, err
	}
	index, err := FormatKey(KeyInfo{Kind: KindIndex, Generation: info.Generation, Role: record.Role, Project: record.Project, Sequence: copy.Sequence})
	if err != nil {
		return Batch{}, err
	}
	value, err := EncodeIndexEntry(index, IndexEntry{Admission: key})
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteIndexKey}, CreateOp(index, value)), nil
}

// MarkStored is step 4's second write: the compare-and-set at the record's revision read that moves
// an accepting record to stored with its copy, and with what its notice prints in place of its
// message, and sets the wake-pending mark with the wake's random message id wakeID. It takes the
// leader read of the copy's index key, and refuses while that key does not name the record, so every
// path to stored writes the index key first.
func MarkStored(key string, read Entry, copy StoredCopy, index Entry, wakeID string) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if _, err := copyMessage(record); err != nil {
		return SendRecord{}, Batch{}, err
	}
	want, err := IndexWrite(key, record, copy)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if index.Deleted || index.Key != want.Ops[0].Key {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: %s", ErrIndexMissing, want.Ops[0].Key)
	}
	if entry, err := DecodeIndexEntry(index.Key, index.Value); err != nil || entry.Admission != key {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: %s does not name %s", ErrIndexMissing, index.Key, key)
	}
	if err := record.dropMessage(); err != nil {
		return SendRecord{}, Batch{}, err
	}
	record.State, record.Copy = SendStored, &copy
	record.WakePending, record.WakeID = true, wakeID
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// RoleWake is the role wake of a record whose wake is pending: one message on subject under the
// message id that the record holds with the mark, with no predecessor condition.
func RoleWake(record SendRecord, subject string, body []byte) (Publish, error) {
	if !record.WakePending {
		return Publish{}, fmt.Errorf("%w: no wake is pending", ErrRecordState)
	}
	return NewPublish(WriteRoleWake, subject, record.WakeID, nil, body), nil
}

// ClearWake is the compare-and-set that clears a record's wake-pending mark and wake id once the
// wake's publish is acknowledged.
func ClearWake(key string, read Entry) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if !record.WakePending {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: no wake is pending", ErrRecordState)
	}
	record.WakePending, record.WakeID = false, ""
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// PassStep is what a pass does with an accepting record.
type PassStep string

// Complete completes steps 3 to 5 from the record's copy that the pass found; Store stores the copy
// of step 2; Wait does nothing, between CopyWindow and OldRecordAge of the record's creation time;
// End ends the record by the old-record rule.
const (
	PassComplete PassStep = "complete"
	PassStore    PassStep = "store"
	PassWait     PassStep = "wait"
	PassEnd      PassStep = "end"
)

// PassDecision is a pass's decision for an accepting record, with the copy that Complete completes
// from.
type PassDecision struct {
	Step PassStep
	Copy StoredCopy
}

// RoleCopyRead is a leader read of a record's mailbox subject from the record's creation time: the
// copies stored there, whether it reached the subject's end, and when it was captured.
type RoleCopyRead struct {
	Copies     []MailboxCopy
	Complete   bool
	CapturedAt time.Time
}

func (r RoleCopyRead) showsNoCopy(record SendRecord) bool {
	return r.Complete && !r.CapturedAt.Before(record.CreatedAt.Add(CopyWindow))
}

// DecidePass decides an accepting record from found, the read of its mailbox subject: the record's
// copy completes it, also from a read that did not reach the end. With no copy on a complete read, a
// record younger than CopyWindow stores the copy, and one at or past OldRecordAge ends once the read
// was captured after the window in which a copy can be stored. Any other read waits for the next.
func DecidePass(record SendRecord, found RoleCopyRead, now time.Time) (PassDecision, error) {
	copy, ok, err := FindRoleCopy(record, found.Copies)
	switch {
	case err != nil:
		return PassDecision{}, err
	case ok:
		return PassDecision{Step: PassComplete, Copy: copy}, nil
	case !found.Complete:
		return PassDecision{Step: PassWait}, nil
	}
	switch age := now.Sub(record.CreatedAt); {
	case age < CopyWindow:
		return PassDecision{Step: PassStore}, nil
	case age >= OldRecordAge && found.showsNoCopy(record):
		return PassDecision{Step: PassEnd}, nil
	}
	return PassDecision{Step: PassWait}, nil
}

// EndRecord is the old-record end of an accepting record at now, at or past OldRecordAge of its
// creation time: the one compare-and-set that ends the record, answered refused with the reason
// lost, and records the loss as an owed decision. It waits for no slot and no store, so a retry is
// answered at once, and DecideOwed finishes the loss's marker and notice. It refuses unless found is
// complete, was captured at or after the last moment at which a copy can be stored, and holds none.
func EndRecord(key string, read Entry, found RoleCopyRead, now time.Time) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if _, err := copyMessage(record); err != nil {
		return SendRecord{}, Batch{}, err
	}
	if now.Sub(record.CreatedAt) < OldRecordAge {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the record is younger than %v", ErrRecordState, OldRecordAge)
	}
	switch _, ok, err := FindRoleCopy(record, found.Copies); {
	case err != nil:
		return SendRecord{}, Batch{}, err
	case ok || !found.showsNoCopy(record):
		return SendRecord{}, Batch{}, fmt.Errorf("%w: the read captured at %s, complete %t, found a copy: %t", ErrIncompleteEvidence, found.CapturedAt, found.Complete, ok)
	}
	if err := record.dropMessage(); err != nil {
		return SendRecord{}, Batch{}, err
	}
	record.endLost(LossOldRecord)
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// AnswerWindow is the retention horizon after the first committed authorized outcome-answer decision.
const AnswerWindow = 72 * time.Hour

// PurgeSendRecord is the purge of a SEND admission record at key, read at read: the delete of the
// record at its revision with the delete of its index key as index reads it (nil where the key
// holds no value), in one atomic batch. It purges only a settled, refused or ended record at or past
// AnswerWindow of its committed first-answer decision, with no wake pending, no owed decision and no
// pending decision of its project in lease, the leader read of the record's role's lease in the
// record's generation, naming its publication. A CONTROL record, an open, stored, uncertain or bound
// record (PurgeBoundRecord) and an index key that names another record refuse, so the purge removes
// no CONTROL barrier, no CONTROL replay state and no recipient evidence. A legacy action that no move
// converted has no index key: its copy lies outside the role mailbox, so index is another send's. A copy whose
// own record says unread or pending keeps its send's record: that record shows whether the sender still has to
// be told once a build reads the copy.
//
// group is what ReadTargetGroup gave for the record, nil only where that gave none. Where the group
// targets the record, the batch writes the record's outcome there as the group's final state, which a
// later keep-again send of the message is answered from.
//
// Beside a group the batch does not condition on the lease. The record that a pending decision names
// stays stored or owes that decision until the batch that clears the slot, which writes the record
// too, so the record's own condition covers it. A record that a receipt settled beside such a slot is
// owed no notice.
//
// copies are the own records of the role's copies, listed no earlier than the lease.
func PurgeSendRecord(key string, read Entry, index *Entry, group *KeyRead, lease LeaseRead, copies CopyRecords, now time.Time) (Batch, error) {
	record, err := readAdmission(key, read)
	if err != nil {
		return Batch{}, err
	}
	if record.Control != nil {
		return Batch{}, fmt.Errorf("%w: a CONTROL record is never purged", ErrRecordState)
	}
	send := record.Send
	switch {
	case send.State != SendSettled && send.State != SendRefused && send.State != SendEnded:
		return Batch{}, fmt.Errorf("%w: the record is %s, not settled, refused or ended", ErrRecordState, send.State)
	case send.WakePending:
		return Batch{}, fmt.Errorf("%w: the record's wake is pending", ErrRecordState)
	case send.Decision != nil && send.Decision.Owed:
		return Batch{}, fmt.Errorf("%w: the record owes its %s decision", ErrRecordState, send.Decision.Reason)
	case send.AnsweredAt.IsZero():
		return Batch{}, fmt.Errorf("%w: the record has no first-answer time", ErrRecordState)
	case now.Before(send.AnsweredAt.Add(AnswerWindow)):
		return Batch{}, fmt.Errorf("%w: the record keeps its first answer until %s", ErrRecordState, send.AnsweredAt.Add(AnswerWindow))
	}
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return Batch{}, err
	}
	leaseKey, err := LeaseKey(info.Generation, send.Role)
	if err != nil {
		return Batch{}, err
	}
	if lease.Key != leaseKey {
		return Batch{}, fmt.Errorf("%w: the lease read is of %s, not %s", ErrInvalidRequest, lease.Key, leaseKey)
	}
	held, err := lease.Record()
	if err != nil {
		return Batch{}, err
	}
	if active := held.Authority(); active != nil {
		if p := active.Projects[send.Project].Pending; p != nil && (p.Notice != nil && p.Notice.PublicationID == send.PublicationID || p.Refusal != nil && p.Refusal.PublicationID == send.PublicationID) {
			return Batch{}, fmt.Errorf("%w: project %s's pending decision names %s", ErrRecordState, send.Project, send.PublicationID)
		}
	}
	own, err := copies.ofSend(*send, info.Generation, lease.reflects())
	switch {
	case err != nil:
		return Batch{}, err
	case own != nil && own.State != CopyTold:
		return Batch{}, fmt.Errorf("%w: the copy of %s has a record that says %s", ErrRecordState, send.PublicationID, own.State)
	}
	ops := []KeyOp{DeleteOp(key, read.Revision)}
	if index != nil && !index.Deleted && (send.Path == PathCanonical || send.Converted) {
		if send.Copy == nil {
			return Batch{}, fmt.Errorf("%w: a record with no copy has no index key %s", ErrInvalidRequest, index.Key)
		}
		want, err := IndexWrite(key, *send, *send.Copy)
		if err != nil {
			return Batch{}, err
		}
		if entry, err := DecodeIndexEntry(index.Key, index.Value); err != nil || index.Key != want.Ops[0].Key || entry.Admission != key {
			return Batch{}, fmt.Errorf("%w: %s is not the index key of %s", ErrInvalidRequest, index.Key, key)
		}
		ops = append(ops, DeleteOp(index.Key, index.Revision))
	}
	final, err := send.finalWrites(key, group, held)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteAdmissionPurge}, append(ops, final...)...), nil
}

func copyMessage(record SendRecord) ([]byte, error) {
	switch {
	case record.State != SendAccepting:
		return nil, fmt.Errorf("%w: the record is %s, not accepting", ErrRecordState, record.State)
	case record.Path == PathCanonical:
		return []byte(record.Message), nil
	case record.Converted:
		return []byte(record.Action.Envelope), nil
	}
	return nil, fmt.Errorf("%w: an open legacy action stores no canonical copy", ErrRecordState)
}

func roleCopyHeaders(record SendRecord, activationID, streamID string, predecessor uint64) (string, native.Headers, error) {
	claim, err := contracts.RoleClaimOf(record.Role)
	if err != nil {
		return "", nil, err
	}
	subject, err := native.RoleMailboxSubject(record.Project, claim.Role)
	if err != nil {
		return "", nil, err
	}
	project := record.Project
	if project == contracts.NoProject {
		project = ""
	}
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: record.OriginSubject, Sender: record.StatedSender, PublicationID: native.MsgIDPublicationID(record.PublicationID),
		OriginProject: project, MailboxSubject: subject, MailboxStreamID: streamID, Predecessor: predecessor, ActivationID: activationID,
	})
	return subject, headers, err
}

func headerValue(headers native.Headers, name string) string {
	for _, h := range headers {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}

func copyWrapper(r SendRecord) StoredRoleWrapper {
	w := StoredRoleWrapper{
		PublicationID: r.PublicationID, Role: r.Role, Project: r.Project, SenderKind: r.SenderKind, Route: r.Route,
		Caller: r.Caller, Answer: SelectedAnswer{Outcome: OutcomeStored}, Anchor: r.Anchor,
	}
	if r.Answer != nil {
		w.Answer = *r.Answer
	}
	if r.SenderKind == CallerDaemon && r.Notice != nil {
		w.DaemonTopic = r.Notice.Topic
	}
	return w
}

func readAdmission(key string, read Entry) (AdmissionRecord, error) {
	if read.Deleted {
		return AdmissionRecord{}, fmt.Errorf("%w: %s holds a delete marker", ErrRecordState, key)
	}
	return DecodeAdmissionRecord(key, read.Value)
}

func readSend(key string, read Entry) (SendRecord, error) {
	record, err := readAdmission(key, read)
	if err != nil {
		return SendRecord{}, err
	}
	if record.Send == nil {
		return SendRecord{}, fmt.Errorf("%w: %s holds a CONTROL record", ErrAdmissionReuse, key)
	}
	return *record.Send, nil
}

func sendUpdate(key string, revision uint64, record SendRecord, kinds ...WriteKind) (Batch, error) {
	op, err := sendOp(key, revision, record)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, kinds, op), nil
}

func sendOp(key string, revision uint64, record SendRecord) (KeyOp, error) {
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &record})
	if err != nil {
		return KeyOp{}, err
	}
	return UpdateOp(key, value, revision), nil
}
