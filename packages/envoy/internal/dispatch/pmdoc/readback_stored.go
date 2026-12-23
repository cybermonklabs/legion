package pmdoc

import (
	"errors"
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
	read, err := readStored(doc, markdown)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return storedReading{}, err, nil
		}
		return storedReading{}, nil, err
	}
	written := asWritten(doc)
	reading = storedReading{read: read, difference: readDifference(written, read.Tree, skip{})}
	if reading.difference != "" {
		reading.found = misreads(written, read.Tree, skip{})
	}
	return reading, nil, nil
}

// StoredMisread identifies a stale difference without quoting the document.
type StoredMisread struct {
	Block, Kind string
}

// StoredVerdict is the upload-equivalent verdict on an edit's stored text.
// Block identifies the refused block, and Excused lists differences already present.
type StoredVerdict struct {
	Refusal error
	Block   string
	Excused []StoredMisread
}

// RefuseMisreadStored judges markdown, the text an edit will store as after, as an upload of it is
// judged. Where the parser reads markdown, a block that reads back otherwise is excused only where
// it is the same difference under the same block id as in previous, the text before held as, or a
// stale spread kept on an unchanged item; where previous itself is refused, those differences are
// read from before with its refused parts set aside (storedMisreadsOf). Where the parser refuses
// markdown, only the parts of after refused alone under the same id and class before are excused,
// and every other part, inside the block that holds them included, is judged
// (refusedStoredVerdict). before's block ids are those after holds the same blocks under, so a
// caller that stamped ids on the blocks it found without one passes the tree it stamped. A nil
// before excuses nothing, and non-schema errors remain errors.
func RefuseMisreadStored(before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	reading, refused, err := storedMisread(after, markdown)
	switch {
	case err != nil:
		return StoredVerdict{}, err
	case refused != nil:
		return refusedStoredVerdict(before, previous, after, refused)
	case reading.difference == "":
		return StoredVerdict{}, nil
	}
	known, err := storedMisreadsOf(before, previous)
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

func refusedStoredVerdict(before *Node, previous string, after *Node, refused error) (StoredVerdict, error) {
	if before == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	_, previousRefused, err := storedMisread(before, previous)
	if err != nil {
		return StoredVerdict{}, err
	}
	if previousRefused == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	rest, parts, blocking, err := setAside(after, refusedBefore(before))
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
	markdown, err := Render(rest)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict, err := RefuseMisreadStored(before, previous, rest, markdown)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict.Excused = append(parts, verdict.Excused...)
	return verdict, nil
}

const setAsideText = "Set aside."

func setAside(doc *Node, excusable func(part *Node, refusal error) (bool, error)) (rest *Node, parts []StoredMisread, blocking string, err error) {
	rest = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: make([]*Node, 0, len(doc.Children))}
	for _, block := range doc.Children {
		refusal, err := refusedAlone(block)
		if err != nil {
			return nil, nil, "", err
		}
		if refusal == nil {
			rest.Children = append(rest.Children, block)
			continue
		}
		if !isTextblock(block.Type) {
			narrowed, inner, blocking, err := setAsideTextblocks(block, excusable)
			if err != nil || blocking != "" {
				return nil, nil, blocking, err
			}
			if len(inner) > 0 {
				again, err := refusedAlone(narrowed)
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

func setAsideTextblocks(node *Node, excusable func(part *Node, refusal error) (bool, error)) (*Node, []StoredMisread, string, error) {
	cell := node.Type == "table_header" || node.Type == "table_cell"
	if isTextblock(node.Type) || cell {
		refusal, err := refusedAlone(node)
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
		narrowed, inner, blocking, err := setAsideTextblocks(child, excusable)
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

func refusedAlone(node *Node) (refusal, err error) {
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
	alone := ReadBackBlock(node).Read
	if alone == nil || errors.Is(alone, ErrSchema) {
		return alone, nil
	}
	return nil, alone
}

func refusedBefore(before *Node) func(part *Node, refusal error) (bool, error) {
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
		staleRefusal, err := refusedAlone(stale)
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

func storedMisreadsOf(before *Node, previous string) (*storedMisreads, error) {
	known := &storedMisreads{}
	if before == nil {
		return known, nil
	}
	reading, refused, err := storedMisread(before, previous)
	if err != nil {
		return known, err
	}
	if refused != nil {
		rest, _, _, err := setAside(before, anyRefusedPart)
		if err != nil || len(rest.Children) == 0 {
			return known, err
		}
		markdown, err := Render(rest)
		if err != nil {
			return known, err
		}
		if reading, refused, err = storedMisread(rest, markdown); err != nil || refused != nil {
			return known, err
		}
		before = rest
	}
	known.same = make(map[sameMisread]bool, len(reading.found))
	for _, stale := range reading.found {
		known.same[sameMisread{stale.id, stale.differs}] = true
	}
	known.spreads = spreadIDs(before, reading.read.Tree)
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
