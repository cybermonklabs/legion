package docs

import (
	"bytes"
	"fmt"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAnUpdateClassHoldsNoCopyAndMatchesByIdentity(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	recordClass := func(update []byte) *UpdateCredit {
		credit := &UpdateCredit{}
		service.queueUpdateClass(artifactID, update, documentUpdateClass{contentChanged: true, durable: true, credit: credit}, false)
		return credit
	}
	takeClass := func(update []byte, want *UpdateCredit, what string) {
		t.Helper()
		class, counted, found := service.consumeUpdateClass(artifactID, update)
		if found {
			service.finishUpdateClass(artifactID, counted, class)
		}
		switch {
		case !found:
			t.Errorf("%s found no class", what)
		case class.credit != want:
			t.Errorf("%s took another update's class", what)
		}
	}

	observed := []byte("the update a room's observer was handed")
	observedCredit := recordClass(observed)
	state := service.room(artifactID)
	state.mu.Lock()
	var recorded []byte
	if count := len(state.updateClasses); count > 0 {
		recorded = state.updateClasses[count-1].update
	}
	state.mu.Unlock()
	if len(recorded) == 0 || &recorded[0] != &observed[0] {
		t.Errorf("the recorded class holds a copy of the update (%d bytes), want the observer's own slice", len(recorded))
	}
	takeClass(observed, observedCredit, "the observed update")

	first := crdt.EncodeStateAsUpdateV1(crdt.New(), nil)
	second := crdt.EncodeStateAsUpdateV1(crdt.New(), nil)
	if !bytes.Equal(first, second) || &first[0] == &second[0] {
		t.Fatalf("two empty commits encode to %v and %v, want equal bytes in two slices", first, second)
	}
	firstCredit, secondCredit := recordClass(first), recordClass(second)
	takeClass(second, secondCredit, "the second of two empty commits, taken first")
	takeClass(first, firstCredit, "the first of two empty commits")

	fallback := []byte("an update whose persistence holds a copy")
	fallbackCredit := recordClass(fallback)
	takeClass(bytes.Clone(fallback), fallbackCredit, "a copy of a recorded update")
}

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the losing preload to going in them.
func TestALosingPreloadIsReleasedAtOnce(t *testing.T) {
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]

	var mu sync.Mutex
	var offered []weak.Pointer[byte]
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	var released sync.Once
	releaseSockets := func() { released.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseSockets)
	service.afterSocketPreload = func(room string, loaded *persistence.LoadResult) {
		if room != artifactID {
			return
		}
		if len(loaded.Update) == 0 {
			t.Errorf("a cold socket offered an empty history")
		} else {
			mu.Lock()
			offered = append(offered, weak.Make(&loaded.Update[0]))
			mu.Unlock()
		}
		arrived <- struct{}{}
		<-release
	}

	type opened struct {
		connection *gws.Conn
		err        error
	}
	sockets := make(chan opened, 2)
	for range 2 {
		go func() {
			connection, err := dialDocument(t, server.URL, artifactID)
			sockets <- opened{connection, err}
		}()
	}
	for range 2 {
		testwait.Receive(t, "both cold sockets of one document to offer what they loaded", arrived)
	}
	mu.Lock()
	loser := losingPreload(t, service, artifactID, offered)
	mu.Unlock()
	releaseSockets()
	var connections []*gws.Conn
	for range 2 {
		socket := testwait.Receive(t, "a cold socket's dial to answer once the preloads were released", sockets)
		if socket.err != nil {
			t.Fatalf("open a cold socket: %v", socket.err)
		}
		connections = append(connections, socket.connection)
		testcleanup.Add(t, func() { _ = socket.connection.Close() })
	}
	testwait.Until(t, "both sockets to join the loaded room", func() (string, bool) {
		resident, registered := service.srv.GetDoc(artifactID) != nil, registeredConnections(service)
		return fmt.Sprintf("room resident %t, %d connections registered", resident, registered), resident && registered == 2
	})

	runtime.GC()
	runtime.GC()
	if loser.Value() != nil {
		t.Errorf("the losing socket's loaded history is still reachable while its socket is open, want it released once the room loaded")
	}

	for _, connection := range connections {
		leaveDocument(connection)
	}
	testwait.Until(t, "both sockets to be forgotten", func() (int, bool) {
		registered := registeredConnections(service)
		return registered, registered == 0
	})
	runtime.GC()
	runtime.GC()
	if loser.Value() != nil {
		t.Fatal("the losing socket's loaded history is still reachable after both sockets left: something besides the sockets holds it")
	}
}

func losingPreload(t *testing.T, service *Service, room string, offered []weak.Pointer[byte]) weak.Pointer[byte] {
	t.Helper()
	if len(offered) != 2 {
		t.Fatalf("%d cold sockets offered a history, want 2", len(offered))
	}
	value, ok := service.preloads.Load(room)
	if !ok {
		t.Fatal("no preload is held for the room's load after two cold sockets offered theirs")
	}
	held := value.(*preloadedDocument).loaded.Update
	if len(held) == 0 {
		t.Fatal("the preload held for the room's load has no history")
	}
	switch &held[0] {
	case offered[0].Value():
		return offered[1]
	case offered[1].Value():
		return offered[0]
	}
	t.Fatal("the preload held for the room's load is neither socket's history")
	return weak.Pointer[byte]{}
}

func TestTheReadBudgetFollowsTheGoMemoryLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		limit int64
		want  int64
	}{
		{"no limit", math.MaxInt64, 256 << 20},
		{"4 GiB", 4 << 30, 256 << 20},
		{"32 GiB", 32 << 30, 1 << 30},
		{"512 MiB", 512 << 20, 64 << 20},
	} {
		if got := readBudgetFor(test.limit); got != test.want {
			t.Errorf("the read budget under %s = %d MiB, want %d MiB", test.name, got>>20, test.want>>20)
		}
	}
}
