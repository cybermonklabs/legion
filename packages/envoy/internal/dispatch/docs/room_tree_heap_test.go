//go:build !race && testhooks

package docs

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func shortParagraphs(blocks, size int) string {
	var text strings.Builder
	for block := range blocks {
		line := fmt.Sprintf("Entry %05d says what is done here", block)
		text.WriteString(line + strings.Repeat(" and on", size)[:size-2-len(line)] + "\n\n")
	}
	return text.String()
}

func tablesOfSentences() string {
	var text strings.Builder
	for table := range 20 {
		fmt.Fprintf(&text, "## Table %d\n\n| A | B | C | D |\n| --- | --- | --- | --- |\n", table)
		for row := range 114 {
			fmt.Fprintf(&text, "| Entry %05d says what is done here | it waits | a person reads it | and answers it |\n", table*1_000+row)
		}
		text.WriteString("\n")
	}
	return text.String()
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy(t *testing.T) {
	const atMost = 1.25
	for _, document := range []struct {
		name, markdown, phrase string
	}{
		{"1 MiB of prose", proseMarkdown(t, 1<<20), "Paragraph 1 holds"},
		{"100 KiB of prose", proseMarkdown(t, 100<<10), "Paragraph 1 holds"},
		{"1 MB in paragraphs of 550 bytes", shortParagraphs(1_750, 550), "Entry 00001 says"},
		{"9,200 cells of tables", tablesOfSentences(), "Entry 00001 says"},
		{"11,000 short paragraphs", shortParagraphs(11_000, 52), "Entry 00001 says"},
	} {
		t.Run(document.name, func(t *testing.T) {
			measured := pmdoc.MeasureDocument(document.markdown)
			t.Logf("TREE|%s|%d bytes|%d elements", document.name, measured.Bytes, measured.Elements)
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.checkKeptTree = nil
			holdRoomsResident(t, service)
			ids := createDocuments(t, database, 2)
			openAndCloseFirstDocument(t, service, server.URL, ids[0])
			id := ids[1]
			storeRows(t, database, id, markdownRows(t, document.markdown))

			closed := heldHeap(service)
			openQuietPage(t, server.URL, id)
			waitForLandedAppends(t, service, id)
			live := service.srv.GetDoc(id)
			rendering := service.renderingOf(live)
			withTree := heldHeap(service) - closed
			weighed := rendering.tree.weight
			if weighed == 0 {
				t.Fatal("the open document keeps no tree")
			}
			forget := func() { live.View(func(*crdt.ApplyView) { rendering.forgetBlocks() }) }
			forget()
			read := heldHeap(service) - closed
			if held := withTree - read; held > weighed {
				t.Errorf("the kept tree holds %d bytes of heap and weighs %d, want at least what it holds", held, weighed)
			}
			alone := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(alone, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				t.Fatalf("decode the document: %v", err)
			}
			decoded := heldHeap(service) - closed - read
			runtime.KeepAlive(alone)
			alone = nil
			rendering.keepTree(live)
			check := func(when string) {
				t.Helper()
				held := heldHeap(service) - closed
				charge := chargeOf(service, id)
				forget()
				without := heldHeap(service) - closed
				rendering.keepTree(live)
				ratio := float64(held) / float64(without)
				t.Logf("TREE|%s|%s|%d bytes of heap|%d without its tree|ratio %.3f|against the room only read: %.3f with its tree, %.3f without|charged %d",
					document.name, when, held, without, ratio, float64(held)/float64(read), float64(without)/float64(read), charge)
				if ratio > atMost {
					t.Errorf("%s, the open document holds %d bytes of heap, %.3f times the %d that it holds without its tree, want at most %.2f", when, held, ratio, without, atMost)
				}
			}
			t.Logf("TREE|%s|loaded with its tree %d|without %d|ratio %.3f|against one decoded document of %d: %.3f with its tree, %.3f without|the tree weighs %d",
				document.name, withTree, read, float64(withTree)/float64(read), decoded, float64(withTree)/float64(decoded), float64(read)/float64(decoded), weighed)
			check("after its load")
			edit := func(from, to string) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				loaded, err := loadEdit(ctx, service, id)
				if err != nil {
					t.Fatalf("load an edit: %v", err)
				}
				if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
					if _, err := service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: from, With: to}}, preloadedAgent, nil); err != nil {
						return err
					}
					_, err := service.SnapshotVersion(joined, id, preloadedAgent)
					return err
				}); err != nil {
					t.Fatalf("edit: %v", err)
				}
				waitForLandedAppends(t, service, id)
			}
			edit(document.phrase, document.phrase+" now")
			check("after an agent's edit")
			edit(document.phrase+" now", document.phrase)
			check("after a second edit")
			writeAsPage(t, service, server.URL, id, func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 1, 1_000) })
			check("after a page's edit")
			edit(document.phrase, document.phrase+" now")
			check("after a page's and an agent's edit")
			if _, err := service.Blocks(t.Context(), id); err != nil {
				t.Fatalf("read the blocks: %v", err)
			}
			check("after a read of its blocks")
			if problem := roomTreeProblem(live, rendering); problem != "" {
				t.Error(problem)
			}
		})
	}
}
