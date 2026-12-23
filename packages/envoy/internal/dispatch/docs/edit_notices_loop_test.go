package docs

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newEditNoticeSweeper(t *testing.T, database *store.Store, logger *slog.Logger, c *clocktest.Fake) *Service {
	t.Helper()
	service := New(Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger, Clock: c})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service
}

func runEditNoticeLoop(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the edit notice sweep to return once its context ended", done)
	})
}

func startEditNoticeHub(t *testing.T, database *store.Store) <-chan struct{} {
	t.Helper()
	hub := &pglisten.Hub{Owner: "edit notices test", Dial: storetest.Listener(t, database.Pool)}
	wake := hub.Wake(EditNoticesChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		stop()
		<-done
	})
	testwait.Receive(t, "the hub to connect", connected)
	return wake
}

// With no notice due - one held, naming nobody, and one an hour off - the sweep makes no statement
// at all after its boot pass, over a window longer than the five-second period of the timer it
// replaced: no sweep on a timer and no lease attempt. Its pass asks to run again at the hour-off
// notice's due time, the one timer it keeps.
func TestEditNoticeSweepMakesNoStatementWithNothingDue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	held := createIssueDocument(t, database, 1, "Held.")
	later := createIssueDocument(t, database, 2, "Later.")
	if _, err := database.Pool.Exec(ctx, `
		insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
		values ($1, 1, 2, '["alice@example.com"]', null, null),
		       ($2, 1, 2, '["alice@example.com"]', '{"kind":"user","id":"alice@example.com"}', now() + interval '1 hour')
	`, held, later); err != nil {
		t.Fatalf("open a held notice and one due in an hour: %v", err)
	}
	fake := clocktest.New(time.Now())
	sweeper := newEditNoticeSweeper(t, database, nil, fake)
	leases := excerptLeases(t, database)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, nil) })

	armed := fake.AwaitArmed(t, "the sweep's timer after its boot pass", 1)
	if until := armed[0].Sub(fake.Now()); len(armed) != 1 || until < 59*time.Minute || until > time.Hour {
		t.Fatalf("a pass with only an hour-off notice asked to run again in %v; want at that notice's due time, an hour off", until)
	}
	if edits := len(humanEdits(t, database, held)) + len(humanEdits(t, database, later)); edits != 0 {
		t.Fatalf("the sweep sent %d notices; want none, nothing being due", edits)
	}
}

// A person's settled edit while the sweep is idle wakes it through the notice's notification on a
// real pglisten.Hub; that sweep finds nothing due yet, arms one timer for the notice's due time and
// makes no statement until then, and the notice goes once its quiet window ends, not before. The
// loop had no due time before the edit, so only the wake can have scheduled the sweep that sends
// it.
func TestEditNoticeSweepSendsAWokenNoticeAtItsDueTime(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const quiet = time.Hour
	service.editNoticeQuiet = quiet
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	wake := startEditNoticeHub(t, service.store)
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, service.store.Pool, counter, nil)}
	fake := clocktest.New(time.Now())
	sweeper := newEditNoticeSweeper(t, counted, nil, fake)
	leases := excerptLeases(t, counted)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, wake) })
	waitFor(t, 10*time.Second, "the sweep's boot pass to take its lease and give it back", func() bool {
		return counter.Count() > 0 && leases.Stat().AcquiredConns() == 0
	})

	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	settleCurrentGeneration(t, service, artifactID)
	_, open := readEditNotice(t, service, artifactID)
	if !open {
		t.Fatal("alice's settled edit opened no edit notice")
	}
	var due time.Time
	for due.IsZero() {
		if next := fake.AwaitArmed(t, "the woken sweep to arm its timer", 1)[0]; next.Sub(fake.Now()) > quiet-time.Minute {
			due = next
		} else {
			fake.Set(next)
		}
	}
	if edits := humanEdits(t, service.store, artifactID); len(edits) != 0 {
		t.Fatalf("the sweep sent %d notices before the quiet window ended; want none", len(edits))
	}
	makeEditNoticeDue(t, service.store, artifactID)
	fake.Set(due)

	waitFor(t, quiet+5*time.Second, "the notice to go once its quiet window ended", func() bool {
		return len(humanEdits(t, service.store, artifactID)) == 1
	})
	if edit := humanEdits(t, service.store, artifactID)[0]; !edit.actor.SameAs(alice) {
		t.Fatalf("the notice names %+v; want alice", edit.actor)
	}
}

// A sweep that finds the edit-notices lease held - the other process's sweep inside its pass -
// keeps trying, every gap plus up to a tenth, until a sweep of its own runs, and that sweep sends
// the due notice: the other process's pass may have read before it was due.
func TestEditNoticeSweepRetriesAHeldLease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := createIssueDocument(t, database, 1, "First.")
	addPersonsVersion(t, database, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	logs, logger := testLogger(slog.LevelInfo)
	leases := excerptLeases(t, database)
	taken, release := make(chan struct{}), make(chan struct{})
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(context.Background(), logger, leases, editNoticeLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other caller to take the edit-notices lease", taken)

	fake := clocktest.New(time.Now())
	fake.MoveAtEachArm(t)
	sweeper := newEditNoticeSweeper(t, database, logger, fake)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, nil) })
	waitFor(t, 20*time.Second, "the sweep to find the lease held twice", func() bool {
		return countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass skipped", editNoticeLease) >= 2
	})
	if edits := humanEdits(t, database, document); len(edits) != 0 {
		t.Fatalf("the sweep sent %d notices while the lease was held elsewhere; want none", len(edits))
	}
	close(release)
	if !<-held {
		t.Fatal("the other caller never held the lease, so the sweep was free to run")
	}
	waitFor(t, 10*time.Second, "the sweep to send the due notice once the lease was free", func() bool {
		return len(humanEdits(t, database, document)) == 1
	})
}
