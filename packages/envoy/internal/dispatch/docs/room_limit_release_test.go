package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fillWithPages(t *testing.T, service *Service, serverURL string, ids []string) {
	t.Helper()
	for _, id := range ids {
		admitSocket(t, serverURL, id, "a page of a document that fills the limit")
	}
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	service.roomSlots.limit = service.roomSlots.charged
}

func keepSilentPagesConnected(service *Service) {
	service.srv.HandshakeTimeout = time.Hour
}

func lowerLimit(service *Service, limit int64) {
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	service.roomSlots.limit = limit
	service.closeOverLimitLocked()
}

func awaitLimitCloses(t *testing.T, service *Service) {
	t.Helper()
	testwait.Returns(t, "the closes for the limit to end", service.evictions.Wait)
}

func awaitOnlyOpen(t *testing.T, service *Service, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	testwait.Until(t, what, func() (string, bool) {
		open, charged := service.ResidentRooms(), chargedSum(service)
		return fmt.Sprintf("%v open, %d charged of %d", open, charged, service.roomSlots.limit),
			slices.Equal(open, want) && charged <= service.roomSlots.limit
	})
}

func awaitSaved(t *testing.T, service *Service, id, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a save of the document to hold %q", text), func() (string, bool) {
		saved := latestVersionMarkdown(t, service, id)
		return saved[:min(len(saved), 60)], strings.Contains(saved, text)
	})
}

func noteSaveCharge(service *Service, id string) func() int64 {
	var charged atomic.Int64
	service.afterSettleWarm = func(room string) {
		if room == id {
			charged.Store(chargedSum(service))
		}
	}
	return charged.Load
}

func writeAsAgent(service *Service, id, text string, beforeCommit func() error) error {
	return joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: text}}, limitAgent, nil); err != nil {
			return err
		}
		return beforeCommit()
	})
}

func atOnce() error { return nil }

func TestMoreASaveOwedByAnotherProcessOpensItsDocumentPastTheLimit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	other, _ := newTestServiceInstance(t, database)
	ids := denseDocuments(t, service, 3, 2)
	openedAt := noteSaveCharge(service, ids[2])
	fillWithPages(t, service, server.URL, ids[:2])
	commitWithNoPage(t, other, ids[2], "Owed by another process.")
	waitForLandedAppends(t, other, ids[2])
	refuseBusyPage(t, service, server.URL, ids[2], "a page on the third document while both others are in use")
	if strings.Contains(latestVersionMarkdown(t, service, ids[2]), "Owed by") {
		t.Fatal("the version holds the edit already, so no save is owed")
	}

	if err := service.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	awaitSaved(t, service, ids[2], "Owed by another process.")
	if openedAt() <= service.roomSlots.limit {
		t.Errorf("the save opened its document at a charge of %d, want it past the limit of %d", openedAt(), service.roomSlots.limit)
	}
	awaitOnlyOpen(t, service, "the saved document to close, and the charge to be within the limit again", ids[0], ids[1])
}

func TestAnAgentsWriteToAClosedDocumentIsSavedPastTheLimitAndTheDocumentCloses(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	ids := denseDocuments(t, service, 3, 2)
	openedAt := noteSaveCharge(service, ids[2])
	fillWithPages(t, service, server.URL, ids[:2])

	if err := writeAsAgent(service, ids[2], "Written by an agent.", atOnce); err != nil {
		t.Fatalf("an agent's write with the limit full: %v", err)
	}
	awaitSaved(t, service, ids[2], "Written by an agent.")
	if openedAt() <= service.roomSlots.limit {
		t.Errorf("the save opened its document at a charge of %d, want it past the limit of %d", openedAt(), service.roomSlots.limit)
	}
	awaitOnlyOpen(t, service, "the document of the agent's write to close once it is saved", ids[0], ids[1])
}

func TestAWriteThatIsRolledBackPastTheLimitLetsItsDocumentClose(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	keepSilentPagesConnected(service)
	ids := denseDocuments(t, service, 2, 2)
	admitSocket(t, server.URL, ids[0], "the document of a page")
	openWithNoPage(t, service, ids[1])
	live := service.srv.GetDoc(ids[1])

	rolledBack := errors.New("the write is given up")
	err := writeAsAgent(service, ids[1], "Never stored.", func() error {
		lowerLimit(service, chargeOf(service, ids[0]))
		awaitLimitCloses(t, service)
		if service.srv.GetDoc(ids[1]) != live {
			t.Error("the process closed the document that the agent writes to")
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatalf("the agent's write = %v, want it given up", err)
	}
	awaitOnlyOpen(t, service, "the document to close once the write was given up", ids[0])
	if owed, err := settlementPending(context.Background(), service.store.Pool, ids[1]); err != nil || owed {
		t.Errorf("the document owes a save = %t (%v), want none for a write that stored nothing", owed, err)
	}
}

func TestASavedDocumentWithinTheLimitStaysOpen(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	id := denseDocuments(t, service, 1, 2)[0]
	openWithNoPage(t, service, id)
	live := service.srv.GetDoc(id)

	if err := writeAsAgent(service, id, "Saved within the limit.", atOnce); err != nil {
		t.Fatalf("an agent's write: %v", err)
	}
	awaitSaved(t, service, id, "Saved within the limit.")
	testwait.Until(t, "nothing to use the saved document", func() (bool, bool) {
		state := service.lockState(id)
		defer service.unlockState(id, state)
		unused := service.unusedLocked(state)
		return unused, unused
	})
	awaitLimitCloses(t, service)
	if closes := service.limitCloses.Load(); service.srv.GetDoc(id) != live || closes != 0 {
		t.Errorf("the saved document is open as before: %t, after %d closes for the limit; want it kept open", service.srv.GetDoc(id) == live, closes)
	}
}

func TestADocumentLargerThanTheLimitClosesOnceItIsSaved(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	id := denseDocuments(t, service, 1, 2)[0]
	if charge := roomCharge(storeRows(t, service.store, id, markdownRows(t, strings.Repeat("# a\n\n", 2048)))); charge <= service.roomSlots.limit {
		t.Fatalf("the document is charged %d, within the limit of %d", charge, service.roomSlots.limit)
	}
	openedAt := noteSaveCharge(service, id)

	commitWithNoPage(t, service, id, "Saved past the whole limit.")
	awaitSaved(t, service, id, "Saved past the whole limit.")
	if openedAt() != service.roomSlots.limit {
		t.Errorf("the document was charged %d while its save ran, want the whole limit of %d", openedAt(), service.roomSlots.limit)
	}
	awaitOnlyOpen(t, service, "the document larger than the limit to close once it is saved")
	testwait.Until(t, "the closed document to give its whole charge back", func() (int64, bool) {
		charged := chargedSum(service)
		return charged, charged == 0
	})
}

func TestMoreAPageClosesAsManyUnusedDocumentsAsItNeeds(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	small := headingDocuments(t, service, 256, 3, 3)
	large := createEmptyDocument(t, service.store, 0)
	needs := roomCharge(storeRows(t, service.store, large, markdownRows(t, strings.Repeat("# a\n\n", 600))))
	for _, id := range small {
		openWithNoPage(t, service, id)
	}
	one, limit := chargeOf(service, small[0]), service.roomSlots.limit
	if limit-3*one-needs >= -one || limit-one-needs < 0 {
		t.Fatalf("limit %d, three documents of %d and one of %d: the page must need exactly two closes", limit, one, needs)
	}

	connection, code := tryPage(t, server.URL, large)
	figures, open := service.RoomFigures(), service.ResidentRooms()
	if connection == nil || figures.LimitCloses != 2 || figures.RefusedPages != 0 || figures.ChargedBytes > figures.LimitBytes || len(open) != 2 {
		t.Errorf("the page's first attempt was let in: %t (code %d), after %d closes and %d refusals, with %v open and %d of %d bytes charged; want it let in after two closes, within the limit",
			connection != nil, code, figures.LimitCloses, figures.RefusedPages, open, figures.ChargedBytes, figures.LimitBytes)
	}
}

func TestMoreUnstoredTextAloneKeepsADocumentOpen(t *testing.T) {
	t.Parallel()
	deps := testServiceDeps(storetest.Open(t))
	deps.Settle, deps.TestHooks = time.Hour, true
	service := New(deps)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := newTestServer(t, service)
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	stored := storedBytes(t, service, ids[0])
	if err := service.HoldRoomPersistenceUntilFlush(ids[0], time.Hour); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(ids[0]) })
	commitWithNoPage(t, service, ids[0], "Held.")
	live := service.srv.GetDoc(ids[0])
	testwait.Until(t, "the save of the commit to be due", func() (bool, bool) {
		state := service.lockState(ids[0])
		defer service.unlockState(ids[0], state)
		due := service.stopSettleTimer(state.settle)
		if due {
			state.unsettled = false
		}
		return due, due
	})
	requireUnstoredTextAlone := func(when string) {
		t.Helper()
		state := service.lockState(ids[0])
		saves := state.settling > 0 || state.unsettled || service.isSettleTimerArmed(state.settle)
		service.unlockState(ids[0], state)
		if now := storedBytes(t, service, ids[0]); saves || !service.hasDurableAppend(ids[0]) || now != stored {
			t.Fatalf("%s: a save of the document is due or runs: %t, its text waits to be stored: %t, and its rows went from %d to %d bytes; want unstored text and no save",
				when, saves, service.hasDurableAppend(ids[0]), stored, now)
		}
	}

	requireUnstoredTextAlone("before the page comes")
	refuseBusyPage(t, service, server.URL, ids[1], "a page while the only other document holds unstored text")
	if service.srv.GetDoc(ids[0]) != live {
		t.Error("the document that holds unstored text closed for another page")
	}
	requireUnstoredTextAlone("after the page was refused")
	service.hooks.releaseFlushHold(ids[0])
	waitForLandedAppends(t, service, ids[0])
	if text := storedMarkdownOf(t, service, ids[0]); !strings.Contains(text, "Held.") {
		t.Error("the document lost its text")
	}
}

func TestAnAgentsWriteWaitsForItsDocumentsCloseForTheLimitAndIsSaved(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	ids := denseDocuments(t, service, 2, 2)
	closing, waiting, resume := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	finishClose := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, finishClose)
	service.afterRetireReserved = func(room string) {
		if room == ids[1] {
			signal(closing)
			<-resume
		}
	}
	service.awaitingRetirement = func(room string) {
		if room == ids[1] {
			signal(waiting)
		}
	}
	admitSocket(t, server.URL, ids[0], "the document of a page")
	openWithNoPage(t, service, ids[1])

	lowerLimit(service, chargeOf(service, ids[0]))
	testwait.Receive(t, "the unused document to start closing", closing)
	written := make(chan error, 1)
	go func() { written <- writeAsAgent(service, ids[1], "Written during the close.", atOnce) }()
	testwait.Receive(t, "the agent's write to wait for the close", waiting)
	finishClose()
	if err := testwait.Receive(t, "the agent's write to commit", written); err != nil {
		t.Fatalf("the agent's write: %v", err)
	}
	awaitSaved(t, service, ids[1], "Written during the close.")
	awaitOnlyOpen(t, service, "the document to close again once the write is saved", ids[0])
}

func TestACloseForTheLimitGivesWayToAWriteAndTheDocumentClosesOnceItIsSaved(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = 5 * time.Millisecond
	ids := denseDocuments(t, service, 2, 2)
	closing, resume := make(chan struct{}, 1), make(chan struct{})
	resumeClose := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, resumeClose)
	service.retireEntered = func(room string) {
		if room == ids[1] {
			signal(closing)
			<-resume
		}
	}
	admitSocket(t, server.URL, ids[0], "the document of a page")
	openWithNoPage(t, service, ids[1])
	live := service.srv.GetDoc(ids[1])

	lowerLimit(service, chargeOf(service, ids[0]))
	testwait.Receive(t, "the close to pick the unused document", closing)
	writing, commit, written := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	letCommit := sync.OnceFunc(func() { close(commit) })
	testcleanup.Add(t, letCommit)
	go func() {
		written <- writeAsAgent(service, ids[1], "Written before the close.", func() error {
			close(writing)
			<-commit
			return nil
		})
	}()
	testwait.Receive(t, "the agent's write to take the document", writing)
	resumeClose()
	awaitLimitCloses(t, service)
	if service.srv.GetDoc(ids[1]) != live {
		t.Error("the process closed the document that the agent writes to")
	}
	letCommit()
	if err := testwait.Receive(t, "the agent's write to commit", written); err != nil {
		t.Fatalf("the agent's write: %v", err)
	}
	awaitSaved(t, service, ids[1], "Written before the close.")
	awaitOnlyOpen(t, service, "the document to close once the write is saved", ids[0])
}

func TestADocumentWhoseReadStoppedACloseForTheLimitClosesOnceTheReadEnds(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	keepSilentPagesConnected(service)
	ids := denseDocuments(t, service, 2, 2)
	gaveWay := make(chan struct{}, 1)
	service.afterRetireLeft = func(room string) {
		if room == ids[1] {
			signal(gaveWay)
		}
	}
	admitSocket(t, server.URL, ids[0], "the document of a page")
	openWithNoPage(t, service, ids[1])

	reading, resume, read := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	endRead := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, endRead)
	go func() {
		read <- service.srv.Apply(context.Background(), ids[1], func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(reading)
			<-resume
		})
	}()
	testwait.Receive(t, "the read to start", reading)
	lowerLimit(service, chargeOf(service, ids[0]))
	testwait.Receive(t, "the close to give way to the read", gaveWay)
	endRead()
	if err := testwait.Receive(t, "the read to end", read); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("read the document: %v", err)
	}
	awaitOnlyOpen(t, service, "the document to close once its read ended", ids[0])
}

func TestADocumentPastTheLimitClosesOnceItsLastUpdateIsStored(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	keepSilentPagesConnected(service)
	ids := denseDocuments(t, service, 2, 2)
	admitSocket(t, server.URL, ids[0], "the document of a page")
	openWithNoPage(t, service, ids[1])
	live := service.srv.GetDoc(ids[1])

	update := []byte("an update on its way to its row")
	service.queueUpdateClass(ids[1], update, documentUpdateClass{durable: true}, false)
	lowerLimit(service, chargeOf(service, ids[0]))
	awaitLimitCloses(t, service)
	if service.srv.GetDoc(ids[1]) != live {
		t.Fatal("the process closed a document whose update is not stored")
	}
	class, state, found := service.consumeUpdateClass(ids[1], update)
	if !found {
		t.Fatal("the document's record lost its update")
	}
	service.finishUpdateClass(ids[1], state, class)
	awaitOnlyOpen(t, service, "the document to close once its update is stored", ids[0])
}

func TestADocumentPastTheLimitClosesOnceItsWaitingUpdatesAreStored(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	keepSilentPagesConnected(service)
	ids := denseDocuments(t, service, 2, 2)
	ended := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r)
		if socketRoom(r) == ids[1] {
			ended <- struct{}{}
		}
	}))
	testcleanup.Add(t, server.Close)
	storing, resume := make(chan struct{}, 1), make(chan struct{})
	storeThem := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, storeThem)
	service.beforeParkedAppend = func(room string) {
		if room == ids[1] {
			signal(storing)
			<-resume
		}
	}
	admitSocket(t, server.URL, ids[0], "the document of a page")
	page := connectWriter(t, server.URL, ids[1], "alice")
	live, stored := service.srv.GetDoc(ids[1]), storedBytes(t, service, ids[1])
	writer := crdt.New()
	docspeer.Transact(writer, limitParagraph("An edit that the server never gets."))
	if err := page.Write(ygsync.EncodeUpdate(docspeer.Transact(writer, limitParagraph("An edit that waits for it.")))); err != nil {
		t.Fatalf("send an update that waits for a missing edit: %v", err)
	}
	testwait.Receive(t, "the waiting update to be on its way to its row", storing)
	page.Close()
	testwait.Receive(t, "the page's handler and limit check to end", ended)

	lowerLimit(service, chargeOf(service, ids[0]))
	awaitLimitCloses(t, service)
	if service.srv.GetDoc(ids[1]) != live {
		t.Fatal("the process closed a document whose waiting update is not stored")
	}
	storeThem()
	awaitOnlyOpen(t, service, "the document to close once its waiting update is stored", ids[0])
	if now := storedBytes(t, service, ids[1]); now <= stored {
		t.Errorf("the document's rows hold %d bytes, as many as the %d before the waiting update", now, stored)
	}
}

func TestABackfillKeepsItsDocumentOpenPastTheLimitUntilItsRepairIsStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	id := createDocuments(t, service.store, 1)[0]
	storeRows(t, service.store, id, [][]byte{docspeer.Transact(crdt.New(), limitParagraph("A paragraph with no block id."))})
	openWithNoPage(t, service, id)
	live := service.srv.GetDoc(id)

	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
	if err := lockDocumentRoom(ctx, holder, id); err != nil {
		t.Fatal(err)
	}
	backfilled := make(chan BlockIDBackfill, 1)
	go func() { backfilled <- service.backfillBlockIDs(ctx, id) }()
	testwait.UntilBeforeAnswer(t, "the backfill to wait for the document's lock with its repair not stored", "the backfill", backfilled, func() (int, bool) {
		waits := lockWaits(t, ctx, service.store, "%pg_advisory_xact_lock(hashtext%")
		return waits, waits > 0
	})
	lowerLimit(service, 1)
	awaitLimitCloses(t, service)
	if service.srv.GetDoc(id) != live {
		t.Error("the process closed a document whose repair is not stored")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the backfill take the document's lock: %v", err)
	}
	if report := testwait.Receive(t, "the backfill to end", backfilled); report.Err != nil || report.Stamped == 0 {
		t.Errorf("the backfill's report = %+v, want its repair stored", report)
	}
	awaitOnlyOpen(t, service, "the document to close once its repair is stored")
}
