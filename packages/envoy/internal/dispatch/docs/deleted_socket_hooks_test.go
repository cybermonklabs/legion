//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireClosedWithTheDeletedCode(t *testing.T, connection *gws.Conn) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != 4410 || closed.Text != "DOC_DELETED_SINCE_OPENED" {
		t.Fatalf("first frame = %q (%v), want the close %d %q before any sync", message, err, 4410, "DOC_DELETED_SINCE_OPENED")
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

func TestASocketAdmittedBeforeADeleteAndItsRestoreIsClosedWhenItsRoomLoadsAfterThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, query string
		closeCode   int
	}{
		{"a capable page", "delete_count=0&web_capabilities=document-delete", 4410},
		{"an earlier page", "delete_count=0", 4412},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			artifactID := documentOfIssue(t, database, service, 1)
			text := storedMarkdown(t, database, artifactID)
			var first atomic.Bool
			changed := make(chan error, 1)
			service.afterSocketIssueRead = func(room string) {
				if room != artifactID || !first.CompareAndSwap(false, true) {
					return
				}
				if err := deleteDocument(t.Context(), database, "DOC-1", room); err != nil {
					changed <- err
					return
				}
				changed <- restoreDocument(t.Context(), database, "DOC-1", room)
			}
			version := strconv.Itoa(pmdoc.SchemaVersion())
			url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?schema_version=" + version + "&" + row.query
			headers := http.Header{"X-Dispatch-User": {"alice"}}
			peer := docstest.Dial(t, url, headers, artifactID, crdt.New())
			if err := testwait.Receive(t, "the delete and restore between socket admission and room load", changed); err != nil {
				t.Fatalf("change the mark between socket admission and room load: %v", err)
			}
			scope, err := peer.AwaitAuthentication(t, version)
			if err == nil && scope != "readonly" {
				t.Fatalf("the stale socket was granted %q, want read-only until close", scope)
			}
			requireEnds(t, peer, "the socket admitted before the delete")
			if got := peer.CloseFrame(); got != row.closeCode {
				t.Fatalf("close frame = %d, want %d", got, row.closeCode)
			}
			fresh := docstest.Dial(t, countedSocketURL(server.URL, artifactID, "1"), headers, artifactID, crdt.New())
			requireScopeAndText(t, fresh, "alice", "read-write", text)
		})
	}
}
