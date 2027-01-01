//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const lineSettle = 200 * time.Millisecond

func owingOf(t *testing.T, service *Service, documents []string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select artifact_id::text from doc_settlements_pending where artifact_id = any($1::uuid[]) order by artifact_id`, documents)
	if err != nil {
		t.Fatalf("read the documents that owe a settlement: %v", err)
	}
	owing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents that owe a settlement: %v", err)
	}
	return owing
}

func awaitSettled(t *testing.T, service *Service, what string, documents ...string) {
	t.Helper()
	testwait.UntilPolling(t, 5*time.Millisecond, what, func() ([]string, bool) {
		owing := owingOf(t, service, documents)
		return owing, len(owing) == 0
	})
}

func hearIssueWake(service *Service) {
	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
}

func newLineService(t *testing.T, copies int) (service *Service, source string, copied []string, region asks.Ask) {
	t.Helper()
	return newTracedLineService(t, nil, copies)
}

func newTracedLineService(t *testing.T, tracer pgx.QueryTracer, copies int) (service *Service, source string, copied []string, region asks.Ask) {
	t.Helper()
	service = newIssuePassService(t, tracer)
	holdRoomsResident(t, service)
	documents := createIssueDocuments(t, service, copies+1)
	seedSettled(t, service, "Context.\n\n"+regionBlock, documents...)
	for _, document := range documents {
		waitForLandedAppends(t, service, document)
		if err := service.Evict(context.Background(), document); err != nil {
			t.Fatalf("give up the room of %s: %v", document, err)
		}
	}
	service.settle = lineSettle
	return service, documents[0], documents[1:], blockAskOn(t, service, documents[0], "region")
}

func closeInOneTransaction(t *testing.T, service *Service, source string, region asks.Ask) {
	t.Helper()
	closer := model.Actor{Kind: "user", ID: "closer"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		if err := service.WriteIssueAskStates(ctx, "DOC-1", []asks.Ask{withdrawnAsk(region, closer)}, closer, nil, CopiesAtSettlement); err != nil {
			return err
		}
		if len(ledgerFrom(ctx).owedSettlements) == 0 {
			return errors.New("the close leaves no document its settlement")
		}
		if _, err := settleAsk(ctx, tx, service.events, source, region.ID,
			asks.NowWithdrawn(asks.Resolution(model.AskResolutionWithdrawn, "Withdrawn by the close of DOC-1.", closer, time.Now()))); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`)
		return err
	}); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
}

func TestACloseSettlesWhatItLeavesOwingWhicheverComesFirst(t *testing.T) {
	t.Parallel()
	for _, wakeFirst := range []bool{false, true} {
		for _, resident := range []bool{false, true} {
			t.Run(fmt.Sprintf("wake first %t, rooms open %t", wakeFirst, resident), func(t *testing.T) {
				t.Parallel()
				service, source, copied, region := newLineService(t, 4)
				edited := copied[3]
				copied = copied[:3]
				documents := append([]string{source, edited}, copied...)
				if resident {
					for _, document := range documents {
						if err := service.warmLiveDocument(context.Background(), document); err != nil {
							t.Fatalf("open %s: %v", document, err)
						}
					}
				}
				editAsBrowserPeer(t, service, edited, 1, model.Actor{Kind: "user", ID: "typing-author"}, appendBlocks(t, "Typed just before the close.\n"))
				waitForLandedAppends(t, service, edited)
				if wakeFirst {
					service.afterLiveCommit = onFirst(source, func() { hearIssueWake(service) })
				}
				closeInOneTransaction(t, service, source, region)
				service.afterLiveCommit = nil
				if !wakeFirst {
					hearIssueWake(service)
				}
				awaitSettled(t, service, "each document that the close left to settle", documents...)
				for _, document := range append([]string{source}, copied...) {
					if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, `#region urgency="med" multiple="false" state="resolved"`) {
						t.Errorf("document %s reads %q after its settlement, want the question resolved", document, markdown)
					}
				}
			})
		}
	}
}

func TestADocumentThatFailsToSettleHoldsUpNoneBehindIt(t *testing.T) {
	t.Parallel()
	service, source, copied, region := newLineService(t, 6)
	service.settle = time.Hour
	plain := createIssueDocuments(t, service, 2)
	seedSettled(t, service, "Context.", plain...)
	service.settle = lineSettle
	recovers, stuck, broken, rest := plain[0], plain[1], copied[0], copied[1:]
	var recovering, never, breaking atomic.Int32
	service.afterSettleVersionWrite = func(settled string) error {
		if settled == recovers && recovering.Add(1) <= 2 || settled == stuck && never.Add(1) > 0 || settled == broken && breaking.Add(1) == 1 {
			return errors.New("injected settlement stop")
		}
		return nil
	}
	for _, document := range plain {
		editAsBrowserPeer(t, service, document, 1, model.Actor{Kind: "user", ID: "typing-author"}, appendBlocks(t, "Typed just before the close.\n"))
		waitForLandedAppends(t, service, document)
	}
	closeInOneTransaction(t, service, source, region)
	hearIssueWake(service)
	awaitSettled(t, service, "the documents behind three that fail to settle", append(rest, source)...)
	awaitSettled(t, service, "the document that settles after two failures", recovers)
	testwait.Until(t, "the last try of the document that never settles", func() (int32, bool) {
		tries := never.Load()
		return tries, tries >= maxSettleFailures
	})
	requireOwes(t, service, stuck, true)
	requireOwes(t, service, broken, true)
	service.waitEvictions(testwait.Context(t))
	if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume the owed settlements: %v", err)
	}
	awaitSettled(t, service, "the minute pass to settle the document whose room failed", broken)
}

func TestAShutdownEndsTheLineAndLeavesTheRows(t *testing.T) {
	t.Parallel()
	service, source, copied, region := newLineService(t, 30)
	parked, release := make(chan string, 1), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var settled atomic.Int32
	service.beforeSettleCommit = func(document string) {
		if settled.Add(1) == 3 {
			parked <- document
			<-release
		}
	}
	closeInOneTransaction(t, service, source, region)
	hearIssueWake(service)
	running := testwait.Receive(t, "the third settlement of the line", parked)
	var opened atomic.Int32
	service.afterSettleWarm = func(document string) {
		if document != running {
			opened.Add(1)
		}
	}
	ended := make(chan error, 1)
	go func() { ended <- service.Shutdown(testwait.Context(t)) }()
	testwait.Until(t, "the shutdown to begin", func() (bool, bool) { began := service.serving.Err() != nil; return began, began })
	letGo()
	if err := testwait.Receive(t, "the shutdown", ended); err != nil {
		t.Fatalf("shut down while settlements wait in line: %v", err)
	}
	if waited := opened.Load(); waited > 0 {
		t.Fatalf("the shutdown opened %d documents whose settlement waited in line, want none", waited)
	}
	left := owingOf(t, service, copied)
	if len(left) < 20 {
		t.Fatalf("%d documents still owe their settlement after the shutdown, want most of the 30", len(left))
	}

	deps := testServiceDeps(service.store)
	next := newSeamService(t, deps)
	if err := next.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume in the next process: %v", err)
	}
	awaitSettled(t, next, "the rows that the shutdown left", copied...)
}

func TestAnotherWriteToTheIssueGoesBetweenTwoSettlements(t *testing.T) {
	t.Parallel()
	service, source, copied, region := newLineService(t, 40)
	const reopening = 3
	var settled atomic.Int32
	first, release := make(chan string, 1), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	service.beforeSettleCommit = func(document string) {
		if settled.Add(1) == 1 {
			first <- document
			<-release
		}
	}
	closeInOneTransaction(t, service, source, region)
	hearIssueWake(service)
	testwait.Receive(t, "the first settlement of the line", first)
	letGo()
	most, write := int32(0), 0
	for ; len(owingOf(t, service, copied)) > 5; write++ {
		if err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			before := settled.Load()
			if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
				return err
			}
			most = max(most, settled.Load()-before)
			if write == reopening {
				_, err := tx.Exec(ctx, `update issues set closed_at = null where key = 'DOC-1'`)
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("write to the issue while its settlements wait: %v", err)
		}
		if write == reopening {
			hearIssueWake(service)
		}
	}
	if write <= reopening {
		t.Fatalf("%d writes to the issue ran while its settlements waited, want more than %d, so that one of them opens it again", write, reopening)
	}
	if most > 2 {
		t.Errorf("a write to the issue waited for %d settlements, want the one that runs and at most the one before it in the line", most)
	}
	awaitSettled(t, service, "the documents of the issue that opened again", copied...)
}

func TestADocumentWhoseIssueCannotBeReadIsArmedAgain(t *testing.T) {
	t.Parallel()
	counter := &storetest.StatementCounter{}
	service, source, copied, region := newTracedLineService(t, counter, 12)
	service.settle, service.settleIssueWait = time.Second, 50*time.Millisecond
	closeInOneTransaction(t, service, source, region)
	hearIssueWake(service)
	holder, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(context.Background(), `lock table artifacts in access exclusive mode`); err != nil {
		t.Fatalf("hold the table that names a document's issue: %v", err)
	}
	documents := append(copied, source)
	unread := owingOf(t, service, documents)
	if len(unread) == 0 {
		t.Fatal("no document owes a settlement, so none reads its issue")
	}
	before := counter.Count()
	testwait.Until(t, "more reads of an issue than documents, each ended at its limit", func() (int64, bool) {
		reads := counter.Count() - before
		return reads, reads > int64(len(unread))
	})
	if owing := owingOf(t, service, documents); !slices.Equal(owing, unread) {
		t.Fatalf("%q owe a settlement while no issue can be read, want all of %q", owing, unread)
	}
	most := peakConnections(service)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	awaitSettled(t, service, "the documents whose issue can be read again", documents...)
	if held := most(); held > 6 {
		t.Errorf("the settlements held %d connections at once, want a few", held)
	}
}

func TestAProcessSettlesItsEditAfterACloseInAnotherProcess(t *testing.T) {
	t.Parallel()
	for _, news := range []struct {
		name  string
		pair  func(t *testing.T) *lostSignalRig
		close func(t *testing.T, rig *lostSignalRig)
	}{
		{"heard on the room bus", newLiveSignalRig, func(t *testing.T, rig *lostSignalRig) {
			if err := rig.setIssueClosedOnTaskB(true); err != nil {
				t.Fatalf("close the issue in the other process: %v", err)
			}
		}},
		{"found by the reread of the stored state", func(t *testing.T) *lostSignalRig {
			return &lostSignalRig{processPair: newBusProcessPair(t)}
		}, func(t *testing.T, rig *lostSignalRig) {
			storeIssueClosed(t, rig.database, "DOC-1", true)
		}},
	} {
		t.Run(news.name, func(t *testing.T) {
			t.Parallel()
			rig := news.pair(t)
			editing := rig.taskA
			editAsBrowserPeer(t, editing, rig.artifactID, 1, model.Actor{Kind: "user", ID: "typing-author"}, appendBlocks(t, "Typed just before the close.\n"))
			waitForLandedAppends(t, editing, rig.artifactID)
			state := editing.lockState(rig.artifactID)
			armed := editing.isSettleTimerArmed(state.settle)
			editing.settle = lineSettle
			editing.unlockState(rig.artifactID, state)
			if !armed {
				t.Fatal("the edit armed no settlement before the close")
			}
			news.close(t, rig)
			awaitSettled(t, editing, "the document whose settlement the close stopped", rig.artifactID)
			if markdown := storedMarkdown(t, rig.database, rig.artifactID); !strings.Contains(markdown, "Typed just before the close.") {
				t.Errorf("the settled document reads %q, want the edit in it", markdown)
			}
		})
	}
}

func peakConnections(service *Service) (most func() int32) {
	stop, peak := make(chan struct{}), make(chan int32, 1)
	go func() {
		var held int32
		for {
			select {
			case <-stop:
				peak <- held
				return
			case <-time.After(2 * time.Millisecond):
				held = max(held, service.store.Pool.Stat().AcquiredConns())
			}
		}
	}()
	return func() int32 { close(stop); return <-peak }
}

func overlappingSettlements(service *Service) (overlaps func() []string) {
	var mu sync.Mutex
	var latest string
	var found []string
	service.afterSettleWarm = func(document string) {
		mu.Lock()
		defer mu.Unlock()
		latest = document
	}
	service.beforeSettleCommit = func(document string) {
		mu.Lock()
		defer mu.Unlock()
		if latest != document {
			found = append(found, latest+" began before "+document+" ended")
		}
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(found)
	}
}

func TestTheSettlementsOfAnIssueRunOneAtATime(t *testing.T) {
	t.Parallel()
	yes := "Yes"
	for _, arming := range []struct {
		name  string
		state string
		arm   func(t *testing.T, service *Service, source string, copied []string, region asks.Ask)
	}{
		{"an answer", `state="answered"`, func(t *testing.T, service *Service, source string, _ []string, region asks.Ask) {
			answer := model.AskAnswer{User: "alice", Selected: []string{}, Text: &yes, At: time.Now().UTC()}
			if err := closeSource(context.Background(), service, source, "region", region, &answer, nil); err != nil {
				t.Fatalf("answer the question: %v", err)
			}
		}},
		{"a close", `state="resolved"`, func(t *testing.T, service *Service, source string, _ []string, region asks.Ask) {
			closeInOneTransaction(t, service, source, region)
			hearIssueWake(service)
		}},
		{"the minute pass", `state="resolved"`, func(t *testing.T, service *Service, source string, _ []string, region asks.Ask) {
			service.settle = time.Hour
			closeInOneTransaction(t, service, source, region)
			service.stopAllSettleTimers()
			service.settle = lineSettle
			if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
				t.Fatalf("resume the owed settlements: %v", err)
			}
		}},
		{"a write into every document", `multiple="false" copied_from=`, func(t *testing.T, service *Service, _ string, _ []string, region asks.Ask) {
			shown := region
			shown.State = asks.StateAnswered
			shown.Answer = &model.AskAnswer{User: "alice", Selected: []string{}, Text: &yes, At: time.Now().UTC()}
			if err := joinedWrite(service, func(ctx context.Context) error {
				return service.WriteIssueAskStates(ctx, "DOC-1", []asks.Ask{shown}, model.Actor{Kind: "user", ID: "alice"}, nil, CopiesNow)
			}); err != nil {
				t.Fatalf("write into every document: %v", err)
			}
		}},
	} {
		t.Run(arming.name, func(t *testing.T) {
			t.Parallel()
			service, source, copied, region := newLineService(t, 40)
			overlaps := overlappingSettlements(service)
			arming.arm(t, service, source, copied, region)
			if owing := owingOf(t, service, copied); len(owing) < len(copied)/2 {
				t.Fatalf("%d of %d documents owe a settlement, want most of them", len(owing), len(copied))
			}
			most := peakConnections(service)
			awaitSettled(t, service, "the documents of the issue", copied...)
			if held := most(); held > 6 {
				t.Errorf("the settlements held %d connections at once, want a few", held)
			}
			if found := overlaps(); len(found) > 0 {
				t.Errorf("%d settlements of the issue ran beside another, want none: %s", len(found), found[0])
			}
			for _, document := range copied {
				if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, arming.state) {
					t.Errorf("document %s reads %q after its settlement, want %s", document, markdown, arming.state)
				}
			}
		})
	}
}
