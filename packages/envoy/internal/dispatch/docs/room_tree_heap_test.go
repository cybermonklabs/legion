//go:build !race && testhooks

package docs

import (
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

// TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy holds an open document of 1 MiB to 1.25 times the
// heap of one decoded document while it is only read, and to 1.25 times that while it is edited and its
// blocks are read. Two documents have a wider limit: beside one of 100 KiB, what the process keeps of
// each write counts, and a paragraph of a few words weighs little beside its node and its token.
//
//nolint:paralleltest // it reads the heap of the whole process.
func TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy(t *testing.T) {
	for _, document := range []struct {
		name, markdown, phrase string
		atMost                 float64
	}{
		{"1 MiB of prose", proseMarkdown(t, 1<<20), "Paragraph 1 holds", 1.25},
		{"100 KiB of prose", proseMarkdown(t, 100<<10), "Paragraph 1 holds", 1.35},
		{"9,200 cells of tables", tablesOfSentences(), "Entry 00001 says", 1.25},
		{"11,000 short paragraphs", shortParagraphs(11_000, 52), "Entry 00001 says", 1.35},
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
			read := heldHeap(service) - closed
			alone := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(alone, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				t.Fatalf("decode the document: %v", err)
			}
			decoded := heldHeap(service) - closed - read
			runtime.KeepAlive(alone)
			alone = nil
			t.Logf("TREE|%s|only read|%d bytes of heap|%.3f of one decoded document of %d|charged %d", document.name, read, float64(read)/float64(decoded), decoded, chargeOf(service, id))
			if float64(read) > 1.25*float64(decoded) {
				t.Errorf("the open document that is only read holds %d bytes of heap, %.3f times the %d of one decoded document, want at most 1.25", read, float64(read)/float64(decoded), decoded)
			}
			check := func(when string) {
				t.Helper()
				held := heldHeap(service) - closed
				ratio, charge := float64(held)/float64(read), chargeOf(service, id)
				t.Logf("TREE|%s|%s|%d bytes of heap|%.3f of the room only read|its tree weighs %d|charged %d", document.name, when, held, ratio, rendering.tree.weight, charge)
				if ratio > document.atMost {
					t.Errorf("%s, the open document holds %d bytes of heap, %.3f times the %d of the same document only read, want at most %.2f", when, held, ratio, read, document.atMost)
				}
				if held > charge {
					t.Errorf("%s, the open document holds %d bytes of heap and is charged %d", when, held, charge)
				}
			}
			readBlocks := func() {
				t.Helper()
				if _, err := service.Blocks(t.Context(), id); err != nil {
					t.Fatalf("read the blocks: %v", err)
				}
			}
			typeAsPage := func() {
				writeAsPage(t, service, server.URL, id, func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 1, 1_000) })
			}
			edit := func(from, to string) {
				t.Helper()
				editAndVersion(t, service, id, model.EditOp{Op: "replace", Find: from, With: to})
			}
			readBlocks()
			check("after a read of its blocks")
			typeAsPage()
			check("after a page's edit")
			readBlocks()
			check("after a page's edit and a read of its blocks")
			edit(document.phrase, document.phrase+" now")
			check("after an agent's edit")
			if rendering.tree.weight == 0 {
				t.Error("the document that an agent edited keeps no tree")
			}
			readBlocks()
			check("after an agent's edit and a read of its blocks")
			edit(document.phrase+" now", document.phrase)
			typeAsPage()
			check("after a second agent's and a page's edit")
			readBlocks()
			check("after a second agent's and a page's edit, and a read of its blocks")
			service.closeIdleRooms(service.roomIdleClock.Now().Add(keptTreeAfterUse))
			readBlocks()
			check("after a read of its blocks with the tree gone")
			if problem := roomTreeProblem(live, rendering); problem != "" {
				t.Error(problem)
			}
		})
	}
}
