package rolelease

import (
	"fmt"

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
// NotOwed included. A copy at or below the project's settled bound or inside its descriptor is
// Settled with no write. A copy that the project's input owner binds is InputClaimed, with no
// write: the hold stays, and the refusal stays pending at its caller, which sends it again until
// the host clears its claim. A non-empty pending slot answers Retry, and so does the stored-prefix
// rule as it does for a receipt. Otherwise one compare-and-set on the revision read installs the
// refusal as the project's pending decision with its copy's committed identity, its reason, a
// random 128-bit nonce and the refusing holder's session and pair, answered RefusalInstalled. The
// committed stream identity is the one stored with the copy, its Envoy-Mailbox-Stream-Id header,
// or the one that the record keeps for its copy, never the stream's current identity, so a copy
// that survived a lossy recovery is named as it was stored. From then on no expiry decides the
// copy, no later receipt passes it, no input claim gains authority for it, and its own receipt
// waits. The refusal earns no delivery credit.
func DecideRefusal(read LeaseRead, req RefusalRequest, evidence CopyEvidence, scan PrefixScan) (ReceiptDecision, error) {
	if !isRecordText(req.Reason) {
		return ReceiptDecision{}, fmt.Errorf("%w: %q is no refusal reason", ErrInvalidRequest, req.Reason)
	}
	c, ended, err := checkReceipt(read, req.Receipt, evidence)
	if err != nil || ended != nil {
		return derefDecision(ended), err
	}
	seq := req.Receipt.Sequence
	switch o := c.state.Owner; {
	case seq <= c.state.SettledThrough() || c.state.Retention.Covers(seq):
		return settledAnswer(c.state, seq), nil
	case o != nil && o.Sequence == seq && o.PublicationID == c.publication && o.StreamID == c.stream:
		return ReceiptDecision{Outcome: ReceiptInputClaimed}, nil
	case c.state.Pending != nil:
		return ReceiptDecision{Outcome: ReceiptRetry, Help: HelpDrain, Scan: scan}, nil
	}
	if d := c.prefix(req.Receipt, evidence, scan); d != nil {
		return *d, nil
	}
	subject, err := roleMailbox(c.r.Lease.Role, c.project)
	if err != nil {
		return ReceiptDecision{}, err
	}
	state := c.state
	state.Pending = &PendingSlot{Refusal: &PendingRefusal{
		PublicationID: c.publication, StreamID: c.stored, Subject: subject, Sequence: seq, Reason: req.Reason, Nonce: newNonce(),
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
// the role and project; and the sender's routing. It holds no payload.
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
// subject, that records the same copy, by the DeadLetterIdentity of the slot's stream identity,
// subject and sequence, or nil where none does; a record of the same subject and sequence under
// another stream identity is another copy's.
func FindDeadLetter(in DeadLetterInput, found []MailboxCopy) (*MailboxCopy, error) {
	record, subject, err := in.record()
	if err != nil {
		return nil, err
	}
	want, err := native.DeadLetterIdentity(record)
	if err != nil {
		return nil, err
	}
	for _, c := range found {
		if c.Subject != subject {
			continue
		}
		stored, err := native.DecodeDeadLetter(c.Body)
		if err != nil {
			continue
		}
		if got, err := native.DeadLetterIdentity(stored); err == nil && got == want {
			found := c
			return &found, nil
		}
	}
	return nil, nil
}

// RefusalProgress is what a helper of a pending recipient refusal found: the same-copy dead-letter
// record that FindDeadLetter returned, the sender notice that a leader read verified with
// StoredAs, nil where none is stored, and the pass's start read of the send's record.
type RefusalProgress struct {
	DeadLetter *MailboxCopy
	Notice     *MailboxCopy
	Start      NoticeStart
}

// RefusalStep is the next step of a pending recipient refusal.
type RefusalStep string

// The steps of a pending refusal after its install, in order: store the dead-letter record, move
// the position past the copy, store the sender notice with the reason recipient_refused, clear
// the slot. Hold waits for a later pass: the pass's start read showed the send's wake pending, or
// it failed and no notice is stored. None is a slot that holds no refusal.
const (
	RefusalStoreDeadLetter RefusalStep = "store_dead_letter"
	RefusalMovePosition    RefusalStep = "move_position"
	RefusalHold            RefusalStep = "hold"
	RefusalPublishNotice   RefusalStep = "publish_notice"
	RefusalClear           RefusalStep = "clear"
	RefusalNone            RefusalStep = "none"
)

// NextRefusalStep returns the next step of the pending refusal of the project in state. Any
// replica takes it, after a crash or a holder change too.
func NextRefusalStep(state ProjectState, p RefusalProgress) RefusalStep {
	switch {
	case state.Pending == nil || state.Pending.Refusal == nil:
		return RefusalNone
	case p.DeadLetter == nil:
		return RefusalStoreDeadLetter
	case state.Handled < state.Pending.Refusal.movesTo():
		return RefusalMovePosition
	case p.Start.Read && p.Start.Settled:
		return RefusalClear
	case p.Start.WakePending || !p.Start.Read && p.Notice == nil:
		return RefusalHold
	case p.Notice != nil:
		return RefusalClear
	}
	return RefusalPublishNotice
}

func (r PendingRefusal) movesTo() uint64 {
	if r.Evidence.Sequence > 0 {
		return r.Evidence.Sequence
	}
	return r.Sequence
}

func refusalCase(read LeaseRead, project string, refusal PendingRefusal) (RoleRecord, ProjectState, bool, error) {
	r, err := read.activeRecord()
	if err != nil {
		return RoleRecord{}, ProjectState{}, false, err
	}
	state := r.Lease.Active.Projects[project]
	return r, state, state.Pending != nil && ptrEqual(state.Pending.Refusal, &refusal), nil
}

// MoveRefusedPosition is step 3 of a recipient refusal: the compare-and-set that moves project's
// handled position past the refused copy, or past the refusal's evidence marker where a recovery
// recorded one, never to the refused copy's old sequence, only while the slot still holds the
// refusal and only after deadLetter, the stored same-copy record naming the refusal's reason,
// holder and pair, exists. It drops an input owner and a descriptor that the position passes, as a
// receipt does, and keeps the slot. It is the one position move that no handled receipt makes,
// and it earns no delivery credit.
func MoveRefusedPosition(read LeaseRead, project string, refusal PendingRefusal, deadLetter *MailboxCopy) (*Batch, error) {
	r, state, pending, err := refusalCase(read, project, refusal)
	to := refusal.movesTo()
	if err != nil || !pending || state.Handled >= to {
		return nil, err
	}
	if deadLetter == nil {
		return nil, fmt.Errorf("%w: the dead-letter record of %d is not stored", ErrRecordState, refusal.Sequence)
	}
	stored, err := native.DecodeDeadLetter(deadLetter.Body)
	holder := native.DeadLetterHolder{Holder: refusal.Holder, HolderGeneration: refusal.Pair.Generation, HolderEpoch: refusal.Pair.Count}
	if err != nil || stored.DeadLetterHolder == nil || *stored.DeadLetterHolder != holder {
		return nil, fmt.Errorf("%w: the stored record at %d is not the refusal's dead letter", ErrRecordState, deadLetter.Sequence)
	}
	in := DeadLetterInput{Role: r.Lease.Role, Project: project, Refusal: refusal, Routing: stored.SenderRouting}
	expected, subject, err := in.record()
	if err != nil {
		return nil, err
	}
	want, err := native.DeadLetterIdentity(expected)
	if err != nil {
		return nil, err
	}
	got, err := native.DeadLetterIdentity(stored)
	if err != nil || deadLetter.Subject != subject || got != want || stored.Reason != expected.Reason {
		return nil, fmt.Errorf("%w: the stored record at %d is not the refusal's dead letter", ErrRecordState, deadLetter.Sequence)
	}
	state.Handled = to
	if state.Retention != nil && to > state.Retention.Through {
		state.Retention = nil
	}
	if state.Owner != nil && state.Owner.Sequence <= to {
		state.Owner = nil
	}
	next := r.Lease.Active.clone()
	next.Projects[project] = state
	return r.write(WriteRefusalMove, r.with(next))
}

// ClearRefusal is step 4's slot clear: it clears project's pending refusal, only while the slot
// still holds it, after its position move, and after its sender notice is stored under
// NoticeMsgID, or with no notice for a record already settled. It settles the refused send's stored
// record in the same atomic batch and waits for its wake, as ClearPendingNotice does.
func ClearRefusal(read LeaseRead, project string, refusal PendingRefusal, p RefusalProgress, decided DecidedRecord) (*Batch, error) {
	r, state, pending, err := refusalCase(read, project, refusal)
	if err != nil || !pending {
		return nil, err
	}
	switch {
	case state.Handled < refusal.movesTo():
		return nil, fmt.Errorf("%w: the position has not moved past %d", ErrRecordState, refusal.movesTo())
	case !(p.Start.Read && p.Start.Settled) && (p.Notice == nil || p.Notice.MsgID != NoticeMsgID(refusal.PublicationID, refusal.Nonce)):
		return nil, fmt.Errorf("%w: the notice %s is not stored", ErrRecordState, NoticeMsgID(refusal.PublicationID, refusal.Nonce))
	}
	return r.clearSlot(WriteRefusalClear, project, decided)
}
