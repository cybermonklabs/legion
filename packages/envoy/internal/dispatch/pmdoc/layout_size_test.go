package pmdoc

import (
	"slices"
	"unsafe"
)

// layoutBlockBytes is what a layout holds for one top-level block: its end, its flags, the
// measure of it the render recorded (blockRecord) and its since. A count added there without
// being counted in layoutSize fails the size check of TestIncrementalRenderLayoutRecordsBlocksAndSize.
const layoutBlockBytes = int(unsafe.Sizeof(uint32(0))) + 1 + int(unsafe.Sizeof(blockRecord{})) + int(unsafe.Sizeof(int32(0)))

// layoutSize is how many bytes l holds: its own fields, the arrays of its per-block slices -
// the ends, the flags, the records and the sinces - and the labels, as the nodes name them and as
// the blocks' parses spell them, the marked blocks' records, the span charges, the uncreatable
// elements, the carried scan states, the question blocks, the ask attributes and the marked
// check ids it keeps for the blocks that hold them.
func layoutSize(l *Layout) int {
	size := int(unsafe.Sizeof(*l)) +
		cap(l.ends)*int(unsafe.Sizeof(uint32(0))) +
		cap(l.flags) +
		cap(l.blocks)*int(unsafe.Sizeof(blockRecord{})) +
		cap(l.since)*int(unsafe.Sizeof(int32(0))) +
		cap(l.labels)*int(unsafe.Sizeof(blockLabels{})) +
		cap(l.sources)*int(unsafe.Sizeof(blockLabels{})) +
		cap(l.marked)*int(unsafe.Sizeof(blockMarked{})) +
		cap(l.charges)*int(unsafe.Sizeof(blockCharge{})) +
		cap(l.uncreatable)*int(unsafe.Sizeof(blockElements{})) +
		cap(l.carried)*int(unsafe.Sizeof(blockCarried{})) +
		cap(l.questions)*int(unsafe.Sizeof(blockQuestion{})) +
		cap(l.askAttributes)*int(unsafe.Sizeof(askBlockAttributes{})) +
		cap(l.checkMarks)*int(unsafe.Sizeof(checkBlockMarks{}))
	for _, block := range slices.Concat(l.labels, l.sources) {
		for _, label := range block.labels {
			size += int(unsafe.Sizeof("")) + len(label)
		}
	}
	for _, block := range l.uncreatable {
		size += len(block.elements) * int(unsafe.Sizeof(Element{}))
	}
	for _, declared := range l.questions {
		size += len(declared.question.ID) + len(declared.question.CopiedFrom)
	}
	for _, block := range l.checkMarks {
		for _, id := range block.ids {
			size += int(unsafe.Sizeof("")) + len(id)
		}
	}
	return size
}
