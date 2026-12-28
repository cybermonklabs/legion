package docstest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const CapHistoryClient = 7

// capHistoryParagraphs is the count of one-letter paragraphs each version rewrites.
const capHistoryParagraphs = 4096

// HistoryBelowDecodeCap stores, as client CapHistoryClient, versions of lead followed by
// capHistoryParagraphs one-letter paragraphs, each version with the next letter, until the history
// is within one version of capItems less a margin of 64 items.
//
// The first two versions are written by pmdoc.Update. The others are written by the edits
// pmdoc.Update makes for them, without its parse and its tree comparison: in each paragraph, from
// the first to the last, a new random block ID (pmdoc.ParseForWrite gives each changed paragraph
// one), then the one character deleted and the next letter inserted at index 0 (updateElement,
// updateChildren and updateYText). TestHistoryBelowDecodeCapStoresWhatPmdocUpdateWrites holds the
// two ways to the same bytes when both draw the same block IDs.
func HistoryBelowDecodeCap(t testing.TB, lead string, capItems uint64) []byte {
	t.Helper()
	return historyBelowDecodeCap(t, lead, capItems, editLetters, uuid.NewString)
}

// laterVersions answers the writer of each version of a capped history after its first two; mint
// answers each new block ID that pmdoc.ParseForWrite would.
type laterVersions func(t testing.TB, writer *crdt.Doc, fragment *crdt.YXmlFragment, write func(int), mint func() string) func(index int)

func historyBelowDecodeCap(t testing.TB, lead string, capItems uint64, later laterVersions, mint func() string) []byte {
	t.Helper()
	const margin = 64
	writer := crdt.New(crdt.WithClientID(CapHistoryClient))
	fragment := writer.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		markdown := lead + "\n\n" + strings.Repeat(capHistoryLetter(index)+"\n\n", capHistoryParagraphs)
		next, err := pmdoc.ParseForWrite(markdown, tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	write(0)
	first := updateItems(t, crdt.EncodeStateAsUpdateV1(writer, nil))
	write(1)
	added := updateItems(t, crdt.EncodeStateAsUpdateV1(writer, nil)) - first
	versions := 1 + int((capItems-margin-first)/added)
	next := later(t, writer, fragment, write, mint)
	for index := 2; index < versions; index++ {
		next(index)
	}
	if _, err := paddingParagraphs(fragment, capHistoryLetter(versions-1)); err != nil {
		t.Fatalf("after %d versions: %v", versions, err)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count := updateItems(t, stored); count > capItems-margin || count+added <= capItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within one version of %d items", versions, count, added, capItems-margin)
	}
	return stored
}

func capHistoryLetter(index int) string {
	return string('a' + rune(index%26))
}

// writeEachVersion writes every version through pmdoc.Update.
func writeEachVersion(_ testing.TB, _ *crdt.Doc, _ *crdt.YXmlFragment, write func(int), _ func() string) func(int) {
	return write
}

// editLetters writes each version as pmdoc.Update would. It finds the padding paragraphs once,
// after the second version, since each version edits the same paragraphs in place, and fails
// unless each holds the second version's letter alone.
func editLetters(t testing.TB, writer *crdt.Doc, fragment *crdt.YXmlFragment, _ func(int), mint func() string) func(int) {
	t.Helper()
	padding, err := paddingParagraphs(fragment, capHistoryLetter(1))
	if err != nil {
		t.Fatalf("after version 2: %v", err)
	}
	return func(index int) {
		t.Helper()
		letter := capHistoryLetter(index)
		if err := writer.TransactE(func(txn *crdt.Transaction) error {
			for _, paragraph := range padding {
				paragraph.element.SetAttributeValue(txn, pmdoc.BlockIDAttr, mint())
				paragraph.text.Delete(txn, 0, 1)
				paragraph.text.Insert(txn, 0, letter, nil)
			}
			return nil
		}); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
	}
}

type paddingParagraph struct {
	element *crdt.YXmlElement
	text    *crdt.YXmlText
}

func paddingParagraphs(fragment *crdt.YXmlFragment, letter string) ([]paddingParagraph, error) {
	children := fragment.Children()
	if len(children) < capHistoryParagraphs {
		return nil, fmt.Errorf("the document holds %d blocks, fewer than its %d padding paragraphs", len(children), capHistoryParagraphs)
	}
	padding := make([]paddingParagraph, 0, capHistoryParagraphs)
	for at, child := range children[len(children)-capHistoryParagraphs:] {
		element, ok := child.(*crdt.YXmlElement)
		if !ok || element.NodeName != "paragraph" {
			return nil, fmt.Errorf("padding block %d is %T, not a paragraph", at, child)
		}
		inside := element.Children()
		if len(inside) != 1 {
			return nil, fmt.Errorf("padding paragraph %d holds %d children, want one text", at, len(inside))
		}
		text, ok := inside[0].(*crdt.YXmlText)
		if !ok || text.ToString() != letter {
			return nil, fmt.Errorf("padding paragraph %d holds %T, want the text %q", at, inside[0], letter)
		}
		padding = append(padding, paddingParagraph{element: element, text: text})
	}
	return padding, nil
}

func updateItems(t testing.TB, update []byte) uint64 {
	t.Helper()
	decoder := encoding.NewDecoder(update)
	if clients, err := decoder.ReadVarUint(); err != nil || clients != 1 {
		t.Fatalf("the history names %d clients (%v), want one", clients, err)
	}
	items, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read the history's item count: %v", err)
	}
	return items
}
