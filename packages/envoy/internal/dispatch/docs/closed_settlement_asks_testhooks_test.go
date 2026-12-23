//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An ask block a browser writes into a room whose process has not heard its issue close gets no ask
// row, whatever that room reads (R2): the settlement goes by the issue row it reads under the
// issue's owner lock (settlement.issueClosed), not by the room's record (roomState.closed). Task
// B's room loads while DOC-1 is open and runs no room sync, so nothing tells B of the close, which
// is written by SQL a day ahead: the issue row reads closed from then on, and the store's close
// margin admits B's browser's block throughout the run (observedBeforeClose). B's own timer
// settles the document when the test moves the pair's fake clock past B's settle delay; its record
// reads the issue open when the settlement holds the document's owner lock, and the block is saved
// with no row, its author recorded for the reopen. Another build serves beside this one
// (serveTwoBuilds), so the block is saved resolved for that build's pages, which read a block's
// state from its markdown (unindexedAskWrite).
func TestAnAskBlockOnAServiceThatHasNotHeardTheCloseGetsNoRow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, fake)
	serveTwoBuilds(t, pair.database)
	ctx := context.Background()
	b := pair.taskB
	if err := b.warmLiveDocument(ctx, pair.artifactID); err != nil {
		t.Fatalf("load task B's room while DOC-1 is open: %v", err)
	}
	var readOpen, readClosed atomic.Int64
	b.settleSeams.afterSettleLock = func(room string) {
		if room != pair.artifactID {
			return
		}
		if b.roomClosed(room) {
			readClosed.Add(1)
		} else {
			readOpen.Add(1)
		}
	}
	closeDOC1Ahead(t, pair.database)
	// The relay's send bound (roomSyncSendTimeout) is armed on the same fake, so B's settle delay
	// stays under it: the one move that fires the settle moves the fake past no send's bound.
	b.settle = roomSyncSendTimeout / 2

	bob := model.Actor{Kind: "user", ID: "bob"}
	b.addConnection(pair.artifactID, 1, bob)
	editAsPeer(t, b, pair.artifactID, appendBlocks(t, ":::ask{#unheard-close urgency=\"med\" multiple=\"false\"}\nAsked where the close is not heard?\n:::\n"))
	b.removeConnection(pair.artifactID, 1)
	waitForLandedAppends(t, b, pair.artifactID)
	fake.AwaitArmedAt(t, "task B's settlement of bob's edit", fake.Now().Add(b.settle))
	fake.Advance(b.settle)
	const resolved = `#unheard-close urgency="med" multiple="false" state="resolved"`
	testwait.Until(t, "task B's timer to settle the document on the closed issue", func() (string, bool) {
		version, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
		owed, err := settlementPending(t.Context(), pair.database.Pool, pair.artifactID)
		saved := strings.Contains(markdown, "Asked where the close is not heard?")
		return fmt.Sprintf("version=%d, block text saved=%t, settlement pending=%t, error=%v", version, saved, owed, err),
			saved && err == nil && !owed
	})
	if readOpen.Load() == 0 || readClosed.Load() != 0 {
		t.Fatalf("task B's settlements read its room's record open %d times and closed %d times at the owner lock, want open every time: its process has not heard the close",
			readOpen.Load(), readClosed.Load())
	}
	if rows := askRowCount(t, pair.taskA, pair.artifactID, "unheard-close"); rows != 0 {
		t.Fatalf("the block written on the closed issue has %d ask rows, want none", rows)
	}
	if _, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID); !strings.Contains(markdown, resolved) {
		t.Fatalf("the settled version reads:\n%s\nwant the block saved resolved: %s", markdown, resolved)
	}
	recorded, err := readRecordedAskAuthors(ctx, pair.database.Pool, pair.artifactID)
	if err != nil {
		t.Fatalf("read the document's recorded ask block authors: %v", err)
	}
	if author, ok := recorded["unheard-close"]; !ok || !author.SameAs(bob) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want bob, for the ask the reopen's settlement opens", author, ok)
	}
}
