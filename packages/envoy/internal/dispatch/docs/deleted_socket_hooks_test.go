//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireClosedWithTheDeletedCode(t *testing.T, connection *gws.Conn) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentDeletedCloseCode || closed.Text != contracts.DocumentDeletedCloseReason {
		t.Fatalf("first frame = %q (%v), want the close %d %q before any sync", message, err, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason)
	}
}

func TestAPageThatReadTheRestoredDocumentJoinsNoRoomThatOutlivedTheDelete(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	bob, response, err := dialCounted(t, room.serverURL, room.artifactID, "1")
	if err != nil {
		t.Fatalf("connect a page that read the restored document: response=%#v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = bob.Close() })
	requireClosedBeforeAnySync(t, bob, documentAdmissionRevokedCloseCode)

	room.requireNothingStored(t)
	stored := storedMarkdown(t, room.database, room.artifactID)
	if strings.Contains(stored, refusedKeystrokeText) {
		t.Fatalf("the store holds %q, which holds what alice typed while the document was deleted", stored)
	}
	again := docstest.Dial(t, countedSocketURL(room.serverURL, room.artifactID, "1"),
		http.Header{"X-Dispatch-User": []string{"bob"}}, room.artifactID, crdt.New())
	requireScopeAndText(t, again, "bob", "read-write", stored)
}

func dialWhileLoading(t *testing.T, service *Service, serverURL, artifactID, count string) <-chan dialledPeer {
	t.Helper()
	admitted := make(chan struct{})
	var once sync.Once
	service.afterSocketAdmitted = func(room string) {
		if room == artifactID {
			once.Do(func() { close(admitted) })
		}
	}
	dialCtx, stopDial := context.WithCancel(context.Background())
	testcleanup.Add(t, stopDial)
	answered := make(chan dialledPeer, 1)
	go func() {
		peer, err := docspeer.DialContext(dialCtx, countedSocketURL(serverURL, artifactID, count),
			http.Header{"X-Dispatch-User": []string{"bob"}}, artifactID, crdt.New())
		var wrapped *docstest.Peer
		if peer != nil {
			wrapped = &docstest.Peer{Peer: peer}
		}
		answered <- dialledPeer{peer: wrapped, err: err}
	}()
	testwait.Receive(t, "the socket's admission to decide while the room is loading", admitted)
	return answered
}

func TestARoomWhoseLoadReadTheCountBeforeADeleteIsDroppedAndSendsNoSocketItsState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	text := storedMarkdown(t, database, artifactID)
	reached, resume := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	service.afterLoadDeletesRead = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(reached)
			<-resume
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the count of deletes and be held there", reached)
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}

	answered := dialWhileLoading(t, service, server.URL, artifactID, "1")
	close(resume)
	if err := testwait.Receive(t, "the held load to return", loaded); err == nil {
		t.Fatalf("the load that read the count before the delete finished at the count after the restore, want it refused")
	}
	got := testwait.Receive(t, "the socket's upgrade", answered)
	if got.err == nil {
		testcleanup.Add(t, got.peer.Close)
		requireScopeAndText(t, got.peer, "bob", "read-write", text)
		instance := service.instanceOf(service.srv.GetDoc(artifactID))
		if instance == nil || instance.cursor.deletes != 1 {
			t.Fatalf("the page that read the restored document was handed a room whose instance is %+v, want one loaded at the document's count of deletes, 1", instance)
		}
	}

	again := docstest.Dial(t, countedSocketURL(server.URL, artifactID, "1"),
		http.Header{"X-Dispatch-User": []string{"bob"}}, artifactID, crdt.New())
	requireScopeAndText(t, again, "bob", "read-write", text)
}
