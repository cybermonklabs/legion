package docs

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const typedEarlyText = "typed before the token"

// tokenStepDocument is a document whose first paragraph is "before", seeded through service and
// left with no room resident, and the service that serves it.
func tokenStepDocument(t *testing.T) (*store.Store, *Service, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	return database, service, server.URL, artifactID
}

// A socket joins its room read-only, and what it sends before the answer to its token is not
// applied to the room: the answer is where the room's instance is judged against the document's
// count of deletes under its lock, and a socket that wrote first would have written into a room
// that judgement may find is not the document's. Here the room is current, and the update is held
// back all the same, since the room had no way to know that before the token.
func TestASocketsUpdateBeforeItsTokenIsNotAppliedToTheRoom(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	alice := connectPeer(t, serverURL, artifactID, "alice")
	if err := alice.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	typeOver(t, alice, "before", typedEarlyText)
	requireRoomAnswers(t, alice, "the room dealt with the update sent before the token")

	if got := residentRoomMarkdown(t, service, artifactID); strings.Contains(got, typedEarlyText) {
		t.Fatalf("the room holds %q: it applied an update its socket sent before its token", got)
	}
	waitForLandedAppends(t, service, artifactID)
	if rows := storedRowsOf(t, database, artifactID, alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates hold what a socket sent before its token", rows)
	}
}

// The control of the row above: the same socket answered its token for a room at the document's
// count is writable from then on, and what it types is stored.
func TestASocketAtTheRowsCountBecomesWritableAtItsTokenAndItsEditIsStored(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	alice := connectWithScope(t, serverURL, artifactID, "alice", "read-write", "before\n")

	typeOver(t, alice, "before", typedEarlyText)

	testwait.Until(t, "the edit of a socket that became writable at its token to be stored", func() (string, bool) {
		stored := storedMarkdown(t, database, artifactID)
		return stored, strings.Contains(stored, typedEarlyText)
	})
	if got := residentRoomMarkdown(t, service, artifactID); !strings.Contains(got, typedEarlyText) {
		t.Fatalf("the room holds %q, want the edit its writable socket made", got)
	}
}

// A page admitted before a delete joins a room that was published after the restore: the room's
// load read the count before the delete and was held there, and the page's admission found no room
// resident, so it passed at the count it carries. Its socket joins the stale room read-only. What it
// sends before its token is not applied to that room, so a page that is admitted after the restore,
// whose reconnect loads a room from the store, is handed none of it.
func TestAnUpdateOfASocketAdmittedBeforeADeleteIsNotAppliedToARoomPublishedAfterTheRestore(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	reached, resume := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(reached)
			<-resume
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the count of deletes and be held there", reached)

	answered := dialWhileLoading(t, service, serverURL, artifactID, "0")
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := testwait.Receive(t, "the held load to return", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	got := testwait.Receive(t, "the socket's upgrade", answered)
	if got.err != nil {
		t.Fatalf("connect the page that read the document before its delete: %v", got.err)
	}
	alice := got.peer
	testcleanup.Add(t, alice.Close)
	if err := alice.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	typeOver(t, alice, "before", typedEarlyText)
	requireRoomAnswers(t, alice, "the room dealt with the update sent before the token")
	if room := residentRoomMarkdown(t, service, artifactID); strings.Contains(room, typedEarlyText) {
		t.Fatalf("the room that was published after the restore holds %q: it applied an update its socket sent before its token", room)
	}

	// The page admitted after the restore is refused the stale room and closes it; its reconnect
	// loads a room from the store, which holds none of what the first page sent.
	bob, response, err := dialCounted(t, serverURL, artifactID, "1")
	if err != nil {
		t.Fatalf("connect a page that read the restored document: response=%#v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = bob.Close() })
	requireClosedBeforeAnySync(t, bob, documentAdmissionRevokedCloseCode)
	requireEnds(t, alice, "the stale room's close")
	testwait.Until(t, "the stale room to close", func() (int, bool) {
		return 0, service.srv.GetDoc(artifactID) == nil
	})
	waitForRefusedAppendClose(t, service)

	again := docstest.Dial(t, countedSocketURL(serverURL, artifactID, "1"),
		http.Header{"X-Dispatch-User": []string{"bob"}}, artifactID, crdt.New())
	requireScopeAndText(t, again, "bob", "read-write", "before\n")
	if rows := storedRowsOf(t, database, artifactID, alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates hold what the page admitted before the delete sent", rows)
	}
}

// A page admitted at the document's count joins a room that is current, and a delete and its
// restore commit before it sends its token. The delete's close finds the document live once the
// restore has cleared the mark and leaves the room open (deleteCloses), so the instance now
// stands behind the row, which nothing the admission read could tell. The token step reads the
// count under the document's lock: the socket is answered read-only, closed with the code on which
// the page reads the document again, and what it sends after that is not applied.
func TestASocketWhoseRoomOutlivesADeleteBeforeItsTokenIsNotMadeWritable(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	alice := connectPeer(t, serverURL, artifactID, "alice")
	if err := alice.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}

	scope, err := alice.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err == nil && scope != "readonly" {
		t.Fatalf("the socket whose room outlived a delete before its token was granted %q, want readonly", scope)
	}
	requireEnds(t, alice, "the room that outlived the delete, whose socket's token step read the count under the lock")
	if code := alice.CloseFrame(); code != documentDeletedCloseCode {
		t.Fatalf("the socket was closed with %d, want %d", code, documentDeletedCloseCode)
	}
	if room := residentRoomMarkdown(t, service, artifactID); strings.Contains(room, typedEarlyText) {
		t.Fatalf("the room holds %q", room)
	}
}
