package docs

import (
	"context"
	gws "github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/reearth/ygo/persistence"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// offeredRendering takes weak pointers to what the preload stored for room on service holds of its
// admission's reading (preloadedDocument.rendered) - the tree the admission read and the rendering
// it made of it - and answers, for each, whether it is still held. It fails t where no preload is
// stored or the preload holds either as nil, since a weak pointer to nothing proves nothing. It
// keeps no strong reference past its return: the weak pointers are typed by inference, so this
// file names no type the head renames.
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

// heldLoadWithOfferedPreload starts a room load held inside its store read (after takePreload has
// found nothing), dials a cold socket until that socket has offered its preload, and returns the
// service, room id, and a finish function that releases the load, waits for the room to load and
// the cold socket to sync, and returns the open socket connection.
func heldLoadWithOfferedPreload(t *testing.T) (service *Service, artifactID string, finish func() *gws.Conn) {
	t.Helper()
	database := storetest.Open(t)
	artifactID = createDocuments(t, database, 1)[0]
	reading, release := make(chan struct{}), make(chan struct{})
	// The load holds inside its own read of the store, once that read has returned and before
	// Load hands it back, which is where LoadDoc makes it: after takePreload has found nothing.
	store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID, during: func() {
		close(reading)
		<-release
	}}
	store.armed.Store(true)
	service = New(Deps{
		Store:                 database,
		Clock:                 clocktest.Held(),
		Persistence:           store,
		Events:                events.NewBroker(),
		Identity:              headerIdentity(database),
		Origins:               testOrigins,
		Settle:                time.Hour,
		PeerWriteDeadline:     clock.DeadlineAt(testwait.GiveUpAt(t)),
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	shutDownAtTheEnd(t, service)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	// Registered after the server, so it runs before the server's Close, which waits for the cold
	// socket's handler: a row that fails while the room's load is held lets the load go rather than
	// leave that handler waiting on it until the socket's dial gives up.
	letLoad := letGoOnCleanup(t, release)
	offered := make(chan struct{})
	var offeredOnce sync.Once
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room == artifactID {
			offeredOnce.Do(func() { close(offered) })
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the store (nothing here is tested until it does)", reading)

	cold := dialSocketAsync(t, server.URL, artifactID)
	testwait.Receive(t, "the cold socket to offer its read while the room loads (nothing here is tested until it does)", offered)
	finish = func() *gws.Conn {
		t.Helper()
		letLoad()
		if err := testwait.Receive(t, "the room's load to return once it was let go", loaded); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		socket := testwait.Receive(t, "the cold socket's dial to answer through the product's admission", cold)
		if socket.err != nil {
			t.Fatalf("the cold socket was refused (%v), want it admitted to the resident room", socket.err)
		}
		testcleanup.Add(t, func() { _ = socket.connection.Close() })
		_ = socket.connection.SetReadDeadline(socketDeadline(t))
		if _, message, err := socket.connection.ReadMessage(); err != nil {
			t.Fatalf("the cold socket's first frame = %q (%v), want the room's sync", message, err)
		}
		return socket.connection
	}
	return service, artifactID, finish
}

// A cold socket whose preload the room's load swept - offered while the load ran, after the load
// had looked for one (TestAPreloadOfferedWhileTheRoomLoadsIsReleasedAtThatLoad) - holds neither the
// tree its admission read nor the rendering it made of it while it stays open: the sweep empties
// the preload as takePreload empties the one it takes, so the socket's withdraw closure, which the
// socket runs only when it ends, holds an empty value. The load is held inside its own read of the
// store (insideFirstLoadStore), which LoadDoc makes once takePreload has found nothing; the test
// takes weak pointers to the offer's tree and rendering while the offer is stored, lets the load
// finish, keeps the socket open, and after two collections both are gone.
func TestASweptPreloadIsReleasedWhileItsSocketStaysOpen(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC) to see the swept
	// offer's tree and rendering go.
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
	// The socket stays open through the collections: what it holds is what is measured.
	runtime.KeepAlive(conn)
}
