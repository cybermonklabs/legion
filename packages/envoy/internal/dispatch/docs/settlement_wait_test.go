package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Shutdown's drain waits for each room's appends to land before it settles the room, and a
// shutdown's settlement tries its document's lock and waits for it not at all. Neither is the
// settlement's own work, so what each costs is the question here: a wait that polls costs the
// process a wake-up every millisecond for as long as the room's appends lag, and a lock wait costs
// the database a request that holds the settlement's transaction open behind the lock's holder.
// (A timer's settlement waits for no append: it stores the room's unstored updates itself,
// Ledger.flushThrough.)

// A room's append held while Shutdown drains the room: the drain waits for it
// (waitForDurableAppends) and settles the document once it lands. Its wait wakes when the append
// lands and on nothing else, and the drain's settlement starts on the wake the landing gives it.
// The drain's budget (ShutdownDrainBudget) runs on the service's clock, a fake that is held, so no
// timer armed on it fires by itself and what the drain arms on it is read instead: once the drain
// is parked in its wait (the room's appendWaiters), the fake holds nothing beyond what it held
// before Shutdown but the budget, so a wait that arms a poll on the service's clock fails, and
// once Shutdown has returned it holds nothing beyond that at all, so a wait that left a timer
// behind fails. Each wake of the drain's wait is counted (settlementWoke). Once the drain is
// parked the append stays held for half a second (testwait.Span, for the reason it gives) and the
// count must not move across it, so a wait that wakes on anything but the landing, on any clock,
// more often than once in half a second fails. The count is also read at the append's commit
// (afterAppendCommit) and at the settlement's start (beforeSettleStart), a start counted only once
// the commit was seen, and exactly one wake falls between the two: the landing's, on which the
// drain settles. Two faulty drains still pass, since catching either needs a verdict on elapsed
// wall-clock time, which this repository's tests do not hold: one whose wait polls on the wall
// clock more slowly than once in half a second, and one that pauses on the wall clock between the
// landing's wake and the settlement's start.
func TestShutdownsDrainWakesOnceWhenARoomsHeldAppendLands(t *testing.T) {
	t.Parallel()
	const held = 500 * time.Millisecond
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	persist := NewPgVersioned(database)
	var counting atomic.Bool
	var committed, started atomic.Bool
	var wakes, wakesAtCommit, wakesAtStart atomic.Int64
	persist.afterAppendCommit = func(room string, _ persistence.Version) {
		if room == artifactID && counting.Load() && committed.CompareAndSwap(false, true) {
			wakesAtCommit.Store(wakes.Load())
		}
	}
	appends := &heldStore{VersionedStore: persist, room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
	serviceClock := clocktest.Held()
	service := newShutdownTestServiceOn(t, database, appends, serviceClock, nil)
	// Registered after the service, so it runs before its shutdown: a row that fails while the
	// room's append is held lets it go rather than leave that shutdown waiting on it.
	testcleanup.Add(t, appends.let)
	service.settlementWoke = func(room string) {
		if room == artifactID && counting.Load() {
			wakes.Add(1)
		}
	}
	service.beforeSettleStart = func(room string) {
		if room == artifactID && counting.Load() && committed.Load() && started.CompareAndSwap(false, true) {
			wakesAtStart.Store(wakes.Load())
		}
	}
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)
	versioned, _, _ := latestDocumentVersion(t, database, artifactID)
	observer := storetest.SecondProcess(t, database)

	counting.Store(true)
	appends.armed.Store(true)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	testwait.Receive(t, "the room's append to reach the store", appends.entered)
	before := serviceClock.Armed()
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(testwait.Context(t)) }()
	testwait.Until(t, "the drain parked in its wait for the room's held append", func() (int, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) before its drain parked in a wait for the room's held append", err)
		default:
		}
		waiters := appendWaiters(service, artifactID)
		return waiters, waiters == 1
	})
	parked := wakes.Load()
	if extra := armedBeyond(before, serviceClock.Armed()); len(extra) != 1 {
		t.Errorf("with the drain parked in its wait the service's clock holds %v beyond what it held before Shutdown, want the drain's budget alone: a wait that polls arms a timer for each poll", extra)
	}
	testwait.Span(t, held, "a poll in the drain's wait would run on a timer of no clock the test hands the service, "+
		"so the service's fake does not see it, and nothing in the test's state records a wake that a correct wait never makes; "+
		"synctest.Wait does not reach a service that waits on Postgres, and no later action's effect shows wakes that did not come, "+
		"so the append is held for half a second and the drain's wakes are counted across it")
	if woke := wakes.Load() - parked; woke != 0 {
		t.Errorf("the drain woke %d times while its room's append was held for %s, want none: its wait woke on something other than the append landing", woke, held)
	}
	appends.let()
	if err := testwait.Receive(t, "Shutdown to return once the room's append was let go", shutdown); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	counting.Store(false)
	if extra := armedBeyond(before, serviceClock.Armed()); len(extra) != 0 {
		t.Errorf("once Shutdown returned the service's clock holds %v beyond what it held before Shutdown, want nothing: a wait of the drain left a timer armed", extra)
	}

	if got := wakes.Load(); got > 3 {
		t.Errorf("the drain woke %d times from the held edit to Shutdown's return, want at most 3", got)
	}
	switch {
	case !committed.Load():
		t.Errorf("the held append's commit was never seen")
	case !started.Load():
		t.Errorf("no settlement started after the held append committed")
	default:
		if between := wakesAtStart.Load() - wakesAtCommit.Load(); between != 1 {
			t.Errorf("the drain woke %d times between its room's append committing and its settlement starting, want once: the landing's wake, on which it settles", between)
		}
	}
	number, markdown, _ := latestDocumentVersion(t, observer, artifactID)
	if number <= versioned || markdown != "after\n" {
		t.Errorf("the drain versioned %q as version %d, want the held edit after version %d", markdown, number, versioned)
	}
}

// A settlement during Shutdown does not wait behind a writer that holds its document's lock: it
// tries the lock once, finds it held and leaves the document to resume, as it always has. The
// proof is PostgreSQL's (sampleDocumentLockWaits): another session holds the document's lock for
// storetest.HeldWaitSpan, and pg_locks, read at most 100 ms apart from before that session takes
// the lock until the pass after the release has committed, holds no request of the lock that
// waits. Three passes run, each its own invocation. The held pass is Shutdown's settlement: it ran
// a transaction (afterSettleTransaction) and wrote nothing, so the document still owes its
// settlement and its latest version is the one before the shutdown. The later pass, once the
// holder has let go, is a fresh service's resumption on the same database, as the next process's
// boot is (resumeOwedSettlements): it writes the version the shutdown left and clears the debt. The
// further pass settles the same document again with no new input: it writes no second version, and
// the version's recorded time stays as the later pass wrote it. The service runs on a held fake
// clock: Shutdown's drain budget runs on Deps.Clock, which only the test moves and this test never
// moves, so the budget never ends the settlement, and a settlement that waited for the lock would
// keep Shutdown from returning until the test's context ends, which fails the test through
// docstest.Shutdown's give-up or through Shutdown's error.
func TestShutdownsSettlementTriesTheHeldLockWithoutWaiting(t *testing.T) {
	t.Parallel()
	requireSampled(t, storetest.HeldWaitSpan, func() documentLockSamples {
		ctx := context.Background()
		database := storetest.Open(t)
		observer := storetest.SecondProcess(t, database)
		artifactID := createDocument(t, database, "before")
		service := newShutdownTestServiceOn(t, database, nil, clocktest.Held(), nil)
		seedServiceText(t, service, artifactID, "before")
		settleCurrentGeneration(t, service, artifactID)
		editLiveTree(t, service, artifactID, replaceRun("before", "after"))
		waitForSettlementOwed(t, service, artifactID)
		waitForLandedAppends(t, service, artifactID)
		versioned, _, _ := latestDocumentVersion(t, observer, artifactID)
		var settled atomic.Int32
		service.afterSettleTransaction = func(room string) {
			if room == artifactID {
				settled.Add(1)
			}
		}

		stop := sampleDocumentLockWaits(t, database, artifactID)
		unlock := holdDocumentLock(t, observer, artifactID)
		held := time.NewTimer(storetest.HeldWaitSpan)
		defer held.Stop()
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("Shutdown with the document's lock held elsewhere: %v", err)
		}
		if settled.Load() == 0 {
			t.Errorf("Shutdown's settlement ran no transaction, so it never met the held lock")
		}
		if owed, err := settlementPending(ctx, observer.Pool, artifactID); err != nil || !owed {
			t.Errorf("the document owes no settlement (%v) after a shutdown whose settlement could not lock it, want it left to resume", err)
		}
		if number, _, _ := latestDocumentVersion(t, observer, artifactID); number != versioned {
			t.Errorf("the document's latest version is %d, want %d: the settlement left it", number, versioned)
		}
		<-held.C
		unlock()

		restarted := newTestServiceOn(t, database)
		if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
			t.Fatalf("resume the document's owed settlement on a fresh service: %v", err)
		}
		waitFor(t, roomWait(t), "the document the shutdown left to resume to settle on a fresh service", func() bool {
			owed, err := settlementPending(ctx, observer.Pool, artifactID)
			return err == nil && !owed
		})
		samples := stop()
		resumed, markdown, _ := latestDocumentVersion(t, observer, artifactID)
		if resumed <= versioned || markdown != "after\n" {
			t.Fatalf("the resumed settlement left version %d reading %q, want the edit after version %d", resumed, markdown, versioned)
		}
		written := versionWrittenAt(t, observer, artifactID, resumed)

		settleCurrentGeneration(t, restarted, artifactID)
		if number, _, _ := latestDocumentVersion(t, observer, artifactID); number != resumed {
			t.Errorf("a further settlement with no new input left version %d, want %d: it wrote the deferred version again", number, resumed)
		}
		if again := versionWrittenAt(t, observer, artifactID, resumed); !again.Equal(written) {
			t.Errorf("version %d's recorded time moved from %v to %v across a further settlement with no new input", resumed, written, again)
		}
		if owed, err := settlementPending(ctx, observer.Pool, artifactID); err != nil || owed {
			t.Errorf("the document owes a settlement (%t, %v) after a further settlement with no new input, want none", owed, err)
		}
		return samples
	})
}

// versionWrittenAt is when version number of artifactID was written, as its row records it.
func versionWrittenAt(t *testing.T, database *store.Store, artifactID string, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select created_at from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&at); err != nil {
		t.Fatalf("read when version %d was written: %v", number, err)
	}
	return at
}

// documentLockSamples is what sampleDocumentLockWaits saw: how many readings of pg_locks it took,
// over how long, the widest gap between two of them, and how many saw a request of the document's
// lock that waits.
type documentLockSamples struct {
	samples, waiting int
	span, widest     time.Duration
	err              error
}

// require fails t unless the samples ran at least span, no two more than 100 ms apart, and none saw
// a request of the document's lock that waits.
func (s documentLockSamples) require(t *testing.T, span time.Duration) {
	t.Helper()
	t.Logf("read pg_locks %d times over %v, at most %v apart; %d readings saw a request of the document's lock wait", s.samples, s.span, s.widest, s.waiting)
	switch {
	case s.err != nil:
		t.Error(s.err)
	case s.span < span:
		t.Errorf("pg_locks was read over %v, want at least %v", s.span, span)
	case s.widest > 100*time.Millisecond:
		t.Errorf("two readings of pg_locks were %v apart, want at most 100ms", s.widest)
	case s.waiting != 0:
		t.Errorf("%d readings of pg_locks saw a request of the document's lock wait, want none: a settlement waited behind the lock's holder", s.waiting)
	}
}

// sampledAttempts is how many times a test of the document's lock runs its scenario while its
// sampler leaves two readings of pg_locks more than 100 ms apart. Such a run proves nothing, since
// a wait could fall in the gap, so it runs again, as a drive whose sampling window holds a node
// pause does; under -race beside the package's other tests, the test process's scheduler alone
// can leave a gap of that size. The test fails where every attempt leaves one.
const sampledAttempts = 3

// requireSampled runs scenario, which answers what its sampler saw, until a run's readings are no
// more than 100 ms apart, at most sampledAttempts times, and requires the last run's readings
// (documentLockSamples.require). A run that fails the readings for any other reason, a waiting
// request among them, ends the attempts there.
func requireSampled(t *testing.T, span time.Duration, scenario func() documentLockSamples) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		samples := scenario()
		if attempt == sampledAttempts || samples.err != nil || samples.span < span || samples.waiting != 0 ||
			samples.widest <= 100*time.Millisecond {
			samples.require(t, span)
			return
		}
		t.Logf("attempt %d of %d: two readings of pg_locks were %v apart, more than 100 ms, so the run proves nothing and runs again",
			attempt, sampledAttempts, samples.widest)
	}
}

// sampleDocumentLockWaits reads pg_locks every 10 ms on a connection of its own, from its call until
// the stop it answers, for a request of room's document lock (lockDocumentRoom's
// pg_advisory_xact_lock(hashtext(room)), and the session form of that lock) that is not granted,
// which is a request that waits, whichever backend made it. The sampler ends once, at stop or at
// the test's end, whichever comes first, so a test that fails before it stops leaves none running.
func sampleDocumentLockWaits(t *testing.T, database *store.Store, room string) (stop func() documentLockSamples) {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the document lock sampler's connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	stopped, ended := make(chan struct{}), make(chan documentLockSamples, 1)
	go func() {
		var samples documentLockSamples
		started := time.Now()
		last := started
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			var waiting int
			err := conn.QueryRow(context.Background(), `
				select count(*) from pg_locks
				where locktype = 'advisory' and not granted and objsubid = 1
				  and database = (select oid from pg_database where datname = current_database())
				  and classid = ((hashtext($1)::bigint >> 32) & 4294967295)::oid
				  and objid = (hashtext($1)::bigint & 4294967295)::oid`, room).Scan(&waiting)
			now := time.Now()
			switch {
			case err != nil && samples.err == nil:
				samples.err = fmt.Errorf("read the document's lock requests: %w", err)
			case err == nil:
				samples.samples++
				samples.widest = max(samples.widest, now.Sub(last))
				last = now
				if waiting > 0 {
					samples.waiting++
				}
			}
			select {
			case <-stopped:
				samples.span = time.Since(started)
				ended <- samples
				return
			case <-tick.C:
			}
		}
	}()
	var once sync.Once
	var seen documentLockSamples
	finish := func() {
		once.Do(func() {
			close(stopped)
			seen = testwait.Receive(t, "the document lock sampler to finish", ended)
		})
	}
	testcleanup.Add(t, finish)
	return func() documentLockSamples {
		finish()
		return seen
	}
}

// armedBeyond is the deadlines of armed that before does not hold, each as often as armed holds
// it more times than before does: what a fake's timers gained since before was read, whatever
// it lost meanwhile.
func armedBeyond(before, armed []time.Time) []time.Time {
	left := slices.Clone(before)
	var gained []time.Time
	for _, at := range armed {
		if index := slices.IndexFunc(left, at.Equal); index >= 0 {
			left = slices.Delete(left, index, index+1)
			continue
		}
		gained = append(gained, at)
	}
	return gained
}

// appendWaiters is how many waits for room's appends its record counts (waitForRoomIdle,
// askRoomAppends), read under the record's lock; none when the room has no record.
func appendWaiters(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}

// A settlement that waits for its document's owner before its transaction begins while Shutdown
// begins reads that Shutdown has begun once it holds the owner (settlementHold), and tries the
// document's room inside its transaction without waiting, as one that held the owner before
// Shutdown began does, rather than waiting for the room outside it: with the room held elsewhere it
// gives up, and Shutdown returns well within the deadline it is given. The settlement is a timer's
// (SettleNow), queued on the owner a second process's transaction holds, and Shutdown begins before
// that transaction lets the owner go. pg_locks, read at most 100 ms apart from before the owner's
// release until Shutdown has returned, holds no request of the document's lock that waits
// (sampleDocumentLockWaits), and the settlement ran a transaction (afterSettleTransaction) that
// wrote nothing, leaving the document owed.
func TestASettlementWaitingForItsOwnerWhenShutdownBeginsTriesTheRoomWithoutWaiting(t *testing.T) {
	t.Parallel()
	requireSampled(t, 0, func() documentLockSamples {
		database := storetest.Open(t)
		observer := storetest.SecondProcess(t, database)
		artifactID := createDocument(t, database, "before")
		service := newShutdownTestServiceOn(t, database, nil, clock.Real(), nil)
		seedServiceText(t, service, artifactID, "before")
		settleCurrentGeneration(t, service, artifactID)
		editLiveTree(t, service, artifactID, replaceRun("before", "after"))
		waitForSettlementOwed(t, service, artifactID)
		waitForLandedAppends(t, service, artifactID)
		var settled atomic.Int32
		service.afterSettleTransaction = func(room string) {
			if room == artifactID {
				settled.Add(1)
			}
		}

		ctx := context.Background()
		owner, err := observer.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the owner's holder: %v", err)
		}
		defer owner.Rollback(ctx)
		if err := store.LockOwner(ctx, owner, store.IssueOwner("DOC-1")); err != nil {
			t.Fatalf("hold the document's owner: %v", err)
		}
		unlock := holdDocumentLock(t, observer, artifactID)
		service.SettleNow(artifactID)
		storetest.WaitForLockWaiters(t, owner, 1)

		stopping, cancel := context.WithTimeout(testwait.Context(t), 30*time.Second)
		defer cancel()
		shutdown := make(chan error, 1)
		go func() { shutdown <- service.Shutdown(stopping) }()
		testwait.Until(t, "Shutdown to begin on the document's room", func() (bool, bool) {
			begun := service.shuttingDown(artifactID)
			return begun, begun
		})
		stop := sampleDocumentLockWaits(t, database, artifactID)
		if err := owner.Rollback(ctx); err != nil {
			t.Fatalf("let the document's owner go: %v", err)
		}
		if err := testwait.Receive(t, "Shutdown to return while the room is held elsewhere", shutdown); err != nil {
			t.Errorf("Shutdown with the document's room held elsewhere: %v", err)
		}
		samples := stop()
		unlock()
		if settled.Load() == 0 {
			t.Errorf("no settlement ran a transaction once the owner was let go, so none met the held room")
		}
		if owed, err := settlementPending(context.Background(), observer.Pool, artifactID); err != nil || !owed {
			t.Errorf("the document owes no settlement (%v) after settlements that could not take its room, want it left to resume", err)
		}
		return samples
	})
}

// A settlement that restores a decided ask's wording writes the question part a reply names, and
// writes the decided wording back into the room before its write phase marks the reply's comment
// list (refs.ItemIndexing.Queue), whose watermark row a writer of the list holds to its commit. A
// row held then could end the settlement only by failing the room, so the settlement holds the
// watermark rows of the lists its asks' replies are in before its transaction begins
// (settlementHold, replyListsOf). Here a transaction holds the list's row past five seconds, as a
// mention sender of an earlier build holds it to its commit: the settlement waits for the row
// outside its transaction and writes once it is let go (storetest.Invocation.MovedWait). Not
// parallel: the witness's samplers judge gaps of 100 ms between their reads, which the package's
// tests beside it could stretch.
func TestASettlementWaitsForAHeldReplyListBeforeItsTransaction(t *testing.T) {
	const application = "reply-list-settlement"
	ctx := context.Background()
	database := storetest.Open(t)
	original := createDocument(t, database, "# First")
	service := newTestServiceOnTo(t, storetest.InvocationStore(t, database, application), nil)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	answer, _ := decidedShip("answered")
	if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
		t.Fatal(err)
	}
	source := blockAskOn(t, service, original, "ship")
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
	})
	rewordAsAnEarlierRelease(t, service, original, source)
	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: source.ID}, testOrigins); err != nil || !indexed {
		t.Fatalf("the reconciliation indexed the reworded ask = %v (%v), want it indexed", indexed, err)
	}
	var issue string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, replies_to_block)
		select d.issue_key, '{"kind":"user","id":"alice"}', 'On the question.', b.node_id
		from artifacts d, ask_blocks b
		where d.id = $1 and b.ask_id = $2 and b.block_id = 'b1'
		returning issue_key
	`, original, source.ID).Scan(&issue); err != nil {
		t.Fatalf("reply to the question part of ask %s: %v", source.ID, err)
	}
	awaitRoomAppends(t, service, original, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, original, "become durable", service.waitForDurableAppends)
	storetest.RecordInvocationWrites(t, database, "asks", "ask_blocks")
	held := storetest.InvocationRows(`select 1 from comment_watermarks where issue_key = '` + issue + `' for update`)
	_, invocation := storetest.WitnessInvocation(t, database, application, held, func(context.Context) struct{} {
		settleNow(service, original)
		return struct{}{}
	})
	invocation.RequireMovedWait(t)
	if decided := blockAskOn(t, service, original, "ship"); decided.Question != "Ship on Monday?" {
		t.Fatalf("the decided ask reads %q after its document's settlement, want the wording it was decided on", decided.Question)
	}
}
