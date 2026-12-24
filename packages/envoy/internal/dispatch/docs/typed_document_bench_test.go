package docs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// typedDocumentCorpusFile is pmdoc's corpus document holding the most typed blocks: 32 callouts
// nested in one another, between a paragraph before and one after (2,448 bytes).
const typedDocumentCorpusFile = "typed-blocks-nested-32-deep.md"

// typedDocumentIDs matches the block ids the corpus document gives its callouts.
var typedDocumentIDs = regexp.MustCompile(`\{#n(\d+) `)

// typedDocumentMarkdown is copies copies of typedDocumentCorpusFile, each callout's id made its
// copy's own, followed by padding plain paragraphs and keystrokeFixtureFootnote, which the
// keystroke room's targets read (openKeystrokeFixtureRoom).
func typedDocumentMarkdown(tb testing.TB, copies, padding int) string {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "corpus", typedDocumentCorpusFile))
	if err != nil {
		tb.Fatalf("read the corpus document: %v", err)
	}
	var b strings.Builder
	for copy := range copies {
		b.WriteString(typedDocumentIDs.ReplaceAllString(string(raw), fmt.Sprintf("{#c%d-n$1 ", copy)))
		b.WriteString("\n")
	}
	for paragraph := range padding {
		fmt.Fprintf(&b, "Padding paragraph %d stands beside the typed blocks.\n\n", paragraph)
	}
	b.WriteString(keystrokeFixtureFootnote)
	return b.String()
}

// typedDocumentState is markdown's tree and its live state (encodeDocumentTree).
func typedDocumentState(tb testing.TB, markdown string) (*pmdoc.Node, []byte) {
	tb.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		tb.Fatal(err)
	}
	state, err := encodeDocumentTree(tree)
	if err != nil {
		tb.Fatal(err)
	}
	return tree, state
}

// BenchmarkTypedDocumentRoomLoad measures a room's load of a document of typed blocks and its
// first rendering: the persistence adapter's LoadDoc, the decode into a fresh document
// (bootstrapLoadedState), the tree read and the rendering with its layout the room keeps
// (layoutRenderingOf), on copies copies of pmdoc's corpus document holding the most typed blocks
func BenchmarkTypedDocumentRoomLoad(b *testing.B) {
	for _, copies := range []int{1, 40} {
		b.Run(fmt.Sprintf("copies=%d", copies), func(b *testing.B) {
			markdown := typedDocumentMarkdown(b, copies, 0)
			database := storetest.Open(b)
			ctx := context.Background()
			artifactID := createIssueDocument(b, database, 1, markdown)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing.
			if _, err := NewPgVersioned(database).AppendUpdateTx(withUnowedAppend(ctx), tx, artifactID, mustState(b, markdown), true); err != nil {
				b.Fatalf("store the document's state: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				b.Fatal(err)
			}
			service := New(testServiceDeps(database))
			testcleanup.Add(b, func() {
				if err := docstest.Shutdown(b, context.Background(), service); err != nil {
					b.Errorf("shut the document service down: %v", err)
				}
			})
			adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := adapter.LoadDoc(artifactID); err != nil {
					b.Fatal(err)
				}
				loaded := service.takeLoadedState(artifactID)
				doc := newDocumentCopy()
				if err := service.bootstrapLoadedState(artifactID, doc, loaded); err != nil {
					b.Fatal(err)
				}
				tree, err := treeOf(doc)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := layoutRenderingOf(tree); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// mustState is markdown's live state.
func mustState(tb testing.TB, markdown string) []byte {
	tb.Helper()
	_, state := typedDocumentState(tb, markdown)
	return state
}

// BenchmarkTypedDocumentKeystroke is BenchmarkKeystrokeOnTheFixtureBesideReads on 40 copies of
// pmdoc's corpus document holding the most typed blocks (typedDocumentCorpusFile, 1,280 typed
// blocks) followed by the padding paragraphs and footnote the room's targets read: a keystroke in
// the paragraph the innermost callout of the middle copy holds (inside), whose top-level block a
// splice renders whole with its 32 typed blocks, and one at the end of a padding paragraph
// (beside), which keeps every typed block, each 120 edits 20 ms apart while a reader reads the room
// through Service.Text back to back.
func BenchmarkTypedDocumentKeystroke(b *testing.B) {
	markdown := typedDocumentMarkdown(b, 40, keystrokeFixtureEdits*2)
	state := mustState(b, markdown)
	database := storetest.Open(b)
	read := func(service *Service, artifactID string) error {
		_, err := service.Text(context.Background(), artifactID)
		return err
	}
	for number, row := range []string{"inside", "beside"} {
		b.Run(row, func(b *testing.B) {
			room := openKeystrokeFixtureRoom(b, database, number+1, markdown, state)
			if err := read(room.service, room.artifactID); err != nil {
				b.Fatalf("the first read of the room: %v", err)
			}
			text := room.targets.paragraphs[len(room.targets.paragraphs)/2].text
			if row == "inside" {
				// Copy c's callout is top-level block 3c+1: its opening paragraph, the callout,
				// and its closing paragraph.
				text = innermostTypedText(b, room.writer.Doc, 3*20+1)
			}
			for b.Loop() {
				latencies := room.edit(b, func(int) func(*crdt.Transaction) {
					return func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "y", nil) }
				}, func() error { return read(room.service, room.artifactID) })
				reportLatencyPercentiles(b, latencies)
			}
		})
	}
}

// innermostTypedText is the text that opens the paragraph the innermost callout of top-level block
// index holds in doc, a browser's copy of the typed document.
func innermostTypedText(b *testing.B, doc *crdt.Doc, index int) *crdt.YXmlText {
	b.Helper()
	var text *crdt.YXmlText
	doc.Transact(func(*crdt.Transaction) {
		var element *crdt.YXmlElement
		doc.GetXmlFragment(fragmentName).EachChild(func(at int, child crdt.XMLNode) bool {
			if at == index {
				element, _ = child.(*crdt.YXmlElement)
			}
			return at < index
		})
		for element != nil {
			var inner *crdt.YXmlElement
			element.EachChild(func(_ int, child crdt.XMLNode) bool {
				candidate, ok := child.(*crdt.YXmlElement)
				switch {
				case !ok:
					return true
				case candidate.NodeName == "paragraph":
					text = keystrokeOpeningText(candidate)
					return true
				default:
					inner = candidate
					return true
				}
			})
			element = inner
		}
	})
	if text == nil {
		b.Fatalf("top-level block %d holds no paragraph in a callout", index)
	}
	return text
}
