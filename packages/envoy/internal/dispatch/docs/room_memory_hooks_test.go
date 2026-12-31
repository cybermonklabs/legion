//go:build testhooks

package docs

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"weak"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
