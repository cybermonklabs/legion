//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A transaction may reuse the rendering it cached only while that rendering describes its fork as
// the fork stands. The fork is the room as the transaction's one read found it, copied inside one
// read of the room's document with the commit position and the room's rendering of that state
// (forkPoint, warmFork), and it takes in nothing the room commits after that read (forkLive). A
// browser update that landed between two separate reads of the room would be in one and not the
// other, and a rendering paired with the wrong one would version a document that never existed.
//
// The browser's delete is started from inside the fork read itself: the fork point's hook runs
// after that read has taken the room's commit position and before it copies the document
// (forkPoint, OnForkPointPositionForTest). The read holds the document's read lock through the
// copy, so the delete cannot land in it; the hook returns only once the delete waits on the
// document's write lock, so it is the next to take the lock when the copy ends, at that fixed
// point rather than wherever the scheduler puts it before the capture: the room holds the delete
// and the fork does not. A deletion creates no Yjs struct and advances no client's clock, which is
// what a clock-only signal cannot see.
func TestACaptureNeverReusesARenderingTheForkHasMovedPast(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, strings.Join([]string{
		"Paragraph one of the specification body with enough words to be realistic prose.",
		"Paragraph two of the specification body with enough words to be realistic prose.",
		"DOOMED under the browser's cursor",
	}, "\n\n"))
	// The room the browser deletes from, and the room the write's fork is read from, are one
	// document: this edit loads it.
	editLiveTree(t, service, artifactID, appendBlocks(t, "Paragraph four of the specification body."))
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatalf("no room of %s is resident, so the browser's delete below would reach none", artifactID)
	}
	_, deletion := peerEdit(t, live, dropBlock(t, "DOOMED"))

	// Run inside the fork read, on the test's goroutine: it fails nothing itself, since that read
	// holds the document's lock until the hook returns.
	var once sync.Once
	started := false
	var parkErr error
	deleted := make(chan error, 1)
	installRoomHook(t, service, "OnForkPointPositionForTest", func(room string) {
		if room != artifactID {
			return
		}
		once.Do(func() {
			started = true
			writer := make(chan uint64, 1)
			go commitAsWaitingWriter(live, deletion, writer, deleted)
			parkErr = awaitParkedInDocumentWrite(t, <-writer, deleted)
		})
	})

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op:   "replace",
		Find: "Paragraph one of the specification body",
		With: "EDITED one of the specification body",
	}}, alice, nil); err != nil {
		t.Fatalf("the joined edit: %v", err)
	}
	if !started {
		t.Fatal("the joined edit's fork read never called OnForkPointPositionForTest for the room, so the browser's delete never started")
	}
	if parkErr != nil {
		t.Fatal(parkErr)
	}
	if err := testwait.Receive(t, "the browser's delete to land in the room", deleted); err != nil {
		t.Fatalf("the browser's delete: %v", err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || write.tree == nil {
		t.Fatal("the edit recorded no rendering, so the capture below would render afresh and nothing here is tested")
	}

	base := readForkReads(service)
	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if got := readForkReads(service).minus(base); got != (forkReads{renderingReused: 1}) {
		t.Fatalf("the capture made %+v, want one rendering reused: it read the fork again, so nothing here is tested", got)
	}
	fresh, err := treeOf(write.fork)
	if err != nil {
		t.Fatalf("read the fork: %v", err)
	}
	freshMarkdown, err := renderTree(fresh)
	if err != nil {
		t.Fatalf("render the fork: %v", err)
	}
	if freshMarkdown != captured.markdown {
		t.Errorf("the capture reused a rendering of %d bytes while the fork it was taken from now renders %d:\n%s\nwant:\n%s",
			len(captured.markdown), len(freshMarkdown), captured.markdown, freshMarkdown)
	}
	if !strings.Contains(captured.markdown, "DOOMED") || !strings.Contains(captured.markdown, "EDITED one") {
		t.Errorf("the capture's markdown = %q, want the write's own state: its edit, and the paragraph the browser deleted after the fork read", captured.markdown)
	}
}
