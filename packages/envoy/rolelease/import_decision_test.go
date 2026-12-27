package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type stagedDecisions struct {
	commit   func(rolelease.CommitRequest) (rolelease.Committed, error)
	dispose  func(rolelease.RoleRecord, string, rolelease.ImportStageRead) (rolelease.StageDisposal, error)
	complete func(rolelease.RoleRecord, string, rolelease.ImportStageRead, time.Time) (rolelease.ImportCompletion, error)
	copy     func(rolelease.GenerationCopy, uint64, rolelease.Listing, time.Time) (rolelease.CopyPlan, error)
}

type stagedWorld struct {
	t       *testing.T
	impl    stagedDecisions
	b       *leasetest.Bucket
	keep    string
	control string
}

func newStagedWorld(t *testing.T, impl stagedDecisions) (*stagedWorld, error) {
	w := &stagedWorld{t: t, impl: impl, b: leasetest.NewBucket(rolelease.LeaseBucket, nil), keep: s3Key(91), control: ctlKey(2)}
	leaseKey, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		return nil, err
	}
	route := rolelease.LegacyRoute{Lease: rolelease.LeaseRead{Key: leaseKey, Absent: true}}
	_, keep, err := rolelease.AdmitLegacyAction(w.keep, s3Legacy("pub-91", rolelease.ActionKeep), route, nil)
	if err != nil {
		return nil, err
	}
	_, control, err := rolelease.AdmitControl(w.control, ctlRequest(2), route)
	if err != nil {
		return nil, err
	}
	for _, op := range slices.Concat(keep.Ops, control.Ops) {
		if op.Key == w.keep || op.Key == w.control {
			w.b.Put(op.Key, op.Value)
		}
	}
	stageLease(t, w.b, false)
	return w, nil
}

func (w *stagedWorld) stageKey(action string) string {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMoveDecision, Generation: s3Gen, Role: recRole, IDHash: action[strings.LastIndex(action, ".")+1:]})
	if err != nil {
		w.t.Fatal(err)
	}
	return key
}

func (w *stagedWorld) decision(action, activation string) rolelease.MoveDecision {
	entry, _ := w.b.Peek(action)
	record, err := rolelease.DecodeAdmissionRecord(action, entry.Value)
	if err != nil {
		w.t.Fatal(err)
	}
	var decision rolelease.MoveDecision
	if record.Control != nil {
		decision, err = rolelease.DecideMoveControl(s3MoveAt(time.Now()), *record.Control)
	} else {
		decision, err = rolelease.DecideMoveSend(s3MoveAt(time.Now()), *record.Send, rolelease.MoveSendEvidence{})
	}
	if err != nil {
		w.t.Fatal(err)
	}
	decision.ActivationID = activation
	return decision
}

func (w *stagedWorld) read(key string) rolelease.KeyRead {
	entry, ok := w.b.Peek(key)
	return rolelease.KeyRead{Entry: entry, Found: ok && !entry.Deleted}
}

func (w *stagedWorld) stage(action string) error {
	entry, _ := w.b.Peek(action)
	batch, err := rolelease.StageMoveDecision(rolelease.MoveStage{
		Lease: stageReadLease(w.t, w.b), ActivationID: recActivation, Action: entry, Stage: w.read(w.stageKey(action)),
	}, w.decision(action, recActivation))
	if err != nil || batch == nil {
		return fmt.Errorf("the stage of %s decides %v, %v", action, batch, err)
	}
	_, err = w.b.Apply(context.Background(), *batch)
	return err
}

func (w *stagedWorld) putStage(action, activation string) {
	key := w.stageKey(action)
	value, err := rolelease.EncodeMoveDecision(key, w.decision(action, activation))
	if err != nil {
		w.t.Fatal(err)
	}
	w.b.Put(key, value)
}

func (w *stagedWorld) commit() error {
	committed, err := w.impl.commit(rolelease.CommitRequest{
		Lease: stageReadLease(w.t, w.b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()),
		Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stageReads(w.t, w.b), Drain: drainRead(w.b, s3Gen, recRole, recActivation, nil),
	})
	if err != nil {
		return err
	}
	_, err = w.b.Apply(context.Background(), committed.Batch)
	return err
}

func (w *stagedWorld) apply(owed rolelease.StagedDecision) error {
	apply := rolelease.MoveApply{Lease: stageReadLease(w.t, w.b), Stage: rolelease.KeyRead{Entry: owed.Stage, Found: true}}
	decide := rolelease.ApplyMoveSend
	if owed.Action.Key == w.control {
		decide = rolelease.ApplyMoveControl
	}
	batch, err := decide(owed.Action.Key, owed.Action, apply)
	if err != nil || batch == nil {
		return fmt.Errorf("the application of %s decides %v, %v", owed.Stage.Key, batch, err)
	}
	_, err = w.b.Apply(context.Background(), *batch)
	return err
}

func (w *stagedWorld) committed() error {
	return errors.Join(w.stage(w.keep), w.stage(w.control), w.commit())
}

func (w *stagedWorld) refuseKeep() error {
	read, _ := w.b.Peek(w.keep)
	action, err := rolelease.DecodeAdmissionRecord(w.keep, read.Value)
	if err != nil {
		return err
	}
	act, err := rolelease.DecideAct(*action.Send, s3PastTurn(rolelease.ExecutionEvidence{TooLarge: true}))
	if err != nil {
		return err
	}
	refused, err := rolelease.ApplyExecutionResult(w.keep, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionBound, Binding: act.Binding}, rolelease.ActionSettlement{})
	if err != nil || refused == nil {
		return fmt.Errorf("the execution of the staged action decides %v, %v", refused, err)
	}
	_, err = w.b.Apply(context.Background(), *refused)
	return err
}

func (w *stagedWorld) purgeKeep() error {
	read, _ := w.b.Peek(w.keep)
	answered, err := rolelease.AnswerSendRetry(w.keep, read, s3Retry(), recAt(0))
	if err != nil || answered.Write == nil {
		return fmt.Errorf("the first answer of the refused action decides %+v, %v", answered, err)
	}
	if _, err := w.b.Apply(context.Background(), *answered.Write); err != nil {
		return err
	}
	read, _ = w.b.Peek(w.keep)
	beforeThePrepare := rolelease.LeaseRead{Key: s3LeaseKey(s3Gen, recRole), Absent: true}
	purge, err := rolelease.PurgeSendRecord(w.keep, read, nil, nil, beforeThePrepare, recAt(rolelease.AnswerWindow))
	if err != nil {
		return err
	}
	_, err = w.b.Apply(context.Background(), purge)
	return err
}

func (w *stagedWorld) next() (rolelease.ImportCompletion, error) {
	read := stageReads(w.t, w.b)
	read.Fence = stageFence(recActivation)
	return w.impl.complete(stageReadLease(w.t, w.b), recActivation, read, recAt(time.Minute))
}

func (w *stagedWorld) finish(applications int) error {
	applied := 0
	for range 10 {
		step, err := w.next()
		switch {
		case err != nil:
			return err
		case step.Apply != nil:
			applied++
			err = w.apply(*step.Apply)
		case step.Done:
			keep, control := w.read(w.stageKey(w.keep)), w.read(w.stageKey(w.control))
			return s2Expect(applied == applications && !keep.Found && !control.Found, "the import ended after %d applications, want %d, with the stages held: %t, %t", applied, applications, keep.Found, control.Found)
		default:
			_, err = w.b.Apply(context.Background(), *step.Write)
		}
		if err != nil {
			return err
		}
	}
	return errors.New("the import did not end in 10 steps")
}

func deletesDecision(batch *rolelease.Batch) bool {
	return batch != nil && slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool {
		return op.Op == rolelease.OpDelete && strings.HasPrefix(op.Key, "kdec.")
	})
}

func withoutDecisions(read rolelease.ImportStageRead) rolelease.ImportStageRead {
	read.Listing.Entries = slices.DeleteFunc(slices.Clone(read.Listing.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "kdec.") })
	return read
}

func TestAMoveStagesEachDecisionBeforeItsCommitAndAppliesItBeforeItsImportEnds(t *testing.T) {
	real := stagedDecisions{commit: rolelease.DecideCommit, dispose: rolelease.DecideDisposal, complete: rolelease.DecideImportCompletion, copy: rcMoveCopy}
	run := func(check func(w *stagedWorld) error) func(stagedDecisions) error {
		return func(impl stagedDecisions) error {
			w, err := newStagedWorld(t, impl)
			if err != nil {
				return err
			}
			return check(w)
		}
	}
	rows := []recRow[stagedDecisions]{
		{"commit-needs-each-decision", run(func(w *stagedWorld) error {
			for _, action := range []string{w.keep, w.control} {
				if err := w.commit(); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
					return fmt.Errorf("a commit before the decision of %s answers %v, want ErrIncompleteEvidence", action, err)
				}
				if err := w.stage(action); err != nil {
					return err
				}
			}
			return w.commit()
		})},
		{"commit-needs-its-own-decision", run(func(w *stagedWorld) error {
			if err := errors.Join(w.stage(w.keep), w.stage(w.control)); err != nil {
				return err
			}
			other, err := rolelease.EncodeMoveDecision(w.stageKey(w.control), rolelease.MoveDecision{ActivationID: recActivation, Digest: recDigest, Close: rolelease.ControlNeverExecuted})
			if err != nil {
				return err
			}
			own := w.read(w.stageKey(w.control)).Entry.Value
			w.b.Put(w.stageKey(w.control), other)
			if err := w.commit(); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a commit over a stage that holds another action's decision answers %v, want ErrIncompleteEvidence", err)
			}
			w.b.Put(w.stageKey(w.control), own)
			return w.commit()
		})},
		{"disposal-of-an-aborted-decision", run(func(w *stagedWorld) error {
			if err := w.stage(w.keep); err != nil {
				return err
			}
			w.putStage(w.control, recOtherMove)
			if err := w.commit(); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a commit over another move's decision answers %v, want ErrIncompleteEvidence", err)
			}
			disposal, err := w.impl.dispose(stageReadLease(w.t, w.b), recActivation, stageReads(w.t, w.b))
			if err != nil || disposal.Write == nil {
				return fmt.Errorf("the disposal decides %+v, %v; want the delete of the other move's decision", disposal, err)
			}
			if _, err := w.b.Apply(context.Background(), *disposal.Write); err != nil {
				return err
			}
			if w.read(w.stageKey(w.control)).Found || !w.read(w.stageKey(w.keep)).Found {
				return errors.New("the disposal kept the other move's decision or deleted this move's")
			}
			return errors.Join(w.stage(w.control), w.commit())
		})},
		{"completion-applies-each-decision-first", run(func(w *stagedWorld) error {
			if err := w.committed(); err != nil {
				return err
			}
			return w.finish(2)
		})},
		{"generation-copy-carries-a-committed-decision", run(func(w *stagedWorld) error {
			if err := w.committed(); err != nil {
				return err
			}
			undone := w.decision(w.keep, recOtherMove)
			if err := w.refuseKeep(); err != nil {
				return err
			}
			aborted := w.stageKey(s3Key(92))
			value, err := rolelease.EncodeMoveDecision(aborted, undone)
			if err != nil {
				return err
			}
			w.b.Put(aborted, value)
			listing, err := w.b.List(context.Background())
			if err != nil {
				return err
			}
			from := s3Gen
			plan, err := w.impl.copy(rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: s3Gen + 1, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationMoving, From: &from}}, 0, listing, recAt(0))
			if err != nil {
				return err
			}
			var carried []string
			for _, batch := range plan.Batches {
				for _, op := range batch.Ops {
					if strings.HasPrefix(op.Key, "kdec.") || strings.HasPrefix(op.Key, "adm.") {
						carried = append(carried, op.Key)
					}
				}
			}
			slices.Sort(carried)
			want := []string{w.stageKey(w.keep), w.stageKey(w.control), w.keep, w.control}
			for i, key := range want {
				want[i] = strings.Replace(key, ".3.", ".4.", 1)
			}
			slices.Sort(want)
			return s2Expect(slices.Equal(carried, want), "the copy carries the decisions and actions %v, want %v", carried, want)
		})},
		{"completion-ends-a-decision-whose-action-is-gone", func(impl stagedDecisions) error {
			early, err := newStagedWorld(t, impl)
			if err != nil {
				return err
			}
			if err := errors.Join(early.stage(early.keep), early.stage(early.control), early.refuseKeep(), early.purgeKeep()); err != nil {
				return err
			}
			uncommitted := early.commit()
			errs := []error{s2Expect(errors.Is(uncommitted, rolelease.ErrIncompleteEvidence), "a commit over a stage whose action is gone answers %v, want ErrIncompleteEvidence", uncommitted)}
			for _, reused := range []bool{false, true} {
				w, err := newStagedWorld(t, impl)
				if err != nil {
					return err
				}
				if err := errors.Join(w.stage(w.keep), w.stage(w.control), w.refuseKeep(), w.commit(), w.purgeKeep()); err != nil {
					return err
				}
				if reused {
					send := s3Send("pub-91")
					_, batch, err := rolelease.AdmitSend(send, s3NewIn(w.b, w.keep, send), s3Selected())
					if err != nil {
						return err
					}
					if _, err := w.b.Apply(context.Background(), batch); err != nil {
						return err
					}
				}
				held, _ := w.b.Peek(w.keep)
				step, err := w.next()
				if err != nil || step.Write == nil {
					errs = append(errs, fmt.Errorf("with the id sent again %t, the completion over the stage of a purged action decides %+v and answers %v, want the stage's delete", reused, step, err))
					continue
				}
				lease := stageReadLease(w.t, w.b)
				value, err := rolelease.EncodeLease(lease.Lease)
				if err != nil {
					return err
				}
				w.b.Put(lease.Key, value)
				_, late := w.b.Apply(context.Background(), *step.Write)
				ended := w.finish(1)
				after, _ := w.b.Peek(w.keep)
				errs = append(errs, ended,
					s2Expect(errors.Is(late, rolelease.ErrConditionFailed), "with the id sent again %t, the delete lands on another version of the lease: %v", reused, late),
					s2Expect(after.Revision == held.Revision, "with the id sent again %t, the completion wrote its key", reused))
			}
			return errors.Join(errs...)
		}},
	}
	recRunRows(t, real, rows, []recFault[stagedDecisions]{
		{"commit-without-a-decision", "commit-needs-each-decision", stagedDecisions{dispose: real.dispose, complete: real.complete, copy: real.copy, commit: func(r rolelease.CommitRequest) (rolelease.Committed, error) {
			r.Stages.Listing.Entries = slices.DeleteFunc(slices.Clone(r.Stages.Listing.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "adm.") })
			return rolelease.DecideCommit(r)
		}}},
		{"count-any-decision-under-the-action", "commit-needs-its-own-decision", stagedDecisions{dispose: real.dispose, complete: real.complete, copy: real.copy, commit: func(r rolelease.CommitRequest) (rolelease.Committed, error) {
			var own string
			for _, e := range r.Stages.Listing.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && record.Control != nil {
					own = s3AdmissionDigest(*record.Control)
				}
			}
			r.Stages.Listing.Entries = slices.Clone(r.Stages.Listing.Entries)
			for n, e := range r.Stages.Listing.Entries {
				if d, err := rolelease.DecodeMoveDecision(e.Key, e.Value); err == nil && d.Close != "" {
					d.Digest = own
					if r.Stages.Listing.Entries[n].Value, err = rolelease.EncodeMoveDecision(e.Key, d); err != nil {
						return rolelease.Committed{}, err
					}
				}
			}
			return rolelease.DecideCommit(r)
		}}},
		{"keep-an-aborted-decision", "disposal-of-an-aborted-decision", stagedDecisions{commit: real.commit, complete: real.complete, copy: real.copy, dispose: func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
			return rolelease.DecideDisposal(lease, activation, withoutDecisions(read))
		}}},
		{"end-the-import-over-a-decision", "completion-applies-each-decision-first", stagedDecisions{commit: real.commit, dispose: real.dispose, copy: real.copy, complete: func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			return rolelease.DecideImportCompletion(lease, activation, withoutDecisions(read), now)
		}}},
		{"carry-the-decision-of-an-aborted-move", "generation-copy-carries-a-committed-decision", stagedDecisions{commit: real.commit, dispose: real.dispose, complete: real.complete, copy: func(c rolelease.GenerationCopy, ack uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			for i, e := range listing.Entries {
				if strings.HasPrefix(e.Key, "kdec.") {
					listing.Entries[i].Value = []byte(strings.Replace(string(e.Value), recOtherMove, recActivation, 1))
				}
			}
			return rcMoveCopy(c, ack, listing, at)
		}}},
		{"drop-the-decisions-of-a-committed-move", "generation-copy-carries-a-committed-decision", stagedDecisions{commit: real.commit, dispose: real.dispose, complete: real.complete, copy: func(c rolelease.GenerationCopy, ack uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			return rcMoveCopy(c, ack, withoutDecisions(rolelease.ImportStageRead{Listing: listing}).Listing, at)
		}}},
		{"wait-for-a-purged-action", "completion-ends-a-decision-whose-action-is-gone", stagedDecisions{commit: real.commit, dispose: real.dispose, copy: real.copy, complete: func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			step, err := rolelease.DecideImportCompletion(lease, activation, read, now)
			if deletesDecision(step.Write) {
				return rolelease.ImportCompletion{}, rolelease.ErrIncompleteEvidence
			}
			return step, err
		}}},
		{"delete-the-stage-with-no-condition-on-the-lease", "completion-ends-a-decision-whose-action-is-gone", stagedDecisions{commit: real.commit, dispose: real.dispose, copy: real.copy, complete: func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			step, err := rolelease.DecideImportCompletion(lease, activation, read, now)
			if deletesDecision(step.Write) {
				step.Write, err = s3DropKind(step.Write, err, rolelease.KindLease)
			}
			return step, err
		}}},
		{"commit-beside-a-stage-whose-action-is-gone", "completion-ends-a-decision-whose-action-is-gone", stagedDecisions{dispose: real.dispose, complete: real.complete, copy: real.copy, commit: func(r rolelease.CommitRequest) (rolelease.Committed, error) {
			held := map[string]bool{}
			for _, e := range r.Stages.Listing.Entries {
				if strings.HasPrefix(e.Key, "adm.") && !e.Deleted {
					held[e.Key[strings.LastIndex(e.Key, ".")+1:]] = true
				}
			}
			r.Stages.Listing.Entries = slices.DeleteFunc(slices.Clone(r.Stages.Listing.Entries), func(e rolelease.Entry) bool {
				return strings.HasPrefix(e.Key, "kdec.") && !held[e.Key[strings.LastIndex(e.Key, ".")+1:]]
			})
			return rolelease.DecideCommit(r)
		}}},
	})
}
