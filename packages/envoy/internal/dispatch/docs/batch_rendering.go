package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const wholeCauseNoRendering = "no held rendering"
const wholeCauseOutsideSchema = "a typed block without an id"

func (w *liveWrite) spliceInto() (*layoutRendering, string) {
	held := w.pointRendering
	if written := w.rendered; written != nil {
		if written.layout == nil {
			return nil, wholeCauseNoRendering
		}
		held = layoutRenderingWith(written.schema, written.markdown, written.offsets, written.layout)
	}
	if held == nil {
		return nil, wholeCauseNoRendering
	}
	if !held.madeUnder(pmdoc.ServedSchema()) {
		return nil, wholeCauseSchemaInstall
	}
	return held, ""
}

func loadHeldTotals(ctx context.Context, id string, write *liveWrite) error {
	if write == nil {
		return nil
	}
	held, _ := write.spliceInto()
	if held == nil || held.layout == nil || held.layout.BlocksMeasured() || held.layout.HoldsDocumentTotals() {
		return nil
	}
	if write.totals != nil && write.totals.markdown == held.markdown && write.totals.schema == held.schema {
		return nil
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	totals, stored, err := readStoredTotals(ctx, tx, id, held.markdown, held.schema)
	if err != nil || !stored {
		return err
	}
	write.totals = &heldTotals{markdown: held.markdown, schema: held.schema, totals: totals}
	return nil
}

func heldBatchLayout(write *liveWrite) (*pmdoc.Layout, string) {
	if write == nil {
		return nil, ""
	}
	held, _ := write.spliceInto()
	if held == nil {
		return nil, ""
	}
	layout := held.layout.ForEdit()
	if !layout.BlocksMeasured() && !layout.HoldsDocumentTotals() && write.totals != nil && write.totals.markdown == held.markdown && write.totals.schema == layout.Schema() {
		layout = layout.WithDocumentTotals(write.totals.totals)
	}
	write.batchLayout, write.totalsCause, write.indexHeld = layout, held.totalsCause, held.indexHeld
	return layout, held.markdown
}

func (p *renderPathCounts) countBatchStart(write *liveWrite, held *pmdoc.Layout) {
	switch {
	case held == nil:
		p.beforeRendered.Add(1)
	case write.rendered != nil:
		p.beforeFromWrite.Add(1)
	default:
		p.beforeFromRoom.Add(1)
	}
}

func measureOwedIndexTotals(batch *sparseBatch, write *liveWrite) error {
	layout := batch.layout
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() || batch.census.StrictReaderRefuses() {
		return nil
	}
	if write != nil && !write.owedIndex && !write.totalsMeasured {
		site, cause := indexWholeSite, wholeCauseOwedIndex
		if write.indexHeld {
			site, cause = totalsWholeSite, write.totalsCause
		}
		if write.scope != nil {
			write.scope.countWhole(site, cause)
		}
	}
	if err := batch.fillAll(); err != nil {
		return err
	}
	measured, err := layout.WithMeasuredTotals(batch.markdown, func(index int) (*pmdoc.Node, error) {
		block, _ := batch.doc.Block(index)
		return block, nil
	})
	if err != nil {
		return err
	}
	batch.layout = measured
	if write != nil {
		write.batchLayout = measured
		if write.indexHeld {
			write.totalsMeasured = true
		} else {
			write.owedIndex = true
		}
	}
	return nil
}

func spliceWritten(held *layoutRendering, missing string, sparse *sparseBatch, after *pmdoc.SparseDocument) (*renderedTree, string) {
	if held == nil || held.layout == nil {
		return nil, missing
	}
	if sparse.census.StrictReaderRefuses() {
		return nil, wholeCauseRefusedContent
	}
	runs, _ := sparse.runs(after)
	layout := held.layout
	if sparse.layout.SameRendering(layout) {
		layout = sparse.layout
	}
	markdown, offsets, next, ok, cause, again := layout.AgentSplice(held.markdown, held.offsets, runs, sparse.spliceRead(after), func(index int) (*pmdoc.Node, error) {
		block, _ := sparse.doc.Block(index)
		return block, nil
	})
	if !ok {
		return nil, cause
	}
	index := 0
	record := func(index int) {
		block, read := after.Block(index)
		if read {
			sparse.write.blockWork().renderedBlock(block.ID(), "")
		}
	}
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockDeleted:
		case pmdoc.BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				record(index)
				index++
			}
		}
	}
	for _, index := range again {
		record(index)
	}
	return &renderedTree{document: after, markdown: markdown, offsets: offsets, layout: next, schema: held.schema}, ""
}

func renderedAskBlockIDs(doc *pmdoc.SparseDocument, held *layoutRendering) map[string]struct{} {
	ids := map[string]struct{}{}
	if held != nil {
		for _, offset := range held.offsets {
			if pmdoc.TypeWaitsOnPerson(offset.Type) {
				ids[offset.ID] = struct{}{}
			}
		}
	}
	doc.WalkRead(func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			ids[node.ID()] = struct{}{}
		}
		return true
	})
	return ids
}
