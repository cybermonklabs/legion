//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/reearth/ygo/persistence"
)

func offeredRendering(t *testing.T, service *Service, room string) (treeHeld, renderingHeld func() bool) {
	t.Helper()
	value, stored := service.preloads.Load(room)
	if !stored {
		t.Fatal("the cold socket's offer was not stored while the room loaded, so nothing here is tested")
	}
	preload := value.(*preloadedDocument)
	if preload.rendered.tree == nil || preload.rendered.rendering == nil {
		t.Fatalf("the stored offer holds the tree %t and the rendering %t, want both: the admission read and rendered the cold room", preload.rendered.tree != nil, preload.rendered.rendering != nil)
	}
	tree, rendering := weak.Make(preload.rendered.tree), weak.Make(preload.rendered.rendering)
	return func() bool { return tree.Value() != nil }, func() bool { return rendering.Value() != nil }
}

func heldLoadWithOfferedPreload(t *testing.T) (service *Service, artifactID string, finish func() *gws.Conn) {
	t.Helper()
	database := storetest.Open(t)
	artifactID = createDocuments(t, database, 1)[0]
	reading, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	letLoad := func() { releaseOnce.Do(func() { close(release) }) }
	testcleanup.Add(t, letLoad)
	store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID, during: func() {
		close(reading)
		<-release
	}}
	store.armed.Store(true)
	service = New(Deps{
		Store:       database,
		Persistence: store,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() {
		letLoad()
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	offered := make(chan struct{})
	var offeredOnce sync.Once
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room == artifactID {
			offeredOnce.Do(func() { close(offered) })
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	select {
	case <-reading:
	case err := <-loaded:
		t.Fatalf("the room's load returned (%v) without reading the store, so nothing here is tested", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the room's load never read the store by the test's give-up, so nothing here is tested")
	}

	cold := dialSocketAsync(t, server.URL, artifactID)
	testwait.Receive(t, "the cold socket to offer its read while the room loads", offered)
	finish = func() *gws.Conn {
		t.Helper()
		letLoad()
		if err := <-loaded; err != nil {
			t.Fatalf("load the room: %v", err)
		}
		socket := <-cold
		if socket.err != nil {
			t.Fatalf("the cold socket was refused (%v), want it admitted to the resident room", socket.err)
		}
		testcleanup.Add(t, func() { _ = socket.connection.Close() })
		_ = socket.connection.SetReadDeadline(time.Now().Add(roomWait(t)))
		if _, message, err := socket.connection.ReadMessage(); err != nil {
			t.Fatalf("the cold socket's first frame = %q (%v), want the room's sync", message, err)
		}
		return socket.connection
	}
	return service, artifactID, finish
}

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) to see the swept offer's tree and rendering go.
func TestASweptPreloadIsReleasedWhileItsSocketStaysOpen(t *testing.T) {
	service, artifactID, finish := heldLoadWithOfferedPreload(t)
	treeHeld, renderingHeld := offeredRendering(t, service, artifactID)

	conn := finish()
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Fatal("the offer is still stored after the room's load, so the load did not sweep it and nothing here is tested")
	}

	runtime.GC()
	runtime.GC()
	if treeHeld() {
		t.Error("the tree the swept socket's admission read is still held while the socket stays open, want it released at the sweep")
	}
	if renderingHeld() {
		t.Error("the rendering the swept socket's admission made is still held while the socket stays open, want it released at the sweep")
	}
	runtime.KeepAlive(conn)
}
