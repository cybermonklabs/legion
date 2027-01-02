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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type limitedSettlement struct {
	database *store.Store
	service  *Service
	fake     *clocktest.Fake
	logs     *storetest.LockedLog
	document string
}

func newLimitedSettlement(t *testing.T, database *store.Store, document string, at time.Time) *limitedSettlement {
	t.Helper()
	l := &limitedSettlement{database: database, fake: clocktest.New(at), document: document}
	var logger *slog.Logger
	l.logs, logger = testLogger(slog.LevelWarn)
	deps := testServiceDeps(database)
	deps.Clock, deps.Logger = l.fake, logger
	l.service = newSeamService(t, deps)
	l.service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("the document service logged:\n%s", l.logs.String())
		}
	})
	return l
}

func newSettledDocument(t *testing.T) *limitedSettlement {
	t.Helper()
	database := storetest.Open(t)
	l := newLimitedSettlement(t, database, createDocument(t, database, "# First"), time.Now())
	holdRoomsResident(t, l.service)
	seedServiceText(t, l.service, l.document, "start\n")
	settleCurrentGeneration(t, l.service, l.document)
	return l
}

func (l *limitedSettlement) settlesOnlyWhenTold() { l.service.settle = time.Hour }

func (l *limitedSettlement) edit(t *testing.T, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	editLiveTree(t, l.service, l.document, edit)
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

func (l *limitedSettlement) version(t *testing.T) int {
	t.Helper()
	number, _, _ := latestDocumentVersion(t, l.database, l.document)
	return number
}

func (l *limitedSettlement) requireStopped(t *testing.T, live *crdt.Doc, stops int) {
	t.Helper()
	next := l.fake.Now().Add(time.Minute)
	if row := l.row(t); row.stops != stops || row.retryAt.Sub(next).Abs() > time.Millisecond {
		t.Fatalf("the row holds %+v, want %d stops and the next try at %v", row, stops, next)
	}
	l.requireOpen(t, live)
	named := strings.Count(linesHolding(linesHolding(l.logs.String(), "level=ERROR"), l.document), "\n")
	if want := max(0, stops-2); named != want {
		t.Fatalf("after %d stops the log names the document in %d errors, want %d", stops, named, want)
	}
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

func TestAStoppedSettlementLeavesItsDocumentOpenAndHasMoreTimeAtItsNextTry(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		needs  time.Duration
		seam   func(*Service) *func(string)
		edited bool
	}{
		{"it needs 30 s under its lock", 30 * time.Second, func(s *Service) *func(string) { return &s.afterSettleLock }, false},
		{"it needs 30 s under its lock, while a person types", 30 * time.Second, func(s *Service) *func(string) { return &s.afterSettleLock }, true},
		{"it needs five minutes before its lock", 5 * time.Minute, func(s *Service) *func(string) { return &s.afterSettleWarm }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			l := newSettledDocument(t)
			live, before := l.service.srv.GetDoc(l.document), l.version(t)
			words := []string{"start", "edited"}
			types := func(word string) {
				if test.edited {
					editLiveTree(t, l.service, l.document, replaceRun("start", "start "+word))
					words = append(words, word)
				}
			}
			tries := 0
			*test.seam(l.service) = func(string) {
				if tries++; tries <= 4 {
					l.fake.Advance(test.needs)
					types(fmt.Sprintf("during%d", tries))
				}
			}
			l.edit(t, replaceRun("start", "start edited"))
			l.fake.Advance(DefaultSettle)
			for stops := 1; stops <= 3; stops++ {
				if tries != stops {
					t.Fatalf("%d tries ran, want %d", tries, stops)
				}
				waitForLandedAppends(t, l.service, l.document)
				l.requireStopped(t, live, stops)
				left := time.Minute
				for _, until := range []time.Duration{time.Minute, 1500 * time.Millisecond, 500 * time.Millisecond} {
					l.fake.Advance(left - until)
					left = until
					types(fmt.Sprintf("try%dleft%s", stops, until))
					waitForLandedAppends(t, l.service, l.document)
					if tries != stops {
						t.Fatalf("a try ran %s before it was due: %d, want %d", until, tries, stops)
					}
				}
				l.fake.Advance(left)
			}
			if after := l.version(t); tries != 4 || after != before+1 {
				t.Fatalf("the document's latest version is %d after %d tries, want %d after 4; the row holds %+v", after, tries, before+1, l.row(t))
			}
			waitForLandedAppends(t, l.service, l.document)
			if row := l.row(t); row.stops != 0 || row.owed && !test.edited {
				t.Errorf("after its version the row holds %+v, want no stops, and nothing owed unless a person typed meanwhile (%t)", row, test.edited)
			}
			settleCurrentGeneration(t, l.service, l.document)
			l.requireOpen(t, live)
			l.requireStoredOnce(t, words...)
		})
	}
}

func TestAnotherProcessGivesTheNextTryOfADocumentMoreTime(t *testing.T) {
	t.Parallel()
	first := newSettledDocument(t)
	needs := func(l *limitedSettlement) {
		l.service.afterSettleLock = func(string) { l.fake.Advance(8 * time.Second) }
	}
	needs(first)
	first.edit(t, replaceRun("start", "start edited"))
	first.fake.Advance(DefaultSettle)
	first.requireStopped(t, first.service.srv.GetDoc(first.document), 1)
	before, due := first.version(t), first.row(t).retryAt

	second := newLimitedSettlement(t, storetest.SecondProcess(t, first.database), first.document, due.Add(-30*time.Second))
	needs(second)
	resumes := func() {
		if err := second.service.resumeOwedSettlements(context.Background(), 0); err != nil {
			t.Fatalf("resume the owed settlements: %v", err)
		}
		second.fake.Advance(DefaultSettle)
	}
	resumes()
	if after, row := second.version(t), second.row(t); after != before || row.stops != 1 {
		t.Fatalf("28 s before its next try the document has version %d and the row holds %+v, want version %d and one stop", after, row, before)
	}
	second.fake.Set(due.Add(-500 * time.Millisecond))
	editLiveTree(t, second.service, second.document, replaceRun("start", "start before"))
	waitForLandedAppends(t, second.service, second.document)
	second.fake.Set(due)
	resumes()
	if after, row := second.version(t), second.row(t); after != before+1 || row.owed {
		t.Fatalf("after the other process's try the document has version %d and the row holds %+v, want version %d and nothing owed", after, row, before+1)
	}
	second.requireStoredOnce(t, "start", "edited")
}

func TestASettlementBehindAStuckReadOfItsDocumentIsStopped(t *testing.T) {
	t.Parallel()
	l := newSettledDocument(t)
	live := l.service.srv.GetDoc(l.document)
	stuck := l.service.instanceOf(live).catchUp
	locked, settled := make(chan struct{}), make(chan struct{})
	l.service.afterSettleLock = func(string) { close(locked) }
	l.edit(t, replaceRun("start", "start edited"))
	if err := stuck.Acquire(testwait.Context(t), 1); err != nil {
		t.Fatalf("hold the document's reads: %v", err)
	}
	go func() {
		defer close(settled)
		l.fake.Advance(DefaultSettle)
	}()
	testwait.Receive(t, "the settlement to have its lock", locked)
	l.fake.Advance(5 * time.Second)
	testwait.Receive(t, "the settlement to stop", settled)
	stuck.Release(1)
	l.requireStopped(t, live, 1)
	l.service.afterSettleLock = nil
	l.fake.Advance(time.Minute)
	l.requireOpen(t, live)
	l.requireStoredOnce(t, "start", "edited")
}

func TestASettlementThatWaitsPastItsLimitForItsDocumentToCloseIsStopped(t *testing.T) {
	t.Parallel()
	l := newSettledDocument(t)
	live := l.service.srv.GetDoc(l.document)
	l.edit(t, replaceRun("start", "start edited"))
	waits := make(chan struct{}, 1)
	l.service.awaitingRetirement = func(string) { signal(waits) }
	closing, letClose := holdCloses(t, l.service)
	closed := make(chan error, 1)
	go func() {
		_, err := l.service.retireRoom(withRoomClose(context.Background()), l.document, func(*roomState, *crdt.Doc) bool { return true }, retireOptions{})
		closed <- err
	}()
	testwait.Receive(t, "the document to start its close", closing)
	due := DefaultSettle
	for stops := 1; stops <= 3; stops++ {
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			l.fake.Advance(due)
		}()
		testwait.Receive(t, "the settlement to wait for the close", waits)
		l.fake.Advance(time.Minute)
		testwait.Receive(t, "the settlement to stop", settled)
		l.requireStopped(t, live, stops)
		due = time.Minute
	}
	letClose()
	if err := testwait.Receive(t, "the document to close", closed); err != nil {
		t.Fatalf("close the document: %v", err)
	}
	l.fake.Advance(time.Minute)
	if row := l.row(t); row.owed {
		t.Errorf("after its close the document still owes its settlement: %+v", row)
	}
	l.requireStoredOnce(t, "start", "edited")
}

func TestASettlementPastItsLimitAfterItsFirstChangeStoresItsVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		edit func(*testing.T) func(*pmdoc.Node) *pmdoc.Node
		late func(l *limitedSettlement, passes func())
	}{
		{"after it gave a block its id", func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendUnidentifiedBlocks(t, "edited") }, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleReconcile = func(string) { passes() }
		}},
		{"in the last write of one that changed nothing", func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return replaceRun("start", "start edited") }, func(l *limitedSettlement, passes func()) {
			l.service.afterSettleVersionWrite = func(string) error {
				passes()
				return nil
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			l := newSettledDocument(t)
			l.settlesOnlyWhenTold()
			l.edit(t, test.edit(t))
			live, before := l.service.srv.GetDoc(l.document), l.version(t)
			var passed atomic.Int32
			test.late(l, func() {
				passed.Add(1)
				l.fake.Advance(20 * time.Second)
			})
			settleNow(l.service, l.document)
			if after := l.version(t); passed.Load() != 1 || after != before+1 {
				t.Fatalf("the document's latest version is %d after %d settlements, want %d after one", after, passed.Load(), before+1)
			}
			if row := l.row(t); row.owed {
				t.Errorf("the settled document still owes: %+v", row)
			}
			l.requireOpen(t, live)
			l.requireStoredOnce(t, "start", "edited")
		})
	}
}

func TestADocumentWhoseDatabaseStopsAnsweringLoadsAgainWithEachEditOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		lastWrite bool
		typing    bool
	}{
		{"after the settlement's first change", false, false},
		{"in the settlement's last write", true, false},
		{"in the settlement's last write, while a browser's edit waits", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			loadsAgainOnceTheDatabaseAnswers(t, test.lastWrite, test.typing)
		})
	}
}

func loadsAgainOnceTheDatabaseAnswers(t *testing.T, lastWrite, typing bool) {
	t.Helper()
	l := newSettledDocument(t)
	l.settlesOnlyWhenTold()
	server := newTestServer(t, l.service)
	alice := connectWriter(t, server.URL, l.document, "alice")
	if err := alice.AwaitText(t, peerMarkdown, roomMarkdown(t, l.service, l.document)); err != nil {
		t.Fatalf("the browser never held the document: %v", err)
	}
	block := topBlockIDs(liveRoomTree(t, l.service, l.document))[0]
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
	l.edit(t, appendUnidentifiedBlocks(t, "prepared"))

	silent, err := storetest.SecondProcess(t, l.database).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction that keeps the database from answering: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
	live := l.service.srv.GetDoc(l.document)
	var kept []byte
	changed, settled := make(chan struct{}), make(chan struct{})
	l.service.afterSettleReconcile = func(string) {
		defer close(changed)
		if !lastWrite {
			l.fake.Advance(31 * time.Second)
			return
		}
		if _, err := silent.Exec(context.Background(), `lock table doc_updates in share mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
		if typing {
			kept = send("unanswered")
			if !testwait.HeldBeforeGiveUp(t, func() bool {
				return strings.Contains(string(crdt.EncodeStateAsUpdateV1(live, nil)), "unanswered")
			}) {
				t.Error("the browser's edit never reached the document that the settlement had changed")
			}
		}
	}
	go func() {
		defer close(settled)
		settleNow(l.service, l.document)
	}()
	testwait.Receive(t, "the settlement to change the document", changed)
	if lastWrite {
		testwait.Until(t, "the settlement to wait for the database", func() (int, bool) {
			waiting := lockWaits(t, context.Background(), l.database, "%doc_updates%")
			return waiting, waiting > 0
		})
		l.fake.Advance(31 * time.Second)
	}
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
	if got := l.row(t); !got.owed || got.stops != 1 {
		t.Errorf("the owed settlement reads %+v, want it owed after one stop", got)
	}
	words := []string{"start", "acknowledged", "prepared"}
	if typing {
		again := docstest.Dial(t, socketURL(server.URL, l.document), http.Header{"X-Dispatch-User": []string{"alice"}}, l.document, alice.Doc)
		if scope, err := again.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || scope != "read-write" {
			t.Fatalf("the browser that connects again was granted %q (%v), want read-write", scope, err)
		}
		if err := again.Write(ygsync.EncodeUpdate(kept)); err != nil {
			t.Fatalf("send the edit that no answer came for: %v", err)
		}
		testwait.Until(t, "the browser's last edit to reach the document again", func() (string, bool) {
			markdown := roomMarkdown(t, l.service, l.document)
			return markdown, strings.Contains(markdown, "unanswered")
		})
		words = append(words, "unanswered")
	} else if err := l.service.warmLiveDocument(context.Background(), l.document); err != nil {
		t.Fatalf("load the document again: %v", err)
	}
	l.fake.Advance(time.Minute)
	settleCurrentGeneration(t, l.service, l.document)
	l.requireStoredOnce(t, words...)
}

func TestALaterTryJudgesTheDocumentThatItRead(t *testing.T) {
	t.Parallel()
	const question = ":::ask{#whose urgency=\"med\" multiple=\"false\"}\nWhose question is this?\n:::\n"
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	withoutLast := func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:len(tree.Children)-1]
		return tree
	}
	stoppedOnce := func(t *testing.T, connection uint64, edit func(*pmdoc.Node) *pmdoc.Node) *limitedSettlement {
		t.Helper()
		l := newSettledDocument(t)
		l.service.afterSettleLock = func(string) { l.fake.Advance(6 * time.Second) }
		editAsConnectedPeer(t, l.service, l.document, connection, alice, edit)
		waitForLandedAppends(t, l.service, l.document)
		l.fake.Advance(DefaultSettle)
		l.requireStopped(t, l.service.srv.GetDoc(l.document), 1)
		l.service.afterSettleLock = nil
		l.settlesOnlyWhenTold()
		return l
	}
	t.Run("a question stays its writer's when another person writes it anew meanwhile", func(t *testing.T) {
		t.Parallel()
		l := stoppedOnce(t, 1, appendBlocks(t, question))
		l.service.afterSettleTreeRead = func(string, *pmdoc.Node) {
			l.service.afterSettleTreeRead = nil
			editAsConnectedPeer(t, l.service, l.document, 2, bob, withoutLast)
			editAsConnectedPeer(t, l.service, l.document, 2, bob, appendBlocks(t, question))
		}
		l.fake.Advance(time.Minute)
		if author := blockAskAuthor(t, l.service, l.document, "whose"); author != alice {
			t.Fatalf("the question of the tree that the settlement read is %v's, want %v's, who wrote it", author, alice)
		}
	})
	t.Run("a repair that finds nothing to do gives no time for a change", func(t *testing.T) {
		t.Parallel()
		l := stoppedOnce(t, 1, appendUnidentifiedBlocks(t, "edited"))
		live, stamped := l.service.srv.GetDoc(l.document), false
		l.service.afterSettleTreeRead = func(string, *pmdoc.Node) {
			l.service.afterSettleTreeRead = nil
			editLiveTree(t, l.service, l.document, withoutLast)
		}
		l.service.afterSettleStamp = func(string) {
			stamped = true
			l.fake.Advance(11 * time.Second)
		}
		l.fake.Advance(time.Minute)
		if !stamped {
			t.Fatal("precondition: the settlement looked for no block to name")
		}
		l.requireStopped(t, live, 2)
	})
}

func TestASettlementThatWaitsForACopyKeepsTheTimeOfItsStart(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service := &Service{clock: fake, settlementLimits: defaultSettlementLimits}
	_, limit := service.limitSettlement(context.Background())
	defer limit.close()
	fake.Advance(50 * time.Second)
	limit.hasLock(0)
	fake.Advance(4 * time.Second)
	limit.readsOn()
	fake.Advance(5 * time.Second)
	if err := limit.ended(); err != nil {
		t.Fatalf("the settlement was stopped before 60 s: %v", err)
	}
	fake.Advance(time.Second)
	if err := limit.ended(); !errors.Is(err, errSettlementDeadline) {
		t.Fatalf("the settlement was ended by %v 60 s after its start, want %v", err, errSettlementDeadline)
	}
}

func TestALoadGoesOnWhenItsSettlementIsStopped(t *testing.T) {
	t.Parallel()
	first := newSettledDocument(t)
	first.settlesOnlyWhenTold()
	first.edit(t, replaceRun("start", "start edited"))
	l := newLimitedSettlement(t, storetest.SecondProcess(t, first.database), first.document, time.Now())
	l.settlesOnlyWhenTold()
	holdRoomsResident(t, l.service)
	var loads atomic.Int32
	loading, answers := make(chan struct{}, 1), make(chan struct{})
	answer := sync.OnceFunc(func() { close(answers) })
	testcleanup.Add(t, answer)
	l.service.afterLoadDeletesRead = func(string) {
		loads.Add(1)
		signal(loading)
		<-answers
	}
	settled := make(chan settleOutcome, 1)
	go func() { settled <- settleAtOnce(context.Background(), l.service, l.document) }()
	testwait.Receive(t, "the settlement to load its document", loading)
	l.fake.Advance(time.Minute)
	if outcome := testwait.Receive(t, "the settlement to stop", settled); outcome.next != settleStopped {
		t.Fatalf("the settlement ended with %+v, want it stopped at its limit", outcome)
	}
	answer()
	testwait.Until(t, "the document to open with the same load", func() (string, bool) {
		open := l.service.srv.GetDoc(l.document) != nil
		return fmt.Sprintf("open %t", open), open
	})
	l.fake.Advance(time.Minute)
	settleCurrentGeneration(t, l.service, l.document)
	if loads.Load() != 1 {
		t.Errorf("the document was loaded %d times, want once", loads.Load())
	}
	l.requireStoredOnce(t, "start", "edited")
}

func TestTheLastWriteOfASettlementHasTimeForEachOfItsBlocks(t *testing.T) {
	t.Parallel()
	l := newSettledDocument(t)
	l.settlesOnlyWhenTold()
	l.edit(t, appendBlocks(t, strings.Repeat("Text.\n\n", 300)))
	blocks := len(liveRoomTree(t, l.service, l.document).Children)
	l.service.afterSettleVersionWrite = func(string) error {
		l.fake.AwaitArmedAt(t, fmt.Sprintf("the limit of a last write of %d blocks", blocks), l.fake.Now().Add(30*time.Second+time.Duration(blocks)*900*time.Microsecond))
		return nil
	}
	settleNow(l.service, l.document)
	if row := l.row(t); blocks <= 300 || row.owed {
		t.Fatalf("the document of %d blocks still owes its settlement: %+v", blocks, row)
	}
}

func TestTheTimeOfASettlementGrowsWithItsDocument(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service := &Service{clock: fake, settlementLimits: defaultSettlementLimits}
	_, limit := service.limitSettlement(context.Background())
	defer limit.close()
	limit.allow(0, 50_000)
	fake.Advance(time.Minute + 44*time.Second)
	if err := limit.ended(); err != nil {
		t.Fatalf("the settlement of 50,000 blocks was stopped before 105 s: %v", err)
	}
	fake.Advance(time.Second)
	if err := limit.ended(); !errors.Is(err, errSettlementDeadline) {
		t.Fatalf("the settlement of 50,000 blocks was ended by %v after 105 s, want %v", err, errSettlementDeadline)
	}
}
