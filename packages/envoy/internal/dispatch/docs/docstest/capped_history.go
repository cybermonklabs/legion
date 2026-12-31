package docstest

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const CapHistoryClient = 7

func HistoryBelowDecodeCap(t testing.TB, lead string, capItems uint64) []byte {
	t.Helper()
	const margin = 64
	writer := crdt.New(crdt.WithClientID(CapHistoryClient))
	fragment := writer.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	update := func(index int, markdown string) {
		t.Helper()
		next, _, _, err := pmdoc.ParseWritten(markdown, tree)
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
