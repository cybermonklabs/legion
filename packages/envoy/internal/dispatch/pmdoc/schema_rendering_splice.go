package pmdoc

import (
	"context"
	"fmt"
	"strings"
	"weak"
)

// PrepareSplicedRendering carries the original-written witness from from and
// derives only holders whose exact source the existing splice already owns.
func (production *SchemaProduction) PrepareSplicedRendering(ctx context.Context, cell, from *SchemaRendering, runs []BlockRun, read func(int) (*Node, error), changed []int) error {
	return production.prepareSplicedRendering(ctx, cell, from, runs, read, changed, false, false, nil)
}

// PrepareCommittedSplicedRendering composes candidate facts after a room commit.
// If announcement preceded source preparation, it reads the committed rendering's
// current original holders, never the replaced or deleted source of from.
func (production *SchemaProduction) PrepareCommittedSplicedRendering(ctx context.Context, cell, from *SchemaRendering, runs []BlockRun, read func(int) (*Node, error), changed []int) error {
	if cell != nil && from != nil {
		cell.source = from.source
	}
	return production.prepareSplicedRendering(ctx, cell, from, runs, read, changed, false, true, nil)
}

// PrepareCommittedRendering preserves the original source interpretation before
// a newly rendered room cell is published or handed to another owner.
func (production *SchemaProduction) PrepareCommittedRendering(ctx context.Context, cell *SchemaRendering, source SchemaContext, read func(int) (*Node, error)) error {
	if cell != nil {
		cell.source = source
	}
	return production.PrepareRendering(ctx, cell, read)
}

// PrepareStrippedRendering preserves the stored reader's attribute-strip stage ordering.
func (production *SchemaProduction) PrepareStrippedRendering(ctx context.Context, cell, from *SchemaRendering, runs []BlockRun, read func(int) (*Node, error), changed []int, prepareSource func() error) error {
	return production.prepareSplicedRendering(ctx, cell, from, runs, read, changed, true, false, prepareSource)
}

func (production *SchemaProduction) prepareSplicedRendering(ctx context.Context, cell, from *SchemaRendering, runs []BlockRun, read func(int) (*Node, error), changed []int, stripped, committed bool, prepareSource func() error) error {
	if production == nil || cell == nil || from == nil {
		return nil
	}
	sourcePrepared := false
	prepare := func(candidate SchemaContext) (*SchemaRenderingFacts, error) {
		schemaLifecycle.Lock()
		prior := from.facts.Load()
		if transition := schemaLifecycle.current; transition != nil && transition.candidate.EqualEffective(candidate) {
			if held, ok := transition.prepared[weak.Make(from)]; ok && held.before == prior {
				prior = held.after
			}
		}
		if !prior.Context.EqualEffective(candidate) && production.transition != nil {
			if held, ok := production.transition.prepared[weak.Make(from)]; ok && held.before == from.facts.Load() && held.after.Context.EqualEffective(candidate) {
				prior = held.after
			}
		}
		schemaLifecycle.Unlock()
		if !prior.Context.EqualEffective(candidate) || candidate.originalWrittenRecords(prior.Layout) == nil {
			if committed {
				before := cell.facts.Load()
				layout, err := candidate.RefreshLayoutForSchema(before.Layout, cell.markdown, read)
				if err != nil {
					return nil, err
				}
				if layout == nil {
					return nil, fmt.Errorf("%w: the committed splice produced no layout", ErrSchema)
				}
				return &SchemaRenderingFacts{Context: candidate, Layout: layout, Tasks: layout.StoredTaskIDs()}, nil
			}
			if prepareSource != nil && !sourcePrepared {
				sourcePrepared = true
				if err := prepareSource(); err != nil {
					return nil, err
				}
				return nil, nil
			}
			return nil, fmt.Errorf("%w: the splice source has no prepared original-written counterpart", ErrSchema)
		}
		before := cell.facts.Load()
		layout, err := candidate.refreshSplicedLayout(before.Layout, cell.markdown, prior.Layout, runs, read, changed, stripped)
		if err != nil {
			return nil, err
		}
		return &SchemaRenderingFacts{Context: candidate, Layout: layout, Tasks: layout.StoredTaskIDs()}, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		schemaLifecycle.Lock()
		current, transition := CurrentSchemaContext(), schemaLifecycle.current
		before := cell.facts.Load()
		candidate := current
		if before.Context.EqualEffective(current) {
			if transition == nil {
				schemaLifecycle.Unlock()
				return nil
			}
			if held, ok := transition.prepared[weak.Make(cell)]; ok && held.before == before {
				schemaLifecycle.Unlock()
				return nil
			}
			candidate = transition.candidate
		}
		schemaLifecycle.Unlock()
		finish := observeSchemaPreparationForTest(true)
		scan, parse := ScanWork(), ParseWork()
		after, err := prepare(candidate)
		schemaLifecycleWork.scanBytes.Add(ScanWork() - scan)
		schemaLifecycleWork.parseBytes.Add(ParseWork() - parse)
		if finish != nil {
			finish()
		}
		if err != nil {
			return err
		}
		if after == nil {
			continue
		}
		schemaLifecycleWork.preparedByRequest.Add(1)
		schemaLifecycle.Lock()
		if cell.facts.Load() == before {
			if candidate.EqualEffective(CurrentSchemaContext()) {
				cell.facts.Store(after)
			} else if transition != nil && schemaLifecycle.current == transition && transition.candidate.EqualEffective(candidate) {
				transition.prepared[weak.Make(cell)] = preparedSchemaRendering{before: before, after: after}
			}
		}
		schemaLifecycle.Unlock()
	}
}

func (c SchemaContext) refreshSplicedLayout(next *Layout, markdown string, from *Layout, runs []BlockRun, read func(int) (*Node, error), again []int, stripped bool) (*Layout, error) {
	if next == nil {
		return nil, fmt.Errorf("%w: the splice produced no layout", ErrSchema)
	}
	old := c.originalWrittenRecords(from)
	if old == nil {
		return nil, fmt.Errorf("%w: the splice source has no original-written records", ErrSchema)
	}
	changed := make(map[int]*Node)
	oldIndex, index := 0, 0
	capture := func(at int) error {
		if _, held := changed[at]; held {
			return nil
		}
		block, err := read(at)
		if err != nil {
			return err
		}
		changed[at] = block
		return nil
	}
	for _, run := range runs {
		for range run.Blocks {
			switch run.Edit {
			case BlockDeleted:
				oldIndex++
			case BlockKept:
				if (oldIndex == 0) != (index == 0) {
					if err := capture(index); err != nil {
						return nil, err
					}
				}
				oldIndex++
				index++
			case BlockChanged, BlockInserted:
				if err := capture(index); err != nil {
					return nil, err
				}
				if run.Edit == BlockChanged {
					oldIndex++
				}
				index++
			}
		}
	}
	for _, at := range again {
		if err := capture(at); err != nil {
			return nil, err
		}
	}
	witness, err := c.refreshWitnessForSplice(next, markdown, runs, changed, old)
	if err != nil {
		return nil, err
	}
	out := *next
	out.records = &layoutRecords{}
	if measured := next.measuredRecords(); measured != nil {
		out.records.measured.Store(witness.apply(measured))
	} else {
		out.records.witness.Store(witness)
		if next.partial != nil {
			out.partial = &partialRecords{blocks: make(map[int]measuredBlock, len(next.partial.blocks))}
			storedAt, elementsAt := 0, 0
			for index, record := range witness.records.blocks {
				block := measuredBlock{record: record}
				for _, stored := range takeBlock(witness.records.stored, &storedAt, func(record blockStored) int32 { return record.block }, index) {
					block.stored = stored
				}
				for _, elements := range takeBlock(witness.records.uncreatable, &elementsAt, func(record blockElements) int32 { return record.block }, index) {
					block.elements = elements.elements
				}
				out.partial.totals.add(block, next.writtenAt(index), 1)
				if _, held := next.partial.blocks[index]; held {
					out.partial.blocks[index] = block
				}
			}
		}
	}
	out.stampedStored = nil
	if stripped {
		if from.tasks == nil {
			return nil, fmt.Errorf("%w: the stripped source has no stored task inventory", ErrSchema)
		}
		tasks := &storedTaskInventory{blocks: make([]blockTaskIDs, 0, len(from.tasks.blocks)), schema: from.tasks.schema, manifest: from.tasks.manifest, spelling: strings.Contains(markdown, "plan_task")}
		at, changedAt := 0, 0
		for index := range out.ends {
			kept := takeBlock(from.tasks.blocks, &at, func(block blockTaskIDs) int32 { return block.block }, index)
			for changedAt < len(again) && again[changedAt] < index {
				changedAt++
			}
			if changedAt < len(again) && again[changedAt] == index {
				own := markdown[out.start(index):out.ends[index]]
				if strings.Contains(own, "plan_task") {
					ids, refused := c.readStoredBlockTaskIDs(own, index == 0, out.footnoteKeys())
					tasks.blocks = append(tasks.blocks, blockTaskIDs{block: int32(index), ids: ids, refused: refused})
				}
			} else {
				tasks.blocks = append(tasks.blocks, kept...)
			}
		}
		tasks.blocks = exactTaskBlocks(tasks.blocks)
		out.tasks = tasks
		return c.refreshSplicedCarryLayout(out.WithAttributeStrippedStoredTaskIDs(from, markdown, again), from, markdown, runs, changed)
	}
	c.recordTaskIDs(&out, markdown)
	return c.refreshSplicedCarryLayout(&out, from, markdown, runs, changed)
}

func (c SchemaContext) originalWrittenRecords(layout *Layout) *blockRecords {
	if layout == nil {
		return nil
	}
	if measured := layout.measuredRecords(); measured != nil {
		return measured
	}
	if layout.records != nil {
		if witness := layout.records.witness.Load(); witness != nil && witness.context.EqualEffective(c) {
			return witness.records
		}
	}
	return nil
}
