package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// The refusals of the legacy-action decisions. Each records nothing and leaves the action as it
// was.
var (
	ErrMoveRefused       = errors.New("rolelease: the move's decision lacks its evidence")
	ErrCompletionRefused = errors.New("rolelease: only a verified listener of the action's project completes it")
)

// CheckCompletion admits an execution's result as the action's completion only from a verified
// listener that sees the record's project.
func CheckCompletion(completer VerifiedCaller, record SendRecord) error {
	if completer.Kind != CallerListener || !visible(record.Project, completer.Projects) {
		return fmt.Errorf("%w: a %s caller", ErrCompletionRefused, completer.Kind)
	}
	return nil
}

// LegacySend is a no-lease SEND that confirmed no-lease authority sends by a listener action: the
// send, its delivery mode, the action's kind, exact target and observed holder, a keep's message id
// or a forward's holder-specific ForwardMsgID, and a forward's role-forward:<forward digest> id.
type LegacySend struct {
	Send      CanonicalSend
	Mode      SendMode
	Kind      ActionKind
	Target    string
	Holder    *HolderSnapshot
	MessageID string
	Prefixed  string
}

// AdmitLegacyAction records a legacy action before its execution: the create-if-absent at key of an
// accepting record of the listener-action path with its action, the send's delivery mode and its
// creation time. A forward's creation batch also writes the leader-read fwd.<generation> at its
// revision and freezes the id form: before the switch the legacy form, with the outstanding count
// raised by one; after it the prefixed form.
func AdmitLegacyAction(key string, send LegacySend, forward *ForwardRead) (SendRecord, Batch, error) {
	record := send.Send.newRecord(SendAccepting)
	record.Path = PathAction
	record.Action = &LegacyAction{Kind: send.Kind, Target: send.Target, Envelope: string(send.Send.Envelope), MessageID: send.MessageID, Mode: send.Mode, Holder: send.Holder}
	kinds := []WriteKind{WriteNewAdmission}
	var extra []KeyOp
	if send.Kind == ActionForward {
		info, err := keyOf(KindAdmission, key)
		switch {
		case err != nil:
			return SendRecord{}, Batch{}, err
		case forward == nil:
			return SendRecord{}, Batch{}, ErrForwardUnread
		case forward.Record.Generation != info.Generation:
			return SendRecord{}, Batch{}, fmt.Errorf("%w: fwd.%d for a record of generation %d", ErrForwardUnread, forward.Record.Generation, info.Generation)
		}
		next := forward.Record
		if next.Switched() {
			record.Action.IDForm, record.Action.MessageID = ForwardIDPrefixed, send.Prefixed
		} else {
			record.Action.IDForm = ForwardIDLegacy
			next.Outstanding++
		}
		op, err := forwardOp(next, forward.Revision)
		if err != nil {
			return SendRecord{}, Batch{}, err
		}
		kinds, extra = append(kinds, WriteForwardCreation), []KeyOp{op}
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &record})
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, kinds, append([]KeyOp{CreateOp(key, value)}, extra...)...), nil
}

// ExecutionCause is what asks for a legacy action's execution.
type ExecutionCause string

// The causes of an execution: the send that created the action, the minute pass, and a same-id
// retry, which never executes.
const (
	CauseCreation ExecutionCause = "creation"
	CausePass     ExecutionCause = "pass"
	CauseRetry    ExecutionCause = "retry"
)

// ExecutionContext is the input of DecideExecution: the cause, the time, the setting
// legacyRoleRoute and the store's timeout, the age after which the minute pass re-executes.
type ExecutionContext struct {
	Cause           ExecutionCause
	Now             time.Time
	LegacyRoleRoute bool
	StoreTimeout    time.Duration
}

// DecideExecution is the execution request of an open legacy action, or nil for none: it carries the
// recorded target, envelope, message id (suffixed by a recorded nonce), holder facts and delivery
// mode, and the action's deadline, on the first request and on each re-execution alike. It takes
// no mode of its own. It sends none at or after the deadline, none while legacyRoleRoute is false,
// none for a same-id retry, and from the minute pass none before the store's timeout has passed
// since the action's creation; it counts no executions.
func DecideExecution(record SendRecord, c ExecutionContext) (*ExecutorAction, error) {
	switch c.Cause {
	case CauseCreation, CausePass, CauseRetry:
	default:
		return nil, fmt.Errorf("rolelease: %q is no execution cause", c.Cause)
	}
	deadline := LegacyActionDeadline(record.CreatedAt)
	switch {
	case !openAction(record), c.Cause == CauseRetry, !c.LegacyRoleRoute, !c.Now.Before(deadline):
		return nil, nil
	case c.Cause == CausePass && c.Now.Sub(record.CreatedAt) < c.StoreTimeout:
		return nil, nil
	}
	digest, err := RecordDigest(record)
	if err != nil {
		return nil, err
	}
	a := record.Action
	return &ExecutorAction{Target: a.Target, Envelope: []byte(a.Envelope), MsgID: actionMsgID(*a), Digest: digest, Holder: a.Holder, Mode: a.Mode, Deadline: deadline}, nil
}

func actionMsgID(a LegacyAction) string {
	if a.NonceSuffix == "" {
		return a.MessageID
	}
	return a.MessageID + ":" + a.NonceSuffix
}

// RecordUncertain moves an open legacy action whose execution's answer was lost to uncertain: its
// effect is not known, and it stays open.
func RecordUncertain(key string, read Entry) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if record.State != SendAccepting || !openAction(record) {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: only an open accepting legacy action turns uncertain", ErrRecordState)
	}
	record.State = SendUncertain
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// RecordPreemption records a pre-emption's 128-bit nonce suffix on an open legacy action, before
// its execution retries under the suffixed id.
func RecordPreemption(key string, read Entry, nonce string) (SendRecord, Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
	if !openAction(record) || record.Action.Kind != ActionForward {
		return SendRecord{}, Batch{}, fmt.Errorf("%w: only an open forward is pre-empted", ErrRecordState)
	}
	record.Action.NonceSuffix = nonce
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// EvidenceCopy is one copy that an evidence read or a publish met: the named copy with its keep
// deadline, the publication-digest stamp it carries ("" for none), and for a forward's occurrence of
// its recorded id whether its subject and its forward digest verify, or for a keep whether it holds
// the action's message.
type EvidenceCopy struct {
	Copy        StoredCopy
	Stamp       string
	SubjectOK   bool
	DigestOK    bool
	SameMessage bool
}

// ExecutionEvidence is what an execution found after its turn: the action's binding, the copies
// that the evidence read or, once Published, the act's publish met, the holder facts that it
// observed (nil for no holder), and whether the message that it would publish, with every header
// that the act writes, passes a limit of the stream or the server.
type ExecutionEvidence struct {
	Binding   *FenceBinding
	Copies    []EvidenceCopy
	Published bool
	Holder    *HolderSnapshot
	TooLarge  bool
}

// ActStep is what an execution does after its turn.
type ActStep string

// Settle settles from the action's binding; OwnCopy settles stored on the action's own copy and
// writes no binding; Bind writes Binding before the answer and settles from it;
// Preempt records a nonce suffix and retries under the suffixed id, with no binding and no
// settlement; Publish runs today's act.
const (
	ActSettle  ActStep = "settle"
	ActOwnCopy ActStep = "own_copy"
	ActBind    ActStep = "bind"
	ActPreempt ActStep = "preempt"
	ActPublish ActStep = "publish"
)

// ActDecision is an execution's decision after its turn, with the binding or the copy it names.
type ActDecision struct {
	Step    ActStep
	Binding *FenceBinding
	Copy    *StoredCopy
}

// DecideAct decides an execution of record's open legacy action from the evidence found after its
// turn, before any policy: the binding; the action's own copy, whose stamp is the action's
// publication digest (for a forward, with its subject and forward digest verified); another
// publication's verified copy of the same message, a forward's occurrence with another stamp or
// none or a keep's live copy, which makes a foreign_duplicate or repeat binding; a forward
// occurrence whose subject or forward digest does not verify, a pre-emption. Only then does the
// act's policy apply, from the delivery mode that the action records, the record's sender kind and
// the observed holder, with no mode input: with no live holder, a connected_only or daemon send
// makes a refused binding, session_stopped, unclaimed or holder_lapsed, and so does an operator's
// send that names no source session, no_source_session; a message too large to publish makes one
// too, too_large; otherwise the act publishes.
func DecideAct(record SendRecord, ev ExecutionEvidence) (ActDecision, error) {
	digest, err := actionDigest(record, ev.Binding)
	if err != nil {
		return ActDecision{}, err
	}
	if b := ev.Binding; b != nil {
		return ActDecision{Step: ActSettle, Binding: b}, nil
	}
	forward := record.Action.Kind == ActionForward
	switch own, other := actionCopies(*record.Action, digest, ev.Copies); {
	case own != nil:
		return ActDecision{Step: ActOwnCopy, Copy: own}, nil
	case other != nil && forward:
		return bindCopy(BindingForeignDuplicate, digest, *other), nil
	case other != nil:
		return bindCopy(BindingRepeat, digest, *other), nil
	}
	if forward && slices.ContainsFunc(ev.Copies, func(c EvidenceCopy) bool { return !c.SubjectOK || !c.DigestOK }) {
		return ActDecision{Step: ActPreempt}, nil
	}
	if ev.Published {
		return ActDecision{}, fmt.Errorf("%w: the publish met no copy that settles or pre-empts the action", ErrRecordState)
	}
	refusal := holderRefusal(record.SenderKind, record.Unaddressed(), record.Action.Mode, ev.Holder)
	if refusal == nil && ev.TooLarge {
		refusal = &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonTooLarge}
	}
	if refusal != nil {
		binding := FenceBinding{Digest: digest, Kind: BindingRefused, Answer: refusal}
		if _, err := EncodeFenceBinding(binding); err != nil {
			return ActDecision{}, err
		}
		return ActDecision{Step: ActBind, Binding: &binding}, nil
	}
	return ActDecision{Step: ActPublish}, nil
}

func actionDigest(record SendRecord, binding *FenceBinding) (string, error) {
	if !openAction(record) {
		return "", fmt.Errorf("%w: the record is no open legacy action", ErrRecordState)
	}
	digest, err := RecordDigest(record)
	if err != nil {
		return "", err
	}
	if binding != nil && binding.Digest != digest.String() {
		return "", fmt.Errorf("%w: the binding names digest %s, and the action's is %s", ErrRecordState, binding.Digest, digest)
	}
	return digest.String(), nil
}

func actionCopies(a LegacyAction, digest string, copies []EvidenceCopy) (own, other *StoredCopy) {
	forward := a.Kind == ActionForward
	for _, c := range copies {
		verified := c.SubjectOK && c.DigestOK
		switch {
		case own == nil && c.Stamp == digest && (!forward || verified):
			own = &c.Copy
		case other == nil && (forward && verified || !forward && c.SameMessage):
			other = &c.Copy
		}
	}
	return own, other
}

func bindCopy(kind BindingKind, digest string, c StoredCopy) ActDecision {
	return ActDecision{Step: ActBind, Binding: &FenceBinding{Digest: digest, Kind: kind, Copy: &c}}
}

// ActionSettlement is what the settlement of an open legacy action writes beside its copy or its
// binding: for a counted legacy-form forward the leader read of fwd.<generation> and the time of a
// verified duplicate observation, the answer that the execution selected, delivered with the holder
// it observed or stored, and a keep's random wake id. Selected is nil where a recovery settles an
// execution whose selection it does not know; the action then answers stored, and no later holder
// makes it delivered.
type ActionSettlement struct {
	Forward     *ForwardRead
	DuplicateAt *time.Time
	Selected    *SelectedAnswer
	WakeID      string
}

func (s ActionSettlement) stored(r *SendRecord, copy StoredCopy) error {
	if (r.Action.Kind == ActionKeep) != (s.WakeID != "") {
		return fmt.Errorf("%w: the settlement of a %s holds the wake id %q; a keep needs one and a forward none", ErrInvalidRequest, r.Action.Kind, s.WakeID)
	}
	r.State, r.Copy, r.Answer = SendStored, &copy, s.Selected
	r.WakePending, r.WakeID = s.WakeID != "", s.WakeID
	return nil
}

// SettleOwnCopy settles an open legacy action stored on its own copy, with its selected answer and,
// for a keep, the wake-pending mark that RoleWake and ClearWake finish, in one write. The copy is
// the action's own only where its stamp is the action's publication digest and, for a forward, its
// subject and forward digest verify; any other refuses with ErrCopyUnverified. A counted
// legacy-form forward settles in one batch with its forward decrement and the barrier advanced to a
// verified duplicate observation. A record that is no longer open changes nothing (nil).
func SettleOwnCopy(key string, read Entry, copy EvidenceCopy, s ActionSettlement) (*Batch, error) {
	return settleAction(key, read, s, func(r *SendRecord) error {
		digest, err := actionDigest(*r, nil)
		if err != nil {
			return err
		}
		own, _ := actionCopies(*r.Action, digest, []EvidenceCopy{copy})
		if own == nil {
			return fmt.Errorf("%w: the copy at %d is not the action's own", ErrCopyUnverified, copy.Copy.Sequence)
		}
		return s.stored(r, *own)
	})
}

// SettleBinding settles an open legacy action from its binding, which names the action's
// publication digest: a repeat or foreign_duplicate binding stored on the named copy with its keep
// deadline, a refused binding refused with its answer, by the same batch rules as SettleOwnCopy. A
// refusal takes no wake and no selected answer of its own. A binding of another action refuses.
func SettleBinding(key string, read Entry, binding FenceBinding, s ActionSettlement) (*Batch, error) {
	if _, err := EncodeFenceBinding(binding); err != nil {
		return nil, err
	}
	return settleAction(key, read, s, func(r *SendRecord) error {
		if _, err := actionDigest(*r, &binding); err != nil {
			return err
		}
		if binding.Kind == BindingRefused {
			r.State, r.Answer = SendRefused, binding.Answer
			return nil
		}
		return s.stored(r, *binding.Copy)
	})
}

// ApplyExecutionResult is what one execution's result does to its action. A stored result settles
// it on its own copy, which carries the action's target, message id and publication digest. A bound
// result settles it from the binding that the execution met or wrote, so a refusal that the
// execution selected, too_large among them, is recorded with its answer and no copy. Not sent, a
// refusal at the server, an uncaptured subject, no responders and a write refused for its turn
// condition change nothing (nil).
func ApplyExecutionResult(key string, read Entry, result ExecutionResult, s ActionSettlement) (*Batch, error) {
	switch {
	case result.Outcome == ExecutionBound && result.Binding != nil:
		return SettleBinding(key, read, *result.Binding, s)
	case result.Outcome == ExecutionStored && result.Copy != nil:
		c := *result.Copy
		return settleAction(key, read, s, func(r *SendRecord) error {
			digest, err := actionDigest(*r, nil)
			if err != nil {
				return err
			}
			if c.Subject != r.Action.Target || c.MsgID != actionMsgID(*r.Action) || c.Digest.String() != digest {
				return fmt.Errorf("%w: the copy at %d has another target, id or digest than the action", ErrCopyUnverified, c.Sequence)
			}
			return s.stored(r, StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt})
		})
	}
	return nil, nil
}

func settleAction(key string, read Entry, s ActionSettlement, settle func(*SendRecord) error) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	if !openAction(record) {
		return nil, nil
	}
	next := record
	if err := settle(&next); err != nil {
		return nil, err
	}
	return terminalBatch(key, read.Revision, record, next, s.Forward, s.DuplicateAt)
}

func terminalBatch(key string, revision uint64, before, next SendRecord, forward *ForwardRead, duplicateAt *time.Time) (*Batch, error) {
	op, err := sendOp(key, revision, next)
	if err != nil {
		return nil, err
	}
	kinds, ops := []WriteKind{WriteAdmissionTransition}, []KeyOp{op}
	fwd, err := forwardTerminal(key, before, forward, duplicateAt)
	if err != nil {
		return nil, err
	}
	if fwd != nil {
		kinds, ops = append(kinds, WriteForwardTransition), append(ops, *fwd)
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return &batch, nil
}

// FenceRead is a writer's read of its role's fence subject F(R): the last sequence (0 when empty),
// and the message at that sequence with its server-stored time.
type FenceRead struct {
	Sequence uint64
	Message  *RoleTurn
	StoredAt time.Time
}

// TurnDecision is the turn decision: whether to write, and the subject sequence the write expects.
type TurnDecision struct {
	Admit              bool
	ExpectLastSequence uint64
}

// DecideTurn admits an old-path writer's turn at the fence sequence read only when the message there
// is neither a live turn, one not released whose stored time plus its duration is after now, nor a
// commit mark, which shows that a lease was lost, and when the lease, read after the fence, is
// neither Activating, a recovery's guard among its phases, nor Active (nil when absent). The rule is
// a progress rule: the stream's sequence condition keeps a stale write out.
func DecideTurn(read FenceRead, lease *Lease, now time.Time) TurnDecision {
	switch {
	case lease != nil && (lease.Activating != nil || lease.Active != nil),
		read.Message != nil && read.Message.Kind == TurnCommit,
		read.Message != nil && read.Message.Kind == TurnTake && now.Before(read.Message.EndsAt(read.StoredAt)):
		return TurnDecision{}
	}
	return TurnDecision{Admit: true, ExpectLastSequence: read.Sequence}
}

// FenceWriter is who writes a fence.
type FenceWriter string

// The two writers of a fence. A move takes one for its Activating value; a recovery takes one for its
// guard, or for a lease that a restore brought back Active.
const (
	FenceMove     FenceWriter = "move"
	FenceRecovery FenceWriter = "recovery"
)

// DecideFence admits the fence of activationID at the fence sequence read, over a live turn too, so
// that every write under an earlier turn is stale. A move's needs its own Activating value and is
// refused over a commit mark. A recovery's needs its own guard or an Active lease, and lies over
// anything, a mark that a lost lease left among it.
func DecideFence(read FenceRead, lease *Lease, activationID string, by FenceWriter) TurnDecision {
	if lease == nil {
		return TurnDecision{}
	}
	held := lease.Activating
	own := held != nil && held.ActivationID == activationID
	switch by {
	case FenceMove:
		if !own || held.Phase == PhaseGuard || read.Message != nil && read.Message.Kind == TurnCommit {
			return TurnDecision{}
		}
	case FenceRecovery:
		if lease.Active == nil && (!own || held.Phase != PhaseGuard) {
			return TurnDecision{}
		}
	default:
		return TurnDecision{}
	}
	return TurnDecision{Admit: true, ExpectLastSequence: read.Sequence}
}

// MoveScan is a move's import scan as its decisions take it: whether its coverage of the role's kept
// lanes and both agent-subject forms is complete through the captured upper sequence, and its
// capture time.
type MoveScan struct {
	Complete   bool
	CapturedAt time.Time
}

// MoveInput carries a move's quiesced Activating lease and complete scan, or qualified recovery
// authority for the same legacy-action decisions after acknowledged-write loss.
type MoveInput struct {
	ActivationID string
	Activating   Activating
	Scan         MoveScan
	Recovery     *RecoveryMoveAuthority
}

func checkMove(in MoveInput) error {
	if in.Recovery != nil {
		return in.Recovery.check(in.ActivationID, in.Scan)
	}
	switch {
	case in.ActivationID != in.Activating.ActivationID:
		return fmt.Errorf("%w: it lacks the move's own activation id", ErrMoveRefused)
	case in.Activating.Phase != PhaseQuiesced:
		return fmt.Errorf("%w: it lacks a quiesced move", ErrMoveRefused)
	case !in.Scan.Complete:
		return fmt.Errorf("%w: it lacks the scan's complete coverage", ErrMoveRefused)
	}
	if err := checkQuiesced(in.Activating.Quiesced); err != nil {
		return fmt.Errorf("%w: %w", ErrMoveRefused, err)
	}
	return nil
}

// MoveSendEvidence is the scan's evidence for one open SEND: its binding, and the copies the scan
// found, a keep's kept copies or a forward's occurrences of its recorded id.
type MoveSendEvidence struct {
	Binding *FenceBinding
	Copies  []EvidenceCopy
}

// DecideMoveSend is a move's decision for an open legacy SEND, the first case that applies: (1) its
// binding, stored on the bound copy with its keep deadline, or refused; (2) its own copy, which
// carries the action's publication digest, stored with the copy's stream identity, sequence and
// stored time; (3) a keep's live copy of the same message, or a forward's occurrence of its
// recorded id with a verified subject and forward digest and another stamp or none, stored on that
// copy with its keep deadline; (4) with the scan's capture before the action's deadline, the
// canonical send decision for the delivery mode that the action recorded, whose first application
// selects the answer; (5) the old-record end. It refuses without the move's evidence, and refuses a
// binding of another action. A forward that settles on another writer's copy records the scan's
// capture time as its verified duplicate observation.
func DecideMoveSend(in MoveInput, record SendRecord, ev MoveSendEvidence) (MoveDecision, error) {
	if err := checkMove(in); err != nil {
		return MoveDecision{}, err
	}
	digest, err := actionDigest(record, ev.Binding)
	if err != nil {
		return MoveDecision{}, err
	}
	decided := func(d MoveDecision) (MoveDecision, error) {
		d.ActivationID, d.Digest = in.ActivationID, digest
		return d, nil
	}
	onOther := func(copy StoredCopy) (MoveDecision, error) {
		d := MoveDecision{Stored: &copy}
		if record.Action.Kind == ActionForward {
			d.DuplicateAt = in.Scan.CapturedAt
		}
		return decided(d)
	}
	if b := ev.Binding; b != nil {
		if b.Kind == BindingRefused {
			return decided(MoveDecision{Refused: b.Answer})
		}
		return onOther(*b.Copy)
	}
	switch own, other := actionCopies(*record.Action, digest, ev.Copies); {
	case own != nil:
		return decided(MoveDecision{Stored: &StoredCopy{StreamID: own.StreamID, Sequence: own.Sequence, StoredAt: own.StoredAt}})
	case other != nil:
		return onOther(*other)
	}
	if in.Scan.CapturedAt.Before(LegacyActionDeadline(record.CreatedAt)) {
		return decided(MoveDecision{Canonical: record.Action.Mode})
	}
	return decided(MoveDecision{Lost: true})
}

// DecideMoveControl is a move's decision for an open CONTROL record: a close by its start claim,
// failed, never executed with no won start claim and effect-unknown with one. It refuses without the
// move's evidence and for a record with its real result or a close.
func DecideMoveControl(in MoveInput, record ControlRecord) (MoveDecision, error) {
	if err := checkMove(in); err != nil {
		return MoveDecision{}, err
	}
	if record.State == ControlDone || record.ClosedBy != "" || record.State == ControlNeverExecuted {
		return MoveDecision{}, fmt.Errorf("%w: the CONTROL record is %s", ErrRecordState, record.State)
	}
	return MoveDecision{ActivationID: in.ActivationID, Close: controlClose(record)}, nil
}

func controlClose(record ControlRecord) ControlState {
	if record.StartedAt.IsZero() {
		return ControlNeverExecuted
	}
	return ControlEffectUnknown
}

// SelectCanonical is case 4's first application: the canonical send decision for the record's
// caller and mode on the new lease, whose holder is holder (nil for none), by the rule of
// DecideSendAdmission. A daemon or connected_only send is delivered with a live holder, and
// otherwise refused session_stopped, unclaimed or holder_lapsed; an operator's send that names no
// source session is stored with a live holder, and otherwise refused no_source_session; any other
// send is stored.
func SelectCanonical(record SendRecord, mode SendMode, holder *HolderSnapshot) SelectedAnswer {
	return selectAnswer(record.SenderKind, record.Unaddressed(), mode, holder)
}

// MoveApply is one application of a move's SEND decision: the decision, the new lease's holder at
// this application, on which case 4's first application selects, and for a counted legacy-form
// forward the leader read of fwd.<generation>.
type MoveApply struct {
	Decision MoveDecision
	Holder   *HolderSnapshot
	Forward  *ForwardRead
}

// ApplyMoveSend applies a move's decision to its SEND record after the commit, by the move, the
// minute pass or a same-id retry. An open action takes the decision once, case 4's first application
// selecting the answer for the delivery mode that the decision carries from the action and
// converting a positive selection to a canonical accepting record with its selected answer and
// holder; a counted legacy-form forward goes through its forward batch, which raises the barrier to
// the decision's duplicate observation. A record that is no longer open, converted or settled,
// changes nothing (nil), and a decision of another action refuses with ErrInvalidRequest.
func ApplyMoveSend(key string, read Entry, apply MoveApply) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	if !openAction(record) {
		return nil, nil
	}
	digest, err := RecordDigest(record)
	if err != nil {
		return nil, err
	}
	if apply.Decision.Digest != digest.String() {
		return nil, fmt.Errorf("%w: the decision is of the action %s, not of %s", ErrInvalidRequest, apply.Decision.Digest, digest)
	}
	next := record
	switch d := apply.Decision; {
	case d.Canonical != "":
		if err := leaseHolder(apply.Holder); err != nil {
			return nil, err
		}
		answer := SelectCanonical(record, d.Canonical, apply.Holder)
		next.State, next.Answer, next.Converted = SendAccepting, &answer, true
		if answer.Outcome == OutcomeRefused {
			next.State, next.Converted = SendRefused, false
		}
	case d.Stored != nil:
		next.State, next.Copy = SendStored, d.Stored
	case d.Refused != nil:
		next.State, next.Answer = SendRefused, d.Refused
	case d.Lost:
		next.endLost(LossOldRecord)
	default:
		return nil, fmt.Errorf("%w: the decision holds no SEND outcome", ErrRecordState)
	}
	var duplicateAt *time.Time
	if at := apply.Decision.DuplicateAt; !at.IsZero() {
		duplicateAt = &at
	}
	return terminalBatch(key, read.Revision, record, next, apply.Forward, duplicateAt)
}

// ApplyMoveControl applies a move's CONTROL close after the commit: the compare-and-set at the
// record's revision read to failed, never executed with no won start claim, and to effect-unknown
// when a start claim won, with the move's activation id. A closed or done record changes nothing
// (nil).
func ApplyMoveControl(key string, read Entry, decision MoveDecision) (*Batch, error) {
	if decision.Close == "" {
		return nil, fmt.Errorf("%w: no CONTROL close", ErrRecordState)
	}
	record, err := readControl(key, read)
	if err != nil {
		return nil, err
	}
	if record.ClosedBy != "" || record.State == ControlDone || record.State == ControlNeverExecuted {
		return nil, nil
	}
	record.State, record.ClosedBy = controlClose(record), decision.ActivationID
	batch, err := controlUpdate(key, read.Revision, record, WriteControlClose)
	return &batch, err
}

// MoveDecision is the decision that a move records, with its import and bound to its activation
// id, for one open legacy action: exactly one of a stored settlement on its named copy, a refusal,
// case 4's canonical send decision with the delivery mode that the action recorded, whose first
// application selects the answer on the new lease, the old-record end, or a CONTROL close. A SEND's
// decision names its action by Digest, the action's publication digest. DuplicateAt is when the
// move's scan verified another writer's copy of a forward's id, on a stored settlement alone.
type MoveDecision struct {
	ActivationID string
	Digest       string
	DuplicateAt  time.Time
	Stored       *StoredCopy
	Refused      *SelectedAnswer
	Canonical    SendMode
	Lost         bool
	Close        ControlState
}

type moveDecisionWire struct {
	ActivationID *string     `json:"activation_id,omitzero"`
	Digest       *string     `json:"digest,omitzero"`
	DuplicateAt  *string     `json:"duplicate_at,omitzero"`
	Stored       *copyWire   `json:"stored,omitzero"`
	Refused      *answerWire `json:"refused,omitzero"`
	Canonical    *string     `json:"canonical,omitzero"`
	Lost         *bool       `json:"lost,omitzero"`
	Close        *string     `json:"close,omitzero"`
}

// EncodeMoveDecision encodes a move's decision. It refuses a decision that its strict decoder
// would refuse for the decision's own activation id.
func EncodeMoveDecision(decision MoveDecision) ([]byte, error) {
	wire := moveDecisionWire{ActivationID: new(decision.ActivationID), Digest: setText(decision.Digest), Stored: copyToWire(decision.Stored), Refused: answerToWire(decision.Refused)}
	if !decision.DuplicateAt.IsZero() {
		wire.DuplicateAt = new(formatFixedTime(decision.DuplicateAt))
	}
	if decision.Canonical != "" {
		wire.Canonical = new(string(decision.Canonical))
	}
	if decision.Lost {
		wire.Lost = new(true)
	}
	if decision.Close != "" {
		wire.Close = new(string(decision.Close))
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeMoveDecision(decision.ActivationID, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeMoveDecision strictly decodes a move's decision and refuses one that is not bound to
// activationID, the activation id of the move that applies it.
func DecodeMoveDecision(activationID string, data []byte) (MoveDecision, error) {
	var wire moveDecisionWire
	if err := decodeStrict(KindAdmission, "", data, &wire); err != nil {
		return MoveDecision{}, err
	}
	c := recordCheck{kind: KindAdmission}
	decision := MoveDecision{ActivationID: c.hex("activation_id", wire.ActivationID, 32)}
	if c.err == nil && decision.ActivationID != activationID {
		c.fail("the decision is bound to activation %q, not to this move's %q", decision.ActivationID, activationID)
	}
	outcomes := 0
	if wire.Stored != nil {
		outcomes++
		decision.Stored = copyFromWire(&c, "stored", *wire.Stored, keepOptional)
	}
	if wire.Refused != nil {
		outcomes++
		decision.Refused = answerFromWire(&c, "refused", *wire.Refused)
		if c.err == nil && !slices.Contains(bindingRefusals, decision.Refused.Reason) {
			c.fail("member \"refused\" is refused with %q, which no binding holds", decision.Refused.Reason)
		}
	}
	if wire.Canonical != nil {
		outcomes++
		decision.Canonical = SendMode(c.text("canonical", wire.Canonical))
		if decision.Canonical != ModeOrdinary && decision.Canonical != ModeConnectedOnly {
			c.fail("member \"canonical\" is %q, no delivery mode", decision.Canonical)
		}
	}
	if wire.Lost != nil {
		outcomes++
		decision.Lost = c.flag("lost", wire.Lost)
	}
	if wire.Close != nil {
		outcomes++
		decision.Close = ControlState(c.text("close", wire.Close))
		if decision.Close != ControlNeverExecuted && decision.Close != ControlEffectUnknown {
			c.fail("member \"close\" is %q, no move's close of a CONTROL", decision.Close)
		}
	}
	if outcomes != 1 {
		c.fail("the decision holds %d outcomes, not exactly one", outcomes)
	}
	if wire.Close == nil {
		decision.Digest = c.hex("digest", wire.Digest, 64)
	} else if wire.Digest != nil {
		c.fail("member \"digest\" is set on a CONTROL close")
	}
	if wire.DuplicateAt != nil {
		decision.DuplicateAt = c.time("duplicate_at", wire.DuplicateAt)
		if decision.Stored == nil {
			c.fail("member \"duplicate_at\" is set on a decision that settles on no copy")
		}
	}
	if c.err != nil {
		return MoveDecision{}, c.err
	}
	return decision, nil
}
