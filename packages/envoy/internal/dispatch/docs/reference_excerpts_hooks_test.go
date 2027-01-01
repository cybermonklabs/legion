//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheExcerptLeaseHolderPassesOverDocumentsHoldingNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const newer = 25
	documents := make([]string, newer+1)
	for index := range documents {
		documents[index] = createProjectDocument(t, database, fmt.Sprintf("# Document %d\n\nSee dispatch://CORE-%d here.\n", index, index+1))
		if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`,
			documents[index], fmt.Sprintf("CORE-%d", index+1)); err != nil {
			t.Fatalf("index document %d: %v", index, err)
		}
	}
	slices.Sort(documents)
	readable := documents[newer]
	service := newExcerptService(t, database, nil)
	for _, document := range documents[:newer] {
		if err := service.InjectUnknownElementForTest(ctx, document); err != nil {
			t.Fatalf("write an element this build does not know into %s: %v", document, err)
		}
		if err := service.Evict(ctx, document); err != nil {
			t.Fatalf("evict %s: %v", document, err)
		}
		if _, _, err := service.TextWithBlocks(ctx, document); !errors.Is(err, ErrDocNewerContent) {
			t.Fatalf("read %s: %v, want ErrDocNewerContent", document, err)
		}
	}
	for pass, want := range []int{0, 1} {
		if reconciled, full, _, _, err := service.reconcileReferenceExcerpts(ctx, time.Hour); err != nil || reconciled != want || full != (pass == 0) {
			t.Fatalf("batch %d reconciled %d documents, full %v, err %v; want %d, and only the first batch full", pass+1, reconciled, full, err, want)
		}
	}
	if isOwed(t, database, readable) {
		t.Fatalf("the document after %d documents holding newer content is still owed", newer)
	}
	for _, document := range documents[:newer] {
		if version := excerptVersionOf(t, database, document); version != nil {
			t.Fatalf("a document holding newer content got an excerpt at version %d, want its mention owed", *version)
		}
	}
}

func runRestingExcerpts(t *testing.T, database *store.Store, service *Service) <-chan struct{} {
	t.Helper()
	rested := make(chan struct{}, 1)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
			minGap:    50 * time.Millisecond,
			retryBase: 200 * time.Millisecond,
			idle: func() {
				select {
				case rested <- struct{}{}:
				default:
				}
			},
		})
	})
	return rested
}

func TestAFailedWalkForStaleExcerptsIsMadeAgainWithoutAWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Clock = fake
	service := newSeamService(t, deps)
	rename := func(from, to string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
			t.Fatalf("rename %s, which the walk alone reads, to %s: %v", from, to, err)
		}
	}
	rename("artifacts", "artifacts_away")
	waits := observeExcerptLoop(t, service)
	retry := fake.Now().Add(referenceExcerptSchedule.retryBase)
	failed := testwait.Receive(t, "the wait after the failed walk", waits)
	rename("artifacts_away", "artifacts")
	if !failed.armed || !failed.at.Equal(retry) {
		t.Fatalf("after a failed walk the excerpt loop waits at %+v, want its next try at %v", failed, retry)
	}
	requireDueAt(t, fake, "the next try of the walk", retry)
	fake.Advance(time.Nanosecond)
	if done := testwait.Receive(t, "the wait after the walk's next try", waits); done.armed {
		t.Errorf("after a walk that ended the excerpt loop waits at %+v, want no remaining work", done)
	}
}
