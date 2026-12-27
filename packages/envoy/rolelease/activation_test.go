package rolelease_test

import (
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

const actGeneration uint64 = 3

func actID(n int) string { return fmt.Sprintf("%032x", n) }

func drainEvidence() rolelease.Quiesced {
	return rolelease.Quiesced{
		Boundary:      rolelease.StreamPosition{StreamID: recStream, Sequence: 120},
		LegacyBase:    rolelease.LegacyBase{Revision: 812},
		FenceAck:      rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 44},
		ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: 51},
	}
}

func drainRead(b *leasetest.Bucket, generation uint64, role, id string, ended map[string]bool) rolelease.DrainState {
	headKey := rolelease.ControlHeadKey(generation, role)
	listing, err := b.List(context.Background(), headKey, headKey+".*")
	if err != nil {
		panic(err)
	}
	drain, err := ctlReset(rolelease.DecideDrain(generation, role, id, 0, ctlAnswer(listing), ended, rolelease.DrainState{}))
	if err != nil {
		return rolelease.DrainState{}
	}
	return drain
}

func putClosedHead(b *leasetest.Bucket, generation uint64, role, id string) {
	key := rolelease.ControlHeadKey(generation, role)
	value, err := rolelease.EncodeControlHead(key, rolelease.ControlHead{Closed: id})
	if err != nil {
		panic(err)
	}
	b.Put(key, value)
}

func answeredAt(evidence rolelease.Quiesced, drain rolelease.DrainState) rolelease.Quiesced {
	if evidence.ListenerDrain != nil {
		evidence.ListenerDrain = &rolelease.ListenerDrain{DrainAnswer: drain.Head.Revision}
	}
	return evidence
}

func scanOver(q rolelease.Quiesced) rolelease.MoveScan {
	return rolelease.MoveScan{Complete: true, CapturedAt: time.Now(), Upper: q.FenceAck}
}

func noWriterEvidence() rolelease.Quiesced {
	return rolelease.Quiesced{
		Boundary:   rolelease.StreamPosition{StreamID: recStream, Sequence: 120},
		LegacyBase: rolelease.LegacyBase{Revision: 812, Absent: true},
		FenceAck:   rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 44},
		NoWriter:   &rolelease.NoWriter{LegacyRoleRoute: false, RoundsCertified: true},
	}
}

func actClaimHolder(generation uint64) *rolelease.ClaimHolder {
	return &rolelease.ClaimHolder{
		Session: recSession, ClientInstanceID: "proc-1", Pair: rolelease.Pair{Generation: generation - 1, Count: rolelease.MinLegacyCount + 7},
	}
}

func actHolder() *rolelease.Holder {
	h := holderIn(rolelease.Holder{Session: recSession, ClientInstanceID: "proc-1"}, 1)
	return &h
}

type actDecisions struct {
	read    recordRead
	prepare func(b *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error)
	quiesce func(r rolelease.QuiesceRequest) (*rolelease.Batch, error)
	commit  func(b *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error)
	abort   func(b *leasetest.Bucket, r rolelease.AbortRequest) (*rolelease.Batch, error)
}

var realActivation = actDecisions{
	read: rolelease.ReadRoleRecord,
	prepare: func(_ *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
		return rolelease.DecidePrepare(r)
	},
	quiesce: rolelease.DecideQuiesce,
	commit: func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
		return rolelease.DecideCommit(r)
	},
	abort: func(_ *leasetest.Bucket, r rolelease.AbortRequest) (*rolelease.Batch, error) {
		return rolelease.DecideAbort(r)
	},
}

func (d actDecisions) with(change func(*actDecisions)) actDecisions {
	change(&d)
	return d
}

func movedRead(t testing.TB) rolelease.KeyRead {
	t.Helper()
	value, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: recAt(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.KeyRead{Entry: rolelease.Entry{Key: rolelease.AccountsMovedKey, Value: value, Revision: 2}, Found: true}
}

func rebuiltRead(t testing.TB, generation uint64) rolelease.KeyRead {
	t.Helper()
	key := rolelease.RebuiltKey(generation)
	value, err := rolelease.EncodeRebuiltRecord(key, rolelease.RebuiltRecord{CheckedAt: recAt(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.KeyRead{Entry: rolelease.Entry{Key: key, Value: value, Revision: 3}, Found: true}
}

type actWorld struct {
	t    testing.TB
	b    *leasetest.Bucket
	gen  uint64
	role string
}

func newActWorld(t testing.TB, b *leasetest.Bucket, role string) *actWorld {
	if b == nil {
		b = leasetest.NewBucket(rolelease.LeaseBucket, nil)
	}
	return &actWorld{t: t, b: b, gen: actGeneration, role: role}
}

func (w *actWorld) leaseKey() string {
	key, err := rolelease.LeaseKey(w.gen, w.role)
	if err != nil {
		w.t.Fatal(err)
	}
	return key
}

func (w *actWorld) headKey() string { return rolelease.ControlHeadKey(w.gen, w.role) }

func (w *actWorld) head() rolelease.HeadRead {
	entry, ok := w.b.Peek(w.headKey())
	if !ok || entry.Deleted {
		return rolelease.HeadRead{}
	}
	head, err := rolelease.DecodeControlHead(w.headKey(), entry.Value)
	if err != nil {
		w.t.Fatal(err)
	}
	return rolelease.HeadRead{Head: head, Revision: entry.Revision, Found: true}
}

func (w *actWorld) read(d actDecisions) (rolelease.RoleRecord, error) {
	return d.read(context.Background(), w.b, w.gen, w.role)
}

func (w *actWorld) record(d actDecisions) rolelease.RoleRecord {
	record, err := w.read(d)
	if err != nil {
		w.t.Fatalf("read %s: %v", w.leaseKey(), err)
	}
	return record
}

func (w *actWorld) apply(batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	_, err := w.b.Apply(context.Background(), *batch)
	return err
}

func (w *actWorld) prepare(d actDecisions, id string, mover rolelease.Mover) error {
	lease, err := w.read(d)
	if err != nil {
		return err
	}
	decided, err := d.prepare(w.b, rolelease.PrepareRequest{
		Generation: w.gen, RecoveryID: rolelease.BootstrapRecoveryID, Role: w.role, ActivationID: id, Mover: mover, At: time.Now(),
		AccountsMoved: movedRead(w.t), Lease: lease, Head: w.head(),
	})
	if err != nil {
		return err
	}
	return w.apply(decided.Batch)
}

func (w *actWorld) drain(id string, ended map[string]bool) rolelease.DrainState {
	return drainRead(w.b, w.gen, w.role, id, ended)
}

func (w *actWorld) quiesceRequest(d actDecisions, id string, evidence rolelease.Quiesced, drain rolelease.DrainState) rolelease.QuiesceRequest {
	return rolelease.QuiesceRequest{Lease: w.record(d), ActivationID: id, At: time.Now(), Evidence: evidence, Scan: scanOver(evidence), Drain: drain}
}

func (w *actWorld) quiesceOn(d actDecisions, id string, evidence rolelease.Quiesced, drain rolelease.DrainState) error {
	batch, err := d.quiesce(w.quiesceRequest(d, id, evidence, drain))
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *actWorld) quiesce(d actDecisions, id string, evidence rolelease.Quiesced) error {
	drain := w.drain(id, nil)
	return w.quiesceOn(d, id, answeredAt(evidence, drain), drain)
}

func (w *actWorld) startOperation(n int) string {
	head := w.head()
	head.Head.Open++
	operation := rolelease.ControlOperation{ID: s3Hex(n), Kind: rolelease.ControlOperationReap, Executor: "executor-1"}
	key := w.headKey() + "." + operation.ID
	value, err := rolelease.EncodeControlOperation(key, operation)
	if err != nil {
		w.t.Fatal(err)
	}
	w.b.Put(key, value)
	if value, err = rolelease.EncodeControlHead(w.headKey(), head.Head); err != nil {
		w.t.Fatal(err)
	}
	w.b.Put(w.headKey(), value)
	return key
}

func (w *actWorld) endOperation(id, key string) error {
	drain := w.drain(id, map[string]bool{key: true})
	batch, err := rolelease.DrainDelete(w.gen, w.role, id, drain)
	if err != nil {
		return err
	}
	return w.apply(&batch)
}

func (w *actWorld) commitRequest(d actDecisions, id string, mover rolelease.Mover) rolelease.CommitRequest {
	record, claim := w.record(d), rolelease.ClaimSnapshot{Holder: actClaimHolder(w.gen)}
	var scan rolelease.MoveScan
	if a := record.Lease.Activating; a != nil && a.Quiesced != nil {
		claim.Base, scan = a.Quiesced.LegacyBase, scanOver(*a.Quiesced)
	}
	if claim.Base.Absent {
		claim.Holder = nil
	}
	stages, err := lifeStages(context.Background(), w.b)
	if err != nil {
		w.t.Fatal(err)
	}
	return rolelease.CommitRequest{Lease: record, ActivationID: id, Mover: mover, At: time.Now(), ScanID: recWakeID, Scan: scan, Claim: claim, Stages: stages, Drain: w.drain(id, nil)}
}

func (w *actWorld) prepareWith(d actDecisions, change func(*rolelease.PrepareRequest)) error {
	request := rolelease.PrepareRequest{
		Generation: w.gen, RecoveryID: "recovery-2", Role: w.role, ActivationID: recActivation, Mover: rolelease.MoverOperator, At: time.Now(),
		AccountsMoved: movedRead(w.t), Rebuilt: rebuiltRead(w.t, w.gen), Lease: w.record(d), Head: w.head(),
	}
	change(&request)
	decided, err := d.prepare(w.b, request)
	if err != nil {
		return err
	}
	return w.apply(decided.Batch)
}

func (w *actWorld) commit(d actDecisions, id string, mover rolelease.Mover) error {
	committed, err := d.commit(w.b, w.commitRequest(d, id, mover))
	if err != nil {
		return err
	}
	return w.apply(&committed.Batch)
}

func (w *actWorld) abort(d actDecisions, id string) error {
	batch, err := d.abort(w.b, rolelease.AbortRequest{Lease: w.record(d), ActivationID: id, Head: w.head(), At: time.Now()})
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *actWorld) move(d actDecisions, id string, mover rolelease.Mover, evidence rolelease.Quiesced) error {
	if err := w.prepare(d, id, mover); err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	if err := w.quiesce(d, id, evidence); err != nil {
		return fmt.Errorf("quiesce: %w", err)
	}
	return nil
}

func (w *actWorld) active() (*rolelease.Active, error) {
	record := w.record(realActivation)
	if record.State != rolelease.RecordActive {
		return nil, fmt.Errorf("%s reads %s, not Active", w.leaseKey(), record.State)
	}
	return record.Lease.Active, nil
}

func unconditional(b *leasetest.Bucket, batch rolelease.Batch) rolelease.Batch {
	ops := make([]rolelease.KeyOp, len(batch.Ops))
	for i, op := range batch.Ops {
		entry, ok := b.Peek(op.Key)
		switch {
		case !ok && op.Op == rolelease.OpDelete:
			ops[i] = op
		case !ok:
			ops[i] = rolelease.CreateOp(op.Key, op.Value)
		case op.Op == rolelease.OpDelete:
			ops[i] = rolelease.DeleteOp(op.Key, entry.Revision)
		default:
			ops[i] = rolelease.UpdateOp(op.Key, op.Value, entry.Revision)
		}
	}
	batch.Ops = ops
	return batch
}

func TestLeaseValueActivationHasNoAuthority(t *testing.T) {
	asVacant := realActivation.with(func(d *actDecisions) {
		d.read = func(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error) {
			record, err := rolelease.ReadRoleRecord(ctx, b, generation, role)
			if err == nil && record.Lease.Activating != nil {
				record.State, record.Lease = rolelease.RecordActive, rolelease.Lease{Generation: generation, Role: role, Active: vacantActive(generation)}
			}
			return record, err
		}
	})
	asPublic := realActivation.with(func(d *actDecisions) { d.read = publicAnswerRead })

	rows := []recRow[actDecisions]{
		{"activation-grants-no-pair", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.prepare(realActivation, recActivation, rolelease.MoverFirstUse); err != nil {
				return err
			}
			for phase := range 2 {
				record := w.record(d)
				answer, public := record.Public()
				if record.Authority() != nil || public != nil || answer != rolelease.PublicNoLease {
					return fmt.Errorf("an Activating lease in phase %d grants %+v and answers %q; want no pair and no_lease", phase, record.Authority(), answer)
				}
				if record.Mutation() != rolelease.MutationUnavailable {
					return fmt.Errorf("an Activating lease gates a new mutation as %q, want unavailable", record.Mutation())
				}
				if phase == 0 {
					if err := w.quiesce(realActivation, recActivation, drainEvidence()); err != nil {
						return err
					}
				}
			}
			vacant := newActWorld(t, nil, recRole)
			putLease(t, vacant.b, rolelease.Lease{Generation: actGeneration, Role: recRole, Active: vacantActive(actGeneration)})
			if record := vacant.record(d); record.Authority() == nil || record.Mutation() != rolelease.MutationLeased {
				return fmt.Errorf("a vacant Active lease grants %+v and gates mutation as %q; want its pair and the lease's decision", record.Authority(), record.Mutation())
			}
			return nil
		}},
		{"activation-aware-record-read", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			var states []rolelease.RecordState
			states = append(states, w.record(d).State)
			if err := w.prepare(realActivation, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			states = append(states, w.record(d).State)
			if err := w.quiesce(realActivation, recActivation, drainEvidence()); err != nil {
				return err
			}
			states = append(states, w.record(d).State)
			if err := w.commit(realActivation, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			states = append(states, w.record(d).State)
			want := []rolelease.RecordState{rolelease.RecordAbsent, rolelease.RecordPrepared, rolelease.RecordQuiesced, rolelease.RecordActive}
			if !slices.Equal(states, want) {
				return fmt.Errorf("the internal read gives %v through the move, want %v", states, want)
			}
			return nil
		}},
		{"accepted-work-drains-on-its-path", func(d actDecisions) error {
			journal := leasetest.NewJournal()
			w := newActWorld(t, leasetest.NewBucket(rolelease.LeaseBucket, journal), recRole)
			open, settled := legacyForward(), storedSend()
			settled.State, settled.WakePending, settled.WakeID = rolelease.SendSettled, false, ""
			openKey, settledKey := recKey(actGeneration, open), recKey(actGeneration, settled)
			openValue, settledValue := encodeSend(t, openKey, open), encodeSend(t, settledKey, settled)
			openRevision, settledRevision := w.b.Put(openKey, openValue), w.b.Put(settledKey, settledValue)
			if err := w.move(d, recActivation, rolelease.MoverFirstUse, drainEvidence()); err != nil {
				return err
			}
			for key, want := range map[string]uint64{openKey: openRevision, settledKey: settledRevision} {
				if entry, ok := w.b.Peek(key); !ok || entry.Revision != want {
					return fmt.Errorf("the move touched the accepted record %s: %+v", key, entry)
				}
			}
			for _, landed := range journal.Landed() {
				for _, key := range landed.Keys {
					if key != w.leaseKey() && key != w.headKey() {
						return fmt.Errorf("an activation write named %s, beside the lease and the CONTROL head", key)
					}
				}
			}
			if entry, _ := w.b.Peek(openKey); string(entry.Value) != string(openValue) {
				return errors.New("the open legacy action's record changed")
			}
			if entry, _ := w.b.Peek(settledKey); string(entry.Value) != string(settledValue) {
				return errors.New("the terminal record changed, so its replay is no longer read-only")
			}
			return nil
		}},
	}
	faults := []recFault[actDecisions]{
		{"treat-activating-as-vacant", "activation-grants-no-pair", asVacant},
		{"substitute-the-public-answer-for-the-record", "activation-aware-record-read", asPublic},
	}
	recRunRows(t, realActivation, rows, faults)
}

func TestActivationCommitAndAbortHaveOneWinner(t *testing.T) {
	bothWin := realActivation.with(func(d *actDecisions) {
		d.abort = func(b *leasetest.Bucket, r rolelease.AbortRequest) (*rolelease.Batch, error) {
			if r.Lease.State == rolelease.RecordActive {
				r.Lease.State, r.Lease.Lease.Active, r.Lease.Lease.Activating = rolelease.RecordQuiesced, nil, quiesced(r.ActivationID, rolelease.MoverOperator, time.Now().Add(time.Minute), drainEvidence())
			}
			batch, err := rolelease.DecideAbort(r)
			if batch != nil {
				*batch = unconditional(b, *batch)
			}
			return batch, err
		}
	})

	existenceGates := realActivation.with(func(d *actDecisions) {
		d.prepare = func(_ *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
			r.AccountsMoved = movedRead(t)
			return rolelease.DecidePrepare(r)
		}
	})
	anyKeysGate := realActivation.with(func(d *actDecisions) {
		d.prepare = func(_ *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
			r.AccountsMoved.Entry.Key, r.Rebuilt.Entry.Key = rolelease.AccountsMovedKey, rolelease.RebuiltKey(r.Generation)
			return rolelease.DecidePrepare(r)
		}
	})
	anyHolder := realActivation.with(func(d *actDecisions) {
		d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			if a := r.Lease.Lease.Activating; a != nil && a.Quiesced != nil {
				evidence := *a.Quiesced
				evidence.LegacyBase.Absent = false
				a.Quiesced, r.Claim.Base = &evidence, evidence.LegacyBase
			}
			return rolelease.DecideCommit(r)
		}
	})

	rows := []recRow[actDecisions]{
		{"old-claims-holder-has-no-known-context", heldRoleMoves(t)},
		{"one-winner", func(d actDecisions) error {
			for round := range 40 {
				w := newActWorld(t, nil, recRole)
				if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
					return err
				}
				committed, err := d.commit(w.b, w.commitRequest(d, recActivation, rolelease.MoverOperator))
				if err != nil {
					return err
				}
				abort, err := d.abort(w.b, rolelease.AbortRequest{Lease: w.record(d), ActivationID: recActivation, Head: w.head(), At: time.Now()})
				if err != nil {
					return err
				}
				var commitErr, abortErr error
				var wg sync.WaitGroup
				wg.Go(func() { commitErr = w.apply(&committed.Batch) })
				wg.Go(func() { abortErr = w.apply(abort) })
				wg.Wait()
				if (commitErr == nil) == (abortErr == nil) {
					return fmt.Errorf("round %d: the commit answers %v and the abort %v; want exactly one winner", round, commitErr, abortErr)
				}
				record := w.record(realActivation)
				switch {
				case commitErr == nil && (record.State != rolelease.RecordActive || record.Lease.Active.PendingImport == nil || record.Lease.Active.PendingImport.ActivationID != recActivation):
					return fmt.Errorf("round %d: the commit won and the role reads %+v, want Active with its pending import", round, record)
				case abortErr == nil && (record.State != rolelease.RecordAbsent || w.head().Head.Closed != ""):
					return fmt.Errorf("round %d: the abort won and the role reads %s with head %+v, want absent and open", round, record.State, w.head().Head)
				}
			}
			for _, commitFirst := range []bool{true, false} {
				w := newActWorld(t, nil, recRole)
				if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
					return err
				}
				first, second := w.commit, func(d actDecisions, id string, _ rolelease.Mover) error { return w.abort(d, id) }
				if !commitFirst {
					first, second = second, first
				}
				if err := first(d, recActivation, rolelease.MoverOperator); err != nil {
					return err
				}
				state := w.record(realActivation).State
				err := second(d, recActivation, rolelease.MoverOperator)
				if err == nil {
					return fmt.Errorf("commit first %v: the second of commit and abort landed too", commitFirst)
				}
				if after := w.record(realActivation).State; after != state {
					return fmt.Errorf("commit first %v: the losing decision changed the role from %s to %s", commitFirst, state, after)
				}
			}
			return nil
		}},
		{"abort-after-active", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.move(d, recActivation, rolelease.MoverFirstUse, noWriterEvidence()); err != nil {
				return err
			}
			if err := w.commit(d, recActivation, rolelease.MoverFirstUse); err != nil {
				return err
			}
			before, _ := w.b.Peek(w.leaseKey())
			if err := w.abort(d, recActivation); !errors.Is(err, rolelease.ErrRoleLeased) {
				return fmt.Errorf("an abort over Active with a pending import answers %v, want ErrRoleLeased", err)
			}
			if after, _ := w.b.Peek(w.leaseKey()); after.Revision != before.Revision {
				return errors.New("an abort over Active changed the lease")
			}
			return nil
		}},
		{"commit-refuses-an-unused-stage", func(d actDecisions) error {
			ctx := context.Background()
			w := newActWorld(t, nil, recRole)
			mailbox := leasetest.NewMailbox("ENVOY_MAILBOXES", recOtherStream, nil)
			if err := w.move(d, actID(8), rolelease.MoverOperator, drainEvidence()); err != nil {
				return err
			}
			if _, _, _, err := StageImport(ctx, w.b, mailbox, w.record(d), actID(8), stageCandidate(storedNow())); err != nil {
				return err
			}
			if err := w.abort(d, actID(8)); err != nil {
				return err
			}
			if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
				return err
			}
			request := w.commitRequest(d, recActivation, rolelease.MoverOperator)
			request.Stages.Copies = mailbox.Stored()
			unread := request
			unread.Stages.Read = false
			for name, r := range map[string]rolelease.CommitRequest{"an unread stage": unread, "a stage that this move did not take": request} {
				if committed, err := d.commit(w.b, r); !errors.Is(err, rolelease.ErrIncompleteEvidence) || len(committed.Batch.Ops) != 0 {
					return fmt.Errorf("a commit over %s answers %v and writes %d operations, want ErrIncompleteEvidence and none", name, err, len(committed.Batch.Ops))
				}
			}
			return nil
		}},
		{"refusals-create-no-authority", func(d actDecisions) error {
			type refusal struct {
				name string
				want error
				run  func(w *actWorld) error
			}
			incomplete := func(change func(*rolelease.Quiesced)) func(w *actWorld) error {
				return func(w *actWorld) error {
					if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
						return err
					}
					drain := w.drain(recActivation, nil)
					evidence := answeredAt(drainEvidence(), drain)
					change(&evidence)
					if err := w.quiesceOn(d, recActivation, evidence, drain); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
						return fmt.Errorf("quiesce answers %v, want ErrIncompleteEvidence", err)
					}
					record := w.record(d)
					record.Lease.Activating.Phase, record.Lease.Activating.Quiesced, record.State = rolelease.PhaseQuiesced, &evidence, rolelease.RecordQuiesced
					committed, err := d.commit(w.b, rolelease.CommitRequest{Lease: record, ActivationID: recActivation, Mover: rolelease.MoverOperator, At: time.Now(), ScanID: recWakeID, Scan: scanOver(evidence), Claim: rolelease.ClaimSnapshot{Base: evidence.LegacyBase}, Drain: drain})
					if err == nil {
						return w.apply(&committed.Batch)
					}
					return err
				}
			}
			refusals := []refusal{
				{"conflicting-preparation", rolelease.ErrConflictingPreparation, func(w *actWorld) error {
					if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
						return err
					}
					return w.prepare(d, recOtherMove, rolelease.MoverFirstUse)
				}},
				{"undecided-role", rolelease.ErrConflictingPreparation, func(w *actWorld) error {
					putLease(w.t, w.b, rolelease.Lease{Generation: w.gen, Role: recRole, Undecided: &rolelease.Undecided{StreamID: recStream, Sequence: 88}})
					return w.prepare(d, recActivation, rolelease.MoverOperator)
				}},
				{"undecided-role-with-a-lease", rolelease.ErrConflictingPreparation, func(w *actWorld) error {
					return w.prepareWith(d, func(r *rolelease.PrepareRequest) {
						r.Lease.State, r.Lease.Lease = rolelease.RecordActive, rolelease.Lease{Generation: w.gen, Role: recRole, Active: vacantActive(w.gen), Undecided: &rolelease.Undecided{StreamID: recStream, Sequence: 88}}
					})
				}},
				{"another-mover", rolelease.ErrNotMover, func(w *actWorld) error { return w.prepare(d, recActivation, "listener") }},
				{"wrong-activation-id", rolelease.ErrActivationMismatch, func(w *actWorld) error {
					if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return err
					}
					return w.commit(d, recOtherMove, rolelease.MoverOperator)
				}},
				{"stale-revision", rolelease.ErrConditionFailed, func(w *actWorld) error {
					if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return err
					}
					request := w.commitRequest(d, recActivation, rolelease.MoverOperator)
					entry, _ := w.b.Peek(w.leaseKey())
					w.b.Put(w.leaseKey(), entry.Value)
					committed, err := d.commit(w.b, request)
					if err != nil {
						return err
					}
					return w.apply(&committed.Batch)
				}},
				{"claim-snapshot-of-another-read", rolelease.ErrInvalidRequest, func(w *actWorld) error {
					if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return err
					}
					request := w.commitRequest(d, recActivation, rolelease.MoverOperator)
					request.Claim.Base.Revision--
					committed, err := d.commit(w.b, request)
					if err != nil {
						return err
					}
					return w.apply(&committed.Batch)
				}},
				{"incomplete-drain", rolelease.ErrIncompleteEvidence, incomplete(func(q *rolelease.Quiesced) { q.ListenerDrain.DrainAnswer = 0 })},
				{"unacknowledged-fence", rolelease.ErrIncompleteEvidence, incomplete(func(q *rolelease.Quiesced) { q.FenceAck = rolelease.StreamPosition{} })},
				{"incomplete-no-writer-evidence", rolelease.ErrIncompleteEvidence, incomplete(func(q *rolelease.Quiesced) {
					q.ListenerDrain, q.NoWriter = nil, &rolelease.NoWriter{LegacyRoleRoute: false, RoundsCertified: false}
				})},
				{"missing-boundary", rolelease.ErrIncompleteEvidence, incomplete(func(q *rolelease.Quiesced) { q.Boundary = rolelease.StreamPosition{} })},
				{"missing-base-reference", rolelease.ErrIncompleteEvidence, incomplete(func(q *rolelease.Quiesced) { q.LegacyBase = rolelease.LegacyBase{} })},
				{"prepared-only-commit", rolelease.ErrNotQuiesced, func(w *actWorld) error {
					if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
						return err
					}
					return w.commit(d, recActivation, rolelease.MoverOperator)
				}},
				{"expired-deadline", rolelease.ErrDeadlinePassed, func(w *actWorld) error {
					if err := w.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return err
					}
					synctest.Sleep(rolelease.ActivationWindow)
					return w.commit(d, recActivation, rolelease.MoverOperator)
				}},
				{"rebuilt-value-of-another-generation", rolelease.ErrGateClosed, func(w *actWorld) error {
					return w.prepareWith(d, func(r *rolelease.PrepareRequest) { r.Rebuilt = rebuiltRead(w.t, w.gen-1) })
				}},
				{"account-move-value-of-another-key", rolelease.ErrGateClosed, func(w *actWorld) error {
					return w.prepareWith(d, func(r *rolelease.PrepareRequest) { r.AccountsMoved.Entry.Key = "accounts.moving" })
				}},
				{"account-move-at-a-liberal-time", rolelease.ErrGateClosed, func(w *actWorld) error {
					return w.prepareWith(d, func(r *rolelease.PrepareRequest) {
						r.AccountsMoved.Entry.Value = []byte(`{"leases_account":"RoleLeases","succession_account":"RoleSuccession","moved_at":"2026-12-24T9:00:01,123456789Z"}`)
					})
				}},
				{"holder-over-an-absent-claim", rolelease.ErrInvalidRequest, func(w *actWorld) error {
					if err := w.move(d, recActivation, rolelease.MoverOperator, noWriterEvidence()); err != nil {
						return err
					}
					request := w.commitRequest(d, recActivation, rolelease.MoverOperator)
					request.Claim.Holder = actClaimHolder(w.gen)
					committed, err := d.commit(w.b, request)
					if err != nil {
						return err
					}
					return w.apply(&committed.Batch)
				}},
			}
			var errs []error
			for _, r := range refusals {
				w := newActWorld(t, nil, recRole)
				if err := r.run(w); !errors.Is(err, r.want) {
					errs = append(errs, fmt.Errorf("%s: answers %v, want %v", r.name, err, r.want))
				}
				if record := w.record(realActivation); record.State == rolelease.RecordActive || record.Authority() != nil {
					errs = append(errs, fmt.Errorf("%s: the role reads Active", r.name))
				}
			}
			w := newActWorld(t, nil, recRole)
			if err := w.prepareWith(d, func(*rolelease.PrepareRequest) {}); err != nil {
				errs = append(errs, fmt.Errorf("a prepare over both gates' own values: %w", err))
			}
			return errors.Join(errs...)
		}},
		{"deadline-is-no-ttl", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.prepare(d, recActivation, rolelease.MoverFirstUse); err != nil {
				return err
			}
			before, _ := w.b.Peek(w.leaseKey())
			synctest.Sleep(rolelease.ActivationWindow + time.Hour)
			after, _ := w.b.Peek(w.leaseKey())
			if record := w.record(d); record.State != rolelease.RecordPrepared || after.Revision != before.Revision || record.Authority() != nil {
				return fmt.Errorf("after its deadline the move reads %s at revision %d (was %d); want the same prepared value until an abort", record.State, after.Revision, before.Revision)
			}
			return nil
		}},
		{"quiesce-and-commit-need-an-empty-drain", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			first := w.startOperation(1)
			if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			partial := w.drain(recActivation, map[string]bool{first: true})
			quiesceOn := func(drain rolelease.DrainState) error {
				return w.quiesceOn(d, recActivation, answeredAt(drainEvidence(), drain), drain)
			}
			if err := quiesceOn(partial); !partial.Complete || !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a quiesce over the ended operation that %+v still holds answers %v", partial, err)
			}
			if err := w.endOperation(recActivation, first); err != nil {
				return err
			}
			stale := w.drain(recActivation, nil)
			second := w.startOperation(2)
			if err := quiesceOn(stale); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a quiesce on a drain read before the head's last write answers %v, want ErrConditionFailed", err)
			}
			if err := w.endOperation(recActivation, second); err != nil {
				return err
			}
			empty := w.drain(recActivation, nil)
			if err := w.quiesceOn(d, recActivation, answeredAt(drainEvidence(), stale), empty); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a quiesce whose evidence names an earlier answer answers %v, want ErrIncompleteEvidence", err)
			}
			if err := quiesceOn(empty); err != nil {
				return err
			}
			before := w.commitRequest(d, recActivation, rolelease.MoverOperator)
			third := w.startOperation(3)
			after := w.commitRequest(d, recActivation, rolelease.MoverOperator)
			after.Drain = w.drain(recActivation, map[string]bool{third: true})
			if _, err := d.commit(w.b, after); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a commit over an operation that the drain left answers %v, want ErrIncompleteEvidence", err)
			}
			committed, err := d.commit(w.b, before)
			if err != nil {
				return err
			}
			if err := w.apply(&committed.Batch); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a commit on a drain read before the head's last write answers %v, want ErrConditionFailed", err)
			}
			if err := w.endOperation(recActivation, third); err != nil {
				return err
			}
			if err := w.commit(d, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			free := newActWorld(t, nil, recRole)
			if err := free.move(d, recActivation, rolelease.MoverFirstUse, noWriterEvidence()); err != nil {
				return err
			}
			request := free.commitRequest(d, recActivation, rolelease.MoverFirstUse)
			request.Drain = rolelease.DrainState{}
			_, err = d.commit(free.b, request)
			return err
		}},
		{"quiesce-and-commit-need-the-scan-past-the-fence", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			short := map[string]func(*rolelease.MoveScan){
				"a scan of an earlier attempt": func(s *rolelease.MoveScan) { s.Upper.Sequence-- },
				"a scan of another stream":     func(s *rolelease.MoveScan) { s.Upper.StreamID = recStream },
				"a scan that stopped early":    func(s *rolelease.MoveScan) { s.Complete = false },
				"no scan":                      func(s *rolelease.MoveScan) { *s = rolelease.MoveScan{} },
			}
			var errs []error
			drain := w.drain(recActivation, nil)
			quiesce := w.quiesceRequest(d, recActivation, answeredAt(drainEvidence(), drain), drain)
			for name, change := range short {
				r := quiesce
				change(&r.Scan)
				batch, err := d.quiesce(r)
				errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && batch == nil, "with no open action, the quiesce over %s writes %t and answers %v", name, batch != nil, err))
			}
			if err := w.quiesceOn(d, recActivation, quiesce.Evidence, drain); err != nil {
				return err
			}
			commit := w.commitRequest(d, recActivation, rolelease.MoverOperator)
			for name, change := range short {
				r := commit
				change(&r.Scan)
				committed, err := d.commit(w.b, r)
				errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && len(committed.Batch.Ops) == 0, "with no open action, the commit over %s writes %d operations and answers %v", name, len(committed.Batch.Ops), err))
			}
			return errors.Join(append(errs, w.commit(d, recActivation, rolelease.MoverOperator))...)
		}},
		{"one-claim-reset-for-the-drain-and-the-commit", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			drain := w.drain(recActivation, nil)
			later := answeredAt(drainEvidence(), drain)
			later.LegacyBase.Revision++
			quiesced := w.quiesceOn(d, recActivation, later, drain)
			if err := s3Expect(errors.Is(quiesced, rolelease.ErrIncompleteEvidence), "a quiesce on another claim read than the drain's reset answers %v", quiesced); err != nil {
				return err
			}
			if err := w.quiesceOn(d, recActivation, answeredAt(drainEvidence(), drain), drain); err != nil {
				return err
			}
			r := w.commitRequest(d, recActivation, rolelease.MoverOperator)
			r.Drain.Reset.Revision++
			committed, err := d.commit(w.b, r)
			return errors.Join(
				s3Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && len(committed.Batch.Ops) == 0, "a commit beside a drain of another claim reset writes %d operations and answers %v", len(committed.Batch.Ops), err),
				w.commit(d, recActivation, rolelease.MoverOperator))
		}},
		{"crash-after-each-write", func(d actDecisions) error {
			var errs []error
			w := newActWorld(t, nil, recRole)
			if err := w.prepare(d, recActivation, rolelease.MoverOperator); err != nil {
				return err
			}
			w.b.LoseNextAnswer()
			if err := w.quiesce(d, recActivation, drainEvidence()); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the quiesce whose answer was lost answers %v", err)
			}
			quiesced := w.record(d)
			retry, err := d.quiesce(w.quiesceRequest(d, recActivation, *quiesced.Lease.Activating.Quiesced, rolelease.DrainState{}))
			errs = append(errs, s3Expect(quiesced.State == rolelease.RecordQuiesced && err == nil && retry == nil,
				"after the quiesce's lost answer the role reads %s and the restarted quiesce decides %v, %v; want quiesced and no write", quiesced.State, retry, err))
			w.b.LoseNextAnswer()
			if err := w.commit(d, recActivation, rolelease.MoverOperator); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the commit whose answer was lost answers %v", err)
			}
			committed := w.record(d)
			_, recommit := d.commit(w.b, w.commitRequest(d, recActivation, rolelease.MoverOperator))
			aborted := w.abort(d, recActivation)
			after := w.record(d)
			errs = append(errs, s3Expect(committed.State == rolelease.RecordActive && recommit != nil && aborted != nil && after.State == rolelease.RecordActive && after.Lease.Active.Pair == committed.Lease.Active.Pair,
				"after the commit's lost answer the role reads %s; the restarted commit answers %v, the abort %v, and the role then reads %s; want Active kept, no second commit and no abort", committed.State, recommit, aborted, after.State))
			v := newActWorld(t, nil, recRole)
			if err := v.move(d, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
				return err
			}
			v.b.LoseNextAnswer()
			if err := v.abort(d, recActivation); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the abort whose answer was lost answers %v", err)
			}
			gone, head := v.record(d), v.head()
			last := v.b.LastSequence()
			again := v.abort(d, recActivation)
			errs = append(errs,
				s3Expect(gone.State == rolelease.RecordAbsent && head.Found && head.Head.Closed == "" && again == nil && v.b.LastSequence() == last,
					"after the abort's lost answer the role reads %s with head %+v, and the restarted abort answers %v; want no lease, an open head and no write", gone.State, head.Head, again),
				v.prepare(d, actID(7), rolelease.MoverFirstUse),
			)
			return errors.Join(errs...)
		}},
	}
	faults := []recFault[actDecisions]{
		{"commit-beside-an-unused-stage", "commit-refuses-an-unused-stage", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				if r.Stages.Read {
					r.Stages.Listing.Entries, r.Stages.Copies = nil, nil
				}
				return rolelease.DecideCommit(r)
			}
		})},
		{"quiesce-over-a-partial-drain", "quiesce-and-commit-need-an-empty-drain", realActivation.with(func(d *actDecisions) {
			d.quiesce = func(r rolelease.QuiesceRequest) (*rolelease.Batch, error) {
				r.Drain = takenAsEmpty(r.Drain)
				return rolelease.DecideQuiesce(r)
			}
		})},
		{"commit-over-a-partial-drain", "quiesce-and-commit-need-an-empty-drain", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				r.Drain = takenAsEmpty(r.Drain)
				return rolelease.DecideCommit(r)
			}
		})},
		{"quiesce-on-any-scan", "quiesce-and-commit-need-the-scan-past-the-fence", realActivation.with(func(d *actDecisions) {
			d.quiesce = func(r rolelease.QuiesceRequest) (*rolelease.Batch, error) {
				r.Scan = scanOver(r.Evidence)
				return rolelease.DecideQuiesce(r)
			}
		})},
		{"commit-on-any-scan", "quiesce-and-commit-need-the-scan-past-the-fence", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				if a := r.Lease.Lease.Activating; a != nil && a.Quiesced != nil {
					r.Scan = scanOver(*a.Quiesced)
				}
				return rolelease.DecideCommit(r)
			}
		})},
		{"quiesce-on-any-claim-read", "one-claim-reset-for-the-drain-and-the-commit", realActivation.with(func(d *actDecisions) {
			d.quiesce = func(r rolelease.QuiesceRequest) (*rolelease.Batch, error) {
				r.Drain.Reset = r.Evidence.LegacyBase
				return rolelease.DecideQuiesce(r)
			}
		})},
		{"commit-beside-any-claim-reset", "one-claim-reset-for-the-drain-and-the-commit", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				if a := r.Lease.Lease.Activating; a != nil && a.Quiesced != nil {
					r.Drain.Reset = a.Quiesced.LegacyBase
				}
				return rolelease.DecideCommit(r)
			}
		})},
		{"quiesce-without-the-heads-condition", "quiesce-and-commit-need-an-empty-drain", realActivation.with(func(d *actDecisions) {
			d.quiesce = func(r rolelease.QuiesceRequest) (*rolelease.Batch, error) {
				batch, err := rolelease.DecideQuiesce(r)
				if batch != nil {
					batch.Ops = withoutHead(batch.Ops)
				}
				return batch, err
			}
		})},
		{"commit-without-the-heads-condition", "quiesce-and-commit-need-an-empty-drain", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				committed, err := rolelease.DecideCommit(r)
				committed.Batch.Ops = withoutHead(committed.Batch.Ops)
				return committed, err
			}
		})},
		{"commit-with-a-made-up-context", "old-claims-holder-has-no-known-context", commitsHolder(func(h *rolelease.Holder) *rolelease.Holder {
			made := holderIn(*h, 1)
			return &made
		})},
		{"drop-the-old-claims-holder", "old-claims-holder-has-no-known-context", commitsHolder(func(*rolelease.Holder) *rolelease.Holder { return nil })},
		{"commit-and-abort-both-win", "one-winner", bothWin},
		{"abort-a-commit-whose-answer-was-lost", "crash-after-each-write", bothWin},
		{"gate-on-the-account-move-keys-existence", "refusals-create-no-authority", existenceGates},
		{"take-a-gates-value-from-another-key", "refusals-create-no-authority", anyKeysGate},
		{"prepare-over-an-undecided-mark", "refusals-create-no-authority", realActivation.with(func(d *actDecisions) {
			d.prepare = func(_ *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
				if r.Lease.Lease.Undecided != nil {
					r.Lease.State, r.Lease.Lease.Active, r.Lease.Lease.Undecided = rolelease.RecordAbsent, nil, nil
				}
				return rolelease.DecidePrepare(r)
			}
		})},
		{"commit-a-holder-over-an-absent-claim", "refusals-create-no-authority", anyHolder},
		{"commit-the-holder-of-an-older-claim-read", "refusals-create-no-authority", realActivation.with(func(d *actDecisions) {
			d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
				if a := r.Lease.Lease.Activating; a != nil && a.Quiesced != nil {
					r.Claim.Base = a.Quiesced.LegacyBase
				}
				return rolelease.DecideCommit(r)
			}
		})},
	}
	recRunRows(t, realActivation, rows, faults)
}

func heldRoleMoves(t *testing.T) func(actDecisions) error {
	return func(d actDecisions) error {
		w := newActWorld(t, nil, recRole)
		if err := w.move(d, recActivation, rolelease.MoverFirstUse, drainEvidence()); err != nil {
			return err
		}
		if err := w.commit(d, recActivation, rolelease.MoverFirstUse); err != nil {
			return err
		}
		moved, err := w.active()
		if err != nil {
			return err
		}
		if h := moved.Holder; h == nil || h.Session != recSession || h.ClientInstanceID != "proc-1" {
			return fmt.Errorf("the move of a held role leaves the holder %+v", h)
		}
		if push, known := moved.Holder.PushContext(); known {
			return fmt.Errorf("the lease pushes to the context %q, which the old claim does not name", push)
		}
		claim := func(session string, from int) (rolelease.ClaimDecision, error) {
			read := rolelease.LeaseRead{Key: w.leaseKey(), Found: true}
			read.Entry, _ = w.b.Peek(read.Key)
			req := lifeClaimRequest(session, "proc-1", rolelease.ClaimSoft)
			if req = claimIn(req, from); from == 0 {
				req.Context = rolelease.UnknownContext
			}
			presence := leasetest.NewPresence()
			presence.Heartbeat(recSession, "proc-1", time.Now())
			return rolelease.DecideClaim(context.Background(), read, req, presence, leasetest.NoMarkOf(read), time.Now(), false)
		}
		if d, err := claim(recSession, 0); !errors.Is(err, rolelease.ErrInvalidRequest) {
			return fmt.Errorf("a claim that names the unknown context answers %q, %v", d.Outcome, err)
		}
		if other, err := claim("ses-other", 3); err != nil || other.Outcome != rolelease.ClaimHeld {
			return fmt.Errorf("another session's soft claim beside the live holder answers %q, %v", other.Outcome, err)
		}
		own, err := claim(recSession, 2)
		if err != nil || own.Outcome != rolelease.ClaimGranted || own.Write == nil {
			return fmt.Errorf("the holder's own claim answers %q, %v", own.Outcome, err)
		}
		if err := w.apply(own.Write); err != nil {
			return err
		}
		after, err := w.active()
		if err != nil {
			return err
		}
		if push, known := after.Holder.PushContext(); !known || push != clContext(recSession, 2) || after.Pair != moved.Pair {
			return fmt.Errorf("after the holder's claim the lease pushes to %q (%t) at %+v; want its context at the pair %+v", push, known, after.Pair, moved.Pair)
		}
		return nil
	}
}

func commitsHolder(change func(*rolelease.Holder) *rolelease.Holder) actDecisions {
	return realActivation.with(func(d *actDecisions) {
		d.commit = func(_ *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			committed, err := rolelease.DecideCommit(r)
			if err != nil || committed.Lease.Active.Holder == nil {
				return committed, err
			}
			committed.Lease.Active.Holder = change(committed.Lease.Active.Holder)
			value, err := rolelease.EncodeLease(committed.Lease)
			for i := range committed.Batch.Ops {
				if committed.Batch.Ops[i].Key == r.Lease.Key {
					committed.Batch.Ops[i].Value = value
				}
			}
			return committed, err
		}
	})
}

func takenAsEmpty(drain rolelease.DrainState) rolelease.DrainState {
	drain.Complete, drain.Remaining = true, nil
	drain.Head.Head.Open, drain.Head.Head.Clearing = 0, ""
	return drain
}

func withoutHead(ops []rolelease.KeyOp) []rolelease.KeyOp {
	return slices.DeleteFunc(slices.Clone(ops), func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == rolelease.KindControlHead
	})
}

type moverOutcome struct {
	decided error
	landed  bool
}

func (o moverOutcome) String() string {
	return fmt.Sprintf("decided %v, landed %v", o.decided, o.landed)
}

func sameOutcome(a, b moverOutcome) bool {
	if a.landed != b.landed || (a.decided == nil) != (b.decided == nil) {
		return false
	}
	for _, class := range []error{rolelease.ErrActivationMismatch, rolelease.ErrNotQuiesced, rolelease.ErrIncompleteEvidence, rolelease.ErrDeadlinePassed, rolelease.ErrNotMover} {
		if errors.Is(a.decided, class) != errors.Is(b.decided, class) {
			return false
		}
	}
	return true
}

func TestFirstUseActivationUsesTheOperatorsConditions(t *testing.T) {
	skipsQuiescence := realActivation.with(func(d *actDecisions) {
		d.commit = func(b *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			if r.Mover == rolelease.MoverFirstUse && r.Lease.State == rolelease.RecordPrepared {
				evidence := drainEvidence()
				r.Lease.State, r.Lease.Lease.Activating.Phase, r.Lease.Lease.Activating.Quiesced = rolelease.RecordQuiesced, rolelease.PhaseQuiesced, &evidence
			}
			return rolelease.DecideCommit(r)
		}
	})
	putPrepare := realActivation.with(func(d *actDecisions) {
		d.prepare = func(b *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
			r.Lease = rolelease.RoleRecord{Key: r.Lease.Key, State: rolelease.RecordAbsent}
			r.Head = rolelease.HeadRead{}
			decided, err := rolelease.DecidePrepare(r)
			if decided.Batch != nil {
				put := unconditional(b, *decided.Batch)
				decided.Batch = &put
			}
			return decided, err
		}
	})
	lateCommit := realActivation.with(func(d *actDecisions) {
		d.commit = func(b *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			r.At = r.At.Add(-rolelease.ActivationWindow)
			return rolelease.DecideCommit(r)
		}
	})
	otherDeadline := realActivation.with(func(d *actDecisions) {
		d.prepare = func(b *leasetest.Bucket, r rolelease.PrepareRequest) (rolelease.Prepared, error) {
			decided, err := rolelease.DecidePrepare(r)
			if err != nil || decided.Batch == nil {
				return decided, err
			}
			for i, op := range decided.Batch.Ops {
				if lease, err := rolelease.DecodeLease(op.Key, op.Value); err == nil {
					lease.Activating.Deadline = rolelease.RecordTime(r.At.Add(2 * rolelease.ActivationWindow))
					decided.Batch.Ops[i].Value, _ = rolelease.EncodeLease(lease)
				}
			}
			return decided, nil
		}
	})
	admitsAnyVariant := realActivation.with(func(d *actDecisions) {
		d.commit = func(b *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			if r.Lease.Lease.Activating != nil && r.Lease.Lease.Activating.Quiesced != nil {
				evidence := noWriterEvidence()
				r.Lease.Lease.Activating.Quiesced, r.Claim = &evidence, rolelease.ClaimSnapshot{Base: evidence.LegacyBase}
			}
			return rolelease.DecideCommit(r)
		}
	})
	refusesOpenAction := realActivation.with(func(d *actDecisions) {
		d.commit = func(b *leasetest.Bucket, r rolelease.CommitRequest) (rolelease.Committed, error) {
			listing, _ := b.List(context.Background(), "adm.>")
			for _, entry := range listing.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value); err == nil && record.Send != nil && record.Send.Path == rolelease.PathAction && record.Send.State == rolelease.SendAccepting {
					return rolelease.Committed{}, errors.New("an adm action of the role is open")
				}
			}
			return rolelease.DecideCommit(r)
		}
	})

	rows := []recRow[actDecisions]{
		{"same-conditions", func(d actDecisions) error {
			type input struct {
				name    string
				commits bool
				setup   func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error)
			}
			quiescedWith := func(change func(*rolelease.Quiesced)) func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
				return func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.move(realActivation, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return rolelease.CommitRequest{}, err
					}
					request := w.commitRequest(d, recActivation, mover)
					q := *request.Lease.Lease.Activating.Quiesced
					change(&q)
					request.Lease.Lease.Activating.Quiesced = &q
					return request, nil
				}
			}
			inputs := []input{
				{"matching-quiesced-before-the-deadline", true, quiescedWith(func(*rolelease.Quiesced) {})},
				{"wrong-activation-id", false, func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.move(realActivation, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return rolelease.CommitRequest{}, err
					}
					request := w.commitRequest(d, recActivation, mover)
					request.ActivationID = recOtherMove
					return request, nil
				}},
				{"stale-revision", false, func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.move(realActivation, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return rolelease.CommitRequest{}, err
					}
					request := w.commitRequest(d, recActivation, mover)
					entry, _ := w.b.Peek(w.leaseKey())
					w.b.Put(w.leaseKey(), entry.Value)
					return request, nil
				}},
				{"prepared-only", false, func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.prepare(realActivation, recActivation, rolelease.MoverOperator); err != nil {
						return rolelease.CommitRequest{}, err
					}
					return w.commitRequest(d, recActivation, mover), nil
				}},
				{"quiesced-without-boundary", false, quiescedWith(func(q *rolelease.Quiesced) { q.Boundary = rolelease.StreamPosition{} })},
				{"quiesced-without-base-reference", false, quiescedWith(func(q *rolelease.Quiesced) { q.LegacyBase = rolelease.LegacyBase{} })},
				{"quiesced-without-drain-evidence", false, quiescedWith(func(q *rolelease.Quiesced) { q.ListenerDrain = nil })},
				{"deadline-not-passed", true, func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.move(realActivation, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return rolelease.CommitRequest{}, err
					}
					synctest.Sleep(rolelease.ActivationWindow - time.Nanosecond)
					return w.commitRequest(d, recActivation, mover), nil
				}},
				{"deadline-passed", false, func(w *actWorld, mover rolelease.Mover) (rolelease.CommitRequest, error) {
					if err := w.move(realActivation, recActivation, rolelease.MoverOperator, drainEvidence()); err != nil {
						return rolelease.CommitRequest{}, err
					}
					synctest.Sleep(rolelease.ActivationWindow)
					return w.commitRequest(d, recActivation, mover), nil
				}},
			}
			run := func(in input, mover rolelease.Mover) (moverOutcome, error) {
				w := newActWorld(t, nil, recRole)
				request, err := in.setup(w, mover)
				if err != nil {
					return moverOutcome{}, err
				}
				committed, decided := d.commit(w.b, request)
				out := moverOutcome{decided: decided}
				if decided == nil {
					out.landed = w.apply(&committed.Batch) == nil
				}
				return out, nil
			}
			for _, in := range inputs {
				operator, err := run(in, rolelease.MoverOperator)
				if err != nil {
					return err
				}
				firstUse, err := run(in, rolelease.MoverFirstUse)
				if err != nil {
					return err
				}
				if !sameOutcome(operator, firstUse) {
					return fmt.Errorf("%s: the operator's commit %s, the first-use commit %s; want one decision", in.name, operator, firstUse)
				}
				if operator.landed != in.commits {
					return fmt.Errorf("%s: the commit %s, want landed %v", in.name, operator, in.commits)
				}
				other, err := run(in, "listener")
				if err != nil {
					return err
				}
				if !errors.Is(other.decided, rolelease.ErrNotMover) || other.landed {
					return fmt.Errorf("%s: a mover that is neither %s, want ErrNotMover", in.name, other)
				}
			}
			return nil
		}},
		{"one-move-per-role", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			type attempt struct {
				id    string
				mover rolelease.Mover
			}
			attempts := []attempt{{actID(1000), rolelease.MoverOperator}}
			for i := range 100 {
				attempts = append(attempts, attempt{actID(i + 1), rolelease.MoverFirstUse})
			}
			results := make([]error, len(attempts))
			var wg sync.WaitGroup
			for i, a := range attempts {
				wg.Go(func() {
					err := w.prepare(d, a.id, a.mover)
					if errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAbsenceUnconfirmed) {
						sequence := w.b.LastSequence()
						err = w.prepare(d, a.id, a.mover)
						if w.b.LastSequence() != sequence {
							err = fmt.Errorf("the conflicting retry wrote: %v", err)
						}
					}
					results[i] = err
				})
			}
			wg.Wait()
			var created []string
			for i, err := range results {
				switch {
				case err == nil:
					created = append(created, attempts[i].id)
				case !errors.Is(err, rolelease.ErrConflictingPreparation):
					return fmt.Errorf("prepare %s answers %v, want a conflicting preparation", attempts[i].id, err)
				}
			}
			if len(created) != 1 {
				return fmt.Errorf("%d prepares created Activating, want 1", len(created))
			}
			sequence := w.b.LastSequence()
			if err := w.prepare(d, actID(2000), rolelease.MoverFirstUse); !errors.Is(err, rolelease.ErrConflictingPreparation) || w.b.LastSequence() != sequence {
				return fmt.Errorf("a later first-use prepare answers %v and moves the stream from %d to %d; want a conflicting preparation that writes nothing", err, sequence, w.b.LastSequence())
			}
			record := w.record(realActivation)
			if record.State != rolelease.RecordPrepared || record.Lease.Activating.ActivationID != created[0] || w.head().Head.Closed != created[0] {
				return fmt.Errorf("the role holds %+v with head %+v, want the one activation %s", record.Lease.Activating, w.head().Head, created[0])
			}
			var commits []string
			for _, id := range []string{created[0], actID(2000)} {
				if err := w.quiesce(d, id, drainEvidence()); err == nil {
					if err := w.commit(d, id, rolelease.MoverFirstUse); err == nil {
						commits = append(commits, id)
					}
				}
			}
			if len(commits) != 1 {
				return fmt.Errorf("%d moves of one role reached a commit, want 1", len(commits))
			}
			return nil
		}},
		{"deadline-abort", func(d actDecisions) error {
			journal := leasetest.NewJournal()
			b := leasetest.NewBucket(rolelease.LeaseBucket, journal)
			firstUse, operator := newActWorld(t, b, recRole), newActWorld(t, b, "INFRA.author")
			start := time.Now()
			if err := firstUse.prepare(d, recActivation, rolelease.MoverFirstUse); err != nil {
				return err
			}
			if err := operator.prepare(d, recOtherMove, rolelease.MoverOperator); err != nil {
				return err
			}
			for _, w := range []*actWorld{firstUse, operator} {
				if got := time.Time(w.record(d).Lease.Activating.Deadline); !got.Equal(start.Add(30 * time.Second)) {
					return fmt.Errorf("%s records deadline %s, want 30 seconds after its prepare at %s", w.role, got, start)
				}
			}
			if err := firstUse.quiesce(d, recActivation, drainEvidence()); err != nil {
				return err
			}
			synctest.Sleep(30 * time.Second)
			if err := firstUse.commit(d, recActivation, rolelease.MoverFirstUse); !errors.Is(err, rolelease.ErrDeadlinePassed) {
				return fmt.Errorf("a commit at the deadline answers %v, want ErrDeadlinePassed", err)
			}
			if record := firstUse.record(realActivation); record.State == rolelease.RecordActive {
				return errors.New("a commit at the deadline installed a lease")
			}
			if err := firstUse.abort(d, recActivation); err != nil {
				return err
			}
			if record := firstUse.record(realActivation); record.State != rolelease.RecordAbsent || record.Authority() != nil {
				return fmt.Errorf("after the abort the role reads %s, want no lease value and no pair", record.State)
			}
			if record := operator.record(realActivation); record.State != rolelease.RecordPrepared {
				return fmt.Errorf("the abort changed another role's move: it reads %s", record.State)
			}
			listing, _ := b.List(context.Background(), "kimp.>", "kcov.>", "adm.>")
			if len(listing.Entries) != 0 {
				return fmt.Errorf("after the abort the bucket holds %d imported or admission records", len(listing.Entries))
			}
			if head := firstUse.head(); head.Head.Closed != "" || !head.Head.ReopenedAt.Equal(time.Now()) {
				return fmt.Errorf("after the abort the head reads %+v, want open and reopened now", head.Head)
			}
			if err := firstUse.move(d, actID(77), rolelease.MoverFirstUse, drainEvidence()); err != nil {
				return fmt.Errorf("the next first use: %w", err)
			}
			if err := firstUse.commit(d, actID(77), rolelease.MoverFirstUse); err != nil {
				return fmt.Errorf("the next first use's commit: %w", err)
			}
			if active, err := firstUse.active(); err != nil || active.PendingImport.ActivationID != actID(77) {
				return fmt.Errorf("the next first use installs %+v, %v", active, err)
			}
			return nil
		}},
		{"no-writer-evidence", func(d actDecisions) error {
			w := newActWorld(t, nil, recRole)
			if err := w.move(d, recActivation, rolelease.MoverFirstUse, noWriterEvidence()); err != nil {
				return err
			}
			if err := w.commit(d, recActivation, rolelease.MoverFirstUse); err != nil {
				return fmt.Errorf("complete no-writer evidence: %w", err)
			}
			for _, evidence := range []rolelease.Quiesced{noWriterEvidence(), drainEvidence()} {
				w := newActWorld(t, nil, recRole)
				open := recKey(actGeneration, legacyForward())
				w.b.Put(open, encodeSend(t, open, legacyForward()))
				if err := w.move(d, recActivation, rolelease.MoverFirstUse, evidence); err != nil {
					return err
				}
				digest, err := rolelease.RecordDigest(legacyForward())
				if err != nil {
					return err
				}
				staged, err := s3StageBatch(rolelease.StageMoveDecision, w.b, open, rolelease.MoveDecision{ActivationID: recActivation, Digest: digest.String(), Canonical: rolelease.ModeOrdinary})
				if err != nil {
					return err
				}
				if err := w.apply(staged); err != nil {
					return err
				}
				if err := w.commit(d, recActivation, rolelease.MoverFirstUse); err != nil {
					return fmt.Errorf("an open adm action of the role: %w", err)
				}
			}
			for name, change := range map[string]func(*rolelease.NoWriter, *rolelease.Quiesced){
				"legacy-role-route-true": func(n *rolelease.NoWriter, _ *rolelease.Quiesced) { n.LegacyRoleRoute = true },
				"no-leader-revision":     func(_ *rolelease.NoWriter, q *rolelease.Quiesced) { q.LegacyBase.Revision = 0 },
				"snapshot-not-certified": func(n *rolelease.NoWriter, _ *rolelease.Quiesced) { n.RoundsCertified = false },
				"no-acknowledged-fence":  func(_ *rolelease.NoWriter, q *rolelease.Quiesced) { q.FenceAck.Sequence = 0 },
			} {
				w := newActWorld(t, nil, recRole)
				evidence := noWriterEvidence()
				change(evidence.NoWriter, &evidence)
				if err := w.move(d, recActivation, rolelease.MoverFirstUse, evidence); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
					return fmt.Errorf("%s: quiesce answers %v, want ErrIncompleteEvidence", name, err)
				}
				putLease(t, w.b, rolelease.Lease{Generation: actGeneration, Role: recRole, Activating: quiesced(recActivation, rolelease.MoverFirstUse, time.Now().Add(time.Minute), evidence)})
				if err := w.commit(d, recActivation, rolelease.MoverFirstUse); err == nil {
					return fmt.Errorf("%s: the commit installed a lease", name)
				}
			}
			return nil
		}},
	}
	faults := []recFault[actDecisions]{
		{"first-use-commit-skips-quiescence", "same-conditions", skipsQuiescence},
		{"prepare-by-unconditional-put", "one-move-per-role", putPrepare},
		{"accept-a-commit-at-its-deadline", "deadline-abort", lateCommit},
		{"record-another-deadline", "deadline-abort", otherDeadline},
		{"admit-a-no-writer-variant", "no-writer-evidence", admitsAnyVariant},
		{"refuse-while-an-adm-action-is-open", "no-writer-evidence", refusesOpenAction},
	}
	recRunRows(t, realActivation, rows, faults)
}
