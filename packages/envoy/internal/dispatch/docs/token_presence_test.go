package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// otherTokenSession is the session a second broker-issued token names, of another person, as the
// api package hands it (tokenSession).
func otherTokenSession() model.Actor {
	const session = "session-fedcba9876543210"
	return model.Actor{
		Kind:   "session",
		ID:     session,
		Owner:  new("bob@example.com"),
		Proven: true,
		Act:    &model.ActorAct{Session: session, SessionProven: true, Scopes: []string{model.ScopePerson}},
	}
}

// requireTokenKeystrokeDropped types over the first paragraph in peer's token connection and fails
// if service's room took it or the store moved past head. The room answers peer's messages in
// order, so once it has answered the request for its document that follows the keystroke, it has
// dealt with the keystroke; the answers already received are drained first.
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

// Two broker-issued tokens' connections on one open issue's document, each handed its own session
// (SocketCaller), see each other's presence. Each opens read-only and sets its cursor (awareness),
// and the other connection receives it. The room takes no document update from either: a
// keystroke each sends is neither taken nor stored. Presence carries no document content, so
// sharing it opens no write path.
//
// Control: a token connection admitted read-only without its awareness exception (authorize and
// authorizeSchemaVersion leaving ConnectionConfig.AwarenessWhileReadOnly unset) has ygo drop each
// connection's awareness as a read-only peer's (provider/websocket/peer.go), and the row fails
// waiting for the first cursor. An exception that let document updates in too fails the keystroke
// check.
func TestTwoTokenDocumentSocketsSeeEachOthersPresence(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	first := connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: tokenSession()}).URL, artifactID, "alice", "readonly", "before\n")
	second := connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: otherTokenSession()}).URL, artifactID, "bob", "readonly", "before\n")

	setAwareness(t, first, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, second, holdsAwareness(aliceClient, cursorOf("alice", 1)), "the first token connection's cursor reaching the second")
	setAwareness(t, second, bobClient, cursorOf("bob", 2))
	requireAwareness(t, first, holdsAwareness(bobClient, cursorOf("bob", 2)), "the second token connection's cursor reaching the first")

	head := storedHead(t, service.store, artifactID)
	requireTokenKeystrokeDropped(t, service, first, artifactID, head, "typed by the first token")
	requireTokenKeystrokeDropped(t, service, second, artifactID, head, "typed by the second token")
}
