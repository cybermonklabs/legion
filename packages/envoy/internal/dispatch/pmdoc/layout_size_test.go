package pmdoc

import (
	"strings"
	"testing"
	"unsafe"
)

func TestLayoutSizeCountsRetainedStructuralPayloads(t *testing.T) {
	t.Parallel()
	base := layoutSize(&Layout{})
	for _, row := range []struct {
		name string
		make func() *Layout
		min  int
	}{
		{"node labels", func() *Layout {
			return &Layout{labels: []blockLabels{{block: 0, labels: []string{strings.Repeat("n", 1000)}}}}
		}, 1000 + int(unsafe.Sizeof(blockLabels{})) + int(unsafe.Sizeof(""))},
		{"source labels", func() *Layout {
			return &Layout{sources: []blockLabels{{block: 0, labels: []string{strings.Repeat("s", 1000)}}}}
		}, 1000 + int(unsafe.Sizeof(blockLabels{})) + int(unsafe.Sizeof(""))},
		{"marked blocks", func() *Layout { return &Layout{marked: make([]int32, 100)} }, 100 * int(unsafe.Sizeof(int32(0)))},
		{"span charges", func() *Layout { return &Layout{charges: make([]blockCharge, 100)} }, 100 * int(unsafe.Sizeof(blockCharge{}))},
		{"reader refused capacity", func() *Layout { return &Layout{readerRefused: make([]int, 0, 100)} }, 100 * int(unsafe.Sizeof(0))},
		{"reader errors capacity", func() *Layout { return &Layout{readerErrors: make([]error, 0, 100)} }, 100 * int(unsafe.Sizeof(error(nil)))},
		{"label escape maps", func() *Layout {
			return &Layout{footnotes: layoutFootnotes{set: footnoteLabelsOf([]string{strings.Repeat("m", 1000)})}}
		}, 2000},
		{"source lookup keys", func() *Layout {
			return &Layout{footnotes: layoutFootnotes{keys: keyFootnoteSources([]string{strings.Repeat("k", 1000)})}}
		}, 2000 + int(unsafe.Sizeof(footnoteKey{}))},
		{"carry census", func() *Layout {
			writing := carryWriting{text: strings.Repeat("w", 1000)}
			unit := &carryUnit{
				nodes: []carryNode{{id: strings.Repeat("i", 1000), held: &carryHeld{parts: []carryAskPart{{text: strings.Repeat("p", 1000)}}}}},
				more:  &carryUnitMore{leading: &writing, record: &carryRecord{leaves: []carryLeaf{{writings: [4]carryWriting{writing}}}}},
			}
			return &Layout{census: &[]blockCarryUnit{{unit: unit}}}
		}, 4000 + int(unsafe.Sizeof(blockCarryUnit{})+unsafe.Sizeof(carryUnit{})+unsafe.Sizeof(carryNode{}))},
	} {
		t.Run(row.name, func(t *testing.T) {
			if held := layoutSize(row.make()) - base; held < row.min {
				t.Errorf("counts %d bytes of retained payload, want at least %d", held, row.min)
			}
		})
	}
	for _, shape := range corpusMarkdown(t) {
		tree, err := Parse(shape.markdown)
		if err != nil {
			t.Fatal(err)
		}
		_, _, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatal(err)
		}
		perBlock := len(layout.ends) * (int(unsafe.Sizeof(uint32(0))) + int(unsafe.Sizeof(blockFlags(0))))
		if held := layoutSize(layout); held < base+perBlock {
			t.Errorf("%s: counts %d bytes, less than block bounds and flags %d", shape.name, held, base+perBlock)
		}
	}
}
