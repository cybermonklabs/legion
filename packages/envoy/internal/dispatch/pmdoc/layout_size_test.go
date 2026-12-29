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
		{"partial stored reading payload", func() *Layout {
			return &Layout{partial: &partialRecords{totals: DocumentTotals{Stored: []StoredBlockReading{{
				Misreads: []StoredReadingDifference{{ID: strings.Repeat("i", 1000), Differs: strings.Repeat("d", 1000), Kind: "k"}},
				Spreads:  []string{strings.Repeat("s", 1000)},
				Measure:  &StoredBlockMeasure{Uncreatable: []Element{{Block: strings.Repeat("b", 1000), Attribute: "a", Name: "n"}}},
			}}}}}
		}, 4003 + int(unsafe.Sizeof(partialRecords{})+unsafe.Sizeof(StoredBlockReading{})+unsafe.Sizeof(StoredReadingDifference{})+unsafe.Sizeof("")+unsafe.Sizeof(StoredBlockMeasure{})+unsafe.Sizeof(Element{}))},
		{"partial totals capacity", func() *Layout {
			return &Layout{partial: &partialRecords{totals: DocumentTotals{
				UncreatableElements: make([]ElementBlocks, 0, 100),
				Since:               make([]SinceBlocks, 0, 100),
				Stored:              make([]StoredBlockReading, 0, 100),
			}}}
		}, int(unsafe.Sizeof(partialRecords{})) + 100*int(unsafe.Sizeof(ElementBlocks{})+unsafe.Sizeof(SinceBlocks{})+unsafe.Sizeof(StoredBlockReading{}))},
		{"partial uncreatable payload", func() *Layout {
			return &Layout{partial: &partialRecords{totals: DocumentTotals{
				UncreatableElements: []ElementBlocks{{Element: Element{Kind: "k", Block: strings.Repeat("b", 1000), Attribute: "a", Name: "n"}}},
			}}}
		}, 1003 + int(unsafe.Sizeof(partialRecords{})+unsafe.Sizeof(ElementBlocks{}))},
		{"partial stored reading capacity", func() *Layout {
			return &Layout{partial: &partialRecords{totals: DocumentTotals{Stored: []StoredBlockReading{{
				Misreads: make([]StoredReadingDifference, 0, 100),
				Spreads:  make([]string, 0, 100),
				Measure:  &StoredBlockMeasure{Uncreatable: make([]Element, 0, 100)},
			}}}}}
		}, int(unsafe.Sizeof(partialRecords{})+unsafe.Sizeof(StoredBlockReading{})+unsafe.Sizeof(StoredBlockMeasure{})) + 100*int(unsafe.Sizeof(StoredReadingDifference{})+unsafe.Sizeof("")+unsafe.Sizeof(Element{}))},
		{"partial measured block payload", func() *Layout {
			return &Layout{partial: &partialRecords{blocks: map[int]measuredBlock{0: {
				record:      blockRecord{id: strings.Repeat("i", 1000), typ: strings.Repeat("t", 1000)},
				stored:      blockStored{spreads: []string{strings.Repeat("s", 1000)}},
				uncreatable: []Element{{Name: strings.Repeat("n", 1000)}},
			}}}}
		}, 4000 + int(unsafe.Sizeof(partialRecords{})+unsafe.Sizeof(measuredBlock{})+unsafe.Sizeof("")+unsafe.Sizeof(Element{}))},
		{"partial measured block capacity", func() *Layout {
			return &Layout{partial: &partialRecords{blocks: map[int]measuredBlock{0: {
				stored:      blockStored{found: make([]misread, 0, 100), read: make([]storedFingerprint, 0, 100)},
				uncreatable: make([]Element, 0, 100),
			}}}}
		}, int(unsafe.Sizeof(partialRecords{})) + 100*int(unsafe.Sizeof(misread{})+unsafe.Sizeof(storedFingerprint{})+unsafe.Sizeof(Element{}))},
		{"partial rerendered readings", func() *Layout {
			rerendered := append(make([]blockStored, 0, 100), blockStored{spreads: []string{strings.Repeat("s", 1000)}})
			return &Layout{partial: &partialRecords{rerendered: rerendered}}
		}, 1000 + int(unsafe.Sizeof(partialRecords{})) + 100*int(unsafe.Sizeof(blockStored{})) + int(unsafe.Sizeof(""))},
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
