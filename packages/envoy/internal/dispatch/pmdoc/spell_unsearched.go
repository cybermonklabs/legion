package pmdoc

// The unsearched renders write a document as the speller first writes it and search no further:
// each block holding a candidate with each of its nodes at the rung its speller starts it at, its
// seed (the rung its stored bytes wrote it at, source), its first lossy rung where no faithful rung
// of it reads back anywhere (untried), and otherwise its first choice, with no step and no restore,
// and the empty-code form decided once on that rendering. A block that reads back at that first
// reading is written as a spelling writes it, since neither steps nor restores it, so a rendering
// whose blocks all read back there is the one a spelling stores.

// RenderUnsearched is doc's rendering with each node of the five writers at its seed (the rung its
// stored bytes wrote it at, source) or its first choice, reading nothing back: it runs no search.
// A node no faithful rung of which reads back anywhere is written at its first lossy rung, as a
// spelling first writes it. It validates doc first.
func RenderUnsearched(doc *Node) (string, []BlockOffset, error) {
	r, _, err := renderUnsearched(doc, maxSpanCells, true, false, nil, &spellBudget{})
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.blockOffsets, nil
}

// RenderUnsearched is RenderUnsearched of d's tree, with its layout, without validating it again.
func (d ValidDocument) RenderUnsearched() (string, []BlockOffset, *Layout, error) {
	r, _, err := renderUnsearched(d.doc, maxSpanCells, false, true, nil, &spellBudget{})
	if err != nil {
		return "", nil, nil, err
	}
	return r.b.String(), r.blockOffsets, r.layout, nil
}

// RenderUnsearchedReading is d's RenderUnsearched that reads back, at its first reading, each
// top-level block of d that read names (by its index among d's top-level blocks; nil reads none):
// readsBack is false where one of them does not, and the bytes are still those written. A room's
// load and a socket's admission read every block; a commit's note reads the blocks it changed or
// inserted. A block holding no candidate is written as every render writes it and read nothing
// back, and a block that reads back otherwise only where none of its nodes stands, as the release
// before reads it (blockSpeller.innocent), reads back for a spelling too.
func (d ValidDocument) RenderUnsearchedReading(read func(index int) bool) (markdown string, offsets []BlockOffset, layout *Layout, readsBack bool, err error) {
	r, readsBack, err := renderUnsearched(d.doc, maxSpanCells, false, true, read, &spellBudget{})
	if err != nil {
		return "", nil, nil, false, err
	}
	return r.b.String(), r.blockOffsets, r.layout, readsBack, nil
}

// RenderUnsearched is b's Render running no search (RenderUnsearched), spending b's cells as Render
// does.
func (b *SpanBudget) RenderUnsearched(doc *Node) (string, error) {
	r, _, err := renderUnsearched(doc, b.cells, true, false, nil, &spellBudget{})
	if err != nil {
		return "", err
	}
	b.cells = r.spanBudget
	return r.b.String(), nil
}

// renderUnsearched is the unsearched rendering of doc, its tables' spans adding at most spanCells
// cells, validating doc where validate says and recording its layout where recordLayout says, and
// whether each candidate block read names reads back at its first reading, counted in budget.
func renderUnsearched(doc *Node, spanCells int, validate, recordLayout bool, read func(index int) bool, budget *spellBudget) (r *renderer, readsBack bool, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, validate); err != nil {
		return nil, false, err
	}
	if !HoldsCandidate(doc) {
		r, err := writeDocument(doc, spanCells, recordLayout, renderSpelled, nil)
		return r, err == nil, err
	}
	budget.unread = true
	s := newDocumentSpellerIn(doc, spanCells, recordLayout, budget)
	if err := s.settle(); err != nil {
		return nil, false, err
	}
	readsBack = true
	for index, b := range s.blocks {
		at := s.rendered[index]
		if b == nil || at < 0 || read == nil || !read(index) {
			continue
		}
		top := s.r.tops[at]
		back, err := unreadReadsBack(b, string(s.r.b.Bytes()[top.from:top.to]), at == 0, index == len(s.doc.Children)-1, s.notes)
		if err != nil {
			return nil, false, err
		}
		readsBack = readsBack && back
	}
	return s.r, readsBack, nil
}
