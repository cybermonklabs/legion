package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	s3MailboxStream = "0123456789abcdef0123456789abcdef"
	s3LaneStream    = "abcdefabcdefabcdefabcdefabcdefab"
	s3Origin        = "envoy.roles.v1.send.session.ses_02sender"
	s3WakeSubject   = "notifications.legion.wake"
	s3Target        = "notifications.role.INFRA.reviewer"
	s3Gen           = uint64(3)
	s3Envelope      = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
	s3StoreTimeout  = 30 * time.Second
)

var (
	errS3Crash = errors.New("the process crashed here")
	s3Mailbox  = func() string {
		subject, err := native.RoleMailboxSubject(recProject, "reviewer")
		if err != nil {
			panic(err)
		}
		return subject
	}()
	s3Listener = rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: "listener-1", Projects: []string{recProject}}
)

func ctlID(n int) string  { return fmt.Sprintf("ctl-%d", n) }
func s3ID(n int) string   { return rolelease.ControlKeyHash(ctlID(n)) }
func ctlKey(n int) string { return rolelease.AdmissionKey(s3Gen, s3ID(n)) }
func s3Hex(n int) string  { return fmt.Sprintf("%032x", n) }
func s3Key(n int) string  { return s3KeyOf(s3Send(fmt.Sprintf("pub-%d", n))) }

func s3KeyOf(send rolelease.CanonicalSend) string {
	if send.Caller == nil {
		return rolelease.AdmissionKey(s3Gen, rolelease.ImportedKeyHash(send.PublicationID))
	}
	return rolelease.AdmissionKey(s3Gen, rolelease.SendKeyHash(*send.Caller, send.PublicationID))
}

func s3Caller() *rolelease.SendingCaller {
	return &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender}
}

func s3Send(pub string) rolelease.CanonicalSend {
	return rolelease.CanonicalSend{
		PublicationID: pub, OriginSubject: s3Origin, StatedSender: recSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Caller: s3Caller(), Role: recRole, Project: recProject, Envelope: []byte(s3Envelope), CreatedAt: time.Now().UTC(),
	}
}

func s3Legacy(pub string, kind rolelease.ActionKind) rolelease.LegacySend {
	return rolelease.LegacySend{
		Send: s3Send(pub), Mode: rolelease.ModeOrdinary, Kind: kind, Target: s3Target, Holder: recHolder(),
		MessageID: "legacy-" + pub, Prefixed: "role-forward:" + recDigest,
	}
}

func s3Retry() rolelease.SendRetry {
	return rolelease.SendRetry{Projects: []string{recProject}}
}

type laneAnswer struct {
	outcome rolelease.ExecutionOutcome
	lose    bool
}

type laneExecutor struct {
	mu     sync.Mutex
	lane   *leasetest.Mailbox
	script []laneAnswer
	always rolelease.ExecutionOutcome
	calls  []rolelease.ExecutorAction
}

func (e *laneExecutor) Execute(ctx context.Context, action rolelease.ExecutorAction) (rolelease.ExecutionResult, error) {
	e.mu.Lock()
	e.calls = append(e.calls, action)
	answer := laneAnswer{outcome: e.always}
	if len(e.script) > 0 {
		answer, e.script = e.script[0], e.script[1:]
	}
	e.mu.Unlock()
	if !time.Now().Before(action.Deadline) {
		return rolelease.ExecutionResult{Outcome: rolelease.ExecutionNotSent}, nil
	}
	if answer.outcome != rolelease.ExecutionStored && !answer.lose {
		return rolelease.ExecutionResult{Outcome: answer.outcome}, nil
	}
	if answer.lose {
		e.lane.LoseNextAnswer()
	}
	p := rolelease.NewPublish(rolelease.WriteSendCopy, action.Target, action.MsgID, native.Headers{{Name: native.HeaderPublicationDigest, Value: action.Digest.String()}}, action.Envelope)
	p.StopAt = action.Deadline
	published, err := e.lane.Publish(ctx, p)
	if err != nil {
		return rolelease.ExecutionResult{}, err
	}
	stored, err := e.lane.Get(ctx, published.Sequence)
	if err != nil {
		return rolelease.ExecutionResult{}, err
	}
	result := rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &stored, DigestOK: bytes.Equal(stored.Body, action.Envelope)}
	if published.Duplicate {
		result.DuplicateAt = new(time.Now().UTC())
	}
	return result, nil
}

func (e *laneExecutor) Calls() []rolelease.ExecutorAction {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

type s3Impl struct {
	decideAdmission  func(rolelease.SendAdmissionInput) (rolelease.SendAdmission, error)
	admitSend        func(rolelease.CanonicalSend, rolelease.SendLookup, rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
	sendCopy         func(rolelease.SendRecord, string, uint64) (rolelease.Publish, error)
	verifyCopy       func(rolelease.SendRecord, rolelease.Published, rolelease.MailboxCopy) (rolelease.StoredCopy, error)
	findCopy         func(rolelease.SendRecord, []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error)
	stepFour         func(*s3World, context.Context, string, rolelease.StoredCopy, string) (rolelease.SendCondition, error)
	roleWake         func(rolelease.SendRecord, string, []byte) (rolelease.Write, error)
	decidePass       func(rolelease.SendRecord, rolelease.RoleCopyRead, time.Time) (rolelease.PassDecision, error)
	endRecord        func(string, rolelease.Entry, rolelease.RoleCopyRead, time.Time) (rolelease.SendRecord, rolelease.Batch, error)
	answerRetry      func(string, rolelease.Entry, rolelease.SendRetry, time.Time) (rolelease.RetryDecision, error)
	sendAction       func(*s3World, context.Context, string, rolelease.LegacySend) error
	admitAction      func(string, rolelease.LegacySend, rolelease.LegacyRoute, *rolelease.ForwardRead) (rolelease.SendRecord, rolelease.Batch, error)
	admitControl     func(string, rolelease.ControlRequest, rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error)
	decideExecution  func(rolelease.SendRecord, rolelease.ExecutionContext) (*rolelease.ExecutorAction, error)
	applyResult      func(string, rolelease.Entry, rolelease.ExecutionResult, rolelease.ActionSettlement) (*rolelease.Batch, error)
	checkCompletion  func(rolelease.VerifiedCaller, rolelease.SendRecord) error
	decideAct        func(rolelease.SendRecord, rolelease.ExecutionEvidence) (rolelease.ActDecision, error)
	recordPreemption func(string, rolelease.Entry, string, string) (rolelease.SendRecord, *rolelease.Batch, error)
	settleBinding    func(string, rolelease.Entry, rolelease.FenceBinding, rolelease.ActionSettlement) (*rolelease.Batch, error)
	settleEvidence   func(string, rolelease.Entry, rolelease.EvidenceCopy, rolelease.ActionSettlement) (*rolelease.Batch, error)
	settleOwnCopy    func(string, rolelease.Entry, rolelease.StoredCopy, rolelease.ActionSettlement) (*rolelease.Batch, error)
	endAction        func(string, rolelease.Entry, rolelease.LeaseRead, rolelease.ActionRead, *rolelease.ForwardRead, time.Time) (*rolelease.Batch, error)
	discharge        func(string, rolelease.Entry, rolelease.LeaseRead, rolelease.MailboxCopy, rolelease.MailboxCopy) (*rolelease.Batch, error)
	owedNonce        func(string, rolelease.Entry, rolelease.LeaseRead, string) (*rolelease.Batch, error)
	settleDone       func(string, rolelease.Entry, rolelease.ActionDone, time.Time) (rolelease.SendRecord, rolelease.Batch, error)
	decideMoveSend   func(rolelease.MoveInput, rolelease.SendRecord, rolelease.MoveSendEvidence) (rolelease.MoveDecision, error)
	applyMoveSend    func(string, rolelease.Entry, rolelease.MoveApply) (*rolelease.Batch, error)
	decideMoveCtl    func(rolelease.MoveInput, rolelease.ControlRecord) (rolelease.MoveDecision, error)
	stageMove        s3StageFunc
	applyMoveCtl     func(string, rolelease.Entry, rolelease.MoveApply) (*rolelease.Batch, error)
	admitSuperseding func(string, rolelease.Entry, rolelease.ControlRequest, rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error)
	startControl     func(rolelease.ControlStart) (rolelease.Batch, error)
	recordMove       func(*s3World, context.Context, string, rolelease.MoveDecision) error
	purge            purgeFunc
	moveCopy         func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error)
	lookUp           func(context.Context, rolelease.Bucket, rolelease.RoleRecord, rolelease.SendIdentity) (rolelease.SendLookup, error)
	admitRefusal     func(rolelease.CanonicalSend, rolelease.SendLookup, *rolelease.LegacyRoute, rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
	uncapturedStore  func(*s3World, context.Context, string) (rolelease.SendCondition, error)
	copyOrigin       func(*s3World, rolelease.SendRecord) rolelease.SendRecord
	keyCaller        func(rolelease.SendAdmissionInput, rolelease.CanonicalSend) rolelease.SendAdmissionInput
	controlResult    func(rolelease.ControlResultInput) (rolelease.ControlResultDecision, error)
	netOut           func(*leasetest.Bucket, rolelease.Batch)
	recovery         rcImpl
}

func realS3() s3Impl {
	return s3Impl{
		decideAdmission: rolelease.DecideSendAdmission,
		admitSend:       rolelease.AdmitSend,
		sendCopy:        rolelease.SendCopy,
		verifyCopy:      rolelease.VerifyRoleCopy,
		findCopy:        rolelease.FindRoleCopy,
		stepFour:        s3IndexThenStored,
		roleWake: func(r rolelease.SendRecord, subject string, body []byte) (rolelease.Write, error) {
			return rolelease.RoleWake(r, subject, body)
		},
		decidePass:       rolelease.DecidePass,
		endRecord:        rolelease.EndRecord,
		answerRetry:      rolelease.AnswerSendRetry,
		sendAction:       s3AdmitThenExecute,
		admitAction:      rolelease.AdmitLegacyAction,
		admitControl:     rolelease.AdmitControl,
		decideExecution:  rolelease.DecideExecution,
		applyResult:      rolelease.ApplyExecutionResult,
		checkCompletion:  rolelease.CheckCompletion,
		decideAct:        rolelease.DecideAct,
		recordPreemption: rolelease.RecordPreemption,
		settleBinding:    rolelease.SettleBinding,
		settleEvidence:   rolelease.SettleOwnCopy,
		settleOwnCopy:    s3SettleOwn,
		endAction:        rolelease.EndAction,
		discharge:        nlDischarge,
		owedNonce:        rolelease.ReplaceOwedNonce,
		settleDone:       rolelease.SettleAction,
		decideMoveSend:   rolelease.DecideMoveSend,
		applyMoveSend:    rolelease.ApplyMoveSend,
		decideMoveCtl:    rolelease.DecideMoveControl,
		stageMove:        rolelease.StageMoveDecision,
		applyMoveCtl:     rolelease.ApplyMoveControl,
		admitSuperseding: rolelease.AdmitSupersedingControl,
		startControl:     rolelease.DecideControlStart,
		recordMove:       s3StageDecision,
		purge:            plainPurge,
		moveCopy:         rcMoveCopy,
		lookUp:           rolelease.LookUpSend,
		admitRefusal:     rolelease.AdmitRefusal,
		uncapturedStore:  s3StoreNothing,
		copyOrigin:       func(_ *s3World, r rolelease.SendRecord) rolelease.SendRecord { return r },
		keyCaller: func(in rolelease.SendAdmissionInput, _ rolelease.CanonicalSend) rolelease.SendAdmissionInput {
			return in
		},
		netOut:        func(*leasetest.Bucket, rolelease.Batch) {},
		controlResult: rolelease.DecideControlResult,
		recovery:      rcReal(),
	}
}

type s3World struct {
	journal       *leasetest.Journal
	leases        *leasetest.Bucket
	mailbox       *leasetest.Mailbox
	notes         *leasetest.Mailbox
	lane          *leasetest.Mailbox
	exec          *laneExecutor
	impl          s3Impl
	uncaptured    bool
	requestOrigin string
	mu            sync.Mutex
	ids           int
	faults        []string
	values        map[string][]string
}

func newS3World(impl s3Impl) *s3World {
	journal := leasetest.NewJournal()
	lane := leasetest.NewMailbox("LEGACY", s3LaneStream, nil)
	return &s3World{
		journal: journal,
		leases:  leasetest.NewBucket(rolelease.LeaseBucket, journal),
		mailbox: leasetest.NewMailbox("ENVOY_MAILBOXES", s3MailboxStream, journal),
		notes:   leasetest.NewMailbox("ENVOY_NOTIFICATIONS", "99999999999999999999999999999999", journal),
		lane:    lane,
		exec:    &laneExecutor{lane: lane, always: rolelease.ExecutionStored},
		impl:    impl,
		values:  map[string][]string{},
	}
}

func s3Bubble(impl s3Impl, run func(ctx context.Context, w *s3World) error) error {
	w := newS3World(impl)
	if err := run(context.Background(), w); err != nil {
		return err
	}
	if len(w.faults) > 0 {
		return fmt.Errorf("invariant broken: %v", w.faults)
	}
	return nil
}

func (w *s3World) nextID() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ids++
	return s3Hex(0x5000 + w.ids)
}

func (w *s3World) fault(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.faults = append(w.faults, fmt.Sprintf(format, args...))
}

func (w *s3World) apply(ctx context.Context, batch rolelease.Batch) error {
	_, err := w.leases.Apply(ctx, batch)
	if err == nil || errors.Is(err, rolelease.ErrAnswerLost) {
		w.mu.Lock()
		for _, op := range batch.Ops {
			w.values[op.Key] = append(w.values[op.Key], string(op.Value))
		}
		w.mu.Unlock()
		w.checkIndexFirst(ctx)
	}
	return err
}

func s3StoreNothing(*s3World, context.Context, string) (rolelease.SendCondition, error) {
	return rolelease.ConditionPending, nil
}

func (w *s3World) applyOptional(ctx context.Context, batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	return w.apply(ctx, *batch)
}

func (w *s3World) checkIndexFirst(ctx context.Context) {
	listing, err := w.leases.List(ctx, "adm.>")
	if err != nil {
		w.fault("%v", err)
		return
	}
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
		if err != nil || r.Send == nil || r.Send.Copy == nil || r.Send.State != rolelease.SendStored || (r.Send.Path == rolelease.PathAction && !r.Send.Converted) {
			continue
		}
		info, _ := rolelease.ParseKey(e.Key)
		index := rolelease.IndexKey(info.Generation, r.Send.Role, r.Send.Project, r.Send.Copy.Sequence)
		if got, ok := w.leases.Peek(index); !ok || got.Deleted {
			w.fault("%s is stored without its index key %s", e.Key, index)
		}
	}
}

func (w *s3World) admission(key string) (rolelease.AdmissionRecord, rolelease.Entry, error) {
	e, ok := w.leases.Peek(key)
	if !ok || e.Deleted {
		return rolelease.AdmissionRecord{}, rolelease.Entry{}, fmt.Errorf("%s holds no record", key)
	}
	r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
	return r, e, err
}

func (w *s3World) entry(key string) rolelease.Entry {
	entry, _ := w.leases.Peek(key)
	return entry
}

func (w *s3World) record(key string) (rolelease.SendRecord, rolelease.Entry, error) {
	r, e, err := w.admission(key)
	if err != nil {
		return rolelease.SendRecord{}, rolelease.Entry{}, err
	}
	if r.Send == nil {
		return rolelease.SendRecord{}, rolelease.Entry{}, fmt.Errorf("%s holds a CONTROL record", key)
	}
	return *r.Send, e, nil
}

func (w *s3World) copies(ctx context.Context) []rolelease.MailboxCopy {
	found, _ := w.mailbox.Copies(ctx, s3Mailbox, 0, 1<<20)
	return found
}

func (w *s3World) send(ctx context.Context, key string, send rolelease.CanonicalSend, stop string) (rolelease.SendCondition, error) {
	return w.sendSelected(ctx, s3NewIn(w.leases, key, send), send, s3Selected(), stop)
}

func (w *s3World) sendSelected(ctx context.Context, found rolelease.SendLookup, send rolelease.CanonicalSend, answer rolelease.SelectedAnswer, stop string) (rolelease.SendCondition, error) {
	_, batch, err := w.impl.admitSend(send, found, answer)
	if err != nil {
		return "", err
	}
	if err := w.apply(ctx, batch); err != nil {
		return "", err
	}
	if stop == "admitted" {
		return "", errS3Crash
	}
	return w.complete(ctx, found.Key, stop)
}

func (w *s3World) complete(ctx context.Context, key, stop string) (rolelease.SendCondition, error) {
	record, _, err := w.record(key)
	if err != nil || record.State != rolelease.SendAccepting {
		return "", err
	}
	found := w.copies(ctx)
	record = w.impl.copyOrigin(w, record)
	copy, ok, err := w.impl.findCopy(record, found)
	if err != nil {
		return "", err
	}
	if !ok {
		var last uint64
		if len(found) > 0 {
			last = found[len(found)-1].Sequence
		}
		publish, err := w.impl.sendCopy(record, s3MailboxStream, last)
		if err != nil {
			return "", err
		}
		if w.uncaptured {
			return w.impl.uncapturedStore(w, ctx, key)
		}
		published, err := w.mailbox.Publish(ctx, publish)
		switch {
		case errors.Is(err, rolelease.ErrStoreFull):
			return rolelease.ConditionMailboxFull, nil
		case errors.Is(err, rolelease.ErrCopyStopped):
			return rolelease.ConditionPending, nil
		case errors.Is(err, rolelease.ErrAnswerLost):
			return "", errS3Crash
		case err != nil:
			return "", err
		}
		stored, err := w.mailbox.Get(ctx, published.Sequence)
		if err != nil {
			return rolelease.ConditionPending, nil
		}
		if copy, err = w.impl.verifyCopy(record, published, stored); err != nil {
			return rolelease.ConditionPending, nil
		}
	}
	if stop == "copied" {
		return "", errS3Crash
	}
	return w.impl.stepFour(w, ctx, key, copy, stop)
}

func s3IndexThenStored(w *s3World, ctx context.Context, key string, copy rolelease.StoredCopy, stop string) (rolelease.SendCondition, error) {
	record, read, err := w.record(key)
	if err != nil {
		return "", err
	}
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return "", err
	}
	switch err := w.apply(ctx, index); {
	case errors.Is(err, rolelease.ErrStoreFull):
		return rolelease.ConditionLeaseStoreFull, nil
	case err != nil && !errors.Is(err, rolelease.ErrConditionFailed):
		return "", err
	}
	if stop == "indexed" {
		return "", errS3Crash
	}
	landed, _ := w.leases.Peek(index.Ops[0].Key)
	_, batch, err := rolelease.MarkStored(key, read, copy, landed, w.nextID())
	if err != nil {
		return "", err
	}
	if err := w.apply(ctx, batch); errors.Is(err, rolelease.ErrStoreFull) {
		return rolelease.ConditionLeaseStoreFull, nil
	} else if err != nil {
		return "", err
	}
	return "", nil
}

func (w *s3World) retry(ctx context.Context, key string, retry rolelease.SendRetry) (rolelease.RoleSendAnswer, error) {
	for range 10 {
		record, read, err := w.admission(key)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		if record.Send != nil && record.Send.Path == rolelease.PathAction {
			if _, err := w.execute(ctx, key, rolelease.CauseRetry, true); err != nil {
				return rolelease.RoleSendAnswer{}, err
			}
		}
		d, err := w.impl.answerRetry(key, read, retry, time.Now())
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		if d.Step == rolelease.RetryAnswer {
			return d.Answer, nil
		}
		if d.Step == rolelease.RetryPersistAnswer {
			switch err := w.applyOptional(ctx, d.Write); {
			case errors.Is(err, rolelease.ErrStoreFull):
				return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionLeaseStoreFull, LegacyRoleRoute: retry.LegacyRoleRoute})
			case err == nil, errors.Is(err, rolelease.ErrAnswerLost), errors.Is(err, rolelease.ErrConditionFailed):
				continue
			default:
				return rolelease.RoleSendAnswer{}, err
			}
		}
		cond, err := w.complete(ctx, key, "")
		if errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrRecordState) {
			continue
		}
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		retry.Waiting = cond
	}
	return rolelease.RoleSendAnswer{}, errors.New("the retry reached no answer")
}

func (w *s3World) pass(ctx context.Context, key string) error {
	record, read, err := w.record(key)
	if err != nil || record.State != rolelease.SendAccepting || (record.Path == rolelease.PathAction && !record.Converted) {
		return err
	}
	d, err := w.impl.decidePass(w.impl.copyOrigin(w, record), wholeRead(w.copies(ctx)), time.Now())
	if err != nil {
		return err
	}
	switch d.Step {
	case rolelease.PassComplete:
		_, err = w.impl.stepFour(w, ctx, key, d.Copy, "")
	case rolelease.PassStore:
		_, err = w.complete(ctx, key, "")
	case rolelease.PassEnd:
		var batch rolelease.Batch
		if _, batch, err = w.impl.endRecord(key, read, wholeRead(w.copies(ctx)), time.Now()); err == nil {
			err = w.apply(ctx, batch)
		}
	}
	return err
}

func (w *s3World) wake(ctx context.Context, key string, clear bool) error {
	record, read, err := w.record(key)
	if err != nil || !record.WakePending {
		return err
	}
	write, err := w.impl.roleWake(record, s3WakeSubject, nil)
	if err != nil {
		return err
	}
	publish, ok := write.(rolelease.Publish)
	if !ok {
		return errors.New("ENVOY_NOTIFICATIONS takes no atomic batch")
	}
	if _, err := w.notes.Publish(ctx, publish); err != nil {
		return err
	}
	if !clear {
		return nil
	}
	_, batch, err := rolelease.ClearWake(key, read)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *s3World) forwardRead(generation uint64) *rolelease.ForwardRead {
	key := rolelease.ForwardKey(generation)
	e, ok := w.leases.Peek(key)
	if !ok {
		return nil
	}
	read, err := rolelease.ReadForward(key, e)
	if err != nil {
		return nil
	}
	return &read
}

func (w *s3World) startForward(ctx context.Context, generation uint64) error {
	batch, err := rolelease.StartForward(generation, time.Now().UTC(), w.forwardRead(generation))
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func s3AdmitThenExecute(w *s3World, ctx context.Context, key string, send rolelease.LegacySend) error {
	_, batch, err := w.impl.admitAction(key, send, legacyRoute(w.leases, s3Gen), w.forwardRead(s3Gen))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	result, err := w.execute(ctx, key, rolelease.CauseCreation, true)
	if err != nil {
		return err
	}
	return w.deliver(ctx, key, result, s3Listener)
}

func (w *s3World) execute(ctx context.Context, key string, cause rolelease.ExecutionCause, route bool) (rolelease.ExecutionResult, error) {
	record, read, err := w.record(key)
	if err != nil {
		return rolelease.ExecutionResult{}, err
	}
	action, err := w.impl.decideExecution(record, rolelease.ExecutionContext{Cause: cause, Now: time.Now(), LegacyRoleRoute: route, StoreTimeout: s3StoreTimeout})
	if err != nil || action == nil {
		return rolelease.ExecutionResult{}, err
	}
	result, err := w.exec.Execute(ctx, *action)
	if errors.Is(err, rolelease.ErrAnswerLost) {
		if record.State == rolelease.SendAccepting {
			_, batch, err := rolelease.RecordUncertain(key, read)
			if err != nil {
				return rolelease.ExecutionResult{}, err
			}
			return rolelease.ExecutionResult{}, w.apply(ctx, batch)
		}
		return rolelease.ExecutionResult{}, nil
	}
	return result, err
}

func (w *s3World) deliver(ctx context.Context, key string, result rolelease.ExecutionResult, completer rolelease.VerifiedCaller) error {
	if result.Outcome == "" {
		return nil
	}
	record, read, err := w.record(key)
	if err != nil {
		return err
	}
	if err := w.impl.checkCompletion(completer, record); err != nil {
		return err
	}
	batch, err := w.impl.applyResult(key, read, result, w.settlement(record, s3DuplicateAt(result.Binding)))
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func s3Expect(cond bool, format string, args ...any) error {
	if cond {
		return nil
	}
	return fmt.Errorf(format, args...)
}

func s3Check(errs ...error) error { return errors.Join(errs...) }

func s3Selected() rolelease.SelectedAnswer {
	return rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
}

func (w *s3World) settlement(record rolelease.SendRecord, duplicateAt *time.Time) rolelease.ActionSettlement {
	s := rolelease.ActionSettlement{DuplicateAt: duplicateAt}
	if record.Action.Kind == rolelease.ActionKeep {
		s.WakeID = w.nextID()
	} else {
		s.Forward = w.forwardRead(s3Gen)
	}
	return s
}

func s3DuplicateAt(b *rolelease.FenceBinding) *time.Time {
	if b == nil || b.Copy == nil {
		return nil
	}
	return new(time.Now().UTC())
}

func s3Stored(w *s3World, key string) (rolelease.SendRecord, error) {
	record, _, err := w.record(key)
	if err != nil {
		return record, err
	}
	return record, s3Expect(record.State == rolelease.SendStored && record.Copy != nil, "%s is %s, not stored", key, record.State)
}

func s3Unavailable() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeUnavailable, RetryAfterMS: rolelease.PendingRetryAfterMS}
}

func s3StoredAnswer() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeStored}
}

func s3Lost() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonLost)}
}

func s3Answer(got, want rolelease.RoleSendAnswer) error {
	if got.Outcome != want.Outcome || got.Reason != want.Reason || got.RetryAfterMS != want.RetryAfterMS {
		return fmt.Errorf("answered %+v, want %+v", got, want)
	}
	if (got.Holder == nil) != (want.Holder == nil) || (got.Holder != nil && *got.Holder != *want.Holder) {
		return fmt.Errorf("answered holder %+v, want %+v", got.Holder, want.Holder)
	}
	return nil
}

func s3Landed(w *s3World) int { return len(w.journal.Landed()) }

func s3PassNoAccepting(rolelease.SendRecord, rolelease.RoleCopyRead, time.Time) (rolelease.PassDecision, error) {
	return rolelease.PassDecision{Step: rolelease.PassWait}, nil
}

func TestInterruptedSendCompletesFromItsRecord(t *testing.T) {
	real := realS3()
	oneCopy := func(w *s3World, key string) error {
		record, err := s3Stored(w, key)
		if err != nil {
			return err
		}
		stored := w.mailbox.Stored()
		return s3Check(
			s3Expect(len(stored) == 1, "the mailbox holds %d copies, want 1", len(stored)),
			s3Expect(len(stored) == 1 && record.Copy.Sequence == stored[0].Sequence && record.Copy.StoredAt.Equal(stored[0].StoredAt), "the record names %+v, the copy is %+v", record.Copy, stored),
		)
	}
	rows := []recRow[s3Impl]{
		{"crash-before-store", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the send ended with %v, want the crash", err)
				}
				synctest.Sleep(time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				return oneCopy(w, key)
			})
		}},
		{"crash-after-store", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "copied"); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the send ended with %v, want the crash", err)
				}
				synctest.Sleep(time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				return oneCopy(w, key)
			})
		}},
		{"copy-stored-at-hour-2", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
					return err
				}
				record, _, _ := w.record(key)
				synctest.Sleep(2 * time.Hour)
				copyAt := time.Now()
				publish, err := rolelease.SendCopy(record, s3MailboxStream, 0)
				if err != nil {
					return err
				}
				if _, err := w.mailbox.Publish(ctx, publish); err != nil {
					return err
				}
				synctest.Sleep(71*time.Hour + 30*time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				stored, err := s3Stored(w, key)
				if err != nil {
					return err
				}
				return s3Check(oneCopy(w, key), s3Expect(stored.Copy.StoredAt.Equal(copyAt), "the record holds stored time %s, want the copy's %s", stored.Copy.StoredAt, copyAt))
			})
		}},
		{"old-record-without-copy", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
					return err
				}
				synctest.Sleep(72*time.Hour + 30*time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				waiting, _, _ := w.record(key)
				synctest.Sleep(time.Hour)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				ended, _, _ := w.record(key)
				return s3Check(
					s3Expect(waiting.State == rolelease.SendAccepting, "between 72 and 73 hours the record is %s", waiting.State),
					s3Expect(ended.State == rolelease.SendEnded, "after 73 hours the record is %s, not ended", ended.State),
					s3Expect(len(w.mailbox.Stored()) == 0, "a late copy is stored"),
				)
			})
		}},
		{"atomic-duplicate", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				other, err := rolelease.SendCopy(rolelease.SendRecord{State: rolelease.SendAccepting, PublicationID: "pub-other", OriginSubject: s3Origin, StatedSender: recSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: s3Caller(), Role: recRole, Project: recProject, Path: rolelease.PathCanonical, Message: s3Envelope, CreatedAt: time.Now().UTC()}, s3MailboxStream, 0)
				if err != nil {
					return err
				}
				if _, err := w.mailbox.Publish(ctx, other); err != nil {
					return err
				}
				if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
					return err
				}
				w.mailbox.DuplicateOnce(1)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				afterWrong, _, _ := w.record(key)
				w.mailbox.DuplicateOnce(99)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				afterInFlight, _, _ := w.record(key)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				stored, err := s3Stored(w, key)
				if err != nil {
					return err
				}
				return s3Check(
					s3Expect(afterWrong.State == rolelease.SendAccepting, "a duplicate answer naming another publication's copy settled the record %s", afterWrong.State),
					s3Expect(afterInFlight.State == rolelease.SendAccepting, "an in-flight duplicate answer settled the record %s", afterInFlight.State),
					s3Expect(stored.Copy.Sequence == 2, "the record names sequence %d, want its own copy at 2", stored.Copy.Sequence),
				)
			})
		}},
		{"wake", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), ""); err != nil {
					return err
				}
				record, err := s3Stored(w, key)
				if err != nil {
					return err
				}
				if err := w.wake(ctx, key, false); err != nil {
					return err
				}
				if err := w.wake(ctx, key, true); err != nil {
					return err
				}
				cleared, _, _ := w.record(key)
				wakes := w.notes.Stored()
				return s3Check(
					s3Expect(record.WakePending && record.WakeID != "", "the stored transition set no wake mark"),
					s3Expect(len(wakes) == 1 && wakes[0].MsgID == record.WakeID && wakes[0].Subject == s3WakeSubject, "the wake stored %+v, want one message under %s", wakes, record.WakeID),
					s3Expect(!cleared.WakePending && cleared.WakeID == "", "the mark stayed after the wake landed"),
				)
			})
		}},
		{"NL1", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				w.leases.SetMaxBytes(1)
				err := w.impl.sendAction(w, ctx, s3Key(1), s3Legacy("pub-1", rolelease.ActionKeep))
				full := s3Check(s3Expect(errors.Is(err, rolelease.ErrStoreFull), "the refused action answered %v", err), s3Expect(len(w.exec.Calls()) == 0, "the executor ran %d acts before the action was durable", len(w.exec.Calls())))
				w.leases.SetMaxBytes(0)
				w.leases.LoseNextAnswer()
				err = w.impl.sendAction(w, ctx, s3Key(2), s3Legacy("pub-2", rolelease.ActionKeep))
				lost := s3Check(s3Expect(errors.Is(err, rolelease.ErrAnswerLost), "the unacknowledged action answered %v", err), s3Expect(len(w.exec.Calls()) == 0, "the executor ran before the action's acknowledgement"))
				only := s3Legacy("pub-3", rolelease.ActionKeep)
				only.Mode = rolelease.ModeConnectedOnly
				if err := w.impl.sendAction(w, ctx, s3Key(3), only); err != nil {
					return err
				}
				record, _, _ := w.record(s3Key(3))
				calls := w.exec.Calls()
				return s3Check(full, lost, s3Expect(record.Action.Mode == rolelease.ModeConnectedOnly, "the action persisted mode %q, want %q", record.Action.Mode, rolelease.ModeConnectedOnly),
					s3Expect(len(calls) == 1 && calls[0].Target == record.Action.Target && calls[0].MsgID == record.Action.MessageID && string(calls[0].Envelope) == record.Action.Envelope && calls[0].Holder.Session == record.Action.Holder.Session && calls[0].Mode == record.Action.Mode, "the act %+v is not the recorded action %+v", calls, record.Action))
			})
		}},
		{"NL2", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				w.exec.always = rolelease.ExecutionNoResponders
				if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
					return err
				}
				synctest.Sleep(time.Minute)
				if _, err := w.execute(ctx, key, rolelease.CausePass, true); err != nil {
					return err
				}
				calls := w.exec.Calls()
				return s3Expect(len(calls) == 2 && calls[1].Target == s3Target && calls[1].Holder.Session == recSession, "the re-execution went to %+v, not the recorded target and holder", calls)
			})
		}},
		{"NL3", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				w.exec.script = []laneAnswer{{lose: true}}
				if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
					return err
				}
				uncertain, _, _ := w.record(key)
				synctest.Sleep(time.Minute)
				result, err := w.execute(ctx, key, rolelease.CausePass, true)
				if err != nil {
					return err
				}
				if err := w.deliver(ctx, key, result, s3Listener); err != nil {
					return err
				}
				_, err = s3Stored(w, key)
				return s3Check(err, s3Expect(uncertain.State == rolelease.SendUncertain, "the lost answer left the record %s", uncertain.State), s3Expect(len(w.lane.Stored()) == 1, "the lane holds %d copies, want 1", len(w.lane.Stored())))
			})
		}},
		{"NL4", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				w.exec.always = rolelease.ExecutionNoResponders
				if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
					return err
				}
				w.exec.always = rolelease.ExecutionStored
				result, err := w.execute(ctx, key, rolelease.CauseCreation, true)
				if err != nil {
					return err
				}
				session := rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-9", Session: "ses_09other", Projects: []string{recProject}}
				refused := w.deliver(ctx, key, result, session)
				open, _, _ := w.record(key)
				if err := w.deliver(ctx, key, result, s3Listener); err != nil {
					return err
				}
				_, err = s3Stored(w, key)
				return s3Check(err, s3Expect(errors.Is(refused, rolelease.ErrCompletionRefused), "a session's completion answered %v", refused), s3Expect(open.State == rolelease.SendAccepting, "a session's completion moved the record to %s", open.State))
			})
		}},
		{"NL5", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
					return err
				}
				first, err := s3Stored(w, key)
				if err != nil {
					return err
				}
				late := rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &rolelease.MailboxCopy{StreamID: s3LaneStream, Sequence: 40, StoredAt: time.Now().UTC()}}
				if err := w.deliver(ctx, key, late, s3Listener); err != nil {
					return err
				}
				again, _, _ := w.record(key)
				return s3Check(s3Expect(*again.Copy == *first.Copy && again.Action.MessageID == first.Action.MessageID, "the duplicate completion changed %+v to %+v", first.Copy, again.Copy), s3Expect(len(w.lane.Stored()) == 1, "a second copy is stored"))
			})
		}},
		{"NL6", func(impl s3Impl) error { return s3NL6(impl) }},
		{"NL7", func(impl s3Impl) error { return s3NL7(impl) }},
	}
	faults := []recFault[s3Impl]{
		{"pass-skips-accepting", "crash-before-store", s3With(real, func(i *s3Impl) { i.decidePass = s3PassNoAccepting })},
		{"pass-skips-accepting", "crash-after-store", s3With(real, func(i *s3Impl) { i.decidePass = s3PassNoAccepting })},
		{"pass-stores-again-under-a-new-id", "crash-after-store", s3With(real, func(i *s3Impl) {
			i.findCopy = func(rolelease.SendRecord, []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error) {
				return rolelease.StoredCopy{}, false, nil
			}
			i.sendCopy = s3FreshCopyID(rolelease.SendCopy)
			i.verifyCopy = func(r rolelease.SendRecord, p rolelease.Published, c rolelease.MailboxCopy) (rolelease.StoredCopy, error) {
				return rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, nil
			}
		})},
		{"lost-without-the-mailbox-search", "copy-stored-at-hour-2", s3With(real, func(i *s3Impl) {
			i.decidePass = func(r rolelease.SendRecord, _ rolelease.RoleCopyRead, now time.Time) (rolelease.PassDecision, error) {
				return rolelease.DecidePass(r, wholeReadAt(nil, now), now)
			}
		})},
		{"duplicate-as-puback", "atomic-duplicate", s3With(real, func(i *s3Impl) {
			i.verifyCopy = func(_ rolelease.SendRecord, p rolelease.Published, _ rolelease.MailboxCopy) (rolelease.StoredCopy, error) {
				return rolelease.StoredCopy{StreamID: p.StreamID, Sequence: p.Sequence, StoredAt: p.StoredAt}, nil
			}
		})},
		{"wake-in-an-atomic-batch", "wake", s3With(real, func(i *s3Impl) {
			i.roleWake = func(r rolelease.SendRecord, subject string, body []byte) (rolelease.Write, error) {
				p, err := rolelease.RoleWake(r, subject, body)
				return rolelease.NewBatch("ENVOY_NOTIFICATIONS", []rolelease.WriteKind{p.Kind}), err
			}
		})},
		{"publish-before-the-action-is-durable", "NL1", s3With(real, func(i *s3Impl) {
			i.sendAction = func(w *s3World, ctx context.Context, key string, send rolelease.LegacySend) error {
				record, batch, err := w.impl.admitAction(key, send, legacyRoute(w.leases, s3Gen), w.forwardRead(s3Gen))
				if err != nil {
					return err
				}
				action, _ := rolelease.DecideExecution(record, rolelease.ExecutionContext{Cause: rolelease.CauseCreation, Now: time.Now(), LegacyRoleRoute: true})
				if _, err := w.exec.Execute(ctx, *action); err != nil {
					return err
				}
				return w.apply(ctx, batch)
			}
		})},
		{"re-resolve-the-target", "NL2", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil && c.Cause == rolelease.CausePass {
					a.Target, a.Holder = "notifications.role.INFRA.reviewer.other", &rolelease.HolderSnapshot{Session: "ses_03newer"}
				}
				return a, err
			}
		})},
		{"fresh-id-after-uncertainty", "NL3", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil && r.State == rolelease.SendUncertain {
					a.MsgID += "-again"
				}
				return a, err
			}
		})},
		{"completion-from-a-non-listener", "NL4", s3With(real, func(i *s3Impl) {
			i.checkCompletion = func(rolelease.VerifiedCaller, rolelease.SendRecord) error { return nil }
		})},
		{"duplicate-completion-changes-the-outcome", "NL5", s3With(real, func(i *s3Impl) {
			i.applyResult = func(key string, read rolelease.Entry, result rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyExecutionResult(key, read, result, s)
				if batch != nil || err != nil || result.Copy == nil {
					return batch, err
				}
				record, _ := rolelease.DecodeAdmissionRecord(key, read.Value)
				record.Send.Copy = &rolelease.StoredCopy{StreamID: result.Copy.StreamID, Sequence: result.Copy.Sequence, StoredAt: result.Copy.StoredAt}
				value, err := rolelease.EncodeAdmissionRecord(key, record)
				b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))
				return &b, err
			}
		})},
	}
	faults = append(faults, s3NL6Faults(real)...)
	faults = append(faults, s3NL7Faults(real)...)
	recRunRows(t, real, rows, faults)
	recRunRows(t, s2Real(), append([]recRow[s2Impl]{
		{"receipt-while-accepting", s3ReceiptWhileAccepting},
		{"old-record-lost-after-each-crash", s2OldRecordLostAfterEachCrash},
		{"old-record-behind-busy-slot", s2OldRecordBehindBusySlot},
		{"old-record-read-before-it-finished", s2StaleLossInstallsNothing},
		{"slot-beside-an-open-record", s2SlotWaitsForAnOpenRecord},
		{"later-loss-under-a-lost-slot", s2LaterLossUnderALostSlot},
		{"later-send-under-a-lost-slot", s2LaterSendUnderALostSlot},
		{"replaced-nonce-of-a-loss", s2ReplacedNonceStaysTheLosss},
		{"old-records-of-two-callers-with-one-id", s2TwoCallersLoseOneID},
	}, s2ICVRows()...), append([]recFault[s2Impl]{
		{"commit a receipt without moving an accepting record to stored", "receipt-while-accepting", s2Real().with(func(i *s2Impl) {
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				e.Record = nil
				return plainReceipt(read, req, e, scan)
			}
		})},
		{"send the lost notice while its record is open", "slot-beside-an-open-record", s2NoticeWhileOpen},
		{"take a later send's loss for the slot's", "later-loss-under-a-lost-slot", s2NameByIDAlone()},
		{"take a later send of the id for the slot's, whoever it states", "later-send-under-a-lost-slot", s2StartOn(func(_ *string, record *rolelease.SendRecord) { record.StatedSender = recSender })},
		{"take a later send of the id for the slot's, whatever its project", "later-send-under-a-lost-slot", s2StartOn(func(project *string, record *rolelease.SendRecord) { *project = record.Project })},
		{"replace the nonce of a loss in its slot alone", "replaced-nonce-of-a-loss", s2Real().with(func(i *s2Impl) {
			i.nonce = func(read rolelease.LeaseRead, project, nonce string, decided rolelease.DecidedRecord) (*rolelease.Batch, *rolelease.PendingSlot, error) {
				batch, slot, err := rolelease.ReplacePendingNonce(read, project, nonce, decided)
				if err != nil || batch == nil {
					return batch, slot, err
				}
				alone := rolelease.NewBatch(batch.Bucket, batch.Kinds[:1], batch.Ops[0])
				return &alone, slot, nil
			}
		})},
		{"end the record with no lost notice", "old-record-lost-after-each-crash", s2NoLoss},
		{"install the lost notice over a busy slot", "old-record-behind-busy-slot", s2LossOverBusySlot},
		{"keep the record open while the slot is busy", "old-record-behind-busy-slot", s2WaitForSlot},
		{"install a loss on the lease's revision alone", "old-record-read-before-it-finished", s2InstallByLeaseAlone},
		{"take another caller's loss of the id for this one's", "old-records-of-two-callers-with-one-id", s2LossByPublicationID},
	}, s2ICVFaults()...))
}

func s3ReceiptWhileAccepting(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "copied")
		if err != nil {
			return err
		}
		d, err := w.receipt(ctx, w.req(m), true)
		if err != nil || d.Outcome != rolelease.ReceiptCommitted {
			return fmt.Errorf("the receipt while the record is accepting answers %q %v", d.Outcome, err)
		}
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
		synctest.Sleep(rolelease.OldRecordAge + time.Hour)
		record, read, err := w.record(m.key)
		if err != nil {
			return err
		}
		if record.State == rolelease.SendAccepting {
			pass, err := rolelease.DecidePass(record, wholeRead(w.subjectCopies(ctx, w.mailbox, s2Subject(recProject))), time.Now())
			if err != nil {
				return err
			}
			if pass.Step == rolelease.PassEnd {
				_, batch, err := rolelease.EndRecord(m.key, read, wholeRead(w.subjectCopies(ctx, w.mailbox, s2Subject(recProject))), time.Now())
				if err != nil {
					return err
				}
				if err := w.apply(ctx, &batch); err != nil {
					return err
				}
			}
		}
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(w.recordState(m) == rolelease.SendSettled, "past the copy's retention the read message's record is %s, not settled", w.recordState(m)),
			s2NoNotice(w, m),
		)
	})
}

func s3With(base s3Impl, change func(*s3Impl)) s3Impl {
	change(&base)
	return base
}

func s3FreshCopyID(send func(rolelease.SendRecord, string, uint64) (rolelease.Publish, error)) func(rolelease.SendRecord, string, uint64) (rolelease.Publish, error) {
	var n int
	var mu sync.Mutex
	return func(r rolelease.SendRecord, stream string, pred uint64) (rolelease.Publish, error) {
		p, err := send(r, stream, pred)
		mu.Lock()
		n++
		p.MsgID = fmt.Sprintf("%s-%d", p.MsgID, n)
		mu.Unlock()
		return p, err
	}
}

func s3ListenerFree(activation string, fence uint64) rolelease.Activating {
	return rolelease.Activating{
		ActivationID: activation, Deadline: rolelease.RecordTime(time.Now().Add(30 * time.Second).UTC()), Mover: rolelease.MoverFirstUse, Phase: rolelease.PhaseQuiesced,
		Quiesced: &rolelease.Quiesced{Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, FenceAck: rolelease.StreamPosition{StreamID: recStream, Sequence: fence}, NoWriter: &rolelease.NoWriter{RoundsCertified: true}},
	}
}

func s3NL6(impl s3Impl) error {
	runs := []struct {
		name string
		run  func(ctx context.Context, w *s3World) error
	}{
		{"reordered-completion", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionNotSent
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			w.exec.always = rolelease.ExecutionStored
			first := rolelease.ExecutionResult{Outcome: rolelease.ExecutionNotSent}
			second, err := w.execute(ctx, key, rolelease.CauseCreation, true)
			if err != nil {
				return err
			}
			if err := w.deliver(ctx, key, second, s3Listener); err != nil {
				return err
			}
			if err := w.deliver(ctx, key, first, s3Listener); err != nil {
				return err
			}
			_, err = s3Stored(w, key)
			return s3Check(err, s3Expect(len(w.lane.Stored()) == 1, "the lane holds %d copies", len(w.lane.Stored())))
		}},
		{"turn-refused", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionTurnRefused
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			record, _, _ := w.record(key)
			return s3Expect(record.State == rolelease.SendAccepting, "a turn refusal moved the record to %s", record.State)
		}},
		{"window", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.startForward(ctx, s3Gen); err != nil {
				return err
			}
			w.exec.always = rolelease.ExecutionNoResponders
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionForward)); err != nil {
				return err
			}
			landed := s3Landed(w)
			var errs []error
			for range 3 {
				synctest.Sleep(time.Minute)
				result, err := w.execute(ctx, key, rolelease.CausePass, true)
				if err != nil {
					return err
				}
				if err := w.deliver(ctx, key, result, s3Listener); err != nil {
					return err
				}
			}
			answer, err := w.retry(ctx, key, s3Retry())
			if err != nil {
				return err
			}
			open, _, _ := w.record(key)
			fwd := w.forwardRead(s3Gen)
			errs = append(errs, s3Answer(answer, s3Unavailable()),
				s3Expect(open.State == rolelease.SendAccepting && s3Landed(w) == landed, "no responders changed the record to %s or wrote %d writes", open.State, s3Landed(w)-landed),
				s3Expect(fwd.Record.Outstanding == 1, "the outstanding count is %d, want 1", fwd.Record.Outstanding))
			if err := s3Check(w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}), w.applyStaged(ctx, key, nil)); err != nil {
				return err
			}
			if err := w.pass(ctx, key); err != nil {
				return err
			}
			_, err = s3Stored(w, key)
			return s3Check(append(errs, err, s3Expect(len(w.mailbox.Stored()) == 1, "the converted send stored %d canonical copies", len(w.mailbox.Stored())))...)
		}},
		{"uncaptured-subject", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionUncaptured
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			open, _, _ := w.record(key)
			w.exec.always = rolelease.ExecutionStored
			synctest.Sleep(time.Minute)
			result, err := w.execute(ctx, key, rolelease.CausePass, true)
			if err != nil {
				return err
			}
			if err := w.deliver(ctx, key, result, s3Listener); err != nil {
				return err
			}
			_, err = s3Stored(w, key)
			return s3Check(err, s3Expect(open.State == rolelease.SendAccepting, "the uncaptured subject moved the record to %s", open.State))
		}},
		{"refused-binding", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionNoResponders
			legacy := s3Legacy("pub-1", rolelease.ActionKeep)
			legacy.Mode = rolelease.ModeConnectedOnly
			if err := w.impl.sendAction(w, ctx, key, legacy); err != nil {
				return err
			}
			record, read, _ := w.record(key)
			stopped := &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: rolelease.HolderStopped}
			act, err := w.impl.decideAct(record, s3PastTurn(rolelease.ExecutionEvidence{Holder: stopped}))
			if err != nil {
				return err
			}
			if act.Step != rolelease.ActBind || act.Binding == nil {
				return fmt.Errorf("the act decided %+v, want a refused binding", act)
			}
			batch, err := w.impl.settleBinding(key, read, *act.Binding, rolelease.ActionSettlement{})
			if err != nil {
				return err
			}
			if err := w.applyOptional(ctx, batch); err != nil {
				return err
			}
			if err := w.deliver(ctx, key, rolelease.ExecutionResult{Outcome: rolelease.ExecutionNotSent}, s3Listener); err != nil {
				return err
			}
			refused, _, _ := w.record(key)
			return s3Expect(refused.State == rolelease.SendRefused && refused.Answer.Reason == rolelease.ReasonSessionStopped, "the binding left the record %s %+v", refused.State, refused.Answer)
		}},
		{"late-result", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionNoResponders
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			synctest.Sleep(time.Minute)
			w.exec.always = rolelease.ExecutionStored
			early, err := w.execute(ctx, key, rolelease.CausePass, true)
			if err != nil {
				return err
			}
			w.exec.always = rolelease.ExecutionNoResponders
			for range 2 {
				synctest.Sleep(time.Minute)
				later, err := w.execute(ctx, key, rolelease.CausePass, true)
				if err != nil {
					return err
				}
				if err := w.deliver(ctx, key, later, s3Listener); err != nil {
					return err
				}
			}
			if err := w.deliver(ctx, key, early, s3Listener); err != nil {
				return err
			}
			_, err = s3Stored(w, key)
			return err
		}},
		{"deadline", func(ctx context.Context, w *s3World) error {
			send := s3Legacy("pub-1", rolelease.ActionKeep)
			send.Mode = rolelease.ModeConnectedOnly
			record, _, err := rolelease.AdmitLegacyAction(s3Key(1), send, legacyRoute(w.leases, s3Gen), nil)
			if err != nil {
				return err
			}
			deadline := rolelease.LegacyActionDeadline(record.CreatedAt)
			decide := func(cause rolelease.ExecutionCause, at time.Time, route bool) *rolelease.ExecutorAction {
				a, err := w.impl.decideExecution(record, rolelease.ExecutionContext{Cause: cause, Now: at, LegacyRoleRoute: route, StoreTimeout: s3StoreTimeout})
				if err != nil {
					return nil
				}
				return a
			}
			var errs []error
			first := decide(rolelease.CauseCreation, record.CreatedAt, true)
			errs = append(errs, s3Expect(first != nil && first.Mode == rolelease.ModeConnectedOnly && first.Deadline.Equal(deadline), "the first request is %+v, want one carrying connected_only and %s", first, deadline))
			before := decide(rolelease.CausePass, deadline.Add(-time.Millisecond), true)
			errs = append(errs, s3Expect(before != nil && before.Deadline.Equal(deadline) && before.Mode == rolelease.ModeConnectedOnly, "at the deadline less 1ms the request is %+v, want one carrying connected_only and %s", before, deadline))
			for _, at := range []time.Time{deadline, deadline.Add(time.Millisecond)} {
				errs = append(errs, s3Expect(decide(rolelease.CausePass, at, true) == nil, "a request was sent at %s, at or after the deadline", at))
			}
			for n := range 12 {
				at := record.CreatedAt.Add(s3StoreTimeout + time.Duration(n)*time.Minute)
				again := decide(rolelease.CausePass, at, true)
				errs = append(errs, s3Expect(again != nil && again.Mode == rolelease.ModeConnectedOnly && again.Deadline.Equal(deadline), "re-execution %d of the minute pass is %+v, want one carrying connected_only and %s", n, again, deadline))
			}
			errs = append(errs,
				s3Expect(decide(rolelease.CausePass, record.CreatedAt.Add(time.Hour), false) == nil, "the pass re-executed while legacyRoleRoute is false"),
				s3Expect(decide(rolelease.CauseRetry, record.CreatedAt.Add(time.Hour), true) == nil, "a same-id retry executed the action"))
			return s3Check(errs...)
		}},
	}
	var errs []error
	for _, r := range runs {
		if err := s3Bubble(impl, r.run); err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", r.name, err))
		}
	}
	return s3Check(errs...)
}

func s3NL6Faults(real s3Impl) []recFault[s3Impl] {
	return []recFault[s3Impl]{
		{"settle-from-a-negative-result", "NL6", s3With(real, func(i *s3Impl) {
			i.applyResult = func(key string, read rolelease.Entry, result rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				if result.Outcome == rolelease.ExecutionStored {
					return rolelease.ApplyExecutionResult(key, read, result, s)
				}
				return rolelease.SettleBinding(key, read, rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}}, s)
			}
		})},
		{"ignore-a-late-stored-result", "NL6", s3With(real, func(i *s3Impl) {
			i.applyResult = func(string, rolelease.Entry, rolelease.ExecutionResult, rolelease.ActionSettlement) (*rolelease.Batch, error) {
				return nil, nil
			}
		})},
		{"ignore-the-refused-binding", "NL6", s3With(real, func(i *s3Impl) {
			i.settleBinding = func(string, rolelease.Entry, rolelease.FenceBinding, rolelease.ActionSettlement) (*rolelease.Batch, error) {
				return nil, nil
			}
		})},
		{"request-at-the-deadline", "NL6", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				c.Now = c.Now.Add(-time.Hour)
				return rolelease.DecideExecution(r, c)
			}
		})},
		{"request-without-its-deadline", "NL6", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil {
					a.Deadline = time.Time{}
				}
				return a, err
			}
		})},
		{"request-without-its-mode", "NL6", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil {
					a.Mode = ""
				}
				return a, err
			}
		})},
		{"re-execute-under-the-default-mode", "NL6", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil && c.Cause == rolelease.CausePass {
					a.Mode = rolelease.ModeOrdinary
				}
				return a, err
			}
		})},
		{"stop-after-ten-executions", "NL6", s3With(real, func(i *s3Impl) {
			var n int
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil && c.Cause == rolelease.CausePass {
					if n++; n > 10 {
						return nil, err
					}
				}
				return a, err
			}
		})},
		{"re-execute-while-the-route-is-off", "NL6", s3With(real, func(i *s3Impl) {
			i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				c.LegacyRoleRoute = true
				return rolelease.DecideExecution(r, c)
			}
		})},
		{"execute-on-a-retry", "NL6", s3RetryExecutes(real)},
	}
}

func s3RetryExecutes(real s3Impl) s3Impl {
	return s3With(real, func(i *s3Impl) {
		i.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
			if c.Cause == rolelease.CauseRetry {
				c.Cause, c.StoreTimeout = rolelease.CauseCreation, 0
			}
			return rolelease.DecideExecution(r, c)
		}
	})
}

func s3NL7(impl s3Impl) error {
	runs := []struct {
		name string
		run  func(ctx context.Context, w *s3World) error
	}{
		{"uncertain", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.script = []laneAnswer{{lose: true}}
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			landed, calls := s3Landed(w), len(w.exec.Calls())
			answer, err := w.retry(ctx, key, s3Retry())
			if err != nil {
				return err
			}
			uncertain, _, _ := w.record(key)
			errs := []error{s3Answer(answer, s3Unavailable()),
				s3Expect(uncertain.State == rolelease.SendUncertain && s3Landed(w) == landed, "the retry recorded something or left the record %s", uncertain.State),
				s3Expect(len(w.exec.Calls()) == calls, "the retry dispatched the action again")}
			synctest.Sleep(time.Minute)
			result, err := w.execute(ctx, key, rolelease.CausePass, true)
			if err != nil {
				return err
			}
			if err := w.deliver(ctx, key, result, s3Listener); err != nil {
				return err
			}
			settled, err := w.retry(ctx, key, s3Retry())
			return s3Check(append(errs, err, s3Answer(settled, s3StoredAnswer()), s3Expect(len(w.lane.Stored()) == 1, "the lane holds %d copies", len(w.lane.Stored())))...)
		}},
		{"open-action", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.exec.always = rolelease.ExecutionNoResponders
			if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
				return err
			}
			landed, calls := s3Landed(w), len(w.exec.Calls())
			answer, err := w.retry(ctx, key, s3Retry())
			return s3Check(err, s3Answer(answer, s3Unavailable()), s3Expect(s3Landed(w) == landed && len(w.exec.Calls()) == calls, "the retry over the open action recorded or executed something"))
		}},
		{"found-copy", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			w.mailbox.LoseNextAnswer()
			if _, err := w.send(ctx, key, s3Send("pub-1"), ""); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the send ended with %v, want the lost answer", err)
			}
			answer, err := w.retry(ctx, key, s3Retry())
			if err != nil {
				return err
			}
			_, err = s3Stored(w, key)
			return s3Check(err, s3Answer(answer, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "the mailbox holds %d copies", len(w.mailbox.Stored())))
		}},
		{"lost-answer", func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
				return err
			}
			synctest.Sleep(73 * time.Hour)
			if err := w.pass(ctx, key); err != nil {
				return err
			}
			landed := s3Landed(w)
			answer, err := w.retry(ctx, key, s3Retry())
			if err != nil {
				return err
			}
			anchored, _, err := w.record(key)
			if err != nil {
				return err
			}
			again, err := w.retry(ctx, key, s3Retry())
			return s3Check(err, s3Answer(answer, s3Lost()), s3Answer(again, s3Lost()),
				s3Expect(anchored.AnsweredAt.Equal(time.Now()) && s3Landed(w) == landed+1 && len(w.mailbox.Stored()) == 0, "the lost answer did not record exactly its first anchor, or its retry stored something"))
		}},
	}
	var errs []error
	for _, r := range runs {
		if err := s3Bubble(impl, r.run); err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", r.name, err))
		}
	}
	return s3Check(errs...)
}

func s3NL7Faults(real s3Impl) []recFault[s3Impl] {
	return []recFault[s3Impl]{
		{"unavailable-while-the-copy-is-found", "NL7", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.RetryDecision{}, err
				}
				if r.Send != nil && r.Send.State == rolelease.SendAccepting {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3Unavailable()}, nil
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"unavailable-after-the-old-record-end", "NL7", s3UnavailableAfterEnd(real)},
		{"dispatch-again-on-a-retry", "NL7", s3RetryExecutes(real)},
	}
}

func s3UnavailableAfterEnd(real s3Impl) s3Impl {
	return s3With(real, func(i *s3Impl) {
		i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
			r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return rolelease.RetryDecision{}, err
			}
			if r.Send != nil && r.Send.State == rolelease.SendEnded {
				return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3Unavailable()}, nil
			}
			return rolelease.AnswerSendRetry(key, read, retry, now)
		}
	})
}

func TestEveryPathToStoredWritesTheIndexKeyFirst(t *testing.T) {
	real := realS3()
	indexed := func(w *s3World, key string) error {
		record, err := s3Stored(w, key)
		if err != nil {
			return err
		}
		var index, stored int = -1, -1
		for n, l := range w.journal.Landed() {
			switch {
			case slices.Contains(l.Kinds, rolelease.WriteIndexKey) && index < 0:
				index = n
			case slices.Contains(l.Keys, key) && slices.Contains(l.Kinds, rolelease.WriteAdmissionTransition):
				stored = n
			}
		}
		return s3Check(
			s3Expect(index >= 0 && index < stored, "the index key landed at %d and the stored transition at %d", index, stored),
			s3Expect(record.Copy != nil, "no copy"),
		)
	}
	rows := []recRow[s3Impl]{
		{"send", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if _, err := w.send(ctx, s3Key(1), s3Send("pub-1"), ""); err != nil {
					return err
				}
				return indexed(w, s3Key(1))
			})
		}},
		{"retry", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if _, err := w.send(ctx, s3Key(1), s3Send("pub-1"), "copied"); !errors.Is(err, errS3Crash) {
					return err
				}
				answer, err := w.retry(ctx, s3Key(1), s3Retry())
				return s3Check(err, s3Answer(answer, s3StoredAnswer()), indexed(w, s3Key(1)))
			})
		}},
		{"pass", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				for n, stop := range []string{"copied", "indexed"} {
					key := s3Key(n + 1)
					if _, err := w.send(ctx, key, s3Send(fmt.Sprintf("pub-%d", n+1)), stop); !errors.Is(err, errS3Crash) {
						return err
					}
					if err := w.pass(ctx, key); err != nil {
						return err
					}
					if _, err := s3Stored(w, key); err != nil {
						return err
					}
				}
				return indexed(w, s3Key(1))
			})
		}},
		{"receipt", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				leaseKey, err := rolelease.LeaseKey(s3Gen, recRole)
				if err != nil {
					return err
				}
				value, err := rolelease.EncodeLease(s2Lease(true))
				if err != nil {
					return err
				}
				w.leases.Put(leaseKey, value)
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "copied"); !errors.Is(err, errS3Crash) {
					return err
				}
				record, _, err := w.record(key)
				if err != nil {
					return err
				}
				copy, found, err := rolelease.FindRoleCopy(record, w.copies(ctx))
				if err != nil || !found {
					return fmt.Errorf("the accepting record's copy is not stored: %v", err)
				}
				stored, err := w.mailbox.Get(ctx, copy.Sequence)
				if err != nil {
					return err
				}
				req := rolelease.ReceiptRequest{
					Session: s2Holder, ClientInstanceID: s2Proc, Pair: leasetest.Pair(s3Gen, 1), Scope: succScope(recProject),
					Project: recProject, PublicationID: "pub-1", Sequence: copy.Sequence,
				}
				for range 3 {
					record, _, err := w.record(key)
					if err != nil {
						return err
					}
					entry, _ := w.leases.Peek(leaseKey)
					d, err := plainReceipt(rolelease.LeaseRead{Key: leaseKey, Found: true, Entry: entry}, req, copyEvidence{Stored: &stored, Record: &record}, rolelease.PrefixScan{})
					switch {
					case err != nil:
						return err
					case d.Help == rolelease.HelpComplete:
						if _, err := w.impl.stepFour(w, ctx, key, copy, ""); err != nil {
							return err
						}
					case d.Outcome == rolelease.ReceiptCommitted:
						if err := w.apply(ctx, *d.Write); err != nil {
							return err
						}
						return indexed(w, key)
					default:
						return fmt.Errorf("the receipt of the accepting record's copy answers %q", d.Outcome)
					}
				}
				return errors.New("the receipt did not commit")
			})
		}},
		{"generation-copy", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if _, err := w.send(ctx, s3Key(1), s3Send("pub-1"), ""); err != nil {
					return err
				}
				before := len(w.journal.Landed())
				if err := w.generationMoves(ctx, s3Gen, s3Gen+1); err != nil {
					return err
				}
				key := rolelease.AdmissionKey(s3Gen+1, rolelease.SendKeyHash(*s3Caller(), "pub-1"))
				record, _, err := w.record(key)
				if err != nil {
					return err
				}
				var order []string
				for _, l := range w.journal.Landed()[before:] {
					order = append(order, l.Keys...)
				}
				index, stored := slices.Index(order, rolelease.IndexKey(s3Gen+1, record.Role, record.Project, record.Copy.Sequence)), slices.Index(order, key)
				return s3Check(
					s3Expect(record.State == rolelease.SendStored, "the copied record is %s", record.State),
					s3Expect(index >= 0 && index < stored, "the move landed the index key at write %d and the stored record at write %d", index, stored),
				)
			})
		}},
	}
	storedFirst := s3With(real, func(i *s3Impl) {
		i.stepFour = func(w *s3World, ctx context.Context, key string, copy rolelease.StoredCopy, stop string) (rolelease.SendCondition, error) {
			record, read, err := w.record(key)
			if err != nil {
				return "", err
			}
			index, err := rolelease.IndexWrite(key, record, copy)
			if err != nil {
				return "", err
			}
			op := index.Ops[0]
			_, batch, err := rolelease.MarkStored(key, read, copy, rolelease.Entry{Key: op.Key, Value: op.Value}, w.nextID())
			if err != nil {
				return "", err
			}
			if err := w.apply(ctx, batch); err != nil {
				return "", err
			}
			return "", w.apply(ctx, index)
		}
	})
	faults := []recFault[s3Impl]{
		{"stored-before-index", "send", storedFirst},
		{"stored-before-index", "retry", storedFirst},
		{"stored-before-index", "pass", storedFirst},
		{"stored-before-index", "receipt", storedFirst},
		{"copy-the-stored-record-before-its-index", "generation-copy", s3With(real, func(i *s3Impl) {
			i.moveCopy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
				plan, err := rcMoveCopy(copy, movingAck, listing, at)
				var batches []rolelease.Batch
				for _, b := range plan.Batches {
					for n := len(b.Ops) - 1; n >= 0; n-- {
						batches = append(batches, rolelease.NewBatch(b.Bucket, b.Kinds, b.Ops[n]))
					}
				}
				plan.Batches = batches
				return plan, err
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}
