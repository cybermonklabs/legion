package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"strings"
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

// LegacyRoute is the evidence that a role still takes its old path, read before a legacy action's
// admission: the leader reads of the role's lease and of its CONTROL head.
type LegacyRoute struct {
	Lease LeaseRead
	Head  HeadRead
}

func (r LegacyRoute) guard(key, role string) (KeyOp, error) {
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return KeyOp{}, err
	}
	leaseKey, err := LeaseKey(info.Generation, role)
	if err != nil {
		return KeyOp{}, err
	}
	if r.Lease.Key != leaseKey {
		return KeyOp{}, fmt.Errorf("%w: the lease read %q is not %s", ErrInvalidRequest, r.Lease.Key, leaseKey)
	}
	held, err := r.Lease.Record()
	switch {
	case err != nil:
		return KeyOp{}, err
	case held.State == RecordActive && held.Lease.Undecided == nil:
		return KeyOp{}, ErrRoleLeased
	case held.State != RecordAbsent:
		return KeyOp{}, ErrConflictingPreparation
	case !r.Head.Found:
		return headOp(info.Generation, role, ControlHead{}, r.Head)
	case r.Head.Head.Closed != "":
		return KeyOp{}, fmt.Errorf("%w: activation %s holds its head", ErrConflictingPreparation, r.Head.Head.Closed)
	}
	return headOp(info.Generation, role, r.Head.Head, r.Head)
}

// AdmitLegacyAction records a legacy action before its execution: the create-if-absent at key of an
// accepting record of the listener-action path with its action, the send's delivery mode and its
// creation time. A forward's creation batch also writes the leader-read fwd.<generation> at its
// revision and freezes the id form: before the switch the legacy form, with the outstanding count
// raised by one; after it the prefixed form.
//
// The batch writes the role's open CONTROL head again, unchanged, at the revision read, so that a
// prepare and an admission cannot both land on one head: an action is in the listing of the move that
// decides it, or it is refused. It refuses a role that has a lease with ErrRoleLeased, and one that a
// move holds or an undecided mark closes, with a lease or without one, with ErrConflictingPreparation.
// Each such refusal, and a lost condition, records nothing, and the caller reads the route again.
func AdmitLegacyAction(key string, send LegacySend, route LegacyRoute, forward *ForwardRead) (SendRecord, Batch, error) {
	record := send.Send.newRecord(SendAccepting)
	record.Path = PathAction
	record.Action = &LegacyAction{Kind: send.Kind, Target: send.Target, Envelope: string(send.Send.Envelope), MessageID: send.MessageID, Mode: send.Mode, Holder: send.Holder}
	guard, err := route.guard(key, record.Role)
	if err != nil {
		return SendRecord{}, Batch{}, err
	}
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
	return record, NewBatch(LeaseBucket, kinds, slices.Concat([]KeyOp{CreateOp(key, value)}, extra, []KeyOp{guard})...), nil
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
// its execution retries under the suffixed id. preempted is the message id that another message took,
// the MsgID of the execution that met it. Where the action has another id by now, a second helper
// recorded its suffix first: the batch is nil, and the record returned names the id to retry under.
func RecordPreemption(key string, read Entry, preempted, nonce string) (SendRecord, *Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return SendRecord{}, nil, err
	}
	if !openAction(record) || record.Action.Kind != ActionForward {
		return SendRecord{}, nil, fmt.Errorf("%w: only an open forward is pre-empted", ErrRecordState)
	}
	if actionMsgID(*record.Action) != preempted {
		return record, nil, nil
	}
	record.Action.NonceSuffix = nonce
	batch, err := sendUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, &batch, err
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
// that the act writes, passes a limit of the stream or the server. Turn is the position of the
// execution's own acknowledged turn, and Read the last position that the read of the binding and the
// copies reached. The turn lies on the stream of both, so a read that ends before it can miss what an
// earlier execution stored.
type ExecutionEvidence struct {
	Binding   *FenceBinding
	Copies    []EvidenceCopy
	Published bool
	Holder    *HolderSnapshot
	TooLarge  bool
	Turn      StreamPosition
	Read      StreamPosition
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
// too, too_large; otherwise the act publishes. Both rest on what the evidence does not hold, so they
// need its read to reach the turn on the turn's stream, and answer ErrReadBehind otherwise: a copy or a
// binding that an earlier execution stored would make them a second delivery, or a refusal of a message
// that was delivered. A step from a binding or a copy that was found needs no more of the read.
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
	if ev.Turn.Sequence == 0 || !isStreamID(ev.Turn.StreamID) || ev.Read.StreamID != ev.Turn.StreamID || ev.Read.Sequence < ev.Turn.Sequence {
		return ActDecision{}, fmt.Errorf("%w: the evidence was read up to %+v, and the act's turn is at %+v", ErrReadBehind, ev.Read, ev.Turn)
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
		case other == nil && c.Stamp != digest && (forward && verified || !forward && c.SameMessage):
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

func (s ActionSettlement) storedOwn(r *SendRecord, copy EvidenceCopy) error {
	digest, err := actionDigest(*r, nil)
	if err != nil {
		return err
	}
	own, _ := actionCopies(*r.Action, digest, []EvidenceCopy{copy})
	if own == nil {
		return fmt.Errorf("%w: the copy at %d is not the action's own", ErrCopyUnverified, copy.Copy.Sequence)
	}
	return s.stored(r, *own)
}

// SettleOwnCopy settles an open legacy action stored on its own copy, with its selected answer and,
// for a keep, the wake-pending mark that RoleWake and ClearWake finish, in one write. The copy is
// the action's own only where its stamp is the action's publication digest and, for a forward, its
// subject and forward digest verify; any other refuses with ErrCopyUnverified. A counted
// legacy-form forward settles in one batch with its forward decrement and the barrier advanced to a
// verified duplicate observation. A record that is no longer open changes nothing (nil).
func SettleOwnCopy(key string, read Entry, copy EvidenceCopy, s ActionSettlement) (*Batch, error) {
	return settleAction(key, read, s, func(r *SendRecord) error { return s.storedOwn(r, copy) })
}

// SettleBinding settles an open legacy action from its binding, which names the action's
// publication digest: a repeat or foreign_duplicate binding stored on the named copy with its keep
// deadline, a refused binding refused with its answer, by the same batch rules as SettleOwnCopy. A
// refusal takes no wake and no selected answer of its own. A binding of another action refuses, and
// so does a counted legacy-form forward's binding to a copy with no time of its duplicate
// observation, since the copy is another writer's and the barrier must follow it.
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
		if openLegacyForward(*r) && (s.DuplicateAt == nil || s.DuplicateAt.IsZero()) {
			return fmt.Errorf("%w: the %s binding of a counted forward has no time of its duplicate observation", ErrInvalidRequest, binding.Kind)
		}
		return s.stored(r, *binding.Copy)
	})
}

// ApplyExecutionResult is what one execution's result does to its action. A stored result settles
// it on its own copy by the rule of SettleOwnCopy, once the copy names the action's target and
// message id: its publication digest is the stamp, and a forward needs DigestOK. The time of the
// forward's own duplicate raises the barrier as another writer's does. A bound result
// settles it from the binding that the execution met or wrote, so a refusal that the
// execution selected, too_large among them, is recorded with its answer and no copy. Not sent, a
// refusal at the server, an uncaptured subject, no responders and a write refused for its turn
// condition change nothing (nil).
func ApplyExecutionResult(key string, read Entry, result ExecutionResult, s ActionSettlement) (*Batch, error) {
	switch {
	case result.Outcome == ExecutionBound && result.Binding != nil:
		return SettleBinding(key, read, *result.Binding, s)
	case result.Outcome == ExecutionStored && result.Copy != nil:
		c := *result.Copy
		if result.DuplicateAt != nil {
			s.DuplicateAt = result.DuplicateAt
		}
		return settleAction(key, read, s, func(r *SendRecord) error {
			if c.Subject != r.Action.Target || c.MsgID != actionMsgID(*r.Action) {
				return fmt.Errorf("%w: the copy at %d has another target or id than the action", ErrCopyUnverified, c.Sequence)
			}
			return s.storedOwn(r, EvidenceCopy{Copy: StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, Stamp: c.Digest.String(), SubjectOK: true, DigestOK: result.DigestOK})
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

// FenceRead is a writer's read of a role's fence subject F(R): the subject that it read, the last
// sequence (0 when empty), and the message at that sequence with its server-stored time.
type FenceRead struct {
	Subject  string
	Sequence uint64
	Message  *RoleTurn
	StoredAt time.Time
}

// TurnDecision is the turn decision: whether to write, and the subject sequence the write expects.
type TurnDecision struct {
	Admit              bool
	ExpectLastSequence uint64
}

func (r FenceRead) live(now time.Time) bool {
	m := r.Message
	return m != nil && m.Kind == TurnTake && now.Before(m.EndsAt(r.StoredAt))
}

func (r FenceRead) marked() bool {
	return r.Message != nil && (r.Message.Kind == TurnCommit || r.Message.Kind == TurnUnknown)
}

// admits applies the rules for the message on the fence: the turn is refused over a live turn, one not
// released whose stored time plus its duration is after now, over a commit mark, which shows that a lease
// was lost, and over an unknown mark, which says that nobody can tell.
func (r FenceRead) admits(now time.Time) TurnDecision {
	if r.live(now) || r.marked() {
		return TurnDecision{}
	}
	return TurnDecision{Admit: true, ExpectLastSequence: r.Sequence}
}

func (r OldPathRead) precedes(upTo uint64) bool { return upTo == 0 || upTo >= r.Closing.reflects() }

// DecideTurn admits an old-path writer's turn at the fence sequence read only while the old path is open,
// when the message on the fence is neither a live turn nor a mark, and when the lease of the fence's role
// in the stamp's generation, read after all of them, is confirmed absent. A lease that was not read, that
// is another role's or another generation's, or that states an older position than the closing key's read
// admits nothing, like an Activating, an Active or an undecided one. The rule is a progress rule: the
// stream's sequence condition keeps a stale write out. A role that it refuses can still get the one turn of
// DecideEndingTurn.
func DecideTurn(path OldPathRead, read FenceRead, lease LeaseRead, now time.Time) TurnDecision {
	key, err := keyOf(KindLease, lease.Key)
	if err != nil || read.Subject != roleFenceSubject+key.Role {
		return TurnDecision{}
	}
	if at := DecideOldPath(path); at.Closed || at.Generation != key.Generation {
		return TurnDecision{}
	}
	upTo := lease.UpTo
	if lease.Found {
		upTo = lease.Entry.UpTo
	}
	if held, err := lease.Record(); err != nil || held.State != RecordAbsent || !path.precedes(upTo) {
		return TurnDecision{}
	}
	return read.admits(now)
}

func leaseFilter(role string) string { return "lease.*." + role }

// BeforeStampFilters are the filters of the listing that DecideTurnBeforeStamp takes: the closing key, the
// generation stamp, and the lease of role in every generation.
func BeforeStampFilters(role string) []string {
	return []string{RebuiltClosedKey, StampKey, leaseFilter(role)}
}

// DecideTurnBeforeStamp is DecideTurn for a lease bucket that no generation has stamped, where a writer
// knows no generation to read the lease of. keys, listed after the fence was read, takes the place of
// that lease and of the old path's two keys: it must be whole for BeforeStampFilters of the fence's role
// and hold no entry. The closing key, a stamp, a lease or the delete marker of any of them shows that a
// generation existed, so it admits nothing, and the writer goes by DecideTurn.
func DecideTurnBeforeStamp(read FenceRead, keys Listing, now time.Time) TurnDecision {
	role, ok := strings.CutPrefix(read.Subject, roleFenceSubject)
	if !ok || keys.whole(BeforeStampFilters(role)...) != nil || len(keys.Entries) > 0 {
		return TurnDecision{}
	}
	return read.admits(now)
}

// LastHour is how long before the notification stream drops a kept message the old path may still end it
// for a role that nobody can decide.
const LastHour = time.Hour

// EndingRead is what the listener's sweep reads before a turn that only ends a kept message: the two keys
// of the old path, the whole read of F(R), and then Leases, the listing of the role's lease in every
// generation (EndingFilters). Kept is the message, with the end of its own window as KeepUntil, Lane its
// lane's cursor, and Age the stream's maximum age, which takes the message from the stream.
type EndingRead struct {
	Path   OldPathRead
	Fence  FenceLog
	Leases Listing
	Kept   StoredCopy
	Lane   LaneCursor
	Age    time.Duration
}

// EndingFilters are the filters of the listing that DecideEndingTurn takes.
func EndingFilters(role string) []string { return []string{leaseFilter(role)} }

// DecideEndingTurn admits the one turn that a role gets where DecideTurn refuses it, so that no message
// leaves the stream unreported. The turn ends a kept message that still waits by its lane's cursor, with
// its one exact notice, no delivery and no change of a holder:
//
//   - A role with an Active lease, also under an undecided mark, or with a commit mark anywhere on F(R) gets
//     none, since its canonical copy carries the message.
//   - A role whose unknown mark still stands, or that an undecided mark alone closes, gets it in the
//     message's LastHour in the stream.
//   - Any other role gets it on a closed old path once the message's own window has passed.
//
// The marks are read from the whole of F(R): the recovery that opens the generation stores a fence of its
// own above them. Neither that recovery's guard nor an Activating value that a backup brought back stops
// the turn on a closed path. While the stamp does not serve, the leases are not all copied yet, so the
// role's lease in each generation counts. Evidence that is incomplete, older than the closing key's read
// or of another stream admits nothing.
func DecideEndingTurn(read EndingRead, now time.Time) TurnDecision {
	log, kept := read.Fence, read.Kept
	if log.check(log.Role) != nil || read.Leases.whole(EndingFilters(log.Role)...) != nil || !read.Path.precedes(read.Leases.LastSequence) {
		return TurnDecision{}
	}
	if kept.StreamID != log.StreamID || read.Lane.StreamID != log.StreamID || read.Lane.Claimed || read.Lane.Passed >= kept.Sequence ||
		kept.StoredAt.IsZero() || kept.KeepUntil.IsZero() || read.Age <= 0 {
		return TurnDecision{}
	}
	path := DecideOldPath(read.Path)
	leases, err := leasesOnOldPath(read.Leases, log.Role, read.Path, path)
	if err != nil {
		return TurnDecision{}
	}
	due := kept.KeepUntil
	switch marks := log.standing(); {
	case marks.commit != nil || leases.active:
		return TurnDecision{}
	case marks.unknown != nil || leases.undecided:
		due = kept.StoredAt.Add(read.Age - LastHour)
	case !path.Closed:
		return TurnDecision{}
	}
	last := log.Last()
	if now.Before(due) || last.live(now) || !path.Closed && leases.activating {
		return TurnDecision{}
	}
	return TurnDecision{Admit: true, ExpectLastSequence: last.Sequence}
}

type oldPathLeases struct{ active, undecided, activating bool }

func leasesOnOldPath(leases Listing, role string, read OldPathRead, path OldPath) (oldPathLeases, error) {
	var out oldPathLeases
	stamp, err := DecodeStamp(StampKey, read.Stamp.Entry.Value)
	serves := err == nil && path.Generation != 0 && stamp.State == GenerationServing
	for _, e := range leases.Entries {
		key, err := ParseKey(e.Key)
		if err != nil {
			return oldPathLeases{}, err
		}
		if e.Deleted || key.Kind != KindLease || key.Role != role || serves && key.Generation != path.Generation {
			continue
		}
		lease, err := DecodeLease(e.Key, e.Value)
		if err != nil {
			return oldPathLeases{}, err
		}
		out.active = out.active || lease.Active != nil
		out.undecided = out.undecided || lease.Undecided != nil
		out.activating = out.activating || lease.Activating != nil
	}
	return out, nil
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
// refused over a commit mark and over an unknown one. A recovery's needs its own guard or an Active lease,
// and lies over anything, a mark that a lost lease left among it.
func DecideFence(read FenceRead, lease *Lease, activationID string, by FenceWriter) TurnDecision {
	if lease == nil {
		return TurnDecision{}
	}
	held := lease.Activating
	own := held != nil && held.ActivationID == activationID
	switch by {
	case FenceMove:
		if !own || held.Phase == PhaseGuard || read.marked() {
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
// lanes and both agent-subject forms is complete through Upper, the captured upper position, and its
// capture time, without which every decision refuses. A move's Upper lies on the stream of its own
// acknowledged fence, at or above it, since a scan of an earlier attempt misses what the old path
// wrote in between. A recovery states its position as the Boundary of its lanes.
type MoveScan struct {
	Complete   bool
	CapturedAt time.Time
	Upper      StreamPosition
}

func (s MoveScan) covers(q *Quiesced) error {
	switch fence := q.FenceAck; {
	case s.CapturedAt.IsZero():
		return fmt.Errorf("%w: the scan has no capture time", ErrIncompleteEvidence)
	case !s.Complete:
		return fmt.Errorf("%w: the scan's coverage is not complete", ErrIncompleteEvidence)
	case s.Upper.StreamID != fence.StreamID || s.Upper.Sequence < fence.Sequence:
		return fmt.Errorf("%w: the scan up to %d of stream %q does not reach the move's own fence at %d of %s", ErrIncompleteEvidence, s.Upper.Sequence, s.Upper.StreamID, fence.Sequence, fence.StreamID)
	}
	return nil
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
	if in.Scan.CapturedAt.IsZero() {
		return fmt.Errorf("%w: it lacks the scan's capture time", ErrMoveRefused)
	}
	if in.Recovery != nil {
		return in.Recovery.check(in.ActivationID, in.Scan)
	}
	switch {
	case in.ActivationID != in.Activating.ActivationID:
		return fmt.Errorf("%w: it lacks the move's own activation id", ErrMoveRefused)
	case in.Activating.Phase != PhaseQuiesced:
		return fmt.Errorf("%w: it lacks a quiesced move", ErrMoveRefused)
	}
	if err := checkQuiesced(in.Activating.Quiesced); err != nil {
		return fmt.Errorf("%w: %w", ErrMoveRefused, err)
	}
	if err := in.Scan.covers(in.Activating.Quiesced); err != nil {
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
// binding of another action and one without the copy or the answer that its kind names. A forward
// whose binding or scan shows another writer's copy records the scan's capture time as its verified
// duplicate observation, also where it settles on its own copy.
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
	observed := func(copy StoredCopy) (MoveDecision, error) {
		d := MoveDecision{Stored: &copy}
		if record.Action.Kind == ActionForward {
			d.DuplicateAt = in.Scan.CapturedAt
		}
		return decided(d)
	}
	if b := ev.Binding; b != nil {
		if _, err := EncodeFenceBinding(*b); err != nil {
			return MoveDecision{}, fmt.Errorf("%w: %w", ErrMoveRefused, err)
		}
		if b.Kind == BindingRefused {
			return decided(MoveDecision{Refused: b.Answer})
		}
		return observed(*b.Copy)
	}
	own, other := actionCopies(*record.Action, digest, ev.Copies)
	if own != nil {
		copy := StoredCopy{StreamID: own.StreamID, Sequence: own.Sequence, StoredAt: own.StoredAt}
		if other != nil {
			return observed(copy)
		}
		return decided(MoveDecision{Stored: &copy})
	}
	if other != nil {
		return observed(*other)
	}
	if in.Scan.CapturedAt.Before(LegacyActionDeadline(record.CreatedAt)) {
		return decided(MoveDecision{Canonical: record.Action.Mode})
	}
	return decided(MoveDecision{Lost: true})
}

// DecideMoveControl is a move's decision for an open CONTROL record: a close by its start claim,
// failed, never executed with no won start claim and effect-unknown with one. It refuses without the
// move's evidence and for a record that is not open: one with its real result or a close, and one that
// is effect-unknown already, which is frozen without the move.
func DecideMoveControl(in MoveInput, record ControlRecord) (MoveDecision, error) {
	if err := checkMove(in); err != nil {
		return MoveDecision{}, err
	}
	if !openLegacyAction(AdmissionRecord{Control: &record}) {
		return MoveDecision{}, fmt.Errorf("%w: the CONTROL record is %s", ErrRecordState, record.State)
	}
	return MoveDecision{ActivationID: in.ActivationID, Digest: controlAdmissionDigest(record), Close: controlClose(record)}, nil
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

func moveStageKey(actionKey, role string) (string, uint64, error) {
	info, err := keyOf(KindAdmission, actionKey)
	if err != nil {
		return "", 0, err
	}
	key, err := FormatKey(KeyInfo{Kind: KindMoveDecision, Generation: info.Generation, Role: role, IDHash: info.IDHash})
	return key, info.Generation, err
}

func checkDecisionOf(record AdmissionRecord, d MoveDecision) error {
	if (d.Close != "") != (record.Control != nil) {
		return fmt.Errorf("%w: the decision is of another kind of action", ErrInvalidRequest)
	}
	if record.Control != nil {
		if digest := controlAdmissionDigest(*record.Control); d.Digest != digest {
			return fmt.Errorf("%w: the decision is of the CONTROL %s, not of %s", ErrInvalidRequest, d.Digest, digest)
		}
		return nil
	}
	send := *record.Send
	digest, err := RecordDigest(send)
	switch {
	case err != nil:
		return err
	case send.Action == nil:
		return fmt.Errorf("%w: the send %s is no legacy action", ErrInvalidRequest, send.PublicationID)
	case d.Digest != digest.String():
		return fmt.Errorf("%w: the decision is of the action %s, not of %s", ErrInvalidRequest, d.Digest, digest)
	case d.Canonical != "" && d.Canonical != send.Action.Mode:
		return fmt.Errorf("%w: the decision states the delivery mode %s, and the action records %s", ErrInvalidRequest, d.Canonical, send.Action.Mode)
	case send.Action.Kind == ActionForward && send.Action.IDForm == ForwardIDLegacy && d.Stored != nil && !d.Stored.KeepUntil.IsZero() && d.DuplicateAt.IsZero():
		return fmt.Errorf("%w: the counted forward settles on another writer's copy at %d with no time of that observation", ErrInvalidRequest, d.Stored.Sequence)
	}
	return nil
}

// MoveStage is what the staging of one decision reads: the role's lease, quiesced under ActivationID,
// the admission record of the open action, and the action's stage key.
type MoveStage struct {
	Lease        RoleRecord
	ActivationID string
	Action       Entry
	Stage        KeyRead
}

// StageMoveDecision stores a move's decision for one open legacy action before the commit, at
// kdec.<generation>.<role>.<id-hash> with the id-hash of the action's own key. The batch writes the
// move's quiesced lease again at the revision read, so no stage lands under another move or after an
// abort, and the action's record at its revision, so a decision of an earlier action under a purged and
// reused id never lands. The first decision that an activation stages stands: a later one writes
// nothing (nil), whatever it says, so that a crash between the stage and the application cannot change
// the outcome. The stage of an activation that never committed is replaced at its revision. It refuses
// an action that is not open or not of the lease's role and generation, a decision of another
// activation or action, and one that settles a counted forward on another writer's copy without the
// time of that observation.
func StageMoveDecision(in MoveStage, decision MoveDecision) (*Batch, error) {
	switch in.Lease.State {
	case RecordQuiesced:
	case RecordPrepared:
		return nil, ErrNotQuiesced
	default:
		return nil, ErrActivationMismatch
	}
	guard, err := importLeaseGuard(in.Lease, in.ActivationID)
	if err != nil {
		return nil, err
	}
	record, err := readAdmission(in.Action.Key, in.Action)
	if err != nil {
		return nil, err
	}
	role := in.Lease.Lease.Role
	key, generation, err := moveStageKey(in.Action.Key, role)
	switch {
	case err != nil:
		return nil, err
	case generation != in.Lease.Lease.Generation || record.Send != nil && record.Send.Role != role || record.Control != nil && record.Control.Role != role:
		return nil, fmt.Errorf("%w: %s is no action of role %s in generation %d", ErrInvalidRequest, in.Action.Key, role, in.Lease.Lease.Generation)
	case in.Stage.Found && in.Stage.Entry.Key != key:
		return nil, fmt.Errorf("%w: the stage read %s is not %s", ErrInvalidRequest, in.Stage.Entry.Key, key)
	}
	held, staged := in.Stage.value()
	if staged {
		first, err := DecodeMoveDecision(key, held)
		if err != nil || first.ActivationID == in.ActivationID {
			return nil, err
		}
	}
	if !openLegacyAction(record) {
		return nil, fmt.Errorf("%w: %s is no longer open", ErrRecordState, in.Action.Key)
	}
	if decision.ActivationID != in.ActivationID {
		return nil, fmt.Errorf("%w: the decision is of activation %s, not of %s", ErrInvalidRequest, decision.ActivationID, in.ActivationID)
	}
	if err := checkDecisionOf(record, decision); err != nil {
		return nil, err
	}
	value, err := EncodeMoveDecision(key, decision)
	if err != nil {
		return nil, err
	}
	op := CreateOp(key, value)
	if staged {
		op = UpdateOp(key, value, in.Stage.Entry.Revision)
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteMoveImport}, op, guard, UpdateOp(in.Action.Key, in.Action.Value, in.Action.Revision))
	return &batch, nil
}

// MoveApply is one application of a staged decision: the read of the role's lease, the action's stage
// key, the SnapshotHolder of that lease, on which case 4's first application selects, and
// for a counted legacy-form forward the leader read of fwd.<generation>.
type MoveApply struct {
	Lease   RoleRecord
	Stage   KeyRead
	Holder  *HolderSnapshot
	Forward *ForwardRead
}

func (a MoveApply) consume(key, role string) (*MoveDecision, []KeyOp, error) {
	value, staged := a.Stage.value()
	if !staged {
		return nil, nil, nil
	}
	stage, generation, err := moveStageKey(key, role)
	if err != nil {
		return nil, nil, err
	}
	if a.Stage.Entry.Key != stage {
		return nil, nil, fmt.Errorf("%w: the stage read %s is not %s", ErrInvalidRequest, a.Stage.Entry.Key, stage)
	}
	decision, err := DecodeMoveDecision(stage, value)
	if err != nil || !a.Lease.Commits(decision.ActivationID) {
		return nil, nil, err
	}
	if held := a.Lease.Lease; held.Role != role || held.Generation != generation {
		return nil, nil, fmt.Errorf("%w: the lease of %s in generation %d is not that of %s", ErrInvalidRequest, held.Role, held.Generation, key)
	}
	guard, err := importLeaseGuard(a.Lease, decision.ActivationID)
	return &decision, []KeyOp{DeleteOp(stage, a.Stage.Entry.Revision), guard}, err
}

func consumeStage(applied *Batch, consumed []KeyOp) *Batch {
	batch := Batch{}
	if applied != nil {
		batch = *applied
	}
	batch = NewBatch(LeaseBucket, append(batch.Kinds, WriteImportCompletion), append(batch.Ops, consumed...)...)
	return &batch
}

// ApplyMoveSend applies the staged decision of a SEND after the commit, by the move, the minute pass
// or a same-id retry. The batch that writes the outcome also deletes the stage at its revision and
// writes the committed lease again at the revision read, so one application lands and a repeat finds
// nothing to apply. An open action takes the decision, case 4's first application selecting the answer
// for the delivery mode that the action records and converting a positive selection to a canonical
// accepting record with its selected answer and holder; a counted legacy-form forward goes through its
// forward batch, which raises the barrier to the decision's duplicate observation. For a record that
// is no longer open, converted or settled, the batch deletes the stage and writes that record again as
// read, so a read from before the id was reused takes no stage from the open action. With no stage, or
// one whose activation the lease does not commit, it writes nothing (nil).
func ApplyMoveSend(key string, read Entry, apply MoveApply) (*Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	decision, consumed, err := apply.consume(key, record.Role)
	if err != nil || decision == nil {
		return nil, err
	}
	if err := checkDecisionOf(AdmissionRecord{Send: &record}, *decision); err != nil {
		return nil, err
	}
	if !openAction(record) {
		return consumeStage(nil, append(consumed, UpdateOp(key, read.Value, read.Revision))), nil
	}
	if active := apply.Lease.Lease.Active; decision.Canonical != "" && !holds(*active, apply.Holder) {
		return nil, fmt.Errorf("%w: the application names the holder %+v, and the committed lease holds %+v at %+v", ErrInvalidRequest, apply.Holder, active.Holder, active.Pair)
	}
	applied, err := applyMoveSend(key, read.Revision, record, *decision, apply.Holder, apply.Forward)
	if err != nil {
		return nil, err
	}
	return consumeStage(applied, consumed), nil
}

func holds(a Active, holder *HolderSnapshot) bool {
	if a.Holder == nil || holder == nil {
		return a.Holder == nil && holder == nil
	}
	return *holder == *SnapshotHolder(a, holder.State)
}

func applyMoveSend(key string, revision uint64, record SendRecord, d MoveDecision, holder *HolderSnapshot, forward *ForwardRead) (*Batch, error) {
	if err := checkDecisionOf(AdmissionRecord{Send: &record}, d); err != nil {
		return nil, err
	}
	next := record
	switch {
	case d.Canonical != "":
		if err := leaseHolder(holder); err != nil {
			return nil, err
		}
		answer := SelectCanonical(record, record.Action.Mode, holder)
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
	if !d.DuplicateAt.IsZero() {
		duplicateAt = &d.DuplicateAt
	}
	return terminalBatch(key, revision, record, next, forward, duplicateAt)
}

// ApplyMoveControl applies the staged close of a CONTROL after the commit, by the rule of
// ApplyMoveSend: the compare-and-set at the record's revision read to failed, never executed with no
// won start claim, and to effect-unknown when a start claim won, with the move's activation id. For a
// record that is closed, done or effect-unknown already, the batch deletes the stage and writes the
// record again as read. A same-id retry that superseded the close has no stage, so no repeat closes it.
func ApplyMoveControl(key string, read Entry, apply MoveApply) (*Batch, error) {
	record, err := readControl(key, read)
	if err != nil {
		return nil, err
	}
	decision, consumed, err := apply.consume(key, record.Role)
	if err != nil || decision == nil {
		return nil, err
	}
	action := AdmissionRecord{Control: &record}
	if err := checkDecisionOf(action, *decision); err != nil {
		return nil, err
	}
	if !openLegacyAction(action) {
		return consumeStage(nil, append(consumed, UpdateOp(key, read.Value, read.Revision))), nil
	}
	record.State, record.ClosedBy = controlClose(record), decision.ActivationID
	applied, err := controlUpdate(key, read.Revision, record, WriteControlClose)
	if err != nil {
		return nil, err
	}
	return consumeStage(&applied, consumed), nil
}

const controlAdmissionTag = "envoy-role-control-admission-v1"

func controlAdmissionDigest(r ControlRecord) string {
	d := newKeyDigest(controlAdmissionTag)
	for _, text := range []string{r.ID, r.Role, string(r.Owner.Kind), r.Owner.Identity, r.Owner.Session, r.Digest, r.AttemptID} {
		d.text(text)
	}
	for _, project := range r.Scope {
		d.text(project)
	}
	return d.hexSum()
}

// MoveDecision is the decision that a move stages before its commit, bound to its activation id, for
// one open legacy action: exactly one of a stored settlement on its named copy, a refusal,
// case 4's canonical send decision with the delivery mode that the action recorded, whose first
// application selects the answer on the new lease, the old-record end, or a CONTROL close. Digest
// names the action: a SEND's publication digest, and for a CONTROL close a digest over the id, role,
// owner, scope, command digest and attempt id that the record binds. DuplicateAt is when the move's
// scan verified another writer's copy of a forward's id, on a stored settlement alone.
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

// EncodeMoveDecision encodes the decision staged at key. It refuses a decision that its strict decoder
// would refuse.
func EncodeMoveDecision(key string, decision MoveDecision) ([]byte, error) {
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
	if _, err := DecodeMoveDecision(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeMoveDecision strictly decodes the decision staged at key. Which activation it is of, and
// whether it fits the action, StageMoveDecision and the applications check.
func DecodeMoveDecision(key string, data []byte) (MoveDecision, error) {
	if _, err := keyOf(KindMoveDecision, key); err != nil {
		return MoveDecision{}, err
	}
	var wire moveDecisionWire
	if err := decodeStrict(KindMoveDecision, key, data, &wire); err != nil {
		return MoveDecision{}, err
	}
	c := recordCheck{kind: KindMoveDecision, key: key}
	decision := MoveDecision{ActivationID: c.hex("activation_id", wire.ActivationID, 32), Digest: c.hex("digest", wire.Digest, 64)}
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
