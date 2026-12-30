package pmdoc

import (
	"cmp"
	"fmt"
	"slices"
)

// DocumentTotals records the sums and exceptional-block counts of one complete rendering.
type DocumentTotals struct {
	Blocks              int64                `json:"blocks"`
	Weight              int64                `json:"weight"`
	Nodes               int64                `json:"nodes"`
	Padding             int64                `json:"padding"`
	ReadSpanless        int64                `json:"read_spanless"`
	ReadWritten         int64                `json:"read_written"`
	Tasks               int64                `json:"tasks"`
	Checked             int64                `json:"checked"`
	Uncounted           int64                `json:"uncounted"`
	Unrenderable        int64                `json:"unrenderable"`
	NotReadingBack      int64                `json:"not_reading_back"`
	PaddingRefused      int64                `json:"padding_refused"`
	Spreading           int64                `json:"spreading"`
	Unaligned           int64                `json:"unaligned"`
	Reads               int64                `json:"reads"`
	Written             int64                `json:"written"`
	Uncreatable         int64                `json:"uncreatable"`
	UncreatableElements []ElementBlocks      `json:"uncreatable_elements,omitempty"`
	Since               []SinceBlocks        `json:"since"`
	StoredVersion       int                  `json:"stored_version"`
	Stored              []StoredBlockReading `json:"stored,omitempty"`
}

// ElementBlocks counts top-level blocks holding an element they cannot create.
type ElementBlocks struct {
	Element Element `json:"element"`
	Blocks  int64   `json:"blocks"`
}

// SinceBlocks counts top-level blocks requiring a schema version.
type SinceBlocks struct {
	Since  int32 `json:"since"`
	Blocks int64 `json:"blocks"`
}

func (t DocumentTotals) clone() DocumentTotals {
	t.UncreatableElements = slices.Clone(t.UncreatableElements)
	t.Since = slices.Clone(t.Since)
	t.Stored = slices.Clone(t.Stored)
	for index := range t.Stored {
		t.Stored[index].Misreads = slices.Clone(t.Stored[index].Misreads)
		t.Stored[index].Spreads = slices.Clone(t.Stored[index].Spreads)
		if measure := t.Stored[index].Measure; measure != nil {
			copy := *measure
			copy.Uncreatable = slices.Clone(measure.Uncreatable)
			t.Stored[index].Measure = &copy
		}
	}
	return t
}

// Valid reports whether persisted totals cover their complete stored-reading facts.
func (t DocumentTotals) Valid() bool { return t.valid() }

func (t DocumentTotals) valid() bool {
	return t.validWithOrdinals(t.Blocks)
}

func (t DocumentTotals) validWithOrdinals(blocksHeld int64) bool {
	if t.StoredVersion != 1 {
		return false
	}
	for _, value := range []int64{t.Blocks, t.Weight, t.Nodes, t.Padding, t.ReadSpanless, t.ReadWritten, t.Tasks, t.Checked, t.Uncounted, t.Unrenderable, t.NotReadingBack, t.PaddingRefused, t.Spreading, t.Unaligned, t.Reads, t.Written, t.Uncreatable} {
		if value < 0 {
			return false
		}
	}
	if t.Checked > t.Tasks || t.Written > t.Blocks || t.Uncounted > t.Blocks || t.Unrenderable > t.Blocks || t.NotReadingBack > t.Blocks || t.PaddingRefused > t.Blocks || t.Spreading > t.Blocks || t.Unaligned > t.Written || t.Uncreatable > t.Blocks {
		return false
	}
	blocks := int64(0)
	for index, count := range t.Since {
		if count.Since < 1 || count.Blocks <= 0 || index > 0 && t.Since[index-1].Since >= count.Since || count.Blocks > t.Blocks-blocks {
			return false
		}
		blocks += count.Blocks
	}
	if blocks != t.Blocks {
		return false
	}
	for index, count := range t.UncreatableElements {
		if count.Blocks <= 0 || count.Blocks > t.Uncreatable || index > 0 && compareElementBlocks(t.UncreatableElements[index-1], count.Element) >= 0 {
			return false
		}
	}
	spreading := int64(0)
	for index, stored := range t.Stored {
		if stored.Block < 0 || int64(stored.Block) >= blocksHeld || index > 0 && t.Stored[index-1].Block >= stored.Block || len(stored.Misreads) == 0 && len(stored.Spreads) == 0 {
			return false
		}
		measure := stored.Measure
		if measure == nil || measure.Spanless < -1 || measure.Written < -1 || measure.Tasks < 0 || measure.Checked < 0 || measure.Checked > measure.Tasks || measure.Since < 1 {
			return false
		}
		for _, difference := range stored.Misreads {
			if difference.Differs == "" || difference.Kind == "" {
				return false
			}
		}
		if len(stored.Spreads) > 0 {
			spreading++
		}
	}
	if spreading != t.Spreading {
		return false
	}
	return (t.Uncreatable == 0) == (len(t.UncreatableElements) == 0)
}

func (t *DocumentTotals) add(block measuredBlock, written bool, sign int64) {
	record := block.record
	t.StoredVersion = 1
	if sign < 0 || written {
		t.addStored(&block, sign)
	}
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
	count(&t.Unaligned, record.readsAsOthers(written))
	count(&t.Uncreatable, len(block.uncreatable) > 0)
	count(&t.Spreading, len(block.stored.spreads) > 0)
	for _, element := range block.uncreatable {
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

func (t *DocumentTotals) addStored(block *measuredBlock, sign int64) {
	stored := block.stored
	at, found := slices.BinarySearchFunc(t.Stored, stored.block, func(entry StoredBlockReading, block int32) int {
		return cmp.Compare(entry.Block, block)
	})
	if sign < 0 {
		if found {
			t.Stored = slices.Delete(t.Stored, at, at+1)
			if len(t.Stored) == 0 {
				t.Stored = nil
			}
		}
		return
	}
	if len(stored.found) == 0 && len(stored.spreads) == 0 {
		return
	}
	entry := stored.reading()
	entry.Measure = &StoredBlockMeasure{
		Spanless: block.record.spanless, Written: block.record.written,
		Tasks: block.record.tasks, Checked: block.record.checked,
		Since: block.since, Uncreatable: slices.Clone(block.uncreatable),
	}
	if found {
		t.Stored[at] = entry
	} else {
		t.Stored = slices.Insert(t.Stored, at, entry)
	}
}

func compareElementBlocks(count ElementBlocks, element Element) int {
	return cmp.Or(cmp.Compare(count.Element.Kind, element.Kind), cmp.Compare(count.Element.Block, element.Block), cmp.Compare(count.Element.Attribute, element.Attribute), cmp.Compare(count.Element.Name, element.Name))
}

type partialRecords struct {
	totals     DocumentTotals
	blocks     map[int]measuredBlock
	rerendered []blockStored
}

func (l *Layout) readsAsOthers() bool {
	if l.HoldsDocumentTotals() {
		return l.partial.totals.Unaligned != 0
	}
	records := l.measurements()
	return records != nil && records.totals.unaligned != 0
}

func (l *Layout) writtenAt(index int) bool {
	return len(l.ends) == 1 || l.flags[index]&blockEmptyParagraph == 0
}

// DocumentTotals returns complete totals, never a prefix of measured blocks.
func (l *Layout) DocumentTotals() (DocumentTotals, bool) {
	if l == nil {
		return DocumentTotals{}, false
	}
	if records := l.measurements(); records != nil {
		var totals DocumentTotals
		records.each(func(index int, block *measuredBlock) bool {
			measured := *block
			measured.stored.block = int32(index)
			totals.add(measured, l.writtenBlock(index), 1)
			return true
		})
		return totals, totals.Blocks == int64(len(l.ends)) && totals.valid()
	}
	if l.partial != nil {
		return l.partial.totals.clone(), true
	}
	return DocumentTotals{}, false
}

// Since returns the schema version required by the complete measured rendering.
func (l *Layout) Since(document *SparseDocument) (int, error) {
	if l == nil {
		whole, err := document.Whole()
		if err != nil {
			return 0, err
		}
		return DocumentSince(whole), nil
	}
	if l.Schema() != ServedSchema() {
		return 0, ErrSchemaChangedTwice
	}
	highest := int(l.Schema().manifest.versions[Element{Kind: NodeElement, Name: "doc"}].Since)
	if l.HoldsDocumentTotals() {
		counts := l.partial.totals.Since
		if len(counts) > 0 {
			highest = max(highest, int(counts[len(counts)-1].Since))
		}
		return highest, nil
	}
	if records := l.measurements(); records != nil {
		records.each(func(_ int, block *measuredBlock) bool {
			highest = max(highest, int(block.since))
			return true
		})
		return highest, nil
	}
	whole, err := document.Whole()
	if err != nil {
		return 0, err
	}
	return DocumentSince(whole), nil
}

// SameRendering reports whether two layouts share the same rendered block boundaries.
func (l *Layout) SameRendering(other *Layout) bool {
	return l != nil && other != nil && l.Schema() == other.Schema() && len(l.ends) == len(other.ends) && (len(l.ends) == 0 || &l.ends[0] == &other.ends[0])
}

// ForEdit isolates block measurements made by one edit from other users of a rendering.
func (l *Layout) ForEdit() *Layout {
	if !l.HoldsDocumentTotals() {
		return l
	}
	next := l.withPartialRecords(nil)
	blocks := make(map[int]measuredBlock, len(l.partial.blocks))
	for index, block := range l.partial.blocks {
		blocks[index] = block
	}
	next.partial = &partialRecords{totals: l.partial.totals.clone(), blocks: blocks}
	return next
}

// WithDocumentTotals attaches complete stored totals without measuring untouched blocks.
func (l *Layout) WithDocumentTotals(totals DocumentTotals) *Layout {
	if l == nil || l.BlocksMeasured() || totals.Blocks != int64(len(l.ends)) || !totals.valid() {
		return l
	}
	return l.withPartialRecords(&partialRecords{totals: totals.clone(), blocks: map[int]measuredBlock{}})
}

// HoldsDocumentTotals reports whether verdicts use carried totals instead of complete records.
func (l *Layout) HoldsDocumentTotals() bool {
	return l != nil && !l.BlocksMeasured() && l.partial != nil
}

func (l *Layout) withPartialRecords(partial *partialRecords) *Layout {
	next := *l
	next.records = heldRecords(nil)
	next.records.schema, next.records.rootEmpty = l.records.schema, l.records.rootEmpty
	next.records.readAlone, next.records.bareEmptyCode = l.records.readAlone, l.records.bareEmptyCode
	next.records.stamped = l.records.stamped
	next.partial = partial
	return &next
}

// WithMeasuredTotals measures an edit's owned copy of a rendering, retaining its block records.
func (l *Layout) WithMeasuredTotals(markdown string, read func(int) (*Node, error)) (*Layout, error) {
	return l.withMeasuredTotals(markdown, read, true)
}

// MeasureOwnedTotals measures a source-owning load without retaining individual block records.
func (s Schema) MeasureOwnedTotals(l *Layout, markdown string, read func(int) (*Node, error)) (*Layout, error) {
	if l == nil || s != l.Schema() {
		return nil, fmt.Errorf("%w: totals require their rendering's schema", ErrSchema)
	}
	return l.withMeasuredTotals(markdown, read, false)
}

func (l *Layout) withMeasuredTotals(markdown string, read func(int) (*Node, error), keep bool) (out *Layout, err error) {
	defer recoverPanic(&out, &err, "measuring a layout's totals")
	if !l.endsItsRendering(markdown) {
		return nil, fmt.Errorf("%w: totals require their rendering", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaChangedTwice
	}
	if l.BlocksMeasured() {
		return l, nil
	}
	partial := &partialRecords{blocks: map[int]measuredBlock{}}
	keys := l.footnoteKeys()
	for index := range l.ends {
		block, err := read(index)
		if err != nil {
			return nil, err
		}
		if block == nil || block.unfilled() {
			return nil, fmt.Errorf("%w: unread totals block %d", ErrStandIn, index)
		}
		own := markdown[l.start(index):l.ends[index]]
		written := asWritten(block)
		if keep {
			if _, ok := l.writesItsBytes(index, written, block, own, l.spanCharge(index)); !ok {
				return nil, fmt.Errorf("%w: block %d writes different bytes", ErrSchema, index)
			}
		}
		measured := l.measuredBlockAt(written, own, index, keys)
		measured.stored.block = int32(index)
		partial.totals.add(measured, l.writtenAt(index), 1)
		if keep {
			partial.blocks[index] = measured
		}
	}
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaChangedTwice
	}
	return l.withPartialRecords(partial), nil
}

// MeasureBlock measures only a block this edit read, once, against the original rendering.
func (l *Layout) MeasureBlock(markdown string, index int, block *Node) (err error) {
	defer recoverPanic(new(struct{}), &err, "measuring one block")
	if !l.HoldsDocumentTotals() {
		return nil
	}
	if _, held := l.partial.blocks[index]; held {
		return nil
	}
	if l.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	if index < 0 || index >= len(l.ends) || !l.endsItsRendering(markdown) {
		return fmt.Errorf("%w: invalid measured block %d", ErrSchema, index)
	}
	if block == nil || block.unfilled() {
		return fmt.Errorf("%w: unread measured block %d", ErrStandIn, index)
	}
	own := markdown[l.start(index):l.ends[index]]
	written := asWritten(block)
	if _, ok := l.writesItsBytes(index, written, block, own, l.spanCharge(index)); !ok {
		return fmt.Errorf("%w: block %d writes different bytes", ErrSchema, index)
	}
	measured := l.measuredBlockAt(written, own, index, l.footnoteKeys())
	measured.stored.block = int32(index)
	if l.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	l.partial.blocks[index] = measured
	return nil
}

func (l *Layout) measuredAt(index int) (measuredBlock, bool) {
	if l.partial == nil {
		return measuredBlock{}, false
	}
	block, held := l.partial.blocks[index]
	return block, held
}

func (l *Layout) keptTotals(runs []BlockRun) (DocumentTotals, bool) {
	totals := l.partial.totals.clone()
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockChanged, BlockDeleted:
			for index := old; index < old+run.Blocks; index++ {
				block, held := l.measuredAt(index)
				if !held {
					return DocumentTotals{}, false
				}
				block.stored.block = int32(index)
				totals.add(block, l.writtenAt(index), -1)
			}
			old += run.Blocks
		case BlockKept:
			old += run.Blocks
		}
	}
	return totals, true
}
