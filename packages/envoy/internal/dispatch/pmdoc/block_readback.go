package pmdoc

import "slices"

// A write reads back the blocks it changed and takes every other block's read-back from the
// layout recorded by its render (blockRecord). This yields the whole read-back's verdict
// without rendering a whole document where the block records decide it.

// blockPaddingCounts is the cells the parser pads reading block's own rendering, written with no
// cell for its tables' spans (renderSpanless) and written with them, each counted on a
// read-back's own budget whether or not that parse refuses, and -1 where the block does not
// render alone. A block holding no table whose rows a read-back pads (tablePads) pads nothing in
// either, so it is neither rendered nor parsed for them.
func blockPaddingCounts(block *Node) (spanless, written int) {
	return active.Load().blockPaddingCounts(block)
}

func (m *compiledManifest) blockPaddingCounts(block *Node) (spanless, written int) {
	if !tablePads(block) {
		return 0, 0
	}
	doc := &Node{Type: "doc", Children: []*Node{block}}
	return m.renderedPadding(doc, 0), m.renderedPadding(doc, maxSpanCells)
}

// renderedPadding is the cells the parser pads reading doc's rendering, written with spanCells
// for its tables' spans, counted on a read-back's budget (readBackBudget) whether or not that
// parse refuses, or -1 where doc does not render.
func renderedPadding(doc *Node, spanCells int) int {
	return active.Load().renderedPadding(doc, spanCells)
}

func (m *compiledManifest) renderedPadding(doc *Node, spanCells int) int {
	r, err := m.renderTree(doc, spanCells, true, false)
	if err != nil {
		return -1
	}
	budget := readBackBudget()
	_, _ = m.parseMarkdown(blockReader, r.b.String(), fromStart, dropLeadingMark, true, "", budget, nil)
	return budget.cells
}

// tablePads reports whether block holds a table whose rendering a read-back pads: one holding a
// cell that spans columns or rows, whose cells a spanless rendering leaves unwritten, or whose
// rows are not all as wide - a short row, or a row wider than its header - which the parser pads
// to the width of the widest (tableGrid).
func tablePads(block *Node) bool {
	pads := false
	Walk(block, func(node *Node) bool {
		if node.Type != "table" || pads {
			return !pads
		}
		width := -1
		for _, row := range node.Children {
			if width >= 0 && len(row.Children) != width {
				pads = true
				return false
			}
			width = len(row.Children)
			for _, cell := range row.Children {
				spans := attrsOf[TableCellAttrs](cell.Attrs.Core)
				if IntOr(spans.Colspan, 1) > 1 || IntOr(spans.Rowspan, 1) > 1 {
					pads = true
					return false
				}
			}
		}
		return true
	})
	return pads
}

// readBackPadding is the cells the parser pads reading each top-level block's own rendering,
// spanless and as written, as the render that recorded l counted them (blockPaddingCounts).
func (l *Layout) readBackPadding() (spanless, written []int) {
	blocks := l.recorded().blocks
	spanless, written = make([]int, len(blocks)), make([]int, len(blocks))
	for index, record := range blocks {
		spanless[index], written[index] = int(record.spanless), int(record.written)
	}
	return spanless, written
}

// touchedBlocks is the indexes in the new document of the blocks runs changed or inserted, in
// order, and whether runs is a change l reads at all (newBlocks).
func (l *Layout) touchedBlocks(runs []BlockRun) ([]int, bool) {
	if _, ok := newBlocks(runs, len(l.ends)); !ok {
		return nil, false
	}
	var touched []int
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockDeleted:
		case BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				touched = append(touched, index)
				index++
			}
		}
	}
	return touched, true
}

// keptPadding bounds the cells the kept blocks' renderings pad, spanless and as written, and
// is false where a block does not render alone. The parse's recorded padding also counts tables
// emitted by literal HTML, which the node-level tablePads walk cannot see. Taking the larger
// count preserves the budget guard without reading any kept block; the whole check supplies the
// exact refusal where the bound is exceeded.
func (l *Layout) keptPadding(runs []BlockRun) (spanless, written int, ok bool) {
	old := 0
	for _, run := range runs {
		if run.Edit == BlockDeleted || run.Edit == BlockChanged {
			old += run.Blocks
			continue
		}
		if run.Edit != BlockKept {
			continue
		}
		for index := old; index < old+run.Blocks; index++ {
			record := l.recorded().blocks[index]
			if record.spanless < 0 || record.written < 0 {
				return 0, 0, false
			}
			spanless += int(max(record.spanless, record.padding))
			written += int(max(record.written, record.padding))
		}
		old += run.Blocks
	}
	return spanless, written, true
}

// blockReadBack is what one touched block's own read-back says of it: whether its rendering
// reads back as the block was written, whether that rendering parses at all, and the cells the
// parse padded its tables' short rows with.
type blockReadBack struct {
	asWritten bool
	read      error
	padding   int
	nodes     []*Node
}

// readBackBlock reads block, the top-level block at index of a document, back as the whole
// document's read-back reads it there: its own rendering, written with spanCells for its tables'
// spans, parsed with the document's labels as stand-in definitions and at the block's position
// (readRenderingBlock), compared with the block as it was written.
func (m *compiledManifest) readBackBlock(block *Node, index, spanCells int, labels FootnoteLabelKeys) blockReadBack {
	doc := &Node{Type: "doc", Children: []*Node{block}}
	r, err := m.renderTree(doc, spanCells, true, false)
	if err != nil {
		return blockReadBack{read: err}
	}
	rendered := r.b.String()
	nodes, measure := m.readRenderingBlock(rendered, index == 0, blockStandIns(rendered, labels))
	if measure.read != nil {
		return blockReadBack{read: measure.read, padding: measure.padding}
	}
	back := &Node{Type: "doc", Children: nodes}
	return blockReadBack{
		asWritten: m.readDifference(asWritten(doc), back, skip{}) == "",
		padding:   measure.padding,
		nodes:     nodes,
	}
}

// RefuseMisreadWrite is the refusal RefuseMisreadWrite(before, after) gives, read from the blocks
// runs touched: where each of them reads back as it was written and the cells the whole
// document's read-back pads before and after the write are within its budget, the write reads
// back as written and the verdict is nil, as the whole one is, with no whole document rendered.
//
// Where a touched block reads back otherwise, where either total passes the budget - a padding
// refusal the write is answerable for wherever it was caused - or where the change is one the
// layout does not read, the whole check runs, exactly, and its answer is the verdict. A write
// beside an untouched block that reads back otherwise needs no whole check where every block
// reads as its own bytes alone (measuredBlocks): that block reads back the same way before the
// write, under the same block id, so the whole check sets it aside as the write's predecessor's
// (NewMisread), and a write beside one whose rendering no reader reads at all is "" there too,
// both read-backs failing alike. Where a block's text reads otherwise beside its follower, a
// write beside it can change how it reads, and the whole check answers.
//
// runs is the change from before to after, in document order, and l the layout of before's whole
// render.
func (l *Layout) RefuseMisreadWrite(before, after *SparseDocument, runs []BlockRun) error {
	if l.WriteReadsBackFromBlocks(before, after, runs) {
		return nil
	}
	wholeBefore, err := before.Whole()
	if err != nil {
		return err
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return err
	}
	return l.schemaContext().RefuseMisreadWrite(wholeBefore, wholeAfter)
}

// WriteReadsBackFromBlocks reports whether the blocks say the write reads back as written, which
// is the whole check's nil (Layout.RefuseMisreadWrite). It runs no whole check and reads only the
// blocks runs touched: false is where Layout.RefuseMisreadWrite runs the whole check, which a
// caller holding only those blocks runs on a whole read of its own. before and after need hold
// only the blocks runs touched; their other entries are counted, never read. It decides nothing
// where the blocks cannot answer for the write (blocksDecide), nor where the change gives the
// document another first block that a rule or front matter stands in or leaves (firstPlaceReads).
func (l *Layout) WriteReadsBackFromBlocks(beforeDoc, afterDoc *SparseDocument, runs []BlockRun) bool {
	before, after := beforeDoc.node(), afterDoc.node()
	if len(runs) == 0 || !l.blocksDecide(before, after, runs) || !l.firstPlaceReads(before, after, runs) {
		return false
	}
	touched, ok := l.touchedBlocks(runs)
	if !ok {
		return false
	}
	var kept int
	switch {
	case l.HoldsDocumentTotals():
		// The totals stand for every block's record, and the edit measured each block it replaces
		// or deletes, so the kept blocks' share is the difference (keptTotals). Each condition is
		// the measured path's below, taken over the sums.
		keptTotals, measured := l.keptTotals(runs)
		if !measured || keptTotals.Unrenderable != 0 {
			return false
		}
		if totals := l.partial.totals; totals.Unrenderable != 0 || totals.ReadSpanless > int64(maxSpanCells) {
			return false
		}
		kept = int(keptTotals.ReadSpanless)
	case len(l.recorded().blocks) == len(l.ends):
		if kept, _, ok = l.keptPadding(runs); !ok {
			return false
		}
		// The before document's own read-back is refused where its blocks pad more cells than one
		// read-back may, and that refusal is the verdict, so the whole check answers it. Include
		// the parse's recorded padding: literal HTML can emit a table absent from the node-level
		// count.
		padding := 0
		for _, record := range l.recorded().blocks {
			if record.spanless < 0 {
				return false
			}
			padding += int(max(record.spanless, record.padding))
		}
		if padding > maxSpanCells {
			return false
		}
	default:
		return false
	}
	labels := l.footnoteKeys()
	padding := kept
	for _, index := range touched {
		if index < 0 || index >= len(after.Children) {
			return false
		}
		read := l.schemaContext().manifest.readBackBlock(after.Children[index], index, 0, labels)
		if read.read != nil || !read.asWritten {
			return false
		}
		padding += read.padding
		if padding > maxSpanCells {
			return false
		}
	}
	return true
}

// ReadsBack reports whether ReadBack of after succeeds, as the blocks say it: every block runs
// keeps reads back, which l recorded of the render that wrote it (blockReadsBack), every block
// it touched reads back, read now, and the cells their renderings pad together are within a
// read-back's budget, which is where ReadBack of a whole document refuses. Where the change is
// one the layout does not read, after is read back whole.
//
// runs is the change from before, the document l was recorded with, to after.
func (l *Layout) ReadsBack(before, after *Node, runs []BlockRun) bool {
	ok, decided := l.ReadsBackFromBlocks(before, after, runs)
	if decided {
		return ok
	}
	_, err := l.schemaContext().ReadBack(after)
	return err == nil
}

// ReadsBackFromBlocks is Layout.ReadsBack from the blocks, and whether they decide it. It runs no
// whole read-back: where decided is false, Layout.ReadsBack reads after back whole, which a caller
// holding only the blocks runs touched does on a whole read of its own. It decides nothing where
// the blocks cannot answer for the change (blocksDecide).
func (l *Layout) ReadsBackFromBlocks(before, after *Node, runs []BlockRun) (readsBack, decided bool) {
	if !l.blocksDecide(before, after, runs) {
		return false, false
	}
	touched, ok := l.touchedBlocks(runs)
	if !ok {
		return false, false
	}
	if l.HoldsDocumentTotals() {
		// As WriteReadsBackFromBlocks: the kept blocks' share is the totals less the records of the
		// blocks the change replaces or deletes, and every kept block reads back exactly where none
		// of the blocks the totals count as not reading back is kept.
		keptTotals, measured := l.keptTotals(runs)
		if !measured || keptTotals.Unrenderable != 0 {
			return false, false
		}
		if keptTotals.NotReadingBack != 0 {
			return false, true
		}
		return l.touchedReadBack(after, touched, int(keptTotals.ReadWritten))
	}
	if len(l.recorded().blocks) != len(l.ends) {
		return false, false
	}
	_, padding, ok := l.keptPadding(runs)
	if !ok {
		return false, false
	}
	kept := true
	old := 0
	for _, run := range runs {
		if run.Edit == BlockKept {
			for index := old; index < old+run.Blocks; index++ {
				kept = kept && l.recorded().blocks[index].flags&blockReadsBack != 0
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	if !kept {
		return false, true
	}
	return l.touchedReadBack(after, touched, padding)
}

// touchedReadBack is ReadsBackFromBlocks' verdict on the blocks a change touched, read back now,
// padding being the cells the blocks it kept pad.
func (l *Layout) touchedReadBack(after *Node, touched []int, padding int) (readsBack, decided bool) {
	labels := l.footnoteKeys()
	for _, index := range touched {
		if index < 0 || index >= len(after.Children) {
			return false, false
		}
		read := l.schemaContext().manifest.readBackBlock(after.Children[index], index, maxSpanCells, labels)
		if read.read != nil {
			return false, true
		}
		padding += read.padding
	}
	return padding <= maxSpanCells, true
}

// blocksDecide reports whether the blocks runs touched answer for a change from before, the
// document l records, to after: every block of before reads as its own bytes alone
// (measuredBlocks), and a change that replaces, deletes or writes a block defining a footnote label
// leaves the labels every kept block is read against as they stand (labelsStand). A kept block
// calling a label the change removes or adds reads otherwise, and only a whole read sees it.
func (l *Layout) blocksDecide(before, after *Node, runs []BlockRun) bool {
	if l == nil || !l.measuredBlocks || len(l.ends) != len(before.Children) {
		return false
	}
	touchesLabels := false
	old, index := 0, 0
	for _, run := range runs {
		if run.Edit != BlockInserted {
			if old+run.Blocks > len(l.ends) {
				return false
			}
			if run.Edit != BlockKept && (l.definesLabels(old, old+run.Blocks) || l.definesSources(old, old+run.Blocks)) {
				touchesLabels = true
			}
			old += run.Blocks
		}
		if run.Edit == BlockDeleted {
			continue
		}
		if run.Edit != BlockKept {
			if index+run.Blocks > len(after.Children) {
				return false
			}
			for _, block := range after.Children[index : index+run.Blocks] {
				touchesLabels = touchesLabels || holdsFootnoteDefinition(block)
			}
		}
		index += run.Blocks
	}
	return !touchesLabels || l.labelsStand(after, runs)
}

// labelsStand reports whether the change runs makes from l's document to after leaves its
// footnote labels as sets as they stand (sameLabels): the labels its nodes name (FootnoteLabels),
// which every block's render escapes against, and the labels its blocks' parses spell
// (SourceLabels), whose keys every block's parse reads its calls against - the sets a splice holds
// (causeLabelChanged). A kept block's labels are the ones l keeps for it, so no kept block is read.
// A written block's are read off its node and, spelled, off its own rendering's parse at its place
// (sourceLabelsAt), as a splice reads them; a block holding no definition defines none.
func (l *Layout) labelsStand(after *Node, runs []BlockRun) bool {
	labels, sources := keptLabels(l.labels, runs), keptLabels(l.sources, runs)
	m := l.schemaContext().manifest
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			index += run.Blocks
		case BlockChanged, BlockInserted:
			for _, block := range after.Children[index : index+run.Blocks] {
				if holdsFootnoteDefinition(block) {
					labels = append(labels, FootnoteDefinitionLabels(block)...)
					r, err := m.renderTree(&Node{Type: "doc", Children: []*Node{block}}, maxSpanCells, true, false)
					if err != nil {
						return false
					}
					sources = append(sources, sourceLabelsAt(r.b.String(), index == 0)...)
				}
				index++
			}
		}
	}
	return sameLabels(l.FootnoteLabels(), labels) && sameLabels(l.SourceLabels(), sources)
}

// keptLabels is the labels of records, a layout's per-block labels in block order (Layout.labels,
// Layout.sources), of the blocks runs keeps.
func keptLabels(records []blockLabels, runs []BlockRun) []string {
	var labels []string
	at, old := 0, 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		old += run.Blocks
		for ; at < len(records) && int(records[at].block) < old; at++ {
			if run.Edit == BlockKept {
				labels = append(labels, records[at].labels...)
			}
		}
	}
	return labels
}

// firstPlaceReads reports whether the blocks answer for the document's first place after runs:
// where the change gives the document another first block, neither that block nor a kept block it
// moves off the first place is a rule or front matter, whose bytes and reading depend on that place
// (a rule first is written from the whole document, and front matter reads as such only first).
// Every other block reads back as its own bytes alone at any place - a leading U+FEFF is written
// as a reference first and as itself elsewhere, and reads as the same text - so the verdict reads
// a written block at its place and a kept one from its record. A kept block's type is its node's
// where the edit read it, or its measured record's, and the blocks answer nothing where neither
// names it.
func (l *Layout) firstPlaceReads(before, after *Node, runs []BlockRun) bool {
	stands := func(typ string) bool { return typ != "" && typ != "hr" && typ != "frontmatter" }
	written := func() bool {
		return len(after.Children) > 0 && !after.Children[0].Unfilled() && stands(after.Children[0].Type)
	}
	switch runs[0].Edit {
	case BlockKept, BlockChanged:
		return true
	case BlockInserted:
		if !written() {
			return false
		}
		return len(runs) == 1 || runs[1].Edit != BlockKept || stands(l.recordedType(before, 0))
	case BlockDeleted:
		if len(runs) == 1 {
			return false
		}
		if runs[1].Edit == BlockKept {
			return stands(l.recordedType(before, runs[0].Blocks))
		}
		return written()
	}
	return false
}

// recordedType is the type of top-level block index of before: its node's where an edit read it,
// else the one l's measured record of it names, and "" where neither does.
func (l *Layout) recordedType(before *Node, index int) string {
	if index >= len(before.Children) {
		return ""
	}
	if block := before.Children[index]; !block.Unfilled() {
		return block.Type
	}
	if records := l.recorded(); len(records.blocks) == len(l.ends) {
		return records.blocks[index].typ
	}
	if l.HoldsDocumentTotals() {
		if block, measured := l.measuredAt(index); measured {
			return block.record.typ
		}
	}
	return ""
}

// AgreeWithReadBack is AgreeWithReadBack(before, doc, first, last, halves) read from the blocks:
// the blocks first to last, which a write changed, read back by themselves (readBackBlock)
// rather than with the whole document, and the spreads before already read back otherwise taken
// from those same blocks of before. l is the layout of before's whole render.
func (l *Layout) AgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	if out, decided := l.agreeWithReadBackFromBlocks(before, doc, first, last, halves); decided {
		return out
	}
	return l.schemaContext().AgreeWithReadBack(before, doc, first, last, halves)
}

// AgreeWithReadBackFromBlocks is Layout.AgreeWithReadBack where the blocks decide it, and whether
// they do. It runs no whole read-back: decided is false where the blocks cannot answer for the
// write (blocksDecide) and Layout.AgreeWithReadBack answers from the whole document, which a
// caller holding only the blocks first to last does on a whole read of its own.
//
// first and last are the window in doc, the document the write made; l records before, the
// document it was made from, whose blocks outside that window are doc's own blocks unchanged. So
// the window's last index in before is its index in doc less what the write added to the
// document's block count, which is the index the layout's own records are read by, and a write
// that inserts where it changes nothing names an empty window there. The window is undecided
// where before and the layout's records do not answer for one document.
//
// A top-level block of a sparse document no edit read (an unfilled stand-in) is left as it stands,
// copied into no new node and dropped by no half, as AgreeWithReadBack leaves one: the read-back
// of such a block refuses, so the answer is doc as it was.
func (l *Layout) AgreeWithReadBackFromBlocks(before, doc *SparseDocument, first, last int, halves bool) (*SparseDocument, bool) {
	out, decided := l.agreeWithReadBackFromBlocks(before.node(), doc.node(), first, last, halves)
	if !decided {
		return nil, false
	}
	return sparseDocument(out), true
}

func (l *Layout) agreeWithReadBackFromBlocks(before, doc *Node, first, last int, halves bool) (*Node, bool) {
	if first < 0 || last >= len(doc.Children) || last < first {
		return nil, false
	}
	// A half dropped from the window leaves its last index and the document's block count less
	// by the same, so the window's last index in before is the same before the halves as after.
	beforeLast := last - (len(doc.Children) - len(before.Children))
	if beforeLast < first-1 || beforeLast >= len(before.Children) {
		return nil, false
	}
	var runs []BlockRun
	for _, run := range []BlockRun{{Edit: BlockKept, Blocks: first}, {Edit: BlockDeleted, Blocks: beforeLast - first + 1}, {Edit: BlockInserted, Blocks: last - first + 1}, {Edit: BlockKept, Blocks: len(before.Children) - 1 - beforeLast}} {
		if run.Blocks > 0 {
			runs = append(runs, run)
		}
	}
	if !l.blocksDecide(before, doc, runs) || len(l.recorded().blocks) != len(l.ends) {
		return nil, false
	}
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for index := first; index <= last; index++ {
		if doc.Children[index].Unfilled() {
			continue
		}
		out.Children[index] = cloneNode(doc.Children[index])
	}
	if halves {
		kept := make([]*Node, 0, len(out.Children))
		written := l.schemaContext().manifest.writtenChildren(out)
		dropped := 0
		for index, child := range out.Children {
			changed := index >= first && index <= last && !child.Unfilled()
			if changed {
				l.schemaContext().manifest.dropUnwrittenHalves(child)
			}
			if changed && !slices.Contains(written, child) && child.ID() == "" {
				dropped++
				continue
			}
			kept = append(kept, child)
		}
		out.Children = kept
		last -= dropped
	}
	backs, ok := l.readBackWindow(out, first, last, beforeLast)
	if !ok {
		return out, true
	}
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known := l.staleSpreadsIn(before, first, beforeLast)
	for index := first; index <= last; index++ {
		window := &Node{Type: "doc", Children: []*Node{out.Children[index]}}
		back := &Node{Type: "doc", Children: backs[index-first]}
		l.schemaContext().manifest.spreadDifferences(window, back, 0, 0, func(node, read *Node) {
			id := node.ID()
			if previous, found := held[id]; found && previous.Equal(node) && (!known || stale[id]) {
				return
			}
			setListSpread(node, listSpread(read))
		})
	}
	return out, true
}

// agreeWithReadBackAt is the agreement a move makes of the lists it touched with how they read
// back (agreeAtTops), read from tops alone: the top-level blocks of doc holding a list the move
// changed, each read back by itself (readBackBlock) rather than with the whole document, the
// padding of every other block taken from l's records and the spreads before already read back
// otherwise from the same blocks of before. l records before, the document the move was made from.
//
// decided is false where these blocks cannot answer for the whole document: they cannot answer
// for the move (blocksDecide), the move changed the document's block count, or a touched block is
// one no edit read, in doc or in before. Where the document would not read back, the answer is doc
// as it stands, as agreeAtTops answers it.
func (l *Layout) agreeWithReadBackAt(before, doc *Node, tops [2]*Node) (*Node, bool) {
	var at [2]int
	count := 0
	for _, top := range tops {
		if top == nil {
			continue
		}
		index := childIndex(doc, top)
		if index == len(doc.Children) || count == 1 && at[0] == index {
			continue
		}
		at[count] = index
		count++
	}
	touched := at[:count]
	if len(touched) == 0 {
		return doc, true
	}
	if len(doc.Children) != len(before.Children) || !l.blocksDecide(before, doc, inPlaceRuns(len(before.Children), touched)) || len(l.recorded().blocks) != len(l.ends) {
		return nil, false
	}
	for _, index := range touched {
		if doc.Children[index].Unfilled() || before.Children[index].Unfilled() {
			return nil, false
		}
	}
	m := l.schemaContext().manifest
	padding := 0
	for index, record := range l.recorded().blocks {
		if slices.Contains(touched, index) {
			continue
		}
		if record.flags&blockReadsBack == 0 || record.written < 0 {
			return doc, true
		}
		padding += int(record.written)
	}
	labels := l.footnoteKeys()
	var backs [2][]*Node
	for at, index := range touched {
		read := m.readBackBlock(doc.Children[index], index, maxSpanCells, labels)
		if read.read != nil {
			return doc, true
		}
		padding += read.padding
		backs[at] = read.nodes
	}
	if padding > maxSpanCells {
		return doc, true
	}
	held := map[string]*Node{}
	stale := map[string]bool{}
	known := true
	for _, index := range touched {
		Walk(before.Children[index], func(node *Node) bool {
			if id := node.ID(); id != "" {
				held[id] = node
			}
			return true
		})
		spreads, read := l.staleSpreadsIn(before, index, index)
		known = known && read
		for id := range spreads {
			stale[id] = true
		}
	}
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for at, index := range touched {
		block := cloneNode(doc.Children[index])
		out.Children[index] = block
		window := &Node{Type: "doc", Children: []*Node{block}}
		back := &Node{Type: "doc", Children: backs[at]}
		m.spreadDifferences(window, back, 0, 0, func(node, read *Node) {
			id := node.ID()
			if previous, found := held[id]; found && previous.Equal(node) && (!known || stale[id]) {
				return
			}
			setListSpread(node, listSpread(read))
		})
	}
	return out, true
}

// inPlaceRuns is the runs of a change to a document of blocks top-level blocks that changes the
// blocks at changed in their places and keeps every other.
func inPlaceRuns(blocks int, changed []int) []BlockRun {
	var runs []BlockRun
	at := 0
	for _, index := range slices.Sorted(slices.Values(changed)) {
		if index > at {
			runs = append(runs, BlockRun{Edit: BlockKept, Blocks: index - at})
		}
		runs = AppendBlockRun(runs, BlockChanged, 1)
		at = index + 1
	}
	if blocks > at {
		runs = append(runs, BlockRun{Edit: BlockKept, Blocks: blocks - at})
	}
	return runs
}

// readBackWindow is the nodes each of doc's blocks first to last reads back as, and false when
// any block or the whole document would fail read-back. AgreeWithReadBack leaves the tree
// unchanged when the whole read-back fails.
//
// first to beforeLast is that same window in the document l records, whose blocks the padding of
// every block outside the window is read from; the two windows differ by what the write added to
// the document's block count, and beforeLast is first-1 where the write changed no block of it.
func (l *Layout) readBackWindow(doc *Node, first, last, beforeLast int) ([][]*Node, bool) {
	blocks := l.recorded().blocks
	if first < 0 || last >= len(doc.Children) || last < first-1 || beforeLast < first-1 || beforeLast >= len(blocks) {
		return nil, false
	}
	labels := l.footnoteKeys()
	padding := 0
	for index, record := range blocks {
		if index >= first && index <= beforeLast {
			continue
		}
		if record.flags&blockReadsBack == 0 && l.measuredBlocks {
			return nil, false
		}
		if record.written < 0 {
			return nil, false
		}
		padding += int(record.written)
	}
	backs := make([][]*Node, 0, last-first+1)
	for index := first; index <= last; index++ {
		read := l.schemaContext().manifest.readBackBlock(doc.Children[index], index, maxSpanCells, labels)
		if read.read != nil {
			return nil, false
		}
		padding += read.padding
		backs = append(backs, read.nodes)
	}
	if padding > maxSpanCells {
		return nil, false
	}
	return backs, true
}

// StaleSpreads is staleSpreads(before), the list and list-item spreads before's own rendering
// already reads back otherwise, read from its blocks: each block's own rendering parsed by
// itself, which gives the spread the whole parse gives it, since a list's looseness is its own
// markdown's and these are top-level blocks. known is whether before reads back at all, as
// ReadBack of the whole document answers it.
func (l *Layout) StaleSpreads(before *Node) (map[string]bool, bool) {
	if !l.blocksDecide(before, before, nil) || !l.BlocksMeasured() {
		return l.schemaContext().manifest.staleSpreads(before, nil)
	}
	return l.staleSpreadsIn(before, 0, len(before.Children)-1)
}

// staleSpreadsIn is StaleSpreads over before's blocks first to last alone: a write reads the
// spreads of the blocks it changed, which are the ids spreadDifferences visits there. A window
// holding no block of before, which a write that changed none of them leaves, answers no stale
// spread and leaves none unknown.
func (l *Layout) staleSpreadsIn(before *Node, first, last int) (map[string]bool, bool) {
	first, last = max(first, 0), min(last, len(before.Children)-1)
	backs, ok := l.readBackWindow(before, first, last, last)
	if !ok {
		return nil, false
	}
	stale := map[string]bool{}
	for index := first; index <= last; index++ {
		window := &Node{Type: "doc", Children: []*Node{before.Children[index]}}
		back := &Node{Type: "doc", Children: backs[index-first]}
		l.schemaContext().manifest.spreadDifferences(window, back, 0, 0, func(node, _ *Node) {
			stale[node.ID()] = true
		})
	}
	return stale, true
}
