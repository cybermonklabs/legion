package rolelease

import (
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// InputBinding is the immutable owner/input binding that the host journal gives one native
// attempt before its first input-claim request: the attempt id, the original publication id, the
// role, the project and the current mailbox stream identity and sequence of the copy.
type InputBinding struct {
	AttemptID     string
	PublicationID string
	Role          string
	Project       string
	StreamID      string
	Sequence      uint64
}

// InputClaimRequest is one input claim: the holder's session, client_instance_id and pair, the
// projects that its current token sees, and the attempt's complete binding.
type InputClaimRequest struct {
	Session          string
	ClientInstanceID string
	Pair             Pair
	Scope            ReadScope
	Binding          InputBinding
}

func (req InputClaimRequest) check() error {
	b := req.Binding
	switch {
	case !native.ValidNativeSessionID(req.Session):
		return fmt.Errorf("%w: %q is no session id", ErrInvalidRequest, req.Session)
	case !isClientInstanceID(req.ClientInstanceID):
		return fmt.Errorf("%w: %q is no client_instance_id", ErrInvalidRequest, req.ClientInstanceID)
	case !isRecordText(b.AttemptID):
		return fmt.Errorf("%w: %q is no attempt id", ErrInvalidRequest, b.AttemptID)
	case !isRecordText(b.PublicationID):
		return fmt.Errorf("%w: %q is no publication id", ErrInvalidRequest, b.PublicationID)
	case !isProjectToken(b.Project):
		return fmt.Errorf("%w: %q is no project", ErrInvalidRequest, b.Project)
	case !isStreamID(b.StreamID):
		return fmt.Errorf("%w: %q is no stream identity", ErrInvalidRequest, b.StreamID)
	case b.Sequence == 0 || b.Sequence > MaxCounter:
		return fmt.Errorf("%w: sequence %d is not from 1 to 2^53-1", ErrInvalidRequest, b.Sequence)
	}
	return nil
}

// InputOutcome is the outcome of an input claim. Only Authorized permits the attempt's native
// call.
type InputOutcome string

// The input-claim outcomes. NotHolder and Forbidden refuse a claim that fails the authority
// checks, before any disposition. Handled, Expired and Refused are the dispositions that grant no
// admission authority: the copy is at or below the handled position; the expiry floor, the
// retention descriptor or a committed pending expiry covers it; a pending recipient refusal names
// it. Unresolved refuses a binding that the leader-stored copy at its sequence does not carry, or
// that names a copy whose own record says unread, and Conflict a binding whose attempt id the
// current owner holds with another binding.
const (
	InputAuthorized  InputOutcome = "authorized"
	InputHandled     InputOutcome = "handled"
	InputExpired     InputOutcome = "expired"
	InputRefused     InputOutcome = "refused"
	InputConflict    InputOutcome = "conflict"
	InputUnresolved  InputOutcome = "unresolved"
	InputNotHolder   InputOutcome = "not_holder"
	InputForbidden   InputOutcome = "forbidden"
	InputNoLease     InputOutcome = "no_lease"
	InputUnavailable InputOutcome = "unavailable"
)

// InputClaimDecision is an input claim's decision: its outcome, the compare-and-set on the
// revision read (nil when it writes nothing) with the record that it commits, and for an
// authorized claim the recorded owner, which is the durable authorization.
type InputClaimDecision struct {
	Outcome InputOutcome
	Write   *Batch
	Lease   *Lease
	Owner   *InputOwner
}

// DecideInputClaim decides one input claim on a read of the role's lease, with stored, the
// leader-stored copy at the binding's sequence (nil when the stream holds none), and record, the read
// of that copy's admission key, no older than the lease (sendAsOf); a copy read without its record is
// Unresolved. It first checks the authority: the caller is the holder at the lease's pair, the binding
// names the lease's role, and the current token sees the binding's project; a claim that fails one writes
// nothing and leaves E, K and O as they were. It then classifies the sequence in order: handled, expired,
// refused, the sequence that a pending refusal names, its evidence marker's where a recovery
// recorded one. A copy whose record holds an owed decision is expired or refused as that decision
// says. Otherwise it resolves the binding against the exact stored copy; a binding whose
// attempt id the current owner holds reuses that authorization when it is the complete current
// binding and is refused otherwise. A new claim commits one compare-and-set that first keeps K at
// least E when it replaces another owner, then raises E to the sequence and records the binding
// as the owner. No time enters: a due but uncommitted expiry refuses nothing. copies are the own records of
// the role's copies, listed no earlier than the lease. A copy with one gets no authority, and the project's
// positions say nothing about it: it is expired once somebody can be told, and unresolved while no build
// reads it.
func DecideInputClaim(read LeaseRead, req InputClaimRequest, stored *MailboxCopy, record LeaseRead, copies CopyRecords) (InputClaimDecision, error) {
	if err := req.check(); err != nil {
		return InputClaimDecision{}, err
	}
	r, gate, err := read.gate()
	if err != nil {
		return InputClaimDecision{}, err
	}
	switch gate {
	case MutationNoLease:
		return InputClaimDecision{Outcome: InputNoLease}, nil
	case MutationUnavailable:
		return InputClaimDecision{Outcome: InputUnavailable}, nil
	}
	current := r.Lease
	end := func(outcome InputOutcome) (InputClaimDecision, error) {
		return InputClaimDecision{Outcome: outcome, Lease: &current}, nil
	}
	a, b := current.Active, req.Binding
	switch h := a.Holder; {
	case h == nil || h.Session != req.Session || h.ClientInstanceID != req.ClientInstanceID || a.Pair != req.Pair || b.Role != current.Role:
		return end(InputNotHolder)
	case !req.Scope.Sees(b.Project):
		return end(InputForbidden)
	}
	if err := copies.since(current.Generation, current.Role, r.Revision); err != nil {
		return InputClaimDecision{}, err
	}
	send, err := record.sendAsOf(r.Revision)
	if err != nil {
		return InputClaimDecision{}, err
	}
	if own := copies.at(b.StreamID, b.Sequence); own != nil && (stored == nil || own.StoredAt.Equal(stored.StoredAt)) {
		if own.State == CopyUnread {
			return end(InputUnresolved)
		}
		return end(InputExpired)
	}
	state, held := a.Projects[b.Project]
	s := b.Sequence
	switch {
	case s <= state.Handled:
		return end(InputHandled)
	case s <= state.Floor || state.Retention.Covers(s) || state.Pending != nil && state.Pending.Notice != nil && s <= state.Pending.Notice.Sequence:
		return end(InputExpired)
	case state.Pending != nil && state.Pending.Refusal != nil && state.Pending.Refusal.movesTo() == s:
		return end(InputRefused)
	case stored != nil && send == nil:
		return end(InputUnresolved)
	case send.owed(s) && send.Decision.Reason == NoticeRefused:
		return end(InputRefused)
	case send.owed(s):
		return end(InputExpired)
	}
	if stored == nil || stored.Sequence != s || stored.StreamID != b.StreamID || stored.PublicationID != b.PublicationID || held && state.StreamID != b.StreamID {
		return end(InputUnresolved)
	}
	if project, ok := copyProjectOf(current.Role, *stored); !ok || project != b.Project {
		return end(InputUnresolved)
	}
	if _, _, err := recordsCopy(*send, current.Role, b.Project, *stored); err != nil {
		return InputClaimDecision{}, err
	}
	owner := InputOwner{
		Session: req.Session, ClientInstanceID: req.ClientInstanceID, Pair: a.Pair, AttemptID: b.AttemptID,
		PublicationID: b.PublicationID, Role: b.Role, Project: b.Project, StreamID: b.StreamID, Sequence: s,
	}
	if o := state.Owner; o != nil && o.AttemptID == b.AttemptID {
		if *o != owner {
			return end(InputConflict)
		}
		return InputClaimDecision{Outcome: InputAuthorized, Lease: &current, Owner: o}, nil
	}
	if !held {
		state = ProjectState{StreamID: b.StreamID}
	}
	if state.Owner != nil {
		state.UncertainThrough = max(state.UncertainThrough, state.ExposedThrough)
	}
	state.ExposedThrough = max(state.ExposedThrough, s)
	state.Owner = &owner
	next := a.clone()
	next.Projects[b.Project] = state
	lease := r.with(next)
	write, err := r.write(WriteInputClaim, lease)
	if err != nil {
		return InputClaimDecision{}, err
	}
	return InputClaimDecision{Outcome: InputAuthorized, Write: write, Lease: &lease, Owner: &owner}, nil
}

// AttemptEvidence is what the host knows of the native attempts under one input binding, as the
// fakes and the native host give it. Only Joined and CannotCommit are positive proof that no
// attempt under the binding can still admit the input; Admitted means one did.
type AttemptEvidence string

// The kinds of attempt evidence. A timeout, a negative state read, a cancellation request, an
// empty local queue and a local stop prove nothing.
const (
	AttemptsJoined          AttemptEvidence = "joined"
	AttemptsCannotCommit    AttemptEvidence = "cannot_commit"
	AttemptsAdmitted        AttemptEvidence = "admitted"
	AttemptsTimedOut        AttemptEvidence = "timed_out"
	AttemptsNegativeRead    AttemptEvidence = "negative_read"
	AttemptsCancelRequested AttemptEvidence = "cancel_requested"
	AttemptsQueueEmpty      AttemptEvidence = "queue_empty"
	AttemptsLocalStop       AttemptEvidence = "local_stop"
)

func (e AttemptEvidence) proves() bool { return e == AttemptsJoined || e == AttemptsCannotCommit }

// ClearOutcome is the outcome of an owner clear.
type ClearOutcome string

// The owner-clear outcomes. Stale is a clear of an owner that is not the current O, a wrong or a
// late one; Unproved a clear with no positive proof; Admitted a clear of an input that an attempt
// admitted, which follows the receipt path. None of them writes.
const (
	ClearCleared     ClearOutcome = "cleared"
	ClearStale       ClearOutcome = "stale"
	ClearUnproved    ClearOutcome = "unproved"
	ClearAdmitted    ClearOutcome = "admitted"
	ClearUnavailable ClearOutcome = "unavailable"
)

// OwnerClearDecision is an owner clear's decision: its outcome, and the compare-and-set on the
// revision read (nil when it writes nothing) with the record that it commits.
type OwnerClearDecision struct {
	Outcome ClearOutcome
	Write   *Batch
	Lease   *Lease
}

// DecideOwnerClear decides the clear of owner, the exact O that the host held, on a read of the
// role's lease, with the host's evidence about every native attempt under that binding. A clear
// of anything but the current O writes nothing, so a replay after a new owner claimed changes
// neither that owner nor its evidence. With positive proof it commits one compare-and-set that
// sets E to the greatest of the handled position, the expiry floor and K, and removes only that
// O; K is never lowered.
func DecideOwnerClear(read LeaseRead, owner InputOwner, evidence AttemptEvidence) (OwnerClearDecision, error) {
	r, gate, err := read.gate()
	if err != nil {
		return OwnerClearDecision{}, err
	}
	if gate != MutationLeased {
		return OwnerClearDecision{Outcome: ClearUnavailable}, nil
	}
	current := r.Lease
	state := current.Active.Projects[owner.Project]
	switch {
	case state.Owner == nil || *state.Owner != owner:
		return OwnerClearDecision{Outcome: ClearStale, Lease: &current}, nil
	case evidence == AttemptsAdmitted:
		return OwnerClearDecision{Outcome: ClearAdmitted, Lease: &current}, nil
	case !evidence.proves():
		return OwnerClearDecision{Outcome: ClearUnproved, Lease: &current}, nil
	}
	state.ExposedThrough = max(state.Handled, state.Floor, state.UncertainThrough)
	state.Owner = nil
	next := current.Active.clone()
	next.Projects[owner.Project] = state
	lease := r.with(next)
	write, err := r.write(WriteOwnerClear, lease)
	if err != nil {
		return OwnerClearDecision{}, err
	}
	return OwnerClearDecision{Outcome: ClearCleared, Write: write, Lease: &lease}, nil
}

// CancellationProof is the host's evidence before an authorized-cancellation receipt: about the
// attempts of the current owner, and about every attempt of an earlier owner, holder or session,
// which proof that there was none also covers.
type CancellationProof struct {
	Current   AttemptEvidence
	Inherited AttemptEvidence
}

// CancellationPermitted reports whether the host may send an authorized-cancellation receipt, the
// ordinary receipt that moves handled progress past an input that no attempt admitted. It needs
// positive proof for the current attempts and for every inherited one, or that there was none: K
// cannot stand in for that, since a restored lease can hold a K from before an attempt that can still
// commit. A current-session join alone, a timeout, a negative read or a local stop permits none.
// Without it the input stays unread for the successor or reaches its fixed expiry with read_state
// unknown.
func CancellationPermitted(proof CancellationProof) bool {
	return proof.Current.proves() && proof.Inherited.proves()
}
