package pmdoc

import (
	"strings"
	"testing"
	"unsafe"
)

func TestCarriedAttributeListsAndMapsCountTowardTheHeap(t *testing.T) {
	t.Parallel()
	listText := strings.Repeat("x", 256)
	mapText := strings.Repeat("y", 512)
	without := attributeTestTextBlock("paragraph", nil, "Same text")
	with := attributeTestTextBlock("paragraph", map[string]any{
		"futureList": []any{[]string{listText}},
		"futureMap":  map[string]any{"description": mapText},
	}, "Same text")
	tree := readAttributeTestTree(t, attributeTestFragment(without, with))
	plain, carried := tree.Children[0].Attrs.HeapBytes(), tree.Children[1].Attrs.HeapBytes()

	// Even before charging the list slots and keys, there are two map headers,
	// two eight-slot groups (each with eight control bytes), and both payloads.
	const mapWithOneGroup = 48 + 8 + 8*int64(unsafe.Sizeof("")+unsafe.Sizeof(any(nil)))
	minimum := 2*mapWithOneGroup + int64(len(listText)+len(mapText))
	if delta := carried - plain; delta < minimum {
		t.Fatalf("carried attributes added %d heap bytes, want at least %d for two maps and the string payloads", delta, minimum)
	}
}
