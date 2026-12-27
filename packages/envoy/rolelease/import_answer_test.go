package rolelease_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func TestStagedImportIsInvisibleUntilMatchingPendingCommit(t *testing.T) {
	recBubble(t, "lookup-before-and-after-commit", func(t *testing.T) {
		b, mailbox, d, entry, _ := stageWorld(t)
		send := rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch", Projects: []string{recProject}}}, PublicationID: importBase().PublicationID, At: recAt(0)}
		lookup, err := rolelease.LookUpSend(context.Background(), b, stageReadLease(t, b), send)
		if err != nil || lookup.Step != rolelease.LookupNew {
			t.Fatalf("uncommitted lookup: %+v, %v", lookup, err)
		}
		retry, err := rolelease.AnswerSendRetry(entry.Key, entry, rolelease.SendRetry{Projects: []string{recProject}}, recAt(0))
		if err != nil || retry.Step != rolelease.RetryAnswer || retry.Answer.Outcome != rolelease.OutcomeUnavailable {
			t.Fatalf("direct staged retry: %+v, %v", retry, err)
		}
		join := rolelease.KeepAgainSend{Caller: rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, Role: recRole, Source: d.Group.Source, EventID: d.Group.EventID, SourceEventID: d.Group.SourceEventID, IssuedAt: d.Group.IssuedAt, Payload: d.Group.Payload, Summary: d.Group.Summary, DedupeKey: importDedupe}
		group := d.Group
		group.StagedBy = recActivation
		if got := rolelease.DecideKeepAgainJoin(join, rolelease.GroupRead{Group: &group}); got.Case != rolelease.JoinNoGroup {
			t.Fatalf("uncommitted keep-again join: %+v", got)
		}
		lease := stageCommit(t, b, mailbox)
		lookup, err = rolelease.LookUpSend(context.Background(), b, lease, send)
		if err != nil || lookup.Step != rolelease.LookupImported {
			t.Fatalf("matching commit lookup before finalize: %+v, %v", lookup, err)
		}
		if got := rolelease.DecideKeepAgainJoin(join, rolelease.GroupRead{Group: &group, Lease: lease}); got.Case != rolelease.JoinBound {
			t.Fatalf("committed keep-again join: %+v", got)
		}
		group.StagedBy = recOtherMove
		if got := rolelease.DecideKeepAgainJoin(join, rolelease.GroupRead{Group: &group, Lease: lease}); got.Case != rolelease.JoinNoGroup {
			t.Fatalf("another stage acquired authority: %+v", got)
		}
	})
}

func TestNoProjectAnswerIsVisibleWithoutScopeButKeepsOwnership(t *testing.T) {
	recBubble(t, "own-and-imported-no-project", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		r := storedSend()
		r.Project, r.AnsweredAt = "_", recAt(0)
		key := recKey(3, r)
		b.Put(key, encodeSend(t, key, r))
		send := rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: r.Caller.Kind, Identity: r.Caller.Identity, Session: r.Caller.Session}}, PublicationID: r.PublicationID, StatedSender: r.StatedSender, At: recAt(0)}
		unleased := rolelease.RoleRecord{Key: s3LeaseKey(3, recRole), State: rolelease.RecordAbsent}
		found, err := rolelease.LookUpSend(context.Background(), b, unleased, send)
		if err != nil || found.Step != rolelease.LookupOwn {
			t.Fatalf("NoProject own lookup with no scope: %+v, %v", found, err)
		}
		retry, err := rolelease.AnswerSendRetry(key, found.Read, rolelease.SendRetry{}, recAt(time.Hour))
		if err != nil || retry.Answer.Outcome != rolelease.OutcomeStored {
			t.Fatalf("NoProject retry with no scope: %+v, %v", retry, err)
		}
		send.Sender.Caller.Identity, send.Sender.Caller.Session = "other", "ses_03other"
		found, err = rolelease.LookUpSend(context.Background(), b, unleased, send)
		if err != nil || found.Step != rolelease.LookupNew {
			t.Fatalf("NoProject granted caller ownership: %+v, %v", found, err)
		}
		r.Project = recProject
		b.Put(key, encodeSend(t, key, r))
		entry, _ := b.Peek(key)
		retry, err = rolelease.AnswerSendRetry(key, entry, rolelease.SendRetry{}, recAt(time.Hour))
		if err != nil || retry.Answer.Reason != string(rolelease.ReasonForbiddenCaller) || retry.Answer.Holder != nil {
			t.Fatalf("out-of-scope outcome leaked: %+v, %v", retry, err)
		}
		r.Caller, r.Anchor, r.Project = nil, &rolelease.ImportAnchor{StreamID: recStream, Sequence: 10, StoredAt: recAt(0)}, "_"
		trusted := rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}}, PublicationID: r.PublicationID, StatedSender: r.StatedSender}
		if step, err := rolelease.DecideImportedLookup(r, trusted); err != nil || step != rolelease.LookupImported {
			t.Fatalf("NoProject imported answer with no scope: %s, %v", step, err)
		}
	})
}

func TestRetirementNeedsOwnMarkEvenWhenAlreadyRetired(t *testing.T) {
	real := retireDecide(func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
		return rolelease.DecideRetirement(r)
	})
	earlyReturn := retireDecide(func(b *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
		if r.Record.Send != nil && r.Record.Send.Retired != nil {
			return nil, nil
		}
		return real(b, r)
	})
	rows := []recRow[retireDecide]{{"repeat-still-checks-own-mark", func(decide retireDecide) error {
		w := newRetirementWorld(t, false)
		if err := w.retire(t, decide, w.request(t)); err != nil {
			return err
		}
		for _, fence := range []rolelease.FenceLog{{}, stageFence(recOtherMove)} {
			r := w.request(t)
			r.Reads.Fence = fence
			if batch, err := decide(w.b, r); err == nil || batch != nil {
				return fmt.Errorf("retired original bypassed own mark: %+v, %v", batch, err)
			}
		}
		return nil
	}}}
	recRunRows(t, real, rows, []recFault[retireDecide]{{"return-idempotent-before-mark-check", "repeat-still-checks-own-mark", earlyReturn}})
}
