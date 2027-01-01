//go:build testhooks

package docs

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKeystrokeSentBeforeThePageDropsItsSocketIsStoredThoughTheRoomWritesToItFirst(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	server := newTestServer(t, service)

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
	testwait.Until(t, "the room's record to hold bob's browser alone, its read loop on alice's connection ended", func() (string, bool) {
		browsers := connectedBrowsers(service, artifactID)
		return fmt.Sprintf("%d browsers", browsers), browsers == 1
	})
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed before the page closed") {
		t.Errorf("the store reads %q, without the keystroke alice sent before her page dropped its socket; the room had written to her page first, and that write had failed (%s)", stored, failed)
	}
}
