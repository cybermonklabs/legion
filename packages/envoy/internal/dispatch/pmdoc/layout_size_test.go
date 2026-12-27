package pmdoc

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// layoutBlockBytes is what a measured layout holds for one top-level block: its end, its flags,
// the measure of it (blockRecord) and its since. A count added there without being counted in
// layoutSize fails the size check of TestIncrementalRenderLayoutRecordsBlocksAndSize.
const layoutBlockBytes = int(unsafe.Sizeof(uint32(0))) + int(unsafe.Sizeof(blockFlags(0))) + int(unsafe.Sizeof(blockRecord{})) + int(unsafe.Sizeof(int32(0)))

// layoutSize is how many bytes l holds: its own fields, the arrays of its per-block slices -
// the ends, the flags, the sinces and, where they are measured, the records - and the labels, as
// the nodes name them and as the blocks' parses spell them, the marked blocks' records, the span
// charges, the uncreatable elements, the carried scan states, the question blocks, the ask
// attributes and the marked check ids it keeps for the blocks that hold them, and the carry units
// and their ask wordings (AddedBytesForTest).
func layoutSize(l *Layout) int {
	records := l.recorded()
	size := int(unsafe.Sizeof(*l)) +
		cap(l.ends)*int(unsafe.Sizeof(uint32(0))) +
		cap(l.flags)*int(unsafe.Sizeof(blockFlags(0))) +
		cap(records.since)*int(unsafe.Sizeof(int32(0))) +
		cap(l.labels)*int(unsafe.Sizeof(blockLabels{})) +
		cap(l.sources)*int(unsafe.Sizeof(blockLabels{})) +
		cap(l.marked)*int(unsafe.Sizeof(int32(0))) +
		cap(l.charges)*int(unsafe.Sizeof(blockCharge{})) +
		cap(records.blocks)*int(unsafe.Sizeof(blockRecord{})) +
		cap(records.uncreatable)*int(unsafe.Sizeof(blockElements{})) +
		cap(records.carried)*int(unsafe.Sizeof(blockCarried{})) +
		cap(records.questions)*int(unsafe.Sizeof(blockQuestion{})) +
		cap(records.askAttributes)*int(unsafe.Sizeof(askBlockAttributes{})) +
		cap(records.checkMarks)*int(unsafe.Sizeof(checkBlockMarks{}))
	for _, block := range slices.Concat(l.labels, l.sources) {
		for _, label := range block.labels {
			size += int(unsafe.Sizeof("")) + len(label)
		}
	}
	for _, block := range records.uncreatable {
		size += len(block.elements) * int(unsafe.Sizeof(Element{}))
	}
	for _, declared := range records.questions {
		size += len(declared.question.ID) + len(declared.question.CopiedFrom)
	}
	for _, block := range records.checkMarks {
		for _, id := range block.ids {
			size += int(unsafe.Sizeof("")) + len(id)
		}
	}
	_, carry := l.AddedBytesForTest()
	size += carry["carry inputs"] + carry["ask wording digests"] + carry["stored task identities"]
	return size
}

// TestIncrementalRenderLayoutRecordsBlocksAndSize checks what a layout tells its caller of a
// document holding asks, a decision and a reading: the markdown and block offsets
// RenderWithBlockOffsets writes, the block count, where each block ends, and the bytes it holds;
// and that the walk of each top-level block in turn finds every credited block of the document,
// wherever it stands, which a room's commit note reads block by block.
func TestIncrementalRenderLayoutRecordsBlocksAndSize(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Title\n\n:::ask{#a1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: a\n- B: b\n:::\n\nText.\n\n> :::ask{#a2 urgency=\"high\" multiple=\"false\" state=\"open\"}\n> Which?\n>\n> - A: a\n> - B: b\n> :::\n\n" +
		"::::decision{#d1}\nWe chose A.\n\n:::reading{#g1}\nThe agent reads it as A.\n:::\n::::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	wantMarkdown, wantOffsets, err := RenderWithBlockOffsets(doc)
	if err != nil || markdown != wantMarkdown || !reflect.DeepEqual(offsets, wantOffsets) {
		t.Fatalf("RenderWithLayout differs from RenderWithBlockOffsets: %v", err)
	}
	var credited []string
	for _, block := range doc.Children {
		WalkCreditedBlocks(block, func(id string) { credited = append(credited, id) })
	}
	if !slices.Equal(credited, []string{"a1", "a2", "d1", "g1"}) {
		t.Errorf("WalkCreditedBlocks visits %v, want the two asks, the decision and its reading", credited)
	}
	if len(layout.ends) != 5 {
		t.Errorf("the layout records the ends of %d top-level blocks, want 5", len(layout.ends))
	}
	for index, end := range layout.ends {
		if start := layout.start(index); markdown[int(end):int(end)+1] != "\n" || index > 0 && markdown[start-2:start] != "\n\n" {
			t.Errorf("block %d ends at %d in %q", index, end, markdown)
		}
	}
	// Before a read measures its records, the layout holds each block's end and flags and its own
	// fields, and the carry census its render recorded of the two asks and the decision
	// (AddedBytesForTest), beside the few bytes it keeps for the blocks that define a footnote
	// label, charge span cells or hold text the renderer writes as it stands: what a room keeps of
	// it.
	// The units' entries, nodes, the asks' and the decision's attributes and fact parts, variants
	// and record (5,415 B) and the asks' wordings (428 B).
	const carryUnits = 5415 + 428
	unmeasured := 5*(int(unsafe.Sizeof(uint32(0)))+int(unsafe.Sizeof(blockFlags(0)))) + int(unsafe.Sizeof(Layout{})) + carryUnits
	if size := layoutSize(layout); size < unmeasured || size > unmeasured+256 {
		t.Errorf("the unmeasured layoutSize = %d, want %d and at most 256 bytes more: each block's end and flags, the layout's own fields and the %d bytes of the census's carry units", size, unmeasured, carryUnits)
	}
	// Measured, it also holds each block's measure and the schema version it needs
	// (layoutBlockBytes) and the ask attributes of each of the two blocks holding an ask block,
	// beside the few bytes it keeps for the blocks that hold an element this build cannot create
	// yet, which this fixture's typed blocks do, and the carry units MeasureBlocks measured of the
	// two asks and the decision beside the census, which it keeps.
	measureLayout(t, markdown, layout, doc)
	want := 5*layoutBlockBytes + 2*int(unsafe.Sizeof(askBlockAttributes{})) + int(unsafe.Sizeof(Layout{})) + 2*carryUnits
	if size := layoutSize(layout); size < want || size > want+256 {
		t.Errorf("layoutSize = %d, want %d and at most 256 bytes more: %d bytes for each of five blocks, the two ask blocks' attributes, the layout's own fields, the %d bytes of each of the census's and the measure's carry units and their ask wordings, and what it keeps for the blocks that hold a label or a staged element", size, want, layoutBlockBytes, carryUnits)
	}
}

// A room keeps a whole render's block offsets beside its rendering, so the render hands them over
// in a slice of exactly their length (exactOffsets) and no capacity its appends grew is held: here
// the offsets of sections of prose, lists, tables, code and the ask blocks beside them, more
// offsets than the document has top-level blocks.
func TestAWholeRendersBlockOffsetsHoldNoSpareCapacity(t *testing.T) {
	t.Parallel()
	var markdown strings.Builder
	for section := range 40 {
		fmt.Fprintf(&markdown, "## Section %d\n\nParagraph %d holds **bold** and `code`.\n\n", section, section)
		markdown.WriteString("- the first item\n- the second item\n\n| Column | Value |\n| --- | --- |\n| row | cell |\n\n")
		fmt.Fprintf(&markdown, ":::ask{#ask-%d urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: a\n- B: b\n:::\n\n", section)
		markdown.WriteString("```go\nreturn 1\n```\n\n")
	}
	doc, err := Parse(markdown.String())
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(doc)
	_, offsets, _, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(offsets) <= len(doc.Children) {
		t.Fatalf("the render recorded %d block offsets, want more than the %d top-level blocks", len(offsets), len(doc.Children))
	}
	if cap(offsets) != len(offsets) {
		t.Fatalf("the render's %d block offsets hold capacity %d", len(offsets), cap(offsets))
	}
}
