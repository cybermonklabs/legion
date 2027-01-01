//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var limitAgent = model.Actor{Kind: "session", ID: "agent"}

func denseDocuments(t *testing.T, service *Service, n, fit int) []string {
	t.Helper()
	return headingDocuments(t, service, 256, n, fit)
}

func headingDocuments(t *testing.T, service *Service, headings, n, fit int) []string {
	t.Helper()
	ids := createDocuments(t, service.store, n)
	rows := markdownRows(t, strings.Repeat("# a\n\n", headings))
	for _, id := range ids {
		storeRows(t, service.store, id, rows)
	}
	beforeLoad, loaded := storedLogOf(t, service, ids[0]).charge(), loadedCharge(t, service, ids[0])
	service.roomSlots.limit = int64(fit-1)*loaded + beforeLoad + loaded/2
	return ids
}

func loadedCharge(t *testing.T, service *Service, id string) int64 {
	t.Helper()
	loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(service.store), id)
	if err != nil {
		t.Fatalf("read the history of document %s: %v", id, err)
	}
	live := newDocumentCopy()
	if err := decodeStoredState(live, loaded.Update); err != nil {
		t.Fatalf("decode the history of document %s: %v", id, err)
	}
	content := stateContentOf(loaded.Update)
	content.pieces, content.writers = piecesOf(live)
	content.valueBytes += int64(len(loaded.guarded))
	stored := storedLogOf(t, service, id)
	return min(stored.charge(), content.charge(int64(len(loaded.Update)+len(loaded.guarded)))+stored.clients*roomHeapPerClient)
}

func markdownRows(t *testing.T, markdown string) [][]byte {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse a document: %v", err)
	}
	doc := crdt.New()
	return [][]byte{docspeer.Transact(doc, func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, txn.GetXmlFragment(fragmentName), tree); err != nil {
			t.Errorf("write a document: %v", err)
		}
	})}
}

func storeRows(t *testing.T, database *store.Store, id string, rows [][]byte) (stored int64) {
	t.Helper()
	for index, update := range rows {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, $3, true)
			on conflict (artifact_id, version) do update set update = excluded.update
		`, id, index+1, update); err != nil {
			t.Fatalf("store row %d of document %s: %v", index+1, id, err)
		}
	}
	if err := database.Pool.QueryRow(context.Background(),
		`select sum(octet_length(update)) from doc_updates where artifact_id = $1`, id).Scan(&stored); err != nil {
		t.Fatalf("read the size of document %s: %v", id, err)
	}
	return stored
}

const (
	retiredClientRows = `insert into doc_retired_clients (artifact_id, client) select $1, n from generate_series(1, $2::bigint) n`
	refusedClientRows = `insert into doc_refused_clients (artifact_id, client, from_clock, cause) select $1, n, 0, 'a test' from generate_series(1, $2::bigint) n`
)

func storeClients(t *testing.T, database *store.Store, id, rows string, clients int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), rows, id, clients); err != nil {
		t.Fatalf("store the client ids of document %s: %v", id, err)
	}
}

func waitForRoomToHold(t *testing.T, service *Service, id string, page *crdt.Doc) {
	t.Helper()
	want := crdt.CaptureSnapshot(page)
	testwait.Until(t, "the room to hold what the page wrote and deleted", func() (crdt.StateVector, bool) {
		held := crdt.CaptureSnapshot(service.srv.GetDoc(id))
		return held.StateVector, crdt.EqualSnapshots(held, want)
	})
}

func chargeOf(service *Service, id string) int64 {
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	slot := service.roomSlots.rooms[id]
	charge := slot.reserved
	for _, load := range slot.loads {
		charge += load.charge
	}
	return charge
}

func chargedSum(service *Service) int64 {
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	return service.roomSlots.charged
}

func openDocuments(service *Service) []string {
	open := service.srv.Rooms()
	slices.Sort(open)
	return open
}

func openWithNoPage(t *testing.T, service *Service, id string) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatalf("open document %s with no page: %v", id, err)
	}
}

func tryPage(t *testing.T, serverURL, id string) (*gws.Conn, int) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open a page on %s: response=%v err=%v, want the socket opened", id, response, err)
	}
	_ = connection.SetReadDeadline(socketDeadline(t))
	_, _, err = connection.ReadMessage()
	_ = connection.SetReadDeadline(time.Time{})
	if err == nil {
		testcleanup.Add(t, func() { _ = connection.Close() })
		return connection, 0
	}
	var closed *gws.CloseError
	if !errors.As(err, &closed) {
		t.Fatalf("the first frame of a page on %s: %v, want the room's sync or a close", id, err)
	}
	if closed.Code == contracts.DocumentBusyCloseCode && closed.Text != contracts.DocumentBusyCloseReason {
		t.Errorf("a busy page's close says %q, want %q", closed.Text, contracts.DocumentBusyCloseReason)
	}
	_ = connection.Close()
	return nil, closed.Code
}

func refuseBusyPage(t *testing.T, service *Service, serverURL, id, what string) {
	t.Helper()
	refuseSocket(t, serverURL, id, what)
	if service.srv.GetDoc(id) != nil {
		t.Fatalf("%s: the process loaded the document", what)
	}
}

func awaitPage(t *testing.T, serverURL, id, what string) *gws.Conn {
	t.Helper()
	var connection *gws.Conn
	testwait.Until(t, what, func() (int, bool) {
		var code int
		connection, code = tryPage(t, serverURL, id)
		return code, connection != nil
	})
	return connection
}

func TestAPageOpensADocumentInPlaceOfAnUnusedOne(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 3, 2)
	openWithNoPage(t, service, ids[0])
	openWithNoPage(t, service, ids[1])

	admitSocket(t, server.URL, ids[2], "a third document while the limit holds two that nothing uses")
	open := openDocuments(service)
	if len(open) != 2 || !slices.Contains(open, ids[2]) {
		t.Errorf("the process holds %v open, want %s and one of the two others", open, ids[2])
	}
	figures := service.RoomFigures()
	if figures.LimitCloses != 1 || figures.RefusedPages != 0 || figures.ChargedBytes > figures.LimitBytes {
		t.Errorf("the room figures count %d closes, %d refused pages and %d of %d bytes charged, want one close, no refusal and a charge within the limit",
			figures.LimitCloses, figures.RefusedPages, figures.ChargedBytes, figures.LimitBytes)
	}
}

func TestAPageThatComesWhileItsDocumentClosesIsHeldToTheLimit(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	closing, waiting, resume := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	finishClose := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, finishClose)
	service.afterRetireReserved = func(room string) {
		if room == ids[0] {
			signal(closing)
			<-resume
		}
	}
	service.awaitingRetirement = func(room string) {
		if room == ids[0] {
			signal(waiting)
		}
	}
	openWithNoPage(t, service, ids[0])

	pages := []<-chan openedSocket{dialSocketAsync(t, server.URL, ids[1])}
	testwait.Receive(t, "the unused document to start closing for a page of the other", closing)
	pages = append(pages, dialSocketAsync(t, server.URL, ids[0]))
	testwait.Receive(t, "the page of the closing document to wait for the close", waiting)
	finishClose()
	admitted := 0
	for _, page := range pages {
		opened := testwait.Receive(t, "a page's socket to open", page)
		if opened.err != nil {
			t.Fatalf("open a page: %v", opened.err)
		}
		testcleanup.Add(t, func() { _ = opened.connection.Close() })
		_ = opened.connection.SetReadDeadline(socketDeadline(t))
		if _, _, err := opened.connection.ReadMessage(); err == nil {
			admitted++
		} else if !gws.IsCloseError(err, contracts.DocumentBusyCloseCode) {
			t.Errorf("a page's first frame: %v, want the room's sync or a close with %d", err, contracts.DocumentBusyCloseCode)
		}
	}
	if open, charged := openDocuments(service), chargedSum(service); admitted != 1 || len(open) != 1 || charged > service.roomSlots.limit {
		t.Errorf("%d pages were let in, with %v open and %d of %d bytes charged, want one page and its document", admitted, open, charged, service.roomSlots.limit)
	}
}

type closingDocument struct {
	waiting <-chan struct{}
	closed  <-chan error
	finish  func()
}

func holdClose(t *testing.T, service *Service, id string) closingDocument {
	t.Helper()
	closing, waiting, resume, closed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}), make(chan error, 1)
	finish := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, finish)
	service.afterRetireReserved = func(string) {
		signal(closing)
		<-resume
	}
	service.awaitingRetirement = func(string) { signal(waiting) }
	openWithNoPage(t, service, id)
	go func() {
		_, err := service.retireRoom(withRoomClose(context.Background()), id, func(*roomState, *crdt.Doc) bool { return true }, retireOptions{})
		closed <- err
	}()
	testwait.Receive(t, "the unused document to start its close", closing)
	return closingDocument{waiting: waiting, closed: closed, finish: finish}
}

func TestAPageThatWaitsForACloseLeavesItsTurnAtTheEndOfItsWait(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, server := newTestServiceInstanceOnClock(t, storetest.Open(t), nil, fake)
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	document := holdClose(t, service, ids[0])

	first := dialSocketAsync(t, server.URL, ids[1])
	testwait.Receive(t, "the first page to wait for the close", document.waiting)
	fake.Advance(loadWait)
	if closed := pageOutcome(t, "the first page's answer while the close goes on", first); closed != contracts.DocumentBusyCloseCode {
		t.Errorf("the first page's socket closed with %d, want %d (0 is an open document)", closed, contracts.DocumentBusyCloseCode)
	}

	next := dialSocketAsync(t, server.URL, ids[1])
	testwait.Receive(t, "the next page to wait for the same close", document.waiting)
	document.finish()
	if closed := pageOutcome(t, "the next page's answer once the close ended", next); closed != 0 {
		t.Errorf("the next page's socket closed with %d, want the document open", closed)
	}
	if refused := service.RoomFigures().RefusedPages; refused != 1 {
		t.Errorf("%d pages are counted as refused, want the first one alone", refused)
	}
}

func TestAPageWaitsForTheSpaceOfADocumentThatCloses(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	document := holdClose(t, service, ids[0])

	page := dialSocketAsync(t, server.URL, ids[1])
	testwait.UntilBeforeAnswer(t, "the page of the other document to wait for the close", "the page", page, func() (bool, bool) {
		select {
		case <-document.waiting:
			return true, true
		default:
			return false, false
		}
	})
	document.finish()
	if err := testwait.Receive(t, "the close to end", document.closed); err != nil {
		t.Fatalf("close the unused document: %v", err)
	}
	opened := testwait.Receive(t, "the page to open once the other document closed", page)
	if opened.err != nil {
		t.Fatalf("open the page: %v", opened.err)
	}
	testcleanup.Add(t, func() { _ = opened.connection.Close() })
	_ = opened.connection.SetReadDeadline(socketDeadline(t))
	if _, _, err := opened.connection.ReadMessage(); err != nil {
		t.Errorf("the page's first frame: %v, want the document's sync", err)
	}
}

func TestAFullLimitRefusesOnlyAPageThatOpensAnotherDocument(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, server := newTestServiceInstanceTo(t, storetest.Open(t), logger)
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 4, 2)
	first := admitSocket(t, server.URL, ids[0], "the first document")
	admitSocket(t, server.URL, ids[1], "the second document")

	refuseBusyPage(t, service, server.URL, ids[2], "a third document while pages use two")
	if held := service.connections.Load(); held != 2 {
		t.Errorf("%d connections are counted after the refusal, want the two open pages'", held)
	}
	joined := admitSocket(t, server.URL, ids[0], "a second page on an open document")
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, ids[3], []model.EditOp{{Op: "insert", After: "end", Markdown: "Written by an agent."}}, limitAgent, nil)
		return err
	}); err != nil {
		t.Errorf("an agent's write to a document that is not open, with the limit full: %v", err)
	}
	if text := storedMarkdownOf(t, service, ids[3]); !strings.Contains(text, "Written by an agent.") {
		t.Errorf("the stored document does not hold the agent's write")
	}
	refuseBusyPage(t, service, server.URL, ids[2], "the third document after the agent's write")

	leaveDocument(first)
	leaveDocument(joined)
	awaitPage(t, server.URL, ids[2], "the waiting page to open the third document once a page left")

	const started = "pages are refused as busy"
	if lines := linesHolding(logs.String(), started); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, ids[2]) {
		t.Errorf("the log says %q where refusals start, want one line that names %s", lines, ids[2])
	}
	service.refusalsEnded()
	if lines := linesHolding(logs.String(), "no page was refused as busy for a minute"); strings.Count(lines, "\n") != 1 {
		t.Errorf("the log says %q where refusals end, want one line", lines)
	}
}

func TestAPageWhoseDocumentIsSweptBeforeItJoinsKeepsTheSpace(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	admitted, resume := make(chan struct{}, 1), make(chan struct{})
	join := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, join)
	service.afterSocketIssueRead = func(room string) {
		if room == ids[0] {
			admitted <- struct{}{}
			<-resume
		}
	}
	openWithNoPage(t, service, ids[0])
	first := dialSocketAsync(t, server.URL, ids[0])
	testwait.Receive(t, "a page to be let in to the open document", admitted)
	beforeLoad := storedLogOf(t, service, ids[0]).charge()
	sweepIdleRoomsNow(service)
	if !service.roomLoadedHere(ids[0]) {
		t.Error("the idle pass closed a document that a page is joining, want it left open")
	}
	service.srv.SweepIdleRooms(time.Now().Add(service.srv.RoomIdleTimeout))
	testwait.Until(t, "ygo's sweep, which counts no joining page, to unload the document", func() (bool, bool) {
		loaded := service.roomLoadedHere(ids[0])
		return loaded, !loaded
	})
	testwait.Until(t, "the page that loads the document again to hold the price before a load", func() (int64, bool) {
		held := chargeOf(service, ids[0])
		return held, held >= beforeLoad
	})

	waiting := make(chan struct{}, 1)
	service.awaitingLoads = func(string) { signal(waiting) }
	second := dialSocketAsync(t, server.URL, ids[1])
	testwait.Receive(t, "a page of another document to wait for the first page's load", waiting)
	join()
	opened := testwait.Receive(t, "the first page's socket to open", first)
	if opened.err != nil {
		t.Fatalf("open the first page: %v", opened.err)
	}
	testcleanup.Add(t, func() { _ = opened.connection.Close() })
	_ = opened.connection.SetReadDeadline(socketDeadline(t))
	if _, _, err := opened.connection.ReadMessage(); err != nil {
		t.Errorf("the first page's first frame: %v, want the room's sync", err)
	}
	if closed := pageOutcome(t, "the other document's page to open", second); closed != contracts.DocumentBusyCloseCode {
		t.Errorf("the other document's page closed with %d, want %d once the first page's document is loaded", closed, contracts.DocumentBusyCloseCode)
	}
	if open, charged := openDocuments(service), chargedSum(service); len(open) != 1 || charged > service.roomSlots.limit {
		t.Errorf("%v are open with %d of %d bytes charged, want the first page's document within the limit", open, charged, service.roomSlots.limit)
	}
}

func TestAPageThatLeavesWhileItWaitsForSpaceIsNotRefused(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	admitSocket(t, server.URL, ids[0], "the document that takes the whole space")
	service.limitTurn <- struct{}{}
	testcleanup.Add(t, func() { <-service.limitTurn })
	connections := func(want int64) func() (int64, bool) {
		return func() (int64, bool) {
			held := service.connections.Load()
			return held, held == want
		}
	}

	dialer, connected, left := documentDialer(t), make(chan net.Conn, 1), make(chan error, 1)
	dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		connection, err := new(net.Dialer).DialContext(ctx, network, address)
		if err == nil {
			connected <- connection
		}
		return connection, err
	}
	go func() {
		connection, _, err := dialer.Dial(socketURL(server.URL, ids[1]), http.Header{"X-Dispatch-User": []string{"alice"}})
		if err == nil {
			_ = connection.Close()
		}
		left <- err
	}()
	waiting := testwait.Receive(t, "the waiting page to connect", connected)
	testcleanup.Add(t, func() { _ = waiting.Close() })
	testwait.Until(t, "the waiting page to take its connection's place", connections(2))
	admitSocket(t, server.URL, ids[0], "a page of the open document while another waits for space")
	_ = waiting.Close()
	if err := testwait.Receive(t, "the waiting page to leave", left); err == nil {
		t.Error("the page that waits for space opened, want it to wait until it left")
	}
	testwait.Until(t, "the page that left to give its place back while the wait goes on", connections(2))
	if refused := service.RoomFigures().RefusedPages; refused != 0 {
		t.Errorf("%d pages are counted as refused, want none for a page that left", refused)
	}

	gone, leave := context.WithCancel(t.Context())
	leave()
	ended := make(chan error, 1)
	go func() {
		_, err := service.takeSpace(gone, ids[1], service.roomSlots.limit)
		ended <- err
	}()
	if err := testwait.Receive(t, "the wait for space to end with its page", ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the wait for space of a page that left ended with %v, want its page's end", err)
	}
}

func TestAPageThatLeftTakesNoSpace(t *testing.T) {
	t.Parallel()
	for name, turnTaken := range map[string]bool{"while it waited for the turn": true, "before it took the turn": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := New(Deps{})
			testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
			if turnTaken {
				service.limitTurn <- struct{}{}
				testcleanup.Add(t, func() { <-service.limitTurn })
			}
			page, leave := context.WithCancel(t.Context())
			leave()
			fits, _ := service.makeSpace(page, page.Done(), "a document", roomHeapFixed)
			if charged := chargedSum(service); fits || charged != 0 {
				t.Errorf("a page that left takes space %t with %d bytes charged, want none", fits, charged)
			}
		})
	}
}

func TestASearchForSpaceClosesNothingMoreForAPageThatLeft(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 3, 2)
	openWithNoPage(t, service, ids[0])
	openWithNoPage(t, service, ids[1])
	page, leave := context.WithCancel(t.Context())
	testcleanup.Add(t, leave)
	service.afterRetireReserved = func(string) { leave() }

	fits, err := service.takeSpace(page, ids[2], service.roomSlots.limit)
	if open := openDocuments(service); fits || !errors.Is(err, context.Canceled) || len(open) != 1 {
		t.Errorf("a page that needs the whole limit and left during the first close: fits %t, %v, with %v open, want its page's end and one document still open", fits, err, open)
	}
}

func TestAPageThatComesWhileAWriteLoadsItsDocumentIsHeldToTheLimit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	loading, finish := make(chan struct{}), make(chan struct{})
	finishLoad := sync.OnceFunc(func() { close(finish) })
	loads := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), during: func() {
		close(loading)
		<-finish
	}}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = loads, time.Hour
	service := newSeamService(t, deps)
	testcleanup.Add(t, finishLoad)
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	loads.room = ids[1]
	server := newTestServer(t, service)
	admitSocket(t, server.URL, ids[0], "the document that takes the whole space")

	loads.armed.Store(true)
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), ids[1]) }()
	testwait.Receive(t, "a write to start loading the second document", loading)
	refuseSocket(t, server.URL, ids[1], "a page of the document that a write loads, with the limit full")

	service.roomSlots.mu.Lock()
	service.roomSlots.limit *= 2
	service.roomSlots.mu.Unlock()
	page := dialSocketAsync(t, server.URL, ids[1])
	testwait.Until(t, "a page to take the space of the document that a write loads", func() (int64, bool) {
		charge := chargeOf(service, ids[1])
		return charge, charge > 0
	})
	finishLoad()
	if err := testwait.Receive(t, "the write to load the document", loaded); err != nil {
		t.Fatalf("load the second document: %v", err)
	}
	opened := testwait.Receive(t, "the page's socket to open", page)
	if opened.err != nil {
		t.Fatalf("open the page: %v", opened.err)
	}
	testcleanup.Add(t, func() { _ = opened.connection.Close() })
	_ = opened.connection.SetReadDeadline(socketDeadline(t))
	if _, _, err := opened.connection.ReadMessage(); err != nil {
		t.Errorf("the page's first frame: %v, want the room's sync", err)
	}
	if charge, want := chargeOf(service, ids[1]), loadedCharge(t, service, ids[1]); charge != want {
		t.Errorf("the document that a write loaded and a page joined is charged %d, want it charged once, %d", charge, want)
	}
}

func TestARefusalForTheConnectionCapCallsNoDocumentTooLarge(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.connectionCap = 1
	ids := denseDocuments(t, service, 2, 2)
	admitSocket(t, server.URL, ids[0], "the page that takes the one connection")
	lowerLimit(service, 1)
	refuseBusyPage(t, service, server.URL, ids[1], "a page past the connection cap")
	service.busy.mu.Lock()
	defer service.busy.mu.Unlock()
	if refused, oversized := service.busy.total, service.busy.oversized; refused != 1 || len(oversized) != 0 {
		t.Errorf("%d pages were refused and %v are named as larger than the limit, want one page and no document", refused, oversized)
	}
}

func storedMarkdownOf(t *testing.T, service *Service, id string) string {
	t.Helper()
	text, err := service.Text(context.Background(), id)
	if err != nil {
		t.Fatalf("read document %s: %v", id, err)
	}
	return text
}

func limitParagraph(text string) func(*crdt.Transaction) {
	return func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	}
}

func commitWithNoPage(t *testing.T, service *Service, id, text string) {
	t.Helper()
	if err := service.srv.Apply(withOwnerVerified(context.Background()), id, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(limitParagraph(text))
	}); err != nil {
		t.Fatalf("commit to document %s: %v", id, err)
	}
}

func TestTheLimitClosesNoDocumentInUse(t *testing.T) {
	t.Parallel()
	for _, use := range []struct {
		name string
		hold func(t *testing.T, service *Service, id string) (release func())
	}{
		{"a save of it is due", func(t *testing.T, service *Service, id string) func() {
			commitWithNoPage(t, service, id, "Held.")
			waitForLandedAppends(t, service, id)
			return func() {}
		}},
		{"a save of it runs", func(t *testing.T, service *Service, id string) func() {
			saving, resume := make(chan struct{}, 1), make(chan struct{})
			service.settle = time.Millisecond
			service.afterSettleWarm = func(room string) {
				if room == id {
					signal(saving)
					<-resume
				}
			}
			commitWithNoPage(t, service, id, "Held.")
			testwait.Receive(t, "the document's save to start", saving)
			return func() { close(resume) }
		}},
		{"an agent writes to it", func(t *testing.T, service *Service, id string) func() {
			openWithNoPage(t, service, id)
			writing, commit, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				done <- joinedWrite(service, func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: "Held."}}, limitAgent, nil)
					close(writing)
					<-commit
					return err
				})
			}()
			testwait.Receive(t, "the agent's write to be ready to commit", writing)
			return func() {
				close(commit)
				if err := testwait.Receive(t, "the agent's write to commit", done); err != nil {
					t.Errorf("the agent's write: %v", err)
				}
			}
		}},
	} {
		t.Run(use.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			deps := testServiceDeps(database)
			deps.Settle = time.Hour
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
			release := use.hold(t, service, ids[0])
			var released bool
			testcleanup.Add(t, func() {
				if !released {
					release()
				}
			})
			live := service.srv.GetDoc(ids[0])
			if live == nil {
				t.Fatal("the document is not open, so nothing is tested")
			}
			refuseBusyPage(t, service, server.URL, ids[1], "a page while the only other document is in use")
			if service.srv.GetDoc(ids[0]) != live {
				t.Error("the process closed the document in use")
			}
			released = true
			release()
			if text := liveMarkdown(t, service, ids[0]); !strings.Contains(text, "Held.") {
				t.Error("the document lost the text it held while it was in use")
			}
		})
	}
}

func liveMarkdown(t *testing.T, service *Service, id string) string {
	t.Helper()
	if service.srv.GetDoc(id) == nil {
		return storedMarkdownOf(t, service, id)
	}
	return liveMarkdownOf(t, service, id)
}

func TestADocumentClosedForTheLimitHasItsEditsAtTheNextOpen(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	service.settle = time.Millisecond
	ids := denseDocuments(t, service, 2, 1)
	page := connectBrowser(t, server.URL, ids[0], "alice")
	for index := range 20 {
		if _, err := page.Send(limitParagraph(fmt.Sprintf("Edit %d.", index))); err != nil {
			t.Fatalf("type edit %d: %v", index, err)
		}
	}
	testwait.Until(t, "the room to take every edit", func() (int, bool) {
		taken := strings.Count(liveMarkdown(t, service, ids[0]), "Edit ")
		return taken, taken == 20
	})
	waitForLandedAppends(t, service, ids[0])
	page.Close()

	other := awaitPage(t, server.URL, ids[1], "a page to open the second document once the first is saved")
	if service.srv.GetDoc(ids[0]) != nil || service.limitCloses.Load() != 1 {
		t.Fatalf("the first document is open: %t, after %d closes for the limit; want it closed by one", service.srv.GetDoc(ids[0]) != nil, service.limitCloses.Load())
	}
	leaveDocument(other)
	awaitPage(t, server.URL, ids[0], "a page to open the first document again")
	if held := strings.Count(liveMarkdown(t, service, ids[0]), "Edit "); held != 20 {
		t.Errorf("the document opens again with %d of its 20 edits", held)
	}
}

func TestALoadThatFailsGivesItsSpaceBack(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	ids := denseDocuments(t, service, 3, 1)
	corruptStoredHistory(t, service.store, ids[0])
	service.afterLoadDeletesRead = func(room string) {
		if room == ids[1] {
			markDocumentDeleted(t, service.store, "DOC-1", ids[1])
		}
	}
	for _, id := range ids[:2] {
		connection, response, err := documentDialer(t).Dial(socketURL(server.URL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
		if err == nil {
			_ = connection.SetReadDeadline(socketDeadline(t))
			for err == nil {
				_, _, err = connection.ReadMessage()
			}
			_ = connection.Close()
		}
		if service.srv.GetDoc(id) != nil {
			t.Fatalf("document %s opened (response %v, %v), want its load to fail", id, response, err)
		}
		testwait.Until(t, "the failed load to give its charge back", func() (int64, bool) {
			charged := chargedSum(service)
			return charged, charged == 0
		})
	}
	admitSocket(t, server.URL, ids[2], "a page after the failed loads, with space for one document")
}

func TestADocumentLargerThanTheLimitOpensAlone(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, server := newTestServiceInstanceTo(t, storetest.Open(t), logger)
	service.srv.RoomIdleTimeout = time.Hour
	small := denseDocuments(t, service, 1, 2)[0]
	large := createEmptyDocument(t, service.store, 0)
	if charge := roomCharge(storeRows(t, service.store, large, markdownRows(t, strings.Repeat("# a\n\n", 2048)))); charge <= service.roomSlots.limit {
		t.Fatalf("the large document is charged %d, within the limit of %d", charge, service.roomSlots.limit)
	}
	page := admitSocket(t, server.URL, small, "the small document")
	refuseBusyPage(t, service, server.URL, large, "a document larger than the limit while a page has another open")
	refuseBusyPage(t, service, server.URL, large, "its next attempt")
	if lines := linesHolding(logs.String(), "larger than the whole limit"); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, large) {
		t.Errorf("the log says %q of the document larger than the limit, want one line that names %s", lines, large)
	}
	leaveDocument(page)
	awaitPage(t, server.URL, large, "the document larger than the limit to open once no other is in use")
	if charge := chargeOf(service, large); charge != service.roomSlots.limit {
		t.Errorf("the open document is charged %d, want the whole limit of %d", charge, service.roomSlots.limit)
	}
	refuseBusyPage(t, service, server.URL, small, "another document beside the one that takes the whole limit")
}

func foldAgedRows(t *testing.T, service *Service, id string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(),
		`update doc_updates set created_at = created_at - interval '1 hour' where artifact_id = $1`, id); err != nil {
		t.Fatalf("age the stored rows: %v", err)
	}
	attempt := testwait.Until(t, "the document to stay as it is during a fold", func() (compactionAttempt, bool) {
		attempt := service.tryCompaction(context.Background(), id, false)
		return attempt, attempt.try != tryLater
	})
	if attempt.try != tryCompacted {
		t.Fatalf("the fold ended %+v, want the rows folded", attempt)
	}
}

func storedRelay(t *testing.T, database *store.Store, id string, generation, through int64) roombus.Relay {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 and version > $2 order by version`, id, through)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return roombus.Relay{
		Room: id, Generation: generation, First: uint64(through) + 1, Head: uint64(through) + uint64(len(updates)), Updates: updates,
	}
}

func TestTheChargeFollowsWhatAnotherProcessStores(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	here, hereServer := newTestServiceInstance(t, database)
	there, thereServer := newTestServiceInstance(t, database)
	ids := createDocuments(t, database, 2)
	id, closed := ids[0], ids[1]
	admitSocket(t, hereServer.URL, id, "a page of the first process")
	live, opened := here.srv.GetDoc(id), chargeOf(here, id)
	cursor := here.cursorOf(live)

	writer := connectBrowser(t, thereServer.URL, id, "bob")
	const typed = 400
	for index := range typed {
		if _, err := writer.Send(limitParagraph("x")); err != nil {
			t.Fatalf("type %d: %v", index, err)
		}
	}
	testwait.Until(t, "the second process to take what its page typed", func() (int, bool) {
		held := strings.Count(liveMarkdown(t, there, id), "x")
		return held, held == typed
	})
	waitForLandedAppends(t, there, id)

	relay := storedRelay(t, database, id, cursor.historyGeneration(), cursor.heldThrough())
	closing := here.srv.acquireGate(id)
	defer here.srv.releaseGate(id, closing)
	if err := closing.acquire(ctx); err != nil {
		t.Fatalf("hold the document as a close does: %v", err)
	}
	here.Relayed(ctx, relay)
	if held, charge := strings.Count(liveMarkdown(t, here, id), "x"), chargeOf(here, id); held != 0 || charge != opened {
		t.Errorf("a relay that came while a close held the document left %d of its edits and a charge of %d, want none and the %d from before", held, charge, opened)
	}
	closing.Release(wholeCloseGate)
	here.Relayed(ctx, relay)
	if held := strings.Count(liveMarkdown(t, here, id), "x"); held != typed {
		t.Fatalf("the first process holds %d of the %d relayed edits", held, typed)
	}
	var relayed int64
	for _, update := range relay.Updates {
		relayed += int64(len(update))
	}
	raised := chargeOf(here, id)
	if want := opened + relayed*roomHeapPerStoredByte; raised != want {
		t.Errorf("the first process charges %d after it took %d bytes of the second's edits, want %d", raised, relayed, want)
	}
	rereadRooms(t, here)
	if charge := chargeOf(here, id); charge != raised {
		t.Errorf("a reread of rows that did not fold moved the charge from %d to %d", raised, charge)
	}
	relay.Room = closed
	here.Relayed(ctx, relay)
	if open := openDocuments(here); !slices.Equal(open, ids[:1]) || chargedSum(here) != raised {
		t.Errorf("a relay for a document that is not open left %v open and %d charged, want only %s and its %d", open, chargedSum(here), id, raised)
	}

	foldAgedRows(t, there, id)
	rereadRooms(t, here)
	folded := loadedCharge(t, here, id)
	if charge := chargeOf(here, id); charge >= raised || charge < folded {
		t.Errorf("the first process charges %d after the second folded the rows, want less than %d and at least the %d of what is left", charge, raised, folded)
	}
	if here.srv.GetDoc(id) != live {
		t.Error("the first process closed the document, so its charge did not fall by the fold; want it open throughout")
	}
}

func TestTheChargeWaitsForTheEditsThatAFoldCovers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var armed atomic.Bool
	failing := failingReads(func(statement string) bool {
		return armed.Load() && (statement == catchUpStatement || statement == guardedCatchUpStatement)
	})
	here, hereServer := newTestServiceInstance(t, storetest.TracedStore(t, database, failing))
	there, thereServer := newTestServiceInstance(t, database)
	id := createDocuments(t, database, 1)[0]
	writer := connectBrowser(t, thereServer.URL, id, "bob")
	for index := range 400 {
		if _, err := writer.Send(limitParagraph("x")); err != nil {
			t.Fatalf("type %d: %v", index, err)
		}
	}
	waitForRoomToHold(t, there, id, writer.Doc)
	waitForLandedAppends(t, there, id)
	admitSocket(t, hereServer.URL, id, "a page of the first process")
	live, opened := here.srv.GetDoc(id), chargeOf(here, id)
	if _, err := writer.Send(limitParagraph("An edit that the first process has not read.")); err != nil {
		t.Fatalf("write in the second process: %v", err)
	}
	waitForRoomToHold(t, there, id, writer.Doc)
	waitForLandedAppends(t, there, id)
	foldAgedRows(t, there, id)

	armed.Store(true)
	rereadRooms(t, here)
	if charge := chargeOf(here, id); charge != opened {
		t.Errorf("the document is charged %d for a fold that covers an edit it does not hold, want the %d from before", charge, opened)
	}
	armed.Store(false)
	rereadRooms(t, here)
	testwait.Until(t, "the first process to close the document whose missing edit the fold took from the stored rows", func() (int64, bool) {
		return chargeOf(here, id), here.srv.GetDoc(id) != live
	})
}

func TestTheChargeStaysWhenStoredEditsThatTheDocumentHoldsAreGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	id := createDocuments(t, service.store, 1)[0]
	writer := connectBrowser(t, server.URL, id, "bob")
	for index := range 400 {
		if _, err := writer.Send(limitParagraph("x")); err != nil {
			t.Fatalf("type %d: %v", index, err)
		}
	}
	waitForRoomToHold(t, service, id, writer.Doc)
	waitForLandedAppends(t, service, id)
	service.reviseRoomCharge(ctx, id)
	held := chargeOf(service, id)
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version > 1`, id); err != nil {
		t.Fatalf("cut the stored history: %v", err)
	}
	service.reviseRoomCharge(ctx, id)
	if charge := chargeOf(service, id); charge != held {
		t.Errorf("the document is charged %d for a cut history whose edits it still holds, want the %d from before", charge, held)
	}
}

func TestAFoldRaisesAChargeThatIsTooLow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	id := createDocuments(t, service.store, 1)[0]
	admitSocket(t, server.URL, id, "a page on the document")
	service.reviseRoomCharge(ctx, id)
	held := chargeOf(service, id)
	service.roomSlots.mu.Lock()
	service.roomSlots.chargeLoadLocked(service.instanceOf(service.srv.GetDoc(id)).resident, held/2)
	service.roomSlots.mu.Unlock()
	service.reviseRoomCharge(ctx, id)
	if charge := chargeOf(service, id); charge != held {
		t.Errorf("a document that was charged half of what it holds is charged %d after a fold, want %d", charge, held)
	}
}

func TestADocumentIsChargedForTheClientsItRefuses(t *testing.T) {
	t.Parallel()
	const stored = 3_000
	service, server := newTestServiceInstance(t, storetest.Open(t))
	id := createDocuments(t, service.store, 1)[0]
	storeClients(t, service.store, id, retiredClientRows, stored/2)
	storeClients(t, service.store, id, refusedClientRows, stored/2)
	refusals := make(chan error, 1)
	service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refusals <- err }
	refuse := func(client crdt.ClientID) {
		service.refuseGuardedLater(id, []crdt.ID{{Client: client, Clock: 1}}, errors.New("a test"))
		if err, stored := testwait.Received(t, refusals); !stored || err != nil {
			t.Errorf("store the refusal: answered %t, error %v", stored, err)
		}
	}
	service.afterLoadDeletesRead = func(string) { refuse(stored) }
	admitSocket(t, server.URL, id, "a page on the document")
	requireClients := func(when string, clients int64) {
		t.Helper()
		if held := storedLogOf(t, service, id).clients; held != clients {
			t.Errorf("%s, the document refuses %d clients, want %d", when, held, clients)
		}
		want := loadedCharge(t, service, id)
		if charge := chargeOf(service, id); charge != want {
			t.Errorf("%s, the document is charged %d, want %d with its %d clients", when, charge, want, clients)
		}
	}
	requireClients("after its load, with one more client refused while it loaded", stored+1)
	for range 2 {
		refuse(stored + 1)
		requireClients("with one more client refused", stored+2)
	}
	service.reviseRoomCharge(context.Background(), id)
	requireClients("after a fold", stored+2)
}

func TestUpdatesThatWaitForAMissingEditAreChargedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	id := createDocuments(t, service.store, 1)[0]
	resume := make(chan struct{})
	storeThem := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, storeThem)
	service.beforeParkedAppend = func(string) { <-resume }
	page := connectWriter(t, server.URL, id, "alice")
	opened := chargeOf(service, id)

	const size = 16 << 10
	writer := crdt.New()
	missing := docspeer.Transact(writer, limitParagraph("The edit that comes last."))
	var sent int64
	send := func(update []byte) {
		t.Helper()
		if err := page.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("send an update: %v", err)
		}
	}
	sendWaiting := func() {
		t.Helper()
		send(docspeer.Transact(writer, limitParagraph(strings.Repeat("a", size))))
		sent += size
		testwait.Until(t, "the updates that wait for a missing edit to be charged", func() (int64, bool) {
			charge := chargeOf(service, id)
			return charge, charge >= opened+sent*roomHeapPerStoredByte
		})
	}
	for range 4 {
		sendWaiting()
	}
	service.reviseRoomCharge(ctx, id)
	if charge := chargeOf(service, id); charge < opened+sent*roomHeapPerStoredByte {
		t.Errorf("the document is charged %d after a fold while %d bytes that it holds are not stored, want at least %d",
			charge, sent, opened+sent*roomHeapPerStoredByte)
	}

	table, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer table.Rollback(ctx)
	if _, err := table.Exec(ctx, `lock table doc_updates in access exclusive mode`); err != nil {
		t.Fatalf("hold the read of the stored rows: %v", err)
	}
	revised := make(chan struct{})
	go func() {
		defer close(revised)
		service.reviseRoomCharge(ctx, id)
	}()
	testwait.Until(t, "a fold's read of the stored rows to wait", func() (int, bool) {
		waits := lockWaits(t, ctx, service.store, "%octet_length(d.update)%")
		return waits, waits > 0
	})
	sendWaiting()
	if err := table.Rollback(ctx); err != nil {
		t.Fatalf("let the read of the stored rows go on: %v", err)
	}
	testwait.Receive(t, "the charge to be read anew", revised)
	if charge := chargeOf(service, id); charge < opened+sent*roomHeapPerStoredByte {
		t.Errorf("the document is charged %d after a fold during which it took an update, want at least %d for the %d bytes it holds",
			charge, opened+sent*roomHeapPerStoredByte, sent)
	}

	storeThem()
	testwait.Until(t, "the waiting updates to be stored", func() (int64, bool) {
		stored := storedBytes(t, service, id)
		return stored, stored >= sent
	})
	charged := chargeOf(service, id)
	if want := opened + sent*roomHeapPerStoredByte; charged < want {
		t.Errorf("the document is charged %d once the %d bytes that wait are stored, want at least %d", charged, sent, want)
	}

	send(missing)
	testwait.Until(t, "the document to place the waiting updates", func() (int, bool) {
		placed := strings.Count(liveMarkdown(t, service, id), strings.Repeat("a", size))
		return placed, int64(placed)*size == sent
	})
	waitForLandedAppends(t, service, id)
	if charge := chargeOf(service, id); charge < charged || charge >= charged+size*roomHeapPerStoredByte {
		t.Errorf("the charge went from %d to %d once the missing edit placed the waiting updates, want it raised by that edit alone", charged, charge)
	}
}

func TestAWriteThatPassesTheLimitClosesAnUnusedDocument(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 2)
	page := connectWriter(t, server.URL, ids[0], "alice")
	openWithNoPage(t, service, ids[1])
	if _, err := page.Send(limitParagraph(strings.Repeat("a", int(service.roomSlots.limit/roomHeapPerStoredByte)))); err != nil {
		t.Fatalf("type past the limit: %v", err)
	}
	testwait.Until(t, "the unused document to close once an edit passed the limit", func() ([]string, bool) {
		open := openDocuments(service)
		return open, slices.Equal(open, ids[:1])
	})
}

func TestEachDocumentThatAWriteOpensPastTheLimitClosesAnUnusedOne(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	const fit = 2
	ids := denseDocuments(t, service, 4, fit)
	loading, finish := make(chan struct{}, 1), make(chan struct{})
	testcleanup.Add(t, func() { close(finish) })
	service.afterLoadDeletesRead = func(room string) {
		if slices.Contains(ids[fit:], room) {
			loading <- struct{}{}
			<-finish
		}
	}
	for _, id := range ids[:fit] {
		openWithNoPage(t, service, id)
	}
	for index, id := range ids[fit:] {
		opened := make(chan error, 1)
		go func() { opened <- service.warmLiveDocument(context.Background(), id) }()
		testwait.Receive(t, "a document past the limit to load", loading)
		testwait.Until(t, "an unused document to close while the next one still loads", func() (string, bool) {
			closes, charged := service.limitCloses.Load(), chargedSum(service)
			return fmt.Sprintf("%d closed, %d charged of %d", closes, charged, service.roomSlots.limit),
				closes == int64(index+1) && charged <= service.roomSlots.limit
		})
		finish <- struct{}{}
		if err := testwait.Receive(t, "the document past the limit to open", opened); err != nil {
			t.Fatalf("open document %s past the limit: %v", id, err)
		}
	}
	if open := openDocuments(service); len(open) != fit {
		t.Errorf("%d documents are open, want the %d that fit", len(open), fit)
	}
}

type openDocumentReading struct {
	Peak struct {
		Documents int `json:"documents"`
		Sockets   int `json:"sockets"`
	} `json:"peak"`
	Rows []struct {
		Bytes int `json:"bytes"`
	} `json:"rows"`
}

func TestTenTimesTheOpenDocumentsOfAPeakFitTheLimit(t *testing.T) {
	t.Parallel()
	const reading = "../../../loadtest/open-docs-2026-11-30.json"
	raw, err := os.ReadFile(reading)
	if err != nil {
		t.Fatal(err)
	}
	var read openDocumentReading
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("read %s: %v", reading, err)
	}
	if len(read.Rows) == 0 || len(read.Rows) != read.Peak.Documents {
		t.Fatalf("%s lists %d documents of a peak of %d", reading, len(read.Rows), read.Peak.Documents)
	}
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	var charged, stored int64
	for index, row := range read.Rows {
		id := createEmptyDocument(t, database, index)
		seedServiceText(t, service, id, ordinaryMarkdown(row.Bytes))
		bytes := storedBytes(t, service, id)
		stored += bytes
		charged += roomCharge(bytes)
	}
	const multiple = 10
	limit := roomLimitFor(24 << 30)
	t.Logf("LIMIT|documents %d|stored %d|charged %d|ten times %d|limit %d|price %d|fixed %d|connections %d of %d",
		len(read.Rows), stored, charged, multiple*charged, limit, roomHeapPerStoredByte, roomHeapFixed, multiple*read.Peak.Sockets, maxRoomConnections)
	if multiple*charged >= limit {
		t.Errorf("ten times the open documents of the peak are charged %d, want less than the %d of a 24 GiB pod", multiple*charged, limit)
	}
	if multiple*read.Peak.Sockets >= maxRoomConnections {
		t.Errorf("ten times the connections of the peak are %d, want less than the %d of one process", multiple*read.Peak.Sockets, maxRoomConnections)
	}
}

func createEmptyDocument(t *testing.T, database *store.Store, index int) string {
	t.Helper()
	createIssueDocument(t, database, 1, "")
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('DOC-1', 'DOC', $1, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, fmt.Sprintf("open-document-%d", index)).Scan(&id); err != nil {
		t.Fatalf("create an empty document: %v", err)
	}
	return id
}

func ordinaryMarkdown(size int) string {
	const section = "## A heading of a section\n\n" +
		"A paragraph of prose with **a bold run**, `some code` and [a link](https://example.com/page) in it. " +
		"The sentences after it hold plain words alone, as most of a spec does. They say what the part is for, who meets it, and what they can do once it is there. " +
		"A person who reads only this paragraph knows what to expect from the rest, and where to look for more.\n\n" +
		"- One item of a list, with a few words in it.\n- Another item, with `code` in it.\n\n" +
		"| Name | Value |\n| --- | --- |\n| one | the first |\n| two | the second |\n\n"
	return strings.Repeat(section, size/len(section)+1)
}
