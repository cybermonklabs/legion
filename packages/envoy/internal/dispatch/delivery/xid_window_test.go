//go:build !race

package delivery

// The delivery timeline's own write transactions under xidwindowtest's xid rig (INFRA-636, plan test
// T1). A timeline pass runs no HTTP route, so the test below runs the pass itself under a marked
// context (xidwindowtest.MarkXid) on a traced pool and judges the transaction it ran exactly as the
// API's xid window tests judge a route's: from the statement that gave the transaction its xid to
// its COMMIT, holding no more statements than the measurement declares (xidwindowtest.XidShape), and
// in a build that judges a window's time, keeping D6's bound on its gaps.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// A production run has shipped a merged pull request, so the pass records its issue's
// issue.deployed and marks the row, each pull request in a transaction of its own
// (recordDeployedEvent). That transaction writes its row inline, so its window holds three
// statements: the batch appending issue.deployed (the issue owner's lock, which this transaction
// already holds, the issue's row and the insert), the row's marking update, and the COMMIT ending
// them. Everything that comes before the first of them holds no transaction id - the shipped rows
// with the run that shipped each of them, read by the pass itself outside any transaction
// (listUnrecordedShipped), and the issue's owner lock, which the append would otherwise be the
// first to take and which is advisory (store.LockOwner).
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

// UpsertPullRequestHead moves a pull request from one issue to another in this test. The
// window opens with the locked read of the old issue, sent as the row's try (headIssueTry),
// followed by the row's upsert. Then the head write tries both issues' owners in lock-key order
// (store.TryOwnerLocks); a try that takes them all needs no events.Broker.LockOwners after it
// (writeHeadAttributionAndLinkRead). It sends one batch that appends
// issue.pull_request_attribution_changed to both issues, unparks the pull request's owed link read
// (unparkLinkedRead) and ends with the bound of the try that follows (store.WriteBatch.QueueTry).
// That try, the write of the head row's issue to the pull request's delivery row
// (followHeadIssue), is the last statement before the COMMIT, which ends the window.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowAttributionMoveRecorded(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	tracer := xidwindowtest.NewXidTracer()
	traced := storetest.Traced(t, pool, tracer, nil)
	left := seedHeadIssue(t, ctx, traced, 76)
	reached := seedHeadIssue(t, ctx, traced, 77)
	broker := events.NewBroker()
	// The row is credited to the issue it leaves first, so the measured write is a move. The
	// database is this test's own clone (deliveryTestPool), so the first write creates the row and
	// records no move on the issue the measured one reaches.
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
		"the row's locked read of the issue it held, the row's upsert, the lock of both issues' owners, "+
			"one batch appending both issue.pull_request_attribution_changed events, unparking the owed link read and setting the next try's bound, "+
			"the write of the delivery row's issue, and the COMMIT"))
}

// The same move delivered through the intake, at a commit a results read holds: the delivery's
// claim (claimEffect) is the transaction's first write and opens the window, so every statement
// after it runs inside the window: the read of the commit's holds (commitPullReadsHeld), and the
// bounds of the head row's try and of the attribution's claim, each a round trip of its own so that
// it is in force when its statement is parsed (store.TryWriteRows, claimEffect). The holds' delete
// is a try sent with the write of the delivery row's issue (store.WriteBatch.QueueTry). The window
// holds the claim, the try of the row's advisory lock, the read of the holds, the read of the row's
// stored spelling, the bound of the row's try, the row's locked read of the issue it held, the
// row's upsert, the bound of the attribution's claim, the claim, the try of both issues' owners, the
// one batch, the tries that delete the holds and write the delivery row's issue, and the COMMIT.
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
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(13,
		"the delivery's claim, the try of the row's advisory lock, the read of the commit's holds, "+
			"the read of the row's stored spelling, the bound of the row's try, the row's locked read of the issue it held, "+
			"the row's upsert, the bound of the attribution's claim, the attribution's claim, the try of both issues' owners, "+
			"one batch appending both issue.pull_request_attribution_changed events, unparking the owed link read and "+
			"setting the next try's bound, the tries that delete the commit's holds and write the delivery row's issue, "+
			"and the COMMIT"))
}
