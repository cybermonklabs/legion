package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type stageDisposal func(rolelease.RoleRecord, string, rolelease.ImportStageRead) (rolelease.StageDisposal, error)

func (decide stageDisposal) claimed(t *testing.T, b *leasetest.Bucket, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
	t.Helper()
	claim, err := decide(stageReadLease(t, b), activation, read)
	if err != nil || claim.Write == nil {
		return claim, err
	}
	if len(claim.Copies) != 0 {
		return claim, fmt.Errorf("the disposal names the copies %+v before its claim of them is stored", claim.Copies)
	}
	if _, err := b.Apply(context.Background(), *claim.Write); err != nil {
		return claim, err
	}
	read.Listing = stageReads(t, b).Listing
	return decide(stageReadLease(t, b), activation, read)
}

func unclaimedDisposal(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
	disposal, err := rolelease.DecideDisposal(lease, activation, read)
	if err != nil || disposal.Write == nil || len(read.Copies) == 0 {
		return disposal, err
	}
	copy := read.Copies[0]
	return rolelease.StageDisposal{Copies: []rolelease.StoredCopy{{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt}}}, nil
}

func putQuiesced(b *leasetest.Bucket, activation string) error {
	lease := rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: quiesced(activation, rolelease.MoverFirstUse, recAt(rolelease.ActivationWindow), drainEvidence())}
	key, err := lease.Key()
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeLease(lease)
	b.Put(key, value)
	putClosedHead(b, s3Gen, recRole, activation)
	return err
}

func TestADisposalsLateDeleteRemovesNothingThatAMoveTook(t *testing.T) {
	rows := []recRow[stageDisposal]{{"a-paused-helper", func(decide stageDisposal) error {
		b, mailbox, _, _, copy := stageWorld(t)
		if err := putQuiesced(b, recOtherMove); err != nil {
			return err
		}
		disposal, err := decide.claimed(t, b, recOtherMove, stageReads(t, b, mailbox.Stored()...))
		if err != nil || len(disposal.Copies) != 1 || disposal.Copies[0].Sequence != copy.Sequence {
			return fmt.Errorf("the disposal names %+v, %v; want the aborted move's copy at %d", disposal.Copies, err, copy.Sequence)
		}
		next := actID(9)
		if err := putQuiesced(b, next); err != nil {
			return err
		}
		mailbox.DuplicateOnce(copy.Sequence)
		_, _, taken, err := StageImport(context.Background(), b, mailbox, stageReadLease(t, b), next, stageCandidate(recAt(0)))
		if err != nil && !errors.Is(err, rolelease.ErrAdmissionReuse) {
			return err
		}
		took := err == nil
		if err := mailbox.Delete(disposal.Copies[0].Sequence); err != nil {
			return err
		}
		if took && taken.Sequence == copy.Sequence {
			return fmt.Errorf("the next move took the copy at %d, and the paused helper then deleted it", copy.Sequence)
		}
		for range 5 {
			left, err := decide.claimed(t, b, next, stageReads(t, b, mailbox.Stored()...))
			if err != nil {
				return err
			}
			if left.Write == nil && len(left.Copies) == 0 {
				break
			}
			if left.Write != nil {
				if _, err := b.Apply(context.Background(), *left.Write); err != nil {
					return err
				}
			}
		}
		_, _, fresh, err := StageImport(context.Background(), b, mailbox, stageReadLease(t, b), next, stageCandidate(recAt(0)))
		return errors.Join(err, s2Expect(fresh.Sequence > copy.Sequence, "the next move's import stands at %d, want a copy of its own after %d", fresh.Sequence, copy.Sequence))
	}}, {"an-older-mailbox-read-keeps-the-claim", func(decide stageDisposal) error {
		b, mailbox, _, _, copy := stageWorld(t)
		if err := putQuiesced(b, recOtherMove); err != nil {
			return err
		}
		stale := stageReads(t, b)
		stale.Mailbox = rolelease.StreamPosition{StreamID: copy.StreamID, Sequence: copy.Sequence - 1}
		current := stageReads(t, b, mailbox.Stored()...)
		current.Mailbox = rolelease.StreamPosition{StreamID: copy.StreamID, Sequence: copy.Sequence}
		claim, err := decide.claimed(t, b, recOtherMove, current)
		if err != nil || len(claim.Copies) != 1 {
			return fmt.Errorf("the disposal before the stale read decides %+v, %v; want the claimed copy", claim, err)
		}
		stale.Listing = stageReads(t, b).Listing
		cleanup, err := decide(stageReadLease(t, b), recOtherMove, stale)
		return s2Expect(errors.Is(err, rolelease.ErrReadBehind), "a disposal over a mailbox read from before the claimed copy at %d decides %+v, %v; want ErrReadBehind and the claim kept", copy.Sequence, cleanup, err)
	}}}
	recRunRows(t, stageDisposal(rolelease.DecideDisposal), rows, []recFault[stageDisposal]{
		{"delete-a-copy-without-its-claim", "a-paused-helper", unclaimedDisposal},
		{"give-up-a-claim-on-an-older-mailbox-read", "an-older-mailbox-read-keeps-the-claim", func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
			if read.Mailbox.Sequence < 1 {
				read.Mailbox.Sequence = 100
			}
			return rolelease.DecideDisposal(lease, activation, read)
		}},
	})
}

func ownEndedStage(t *testing.T, decide stageDisposal, proved, debt bool) error {
	t.Helper()
	b, mailbox, d, entry, _ := stageWorld(t)
	send := stageRecord(t, b, entry.Key)
	send.StageDebt = debt
	b.Put(entry.Key, encodeSend(t, entry.Key, send))
	candidate := stageCandidate(recAt(0))
	candidate.Evidence.Occurrences = slices.Clone(candidate.Evidence.Occurrences)
	for n, o := range candidate.Evidence.Occurrences {
		if o.Kind == rolelease.OccurrenceForward {
			candidate.Evidence.Occurrences[n].Left = rolelease.ImportWithdrawn
		} else {
			candidate.Evidence.Occurrences[n].Left, candidate.Evidence.Occurrences[n].EndSequence = rolelease.ImportEnded, 200
		}
	}
	reads := func() rolelease.ImportStageRead {
		read := stageReads(t, b, mailbox.Stored()...)
		read.Proved, read.Lanes, read.Fence = proved, []rolelease.ImportCandidate{candidate}, stageFence(recActivation)
		read.Fence.Messages = nil
		return read
	}
	if _, err := rolelease.ImportCommitOps(stageReadLease(t, b), recActivation, reads()); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
		return fmt.Errorf("a commit beside the stage of a message that the old path ended answers %v, want ErrIncompleteEvidence", err)
	}
	for step := 0; ; step++ {
		next, err := decide(stageReadLease(t, b), recActivation, reads())
		if err != nil {
			return err
		}
		if next.Write == nil && len(next.Copies) == 0 {
			break
		}
		if step == 10 {
			return errors.New("the disposal reached no end in 10 steps")
		}
		for _, c := range next.Copies {
			if err := mailbox.Delete(c.Sequence); err != nil {
				return err
			}
		}
		if next.Write != nil {
			if _, err := b.Apply(t.Context(), *next.Write); err != nil {
				return err
			}
		}
	}
	_, commit := rolelease.ImportCommitOps(stageReadLease(t, b), recActivation, reads())
	group, held := b.Peek(importGroupKey(3, d.Group))
	check := errors.Join(commit,
		s2Expect(len(mailbox.Stored()) == 0, "the disposal left %d copies of a message that the old path ended", len(mailbox.Stored())),
		s2Expect(!held || group.Deleted, "the disposal left the group of a message that the old path ended"))
	left, held := b.Peek(entry.Key)
	if !debt {
		return errors.Join(check, s2Expect(!held || left.Deleted, "the disposal left the stage's record %s", left.Value))
	}
	if !held || left.Deleted {
		return errors.Join(check, errors.New("the disposal deleted a record that owed its report, so a retry would send the ended message again"))
	}
	ended := stageRecord(t, b, entry.Key)
	return errors.Join(check, s2Expect(ended.State == rolelease.SendEnded && ended.StagedBy == "" && ended.Decision != nil && !ended.Decision.Owed && ended.Decision.Origin == rolelease.LossRecovery,
		"the discharged record is %s, staged by %q, with the decision %+v; want it ended as lost with nothing owed", ended.State, ended.StagedBy, ended.Decision))
}

func oneAttempt(entries []rolelease.Entry) []rolelease.Entry {
	entries = slices.Clone(entries)
	for n, e := range entries {
		if info, err := rolelease.ParseKey(e.Key); err != nil || e.Deleted || info.Kind != rolelease.KindImportGroup {
			continue
		}
		group, err := rolelease.DecodeImportGroup(e.Key, e.Value)
		if err == nil {
			group.Occurrences = group.Occurrences[:1]
			entries[n].Value, err = rolelease.EncodeImportGroup(e.Key, group)
		}
		if err != nil {
			panic(fmt.Sprintf("a fault's group does not encode: %v", err))
		}
	}
	return entries
}

func ownHalfEndedStage(t *testing.T, decide stageDisposal, proved, debt bool) error {
	t.Helper()
	b, mailbox, d, entry, _ := stageWorld(t)
	send := stageRecord(t, b, entry.Key)
	send.StageDebt = debt
	b.Put(entry.Key, encodeSend(t, entry.Key, send))
	held, _ := b.Peek(d.GroupKey)
	group, err := rolelease.DecodeImportGroup(d.GroupKey, held.Value)
	if err != nil {
		return err
	}
	later := group.Occurrences[0]
	later.Kind, later.Sequence, later.StoredAt = rolelease.OccurrenceTakeover, 30, recAt(20*time.Hour)
	group.Occurrences = append(slices.Clone(group.Occurrences), later)
	value, err := rolelease.EncodeImportGroup(d.GroupKey, group)
	if err != nil {
		return err
	}
	b.Put(d.GroupKey, value)
	candidate := stageCandidate(recAt(0))
	candidate.Evidence.Occurrences = slices.Clone(candidate.Evidence.Occurrences[:1])
	candidate.Evidence.Occurrences[0].Left, candidate.Evidence.Occurrences[0].EndSequence = rolelease.ImportEnded, 200
	read := stageReads(t, b, mailbox.Stored()...)
	read.Proved, read.Lanes, read.Fence = proved, []rolelease.ImportCandidate{candidate}, stageFence(recActivation)
	read.Fence.Messages = nil
	next, err := decide(stageReadLease(t, b), recActivation, read)
	if err != nil {
		return err
	}
	_, commit := rolelease.ImportCommitOps(stageReadLease(t, b), recActivation, read)
	return errors.Join(commit, s2Expect(next.Write == nil && len(next.Copies) == 0,
		"the old path ended one attempt, and the other is gone with no end: the disposal decides %+v, want the stage kept", next))
}

func TestImportDisposalUsesExactEndedEvidenceAndCommitOrder(t *testing.T) {
	real := stageDisposal(rolelease.DecideDisposal)
	keepAll := stageDisposal(func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
		if read.Proved {
			return rolelease.StageDisposal{}, nil
		}
		return rolelease.DecideDisposal(lease, activation, read)
	})
	dropMarks := stageDisposal(func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
		read.Fence.Messages = nil
		return rolelease.DecideDisposal(lease, activation, read)
	})
	rows := []recRow[stageDisposal]{}
	for _, row := range []struct {
		name string
		mark bool
		want int
	}{{"aborted-ended-wrapper-is-deleted", false, 1}, {"committed-later-attempt-survives", true, 0}} {
		rows = append(rows, recRow[stageDisposal]{row.name, func(decide stageDisposal) error {
			b, _, _, _, copy := stageWorld(t)
			listing := stageReads(t, b).Listing
			var ops []rolelease.KeyOp
			for _, e := range listing.Entries {
				info, err := rolelease.ParseKey(e.Key)
				if err != nil {
					return err
				}
				if info.Kind != rolelease.KindLease {
					ops = append(ops, rolelease.DeleteOp(e.Key, e.Revision))
				}
			}
			if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, ops...)); err != nil {
				return err
			}
			lease := stageReadLease(t, b)
			candidate := stageCandidate(recAt(0))
			candidate.Evidence.Occurrences = candidate.Evidence.Occurrences[:1]
			candidate.Evidence.Occurrences[0].Left, candidate.Evidence.Occurrences[0].EndSequence = rolelease.ImportEnded, 100
			read := stageReads(t, b, copy)
			read.Proved, read.Lanes = true, []rolelease.ImportCandidate{candidate}
			read.Fence = stageFence(recOtherMove)
			if !row.mark {
				read.Fence.Messages = nil
			}
			got, err := decide.claimed(t, b, recActivation, read)
			if err != nil {
				return err
			}
			lease = stageReadLease(t, b)
			read.Listing = stageReads(t, b).Listing
			if len(got.Copies) != row.want {
				return fmt.Errorf("proved wrapper at %d: %d deletions, want %d", copy.Sequence, len(got.Copies), row.want)
			}
			if !row.mark {
				_, err := rolelease.ImportCommitOps(lease, recActivation, read)
				if !errors.Is(err, rolelease.ErrIncompleteEvidence) {
					return fmt.Errorf("commit without disposal accepted ended wrapper: %v", err)
				}
			} else {
				read.Lanes = nil
				read.Copies = []rolelease.MailboxCopy{copy}
				got, err = decide(lease, recActivation, read)
				if err != nil || len(got.Copies) != 0 || got.Write != nil {
					return fmt.Errorf("merely absent original deletes canonical wrapper: %+v, %v", got, err)
				}
			}
			return nil
		}})
	}
	rows = append(rows, recRow[stageDisposal]{"own-stage-of-an-ended-original", func(decide stageDisposal) error {
		var errs []error
		for _, proved := range []bool{false, true} {
			for _, debt := range []bool{false, true} {
				if err := ownEndedStage(t, decide, proved, debt); err != nil {
					errs = append(errs, fmt.Errorf("the role is proved to have had a lease %t, the stage owes its report %t: %w", proved, debt, err))
				}
			}
		}
		return errors.Join(errs...)
	}})
	keepOwn := stageDisposal(func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
		read.Lanes = nil
		return rolelease.DecideDisposal(lease, activation, read)
	})
	rows = append(rows, recRow[stageDisposal]{"own-stage-with-one-of-two-attempts-ended", func(decide stageDisposal) error {
		var errs []error
		for _, proved := range []bool{false, true} {
			for _, debt := range []bool{false, true} {
				if err := ownHalfEndedStage(t, decide, proved, debt); err != nil {
					errs = append(errs, fmt.Errorf("the role is proved to have had a lease %t, the stage owes its report %t: %w", proved, debt, err))
				}
			}
		}
		return errors.Join(errs...)
	}})
	oneEnd := stageDisposal(func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
		read.Listing.Entries = oneAttempt(read.Listing.Entries)
		return rolelease.DecideDisposal(lease, activation, read)
	})
	recRunRows(t, real, rows, []recFault[stageDisposal]{
		{"one-end-is-enough", "own-stage-with-one-of-two-attempts-ended", oneEnd},
		{"commit-an-own-stage-after-its-end-notice", "own-stage-of-an-ended-original", keepOwn},
		{"keep-every-proved-wrapper", "aborted-ended-wrapper-is-deleted", keepAll},
		{"delete-without-reading-commit-mark", "committed-later-attempt-survives", dropMarks},
	})
}

func TestImportDisposalPreservesDebtAndEligibleSuccessor(t *testing.T) {
	recBubble(t, "debt-survives-copy-first-disposal", func(t *testing.T) {
		b, mailbox, d, entry, copy := stageWorld(t)
		send := stageRecord(t, b, entry.Key)
		send.StageDebt, send.StagedBy = true, recOtherMove
		b.Put(entry.Key, encodeSend(t, entry.Key, send))
		group := d.Group
		group.StagedBy = recOtherMove
		value, err := rolelease.EncodeImportGroup(d.GroupKey, group)
		if err != nil {
			t.Fatal(err)
		}
		b.Put(d.GroupKey, value)
		read := stageReads(t, b, mailbox.Stored()...)
		read.Lanes = []rolelease.ImportCandidate{stageCandidate(recAt(0))}
		lease := stageReadLease(t, b)
		kept, err := rolelease.DecideDisposal(lease, recActivation, read)
		if err != nil || kept.Write != nil || len(kept.Copies) != 0 {
			t.Fatalf("eligible source target discarded before restaging: %+v, %v", kept, err)
		}
		read.Lanes = nil
		first, err := stageDisposal(rolelease.DecideDisposal).claimed(t, b, recActivation, read)
		if err != nil || first.Write != nil || len(first.Copies) != 1 {
			t.Fatalf("copy-first disposal: %+v, %v", first, err)
		}
		if err := mailbox.Delete(copy.Sequence); err != nil {
			t.Fatal(err)
		}
		second, err := rolelease.DecideDisposal(stageReadLease(t, b), recActivation, stageReads(t, b))
		if err != nil {
			t.Fatal(err)
		}
		if second.Write != nil {
			if _, err := b.Apply(context.Background(), *second.Write); err != nil {
				t.Fatal(err)
			}
		}
		if got := stageRecord(t, b, entry.Key); !got.StageDebt || got.Decision != nil {
			t.Fatalf("disposal cancelled provisional debt: %+v", got)
		}
		if e, ok := b.Peek(d.GroupKey); !ok || e.Deleted {
			t.Fatal("disposal deleted debt's original association group")
		}
	})
}

func TestImportCleanupWatermarkUsesMissingPredecessorOnly(t *testing.T) {
	recBubble(t, "missing-predecessor-not-progress", func(t *testing.T) {
		b, mailbox, _, _, first := stageWorld(t)
		second := stageCandidate(recAt(time.Hour))
		second.SenderKey, second.Send.PublicationID, second.Evidence.EventID = "dk-43", "dk-43", "dispatch-43"
		for i := range second.Evidence.Occurrences {
			second.Evidence.Occurrences[i].Fields.SourceEventID = "43"
			second.Evidence.Occurrences[i].Sequence += 20
		}
		mailbox.NextStoredAt(recAt(3 * time.Hour))
		_, _, copy, err := StageImport(context.Background(), b, mailbox, stageReadLease(t, b), recActivation, second)
		if err != nil {
			t.Fatal(err)
		}
		if err := mailbox.Delete(first.Sequence); err != nil {
			t.Fatal(err)
		}
		read := stageReads(t, b, mailbox.Stored()...)
		if _, err := rolelease.ImportSweepWatermark(read); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
			t.Fatalf("unread predecessor treated as absent: %v", err)
		}
		read.Sequences = []rolelease.SequenceRead{{StreamID: copy.StreamID, Sequence: first.Sequence, Empty: true}}
		mark, err := rolelease.ImportSweepWatermark(read)
		if err != nil || mark.Sequence != first.Sequence || mark.StreamID != copy.StreamID {
			t.Fatalf("watermark %+v, %v", mark, err)
		}
		if got := stageReadLease(t, b); got.Authority() != nil {
			t.Fatalf("watermark granted authority: %+v", got)
		}
	})
}
