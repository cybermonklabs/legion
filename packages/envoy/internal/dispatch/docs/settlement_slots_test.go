//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const settlementsAtOnce = 4

func settlementsWaiting(service *Service) int {
	return 0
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

func oweSettlements(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_settlements_pending (artifact_id) select unnest($1::uuid[]) on conflict do nothing
	`, documents); err != nil {
		t.Fatalf("mark %d documents owed: %v", len(documents), err)
	}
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
		timers = append(timers, createIssueDocument(t, database, number, "# Timer"))
	}
	for number := 1; number <= byLastBrowser; number++ {
		lastBrowsers = append(lastBrowsers, createIssueDocument(t, database, 1000+number, "# Last browser"))
	}
	for number := 1; number <= closes; number++ {
		for range perClose {
			closed = append(closed, createIssueDocument(t, database, 2000+number, "# Close"))
		}
	}
	all := append(append(append([]string{}, timers...), lastBrowsers...), closed...)
	oweSettlements(t, database, all)
	gate := gateSettlements(t, service)

	for _, document := range lastBrowsers {
		service.scheduleSettle(document)
	}
	var started sync.WaitGroup
	closeErrs := make(chan error, closes)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	for number := 1; number <= closes; number++ {
		go func() { closeErrs <- service.SettleIssueDocuments(ctx, fmt.Sprintf("DOC-%d", 2000+number)) }()
	}
	for _, document := range lastBrowsers {
		started.Go(func() { service.settleLastPeer(ctx, document) })
	}
	for _, document := range timers {
		service.settleAfter(document, 0)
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
		all = append(all, createIssueDocument(t, database, number, "# Owed"))
	}
	oweSettlements(t, database, all)
	gate := gateSettlements(t, service)
	for _, document := range all {
		service.scheduleSettle(document)
	}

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
