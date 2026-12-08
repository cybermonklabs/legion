package docs

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A browser's page that closes sends a close frame going away (1001) behind its last keystroke and
// then drops its TCP connection at once, without waiting for the room's close. The room's read loop
// may not have read that keystroke yet. When the room writes to the page first, the write fails,
// and the ygo fork at v1.55.1-legion.7 then closes the connection and drops every frame it has not
// read (closeConn in its provider/websocket/peer.go, and the read loop's discard in its server.go),
// so the keystroke is never stored. A ygo that reads on after a failed write stores it.
//
// The test forces that order. No settlement runs while the read loop is held, so only the two
// peers write to the room. The room's observer of alice's first keystroke (afterCreditUpdate)
// holds the read loop on her connection, so the room reads nothing more she sends until the test
// lets it go. Her second keystroke, her close frame and her dropped connection (docspeer's
// CloseLikeAPage) then wait unread behind the held loop. Then bob types until the room's relay of
// his typing to her page fails (ygo's "write to peer failed" line), so the room has written to her,
// and failed, before it reads her second keystroke. Only then does the test let the read loop go.
// It waits for the room to let go of her socket, so the loop has read all it will ever read from
// her, and for the room's appends to land, and the store must then hold her second keystroke.
func TestAKeystrokeSentBeforeThePageDropsItsSocketIsStoredThoughTheRoomWritesToItFirst(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	// No settlement runs while the read loop is held, so nothing but the peers writes to the room.
	service.settle = time.Hour
	server := newTestServer(t, service)

	// Armed, the room's observer of the next content change it credits holds the read loop that
	// committed it until release closes. A test that fails first still lets the read loop go.
	var holding atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	service.afterCreditUpdate = func(room string) {
		if room == artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
	}

	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", "before\n")

	holding.Store(true)
	if _, err := alice.Send(typeParagraph(alice.Doc, "typed first")); err != nil {
		t.Fatalf("send alice's first keystroke: %v", err)
	}
	testwait.Receive(t, "the room's read loop on alice's connection to commit her first keystroke", held)
	if _, err := alice.Send(typeParagraph(alice.Doc, "typed before the page closed")); err != nil {
		t.Fatalf("send alice's second keystroke: %v", err)
	}
	deadline, _ := testwait.GiveUpAt(t)
	if err := alice.CloseLikeAPage(deadline); err != nil {
		t.Fatalf("close alice's page (a close frame going away, then the connection dropped): %v", err)
	}
	typed := 0
	failed := testwait.Until(t, `the room's relay of bob's typing to alice's dropped page to fail (a "write to peer failed" line in the room's log)`, func() (string, bool) {
		if line := logs.Lines("write to peer failed"); line != "" {
			return strings.TrimSpace(line), true
		}
		typed++
		if _, err := bob.Send(typeParagraph(bob.Doc, fmt.Sprintf("typed by bob %d", typed))); err != nil {
			t.Fatalf("send bob's keystroke %d: %v", typed, err)
		}
		return fmt.Sprintf("no such line after bob typed %d paragraphs", typed), false
	})
	t.Logf("the room's write to alice's page failed after bob typed %d paragraphs: %s", typed, failed)
	let()
	// The room forgets alice's browser only once its read loop on her connection has ended, so
	// every frame of hers that the loop read is recorded and waitForLandedAppends waits for it.
	testwait.Until(t, "the room's record to hold bob's browser alone, its read loop on alice's connection ended", func() (string, bool) {
		browsers := connectedBrowsers(service, artifactID)
		return fmt.Sprintf("%d browsers", browsers), browsers == 1
	})
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed before the page closed") {
		t.Errorf("the store reads %q, without the keystroke alice sent before her page dropped its socket; the room had written to her page first, and that write had failed (%s)", stored, failed)
	}
}
