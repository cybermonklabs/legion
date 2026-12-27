package rolelease_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func TestImportCompletionClearsEveryMatchingStageBeforePending(t *testing.T) {
	recBubble(t, "completion-crash-resume-each-stage", func(t *testing.T) {
		b, mailbox, d, entry, _ := stageWorld(t)
		coverageKey := rolelease.ImportCoverageKey(3, recRole)
		coverage, err := rolelease.EncodeImportCoverage(coverageKey, rolelease.ImportCoverage{StreamID: recStream, First: 1, Upper: 120, StagedBy: recActivation})
		if err != nil {
			t.Fatal(err)
		}
		b.Put(coverageKey, coverage)
		stageCommit(t, b, mailbox)
		for step := range 5 {
			lease := stageReadLease(t, b)
			read := stageReads(t, b, mailbox.Stored()...)
			read.Fence = stageFence(recActivation)
			next, err := rolelease.DecideImportCompletion(lease, recActivation, read, recAt(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if next.Done {
				if step != 4 || lease.Authority().PendingImport != nil {
					t.Fatalf("completion cleared pending before all stages: step %d, %+v", step, lease)
				}
				break
			}
			if next.Write == nil || next.Retire != nil {
				t.Fatalf("unexpected completion step %+v", next)
			}
			b.LoseNextAnswer()
			if _, err := b.Apply(context.Background(), *next.Write); !errors.Is(err, rolelease.ErrAnswerLost) {
				t.Fatalf("lost completion acknowledgement: %v", err)
			}
		}
		if send := stageRecord(t, b, entry.Key); send.StagedBy != "" || send.Decision != nil {
			t.Fatalf("open imported target not finalized: %+v", send)
		}
		for _, key := range []string{d.GroupKey, coverageKey} {
			read, _ := b.Peek(key)
			if key == d.GroupKey {
				g, err := rolelease.DecodeImportGroup(key, read.Value)
				if err != nil || g.StagedBy != "" {
					t.Fatalf("group not completed: %+v, %v", g, err)
				}
			} else {
				c, err := rolelease.DecodeImportCoverage(key, read.Value)
				if err != nil || c.StagedBy != "" {
					t.Fatalf("coverage not completed: %+v, %v", c, err)
				}
			}
		}
	})
}

func TestStageDebtRequiresUnknownHistoryAndSurvivesAbort(t *testing.T) {
	recBubble(t, "known-uncommitted-and-unknown-history", func(t *testing.T) {
		b, mailbox, _, entry, copy := stageWorld(t)
		lease := stageReadLease(t, b)
		read := stageReads(t, b, mailbox.Stored()...)
		if debt, err := rolelease.DecideStageDebt(lease, recActivation, read, copy.StoredAt, copy.StoredAt.Add(time.Hour)); err != nil || debt != nil {
			t.Fatalf("proved young uncommitted copy incurred debt: %+v, %v", debt, err)
		}
		debt, err := rolelease.DecideStageDebt(lease, recActivation, read, time.Time{}, copy.StoredAt.Add(time.Hour))
		if err != nil || debt == nil {
			t.Fatalf("unknown history omitted debt: %+v, %v", debt, err)
		}
		if _, err := b.Apply(context.Background(), *debt); err != nil {
			t.Fatal(err)
		}
		lease = stageReadLease(t, b)
		if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteRecoveryGuard}, rolelease.DeleteOp(lease.Key, lease.Revision))); err != nil {
			t.Fatal(err)
		}
		if got := stageRecord(t, b, entry.Key); !got.StageDebt || rolelease.ImportRecordEffective(stageReadLease(t, b), got) {
			t.Fatalf("abort cancelled debt or made it authoritative: %+v", got)
		}
	})
}

func TestImportRestageRequiresActivePendingAuthority(t *testing.T) {
	recBubble(t, "guard-mark-does-not-adopt-stages", func(t *testing.T) {
		b, mailbox, _, _, _ := stageWorld(t)
		lease := stageReadLease(t, b)
		guard := rolelease.Lease{Generation: 3, Role: recRole, Activating: &rolelease.Activating{ActivationID: recOtherMove, Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(recAt(0))}}
		value, err := rolelease.EncodeLease(guard)
		if err != nil {
			t.Fatal(err)
		}
		b.Put(lease.Key, value)
		lease = stageReadLease(t, b)
		read := stageReads(t, b, mailbox.Stored()...)
		if ops, err := rolelease.RestageOps(lease, recActivation, recOtherMove, read); !errors.Is(err, rolelease.ErrNotCommitted) || len(ops) != 0 {
			t.Fatalf("unmarked guard adopted stages: %+v, %v", ops, err)
		}
		read.Fence = stageFence(recActivation)
		if ops, err := rolelease.RestageOps(lease, recActivation, recOtherMove, read); !errors.Is(err, rolelease.ErrNotCommitted) || len(ops) != 0 {
			t.Fatalf("guard adopted stages from a mark alone: %+v, %v", ops, err)
		}
	})
	recBubble(t, "pending-and-stage-change-atomically", func(t *testing.T) {
		b, mailbox, _, entry, _ := stageWorld(t)
		stageCommit(t, b, mailbox)
		lease := stageReadLease(t, b)
		ops, err := rolelease.RestageOps(lease, recActivation, recOtherMove, stageReads(t, b, mailbox.Stored()...))
		if err != nil || len(ops) != 2 {
			t.Fatalf("committed pending import restage: %+v, %v", ops, err)
		}
		next := lease.Lease
		active, pending := *lease.Authority(), *lease.Authority().PendingImport
		pending.ActivationID = recOtherMove
		active.PendingImport, next.Active = &pending, &active
		value, err := rolelease.EncodeLease(next)
		if err != nil {
			t.Fatal(err)
		}
		ops = append([]rolelease.KeyOp{rolelease.UpdateOp(lease.Key, value, lease.Revision)}, ops...)
		if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteRecoveryGuard}, ops...)); err != nil {
			t.Fatal(err)
		}
		lease = stageReadLease(t, b)
		if got := stageRecord(t, b, entry.Key); !lease.Commits(recOtherMove) || lease.Commits(recActivation) || got.StagedBy != recOtherMove || !rolelease.ImportRecordEffective(lease, got) {
			t.Fatalf("pending import and stage did not change together: lease %+v, send %+v", lease, got)
		}
	})
}

type importCompletion func(rolelease.RoleRecord, string, rolelease.ImportStageRead, time.Time) (rolelease.ImportCompletion, error)

func TestImportCompletionDecidesAGoneCopyBeforeItsImportEnds(t *testing.T) {
	complete := func(decide importCompletion, proved, handled bool, now time.Time) (rolelease.SendRecord, error) {
		b, mailbox, _, entry, copy := stageWorld(t)
		lease := stageCommit(t, b, mailbox)
		if handled {
			lease.Lease.Active.Projects[recProject] = rolelease.ProjectState{StreamID: copy.StreamID, Handled: copy.Sequence}
			value, err := rolelease.EncodeLease(lease.Lease)
			if err != nil {
				return rolelease.SendRecord{}, err
			}
			b.Put(lease.Key, value)
		}
		if err := mailbox.Delete(copy.Sequence); err != nil {
			return rolelease.SendRecord{}, err
		}
		for range 10 {
			read := stageReads(t, b)
			read.Proved, read.Fence = proved, stageFence(recActivation)
			step, err := decide(stageReadLease(t, b), recActivation, read, now)
			if err != nil || step.Done {
				return stageRecord(t, b, entry.Key), err
			}
			if _, err := b.Apply(context.Background(), *step.Write); err != nil {
				return rolelease.SendRecord{}, err
			}
		}
		return rolelease.SendRecord{}, errors.New("the import did not end in 10 steps")
	}
	rows := []recRow[importCompletion]{
		{"a-copy-that-no-proof-explains", func(decide importCompletion) error {
			_, err := complete(decide, false, false, recAt(time.Hour))
			return s2Expect(errors.Is(err, rolelease.ErrCopyUnverified), "an import whose copy is gone without a proof ends with %v, want ErrCopyUnverified", err)
		}},
		{"lost-before-its-deadline", func(decide importCompletion) error {
			got, err := complete(decide, true, false, recAt(time.Hour))
			return errors.Join(err, s2Expect(got.State == rolelease.SendEnded && got.StagedBy == "" && got.Original != nil && got.Decision != nil && got.Decision.Reason == rolelease.NoticeLost && got.Decision.Owed,
				"the gone import is %s with %+v, want it lost with its notice owed", got.State, got.Decision))
		}},
		{"expired-past-its-deadline", func(decide importCompletion) error {
			got, err := complete(decide, true, false, recAt(72*time.Hour))
			return errors.Join(err, s2Expect(got.StagedBy == "" && got.Decision != nil && got.Decision.Reason == rolelease.NoticeExpired && got.Decision.Owed,
				"the gone import past its deadline is %s with %+v, want it expired with its notice owed", got.State, got.Decision))
		}},
		{"handled-and-swept", func(decide importCompletion) error {
			got, err := complete(decide, false, true, recAt(time.Hour))
			return errors.Join(err, s2Expect(got.StagedBy == "" && got.Decision == nil, "the handled import is %s with %+v, want no decision", got.State, got.Decision))
		}},
	}
	recRunRows(t, importCompletion(rolelease.DecideImportCompletion), rows, []recFault[importCompletion]{
		{"take-the-mailbox-as-read", "a-copy-that-no-proof-explains", func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			read.Proved = true
			return rolelease.DecideImportCompletion(lease, activation, read, now)
		}},
		{"end-the-import-over-its-gone-copy", "lost-before-its-deadline", func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			for _, e := range read.Listing.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && record.Send != nil && record.Send.Copy != nil {
					read.Copies = append(read.Copies, keptCopy(*record.Send.Copy))
				}
			}
			return rolelease.DecideImportCompletion(lease, activation, read, now)
		}},
		{"lose-an-overdue-import", "expired-past-its-deadline", func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
			return rolelease.DecideImportCompletion(lease, activation, read, now.Add(-time.Hour))
		}},
	})
}

func TestProvedMissingStageCopyCommitsForOrdinaryRecoveryLoss(t *testing.T) {
	recBubble(t, "proved-and-unproved-missing-copy", func(t *testing.T) {
		b, _, _, _, _ := stageWorld(t)
		lease := stageReadLease(t, b)
		read := stageReads(t, b)
		if _, err := rolelease.ImportCommitOps(lease, recActivation, read); !errors.Is(err, rolelease.ErrCopyUnverified) {
			t.Fatalf("unproved missing copy committed: %v", err)
		}
		read.Proved = true
		ops, err := rolelease.ImportCommitOps(lease, recActivation, read)
		if err != nil || len(ops) != 0 {
			t.Fatalf("a proved commit over a missing copy answers %+v, %v; want no operation and no refusal", ops, err)
		}
	})
}

func TestProvedOrphanRebuildRemainsStagedAndKeepsWrapperAnswer(t *testing.T) {
	recBubble(t, "rebuild-no-second-copy", func(t *testing.T) {
		b, mailbox, d, entry, _ := stageWorld(t)
		if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(entry.Key, entry.Revision))); err != nil {
			t.Fatal(err)
		}
		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 3, Lease: stageReadLease(t, b), Proved: true, Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0))}, Records: stageReads(t, b).Listing, Copies: mailbox.Stored()})
		if err != nil || len(plans) != 1 || !plans[0].Join {
			t.Fatalf("proved wrapper not joined: %+v, %v", plans, err)
		}
		p := plans[0]
		batch, err := d.Batch(rolelease.ImportBatchInput{Lease: stageReadLease(t, b), ActivationID: recActivation, Key: p.Key, Record: *p.Existing, Rebuild: true, Reads: stageReads(t, b, mailbox.Stored()...)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Apply(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
		got := stageRecord(t, b, entry.Key)
		if got.StagedBy != recActivation || got.Answer == nil || got.Answer.Outcome != rolelease.OutcomeStored || len(mailbox.Stored()) != 1 {
			t.Fatalf("orphan rebuild lost wrapper answer or appended twice: %+v", got)
		}
	})
}

func TestRetainedPositionIdentitySurvivesMissingEarlierCompetitor(t *testing.T) {
	recBubble(t, "wrapper-anchor-before-key-allocation", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		lease := stageLease(t, b, false)
		c := otherCandidate(recAt(0))
		positionID := rolelease.ImportPositionID(rolelease.ImportAnchor{StreamID: recStream, Sequence: 30, StoredAt: recAt(0)})
		c.SenderKey, c.Send.PublicationID = positionID, positionID
		mailbox := leasetest.NewMailbox("mailboxes", recOtherStream, nil)
		if _, _, _, err := StageImport(context.Background(), b, mailbox, lease, recActivation, c); err != nil {
			t.Fatal(err)
		}
		c.SenderKey, c.Send.PublicationID = "dk-42", "dk-42"
		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 3, Lease: stageReadLease(t, b), Candidates: []rolelease.ImportCandidate{c}, Records: stageReads(t, b).Listing, Copies: mailbox.Stored()})
		if err != nil || len(plans) != 1 || plans[0].PublicationID != positionID || plans[0].Join {
			t.Fatalf("surviving collision target reidentified or granted stage authority: %+v, %v", plans, err)
		}
	})
}

func TestImportCommittedRetirementSurvivesLeaseKeyLoss(t *testing.T) {
	disposeCommitted := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverImport {
			for _, copy := range in.Copies {
				_, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
				if err == nil && wrapper.Anchor != nil {
					return rolelease.RecoveryStep{Action: rolelease.RecoverDisposal, Delete: &rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt}}, nil
				}
			}
		}
		return step, nil
	})
	row := recRow[rcImpl]{"commit-mark-retirement-then-lease-key-loss", func(impl rcImpl) error {
		return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			key, err := w.openKeep(ctx, "pub-kept")
			if err != nil {
				return err
			}
			open, entry, err := w.record(key)
			if err != nil {
				return err
			}
			digest, err := rolelease.RecordDigest(open)
			if err != nil {
				return err
			}
			original, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "pub-kept", "event-pub-kept")
			if err != nil {
				return err
			}
			settled, err := rolelease.SettleOwnCopy(key, entry, rolelease.EvidenceCopy{
				Copy:  rolelease.StoredCopy{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt},
				Stamp: digest.String(), SubjectOK: true, DigestOK: true, SameMessage: true,
			}, rolelease.ActionSettlement{WakeID: s3Hex(0x77)})
			if err != nil {
				return err
			}
			if err := w.apply(ctx, settled); err != nil {
				return err
			}
			if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: rcMover}); err != nil {
				return err
			}
			w.put(rolelease.Lease{Generation: w.gen, Role: recRole, Activating: quiesced(rcMover, rolelease.MoverFirstUse, time.Now().Add(rolelease.ActivationWindow), drainEvidence())})
			putClosedHead(w.leases, w.gen, recRole, rcMover)
			lanes, err := w.scanOld(ctx)
			if err != nil {
				return err
			}
			lease, err := w.read().Record()
			if err != nil {
				return err
			}
			imported, _, copy, err := StageImport(ctx, w.leases, w.mailbox, lease, rcMover, lanes.Candidates[0])
			if err != nil {
				return err
			}
			lease, err = w.read().Record()
			if err != nil {
				return err
			}
			listing, err := w.leases.List(ctx)
			if err != nil {
				return err
			}
			committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
				Lease: lease, ActivationID: rcMover, Mover: rolelease.MoverFirstUse, At: time.Now(), ScanID: lanes.ScanID, Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase},
				Stages: rolelease.ImportStageRead{Read: true, Listing: listing, Copies: w.roleCopies()},
				Drain:  drainRead(w.leases, w.gen, recRole, rcMover, nil),
			})
			if err != nil {
				return err
			}
			if err := w.apply(ctx, &committed.Batch); err != nil {
				return err
			}
			lease, err = w.read().Record()
			if err != nil {
				return err
			}
			fence, err := w.fenceLog(ctx)
			if err != nil {
				return err
			}
			mark, err := rolelease.DecideCommitMark(fence, lease, rcMover)
			if err != nil {
				return err
			}
			if mark.Write == nil {
				return errors.New("the committed move has no commit mark to store")
			}
			if _, err := w.old.Publish(ctx, *mark.Write); err != nil {
				return err
			}
			fence, err = w.fenceLog(ctx)
			if err != nil {
				return err
			}
			legacy, entry, err := w.record(key)
			if err != nil {
				return err
			}
			listing, err = w.leases.List(ctx)
			if err != nil {
				return err
			}
			retirement, err := rolelease.DecideRetirement(rolelease.RetirementRequest{
				Key: key, Record: rolelease.AdmissionRecord{Send: &legacy}, Revision: entry.Revision, Lease: lease,
				Group: imported.Group, Target: imported.Group.Target, ActivationID: rcMover,
				Reads: rolelease.ImportStageRead{Read: true, Fence: fence, Listing: listing, Copies: w.roleCopies()},
			})
			if err != nil {
				return err
			}
			if retirement == nil {
				return errors.New("the committed import did not retire its original")
			}
			if err := w.apply(ctx, retirement); err != nil {
				return err
			}
			lost := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(w.key, w.revision()))
			if err := w.apply(ctx, &lost); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			legacy, err = w.recordAt("pub-kept")
			if err != nil {
				return err
			}
			copies := w.eventCopies("event-pub-kept")
			check := errors.Join(rcCommitted(ctx, w, rcActivation(w.gen)), rcOnce(ctx, w, "event-pub-kept"),
				s2Expect(legacy.Retired != nil && *legacy.Retired == imported.Group.Target, "the original's retirement changed from %+v to %+v", imported.Group.Target, legacy.Retired),
				s2Expect(len(copies) == 1 && copies[0].StreamID == copy.StreamID && copies[0].Sequence == copy.Sequence, "recovery replaced the committed copy %+v with %+v", imported.Group.Target, copies))
			if len(copies) == 1 {
				record := w.recordOfCopy(copies[0])
				check = errors.Join(check, s2Expect(record != nil && record.StagedBy == "" && !record.StageDebt && record.Decision == nil, "the recovered committed copy has no completed open record: %+v", record))
			}
			return check
		})
	}}
	recRunRows(t, rcReal(), []recRow[rcImpl]{row}, []recFault[rcImpl]{{"dispose-the-retired-committed-copy", row.name, disposeCommitted}})
}
