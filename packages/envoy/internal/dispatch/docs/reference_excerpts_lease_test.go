package docs

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func excerptLeases(t *testing.T, database *store.Store) *store.LeasePool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

func countExcerptLeaseLines(logged, message, lease string) int {
	count := 0
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "lease="+lease) {
			count++
		}
	}
	return count
}

func TestTwoExcerptReconciliationRunnersNeverPassAtOnceAndBothPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	firstLeases, secondLeases := excerptLeases(t, database), excerptLeases(t, second)
	document := createProjectDocument(t, database, "# Document\n\nSee dispatch://CORE-1 here.\n")
	if _, err := database.Pool.Exec(ctx,
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')`, document); err != nil {
		t.Fatalf("index the document's mention: %v", err)
	}
	logs, logger := testLogger(slog.LevelInfo)
	first, other := newExcerptServiceTo(t, database, nil, logger), newExcerptServiceTo(t, second, nil, logger)

	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding reference_excerpt_freshness: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `lock table reference_excerpt_freshness in access exclusive mode`); err != nil {
		t.Fatalf("hold reference_excerpt_freshness: %v", err)
	}

	schedule := excerptSchedule{minGap: 10 * time.Millisecond, retryBase: time.Minute}
	runExcerpts(t, func(ctx context.Context) { first.runReferenceExcerptReconciliation(ctx, firstLeases, nil, schedule) })
	storetest.WaitForLockWaiters(t, gate, 1)
	runExcerpts(t, func(ctx context.Context) { other.runReferenceExcerptReconciliation(ctx, secondLeases, nil, schedule) })
	waitFor(t, 30*time.Second, "the second runner to find the lease held twice", func() bool {
		return countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass skipped", ReferenceExcerptLease) >= 2
	})
	if ran := countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass ran", ReferenceExcerptLease); ran != 0 {
		t.Fatalf("%d passes ran while the first one was held inside its pass; want none:\n%s", ran, logs.Lines("lease="))
	}

	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release reference_excerpt_freshness: %v", err)
	}
	waitFor(t, 30*time.Second, "both runners to run a pass of their own", func() bool {
		return countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass ran", ReferenceExcerptLease) == 2
	})
	if isOwed(t, database, document) {
		t.Fatal("the document's mention is still owed after both passes")
	}
}

type stallingReads struct {
	unreadableDocumentStore
	stall func()
}

func (s stallingReads) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	if s.unreadable[room] {
		s.stall()
	}
	return s.unreadableDocumentStore.DocumentStamp(ctx, room)
}

func TestTheRetryReadOfAFormerExcerptHolderDeletesNoBackoff(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	settled := createProjectDocument(t, database, "# Document\n\nNo mention.\n")
	if err := refs.DeferExcerptsAt(ctx, database.Pool, settled, 1, time.Minute, time.Hour, nil); err != nil {
		t.Fatalf("defer the document: %v", err)
	}
	service := newExcerptService(t, database, nil)
	holder := func() context.Context {
		fence, err := duty.AdvanceGeneration(ctx, database.Pool, ReferenceExcerptLease)
		if err != nil {
			t.Fatal(err)
		}
		held, end := duty.WithFence(ctx, fence)
		testcleanup.Add(t, end)
		return held
	}
	former, successor := holder(), holder()

	service.reconcileExcerptPass(former, referenceExcerptSchedule)
	if version, _ := backoffAttempts(t, database, settled); version != 1 {
		t.Error("the former holder's pass deleted the backoff row, want it left to its successor")
	}
	service.reconcileExcerptPass(successor, referenceExcerptSchedule)
	if version, _ := backoffAttempts(t, database, settled); version != 0 {
		t.Errorf("after its successor's pass the document that owes nothing holds a backoff row at version %d, want none", version)
	}
}
