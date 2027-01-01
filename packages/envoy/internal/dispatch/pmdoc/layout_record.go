package pmdoc

import "encoding/binary"

const layoutRecordForm = 1

// Record is where the blocks of a rendering stand in its text, in the form that a store keeps beside
// its ReadingRecord: l and offsets are what RenderWithLayout answered for doc. ReadLayoutRecord turns
// it back. It is nil where Splice could not go on from l, and where a top-level block has no id.
func (l *Layout) Record(doc *Node, offsets []BlockOffset) []byte {
	if l == nil || !l.incremental || len(l.ends) != len(doc.Children) {
		return nil
	}
	record := make([]byte, 0, 4*len(offsets)+len(l.flags)+16)
	record = binary.AppendUvarint(append(record, layoutRecordForm), uint64(len(l.charges)))
	for _, charge := range l.charges {
		record = binary.AppendUvarint(binary.AppendUvarint(record, uint64(charge.block)), uint64(charge.cells))
	}
	record = binary.AppendUvarint(record, uint64(len(offsets)))
	from := 0
	for index, block := range doc.Children {
		if len(offsets) == 0 || offsets[0].ID != block.ID() {
			return nil
		}
		record = append(record, byte(l.flags[index]))
		eachPlacedBlock(block, func(node *Node) bool {
			if len(offsets) == 0 || offsets[0].ID != node.ID() || offsets[0].Type != node.Type {
				record = append(record, 0)
				return true
			}
			record = binary.AppendUvarint(record, uint64(offsets[0].From-from)+1)
			record = binary.AppendUvarint(record, uint64(offsets[0].To-offsets[0].From))
			from, offsets = offsets[0].From, offsets[1:]
			return true
		})
	}
	if len(offsets) > 0 {
		return nil
	}
	return record
}

// eachPlacedBlock visits block and the blocks in it that a rendering can give a place, in the order
// of their places, until visit answers false. A table is written in one piece.
func eachPlacedBlock(block *Node, visit func(node *Node) bool) bool {
	if block.ID() != "" && !visit(block) {
		return false
	}
	switch block.Type {
	case "table", "paragraph", "heading", "code_block":
		return true
	}
	for _, child := range block.Children {
		if holdsBlocks(child) && !eachPlacedBlock(child, visit) {
			return false
		}
	}
	return true
}

// ReadLayoutRecord is what RenderWithLayout would answer for doc beside markdown, its text, out of what
// Record made of that answer. The caller knows that the record is of this document and this text. It is
// false for a record that cannot be theirs.
func ReadLayoutRecord(record []byte, doc *Node, markdown string) ([]BlockOffset, *Layout, bool) {
	read := layoutRecordReader{rest: record, markdown: markdown}
	if read.number(layoutRecordForm) != layoutRecordForm || len(doc.Children) < 2 {
		return nil, nil, false
	}
	layout := newLayout(len(doc.Children))
	for range read.number(len(doc.Children)) {
		layout.charges = append(layout.charges, blockCharge{block: int32(read.number(len(doc.Children) - 1)), cells: int32(read.number(maxSpanCells))})
	}
	read.offsets = make([]BlockOffset, 0, read.number(len(read.rest)))
	var labels []string
	for index, block := range doc.Children {
		flags := blockFlags(read.number(1<<7 - 1))
		place, ok := read.block(block)
		if !ok || place.From != layout.start(index) {
			return nil, nil, false
		}
		layout.ends, layout.flags = append(layout.ends, uint32(place.To)), append(layout.flags, flags)
		if flags&blockHoldsFootnoteDefinition == 0 {
			continue
		}
		if own := definitionLabels(asWritten(block)); len(own) > 0 {
			layout.labels, labels = append(layout.labels, blockLabels{block: int32(index), labels: own}), append(labels, own...)
		}
	}
	if read.refused || len(read.rest) > 0 || len(read.offsets) != cap(read.offsets) || layout.start(len(layout.ends))-1 != len(markdown) {
		return nil, nil, false
	}
	layout.footnotes = footnoteLabelsOf(labels)
	layout.compactStructure()
	return read.offsets, layout, true
}

type layoutRecordReader struct {
	rest     []byte
	markdown string
	offsets  []BlockOffset
	from     int
	refused  bool
}

func (r *layoutRecordReader) number(most int) int {
	number, size := binary.Uvarint(r.rest)
	if size <= 0 || number > uint64(most) {
		r.rest, r.refused = nil, true
		return 0
	}
	r.rest = r.rest[size:]
	return int(number)
}

func (r *layoutRecordReader) block(block *Node) (place BlockOffset, ok bool) {
	first, within := len(r.offsets), len(r.markdown)
	ok = eachPlacedBlock(block, func(node *Node) bool {
		step := r.number(len(r.markdown) + 1)
		if step == 0 {
			return !r.refused && node != block
		}
		r.from += step - 1
		offset := BlockOffset{ID: node.ID(), Type: node.Type, From: r.from, To: r.from + r.number(len(r.markdown))}
		if r.refused || offset.To > within || len(r.offsets) == cap(r.offsets) {
			return false
		}
		if typ, typed := typedBlock(node.Type); typed {
			var err error
			if offset.Attributes, err = typedAttributeValues(node, typ); err != nil {
				return false
			}
		}
		if node == block {
			within = offset.To
		}
		r.offsets = append(r.offsets, offset)
		return true
	})
	if !ok || len(r.offsets) == first {
		return BlockOffset{}, false
	}
	return r.offsets[first], true
}
