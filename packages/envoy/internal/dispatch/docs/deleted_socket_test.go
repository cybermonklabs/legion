package docs

import (
	"context"
	"errors"
	"net/http"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// TestADocumentSocketIsHeldToTheDocumentsCountOfDeletes holds capable pages to the document's own count of deletes.
// A count above or below it closes the socket with the deleted code before any sync.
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

	t.Run("the document's own count is admitted", func(t *testing.T) {
		peer := docstest.Dial(t, countedSocketURL(server.URL, artifactID, "1"),
			http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
		requireScopeAndText(t, peer, "alice", "read-write", text)
	})
	t.Run("a count above the document's is closed before sync", func(t *testing.T) {
		connection, _, err := dialCounted(t, server.URL, artifactID, "2")
		if err != nil {
			t.Fatalf("dial the document's socket at count 2: %v", err)
		}
		defer connection.Close()
		requireClosedBeforeAnySync(t, connection, 4410)
	})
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

type dialledPeer struct {
	peer *docstest.Peer
	err  error
}
