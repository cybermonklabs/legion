//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	service.settlementLimits.deadline, service.settlementLimits.hold = time.Hour, time.Hour
	service.afterSettleRead = func(string) {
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
			further := createIssueDocument(t, service.store, fourAtATime+1, "# Before")
			seedServiceText(t, service, further, "# Owed too\n\nText.\n")
			release := hold(t, service, documents[:fourAtATime])
			closed := documents[fourAtATime]
			ctx, left := WithOneSettlementWait(context.Background()), deps.IssueSettleBudget
			for try, most := range []time.Duration{2 * deps.IssueSettleBudget, deps.IssueSettleBudget} {
				if err := service.SettleIssueDocuments(ctx, "DOC-5"); !errors.Is(err, store.ErrStepWaited) {
					t.Fatalf("try %d of a close settled its documents with %v, want %v", try+1, err, store.ErrStepWaited)
				}
				waited := left - settlementWaitOf(ctx).left
				left -= waited
				if left > 0 || waited >= most {
					t.Fatalf("try %d of a close waited %s for the two documents and left %s, want less than %s and no time left", try+1, waited, left, most)
				}
			}
			for index, document := range []string{closed, further} {
				if !settlementUnderway(service, document) {
					t.Fatalf("no timer settles document %d of the issue later", index+1)
				}
			}
			release()
			armSettlement(service, closed)
			armSettlement(service, further)
			awaitSettled(t, service, "the documents that the close left", closed, further)
		})
	}
}

func TestASettlementThatWaitsForAPlaceKeepsItsTime(t *testing.T) {
	t.Parallel()
	l := newSettledDocument(t)
	l.settlesOnlyWhenTold()
	l.edit(t, replaceRun("start", "start edited"))
	before, places := l.version(t), l.service.settleLines.places
	for range settlementsAtOnce {
		places <- struct{}{}
	}
	settled := make(chan settleOutcome, 1)
	ctx := withSettlementWait(context.Background(), &settlementWait{left: 2 * time.Hour})
	go func() { settled <- settleAtOnce(ctx, l.service, l.document) }()
	l.fake.AwaitArmedAt(t, "the settlement to wait for a place", l.fake.Now().Add(2*time.Hour))
	l.fake.Advance(2 * l.service.settlementLimits.deadline)
	for range settlementsAtOnce {
		<-places
	}
	outcome := testwait.Receive(t, "the settlement that got a place", settled)
	if after := l.version(t); outcome.err != nil || after != before+1 {
		t.Fatalf("after a wait of two minutes for a place the settlement ended with %v, and the document has version %d, want version %d", outcome.err, after, before+1)
	}
}

func TestSettlementsThatWaitForTheirIssuesKeepNoneOfAnotherWaiting(t *testing.T) {
	t.Parallel()
	for name, keepBusy := range map[string]func(t *testing.T, database *store.Store, owner store.Owner) (release func()){
		"while a write holds each": func(t *testing.T, database *store.Store, owner store.Owner) func() {
			return storetest.HoldInTurn(t, database, owner)
		},
		"while writes follow each other at each": keepWriting,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deps := testServiceDeps(storetest.Open(t))
			deps.Settle = time.Hour
			service := newSeamService(t, deps)
			service.settlementLimits.deadline = time.Hour
			holdRoomsResident(t, service)
			limits := service.store.Pool.TurnLimits()
			limits.GiveWay = time.Hour
			service.store.Pool.SetTurnLimitsForTest(limits)
			documents := oweSettlements(t, service, fourAtATime+2)
			for _, document := range documents {
				if err := service.warmLiveDocument(t.Context(), document); err != nil {
					t.Fatalf("open %s, since a settlement that must load its document takes its place first: %v", document, err)
				}
			}
			busy, free := documents[:fourAtATime+1], documents[fourAtATime+1]
			var issues []store.Owner
			var releases []func()
			for index, document := range busy {
				issue := store.IssueOwner(fmt.Sprintf("DOC-%d", index+1))
				issues, releases = append(issues, issue), append(releases, keepBusy(t, service.store, issue))
				armSettlement(service, document)
			}
			testwait.Until(t, "a settlement to wait at each busy issue", func() (waiting int, all bool) {
				for _, issue := range issues {
					givingWay, placed := service.store.Pool.StepsWaitingForOwnerForTest(issue)
					waiting += min(1, givingWay+placed)
				}
				return waiting, waiting == len(issues)
			})
			armSettlement(service, free)
			awaitSettled(t, service, "the document of the free issue, while the others wait", free)
			if left := len(owingOf(t, service, busy)); left != len(busy) {
				t.Fatalf("%d documents of busy issues owe their settlement, want all %d", left, len(busy))
			}
			for _, release := range releases {
				release()
			}
			awaitSettled(t, service, "the documents of the issues that were busy", busy...)
		})
	}
}

func keepWriting(t *testing.T, database *store.Store, owner store.Owner) (release func()) {
	t.Helper()
	begin := func() (asked <-chan struct{}, begun <-chan pgx.Tx) {
		knows, answer := make(chan struct{}), make(chan pgx.Tx, 1)
		know := sync.OnceFunc(func() { close(knows) })
		go func() {
			defer know()
			tx, err := database.Pool.BeginInTurn(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				defer know()
				return store.LockOwner(ctx, tx, owner)
			})
			if err != nil {
				t.Errorf("write to %s: %v", owner.LockKey(), err)
			}
			answer <- tx
		}()
		return knows, answer
	}
	stopping, ended, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
	holds := sync.OnceFunc(func() { close(held) })
	go func() {
		defer close(ended)
		defer holds()
		_, begun := begin()
		for tx := <-begun; tx != nil; tx = <-begun {
			holds()
			var asked <-chan struct{}
			select {
			case <-stopping:
				_ = tx.Rollback(context.Background())
				return
			default:
				asked, begun = begin()
			}
			<-time.After(50 * time.Millisecond)
			<-asked
			if err := tx.Rollback(context.Background()); err != nil {
				t.Errorf("end a write to %s: %v", owner.LockKey(), err)
			}
		}
	}()
	release = sync.OnceFunc(func() { close(stopping); <-ended })
	testcleanup.Add(t, release)
	testwait.Receive(t, "the first write to hold "+owner.LockKey(), held)
	return release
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
