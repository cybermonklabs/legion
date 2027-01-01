//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fourAtATime = 4

type settlementGate struct {
	mu            sync.Mutex
	running, most int
	oneMayGo      chan struct{}
	open          func()
}

func gateSettlements(t *testing.T, service *Service) *settlementGate {
	t.Helper()
	opened := make(chan struct{})
	gate := &settlementGate{oneMayGo: make(chan struct{}), open: sync.OnceFunc(func() { close(opened) })}
	service.afterSettleWarm = func(string) {
		gate.count(1)
		defer gate.count(-1)
		select {
		case <-gate.oneMayGo:
		case <-opened:
		}
	}
	testcleanup.Add(t, gate.open)
	return gate
}

func (g *settlementGate) count(change int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running += change
	g.most = max(g.most, g.running)
}

func (g *settlementGate) awaitRunning(t *testing.T, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d settlements to run", want), func() (int, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.running, g.running == want
	})
}

func (g *settlementGate) letOneGo(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "one settlement to go on", func() { g.oneMayGo <- struct{}{} })
}

func (g *settlementGate) requireFourAtMost(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.most != fourAtATime {
		t.Fatalf("%d settlements ran at one time, want %d", g.most, fourAtATime)
	}
}

func oweSettlements(t *testing.T, service *Service, count int) []string {
	t.Helper()
	service.SetFormGate(formKept)
	documents := make([]string, count)
	for index := range documents {
		documents[index] = createIssueDocument(t, service.store, index+1, "# Before")
		seedServiceText(t, service, documents[index], "# Owed\n\nText.\n")
	}
	return documents
}

func TestAtMostFourSettlementsRunHoweverTheyStart(t *testing.T) {
	t.Parallel()
	const byTimer, byLastBrowser, closes = 6, 4, 3
	deps := testServiceDeps(storetest.Open(t))
	deps.Settle, deps.IssueSettleBudget = time.Hour, time.Minute
	service := newSeamService(t, deps)
	documents := oweSettlements(t, service, byTimer+byLastBrowser+closes)
	gate := gateSettlements(t, service)

	var started sync.WaitGroup
	for index, document := range documents {
		switch {
		case index < byTimer:
			armSettlement(service, document)
		case index < byTimer+byLastBrowser:
			service.scheduleSettle(document)
			started.Go(func() { service.settleLastPeer(context.Background(), document) })
		default:
			started.Go(func() {
				if err := service.SettleIssueDocuments(context.Background(), fmt.Sprintf("DOC-%d", index+1)); err != nil {
					t.Errorf("settle the documents of a closing issue: %v", err)
				}
			})
		}
	}
	for left := len(documents); left > 0; left-- {
		gate.awaitRunning(t, min(left, fourAtATime))
		gate.letOneGo(t)
	}
	testwait.Returns(t, "the closes and the last browsers", started.Wait)
	awaitSettled(t, service, "each document", documents...)
	gate.requireFourAtMost(t)
}

func TestAStoppingProcessSettlesFourAtATimeAndLeavesTheRestToTheNext(t *testing.T) {
	t.Parallel()
	const count, settled = 12, 4
	database := storetest.Open(t)
	fake := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = time.Hour, fake
	service := newSeamService(t, deps)
	service.compactions.pause(context.Background())
	documents := oweSettlements(t, service, count)
	for _, document := range documents {
		service.scheduleSettle(document)
	}
	gate := gateSettlements(t, service)

	stopped := make(chan error, 1)
	go func() { stopped <- service.Shutdown(testwait.Context(t)) }()
	for range settled {
		gate.awaitRunning(t, fourAtATime)
		gate.letOneGo(t)
	}
	testwait.Until(t, "the first documents to be settled", func() (int, bool) {
		left := len(owingOf(t, service, documents))
		return left, left == count-settled
	})
	gate.awaitRunning(t, fourAtATime)
	fake.Advance(ShutdownDrainBudget)
	gate.open()
	if err := testwait.Receive(t, "the process to stop", stopped); err != nil {
		t.Fatalf("stop the process: %v", err)
	}
	gate.requireFourAtMost(t)
	if left := owingOf(t, service, documents); len(left) != count-settled {
		t.Fatalf("%d documents owe their settlement after the stop, want %d", len(left), count-settled)
	}

	next := newSeamService(t, testServiceDeps(storetest.SecondProcess(t, database)))
	next.SetFormGate(formKept)
	if err := next.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume the owed settlements: %v", err)
	}
	awaitSettled(t, next, "the next process to settle the rest", documents...)
}

func TestACloseWaitsNoLongerThanItsTimeForItsSettlement(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(t *testing.T, service *Service, others []string) (release func()){
		"while four others run": func(t *testing.T, service *Service, others []string) func() {
			gate := gateSettlements(t, service)
			for _, other := range others {
				armSettlement(service, other)
			}
			gate.awaitRunning(t, fourAtATime)
			return gate.open
		},
		"while a write holds its issue": func(t *testing.T, service *Service, _ []string) func() {
			return storetest.HoldInTurn(t, service.store, store.IssueOwner("DOC-5"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deps := testServiceDeps(storetest.Open(t))
			deps.Settle, deps.IssueSettleBudget = time.Hour, 100*time.Millisecond
			service := newSeamService(t, deps)
			documents := oweSettlements(t, service, fourAtATime+1)
			release := hold(t, service, documents[:fourAtATime])
			closed := documents[fourAtATime]
			if err := service.SettleIssueDocuments(context.Background(), "DOC-5"); !errors.Is(err, store.ErrStepWaited) {
				t.Fatalf("the settlement of a closing issue ended with %v, want %v", err, store.ErrStepWaited)
			}
			if !settlementUnderway(service, closed) {
				t.Fatal("no timer settles the document later")
			}
			release()
			armSettlement(service, closed)
			awaitSettled(t, service, "the document that the close left", closed)
		})
	}
}

func TestASettlementWaitsForItsIssueWithoutAConnection(t *testing.T) {
	t.Parallel()
	deps := testServiceDeps(storetest.Open(t))
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	document := oweSettlements(t, service, 1)[0]
	storetest.RequireWaitWithoutConnection(t, service.store, store.IssueOwner("DOC-1"), "a settlement", func(context.Context) error {
		settleCurrentGeneration(t, service, document)
		return nil
	})
	if left := owingOf(t, service, []string{document}); len(left) != 0 {
		t.Fatal("the document still owes its settlement")
	}
}
