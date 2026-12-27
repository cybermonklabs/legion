package pmdoc

import (
	"errors"
	"fmt"
	"slices"
)

type storedReading struct {
	read       WrittenReadBack
	difference string
	found      []misread
}

func (s storedReading) misread() misread {
	switch {
	case s.difference == "":
		return misread{}
	case len(s.found) > 0:
		return s.found[0]
	}
	return misread{kind: "doc", reason: s.difference}
}

func storedMisread(doc *Node, markdown string) (reading storedReading, refused error, err error) {
	return active.Load().storedMisread(doc, markdown)
}

func (m *compiledManifest) storedMisread(doc *Node, markdown string) (reading storedReading, refused error, err error) {
	read, err := m.readStored(doc, markdown)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return storedReading{}, err, nil
		}
		return storedReading{}, nil, err
	}
	written := asWritten(doc)
	reading = storedReading{read: read, difference: m.readDifference(written, read.Tree, skip{})}
	if reading.difference != "" {
		m.collectMisreads(written, read.Tree, skip{}, &reading.found)
	}
	return reading, nil, nil
}

type StoredMisread struct {
	Block, Kind string
}

type StoredVerdict struct {
	Refusal error
	Block   string
	Excused []StoredMisread
}

func RefuseMisreadStored(before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	return CurrentSchemaContext().RefuseMisreadStored(before, previous, after, markdown)
}

// RefuseMisreadStored judges stored bytes under this captured context.
func (c SchemaContext) RefuseMisreadStored(before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	return c.RefuseMisreadStoredCounting(before, previous, after, markdown, nil)
}

// RefuseMisreadStoredCounting is RefuseMisreadStored telling count of each whole render it makes.
func (c SchemaContext) RefuseMisreadStoredCounting(before *Node, previous string, after *Node, markdown string, count WholeRenderCount) (StoredVerdict, error) {
	if c.manifest == nil {
		return StoredVerdict{}, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.refuseMisreadStored(before, previous, after, markdown, count)
}

func (m *compiledManifest) refuseMisreadStored(before *Node, previous string, after *Node, markdown string, count WholeRenderCount) (StoredVerdict, error) {
	reading, refused, err := m.storedMisread(after, markdown)
	switch {
	case err != nil:
		return StoredVerdict{}, err
	case refused != nil:
		return m.refusedStoredVerdict(before, previous, after, refused, count)
	case reading.difference == "":
		return StoredVerdict{}, nil
	}
	known, err := m.storedMisreadsOf(before, previous, count)
	if err != nil {
		return StoredVerdict{}, err
	}
	var verdict StoredVerdict
	for _, found := range reading.found {
		if found.id != "" && (known.same[sameMisread{found.id, found.differs}] || known.keptSpread(found, before, after)) {
			verdict.Excused = append(verdict.Excused, StoredMisread{Block: found.id, Kind: found.kind})
			continue
		}
		if verdict.Refusal == nil {
			verdict.Refusal, verdict.Block = refuseMisread(found, nil, nil), found.id
		}
	}
	if len(reading.found) == 0 {
		verdict.Refusal = refuseMisread(reading.misread(), nil, nil)
	}
	return verdict, nil
}

func (m *compiledManifest) refusedStoredVerdict(before *Node, previous string, after *Node, refused error, count WholeRenderCount) (StoredVerdict, error) {
	if before == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	_, previousRefused, err := m.storedMisread(before, previous)
	if err != nil {
		return StoredVerdict{}, err
	}
	if previousRefused == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	rest, parts, blocking, err := m.setAside(after, m.refusedBefore(before))
	if err != nil {
		return StoredVerdict{}, err
	}
	whole := storedRefusalClass(refused)
	if blocking != "" || !slices.ContainsFunc(parts, func(part StoredMisread) bool { return part.Kind == whole }) {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil), Block: blocking}, nil
	}
	if len(rest.Children) == 0 {
		return StoredVerdict{Excused: parts}, nil
	}
	rendered, err := m.renderDocumentCounting(count, rest, maxSpanCells, true, false)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict, err := m.refuseMisreadStored(before, previous, rest, rendered.b.String(), count)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict.Excused = append(parts, verdict.Excused...)
	return verdict, nil
}

const setAsideText = "Set aside."

func (m *compiledManifest) setAside(doc *Node, excusable func(part *Node, refusal error) (bool, error)) (rest *Node, parts []StoredMisread, blocking string, err error) {
	rest = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: make([]*Node, 0, len(doc.Children))}
	for _, block := range doc.Children {
		refusal, err := m.refusedAlone(block)
		if err != nil {
			return nil, nil, "", err
		}
		if refusal == nil {
			rest.Children = append(rest.Children, block)
			continue
		}
		if !isTextblock(block.Type) {
			narrowed, inner, blocking, err := m.setAsideTextblocks(block, excusable)
			if err != nil || blocking != "" {
				return nil, nil, blocking, err
			}
			if len(inner) > 0 {
				again, err := m.refusedAlone(narrowed)
				if err != nil {
					return nil, nil, "", err
				}
				if again == nil {
					rest.Children = append(rest.Children, narrowed)
					parts = append(parts, inner...)
					continue
				}
			}
		}
		if ok, err := excusable(block, refusal); err != nil || !ok {
			return nil, nil, block.ID(), err
		}
		parts = append(parts, StoredMisread{Block: block.ID(), Kind: storedRefusalClass(refusal)})
	}
	return rest, parts, "", nil
}

func (m *compiledManifest) setAsideTextblocks(node *Node, excusable func(part *Node, refusal error) (bool, error)) (*Node, []StoredMisread, string, error) {
	cell := node.Type == "table_header" || node.Type == "table_cell"
	if isTextblock(node.Type) || cell {
		refusal, err := m.refusedAlone(node)
		if err != nil || refusal == nil {
			return node, nil, "", err
		}
		if ok, err := excusable(node, refusal); err != nil || !ok {
			return nil, nil, node.ID(), err
		}
		attrs := Attrs{BlockID: node.Attrs.BlockID}
		switch node.Type {
		case "heading":
			attrs.Core = HeadingAttrs{Level: Some(float64(HeadingLevel(node)))}
		case "code_block":
			attrs.Core = CodeBlockAttrs{Language: Null[string]()}
		}
		children := []*Node{{Type: "text", Text: setAsideText}}
		if cell {
			attrs = node.Attrs
			children = []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: node.Children[0].Attrs.BlockID}, Children: children}}
		}
		setAsideNode := &Node{Type: node.Type, Attrs: attrs, Children: children}
		return setAsideNode, []StoredMisread{{Block: node.ID(), Kind: storedRefusalClass(refusal)}}, "", nil
	}
	out := node
	var parts []StoredMisread
	for index, child := range node.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		narrowed, inner, blocking, err := m.setAsideTextblocks(child, excusable)
		if err != nil || blocking != "" {
			return nil, nil, blocking, err
		}
		if narrowed == child {
			continue
		}
		if out == node {
			out = &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: slices.Clone(node.Children)}
		}
		out.Children[index] = narrowed
		parts = append(parts, inner...)
	}
	return out, parts, "", nil
}

func (m *compiledManifest) refusedAlone(node *Node) (refusal, err error) {
	if node.Type == "table_header" || node.Type == "table_cell" {
		other := &Node{Type: "table_cell", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: setAsideText}}}}}
		header, body := node, other
		if node.Type == "table_cell" {
			other.Type = "table_header"
			header, body = other, node
		}
		node = &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{header}},
			{Type: "table_row", Children: []*Node{body}},
		}}
	}
	alone := m.readBackBlockAlone(node).Read
	if alone == nil || errors.Is(alone, ErrSchema) {
		return alone, nil
	}
	return nil, alone
}

func (m *compiledManifest) refusedBefore(before *Node) func(part *Node, refusal error) (bool, error) {
	var held map[string]*Node
	return func(part *Node, refusal error) (bool, error) {
		id := part.ID()
		if id == "" {
			return false, nil
		}
		if held == nil {
			held = map[string]*Node{}
			Walk(before, func(node *Node) bool {
				if id := node.ID(); id != "" && node.Type != "doc" && !isInlineNodeType(node.Type) {
					held[id] = node
				}
				return true
			})
		}
		stale, ok := held[id]
		if !ok {
			return false, nil
		}
		staleRefusal, err := m.refusedAlone(stale)
		if err != nil || staleRefusal == nil {
			return false, err
		}
		return storedRefusalClass(staleRefusal) == storedRefusalClass(refusal), nil
	}
}

func anyRefusedPart(*Node, error) (bool, error) { return true, nil }

func storedRefusalClass(err error) string {
	for _, class := range [...]error{ErrTablePadding, ErrBlockHTML, ErrMarkNotAllowed, ErrUnknownElement, ErrBlockPointer, ErrMisreadRendering, ErrRenderingRefused, ErrSchema} {
		if errors.Is(err, class) {
			return class.Error()
		}
	}
	return ""
}

type storedMisreads struct {
	same          map[sameMisread]bool
	spreads       map[string]bool
	before, after map[string]*Node
}

func (m *compiledManifest) storedMisreadsOf(before *Node, previous string, count WholeRenderCount) (*storedMisreads, error) {
	known := &storedMisreads{}
	if before == nil {
		return known, nil
	}
	reading, refused, err := m.storedMisread(before, previous)
	if err != nil {
		return known, err
	}
	if refused != nil {
		rest, _, _, err := m.setAside(before, anyRefusedPart)
		if err != nil || len(rest.Children) == 0 {
			return known, err
		}
		rendered, err := m.renderDocumentCounting(count, rest, maxSpanCells, true, false)
		if err != nil {
			return known, err
		}
		if reading, refused, err = m.storedMisread(rest, rendered.b.String()); err != nil || refused != nil {
			return known, err
		}
		before = rest
	}
	known.same = make(map[sameMisread]bool, len(reading.found))
	for _, stale := range reading.found {
		known.same[sameMisread{stale.id, stale.differs}] = true
	}
	known.spreads = m.spreadIDs(before, reading.read.Tree)
	return known, nil
}

func (m *storedMisreads) keptSpread(found misread, before, after *Node) bool {
	if !found.spreadAlone || !m.spreads[found.id] {
		return false
	}
	if m.before == nil {
		m.before, m.after = derivedByID(before), derivedByID(after)
	}
	previous, held := m.before[found.id]
	return held && previous.Equal(m.after[found.id])
}
