//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	service.excerptIdle = func() {
		select {
		case rested <- struct{}{}:
		default:
		}
	}
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
			minGap:    50 * time.Millisecond,
			retryBase: 200 * time.Millisecond,
		})
	})
	return rested
}

func observeExcerptLoop(t *testing.T, service *Service) <-chan excerptWait {
	t.Helper()
	leases := excerptLeases(t, service.store)
	waits := make(chan excerptWait)
	runExcerpts(t, func(ctx context.Context) {
		service.excerptWaiting = func(at time.Time, ok bool) {
			select {
			case waits <- excerptWait{at: at, armed: ok}:
			case <-ctx.Done():
			}
		}
		service.RunReferenceExcerptReconciliation(ctx, leases, nil, 0)
	})
	boot := testwait.Receive(t, "the excerpt loop's boot timer", waits)
	if !boot.armed || !boot.at.IsZero() {
		t.Fatalf("the excerpt loop's first wait = %+v, want an immediate boot pass", boot)
	}
	return waits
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

func TestADocumentTheExcerptReconciliationCannotDeferIsTriedAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	document := owedDocuments(t, database, 1)[0]
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_excerpt_write() returns trigger language plpgsql as $$
		begin
			raise exception 'injected: the database refuses this write';
		end $$;
		create trigger refuse_excerpt_record before update on refs
		for each row execute function refuse_excerpt_write();
		create trigger refuse_excerpt_deferral before insert on reference_excerpt_backoff
		for each row execute function refuse_excerpt_write()`); err != nil {
		t.Fatalf("refuse the document's record and its deferral: %v", err)
	}
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newSeamService(t, Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake})
	waits := observeExcerptLoop(t, service)

	retry := fake.Now().Add(time.Minute)
	if report := testwait.Receive(t, "the pass that could neither record nor defer the document to end", waits); !report.armed || !report.at.Equal(retry) {
		t.Fatalf("after a pass that could neither record nor defer the document the loop reports %+v, want a timer at %v", report, retry)
	}
	if version, attempts := backoffAttempts(t, database, document); attempts != 0 || !isOwed(t, database, document) {
		t.Fatalf("the document's backoff = version %d, %d attempts, or it is not owed; want no row and the mention owed", version, attempts)
	}

	if _, err := database.Pool.Exec(ctx, `drop function refuse_excerpt_write() cascade`); err != nil {
		t.Fatalf("let the database take the writes again: %v", err)
	}
	requireDueAt(t, fake, "the retry of the document with no backoff row", retry)
	fake.Advance(time.Nanosecond)
	if report := testwait.Receive(t, "the retry to end", waits); report.armed {
		t.Errorf("after the retry the loop reports %+v, want it at rest with nothing owed", report)
	}
	if isOwed(t, database, document) {
		t.Error("the document's mention is still owed after the retry")
	}
}

func TestAFailingDocumentsExcerptsAreRetriedAtGrowingIntervals(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	failing := owedDocuments(t, database, 1)[0]
	persistence := newUnreadableDocumentStore(database, failing)
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newSeamService(t, Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake})
	ctx := testwait.Context(t)
	waits := observeExcerptLoop(t, service)

	const attempts = 4
	for attempt := 1; attempt <= attempts; attempt++ {
		what := fmt.Sprintf("after attempt %d", attempt)
		report := testwait.Receive(t, "the excerpt loop's wait "+what, waits)
		due := backoffRetryAt(t, database, failing)
		if !report.armed || !report.at.Equal(due) {
			t.Fatalf("%s: the excerpt loop reports %+v, want a timer at %v", what, report, due)
		}
		if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
			t.Fatalf("%s: the service's clock has timers due at %v, want only %v", what, armed, due)
		}
		wait := referenceExcerptSchedule.retryBase << (attempt - 1)
		now := fake.Now()
		earliest, latest := now.Add(wait), now.Add(wait+wait/5)
		if due.Before(earliest) || due.After(latest) {
			t.Fatalf("%s: the backoff row is due at %v, want a time in [%v, %v]", what, due, earliest, latest)
		}
		if got := persistence.reads.count(failing); got != attempt {
			t.Fatalf("%s: the failing document was read %d times, want %d", what, got, attempt)
		}
		requireDueAt(t, fake, "the excerpt retry "+what, due)
		service.reconcileExcerptPass(ctx, referenceExcerptSchedule)
		reads := persistence.reads.count(failing)
		_, tried := backoffAttempts(t, database, failing)
		if reads != attempt || tried != attempt {
			t.Fatalf("%s: a pass a nanosecond before the retry was due left the failing document read %d times with %d backoff attempts, want %d and %d", what, reads, tried, attempt, attempt)
		}
		if attempt == attempts {
			break
		}
		fake.Advance(time.Nanosecond)
	}
	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set attempts = 20 where artifact_id = $1`, failing); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Nanosecond)
	report := testwait.Receive(t, "the excerpt loop's wait after many attempts", waits)
	earliest, latest := fake.Now().Add(6*time.Hour), fake.Now().Add(7*time.Hour+12*time.Minute)
	if !report.armed || report.at.Before(earliest) || report.at.After(latest) {
		t.Fatalf("after many attempts the excerpt loop reports %+v, want a timer in [%v, %v]", report, earliest, latest)
	}
	if !isOwed(t, database, failing) {
		t.Fatal("the failing document's mention is no longer owed")
	}
}

//nolint:paralleltest // it holds the excerpt each owed mention leaves to being stored within 3 s of the wake, and among the package's parallel tests it was not (envoy-go-docs-finalizers job 137379091221).
func TestAMentionOwedAnExcerptWakesTheReconciliation(t *testing.T) {
	database := storetest.Open(t)
	document := owedDocuments(t, database, 1)[0]
	hub := &pglisten.Hub{Owner: "reference excerpts test", Dial: database.Pool.Listener}
	wake := hub.Wake(ExcerptsOwedChannel)
	hubCtx, stopHub := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		hub.Run(hubCtx)
	}()
	testcleanup.Add(t, func() {
		stopHub()
		<-hubDone
	})
	testwait.Receive(t, "the hub to listen", wake)
	service := newExcerptService(t, database, nil)
	leases := excerptLeases(t, database)
	rested := make(chan struct{})
	service.excerptIdle = sync.OnceFunc(func() { close(rested) })
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, wake, excerptSchedule{minGap: 50 * time.Millisecond, retryBase: time.Minute})
	})
	testwait.Receive(t, "the reconciliation to rest once its boot pass has ended", rested)
	waitFor(t, 10*time.Second, "the boot pass to store the excerpt", func() bool { return !isOwed(t, database, document) })

	ctx := context.Background()
	for name, leaveOwed := range map[string]func(tx pgx.Tx) error{
		"ClearExcerpts": func(tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				refs.ClearExcerpts(b, document)
				return nil
			})
		},
		"a direct update": func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`, document)
			return err
		},
	} {
		owed := false
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := leaveOwed(tx); err != nil {
				return err
			}
			owed = isOwedIn(t, tx, document)
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !owed {
			t.Fatalf("%s left nothing owed", name)
		}
		waitFor(t, 3*time.Second, "the excerpt "+name+" left owed to be stored", func() bool { return !isOwed(t, database, document) })
	}
}
