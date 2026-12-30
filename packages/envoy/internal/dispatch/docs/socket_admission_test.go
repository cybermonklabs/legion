package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func socketURL(serverURL, id string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + id + "?" + schemapage.Query()
}

func admitSocket(t *testing.T, serverURL, id, what string) *gws.Conn {
	t.Helper()
	return admitSocketAt(t, socketURL(serverURL, id), what)
}

func admitSocketAt(t *testing.T, url, what string) *gws.Conn {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(url, http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s: the socket was refused (%s: %v), want it admitted", what, status, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(socketDeadline(t))
	if _, message, err := connection.ReadMessage(); err != nil {
		t.Fatalf("%s: the socket's first frame = %q (%v), want the room's sync", what, message, err)
	}
	_ = connection.SetReadDeadline(time.Time{})
	return connection
}

type openedSocket struct {
	connection *gws.Conn
	err        error
}

func dialSocketAsync(t *testing.T, serverURL, id string) <-chan openedSocket {
	t.Helper()
	opened := make(chan openedSocket, 1)
	dialer := documentDialer(t)
	go func() {
		connection, response, err := dialer.Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
		if err != nil {
			status := "no response"
			if response != nil {
				status = response.Status
			}
			err = fmt.Errorf("%s: %w", status, err)
		}
		opened <- openedSocket{connection, err}
	}()
	return opened
}

func refuseSocket(t *testing.T, serverURL, id, what string) {
	t.Helper()
	if connection, code := tryPage(t, serverURL, id); connection != nil || code != contracts.DocumentBusyCloseCode {
		t.Fatalf("%s: the page's socket closed with %d (open: %t), want %d", what, code, connection != nil, contracts.DocumentBusyCloseCode)
	}
}

func registeredConnections(service *Service) int {
	count := 0
	service.rooms.Range(func(_, value any) bool {
		state := value.(*roomState)
		state.mu.Lock()
		count += len(state.connected)
		state.mu.Unlock()
		return true
	})
	return count
}

func (s *Service) addConnection(room string, id uint64, actor model.Actor) {
	s.addAdmittedConnection(room, id, actor, true)
}

func (s *Service) addReadOnlyConnection(room string, id uint64, actor model.Actor) {
	s.addAdmittedConnection(room, id, actor, false)
}

func (s *Service) addAdmittedConnection(room string, id uint64, actor model.Actor, writable bool) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if _, registered := state.connected[id]; !registered && !s.reserveConnection() {
		panic(fmt.Sprintf("register connection %d on room %s: the connection cap (%d) is reached", id, room, s.connectionCap))
	}
	s.registerConnectionLocked(state, id, actor, writable, !state.closed, nil)
}

func TestAPreloadOvertakenByTheRoomsLoadIsReleasedWhileItsSocketStaysOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	rendered := make(chan struct{})
	release := make(chan struct{})
	var overtaken atomic.Bool
	var releasedOnce sync.Once
	releaseOvertaken := func() { releasedOnce.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseOvertaken)
	service.admissionRendered = func(room string) {
		if room != artifactID || overtaken.Swap(true) {
			return
		}
		close(rendered)
		<-release
	}

	cold := dialSocketAsync(t, server.URL, artifactID)
	testwait.Receive(t, "the first cold socket to render the document it read", rendered)

	admitSocket(t, server.URL, artifactID, "the socket whose load makes the room resident")
	releaseOvertaken()
	overtakenSocket := <-cold
	if overtakenSocket.err != nil {
		t.Fatalf("the overtaken socket was refused (%v), want it admitted to the resident room", overtakenSocket.err)
	}
	testcleanup.Add(t, func() { _ = overtakenSocket.connection.Close() })
	_ = overtakenSocket.connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	if _, message, err := overtakenSocket.connection.ReadMessage(); err != nil {
		t.Fatalf("the overtaken socket's first frame = %q (%v), want the room's sync", message, err)
	}

	if _, kept := service.preloads.Load(artifactID); kept {
		t.Error("a preload is held for a room already loaded here, want none: no load of this room will ever read it")
	}

	if _, err := joinedReplaceText(service, artifactID, "Overtaken.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write the document the overtaken socket joined: %v", err)
	}
	_ = overtakenSocket.connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	if _, message, err := overtakenSocket.connection.ReadMessage(); err != nil {
		t.Fatalf("the overtaken socket's frame after a write = %q (%v), want the write's update", message, err)
	}
}

func TestAnIssueClosedWhileASocketLoadsAdmitsItReadOnly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var closed atomic.Bool
	service.afterSocketIssueRead = func(room string) {
		if room != artifactID || closed.Swap(true) {
			return
		}
		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
			t.Errorf("close the document's issue while the socket loads: %v", err)
			return
		}
		service.issueOpenChanged(ctx, "DOC-1")
	}

	peer := connectPeer(t, server.URL, artifactID, "alice")
	if !closed.Load() {
		t.Fatal("the socket's admission never reached the hook that closes the issue, so nothing here is tested")
	}
	testwait.Receive(t, "the socket's document answer from the room it loaded", peer.Answers)
	scope, err := peer.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), roomWait(t))
	if err != nil || scope != "readonly" {
		t.Fatalf("the socket whose issue closed while it loaded is authenticated %q (%v), want readonly", scope, err)
	}
}

func warmRooms(t *testing.T, service *Service, ids []string) {
	t.Helper()
	work := make(chan string)
	var failures sync.Map
	var workers sync.WaitGroup
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for id := range work {
				if err := service.warmLiveDocument(context.Background(), id); err != nil {
					failures.Store(id, err)
				}
			}
		}()
	}
	for _, id := range ids {
		work <- id
	}
	close(work)
	workers.Wait()
	failures.Range(func(id, err any) bool {
		t.Fatalf("warm the room of document %s: %v", id, err)
		return false
	})
}

func TestTheConnectionCapCountsTheBrowsersOfAFailedRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	service.srv.RoomIdleTimeout = time.Hour
	const connectionCap = 20
	service.connectionCap = connectionCap
	resident := createDocuments(t, database, 5)
	warmRooms(t, service, resident)

	failed := resident[0]
	const handedOver = connectionCap / 2
	alice := model.Actor{Kind: "user", ID: "alice"}
	registered := uint64(1) << 40
	for range handedOver {
		registered++
		service.addConnection(failed, registered, alice)
	}
	firstHandedOver := registered
	service.failRoom(failed, errors.New("the test fails the room"))
	if err := service.awaitRoomRecovery(ctx, failed); err != nil {
		t.Fatalf("wait for the failed room's eviction: %v", err)
	}
	if service.srv.GetDoc(failed) != nil {
		t.Fatal("the failed room is still live after its eviction")
	}
	if got := registeredConnections(service); got != handedOver {
		t.Fatalf("the service's records hold %d connections after the failed room's hand-over, want the %d registered on it", got, handedOver)
	}
	if charge := chargeOf(service, failed); charge != 0 {
		t.Errorf("the failed room is still charged %d after its eviction", charge)
	}

	for registeredConnections(service) < connectionCap-1 {
		registered++
		service.addConnection(resident[1], registered, alice)
	}
	admitSocket(t, server.URL, resident[2], "the last connection under the connection cap")
	refuseSocket(t, server.URL, resident[3], "a connection past the connection cap")
	service.removeConnection(failed, firstHandedOver)
	admitSocket(t, server.URL, resident[3], "a connection once a handed-over browser left")
	refuseSocket(t, server.URL, resident[4], "a connection past the connection cap after a handed-over browser left")
}

func TestConcurrentSocketOpensStayWithinTheLimitsAndAreRefusedAsBusy(t *testing.T) {
	t.Parallel()
	const burst = 10
	open := func(t *testing.T, serverURL string, ids []string) (admitted int, refusals map[int]int) {
		t.Helper()
		var mu sync.Mutex
		refusals = map[int]int{}
		var opened []*gws.Conn
		start := make(chan struct{})
		var dials sync.WaitGroup
		for i := range burst {
			dials.Add(1)
			go func() {
				defer dials.Done()
				<-start
				connection, _, err := documentDialer(t).Dial(socketURL(serverURL, ids[i%len(ids)]), http.Header{"X-Dispatch-User": []string{"alice"}})
				var closed *gws.CloseError
				if err == nil {
					_ = connection.SetReadDeadline(socketDeadline(t))
					_, _, err = connection.ReadMessage()
				}
				mu.Lock()
				defer mu.Unlock()
				if connection != nil {
					opened = append(opened, connection)
				}
				switch {
				case err == nil:
					admitted++
				case errors.As(err, &closed):
					refusals[closed.Code]++
				default:
					refusals[0]++
				}
			}()
		}
		close(start)
		dials.Wait()
		testcleanup.Add(t, func() {
			for _, connection := range opened {
				_ = connection.Close()
			}
		})
		return admitted, refusals
	}
	serve := func(t *testing.T, connections int) (*Service, string) {
		t.Helper()
		database := storetest.Open(t)
		service := New(Deps{
			Store:             database,
			Events:            events.NewBroker(),
			Identity:          headerIdentity(database),
			Origins:           testOrigins,
			Settle:            time.Hour,
			MaxDocConnections: connections,
		})
		testcleanup.Add(t, func() {
			drainToGiveUp(t, service)
			if err := service.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
		service.srv.RoomIdleTimeout = time.Hour
		server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, server.Close)
		return service, server.URL
	}
	refusedOtherwise := func(refusals map[int]int) map[int]int {
		other := map[int]int{}
		for code, count := range refusals {
			if code != contracts.DocumentBusyCloseCode {
				other[code] = count
			}
		}
		return other
	}

	t.Run("limit on open documents", func(t *testing.T) {
		const fit = 2
		service, serverURL := serve(t, 1_000)
		ids := denseDocuments(t, service, burst, fit)
		admitted, refusals := open(t, serverURL, ids)
		if live := len(service.srv.Rooms()); live != fit || admitted != fit {
			t.Errorf("%d sockets opened at once on %d documents: %d admitted and %d rooms live, want the %d that fit (refusals by code: %v)", burst, burst, admitted, live, fit, refusals)
		}
		if other := refusedOtherwise(refusals); len(other) > 0 {
			t.Errorf("sockets the limit turned away ended with %v, want %d for each", other, contracts.DocumentBusyCloseCode)
		}
	})
	t.Run("connection cap", func(t *testing.T) {
		const connectionCap = 3
		service, serverURL := serve(t, connectionCap)
		ids := createDocuments(t, service.store, 1)
		admitted, refusals := open(t, serverURL, ids)
		if admitted != connectionCap {
			t.Errorf("%d sockets opened at once on one document: %d admitted, want the connection cap of %d", burst, admitted, connectionCap)
		}
		if other := refusedOtherwise(refusals); len(other) > 0 {
			t.Errorf("of %d sockets opened at once on one document with a connection cap of %d, %d were admitted and the rest ended with %v, want %d for each", burst, connectionCap, admitted, refusals, contracts.DocumentBusyCloseCode)
		}
	})
}

func TestAPreloadOfferedAfterAnEarlierRoomsLateUnloadIsNotKeptWhileTheRoomIsLoaded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	admitSocket(t, server.URL, artifactID, "the socket that loads the first room").Close()

	unloading := make(chan struct{})
	unloadGo := make(chan struct{})
	var unloadOnce, unloadGoOnce sync.Once
	letUnload := func() { unloadGoOnce.Do(func() { close(unloadGo) }) }
	testcleanup.Add(t, letUnload)
	unload := service.srv.OnUnloadDocument
	service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
		if room == artifactID {
			unloadOnce.Do(func() { close(unloading); <-unloadGo })
		}
		unload(ctx, room)
	}
	closed := make(chan error, 1)
	go func() { closed <- service.srv.CloseRoom(artifactID, true) }()
	testwait.Receive(t, "the first room to reach its unload", unloading)

	rendered := make(chan struct{})
	release := make(chan struct{})
	var held atomic.Bool
	var releaseOnce sync.Once
	letOffer := func() { releaseOnce.Do(func() { close(release) }) }
	testcleanup.Add(t, letOffer)
	service.admissionRendered = func(room string) {
		if room != artifactID || held.Swap(true) {
			return
		}
		close(rendered)
		<-release
	}
	cold := dialSocketAsync(t, server.URL, artifactID)
	testwait.Receive(t, "the held cold socket to render the document", rendered)

	admitSocket(t, server.URL, artifactID, "the socket that loads the second room")
	letUnload()
	if err := <-closed; err != nil {
		t.Fatalf("close the first room: %v", err)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("the second room is not resident after the first room's unload")
	}

	letOffer()
	socket := <-cold
	if socket.err != nil {
		t.Fatalf("the held cold socket was refused (%v), want it admitted to the resident room", socket.err)
	}
	testcleanup.Add(t, func() { _ = socket.connection.Close() })
	_ = socket.connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	if _, message, err := socket.connection.ReadMessage(); err != nil {
		t.Fatalf("the held socket's first frame = %q (%v), want the room's sync", message, err)
	}
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Error("a preload is held for a room loaded here while its socket stays open, want none: no load of this room will ever read it")
	}
}

// If this test fails because it is brittle, delete it.
func TestAPreloadOfferedWhileTheRoomLoadsIsReleasedAtThatLoad(t *testing.T) {
	t.Parallel()
	service, artifactID, finish := heldLoadWithOfferedPreload(t)
	if _, stored := service.preloads.Load(artifactID); !stored {
		t.Fatal("the cold socket's offer was not stored while the room loaded, so nothing here is tested")
	}

	_ = finish()
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Error("a preload offered while the room loaded is still held after that load, want none: no load of this room will ever read it")
	}
}

func TestTheUpgradeThroughTheProcessHeaderWriterNamesTheProcess(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w = WithUpgradeHeader(w, ProcessHeader, "task-a")
		connection, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		if kind, message, err := connection.ReadMessage(); err == nil {
			_ = connection.WriteMessage(kind, message)
		}
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	connection, response, err := documentDialer(t).Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/room", nil)
	if err != nil {
		t.Fatalf("dial the socket: %v", err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	if served := response.Header.Values(ProcessHeader); !slices.Equal(served, []string{"task-a"}) {
		t.Fatalf("the upgrade names %q as its process, want exactly [task-a]; header %v", served, response.Header)
	}
	if err := connection.WriteMessage(gws.BinaryMessage, []byte("frame")); err != nil {
		t.Fatalf("write a frame: %v", err)
	}
	_ = connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	if _, message, err := connection.ReadMessage(); err != nil || string(message) != "frame" {
		t.Fatalf("the echoed frame = %q (%v), want %q", message, err, "frame")
	}
}
