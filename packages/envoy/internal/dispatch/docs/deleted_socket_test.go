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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedSocketURL is artifactID's document socket as the page's provider opens it, with the
// count its read of the document's text answered in delete_count, or with none where count is "".
func countedSocketURL(serverURL, artifactID, count string) string {
	url := socketURL(serverURL, artifactID)
	if count != "" {
		url += "&delete_count=" + count
	}
	return url
}

// dialCounted dials artifactID's document socket with delete_count set to count, and answers what
// the upgrade came to: the connection, or the refusal's response with the dial's error.
func dialCounted(t *testing.T, serverURL, artifactID, count string) (*gws.Conn, *http.Response, error) {
	t.Helper()
	return documentDialer(t).Dial(countedSocketURL(serverURL, artifactID, count), http.Header{"X-Dispatch-User": []string{"alice"}})
}

// requireClosedWithTheDeletedCode fails the test unless connection's first frame is the close
// documentDeletedCloseCode, with its reason, before any sync: what a page reads, in place of any
// of the document, when it read the document before a delete.
func requireClosedWithTheDeletedCode(t *testing.T, connection *gws.Conn) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentDeletedCloseCode || closed.Text != contracts.DocumentDeletedCloseReason {
		t.Fatalf("first frame = %q (%v), want the close %d %q before any sync", message, err, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason)
	}
}

// A page that read a document before a delete and connects after the restore is closed with the
// code the page reads as "this document was deleted since you opened it": the restore leaves the
// document's count of deletes where the delete raised it, so the count the page carries is the one
// thing that tells its connection from one that read the document after the restore. It is closed
// before any sync, so nothing the page's browser kept of the document reaches a room. A page that
// carries the document's count or a higher one is admitted, and so is one that carries none: a page
// of the build before this one sends no count, and is held to the clause on two builds.
func TestADocumentSocketIsHeldToTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	text := storedMarkdown(t, database, artifactID)
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}

	t.Run("a count below the document's is closed with the deleted code before any sync", func(t *testing.T) {
		connection, response, err := dialCounted(t, server.URL, artifactID, "0")
		if err != nil {
			t.Fatalf("connect a page that read the document before its delete: response=%#v err=%v, want an upgrade the server closes", response, err)
		}
		testcleanup.Add(t, func() { _ = connection.Close() })
		requireClosedWithTheDeletedCode(t, connection)
		if service.srv.GetDoc(artifactID) != nil {
			t.Fatalf("the refused socket loaded a room of %s", artifactID)
		}
	})
	for _, admitted := range []struct{ name, count string }{
		{"the document's own count is admitted", "1"},
		{"a count above the document's is admitted", "2"},
		{"no count is admitted, as a page of the build before sends", ""},
	} {
		t.Run(admitted.name, func(t *testing.T) {
			peer := docstest.Dial(t, countedSocketURL(server.URL, artifactID, admitted.count),
				http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
			requireScopeAndText(t, peer, "alice", "read-write", text)
		})
	}
	for _, malformed := range []string{"x", "-1", "1.5", "99999999999999999999"} {
		t.Run("the count "+malformed+" is refused 400", func(t *testing.T) {
			connection, response, err := dialCounted(t, server.URL, artifactID, malformed)
			if err == nil {
				_ = connection.Close()
				t.Fatalf("a socket that carries the count %q was admitted, want 400", malformed)
			}
			if response == nil || response.StatusCode != http.StatusBadRequest {
				t.Fatalf("a socket that carries the count %q: response=%#v err=%v, want 400", malformed, response, err)
			}
		})
	}
}

// A deleted document's socket is refused whatever count it carries: the row reads as one that has
// gone until the restore, so the count is never judged.
func TestADeletedDocumentsSocketIsRefusedWhateverCountItCarries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	for _, count := range []string{"", "0", "1", "2"} {
		connection, response, err := dialCounted(t, server.URL, artifactID, count)
		if err == nil {
			_ = connection.Close()
			t.Fatalf("a socket of the deleted document carrying the count %q was admitted, want 404", count)
		}
		if response == nil || response.StatusCode != http.StatusNotFound {
			t.Fatalf("a socket of the deleted document carrying the count %q: response=%#v err=%v, want 404", count, response, err)
		}
	}
}

// requireClosedBeforeAnySync fails the test unless connection's first frame is the close code,
// with no frame of the document before it.
func requireClosedBeforeAnySync(t *testing.T, connection *gws.Conn, code int) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != code {
		t.Fatalf("first frame = %q (%v), want the close %d before any sync", message, err, code)
	}
}

// A page that read the document after its restore, and so carries the row's count, joins no room
// instance that outlived the delete. Such an instance holds what its browsers typed while the
// document was deleted, which the store never will: a page that joined it would be handed that text
// by the room's first frames, and its reconnect, once the instance's close had ended the socket
// with no code of the page's to read, would send that text to the room loaded from the store,
// whose gate has no count to refuse it by. The socket is closed before any sync with a code on
// which the provider reconnects, and the stale instance is closed; the reconnect is admitted to a
// room loaded from the store, which holds none of it.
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

// dialledPeer is what a dial that runs on a goroutine of its own answers with.
type dialledPeer struct {
	peer *docstest.Peer
	err  error
}

// dialWhileLoading dials artifactID's document socket as a page that read the document at count
// "1", the count after a delete and its restore, or "0", the count before them, does, on a
// goroutine of its own, since the upgrade waits for the room's load, which a test holds. It returns
// the channel the answer comes on once the socket's admission has decided: it read the row and
// found no room resident, the load being unpublished.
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

// A room whose load read the count of the document's deletes before a delete, and finishes after
// the restore that followed it, publishes an instance that carries the count from before them,
// and ygo sends a page that joined it the room's state before it reads the page's token: a page
// that read the document after the restore would take from it what was typed while the document
// was deleted, and send that to the next room. The load reads the count again before it holds any
// state, finds it moved, and fails: no room is published and no socket gets any state of it; the
// page's provider reconnects, and the load that follows reads the count as it stands.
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
	// The page's dial either waited for the held load, and is refused with it, or reached ygo once
	// that load had failed, and loaded a room of its own, which reads the count as it stands. Either
	// way no socket is sent the state of the instance that carries the count from before the delete.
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
