package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func dropBlock(t *testing.T, prefix string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		kept := tree.Children[:0]
		for _, child := range tree.Children {
			rendered, err := renderTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{child}})
			if err != nil {
				t.Fatalf("render candidate block: %v", err)
			}
			if strings.HasPrefix(strings.TrimSpace(rendered), prefix) {
				continue
			}
			kept = append(kept, child)
		}
		tree.Children = kept
		return tree
	}
}

func TestADeletionTheRoomTakesAfterAWritesReadIsVersionedAfterTheWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before\n\ndoomed paragraph")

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
		Op: "replace", Find: "before", With: "after",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, dropBlock(t, "doomed paragraph"))

	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	markdown := captured.markdown
	if err != nil {
		t.Fatalf("capture live text: %v", err)
	}
	if !strings.Contains(markdown, "doomed paragraph") || !strings.Contains(markdown, "after") {
		t.Fatalf("snapshot markdown = %q, want the write's own state: its edit, and the paragraph the browser deleted after its read", markdown)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the joined edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); strings.Contains(latest, "doomed paragraph") || !strings.Contains(latest, "after") {
		t.Fatalf("the settlement's version = %q, want the write's edit with the browser's deletion", latest)
	}
}

func TestAnAnchorWhoseQuoteTheRoomDeletedIsOrphanedByTheVersionWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before\n\nthe anchored quote paragraph")

	askID := "00000000-0000-4000-8000-0000000000b1"
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedAnchoredAsk(t, service, artifactID, askID, "the anchored quote paragraph", "the anchored quote paragraph")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "after",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, dropBlock(t, "the anchored quote paragraph"))

	if _, err := service.SnapshotVersion(joinedCtx, artifactID, alice); err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	anchorOf := func(q store.Queryer) model.Anchor {
		t.Helper()
		var encoded []byte
		if err := q.QueryRow(ctx, `select anchor from asks where id = $1`, askID).Scan(&encoded); err != nil {
			t.Fatalf("read the ask's anchor: %v", err)
		}
		var anchor model.Anchor
		if err := json.Unmarshal(encoded, &anchor); err != nil {
			t.Fatalf("decode the ask's anchor: %v", err)
		}
		return anchor
	}
	if anchor := anchorOf(tx); anchor.Orphaned {
		t.Fatalf("anchor = %#v after the write's version, want it anchored: that version still holds the quote", anchor)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the joined edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if anchor := anchorOf(service.store.Pool); !anchor.Orphaned {
		t.Fatalf("anchor = %#v after the settlement's version, want it orphaned: the browser deleted the paragraph it quotes", anchor)
	}
}

// If this test fails because it is brittle, delete it.
func TestARoomChangeAfterAWritesReadCostsItsVersionNoRender(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")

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
		Op: "replace", Find: "before", With: "after",
	}}, alice, nil); err != nil {
		t.Fatalf("first joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "gained in the room"))
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "after", With: "AFTER",
	}}, alice, nil); err != nil {
		t.Fatalf("second joined edit: %v", err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || write.tree == nil {
		t.Fatal("the second edit recorded no rendering")
	}

	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	tree, markdown := captured.tree, captured.markdown
	if err != nil {
		t.Fatalf("capture live text: %v", err)
	}
	if tree != write.tree {
		t.Fatal("the snapshot rendered the document again though the write's own state had not moved")
	}
	if strings.Contains(markdown, "gained in the room") || !strings.Contains(markdown, "AFTER") {
		t.Fatalf("snapshot markdown = %q, want the transaction's content alone", markdown)
	}
}
<<<<<<< ours
||||||| base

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
	editLiveTree(t, service, artifactID, appendBlocks(t, "Paragraph four of the specification body."))
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatalf("no room of %s is resident, so the browser's delete below would reach none", artifactID)
	}
	_, deletion := peerEdit(t, live, dropBlock(t, "DOOMED"))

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
=======

// If this test fails because it is brittle, delete it.
func TestACaptureNeverReusesARenderingTheForkHasMovedPast(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, strings.Join([]string{
		"Paragraph one of the specification body with enough words to be realistic prose.",
		"Paragraph two of the specification body with enough words to be realistic prose.",
		"DOOMED under the browser's cursor",
	}, "\n\n"))
	editLiveTree(t, service, artifactID, appendBlocks(t, "Paragraph four of the specification body."))
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatalf("no room of %s is resident, so the browser's delete below would reach none", artifactID)
	}
	_, deletion := peerEdit(t, live, dropBlock(t, "DOOMED"))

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
>>>>>>> theirs
