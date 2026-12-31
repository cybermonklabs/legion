//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
