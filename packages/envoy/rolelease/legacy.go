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
// listener whose projects hold the record's project.
func CheckCompletion(completer VerifiedCaller, record SendRecord) error {
	if completer.Kind != CallerListener || !slices.Contains(completer.Projects, record.Project) {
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
	a := record.Action
	return &ExecutorAction{Target: a.Target, Envelope: []byte(a.Envelope), MsgID: actionMsgID(*a), Holder: a.Holder, Mode: a.Mode, Deadline: deadline}, nil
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
// that the evidence read or, once Published, the act's publish met, and the holder facts that it
// observed (nil for no holder).
type ExecutionEvidence struct {
	Binding   *FenceBinding
	Copies    []EvidenceCopy
	Published bool
	Holder    *HolderSnapshot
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
// the observed holder, with no mode input: a connected_only or daemon send with no live holder
// makes a refused binding, session_stopped, unclaimed or holder_lapsed; otherwise the act
// publishes.
func DecideAct(record SendRecord, digest string, ev ExecutionEvidence) (ActDecision, error) {
	if !openAction(record) {
		return ActDecision{}, fmt.Errorf("%w: the record is no open legacy action", ErrRecordState)
	}
	if b := ev.Binding; b != nil {
		if b.Digest != digest {
			return ActDecision{}, fmt.Errorf("%w: the binding names digest %s", ErrRecordState, b.Digest)
		}
		return ActDecision{Step: ActSettle, Binding: b}, nil
	}
	forward := record.Action.Kind == ActionForward
	for _, c := range ev.Copies {
		if c.Stamp == digest && (!forward || c.SubjectOK && c.DigestOK) {
			return ActDecision{Step: ActOwnCopy, Copy: &c.Copy}, nil
		}
	}
	for _, c := range ev.Copies {
		switch {
		case forward && c.SubjectOK && c.DigestOK:
			return bindCopy(BindingForeignDuplicate, digest, c.Copy), nil
		case !forward && c.SameMessage:
			return bindCopy(BindingRepeat, digest, c.Copy), nil
		}
	}
	if forward && slices.ContainsFunc(ev.Copies, func(c EvidenceCopy) bool { return !c.SubjectOK || !c.DigestOK }) {
		return ActDecision{Step: ActPreempt}, nil
	}
	if ev.Published {
		return ActDecision{}, fmt.Errorf("%w: the publish met no copy that settles or pre-empts the action", ErrRecordState)
	}
	if refusal := holderRefusal(record.SenderKind, record.Action.Mode, ev.Holder); refusal != nil {
		binding := FenceBinding{Digest: digest, Kind: BindingRefused, Answer: refusal}
		if _, err := EncodeFenceBinding(binding); err != nil {
			return ActDecision{}, err
		}
		return ActDecision{Step: ActBind, Binding: &binding}, nil
	}
	return ActDecision{Step: ActPublish}, nil
}

func bindCopy(kind BindingKind, digest string, c StoredCopy) ActDecision {
	return ActDecision{Step: ActBind, Binding: &FenceBinding{Digest: digest, Kind: kind, Copy: &c}}
}

// SettleOwnCopy settles an open legacy action stored on its own copy. A
// counted legacy-form forward settles in one batch with its forward decrement and the barrier
// advanced to a verified duplicate observation. A record that is no longer open changes nothing
// (nil).
func SettleOwnCopy(key string, read Entry, copy StoredCopy, forward *ForwardRead, duplicateAt *time.Time) (*Batch, error) {
	return settleAction(key, read, forward, duplicateAt, func(r *SendRecord) {
		r.State, r.Copy = SendStored, &copy
	})
}

// SettleBinding settles an open legacy action from its binding: a repeat or foreign_duplicate
// binding stored on the named copy with its keep deadline, a refused binding refused with its
// answer, by the same batch rules as SettleOwnCopy.
func SettleBinding(key string, read Entry, binding FenceBinding, forward *ForwardRead, duplicateAt *time.Time) (*Batch, error) {
	if _, err := EncodeFenceBinding(binding); err != nil {
		return nil, err
	}
	return settleAction(key, read, forward, duplicateAt, func(r *SendRecord) {
		if binding.Kind == BindingRefused {
			r.State, r.Answer = SendRefused, binding.Answer
			return
		}
		bound := *binding.Copy
		r.State, r.Copy = SendStored, &bound
	})
}

// ApplyExecutionResult is what one execution's result does to its action: a stored result settles it
// on its own copy; not sent, a refusal at the server, an uncaptured subject, no responders and a
// write refused for its turn condition change nothing (nil).
func ApplyExecutionResult(key string, read Entry, result ExecutionResult, forward *ForwardRead) (*Batch, error) {
	if result.Outcome != ExecutionStored || result.Copy == nil {
		return nil, nil
	}
	return SettleOwnCopy(key, read, StoredCopy{StreamID: result.Copy.StreamID, Sequence: result.Copy.Sequence, StoredAt: result.Copy.StoredAt}, forward, nil)
}

func settleAction(key string, read Entry, forward *ForwardRead, duplicateAt *time.Time, settle func(*SendRecord)) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	if !openAction(record) {
		return nil, nil
	}
	next := record
	settle(&next)
	return terminalBatch(key, read.Revision, record, next, forward, duplicateAt)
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

// DecideTurn admits a turn at the fence sequence read only when the message there is not a live
// turn, one not released whose stored time plus its duration is after now, and the lease, read
// after the fence, is neither Activating nor Active (nil when absent). A move's fence is admitted
// over a live turn. The rule is a progress rule: the stream's sequence condition keeps a stale
// write out.
func DecideTurn(read FenceRead, lease *Lease, fence bool, now time.Time) TurnDecision {
	refused := TurnDecision{}
	switch {
	case fence:
	case lease != nil && (lease.Activating != nil || lease.Active != nil):
		return refused
	case read.Message != nil && read.Message.Kind == TurnTake && now.Before(read.Message.EndsAt(read.StoredAt)):
		return refused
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

// MoveInput is the input of a move's decisions: the activation id that a decision binds, the move's
// quiesced Activating lease, which holds its fence's acknowledgement and its one kind of quiesced
// evidence, and the scan.
type MoveInput struct {
	ActivationID string
	Activating   Activating
	Scan         MoveScan
}

func checkMove(in MoveInput) error {
	q := in.Activating.Quiesced
	var missing string
	switch {
	case in.ActivationID != in.Activating.ActivationID:
		missing = "the move's own activation id"
	case in.Activating.Phase != PhaseQuiesced || q == nil:
		missing = "a quiesced move"
	case q.FenceAck.Sequence == 0:
		missing = "the fence's acknowledgement"
	case !in.Scan.Complete:
		missing = "the scan's complete coverage"
	case q.ListenerDrain != nil:
		return nil
	case q.NoWriter == nil:
		missing = "either kind of quiesced evidence"
	case q.NoWriter.LegacyRoleRoute:
		missing = "legacyRoleRoute false"
	case !q.NoWriter.RoundsCertified:
		missing = "a claim snapshot after both CONTROL-cutoff termination rounds"
	default:
		return nil
	}
	return fmt.Errorf("%w: it lacks %s", ErrMoveRefused, missing)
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
// selects the answer; (5) the old-record end. It refuses without the move's evidence.
func DecideMoveSend(in MoveInput, record SendRecord, digest string, ev MoveSendEvidence) (MoveDecision, error) {
	if err := checkMove(in); err != nil {
		return MoveDecision{}, err
	}
	if !openAction(record) {
		return MoveDecision{}, fmt.Errorf("%w: the record is no open legacy action", ErrRecordState)
	}
	decided := func(d MoveDecision) (MoveDecision, error) {
		d.ActivationID = in.ActivationID
		return d, nil
	}
	if b := ev.Binding; b != nil {
		if b.Kind == BindingRefused {
			return decided(MoveDecision{Refused: b.Answer})
		}
		bound := *b.Copy
		return decided(MoveDecision{Stored: &bound})
	}
	forward := record.Action.Kind == ActionForward
	for _, c := range ev.Copies {
		if c.Stamp == digest && (!forward || c.SubjectOK && c.DigestOK) {
			own := StoredCopy{StreamID: c.Copy.StreamID, Sequence: c.Copy.Sequence, StoredAt: c.Copy.StoredAt}
			return decided(MoveDecision{Stored: &own})
		}
	}
	for _, c := range ev.Copies {
		if (forward && c.SubjectOK && c.DigestOK) || (!forward && c.SameMessage) {
			return decided(MoveDecision{Stored: &c.Copy})
		}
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
// caller and mode on the new lease, whose holder is holder (nil for none). A connected_only or
// daemon send is delivered with a live holder, and otherwise refused unclaimed, session_stopped or
// holder_lapsed; any other send takes the canonical answer, stored.
func SelectCanonical(record SendRecord, mode SendMode, holder *HolderSnapshot) SelectedAnswer {
	if refusal := holderRefusal(record.SenderKind, mode, holder); refusal != nil {
		return *refusal
	}
	if record.SenderKind == CallerDaemon || mode == ModeConnectedOnly {
		return SelectedAnswer{Outcome: OutcomeDelivered, Holder: holder}
	}
	return SelectedAnswer{Outcome: OutcomeStored}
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
// holder; a counted legacy-form forward goes through its forward batch. A record that is no longer
// open, converted or settled, changes nothing (nil).
func ApplyMoveSend(key string, read Entry, apply MoveApply) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	if !openAction(record) {
		return nil, nil
	}
	next := record
	switch d := apply.Decision; {
	case d.Canonical != "":
		answer := SelectCanonical(record, d.Canonical, apply.Holder)
		next.State, next.Answer = SendAccepting, &answer
		if answer.Outcome == OutcomeRefused {
			next.State = SendRefused
		}
	case d.Stored != nil:
		next.State, next.Copy = SendStored, d.Stored
	case d.Refused != nil:
		next.State, next.Answer = SendRefused, d.Refused
	case d.Lost:
		next.State, next.Answer = SendEnded, &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonLost}
	default:
		return nil, fmt.Errorf("%w: the decision holds no SEND outcome", ErrRecordState)
	}
	return terminalBatch(key, read.Revision, record, next, apply.Forward, nil)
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
