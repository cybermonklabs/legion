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
		{"measured record capacity", func() *Layout {
			return &Layout{records: heldRecords(measuredBranch(measuredLeaf(make([]measuredBlock, 1, 100)), measuredLeaf(make([]measuredBlock, 1, 100))))}
		}, int(unsafe.Sizeof(layoutRecords{})) + 3*int(unsafe.Sizeof(measuredRecords{})) + 200*int(unsafe.Sizeof(measuredBlock{}))},
		{"measured record payload", func() *Layout {
			return &Layout{records: heldRecords(measuredLeaf([]measuredBlock{{
				record:      blockRecord{id: strings.Repeat("i", 1000), typ: strings.Repeat("t", 1000)},
				stored:      blockStored{found: []misread{{id: strings.Repeat("f", 1000), differs: "d", kind: "k", reason: "r"}}, spreads: []string{strings.Repeat("s", 1000)}},
				uncreatable: []Element{{Name: strings.Repeat("n", 1000)}},
			}}))}
		}, 5003 + int(unsafe.Sizeof(layoutRecords{})+unsafe.Sizeof(measuredRecords{})+unsafe.Sizeof(measuredBlock{})+unsafe.Sizeof(misread{})+unsafe.Sizeof("")+unsafe.Sizeof(Element{}))},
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
	t.Run("measured blocks", func(t *testing.T) {
		tree, err := Parse(strings.Repeat("A paragraph of words.\n\n", 100))
		if err != nil {
			t.Fatal(err)
		}
		markdown, _, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatal(err)
		}
		if len(layout.ends) != 100 {
			t.Fatalf("the fixture renders %d top-level blocks, want 100", len(layout.ends))
		}
		unmeasured := layoutSize(layout)
		if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return tree.Children[index], nil }); err != nil {
			t.Fatal(err)
		}
		want := int(unsafe.Sizeof(measuredRecords{})) + 100*int(unsafe.Sizeof(measuredBlock{}))
		if added := layoutSize(layout) - unmeasured; added < want {
			t.Errorf("measuring 100 blocks adds %d retained bytes, want at least %d", added, want)
		}
	})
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

func TestLayoutSizeCountsRetainedSourceFacts(t *testing.T) {
	t.Parallel()
	const mapWithOneGroup = 48 + 8 + 8*int(unsafe.Sizeof("")+unsafe.Sizeof(any(nil)))
	sourceSize := int(unsafe.Sizeof(carrySource{}))
	nodeSize := int(unsafe.Sizeof(carrySourceNode{}))
	for _, row := range []struct {
		name string
		make func() *carrySource
		want int
	}{
		{"absent source", func() *carrySource { return nil }, 0},
		{"shared schema handle", func() *carrySource {
			return &carrySource{schema: ServedSchema()}
		}, sourceSize},
		{"node capacity", func() *carrySource {
			return &carrySource{nodes: make([]carrySourceNode, 0, 11)}
		}, sourceSize + 11*nodeSize},
		{"original attributes and pointer values", func() *carrySource {
			id := strings.Repeat("i", 13)
			pointers := append(make([]string, 0, 11), strings.Repeat("p", 23))
			return &carrySource{nodes: []carrySourceNode{{
				id: id, typ: strings.Repeat("t", 29),
				attrs: Attrs{
					BlockID: Some(id),
					Core:    CodeBlockAttrs{Language: Some(strings.Repeat("l", 17))},
					carried: carriedAttrs{"future": map[string]any{"payload": strings.Repeat("c", 43)}},
				},
				block: append(make([]carryAttr, 0, 3), carryAttr{name: strings.Repeat("a", 19), value: pointers}),
			}}}
		}, sourceSize + nodeSize + 13 + 29 + int(unsafe.Sizeof(CodeBlockAttrs{})) + 17 +
			2*mapWithOneGroup + 6 + 7 + int(unsafe.Sizeof("")) + 43 +
			3*int(unsafe.Sizeof(carryAttr{})) + 19 + int(unsafe.Sizeof([]string(nil))) + 11*int(unsafe.Sizeof("")) + 23},
		{"question options and direct readings", func() *carrySource {
			options := append(make([]carryAskOption, 0, 5), carryAskOption{typ: strings.Repeat("o", 31), text: strings.Repeat("v", 37)})
			parts := append(make([]carryAskPart, 0, 3), carryAskPart{typ: strings.Repeat("p", 17), text: strings.Repeat("q", 29), options: options})
			return &carrySource{nodes: []carrySourceNode{{
				parts: parts, readings: append(make([]string, 0, 7), strings.Repeat("r", 41)),
			}}}
		}, sourceSize + nodeSize + 3*int(unsafe.Sizeof(carryAskPart{})) + 17 + 29 +
			5*int(unsafe.Sizeof(carryAskOption{})) + 31 + 37 + 7*int(unsafe.Sizeof("")) + 41},
		{"empty retained capacities", func() *carrySource {
			nodes := append(make([]carrySourceNode, 0, 2), carrySourceNode{
				block: make([]carryAttr, 0, 3), parts: make([]carryAskPart, 0, 5), readings: make([]string, 0, 7),
			})
			return &carrySource{nodes: nodes}
		}, sourceSize + 2*nodeSize + 3*int(unsafe.Sizeof(carryAttr{})) + 5*int(unsafe.Sizeof(carryAskPart{})) + 7*int(unsafe.Sizeof(""))},
	} {
		t.Run(row.name, func(t *testing.T) {
			unit := &carryUnit{}
			layout := &Layout{census: &[]blockCarryUnit{{unit: unit}}}
			withoutSource := layoutSize(layout)
			unit.source = row.make()
			if added := layoutSize(layout) - withoutSource; added != row.want {
				t.Errorf("source facts add %d retained bytes, want %d", added, row.want)
			}
		})
	}
}
