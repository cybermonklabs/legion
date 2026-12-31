package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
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

func TestALateWriteOfAFormerExcerptHolderLeavesItsSuccessorsRetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		readable bool
	}{
		{"the deferral of a document it could not read", false},
		{"the clear of a document it recorded", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			documents := owedDocuments(t, database, 2)
			shared, last := documents[0], documents[1]
			failed := time.Now().Add(-time.Hour)
			if err := refs.DeferExcerptsAt(ctx, database.Pool, shared, 1, time.Minute, time.Hour, &failed); err != nil {
				t.Fatalf("defer the document at version 1: %v", err)
			}

			stalled, release := make(chan struct{}), make(chan struct{})
			stall := sync.OnceFunc(func() {
				close(stalled)
				<-release
			})
			releaseFormer := sync.OnceFunc(func() { close(release) })
			commits := storetest.NewCommitBetweenReads("commit")
			process := storetest.TracedStore(t, database, commits)
			var reads VersionedStore
			if !row.readable {
				reads = stallingReads{newUnreadableDocumentStore(process, shared), stall}
			}
			former := newExcerptService(t, process, reads)
			former.afterExcerptLock = func(artifactID string) {
				if artifactID == shared {
					commits.Arm(stall)
				}
			}
			formerWaits := observeExcerptLoop(t, former)
			testcleanup.Add(t, releaseFormer)
			testwait.Receive(t, "the former holder to stall before its write", stalled)
			if recorded := !isOwed(t, database, shared); recorded != row.readable {
				t.Fatalf("the former holder stalled with the document recorded %t, want %t: this test proves nothing of its write", recorded, row.readable)
			}

			dutytest.LoseLease(t, database.Pool, ReferenceExcerptLease)
			newer := nextVersionRow(t, database, shared, "# Document\n\nSee dispatch://CORE-1 again.\n")
			if _, err := database.Pool.Exec(ctx, `update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`, shared); err != nil {
				t.Fatalf("owe the mention of version %d: %v", newer, err)
			}
			deferred, resume := make(chan struct{}), make(chan struct{})
			holdSuccessor := sync.OnceFunc(func() {
				close(deferred)
				<-resume
			})
			resumeSuccessor := sync.OnceFunc(func() { close(resume) })
			successor := newExcerptService(t, database, newUnreadableDocumentStore(database, shared))
			successor.afterExcerptRead = func(artifactID string) {
				if artifactID == last {
					holdSuccessor()
				}
			}
			successorWaits := observeExcerptLoop(t, successor)
			testcleanup.Add(t, resumeSuccessor)
			testwait.Receive(t, "the successor to defer the document and read the one after it", deferred)
			if version, attempts := backoffAttempts(t, database, shared); version != newer || attempts != 1 {
				t.Fatalf("the successor's backoff = version %d, %d attempts; want version %d, 1 attempt", version, attempts, newer)
			}
			due := backoffRetryAt(t, database, shared)

			releaseFormer()
			if report := testwait.Receive(t, "the former holder's pass to end", formerWaits); !report.armed {
				t.Error("the former holder's loop holds no timer after the pass that lost its lease, want its next try for the lease")
			}
			resumeSuccessor()
			if report := testwait.Receive(t, "the successor's pass to end", successorWaits); !report.armed || !report.at.Equal(due) {
				t.Errorf("after the former holder's late write the successor's loop reports %+v, want a timer at %v", report, due)
			}
			if version, attempts := backoffAttempts(t, database, shared); version != newer || attempts != 1 {
				t.Errorf("after the former holder's late write the backoff = version %d, %d attempts; want the successor's version %d, 1 attempt", version, attempts, newer)
			}
		})
	}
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
