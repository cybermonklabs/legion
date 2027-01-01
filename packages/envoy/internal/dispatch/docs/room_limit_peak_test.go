//go:build !race && testhooks

package docs

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	peakPodMemory    = 24 << 30
	peakStoredBytes  = 36 << 20
	peakDocuments    = 40
	peaksAtOneTime   = 3
	peakShareSetting = "DISPATCH_TEST_PEAK_SHARE"
	peakShareOfCI    = 16
)

var threePeaks = []struct{ stored, documents int }{
	{13_600_000, 4},
	{8_000_000, 3},
	{4_000_000, 4},
	{200_000, 109},
}

func peakShare(t *testing.T) int {
	t.Helper()
	set := os.Getenv(peakShareSetting)
	if set == "" {
		return peakShareOfCI
	}
	share, err := strconv.Atoi(set)
	if err != nil || share < 1 {
		t.Fatalf("%s=%q: want a whole number of at least 1", peakShareSetting, set)
	}
	return share
}

func proseWords(random *rand.Rand, n int) string {
	words := make([]string, n)
	for index := range words {
		letters := make([]byte, 2+random.IntN(8))
		for at := range letters {
			letters[at] = byte('a' + random.IntN(26))
		}
		words[index] = string(letters)
	}
	return strings.Join(words, " ")
}

func documentTexts(doc *crdt.Doc) []*crdt.YXmlText {
	var texts []*crdt.YXmlText
	parents := []*crdt.YXmlFragment{doc.GetXmlFragment(fragmentName)}
	for len(parents) > 0 {
		parent := parents[len(parents)-1]
		parents = parents[:len(parents)-1]
		for _, child := range parent.Children() {
			switch child := child.(type) {
			case *crdt.YXmlElement:
				parents = append(parents, &child.YXmlFragment)
			case *crdt.YXmlText:
				texts = append(texts, child)
			}
		}
	}
	return texts
}

func editWords(txn *crdt.Transaction, random *rand.Rand, texts []*crdt.YXmlText, edits int) {
	for range edits {
		text := texts[random.IntN(len(texts))]
		length := text.Len()
		if random.IntN(4) == 0 || length < 30 {
			if length > 0 {
				text.Delete(txn, 0, length)
			}
			text.Insert(txn, 0, proseWords(random, 40), nil)
			continue
		}
		at := random.IntN(length - 12)
		text.Delete(txn, at, 3+random.IntN(8))
		text.Insert(txn, at, proseWords(random, 2), nil)
	}
}

func editedHistory(t *testing.T, stored int) []byte {
	t.Helper()
	const sessionEdits = 1000
	random := rand.New(rand.NewPCG(7, 11))
	var markdown strings.Builder
	for paragraph := range max(4, min(1500, stored/4_000)) {
		if paragraph%12 == 0 {
			fmt.Fprintf(&markdown, "## %s\n\n", proseWords(random, 5))
		}
		fmt.Fprintf(&markdown, "%s with **%s**.\n\n", proseWords(random, 40), proseWords(random, 2))
	}
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, markdownRows(t, markdown.String())[0]); err != nil {
		t.Fatalf("open the first text: %v", err)
	}
	for written := 0; ; {
		session := doc.Clone(crdt.WithClientID(crdt.ClientID(random.Uint32())))
		texts := documentTexts(session)
		update := docspeer.Transact(session, func(txn *crdt.Transaction) { editWords(txn, random, texts, sessionEdits) })
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("take a session's edits: %v", err)
		}
		if written += len(update); written < stored {
			continue
		}
		if state := crdt.EncodeStateAsUpdateV1(doc, nil); len(state) >= stored {
			if err := decodeStoredState(newDocumentCopy(), state); err != nil {
				t.Fatalf("a history of %d bytes in %d pieces does not load: %v", len(state), doc.StructCount(), err)
			}
			return state
		}
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheOpenDocumentsOfThreePeaksFitTheLimit(t *testing.T) {
	share := peakShare(t)
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	lowerLimit(service, roomLimitFor(peakPodMemory)/int64(share))
	limit := service.roomSlots.limit

	documents := createDocuments(t, service.store, 1+peaksAtOneTime*peakDocuments)
	openAndCloseFirstDocument(t, service, server.URL, documents[0])
	documents = documents[1:]
	var stored, beforeLoad int64
	rest := documents
	for _, kind := range threePeaks {
		history := editedHistory(t, kind.stored/share)
		for _, id := range rest[:kind.documents] {
			stored += storeRows(t, service.store, id, [][]byte{history})
			beforeLoad += storedLogOf(t, service, id).charge()
		}
		rest = rest[kind.documents:]
	}
	if least := int64(peaksAtOneTime * peakStoredBytes / share); stored < least || len(rest) != 0 {
		t.Fatalf("the documents store %d bytes and %d hold no history, want the %d bytes of three peaks in all of them", stored, len(rest), least)
	}
	if beforeLoad <= limit {
		t.Fatalf("the documents are charged %d before their loads, within the limit of %d, so the charge after a load tests nothing", beforeLoad, limit)
	}

	before := heldHeap(service)
	started := time.Now()
	pages := make([]<-chan openedSocket, 0, len(documents))
	for _, id := range documents {
		pages = append(pages, dialSocketAsync(t, server.URL, id))
	}
	for at, page := range pages {
		if closed := pageOutcome(t, "a page of the peak to open", page); closed != 0 {
			t.Errorf("the page of document %d closed with %d, want it open", at, closed)
		}
	}
	opened := time.Since(started)
	held, figures := heldHeap(service)-before, service.RoomFigures()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("PEAKS|share %d|documents %d|stored %d|before the loads %d|charged %d|limit %d|heap %d|from the system %d|open in %v|refused %d|closed for the limit %d",
		share, len(documents), stored, beforeLoad, figures.ChargedBytes, limit, held, memory.Sys, opened, figures.RefusedPages, figures.LimitCloses)
	if open := len(openDocuments(service)); open != len(documents) || figures.RefusedPages != 0 || figures.LimitCloses != 0 {
		t.Errorf("%d of %d documents are open, after %d refused pages and %d closes for the limit, want all of them open and none refused or closed",
			open, len(documents), figures.RefusedPages, figures.LimitCloses)
	}
	if held > figures.ChargedBytes || figures.ChargedBytes > limit {
		t.Errorf("the open documents hold %d and are charged %d, want no more than the charge, within the limit of %d", held, figures.ChargedBytes, limit)
	}
}
