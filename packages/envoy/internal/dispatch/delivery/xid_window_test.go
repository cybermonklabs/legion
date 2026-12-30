//go:build !race && testhooks

package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowDeployedEventRecorded(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	tracer := xidwindowtest.NewXidTracer()
	traced := storetest.Traced(t, pool, tracer, nil)
	settings := seedDeliverySettings(t, ctx, traced)
	seedDeployedIssues(t, ctx, traced)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, traced, "acme/widgets", 601, merged, deployedIssue)
	seedDeployRun(t, ctx, traced, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, traced, "acme/widgets", settings.Production())
	broker := events.NewBroker()

	var written int
	report := tracer.Measure(t, traced, func() {
		var err error
		written, err = RecordDeployedEvents(xidwindowtest.MarkXid(ctx), traced, settings, broker)
		if err != nil {
			t.Errorf("RecordDeployedEvents: %v", err)
		}
	})
	if written != 1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the pass wrote %d issue.deployed events, want 1", written)
	}
	requireDeployedEvent(t, ctx, traced, deployedIssue, "acme/widgets", 601, 910, "2024-01-01T02:10:00Z")
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(3,
		"the batch appending issue.deployed, the pull request's marking update and the COMMIT ending them"))
}

// If this test fails because it is brittle, delete it.
//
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

	moved := xidHeadWithCommitKeys(attributedHeadRow(176, &reached, sourceBranch))

	report := tracer.Measure(t, traced, func() {
		if err := UpsertPullRequestHead(xidwindowtest.MarkXid(ctx), traced, broker, moved); err != nil {
			t.Errorf("move the head to %s: %v", reached, err)
		}
	})
	if moved := attributionEvents(t, ctx, traced, reached); len(moved) != 1 || moved[0].Payload.From == nil || *moved[0].Payload.From != left {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %s carries %+v, want the one move the measured write recorded", reached, moved)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(7,
		"the row's locked read of the issue it held, the row's upsert, the write of the row's commit keys, "+
			"the lock of both issues' owners, "+
			"one batch appending both issue.pull_request_attribution_changed events and unparking the owed link read, "+
			"the write of the delivery row's issue, and the COMMIT"))
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowDeliveredAttributionMove(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	tracer := xidwindowtest.NewXidTracer()
	traced := storetest.Traced(t, pool, tracer, nil)
	left := seedHeadIssue(t, ctx, traced, 78)
	reached := seedHeadIssue(t, ctx, traced, 79)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, traced, broker, attributedHeadRow(178, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}
	moved := xidHeadWithCommitKeys(attributedHeadRow(178, &reached, sourceBranch))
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
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(12,
		"the delivery's claim, the row's advisory lock, the read finding no hold, "+
			"the read of the row's stored spelling, the row's locked read of the issue it held, the row's upsert, "+
			"the write of the row's commit keys, the attribution's claim, the lock of both issues' owners, "+
			"one batch appending both issue.pull_request_attribution_changed events and unparking the owed link read, "+
			"the write of the delivery row's issue, and the COMMIT"))
}

// If this test fails because it is brittle, delete it.
//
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
	moved := xidHeadWithCommitKeys(attributedHeadRow(178, &reached, sourceBranch))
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
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(13,
		"the delivery's claim, the row's advisory lock, the read of the commit's holds, their delete, "+
			"the read of the row's stored spelling, the row's locked read of the issue it held, the row's upsert, "+
			"the write of the row's commit keys, the attribution's claim, the lock of both issues' owners, "+
			"one batch appending both issue.pull_request_attribution_changed events and unparking the owed link read, "+
			"the write of the delivery row's issue, and the COMMIT"))
}

func xidHeadWithCommitKeys(head PullRequestHead) PullRequestHead {
	head.commitKeys = &headCommitKeys{
		head: head.HeadSHA, base: head.BaseRef,
		commitKeys: commitKeys{mentions: []string{}, trailers: []string{}},
	}
	return withReadInputs(head)
}
