package rolelease_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type s3Ctl struct {
	admit       func(string, rolelease.ControlRequest, rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error)
	check       func(rolelease.AdmissionRecord, rolelease.ControlRequest) error
	dispatch    func(string, rolelease.Entry, time.Time) (rolelease.ControlRecord, rolelease.Batch, error)
	start       func(rolelease.ControlStart) (rolelease.Batch, error)
	onUnknown   func(*ctlWorld, context.Context, int) error
	result      func(rolelease.ControlResultInput) (rolelease.ControlResultDecision, error)
	end         func(rolelease.ControlEndInput) (rolelease.ControlEndDecision, error)
	replay      func(rolelease.ControlRecord) rolelease.ControlReplay
	drain       func(uint64, string, string, uint64, rolelease.DrainAnswer, map[string]bool, rolelease.DrainState) (rolelease.DrainState, error)
	withReset   func(rolelease.DrainState, rolelease.LegacyBase) (rolelease.DrainState, error)
	drainDelete func(uint64, string, string, rolelease.DrainState) (rolelease.Batch, error)
	gate        func(uint64, string, []byte, bool) error
	moveApply   func(string, rolelease.Entry, rolelease.MoveApply) (*rolelease.Batch, error)
	moveCopy    func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error)
	purge       purgeFunc
}

type purgeFunc func(string, rolelease.Entry, *rolelease.Entry, *rolelease.KeyRead, rolelease.LeaseRead, time.Time) (rolelease.Batch, error)

func purgeAdmissions(ctx context.Context, b *leasetest.Bucket, generation uint64, role string, purge purgeFunc) (int, error) {
	leaseKey, err := rolelease.LeaseKey(generation, role)
	if err != nil {
		return 0, err
	}
	lease := rolelease.LeaseRead{Key: leaseKey}
	switch entry, err := b.Get(ctx, leaseKey); {
	case err == nil:
		lease.Found, lease.Entry = true, entry
	case errors.Is(err, rolelease.ErrNotFound):
		if lease.Absent, err = b.Absent(ctx, leaseKey); err != nil {
			return 0, err
		}
	default:
		return 0, err
	}
	listing, err := b.List(ctx, fmt.Sprintf("adm.%d.*", generation))
	if err != nil {
		return 0, err
	}
	var purged int
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		var index *rolelease.Entry
		var group *rolelease.KeyRead
		if r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && r.Send != nil {
			if r.Send.Copy != nil {
				if found, ok := b.Peek(rolelease.IndexKey(generation, r.Send.Role, r.Send.Project, r.Send.Copy.Sequence)); ok {
					index = &found
				}
			}
			if group, err = rolelease.ReadTargetGroup(ctx, b, lease, e.Key, e); err != nil {
				return purged, err
			}
		}
		batch, err := purge(e.Key, e, index, group, lease, time.Now())
		switch {
		case errors.Is(err, rolelease.ErrRecordState):
			continue
		case err != nil:
			return purged, err
		}
		if _, err := b.Apply(ctx, batch); err != nil {
			return purged, err
		}
		purged++
	}
	return purged, nil
}

func realCtl() s3Ctl {
	return s3Ctl{
		admit:       rolelease.AdmitControl,
		check:       rolelease.CheckControlRequest,
		dispatch:    rolelease.ClaimControlDispatch,
		start:       rolelease.DecideControlStart,
		onUnknown:   ctlRecordUncertain,
		result:      rolelease.DecideControlResult,
		end:         rolelease.DecideControlEnd,
		replay:      rolelease.ReplayControl,
		drain:       rolelease.DecideDrain,
		withReset:   rolelease.DrainState.WithReset,
		drainDelete: rolelease.DrainDelete,
		gate:        rolelease.CheckRebuildGate,
		moveApply:   rolelease.ApplyMoveControl,
		moveCopy:    rcMoveCopy,
		purge:       rolelease.PurgeSendRecord,
	}
}

func ctlWith(base s3Ctl, change func(*s3Ctl)) s3Ctl {
	change(&base)
	return base
}

type ctlWorld struct {
	impl    s3Ctl
	journal *leasetest.Journal
	leases  *leasetest.Bucket
	nctl    uint64
	mu      sync.Mutex
	acts    map[string]int
	ended   map[string]bool
}

func newCtlWorld(impl s3Ctl) *ctlWorld {
	journal := leasetest.NewJournal()
	return &ctlWorld{impl: impl, journal: journal, leases: leasetest.NewBucket(rolelease.LeaseBucket, journal), nctl: 3, acts: map[string]int{}, ended: map[string]bool{}}
}

func ctlBubble(impl s3Ctl, run func(ctx context.Context, w *ctlWorld) error) error {
	return run(context.Background(), newCtlWorld(impl))
}

func ctlRequest(n int) rolelease.ControlRequest {
	command := fmt.Sprintf(`{"verb":"release","role":"INFRA.reviewer","n":%d}`, n)
	return rolelease.ControlRequest{
		ID: ctlID(n), Command: command, Digest: rolelease.ControlCommandDigest(command), Owner: rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator-1"},
		Scope: []string{recProject}, Role: recRole, AttemptID: fmt.Sprintf("attempt-%d", n),
	}
}

func ctlHeadKey() string { return rolelease.ControlHeadKey(s3Gen, recRole) }

func ctlOpKey(id string) string { return rolelease.ControlOperationKey(s3Gen, recRole, id) }

func ctlMaintenance(n int) string { return s3Hex(0x7000 + n) }

func ctlUnavailable(err error) bool { return errors.Is(err, rolelease.ErrControlUnavailable) }

func ctlCaller(name string) rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: "listener-" + name, Process: "verified-" + name}
}

func ctlInstance(name string) string { return "proc-" + name }

func ctlExecutor(name string) rolelease.ExecutorIdentity {
	return rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-" + name, Process: ctlInstance(name)}
}

type ctlSender struct {
	connection string
	caller     rolelease.VerifiedCaller
	instance   string
	attempt    rolelease.ControlAttempt
}

func ctlWinner(n int, name string) ctlSender {
	return ctlSender{connection: name, caller: ctlCaller(name), instance: ctlInstance(name), attempt: rolelease.ControlAttempt{ID: ctlRequest(n).AttemptID, Executor: ctlExecutor(name)}}
}

var errCtlStale = errors.New("the result decision answered stale")

func (w *ctlWorld) act(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.acts[key]++
}

func (w *ctlWorld) actsOf(key string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.acts[key]
}

func (w *ctlWorld) head() (*rolelease.ControlHead, uint64, error) {
	e, ok := w.leases.Peek(ctlHeadKey())
	if !ok {
		return nil, 0, nil
	}
	head, err := rolelease.DecodeControlHead(ctlHeadKey(), e.Value)
	return &head, e.Revision, err
}

func (w *ctlWorld) headRead() (rolelease.HeadRead, error) {
	head, revision, err := w.head()
	if err != nil || head == nil {
		return rolelease.HeadRead{}, err
	}
	return rolelease.HeadRead{Head: *head, Revision: revision, Found: true}, nil
}

func (w *ctlWorld) listed(ctx context.Context) ([]rolelease.LiveOperation, uint64) {
	listing, _ := w.leases.List(ctx, ctlHeadKey()+".*")
	var ops []rolelease.LiveOperation
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		op, err := rolelease.DecodeControlOperation(e.Key, e.Value)
		if err != nil {
			continue
		}
		ops = append(ops, rolelease.LiveOperation{Key: e.Key, Revision: e.Revision, Operation: op, Ended: w.ended[e.Key]})
	}
	return ops, listing.LastSequence
}

func (w *ctlWorld) ops(ctx context.Context) []rolelease.LiveOperation {
	ops, _ := w.listed(ctx)
	return ops
}

func (w *ctlWorld) opAt(key string) (*rolelease.LiveOperation, error) {
	e, ok := w.leases.Peek(key)
	if !ok || e.Deleted {
		return nil, nil
	}
	op, err := rolelease.DecodeControlOperation(key, e.Value)
	if err != nil {
		return nil, err
	}
	return &rolelease.LiveOperation{Key: key, Revision: e.Revision, Operation: op, Ended: w.ended[key]}, nil
}

func (w *ctlWorld) liveOp(key string) *rolelease.LiveOperation {
	op, _ := w.opAt(key)
	return op
}

func (w *ctlWorld) readOp(key string) (rolelease.OperationRead, error) {
	op, err := w.opAt(key)
	if err != nil {
		return rolelease.OperationRead{}, err
	}
	if op != nil {
		return rolelease.OperationRead{Key: key, Revision: op.Revision, Operation: op.Operation, Found: true}, nil
	}
	absent, err := w.leases.Absent(context.Background(), key)
	return rolelease.OperationRead{Key: key, Absent: absent}, err
}

func (w *ctlWorld) ctlKeys(ctx context.Context) map[string]string {
	listing, _ := w.leases.List(ctx)
	keys := map[string]string{}
	for _, e := range listing.Entries {
		if strings.HasPrefix(e.Key, "ctl.") && !e.Deleted {
			keys[e.Key] = fmt.Sprintf("%d:%s", e.Revision, e.Value)
		}
	}
	return keys
}

func (w *ctlWorld) control(n int) (rolelease.ControlRecord, rolelease.Entry, error) {
	return w.controlAt(ctlKey(n))
}

func (w *ctlWorld) controlAt(key string) (rolelease.ControlRecord, rolelease.Entry, error) {
	e, ok := w.leases.Peek(key)
	if !ok || e.Deleted {
		return rolelease.ControlRecord{}, e, fmt.Errorf("%s holds no record", key)
	}
	r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
	if err != nil || r.Control == nil {
		return rolelease.ControlRecord{}, e, fmt.Errorf("%s holds no CONTROL record: %v", key, err)
	}
	return *r.Control, e, nil
}

func (w *ctlWorld) apply(ctx context.Context, batch rolelease.Batch) error {
	_, err := w.leases.Apply(ctx, batch)
	return err
}

func (w *ctlWorld) admit(ctx context.Context, n int) error {
	key := ctlKey(n)
	if e, ok := w.leases.Peek(key); ok {
		r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
		if err != nil {
			return err
		}
		return w.impl.check(r, ctlRequest(n))
	}
	_, batch, err := w.impl.admit(key, ctlRequest(n), legacyRoute(w.leases, s3Gen))
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) dispatchClaim(ctx context.Context, n int) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	_, batch, err := w.impl.dispatch(ctlKey(n), read, time.Now().UTC())
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) startInput(ctx context.Context, operation rolelease.ControlOperation, claim *rolelease.ControlClaim) (rolelease.ControlStart, error) {
	head, revision, err := w.head()
	operations, upTo := w.listed(ctx)
	return rolelease.ControlStart{
		Generation: s3Gen, Role: recRole, Head: head, HeadRevision: revision, Operations: operations, OperationsUpTo: upTo, NCtl: w.nctl, Operation: operation,
		Caller: ctlCaller(operation.Executor), Instance: ctlInstance(operation.Executor), Claim: claim,
	}, err
}

func (w *ctlWorld) startAs(ctx context.Context, operation rolelease.ControlOperation, caller rolelease.VerifiedCaller, instance string, claim *rolelease.ControlClaim) (rolelease.Batch, error) {
	in, err := w.startInput(ctx, operation, claim)
	if err != nil {
		return rolelease.Batch{}, err
	}
	in.Caller, in.Instance = caller, instance
	return w.impl.start(in)
}

func (w *ctlWorld) startBatch(ctx context.Context, operation rolelease.ControlOperation, claim *rolelease.ControlClaim) (rolelease.Batch, error) {
	return w.startAs(ctx, operation, ctlCaller(operation.Executor), ctlInstance(operation.Executor), claim)
}

func (w *ctlWorld) startControlAs(ctx context.Context, n int, from ctlSender) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	batch, err := w.startAs(ctx, rolelease.ControlOperation{ID: s3ID(n), Kind: rolelease.ControlOperationCaller, Executor: from.connection}, from.caller, from.instance, &rolelease.ControlClaim{Key: ctlKey(n), Read: read, At: time.Now().UTC()})
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	w.act(ctlKey(n))
	return nil
}

func (w *ctlWorld) startControl(ctx context.Context, n int, executor string) error {
	return w.startControlAs(ctx, n, ctlWinner(n, executor))
}

func (w *ctlWorld) startMaintenance(ctx context.Context, kind rolelease.ControlOperationKind, id, executor string) error {
	batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: id, Kind: kind, Executor: executor}, nil)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) startReset(ctx context.Context, id, clears, executor string) error {
	batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: id, Kind: rolelease.ControlOperationClearingReset, Executor: executor, Clears: clears}, nil)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) resultInput(generation uint64, n int, opKey string, from ctlSender, result string) (rolelease.ControlResultInput, error) {
	in := rolelease.ControlResultInput{Generation: generation, Role: recRole, Executor: from.connection, Caller: from.caller, Instance: from.instance, Attempt: from.attempt, Result: result}
	headKey := rolelease.ControlHeadKey(generation, recRole)
	if e, ok := w.leases.Peek(headKey); ok && !e.Deleted {
		head, err := rolelease.DecodeControlHead(headKey, e.Value)
		if err != nil {
			return in, err
		}
		in.Head, in.HeadRevision = head, e.Revision
	}
	op, err := w.readOp(opKey)
	if err != nil {
		return in, err
	}
	in.Operation = op
	if n > 0 {
		key := rolelease.AdmissionKey(generation, s3ID(n))
		e, ok := w.leases.Peek(key)
		if !ok || e.Deleted {
			return in, fmt.Errorf("%s holds no record", key)
		}
		in.Claim = &rolelease.ControlClaim{Key: key, Read: e}
	}
	return in, nil
}

func (w *ctlWorld) decide(ctx context.Context, in rolelease.ControlResultInput) error {
	decision, err := w.impl.result(in)
	if err != nil {
		return err
	}
	if decision.Batch != nil {
		if err := w.apply(ctx, *decision.Batch); err != nil {
			return err
		}
	}
	if decision.Stale {
		return errCtlStale
	}
	return nil
}

func (w *ctlWorld) resultOf(ctx context.Context, n int, opKey, executor, result string) error {
	in, err := w.resultInput(s3Gen, n, opKey, ctlWinner(n, executor), result)
	if err != nil {
		return err
	}
	return w.decide(ctx, in)
}

func (w *ctlWorld) send(ctx context.Context, generation uint64, n int, from ctlSender, result string) error {
	in, err := w.resultInput(generation, n, rolelease.ControlOperationKey(generation, recRole, s3ID(n)), from, result)
	if err != nil {
		return err
	}
	return w.decide(ctx, in)
}

func (w *ctlWorld) resetResult(ctx context.Context, id, clears, executor string) error {
	in, err := w.resultInput(s3Gen, 0, ctlOpKey(id), ctlWinner(0, executor), "cleared")
	if err != nil {
		return err
	}
	if in.Operation.Found {
		clears = in.Operation.Operation.Clears
	}
	if in.Cleared, err = w.readOp(ctlOpKey(clears)); err != nil {
		return err
	}
	return w.decide(ctx, in)
}

func ctlRecordUncertain(w *ctlWorld, ctx context.Context, n int) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	_, batch, err := rolelease.RecordControlUncertain(ctlKey(n), read)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) running(ctx context.Context, n int, executor string) error {
	for _, step := range []func() error{
		func() error { return w.admit(ctx, n) },
		func() error { return w.dispatchClaim(ctx, n) },
		func() error { return w.startControl(ctx, n, executor) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func ctlQuiesced(activation string) rolelease.MoveInput {
	activating := rolelease.Activating{
		ActivationID: activation, Deadline: rolelease.RecordTime(time.Now().Add(30 * time.Second).UTC()), Mover: rolelease.MoverOperator, Phase: rolelease.PhaseQuiesced,
		Quiesced: &rolelease.Quiesced{Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, FenceAck: rolelease.StreamPosition{StreamID: recStream, Sequence: 9}, ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: 4}},
	}
	return rolelease.MoveInput{ActivationID: activation, Activating: activating, Scan: rolelease.MoveScan{Complete: true, CapturedAt: time.Now(), Upper: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}}}
}

func (w *ctlWorld) stageClose(ctx context.Context, n int, activation string) error {
	record, _, err := w.control(n)
	if err != nil {
		return err
	}
	decision, err := rolelease.DecideMoveControl(ctlQuiesced(activation), record)
	if err != nil {
		return err
	}
	batch, err := s3StageBatch(rolelease.StageMoveDecision, w.leases, ctlKey(n), decision)
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func (w *ctlWorld) applyClose(ctx context.Context, n int, activation string) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	lease, err := s3CommittedIn(w.leases, s3Gen, activation)
	if err != nil {
		return err
	}
	batch, err := w.impl.moveApply(ctlKey(n), read, rolelease.MoveApply{Lease: lease, Stage: s3StageRead(w.leases, ctlKey(n))})
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func (w *ctlWorld) close(ctx context.Context, n int, activation string) error {
	if err := w.stageClose(ctx, n, activation); err != nil {
		return err
	}
	return w.applyClose(ctx, n, activation)
}

func (w *ctlWorld) generationMove(ctx context.Context) error {
	key, err := rolelease.CompleteKey(s3Gen)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: s3Gen, From: s3Gen - 1, StreamID: leaseStream, MailboxStreamID: s3MailboxStream})
	if err != nil {
		return err
	}
	w.leases.Put(key, value)
	obj := leasetest.NewGenerationObject()
	advanced(obj, s3Gen+1)
	return newHelper(w.leases, obj, realMove.with(func(s *moveSteps) { s.copy = w.impl.moveCopy })).run(ctx, actID(int(s3Gen)+1))
}

func (w *ctlWorld) prepareBatch(ctx context.Context) (*rolelease.Batch, error) {
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: time.Now().UTC().Add(-time.Hour)})
	if err != nil {
		return nil, err
	}
	record, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
	if err != nil {
		return nil, err
	}
	read, err := w.headRead()
	if err != nil {
		return nil, err
	}
	prepared, err := rolelease.DecidePrepare(rolelease.PrepareRequest{
		Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, Role: recRole, ActivationID: recActivation, Mover: rolelease.MoverOperator, At: time.Now(),
		AccountsMoved: rolelease.KeyRead{Entry: rolelease.Entry{Key: rolelease.AccountsMovedKey, Value: moved, Revision: 1}, Found: true}, Lease: record, Head: read,
	})
	return prepared.Batch, err
}

func (w *ctlWorld) prepare(ctx context.Context) error {
	batch, err := w.prepareBatch(ctx)
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func (w *ctlWorld) closeHead(ctx context.Context) (uint64, error) {
	head, revision, err := w.head()
	if err != nil {
		return 0, err
	}
	prepared, err := rolelease.PrepareControlHead(head, recActivation)
	if err != nil {
		return 0, err
	}
	value, err := rolelease.EncodeControlHead(ctlHeadKey(), prepared)
	if err != nil {
		return 0, err
	}
	applied, err := w.leases.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.UpdateOp(ctlHeadKey(), value, revision)))
	if err != nil {
		return 0, err
	}
	return applied.Revisions[0], nil
}

func ctlCopyRewrite(rewrite func(rolelease.ControlRecord) *rolelease.ControlRecord) func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error) {
	return func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
		plan, err := rcMoveCopy(copy, movingAck, listing, at)
		if err != nil {
			return plan, err
		}
		var batches []rolelease.Batch
		for _, batch := range plan.Batches {
			var ops []rolelease.KeyOp
			for _, op := range batch.Ops {
				r, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
				if err != nil || r.Control == nil {
					ops = append(ops, op)
					continue
				}
				next := rewrite(*r.Control)
				if next == nil {
					continue
				}
				if op.Value, err = rolelease.EncodeAdmissionRecord(op.Key, rolelease.AdmissionRecord{Control: next}); err != nil {
					return plan, err
				}
				ops = append(ops, op)
			}
			if len(ops) > 0 {
				batch.Ops = ops
				batches = append(batches, batch)
			}
		}
		plan.Batches = batches
		return plan, nil
	}
}

func TestControlOneShotDispatchAndExecutorStart(t *testing.T) {
	real := realCtl()
	rows := []recRow[s3Ctl]{
		{"persisted-before-dispatch", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				admitted, _, err := w.control(1)
				if err != nil {
					return err
				}
				req := ctlRequest(1)
				if err := w.dispatchClaim(ctx, 1); err != nil {
					return err
				}
				dispatched, _, _ := w.control(1)
				return s3Check(
					s3Expect(admitted.State == rolelease.ControlAdmitted && admitted.ID == req.ID && admitted.Command == req.Command && admitted.Digest == req.Digest && admitted.Owner == req.Owner && slices.Equal(admitted.Scope, req.Scope) && admitted.AttemptID == req.AttemptID, "the admission holds %+v", admitted),
					s3Expect(dispatched.State == rolelease.ControlDispatched && dispatched.AttemptID == req.AttemptID, "the dispatch claim left %+v", dispatched),
				)
			})
		}},
		{"dispatch-race", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				_, read, _ := w.control(1)
				landed := ctlRace(100, func(int) error {
					_, batch, err := w.impl.dispatch(ctlKey(1), read, time.Now().UTC())
					if err != nil {
						return err
					}
					return w.apply(ctx, batch)
				})
				return s3Expect(landed == 1, "%d of 100 dispatch claims landed", landed)
			})
		}},
		{"start-race", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 1); err != nil {
					return err
				}
				_, read, _ := w.control(1)
				batches := make([]rolelease.Batch, 100)
				for n := range batches {
					batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: s3ID(1), Kind: rolelease.ControlOperationCaller, Executor: fmt.Sprintf("conn-%d", n)}, &rolelease.ControlClaim{Key: ctlKey(1), Read: read, At: time.Now().UTC()})
					if err != nil {
						return err
					}
					batches[n] = batch
				}
				landed := ctlRace(100, func(n int) error {
					if err := w.apply(ctx, batches[n]); err != nil {
						return err
					}
					w.act(ctlKey(1))
					return nil
				})
				return s3Check(s3Expect(landed == 1, "%d of 100 starts landed", landed), s3Expect(w.actsOf(ctlKey(1)) == 1, "the act ran %d times", w.actsOf(ctlKey(1))))
			})
		}},
		{"duplicates", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				dispatchAgain := w.dispatchClaim(ctx, 1)
				startAgain := w.startControl(ctx, 1, "conn-1")
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				deliverAgain := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released")
				startAfter := w.startControl(ctx, 1, "conn-3")
				done, _, _ := w.control(1)
				return s3Check(
					s3Expect(dispatchAgain != nil && startAgain != nil && startAfter != nil, "a duplicate dispatch answered %v and duplicate starts %v and %v", dispatchAgain, startAgain, startAfter),
					s3Expect(deliverAgain == nil && done.State == rolelease.ControlDone && done.Result == "released", "the duplicate delivery answered %v over %+v", deliverAgain, done),
					s3Expect(w.actsOf(ctlKey(1)) == 1, "the act ran %d times", w.actsOf(ctlKey(1))),
				)
			})
		}},
	}
	faults := []recFault[s3Ctl]{
		{"start-a-started-record-again", "duplicates", ctlWith(real, func(c *s3Ctl) { c.start = ctlRestart })},
	}
	recRunRows(t, real, rows, faults)
}

func ctlRestart(s rolelease.ControlStart) (rolelease.Batch, error) {
	if s.Claim != nil {
		r, err := rolelease.DecodeAdmissionRecord(s.Claim.Key, s.Claim.Read.Value)
		if err == nil && r.Control != nil && (r.Control.State == rolelease.ControlStarted || r.Control.State == rolelease.ControlDone) {
			r.Control.State, r.Control.StartedBy, r.Control.StartedAt, r.Control.Result = rolelease.ControlDispatched, nil, time.Time{}, ""
			value, _ := rolelease.EncodeAdmissionRecord(s.Claim.Key, r)
			claim := *s.Claim
			claim.Read.Value = value
			s.Claim = &claim
		}
	}
	return rolelease.DecideControlStart(s)
}

func ctlRace(n int, attempt func(int) error) int {
	var landed int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if attempt(i) == nil {
				mu.Lock()
				landed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return landed
}

func TestControlUncertainAndKnownReplay(t *testing.T) {
	real := realCtl()
	rows := []recRow[s3Ctl]{
		{"uncertain", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 1); err != nil {
					return err
				}
				dispatched, _, _ := w.control(1)
				if err := w.startControl(ctx, 1, "conn-1"); err != nil {
					return err
				}
				started, _, _ := w.control(1)
				if err := w.impl.onUnknown(w, ctx, 1); err != nil {
					return err
				}
				frozen, _, _ := w.control(1)
				again := w.startControl(ctx, 1, "conn-2")
				replay := w.impl.replay(frozen)
				if err := w.running(ctx, 2, "conn-2"); err != nil {
					return fmt.Errorf("a new id cannot reach current state: %w", err)
				}
				return s3Check(
					s3Expect(w.impl.replay(dispatched) == rolelease.ControlReplay{Step: rolelease.ControlStepInFlight}, "an id with no won start claim answers %+v, want in flight", w.impl.replay(dispatched)),
					s3Expect(started.State == rolelease.ControlStarted && w.impl.replay(started) == rolelease.ControlReplay{Step: rolelease.ControlStepEffectUnknown}, "the %s id that no write marked answers %+v, want effect unknown", started.State, w.impl.replay(started)),
					s3Expect(replay.Step == rolelease.ControlStepEffectUnknown && replay.Result == "", "the same id answers %+v, want effect unknown", replay),
					s3Expect(again != nil && w.actsOf(ctlKey(1)) == 1, "the frozen id ran %d acts (start answered %v)", w.actsOf(ctlKey(1)), again),
					s3Expect(w.actsOf(ctlKey(2)) == 1, "the new id ran %d acts", w.actsOf(ctlKey(2))),
				)
			})
		}},
		{"original-executor-result", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				if err := w.impl.onUnknown(w, ctx, 1); err != nil {
					return err
				}
				other := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-2", "released")
				frozen, _, _ := w.control(1)
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				changed := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "denied")
				done, _, _ := w.control(1)
				replay := w.impl.replay(done)
				return s3Check(
					s3Expect(errors.Is(other, errCtlStale) && frozen.State == rolelease.ControlEffectUnknown, "another executor's result answered %v and left %s", other, frozen.State),
					s3Expect(errors.Is(changed, rolelease.ErrControlResult), "a second result answered %v", changed),
					s3Expect(replay.Step == rolelease.ControlStepResult && replay.Result == "released", "the record replays %+v", replay),
				)
			})
		}},
		{"late-result", ctlLateResults},
	}
	faults := []recFault[s3Ctl]{
		{"invent-certainty", "uncertain", ctlWith(real, func(c *s3Ctl) {
			c.replay = func(r rolelease.ControlRecord) rolelease.ControlReplay {
				if r.State == rolelease.ControlEffectUnknown {
					return rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}
				}
				return rolelease.ReplayControl(r)
			}
		})},
		{"replay-an-unmarked-start-as-in-flight", "uncertain", ctlWith(real, ctlReplayInFlight)},
		{"replay-an-unmarked-start-as-in-flight", "late-result", ctlWith(real, ctlReplayInFlight)},
		{"result-from-another-executor", "original-executor-result", ctlWith(real, func(c *s3Ctl) { c.result = ctlResultFromAnyExecutor })},
		{"drop-a-late-result-whose-key-a-reset-deleted", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if !in.Operation.Found && in.Claim != nil && in.Generation == s3Gen {
					return rolelease.ControlResultDecision{Stale: true}, nil
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"write-a-late-result-without-matching-the-attempt", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); r != nil && r.StartedBy != nil {
					in.Attempt = rolelease.ControlAttempt{ID: r.AttemptID, Executor: *r.StartedBy}
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"refuse-the-original-executors-late-result-after-a-generation-change", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if in.Claim == nil {
					return rolelease.DecideControlResult(in)
				}
				if info, err := rolelease.ParseKey(in.Claim.Key); err == nil && info.Generation != s3Gen {
					return rolelease.ControlResultDecision{Stale: true}, nil
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"write-the-late-result-only-over-a-marked-record", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); !in.Operation.Found && r != nil && r.State == rolelease.ControlStarted && r.ClosedBy == "" {
					return rolelease.ControlResultDecision{Stale: true}, nil
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"accept-a-late-result-from-another-executor", "late-result", ctlWith(real, func(c *s3Ctl) { c.result = ctlResultFromAnyExecutor })},
		{"accept-a-late-result-from-another-instance-of-the-listener", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); r != nil && r.StartedBy != nil && r.StartedBy.Kind == in.Caller.Kind && r.StartedBy.Identity == in.Caller.Identity {
					in.Instance = r.StartedBy.Process
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"compare-the-stated-instance-without-the-verified-identity", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); r != nil && r.StartedBy != nil {
					in.Caller.Kind, in.Caller.Identity = r.StartedBy.Kind, r.StartedBy.Identity
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"take-the-identity-from-the-carried-attempt", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				in.Caller.Kind, in.Caller.Identity = in.Attempt.Executor.Kind, in.Attempt.Executor.Identity
				return rolelease.DecideControlResult(in)
			}
		})},
		{"compare-no-session", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); r != nil && r.StartedBy != nil {
					in.Caller.Session = r.StartedBy.Session
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"compare-the-verified-process", "late-result", ctlWith(real, ctlCompareVerifiedProcess)},
		{"accept-a-result-for-an-existing-key-from-a-loser", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if in.Operation.Found {
					return ctlResultFromAnyExecutor(in)
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"judge-a-caller-visible-result-by-its-first-connection", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if in.Operation.Found && in.Operation.Operation.Executor != in.Executor {
					in.Operation = rolelease.OperationRead{Key: in.Operation.Key, Absent: true}
				}
				return rolelease.DecideControlResult(in)
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func ctlReplayInFlight(c *s3Ctl) {
	c.replay = func(r rolelease.ControlRecord) rolelease.ControlReplay {
		if r.State == rolelease.ControlStarted {
			return rolelease.ControlReplay{Step: rolelease.ControlStepInFlight}
		}
		return rolelease.ReplayControl(r)
	}
}

func ctlLateResults(impl s3Ctl) error {
	recorded := rolelease.ControlAttempt{ID: ctlRequest(1).AttemptID, Executor: ctlExecutor("conn-1")}
	sibling := ctlSender{connection: "conn-1b", caller: ctlCaller("conn-1"), instance: "proc-conn-1-sibling", attempt: recorded}
	losers := []struct {
		name string
		from ctlSender
	}{
		{"another attempt", ctlSender{connection: "conn-1", caller: ctlCaller("conn-1"), instance: ctlInstance("conn-1"), attempt: rolelease.ControlAttempt{ID: "attempt-other", Executor: ctlExecutor("conn-1")}}},
		{"the losing instance", sibling},
		{"the restarted instance", ctlSender{connection: "conn-1r", caller: ctlCaller("conn-1"), instance: "proc-conn-1-restarted", attempt: recorded}},
		{"another listener", ctlSender{connection: "conn-x", caller: ctlCaller("conn-x"), instance: ctlInstance("conn-1"), attempt: recorded}},
		{"another session", ctlSender{connection: "conn-1", caller: rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: "listener-conn-1", Session: recSender}, instance: ctlInstance("conn-1"), attempt: recorded}},
	}
	var errs []error
	stays := func(context.Context, *ctlWorld) error { return nil }
	for _, run := range []struct {
		name       string
		generation uint64
		unknown    bool
		keyed      bool
		connection string
		after      func(ctx context.Context, w *ctlWorld) error
	}{
		{"reset", s3Gen, true, false, "conn-1", ctlClearingReset},
		{"key", s3Gen, true, true, "conn-1", stays},
		{"key-after-a-reconnect", s3Gen, true, true, "conn-1-again", stays},
		{"key-in-flight-after-a-reconnect", s3Gen, false, true, "conn-1-again", stays},
		{"drain", s3Gen, true, false, "conn-1", ctlDrainAndClose},
		{"drain-in-flight", s3Gen, false, false, "conn-1", ctlDrainAndClose},
		{"generation", s3Gen + 1, true, false, "conn-1", ctlGenerationMove},
		{"generation-in-flight", s3Gen + 1, false, false, "conn-1", ctlGenerationMove},
	} {
		errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
			if err := w.running(ctx, 1, "conn-1"); err != nil {
				return err
			}
			lostStart := w.startControlAs(ctx, 1, sibling)
			if run.unknown {
				if err := w.impl.onUnknown(w, ctx, 1); err != nil {
					return err
				}
			}
			if err := run.after(ctx, w); err != nil {
				return fmt.Errorf("%s: %w", run.name, err)
			}
			key := rolelease.AdmissionKey(run.generation, s3ID(1))
			checks := []error{s3Expect(lostStart != nil, "the losing instance's start claim landed")}
			for _, loser := range losers {
				before, landed := w.ctlKeys(ctx), len(w.journal.Landed())
				refused := w.send(ctx, run.generation, 1, loser.from, "denied")
				record, _, err := w.controlAt(key)
				checks = append(checks, err, s3Expect(errors.Is(refused, errCtlStale) && len(w.journal.Landed()) == landed && maps.Equal(before, w.ctlKeys(ctx)) && w.impl.replay(record) == rolelease.ControlReplay{Step: rolelease.ControlStepEffectUnknown},
					"%s: a real result from %s answered %v, wrote %t and left %s replaying %+v", run.name, loser.name, refused, len(w.journal.Landed()) != landed, record.State, w.impl.replay(record)))
			}
			before, landed := w.ctlKeys(ctx), len(w.journal.Landed())
			opened, _, _ := w.head()
			winner := ctlWinner(1, "conn-1")
			winner.connection = run.connection
			original := w.send(ctx, run.generation, 1, winner, "released")
			record, _, err := w.controlAt(key)
			if err != nil {
				return err
			}
			if run.keyed {
				head, _, _ := w.head()
				checks = append(checks, s3Expect(original == nil && len(w.journal.Landed()) == landed+1 && w.liveOp(ctlOpKey(s3ID(1))) == nil && opened.Open == 1 && head.Open == 0,
					"%s: the original executor's result while its key exists answered %v in %d batches and left the key %+v and open %d", run.name, original, len(w.journal.Landed())-landed, w.liveOp(ctlOpKey(s3ID(1))), head.Open))
			} else {
				checks = append(checks, s3Expect(errors.Is(original, errCtlStale) && len(w.journal.Landed()) == landed+1 && maps.Equal(before, w.ctlKeys(ctx)),
					"%s: the original executor's late result answered %v, landed %d batches and changed the ctl keys %t", run.name, original, len(w.journal.Landed())-landed, !maps.Equal(before, w.ctlKeys(ctx))))
			}
			return s3Check(append(checks,
				s3Expect(w.impl.replay(record) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "%s: %s replays %+v", run.name, key, w.impl.replay(record)),
				s3Expect(w.actsOf(ctlKey(1)) == 1, "%s: the act ran %d times", run.name, w.actsOf(ctlKey(1))),
			)...)
		}))
	}
	return s3Check(errs...)
}

func ctlClaimRecord(in rolelease.ControlResultInput) *rolelease.ControlRecord {
	if in.Claim == nil {
		return nil
	}
	r, err := rolelease.DecodeAdmissionRecord(in.Claim.Key, in.Claim.Read.Value)
	if err != nil || r.Control == nil {
		return nil
	}
	return r.Control
}

func ctlResultFromAnyExecutor(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
	if r := ctlClaimRecord(in); r != nil && r.StartedBy != nil {
		in.Caller.Kind, in.Caller.Identity, in.Instance = r.StartedBy.Kind, r.StartedBy.Identity, r.StartedBy.Process
		in.Attempt = rolelease.ControlAttempt{ID: r.AttemptID, Executor: *r.StartedBy}
	}
	if in.Operation.Found {
		in.Executor = in.Operation.Operation.Executor
	}
	return rolelease.DecideControlResult(in)
}

func ctlCompareVerifiedProcess(c *s3Ctl) {
	c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
		in.Instance = in.Caller.Process
		return rolelease.DecideControlResult(in)
	}
}

func ctlGenerationMove(ctx context.Context, w *ctlWorld) error { return w.generationMove(ctx) }

func ctlClearingReset(ctx context.Context, w *ctlWorld) error {
	w.ended[ctlOpKey(s3ID(1))] = true
	reset := s3Hex(0x7100)
	if err := w.startReset(ctx, reset, s3ID(1), "conn-r"); err != nil {
		return err
	}
	return w.resetResult(ctx, reset, s3ID(1), "conn-r")
}

func ctlAnswer(listing rolelease.Listing) rolelease.DrainAnswer {
	entries := slices.SortedFunc(slices.Values(listing.Entries), func(a, b rolelease.Entry) int { return cmp.Compare(a.Revision, b.Revision) })
	var answer rolelease.DrainAnswer
	var last uint64
	for _, e := range entries {
		answer.Messages = append(answer.Messages, rolelease.DrainMessage{Entry: e, Previous: last})
		last = e.Revision
	}
	answer.End = &rolelease.DrainEnd{Last: last}
	return answer
}

func ctlDrainAndClose(ctx context.Context, w *ctlWorld) error {
	ack, err := w.closeHead(ctx)
	if err != nil {
		return err
	}
	w.ended[ctlOpKey(s3ID(1))] = true
	listing, err := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
	if err != nil {
		return err
	}
	drained, err := ctlReset(w.impl.drain(s3Gen, recRole, recActivation, ack, ctlAnswer(listing), w.ended, rolelease.DrainState{}))
	if err != nil {
		return err
	}
	if !drained.Complete {
		return errors.New("the drain did not complete over the ended key")
	}
	batch, err := w.impl.drainDelete(s3Gen, recRole, recActivation, drained)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	record, _, err := w.control(1)
	if err != nil {
		return err
	}
	if record.State != rolelease.ControlEffectUnknown {
		return w.close(ctx, 1, recActivation)
	}
	err = w.stageClose(ctx, 1, recActivation)
	return s3Expect(errors.Is(err, rolelease.ErrRecordState), "the move decided a record that its lost answer froze already: %v", err)
}

var ctlClaimReset = rolelease.LegacyBase{Revision: 812}

func ctlReset(drain rolelease.DrainState, err error) (rolelease.DrainState, error) {
	if err != nil {
		return drain, err
	}
	return drain.WithReset(ctlClaimReset)
}

func TestControlIdsFreezeAcrossActivationAndGeneration(t *testing.T) {
	real := realCtl()
	rows := []recRow[s3Ctl]{
		{"activation", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				w.nctl = 10
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				if err := w.running(ctx, 2, "conn-2"); err != nil {
					return err
				}
				if err := s3Check(w.admit(ctx, 3), w.dispatchClaim(ctx, 3)); err != nil {
					return err
				}
				if err := s3Check(w.stageClose(ctx, 2, recActivation), w.stageClose(ctx, 3, recActivation), w.impl.onUnknown(w, ctx, 2)); err != nil {
					return err
				}
				before2, _, _ := w.control(2)
				knownErr, frozenErr := w.stageClose(ctx, 1, recActivation), w.stageClose(ctx, 2, recActivation)
				if err := s3Check(w.applyClose(ctx, 2, recActivation), w.applyClose(ctx, 3, recActivation)); err != nil {
					return err
				}
				known, _, _ := w.control(1)
				frozen, _, _ := w.control(2)
				closed, _, _ := w.control(3)
				changed := ctlRequest(2)
				changed.AttemptID = "attempt-new"
				r2, _ := w.leases.Peek(ctlKey(2))
				rec2, _ := rolelease.DecodeAdmissionRecord(ctlKey(2), r2.Value)
				return s3Check(
					s3Expect(errors.Is(knownErr, rolelease.ErrRecordState) && errors.Is(frozenErr, rolelease.ErrRecordState), "the move decided the known result or the frozen id: %v, %v", knownErr, frozenErr),
					s3Expect(w.impl.replay(known) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "the known id replays %+v", w.impl.replay(known)),
					s3Expect(w.impl.replay(frozen).Step == rolelease.ControlStepEffectUnknown, "the uncertain id replays %+v", w.impl.replay(frozen)),
					s3Expect(frozen.AttemptID == before2.AttemptID && frozen.StartedBy != nil && before2.StartedBy != nil && *frozen.StartedBy == *before2.StartedBy && frozen.StartedAt.Equal(before2.StartedAt) && frozen.Digest == before2.Digest && frozen.Owner == before2.Owner, "the move changed the uncertain id's bindings: %+v from %+v", frozen, before2),
					s3Expect(w.impl.check(rec2, ctlRequest(2)) == nil && w.impl.check(rec2, changed) != nil, "the binding checks changed across the move"),
					s3Expect(w.impl.replay(closed).Step == rolelease.ControlStepFresh, "the never-started id replays %+v", w.impl.replay(closed)),
					s3Expect(w.actsOf(ctlKey(1)) == 1 && w.actsOf(ctlKey(2)) == 1 && w.actsOf(ctlKey(3)) == 0, "acts %v", w.acts),
				)
			})
		}},
		{"full-store", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				w.leases.SetMaxBytes(w.leases.StoredBytes())
				err := w.running(ctx, 2, "conn-2")
				_, recorded := w.leases.Peek(ctlKey(2))
				return s3Check(s3Expect(errors.Is(err, rolelease.ErrStoreFull) && !recorded, "the full store answered %v with a record %t", err, recorded), s3Expect(w.actsOf(ctlKey(2)) == 0, "the refused control acted"))
			})
		}},
		{"generation", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				w.nctl = 10
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				if err := w.running(ctx, 2, "conn-2"); err != nil {
					return err
				}
				if err := w.impl.onUnknown(w, ctx, 2); err != nil {
					return err
				}
				if err := w.admit(ctx, 3); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 3); err != nil {
					return err
				}
				if err := w.close(ctx, 3, recActivation); err != nil {
					return err
				}
				before := map[int][]byte{}
				for n := 1; n <= 3; n++ {
					e, _ := w.leases.Peek(ctlKey(n))
					before[n] = e.Value
				}
				if err := w.generationMove(ctx); err != nil {
					return err
				}
				replays := map[int]rolelease.ControlReplay{
					1: {Step: rolelease.ControlStepResult, Result: "released"},
					2: {Step: rolelease.ControlStepEffectUnknown},
					3: {Step: rolelease.ControlStepFresh},
				}
				var errs []error
				for n := 1; n <= 3; n++ {
					key := rolelease.AdmissionKey(s3Gen+1, s3ID(n))
					e, ok := w.leases.Peek(key)
					if !ok || !bytes.Equal(e.Value, before[n]) {
						errs = append(errs, fmt.Errorf("the move carried id %d as %q, not its record %q byte for byte", n, e.Value, before[n]))
						continue
					}
					r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
					if err != nil {
						return err
					}
					changed := ctlRequest(n)
					changed.AttemptID = "attempt-new"
					errs = append(errs,
						s3Expect(w.impl.replay(*r.Control) == replays[n], "id %d replays %+v in the new generation, want %+v", n, w.impl.replay(*r.Control), replays[n]),
						s3Expect(w.impl.check(r, ctlRequest(n)) == nil && w.impl.check(r, changed) != nil, "the binding checks of id %d changed across the generation move", n))
				}
				return s3Check(append(errs, s3Expect(w.actsOf(ctlKey(1)) == 1 && w.actsOf(ctlKey(2)) == 1 && w.actsOf(ctlKey(3)) == 0, "acts %v", w.acts))...)
			})
		}},
		{"send-purge", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				w.nctl = 10
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				if err := w.running(ctx, 2, "conn-2"); err != nil {
					return err
				}
				if err := w.impl.onUnknown(w, ctx, 2); err != nil {
					return err
				}
				unleased, route := s3NewAt(s3Key(4), s3Send("pub-4")), legacyRoute(w.leases, s3Gen)
				unleased.Lease = rolelease.RoleRecord{Key: route.Lease.Key, State: rolelease.RecordAbsent}
				_, refusal, err := rolelease.AdmitRefusal(s3Send("pub-4"), unleased, &route, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, refusal); err != nil {
					return err
				}
				admitted, err := w.leases.Get(ctx, s3Key(4))
				if err != nil {
					return err
				}
				reply, err := rolelease.AnswerSendRetry(s3Key(4), admitted, s3Retry(), time.Now())
				if err != nil || reply.Step != rolelease.RetryPersistAnswer || reply.Write == nil {
					return fmt.Errorf("the refused SEND's first answer has step %s: %v", reply.Step, err)
				}
				if err := w.apply(ctx, *reply.Write); err != nil {
					return err
				}
				before := map[int][]byte{}
				for _, n := range []int{1, 2} {
					e, _ := w.leases.Peek(ctlKey(n))
					before[n] = e.Value
				}
				head, _, _ := w.head()
				early, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				gone, _ := w.leases.Peek(s3Key(4))
				errs := []error{
					s3Expect(early == 0 && purged == 1 && gone.Deleted, "the purge removed %d records inside the window and %d past it, leaving the SEND deleted %t", early, purged, gone.Deleted),
				}
				replays := map[int]rolelease.ControlReplay{1: {Step: rolelease.ControlStepResult, Result: "released"}, 2: {Step: rolelease.ControlStepEffectUnknown}}
				for _, n := range []int{1, 2} {
					e, ok := w.leases.Peek(ctlKey(n))
					if !ok || e.Deleted || !bytes.Equal(e.Value, before[n]) {
						errs = append(errs, fmt.Errorf("the SEND purge left id %d as %q, not its record %q", n, e.Value, before[n]))
						continue
					}
					control, _, err := w.control(n)
					errs = append(errs, err, s3Expect(w.impl.replay(control) == replays[n], "id %d replays %+v past the SEND purge", n, w.impl.replay(control)))
				}
				after, _, _ := w.head()
				return s3Check(append(errs,
					s3Expect(head != nil && after != nil && *after == *head && w.liveOp(ctlOpKey(s3ID(2))) != nil, "the SEND purge changed the head %+v to %+v or the effect-unknown key", head, after))...)
			})
		}},
		{"result-before-close", func(impl s3Ctl) error {
			var errs []error
			for _, closeFirst := range []bool{false, true} {
				errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
					if err := w.running(ctx, 1, "conn-1"); err != nil {
						return err
					}
					if err := w.stageClose(ctx, 1, recActivation); err != nil {
						return err
					}
					if closeFirst {
						if err := w.applyClose(ctx, 1, recActivation); err != nil {
							return err
						}
					}
					if err := w.send(ctx, s3Gen, 1, ctlWinner(1, "conn-1"), "released"); err != nil {
						return fmt.Errorf("close first %t: the original executor's late result answered %v", closeFirst, err)
					}
					if err := w.applyClose(ctx, 1, recActivation); err != nil {
						return err
					}
					done, _, err := w.control(1)
					return s3Check(err,
						s3Expect(done.State == rolelease.ControlDone && done.Result == "released" && done.ClosedBy == map[bool]string{false: "", true: recActivation}[closeFirst], "close first %t: the record is %s with result %q and close %q", closeFirst, done.State, done.Result, done.ClosedBy),
						s3Expect(w.impl.replay(done) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "close first %t: the id replays %+v", closeFirst, w.impl.replay(done)))
				}))
			}
			return s3Check(errs...)
		}},
	}
	faults := []recFault[s3Ctl]{
		{"reset-an-id-in-the-move", "activation", ctlWith(real, func(c *s3Ctl) {
			c.moveApply = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || r.Control.State != rolelease.ControlEffectUnknown {
					return rolelease.ApplyMoveControl(key, read, a)
				}
				fresh := rolelease.ControlRecord{ID: r.Control.ID, State: rolelease.ControlAdmitted, Command: r.Control.Command, Digest: r.Control.Digest, Owner: r.Control.Owner, Scope: r.Control.Scope, Role: r.Control.Role, AttemptID: r.Control.AttemptID}
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &fresh})
				b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteControlClose}, rolelease.UpdateOp(key, value, read.Revision))
				return &b, err
			}
		})},
		{"reset-an-id-in-the-move", "generation", ctlWith(real, func(c *s3Ctl) {
			c.moveCopy = ctlCopyRewrite(func(r rolelease.ControlRecord) *rolelease.ControlRecord {
				if r.State != rolelease.ControlEffectUnknown {
					return &r
				}
				return &rolelease.ControlRecord{ID: r.ID, State: rolelease.ControlAdmitted, Command: r.Command, Digest: r.Digest, Owner: r.Owner, Scope: r.Scope, Role: r.Role, AttemptID: r.AttemptID}
			})
		})},
		{"purge-an-id-in-the-move", "generation", ctlWith(real, func(c *s3Ctl) {
			c.moveCopy = ctlCopyRewrite(func(r rolelease.ControlRecord) *rolelease.ControlRecord {
				if r.State == rolelease.ControlDone {
					return nil
				}
				return &r
			})
		})},
		{"purge-an-id-with-the-sends", "send-purge", ctlWith(real, func(c *s3Ctl) {
			c.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Control != nil {
					return rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, read.Revision)), nil
				}
				return rolelease.PurgeSendRecord(key, read, index, group, lease, now)
			}
		})},
		{"close-effect-unknown-over-a-recorded-result", "result-before-close", ctlWith(real, func(c *s3Ctl) {
			c.moveApply = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || r.Control.State != rolelease.ControlDone {
					return rolelease.ApplyMoveControl(key, read, a)
				}
				closed := *r.Control
				closed.State, closed.Result, closed.ClosedBy = rolelease.ControlEffectUnknown, "", recActivation
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &closed})
				b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteControlClose}, rolelease.UpdateOp(key, value, read.Revision))
				return &b, err
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func TestControlKindOwnerAndCommandReuseFailsClosed(t *testing.T) {
	real := realCtl()
	rows := []recRow[s3Ctl]{
		{"cross-kind", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				imported := rolelease.SendRecord{
					State: rolelease.SendAccepting, PublicationID: ctlID(1), OriginSubject: s3Origin, StatedSender: recSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
					Role: recRole, Project: recProject, Path: rolelease.PathCanonical, Message: s3Envelope, CreatedAt: time.Now().UTC(),
					Anchor: &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 5, StoredAt: time.Now().UTC().Add(-time.Hour)},
				}
				importKey := rolelease.AdmissionKey(s3Gen, rolelease.ImportedKeyHash(ctlID(1)))
				importValue, err := rolelease.EncodeAdmissionRecord(importKey, rolelease.AdmissionRecord{Send: &imported})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteNewAdmission}, rolelease.CreateOp(importKey, importValue))); err != nil {
					return err
				}
				admitted := w.admit(ctx, 1)
				controlEntry, _ := w.leases.Peek(ctlKey(1))
				control, controlErr := rolelease.DecodeAdmissionRecord(ctlKey(1), controlEntry.Value)
				landed := len(w.journal.Landed())
				_, controlUnderImport := rolelease.DecodeAdmissionRecord(importKey, controlEntry.Value)
				_, importUnderControl := rolelease.DecodeAdmissionRecord(ctlKey(1), importValue)
				kept, _ := w.leases.Peek(importKey)
				return s3Check(
					s3Expect(admitted == nil && importKey != ctlKey(1) && controlErr == nil && w.impl.check(control, ctlRequest(1)) == nil, "the CONTROL of id %q beside its import answered %v under %s (%v)", ctlID(1), admitted, ctlKey(1), controlErr),
					s3Expect(bytes.Equal(kept.Value, importValue), "the CONTROL admission changed the imported record under %s", importKey),
					s3Expect(errors.Is(controlUnderImport, rolelease.ErrMalformed) && errors.Is(importUnderControl, rolelease.ErrMalformed), "the CONTROL record under the imported key decoded with %v and the imported record under the CONTROL key with %v", controlUnderImport, importUnderControl),
					s3Expect(len(w.journal.Landed()) == landed, "a refused read wrote something"),
				)
			})
		}},
		{"changed-binding", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				e, _ := w.leases.Peek(ctlKey(1))
				r, _ := rolelease.DecodeAdmissionRecord(ctlKey(1), e.Value)
				changes := map[string]func(*rolelease.ControlRequest){
					"owner": func(q *rolelease.ControlRequest) { q.Owner.Identity = "operator-2" },
					"scope": func(q *rolelease.ControlRequest) { q.Scope = []string{"INFRA", "OTHER"} },
					"role":  func(q *rolelease.ControlRequest) { q.Role = "INFRA.builder" },
					"arguments": func(q *rolelease.ControlRequest) {
						q.Command += " "
						q.Digest = rolelease.ControlCommandDigest(q.Command)
					},
					"digest":  func(q *rolelease.ControlRequest) { q.Digest = recDigest },
					"attempt": func(q *rolelease.ControlRequest) { q.AttemptID = "attempt-9" },
				}
				errs := []error{s3Expect(w.impl.check(r, ctlRequest(1)) == nil, "the same request is refused")}
				for name, change := range changes {
					req := ctlRequest(1)
					change(&req)
					errs = append(errs, s3Expect(errors.Is(w.impl.check(r, req), rolelease.ErrAdmissionReuse), "a changed %s is taken", name))
				}
				return s3Check(errs...)
			})
		}},
		{"crashes", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				steps := []struct {
					name  string
					step  func() error
					state rolelease.ControlState
				}{
					{"admission", func() error { return w.admit(ctx, 1) }, rolelease.ControlAdmitted},
					{"dispatch claim", func() error { return w.dispatchClaim(ctx, 1) }, rolelease.ControlDispatched},
					{"start claim", func() error { return w.startControl(ctx, 1, "conn-1") }, rolelease.ControlStarted},
					{"uncertainty", func() error { return w.impl.onUnknown(w, ctx, 1) }, rolelease.ControlEffectUnknown},
					{"real result", func() error { return w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released") }, rolelease.ControlDone},
				}
				var errs []error
				for _, s := range steps {
					w.leases.LoseNextAnswer()
					lost := s.step()
					record, _, err := w.control(1)
					errs = append(errs, err, s3Expect(errors.Is(lost, rolelease.ErrAnswerLost) && record.State == s.state, "after the lost %s answer (%v) the record is %s", s.name, lost, record.State))
					if s.name == "start claim" {
						w.act(ctlKey(1))
					}
					if s.name != "admission" && s.name != "real result" {
						errs = append(errs, s3Expect(s.step() != nil, "the %s ran again after its lost answer", s.name))
					}
				}
				head, _, _ := w.head()
				errs = append(errs, s3Expect(w.actsOf(ctlKey(1)) == 1, "the act ran %d times", w.actsOf(ctlKey(1))), s3Expect(head != nil && head.Open == 0, "the head holds %+v after the result", head))
				errs = append(errs, w.admit(ctx, 2), w.dispatchClaim(ctx, 2))
				w.leases.LoseNextAnswer()
				lost := w.prepare(ctx)
				landed := len(w.journal.Landed())
				again := w.prepare(ctx)
				prepared, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
				closed, _, _ := w.head()
				errs = append(errs, err,
					s3Expect(errors.Is(lost, rolelease.ErrAnswerLost) && prepared.State == rolelease.RecordPrepared && closed != nil && closed.Closed == recActivation, "after the lost prepare answer (%v) the role reads %s with the head %+v", lost, prepared.State, closed),
					s3Expect(again == nil && len(w.journal.Landed()) == landed, "the prepare ran again after its lost answer: %v", again))
				startedAfter, admittedAfter := w.startControl(ctx, 2, "conn-2"), w.admit(ctx, 3)
				known, _, _ := w.control(1)
				waiting, _, _ := w.control(2)
				return s3Check(append(errs,
					s3Expect(errors.Is(startedAfter, rolelease.ErrControlUnavailable) && waiting.State == rolelease.ControlDispatched && w.actsOf(ctlKey(2)) == 0, "a CONTROL after the prepare's lost answer started: %v, %s", startedAfter, waiting.State),
					s3Expect(errors.Is(admittedAfter, rolelease.ErrConflictingPreparation), "a CONTROL after the prepare's lost answer was admitted: %v", admittedAfter),
					s3Expect(w.impl.replay(known) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "the known id replays %+v after the prepare", w.impl.replay(known)))...)
			})
		}},
	}
	faults := []recFault[s3Ctl]{
		{"skip-the-binding-checks", "changed-binding", ctlWith(real, func(c *s3Ctl) {
			c.check = func(rolelease.AdmissionRecord, rolelease.ControlRequest) error { return nil }
		})},
	}
	recRunRows(t, real, rows, faults)
}

func TestLegacyControlSerializationDecisions(t *testing.T) {
	real := realCtl()
	rows := []recRow[s3Ctl]{
		{"start", func(impl s3Ctl) error {
			var errs []error
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				absent, _, _ := w.head()
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(1), "conn-2"); err != nil {
					return err
				}
				head, _, _ := w.head()
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				record, _, _ := w.control(1)
				second, _, _ := w.head()
				return s3Check(
					s3Expect(absent == nil && head != nil && head.Open == 1 && w.liveOp(ctlOpKey(ctlMaintenance(1))) != nil, "the first start over an absent head left head %+v", head),
					s3Expect(record.State == rolelease.ControlStarted && record.StartedBy != nil && *record.StartedBy == ctlExecutor("conn-1"),
						"the start claim left %s with executor %+v; want the stated instance %q as its process, not the verified process %q", record.State, record.StartedBy, ctlInstance("conn-1"), ctlCaller("conn-1").Process),
					s3Expect(second.Open == 2 && w.liveOp(ctlOpKey(s3ID(1))) != nil, "the second start left open %d", second.Open))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 1); err != nil {
					return err
				}
				_, read, _ := w.control(1)
				before, _, _ := w.head()
				landed := len(w.journal.Landed())
				claim := rolelease.ControlClaim{Key: ctlKey(1), Read: read, At: time.Now().UTC()}
				batch, refused := w.startAs(ctx, rolelease.ControlOperation{ID: s3ID(1), Kind: rolelease.ControlOperationCaller, Executor: "conn-1"}, ctlCaller("conn-1"), "", &claim)
				if refused == nil {
					if err := w.apply(ctx, batch); err != nil {
						return err
					}
					w.act(ctlKey(1))
				}
				head, _, _ := w.head()
				after, _, _ := w.control(1)
				return s3Check(
					s3Expect(errors.Is(refused, rolelease.ErrInvalidRequest), "a start that states no instance answered %v", refused),
					s3Expect(len(w.journal.Landed()) == landed && *head == *before && w.liveOp(ctlOpKey(s3ID(1))) == nil, "a start that states no instance changed the head from %+v to %+v or wrote its key", before, head),
					s3Expect(after.State == rolelease.ControlDispatched && after.StartedBy == nil && w.actsOf(ctlKey(1)) == 0, "a start that states no instance left %+v and acted %d times", after, w.actsOf(ctlKey(1))),
				)
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 2 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
						return err
					}
					w.ended[ctlOpKey(ctlMaintenance(n))] = true
				}
				if err := w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r"); err != nil {
					return err
				}
				w.ended[ctlOpKey(ctlMaintenance(9))] = true
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(2), "conn"); err != nil {
					return fmt.Errorf("open at N_ctl-1 beside an ended clearing reset refused a start: %w", err)
				}
				head, _, _ := w.head()
				atCap := w.startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(3), "conn")
				return s3Check(s3Expect(head.Open == w.nctl && head.Clearing == ctlMaintenance(9), "the start left open %d and clearing %q; want N_ctl=%d beside the ended reset", head.Open, head.Clearing, w.nctl),
					s3Expect(ctlUnavailable(atCap), "a start at N_ctl answered %v", atCap))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				head, _ := rolelease.PrepareControlHead(nil, recActivation)
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), head)
				w.leases.Put(ctlHeadKey(), value)
				closed := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(1), "conn")
				return s3Expect(ctlUnavailable(closed), "a start while closed answered %v", closed)
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				w.nctl = 5
				for n := range 5 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
						return err
					}
				}
				w.nctl = 3
				over := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(8), "conn")
				if err := w.resultOf(ctx, 0, ctlOpKey(ctlMaintenance(0)), "conn", "ok"); err != nil {
					return err
				}
				lowered, _, _ := w.head()
				for n := 1; n < 5; n++ {
					w.ended[ctlOpKey(ctlMaintenance(n))] = true
				}
				w.nctl = rolelease.MaxControlOpen + 1
				uncollectable := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(8), "conn")
				w.nctl = rolelease.MaxControlOpen
				atMost := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(8), "conn")
				if err := errors.Join(atMost, w.resultOf(ctx, 0, ctlOpKey(ctlMaintenance(8)), "conn", "ok")); err != nil {
					return err
				}
				w.nctl = 3
				reset := w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(1), "conn-r")
				placed, _, _ := w.head()
				return s3Check(s3Expect(errors.Is(uncollectable, rolelease.ErrInvalidRequest), "a start with N_ctl above the most that one answer can show answered %v", uncollectable),
					s3Expect(ctlUnavailable(over), "a start over a head of N_ctl+2 answered %v", over), s3Expect(lowered.Open == 4, "the result left open %d", lowered.Open),
					s3Expect(reset == nil && placed.Clearing == ctlMaintenance(9) && placed.Open == 4, "the clearing reset over the high head answered %v and left %+v", reset, placed))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				first, err := w.startBatch(ctx, rolelease.ControlOperation{ID: ctlMaintenance(1), Kind: rolelease.ControlOperationRenewal, Executor: "a"}, nil)
				if err != nil {
					return err
				}
				second, err := w.startBatch(ctx, rolelease.ControlOperation{ID: ctlMaintenance(2), Kind: rolelease.ControlOperationRenewal, Executor: "b"}, nil)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, first); err != nil {
					return err
				}
				lost := w.apply(ctx, second)
				reread := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(2), "b")
				head, _, _ := w.head()
				return s3Check(s3Expect(errors.Is(lost, rolelease.ErrConditionFailed), "the second start on the same head answered %v", lost), s3Expect(reread == nil && head.Open == 2, "the reread start answered %v with open %d", reread, head.Open))
			}))
			return s3Check(errs...)
		}},
		{"start-members", ctlStartMembers},
		{"stale-operations", func(impl s3Ctl) error {
			return s3Check(ctlBubble(impl, ctlListWithoutTheReset), ctlBubble(impl, ctlListWithoutALiveKey), ctlBubble(impl, ctlListOlderThanTheHead), ctlBubble(impl, ctlListOfOtherKeys))
		}},
		{"prepare", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				readHead, _, _ := w.head()
				prepared, err := rolelease.PrepareControlHead(readHead, recActivation)
				if err != nil {
					return err
				}
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(1), "early"); err != nil {
					return err
				}
				staleStart, err := w.startBatch(ctx, rolelease.ControlOperation{ID: ctlMaintenance(2), Kind: rolelease.ControlOperationRenewal, Executor: "late"}, nil)
				if err != nil {
					return err
				}
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), prepared)
				stalePrepare := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.CreateOp(ctlHeadKey(), value)))
				if _, err := w.closeHead(ctx); err != nil {
					return err
				}
				afterPrepare := w.apply(ctx, staleStart)
				drainSet := w.ops(ctx)
				head, revision, _ := w.head()
				reopenedAt := time.Now().UTC()
				aborted, err := rolelease.AbortControlHead(*head, recActivation, reopenedAt)
				if err != nil {
					return err
				}
				value, _ = rolelease.EncodeControlHead(ctlHeadKey(), aborted)
				if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.UpdateOp(ctlHeadKey(), value, revision))); err != nil {
					return err
				}
				reopened, _, _ := w.head()
				return s3Check(
					s3Expect(errors.Is(stalePrepare, rolelease.ErrConditionFailed), "the prepare on the head read before a start answered %v", stalePrepare),
					s3Expect(errors.Is(afterPrepare, rolelease.ErrConditionFailed), "a start read before the prepare committed after it: %v", afterPrepare),
					s3Expect(len(drainSet) == 1 && drainSet[0].Key == ctlOpKey(ctlMaintenance(1)), "the drain set is %+v", drainSet),
					s3Expect(reopened.Closed == "" && reopened.ReopenedAt.Equal(reopenedAt) && reopened.Open == 1 && len(w.ops(ctx)) == 1, "the abort left %+v with %d keys", reopened, len(w.ops(ctx))),
				)
			})
		}},
		{"result", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				if err := w.running(ctx, 2, "conn-2"); err != nil {
					return err
				}
				in, err := w.resultInput(s3Gen, 1, ctlOpKey(s3ID(1)), ctlWinner(1, "conn-1"), "released")
				if err != nil {
					return err
				}
				in.Claim = nil
				unclaimed, refused := w.impl.result(in)
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return fmt.Errorf("the real result of a start whose verified process %q differs from its stated instance %q: %w", ctlCaller("conn-1").Process, ctlInstance("conn-1"), err)
				}
				if err := w.impl.onUnknown(w, ctx, 2); err != nil {
					return err
				}
				head, _, _ := w.head()
				done, _, _ := w.control(1)
				return s3Check(
					s3Expect(refused != nil && unclaimed.Batch == nil, "a caller-visible key's result without its record's claim test answered %+v, %v", unclaimed, refused),
					s3Expect(w.liveOp(ctlOpKey(s3ID(1))) == nil && done.State == rolelease.ControlDone && done.Result == "released", "the real result kept its key or left the record %s with %q", done.State, done.Result),
					s3Expect(w.liveOp(ctlOpKey(s3ID(2))) != nil, "the effect-unknown answer deleted its key"),
					s3Expect(head.Open == 1, "open is %d, want 1", head.Open))
			})
		}},
		{"clearing-reset", func(impl s3Ctl) error {
			return s3Check(
				ctlBubble(impl, ctlResetPlace),
				ctlBubble(impl, ctlResetWhileClosed),
				ctlBubble(impl, ctlResetBelowCap),
				ctlBubble(impl, ctlResetTakeover),
				ctlBubble(impl, ctlResetReplacement),
				ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error { return ctlResetClearedKey(ctx, w, false) }),
				ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error { return ctlResetClearedKey(ctx, w, true) }),
			)
		}},
		{"result-members", ctlResultMembers},
		{"starter", ctlStoresItsStarter},
		{"another-principal", func(impl s3Ctl) error {
			return ctlRefusesSenders(impl, true, map[string]func(*ctlSender){
				"another identity": func(from *ctlSender) { from.caller.Identity = "executor-2" },
				"another kind":     func(from *ctlSender) { from.caller.Kind = rolelease.CallerDispatch },
				"another session":  func(from *ctlSender) { from.caller.Session = recSender },
			})
		}},
		{"another-process", func(impl s3Ctl) error {
			return ctlRefusesSenders(impl, true, map[string]func(*ctlSender){"another process": func(from *ctlSender) { from.instance = "proc-2" }})
		}},
		{"another-attempt", func(impl s3Ctl) error {
			return ctlRefusesSenders(impl, false, map[string]func(*ctlSender){"another attempt": func(from *ctlSender) { from.connection = "conn-2" }})
		}},
		{"unknown-starter", ctlUnknownStarter},
		{"end", ctlEndMembers},
		{"stale-end", ctlStaleEnd},
		{"repeated-end", ctlRepeatedEnd},
		{"lost-end-answer", ctlLostEndAnswer},
		{"stored-end-in-a-start", ctlStoredEndInAStart},
		{"stored-end-in-a-drain", ctlStoredEndInADrain},
		{"drain", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 3 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
						return err
					}
					w.ended[ctlOpKey(ctlMaintenance(n))] = true
				}
				reset := ctlMaintenance(9)
				if err := w.startReset(ctx, reset, ctlMaintenance(2), "conn-r"); err != nil {
					return err
				}
				before, _ := w.leases.List(ctx)
				ack, err := w.closeHead(ctx)
				if err != nil {
					return err
				}
				if err := w.resultOf(ctx, 0, ctlOpKey(ctlMaintenance(0)), "conn", "ok"); err != nil {
					return err
				}
				keys := func() rolelease.Listing {
					listing, _ := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
					return listing
				}
				answer := func() rolelease.DrainAnswer { return ctlAnswer(keys()) }
				changed := func(change func(a *rolelease.DrainAnswer)) rolelease.DrainAnswer {
					a := answer()
					change(&a)
					return a
				}
				withoutHead := keys()
				withoutHead.Entries = slices.DeleteFunc(slices.Clone(withoutHead.Entries), func(e rolelease.Entry) bool { return e.Key == ctlHeadKey() })
				last := len(answer().Messages) - 1
				only := func(keep func(e rolelease.Entry) bool, more ...rolelease.Entry) rolelease.DrainAnswer {
					listing := keys()
					listing.Entries = append(slices.DeleteFunc(slices.Clone(listing.Entries), func(e rolelease.Entry) bool { return !keep(e) }), more...)
					return ctlAnswer(listing)
				}
				without := func(key string, more ...rolelease.Entry) rolelease.DrainAnswer {
					return only(func(e rolelease.Entry) bool { return e.Key != key }, more...)
				}
				first, second := ctlOpKey(ctlMaintenance(1)), ctlOpKey(ctlMaintenance(2))
				again, _ := w.leases.Peek(first)
				uncounted, err := rolelease.EncodeControlOperation(ctlOpKey(ctlMaintenance(7)), rolelease.ControlOperation{ID: ctlMaintenance(7), Kind: rolelease.ControlOperationRenewal, Executor: "conn"})
				if err != nil {
					return err
				}
				held, err := w.headRead()
				if err != nil {
					return err
				}
				unnamed := held.Head
				unnamed.Clearing = ""
				unnamedValue, err := rolelease.EncodeControlHead(ctlHeadKey(), unnamed)
				if err != nil {
					return err
				}
				later := keys().LastSequence + 1
				again.Revision = later
				const most = 1024
				markers := func(n int) []rolelease.Entry {
					entries := make([]rolelease.Entry, n)
					for i := range entries {
						entries[i] = rolelease.Entry{Key: ctlOpKey(s3Hex(0xd000 + i)), Revision: later + 1 + uint64(i), Deleted: true}
					}
					return entries
				}
				var errs []error
				for name, a := range map[string]rolelease.DrainAnswer{
					"predating": ctlAnswer(before), "headless": ctlAnswer(withoutHead),
					"endless":                            changed(func(a *rolelease.DrainAnswer) { a.End = nil }),
					"held-back":                          changed(func(a *rolelease.DrainAnswer) { a.End.Pending = 1 }),
					"cut-off":                            changed(func(a *rolelease.DrainAnswer) { a.Messages = a.Messages[:last] }),
					"with-a-gap":                         changed(func(a *rolelease.DrainAnswer) { a.Messages = slices.Delete(a.Messages, last-1, last) }),
					"out-of-order":                       changed(func(a *rolelease.DrainAnswer) { slices.Reverse(a.Messages) }),
					"joined":                             changed(func(a *rolelease.DrainAnswer) { a.Messages[last].Previous = 0 }),
					"head-alone":                         only(func(e rolelease.Entry) bool { return e.Key == ctlHeadKey() }),
					"short-of-a-counted-key":             without(first),
					"with-an-uncounted-key":              without("", rolelease.Entry{Key: ctlOpKey(ctlMaintenance(7)), Value: uncounted, Revision: later}),
					"with-another-roles-key":             without("", rolelease.Entry{Key: rolelease.ControlOperationKey(s3Gen, "INFRA.tester", ctlMaintenance(7)), Value: uncounted, Revision: later}),
					"one-key-twice-in-place-of-another":  without(second, again),
					"short-of-the-clearing-resets-key":   without(ctlOpKey(reset)),
					"beside-a-reset-that-clearing-omits": without(ctlHeadKey(), rolelease.Entry{Key: ctlHeadKey(), Value: unnamedValue, Revision: later}),
					"past-the-servers-limit":             without("", markers(most-last)...),
				} {
					_, err := w.impl.drain(s3Gen, recRole, recActivation, ack, a, w.ended, rolelease.DrainState{})
					errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrDrainAnswer), "the %s answer counted: %v", name, err))
				}
				_, other := w.impl.drain(s3Gen, recRole, recOtherMove, ack, answer(), w.ended, rolelease.DrainState{})
				open, err := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(), w.ended, rolelease.DrainState{})
				if err != nil {
					return err
				}
				w.ended[ctlOpKey(reset)] = true
				full, err := w.impl.drain(s3Gen, recRole, recActivation, ack, without("", markers(most-last-1)...), w.ended, rolelease.DrainState{})
				if err != nil || !full.Complete {
					return fmt.Errorf("an answer of %d messages is complete %t, %v", most, full.Complete, err)
				}
				unreset, err := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(), w.ended, rolelease.DrainState{})
				if err != nil {
					return err
				}
				_, noRead := w.impl.withReset(unreset, rolelease.LegacyBase{})
				done, err := w.impl.withReset(unreset, ctlClaimReset)
				if err != nil {
					return err
				}
				type deletion struct {
					generation       uint64
					role, activation string
					drain            rolelease.DrainState
				}
				for name, c := range map[string]struct {
					change func(d *deletion)
					want   error
				}{
					"another move's activation":           {func(d *deletion) { d.activation = recOtherMove }, rolelease.ErrControlHead},
					"another role":                        {func(d *deletion) { d.role = "INFRA.tester" }, rolelease.ErrInvalidRequest},
					"another generation":                  {func(d *deletion) { d.generation-- }, rolelease.ErrInvalidRequest},
					"no claim reset":                      {func(d *deletion) { d.drain.Reset = rolelease.LegacyBase{} }, rolelease.ErrIncompleteEvidence},
					"a drain that is not complete":        {func(d *deletion) { d.drain = open }, rolelease.ErrIncompleteEvidence},
					"no head":                             {func(d *deletion) { d.drain.Head = rolelease.HeadRead{} }, rolelease.ErrControlHead},
					"a key whose attempt is live":         {func(d *deletion) { d.drain.Remaining[0].Ended = false }, rolelease.ErrIncompleteEvidence},
					"a key of another operation":          {func(d *deletion) { d.drain.Remaining[0].Operation.ID = ctlMaintenance(7) }, rolelease.ErrInvalidRequest},
					"a key twice in place of another":     {func(d *deletion) { d.drain.Remaining[0] = d.drain.Remaining[1] }, rolelease.ErrInvalidRequest},
					"a key left out":                      {func(d *deletion) { d.drain.Remaining = d.drain.Remaining[1:] }, rolelease.ErrInvalidRequest},
					"the keys of the slice before it":     {func(d *deletion) { d.drain.Head.Head.Open-- }, rolelease.ErrInvalidRequest},
					"a reset that the head no longer has": {func(d *deletion) { d.drain.Head.Head.Clearing = "" }, rolelease.ErrInvalidRequest},
				} {
					d := deletion{s3Gen, recRole, recActivation, done}
					d.drain.Remaining = slices.Clone(done.Remaining)
					c.change(&d)
					refused, err := w.impl.drainDelete(d.generation, d.role, d.activation, d.drain)
					errs = append(errs, s3Expect(errors.Is(err, c.want) && len(refused.Ops) == 0, "the drain's delete with %s answered %v with %d writes, want %v", name, err, len(refused.Ops), c.want))
				}
				batch, err := w.impl.drainDelete(s3Gen, recRole, recActivation, done)
				if err != nil {
					return s3Check(append(errs, err)...)
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				next, err := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(), w.ended, done)
				if err != nil {
					return err
				}
				replaced, reread := w.impl.withReset(next, rolelease.LegacyBase{Revision: ctlClaimReset.Revision + 1})
				_, repeated := w.impl.withReset(next, ctlClaimReset)
				foreign := done
				foreign.Head.Head.Closed = recOtherMove
				_, carried := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(), w.ended, foreign)
				errs = append(errs,
					s3Expect(errors.Is(noRead, rolelease.ErrIncompleteEvidence), "a claim reset with no leader revision answers %v", noRead),
					s3Expect(next.Complete && next.Reset == ctlClaimReset && repeated == nil, "the drain after the slice is complete %t on the claim reset %+v, and its repeat answers %v", next.Complete, next.Reset, repeated),
					s3Expect(errors.Is(reread, rolelease.ErrIncompleteEvidence), "a second claim reset of the activation became %+v, %v", replaced.Reset, reread),
					s3Expect(errors.Is(carried, rolelease.ErrInvalidRequest), "the drain of another activation carried its claim reset: %v", carried))
				deleted, revision, _ := w.head()
				aborted, _ := rolelease.AbortControlHead(*deleted, recActivation, time.Now().UTC())
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), aborted)
				if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.UpdateOp(ctlHeadKey(), value, revision))); err != nil {
					return err
				}
				final, _, _ := w.head()
				return s3Check(append(errs,
					s3Expect(errors.Is(other, rolelease.ErrDrainAnswer), "another activation's answer counted: %v", other),
					s3Expect(!open.Complete, "the drain completed over a live clearing reset"),
					s3Expect(done.Complete && len(done.Remaining) == 3 && done.Head == held, "the drain over ended keys is %+v, want three keys under the head %+v", done, held),
					s3Expect(deleted.Open == 0 && deleted.Clearing == "", "the drain's delete left open %d and clearing %q", deleted.Open, deleted.Clearing),
					s3Expect(final.Open == 0 && final.Closed == "" && final.Clearing == "" && len(w.ops(ctx)) == 0, "after the delete and the abort the head is %+v with %d keys", final, len(w.ops(ctx))))...)
			})
		}},
		{"generation", func(impl s3Ctl) error {
			rebuilt, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(5), rolelease.RebuiltRecord{CheckedAt: recNow})
			if err != nil {
				return err
			}
			prepare := func(recovery string, value []byte, found bool) error {
				if err := impl.gate(5, recovery, value, found); err != nil {
					return err
				}
				_, err := rolelease.PrepareControlHead(nil, recActivation)
				return err
			}
			var errs []error
			for name, value := range map[string][]byte{"empty": {}, "malformed": []byte(`{"checked_at":"x"}`), "false": []byte(`{"checked_at":"2026-12-24T17:33:01.762298000Z","older_executors_ended":false}`)} {
				errs = append(errs, s3Expect(errors.Is(prepare("recovery-2", value, true), rolelease.ErrGateClosed), "the prepare over a %s dropped.rebuilt value proceeded", name))
			}
			return s3Check(append(errs,
				s3Expect(errors.Is(prepare("recovery-2", nil, false), rolelease.ErrGateClosed), "the prepare without dropped.rebuilt proceeded"),
				s3Expect(prepare("recovery-2", rebuilt, true) == nil, "the prepare over a valid value refused"),
				s3Expect(prepare(rolelease.BootstrapRecoveryID, nil, false) == nil, "the bootstrap prepare refused"))...)
		}},
	}
	faults := []recFault[s3Ctl]{
		{"start-while-closed", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Head == nil || s.Head.Closed == "" {
					return rolelease.DecideControlStart(s)
				}
				closed, open := s.Head.Closed, *s.Head
				open.Closed = ""
				s.Head = &open
				batch, err := rolelease.DecideControlStart(s)
				if err == nil {
					ctlEditHead(&batch, func(h *rolelease.ControlHead) { h.Closed = closed })
				}
				return batch, err
			}
		})},
		{"start-past-n-ctl", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.NCtl = 1 << 20
				return rolelease.DecideControlStart(s)
			}
		})},
		{"admit-a-start-that-states-no-instance", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Instance == "" {
					s.Instance = s.Operation.Executor
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"record-the-verified-process", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.Instance = s.Caller.Process
				return rolelease.DecideControlStart(s)
			}
		})},
		{"take-a-missing-reset-as-ended", "stale-operations", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Head != nil && s.Head.Clearing != "" {
					s.Operations = append(slices.Clone(s.Operations), rolelease.LiveOperation{Key: ctlOpKey(s.Head.Clearing), Operation: rolelease.ControlOperation{ID: s.Head.Clearing, Kind: rolelease.ControlOperationClearingReset}, Ended: true})
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"start-a-reset-over-an-uncounted-list", "stale-operations", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind != rolelease.ControlOperationClearingReset || s.Head == nil || s.Head.Clearing != "" {
					return rolelease.DecideControlStart(s)
				}
				open, head := s.Head.Open, *s.Head
				head.Open = uint64(len(s.Operations))
				s.Head = &head
				batch, err := rolelease.DecideControlStart(s)
				if err == nil {
					ctlEditHead(&batch, func(h *rolelease.ControlHead) { h.Open = open })
				}
				return batch, err
			}
		})},
		{"count-a-listed-key-twice-or-from-elsewhere", "stale-operations", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.Operations = slices.Clone(s.Operations)
				for n, op := range s.Operations {
					own := op.Key == ctlOpKey(op.Operation.ID)
					if twice := slices.ContainsFunc(s.Operations[:n], func(before rolelease.LiveOperation) bool { return before.Key == op.Key }); twice || !own {
						op.Operation.ID = ctlMaintenance(0x100 + n)
						op.Key = ctlOpKey(op.Operation.ID)
						s.Operations[n] = op
					}
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"take-a-list-older-than-the-head", "stale-operations", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.OperationsUpTo = s.HeadRevision
				return rolelease.DecideControlStart(s)
			}
		})},
		{"start-without-the-head", "start-members", ctlWith(real, ctlStartWithout(rolelease.KindControlHead))},
		{"start-without-the-operation-key", "start-members", ctlWith(real, ctlStartWithout(rolelease.KindControlOperation))},
		{"start-without-the-start-claim", "start-members", ctlWith(real, ctlStartWithout(rolelease.KindAdmission))},
		{"start-over-any-record-of-the-id", "start-members", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Claim != nil {
					if r, err := rolelease.DecodeAdmissionRecord(s.Claim.Key, s.Claim.Read.Value); err == nil && r.Control != nil {
						s.Generation, s.Role = s3Gen, r.Control.Role
						s.Claim = &rolelease.ControlClaim{Key: rolelease.AdmissionKey(s3Gen, rolelease.ControlKeyHash(r.Control.ID)), Read: s.Claim.Read, At: s.Claim.At}
						s.Claim.Read.Key = s.Claim.Key
						s.Operation.ID = rolelease.ControlKeyHash(r.Control.ID)
					}
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"take-a-result-without-the-head", "result-members", ctlWith(real, ctlResultWithout(rolelease.KindControlHead))},
		{"take-a-result-without-the-operation-key", "result-members", ctlWith(real, ctlResultWithout(rolelease.KindControlOperation))},
		{"take-a-result-without-the-record", "result-members", ctlWith(real, ctlResultWithout(rolelease.KindAdmission))},
		{"take-an-unread-key-as-gone", "result-members", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				in.Operation.Absent = !in.Operation.Found
				if ctlIsReset(in) {
					in.Cleared.Key, in.Cleared.Absent = ctlOpKey(in.Operation.Operation.Clears), !in.Cleared.Found
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"take-a-maintenance-result-on-any-connection", "result-members", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if in.Claim == nil && in.Operation.Found {
					in.Executor = in.Operation.Operation.Executor
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"store-the-starter-that-the-operation-states", "starter", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				batch, err := rolelease.DecideControlStart(s)
				ctlEditOperation(&batch, func(op *rolelease.ControlOperation) { op.StartedBy = s.Operation.StartedBy })
				return batch, err
			}
		})},
		{"store-the-end-that-the-operation-states", "starter", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				batch, err := rolelease.DecideControlStart(s)
				ctlEditOperation(&batch, func(op *rolelease.ControlOperation) { op.Ended = s.Operation.Ended })
				return batch, err
			}
		})},
		{"store-the-verified-process", "starter", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				batch, err := rolelease.DecideControlStart(s)
				ctlEditOperation(&batch, func(op *rolelease.ControlOperation) { op.StartedBy.Process = s.Caller.Process })
				return batch, err
			}
		})},
		{"store-a-starter-for-a-callers-control-alone", "starter", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				batch, err := rolelease.DecideControlStart(s)
				if s.Operation.Kind != rolelease.ControlOperationCaller {
					ctlEditOperation(&batch, func(op *rolelease.ControlOperation) { op.StartedBy = rolelease.ExecutorIdentity{} })
				}
				return batch, err
			}
		})},
		{"start-a-maintenance-operation-that-states-no-instance", "starter", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind != rolelease.ControlOperationCaller && s.Instance == "" {
					s.Instance = s.Operation.Executor
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"take-another-session-for-a-callers-control", "another-principal", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r := ctlClaimRecord(in); r != nil {
					in.Caller.Session = r.StartedBy.Session
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"end-with-the-head", "end", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(in rolelease.ControlEndInput, d *rolelease.ControlEndDecision) {
				if d.Batch != nil {
					d.Batch.Ops = append(d.Batch.Ops, rolelease.PutOp(ctlHeadKey(), []byte(`{"open":0}`)))
				}
			})
		})},
		{"delete-the-key-on-an-end", "end", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(in rolelease.ControlEndInput, d *rolelease.ControlEndDecision) {
				if d.Batch != nil {
					d.Batch.Ops = []rolelease.KeyOp{rolelease.DeleteOp(in.Operation.Key, in.Operation.Revision)}
				}
			})
		})},
		{"end-at-any-revision", "stale-end", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(in rolelease.ControlEndInput, d *rolelease.ControlEndDecision) {
				if d.Batch != nil {
					d.Batch.Ops = []rolelease.KeyOp{rolelease.PutOp(in.Operation.Key, d.Batch.Ops[0].Value)}
				}
			})
		})},
		{"write-a-repeated-end-again", "repeated-end", ctlWith(real, func(c *s3Ctl) {
			c.end = func(in rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
				in.Operation.Operation.Ended = false
				return rolelease.DecideControlEnd(in)
			}
		})},
		{"refuse-a-repeat-whose-key-is-gone", "repeated-end", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(in rolelease.ControlEndInput, d *rolelease.ControlEndDecision) {
				d.Stale = d.Stale || !in.Operation.Found
			})
		})},
		{"take-an-unread-key-as-gone", "repeated-end", ctlWith(real, func(c *s3Ctl) {
			c.end = func(in rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
				in.Operation.Absent = !in.Operation.Found
				return rolelease.DecideControlEnd(in)
			}
		})},
		{"answer-a-repeat-stale", "lost-end-answer", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(in rolelease.ControlEndInput, d *rolelease.ControlEndDecision) {
				d.Stale = d.Stale || in.Operation.Operation.Ended
			})
		})},
		{"acknowledge-an-end-before-it-is-stored", "lost-end-answer", ctlWith(real, func(c *s3Ctl) {
			c.end = ctlEndThen(func(_ rolelease.ControlEndInput, d *rolelease.ControlEndDecision) { d.Batch = nil })
		})},
		{"start-a-reset-by-the-servers-times-alone", "stored-end-in-a-start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.Operations = ctlForgetEnds(s.Operations, func(op rolelease.ControlOperation) bool { return op.Kind != rolelease.ControlOperationClearingReset })
				return rolelease.DecideControlStart(s)
			}
		})},
		{"free-the-resets-place-by-the-servers-times-alone", "stored-end-in-a-start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.Operations = ctlForgetEnds(s.Operations, func(op rolelease.ControlOperation) bool { return op.Kind == rolelease.ControlOperationClearingReset })
				return rolelease.DecideControlStart(s)
			}
		})},
		{"drain-by-the-servers-times-alone", "stored-end-in-a-drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				a.Messages = slices.Clone(a.Messages)
				for n, m := range a.Messages {
					if op, err := rolelease.DecodeControlOperation(m.Entry.Key, m.Entry.Value); err == nil {
						op.Ended = false
						a.Messages[n].Entry.Value, _ = rolelease.EncodeControlOperation(m.Entry.Key, op)
					}
				}
				return rolelease.DecideDrain(g, role, activation, ack, a, ended, before)
			}
		})},
		{"delete-by-the-servers-times-alone", "stored-end-in-a-drain", ctlWith(real, func(c *s3Ctl) {
			c.drainDelete = func(g uint64, role, activation string, drain rolelease.DrainState) (rolelease.Batch, error) {
				drain.Remaining = ctlForgetEnds(drain.Remaining, func(rolelease.ControlOperation) bool { return true })
				return rolelease.DrainDelete(g, role, activation, drain)
			}
		})},
		{"take-the-servers-verdict-for-a-report", "stored-end-in-a-drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				drain, err := rolelease.DecideDrain(g, role, activation, ack, a, ended, before)
				for n, op := range drain.Remaining {
					drain.Remaining[n].Operation.Ended = op.Ended || op.Operation.Ended
				}
				return drain, err
			}
		})},
		{"count-the-clearing-reset", "start", ctlWith(real, ctlCountReset)},
		{"count-the-clearing-reset", "clearing-reset", ctlWith(real, ctlCountReset)},
		{"reset-beside-a-live-key", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind == rolelease.ControlOperationClearingReset {
					s.Operations = ctlEndedWhere(s.Operations, func(rolelease.LiveOperation) bool { return true }, true)
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"compare-the-verified-process", "result", ctlWith(real, ctlCompareVerifiedProcess)},
		{"delete-an-effect-unknown-key-on-its-answer", "result", ctlWith(real, func(c *s3Ctl) {
			c.onUnknown = func(w *ctlWorld, ctx context.Context, n int) error {
				if err := ctlRecordUncertain(w, ctx, n); err != nil {
					return err
				}
				read, err := w.headRead()
				if err != nil {
					return err
				}
				op := w.liveOp(ctlOpKey(s3ID(n)))
				read.Head.Open--
				value, err := rolelease.EncodeControlHead(ctlHeadKey(), read.Head)
				if err != nil {
					return err
				}
				return w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteDrainDelete}, rolelease.UpdateOp(ctlHeadKey(), value, read.Revision), rolelease.DeleteOp(op.Key, op.Revision)))
			}
		})},
		{"lower-open-for-the-resets-own-key", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.result = ctlResultThen(func(in rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
				if ctlIsReset(in) && d.Batch != nil {
					ctlEditHead(d.Batch, func(h *rolelease.ControlHead) { h.Open-- })
				}
			})
		})},
		{"leave-clearing-set-after-the-resets-result", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.result = ctlResultThen(func(in rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
				if ctlIsReset(in) && d.Batch != nil {
					ctlEditHead(d.Batch, func(h *rolelease.ControlHead) { h.Clearing = in.Head.Clearing })
				}
			})
		})},
		{"leave-clearing-set-after-the-drain", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drainDelete = func(g uint64, role, activation string, drain rolelease.DrainState) (rolelease.Batch, error) {
				batch, err := rolelease.DrainDelete(g, role, activation, drain)
				if err == nil {
					ctlEditHead(&batch, func(h *rolelease.ControlHead) { h.Clearing = drain.Head.Head.Clearing })
				}
				return batch, err
			}
		})},
		{"admit-a-start-beside-a-live-reset", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind != rolelease.ControlOperationClearingReset {
					s.Operations = ctlEndedWhere(s.Operations, func(op rolelease.LiveOperation) bool {
						return op.Operation.Kind == rolelease.ControlOperationClearingReset
					}, true)
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"admit-a-second-reset-beside-a-live-one", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind == rolelease.ControlOperationClearingReset && s.Head != nil {
					s.Operations = ctlEndedWhere(s.Operations, func(op rolelease.LiveOperation) bool { return op.Operation.ID == s.Head.Clearing }, true)
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"keep-the-place-until-a-move", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Head != nil {
					s.Operations = ctlEndedWhere(s.Operations, func(op rolelease.LiveOperation) bool { return op.Operation.ID == s.Head.Clearing }, false)
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"clear-the-ended-resets-own-key", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind == rolelease.ControlOperationClearingReset && s.Head != nil && s.Head.Clearing != "" {
					ops, counted := slices.Clone(s.Operations), s.Operation.Clears
					for n := range ops {
						if ops[n].Operation.ID == s.Head.Clearing && ops[n].Ended {
							ops[n].Operation.Kind, ops[n].Operation.Clears = rolelease.ControlOperationRenewal, ""
							s.Operation.Clears = ops[n].Operation.ID
						}
					}
					s.Operations = slices.DeleteFunc(ops, func(op rolelease.LiveOperation) bool { return op.Operation.ID == counted })
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"clear-another-key-than-the-ended-reset", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind == rolelease.ControlOperationClearingReset && s.Head != nil {
					s.Operations = slices.Clone(s.Operations)
					for n := range s.Operations {
						if s.Operations[n].Operation.ID == s.Head.Clearing {
							s.Operations[n].Operation.Clears = s.Operation.Clears
						}
					}
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"apply-a-replaced-resets-late-result", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.result = ctlResultThen(func(in rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
				if !in.Operation.Found && in.Cleared.Found && in.Head.Clearing != "" {
					head := in.Head
					head.Clearing, head.Open = "", head.Open-1
					headKey := rolelease.ControlHeadKey(in.Generation, in.Role)
					value, _ := rolelease.EncodeControlHead(headKey, head)
					batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteControlResult}, rolelease.UpdateOp(headKey, value, in.HeadRevision), rolelease.DeleteOp(in.Cleared.Key, in.Cleared.Revision))
					*d = rolelease.ControlResultDecision{Batch: &batch}
				}
			})
		})},
		{"lower-open-for-a-cleared-key-already-gone", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.result = ctlResultThen(func(in rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
				if ctlIsReset(in) && !in.Cleared.Found && d.Batch != nil {
					ctlEditHead(d.Batch, func(h *rolelease.ControlHead) { h.Open-- })
				}
			})
		})},
		{"apply-a-late-result-after-the-reset-deleted-its-key", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.result = ctlResultThen(func(in rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
				if !in.Operation.Found && in.Claim != nil && d.Stale && in.HeadRevision > 0 {
					head := in.Head
					head.Open--
					headKey := rolelease.ControlHeadKey(in.Generation, in.Role)
					value, _ := rolelease.EncodeControlHead(headKey, head)
					ops := []rolelease.KeyOp{rolelease.UpdateOp(headKey, value, in.HeadRevision)}
					if d.Batch != nil {
						ops = append(slices.Clone(d.Batch.Ops), ops...)
					}
					batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteControlResult}, ops...)
					*d = rolelease.ControlResultDecision{Batch: &batch}
				}
			})
		})},
		{"count-an-incomplete-answer", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				listing := rolelease.Listing{}
				for _, m := range a.Messages {
					listing.Entries = append(listing.Entries, m.Entry)
				}
				return rolelease.DecideDrain(g, role, activation, 0, ctlAnswer(listing), ended, before)
			}
		})},
		{"take-an-answer-that-its-head-does-not-account-for", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				return rolelease.DecideDrain(g, role, activation, ack, ctlAccounted(a), ended, before)
			}
		})},
		{"delete-whatever-the-drain-names", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drainDelete = func(g uint64, role, activation string, drain rolelease.DrainState) (rolelease.Batch, error) {
				drain.Head.Head.Open, drain.Head.Head.Clearing = 0, ""
				drain.Remaining = slices.CompactFunc(slices.Clone(drain.Remaining), func(a, b rolelease.LiveOperation) bool { return a.Key == b.Key })
				for n, op := range drain.Remaining {
					drain.Remaining[n].Key, drain.Remaining[n].Ended = rolelease.ControlOperationKey(g, role, op.Operation.ID), true
					if op.Operation.Kind == rolelease.ControlOperationClearingReset {
						drain.Head.Head.Clearing = op.Operation.ID
					} else {
						drain.Head.Head.Open++
					}
				}
				return rolelease.DrainDelete(g, role, activation, drain)
			}
		})},
		{"delete-under-another-moves-head", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drainDelete = func(g uint64, role, activation string, drain rolelease.DrainState) (rolelease.Batch, error) {
				if drain.Head.Found {
					drain.Head.Head.Closed = activation
				}
				return rolelease.DrainDelete(g, role, activation, drain)
			}
		})},
		{"delete-without-the-claim-reset", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drainDelete = func(g uint64, role, activation string, drain rolelease.DrainState) (rolelease.Batch, error) {
				drain.Reset = ctlClaimReset
				return rolelease.DrainDelete(g, role, activation, drain)
			}
		})},
		{"take-an-answer-past-the-servers-limit", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				if len(a.Messages) > 1024 {
					listing := rolelease.Listing{}
					for _, m := range a.Messages {
						if !m.Entry.Deleted {
							listing.Entries = append(listing.Entries, m.Entry)
						}
					}
					a = ctlAnswer(listing)
				}
				return rolelease.DecideDrain(g, role, activation, ack, a, ended, before)
			}
		})},
		{"forget-the-claim-reset-after-a-slice", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				before.Reset = rolelease.LegacyBase{}
				return rolelease.DecideDrain(g, role, activation, ack, a, ended, before)
			}
		})},
		{"carry-another-activations-claim-reset", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool, before rolelease.DrainState) (rolelease.DrainState, error) {
				before.Head.Head.Closed = activation
				return rolelease.DecideDrain(g, role, activation, ack, a, ended, before)
			}
		})},
		{"replace-the-claim-reset-between-slices", "drain", ctlWith(real, func(c *s3Ctl) {
			c.withReset = func(drain rolelease.DrainState, reset rolelease.LegacyBase) (rolelease.DrainState, error) {
				drain.Reset = rolelease.LegacyBase{}
				return drain.WithReset(reset)
			}
		})},
		{"gate-on-existence", "generation", ctlWith(real, func(c *s3Ctl) {
			c.gate = func(g uint64, recovery string, value []byte, found bool) error {
				if recovery == rolelease.BootstrapRecoveryID || found {
					return nil
				}
				return rolelease.CheckRebuildGate(g, recovery, value, found)
			}
		})},
	}
	faults = append(faults, ctlRequestFaults(real)...)
	recRunRows(t, real, rows, faults)
}

func (w *ctlWorld) startMaintained(ctx context.Context, ended bool, ns ...int) error {
	for _, n := range ns {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
		w.ended[ctlOpKey(ctlMaintenance(n))] = ended
	}
	return nil
}

func (w *ctlWorld) wantNoStart(ctx context.Context, what string, start func() error) error {
	before, landed := w.ctlKeys(ctx), len(w.journal.Landed())
	refused := start()
	return s3Expect(ctlUnavailable(refused) && len(w.journal.Landed()) == landed && maps.Equal(before, w.ctlKeys(ctx)), "%s answered %v and changed the ctl keys %t", what, refused, !maps.Equal(before, w.ctlKeys(ctx)))
}

func ctlListWithoutTheReset(ctx context.Context, w *ctlWorld) error {
	if err := w.startMaintained(ctx, true, 0, 1); err != nil {
		return err
	}
	before := w.leases.Cut()
	if err := w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r"); err != nil {
		return err
	}
	var errs []error
	for _, ended := range []bool{false, true} {
		w.ended[ctlOpKey(ctlMaintenance(9))] = ended
		errs = append(errs,
			w.wantNoStart(ctx, fmt.Sprintf("a start over a list without the clearing reset, ended %t,", ended), func() error {
				w.leases.Lag(before, 1)
				return w.startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")
			}),
			w.wantNoStart(ctx, fmt.Sprintf("a second clearing reset over a list without the first, ended %t,", ended), func() error {
				w.leases.Lag(before, 1)
				return w.startReset(ctx, ctlMaintenance(10), ctlMaintenance(1), "conn-s")
			}))
	}
	return s3Check(errs...)
}

func ctlListWithoutALiveKey(ctx context.Context, w *ctlWorld) error {
	if err := s3Check(w.startMaintained(ctx, true, 0), w.startMaintained(ctx, false, 1)); err != nil {
		return err
	}
	return w.wantNoStart(ctx, "a clearing reset over a list without a live key that open counts", func() error {
		in, err := w.startInput(ctx, rolelease.ControlOperation{ID: ctlMaintenance(9), Kind: rolelease.ControlOperationClearingReset, Executor: "conn-r", Clears: ctlMaintenance(0)}, nil)
		if err != nil {
			return err
		}
		in.Operations = slices.DeleteFunc(in.Operations, func(op rolelease.LiveOperation) bool { return !op.Ended })
		batch, err := w.impl.start(in)
		if err != nil {
			return err
		}
		return w.apply(ctx, batch)
	})
}

func ctlListOlderThanTheHead(ctx context.Context, w *ctlWorld) error {
	if err := w.startMaintained(ctx, true, 0, 1); err != nil {
		return err
	}
	before := w.leases.Cut()
	if err := s3Check(w.resultOf(ctx, 0, ctlOpKey(ctlMaintenance(1)), "conn", "ok"), w.startMaintained(ctx, false, 2)); err != nil {
		return err
	}
	return w.wantNoStart(ctx, "a clearing reset over a list older than the head, which counts as many keys,", func() error {
		w.leases.Lag(before, 1)
		return w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r")
	})
}

func ctlListOfOtherKeys(ctx context.Context, w *ctlWorld) error {
	if err := s3Check(w.startMaintained(ctx, true, 0), w.startMaintained(ctx, false, 1)); err != nil {
		return err
	}
	ended := *w.liveOp(ctlOpKey(ctlMaintenance(0)))
	elsewhere := func(generation uint64, role string) rolelease.LiveOperation {
		op := ended
		op.Operation.ID = ctlMaintenance(5)
		op.Key = rolelease.ControlOperationKey(generation, role, op.Operation.ID)
		return op
	}
	misnamed := ended
	misnamed.Operation.ID = ctlMaintenance(5)
	reset := ended
	reset.Operation.Kind, reset.Operation.Clears = rolelease.ControlOperationClearingReset, ctlMaintenance(1)
	var errs []error
	for name, listed := range map[string][]rolelease.LiveOperation{
		"the ended key twice":                {ended, ended},
		"the ended key as a reset's as well": {reset, ended},
		"another role's key":                 {ended, elsewhere(s3Gen, "INFRA.tester")},
		"another generation's key":           {ended, elsewhere(s3Gen-1, recRole)},
		"a key of another operation":         {ended, misnamed},
	} {
		for _, operation := range []rolelease.ControlOperation{
			{ID: ctlMaintenance(9), Kind: rolelease.ControlOperationClearingReset, Executor: "conn-r", Clears: ctlMaintenance(0)},
			{ID: ctlMaintenance(4), Kind: rolelease.ControlOperationReap, Executor: "conn"},
		} {
			in, err := w.startInput(ctx, operation, nil)
			if err != nil {
				return err
			}
			in.Operations = listed
			batch, err := w.impl.start(in)
			errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrInvalidRequest) && len(batch.Ops) == 0, "a %s over a list with %s in place of the live key answered %v with %d writes", operation.Kind, name, err, len(batch.Ops)))
		}
	}
	return s3Check(errs...)
}

func ctlAccounted(a rolelease.DrainAnswer) rolelease.DrainAnswer {
	head, at := rolelease.ControlHead{}, -1
	var open uint64
	var clearing string
	for n, m := range a.Messages {
		if m.Entry.Deleted {
			continue
		}
		if h, err := rolelease.DecodeControlHead(m.Entry.Key, m.Entry.Value); err == nil {
			head, at = h, n
			continue
		}
		switch op, err := rolelease.DecodeControlOperation(m.Entry.Key, m.Entry.Value); {
		case err != nil:
		case op.Kind == rolelease.ControlOperationClearingReset:
			clearing = op.ID
		default:
			open++
		}
	}
	if at < 0 {
		return a
	}
	head.Open, head.Clearing = open, clearing
	a.Messages = slices.Clone(a.Messages)
	a.Messages[at].Entry.Value, _ = rolelease.EncodeControlHead(a.Messages[at].Entry.Key, head)
	return a
}

type ctlMember struct {
	name    string
	want    error
	between func(w *ctlWorld) error
	start   func(*rolelease.ControlStart)
	result  func(*rolelease.ControlResultInput)
}

func (w *ctlWorld) rewrite(key string) error {
	e, ok := w.leases.Peek(key)
	if !ok || e.Deleted {
		return fmt.Errorf("%s holds no value to write again", key)
	}
	w.leases.Put(key, e.Value)
	return nil
}

func (w *ctlWorld) snapshot(ctx context.Context) map[string]string {
	listing, _ := w.leases.List(ctx)
	keys := map[string]string{}
	for _, e := range listing.Entries {
		keys[e.Key] = fmt.Sprintf("%d:%t:%s", e.Revision, e.Deleted, e.Value)
	}
	return keys
}

func (w *ctlWorld) wantRefused(ctx context.Context, m ctlMember, apply func() error) error {
	if m.between != nil {
		if err := m.between(w); err != nil {
			return err
		}
	}
	before := w.snapshot(ctx)
	refused := apply()
	return s3Expect(errors.Is(refused, m.want) && maps.Equal(before, w.snapshot(ctx)), "%s: it answered %v, want %v, and changed a key %t", m.name, refused, m.want, !maps.Equal(before, w.snapshot(ctx)))
}

func (w *ctlWorld) wantOneBatch(what string, landedBefore int, keys ...string) error {
	landed := w.journal.Landed()[landedBefore:]
	if len(landed) != 1 {
		return fmt.Errorf("%s landed %d batches, want one", what, len(landed))
	}
	slices.Sort(keys)
	got := slices.Sorted(slices.Values(landed[0].Keys))
	return s3Expect(slices.Equal(got, keys), "%s wrote the keys %q, want %q", what, got, keys)
}

func ctlStartMembers(impl s3Ctl) error {
	const n, other = 2, 3
	setup := func(ctx context.Context, w *ctlWorld) (rolelease.ControlStart, error) {
		if err := w.running(ctx, 1, "conn-1"); err != nil {
			return rolelease.ControlStart{}, err
		}
		for _, id := range []int{n, other} {
			if err := s3Check(w.admit(ctx, id), w.dispatchClaim(ctx, id)); err != nil {
				return rolelease.ControlStart{}, err
			}
		}
		_, read, err := w.control(n)
		if err != nil {
			return rolelease.ControlStart{}, err
		}
		return w.startInput(ctx, rolelease.ControlOperation{ID: s3ID(n), Kind: rolelease.ControlOperationCaller, Executor: "conn-2"}, &rolelease.ControlClaim{Key: ctlKey(n), Read: read, At: time.Now().UTC()})
	}
	errs := []error{ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
		in, err := setup(ctx, w)
		if err != nil {
			return err
		}
		batch, err := w.impl.start(in)
		if err != nil {
			return err
		}
		landed := len(w.journal.Landed())
		if err := w.apply(ctx, batch); err != nil {
			return err
		}
		return w.wantOneBatch("a caller-visible start", landed, ctlHeadKey(), ctlOpKey(s3ID(n)), ctlKey(n))
	})}
	for _, m := range []ctlMember{
		{name: "an omitted head", want: rolelease.ErrConditionFailed, start: func(in *rolelease.ControlStart) { in.Head, in.HeadRevision = nil, 0 }},
		{name: "a head read before another start", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.startMaintained(context.Background(), false, 5) }},
		{name: "an operation key that exists", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error {
			value, err := rolelease.EncodeControlOperation(ctlOpKey(s3ID(n)), rolelease.ControlOperation{ID: s3ID(n), Kind: rolelease.ControlOperationCaller, Executor: "conn-1"})
			w.leases.Put(ctlOpKey(s3ID(n)), value)
			return err
		}},
		{name: "an omitted admission record", want: rolelease.ErrControlClaimed, start: func(in *rolelease.ControlStart) { in.Claim = nil }},
		{name: "an admission record read before another write", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.rewrite(ctlKey(n)) }},
		{name: "another generation's admission record", want: rolelease.ErrControlClaimed, start: func(in *rolelease.ControlStart) {
			in.Claim.Key = rolelease.AdmissionKey(s3Gen+1, s3ID(n))
			in.Claim.Read.Key = in.Claim.Key
		}},
		{name: "another operation's id", want: rolelease.ErrControlClaimed, start: func(in *rolelease.ControlStart) { in.Operation.ID = s3ID(other) }},
		{name: "another role's head", want: rolelease.ErrControlClaimed, start: func(in *rolelease.ControlStart) {
			in.Role, in.Head, in.HeadRevision, in.Operations = "INFRA.builder", nil, 0, nil
		}},
	} {
		errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
			in, err := setup(ctx, w)
			if err != nil {
				return err
			}
			if m.start != nil {
				m.start(&in)
			}
			return w.wantRefused(ctx, m, func() error {
				batch, err := w.impl.start(in)
				if err != nil {
					return err
				}
				return w.apply(ctx, batch)
			})
		}))
	}
	return s3Check(errs...)
}

func ctlResultMembers(impl s3Ctl) error {
	visible := func(ctx context.Context, w *ctlWorld) (rolelease.ControlResultInput, error) {
		if err := w.running(ctx, 1, "conn-1"); err != nil {
			return rolelease.ControlResultInput{}, err
		}
		winner := ctlWinner(1, "conn-1")
		winner.connection = "conn-1-again"
		return w.resultInput(s3Gen, 1, ctlOpKey(s3ID(1)), winner, "released")
	}
	maintenance := func(ctx context.Context, w *ctlWorld) (rolelease.ControlResultInput, error) {
		if err := w.startMaintained(ctx, false, 0); err != nil {
			return rolelease.ControlResultInput{}, err
		}
		return w.resultInput(s3Gen, 0, ctlOpKey(ctlMaintenance(0)), ctlWinner(0, "conn"), "ok")
	}
	reset := func(ctx context.Context, w *ctlWorld) (rolelease.ControlResultInput, error) {
		if err := s3Check(w.startMaintained(ctx, true, 0), w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r")); err != nil {
			return rolelease.ControlResultInput{}, err
		}
		in, err := w.resultInput(s3Gen, 0, ctlOpKey(ctlMaintenance(9)), ctlWinner(0, "conn-r"), "cleared")
		if err != nil {
			return in, err
		}
		in.Cleared, err = w.readOp(ctlOpKey(ctlMaintenance(0)))
		return in, err
	}
	otherConnection := func(in *rolelease.ControlResultInput) { in.Executor = "conn-other" }
	var errs []error
	for _, run := range []struct {
		name    string
		setup   func(context.Context, *ctlWorld) (rolelease.ControlResultInput, error)
		keys    []string
		members []ctlMember
	}{
		{"a caller-visible result", visible, []string{ctlHeadKey(), ctlOpKey(s3ID(1)), ctlKey(1)}, []ctlMember{
			{name: "an omitted head", want: rolelease.ErrControlHead, result: func(in *rolelease.ControlResultInput) { in.Head, in.HeadRevision = rolelease.ControlHead{}, 0 }},
			{name: "a head read before another start", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.startMaintained(context.Background(), false, 5) }},
			{name: "an omitted operation key", want: rolelease.ErrMalformed, result: func(in *rolelease.ControlResultInput) { in.Operation = rolelease.OperationRead{} }},
			{name: "an operation key not found with no confirmed absence", want: rolelease.ErrAbsenceUnconfirmed, result: func(in *rolelease.ControlResultInput) {
				in.Operation = rolelease.OperationRead{Key: in.Operation.Key}
			}},
			{name: "another generation's operation key", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) {
				in.Operation.Key = rolelease.ControlOperationKey(s3Gen-1, recRole, s3ID(1))
			}},
			{name: "another operation under the key", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) { in.Operation.Operation.ID = s3ID(2) }},
			{name: "an operation key read before another write", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.rewrite(ctlOpKey(s3ID(1))) }},
			{name: "an omitted admission record", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) { in.Claim = nil }},
			{name: "an omitted admission record beside a gone operation key", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) {
				in.Operation, in.Claim = rolelease.OperationRead{Key: in.Operation.Key, Absent: true}, nil
			}},
			{name: "an admission record read before another write", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.rewrite(ctlKey(1)) }},
		}},
		{"a maintenance result", maintenance, []string{ctlHeadKey(), ctlOpKey(ctlMaintenance(0))}, []ctlMember{
			{name: "another connection", want: errCtlStale, result: otherConnection},
			{name: "an admission record", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) { in.Claim = &rolelease.ControlClaim{Key: ctlKey(1)} }},
			{name: "a cleared key", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) { in.Cleared = in.Operation }},
		}},
		{"a clearing reset's result", reset, []string{ctlHeadKey(), ctlOpKey(ctlMaintenance(9)), ctlOpKey(ctlMaintenance(0))}, []ctlMember{
			{name: "another connection", want: errCtlStale, result: otherConnection},
			{name: "an omitted cleared key", want: rolelease.ErrMalformed, result: func(in *rolelease.ControlResultInput) { in.Cleared = rolelease.OperationRead{} }},
			{name: "a cleared key not found with no confirmed absence", want: rolelease.ErrAbsenceUnconfirmed, result: func(in *rolelease.ControlResultInput) {
				in.Cleared = rolelease.OperationRead{Key: in.Cleared.Key}
			}},
			{name: "another key than the reset clears", want: rolelease.ErrInvalidRequest, result: func(in *rolelease.ControlResultInput) {
				in.Cleared = rolelease.OperationRead{Key: ctlOpKey(ctlMaintenance(1)), Absent: true}
			}},
			{name: "a cleared key read before another write", want: rolelease.ErrConditionFailed, between: func(w *ctlWorld) error { return w.rewrite(ctlOpKey(ctlMaintenance(0))) }},
		}},
	} {
		errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
			in, err := run.setup(ctx, w)
			if err != nil {
				return err
			}
			landed := len(w.journal.Landed())
			if err := w.decide(ctx, in); err != nil {
				return fmt.Errorf("%s: %w", run.name, err)
			}
			return w.wantOneBatch(run.name, landed, run.keys...)
		}))
		for _, m := range run.members {
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				in, err := run.setup(ctx, w)
				if err != nil {
					return err
				}
				if m.result != nil {
					m.result(&in)
				}
				m.name = run.name + " with " + m.name
				return w.wantRefused(ctx, m, func() error { return w.decide(ctx, in) })
			}))
		}
	}
	return s3Check(errs...)
}

func ctlWithout(batch *rolelease.Batch, kind rolelease.Kind) {
	batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == kind
	})
}

func ctlStartWithout(kind rolelease.Kind) func(*s3Ctl) {
	return func(c *s3Ctl) {
		c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
			batch, err := rolelease.DecideControlStart(s)
			ctlWithout(&batch, kind)
			return batch, err
		}
	}
}

func ctlResultWithout(kind rolelease.Kind) func(*s3Ctl) {
	return func(c *s3Ctl) {
		c.result = ctlResultThen(func(_ rolelease.ControlResultInput, d *rolelease.ControlResultDecision) {
			if d.Batch != nil {
				ctlWithout(d.Batch, kind)
			}
		})
	}
}

func ctlResetPlace(ctx context.Context, w *ctlWorld) error {
	for n := range 3 {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
	}
	reset := ctlMaintenance(9)
	live := w.startReset(ctx, reset, ctlMaintenance(0), "conn-r")
	for n := range 3 {
		w.ended[ctlOpKey(ctlMaintenance(n))] = true
	}
	if err := w.startReset(ctx, reset, ctlMaintenance(0), "conn-r"); err != nil {
		return fmt.Errorf("the clearing reset at N_ctl: %w", err)
	}
	started, _, _ := w.head()
	placed := w.liveOp(ctlOpKey(reset))
	waits := w.startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")
	second := w.startReset(ctx, ctlMaintenance(10), ctlMaintenance(1), "conn-s")
	result := w.resetResult(ctx, reset, ctlMaintenance(0), "conn-r")
	after, _, _ := w.head()
	return s3Check(
		s3Expect(ctlUnavailable(live), "a clearing reset beside live keys answered %v", live),
		s3Expect(started.Open == w.nctl && started.Clearing == reset && placed != nil && placed.Operation.Clears == ctlMaintenance(0),
			"the clearing reset's start left open %d, clearing %q and its key %+v; want N_ctl=%d, its id and clears %q", started.Open, started.Clearing, placed, w.nctl, ctlMaintenance(0)),
		s3Expect(ctlUnavailable(waits), "a start beside a live clearing reset answered %v", waits),
		s3Expect(ctlUnavailable(second), "a second clearing reset beside a live one answered %v", second),
		s3Expect(result == nil && after.Open == w.nctl-1 && after.Clearing == "", "the reset's real result answered %v and left open %d and clearing %q; want N_ctl-1=%d and none", result, after.Open, after.Clearing, w.nctl-1),
		s3Expect(w.liveOp(ctlOpKey(reset)) == nil && w.liveOp(ctlOpKey(ctlMaintenance(0))) == nil && len(w.ops(ctx)) == 2, "the reset's result left the keys %+v", w.ops(ctx)),
	)
}

func ctlResetBelowCap(ctx context.Context, w *ctlWorld) error {
	for n := range 2 {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
		w.ended[ctlOpKey(ctlMaintenance(n))] = true
	}
	if err := w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r"); err != nil {
		return err
	}
	waits := w.startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")
	head, _, _ := w.head()
	return s3Expect(ctlUnavailable(waits) && head.Open == w.nctl-1, "a start with open %d below N_ctl beside a live clearing reset answered %v", head.Open, waits)
}

func ctlResetWhileClosed(ctx context.Context, w *ctlWorld) error {
	for n := range 2 {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
		w.ended[ctlOpKey(ctlMaintenance(n))] = true
	}
	if _, err := w.closeHead(ctx); err != nil {
		return err
	}
	closed := w.startReset(ctx, ctlMaintenance(9), ctlMaintenance(0), "conn-r")
	return s3Expect(ctlUnavailable(closed), "a clearing reset while closed answered %v", closed)
}

func ctlResetTakeover(ctx context.Context, w *ctlWorld) error {
	counted := ctlMaintenance(0)
	for n := range 3 {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
		w.ended[ctlOpKey(ctlMaintenance(n))] = true
	}
	first, next := ctlMaintenance(9), ctlMaintenance(10)
	if err := w.startReset(ctx, first, counted, "conn-r1"); err != nil {
		return err
	}
	w.ended[ctlOpKey(first)] = true
	if err := w.startReset(ctx, next, counted, "conn-r2"); err != nil {
		return fmt.Errorf("the next clearing reset after the ended one: %w", err)
	}
	took, _, _ := w.head()
	firstGone := w.liveOp(ctlOpKey(first)) == nil
	before, landed := w.ctlKeys(ctx), len(w.journal.Landed())
	replaced := w.resetResult(ctx, first, counted, "conn-r1")
	unchanged := len(w.journal.Landed()) == landed && maps.Equal(before, w.ctlKeys(ctx))
	held, _, _ := w.head()
	result := w.resetResult(ctx, next, counted, "conn-r2")
	freed, _, _ := w.head()
	ordinary := w.startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")
	return s3Check(
		s3Expect(took.Clearing == next && took.Open == w.nctl && firstGone, "the next reset's start left clearing %q, open %d and the ended reset's key deleted %t", took.Clearing, took.Open, firstGone),
		s3Expect(errors.Is(replaced, errCtlStale) && unchanged && held.Clearing == next && held.Open == w.nctl, "the replaced reset's late result answered %v, changed the keys %t and left clearing %q and open %d", replaced, !unchanged, held.Clearing, held.Open),
		s3Expect(result == nil && freed.Open == w.nctl-1 && freed.Clearing == "" && w.liveOp(ctlOpKey(counted)) == nil && w.liveOp(ctlOpKey(next)) == nil,
			"the next reset's real result answered %v and left open %d, clearing %q and the keys %+v", result, freed.Open, freed.Clearing, w.ops(ctx)),
		s3Expect(ordinary == nil, "an ordinary start after the place was freed answered %v", ordinary),
	)
}

func ctlResetReplacement(ctx context.Context, w *ctlWorld) error {
	first, next, counted, other := ctlMaintenance(9), ctlMaintenance(10), ctlMaintenance(0), ctlMaintenance(1)
	if err := s3Check(w.startMaintained(ctx, true, 0, 1), w.startReset(ctx, first, counted, "conn-r1")); err != nil {
		return err
	}
	w.ended[ctlOpKey(first)] = true
	before, landed := w.ctlKeys(ctx), len(w.journal.Landed())
	refused := w.startReset(ctx, next, other, "conn-r2")
	unchanged := len(w.journal.Landed()) == landed && maps.Equal(before, w.ctlKeys(ctx))
	if err := w.resultOf(ctx, 0, ctlOpKey(counted), "conn", "ok"); err != nil {
		return err
	}
	if err := w.startReset(ctx, next, other, "conn-r2"); err != nil {
		return fmt.Errorf("the refusal answered %v and changed the ctl keys %t; the next clearing reset once the ended one's counted key is gone: %w", refused, !unchanged, err)
	}
	head, _, _ := w.head()
	return s3Check(
		s3Expect(errors.Is(refused, rolelease.ErrInvalidRequest) && unchanged, "a reset for another key than the ended reset's, which still exists, answered %v and changed the ctl keys %t", refused, !unchanged),
		s3Expect(head.Clearing == next && head.Open == 1 && w.liveOp(ctlOpKey(first)) == nil, "the next reset's start left the head %+v and the ended reset's key %+v", head, w.liveOp(ctlOpKey(first))),
	)
}

func ctlResetClearedKey(ctx context.Context, w *ctlWorld, resetFirst bool) error {
	counted := s3ID(1)
	if err := w.running(ctx, 1, "conn-1"); err != nil {
		return err
	}
	for n := range 2 {
		if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, ctlMaintenance(n), "conn"); err != nil {
			return err
		}
		w.ended[ctlOpKey(ctlMaintenance(n))] = true
	}
	if err := w.impl.onUnknown(w, ctx, 1); err != nil {
		return err
	}
	w.ended[ctlOpKey(counted)] = true
	reset := ctlMaintenance(9)
	if err := w.startReset(ctx, reset, counted, "conn-r"); err != nil {
		return err
	}
	if !resetFirst {
		if err := w.resultOf(ctx, 1, ctlOpKey(counted), "conn-1", "released"); err != nil {
			return fmt.Errorf("the counted key's own real result while its key exists: %w", err)
		}
		lowered, _, _ := w.head()
		if err := w.resetResult(ctx, reset, counted, "conn-r"); err != nil {
			return fmt.Errorf("the reset's real result after the counted key's own: %w", err)
		}
		after, _, _ := w.head()
		return s3Check(
			s3Expect(lowered.Open == w.nctl-1 && w.liveOp(ctlOpKey(counted)) == nil, "the counted key's own result left open %d; want %d", lowered.Open, w.nctl-1),
			s3Expect(after.Open == w.nctl-1 && after.Clearing == "" && w.liveOp(ctlOpKey(reset)) == nil, "the reset's result over the gone key left open %d, clearing %q and its key %+v", after.Open, after.Clearing, w.liveOp(ctlOpKey(reset))),
		)
	}
	if err := w.resetResult(ctx, reset, counted, "conn-r"); err != nil {
		return fmt.Errorf("the reset's real result: %w", err)
	}
	cleared, _, _ := w.head()
	before := w.ctlKeys(ctx)
	late := w.resultOf(ctx, 1, ctlOpKey(counted), "conn-1", "released")
	return s3Check(
		s3Expect(cleared.Open == w.nctl-1 && cleared.Clearing == "" && w.liveOp(ctlOpKey(counted)) == nil && w.liveOp(ctlOpKey(reset)) == nil, "the reset's result left open %d, clearing %q and the keys %+v", cleared.Open, cleared.Clearing, w.ops(ctx)),
		s3Expect(errors.Is(late, errCtlStale) && maps.Equal(before, w.ctlKeys(ctx)), "the counted key's late result after the reset deleted it answered %v and changed the ctl keys %t", late, !maps.Equal(before, w.ctlKeys(ctx))),
	)
}

func ctlCountReset(c *s3Ctl) {
	c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
		batch, err := rolelease.DecideControlStart(s)
		if err == nil && s.Operation.Kind == rolelease.ControlOperationClearingReset {
			ctlEditHead(&batch, func(h *rolelease.ControlHead) { h.Open++ })
		}
		return batch, err
	}
}

func ctlEndedWhere(ops []rolelease.LiveOperation, match func(rolelease.LiveOperation) bool, ended bool) []rolelease.LiveOperation {
	ops = slices.Clone(ops)
	for n := range ops {
		if match(ops[n]) {
			ops[n].Ended = ended
		}
	}
	return ops
}

func ctlIsReset(in rolelease.ControlResultInput) bool {
	return in.Operation.Found && in.Operation.Operation.Kind == rolelease.ControlOperationClearingReset
}

func ctlResultThen(change func(rolelease.ControlResultInput, *rolelease.ControlResultDecision)) func(rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
	return func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
		decision, err := rolelease.DecideControlResult(in)
		if err == nil {
			change(in, &decision)
		}
		return decision, err
	}
}

func ctlEditHead(batch *rolelease.Batch, edit func(*rolelease.ControlHead)) {
	for n, op := range batch.Ops {
		info, err := rolelease.ParseKey(op.Key)
		if err != nil || info.Kind != rolelease.KindControlHead || op.Op == rolelease.OpDelete {
			continue
		}
		head, err := rolelease.DecodeControlHead(op.Key, op.Value)
		if err != nil {
			continue
		}
		edit(&head)
		if value, err := rolelease.EncodeControlHead(op.Key, head); err == nil {
			batch.Ops[n].Value = value
		}
	}
}

var ctlKinds = []rolelease.ControlOperationKind{
	rolelease.ControlOperationCaller, rolelease.ControlOperationRenewal, rolelease.ControlOperationReap, rolelease.ControlOperationTakeover, rolelease.ControlOperationClearingReset,
}

func ctlIdentity(caller rolelease.VerifiedCaller, instance string) rolelease.ExecutorIdentity {
	return rolelease.ExecutorIdentity{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session, Process: instance}
}

// A session executor has every member of a principal, so that each can differ alone.
func ctlStarter() ctlSender {
	from := ctlSender{connection: "conn-1", caller: rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "executor-1", Session: recSession, Process: "verified-1"}, instance: "proc-1"}
	from.attempt = rolelease.ControlAttempt{ID: ctlRequest(1).AttemptID, Executor: ctlIdentity(from.caller, from.instance)}
	return from
}

func (w *ctlWorld) otherReplica() *ctlWorld {
	return &ctlWorld{impl: w.impl, journal: w.journal, leases: w.leases, nctl: w.nctl, acts: map[string]int{}, ended: map[string]bool{}}
}

func (w *ctlWorld) startKind(ctx context.Context, kind rolelease.ControlOperationKind, from ctlSender) (string, error) {
	if kind == rolelease.ControlOperationCaller {
		return ctlOpKey(s3ID(1)), s3Check(w.admit(ctx, 1), w.dispatchClaim(ctx, 1), w.startControlAs(ctx, 1, from))
	}
	operation := rolelease.ControlOperation{ID: ctlMaintenance(0), Kind: kind, Executor: from.connection}
	if kind == rolelease.ControlOperationClearingReset {
		if err := w.startMaintained(ctx, true, 1); err != nil {
			return "", err
		}
		operation.Clears = ctlMaintenance(1)
	}
	batch, err := w.startAs(ctx, operation, from.caller, from.instance, nil)
	if err != nil {
		return "", err
	}
	return ctlOpKey(operation.ID), w.apply(ctx, batch)
}

func (w *ctlWorld) resultOfKind(ctx context.Context, kind rolelease.ControlOperationKind, key string, from ctlSender) error {
	var n int
	if kind == rolelease.ControlOperationCaller {
		n = 1
	}
	in, err := w.resultInput(s3Gen, n, key, from, "ok")
	if err != nil {
		return err
	}
	if ctlIsReset(in) {
		if in.Cleared, err = w.readOp(ctlOpKey(in.Operation.Operation.Clears)); err != nil {
			return err
		}
	}
	return w.decide(ctx, in)
}

func (w *ctlWorld) endInput(key string, from ctlSender) (rolelease.ControlEndInput, error) {
	op, err := w.readOp(key)
	return rolelease.ControlEndInput{Generation: s3Gen, Role: recRole, Operation: op, Executor: from.connection, Caller: from.caller, Instance: from.instance}, err
}

func (w *ctlWorld) decideEnd(ctx context.Context, in rolelease.ControlEndInput) error {
	decision, err := w.impl.end(in)
	if err != nil {
		return err
	}
	if decision.Batch != nil {
		if err := w.apply(ctx, *decision.Batch); err != nil {
			return err
		}
	}
	if decision.Stale {
		return errCtlStale
	}
	return nil
}

func (w *ctlWorld) end(ctx context.Context, key string, from ctlSender) error {
	in, err := w.endInput(key, from)
	if err != nil {
		return err
	}
	return w.decideEnd(ctx, in)
}

func (w *ctlWorld) wantStale(ctx context.Context, what string, send func() error) error {
	before := w.snapshot(ctx)
	answered := send()
	return s3Expect(errors.Is(answered, errCtlStale) && maps.Equal(before, w.snapshot(ctx)), "%s answered %v, want stale, and changed a key %t", what, answered, !maps.Equal(before, w.snapshot(ctx)))
}

func (w *ctlWorld) wantUnwritten(ctx context.Context, what string, send func() error) error {
	before := w.snapshot(ctx)
	answered := send()
	return s3Expect(answered == nil && maps.Equal(before, w.snapshot(ctx)), "%s answered %v, want it acknowledged, and changed a key %t", what, answered, !maps.Equal(before, w.snapshot(ctx)))
}

func ctlEachKind(impl s3Ctl, run func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error) error {
	var errs []error
	for _, kind := range ctlKinds {
		if err := ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error { return run(ctx, w, kind) }); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", kind, err))
		}
	}
	return errors.Join(errs...)
}

func ctlStoresItsStarter(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		start := w.impl.start
		var unstated error
		w.impl.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
			if s.Operation.Kind != kind {
				return start(s)
			}
			s.Operation.StartedBy, s.Operation.Ended = ctlExecutor("conn-x"), true
			silent := s
			silent.Instance = ""
			_, unstated = start(silent)
			return start(s)
		}
		from := ctlStarter()
		key, err := w.startKind(ctx, kind, from)
		if err != nil {
			return err
		}
		op, err := w.opAt(key)
		if err != nil || op == nil {
			return fmt.Errorf("the start left no key: %v", err)
		}
		return s3Check(
			s3Expect(op.Operation.StartedBy == ctlIdentity(from.caller, from.instance) && op.Operation.Executor == from.connection, "the key names the starter %+v on %q, want the verified %+v with the stated instance %q on %q", op.Operation.StartedBy, op.Operation.Executor, from.caller, from.instance, from.connection),
			s3Expect(!op.Operation.Ended, "the key starts with its attempt ended"),
			s3Expect(errors.Is(unstated, rolelease.ErrInvalidRequest), "a start that states no instance answered %v", unstated),
		)
	})
}

func ctlRefusesSenders(impl s3Ctl, refusesCallersResult bool, others map[string]func(*ctlSender)) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		var errs []error
		for name, change := range others {
			from := starter
			change(&from)
			errs = append(errs, w.wantStale(ctx, "the end report of "+name, func() error { return w.end(ctx, key, from) }))
			if kind != rolelease.ControlOperationCaller || refusesCallersResult {
				errs = append(errs, w.wantStale(ctx, "the real result of "+name, func() error { return w.resultOfKind(ctx, kind, key, from) }))
			}
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		ended := w.end(ctx, key, starter)
		op := w.liveOp(key)
		landed := w.resultOfKind(ctx, kind, key, starter)
		head, _, _ := w.head()
		return s3Check(
			s3Expect(ended == nil && op != nil && op.Operation.Ended, "the starter's own end report answered %v and left %+v", ended, op),
			s3Expect(landed == nil && *head == rolelease.ControlHead{} && len(w.ops(ctx)) == 0, "the starter's own real result answered %v and left the head %+v and %d keys", landed, head, len(w.ops(ctx))),
		)
	})
}

func ctlUnknownStarter(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		op, err := w.opAt(key)
		if err != nil {
			return err
		}
		op.Operation.StartedBy = rolelease.ExecutorIdentity{}
		value, err := rolelease.EncodeControlOperation(key, op.Operation)
		if err != nil {
			return err
		}
		w.leases.Put(key, value)
		nobody := starter
		nobody.caller, nobody.instance = rolelease.VerifiedCaller{}, ""
		var errs []error
		for name, from := range map[string]ctlSender{"the starter": starter, "a request that names nobody": nobody} {
			errs = append(errs, w.wantStale(ctx, "the end report of "+name+" on a key of an unknown starter", func() error { return w.end(ctx, key, from) }))
			if kind != rolelease.ControlOperationCaller {
				errs = append(errs, w.wantStale(ctx, "the real result of "+name+" on a key of an unknown starter", func() error { return w.resultOfKind(ctx, kind, key, from) }))
			}
		}
		if kind == rolelease.ControlOperationCaller {
			landed := w.resultOfKind(ctx, kind, key, starter)
			errs = append(errs, s3Expect(landed == nil && w.liveOp(key) == nil, "the real result that the admission record's start claim proves answered %v and left the key %+v", landed, w.liveOp(key)))
		}
		return s3Check(errs...)
	})
}

func ctlEndMembers(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		want := w.liveOp(key).Operation
		want.Ended = true
		before, landed := w.snapshot(ctx), len(w.journal.Landed())
		if err := w.end(ctx, key, starter); err != nil {
			return err
		}
		op, after := w.liveOp(key), w.snapshot(ctx)
		delete(before, key)
		delete(after, key)
		return s3Check(
			w.wantOneBatch("an end report", landed, key),
			s3Expect(op != nil && op.Operation == want, "the end report left the key %+v, want %+v", op, want),
			s3Expect(maps.Equal(before, after), "the end report changed another key than its operation's: %v from %v", after, before),
		)
	})
}

func ctlStaleEnd(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		in, err := w.endInput(key, starter)
		if err != nil {
			return err
		}
		if err := w.resultOfKind(ctx, kind, key, starter); err != nil {
			return err
		}
		before := w.snapshot(ctx)
		late := w.decideEnd(ctx, in)
		return s3Expect(errors.Is(late, rolelease.ErrConditionFailed) && maps.Equal(before, w.snapshot(ctx)), "an end report on the key as read before its real result answered %v and left the key %+v", late, w.liveOp(key))
	})
}

func ctlRepeatedEnd(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		if err := w.end(ctx, key, starter); err != nil {
			return err
		}
		other := starter
		other.instance = "proc-2"
		errs := []error{
			w.wantUnwritten(ctx, "a repeated end report", func() error { return w.otherReplica().end(ctx, key, starter) }),
			w.wantStale(ctx, "another process's report of an attempt that has ended", func() error { return w.end(ctx, key, other) }),
		}
		if err := w.resultOfKind(ctx, kind, key, starter); err != nil {
			return err
		}
		in, err := w.endInput(key, starter)
		if err != nil {
			return err
		}
		in.Operation.Absent = false
		unread := w.decideEnd(ctx, in)
		return s3Check(append(errs,
			w.wantUnwritten(ctx, "a repeated end report whose key a real result deleted", func() error { return w.end(ctx, key, starter) }),
			s3Expect(errors.Is(unread, rolelease.ErrAbsenceUnconfirmed), "an end report over a key not found with no confirmed absence answered %v", unread))...)
	})
}

func ctlLostEndAnswer(impl s3Ctl) error {
	return ctlEachKind(impl, func(ctx context.Context, w *ctlWorld, kind rolelease.ControlOperationKind) error {
		starter := ctlStarter()
		key, err := w.startKind(ctx, kind, starter)
		if err != nil {
			return err
		}
		w.leases.SetMaxBytes(w.leases.StoredBytes())
		full := w.end(ctx, key, starter)
		unstored := w.liveOp(key)
		w.leases.SetMaxBytes(0)
		w.leases.LoseNextAnswer()
		lost := w.end(ctx, key, starter)
		stored := w.liveOp(key)
		return s3Check(
			s3Expect(errors.Is(full, rolelease.ErrStoreFull) && !unstored.Operation.Ended, "an end report that the full store refused answered %v and left %+v", full, unstored),
			s3Expect(errors.Is(lost, rolelease.ErrAnswerLost) && stored.Operation.Ended, "an end report whose write got no answer answered %v and left %+v", lost, stored),
			w.wantUnwritten(ctx, "the report again, to another replica", func() error { return w.otherReplica().end(ctx, key, starter) }),
		)
	})
}

func (w *ctlWorld) endMaintained(ctx context.Context, ids ...string) error {
	var errs []error
	for _, id := range ids {
		errs = append(errs, w.end(ctx, ctlOpKey(id), ctlWinner(0, w.liveOp(ctlOpKey(id)).Operation.Executor)))
	}
	return errors.Join(errs...)
}

func ctlStoredEndInAStart(impl s3Ctl) error {
	return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
		first, next, counted, other := ctlMaintenance(9), ctlMaintenance(10), ctlMaintenance(0), ctlMaintenance(1)
		if err := s3Check(w.startMaintained(ctx, false, 0, 1), w.endMaintained(ctx, counted)); err != nil {
			return err
		}
		beside := w.otherReplica().startReset(ctx, first, counted, "conn-r1")
		if err := s3Check(w.endMaintained(ctx, other), w.otherReplica().startReset(ctx, first, counted, "conn-r1")); err != nil {
			return fmt.Errorf("a clearing reset over keys whose ends are stored: %w", err)
		}
		held := w.otherReplica().startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")
		if err := s3Check(w.endMaintained(ctx, first), w.otherReplica().startMaintenance(ctx, rolelease.ControlOperationReap, ctlMaintenance(4), "conn")); err != nil {
			return fmt.Errorf("a start beside a clearing reset whose end is stored: %w", err)
		}
		if err := s3Check(w.endMaintained(ctx, ctlMaintenance(4)), w.otherReplica().startReset(ctx, next, counted, "conn-r2")); err != nil {
			return fmt.Errorf("the next clearing reset after one whose end is stored: %w", err)
		}
		head, _, _ := w.head()
		return s3Check(
			s3Expect(ctlUnavailable(beside), "a clearing reset beside a key with no end answered %v", beside),
			s3Expect(ctlUnavailable(held), "a start beside a clearing reset with no end answered %v", held),
			s3Expect(head.Clearing == next && head.Open == 3 && w.liveOp(ctlOpKey(first)) == nil, "the next clearing reset left the head %+v and the ended reset's key %+v", head, w.liveOp(ctlOpKey(first))),
		)
	})
}

func ctlStoredEndInADrain(impl s3Ctl) error {
	return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
		reported, timed, reset := ctlMaintenance(0), ctlMaintenance(1), ctlMaintenance(9)
		if err := s3Check(w.startMaintained(ctx, true, 0, 1), w.startReset(ctx, reset, reported, "conn-r")); err != nil {
			return err
		}
		ack, err := w.closeHead(ctx)
		if err != nil {
			return err
		}
		drain := func() (rolelease.DrainState, error) {
			listing, err := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
			if err != nil {
				return rolelease.DrainState{}, err
			}
			return ctlReset(w.impl.drain(s3Gen, recRole, recActivation, ack, ctlAnswer(listing), map[string]bool{ctlOpKey(timed): true}, rolelease.DrainState{}))
		}
		open, err := drain()
		if err != nil {
			return err
		}
		if err := w.endMaintained(ctx, reported, reset); err != nil {
			return err
		}
		done, err := drain()
		if err != nil {
			return err
		}
		forms := map[string][2]bool{}
		for _, op := range done.Remaining {
			forms[op.Operation.ID] = [2]bool{op.Operation.Ended, op.Ended}
		}
		batch, err := w.impl.drainDelete(s3Gen, recRole, recActivation, done)
		if err != nil {
			return fmt.Errorf("the delete of keys whose ends are stored, on the drain %+v: %w", done, err)
		}
		if err := w.apply(ctx, batch); err != nil {
			return err
		}
		return s3Check(
			s3Expect(!open.Complete, "the drain completed over keys with no end"),
			s3Expect(done.Complete && maps.Equal(forms, map[string][2]bool{reported: {true, false}, reset: {true, false}, timed: {false, true}}), "the drain is complete %t, and each key's [reported, timed] ends are %v", done.Complete, forms),
			s3Expect(len(w.ops(ctx)) == 0, "the drain's delete left %d keys", len(w.ops(ctx))),
		)
	})
}

func ctlEditOperation(batch *rolelease.Batch, edit func(*rolelease.ControlOperation)) {
	for n, op := range batch.Ops {
		operation, err := rolelease.DecodeControlOperation(op.Key, op.Value)
		if err != nil {
			continue
		}
		edit(&operation)
		if value, err := rolelease.EncodeControlOperation(op.Key, operation); err == nil {
			batch.Ops[n].Value = value
		}
	}
}

func ctlForgetEnds(ops []rolelease.LiveOperation, match func(rolelease.ControlOperation) bool) []rolelease.LiveOperation {
	ops = slices.Clone(ops)
	for n := range ops {
		if match(ops[n].Operation) {
			ops[n].Operation.Ended = false
		}
	}
	return ops
}

func ctlEndThen(change func(rolelease.ControlEndInput, *rolelease.ControlEndDecision)) func(rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
	return func(in rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
		decision, err := rolelease.DecideControlEnd(in)
		if err == nil {
			change(in, &decision)
		}
		return decision, err
	}
}

type ctlRequestOf struct {
	stored   *rolelease.ControlOperation
	executor *string
	caller   *rolelease.VerifiedCaller
	instance *string
}

// Each member of the association gets one fault in a real result that has no admission record, and one
// in an end report.
func ctlRequestFaults(real s3Ctl) []recFault[s3Ctl] {
	unknown := func(op *rolelease.ControlOperation) bool { return op.StartedBy == rolelease.ExecutorIdentity{} }
	var faults []recFault[s3Ctl]
	for _, f := range []struct {
		name, row string
		change    func(r ctlRequestOf)
	}{
		{"another-identity", "another-principal", func(r ctlRequestOf) { r.caller.Identity = r.stored.StartedBy.Identity }},
		{"another-kind", "another-principal", func(r ctlRequestOf) { r.caller.Kind = r.stored.StartedBy.Kind }},
		{"another-session", "another-principal", func(r ctlRequestOf) { r.caller.Session = r.stored.StartedBy.Session }},
		{"another-process", "another-process", func(r ctlRequestOf) { *r.instance = r.stored.StartedBy.Process }},
		{"another-attempt", "another-attempt", func(r ctlRequestOf) { *r.executor = r.stored.Executor }},
		{"anyone-for-an-unknown-starter", "unknown-starter", func(r ctlRequestOf) {
			if unknown(r.stored) && *r.instance != "" {
				r.stored.StartedBy = ctlIdentity(*r.caller, *r.instance)
			}
		}},
		{"nobody-for-an-unknown-starter", "unknown-starter", func(r ctlRequestOf) {
			if unknown(r.stored) && *r.instance == "" {
				*r.caller, *r.instance = ctlCaller("conn-1"), ctlInstance("conn-1")
				r.stored.StartedBy = ctlExecutor("conn-1")
			}
		}},
	} {
		faults = append(faults,
			recFault[s3Ctl]{"take-a-result-of-" + f.name, f.row, ctlWith(real, func(c *s3Ctl) {
				c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
					if in.Claim == nil {
						f.change(ctlRequestOf{&in.Operation.Operation, &in.Executor, &in.Caller, &in.Instance})
					}
					return rolelease.DecideControlResult(in)
				}
			})},
			recFault[s3Ctl]{"take-an-end-of-" + f.name, f.row, ctlWith(real, func(c *s3Ctl) {
				c.end = func(in rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
					f.change(ctlRequestOf{&in.Operation.Operation, &in.Executor, &in.Caller, &in.Instance})
					return rolelease.DecideControlEnd(in)
				}
			})})
	}
	return faults
}
