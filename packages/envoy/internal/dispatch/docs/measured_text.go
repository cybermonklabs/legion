package docs

import (
	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (r *roomRendering) textFits(view *crdt.ApplyView, landing *messageLanding, earlier int64) bool {
	gone, withheld := map[crdt.SharedType]struct{}(nil), 0
	if landing != nil {
		gone, withheld = landing.gone, landing.withheld
	}
	before, after := r.textAround(view, gone)
	return int64(after-withheld) <= max(pmdoc.MaxDocumentBytes, int64(before)-earlier)
}

func (r *roomRendering) textAround(view *crdt.ApplyView, gone map[crdt.SharedType]struct{}) (textBefore, textAfter int) {
	r.paths.limitBlocks.Add(uint64(r.fragment.Len()))
	before := r.measuredBefore()
	after, _ := before.after(view, r.fragment, gone)
	if len(after.broken) == 0 && (r.rendering != nil || after.rendering != nil) {
		return before.size, after.size
	}
	if r.rendering == nil {
		return r.textBytes(), r.textBytes() + after.size - before.size
	}
	deleted := 0
	var scratch noteScratch
	view.EachDeleted(func(item crdt.DeletedItem) bool {
		if !item.Inserted {
			deleted += r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type)
		}
		return true
	})
	return before.size, max(after.size, before.size+r.messages.shown-deleted)
}

func (r *roomRendering) noteText(view *crdt.ApplyView) {
	before, content, valid, known := r.messages.last, r.messages.content, r.messages.valid, r.messages.known
	measured := 0
	switch {
	case r.rendering != nil:
		r.limit = nil
	case r.limit == nil:
		r.limit, measured = measureText(view, r.fragment), r.fragment.Len()
	default:
		r.limit, measured = r.limit.after(view, r.fragment, nil)
	}
	renders := r.rendering != nil || len(r.limit.broken) == 0 && r.limit.rendering != nil
	after := 0
	if r.rendering != nil {
		after = len(r.rendering.markdown)
	} else {
		after = r.limit.size
	}
	inserted := 0
	if known && !(valid && renders) {
		inserted, r.messages.growth = r.committedBytes(view)
	}
	switch {
	case renders:
		r.messages.floor = 0
	case !known:
		r.messages.floor = after
	case valid:
		r.messages.floor = before + inserted
	default:
		r.messages.floor += inserted
	}
	if known {
		switch {
		case valid && renders:
			r.messages.growth = int64(after - before)
		case !valid:
			r.messages.growth = int64(after - content)
		default:
			r.messages.growth = max(r.messages.growth, int64(after-before))
		}
		r.noteMessages(view)
	}
	r.messages.last, r.messages.content = r.textBytes(), after
	r.messages.valid, r.messages.known = renders, true
	r.messages.checked, r.messages.landing = false, nil
	r.paths.limitBlocks.Add(uint64(measured))
}

func (r *roomRendering) committedBytes(view *crdt.ApplyView) (inserted int, growth int64) {
	var scratch noteScratch
	view.EachCommittedInsert(func(item crdt.CommittedInsert) bool {
		inserted += insertedBytes(item.InsertedItem)
		growth += int64(r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type))
		return true
	})
	view.EachCommittedDelete(func(item crdt.DeletedItem) bool {
		growth -= int64(r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type))
		return true
	})
	return inserted, growth
}

func (r *roomRendering) shownItemBytes(scratch *noteScratch, parent crdt.SharedType, key string, content any, kind crdt.SharedType) int {
	if parent == nil {
		return 0
	}
	if _, visible := scratch.topLevelBlock(r.fragment, parent); !visible {
		return 0
	}
	return shownBytes(parent, key, content, kind)
}

func utf16Bytes(content string, offset, length uint64) int {
	if offset == 0 && length >= uint64(len(content)) {
		return len(content)
	}
	clocks := text.Encode16(content)
	start := min(offset, uint64(len(clocks)))
	end := min(start+length, uint64(len(clocks)))
	return len(text.Decode16(clocks[start:end]))
}

type measuredText struct {
	size      int
	rendering *layoutRendering
	blocks    []crdt.SharedType
	broken    map[crdt.SharedType]int
}

func (m *measuredText) sized() *measuredText {
	if m.rendering != nil {
		m.size = len(m.rendering.markdown)
	}
	for _, text := range m.broken {
		m.size += text
	}
	return m
}

func measureText(view *crdt.ApplyView, fragment *crdt.YXmlFragment) *measuredText {
	m := &measuredText{broken: make(map[crdt.SharedType]int)}
	var children []crdt.SharedType
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		block, _ := child.(crdt.SharedType)
		children = append(children, block)
		return true
	})
	if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
		if m.rendering = renderMeasured(tree); m.rendering != nil {
			m.blocks = children
			return m.sized()
		}
	}
	rendered := &pmdoc.Node{Type: "doc"}
	for _, block := range children {
		if tree := renderableBlock(view, block); tree != nil {
			m.blocks = append(m.blocks, block)
			rendered.Children = append(rendered.Children, tree)
		} else {
			m.broken[block] = brokenBytes(view, block)
		}
	}
	if len(m.blocks) > 0 {
		m.rendering = renderMeasured(rendered)
	}
	if m.rendering == nil {
		for _, block := range m.blocks {
			m.broken[block] = brokenBytes(view, block)
		}
		m.blocks = nil
	}
	return m.sized()
}

func (m *measuredText) after(view *crdt.ApplyView, fragment *crdt.YXmlFragment, gone map[crdt.SharedType]struct{}) (*measuredText, int) {
	var scratch noteScratch
	if _, inFragment := scratch.noteChanged(view, fragment); !inFragment {
		return m, 0
	}
	return m.afterChanges(view, fragment, gone, &scratch)
}

func (m *measuredText) afterChanges(view *crdt.ApplyView, fragment *crdt.YXmlFragment, gone map[crdt.SharedType]struct{}, scratch *noteScratch) (*measuredText, int) {
	if m.rendering == nil {
		return measureText(view, fragment), fragment.Len()
	}
	place := make(map[crdt.SharedType]int, len(m.blocks))
	for index, block := range m.blocks {
		place[block] = index
	}
	next := &measuredText{broken: make(map[crdt.SharedType]int)}
	trees := make(map[crdt.SharedType]*pmdoc.Node)
	var runs []pmdoc.BlockRun
	taken, read := 0, 0
	takeThrough := func(end int) {
		if end > taken {
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockDeleted, end-taken)
			taken = end
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		block, _ := child.(crdt.SharedType)
		if _, absent := gone[block]; absent {
			return true
		}
		_, changed := scratch.changed[block]
		at, rendered := place[block]
		if text, broken := m.broken[block]; broken && !changed {
			next.broken[block] = text
			return true
		}
		if changed || !rendered {
			read++
			tree := renderableBlock(view, block)
			if tree == nil {
				next.broken[block] = brokenBytes(view, block)
				return true
			}
			trees[block] = tree
		}
		edit := pmdoc.BlockInserted
		if rendered && at >= taken {
			takeThrough(at)
			taken = at + 1
			edit = pmdoc.BlockKept
			if changed {
				edit = pmdoc.BlockChanged
			}
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
		next.blocks = append(next.blocks, block)
		return true
	})
	takeThrough(len(m.blocks))
	markdown, offsets, layout, spliced := m.rendering.layout.Splice(m.rendering.markdown, m.rendering.offsets, runs, func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(next.blocks) {
			return nil, pmdoc.ErrSchema
		}
		if tree := trees[next.blocks[index]]; tree != nil {
			return tree, nil
		}
		element, _ := next.blocks[index].(*crdt.YXmlElement)
		return pmdoc.ReadBlockForRenderingInView(view, element)
	}, nil)
	if !spliced {
		return measureText(view, fragment), fragment.Len()
	}
	next.rendering = layoutRenderingWith(m.rendering.schema, markdown, offsets, layout)
	return next.sized(), read
}

func renderMeasured(tree *pmdoc.Node) *layoutRendering {
	schema := pmdoc.ServedSchema()
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		return nil
	}
	return layoutRenderingWith(schema, markdown, offsets, layout)
}

func renderableBlock(view *crdt.ApplyView, block crdt.SharedType) *pmdoc.Node {
	element, ok := block.(*crdt.YXmlElement)
	if !ok {
		return nil
	}
	tree, err := pmdoc.ReadBlockForRenderingInView(view, element)
	if err != nil {
		return nil
	}
	if _, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err != nil {
		return nil
	}
	return tree
}

func brokenBytes(view *crdt.ApplyView, block crdt.SharedType) int {
	return measureBlock(view, block, nil) + len("\n\n")
}
