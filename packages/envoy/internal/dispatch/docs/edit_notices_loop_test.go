package docs

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newEditNoticeSweeper is a second document service on database that only sweeps, as another
// process's would. Its loop runs on fake, and its lines, including lease attempts, go to logger
// (Deps.Logger).
func newEditNoticeSweeper(t *testing.T, database *store.Store, fake *clocktest.Fake, logger *slog.Logger) *Service {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake, Logger: logger})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	return service
}

// runEditNoticeLoop runs the sweep until the test ends, and fails the test if it does not return
// once its context ends.
func runEditNoticeLoop(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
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

// startEditNoticeHub runs a real pglisten.Hub on database's listener with the sweep's channel
// registered, until stop is called or the test ends. It drains the hub's signal after LISTEN
// so the next wake is a notice's notification, not the hub's startup signal.
func startEditNoticeHub(t *testing.T, database *store.Store) (<-chan struct{}, func()) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "edit notices test", Dial: database.Pool.Listener}
	wake := hub.Wake(EditNoticesChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the edit notice hub to return once its context ended", done)
	}
	testcleanup.Add(t, stop)
	testwait.Receive(t, "the hub to connect", connected)
	testwait.Receive(t, "the hub's signal after LISTEN", wake)
	return wake, stop
}

// editNoticeLoopOneTimer checks the whole timer state, not just the presence of a deadline.
func editNoticeLoopOneTimer(t *testing.T, fake *clocktest.Fake, what string) time.Time {
	t.Helper()
	armed := fake.AwaitArmed(t, what, 1)
	if len(armed) != 1 {
		t.Fatalf("%s: armed %v, want one timer", what, armed)
	}
	return armed[0]
}

// editNoticeLoopDueIn reads the time left on the database's clock, as the sweep does.
func editNoticeLoopDueIn(t *testing.T, database *store.Store) time.Duration {
	t.Helper()
	var micros *int64
	if err := database.Pool.QueryRow(testwait.Context(t), nextEditNoticeDue).Scan(&micros); err != nil {
		t.Fatalf("read how long until the earliest notice is due: %v", err)
	}
	if micros == nil {
		t.Fatal("no notice has a due time")
	}
	return time.Duration(*micros) * time.Microsecond
}

type editNoticeLoopWait struct {
	at    time.Time
	armed bool
}

// editNoticeLoopWaits reports the waits after boot. The zero deadline with armed=true is the
// immediate boot attempt, not a rest.
func editNoticeLoopWaits(sweeper *Service) *testwait.Stream[editNoticeLoopWait] {
	waits := &testwait.Stream[editNoticeLoopWait]{}
	sweeper.editNoticeWaiting = func(at time.Time, ok bool) {
		if !ok || !at.IsZero() {
			waits.Add(editNoticeLoopWait{at: at, armed: ok})
		}
	}
	return waits
}

func editNoticeLoopNextWait(t *testing.T, waits *testwait.Stream[editNoticeLoopWait], what string) editNoticeLoopWait {
	t.Helper()
	return testwait.Next(t, what, waits, func(editNoticeLoopWait) bool { return true })
}

func editNoticeLoopRequireRest(t *testing.T, fake *clocktest.Fake, waits *testwait.Stream[editNoticeLoopWait], what string) {
	t.Helper()
	report := editNoticeLoopNextWait(t, waits, what)
	if armed := fake.Armed(); report.armed || len(armed) != 0 {
		t.Fatalf("%s: loop reported wait %+v, fake holds %v; want no timer and no queued wake", what, report, armed)
	}
}

func editNoticeLoopFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
}

// With no notice due - one held, naming nobody, and one an hour off - the boot pass holds
// one timer for the later notice, not a five-second sweep or lease attempt. With just the held
// notice left it holds no timer at all.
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
	fake := editNoticeLoopFake()
	sweeper := newEditNoticeSweeper(t, database, fake, nil)
	waits := editNoticeLoopWaits(sweeper)
	leases := excerptLeases(t, database)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, nil) })

	// Only a completed boot pass can have read the due time and armed this timer.
	armed := editNoticeLoopOneTimer(t, fake, "the boot sweep's timer for the later notice")
	if until, left := armed.Sub(fake.Now()), editNoticeLoopDueIn(t, database); until < left || until > time.Hour {
		t.Fatalf("the boot sweep armed its timer %v off; want the later notice's due time, between %v and %v", until, left, time.Hour)
	}
	if report := editNoticeLoopNextWait(t, waits, "the boot sweep to wait for the later notice"); !report.armed || !report.at.Equal(armed) {
		t.Fatalf("the boot sweep reported wait %+v; want the one timer at %v", report, armed)
	}
	next := sweeper.editNoticePass(testwait.Context(t))
	if until, left := next.Sub(fake.Now()), editNoticeLoopDueIn(t, database); until < left || until > time.Hour {
		t.Fatalf("a pass with only an hour-off notice asked to run again in %v; want its due time, between %v and %v", until, left, time.Hour)
	}
	if edits := len(humanEdits(t, database, held)) + len(humanEdits(t, database, later)); edits != 0 {
		t.Fatalf("the sweep sent %d notices; want none, nothing being due", edits)
	}

	// Withdraw the later notice without waking the loop. When the scheduled pass finds just
	// the held notice, it must not fall back to a periodic sweep.
	if _, err := database.Pool.Exec(ctx, `delete from document_edit_notices where artifact_id = $1`, later); err != nil {
		t.Fatalf("withdraw the later notice: %v", err)
	}
	fake.Set(armed)
	editNoticeLoopRequireRest(t, fake, waits, "the sweep to rest with no due time")
}

// A person's settled edit while the sweep is idle wakes it through the notice's notification on a
// real pglisten.Hub; that sweep finds nothing due yet, arms one timer for the notice's due time and
// makes no statement until the test fires that timer. The boot pass had finished its reads with
// no due time before the edit, so only the wake could have scheduled the second sweep.
func TestEditNoticeSweepSendsAWokenNoticeAtItsDueTime(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const quiet = time.Hour
	service.editNoticeQuiet = quiet
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	wake, stopHub := startEditNoticeHub(t, service.store)
	fake := editNoticeLoopFake()
	sweeper := newEditNoticeSweeper(t, service.store, fake, nil)
	waits := editNoticeLoopWaits(sweeper)
	leases := excerptLeases(t, service.store)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, wake) })
	editNoticeLoopRequireRest(t, fake, waits, "the boot sweep's read of the due time to be answered with nothing due")

	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	settleCurrentGeneration(t, service, artifactID)
	if _, open := readEditNotice(t, service, artifactID); !open {
		t.Fatal("alice's settled edit opened no edit notice")
	}
	// This is the only possible cause of the gap timer: the boot pass had already gone idle.
	gapEnd := fake.Now().Add(editNoticeMinGap)
	if at := editNoticeLoopOneTimer(t, fake, "the notice's wake to arm the sweep at the end of its gap"); !at.Equal(gapEnd) {
		t.Fatalf("the wake armed a sweep at %v; want the end of the gap at %v", at, gapEnd)
	}
	most := editNoticeLoopDueIn(t, service.store)
	fake.Set(gapEnd)
	due := editNoticeLoopOneTimer(t, fake, "the woken sweep's timer for the notice's due time")
	if until, least := due.Sub(fake.Now()), editNoticeLoopDueIn(t, service.store); until < least || until > most || until > quiet {
		t.Fatalf("the woken sweep armed its timer %v off; want the notice's due time, between %v and %v within the %v quiet window", until, least, most, quiet)
	}
	if edits := humanEdits(t, service.store, artifactID); len(edits) != 0 {
		t.Fatalf("the woken sweep sent %d notices inside the quiet window; want none before it ends", len(edits))
	}

	// Ageing the notice would notify the hub. Stop it first so only the timer can send the
	// notice, even after Postgres considers it due.
	stopHub()
	makeEditNoticeDue(t, service.store, artifactID)
	fake.Set(due.Add(-time.Nanosecond))
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
		t.Fatalf("the sweep holds %v just short of the notice's due time; want only %v", armed, due)
	}
	if edits := humanEdits(t, service.store, artifactID); len(edits) != 0 {
		t.Fatalf("the sweep sent %d notices before the quiet window ended; want none", len(edits))
	}

	fake.Set(due)
	edits := testwait.Until(t, "the notice to go once the loop's timer for its due time fired", func() ([]humanEdit, bool) {
		edits := humanEdits(t, service.store, artifactID)
		return edits, len(edits) == 1
	})
	if edit := edits[0]; !edit.actor.SameAs(alice) {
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
	releaseLease := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseLease)
	held := make(chan bool, 1)
	ctx := testwait.Context(t)
	go func() {
		held <- duty.Exclusive(ctx, logger, leases, editNoticeLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release // The test, not the sweep, controls this gate.
		})
	}()
	testwait.Receive(t, "the other caller to take the edit-notices lease", taken)

	fake := editNoticeLoopFake()
	sweeper := newEditNoticeSweeper(t, database, fake, logger)
	runEditNoticeLoop(t, func(ctx context.Context) { sweeper.RunEditNotices(ctx, leases, nil) })
	var retry time.Time
	for skipped := 1; skipped <= 2; skipped++ {
		retry = editNoticeLoopOneTimer(t, fake, "the sweep's retry timer after finding the lease held")
		if wait := retry.Sub(fake.Now()); wait < editNoticeMinGap || wait > editNoticeMinGap+editNoticeMinGap/10 {
			t.Fatalf("retry %d waits %v; want the sweep's gap %v plus up to a tenth", skipped, wait, editNoticeMinGap)
		}
		// The timer is armed after the lease attempt returns and writes its skip line.
		if got := countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass skipped", editNoticeLease); got != skipped {
			t.Fatalf("the sweep found the lease held %d times; want %d after arming its retry", got, skipped)
		}
		if skipped == 1 {
			fake.Set(retry)
		}
	}
	if edits := humanEdits(t, database, document); len(edits) != 0 {
		t.Fatalf("the sweep sent %d notices while the lease was held elsewhere; want none", len(edits))
	}
	releaseLease()
	if !testwait.Receive(t, "the other caller to return the held edit-notices lease", held) {
		t.Fatal("the other caller never held the lease, so the sweep was free to run")
	}
	fake.Set(retry)
	testwait.Until(t, "the sweep to send the due notice once the lease was free", func() (int, bool) {
		sent := len(humanEdits(t, database, document))
		return sent, sent == 1
	})
}
