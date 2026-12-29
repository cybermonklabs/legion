//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type limitedSettlement struct {
	database *store.Store
	service  *Service
	fake     *clocktest.Fake
	logs     *storetest.LockedLog
	document string
	tries    atomic.Int32
}

func newLimitedSettlement(t *testing.T, database *store.Store, document string, at time.Time) *limitedSettlement {
	t.Helper()
	l := &limitedSettlement{database: database, fake: clocktest.New(at), document: document}
	var logger *slog.Logger
	l.logs, logger = testLogger(slog.LevelWarn)
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock, deps.Logger = time.Hour, l.fake, logger
	l.service = newSeamService(t, deps)
	l.service.SetFormGate(formKept)
	l.service.compactions.pause(context.Background())
	l.service.settlementLimits.giveWay = time.Millisecond
	l.service.beforeSettleStart = func(room string) {
		if room == document {
			l.tries.Add(1)
		}
	}
	return l
}

func newStoredLimitedSettlement(t *testing.T, markdown string) *limitedSettlement {
	t.Helper()
	database := storetest.Open(t)
	l := newLimitedSettlement(t, database, createDocument(t, database, "# First"), time.Now())
	holdRoomsResident(t, l.service)
	seedServiceText(t, l.service, l.document, markdown)
	settleCurrentGeneration(t, l.service, l.document)
	l.tries.Store(0)
	return l
}

func (l *limitedSettlement) edit(t *testing.T, find, with string) {
	t.Helper()
	editLiveTree(t, l.service, l.document, replaceRun(find, with))
	waitForLandedAppends(t, l.service, l.document)
}

type owedRow struct {
	owed    bool
	stops   int
	retryAt time.Time
}

func (l *limitedSettlement) row(t *testing.T) owedRow {
	t.Helper()
	row, retryAt := owedRow{owed: true}, (*time.Time)(nil)
	err := l.database.Pool.QueryRow(context.Background(), `select stops, retry_at from doc_settlements_pending where artifact_id = $1`, l.document).Scan(&row.stops, &retryAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return owedRow{}
	}
	if err != nil {
		t.Fatalf("read the owed settlement: %v", err)
	}
	if retryAt != nil {
		row.retryAt = *retryAt
	}
	return row
}

func (l *limitedSettlement) requireOpen(t *testing.T, live *crdt.Doc) {
	t.Helper()
	state := l.service.room(l.document)
	state.mu.Lock()
	failed, failures := state.failed, state.settleFailures
	state.mu.Unlock()
	if failed != nil || failures != 0 || l.service.srv.GetDoc(l.document) != live {
		t.Fatalf("the document failed %v with %d failed settlements, and stands open %t; want it open with none", failed, failures, l.service.srv.GetDoc(l.document) == live)
	}
}

func (l *limitedSettlement) requireErrorsNaming(t *testing.T, want int) {
	t.Helper()
	named := strings.Count(linesHolding(linesHolding(l.logs.String(), "level=ERROR"), l.document), "\n")
	if named != want {
		t.Fatalf("the log names the document in %d errors, want %d:\n%s", named, want, l.logs.String())
	}
}

func (l *limitedSettlement) requireStoredOnce(t *testing.T, words ...string) {
	t.Helper()
	_, markdown, _ := latestDocumentVersion(t, l.database, l.document)
	stored := storedMarkdown(t, l.database, l.document)
	for _, word := range words {
		if inVersion, inStore := strings.Count(markdown, word), strings.Count(stored, word); inVersion != 1 || inStore != 1 {
			t.Errorf("%q is %d times in the last version and %d times in the stored document, want once in each", word, inVersion, inStore)
		}
	}
}

func TestASettlementStoppedAtItsDeadlineLeavesTheDocumentOpenAndRunsAgain(t *testing.T) {
	t.Parallel()
	const stops = 4
	l := newStoredLimitedSettlement(t, "start\n")
	other := createIssueDocument(t, l.database, 2, "# Other")
	l.edit(t, "start", "edited")
	live := l.service.srv.GetDoc(l.document)
	before, _, _ := latestDocumentVersion(t, l.database, l.document)
	release := holdIssuesElsewhere(t, l.database, "DOC-1")
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	for try := range stops {
		testwait.Until(t, fmt.Sprintf("try %d to wait for the issue's lock", try+1), func() (int, bool) {
			waiting, _ := storetest.OwnerLockWaiters(t, l.database)
			return waiting, waiting == 1
		})
		waits, deadline := waitingSettlement(l.service, l.document), time.Minute<<try
		l.fake.Advance(deadline - time.Second)
		if cause, _ := waits.limit.ended(); cause != nil {
			t.Fatalf("try %d was stopped before its %v: %v", try+1, deadline, cause)
		}
		if try == 0 {
			oweSettlements(t, l.database, []string{other})
			l.service.scheduleSettle(other)
			settleNow(l.service, other)
			awaitNoneOwed(t, l.database, []string{other})
		}
		l.fake.Advance(time.Second)
		testwait.Receive(t, fmt.Sprintf("try %d to stop at its %v", try+1, deadline), settled)
		next := l.fake.Now().Add(time.Minute)
		if row := l.row(t); row.stops != try+1 || row.retryAt.Sub(next).Abs() > time.Millisecond {
			t.Fatalf("after try %d the row holds %+v, want %d stops and the next try at %v", try+1, row, try+1, next)
		}
		l.requireOpen(t, live)
		l.requireErrorsNaming(t, max(0, try+1-(settlementStopsLogged-1)))
		l.fake.AwaitArmedAt(t, "the next try", next)
		if try == stops-1 {
			release()
		}
		settled = make(chan struct{})
		go func() {
			defer close(settled)
			l.fake.Advance(time.Minute)
		}()
	}
	testwait.Receive(t, "the try after the issue's lock is free", settled)
	if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
		t.Fatalf("the document's latest version is %d, want %d", after, before+1)
	}
	if row := l.row(t); row.owed {
		t.Fatalf("the settled document still owes: %+v", row)
	}
	l.requireOpen(t, live)
	l.requireStoredOnce(t, "edited")
}

func TestEachProcessGivesTheNextTryMoreTime(t *testing.T) {
	t.Parallel()
	const hold = 300 * time.Millisecond
	underLock := func(t *testing.T, l *limitedSettlement) {
		l.service.settlementLimits.hold = hold
		l.service.afterSettleLock = func(string) {
			testwait.Span(t, hold*7/5, "each settlement of this document needs 7 s where a first one may take 5 s")
		}
	}
	for _, row := range []struct {
		name   string
		needs  func(t *testing.T, l *limitedSettlement)
		edited bool
	}{
		{"that waits longer before its lock", func(_ *testing.T, l *limitedSettlement) {
			l.service.afterSettleWarm = func(string) { l.fake.Advance(90 * time.Second) }
		}, false},
		{"that needs longer under its lock", underLock, false},
		{"that needs longer under its lock, while edits go on", underLock, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document := createDocument(t, database, "# First")
			seeder := newLimitedSettlement(t, database, document, time.Now())
			seedServiceText(t, seeder.service, document, "start\n")
			at, words := time.Now(), []string{"start"}
			for try := 1; ; try++ {
				if try > 4 {
					t.Fatalf("the document is not settled after %d tries, each in a process of its own", try-1)
				}
				l := newLimitedSettlement(t, storetest.SecondProcess(t, database), document, at)
				l.service.settle = time.Second
				row.needs(t, l)
				age := time.Duration(0)
				if try > 1 {
					age = time.Minute
					l.fake.Set(at.Add(-30 * time.Second))
					if row.edited {
						word := fmt.Sprintf("edit%d", try)
						writeThroughLedger(t, l.service, document, model.Actor{Kind: "user", ID: "alice"}, word+"\n", withoutVersion)
						words = append(words, word)
					}
					if err := l.service.resumeOwedSettlements(context.Background(), age); err != nil {
						t.Fatalf("resume before the next try is due: %v", err)
					}
					l.fake.Advance(5 * time.Second)
					if stops := l.row(t).stops; stops != try-1 {
						t.Fatalf("a try ran 25 s before it was due: %d stops, want %d", stops, try-1)
					}
					l.fake.Set(at)
				}
				if err := l.service.resumeOwedSettlements(context.Background(), age); err != nil {
					t.Fatalf("resume the owed settlement: %v", err)
				}
				l.fake.Advance(time.Second)
				left := l.row(t)
				if !left.owed {
					if try == 1 {
						t.Fatal("the first try settled the document, so no try was stopped")
					}
					l.requireStoredOnce(t, words...)
					return
				}
				if left.stops != try {
					t.Fatalf("after try %d the row counts %d stops", try, left.stops)
				}
				at = left.retryAt.Add(time.Millisecond)
			}
		})
	}
}

//nolint:paralleltest // it reads the process's default logger, where the store names a step that kept its locks too long.
func TestASettlementPastItsLimitsFinishesOnceItChangedTheDocumentOrWrites(t *testing.T) {
	const hold = 500 * time.Millisecond
	logs, logger := testLogger(slog.LevelWarn)
	earlier := slog.Default()
	slog.SetDefault(logger)
	testcleanup.Add(t, func() { slog.SetDefault(earlier) })
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name    string
		queued  bool
		prepare func(t *testing.T, l *limitedSettlement)
		late    func(l *limitedSettlement, passes func())
	}{
		{"after a catch-up", true, func(t *testing.T, l *limitedSettlement) {
			elsewhere := newLimitedSettlement(t, storetest.SecondProcess(t, l.database), l.document, time.Now())
			writeThroughLedger(t, elsewhere.service, l.document, alice, "prepared\n", withoutVersion)
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleTreeRead = func(string, *pmdoc.Node) { passes() }
		}},
		{"after a repair", true, func(t *testing.T, l *limitedSettlement) {
			editLiveTree(t, l.service, l.document, appendUnidentifiedBlocks(t, "prepared"))
			waitForLandedAppends(t, l.service, l.document)
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleReconcile = func(string) { passes() }
		}},
		{"at the commit of edits that it stores", true, func(t *testing.T, l *limitedSettlement) {
			l.edit(t, "start", "start prepared")
		}, func(l *limitedSettlement, passes func()) {
			l.service.beforeSettleCommit = func(string) { passes() }
		}},
		{"in the last write of one that changed nothing", false, func(t *testing.T, l *limitedSettlement) {
			l.edit(t, "start", "start prepared")
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleVersionWrite = func(string) error {
				passes()
				return nil
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			l := newStoredLimitedSettlement(t, "start\n")
			limits := l.database.Pool.TurnLimits()
			limits.Hold = hold
			l.database.Pool.SetTurnLimitsForTest(limits)
			registry := metrics.New()
			l.database.Pool.RegisterTurnMetrics(registry)
			l.service.settlementLimits.hold = hold
			row.prepare(t, l)
			live := l.service.srv.GetDoc(l.document)
			before, _, _ := latestDocumentVersion(t, l.database, l.document)
			words := []string{"start", "prepared"}
			state := l.service.room(l.document)
			state.mu.Lock()
			state.unsettledSince = l.fake.Now().Add(-2 * time.Hour)
			state.mu.Unlock()
			if row.queued {
				words = append(words, "queued")
				l.service.afterSettleLock = func(string) {
					editLiveTree(t, l.service, l.document, replaceRun("start", "start queued"))
				}
			}
			l.service.afterSettleWarm = func(string) { l.fake.Advance(45 * time.Second) }
			var passed atomic.Int32
			row.late(l, func() {
				passed.Add(1)
				l.fake.Advance(20 * time.Second)
				testwait.Span(t, 2*hold, "the settlement keeps its issue's lock for longer than a step may")
			})
			settleNow(l.service, l.document)
			l.service.afterSettleLock, l.service.afterSettleWarm = nil, nil
			if got := passed.Load(); got != 1 {
				t.Fatalf("the settlement passed its limits %d times, want once", got)
			}
			if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
				t.Fatalf("the document's latest version is %d after its first try, want %d", after, before+1)
			}
			if row := l.row(t); row.owed {
				t.Errorf("the settled document still owes: %+v", row)
			}
			l.requireOpen(t, live)
			waitForLandedAppends(t, l.service, l.document)
			l.requireStoredOnce(t, words...)
			if lines := linesHolding(linesHolding(logs.String(), "for longer than a step usually may"), l.document); lines == "" {
				t.Error("no line of the log names the settlement that kept its lock for too long")
			}
			const counted = "envoy_dispatch_background_holds_passed_total"
			if served := string(registry.Text(counted)); !strings.Contains(served, counted+`{step="settlement"} 1`) {
				t.Errorf("the count of holds past 5 s lacks the settlement:\n%s", served)
			}
		})
	}
}

func TestTheDeadlineOfASettlementGrowsWithItsDocument(t *testing.T) {
	t.Parallel()
	const blocks = 60
	var text strings.Builder
	for block := range blocks {
		fmt.Fprintf(&text, "paragraph %d\n\n", block)
	}
	l := newStoredLimitedSettlement(t, text.String())
	l.service.settlementLimits.deadline, l.service.settlementLimits.perBlock = 10*time.Second, time.Second
	l.edit(t, "paragraph 7", "edited seventh")
	before, _, _ := latestDocumentVersion(t, l.database, l.document)
	release := holdIssuesElsewhere(t, l.database, "DOC-1")
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	testwait.Until(t, "the settlement to wait for the issue's lock", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, l.database)
		return waiting, waiting == 1
	})
	waits := waitingSettlement(l.service, l.document)
	l.fake.Advance(blocks * time.Second)
	if cause, _ := waits.limit.ended(); cause != nil {
		t.Fatalf("the settlement of %d blocks was stopped after %d s: %v", blocks, blocks, cause)
	}
	release()
	testwait.Receive(t, "the settlement to end", settled)
	if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
		t.Fatalf("the document's latest version is %d after its first try, want %d", after, before+1)
	}
}

func TestASettlementThatNeedsFiveTimesTheLimitStoresItsVersionAtItsFourthTry(t *testing.T) {
	t.Parallel()
	const hold = 200 * time.Millisecond
	for _, edits := range []bool{false, true} {
		t.Run(fmt.Sprintf("while edits go on %t", edits), func(t *testing.T) {
			t.Parallel()
			l := newStoredLimitedSettlement(t, "start\n")
			l.service.settlementLimits.hold = hold
			l.service.settle = DefaultSettle
			var locked atomic.Int32
			words := []string{"start", "edited"}
			l.service.afterSettleLock = func(string) {
				try := locked.Add(1)
				if edits {
					word := fmt.Sprintf("under%d", try)
					editLiveTree(t, l.service, l.document, replaceRun("start", "start "+word))
					words = append(words, word)
				}
				testwait.Span(t, 5*hold, "each settlement of this document needs five times the limit before its first change")
			}
			l.edit(t, "start", "start edited")
			live := l.service.srv.GetDoc(l.document)
			before, _, _ := latestDocumentVersion(t, l.database, l.document)
			l.fake.Advance(DefaultSettle)
			for try := int32(1); try <= 3; try++ {
				if got := locked.Load(); got != try {
					t.Fatalf("%d tries had the lock, want %d", got, try)
				}
				if row := l.row(t); row.stops != int(try) {
					t.Fatalf("after try %d the row holds %+v", try, row)
				}
				l.requireOpen(t, live)
				l.requireErrorsNaming(t, int(max(0, try-(settlementStopsLogged-1))))
				for passed := time.Duration(0); passed < 50*time.Second; passed += 10 * time.Second {
					if edits {
						word := fmt.Sprintf("try%dat%d", try, passed/time.Second)
						l.edit(t, "start", "start "+word)
						words = append(words, word)
					}
					l.fake.Advance(10 * time.Second)
				}
				if got := locked.Load(); got != try {
					t.Fatalf("a try ran within 50 s of the last one: %d tries, want %d", got, try)
				}
				l.fake.Advance(10 * time.Second)
			}
			if got := locked.Load(); got != 4 {
				t.Fatalf("%d tries had the lock, want 4", got)
			}
			if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
				t.Fatalf("the document's latest version is %d after the fourth try, want %d", after, before+1)
			}
			if row := l.row(t); row.owed {
				t.Fatalf("the settled document still owes: %+v", row)
			}
			l.requireOpen(t, live)
			l.service.afterSettleLock = nil
			waitForLandedAppends(t, l.service, l.document)
			settleCurrentGeneration(t, l.service, l.document)
			l.requireStoredOnce(t, words...)
		})
	}
}

func TestAStopIsCountedWhileTheDocumentsEditsWaitToBeStored(t *testing.T) {
	t.Parallel()
	l := newStoredLimitedSettlement(t, "start\n")
	before, _, _ := latestDocumentVersion(t, l.database, l.document)
	release := holdIssuesElsewhere(t, l.database, "DOC-1")
	editLiveTree(t, l.service, l.document, replaceRun("start", "start edited"))
	if row := l.row(t); row.owed {
		t.Fatalf("the edit is stored although its issue is held: %+v", row)
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	awaitKept(t, l.service, 1)
	l.fake.Advance(time.Minute)
	testwait.Receive(t, "the settlement to stop at its deadline", settled)
	if row := l.row(t); row.stops != 1 {
		t.Fatalf("after the stop the row holds %+v, want one stop", row)
	}
	release()
	waitForLandedAppends(t, l.service, l.document)
	if row := l.row(t); row.stops != 1 {
		t.Fatalf("the stored edit leaves the row at %+v, want the stop still counted", row)
	}
	l.fake.Advance(time.Minute)
	if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
		t.Fatalf("the document's latest version is %d a minute after the stop, want %d", after, before+1)
	}
	l.requireStoredOnce(t, "start", "edited")
}

func awaitKept(t *testing.T, service *Service, want int) {
	t.Helper()
	testwait.Until(t, "a settlement to keep its slot", func() (int, bool) {
		slots := service.settlementSlots
		slots.mu.Lock()
		defer slots.mu.Unlock()
		return len(slots.kept), len(slots.kept) == want
	})
}

func TestADocumentWhoseDatabaseStopsAnsweringLoadsAgainWithEachEditOnce(t *testing.T) {
	t.Parallel()
	l := newStoredLimitedSettlement(t, "start\n")
	server := newTestServer(t, l.service)
	alice := connectWriter(t, server.URL, l.document, "alice")
	if err := alice.AwaitText(t, peerMarkdown, roomMarkdown(t, l.service, l.document)); err != nil {
		t.Fatalf("the browser never held the document: %v", err)
	}
	block := topBlockIDs(liveTree(t, l.service, l.document))[0]
	send := func(word string) {
		fragment := alice.Doc.GetXmlFragment(fragmentName)
		var editErr error
		if _, err := alice.Send(func(txn *crdt.Transaction) { editErr = typeInto(word+" ", block)(txn, fragment) }); err != nil || editErr != nil {
			t.Errorf("type %s: %v, %v", word, err, editErr)
		}
	}
	send("acknowledged")
	requireRoomAnswers(t, alice, "the answer to the browser once its edit is taken")
	waitForLandedAppends(t, l.service, l.document)
	editLiveTree(t, l.service, l.document, appendUnidentifiedBlocks(t, "unstamped"))
	waitForLandedAppends(t, l.service, l.document)
	stored := storedMarkdown(t, l.database, l.document)
	if !strings.Contains(stored, "acknowledged") {
		t.Fatalf("the store holds %q, want the acknowledged edit", stored)
	}

	silent, err := storetest.SecondProcess(t, l.database).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction that keeps the database from answering: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
	l.service.afterSettleReconcile = func(string) {
		if _, err := silent.Exec(context.Background(), `lock table doc_updates in access exclusive mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
		send("unanswered")
	}
	live := l.service.srv.GetDoc(l.document)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	testwait.Until(t, "the settlement to wait for the database", func() (int, bool) {
		waiting := lockWaits(t, context.Background(), l.database, "%doc_updates%")
		return waiting, waiting > 0
	})
	l.fake.Advance(31 * time.Second)
	testwait.Receive(t, "the settlement to give up", settled)
	l.service.afterSettleReconcile = nil
	if err := silent.Rollback(context.Background()); err != nil {
		t.Fatalf("let the database answer again: %v", err)
	}
	awaitRecovered(t, l.service, l.document)
	testwait.Until(t, "the document to close", func() (bool, bool) {
		same := l.service.srv.GetDoc(l.document) == live
		return same, !same
	})
	if got := l.row(t); !got.owed || got.stops != 0 {
		t.Errorf("the owed settlement reads %+v, want it owed with no stop", got)
	}

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + l.document + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	again := docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{"alice"}}, l.document, alice.Doc)
	if _, err := again.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("connect the browser again: %v", err)
	}
	testwait.Until(t, "the browser's last edit to reach the document again", func() (string, bool) {
		markdown := roomMarkdown(t, l.service, l.document)
		return markdown, strings.Contains(markdown, "unanswered")
	})
	settleCurrentGeneration(t, l.service, l.document)
	l.requireStoredOnce(t, "start", "acknowledged", "unstamped", "unanswered")
}
