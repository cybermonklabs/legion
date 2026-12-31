//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAnAnchoredCommentOnAClosedIssueWithNoRoomFailsNoRoom(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	settle := 50 * time.Millisecond
	service.settle = settle
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var hold atomic.Bool
	started := make(chan struct{})
	proceed := make(chan struct{})
	var release sync.Once
	letSettle := func() { release.Do(func() { close(proceed) }) }
	testcleanup.Add(t, letSettle)
	service.beforeSettleStart = func(string) {
		if hold.CompareAndSwap(true, false) {
			close(started)
			<-proceed
		}
	}
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)
	ctx := context.Background()
	owesNothing := func() bool {
		owed, err := settlementPending(ctx, service.store.Pool, artifactID)
		return err == nil && !owed
	}
	settleCurrentGeneration(t, service, artifactID)
	if !owesNothing() {
		t.Fatal("the document still owes a settlement after the seed's settlement")
	}
	closeDocumentRoom(t, service, artifactID)
	writeIssueClosed(t, service.store, "DOC-1", true)
	hold.Store(true)

	alice := model.Actor{Kind: "user", ID: "alice"}
	anchored, err := commentAnchor(service, artifactID, "c1", "before", alice)
	if err != nil {
		t.Fatalf("a comment's anchor on the closed issue, with no room of the document: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("the comment's mark anchored = %#v, want the quote it marked", anchored)
	}
	if service.roomHeld(artifactID) {
		t.Fatal("the cold comment write loaded a room of the document")
	}
	select {
	case <-started:
	case <-time.After(roomWait(t)):
		t.Fatal("the cold write armed no settlement, so this test no longer covers the settlement its publish arms")
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement after the comment = %t (%v), want the pending-settlement row its write left", owed, err)
	}
	letSettle()
	waitFor(t, roomWait(t), "the closed issue's settlement to commit, taking the document's pending-settlement row", owesNothing)
	waitFor(t, roomWait(t), "the closed issue's settlement to end", func() bool { return !settlementUnderway(service, artifactID) })
	state := service.lockState(artifactID)
	failures := state.settleFailures
	service.unlockState(artifactID, state)
	if failed.Load() || failures != 0 {
		t.Fatalf("the closed issue's settlement was counted %d failure(s), room failed=%t; it logged: %s",
			failures, failed.Load(), logs.Lines("settle"))
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room = %v, want no failed room", err)
	}
	if lines := logs.Lines("dispatch: settle document"); lines != "" {
		t.Fatalf("the closed issue's settlement logged an error: %s", lines)
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "close", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}
