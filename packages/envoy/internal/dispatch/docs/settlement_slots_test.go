//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const settlementsAtOnce = 4

func settlementsWaiting(service *Service) int {
	_, waiting := service.settlementSlots.counts()
	return waiting
}

type settlementGate struct {
	mu        sync.Mutex
	running   int
	most      int
	entered   []string
	committed map[string]bool
	let       map[string]chan struct{}
	all       chan struct{}
	open      func()
}

func gateSettlements(t *testing.T, service *Service) *settlementGate {
	t.Helper()
	gate := &settlementGate{committed: map[string]bool{}, let: map[string]chan struct{}{}, all: make(chan struct{})}
	gate.open = sync.OnceFunc(func() { close(gate.all) })
	service.afterSettleWarm = func(room string) {
		gate.mu.Lock()
		gate.entered = append(gate.entered, room)
		gate.running++
		gate.most = max(gate.most, gate.running)
		let := gate.of(room)
		gate.mu.Unlock()
		select {
		case <-let:
		case <-gate.all:
		}
		gate.mu.Lock()
		gate.running--
		gate.mu.Unlock()
	}
	service.beforeSettleCommit = func(room string) {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		gate.committed[room] = true
	}
	testcleanup.Add(t, gate.open)
	return gate
}

func (g *settlementGate) of(room string) chan struct{} {
	if g.let[room] == nil {
		g.let[room] = make(chan struct{})
	}
	return g.let[room]
}

func (g *settlementGate) letGo(rooms ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, room := range rooms {
		close(g.of(room))
	}
}

func (g *settlementGate) order() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.entered)
}

func (g *settlementGate) counts() (running, most int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running, g.most
}

func (g *settlementGate) awaitEach(t *testing.T, service *Service, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("each of %d settlements to run or to wait for its place", want), func() (string, bool) {
		running, _ := g.counts()
		if running > settlementsAtOnce {
			t.Fatalf("%d settlements run at one time, want at most %d", running, settlementsAtOnce)
		}
		waiting := settlementsWaiting(service)
		return fmt.Sprintf("%d run, %d wait", running, waiting), running+waiting == want
	})
}

func (g *settlementGate) requireLimit(t *testing.T) {
	t.Helper()
	if _, most := g.counts(); most != settlementsAtOnce {
		t.Fatalf("%d settlements ran at one time, want %d", most, settlementsAtOnce)
	}
}

func oweDocument(t *testing.T, service *Service, number int) string {
	t.Helper()
	document := createIssueDocument(t, service.store, number, "# Before")
	seedServiceText(t, service, document, "# Owed\n\nText.\n")
	return document
}

func stillOwed(t *testing.T, database *store.Store, documents []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select artifact_id::text from doc_settlements_pending where artifact_id = any($1::uuid[])
	`, documents)
	if err != nil {
		t.Fatalf("read the owed documents: %v", err)
	}
	defer rows.Close()
	var owed []string
	for rows.Next() {
		var document string
		if err := rows.Scan(&document); err != nil {
			t.Fatalf("scan an owed document: %v", err)
		}
		owed = append(owed, document)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owed documents: %v", err)
	}
	return owed
}

func awaitNoneOwed(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("each of %d documents to be settled", len(documents)), func() (int, bool) {
		owed := len(stillOwed(t, database, documents))
		return owed, owed == 0
	})
}

func newSlotService(t *testing.T, database *store.Store, fake *clocktest.Fake) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = time.Hour, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.pause(context.Background())
	return service
}

func TestAtMostFourSettlementsRunHoweverTheyStart(t *testing.T) {
	t.Parallel()
	const byTimer, byLastBrowser, closes, perClose = 120, 40, 8, 5
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	var timers, lastBrowsers, closed []string
	for number := 1; number <= byTimer; number++ {
		timers = append(timers, oweDocument(t, service, number))
	}
	for number := 1; number <= byLastBrowser; number++ {
		lastBrowsers = append(lastBrowsers, oweDocument(t, service, 1000+number))
		service.scheduleSettle(lastBrowsers[number-1])
	}
	for number := 1; number <= closes; number++ {
		for range perClose {
			closed = append(closed, oweDocument(t, service, 2000+number))
		}
	}
	all := append(append(append([]string{}, timers...), lastBrowsers...), closed...)
	gate := gateSettlements(t, service)

	var started sync.WaitGroup
	closeErrs := make(chan error, closes)
	own := func() context.Context { return poolguard.WithTransactionTracking(testwait.Context(t)) }
	for number := 1; number <= closes; number++ {
		go func() { closeErrs <- service.SettleIssueDocuments(own(), fmt.Sprintf("DOC-%d", 2000+number)) }()
	}
	for _, document := range lastBrowsers {
		started.Go(func() { service.settleLastPeer(own(), document) })
	}
	for _, document := range timers {
		service.SettleNow(document)
	}
	gate.awaitEach(t, service, byTimer+byLastBrowser+closes)
	gate.requireLimit(t)
	gate.open()

	for range closes {
		if err := testwait.Receive(t, "an issue's close to settle its documents", closeErrs); err != nil {
			t.Errorf("settle a closing issue's documents: %v", err)
		}
	}
	testwait.Returns(t, "the settlements of the last browsers to return", started.Wait)
	awaitNoneOwed(t, database, all)
	gate.requireLimit(t)
}

func TestAStoppingProcessSettlesFourAtATimeAndLeavesTheRestToTheNext(t *testing.T) {
	t.Parallel()
	const documents, settledFirst = 200, 12
	database := storetest.Open(t)
	fake := clocktest.New(time.Now())
	service := newSlotService(t, database, fake)
	var all []string
	for number := 1; number <= documents; number++ {
		all = append(all, oweDocument(t, service, number))
		service.scheduleSettle(all[number-1])
	}
	gate := gateSettlements(t, service)

	stopped := make(chan error, 1)
	go func() { stopped <- service.Shutdown(testwait.Context(t)) }()
	gate.awaitEach(t, service, documents)
	gate.requireLimit(t)
	first := gate.order()[:settlementsAtOnce]
	for len(first) < settledFirst {
		gate.letGo(first[len(first)-settlementsAtOnce:]...)
		first = testwait.Until(t, "the next settlements to run", func() ([]string, bool) {
			entered := gate.order()
			return entered, len(entered) == len(first)+settlementsAtOnce
		})
	}
	gate.letGo(first[len(first)-settlementsAtOnce:]...)
	testwait.Until(t, fmt.Sprintf("the first %d documents to be settled", settledFirst), func() (int, bool) {
		settled := documents - len(stillOwed(t, database, all))
		return settled, settled == settledFirst
	})
	gate.awaitEach(t, service, documents-settledFirst)
	fake.Advance(ShutdownDrainBudget)
	gate.open()
	if err := testwait.Receive(t, "the process to stop", stopped); err != nil {
		t.Fatalf("stop the process: %v", err)
	}
	gate.requireLimit(t)

	owed := map[string]bool{}
	for _, document := range stillOwed(t, database, all) {
		owed[document] = true
	}
	if len(owed) == 0 {
		t.Fatal("the stop settled each document, so nothing was left for the next process")
	}
	for _, document := range all {
		if !owed[document] && !gate.committed[document] {
			t.Errorf("document %s owes no settlement, and none of it was stored", document)
		}
	}

	next := newSlotService(t, storetest.SecondProcess(t, database), clocktest.New(time.Now()))
	next.settle = time.Millisecond
	nextGate := gateSettlements(t, next)
	nextGate.open()
	testwait.Until(t, "the next process to settle what is left", func() (int, bool) {
		if err := next.resumeOwedSettlements(context.Background(), 0); err != nil {
			t.Fatalf("resume the owed settlements: %v", err)
		}
		next.clock.(*clocktest.Fake).Advance(time.Millisecond)
		left := len(stillOwed(t, database, all))
		return left, left == 0
	})
	if _, most := nextGate.counts(); most > settlementsAtOnce {
		t.Fatalf("%d settlements ran at one time in the next process, want at most %d", most, settlementsAtOnce)
	}
}

func beginIssueWrite(ctx context.Context, database *store.Store, issue string) (pgx.Tx, error) {
	return database.Pool.BeginInTurn(store.WithTurnRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
}

func holdIssue(t *testing.T, database *store.Store, issue string) (commit func()) {
	t.Helper()
	tx, err := beginIssueWrite(context.Background(), database, issue)
	if err != nil {
		t.Fatalf("begin the write that holds %s: %v", issue, err)
	}
	commit = sync.OnceFunc(func() {
		if err := tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the write that holds %s: %v", issue, err)
		}
	})
	testcleanup.Add(t, commit)
	return commit
}

func holdIssuesElsewhere(t *testing.T, database *store.Store, issues ...string) (release func()) {
	t.Helper()
	tx, err := storetest.SecondProcess(t, database).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the other process's transaction: %v", err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	owners := make([]store.Owner, len(issues))
	for index, issue := range issues {
		owners[index] = store.IssueOwner(issue)
	}
	if err := store.LockOwners(context.Background(), tx, owners...); err != nil {
		t.Fatalf("lock %v in the other process: %v", issues, err)
	}
	return release
}

func keepIssueBusy(t *testing.T, database *store.Store, issue string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var writers sync.WaitGroup
	for range 3 {
		writers.Go(func() {
			own := poolguard.ForConcurrentWorker(ctx)
			for ctx.Err() == nil {
				tx, err := beginIssueWrite(own, database, issue)
				if err == nil {
					err = tx.Commit(context.Background())
				}
				if err != nil && ctx.Err() == nil {
					t.Errorf("a write that keeps %s busy: %v", issue, err)
					return
				}
			}
		})
	}
	stop = sync.OnceFunc(func() {
		cancel()
		writers.Wait()
	})
	testcleanup.Add(t, stop)
	return stop
}

func awaitSlots(t *testing.T, service *Service, what string, wantRunning, wantKept, wantWaiting, wantInMemory int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		slots := service.settlementSlots
		slots.mu.Lock()
		running, kept, waiting := slots.running, len(slots.kept), len(slots.waiting)
		slots.mu.Unlock()
		inMemory := service.store.Pool.WritersInMemoryForTest()
		return fmt.Sprintf("%d run, %d of them kept, %d wait for a slot, %d writers in memory", running, kept, waiting, inMemory),
			running == wantRunning && kept == wantKept && waiting == wantWaiting && inMemory == wantInMemory
	})
}

func TestASettlementWithoutAPlaceHoldsUpNoWriteOfItsIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	service.settlementLimits.giveWay = 300 * time.Millisecond
	waits := oweDocument(t, service, 1)
	var others []string
	for number := 2; number < 2+settlementsAtOnce; number++ {
		others = append(others, oweDocument(t, service, number))
	}
	all := append([]string{waits}, others...)
	gate := gateSettlements(t, service)
	gate.letGo(waits)

	commit := holdIssue(t, database, "DOC-1")
	service.SettleNow(waits)
	awaitSlots(t, service, "the settlement to give its place back while a write is at work on its issue", 0, 0, 0, 1)
	for _, other := range others {
		service.SettleNow(other)
	}
	awaitSlots(t, service, "the settlement to ask for a place of its own while four others run", settlementsAtOnce, 0, 1, 1)
	written := make(chan error, 1)
	go func() {
		tx, err := beginIssueWrite(context.Background(), database, "DOC-1")
		if err == nil {
			err = tx.Commit(context.Background())
		}
		written <- err
	}()
	awaitSlots(t, service, "a later write to wait behind the first", settlementsAtOnce, 0, 1, 2)
	commit()
	if err := testwait.Receive(t, "the later write to be stored while the settlement waits for its place", written); err != nil {
		t.Fatalf("a write to the issue whose settlement waits: %v", err)
	}
	if owed := stillOwed(t, database, all); len(owed) != len(all) {
		t.Fatalf("%d documents owe their settlement, want each of %d", len(owed), len(all))
	}
	gate.open()
	awaitNoneOwed(t, database, all)
	gate.requireLimit(t)
}

func TestABusyIssueLeavesPlacesForTheSettlementsOfOthers(t *testing.T) {
	t.Parallel()
	const owed = 5
	for _, row := range []struct {
		name                             string
		giveWay                          time.Duration
		running, kept, waiting, inMemory int
	}{
		{"while its settlements give way", time.Hour, 0, 0, 0, owed},
		{"once its settlements no longer give way", 100 * time.Millisecond, 1, 1, owed - 1, owed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service := newSlotService(t, database, clocktest.New(time.Now()))
			service.settlementLimits.giveWay = row.giveWay
			var busy []string
			for range owed {
				busy = append(busy, oweDocument(t, service, 1))
			}
			other := oweDocument(t, service, 2)
			commit := holdIssue(t, database, "DOC-1")
			for _, document := range busy {
				service.SettleNow(document)
			}
			awaitSlots(t, service, "the busy issue's settlements to wait for it", row.running, row.kept, row.waiting, row.inMemory)

			service.SettleNow(other)
			awaitNoneOwed(t, database, []string{other})
			if left := stillOwed(t, database, busy); len(left) != owed {
				t.Fatalf("%d documents of the busy issue owe their settlement, want %d", len(left), owed)
			}
			if row.kept > 0 {
				defer keepIssueBusy(t, database, "DOC-1")()
			}
			commit()
			awaitNoneOwed(t, database, busy)
		})
	}
}

func TestADocumentWrittenEveryThreeSecondsOnABusyIssueIsSettled(t *testing.T) {
	t.Parallel()
	const between, giveWay = 3 * time.Second, time.Minute
	database := storetest.Open(t)
	fake := clocktest.New(time.Now())
	service := newSlotService(t, database, fake)
	service.settlementLimits.giveWay = giveWay
	document := oweDocument(t, service, 1)
	service.settle = 0
	before, _, _ := latestDocumentVersion(t, database, document)
	defer keepIssueBusy(t, database, "DOC-1")()
	writes := 0
	writtenAndSettled := func() bool {
		writeThroughLedger(t, service, document, model.Actor{Kind: "user", ID: "alice"}, fmt.Sprintf("write%d\n", writes), withoutVersion)
		writes++
		after, _, _ := latestDocumentVersion(t, database, document)
		return after > before
	}
	for began := fake.Now(); fake.Now().Sub(began) <= giveWay; fake.Advance(between) {
		if writtenAndSettled() {
			return
		}
	}
	if waits := waitingSettlement(service, document); waits != nil {
		if left := giveWay - fake.Now().Sub(waits.slot.place.since); left > 0 {
			t.Fatalf("after %d writes, one every %v, the document's settlement lets each write of the busy issue go first for %v more, want it to keep its place", writes, between, left)
		}
	}
	testwait.Until(t, "the document to be settled while writes to it and to its issue go on", func() (int, bool) {
		settled := writtenAndSettled()
		return writes, settled
	})
}

func TestAnOvertakenSettlementLeavesItsPlaceToTheDocumentsNextOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	first, second := oweDocument(t, service, 1), oweDocument(t, service, 2)
	var others []string
	for number := 3; number < 3+settlementsAtOnce; number++ {
		others = append(others, oweDocument(t, service, number))
	}
	all := append([]string{first, second}, others...)
	gate := gateSettlements(t, service)
	for _, other := range others {
		service.SettleNow(other)
	}
	gate.awaitEach(t, service, settlementsAtOnce)
	service.SettleNow(first)
	gate.awaitEach(t, service, settlementsAtOnce+1)
	place := service.room(first).settlementPlace
	service.SettleNow(second)
	gate.awaitEach(t, service, settlementsAtOnce+2)

	overtaken := waitingSettlement(service, first)
	service.SettleNow(first)
	testwait.Until(t, "the first document's next settlement to wait in place of the overtaken one", func() (string, bool) {
		state := service.lockState(first)
		defer service.unlockState(first, state)
		return fmt.Sprintf("%d settlements of the document", state.settling),
			state.settling == 1 && state.settlementWaiting != nil && state.settlementWaiting != overtaken
	})
	gate.awaitEach(t, service, settlementsAtOnce+2)
	if kept := waitingSettlement(service, first).slot.place; kept != place {
		t.Fatalf("the document's next settlement has the place %+v, want the overtaken one's %+v", kept, place)
	}
	gate.letGo(others[0])
	next := testwait.Until(t, "a waiting settlement to run", func() ([]string, bool) {
		entered := gate.order()
		return entered, len(entered) > settlementsAtOnce
	})[settlementsAtOnce]
	if next != first {
		t.Fatalf("the settlement of %s ran next, want that of %s, whose document waited longer", next, first)
	}
	gate.open()
	awaitNoneOwed(t, database, all)
}

func waitingSettlement(service *Service, room string) *settlement {
	state := service.lockState(room)
	defer service.unlockState(room, state)
	return state.settlementWaiting
}

func runningSettlement(service *Service, room string) *settlement {
	state := service.lockState(room)
	defer service.unlockState(room, state)
	return state.settlementRunning
}

func TestSettlementsAndWritesTogetherWaitForOtherProcessesOnEightConnections(t *testing.T) {
	t.Parallel()
	const places = 8
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	service.settlementLimits.giveWay = 100 * time.Millisecond
	var issues, owed []string
	for number := 1; number <= places+settlementsAtOnce; number++ {
		issues = append(issues, fmt.Sprintf("DOC-%d", number))
		if number > places {
			owed = append(owed, oweDocument(t, service, number))
		} else {
			createIssueDocument(t, database, number, "# Held")
		}
	}
	release := holdIssuesElsewhere(t, database, issues...)
	written := make(chan error, places)
	for _, issue := range issues[:places] {
		go func() {
			tx, err := beginIssueWrite(context.Background(), database, issue)
			if err == nil {
				err = tx.Commit(context.Background())
			}
			written <- err
		}()
	}
	testwait.Until(t, "each write to stand in Postgres's line", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting == places
	})
	for _, document := range owed {
		service.SettleNow(document)
	}
	awaitSlots(t, service, "each settlement to keep a slot and wait in memory for a place", settlementsAtOnce, settlementsAtOnce, 0, settlementsAtOnce)
	for range 50 {
		if waiting, _ := storetest.OwnerLockWaiters(t, database); waiting > places {
			t.Fatalf("%d connections of the process wait for an owner's lock, want at most %d", waiting, places)
		}
	}
	release()
	for range places {
		if err := testwait.Receive(t, "a write to be stored once its issue is free", written); err != nil {
			t.Errorf("a write behind another process: %v", err)
		}
	}
	awaitNoneOwed(t, database, owed)
}

func TestAnIssuesCloseWaitsThreeSecondsInAllForItsSettlements(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, service *Service) (release func())
	}{
		{"for a place", func(t *testing.T, service *Service) func() {
			gate := gateSettlements(t, service)
			var others []string
			for number := 2; number < 2+settlementsAtOnce; number++ {
				others = append(others, oweDocument(t, service, number))
			}
			for _, other := range others {
				service.SettleNow(other)
			}
			gate.awaitEach(t, service, settlementsAtOnce)
			return gate.open
		}},
		{"for the issue's lock", func(t *testing.T, service *Service) func() {
			service.settlementLimits.giveWay = time.Millisecond
			return holdIssuesElsewhere(t, service.store, "DOC-1")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			fake := clocktest.New(time.Now())
			service := newSlotService(t, database, fake)
			owed := []string{oweDocument(t, service, 1), oweDocument(t, service, 1)}
			release := row.hold(t, service)

			closed := settleInBackground(t, service)
			waits := testwait.Until(t, "the close to wait for its first settlement", func() (*settlement, bool) {
				for _, document := range owed {
					if waiting := waitingSettlement(service, document); waiting != nil {
						return waiting, true
					}
				}
				return nil, false
			})
			fake.Advance(issueSettleBudget - time.Nanosecond)
			if cause, _ := waits.limit.ended(); cause != nil {
				t.Fatalf("the close gave its settlement up before %v: %v", issueSettleBudget, cause)
			}
			fake.Advance(time.Nanosecond)
			if err := testwait.Receive(t, "the close to go on after its wait", closed); err == nil {
				t.Fatal("the close reports each document settled")
			}
			if left := stillOwed(t, database, owed); len(left) != len(owed) {
				t.Fatalf("%d documents of the issue are still owed, want %d", len(left), len(owed))
			}
			for _, document := range owed {
				if settlementUnderway(service, document) {
					t.Errorf("a settlement of document %s is armed or runs after the close", document)
				}
			}
			release()
			testwait.Until(t, "the pass of each minute to settle what the close left", func() (int, bool) {
				if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
					t.Fatalf("resume the owed settlements: %v", err)
				}
				fake.Advance(time.Hour)
				left := len(stillOwed(t, database, owed))
				return left, left == 0
			})
		})
	}
}

func TestAnIssuesCloseDoesNotWaitToTryTheLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	service.settlementLimits.giveWay = time.Hour
	document := oweDocument(t, service, 1)
	commit := holdIssue(t, database, "DOC-1")
	closed := settleInBackground(t, service)
	awaitSlots(t, service, "the close's settlement to stand in line at once", 1, 1, 0, 1)
	written := make(chan error, 1)
	go func() {
		tx, err := beginIssueWrite(context.Background(), database, "DOC-1")
		if err == nil {
			if owed := stillOwedErr(database, document); owed != nil {
				err = owed
			}
			err = errors.Join(err, tx.Commit(context.Background()))
		}
		written <- err
	}()
	awaitSlots(t, service, "a later write to wait behind the close's settlement", 1, 1, 0, 2)
	commit()
	if err := testwait.Receive(t, "the close to settle its document", closed); err != nil {
		t.Fatalf("settle the closing issue's document: %v", err)
	}
	if err := testwait.Receive(t, "the later write", written); err != nil {
		t.Fatalf("the write behind the close's settlement: %v", err)
	}
}

func stillOwedErr(database *store.Store, document string) error {
	owed, err := settlementPending(poolguard.ForConcurrentWorker(context.Background()), database.Pool, document)
	if err != nil {
		return err
	}
	if owed {
		return errors.New("the write went before the settlement that stood in line first")
	}
	return nil
}

func TestALoadGoesOnWhenTheSettlementThatBeganItLeaves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle func(*Service, string)
		leave  func(*Service, *clocktest.Fake, string)
		cause  error
	}{
		{"for a newer one", func(service *Service, document string) { service.SettleNow(document) },
			func(service *Service, _ *clocktest.Fake, document string) { service.SettleNow(document) }, errSettlementOvertaken},
		{"after the 3 s of an issue's close", func(service *Service, document string) {
			_ = service.settleOwedNow(context.Background(), document, &settlementWait{left: issueSettleBudget})
		}, func(_ *Service, fake *clocktest.Fake, _ string) { fake.Advance(issueSettleBudget) }, errSettlementWaited},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			fake := clocktest.New(time.Now())
			service := newSlotService(t, database, fake)
			document := oweDocument(t, service, 1)
			waitForLandedAppends(t, service, document)
			closeDocumentRoom(t, service, document)

			loading, goOn := make(chan struct{}), make(chan struct{})
			var held atomic.Bool
			service.afterLoadDeletesRead = func(string) {
				if held.CompareAndSwap(false, true) {
					close(loading)
					<-goOn
				}
			}
			release := sync.OnceFunc(func() { close(goOn) })
			testcleanup.Add(t, release)
			var settling sync.WaitGroup
			testcleanup.Add(t, settling.Wait)
			settling.Go(func() { row.settle(service, document) })
			testwait.Receive(t, "the settlement to load its document", loading)
			loads := waitingSettlement(service, document)
			read := make(chan error, 1)
			go func() { read <- service.warmLiveDocument(context.Background(), document) }()
			testwait.Span(t, 200*time.Millisecond, "the reader has to wait for the load that the settlement began")

			row.leave(service, fake, document)
			testwait.Receive(t, "the settlement to leave while its document loads", loads.over)
			if cause, _ := loads.limit.ended(); !errors.Is(cause, row.cause) {
				t.Fatalf("the settlement left for %v, want %v", cause, row.cause)
			}
			release()
			if err := testwait.Receive(t, "the reader to have the document", read); err != nil {
				t.Fatalf("read a document whose settlement left during its load: %v", err)
			}
			settling.Wait()
			service.SettleNow(document)
			awaitNoneOwed(t, database, []string{document})
		})
	}
}

func TestACloseWhoseWaitIsSpentSettlesWhatIsFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	free, held := oweDocument(t, service, 1), oweDocument(t, service, 2)
	holdIssuesElsewhere(t, database, "DOC-2")
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	if err := service.settleOwedNow(ctx, free, &settlementWait{}); err != nil {
		t.Errorf("settle a document that nothing holds: %v", err)
	}
	if err := service.settleOwedNow(ctx, held, &settlementWait{}); !errors.Is(err, errSettlementWaited) {
		t.Errorf("settle a document whose issue is held: %v, want %v", err, errSettlementWaited)
	}
	if owed := stillOwed(t, database, []string{free, held}); len(owed) != 1 || owed[0] != held {
		t.Errorf("%v are owed, want %s alone", owed, held)
	}
}

func TestAClosingDocumentWaitsForItsSettlementWithoutAConnectionAndHoldsUpNoOtherIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newSlotService(t, database, clocktest.New(time.Now()))
	holdRoomsResident(t, service)
	settles, other := oweDocument(t, service, 1), oweDocument(t, service, 2)
	for _, document := range []string{settles, other} {
		if err := service.warmLiveDocument(context.Background(), document); err != nil {
			t.Fatalf("open document %s: %v", document, err)
		}
	}
	locked, let := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(let) })
	testcleanup.Add(t, letGo)
	service.afterSettleLock = func(room string) {
		if room == settles {
			close(locked)
			<-let
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, settles)
	}()
	testwait.Receive(t, "the settlement to have its document's lock", locked)
	waits := make(chan struct{})
	reached := sync.OnceFunc(func() { close(waits) })
	service.awaitingSettlement = func(room string) {
		if room == settles {
			reached()
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key in ('DOC-1', 'DOC-2')`); err != nil {
		t.Fatalf("close the issues: %v", err)
	}
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		service.issueOpenChanged(context.Background(), "DOC-1")
		service.issueOpenChanged(context.Background(), "DOC-2")
	}()
	testwait.Receive(t, "the handler of closed issues to go on while a settlement runs", handled)
	testwait.Until(t, "the other issue's document to close", func() (bool, bool) {
		open := roomResident(service, other)
		return open, !open
	})
	testwait.Receive(t, "the close of the settling document to wait for its settlement", waits)
	if !roomResident(service, settles) {
		t.Fatal("the document closed while its settlement ran")
	}
	testwait.Until(t, "the settlement's connection to be the only one in use", func() (int32, bool) {
		inUse := database.Pool.Stat().AcquiredConns()
		return inUse, inUse == 1
	})
	letGo()
	testwait.Receive(t, "the settlement to end", settled)
	testwait.Until(t, "the settled document to close", func() (bool, bool) {
		open := roomResident(service, settles)
		return open, !open
	})
}
