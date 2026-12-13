//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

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
	room := openRoomAcrossDelete(t, false)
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
