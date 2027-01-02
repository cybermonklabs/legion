//go:build !race && testhooks

package docs

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldHeap(service *Service) int64 {
	closeIdleConnections(service.store)
	held := int64(math.MaxInt64)
	for range 3 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		held = min(held, int64(stats.HeapAlloc))
	}
	return held
}

func pasteParagraph(txn *crdt.Transaction, text string) *crdt.YXmlText {
	run := crdt.NewYXmlText()
	paragraph := crdt.NewYXmlElement("paragraph")
	txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, text, nil)
	return run
}

func alternateRows(writers, n int) [][]byte { return deletedRows(writers, n, 2) }

func deletedRows(writers, n, every int) [][]byte {
	rows := make([][]byte, 0, 2*writers)
	for range writers {
		doc := crdt.New()
		insert := docspeer.Transact(doc, func(txn *crdt.Transaction) { pasteParagraph(txn, strings.Repeat("ab", n/2)) })
		deletes := binary.AppendUvarint([]byte{0, 1}, uint64(doc.ClientID()))
		deletes = binary.AppendUvarint(deletes, uint64(n/every))
		for at := every - 1; at < n; at += every {
			deletes = append(binary.AppendUvarint(deletes, uint64(2+at)), 1)
		}
		rows = append(rows, insert, deletes)
	}
	return rows
}

func cutList(n, at int) [][]byte {
	doc := crdt.New()
	list := doc.GetArray(marksMapName)
	insert := docspeer.Transact(doc, func(txn *crdt.Transaction) { list.Insert(txn, 0, make([]any, n)) })
	return [][]byte{insert, docspeer.Transact(doc, func(txn *crdt.Transaction) { list.Delete(txn, at, 1) })}
}

func deletionsAlone(n int) []byte {
	deletes := binary.AppendUvarint([]byte{0}, uint64(n))
	for client := range n {
		deletes = append(binary.AppendUvarint(deletes, uint64(1<<30+client)), 1, 0, 1)
	}
	return deletes
}

func mergedRow(t *testing.T, rows [][]byte) [][]byte {
	t.Helper()
	merged, err := mergeUpdates(rows)
	if err != nil {
		t.Fatalf("merge the rows of a document: %v", err)
	}
	return [][]byte{merged}
}

func interleavedRow(t *testing.T, n int) [][]byte {
	t.Helper()
	first := crdt.New()
	rows := [][]byte{docspeer.Transact(first, func(txn *crdt.Transaction) { pasteParagraph(txn, strings.Repeat("a", n)) })}
	second := first.Clone(crdt.WithClientID(first.ClientID() + 1))
	run := documentTexts(second)[0]
	rows = append(rows, docspeer.Transact(second, func(txn *crdt.Transaction) {
		for index := n - 1; index > 0; index-- {
			run.Insert(txn, index, "b", nil)
		}
	}))
	return mergedRow(t, rows)
}

func elementsRow(elements int, write func(txn *crdt.Transaction, paragraph *crdt.YXmlElement, index int)) [][]byte {
	return [][]byte{docspeer.Transact(crdt.New(), func(txn *crdt.Transaction) {
		for index := range elements {
			paragraph := crdt.NewYXmlElement("paragraph")
			txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
			write(txn, paragraph, index)
		}
	})}
}

func attributeRow(elements int, value func(int) any) [][]byte {
	return elementsRow(elements, func(txn *crdt.Transaction, paragraph *crdt.YXmlElement, index int) {
		paragraph.SetAttributeValue(txn, "blockId", value(index))
	})
}

func paragraphOfAWord(txn *crdt.Transaction, paragraph *crdt.YXmlElement, index int) {
	paragraph.SetAttributeValue(txn, "blockId", fmt.Sprintf("block-%08d", index))
	run := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, "A short line of prose.", nil)
}

func smallObjects(int) any {
	objects := make([]any, 1_000)
	for index := range objects {
		objects[index] = map[string]any{"a": nil}
	}
	return objects
}

func openQuietPage(t *testing.T, serverURL, id string) *gws.Conn {
	t.Helper()
	page := admitSocket(t, serverURL, id, "a page on the document")
	go func() {
		for {
			if _, _, err := page.NextReader(); err != nil {
				return
			}
		}
	}()
	return page
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestDocumentsThatOpenTogetherStayWithinTheLimit(t *testing.T) {
	const pages, fit = 6, 2
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := headingDocuments(t, service, 4096, pages, fit)
	reserved := make(chan struct {
		id     string
		charge int64
	}, pages)
	service.afterSocketIssueRead = func(room string) {
		reserved <- struct {
			id     string
			charge int64
		}{room, chargeOf(service, room)}
	}
	before := heldHeap(service)

	dials := make([]<-chan openedSocket, 0, pages)
	for _, id := range ids {
		dials = append(dials, dialSocketAsync(t, server.URL, id))
	}
	open := 0
	for _, dial := range dials {
		page := testwait.Receive(t, "a page's socket to open", dial)
		if page.err != nil {
			t.Fatalf("open a page: %v", page.err)
		}
		testcleanup.Add(t, func() { _ = page.connection.Close() })
		_ = page.connection.SetReadDeadline(socketDeadline(t))
		if _, _, err := page.connection.ReadMessage(); err == nil {
			open++
		}
	}
	if live := len(service.srv.Rooms()); open != fit || live != fit {
		t.Errorf("%d pages opened %d documents at once: %d pages and %d documents are open, want %d", pages, pages, open, live, fit)
	}
	held, charged, limit := heldHeap(service)-before, chargedSum(service), service.roomSlots.limit
	t.Logf("TOGETHER|charged %d|heap %d|limit %d", charged, held, limit)
	if charged > limit || held > charged {
		t.Errorf("the open documents hold %d and are charged %d, want no more than the charge, within the limit of %d", held, charged, limit)
	}
	for range fit {
		before := testwait.Receive(t, "an admitted page's charge before the load", reserved)
		if after := chargeOf(service, before.id); after > before.charge {
			t.Errorf("document %s is charged %d once loaded, above the %d it was charged before the load", before.id, after, before.charge)
		}
	}
}

const processHoldsAtMost = 1 << 20

// A close makes the last page leave, and a last page that leaves settles the document. That settlement
// loads the document again, into a room that these tests keep open for an hour. So the document is
// settled first, in the way that a leaving page does it.
func closeSettledRoom(t *testing.T, service *Service, id string) {
	t.Helper()
	testwait.Until(t, "the document to owe no settlement", func() (string, bool) {
		service.settleLastPeer(context.Background(), id)
		underway := settlementUnderway(service, id)
		return fmt.Sprintf("settlement underway %t", underway), !underway
	})
	closeDocumentRoom(t, service, id)
}

func openAndCloseFirstDocument(t *testing.T, service *Service, serverURL, id string) {
	t.Helper()
	service.srv.OnLastPeer = nil
	before := heldHeap(service)
	openQuietPage(t, serverURL, id)
	writeAsPage(t, service, serverURL, id, func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 1, 1_000) })
	waitForLandedAppends(t, service, id)
	foldAgedRows(t, service, id)
	rereadRooms(t, service)
	closeSettledRoom(t, service, id)
	held := heldHeap(service) - before
	t.Logf("CHARGE|%s|the first document closed|heap %d", t.Name(), held)
	if held > processHoldsAtMost {
		t.Errorf("a process that opened and closed its first document holds %d bytes more than before, want at most %d", held, processHoldsAtMost)
	}
}

func chargeCoversHeap(t *testing.T, service *Service, id, when string, before int64) (charge int64) {
	t.Helper()
	waitForLandedAppends(t, service, id)
	const pagesTakeTheirFrames = 5 * time.Second
	var held int64
	testwait.Holds(pagesTakeTheirFrames, testwait.Poll, func() bool {
		held, charge = heldHeap(service)-before, chargeOf(service, id)
		return held <= charge
	})
	t.Logf("CHARGE|%s|%s|stored %d|heap %d|charged %d", t.Name(), when, storedBytes(t, service, id), held, charge)
	if held > charge {
		t.Errorf("%s, the document holds %d bytes of heap and is charged %d, want at least what it holds", when, held, charge)
	}
	return charge
}

func closedDocumentLeavesNothing(t *testing.T, service *Service, before int64) {
	t.Helper()
	const collectorTakesIt = 5 * time.Second
	var held int64
	testwait.Holds(collectorTakesIt, testwait.Poll, func() bool {
		held = heldHeap(service) - before
		return held <= processHoldsAtMost
	})
	t.Logf("CHARGE|%s|closed|heap %d", t.Name(), held)
	if held > processHoldsAtMost {
		t.Errorf("the closed document leaves %d bytes in the process, want at most %d", held, processHoldsAtMost)
	}
}

type openShape struct {
	name    string
	rows    func(t *testing.T) [][]byte
	clients string
}

func chargeCoversOpenDocuments(t *testing.T, shapes []openShape) {
	t.Helper()
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			ids := createDocuments(t, database, 2)
			openAndCloseFirstDocument(t, service, server.URL, ids[0])
			id := ids[1]
			storeRows(t, database, id, shape.rows(t))
			if shape.clients != "" {
				storeClients(t, database, id, shape.clients, 115_000)
			}
			reserved := storedLogOf(t, service, id).charge()
			firstOpensToSettle := roomCharge(storedBytes(t, service, ids[0]))
			service.roomSlots.limit = 2*reserved + firstOpensToSettle
			before := heldHeap(service)
			openQuietPage(t, server.URL, id)
			loaded := chargeCoversHeap(t, service, id, "after its load", before)
			if held := heldHeap(service) - before; held > reserved {
				t.Errorf("the loaded document holds %d bytes of heap and was charged %d before its load, want at least what it holds", held, reserved)
			}
			editOnServer(t, service, id)
			edited := chargeCoversHeap(t, service, id, "after an edit", before)
			if _, _, err := service.readDocumentMode(context.Background(), id, readRendered); err != nil {
				t.Logf("read the document as an agent does: %v", err)
			}
			if read := chargeCoversHeap(t, service, id, "after an agent's read", before); read-edited > 2*(edited-loaded) {
				editOnServer(t, service, id)
				if charge := chargeCoversHeap(t, service, id, "after an edit that drops the read", before); charge >= read {
					t.Errorf("an edit that drops an agent's read leaves the charge at %d, want less than the %d with the read", charge, read)
				}
			}
			if shape.clients != "" {
				closeSettledRoom(t, service, id)
				closedDocumentLeavesNothing(t, service, before)
			}
		})
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfManyElementsCoversTheirHeap(t *testing.T) {
	chargeCoversOpenDocuments(t, []openShape{
		{"a document at the element bound", func(t *testing.T) [][]byte {
			const weight = 4
			return markdownRows(t, strings.Repeat("# a\n\n", pmdoc.MaxDocumentElements/weight))
		}, ""},
		{"10,000 elements of one attribute each", func(t *testing.T) [][]byte {
			return attributeRow(10_000, func(index int) any { return fmt.Sprint(index) })
		}, ""},
		{"100,000 elements of one attribute each", func(t *testing.T) [][]byte {
			return attributeRow(100_000, func(index int) any { return fmt.Sprint(index) })
		}, ""},
		{"100,000 empty elements", func(t *testing.T) [][]byte {
			return elementsRow(100_000, func(*crdt.Transaction, *crdt.YXmlElement, int) {})
		}, ""},
		{"20,000 short paragraphs", func(t *testing.T) [][]byte { return elementsRow(20_000, paragraphOfAWord) }, ""},
		{"100,000 objects of one name each", func(t *testing.T) [][]byte { return attributeRow(100, smallObjects) }, ""},
	})
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfTextAndItsEditsCoversItsHeap(t *testing.T) {
	chargeCoversOpenDocuments(t, []openShape{
		{"a paragraph of 1 MiB", func(t *testing.T) [][]byte {
			return markdownRows(t, strings.Repeat("words of prose ", pmdoc.MaxDocumentBytes/15))
		}, ""},
		{"500,000 characters, every other one deleted", func(t *testing.T) [][]byte { return alternateRows(1, 500_000) }, ""},
		{"150 writers of 126 characters each, every other one deleted", func(t *testing.T) [][]byte { return alternateRows(150, 126) }, ""},
		{"20,000 writers of 4 characters each, every other one deleted", func(t *testing.T) [][]byte { return mergedRow(t, alternateRows(20_000, 4)) }, ""},
		{"40,000 characters, each one an item of its own", func(t *testing.T) [][]byte { return interleavedRow(t, 20_000) }, ""},
		{"1 MB of edits from many sessions", func(t *testing.T) [][]byte { return [][]byte{editedHistory(t, 1_000_000)} }, ""},
	})
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfManyClientsCoversTheirHeap(t *testing.T) {
	chargeCoversOpenDocuments(t, []openShape{
		{"an empty document", func(t *testing.T) [][]byte { return markdownRows(t, "") }, ""},
		{"an empty document and 100,000 deletions", func(t *testing.T) [][]byte { return append(markdownRows(t, ""), deletionsAlone(100_000)) }, ""},
		{"a document whose history was replaced, with 115,000 earlier clients", func(t *testing.T) [][]byte { return markdownRows(t, "") }, retiredClientRows},
		{"a document that refuses 115,000 clients", func(t *testing.T) [][]byte { return markdownRows(t, "") }, refusedClientRows},
	})
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfAFoldedDocumentCoversItsHeap(t *testing.T) {
	const typed = 6_000
	const foldFreesNothing = 0
	for _, written := range []struct {
		name  string
		write func(t *testing.T, page *docstest.Peer)
		left  int64
	}{
		{"6,000 characters typed one at a time and folded", func(t *testing.T, page *docstest.Peer) { typeCharacters(t, page, typed) }, 2 * typed},
		{"one paste of 1 MB, 60 characters kept", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 1, 1_000_000) }, 1_000},
		{"20 pastes of 400 KB, 60 characters kept of each", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 20, 400_000) }, 10_000},
		{"20 pastes of 400 KB, each in one update with the delete that keeps 60 characters", func(t *testing.T, page *docstest.Peer) { pasteTrimmed(t, page, 20, 400_000) }, 10_000},
		{"200 pastes just past a size class, 60 characters kept of each", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 200, 32<<10+1) }, 50_000},
		{"20,000 emoji, half of each of 2,000 deleted", splitEmoji, foldFreesNothing},
		{"an array of 20,000 values, 500 deleted one by one", thinArray, foldFreesNothing},
		{"a map that names one key 100,000 times", repeatKey, 1_000},
	} {
		t.Run(written.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			ids := createDocuments(t, database, 2)
			openAndCloseFirstDocument(t, service, server.URL, ids[0])
			id := ids[1]
			storeRows(t, database, id, markdownRows(t, ""))
			before := heldHeap(service)
			openQuietPage(t, server.URL, id)
			writeAsPage(t, service, server.URL, id, written.write)
			unfolded := chargeCoversHeap(t, service, id, "written", before)

			foldAgedRows(t, service, id)
			rereadRooms(t, service)
			if stored := storedBytes(t, service, id); written.left != foldFreesNothing && stored > written.left {
				t.Fatalf("the fold left %d bytes of rows, want at most %d, so its charge tests nothing", stored, written.left)
			}
			if folded := chargeCoversHeap(t, service, id, "folded", before); written.left != foldFreesNothing && folded >= unfolded {
				t.Errorf("the fold left the charge at %d of %d, want it lower", folded, unfolded)
			}
			if service.srv.GetDoc(id) == nil {
				t.Error("the document closed, want it open throughout")
			}
		})
	}
}

func rowsOfBlocks(t *testing.T, parts []string) [][]byte {
	t.Helper()
	document := &pmdoc.Node{}
	blocks := 0
	for index, part := range parts {
		tree, err := pmdoc.ParseWithBlockIDs(part, func() string {
			blocks++
			return fmt.Sprintf("%08x-0000-4000-8000-%012x", blocks, blocks)
		})
		if err != nil {
			t.Fatalf("parse part %d of a document: %v", index, err)
		}
		if index == 0 {
			document = tree
			continue
		}
		document.Children = append(document.Children, tree.Children...)
	}
	return [][]byte{docspeer.Transact(crdt.New(), func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, txn.GetXmlFragment(fragmentName), document); err != nil {
			t.Errorf("write a document: %v", err)
		}
	})}
}

func nestedList(random *rand.Rand, items int) string {
	const levels = 10
	var list strings.Builder
	for item := range items {
		fmt.Fprintf(&list, "%s- %s\n", strings.Repeat("  ", item%levels), proseWords(random, 3))
	}
	return list.String()
}

func wordTable(random *rand.Rand, rows int) string {
	var table strings.Builder
	table.WriteString("| one | two | three | four | five |\n| --- | --- | --- | --- | --- |\n")
	for range rows {
		for range 5 {
			fmt.Fprintf(&table, "| %s ", proseWords(random, 3))
		}
		table.WriteString("|\n")
	}
	return table.String()
}

func linkedSection(random *rand.Rand) string {
	link := func() string {
		return fmt.Sprintf("[%s](https://example.com/%s)", proseWords(random, 2), proseWords(random, 1))
	}
	var section strings.Builder
	fmt.Fprintf(&section, "## %s\n\n%s %s and **%s**.\n\n", proseWords(random, 4), proseWords(random, 30), link(), proseWords(random, 2))
	for item := range 20 {
		fmt.Fprintf(&section, "%s- %s %s\n", strings.Repeat("  ", item%10), proseWords(random, 5), link())
	}
	section.WriteString("\n| what | where |\n| --- | --- |\n")
	for range 6 {
		fmt.Fprintf(&section, "| %s | %s |\n", proseWords(random, 3), link())
	}
	return section.String()
}

func withAuthors(t *testing.T, random *rand.Rand, rows [][]byte, authors, edits, comments int) [][]byte {
	t.Helper()
	doc := newDocumentCopy()
	for _, row := range rows {
		if err := crdt.ApplyUpdateV1(doc, row, nil); err != nil {
			t.Fatalf("open the first text: %v", err)
		}
	}
	for author := range authors {
		by := fmt.Sprintf("user:author-%d", author)
		session := doc.Clone(crdt.WithClientID(crdt.ClientID(1_000 + author)))
		texts, margin := documentTexts(session), session.GetMap(marksMapName)
		update := docspeer.Transact(session, func(txn *crdt.Transaction) {
			for edit := range edits {
				text := texts[random.IntN(len(texts))]
				at := random.IntN(text.Len() + 1)
				text.Delete(txn, at, min(random.IntN(8), text.Len()-at))
				text.Insert(txn, at, proseWords(random, 1+random.IntN(5))+" ", crdt.Attributes{"proofAuthored": crdt.Attributes{
					"id": fmt.Sprintf("edit-%d-%d", author, edit), "by": by, "at": int64(1_767_000_000_000),
				}})
			}
			for comment := range comments {
				text, id := texts[random.IntN(len(texts))], fmt.Sprintf("comment-%d-%d", author, comment)
				at := random.IntN(text.Len() + 1)
				text.Format(txn, at, min(30, text.Len()-at), crdt.Attributes{string(MarkComment): crdt.Attributes{"id": id, "by": by}})
				margin.Set(txn, id, map[string]any{"kind": "comment", "by": by, "text": proseWords(random, 25)})
			}
		})
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("take the edits of %s: %v", by, err)
		}
		rows = append(rows, update)
	}
	return rows
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfNestedAndMarkedDocumentsCoversTheirHeap(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 13))
	parts := func(n int, part func() string) []string {
		made := make([]string, n)
		for index := range made {
			made[index] = part()
		}
		return made
	}
	for _, shape := range []struct {
		name string
		rows func(t *testing.T) [][]byte
	}{
		{"a list of 20,000 items, ten levels deep", func(t *testing.T) [][]byte {
			return rowsOfBlocks(t, parts(5, func() string { return nestedList(random, 4_000) }))
		}},
		{"a table of 5,000 cells", func(t *testing.T) [][]byte {
			return rowsOfBlocks(t, []string{wordTable(random, 1_000)})
		}},
		{"lists, tables and links with 16,000 edits and 2,400 comments of 8 authors", func(t *testing.T) [][]byte {
			return withAuthors(t, random, rowsOfBlocks(t, parts(30, func() string { return linkedSection(random) })), 8, 2_000, 300)
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			ids := createDocuments(t, database, 2)
			openAndCloseFirstDocument(t, service, server.URL, ids[0])
			id := ids[1]
			storeRows(t, database, id, shape.rows(t))
			service.roomSlots.limit = 2 * storedLogOf(t, service, id).charge()
			before := heldHeap(service)
			openQuietPage(t, server.URL, id)
			chargeCoversHeap(t, service, id, "after its load", before)
			editOnServer(t, service, id)
			chargeCoversHeap(t, service, id, "after an edit", before)
			if _, _, err := service.readDocumentMode(context.Background(), id, readRendered); err != nil {
				t.Fatalf("read the document as an agent does: %v", err)
			}
			chargeCoversHeap(t, service, id, "after an agent's read", before)
			writeAsPage(t, service, server.URL, id, func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 3, 100_000) })
			chargeCoversHeap(t, service, id, "after a second page's pastes", before)
			foldAgedRows(t, service, id)
			rereadRooms(t, service)
			chargeCoversHeap(t, service, id, "after a fold", before)
		})
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeCoversDeletionsThatSplitALoadedPiece(t *testing.T) {
	for _, test := range []struct {
		name           string
		rows           func() [][]byte
		deletionsFirst bool
	}{
		{"4 texts of 16,000 characters, every other one deleted", func() [][]byte { return deletedRows(4, 16_000, 2) }, false},
		{"a text of 1,000,000 characters, one of each 15,000 deleted", func() [][]byte { return deletedRows(1, 1_000_000, 15_000) }, false},
		{"a text of 100,000 characters that comes after the deletion of every other one", func() [][]byte { return deletedRows(1, 100_000, 2) }, true},
		{"a list of 1,000,000 values, one of them deleted", func() [][]byte { return cutList(1_000_000, 300_000) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			ids := createDocuments(t, database, 2)
			openAndCloseFirstDocument(t, service, server.URL, ids[0])
			id := ids[1]
			var stored, sent [][]byte
			for pair := range slices.Chunk(test.rows(), 2) {
				if test.deletionsFirst {
					slices.Reverse(pair)
				}
				stored, sent = append(stored, pair[0]), append(sent, pair[1])
			}
			storeRows(t, database, id, append(markdownRows(t, ""), mergedRow(t, stored)...))
			before := heldHeap(service)
			openQuietPage(t, server.URL, id)
			writeAsPage(t, service, server.URL, id, func(t *testing.T, page *docstest.Peer) {
				for index, update := range sent {
					if err := crdt.ApplyUpdateV1(page.Doc, update, nil); err != nil {
						t.Fatalf("apply update %d: %v", index, err)
					}
					if err := page.Write(ygsync.EncodeUpdate(update)); err != nil {
						t.Fatalf("send update %d: %v", index, err)
					}
				}
			})
			chargeCoversHeap(t, service, id, "with its deletions", before)
			if _, _, err := service.readDocumentMode(context.Background(), id, readRendered); err != nil {
				t.Fatalf("read the document as an agent does: %v", err)
			}
			chargeCoversHeap(t, service, id, "after an agent's read", before)
			foldAgedRows(t, service, id)
			rereadRooms(t, service)
			chargeCoversHeap(t, service, id, "folded", before)
		})
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeCoversPastesThatArriveInOneRelay(t *testing.T) {
	database := storetest.Open(t)
	here, hereServer := newTestServiceInstance(t, database)
	there, thereServer := newTestServiceInstance(t, database)
	here.srv.RoomIdleTimeout, there.srv.RoomIdleTimeout = time.Hour, time.Hour
	ids := createDocuments(t, database, 3)
	openAndCloseFirstDocument(t, here, hereServer.URL, ids[0])
	openAndCloseFirstDocument(t, there, thereServer.URL, ids[1])
	id := ids[2]
	storeRows(t, database, id, markdownRows(t, ""))
	before := heldHeap(here)
	openQuietPage(t, hereServer.URL, id)
	live := here.srv.GetDoc(id)
	cursor := here.cursorOf(live)
	openQuietPage(t, thereServer.URL, id)
	writeAsPage(t, there, thereServer.URL, id, func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 20, 400_000) })
	waitForLandedAppends(t, there, id)
	written := there.srv.GetDoc(id).StateVector()
	here.Relayed(context.Background(), storedRelay(t, database, id, cursor.historyGeneration(), cursor.heldThrough()))
	if held := live.StateVector(); !maps.Equal(held, written) {
		t.Fatalf("the relay left the document at %v, want %v", held, written)
	}
	foldAgedRows(t, there, id)
	closeSettledRoom(t, there, id)
	rereadRooms(t, here)
	chargeCoversHeap(t, here, id, "folded", before)
	if here.srv.GetDoc(id) != live {
		t.Error("the document closed, want it open throughout")
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestWhatOneKeptDocumentTakes(t *testing.T) {
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	paragraph := strings.TrimSpace(strings.Repeat("A sentence of the prose that agents and people write in a specification here. ", 6)) + "\n\n"
	for _, size := range []int{30 << 10, 100 << 10, 1 << 20} {
		t.Run(fmt.Sprintf("%d KiB", size>>10), func(t *testing.T) {
			database := storetest.Open(t)
			service, _ := newIdleClockService(t, database)
			id := createDocuments(t, database, 1)[0]
			storeRows(t, database, id, markdownRows(t, strings.Repeat(paragraph, size/len(paragraph))))
			before := heldHeap(service)
			openByRead(t, service, id)
			if err := joinedWrite(service, func(ctx context.Context) error {
				ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "An agent's edit."}}
				if _, err := service.ApplyOps(ctx, id, ops, agent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, id, agent)
				return err
			}); err != nil {
				t.Fatalf("edit the document: %v", err)
			}
			settleCurrentGeneration(t, service, id)
			held, charge := heldHeap(service)-before, chargeOf(service, id)
			requireOpen(t, service, id, "after an agent's edit and its save")
			t.Logf("KEPT|%d KiB of text|stored %d|heap %d|charged %d", size>>10, storedBytes(t, service, id), held, charge)
			if held > charge {
				t.Errorf("the document holds %d bytes of heap and is charged %d, want at least what it holds", held, charge)
			}
		})
	}
}

func editOnServer(t *testing.T, service *Service, id string) {
	t.Helper()
	if err := service.srv.Apply(withOwnerVerified(context.Background()), id, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(limitParagraph("x"))
	}); err != nil {
		t.Fatalf("edit the document: %v", err)
	}
}

func typeCharacters(t *testing.T, page *docstest.Peer, n int) {
	t.Helper()
	run := crdt.NewYXmlText()
	if _, err := page.Send(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, run)
	}); err != nil {
		t.Fatalf("open a paragraph: %v", err)
	}
	for index := range n {
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Insert(txn, index, "a", nil) }); err != nil {
			t.Fatalf("type character %d: %v", index, err)
		}
	}
}

const keptOfAPaste = 60

func pasteAndTrim(t *testing.T, page *docstest.Peer, pastes, size int) {
	t.Helper()
	for index := range pastes {
		var run *crdt.YXmlText
		if _, err := page.Send(func(txn *crdt.Transaction) { run = pasteParagraph(txn, strings.Repeat("a", size)) }); err != nil {
			t.Fatalf("paste %d: %v", index, err)
		}
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Delete(txn, keptOfAPaste, size-keptOfAPaste) }); err != nil {
			t.Fatalf("trim paste %d: %v", index, err)
		}
	}
}

func pasteTrimmed(t *testing.T, page *docstest.Peer, pastes, size int) {
	t.Helper()
	for index := range pastes {
		var run *crdt.YXmlText
		paste := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) { run = pasteParagraph(txn, strings.Repeat("a", size)) })
		trim := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) { run.Delete(txn, keptOfAPaste, size-keptOfAPaste) })
		update, err := mergeUpdates([][]byte{paste, trim})
		if err != nil {
			t.Fatalf("merge paste %d with its delete: %v", index, err)
		}
		if err := page.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("send paste %d with its delete: %v", index, err)
		}
	}
}

func splitEmoji(t *testing.T, page *docstest.Peer) {
	t.Helper()
	var run *crdt.YXmlText
	if _, err := page.Send(func(txn *crdt.Transaction) { run = pasteParagraph(txn, strings.Repeat("a\U0001F600", 20_000)) }); err != nil {
		t.Fatalf("paste the emoji: %v", err)
	}
	for index := range 2_000 {
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Delete(txn, 2*index+1, 1) }); err != nil {
			t.Fatalf("delete half of emoji %d: %v", index, err)
		}
	}
}

func thinArray(t *testing.T, page *docstest.Peer) {
	t.Helper()
	array := page.Doc.GetArray(marksMapName)
	if _, err := page.Send(func(txn *crdt.Transaction) { array.Insert(txn, 0, make([]any, 20_000)) }); err != nil {
		t.Fatalf("insert the values: %v", err)
	}
	for index := range 500 {
		if _, err := page.Send(func(txn *crdt.Transaction) { array.Delete(txn, index+1, 1) }); err != nil {
			t.Fatalf("delete value %d: %v", index, err)
		}
	}
}

func repeatKey(t *testing.T, page *docstest.Peer) {
	t.Helper()
	entries := make(map[string]any)
	for index := range 100_000 {
		entries[fmt.Sprintf("key%05d", index)] = nil
	}
	array := page.Doc.GetArray(marksMapName)
	distinct := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) { array.Insert(txn, 0, []any{entries}) })
	repeated := regexp.MustCompile(`key\d{5}`).ReplaceAll(distinct, []byte("same key"))
	if err := page.Write(ygsync.EncodeUpdate(repeated)); err != nil {
		t.Fatalf("send the map: %v", err)
	}
}

func writeAsPage(t *testing.T, service *Service, serverURL, id string, write func(t *testing.T, page *docstest.Peer)) {
	t.Helper()
	page := connectWriter(t, serverURL, id, "alice")
	write(t, page)
	waitForRoomToHold(t, service, id, page.Doc)
	page.Close()
	<-page.Ended
	page.Doc = nil
}
