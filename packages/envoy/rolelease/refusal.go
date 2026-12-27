package rolelease

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RefusalRequest is one recipient refusal through the receipt endpoint: the copy that it refuses,
// named and checked as a handled receipt names and checks its copy, and the reason from the role
// form of the dead-letter record.
type RefusalRequest struct {
	Receipt ReceiptRequest
	Reason  string
}

// DecideRefusal decides a recipient refusal's install on a read of the role's lease. It takes a
// handled receipt's checks in the receipt's order: the holder and pair, the stored copy's or its
// admission record's project and publication id against the token and the request, and a gone
// copy's no-op answer, which installs nothing; each failed check answers as the receipt's does,
// NotOwed included, which a copy with a record of its own gets too. A copy at or below the project's
// settled bound or inside its descriptor is Settled with no write. A copy whose record holds an owed
// decision answers Retry, until a drain finishes that decision. A copy that the project's input owner
// binds is InputClaimed, with no write: the hold stays, and the refusal stays pending at its caller,
// which sends it again until the host clears its claim. A non-empty pending slot answers Retry, and so
// does the stored-prefix rule as it does for a receipt. Otherwise one compare-and-set on the revision
// read installs the refusal as the project's pending decision with its copy's committed identity, its
// reason, a
// random 128-bit nonce and the refusing holder's session and pair, answered RefusalInstalled. The
// committed stream identity is the one stored with the copy, its Envoy-Mailbox-Stream-Id header,
// never the stream's current identity, so a copy that survived a lossy recovery is named as it was
// stored. A copy above the settled bound that the stream does not show answers Retry.
// evidence.Record, the copy's admission record, must be of that copy's send, by its role, project,
// publication id, publication digest and id-hash, and must name the copy once its admission is
// complete; another is an invalid request. It gives the publication digest and id-hash that the
// slot keeps. From then on no expiry decides the copy, no later receipt passes it, no input claim
// gains authority for it, and its own receipt waits. The refusal earns no delivery credit.
func DecideRefusal(read LeaseRead, req RefusalRequest, evidence CopyEvidence, scan PrefixScan) (ReceiptDecision, error) {
	if !isRecordText(req.Reason) {
		return ReceiptDecision{}, fmt.Errorf("%w: %q is no refusal reason", ErrInvalidRequest, req.Reason)
	}
	c, ended, err := checkReceipt(read, req.Receipt, evidence)
	if err != nil || ended != nil {
		return derefDecision(ended), err
	}
	seq := req.Receipt.Sequence
	switch {
	case seq <= c.state.SettledThrough() || c.state.Retention.Covers(seq):
		return settledAnswer(c.state, seq), nil
	case evidence.Stored == nil:
		return ReceiptDecision{Outcome: ReceiptRetry, Scan: scan}, nil
	case c.send == nil:
		return ReceiptDecision{}, fmt.Errorf("%w: the refusal of the copy at %d has no admission record", ErrInvalidRequest, seq)
	}
	record := c.send
	digest, idHash, err := recordsCopy(*record, c.r.Lease.Role, c.project, *evidence.Stored)
	if err != nil {
		return ReceiptDecision{}, err
	}
	if record.State != SendAccepting && (record.Copy == nil || record.Copy.Sequence != seq || record.Copy.StreamID != c.stored) {
		return ReceiptDecision{}, fmt.Errorf("%w: the record of %q does not name the refused copy at %d", ErrInvalidRequest, record.PublicationID, seq)
	}
	switch o := c.state.Owner; {
	case record.owed(seq):
		return ReceiptDecision{Outcome: ReceiptRetry, Help: HelpDrain, Scan: scan}, nil
	case o != nil && o.Sequence == seq && o.PublicationID == c.publication && o.StreamID == c.stream:
		return ReceiptDecision{Outcome: ReceiptInputClaimed}, nil
	case c.state.Pending != nil:
		return ReceiptDecision{Outcome: ReceiptRetry, Help: HelpDrain, Scan: scan}, nil
	}
	if d, err := c.prefix(req.Receipt, evidence, scan); err != nil || d != nil {
		return derefDecision(d), err
	}
	subject, err := roleMailbox(c.r.Lease.Role, c.project)
	if err != nil {
		return ReceiptDecision{}, err
	}
	state := c.state
	state.Pending = &PendingSlot{Refusal: &PendingRefusal{
		PublicationID: c.publication, Digest: digest, IDHash: idHash, StreamID: c.stored, Subject: subject, Sequence: seq, Reason: req.Reason, Nonce: newNonce(),
		Holder: req.Receipt.Session, Pair: req.Receipt.Pair,
	}}
	next := c.r.Lease.Active.clone()
	next.Projects[c.project] = state
	lease := c.r.with(next)
	write, err := c.r.write(WriteRefusalInstall, lease)
	if err != nil {
		return ReceiptDecision{}, err
	}
	return ReceiptDecision{Outcome: ReceiptRefusalInstalled, Write: write, Lease: &lease}, nil
}

// DeadLetterInput is what a recipient refusal's role dead-letter record holds: the pending
// refusal, whose holder and pair the record names and whose refused copy it names by the
// committed identity, the stream, subject and sequence of the slot, never by a recovery's marker;
// the role and project; and the sender's routing, as SendRecord.SenderRouting gives it. It holds no
// payload.
// An agent-input refusal carries the role mailbox's shared classification, not the recipient's
// optional diagnostic detail; the core trusts the committed reason word.
type DeadLetterInput struct {
	Role    string
	Project string
	Refusal PendingRefusal
	Routing native.DeadLetterSenderRouting
}

func (in DeadLetterInput) record() (native.DeadLetter, string, error) {
	claim, err := contracts.RoleClaimOf(in.Role)
	if err != nil {
		return native.DeadLetter{}, "", fmt.Errorf("%w: %q is no role key: %w", ErrInvalidRequest, in.Role, err)
	}
	subject, err := native.RoleDeadLetterSubject(in.Project, claim.Role)
	if err != nil {
		return native.DeadLetter{}, "", err
	}
	reason := native.DeadLetterReason{Kind: in.Refusal.Reason}
	if reason.Kind == native.AgentInputRefused {
		reason.Case = native.AgentInputRefusalRoleMailbox
	}
	return native.DeadLetter{
		Form:      native.DeadLetterFormRole,
		Identity:  native.DeadLetterCopyIdentity{MailboxSubject: in.Refusal.Subject, MailboxSeq: in.Refusal.Sequence},
		Recipient: native.DeadLetterRecipient{Project: in.Project, Role: claim.Role},
		DeadLetterHolder: &native.DeadLetterHolder{
			Holder: in.Refusal.Holder, HolderGeneration: in.Refusal.Pair.Generation, HolderEpoch: in.Refusal.Pair.Count,
		},
		MailboxStreamID: in.Refusal.StreamID,
		Reason:          reason,
		SenderRouting:   in.Routing,
	}, subject, nil
}

// RefusalDeadLetter describes step 2 of a recipient refusal: the role dead-letter record of the
// refused copy on the role's dead-letter subject, published only where the subject's last
// sequence is still lastSeq, the last sequence that the leader read of the subject returned. So
// two helpers, a late publication and a repeat after a crash store one record between them.
func RefusalDeadLetter(in DeadLetterInput, lastSeq uint64) (Publish, error) {
	record, subject, err := in.record()
	if err != nil {
		return Publish{}, err
	}
	body, err := native.EncodeDeadLetter(record)
	if err != nil {
		return Publish{}, err
	}
	p := NewPublish(WriteDeadLetter, subject, "", nil, body).WithExpectedLastSubjectSequence(lastSeq)
	p.PublicationID = in.Refusal.PublicationID
	return p, nil
}

// FindDeadLetter returns the first of found, the leader-read records of the refusal's dead-letter
// subject, that records the same copy, by the slot's stream identity, subject and sequence, and
// routes by kind and session to the refused send, as start, the pass's start read, gives it, or nil
// where none does; a record of the same subject and sequence under another stream identity is another
// copy's, and one that routes to another sender is passed over for the next. A gone send names no
// sender, so any routing serves, and the record found is then the one that names it; in's Routing is
// not read. Nor is the slot's holder, so it finds the dead letter of a refusal whose holder is
// unknown.
func FindDeadLetter(in DeadLetterInput, start NoticeStart, found []MailboxCopy) (*MailboxCopy, error) {
	copy := StoredCopy{StreamID: in.Refusal.StreamID, Sequence: in.Refusal.Sequence}
	stored, _, err := deadLetterOf(in.Role, in.Project, copy, found, func(routing native.DeadLetterSenderRouting) bool {
		return start.send == nil || start.send.sentBy(routing)
	})
	return stored, err
}

func deadLetterOf(role, project string, copy StoredCopy, found []MailboxCopy, sent func(native.DeadLetterSenderRouting) bool) (*MailboxCopy, native.DeadLetter, error) {
	in := DeadLetterInput{Role: role, Project: project, Refusal: PendingRefusal{StreamID: copy.StreamID, Sequence: copy.Sequence}}
	mailbox, err := roleMailbox(role, project)
	if err != nil {
		return nil, native.DeadLetter{}, err
	}
	in.Refusal.Subject = mailbox
	want, subject, err := in.record()
	if err != nil {
		return nil, native.DeadLetter{}, err
	}
	for _, c := range found {
		if c.Subject != subject {
			continue
		}
		stored, err := decodeDeadLetter(c.Body)
		if err == nil && stored.Form == want.Form && stored.MailboxStreamID == want.MailboxStreamID && stored.Identity == want.Identity && sent(stored.SenderRouting) {
			return &c, stored, nil
		}
	}
	return nil, native.DeadLetter{}, nil
}

// RefusalProgress is what a helper of a pending recipient refusal found: the same-copy dead-letter
// record that FindDeadLetter returned, whether the leader answered the read of the dead letters,
// the sender notice that a leader read verified with StoredAs, nil where none is stored, and the
// pass's start read of the send's record. A nil DeadLetter shows that none is stored only with
// DeadLetterRead, and a failed read otherwise.
type RefusalProgress struct {
	DeadLetter     *MailboxCopy
	DeadLetterRead bool
	Notice         *MailboxCopy
	Start          NoticeStart
}

// RefusalStep is the next step of a pending recipient refusal.
type RefusalStep string

// The steps of a pending refusal after its install, in order: store the dead-letter record, move
// the position past the copy, store the sender notice with the reason recipient_refused, clear
// the slot. Hold waits for a later pass: the pass's start read showed the send's wake pending or
// its record open, or it failed and no notice is stored, or the send is gone and the read of its
// dead letters failed. None is a slot that holds no refusal.
const (
	RefusalStoreDeadLetter RefusalStep = "store_dead_letter"
	RefusalMovePosition    RefusalStep = "move_position"
	RefusalHold            RefusalStep = "hold"
	RefusalPublishNotice   RefusalStep = "publish_notice"
	RefusalClear           RefusalStep = "clear"
	RefusalNone            RefusalStep = "none"
)

// NextRefusalStep returns the next step of the pending refusal of the project in state. Any
// replica takes it, after a crash or a holder change too. Every refusal stores its dead letter before
// its position moves, whoever sent the message, apart from one whose dead letter a recovery could
// only invent: its holder is unknown, or its send is gone. A record that a receipt settled owes no
// notice, nor does a send that nobody can be told of, and a gone send owes one only where a stored
// dead letter names its sender.
func NextRefusalStep(state ProjectState, p RefusalProgress) RefusalStep {
	switch {
	case state.Pending == nil || state.Pending.Refusal == nil:
		return RefusalNone
	case p.DeadLetter == nil && state.Pending.Refusal.owesDeadLetter(p.Start.Gone):
		return RefusalStoreDeadLetter
	case state.Handled < state.Pending.Refusal.movesTo():
		return RefusalMovePosition
	case p.Start.WakePending || p.Start.Open || !p.Start.Read && p.Notice == nil || p.Start.Gone && p.deadLetterUnread():
		return RefusalHold
	case p.Notice != nil || p.Start.Settled || p.Start.Unaddressed || p.Start.Gone && (p.DeadLetter == nil || p.unknownSender()):
		return RefusalClear
	}
	return RefusalPublishNotice
}

func (p RefusalProgress) deadLetterUnread() bool { return p.DeadLetter == nil && !p.DeadLetterRead }

func (p RefusalProgress) unknownSender() bool {
	if p.DeadLetter == nil {
		return false
	}
	letter, err := decodeDeadLetter(p.DeadLetter.Body)
	return err == nil && letter.SenderRouting.Kind == native.DeadLetterUnknownKind
}

func (r PendingRefusal) owesDeadLetter(gone bool) bool { return r.Holder != "" && !gone }

func (r PendingRefusal) movesTo() uint64 {
	if r.Evidence.Sequence > 0 {
		return r.Evidence.Sequence
	}
	return r.Sequence
}

func refusalCase(read LeaseRead, project string, refusal PendingRefusal) (RoleRecord, ProjectState, bool, error) {
	r, err := read.markedRecord()
	if err != nil {
		return RoleRecord{}, ProjectState{}, false, err
	}
	state := r.Lease.Active.Projects[project]
	return r, state, state.Pending != nil && ptrEqual(state.Pending.Refusal, &refusal), nil
}

// MoveRefusedPosition is step 3 of a recipient refusal: the compare-and-set that moves project's
// handled position past the refused copy, or past the refusal's evidence marker where a recovery
// recorded one, never to the refused copy's old sequence, only while the slot still holds the
// refusal and only after p's dead letter, the stored same-copy record naming the refusal's reason,
// the sender that decided's record names, and the refusal's holder and pair where the slot knows
// them, exists, or the refusal owes none: its holder is unknown, or decided shows its send gone. The
// move is conditioned on that read of the send's key too, so a helper that read the send before a
// later write of its record moves nothing. It drops an input owner that the position passes, as a
// receipt does, and keeps the slot and the descriptor, which only a handled receipt above it
// removes. It is the one position move that no handled receipt makes, and it earns no delivery
// credit.
func MoveRefusedPosition(read LeaseRead, project string, refusal PendingRefusal, p RefusalProgress, decided DecidedRecord) (*Batch, error) {
	r, state, pending, err := refusalCase(read, project, refusal)
	to := refusal.movesTo()
	if err != nil || !pending || state.Handled >= to {
		return nil, err
	}
	send, err := r.decidedSend(project, decided)
	if err != nil {
		return nil, err
	}
	if _, err := refusal.recorded(p.DeadLetter, r.Lease.Role, project, send); err != nil {
		return nil, err
	}
	state.Handled = to
	if state.Owner != nil && state.Owner.Sequence <= to {
		state.Owner = nil
	}
	next := r.Lease.Active.clone()
	next.Projects[project] = state
	write, err := r.write(WriteRefusalMove, r.with(next))
	if err != nil {
		return nil, err
	}
	op, kind := decided.unchanged()
	batch := NewBatch(LeaseBucket, append(write.Kinds, kind), append(write.Ops, op)...)
	return &batch, nil
}

func (r PendingRefusal) recorded(deadLetter *MailboxCopy, role, project string, send *SendRecord) (native.DeadLetterSenderRouting, error) {
	none := native.DeadLetterSenderRouting{}
	if deadLetter == nil {
		if r.owesDeadLetter(send == nil) {
			return none, fmt.Errorf("%w: the dead-letter record of %d is not stored", ErrRecordState, r.Sequence)
		}
		return none, nil
	}
	_, stored, err := deadLetterOf(role, project, StoredCopy{StreamID: r.StreamID, Sequence: r.Sequence}, []MailboxCopy{*deadLetter}, func(routing native.DeadLetterSenderRouting) bool {
		return send == nil || send.sentBy(routing)
	})
	if err != nil {
		return none, err
	}
	if stored.DeadLetterHolder != nil && r.Holder == "" {
		facts := refusalOf(stored)
		r.Reason, r.Holder, r.Pair = facts.Reason, facts.Holder, facts.Pair
	}
	want, _, err := DeadLetterInput{Role: role, Project: project, Refusal: r, Routing: stored.SenderRouting}.record()
	if err != nil {
		return none, err
	}
	if !reflect.DeepEqual(stored, want) {
		return none, fmt.Errorf("%w: the stored record at %d is not the refusal's dead letter", ErrRecordState, deadLetter.Sequence)
	}
	return stored.SenderRouting, nil
}

func refusalOf(d native.DeadLetter) RefusalFacts {
	return RefusalFacts{Reason: d.Reason.Kind, Holder: d.Holder, Pair: Pair{Generation: d.HolderGeneration, Count: d.HolderEpoch}}
}

// decodeDeadLetter also refuses a role's letter whose pair no lease had, which the shared decoder, that of
// every form of dead letter, takes.
func decodeDeadLetter(body []byte) (native.DeadLetter, error) {
	letter, err := native.DecodeDeadLetter(body)
	if err != nil || letter.DeadLetterHolder == nil {
		return letter, err
	}
	if err := CheckPair(refusalOf(letter).Pair); err != nil {
		return native.DeadLetter{}, fmt.Errorf("rolelease: the dead letter's holder: %w", err)
	}
	return letter, nil
}

// ClearRefusal is step 4's slot clear: it clears project's pending refusal, only while the slot
// still holds it, after its position move, and after its sender notice is stored under
// NoticeMsgID. It asks for the refusal's dead letter as the position move does, so a send that
// nobody can be told of, which needs no notice, still leaves its genuine record. It writes the
// decision into the refused send's record, settles it in the same atomic batch and waits for its
// wake, as ClearPendingNotice does. The dead letter's routing names the notice's destination, so a
// notice stored on another subject clears nothing. A gone send needs its notice only where p's dead
// letter names its sender, and there the dead letter alone gives that destination; its slot stays
// until the read of the dead letters answered. A send that nobody can be told of needs none; its
// batch is marked UnknownSender.
func ClearRefusal(read LeaseRead, project string, refusal PendingRefusal, p RefusalProgress, decided DecidedRecord) (*Batch, error) {
	r, state, pending, err := refusalCase(read, project, refusal)
	if err != nil || !pending {
		return nil, err
	}
	if state.Handled < refusal.movesTo() {
		return nil, fmt.Errorf("%w: the position has not moved past %d", ErrRecordState, refusal.movesTo())
	}
	send, err := r.decidedSend(project, decided)
	if err != nil {
		return nil, err
	}
	if send == nil && p.deadLetterUnread() {
		return nil, fmt.Errorf("%w: the dead letters of %d are not read, and its send is gone", ErrRecordState, refusal.Sequence)
	}
	routing, err := refusal.recorded(p.DeadLetter, r.Lease.Role, project, send)
	if err != nil {
		return nil, err
	}
	if p.Notice != nil && routing.Subject != "" && p.Notice.Subject != routing.Subject {
		return nil, fmt.Errorf("%w: the notice at %d is on %s, and the dead letter names %s", ErrRecordState, p.Notice.Sequence, p.Notice.Subject, routing.Subject)
	}
	return r.clearSlot(WriteRefusalClear, project, state.Pending.decision(), p.Notice, p.DeadLetter != nil, p.unknownSender(), send, decided)
}
