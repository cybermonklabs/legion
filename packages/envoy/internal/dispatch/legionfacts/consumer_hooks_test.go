//go:build testhooks

package legionfacts

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAPassActsWhileAWriteHoldsTheChangeLog: a pull request's write holds the change log's lock and
// stands at its commit. Each event of another issue moves that issue's row within a second all the
// same: a pass that left its changes waiting for the lock has ended, so the loop takes the next
// event, and once the loop stops the loop of a second process takes the one after. The write's own
// change moves its issue's row once it commits, and each change that waited is in the log once.
func TestAPassActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	process := func(run *consumer) *consumer {
		ctx, stop := context.WithCancel(context.Background())
		mover := delivery.NewChangeMover(ctx, run.database.Pool)
		testcleanup.Add(t, func() {
			stop()
			testwait.Returns(t, "a process's move of the waiting changes to end", mover.Work().Close)
		})
		run.deps.Changes = mover
		return run
	}
	first := process(newConsumer(t, 2))
	first.at = first.at.Add(10 * time.Minute)
	credited, other := first.fixture.Open[0], first.fixture.Open[1]
	merged := first.at.Add(-time.Hour).Truncate(time.Microsecond)
	created := merged.Add(-time.Hour)
	pr := delivery.DeliveryPullRequest{Repo: "acme/widgets", Number: 9001, Title: "feat: held", URL: "https://github.com/acme/widgets/pull/9001",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged}
	if err := delivery.UpsertPullRequest(t.Context(), first.database.Pool, pr); err != nil {
		t.Fatalf("store the pull request: %v", err)
	}
	meter := testwait.StartStallMeter(t)
	eventMoves := func(run *consumer, what, role, payload string, before time.Duration) {
		t.Helper()
		stood := run.rows(t)[other]
		run.writeEvent(t, other, role, "issue.updated", payload, run.at.Add(-before))
		committed := time.Now()
		testwait.Until(t, what+" to move the row of "+other, func() (Row, bool) {
			row := run.rows(t)[other]
			return row, !sameRow(row, stood)
		})
		testwait.OnTimeWithin(t, meter, what, committed, factsActWithin, 0)
	}

	stop := first.startLoop(t)
	if row := first.rows(t)[credited]; row.MergedAt != nil {
		t.Fatalf("%s's row already holds the merge %s, so this test examines nothing", credited, row.MergedAt)
	}
	head, err := delivery.ChangesHead(t.Context(), first.database.Pool)
	if err != nil {
		t.Fatalf("read the change log's head: %v", err)
	}
	write := deliverytest.HoldPullRequestWrite(t, first.database, pr, credited)
	eventMoves(first, "an event while a write holds the change log", "implementer", `{"status":"in_progress"}`, 2*time.Minute)
	eventMoves(first, "the next event, after a pass whose changes wait", "tester", `{"status":"testing"}`, time.Minute)
	deliverytest.AwaitChangeLogTurn(t, first.database)
	stop()

	second := process(startConsumer(first.history, testBuild, first.at.Add(time.Minute)))
	second.startLoop(t)
	eventMoves(second, "an event in a second process, while the first one's move waits", "reviewer", `{"status":"needs_review"}`, time.Second)
	waiting, err := delivery.WaitingChanges(t.Context(), first.database.Pool)
	if err != nil || len(waiting) == 0 {
		t.Fatalf("the changes that wait while the write holds the log = %d, %v; want those of the passes", len(waiting), err)
	}
	if logged, err := delivery.ChangesHead(t.Context(), first.database.Pool); err != nil || logged.Seq != head.Seq {
		t.Fatalf("the change log's head while the write holds it = %d, %v; want %d", logged.Seq, err, head.Seq)
	}

	write.Commit(t)
	testwait.Until(t, "the write that held the log to move the row of "+credited, func() (*time.Time, bool) {
		at := second.rows(t)[credited].MergedAt
		return at, sameTime(at, &merged)
	})
	deliverytest.AwaitNoWaitingChange(t, first.database)
	changes, err := delivery.ChangesSince(t.Context(), first.database.Pool, head.Seq, 1000)
	if err != nil {
		t.Fatalf("read the change log after %d: %v", head.Seq, err)
	}
	got, want := 0, 0
	for _, change := range changes {
		if change.Kind == delivery.ChangeKindIssueFacts && change.Ref == other {
			got++
		}
	}
	for _, change := range waiting {
		if change.Kind == delivery.ChangeKindIssueFacts && change.Ref == other {
			want++
		}
	}
	if got != want || want == 0 {
		t.Errorf("the change log gained %d changes of %s's facts, want the %d that waited, once each", got, other, want)
	}
}
