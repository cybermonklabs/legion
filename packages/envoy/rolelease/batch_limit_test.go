package rolelease_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func manyStages(t *testing.T, b *leasetest.Bucket, mailbox *leasetest.Mailbox, count int) {
	t.Helper()
	for n := range count {
		candidate := stageCandidate(recAt(0))
		original := candidate.Evidence.Occurrences[0]
		original.Sequence, original.Identities = uint64(1000+n), []string{fmt.Sprintf("%s-%d", importDedupe, n)}
		original.Fields.SourceEventID = fmt.Sprint(n)
		candidate.Evidence.EventID, candidate.Evidence.Occurrences = fmt.Sprintf("dispatch-%d", n), []rolelease.ImportedOccurrence{original}
		candidate.SenderKey = fmt.Sprintf("dk-%d", n)
		alone := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		if _, _, _, err := StageImport(t.Context(), alone, mailbox, stageLease(t, alone, false), recActivation, candidate); err != nil {
			t.Fatalf("stage %d: %v", n, err)
		}
		listing, err := alone.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range listing.Entries {
			if entry.Key != lifeLeaseKey() {
				b.Put(entry.Key, entry.Value)
			}
		}
	}
}

func liveKeys(t *testing.T, b *leasetest.Bucket, kinds ...rolelease.Kind) int {
	t.Helper()
	listing, err := b.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range kinds {
			if info.Kind == kind && !entry.Deleted {
				live++
			}
		}
	}
	return live
}

var stageKinds = []rolelease.Kind{rolelease.KindImportGroup, rolelease.KindImportCoverage, rolelease.KindAdmission, rolelease.KindIndex}

const manyMessages = 350

func TestAMoveOfManyMessagesStaysWithinTheBatchLimit(t *testing.T) {
	recBubble(t, "commit", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		stageLease(t, b, false)
		mailbox := leasetest.NewMailbox("mailboxes", recOtherStream, nil)
		manyStages(t, b, mailbox, manyMessages)
		if keys := liveKeys(t, b, stageKinds...); keys <= rolelease.MaxBatchOps {
			t.Fatalf("the move staged %d keys, which one batch can hold", keys)
		}
		if lease := stageCommit(t, b, mailbox); !lease.Commits(recActivation) {
			t.Fatalf("the lease after the commit is %+v", lease)
		}
	})
	recBubble(t, "disposal", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		stageLease(t, b, false)
		mailbox := leasetest.NewMailbox("mailboxes", recOtherStream, nil)
		manyStages(t, b, mailbox, manyMessages)
		lease := rolelease.Lease{Generation: 3, Role: recRole, Activating: quiesced(recOtherMove, rolelease.MoverFirstUse, recAt(rolelease.ActivationWindow), drainEvidence())}
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			t.Fatal(err)
		}
		b.Put(stageReadLease(t, b).Key, value)
		for range 10 {
			disposal, err := rolelease.DecideDisposal(stageReadLease(t, b), recOtherMove, stageReads(t, b, mailbox.Stored()...))
			if err != nil {
				t.Fatal(err)
			}
			for _, copy := range disposal.Copies {
				if err := mailbox.Delete(copy.Sequence); err != nil {
					t.Fatal(err)
				}
			}
			if disposal.Write != nil {
				if _, err := b.Apply(t.Context(), *disposal.Write); err != nil {
					t.Fatal(err)
				}
			}
			if len(disposal.Copies) == 0 && disposal.Write == nil {
				break
			}
		}
		if keys, copies := liveKeys(t, b, stageKinds...), len(mailbox.Stored()); keys != 0 || copies != 0 {
			t.Fatalf("the disposal of an aborted move ended with %d of its keys and %d copies", keys, copies)
		}
	})
}

func TestADrainOfEveryOperationStaysWithinTheBatchLimit(t *testing.T) {
	recBubble(t, "drain", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		headKey := rolelease.ControlHeadKey(s3Gen, recRole)
		clearing := s3Hex(rolelease.MaxControlOpen)
		put := func(key string, value []byte, err error) uint64 {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			return b.Put(key, value)
		}
		head := rolelease.ControlHead{Closed: recActivation, Open: rolelease.MaxControlOpen, Clearing: clearing}
		value, err := rolelease.EncodeControlHead(headKey, head)
		revision := put(headKey, value, err)
		var remaining []rolelease.LiveOperation
		for n := range rolelease.MaxControlOpen + 1 {
			operation := rolelease.ControlOperation{ID: s3Hex(n), Kind: rolelease.ControlOperationReap, Executor: "executor-1"}
			if n == rolelease.MaxControlOpen {
				operation.Kind, operation.Clears = rolelease.ControlOperationClearingReset, s3Hex(0)
			}
			key := ctlOpKey(operation.ID)
			value, err := rolelease.EncodeControlOperation(key, operation)
			remaining = append(remaining, rolelease.LiveOperation{Key: key, Revision: put(key, value, err), Operation: operation, Ended: true})
		}
		for len(remaining) > 0 {
			batch, err := rolelease.DrainDelete(s3Gen, recRole, head, revision, remaining)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.Apply(t.Context(), batch); err != nil {
				t.Fatal(err)
			}
			entry, _ := b.Peek(headKey)
			if head, err = rolelease.DecodeControlHead(headKey, entry.Value); err != nil {
				t.Fatal(err)
			}
			revision = entry.Revision
			left := remaining[:0]
			for _, op := range remaining {
				if e, _ := b.Peek(op.Key); !e.Deleted {
					left = append(left, op)
				}
			}
			if len(left) == len(remaining) {
				t.Fatal("the drain's batch deleted no key")
			}
			remaining = left
		}
		if head.Open != 0 || head.Clearing != "" {
			t.Fatalf("the drained head is %+v", head)
		}
	})
}
