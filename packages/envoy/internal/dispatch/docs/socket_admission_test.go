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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func socketURL(serverURL, id string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + id +
		"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
}

func admitSocket(t *testing.T, serverURL, id, what string) *gws.Conn {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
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
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%s: response=%v err=%v, want the socket refused with 503", what, response, err)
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
	s.registerConnectionLocked(state, id, actor, writable)
}

<<<<<<< ours
// A cold socket whose admission another socket's load overtakes - its own read of the store began
// while the room was cold, and the room became resident before it could offer what it read - keeps
// nothing of that read. The room's load will never read its offer, so the offer goes at that load:
// neither the whole history it carries nor its hold on the document's head-tracker entry, which the
// liveness ping follows (holdsWhatTheTrackerProtects), waits for the socket to close, which can be
// hours later. The socket itself is admitted and current all the same.
||||||| base
func refuseSpelling(t *testing.T, serverURL, spelling, canonical, what string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, spelling), http.Header{"X-Dispatch-User": []string{"alice"}})
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("%s: response=%v err=%v, want the socket refused 404", what, response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatalf("%s: read the refusal's body: %v", what, readErr)
	}
	want := "document not found: a document's address is its id as Dispatch writes it, lower case with dashes, here " + canonical
	if got := strings.TrimRight(string(body), "\n"); got != want {
		t.Fatalf("%s: the refusal says %q, want %q", what, got, want)
	}
}

// A document's address is its id as Dispatch writes it, lower case with dashes, and a socket
// naming it any other way uuid.Parse would take - upper case, braced, a dash-free run of hex,
// urn:uuid:<id> - is refused. Refusing is what keeps one document one room, and therefore one
// lock: a durable write takes its lock on the room's own name (lockDocumentRoom) while the
// stream it appends to is keyed by the document's uuid, so two rooms of one id would be two
// editor states over one stream, neither browser seeing the other's typing and the stored
// markdown ending as text that matched neither. Naming the room canonically and admitting the
// socket anyway is no answer either: the client routes each frame by the name it asked for, so
// such a browser holds a connection and a room's place and never syncs. What the refusal must
// not break is the canonical spelling itself, which is why this drives it first: two browsers
// on it share one room and what one types reaches the other.
func TestASocketNamingADocumentByAnotherSpellingOfItsIdIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Shared.")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Shared.")
	waitForLandedAppends(t, service, artifactID)
	stored := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", stored)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", stored)
	if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
		t.Fatalf("the process holds the rooms %v, want the one room %s", rooms, artifactID)
	}
	typeOver(t, alice, "Shared.", "Alice typed this.")
	if err := bob.WaitForText(peerMarkdown, "Alice typed this.\n", roomWait(t)); err != nil {
		t.Fatalf("bob's browser, on the canonical id %s, never saw what alice typed in the same room: %v", artifactID, err)
	}

	for _, spelling := range []struct{ what, room string }{
		{"the id in upper case", strings.ToUpper(artifactID)},
		{"the id in braces", "{" + artifactID + "}"},
		{"the id without its dashes", strings.ReplaceAll(artifactID, "-", "")},
		{"the id as a urn", "urn:uuid:" + artifactID},
	} {
		refuseSpelling(t, server.URL, spelling.room, artifactID, "a socket naming "+spelling.what)
		if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
			t.Fatalf("after a socket naming %s the process holds the rooms %v, want the one room %s and no other",
				spelling.what, rooms, artifactID)
		}
	}
}

// A socket's admission refuses a room outside the Proof schema, which it decides by rendering the
// document. A warm room has already been rendered by its update observer after every update, so
// its verdict is known and the open renders nothing; a cold open renders the document it loads
// once, not once to admit the socket and again when the room it loads takes the same state. The
// verdict is still right: a room an update took outside the schema is refused, and the same room
// repaired by a replacement from markdown admits sockets again.
func TestAWarmSocketOpenRendersNothingAndAColdOpenRendersOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var renders atomic.Int64
	service.admissionRendered = func(room string) {
		if room == artifactID {
			renders.Add(1)
		}
	}

	before := renders.Load()
	admitSocket(t, server.URL, artifactID, "a cold open")
	if cold := renders.Load() - before; cold != 1 {
		t.Errorf("a cold socket open rendered the whole document %d times, want once", cold)
	}

	before = renders.Load()
	admitSocket(t, server.URL, artifactID, "a warm open")
	if warm := renders.Load() - before; warm != 0 {
		t.Errorf("a warm socket open rendered the whole document %d times, want none: the room's update observer already rendered it", warm)
	}

	writeSchemaInvalidElement(t, service, artifactID)
	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the room an update took outside the schema: response=%v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
		t.Fatalf("first frame of a socket to a room outside the schema = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
	}

	if _, err := joinedReplaceText(service, artifactID, "Repaired.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("repair the document by a replacement from markdown: %v", err)
	}
	admitSocket(t, server.URL, artifactID, "a socket to the repaired room")
}

// A cold socket whose admission another socket's load overtakes - its own read of the store began
// while the room was cold, and the room became resident before it could offer what it read - keeps
// nothing of that read. The room's load will never read its offer, so the offer goes at that load:
// neither the whole history it carries nor its hold on the document's head-tracker entry, which the
// liveness ping follows (holdsWhatTheTrackerProtects), waits for the socket to close, which can be
// hours later. The socket itself is admitted and current all the same.
=======
func refuseSpelling(t *testing.T, serverURL, spelling, canonical, what string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, spelling), http.Header{"X-Dispatch-User": []string{"alice"}})
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("%s: response=%v err=%v, want the socket refused 404", what, response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatalf("%s: read the refusal's body: %v", what, readErr)
	}
	want := "document not found: a document's address is its id as Dispatch writes it, lower case with dashes, here " + canonical
	if got := strings.TrimRight(string(body), "\n"); got != want {
		t.Fatalf("%s: the refusal says %q, want %q", what, got, want)
	}
}

func TestASocketNamingADocumentByAnotherSpellingOfItsIdIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Shared.")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Shared.")
	waitForLandedAppends(t, service, artifactID)
	stored := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", stored)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", stored)
	if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
		t.Fatalf("the process holds the rooms %v, want the one room %s", rooms, artifactID)
	}
	typeOver(t, alice, "Shared.", "Alice typed this.")
	if err := bob.WaitForText(peerMarkdown, "Alice typed this.\n", roomWait(t)); err != nil {
		t.Fatalf("bob's browser, on the canonical id %s, never saw what alice typed in the same room: %v", artifactID, err)
	}

	for _, spelling := range []struct{ what, room string }{
		{"the id in upper case", strings.ToUpper(artifactID)},
		{"the id in braces", "{" + artifactID + "}"},
		{"the id without its dashes", strings.ReplaceAll(artifactID, "-", "")},
		{"the id as a urn", "urn:uuid:" + artifactID},
	} {
		refuseSpelling(t, server.URL, spelling.room, artifactID, "a socket naming "+spelling.what)
		if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
			t.Fatalf("after a socket naming %s the process holds the rooms %v, want the one room %s and no other",
				spelling.what, rooms, artifactID)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAWarmSocketOpenRendersNothingAndAColdOpenRendersOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var renders atomic.Int64
	service.admissionRendered = func(room string) {
		if room == artifactID {
			renders.Add(1)
		}
	}

	before := renders.Load()
	admitSocket(t, server.URL, artifactID, "a cold open")
	if cold := renders.Load() - before; cold != 1 {
		t.Errorf("a cold socket open rendered the whole document %d times, want once", cold)
	}

	before = renders.Load()
	admitSocket(t, server.URL, artifactID, "a warm open")
	if warm := renders.Load() - before; warm != 0 {
		t.Errorf("a warm socket open rendered the whole document %d times, want none: the room's update observer already rendered it", warm)
	}

	writeSchemaInvalidElement(t, service, artifactID)
	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the room an update took outside the schema: response=%v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
		t.Fatalf("first frame of a socket to a room outside the schema = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
	}

	if _, err := joinedReplaceText(service, artifactID, "Repaired.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("repair the document by a replacement from markdown: %v", err)
	}
	admitSocket(t, server.URL, artifactID, "a socket to the repaired room")
}

>>>>>>> theirs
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

func TestTheConnectionAndRoomCapsCountWithoutScanning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	service.srv.RoomIdleTimeout = time.Hour
	const roomCap, connectionCap = 8, 20
	service.roomCap, service.connectionCap = roomCap, connectionCap
	ids := createDocuments(t, database, roomCap+2)
	resident, spare := ids[:roomCap], ids[roomCap:]
	warmRooms(t, service, resident)
	if live := len(service.srv.Rooms()); live != roomCap {
		t.Fatalf("%d rooms are live after the test loaded %d, so the cap is not what is tested", live, roomCap)
	}

	refuseSocket(t, server.URL, spare[0], "a room past the room cap")
	leaveDocument(admitSocket(t, server.URL, resident[0], "a live room while the room cap is reached"))
	waitFor(t, roomWait(t), "the socket that left to be forgotten", func() bool {
		return registeredConnections(service) == 0
	})

	failed := resident[1]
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
	admitSocket(t, server.URL, spare[0], "a new room once a failed room's eviction freed its place")
	refuseSocket(t, server.URL, spare[1], "a room past the room cap after the failed room's place was taken")

	for registeredConnections(service) < connectionCap-1 {
		registered++
		service.addConnection(resident[2], registered, alice)
	}
	admitSocket(t, server.URL, resident[3], "the last connection under the connection cap")
	refuseSocket(t, server.URL, resident[4], "a connection past the connection cap")
	service.removeConnection(failed, firstHandedOver)
	admitSocket(t, server.URL, resident[4], "a connection once a handed-over browser left")
	refuseSocket(t, server.URL, resident[5], "a connection past the connection cap after a handed-over browser left")
}

func TestConcurrentSocketOpensStayWithinTheCapsAndAreRefusedWith503(t *testing.T) {
	t.Parallel()
	const burst = 10
	open := func(t *testing.T, serverURL string, ids []string) (admitted []*gws.Conn, refusals map[int]int) {
		t.Helper()
		var mu sync.Mutex
		refusals = map[int]int{}
		start := make(chan struct{})
		var dials sync.WaitGroup
		for i := range burst {
			dials.Add(1)
			go func() {
				defer dials.Done()
				<-start
				connection, response, err := documentDialer(t).Dial(socketURL(serverURL, ids[i%len(ids)]), http.Header{"X-Dispatch-User": []string{"alice"}})
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					admitted = append(admitted, connection)
					return
				}
				status := 0
				if response != nil {
					status = response.StatusCode
				}
				refusals[status]++
			}()
		}
		close(start)
		dials.Wait()
		testcleanup.Add(t, func() {
			for _, connection := range admitted {
				_ = connection.Close()
			}
		})
		return admitted, refusals
	}
	serve := func(t *testing.T, rooms, connections int) (*Service, string) {
		t.Helper()
		database := storetest.Open(t)
		service := New(Deps{
			Store:             database,
			Events:            events.NewBroker(),
			Identity:          headerIdentity(database),
			Origins:           testOrigins,
			Settle:            time.Hour,
			MaxLiveRooms:      rooms,
			MaxDocConnections: connections,
		})
		testcleanup.Add(t, func() {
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
		for status, count := range refusals {
			if status != http.StatusServiceUnavailable {
				other[status] = count
			}
		}
		return other
	}

	t.Run("room cap", func(t *testing.T) {
		const roomCap = 2
		service, serverURL := serve(t, roomCap, 1_000)
		ids := createDocuments(t, service.store, burst)
		admitted, refusals := open(t, serverURL, ids)
		if live := len(service.srv.Rooms()); live > roomCap || len(admitted) > roomCap {
			t.Errorf("%d sockets opened at once on %d documents: %d admitted and %d rooms live, want at most the room cap of %d (refusals by status: %v)", burst, burst, len(admitted), live, roomCap, refusals)
		}
		if other := refusedOtherwise(refusals); len(other) > 0 {
			t.Errorf("sockets the room cap turned away were answered %v, want 503 for each", other)
		}
	})
	t.Run("connection cap", func(t *testing.T) {
		const connectionCap = 3
		service, serverURL := serve(t, 1_000, connectionCap)
		ids := createDocuments(t, service.store, 1)
		admitted, refusals := open(t, serverURL, ids)
		if len(admitted) > connectionCap {
			t.Errorf("%d sockets opened at once on one document: %d admitted, want at most the connection cap of %d", burst, len(admitted), connectionCap)
		}
		if other := refusedOtherwise(refusals); len(other) > 0 {
			t.Errorf("of %d sockets opened at once on one document with a connection cap of %d, %d were admitted and the rest answered %v: a socket a cap turns away is answered 503, never another status", burst, connectionCap, len(admitted), refusals)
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
		w = &processHeaderWriter{ResponseWriter: w, line: []byte(ProcessHeader + ": task-a\r\n")}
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
