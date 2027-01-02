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
		{"19,200 short paragraphs", shortParagraphs(19_200, 52), "Entry 00001 says"},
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
			live.View(func(*crdt.ApplyView) {
				for index := range rendering.blocks {
					rendering.forgetTree(&rendering.blocks[index])
				}
			})
			read := heldHeap(service) - closed
			if held := withTree - read; held > weighed {
				t.Errorf("the kept tree holds %d bytes of heap and weighs %d, want at least what it holds", held, weighed)
			}
			alone := live.Clone()
			decoded := heldHeap(service) - closed - read
			runtime.KeepAlive(alone)
			alone = nil
			check := func(when string) {
				t.Helper()
				held := heldHeap(service) - closed
				ratio := float64(held) / float64(read)
				t.Logf("TREE|%s|%s|%d bytes of heap|%.3f of the room without its tree|charged %d", document.name, when, held, ratio, chargeOf(service, id))
				if ratio > atMost {
					t.Errorf("%s, the open document holds %d bytes of heap, %.3f times the %d of the room without its tree, want at most %.2f", when, held, ratio, read, atMost)
				}
				if charge := chargeOf(service, id); held > charge {
					t.Errorf("%s, the open document holds %d bytes of heap and is charged %d", when, held, charge)
				}
			}
			t.Logf("TREE|%s|loaded with its tree %d|without %d|ratio %.3f|one decoded document %d, %.3f|the tree weighs %d",
				document.name, withTree, read, float64(withTree)/float64(read), decoded, float64(withTree)/float64(decoded), weighed)
			if ratio := float64(withTree) / float64(decoded); ratio > atMost {
				t.Errorf("the open document holds %d bytes of heap, %.3f times the %d of the decoded document alone, want at most %.2f", withTree, ratio, decoded, atMost)
			}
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
