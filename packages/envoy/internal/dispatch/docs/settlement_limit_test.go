//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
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
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("the document service logged:\n%s", l.logs.String())
		}
	})
	l.service.compactions.pause(context.Background())
	l.service.settlementLimits.giveWay, l.service.settlementLimits.perBlock = time.Millisecond, 0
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

func (l *limitedSettlement) awaitTry(t *testing.T, what string, ran func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		state := l.service.lockState(l.document)
		settling := state.settling
		l.service.unlockState(l.document, state)
		return fmt.Sprintf("%d settlements of the document at work, the try ran: %t", settling, ran()), settling == 0 && ran()
	})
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

func TestASettlementStoppedBeforeItsChangeLeavesTheDocumentOpen(t *testing.T) {
	t.Parallel()
	t.Run("at the limit under its lock", stopsUnderItsLock)
	t.Run("at its deadline before the lock, four times in a row", stopsAtItsDeadline)
}

func stopsUnderItsLock(t *testing.T) {
	t.Parallel()
	const hold = 100 * time.Millisecond
	l := newStoredLimitedSettlement(t, "start\n")
	l.service.settlementLimits.hold = hold
	l.service.afterSettleLock = func(string) {
		testwait.Span(t, 2*hold, "the settlement keeps its issue's lock for longer than its limit, before its first change")
	}
	l.edit(t, "start", "edited")
	live := l.service.srv.GetDoc(l.document)
	before, _, _ := latestDocumentVersion(t, l.database, l.document)
	settleNow(l.service, l.document)
	if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before {
		t.Errorf("the document's latest version is %d after the stop, want still %d", after, before)
	}
	next := l.fake.Now().Add(time.Minute)
	if row := l.row(t); row.stops != 1 || row.retryAt.Sub(next).Abs() > time.Millisecond {
		t.Errorf("after the stop the row holds %+v, want one stop and the next try at %v", row, next)
	}
	l.requireOpen(t, live)
	l.fake.AwaitArmedAt(t, "the next try", next)
}

func stopsAtItsDeadline(t *testing.T) {
	t.Parallel()
	const stops = 4
	l := newStoredLimitedSettlement(t, "start\n")
	other := oweDocument(t, l.service, 2)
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
			settleNow(l.service, other)
			awaitNoneOwed(t, l.database, []string{other})
		}
		l.fake.Advance(time.Second)
		testwait.Receive(t, fmt.Sprintf("try %d to stop at its %v", try+1, deadline), settled)
		requireDeadlineEnded(t, waits)
		testwait.Until(t, "the stopped try to leave the line for the issue's lock", func() (int, bool) {
			waiting, _ := storetest.OwnerLockWaiters(t, l.database)
			return waiting, waiting == 0
		})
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

func requireDeadlineEnded(t *testing.T, st *settlement) {
	t.Helper()
	if cause, _ := st.limit.ended(); !errors.Is(cause, errSettlementDeadline) {
		t.Fatalf("the settlement was ended by %v, want its deadline", cause)
	}
}

func TestEachProcessGivesTheNextTryMoreTime(t *testing.T) {
	t.Parallel()
	const hold = 300 * time.Millisecond
	underLock := func(t *testing.T, l *limitedSettlement, typing func()) {
		l.service.settlementLimits.hold = hold
		l.service.afterSettleLock = func(string) {
			typing()
			testwait.Span(t, hold*7/5, "each settlement of this document needs 7 s where a first one may take 5 s")
		}
	}
	for _, row := range []struct {
		name   string
		needs  func(t *testing.T, l *limitedSettlement, typing func())
		edited bool
	}{
		{"that waits longer before its lock", func(_ *testing.T, l *limitedSettlement, _ func()) {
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
			before, _, _ := latestDocumentVersion(t, database, document)
			for try := 1; ; try++ {
				if try > 4 {
					t.Fatalf("the document is not settled after %d tries, each in a process of its own", try-1)
				}
				l := newLimitedSettlement(t, storetest.SecondProcess(t, database), document, at)
				l.service.settle = time.Second
				row.needs(t, l, func() {
					if row.edited {
						word := fmt.Sprintf("under%d", try)
						editLiveTree(t, l.service, document, replaceRun("start", "start "+word))
						words = append(words, word)
					}
				})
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
				stored := func() bool {
					after, _, _ := latestDocumentVersion(t, database, document)
					return after > before
				}
				if ranByTimer := stored() || l.row(t).stops == try; !ranByTimer {
					if err := l.service.resumeOwedSettlements(context.Background(), age); err != nil {
						t.Fatalf("resume the owed settlement: %v", err)
					}
					l.fake.Advance(time.Second)
				}
				left := l.row(t)
				if stored() {
					if try == 1 {
						t.Fatal("the first try settled the document, so no try was stopped")
					}
					l.service.afterSettleLock = nil
					waitForLandedAppends(t, l.service, document)
					settleCurrentGeneration(t, l.service, document)
					l.requireStoredOnce(t, words...)
					return
				}
				waitForLandedAppends(t, l.service, document)
				if left.stops != try {
					t.Fatalf("after try %d the row counts %d stops", try, left.stops)
				}
				at = left.retryAt.Add(time.Millisecond)
			}
		})
	}
}

type lateSettlement struct {
	name    string
	queued  bool
	prepare func(t *testing.T, l *limitedSettlement)
	late    func(l *limitedSettlement, passes func())
}

func settlesPastItsLimits(t *testing.T, rows ...lateSettlement) {
	t.Helper()
	const hold = 2 * time.Second
	logs, logger := testLogger(slog.LevelWarn)
	earlier := slog.Default()
	slog.SetDefault(logger)
	testcleanup.Add(t, func() { slog.SetDefault(earlier) })
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			l := newStoredLimitedSettlement(t, "start\n")
			limits := l.database.Pool.TurnLimits()
			limits.Hold = hold
			l.database.Pool.SetTurnLimitsForTest(limits)
			registry := metrics.New()
			l.database.Pool.RegisterTurnMetrics(registry)
			l.service.settlementLimits.hold, l.service.settlementLimits.unsettled = hold, 90*time.Minute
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
				testwait.Span(t, hold+hold/4, "the settlement keeps its issue's lock for longer than a step may")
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

//nolint:paralleltest // it reads the process's default logger, where the store names a step that kept its locks too long.
func TestASettlementPastTheLimitAfterItsChangeStoresItsVersion(t *testing.T) {
	settlesPastItsLimits(t,
		lateSettlement{"after a catch-up", true, func(t *testing.T, l *limitedSettlement) {
			elsewhere := newLimitedSettlement(t, storetest.SecondProcess(t, l.database), l.document, time.Now())
			writeThroughLedger(t, elsewhere.service, l.document, model.Actor{Kind: "user", ID: "alice"}, "prepared\n", withoutVersion)
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleTreeRead = func(string, *pmdoc.Node) { passes() }
		}},
		lateSettlement{"after a repair", true, func(t *testing.T, l *limitedSettlement) {
			editLiveTree(t, l.service, l.document, appendUnidentifiedBlocks(t, "prepared"))
			waitForLandedAppends(t, l.service, l.document)
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleReconcile = func(string) { passes() }
		}},
		lateSettlement{"at the commit of edits that it stores", true, func(t *testing.T, l *limitedSettlement) {
			l.edit(t, "start", "start prepared")
		}, func(l *limitedSettlement, passes func()) {
			l.service.beforeSettleCommit = func(string) { passes() }
		}},
	)
}

//nolint:paralleltest // it reads the process's default logger, where the store names a step that kept its locks too long.
func TestASettlementPastTheLimitInItsLastWriteStoresItsVersion(t *testing.T) {
	settlesPastItsLimits(t,
		lateSettlement{"in the last write of one that changed nothing", false, func(t *testing.T, l *limitedSettlement) {
			l.edit(t, "start", "start prepared")
		}, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleVersionWrite = func(string) error {
				passes()
				return nil
			}
		}},
	)
}

func TestTheDeadlineOfASettlementGrowsWithItsDocument(t *testing.T) {
	t.Parallel()
	const blocks, held = 2*browserUpdateBlocks + 1, 90 * time.Second
	database := storetest.Open(t)
	document := createDocument(t, database, "# First")
	seeder := newLimitedSettlement(t, database, document, time.Now())
	seedServiceText(t, seeder.service, document, "start\n")
	appendBrowserBlocks(t, database, document, 2)

	l := newLimitedSettlement(t, storetest.SecondProcess(t, database), document, time.Now())
	l.service.settlementLimits.perBlock = defaultSettlementLimits.perBlock
	holdRoomsResident(t, l.service)
	before, _, _ := latestDocumentVersion(t, database, document)
	release := holdIssuesElsewhere(t, database, "DOC-1")
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, document)
	}()
	testwait.Until(t, "the settlement to wait for the issue's lock", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting == 1
	})
	waits := waitingSettlement(l.service, document)
	l.fake.Advance(held)
	if cause, _ := waits.limit.ended(); cause != nil {
		t.Fatalf("the settlement of %d blocks was stopped within %v: %v", blocks, held, cause)
	}
	release()
	testwait.Receive(t, "the settlement to end", settled)
	if after, _, _ := latestDocumentVersion(t, database, document); after != before+1 {
		t.Fatalf("the document's latest version is %d after its first try, want %d; the row holds %+v", after, before+1, l.row(t))
	}
	if got := len(liveTree(t, l.service, document).Children); got != blocks {
		t.Fatalf("the settled document holds %d blocks, want %d", got, blocks)
	}
	l.requireStoredOnce(t, "start")
}

func appendBrowserBlocks(t *testing.T, database *store.Store, document string, updates int) {
	t.Helper()
	ctx := context.Background()
	persist := NewPgVersioned(database)
	seeded, err := persist.Load(ctx, document)
	if err != nil {
		t.Fatalf("load the seeded document: %v", err)
	}
	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, seeded.Update, nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	fragment := browser.GetXmlFragment(fragmentName)
	for update := range updates {
		before := browser.StateVector()
		browser.Transact(func(txn *crdt.Transaction) {
			for block := range browserUpdateBlocks {
				paragraph := crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, 0, paragraph)
				paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, fmt.Sprintf("browser-%d-%d", update, block))
			}
		})
		if _, err := persist.AppendUpdate(ctx, document, crdt.EncodeStateAsUpdateV1(browser, before)); err != nil {
			t.Fatalf("store the browser's paragraphs: %v", err)
		}
	}
}

type editedTries struct {
	name    string
	under   func(t *testing.T, l *limitedSettlement, try int32) string
	between func(t *testing.T, l *limitedSettlement, try int32) string
	fourth  func(t *testing.T, l *limitedSettlement, arrive func()) string
}

func typeUnderTheTry(t *testing.T, l *limitedSettlement, try int32) string {
	word := fmt.Sprintf("under%d", try)
	editLiveTree(t, l.service, l.document, replaceRun("start", "start "+word))
	if try < 4 {
		l.fake.Advance(DefaultSettle)
	}
	return word
}

func typeBetweenTries(t *testing.T, l *limitedSettlement, try int32) string {
	word := fmt.Sprintf("between%dat%d", try, l.fake.Now().UnixMilli())
	l.edit(t, "start", "start "+word)
	return word
}

func connectAndLeave(t *testing.T, l *limitedSettlement, _ int32) string {
	due := l.row(t).retryAt
	l.service.settleLastPeer(poolguard.WithTransactionTracking(testwait.Context(t)), l.document)
	testwait.Until(t, "the next try to be armed for its own time after the page left", func() ([]time.Time, bool) {
		armed := l.fake.Armed()
		return armed, slices.ContainsFunc(armed, func(at time.Time) bool { return at.Sub(due).Abs() < time.Millisecond })
	})
	return ""
}

func agentTakesTheLockFirst(t *testing.T, l *limitedSettlement, arrive func()) string {
	release := holdIssuesElsewhere(t, l.database, "DOC-1")
	written, arrived := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		if err := agentWrites(l); err != nil {
			t.Errorf("the agent's write: %v", err)
		}
	}()
	testwait.Until(t, "the agent's write to stand in line", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, l.database)
		return waiting, waiting == 1
	})
	go func() {
		defer close(arrived)
		arrive()
	}()
	awaitKept(t, l.service, 1)
	release()
	testwait.Receive(t, "the agent's write to be stored", written)
	testwait.Receive(t, "the try behind the agent's write to end", arrived)
	return "agent"
}

func agentWrites(l *limitedSettlement) error {
	ctx := context.Background()
	tx, err := beginIssueWrite(ctx, l.database, "DOC-1")
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := l.service.Join(ctx, tx)
	defer ledger.Discard()
	insert := []model.EditOp{{Op: "insert", After: "end", Markdown: "agent\n"}}
	if _, err := l.service.ApplyOps(joined, l.document, insert, model.Actor{Kind: "session", ID: "agent"}, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

func agentsWriteIsOpen(t *testing.T, l *limitedSettlement, arrive func()) string {
	ctx := context.Background()
	tx, err := l.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := l.service.Join(ctx, tx)
	defer ledger.Discard()
	insert := []model.EditOp{{Op: "insert", After: "end", Markdown: "agent\n"}}
	if _, err := l.service.ApplyOps(joined, l.document, insert, model.Actor{Kind: "session", ID: "agent"}, nil); err != nil {
		t.Fatalf("apply the agent's write: %v", err)
	}
	arrive()
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	return "agent"
}

func TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry(t *testing.T) {
	t.Parallel()
	const hold = 400 * time.Millisecond
	for _, row := range []editedTries{
		{"with no edit", nil, nil, nil},
		{"while a person types", typeUnderTheTry, typeBetweenTries, nil},
		{"with a page that connects and leaves between two tries", nil, connectAndLeave, nil},
		{"with an agent's edit that takes the lock first", nil, nil, agentTakesTheLockFirst},
		{"with an agent's write that is open when the try is due", nil, typeBetweenTries, agentsWriteIsOpen},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := newStoredLimitedSettlement(t, "start\n")
			l.service.settlementLimits.hold = hold
			l.service.settle = DefaultSettle
			words := []string{"start", "edited"}
			wrote := func(word string) {
				if word != "" {
					words = append(words, word)
				}
			}
			var locked atomic.Int32
			l.service.afterSettleLock = func(string) {
				try := locked.Add(1)
				if row.under != nil && try <= 4 {
					wrote(row.under(t, l, try))
				}
				testwait.Span(t, 5*hold, "each settlement of this document needs five times the limit before its first change")
			}
			l.service.afterSettleTreeRead = func(string, *pmdoc.Node) {
				if row.under != nil && locked.Load() == 4 {
					editLiveTree(t, l.service, l.document, replaceRun("start", "start late"))
					wrote("late")
				}
			}
			l.edit(t, "start", "start edited")
			live := l.service.srv.GetDoc(l.document)
			before, _, _ := latestDocumentVersion(t, l.database, l.document)
			l.fake.Advance(DefaultSettle)
			for try := int32(1); try <= 3; try++ {
				owed := l.row(t)
				if got := locked.Load(); got != try || owed.stops != int(try) {
					t.Fatalf("after try %d, %d tries had the lock and the row holds %+v", try, got, owed)
				}
				if left := owed.retryAt.Sub(l.fake.Now()); left <= 55*time.Second || left > time.Minute {
					t.Fatalf("the try after try %d is due in %v, want about a minute", try, left)
				}
				l.requireOpen(t, live)
				l.requireErrorsNaming(t, int(max(0, try-(settlementStopsLogged-1))))
				for range 5 {
					if row.between != nil {
						wrote(row.between(t, l, try))
					}
					l.fake.Advance(10 * time.Second)
				}
				if got := locked.Load(); got != try {
					t.Fatalf("a try ran within 50 s of the last one: %d tries, want %d", got, try)
				}
				arrive := func() { l.fake.Advance(owed.retryAt.Sub(l.fake.Now()) + time.Millisecond) }
				if try == 3 && row.fourth != nil {
					wrote(row.fourth(t, l, arrive))
				} else {
					arrive()
				}
			}
			l.awaitTry(t, "the fourth try to end", func() bool { return locked.Load() >= 4 })
			if got := locked.Load(); got != 4 {
				t.Fatalf("%d tries had the lock, want 4", got)
			}
			after, markdown, _ := latestDocumentVersion(t, l.database, l.document)
			if after != before+1 {
				t.Fatalf("the document's latest version is %d after the fourth try, want %d", after, before+1)
			}
			l.requireOpen(t, live)
			waitForLandedAppends(t, l.service, l.document)
			typed := row.under != nil
			if typed && !strings.Contains(markdown, "under4") || strings.Contains(markdown, "late") {
				t.Fatalf("the fourth version reads %q, want the text that its settlement read, without the edit after it", markdown)
			}
			if left := l.row(t); left.owed != typed || left.stops != 0 {
				t.Fatalf("after the fourth version the row holds %+v, want the document owed only for the edit after it (%t)", left, typed)
			}
			l.service.afterSettleTreeRead = nil
			l.service.afterSettleLock = nil
			settleCurrentGeneration(t, l.service, l.document)
			l.requireStoredOnce(t, words...)
		})
	}
}

func TestAnErrorAfterAStoppedTryKeepsItsTwoSeconds(t *testing.T) {
	t.Parallel()
	const hold = 100 * time.Millisecond
	for _, row := range []editedTries{
		{name: "while a person types", under: func(t *testing.T, l *limitedSettlement, try int32) string {
			word := fmt.Sprintf("under%d", try)
			editLiveTree(t, l.service, l.document, replaceRun("start", "start "+word))
			return word
		}},
		{name: "after an agent's edit", fourth: agentTakesTheLockFirst},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := newStoredLimitedSettlement(t, "start\n")
			l.service.settlementLimits.hold = hold
			l.service.settle = DefaultSettle
			words := []string{"start", "edited"}
			var locked atomic.Int32
			var failed atomic.Bool
			l.service.afterSettleLock = func(string) {
				try := locked.Add(1)
				if try == 1 {
					testwait.Span(t, 2*hold, "the first try keeps its issue's lock for longer than its limit")
				}
				if try == 2 && row.under != nil {
					words = append(words, row.under(t, l, try))
				}
			}
			l.service.afterSettleVersionWrite = func(string) error {
				if failed.CompareAndSwap(false, true) {
					return errors.New("test: the version write after the stop fails")
				}
				return nil
			}
			l.edit(t, "start", "start edited")
			live := l.service.srv.GetDoc(l.document)
			before, _, _ := latestDocumentVersion(t, l.database, l.document)
			l.fake.Advance(DefaultSettle)
			if owed := l.row(t); owed.stops != 1 {
				t.Fatalf("after the first try the row holds %+v, want one stop", owed)
			}
			l.service.settlementLimits.hold = defaultSettlementLimits.hold
			arrive := func() { l.fake.Advance(time.Minute) }
			if row.fourth != nil {
				words = append(words, row.fourth(t, l, arrive))
			} else {
				arrive()
			}
			l.awaitTry(t, "the try after the stop to fail", failed.Load)
			tries := locked.Load()
			if l.service.roomFailed(l.document) || l.service.srv.GetDoc(l.document) != live {
				t.Fatal("the document closed on one ordinary error")
			}
			l.fake.AwaitArmedAt(t, "the try after the error", l.fake.Now().Add(DefaultSettle))
			l.fake.Advance(DefaultSettle - time.Millisecond)
			if got := locked.Load(); got != tries {
				t.Fatalf("a try ran before 2 s had passed since the error: %d tries, want %d", got, tries)
			}
			l.fake.Advance(time.Millisecond)
			if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
				t.Fatalf("the document's latest version is %d 2 s after the error, want %d", after, before+1)
			}
			l.requireOpen(t, live)
			l.requireStoredOnce(t, words...)
		})
	}
}

func TestAStoppedDocumentGetsItsNextTryInAMinuteAlsoWhileAPersonTypes(t *testing.T) {
	t.Parallel()
	const hold = 100 * time.Millisecond
	l := newStoredLimitedSettlement(t, "start\n")
	l.service.settlementLimits.hold = hold
	l.service.settle = DefaultSettle
	var locked atomic.Int32
	l.service.afterSettleLock = func(string) {
		if locked.Add(1) == 1 {
			testwait.Span(t, 2*hold, "the first try keeps its issue's lock for longer than its limit")
		}
	}
	l.edit(t, "start", "start edited")
	before, _, _ := latestDocumentVersion(t, l.database, l.document)
	l.fake.Advance(DefaultSettle)
	owed := l.row(t)
	if owed.stops != 1 {
		t.Fatalf("after the first try the row holds %+v, want one stop", owed)
	}
	l.service.settlementLimits.hold = defaultSettlementLimits.hold
	l.fake.Advance(30 * time.Second)
	for typed := 0; l.fake.Now().Before(owed.retryAt.Add(2 * time.Second)); typed++ {
		l.edit(t, "start", fmt.Sprintf("start typed%d", typed))
		l.fake.Advance(time.Second)
	}
	if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
		t.Fatalf("the document's latest version is %d while a person types, 2 s after its next try was due, want %d", after, before+1)
	}
	if got := locked.Load(); got != 2 {
		t.Fatalf("%d tries had the lock, want 2", got)
	}
}

func TestAnErrorBeforeTheLockOfALateSettlementKeepsItsTwoSeconds(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]func(t *testing.T, l *limitedSettlement){
		"on its own": func(_ *testing.T, l *limitedSettlement) { l.fake.Advance(DefaultSettle) },
		"after a later settlement left it the work": runsAfterALaterOneLeft,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newStoredLimitedSettlement(t, "start\n")
			l.service.settle = DefaultSettle
			rename := func(from, to string) {
				if _, err := l.database.Pool.Exec(context.Background(), "alter table doc_settlements_pending rename column "+from+" to "+to); err != nil {
					t.Fatalf("rename %s to %s: %v", from, to, err)
				}
			}
			l.edit(t, "start", "start edited")
			live := l.service.srv.GetDoc(l.document)
			before, _, _ := latestDocumentVersion(t, l.database, l.document)
			state := l.service.room(l.document)
			state.mu.Lock()
			state.unsettledSince = l.fake.Now().Add(-2 * defaultSettlementLimits.unsettled)
			state.mu.Unlock()
			rename("stops", "stops_away")
			runs(t, l)
			l.awaitTry(t, "the first try to fail", func() bool { return l.tries.Load() > 0 })
			tries := l.tries.Load()
			rename("stops_away", "stops")
			if l.service.roomFailed(l.document) || l.service.srv.GetDoc(l.document) != live {
				t.Fatal("the document closed on one ordinary error")
			}
			l.fake.AwaitArmedAt(t, "the try after the error", l.fake.Now().Add(DefaultSettle))
			l.fake.Advance(DefaultSettle - time.Millisecond)
			if got := l.tries.Load(); got != tries {
				t.Fatalf("%d tries ran before 2 s had passed since the error, want %d", got, tries)
			}
			l.fake.Advance(time.Millisecond)
			if after, _, _ := latestDocumentVersion(t, l.database, l.document); after != before+1 {
				t.Fatalf("the document's latest version is %d 2 s after the error, want %d", after, before+1)
			}
			l.requireOpen(t, live)
			l.requireStoredOnce(t, "start", "edited")
		})
	}
}

func runsAfterALaterOneLeft(t *testing.T, l *limitedSettlement) {
	t.Helper()
	slots := l.service.settlementSlots
	var others []*settlementSlot
	for range settlementsAtOnce {
		other := &settlementSlot{slots: slots, place: slots.newPlace(l.fake.Now())}
		if err := other.take(t.Context(), "", true); err != nil {
			t.Fatalf("take a place of another settlement: %v", err)
		}
		others = append(others, other)
	}
	l.service.SettleNow(l.document)
	testwait.Until(t, "the settlement to wait for a place", func() (int, bool) {
		waiting := settlementsWaiting(l.service)
		return waiting, waiting == 1
	})
	l.service.SettleNow(l.document)
	testwait.Until(t, "the later settlement to leave the work to the one that waits", func() (string, bool) {
		state := l.service.lockState(l.document)
		defer l.service.unlockState(l.document, state)
		tries, armed := l.tries.Load(), l.service.isSettleTimerArmed(state.settle)
		return fmt.Sprintf("%d started, one more is to start: %t", tries, armed), tries == 2 && !armed
	})
	for _, other := range others {
		other.giveBack()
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
	waits := waitingSettlement(l.service, l.document)
	l.fake.Advance(time.Minute)
	testwait.Receive(t, "the settlement to stop at its deadline", settled)
	requireDeadlineEnded(t, waits)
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

type comeBack func(t *testing.T, connect func(*crdt.Doc) *docstest.Peer, page *docstest.Peer, kept []byte)

type silentDatabase struct {
	name      string
	prepare   func(t *testing.T, l *limitedSettlement)
	locked    string
	limit     error
	comesBack comeBack
}

func TestADocumentWhoseDatabaseStopsAnsweringLoadsAgainWithEachEditOnce(t *testing.T) {
	t.Parallel()
	stamps := func(t *testing.T, l *limitedSettlement) {
		editLiveTree(t, l.service, l.document, appendUnidentifiedBlocks(t, "prepared"))
		waitForLandedAppends(t, l.service, l.document)
	}
	catchesUp := func(t *testing.T, l *limitedSettlement) {
		elsewhere := newLimitedSettlement(t, storetest.SecondProcess(t, l.database), l.document, time.Now())
		writeThroughLedger(t, elsewhere.service, l.document, model.Actor{Kind: "user", ID: "bob"}, "prepared\n", withoutVersion)
		l.service.settlementLimits.unsettled = 90 * time.Minute
		state := l.service.room(l.document)
		state.mu.Lock()
		defer state.mu.Unlock()
		state.unsettledSince = l.fake.Now().Add(-2 * time.Hour)
	}
	sendsAgain := func(t *testing.T, page *docstest.Peer, kept []byte) {
		if err := page.Write(ygsync.EncodeUpdate(kept)); err != nil {
			t.Fatalf("send the edit that no answer came for: %v", err)
		}
	}
	connectsAgain := func(t *testing.T, connect func(*crdt.Doc) *docstest.Peer, page *docstest.Peer, kept []byte) {
		sendsAgain(t, connect(page.Doc), kept)
	}
	opensAgain := func(t *testing.T, connect func(*crdt.Doc) *docstest.Peer, page *docstest.Peer, kept []byte) {
		page.Close()
		opened := connect(crdt.New())
		requireRoomAnswers(t, opened, "the document for the page that is opened again")
		sendsAgain(t, opened, kept)
	}
	for _, row := range []silentDatabase{
		{"30 s after its stamp", stamps, "", errSettlementFinish, nil},
		{"in the last write after its stamp", stamps, "doc_updates", errSettlementWrite, nil},
		{"in the last write after a catch-up", catchesUp, "artifact_versions", errSettlementWrite, nil},
		{"while an edit waits, and an open page connects again", stamps, "doc_updates", errSettlementWrite, connectsAgain},
		{"while an edit waits, and a closed page is opened again", stamps, "doc_updates", errSettlementWrite, opensAgain},
	} {
		t.Run(row.name, func(t *testing.T) { loadsAgainOnceTheDatabaseAnswers(t, row) })
	}
}

func loadsAgainOnceTheDatabaseAnswers(t *testing.T, row silentDatabase) {
	t.Parallel()
	l := newStoredLimitedSettlement(t, "start\n")
	l.service.hooks = newTestHooks()
	server := newTestServer(t, l.service)
	alice := connectWriter(t, server.URL, l.document, "alice")
	if err := alice.AwaitText(t, peerMarkdown, roomMarkdown(t, l.service, l.document)); err != nil {
		t.Fatalf("the browser never held the document: %v", err)
	}
	block := topBlockIDs(liveTree(t, l.service, l.document))[0]
	send := func(word string) []byte {
		fragment := alice.Doc.GetXmlFragment(fragmentName)
		var editErr error
		update, err := alice.Send(func(txn *crdt.Transaction) { editErr = typeInto(word+" ", block)(txn, fragment) })
		if err != nil || editErr != nil {
			t.Errorf("type %s: %v, %v", word, err, editErr)
		}
		return update
	}
	send("acknowledged")
	requireRoomAnswers(t, alice, "the answer to the browser once its edit is taken")
	waitForLandedAppends(t, l.service, l.document)
	row.prepare(t, l)
	stored := storedMarkdown(t, l.database, l.document)
	if !strings.Contains(stored, "acknowledged") {
		t.Fatalf("the store holds %q, want the acknowledged edit", stored)
	}

	silent, err := storetest.SecondProcess(t, l.database).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction that keeps the database from answering: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
	answers := func() []HoldVerdict {
		verdicts, err := l.service.HoldVerdicts(l.document)
		if err != nil {
			t.Errorf("read the answers to the browser: %v", err)
		}
		return verdicts
	}
	answered := len(answers())
	live := l.service.srv.GetDoc(l.document)
	var kept []byte
	var runs *settlement
	const late = 31 * time.Second
	typed := make(chan struct{})
	l.service.afterSettleReconcile = func(string) {
		defer close(typed)
		runs = runningSettlement(l.service, l.document)
		if row.locked == "" {
			l.fake.Advance(late)
			return
		}
		if _, err := silent.Exec(context.Background(), `lock table `+row.locked+` in share mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
		if row.comesBack == nil {
			return
		}
		kept = send("unanswered")
		if !testwait.HeldBeforeGiveUp(t, func() bool {
			return bytes.Contains(crdt.EncodeStateAsUpdateV1(live, nil), []byte("unanswered"))
		}) {
			t.Error("the browser's edit never reached the document that the settlement had changed")
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	testwait.Receive(t, "the settlement to change the document, and the browser's edit after it", typed)
	if t.Failed() {
		t.FailNow()
	}
	if row.locked != "" {
		testwait.Until(t, "the settlement to wait for the database", func() (int, bool) {
			waiting := lockWaits(t, context.Background(), l.database, "%"+row.locked+"%")
			return waiting, waiting > 0
		})
		l.fake.Advance(late)
	}
	testwait.Receive(t, "the settlement to give up", settled)
	if cause, _ := runs.limit.ended(); !errors.Is(cause, row.limit) {
		t.Fatalf("the settlement was ended by %v, want %v", cause, row.limit)
	}
	l.service.afterSettleReconcile = nil
	if err := silent.Rollback(context.Background()); err != nil {
		t.Fatalf("let the database answer again: %v", err)
	}
	awaitRecovered(t, l.service, l.document)
	testwait.Until(t, "the document to close", func() (bool, bool) {
		same := l.service.srv.GetDoc(l.document) == live
		return same, !same
	})
	if stored := storedMarkdown(t, l.database, l.document); !strings.Contains(stored, "unanswered") {
		for _, verdict := range answers()[answered:] {
			if verdict.Verdict == HoldVerdictReleased {
				t.Errorf("the browser was told that its edit is stored, and the store holds %q: %+v", stored, verdict)
			}
		}
	}
	if got := l.row(t); !got.owed || got.stops != 0 {
		t.Errorf("the owed settlement reads %+v, want it owed with no stop", got)
	}
	if row.comesBack == nil {
		if err := l.service.warmLiveDocument(context.Background(), l.document); err != nil {
			t.Fatalf("load the document again: %v", err)
		}
		settleCurrentGeneration(t, l.service, l.document)
		l.requireStoredOnce(t, "start", "acknowledged", "prepared")
		return
	}

	row.comesBack(t, func(doc *crdt.Doc) *docstest.Peer {
		again := docstest.Dial(t, socketURL(server.URL, l.document), http.Header{"X-Dispatch-User": []string{"alice"}}, l.document, doc)
		scope, err := again.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
		if err != nil || scope != "read-write" {
			t.Fatalf("the browser that connects again was granted %q (%v), want read-write", scope, err)
		}
		return again
	}, alice, kept)
	testwait.Until(t, "the browser's last edit to reach the document again", func() (string, bool) {
		markdown := roomMarkdown(t, l.service, l.document)
		return markdown, strings.Contains(markdown, "unanswered")
	})
	settleCurrentGeneration(t, l.service, l.document)
	l.requireStoredOnce(t, "start", "acknowledged", "prepared", "unanswered")
}

type calledTimers struct {
	clock.Clock
	calls []func()
}

func (c *calledTimers) AfterFunc(after time.Duration, call func()) clock.Timer {
	c.calls = append(c.calls, call)
	return c.Clock.AfterFunc(after, call)
}

func TestTheTimerOfASettlementsFirstWaitEndsNoSecondWait(t *testing.T) {
	t.Parallel()
	timers := &calledTimers{Clock: clocktest.New(time.Now())}
	service := &Service{clock: timers, accepting: context.Background(), settlementLimits: defaultSettlementLimits}
	_, limit := service.limitSettlement(withSettlementWait(context.Background(), &settlementWait{left: issueSettleBudget}))
	defer limit.close()
	first := timers.calls[len(timers.calls)-1]
	if err := limit.hasLock(); err != nil {
		t.Fatalf("take the lock for the first try: %v", err)
	}
	limit.beginAgain()
	second := timers.calls[len(timers.calls)-1]
	first()
	if cause, _ := limit.ended(); cause != nil {
		t.Fatalf("the timer of the first wait ended the second: %v", cause)
	}
	second()
	if cause, _ := limit.ended(); !errors.Is(cause, errSettlementWaited) {
		t.Fatalf("the second wait was ended by %v, want %v", cause, errSettlementWaited)
	}
}
