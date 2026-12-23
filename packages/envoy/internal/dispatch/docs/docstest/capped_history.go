package docstest

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// CapHistoryClient is the one client that writes HistoryBelowDecodeCap's history, and the client a
// rebuild of that history retires.
const CapHistoryClient = 7

// HistoryBelowDecodeCap is the history whole versions leave a document, as uploads write them,
// until one more version would pass capItems, the items ygo decodes in one update (docs'
// MaxUpdateItems). Each version is lead, then 4,096 paragraphs of one letter, parsed over the tree
// before it so lead's paragraphs keep their block ids (pmdoc.ParseForWrite) and written into the
// same document (pmdoc.Update); the live state keeps every item the versions before it deleted. It
// is one update of CapHistoryClient, as compaction folds such rows. Every version adds the same
// items, so the versions that fit are counted from the first two, and the margin left under the
// cap is room for a comment's mark and margin record but less than one more version.
//
// A version after the first is written as two updates, lead alone and then lead with its
// paragraphs, because pmdoc.Update compares each old child with each new one, and 4,096 children
// on each side make that comparison most of the time a history of a million items takes to build.
func HistoryBelowDecodeCap(t testing.TB, lead string, capItems uint64) []byte {
	t.Helper()
	const margin = 64
	writer := crdt.New(crdt.WithClientID(CapHistoryClient))
	fragment := writer.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	update := func(index int, markdown string) {
		t.Helper()
		next, err := pmdoc.ParseForWrite(markdown, tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	write := func(index int) {
		t.Helper()
		if index > 0 {
			update(index, lead)
		}
		update(index, lead+"\n\n"+strings.Repeat(string('a'+rune(index%26))+"\n\n", 4096))
	}
	write(0)
	first := updateItems(t, crdt.EncodeStateAsUpdateV1(writer, nil))
	write(1)
	added := updateItems(t, crdt.EncodeStateAsUpdateV1(writer, nil)) - first
	versions := 1 + int((capItems-margin-first)/added)
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count := updateItems(t, stored); count > capItems-margin || count+added <= capItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within one version of %d items", versions, count, added, capItems-margin)
	}
	return stored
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
