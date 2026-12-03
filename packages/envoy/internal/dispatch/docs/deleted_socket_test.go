package docs

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// A delete and its restore can commit between a socket's admission, which read the document's
// count and found the page's equal to it, and the load of the room the socket joins, which records
// the count it finds then. The page read the document before that delete, so the socket the room
// serves must not be one that is allowed to type into it: the answer to the socket's token closes
// it with the deleted code, and answers it read-only until it ends.
func TestASocketAdmittedBeforeADeleteAndItsRestoreIsClosedWhenItsRoomLoadsAfterThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	text := storedMarkdown(t, database, artifactID)
	var once sync.Once
	service.afterSocketIssueRead = func(room string) {
		if room != artifactID {
			return
		}
		once.Do(func() {
			// The socket's admission has read the document's count, 0, and no room of it is loaded.
			if err := deleteDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
				t.Errorf("delete the document the socket is being admitted to: %v", err)
				return
			}
			if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
				t.Errorf("restore the document the socket is being admitted to: %v", err)
			}
		})
	}

	peer := docstest.Dial(t, countedSocketURL(server.URL, artifactID, "0"),
		http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err == nil && scope != "readonly" {
		t.Fatalf("the socket whose page read the document before its delete was granted %q, want readonly until it is closed", scope)
	}
	requireEnds(t, peer, "the room loaded after the delete and its restore, and the socket's page read the document before them")
	if code := peer.CloseFrame(); code != documentDeletedCloseCode {
		t.Fatalf("the socket was closed with %d, want %d", code, documentDeletedCloseCode)
	}

	// The control: a socket that carries the count the document stands at is not closed.
	fresh := docstest.Dial(t, countedSocketURL(server.URL, artifactID, "1"),
		http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	requireScopeAndText(t, fresh, "alice", "read-write", text)
}
