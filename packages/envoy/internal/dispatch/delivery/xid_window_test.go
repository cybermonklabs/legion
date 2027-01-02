//go:build !race && testhooks

package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowAttributionMoveRecorded(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	tracer := xidwindowtest.NewXidTracer()
	traced := storetest.Traced(t, pool, tracer, nil)
	left := seedHeadIssue(t, ctx, traced, 76)
	reached := seedHeadIssue(t, ctx, traced, 77)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, traced, broker, attributedHeadRow(176, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}

	report := tracer.Measure(t, traced, func() {
		if err := UpsertPullRequestHead(xidwindowtest.MarkXid(ctx), traced, broker, attributedHeadRow(176, &reached, sourceBranch)); err != nil {
			t.Errorf("move the head to %s: %v", reached, err)
		}
	})
	if moved := attributionEvents(t, ctx, traced, reached); len(moved) != 1 || moved[0].Payload.From == nil || *moved[0].Payload.From != left {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %s carries %+v, want the one move the measured write recorded", reached, moved)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(6,
		"the row's locked read of the issue it held, the locks on the keys and addresses by which its item is settled, the row's upsert, "+
			"the write phase's two parts: the write of the row's read inputs, "+
			"split before the owner retake is prepared, then one batch appending both "+
			"issue.pull_request_attribution_changed events and unparking the owed link read, and the COMMIT"))
}

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowDeliveredAttributionMoveEndsAHold(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	tracer := xidwindowtest.NewXidTracer()
	traced := storetest.Traced(t, pool, tracer, nil)
	left := seedHeadIssue(t, ctx, traced, 78)
	reached := seedHeadIssue(t, ctx, traced, 79)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, traced, broker, attributedHeadRow(178, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}
	moved := attributedHeadRow(178, &reached, sourceBranch)
	claimed := time.Now()
	if err := RecordCommitPullAnswered(ctx, traced, moved.Repo, moved.HeadSHA, CommitPullHeldUntil(moved.HeadSHA, claimed), claimed, false); err != nil {
		t.Fatalf("hold the head's commit: %v", err)
	}

	const delivery = "xid-window-delivery"
	report := tracer.Measure(t, traced, func() {
		if err := UpsertPullRequestHead(withDeliveryID(xidwindowtest.MarkXid(ctx), delivery), traced, broker, moved); err != nil {
			t.Errorf("move the head to %s: %v", reached, err)
		}
	})
	if recorded := attributionEvents(t, ctx, traced, reached); len(recorded) != 1 || recorded[0].Payload.From == nil || *recorded[0].Payload.From != left {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %s carries %+v, want the one move the measured write recorded", reached, recorded)
	}
	if applied, err := effectClaimed(withDeliveryID(ctx, delivery), traced, effectPullRequestHead); err != nil || !applied {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the delivery's head effect claimed = %v, %v; want true", applied, err)
	}
	if held, err := AnsweredCommitPulls(ctx, traced, []string{moved.HeadSHA}, claimed); err != nil || len(held) != 0 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the holds of the head's commit after the write = %v, %v; want none", held, err)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(15,
		"the delivery's claim, the repository's shared lock, the row's advisory lock, the lock on GitHub's ids of it, the mark of the row's writer, "+
			"the read of the commit's holds, their delete, "+
			"the read of the row's stored spelling, the try of both issues' owner locks, "+
			"the row's locked read of the issue it held, the locks on the keys and addresses by which its item is settled, the row's upsert, "+
			"the write phase's two parts: the write of the row's read inputs and the attribution's claim, "+
			"split before the owner retake is prepared, then one batch appending both "+
			"issue.pull_request_attribution_changed events and unparking the owed link read, and the COMMIT"))
}
