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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countedSocketURL(serverURL, artifactID, count string) string {
	url := socketURL(serverURL, artifactID) + "&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete
	if count != "" {
		url += "&delete_count=" + count
	}
	return url
}

func dialCounted(t *testing.T, serverURL, artifactID, count string) (*gws.Conn, *http.Response, error) {
	t.Helper()
	return documentDialer(t).Dial(countedSocketURL(serverURL, artifactID, count), http.Header{"X-Dispatch-User": []string{"alice"}})
}

func requireClosedWithTheDeletedCode(t *testing.T, connection *gws.Conn) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentDeletedCloseCode || closed.Text != contracts.DocumentDeletedCloseReason {
		t.Fatalf("first frame = %q (%v), want the close %d %q before any sync", message, err, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason)
	}
}

// A page with the document-delete capability is admitted at the document's count of deletes, and
// at a higher one: a page that read the document after its delete and restore carries the count
// they raised. A page below the count is closed with the deleted code (TestTheDeleteCheck).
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

	for _, admitted := range []struct{ name, count string }{
		{"the document's own count is admitted", "1"},
		{"a count above the document's is admitted", "2"},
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

// A deleted document's socket of a page with the document-delete capability is refused 404
// whatever count it carries: the row reads as one that has gone until the restore, so the count is
// never judged. An earlier page's is refused 409 (TestTheDeleteCheck).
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

func requireClosedBeforeAnySync(t *testing.T, connection *gws.Conn, code int) {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != code {
		t.Fatalf("first frame = %q (%v), want the close %d before any sync", message, err, code)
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

type dialledPeer struct {
	peer *docstest.Peer
	err  error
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
