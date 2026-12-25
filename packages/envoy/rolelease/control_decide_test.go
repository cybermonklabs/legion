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

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type s3Ctl struct {
	admit     func(string, rolelease.ControlRequest) (rolelease.ControlRecord, rolelease.Batch, error)
	check     func(rolelease.AdmissionRecord, rolelease.ControlRequest) error
	dispatch  func(string, rolelease.Entry, time.Time) (rolelease.ControlRecord, rolelease.Batch, error)
	start     func(rolelease.ControlStart) (rolelease.Batch, error)
	onUnknown func(*ctlWorld, context.Context, int) error
	result    func(rolelease.ControlResultInput) (*rolelease.Batch, error)
	replay    func(rolelease.ControlRecord) rolelease.ControlReplay
	drain     func(uint64, string, string, uint64, rolelease.DrainAnswer, map[string]bool) (rolelease.DrainState, error)
	gate      func(uint64, string, []byte, bool) error
	moveApply func(string, rolelease.Entry, rolelease.MoveDecision) (*rolelease.Batch, error)
	moveCopy  func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error)
	purge     purgeFunc
}

type purgeFunc func(string, rolelease.Entry, *rolelease.Entry, rolelease.LeaseRead, time.Time) (rolelease.Batch, error)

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
		if r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && r.Send != nil && r.Send.Copy != nil {
			if found, ok := b.Peek(rolelease.IndexKey(generation, r.Send.Role, r.Send.Project, r.Send.Copy.Sequence)); ok {
				index = &found
			}
		}
		batch, err := purge(e.Key, e, index, lease, time.Now())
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
		admit:     rolelease.AdmitControl,
		check:     rolelease.CheckControlRequest,
		dispatch:  rolelease.ClaimControlDispatch,
		start:     rolelease.DecideControlStart,
		onUnknown: ctlRecordUncertain,
		result:    rolelease.DecideControlResult,
		replay:    rolelease.ReplayControl,
		drain:     rolelease.DecideDrain,
		gate:      rolelease.CheckRebuildGate,
		moveApply: rolelease.ApplyMoveControl,
		moveCopy:  rolelease.MoveCopy,
		purge:     rolelease.PurgeSendRecord,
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
		Command: command, Digest: rolelease.ControlCommandDigest(command), Owner: rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator-1"},
		Scope: []string{recProject}, Role: recRole, AttemptID: fmt.Sprintf("attempt-%d", n),
	}
}

func ctlHeadKey() string { return rolelease.ControlHeadKey(s3Gen, recRole) }

func ctlOpKey(id string) string { return rolelease.ControlOperationKey(s3Gen, recRole, id) }

func ctlExecutor(name string) rolelease.ExecutorIdentity {
	return rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-" + name, Process: "proc-" + name}
}

func ctlInstance(name, process string) rolelease.ExecutorIdentity {
	executor := ctlExecutor(name)
	executor.Process = process
	return executor
}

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

func (w *ctlWorld) ops(ctx context.Context) []rolelease.LiveOperation {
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
	return ops
}

func (w *ctlWorld) control(n int) (rolelease.ControlRecord, rolelease.Entry, error) {
	e, ok := w.leases.Peek(s3Key(n))
	if !ok || e.Deleted {
		return rolelease.ControlRecord{}, e, fmt.Errorf("%s holds no record", s3Key(n))
	}
	r, err := rolelease.DecodeAdmissionRecord(s3Key(n), e.Value)
	if err != nil || r.Control == nil {
		return rolelease.ControlRecord{}, e, fmt.Errorf("%s holds no CONTROL record: %v", s3Key(n), err)
	}
	return *r.Control, e, nil
}

func (w *ctlWorld) apply(ctx context.Context, batch rolelease.Batch) error {
	_, err := w.leases.Apply(ctx, batch)
	return err
}

func (w *ctlWorld) admit(ctx context.Context, n int) error {
	key := s3Key(n)
	if e, ok := w.leases.Peek(key); ok {
		r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
		if err != nil {
			return err
		}
		return w.impl.check(r, ctlRequest(n))
	}
	_, batch, err := w.impl.admit(key, ctlRequest(n))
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
	_, batch, err := w.impl.dispatch(s3Key(n), read, time.Now().UTC())
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) startBatch(ctx context.Context, operation rolelease.ControlOperation, claim *rolelease.ControlClaim) (rolelease.Batch, error) {
	head, revision, err := w.head()
	if err != nil {
		return rolelease.Batch{}, err
	}
	return w.impl.start(rolelease.ControlStart{Generation: s3Gen, Role: recRole, Head: head, HeadRevision: revision, Operations: w.ops(ctx), NCtl: w.nctl, Operation: operation, Identity: ctlExecutor(operation.Executor), Claim: claim})
}

func (w *ctlWorld) startControl(ctx context.Context, n int, executor string) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: s3ID(n), Kind: rolelease.ControlOperationCaller, Executor: executor}, &rolelease.ControlClaim{Key: s3Key(n), Read: read, At: time.Now().UTC()})
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	w.act(s3Key(n))
	return nil
}

func (w *ctlWorld) startMaintenance(ctx context.Context, kind rolelease.ControlOperationKind, id, executor string) error {
	batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: id, Kind: kind, Executor: executor}, nil)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *ctlWorld) liveOp(ctx context.Context, key string) *rolelease.LiveOperation {
	for _, op := range w.ops(ctx) {
		if op.Key == key {
			return &op
		}
	}
	return nil
}

func (w *ctlWorld) resultOf(ctx context.Context, n int, opKey, executor, result string) error {
	head, revision, err := w.head()
	if err != nil {
		return err
	}
	in := rolelease.ControlResultInput{Generation: s3Gen, Role: recRole, HeadRevision: revision, Operation: w.liveOp(ctx, opKey), Executor: executor, Identity: ctlExecutor(executor), AttemptID: ctlRequest(n).AttemptID, Result: result}
	if head != nil {
		in.Head = *head
	}
	if n > 0 {
		_, read, err := w.control(n)
		if err != nil {
			return err
		}
		in.Claim = &rolelease.ControlClaim{Key: s3Key(n), Read: read}
	}
	batch, err := w.impl.result(in)
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func (w *ctlWorld) lateResult(ctx context.Context, generation uint64, n int, connection string, executor rolelease.ExecutorIdentity, result string) error {
	claimKey := rolelease.AdmissionKey(generation, s3ID(n))
	claim, ok := w.leases.Peek(claimKey)
	if !ok || claim.Deleted {
		return fmt.Errorf("%s holds no record", claimKey)
	}
	in := rolelease.ControlResultInput{
		Generation: generation, Role: recRole, Claim: &rolelease.ControlClaim{Key: claimKey, Read: claim},
		Executor: connection, Identity: executor, AttemptID: ctlRequest(n).AttemptID, Result: result,
	}
	headKey := rolelease.ControlHeadKey(generation, recRole)
	if op, ok := w.leases.Peek(rolelease.ControlOperationKey(generation, recRole, s3ID(n))); ok && !op.Deleted {
		operation, err := rolelease.DecodeControlOperation(op.Key, op.Value)
		if err != nil {
			return err
		}
		in.Operation = &rolelease.LiveOperation{Key: op.Key, Revision: op.Revision, Operation: operation, Ended: w.ended[op.Key]}
		head, ok := w.leases.Peek(headKey)
		if !ok {
			return fmt.Errorf("%s holds an operation key and no head", headKey)
		}
		if in.Head, err = rolelease.DecodeControlHead(headKey, head.Value); err != nil {
			return err
		}
		in.HeadRevision = head.Revision
	}
	batch, err := w.impl.result(in)
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func ctlRecordUncertain(w *ctlWorld, ctx context.Context, n int) error {
	_, read, err := w.control(n)
	if err != nil {
		return err
	}
	_, batch, err := rolelease.RecordControlUncertain(s3Key(n), read)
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
		Quiesced: &rolelease.Quiesced{FenceAck: rolelease.StreamPosition{StreamID: recStream, Sequence: 9}, ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: 4}},
	}
	return rolelease.MoveInput{ActivationID: activation, Activating: activating, Scan: rolelease.MoveScan{Complete: true, CapturedAt: time.Now()}}
}

func (w *ctlWorld) close(ctx context.Context, n int, activation string) error {
	record, read, err := w.control(n)
	if err != nil {
		return err
	}
	decision, err := rolelease.DecideMoveControl(ctlQuiesced(activation), record)
	if err != nil {
		return err
	}
	batch, err := w.impl.moveApply(s3Key(n), read, decision)
	if err != nil || batch == nil {
		return err
	}
	return w.apply(ctx, *batch)
}

func (w *ctlWorld) generationMove(ctx context.Context) error {
	key, err := rolelease.CompleteKey(s3Gen)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: s3Gen, From: s3Gen - 1})
	if err != nil {
		return err
	}
	w.leases.Put(key, value)
	obj := leasetest.NewGenerationObject()
	advanced(obj, s3Gen+1)
	return newHelper(w.leases, obj, realMove.with(func(s *moveSteps) { s.copy = w.impl.moveCopy })).run(ctx, actID(int(s3Gen)+1))
}

func (w *ctlWorld) prepare(ctx context.Context) error {
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: time.Now().UTC().Add(-time.Hour)})
	if err != nil {
		return err
	}
	record, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
	if err != nil {
		return err
	}
	head, revision, err := w.head()
	if err != nil {
		return err
	}
	read := rolelease.HeadRead{}
	if head != nil {
		read = rolelease.HeadRead{Head: *head, Revision: revision, Found: true}
	}
	prepared, err := rolelease.DecidePrepare(rolelease.PrepareRequest{
		Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, Role: recRole, ActivationID: recActivation, Mover: rolelease.MoverOperator, At: time.Now(),
		AccountsMoved: rolelease.KeyRead{Entry: rolelease.Entry{Key: rolelease.AccountsMovedKey, Value: moved, Revision: 1}, Found: true}, Lease: record, Head: read,
	})
	if err != nil || prepared.Batch == nil {
		return err
	}
	return w.apply(ctx, *prepared.Batch)
}

func ctlCopyRewrite(rewrite func(rolelease.ControlRecord) *rolelease.ControlRecord) func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error) {
	return func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
		plan, err := rolelease.MoveCopy(copy, movingAck, listing, at)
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
					s3Expect(admitted.State == rolelease.ControlAdmitted && admitted.Command == req.Command && admitted.Digest == req.Digest && admitted.Owner == req.Owner && slices.Equal(admitted.Scope, req.Scope) && admitted.AttemptID == req.AttemptID, "the admission holds %+v", admitted),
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
					_, batch, err := w.impl.dispatch(s3Key(1), read, time.Now().UTC())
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
					batch, err := w.startBatch(ctx, rolelease.ControlOperation{ID: s3ID(1), Kind: rolelease.ControlOperationCaller, Executor: fmt.Sprintf("conn-%d", n)}, &rolelease.ControlClaim{Key: s3Key(1), Read: read, At: time.Now().UTC()})
					if err != nil {
						return err
					}
					batches[n] = batch
				}
				landed := ctlRace(100, func(n int) error {
					if err := w.apply(ctx, batches[n]); err != nil {
						return err
					}
					w.act(s3Key(1))
					return nil
				})
				return s3Check(s3Expect(landed == 1, "%d of 100 starts landed", landed), s3Expect(w.actsOf(s3Key(1)) == 1, "the act ran %d times", w.actsOf(s3Key(1))))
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
					s3Expect(w.actsOf(s3Key(1)) == 1, "the act ran %d times", w.actsOf(s3Key(1))),
				)
			})
		}},
		{"start-without-instance", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 1); err != nil {
					return err
				}
				_, read, _ := w.control(1)
				head, revision, err := w.head()
				if err != nil {
					return err
				}
				silent := ctlInstance("conn-1", "")
				claim := rolelease.ControlClaim{Key: s3Key(1), Read: read, At: time.Now().UTC()}
				batch, refused := w.impl.start(rolelease.ControlStart{Generation: s3Gen, Role: recRole, Head: head, HeadRevision: revision, Operations: w.ops(ctx), NCtl: w.nctl, Operation: rolelease.ControlOperation{ID: s3ID(1), Kind: rolelease.ControlOperationCaller, Executor: "conn-1"}, Identity: silent, Claim: &claim})
				if refused == nil {
					if err := w.apply(ctx, batch); err != nil {
						return err
					}
				}
				_, _, claimRefused := rolelease.ClaimControlStart(claim.Key, claim.Read, silent, claim.At)
				after, _, _ := w.control(1)
				return s3Check(
					s3Expect(errors.Is(refused, rolelease.ErrInvalidRequest), "a start that states no instance answered %v", refused),
					s3Expect(errors.Is(claimRefused, rolelease.ErrInvalidRequest), "a start claim that states no instance answered %v", claimRefused),
					s3Expect(after.State == rolelease.ControlDispatched && after.StartedBy == nil, "a start that states no instance left %+v", after),
				)
			})
		}},
	}
	faults := []recFault[s3Ctl]{
		{"start-a-started-record-again", "duplicates", ctlWith(real, func(c *s3Ctl) { c.start = ctlRestart })},
		{"accept-a-start-that-states-no-instance", "start-without-instance", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Identity.Process == "" {
					s.Identity.Process = s.Operation.Executor
				}
				return rolelease.DecideControlStart(s)
			}
		})},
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
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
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
					s3Expect(replay.Step == rolelease.ControlStepEffectUnknown && replay.Result == "", "the same id answers %+v, want effect unknown", replay),
					s3Expect(again != nil && w.actsOf(s3Key(1)) == 1, "the frozen id ran %d acts (start answered %v)", w.actsOf(s3Key(1)), again),
					s3Expect(w.actsOf(s3Key(2)) == 1, "the new id ran %d acts", w.actsOf(s3Key(2))),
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
					s3Expect(other != nil && frozen.State == rolelease.ControlEffectUnknown, "another executor's result answered %v and left %s", other, frozen.State),
					s3Expect(changed != nil, "a second result was taken"),
					s3Expect(replay.Step == rolelease.ControlStepResult && replay.Result == "released", "the record replays %+v", replay),
				)
			})
		}},
		{"late-result", func(impl s3Ctl) error {
			var errs []error
			for _, run := range []struct {
				name       string
				generation uint64
				connection string
				after      func(ctx context.Context, w *ctlWorld) error
			}{
				{"reset", s3Gen, "conn-1b", ctlClearingReset},
				{"takeover", s3Gen, "conn-1", ctlTakeover},
				{"drain", s3Gen, "conn-1b", ctlDrainAndClose},
				{"generation", s3Gen + 1, "conn-1b", func(ctx context.Context, w *ctlWorld) error { return w.generationMove(ctx) }},
			} {
				errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
					if err := w.running(ctx, 1, "conn-1"); err != nil {
						return err
					}
					lostStart := w.startControl(ctx, 1, "conn-2")
					if run.name != "takeover" {
						if err := w.impl.onUnknown(w, ctx, 1); err != nil {
							return err
						}
					}
					if err := run.after(ctx, w); err != nil {
						return err
					}
					key := rolelease.AdmissionKey(run.generation, s3ID(1))
					landed := len(w.journal.Landed())
					other := w.lateResult(ctx, run.generation, 1, "conn-2", ctlExecutor("conn-2"), "denied")
					otherWrote := len(w.journal.Landed()) != landed
					var instances []error
					for _, instance := range []rolelease.ExecutorIdentity{ctlInstance("conn-1", "proc-conn-1-sibling"), ctlInstance("conn-1", "proc-conn-1-restarted")} {
						landed := len(w.journal.Landed())
						refused := w.lateResult(ctx, run.generation, 1, run.connection, instance, "denied")
						instances = append(instances, s3Expect(errors.Is(refused, rolelease.ErrControlResult) && len(w.journal.Landed()) == landed, "after the %s a late result from instance %q of the original listener answered %v and wrote %t", run.name, instance.Process, refused, len(w.journal.Landed()) != landed))
					}
					original := w.lateResult(ctx, run.generation, 1, run.connection, ctlExecutor("conn-1"), "released")
					e, _ := w.leases.Peek(key)
					r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
					if err != nil {
						return err
					}
					return s3Check(append(instances,
						s3Expect(lostStart != nil, "the second executor's start claim landed"),
						s3Expect(errors.Is(other, rolelease.ErrControlResult) && !otherWrote, "after the %s a late result from the executor that lost the start claim answered %v and wrote %t", run.name, other, otherWrote),
						s3Expect(original == nil, "after the %s the original executor's late result answered %v", run.name, original),
						s3Expect(w.impl.replay(*r.Control) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "after the %s %s replays %+v", run.name, key, w.impl.replay(*r.Control)),
						s3Expect(w.actsOf(s3Key(1)) == 1, "the act ran %d times", w.actsOf(s3Key(1))),
					)...)
				}))
			}
			return s3Check(errs...)
		}},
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
		{"result-from-another-executor", "original-executor-result", ctlWith(real, func(c *s3Ctl) { c.result = ctlResultFromAnyExecutor })},
		{"accept-a-late-result-from-another-executor", "late-result", ctlWith(real, func(c *s3Ctl) { c.result = ctlResultFromAnyExecutor })},
		{"accept-a-late-result-from-another-instance-of-the-listener", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (*rolelease.Batch, error) {
				if in.Claim != nil {
					r, err := rolelease.DecodeAdmissionRecord(in.Claim.Key, in.Claim.Read.Value)
					if err == nil && r.Control != nil && r.Control.StartedBy != nil && r.Control.StartedBy.Kind == in.Identity.Kind && r.Control.StartedBy.Identity == in.Identity.Identity {
						in.Identity.Process = r.Control.StartedBy.Process
					}
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"refuse-the-original-executors-late-result-after-a-generation-change", "late-result", ctlWith(real, func(c *s3Ctl) {
			c.result = func(in rolelease.ControlResultInput) (*rolelease.Batch, error) {
				if in.Claim == nil {
					return rolelease.DecideControlResult(in)
				}
				if info, err := rolelease.ParseKey(in.Claim.Key); err == nil && info.Generation != s3Gen {
					return nil, fmt.Errorf("%w: the record is of generation %d", rolelease.ErrControlResult, info.Generation)
				}
				return rolelease.DecideControlResult(in)
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func ctlResultFromAnyExecutor(in rolelease.ControlResultInput) (*rolelease.Batch, error) {
	if in.Claim != nil {
		if r, err := rolelease.DecodeAdmissionRecord(in.Claim.Key, in.Claim.Read.Value); err == nil && r.Control != nil && r.Control.StartedBy != nil {
			in.Identity, in.AttemptID = *r.Control.StartedBy, r.Control.AttemptID
		}
	}
	if in.Operation != nil {
		in.Executor = in.Operation.Operation.Executor
	}
	return rolelease.DecideControlResult(in)
}

func ctlClearingReset(ctx context.Context, w *ctlWorld) error {
	w.ended[ctlOpKey(s3ID(1))] = true
	if err := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, s3Hex(0x7100), "conn-r"); err != nil {
		return err
	}
	head, revision, err := w.head()
	if err != nil {
		return err
	}
	var cleared []rolelease.LiveOperation
	for _, op := range w.ops(ctx) {
		if op.Operation.Kind != rolelease.ControlOperationClearingReset {
			cleared = append(cleared, op)
		}
	}
	batch, err := rolelease.DecideClearingResetAnswer(s3Gen, recRole, *head, revision, cleared)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func ctlTakeover(ctx context.Context, w *ctlWorld) error {
	takeover := s3Hex(0x7200)
	if err := w.startMaintenance(ctx, rolelease.ControlOperationTakeover, takeover, "conn-9"); err != nil {
		return err
	}
	return w.resultOf(ctx, 0, ctlOpKey(takeover), "conn-9", "taken")
}

func ctlDrainAndClose(ctx context.Context, w *ctlWorld) error {
	head, revision, err := w.head()
	if err != nil {
		return err
	}
	prepared, err := rolelease.PrepareControlHead(head, recActivation)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeControlHead(ctlHeadKey(), prepared)
	if err != nil {
		return err
	}
	applied, err := w.leases.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.UpdateOp(ctlHeadKey(), value, revision)))
	if err != nil {
		return err
	}
	w.ended[ctlOpKey(s3ID(1))] = true
	listing, err := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
	if err != nil {
		return err
	}
	drained, err := w.impl.drain(s3Gen, recRole, recActivation, applied.Revisions[0], rolelease.DrainAnswer{Replies: 1, Listing: listing}, w.ended)
	if err != nil {
		return err
	}
	if !drained.Complete {
		return errors.New("the drain did not complete over the ended key")
	}
	head, revision, err = w.head()
	if err != nil {
		return err
	}
	batch, err := rolelease.DrainDelete(s3Gen, recRole, *head, revision, drained.Remaining)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	return w.close(ctx, 1, recActivation)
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
				if err := w.impl.onUnknown(w, ctx, 2); err != nil {
					return err
				}
				if err := w.admit(ctx, 3); err != nil {
					return err
				}
				if err := w.dispatchClaim(ctx, 3); err != nil {
					return err
				}
				before2, _, _ := w.control(2)
				knownErr := w.close(ctx, 1, recActivation)
				for _, n := range []int{2, 3} {
					if err := w.close(ctx, n, recActivation); err != nil {
						return err
					}
				}
				known, _, _ := w.control(1)
				frozen, _, _ := w.control(2)
				closed, _, _ := w.control(3)
				changed := ctlRequest(2)
				changed.AttemptID = "attempt-new"
				r2, _ := w.leases.Peek(s3Key(2))
				rec2, _ := rolelease.DecodeAdmissionRecord(s3Key(2), r2.Value)
				return s3Check(
					s3Expect(errors.Is(knownErr, rolelease.ErrRecordState), "the move decided the known result: %v", knownErr),
					s3Expect(w.impl.replay(known) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "the known id replays %+v", w.impl.replay(known)),
					s3Expect(w.impl.replay(frozen).Step == rolelease.ControlStepEffectUnknown, "the uncertain id replays %+v", w.impl.replay(frozen)),
					s3Expect(frozen.AttemptID == before2.AttemptID && frozen.StartedBy != nil && before2.StartedBy != nil && *frozen.StartedBy == *before2.StartedBy && frozen.StartedAt.Equal(before2.StartedAt) && frozen.Digest == before2.Digest && frozen.Owner == before2.Owner, "the move changed the uncertain id's bindings: %+v from %+v", frozen, before2),
					s3Expect(w.impl.check(rec2, ctlRequest(2)) == nil && w.impl.check(rec2, changed) != nil, "the binding checks changed across the move"),
					s3Expect(w.impl.replay(closed).Step == rolelease.ControlStepFresh, "the never-started id replays %+v", w.impl.replay(closed)),
					s3Expect(w.actsOf(s3Key(1)) == 1 && w.actsOf(s3Key(2)) == 1 && w.actsOf(s3Key(3)) == 0, "acts %v", w.acts),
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
				_, recorded := w.leases.Peek(s3Key(2))
				return s3Check(s3Expect(errors.Is(err, rolelease.ErrStoreFull) && !recorded, "the full store answered %v with a record %t", err, recorded), s3Expect(w.actsOf(s3Key(2)) == 0, "the refused control acted"))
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
					e, _ := w.leases.Peek(s3Key(n))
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
				return s3Check(append(errs, s3Expect(w.actsOf(s3Key(1)) == 1 && w.actsOf(s3Key(2)) == 1 && w.actsOf(s3Key(3)) == 0, "acts %v", w.acts))...)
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
				_, refusal, err := rolelease.AdmitRefusal(s3Key(4), s3Send("pub-4"), rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, refusal); err != nil {
					return err
				}
				before := map[int][]byte{}
				for _, n := range []int{1, 2} {
					e, _ := w.leases.Peek(s3Key(n))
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
					e, ok := w.leases.Peek(s3Key(n))
					if !ok || e.Deleted || !bytes.Equal(e.Value, before[n]) {
						errs = append(errs, fmt.Errorf("the SEND purge left id %d as %q, not its record %q", n, e.Value, before[n]))
						continue
					}
					control, _, err := w.control(n)
					errs = append(errs, err, s3Expect(w.impl.replay(control) == replays[n], "id %d replays %+v past the SEND purge", n, w.impl.replay(control)))
				}
				after, _, _ := w.head()
				return s3Check(append(errs,
					s3Expect(head != nil && after != nil && *after == *head && w.liveOp(ctx, ctlOpKey(s3ID(2))) != nil, "the SEND purge changed the head %+v to %+v or the effect-unknown key", head, after))...)
			})
		}},
		{"result-before-close", func(impl s3Ctl) error {
			var errs []error
			for _, closeFirst := range []bool{false, true} {
				errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
					if err := w.running(ctx, 1, "conn-1"); err != nil {
						return err
					}
					if err := w.impl.onUnknown(w, ctx, 1); err != nil {
						return err
					}
					record, _, err := w.control(1)
					if err != nil {
						return err
					}
					decision, err := rolelease.DecideMoveControl(ctlQuiesced(recActivation), record)
					if err != nil {
						return err
					}
					apply := func() error {
						_, read, err := w.control(1)
						if err != nil {
							return err
						}
						batch, err := w.impl.moveApply(s3Key(1), read, decision)
						if err != nil || batch == nil {
							return err
						}
						return w.apply(ctx, *batch)
					}
					if closeFirst {
						if err := apply(); err != nil {
							return err
						}
					}
					if err := w.lateResult(ctx, s3Gen, 1, "conn-1", ctlExecutor("conn-1"), "released"); err != nil {
						return fmt.Errorf("close first %t: the original executor's late result answered %v", closeFirst, err)
					}
					if err := apply(); err != nil {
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
			c.moveApply = func(key string, read rolelease.Entry, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || r.Control.State != rolelease.ControlEffectUnknown {
					return rolelease.ApplyMoveControl(key, read, d)
				}
				fresh := rolelease.ControlRecord{State: rolelease.ControlAdmitted, Command: r.Control.Command, Digest: r.Control.Digest, Owner: r.Control.Owner, Scope: r.Control.Scope, Role: r.Control.Role, AttemptID: r.Control.AttemptID}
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
				return &rolelease.ControlRecord{State: rolelease.ControlAdmitted, Command: r.Command, Digest: r.Digest, Owner: r.Owner, Scope: r.Scope, Role: r.Role, AttemptID: r.AttemptID}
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
			c.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Control != nil {
					return rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, read.Revision)), nil
				}
				return rolelease.PurgeSendRecord(key, read, index, lease, now)
			}
		})},
		{"close-effect-unknown-over-a-recorded-result", "result-before-close", ctlWith(real, func(c *s3Ctl) {
			c.moveApply = func(key string, read rolelease.Entry, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || r.Control.State != rolelease.ControlDone {
					return rolelease.ApplyMoveControl(key, read, d)
				}
				closed := *r.Control
				closed.State, closed.Result, closed.ClosedBy = rolelease.ControlEffectUnknown, "", d.ActivationID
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
				_, sendBatch, err := rolelease.AdmitSend(s3Key(1), s3Send("pub-1"))
				if err != nil {
					return err
				}
				if err := w.apply(ctx, sendBatch); err != nil {
					return err
				}
				if err := w.admit(ctx, 2); err != nil {
					return err
				}
				landed := len(w.journal.Landed())
				controlOverSend := w.admit(ctx, 1)
				e, _ := w.leases.Peek(s3Key(2))
				r, _ := rolelease.DecodeAdmissionRecord(s3Key(2), e.Value)
				_, sendOverControl := rolelease.AnswerSendRetry(r, s3Retry())
				return s3Check(
					s3Expect(errors.Is(controlOverSend, rolelease.ErrAdmissionReuse), "a CONTROL over a SEND id answered %v", controlOverSend),
					s3Expect(errors.Is(sendOverControl, rolelease.ErrAdmissionReuse), "a SEND over a CONTROL id answered %v", sendOverControl),
					s3Expect(len(w.journal.Landed()) == landed, "a refused reuse wrote something"),
				)
			})
		}},
		{"changed-binding", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.admit(ctx, 1); err != nil {
					return err
				}
				e, _ := w.leases.Peek(s3Key(1))
				r, _ := rolelease.DecodeAdmissionRecord(s3Key(1), e.Value)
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
						w.act(s3Key(1))
					}
					if s.name != "admission" && s.name != "real result" {
						errs = append(errs, s3Expect(s.step() != nil, "the %s ran again after its lost answer", s.name))
					}
				}
				head, _, _ := w.head()
				errs = append(errs, s3Expect(w.actsOf(s3Key(1)) == 1, "the act ran %d times", w.actsOf(s3Key(1))), s3Expect(head != nil && head.Open == 0, "the head holds %+v after the result", head))
				w.leases.LoseNextAnswer()
				lost := w.prepare(ctx)
				landed := len(w.journal.Landed())
				again := w.prepare(ctx)
				prepared, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
				closed, _, _ := w.head()
				errs = append(errs, err,
					s3Expect(errors.Is(lost, rolelease.ErrAnswerLost) && prepared.State == rolelease.RecordPrepared && closed != nil && closed.Closed == recActivation, "after the lost prepare answer (%v) the role reads %s with the head %+v", lost, prepared.State, closed),
					s3Expect(again == nil && len(w.journal.Landed()) == landed, "the prepare ran again after its lost answer: %v", again))
				startedAfter := w.running(ctx, 2, "conn-2")
				known, _, _ := w.control(1)
				waiting, _, _ := w.control(2)
				return s3Check(append(errs,
					s3Expect(errors.Is(startedAfter, rolelease.ErrControlUnavailable) && waiting.State == rolelease.ControlDispatched && w.actsOf(s3Key(2)) == 0, "a CONTROL after the prepare's lost answer started: %v, %s", startedAfter, waiting.State),
					s3Expect(w.impl.replay(known) == rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "released"}, "the known id replays %+v after the prepare", w.impl.replay(known)))...)
			})
		}},
	}
	faults := []recFault[s3Ctl]{
		{"skip-the-binding-checks", "changed-binding", ctlWith(real, func(c *s3Ctl) {
			c.check = func(rolelease.AdmissionRecord, rolelease.ControlRequest) error { return nil }
		})},
		{"skip-the-binding-checks", "cross-kind", ctlWith(real, func(c *s3Ctl) {
			c.check = func(rolelease.AdmissionRecord, rolelease.ControlRequest) error { return nil }
		})},
	}
	recRunRows(t, real, rows, faults)
}

func TestLegacyControlSerializationDecisions(t *testing.T) {
	real := realCtl()
	unavailable := func(err error) bool { return errors.Is(err, rolelease.ErrControlUnavailable) }
	maintenance := func(n int) string { return s3Hex(0x7000 + n) }
	rows := []recRow[s3Ctl]{
		{"start", func(impl s3Ctl) error {
			var errs []error
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				if err := w.running(ctx, 1, "conn-1"); err != nil {
					return err
				}
				head, _, _ := w.head()
				record, _, _ := w.control(1)
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(1), "conn-2"); err != nil {
					return err
				}
				second, _, _ := w.head()
				return s3Check(s3Expect(head != nil && head.Open == 1 && w.liveOp(ctx, ctlOpKey(s3ID(1))) != nil, "the first start left head %+v", head),
					s3Expect(record.State == rolelease.ControlStarted, "the start claim left %s", record.State), s3Expect(second.Open == 2, "the second start left open %d", second.Open))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 2 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(n), "conn"); err != nil {
						return err
					}
				}
				reset := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(9), "conn-r")
				return s3Expect(unavailable(reset), "a clearing reset beside live keys answered %v", reset)
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 2 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(n), "conn"); err != nil {
						return err
					}
					w.ended[ctlOpKey(maintenance(n))] = true
				}
				if err := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(9), "conn-r"); err != nil {
					return err
				}
				w.ended[ctlOpKey(maintenance(9))] = true
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(2), "conn"); err != nil {
					return fmt.Errorf("N_ctl-1 keys and an ended clearing reset refused a start: %w", err)
				}
				head, _, _ := w.head()
				atCap := w.startMaintenance(ctx, rolelease.ControlOperationReap, maintenance(3), "conn")
				return s3Check(s3Expect(head.Open == w.nctl+1, "open is %d, want N_ctl+1=%d", head.Open, w.nctl+1), s3Expect(unavailable(atCap), "a start at N_ctl answered %v", atCap))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				head, _ := rolelease.PrepareControlHead(nil, recActivation)
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), head)
				w.leases.Put(ctlHeadKey(), value)
				closed := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(1), "conn")
				return s3Expect(unavailable(closed), "a start while closed answered %v", closed)
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				w.nctl = 5
				for n := range 5 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(n), "conn"); err != nil {
						return err
					}
				}
				w.nctl = 3
				over := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(8), "conn")
				if err := w.resultOf(ctx, 0, ctlOpKey(maintenance(0)), "conn", "ok"); err != nil {
					return err
				}
				lowered, _, _ := w.head()
				for n := 1; n < 5; n++ {
					w.ended[ctlOpKey(maintenance(n))] = true
				}
				reset := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(9), "conn-r")
				return s3Check(s3Expect(unavailable(over), "a start over a head of N_ctl+2 answered %v", over), s3Expect(lowered.Open == 4, "the result left open %d", lowered.Open), s3Expect(reset == nil, "the clearing reset over the high head answered %v", reset))
			}))
			errs = append(errs, ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				first, err := w.startBatch(ctx, rolelease.ControlOperation{ID: maintenance(1), Kind: rolelease.ControlOperationRenewal, Executor: "a"}, nil)
				if err != nil {
					return err
				}
				second, err := w.startBatch(ctx, rolelease.ControlOperation{ID: maintenance(2), Kind: rolelease.ControlOperationRenewal, Executor: "b"}, nil)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, first); err != nil {
					return err
				}
				lost := w.apply(ctx, second)
				reread := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(2), "b")
				head, _, _ := w.head()
				return s3Check(s3Expect(errors.Is(lost, rolelease.ErrConditionFailed), "the second start on the same head answered %v", lost), s3Expect(reread == nil && head.Open == 2, "the reread start answered %v with open %d", reread, head.Open))
			}))
			return s3Check(errs...)
		}},
		{"prepare", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				readHead, _, _ := w.head()
				prepared, err := rolelease.PrepareControlHead(readHead, recActivation)
				if err != nil {
					return err
				}
				if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(1), "early"); err != nil {
					return err
				}
				staleStart, err := w.startBatch(ctx, rolelease.ControlOperation{ID: maintenance(2), Kind: rolelease.ControlOperationRenewal, Executor: "late"}, nil)
				if err != nil {
					return err
				}
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), prepared)
				stalePrepare := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.CreateOp(ctlHeadKey(), value)))
				head, revision, _ := w.head()
				prepared, err = rolelease.PrepareControlHead(head, recActivation)
				if err != nil {
					return err
				}
				value, _ = rolelease.EncodeControlHead(ctlHeadKey(), prepared)
				if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.UpdateOp(ctlHeadKey(), value, revision))); err != nil {
					return err
				}
				afterPrepare := w.apply(ctx, staleStart)
				drainSet := w.ops(ctx)
				head, revision, _ = w.head()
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
					s3Expect(len(drainSet) == 1 && drainSet[0].Key == ctlOpKey(maintenance(1)), "the drain set is %+v", drainSet),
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
				if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
					return err
				}
				if err := w.impl.onUnknown(w, ctx, 2); err != nil {
					return err
				}
				head, _, _ := w.head()
				return s3Check(s3Expect(w.liveOp(ctx, ctlOpKey(s3ID(1))) == nil, "the real result kept its key"),
					s3Expect(w.liveOp(ctx, ctlOpKey(s3ID(2))) != nil, "the effect-unknown answer deleted its key"),
					s3Expect(head.Open == 1, "open is %d, want 1", head.Open))
			})
		}},
		{"clearing-reset", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 3 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(n), "conn"); err != nil {
						return err
					}
				}
				live := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(9), "conn-r")
				if !unavailable(live) {
					return fmt.Errorf("a clearing reset beside live keys answered %v", live)
				}
				for n := range 3 {
					w.ended[ctlOpKey(maintenance(n))] = true
				}
				if err := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(9), "conn-r"); err != nil {
					return fmt.Errorf("the clearing reset at N_ctl keys: %w", err)
				}
				waits := w.startMaintenance(ctx, rolelease.ControlOperationReap, maintenance(4), "conn")
				w.ended[ctlOpKey(maintenance(9))] = true
				if err := w.startMaintenance(ctx, rolelease.ControlOperationClearingReset, maintenance(10), "conn-s"); err != nil {
					return fmt.Errorf("the next clearing reset: %w", err)
				}
				firstGone := w.liveOp(ctx, ctlOpKey(maintenance(9))) == nil
				head, revision, _ := w.head()
				var cleared []rolelease.LiveOperation
				for _, op := range w.ops(ctx) {
					if op.Operation.Kind != rolelease.ControlOperationClearingReset {
						cleared = append(cleared, op)
					}
				}
				batch, err := rolelease.DecideClearingResetAnswer(s3Gen, recRole, *head, revision, cleared)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				after, _, _ := w.head()
				return s3Check(
					s3Expect(unavailable(waits), "a start beside a live clearing reset answered %v", waits),
					s3Expect(firstGone, "the next clearing reset kept the ended one's key"),
					s3Expect(after.Open == 1 && len(w.ops(ctx)) == 1, "the answer left open %d and %d keys", after.Open, len(w.ops(ctx))),
				)
			})
		}},
		{"drain", func(impl s3Ctl) error {
			return ctlBubble(impl, func(ctx context.Context, w *ctlWorld) error {
				for n := range 3 {
					if err := w.startMaintenance(ctx, rolelease.ControlOperationRenewal, maintenance(n), "conn"); err != nil {
						return err
					}
				}
				before, _ := w.leases.List(ctx)
				head, revision, _ := w.head()
				prepared, _ := rolelease.PrepareControlHead(head, recActivation)
				value, _ := rolelease.EncodeControlHead(ctlHeadKey(), prepared)
				applied, err := w.leases.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.UpdateOp(ctlHeadKey(), value, revision)))
				if err != nil {
					return err
				}
				ack := applied.Revisions[0]
				if err := w.resultOf(ctx, 0, ctlOpKey(maintenance(0)), "conn", "ok"); err != nil {
					return err
				}
				answer := func(replies int) rolelease.DrainAnswer {
					listing, _ := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
					return rolelease.DrainAnswer{Replies: replies, Listing: listing}
				}
				withoutHead := answer(1)
				withoutHead.Listing.Entries = slices.DeleteFunc(slices.Clone(withoutHead.Listing.Entries), func(e rolelease.Entry) bool { return e.Key == ctlHeadKey() })
				var errs []error
				for name, a := range map[string]rolelease.DrainAnswer{"split": answer(2), "predating": {Replies: 1, Listing: before}, "headless": withoutHead} {
					_, err := w.impl.drain(s3Gen, recRole, recActivation, ack, a, w.ended)
					errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrDrainAnswer), "the %s answer counted: %v", name, err))
				}
				_, other := w.impl.drain(s3Gen, recRole, recOtherMove, ack, answer(1), w.ended)
				open, err := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(1), w.ended)
				if err != nil {
					return err
				}
				w.ended[ctlOpKey(maintenance(1))], w.ended[ctlOpKey(maintenance(2))] = true, true
				done, err := w.impl.drain(s3Gen, recRole, recActivation, ack, answer(1), w.ended)
				if err != nil {
					return err
				}
				head, revision, _ = w.head()
				batch, err := rolelease.DrainDelete(s3Gen, recRole, *head, revision, done.Remaining)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				head, revision, _ = w.head()
				aborted, _ := rolelease.AbortControlHead(*head, recActivation, time.Now().UTC())
				value, _ = rolelease.EncodeControlHead(ctlHeadKey(), aborted)
				if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.UpdateOp(ctlHeadKey(), value, revision))); err != nil {
					return err
				}
				final, _, _ := w.head()
				return s3Check(append(errs,
					s3Expect(errors.Is(other, rolelease.ErrDrainAnswer), "another activation's answer counted: %v", other),
					s3Expect(!open.Complete, "the drain completed over live keys"),
					s3Expect(done.Complete && len(done.Remaining) == 2, "the drain over ended keys is %+v", done),
					s3Expect(final.Open == 0 && final.Closed == "" && len(w.ops(ctx)) == 0, "after the delete and the abort the head is %+v with %d keys", final, len(w.ops(ctx))))...)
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
				if s.Head != nil {
					head := *s.Head
					head.Closed = ""
					batch, err := rolelease.DecideControlStart(rolelease.ControlStart{Generation: s.Generation, Role: s.Role, Head: &head, HeadRevision: s.HeadRevision, Operations: s.Operations, NCtl: s.NCtl, Operation: s.Operation, Claim: s.Claim})
					if err == nil && s.Head.Closed != "" {
						value, _ := rolelease.EncodeControlHead(ctlHeadKey(), rolelease.ControlHead{Closed: s.Head.Closed, Open: head.Open + 1})
						batch.Ops[0].Value = value
					}
					return batch, err
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"start-past-n-ctl", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				s.NCtl = 1 << 20
				return rolelease.DecideControlStart(s)
			}
		})},
		{"count-the-clearing-reset", "start", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				ops := slices.Clone(s.Operations)
				for n := range ops {
					if ops[n].Operation.Kind == rolelease.ControlOperationClearingReset {
						ops[n].Operation.Kind = rolelease.ControlOperationRenewal
					}
				}
				s.Operations = ops
				return rolelease.DecideControlStart(s)
			}
		})},
		{"reset-beside-a-live-key", "clearing-reset", ctlWith(real, func(c *s3Ctl) {
			c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				if s.Operation.Kind == rolelease.ControlOperationClearingReset {
					ops := slices.Clone(s.Operations)
					for n := range ops {
						ops[n].Ended = true
					}
					s.Operations = ops
				}
				return rolelease.DecideControlStart(s)
			}
		})},
		{"delete-an-effect-unknown-key-on-its-answer", "result", ctlWith(real, func(c *s3Ctl) {
			c.onUnknown = func(w *ctlWorld, ctx context.Context, n int) error {
				if err := ctlRecordUncertain(w, ctx, n); err != nil {
					return err
				}
				head, revision, _ := w.head()
				batch, err := rolelease.DrainDelete(s3Gen, recRole, *head, revision, []rolelease.LiveOperation{*w.liveOp(ctx, ctlOpKey(s3ID(n)))})
				if err != nil {
					return err
				}
				return w.apply(ctx, batch)
			}
		})},
		{"count-an-incomplete-answer", "drain", ctlWith(real, func(c *s3Ctl) {
			c.drain = func(g uint64, role, activation string, ack uint64, a rolelease.DrainAnswer, ended map[string]bool) (rolelease.DrainState, error) {
				a.Replies = 1
				return rolelease.DecideDrain(g, role, activation, 0, a, ended)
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
	recRunRows(t, real, rows, faults)
}
