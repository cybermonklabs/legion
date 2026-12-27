package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func copyOf(record rolelease.SendRecord, mailboxStreamID string, predecessor uint64) (rolelease.Publish, error) {
	if record.Anchor == nil {
		return rolelease.SendCopy(record, mailboxStreamID, predecessor)
	}
	d := rolelease.ImportDecision{Anchor: *record.Anchor, OriginSubject: record.OriginSubject}
	return d.Copy(record, recActivation, mailboxStreamID, predecessor)
}

type importDriver struct {
	copyID  func(first, own string) string
	refused func(late rolelease.PlannedImport, last uint64, again func() (rolelease.PlannedImport, error)) (*rolelease.PlannedImport, error)
	after   func(plan rolelease.PlannedImport, copy rolelease.Publish, answer rolelease.Published) (rolelease.PlannedImport, error)
}

func realImportDriver() importDriver {
	return importDriver{
		copyID: func(_, own string) string { return own },
		refused: func(_ rolelease.PlannedImport, _ uint64, again func() (rolelease.PlannedImport, error)) (*rolelease.PlannedImport, error) {
			plan, err := again()
			if err != nil || plan.Existing != nil {
				return nil, err
			}
			return &plan, nil
		},
		after: rolelease.PlannedImport.After,
	}
}

func disposeAll(t *testing.T, b *leasetest.Bucket, mailbox *leasetest.Mailbox, activation string) error {
	t.Helper()
	for range 10 {
		d, err := rolelease.DecideDisposal(stageReadLease(t, b), activation, stageReads(t, b, mailbox.Stored()...))
		if err != nil || d.Write == nil && len(d.Copies) == 0 {
			return err
		}
		for _, c := range d.Copies {
			if err := mailbox.Delete(c.Sequence); err != nil {
				return err
			}
		}
		if d.Write != nil {
			if _, err := b.Apply(t.Context(), *d.Write); err != nil {
				return err
			}
		}
	}
	return errors.New("the disposal reached no end in 10 steps")
}

func passPlans(t *testing.T) (*leasetest.Bucket, *leasetest.Mailbox, []rolelease.PlannedImport, error) {
	t.Helper()
	b, mailbox := leasetest.NewBucket(rolelease.LeaseBucket, nil), leasetest.NewMailbox("mailboxes", recOtherStream, nil)
	stageLease(t, b, false)
	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{
		Generation: s3Gen, ActivationID: recActivation, Lease: stageReadLease(t, b), Records: stageReads(t, b).Listing,
		Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0)), otherCandidate(recAt(time.Hour))},
	})
	return b, mailbox, plans, err
}

func TestAnImportedCopyIsStoredOncePerActivation(t *testing.T) {
	rows := []recRow[importDriver]{
		{"the-same-message-for-a-third-move", func(driver importDriver) error {
			ctx, third := context.Background(), actID(9)
			b, mailbox, _, _, first := stageWorld(t)
			if err := errors.Join(putQuiesced(b, recOtherMove), disposeAll(t, b, mailbox, recOtherMove)); err != nil {
				return err
			}
			if len(mailbox.Stored()) != 0 {
				return fmt.Errorf("the second move's disposal left %d copies", len(mailbox.Stored()))
			}
			if err := putQuiesced(b, third); err != nil {
				return err
			}
			_, entry, copy, err := stageImportUnder(ctx, b, mailbox, stageReadLease(t, b), third, driver.copyID(recActivation, third), stageCandidate(recAt(0)), lifeAsIs)
			if err != nil {
				return fmt.Errorf("the third move's import: %w", err)
			}
			committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
				Lease: stageReadLease(t, b), ActivationID: third, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()),
				Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stageReads(t, b, mailbox.Stored()...), Drain: drainRead(b, s3Gen, recRole, third, nil),
			})
			if err != nil {
				return fmt.Errorf("the third move's commit: %w", err)
			}
			if _, err := b.Apply(ctx, committed.Batch); err != nil {
				return err
			}
			lease, record := stageReadLease(t, b), stageRecord(t, b, entry.Key)
			return s2Expect(len(mailbox.Stored()) == 1 && copy.Sequence > first.Sequence && lease.Commits(third) && rolelease.ImportRecordEffective(lease, record) && record.Copy.Sequence == copy.Sequence,
				"the third move left %d copies, its own at %d, and the record %+v; want one copy after %d that its lease commits", len(mailbox.Stored()), copy.Sequence, record, first.Sequence)
		}},
		{"a-late-helper-of-an-aborted-move", func(driver importDriver) error {
			ctx := context.Background()
			b, mailbox := leasetest.NewBucket(rolelease.LeaseBucket, nil), leasetest.NewMailbox("mailboxes", recOtherStream, nil)
			stageLease(t, b, false)
			plan := func() (rolelease.PlannedImport, error) {
				plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{
					Generation: s3Gen, ActivationID: recActivation, Lease: stageReadLease(t, b), Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0))}, Records: stageReads(t, b).Listing, Copies: mailbox.Stored(),
				})
				if err != nil {
					return rolelease.PlannedImport{}, err
				}
				return plans[0], nil
			}
			late, err := plan()
			if err != nil {
				return err
			}
			if err := putQuiesced(b, recOtherMove); err != nil {
				return err
			}
			_, _, copy, err := StageImport(ctx, b, mailbox, stageReadLease(t, b), recOtherMove, stageCandidate(recAt(0)))
			if err != nil {
				return err
			}
			publish, err := late.Copy(recOtherStream)
			if err != nil {
				return err
			}
			if _, err := mailbox.Publish(ctx, publish); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("the aborted move's copy after the next move's store answers %v, want a failed condition", err)
			}
			next, refused := driver.refused(late, copy.Sequence, plan)
			if next != nil {
				if publish, err = next.Copy(recOtherStream); err != nil {
					return err
				}
				if _, err := mailbox.Publish(ctx, publish); err != nil {
					return err
				}
			}
			return errors.Join(
				s2Expect(next == nil && errors.Is(refused, rolelease.ErrActivationMismatch), "the helper of the aborted move plans again with %+v, %v; want its import ended", next, refused),
				s2Expect(len(mailbox.Stored()) == 1, "after the refused copy the mailbox holds %d copies of the message, want one", len(mailbox.Stored())))
		}},
		{"a-refused-helper-of-a-standing-move", func(driver importDriver) error {
			ctx := context.Background()
			b, mailbox, plans, err := passPlans(t)
			if err != nil {
				return err
			}
			first, err := plans[1].Copy(recOtherStream)
			if err != nil {
				return err
			}
			stored, err := mailbox.Publish(ctx, first)
			if err != nil {
				return err
			}
			second, err := plans[0].Copy(recOtherStream)
			if err != nil {
				return err
			}
			if _, err := mailbox.Publish(ctx, second); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("the copy of a second helper over the same mailbox read answers %v, want a failed condition", err)
			}
			next, err := driver.refused(plans[0], stored.Sequence, func() (rolelease.PlannedImport, error) {
				again, err := rolelease.PlanImports(rolelease.ImportPlanInput{
					Generation: s3Gen, ActivationID: recActivation, Lease: stageReadLease(t, b), Records: stageReads(t, b).Listing,
					Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0))}, Copies: mailbox.Stored(),
				})
				if err != nil {
					return rolelease.PlannedImport{}, err
				}
				return again[0], nil
			})
			if err != nil || next == nil {
				return fmt.Errorf("the helper of a move that stands plans again with %+v, %v; want a new plan", next, err)
			}
			publish, err := next.Copy(recOtherStream)
			if err != nil {
				return err
			}
			_, err = mailbox.Publish(ctx, publish)
			return errors.Join(err, s2Expect(len(mailbox.Stored()) == 2, "the two helpers stored %d copies of two messages", len(mailbox.Stored())))
		}},
		{"one-mailbox-read-for-a-whole-pass", func(driver importDriver) error {
			ctx := context.Background()
			b, mailbox, plans, err := passPlans(t)
			if err != nil {
				return err
			}
			var copies []rolelease.MailboxCopy
			for i, plan := range plans {
				publish, err := plan.Copy(recOtherStream)
				if err != nil {
					return err
				}
				answer, err := mailbox.Publish(ctx, publish)
				if err != nil {
					return fmt.Errorf("copy %d of a pass over one mailbox read: %w", i+1, err)
				}
				stored, err := mailbox.Get(ctx, answer.Sequence)
				if err != nil {
					return err
				}
				copies = append(copies, stored)
				d, err := rolelease.DecideImport(s3Gen, plan.Candidate.Evidence, rolelease.StoredCopy{StreamID: recOtherStream, Sequence: stored.Sequence, StoredAt: stored.StoredAt})
				if err != nil {
					return err
				}
				batch, err := d.Batch(rolelease.ImportBatchInput{Lease: stageReadLease(t, b), ActivationID: recActivation, Key: plan.Key, Record: plan.Candidate.Send, Reads: rolelease.ImportStageRead{
					Read: true, Listing: stageReads(t, b).Listing, Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: answer.Sequence}, Copies: copies,
				}})
				if err != nil {
					return fmt.Errorf("the stage of copy %d of the pass: %w", i+1, err)
				}
				if _, err := b.Apply(ctx, batch); err != nil {
					return err
				}
				for n := i + 1; n < len(plans); n++ {
					if plans[n], err = driver.after(plans[n], publish, answer); err != nil {
						return err
					}
				}
			}
			return s2Expect(len(plans) == 2 && len(mailbox.Stored()) == 2, "the pass planned %d imports and stored %d copies, want two of each", len(plans), len(mailbox.Stored()))
		}},
		{"a-duplicate-ends-the-pass", func(driver importDriver) error {
			ctx := context.Background()
			_, mailbox, plans, err := passPlans(t)
			if err != nil {
				return err
			}
			publish, err := plans[0].Copy(recOtherStream)
			if err != nil {
				return err
			}
			if _, err := mailbox.Publish(ctx, publish); err != nil {
				return err
			}
			answer, err := mailbox.Publish(ctx, publish)
			if err != nil || !answer.Duplicate {
				return fmt.Errorf("the repeated copy answers %+v, %v; want a duplicate", answer, err)
			}
			_, err = driver.after(plans[1], publish, answer)
			return s2Expect(errors.Is(err, rolelease.ErrReadBehind), "a pass goes on after a duplicate with %v, want ErrReadBehind", err)
		}},
	}
	shared, patched := realImportDriver(), realImportDriver()
	shared.copyID = func(first, _ string) string { return first }
	patched.refused = func(late rolelease.PlannedImport, last uint64, _ func() (rolelease.PlannedImport, error)) (*rolelease.PlannedImport, error) {
		late.Predecessor = last
		return &late, nil
	}
	ended := realImportDriver()
	ended.refused = func(rolelease.PlannedImport, uint64, func() (rolelease.PlannedImport, error)) (*rolelease.PlannedImport, error) {
		return nil, rolelease.ErrActivationMismatch
	}
	unchained, counted := realImportDriver(), realImportDriver()
	unchained.after = func(plan rolelease.PlannedImport, _ rolelease.Publish, _ rolelease.Published) (rolelease.PlannedImport, error) {
		return plan, nil
	}
	counted.after = func(plan rolelease.PlannedImport, copy rolelease.Publish, answer rolelease.Published) (rolelease.PlannedImport, error) {
		answer.Duplicate = false
		return plan.After(copy, answer)
	}
	recRunRows(t, realImportDriver(), rows, []recFault[importDriver]{
		{"one-id-for-every-activation", "the-same-message-for-a-third-move", shared},
		{"replace-the-predecessor-alone", "a-late-helper-of-an-aborted-move", patched},
		{"end-an-import-whose-activation-stands", "a-refused-helper-of-a-standing-move", ended},
		{"keep-the-predecessor-of-the-read", "one-mailbox-read-for-a-whole-pass", unchained},
		{"take-a-duplicate-for-a-store", "a-duplicate-ends-the-pass", counted},
	})
}
