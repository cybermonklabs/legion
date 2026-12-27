package pmdoc

import (
	"cmp"
	"fmt"
	"slices"
)

// The totals of a layout's block records. A verdict over a whole document - the growth weigh's
// element count, the read-back's padding budget, the stored verdict's guard, the task counts -
// reads every block's record (blockRecord), which only a measure of every block's bytes gives
// (MeasureBlocks). An edit that measures only the blocks it touches takes those sums from the
// totals the version it starts from stored (DocumentTotals) instead: the sums over every block,
// less the records of the blocks it replaces or deletes, which it measured when it read them
// (Layout.MeasureBlock), are the sums over the blocks it keeps, and the totals of the version it
// writes are the totals it started from, less those records, plus the records of the blocks it
// rendered (the splice: partialRecords.splice, splicer.measure). Each count says how many blocks
// are not plain in one way the verdicts ask about; a verdict whose kept blocks are all plain by
// those counts answers from the totals, and one whose kept blocks are not keeps its whole path.

// DocumentTotals is what the records of every top-level block of a document's rendering sum to
// and count (blockRecord): the sums the verdicts over a whole document take, the number of blocks
// that are not plain in each way those verdicts ask about, and the number that need each schema
// version. A version stores them, so the next edit of that rendering takes them without measuring
// a block it does not touch.
type DocumentTotals struct {
	// Blocks is how many top-level blocks the rendering holds.
	Blocks int64 `json:"blocks"`
	// Weight, Nodes and Padding are the summed element weight, parser nodes and padded cells of
	// the blocks' parses (Layout.Measure).
	Weight  int64 `json:"weight"`
	Nodes   int64 `json:"nodes"`
	Padding int64 `json:"padding"`
	// ReadSpanless and ReadWritten are the summed cells each block's own rendering pads, spanless
	// and as written, each at least its parse's padding (keptPadding).
	ReadSpanless int64 `json:"read_spanless"`
	ReadWritten  int64 `json:"read_written"`
	// Tasks and Checked are the task items and checked ones (Layout.TasksRecorded).
	Tasks   int64 `json:"tasks"`
	Checked int64 `json:"checked"`
	// Uncounted is the blocks whose parse stopped before its whole tree (blockCounted unset),
	// Unrenderable those that do not render alone (a padding count below zero), NotReadingBack
	// those whose bytes do not parse back (blockReadsBack unset), PaddingRefused those refused
	// for padding alone (blockPaddingRefused).
	Uncounted      int64 `json:"uncounted"`
	Unrenderable   int64 `json:"unrenderable"`
	NotReadingBack int64 `json:"not_reading_back"`
	PaddingRefused int64 `json:"padding_refused"`
	// Spreading is the blocks holding a spread slot (blockStored.spreads), which the stored
	// verdict's guard compares with the blocks an edit measured. Unaligned is the written blocks
	// whose bytes read back as other than one node, Reads the nodes every block reads back as, and
	// Written the written blocks (Layout.writtenBlock): what the stored verdict's alignment reads.
	Spreading int64 `json:"spreading"`
	Unaligned int64 `json:"unaligned"`
	Reads     int64 `json:"reads"`
	Written   int64 `json:"written"`
	// Uncreatable is the blocks holding an element this build reads but cannot create, and
	// UncreatableElements how many blocks hold each such element, ordered by element: what the
	// staged-element check of a sparse write reads of the blocks it left unread (heldUncreatable).
	Uncreatable         int64           `json:"uncreatable"`
	UncreatableElements []ElementBlocks `json:"uncreatable_elements,omitempty"`
	// Since is how many blocks need each schema version (DocumentSince of the block as written),
	// ordered by version, with no version that no block needs: the largest is the version every
	// block of the rendering needs, which the schema version of the version written of it takes
	// (Layout.Since). The counts sum to Blocks.
	Since []SinceBlocks `json:"since"`
}

// ElementBlocks is how many top-level blocks of a document hold Element.
type ElementBlocks struct {
	Element Element `json:"element"`
	Blocks  int64   `json:"blocks"`
}

// SinceBlocks is how many top-level blocks of a document need schema version Since.
type SinceBlocks struct {
	Since  int32 `json:"since"`
	Blocks int64 `json:"blocks"`
}

// clone is t with lists of counts of its own, so a copy's counts move without moving t's.
func (t DocumentTotals) clone() DocumentTotals {
	t.UncreatableElements = slices.Clone(t.UncreatableElements)
	t.Since = slices.Clone(t.Since)
	return t
}

func (t DocumentTotals) sinceCounted() bool {
	blocks := int64(0)
	for _, count := range t.Since {
		blocks += count.Blocks
	}
	return blocks == t.Blocks
}

// add adds to t what one block's record counts, where sign is 1, or takes it away, where sign is
// -1. written says the block is a written block of its document (Layout.writtenBlock).
func (t *DocumentTotals) add(block measuredBlock, written bool, sign int64) {
	record := block.record
	t.Blocks += sign
	t.Weight += sign * int64(record.weight)
	t.Nodes += sign * int64(record.nodes)
	t.Padding += sign * int64(record.padding)
	t.ReadSpanless += sign * int64(max(record.spanless, record.padding))
	t.ReadWritten += sign * int64(max(record.written, record.padding))
	t.Tasks += sign * int64(record.tasks)
	t.Checked += sign * int64(record.checked)
	t.Reads += sign * int64(record.c)
	count := func(counter *int64, holds bool) {
		if holds {
			*counter += sign
		}
	}
	count(&t.Uncounted, record.flags&blockCounted == 0)
	count(&t.Unrenderable, record.spanless < 0 || record.written < 0)
	count(&t.NotReadingBack, record.flags&blockReadsBack == 0)
	count(&t.PaddingRefused, record.flags&blockPaddingRefused != 0)
	count(&t.Written, written)
	count(&t.Unaligned, written && record.c != 1)
	count(&t.Uncreatable, len(block.elements) > 0)
	count(&t.Spreading, len(block.stored.spreads) > 0)
	for _, element := range block.elements {
		at, found := slices.BinarySearchFunc(t.UncreatableElements, element, compareElementBlocks)
		if !found {
			t.UncreatableElements = slices.Insert(t.UncreatableElements, at, ElementBlocks{Element: element})
		}
		t.UncreatableElements[at].Blocks += sign
		if t.UncreatableElements[at].Blocks == 0 {
			t.UncreatableElements = slices.Delete(t.UncreatableElements, at, at+1)
		}
	}
	if len(t.UncreatableElements) == 0 {
		t.UncreatableElements = nil
	}
	at, found := slices.BinarySearchFunc(t.Since, block.since, func(count SinceBlocks, since int32) int { return cmp.Compare(count.Since, since) })
	if !found {
		t.Since = slices.Insert(t.Since, at, SinceBlocks{Since: block.since})
	}
	t.Since[at].Blocks += sign
	if t.Since[at].Blocks == 0 {
		t.Since = slices.Delete(t.Since, at, at+1)
	}
	if len(t.Since) == 0 {
		t.Since = nil
	}
}

// compareElementBlocks orders a count by its element: kind, block, attribute, name.
func compareElementBlocks(count ElementBlocks, element Element) int {
	return cmp.Or(cmp.Compare(count.Element.Kind, element.Kind), cmp.Compare(count.Element.Block, element.Block), cmp.Compare(count.Element.Attribute, element.Attribute), cmp.Compare(count.Element.Name, element.Name))
}

// measuredBlock is what MeasureBlocks measures of one top-level block that the totals count:
// its record, the schema version it needs, its stored readings and the uncreatable elements it
// holds.
type measuredBlock struct {
	record   blockRecord
	since    int32
	stored   blockStored
	elements []Element
}

// partialRecords is what an edit's copy of a layout holds of its blocks' records where they are
// not measured: the totals of every block's record, and the records of the blocks the edit
// measured itself, by index. It belongs to that one edit, which measures blocks into it as it
// reads them, so it is never shared with another layout. rerendered is, for a splice's copy, the
// stored readings the kept blocks it rendered again (G5) held before it, under their old indexes:
// the old copy holds no record of a block the edit kept, and the stored verdict excuses each of
// their new readings by those (storedVerdictFromTotals).
type partialRecords struct {
	totals     DocumentTotals
	blocks     map[int]measuredBlock
	rerendered []blockStored
}

// writtenBlock is Layout.writtenBlock for a layout whose records are not measured: a block is a
// written block unless the render wrote it as nothing (an empty paragraph), in a document of more
// than one block.
func (l *Layout) writtenAt(index int) bool {
	return len(l.ends) == 1 || l.flags[index]&blockEmptyParagraph == 0
}

// DocumentTotals is the totals of l's blocks' records: summed from them where they are measured,
// the ones an edit's copy holds otherwise (WithDocumentTotals, kept up to date by its splices),
// and false where l holds neither.
func (l *Layout) DocumentTotals() (DocumentTotals, bool) {
	if l == nil {
		return DocumentTotals{}, false
	}
	if records := l.measuredRecords(); records != nil {
		if len(records.blocks) != len(l.ends) || len(records.since) != len(l.ends) {
			return DocumentTotals{}, false
		}
		var totals DocumentTotals
		stored, elements := 0, 0
		for index, record := range records.blocks {
			block := measuredBlock{record: record, since: records.since[index]}
			for stored < len(records.stored) && int(records.stored[stored].block) < index {
				stored++
			}
			if stored < len(records.stored) && int(records.stored[stored].block) == index {
				block.stored = records.stored[stored]
			}
			for elements < len(records.uncreatable) && int(records.uncreatable[elements].block) < index {
				elements++
			}
			if elements < len(records.uncreatable) && int(records.uncreatable[elements].block) == index {
				block.elements = records.uncreatable[elements].elements
			}
			totals.add(block, l.writtenBlock(index), 1)
		}
		return totals, true
	}
	if l.partial != nil {
		return l.partial.totals.clone(), true
	}
	return DocumentTotals{}, false
}

// SameRendering reports whether l and other record one rendering: one is a copy of the other
// (ForEdit, WithDocumentTotals, WithTransactionReaderRefusals), sharing its blocks' ends.
func (l *Layout) SameRendering(other *Layout) bool {
	if l == nil || other == nil || len(l.ends) != len(other.ends) {
		return false
	}
	return len(l.ends) == 0 || &l.ends[0] == &other.ends[0]
}

// ForEdit is the layout one edit reads its verdicts from: where l holds totals (a splice's copy
// an earlier operation of the same write answered, or a room's rendering such a copy became), a
// copy holding the same totals and the same measured blocks, into which this edit measures its
// own without writing into a layout another holds; l itself otherwise.
func (l *Layout) ForEdit() *Layout {
	if !l.HoldsDocumentTotals() {
		return l
	}
	next := *l
	blocks := make(map[int]measuredBlock, len(l.partial.blocks))
	for index, block := range l.partial.blocks {
		blocks[index] = block
	}
	next.partial = &partialRecords{totals: l.partial.totals.clone(), blocks: blocks}
	return &next
}

// WithMeasuredTotals is an edit's copy of l holding the totals of the records MeasureBlocks would
// measure of l's blocks, with every block measured into it, read through read over markdown, l's
// rendering, as MeasureBlocks reads them (each block held to its bytes, writesItsBytes, with no
// carry unit read: l holds those), and nothing kept on l or any other copy of it: an edit whose
// rendering no version stored totals of measures them once here, its verdicts read them as they
// read stored totals, and the version it writes stores them. A layout whose records are measured
// is answered as it stands.
func (l *Layout) WithMeasuredTotals(markdown string, read func(index int) (*Node, error)) (withTotals *Layout, err error) {
	return l.withMeasuredTotals(markdown, read, true)
}

func (l *Layout) withMeasuredTotals(markdown string, read func(index int) (*Node, error), keepBlocks bool) (withTotals *Layout, err error) {
	defer recoverPanic(&withTotals, &err, "measuring a layout's totals")
	if l == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return nil, fmt.Errorf("%w: the layout records no rendering of %d bytes to measure", ErrSchema, len(markdown))
	}
	if l.measuredRecords() != nil {
		return l, nil
	}
	keys := l.footnoteKeys()
	partial := &partialRecords{}
	if keepBlocks {
		partial.blocks = make(map[int]measuredBlock, len(l.ends))
	} else {
		partial.blocks = make(map[int]measuredBlock)
	}
	charges := 0
	for index := range l.ends {
		block, err := read(index)
		if err != nil {
			return nil, err
		}
		if block == nil {
			return nil, fmt.Errorf("%w: the reader answers no block %d of %d", ErrSchema, index, len(l.ends))
		}
		if block.Unfilled() {
			return nil, fmt.Errorf("%w: the reader answers block %d, which this edit did not read", ErrStandIn, index)
		}
		written := asWritten(block)
		own := markdown[l.start(index):l.ends[index]]
		if keepBlocks {
			charge := 0
			for charges < len(l.charges) && l.charges[charges].block <= int32(index) {
				if l.charges[charges].block == int32(index) {
					charge = int(l.charges[charges].cells)
				}
				charges++
			}
			if _, ok := l.writesItsBytes(index, written, block, own, charge, false); !ok {
				return nil, fmt.Errorf("%w: the reader's block %d writes other bytes than the layout's rendering holds for it", ErrSchema, index)
			}
		}
		measured := l.schemaContext().manifest.measureOneBlock(index, written, own, keys)
		partial.totals.add(measured, l.writtenAt(index), 1)
		if keepBlocks {
			partial.blocks[index] = measured
		}
	}
	next := *l
	next.partial = partial
	return &next, nil
}

// MeasureOwnedTotals initializes exact totals while the owner still holds the
// original tree and rendering. It rejects another parser context's layout.
// The caller supplies the original blocks of this exact owned rendering; unlike
// WithMeasuredTotals, it does not render them again to check their bytes.
// Only padded table holders require block-scoped padding renders.
func (c SchemaContext) MeasureOwnedTotals(layout *Layout, markdown string, read func(int) (*Node, error)) (*Layout, error) {
	if layout == nil || !c.EqualEffective(layout.SchemaContext()) {
		return nil, fmt.Errorf("%w: totals measurement requires its rendering's schema context", ErrSchema)
	}
	return layout.withMeasuredTotals(markdown, read, false)
}

// WithDocumentTotals is a copy of l for one edit, holding totals as the totals of its blocks'
// records, into which that edit measures the blocks it reads (MeasureBlock) and from which its
// verdicts take every other block's share. It answers l itself where l's records are measured,
// which every verdict reads as they stand, where totals count another number of blocks than l
// records, which are then the totals of another rendering, and where totals count the schema
// versions of another number of blocks than they count, which are then no rendering's.
func (l *Layout) WithDocumentTotals(totals DocumentTotals) *Layout {
	if l == nil || l.measuredRecords() != nil || totals.Blocks != int64(len(l.ends)) || !totals.sinceCounted() {
		return l
	}
	next := *l
	next.partial = &partialRecords{totals: totals.clone(), blocks: map[int]measuredBlock{}}
	return &next
}

// HoldsDocumentTotals reports whether l takes its verdicts' sums from totals an edit gave it
// (WithDocumentTotals) rather than from measured records.
func (l *Layout) HoldsDocumentTotals() bool {
	return l != nil && l.measuredRecords() == nil && l.partial != nil
}

// MeasureBlock measures top-level block index of l's rendering, markdown, as MeasureBlocks
// measures it, into the copy of l an edit holds totals in (WithDocumentTotals): block is that block
// as the tree given to the render held it, which the edit has read. Like MeasureBlocks, it holds
// the block to the bytes l's rendering holds for it (writesItsBytes, reading no carry unit), and
// answers ErrStandIn for a block the edit did not read and ErrSchema for one that writes other
// bytes. A block already measured is not measured again, and a layout holding no totals measures
// nothing.
func (l *Layout) MeasureBlock(markdown string, index int, block *Node) (err error) {
	defer recoverPanic(new(struct{}), &err, "measuring one block of a layout")
	if !l.HoldsDocumentTotals() {
		return nil
	}
	if _, measured := l.partial.blocks[index]; measured {
		return nil
	}
	if index < 0 || index >= len(l.ends) || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return fmt.Errorf("%w: block %d of a layout of %d blocks over %d bytes", ErrSchema, index, len(l.ends), len(markdown))
	}
	if block == nil {
		return fmt.Errorf("%w: no block %d to measure", ErrSchema, index)
	}
	if block.Unfilled() {
		return fmt.Errorf("%w: block %d, which this edit did not read", ErrStandIn, index)
	}
	written := asWritten(block)
	own := markdown[l.start(index):l.ends[index]]
	charge := 0
	for _, held := range l.charges {
		if held.block == int32(index) {
			charge = int(held.cells)
		}
	}
	if _, ok := l.writesItsBytes(index, written, block, own, charge, false); !ok {
		return fmt.Errorf("%w: block %d writes other bytes than the layout's rendering holds for it", ErrSchema, index)
	}
	l.partial.blocks[index] = l.schemaContext().manifest.measureOneBlock(index, written, own, l.footnoteKeys())
	return nil
}

// measureOneBlock is what MeasureBlocks measures of top-level block index, written as the render
// wrote it, own the bytes it wrote for it: the measuredBlock the totals count of it.
func measureOneBlock(index int, written *Node, own string, keys FootnoteLabelKeys) measuredBlock {
	return active.Load().measureOneBlock(index, written, own, keys)
}

func (m *compiledManifest) measureOneBlock(index int, written *Node, own string, keys FootnoteLabelKeys) measuredBlock {
	records := &blockRecords{}
	stored, _ := m.appendMeasured(records, index, written, own, keys, blockCarry{})
	block := measuredBlock{record: records.blocks[0], since: records.since[0], stored: stored}
	if len(records.uncreatable) > 0 {
		block.elements = records.uncreatable[0].elements
	}
	return block
}

// measuredAt is the record an edit measured of top-level block index of l, a layout holding totals.
func (l *Layout) measuredAt(index int) (measuredBlock, bool) {
	block, measured := l.partial.blocks[index]
	return block, measured
}

// keptTotals is the totals of the blocks runs keeps of l, a layout holding totals: its totals less
// the record of every block runs changes or deletes, each of which the edit measured when it read
// it. It is false where one of them was not measured.
func (l *Layout) keptTotals(runs []BlockRun) (DocumentTotals, bool) {
	kept := l.partial.totals.clone()
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockChanged, BlockDeleted:
			for index := old; index < old+run.Blocks; index++ {
				block, measured := l.measuredAt(index)
				if !measured {
					return DocumentTotals{}, false
				}
				kept.add(block, l.writtenAt(index), -1)
			}
			old += run.Blocks
		case BlockKept:
			old += run.Blocks
		}
	}
	return kept, true
}

// keptTotalsFromBytes is keptTotals for a splice, which may replace a block no edit measured: a
// room's splice of a browser's commit holds the replaced block's bytes, markdown being l's
// rendering, and not its node. Where every block's bytes read at its place as the whole parse
// reads them (measuredBlocks), a block's bytes read alone (readRenderingBlock, with the
// document's footnote labels standing in) read back as the block was written, but for the
// spread of a list or list item the block as written does not hold, which its bytes read back
// holding: its record counts the block as spreading and one measured from those bytes does not,
// so the render's flag for it (blockUnheldSpread) counts it. The record is then the record of the
// block as written, over every shape of the corpus with spreads held and unheld
// (TestTotalsKeptByDeltaEqualAFreshMeasure). A block whose bytes do not read alone as one block
// is false, as keptTotals is.
func (l *Layout) keptTotalsFromBytes(runs []BlockRun, markdown string) (DocumentTotals, bool) {
	exact := l.measuredBlocks && len(markdown) == int(l.ends[len(l.ends)-1])+len("\n")
	keys := l.footnoteKeys()
	kept := l.partial.totals.clone()
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockChanged, BlockDeleted:
			for index := old; index < old+run.Blocks; index++ {
				block, measured := l.measuredAt(index)
				if !measured {
					if !exact {
						return DocumentTotals{}, false
					}
					own := markdown[l.start(index):l.ends[index]]
					read, measure := l.schemaContext().manifest.readRenderingBlock(own, index == 0, blockStandIns(own, keys))
					if measure.read != nil || len(read) != 1 {
						return DocumentTotals{}, false
					}
					block = l.schemaContext().manifest.measureOneBlock(index, asWritten(read[0]), own, keys)
					if l.flags[index]&blockUnheldSpread != 0 && len(block.stored.spreads) == 0 {
						kept.Spreading--
					}
				}
				kept.add(block, l.writtenAt(index), -1)
			}
			old += run.Blocks
		case BlockKept:
			old += run.Blocks
		}
	}
	return kept, true
}
