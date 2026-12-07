package docs

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A browser's page that closes sends a close frame behind its last keystroke and reads on until the
// room's close comes back (docstest's Leave), so the room reads that keystroke whatever it writes to
// the page meanwhile. A peer that drops its connection at once instead (docspeer's Close) loses the
// keystroke when the room writes to it before reading it: the write to a peer already gone fails,
// and ygo then drops what the connection sent that it had not read (closeConn, the pinned fork's
// provider/websocket/peer.go). That left the api package's TestTheVisualShotReadsWriteOnlyTheirCaches
// waiting for a keystroke that was never stored. Here alice's first keystroke holds the room's read
// loop on her connection (afterCreditUpdate) while she types a second and her page begins to close
// (SendClose), and bob types until the room's relay of his typing has reached her page or failed to
// (ygo's "write to peer failed" line), so the room has written to alice before it reads her second
// keystroke. Only then is her read loop let go, and her second keystroke must be stored.
func TestAKeystrokeTypedAsThePageClosesIsStoredThoughTheRoomWritesToThePageFirst(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	// No settlement runs while the read loop is held, so nothing but the peers writes to the room.
	service.settle = time.Hour
	server := newTestServer(t, service)

	// Armed, the room's observer of the next content change it credits holds the read loop that
	// committed it until release closes. A row that fails first still lets the read loop go.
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
	if _, err := alice.Send(typeParagraph(alice.Doc, "typed as the page closed")); err != nil {
		t.Fatalf("send alice's second keystroke: %v", err)
	}
	deadline, _ := testwait.GiveUpAt(t)
	if err := alice.SendClose(deadline); err != nil {
		t.Fatalf("send the room alice's close: %v", err)
	}
	typed := 0
	wrote := testwait.Until(t, "the room's relay of bob's typing to reach alice's page or its write to her to fail (bob's paragraphs typed)", func() (string, bool) {
		if failed := logs.Lines("write to peer failed"); failed != "" {
			return "the room's write to alice failed: " + strings.TrimSpace(failed), true
		}
		if strings.Contains(peerMarkdown(alice), "typed by bob") {
			return "the room's relay of bob's typing reached alice's page", true
		}
		typed++
		if _, err := bob.Send(typeParagraph(bob.Doc, fmt.Sprintf("typed by bob %d", typed))); err != nil {
			t.Fatalf("send bob's keystroke %d: %v", typed, err)
		}
		return strconv.Itoa(typed), false
	})
	t.Logf("before the room read alice's second keystroke: %s, after bob typed %d paragraphs", wrote, typed)
	let()
	alice.Leave(t)
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed as the page closed") {
		t.Errorf("the store reads %q, without the keystroke alice typed as her page closed; the room had written to her before reading it (%s)", stored, wrote)
	}
}
