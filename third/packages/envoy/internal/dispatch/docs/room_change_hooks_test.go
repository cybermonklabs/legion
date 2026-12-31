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

	if err := service.JoinWrite(joinedCtx, artifactID); err != nil {
		t.Fatalf("join the document write: %v", err)
	}
	before, _, err := service.TextWithBlocks(joinedCtx, artifactID)
	if err != nil {
		t.Fatalf("read the document before the edit: %v", err)
	}
	if !strings.Contains(before, "DOOMED") {
		t.Fatalf("the joined read answered %q, want the paragraph before the browser deleted it", before)
	}
	if !started {
		t.Fatal("the joined read never called OnForkPointPositionForTest for the room, so the browser's delete never started")
	}
	if parkErr != nil {
		t.Fatal(parkErr)
	}
	if err := testwait.Receive(t, "the browser's delete to land in the room", deleted); err != nil {
		t.Fatalf("the browser's delete: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op:   "replace",
		Find: "Paragraph one of the specification body",
		With: "EDITED one of the specification body",
	}}, alice, nil); err != nil {
		t.Fatalf("the joined edit: %v", err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || write.rendered == nil {
		t.Fatal("the edit recorded no rendering, so the capture below would render afresh and nothing here is tested")
	}

	base := readForkReads(service)
	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if got := readForkReads(service).minus(base); got != (forkReads{renderingReused: 1}) {
		t.Fatalf("the capture made %+v, want one rendering reused: it read the write's state again, so nothing here is tested", got)
	}
	fresh, err := service.readWriteState(joinedCtx, write)
	if err != nil {
		t.Fatalf("read the write's state: %v", err)
	}
	freshMarkdown, err := renderTree(fresh.Node())
	if err != nil {
		t.Fatalf("render the write's state: %v", err)
	}
	if freshMarkdown != captured.markdown {
		t.Errorf("the capture reused a rendering of %d bytes while the write's state it was taken from now renders %d:\n%s\nwant:\n%s",
			len(captured.markdown), len(freshMarkdown), captured.markdown, freshMarkdown)
	}
	if !strings.Contains(captured.markdown, "DOOMED") || !strings.Contains(captured.markdown, "EDITED one") {
		t.Errorf("the capture's markdown = %q, want the write's own state: its edit, and the paragraph the browser deleted after the fork read", captured.markdown)
	}
}
