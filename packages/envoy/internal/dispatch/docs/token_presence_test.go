package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireTokenKeystrokeDropped(t *testing.T, service *Service, peer *docstest.Peer, artifactID string, head int64, text string) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-peer.Answers:
		default:
			drained = true
		}
	}
	typeOver(t, peer, "before", text)
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Receive(t, "the room to answer the request for its document", peer.Answers)
	if markdown := residentRoomMarkdown(t, service, artifactID); strings.Contains(markdown, text) {
		t.Fatalf("the room took a token connection's keystroke: it holds %q", markdown)
	}
	if moved := storedHead(t, service.store, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: a token connection's keystroke was stored", head, moved)
	}
}

func TestTwoTokenDocumentSocketsSeeEachOthersPresence(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	first := connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: tokenSessionOf("session-00000000000000e1")}).URL, artifactID, "alice", "readonly", "before\n")
	second := connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: tokenSessionOf("session-00000000000000e2")}).URL, artifactID, "bob", "readonly", "before\n")

	setAwareness(t, first, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, second, holdsAwareness(aliceClient, cursorOf("alice", 1)), "the first token connection's cursor reaching the second")
	setAwareness(t, second, bobClient, cursorOf("bob", 2))
	requireAwareness(t, first, holdsAwareness(bobClient, cursorOf("bob", 2)), "the second token connection's cursor reaching the first")

	head := storedHead(t, service.store, artifactID)
	requireTokenKeystrokeDropped(t, service, first, artifactID, head, "typed by the first token")
	requireTokenKeystrokeDropped(t, service, second, artifactID, head, "typed by the second token")
}
