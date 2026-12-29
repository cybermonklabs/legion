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
		{"stamped stored payload", func() *Layout {
			return &Layout{records: &layoutRecords{stamped: map[int]blockStored{0: {
				found:          []misread{{id: strings.Repeat("i", 1000), differs: strings.Repeat("d", 1000), kind: "k", reason: "r"}},
				spreads:        []string{strings.Repeat("s", 1000)},
				writtenSpreads: []storedSpread{{id: strings.Repeat("w", 1000)}},
				readSpreads:    [][]storedSpread{{{id: strings.Repeat("r", 1000)}}},
			}}}}
		}, 5002 + int(unsafe.Sizeof(blockStored{})+unsafe.Sizeof(misread{})+unsafe.Sizeof("")+2*unsafe.Sizeof(storedSpread{})+unsafe.Sizeof([]storedSpread(nil)))},
		{"stamped stored capacity", func() *Layout {
			return &Layout{records: &layoutRecords{stamped: map[int]blockStored{0: {
				found:          make([]misread, 0, 100),
				spreads:        make([]string, 0, 100),
				read:           make([]storedFingerprint, 0, 100),
				writtenSpreads: make([]storedSpread, 0, 100),
				readSpreads:    make([][]storedSpread, 0, 100),
			}}}}
		}, 100 * int(unsafe.Sizeof(misread{})+unsafe.Sizeof("")+unsafe.Sizeof(storedFingerprint{})+unsafe.Sizeof(storedSpread{})+unsafe.Sizeof([]storedSpread(nil)))},
		{"label escape maps", func() *Layout {
			return &Layout{footnotes: layoutFootnotes{set: footnoteLabelsOf([]string{strings.Repeat("m", 1000)})}}
		}, 2000},
		{"source lookup keys", func() *Layout {
			return &Layout{footnotes: layoutFootnotes{keys: keyFootnoteSources([]string{strings.Repeat("k", 1000)})}}
		}, 2000 + int(unsafe.Sizeof(footnoteKey{}))},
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
