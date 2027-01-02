package pmdoc

import (
	"errors"
	"slices"
)

type storedReading struct {
	read       WrittenReadBack
	difference func() string
	found      []misread
}

func (s storedReading) misread() misread {
	switch {
	case s.difference == nil:
		return misread{}
	case len(s.found) > 0:
		return s.found[0].withReason()
	}
	return misread{kind: "doc", reason: s.difference()}
}

// ReadWhole reads markdown, the text that doc was rendered as, and answers what it makes. The answer
// says nothing where the text does not read back as doc.
func ReadWhole(doc *Node, markdown string) TextReading {
	reading, _ := ReadWholeBy(goText{markdown: markdown}, doc, markdown)
	return reading
}

// ReadWholeBy is ReadWhole by the reader of text. Its error is one that does not refuse markdown.
func ReadWholeBy(text StoredText, doc *Node, markdown string) (TextReading, error) {
	read, err := text.Read(markdown)
	switch {
	case errors.Is(err, ErrSchema):
		return TextReading{}, nil
	case err != nil:
		return TextReading{}, err
	case !readsAlike(asWritten(doc), read.Tree, skip{}):
		return TextReading{}, nil
	}
	return read.reading, nil
}

// StoredText reads and writes the Markdown of stored documents for RefuseMisreadStoredBy. An error
// that holds ErrSchema refuses the document or its text, and any other error ends the judgement.
// ReadAlone writes doc, which holds one block to judge, and reads that text back.
type StoredText interface {
	Read(markdown string) (WrittenReadBack, error)
	Write(doc *Node) (string, error)
	ReadAlone(doc *Node) error
}

// ReadBackAs is markdown as another reader than this package's read it: blocks, and what it counted.
func ReadBackAs(markdown string, blocks []*Node, counts TextCounts) WrittenReadBack {
	schema := ServedSchema()
	return WrittenReadBack{Markdown: markdown, Tree: documentOf(blocks), schema: schema, reading: readingOf(schema, markdown, textCounts{
		elements: counts.Elements, nodes: counts.Nodes, cells: counts.Cells,
	})}
}

type goText struct {
	markdown string
	kept     *WrittenReadBack
}

func (t goText) Read(markdown string) (WrittenReadBack, error) {
	if markdown != t.markdown {
		return readInto(markdown, nil)
	}
	return readInto(markdown, t.kept)
}

func (goText) Write(doc *Node) (string, error) { return Render(doc) }

func (goText) ReadAlone(doc *Node) error {
	_, err := readSpanless(doc)
	return err
}

func storedMisread(doc *Node, markdown string, kept *WrittenReadBack) (reading storedReading, refused error, err error) {
	return misreadAsWritten(goText{markdown, kept}, doc, nil, markdown)
}

func misreadAsWritten(text StoredText, doc, written *Node, markdown string) (reading storedReading, refused error, err error) {
	read, err := text.Read(markdown)
	if err != nil {
		err = renderedNesting(doc, err)
		if errors.Is(err, ErrSchema) {
			return storedReading{}, err, nil
		}
		return storedReading{}, nil, err
	}
	if written == nil {
		written = asWritten(doc)
	}
	reading = storedReading{read: read, difference: differenceOf(written, read.Tree, skip{})}
	if reading.difference != nil {
		reading.found = misreads(written, read.Tree, skip{})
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
	Reading TextReading
}

func RefuseMisreadStored(before *Node, previous string, after *Node, markdown string, kept *WrittenReadBack) (StoredVerdict, error) {
	return RefuseMisreadStoredBy(goText{markdown, kept}, before, previous, after, markdown)
}

// RefuseMisreadStoredBy is RefuseMisreadStored for a document whose text another reader and writer
// than this package's reads and writes.
func RefuseMisreadStoredBy(text StoredText, before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	reading, refused, err := misreadAsWritten(text, after, nil, markdown)
	switch {
	case err != nil:
		return StoredVerdict{}, err
	case refused != nil:
		return refusedStoredVerdict(text, before, previous, after, refused)
	case reading.difference == nil:
		return StoredVerdict{Reading: reading.read.reading}, nil
	}
	known, err := storedMisreadsOf(text, before, previous)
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
			verdict.Refusal, verdict.Block = refuseMisread(found.withReason(), nil, nil), found.id
		}
	}
	if len(reading.found) == 0 {
		verdict.Refusal = refuseMisread(reading.misread(), nil, nil)
	}
	return verdict, nil
}

func refusedStoredVerdict(text StoredText, before *Node, previous string, after *Node, refused error) (StoredVerdict, error) {
	if before == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	_, previousRefused, err := misreadAsWritten(text, before, nil, previous)
	if err != nil {
		return StoredVerdict{}, err
	}
	if previousRefused == nil {
		return StoredVerdict{Refusal: refuseMisread(misread{}, refused, nil)}, nil
	}
	rest, parts, blocking, err := setAside(text, after, refusedBefore(text, before))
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
	markdown, err := text.Write(rest)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict, err := RefuseMisreadStoredBy(text, before, previous, rest, markdown)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict.Excused = append(parts, verdict.Excused...)
	verdict.Reading = TextReading{}
	return verdict, nil
}

const setAsideText = "Set aside."

func setAside(text StoredText, doc *Node, excusable func(part *Node, refusal error) (bool, error)) (rest *Node, parts []StoredMisread, blocking string, err error) {
	rest = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: make([]*Node, 0, len(doc.Children))}
	for _, block := range doc.Children {
		refusal, err := refusedAlone(text, block)
		if err != nil {
			return nil, nil, "", err
		}
		if refusal == nil {
			rest.Children = append(rest.Children, block)
			continue
		}
		if !isTextblock(block.Type) {
			narrowed, inner, blocking, err := setAsideTextblocks(text, block, excusable)
			if err != nil || blocking != "" {
				return nil, nil, blocking, err
			}
			if len(inner) > 0 {
				again, err := refusedAlone(text, narrowed)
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

func setAsideTextblocks(text StoredText, node *Node, excusable func(part *Node, refusal error) (bool, error)) (*Node, []StoredMisread, string, error) {
	cell := node.Type == "table_header" || node.Type == "table_cell"
	if isTextblock(node.Type) || cell {
		refusal, err := refusedAlone(text, node)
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
		narrowed, inner, blocking, err := setAsideTextblocks(text, child, excusable)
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

func refusedAlone(text StoredText, node *Node) (refusal, err error) {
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
	alone := renderedNesting(node, text.ReadAlone(readAlone(node)))
	if alone == nil || errors.Is(alone, ErrSchema) {
		return alone, nil
	}
	return nil, alone
}

func refusedBefore(text StoredText, before *Node) func(part *Node, refusal error) (bool, error) {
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
		staleRefusal, err := refusedAlone(text, stale)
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

func storedMisreadsOf(text StoredText, before *Node, previous string) (*storedMisreads, error) {
	known := &storedMisreads{}
	if before == nil {
		return known, nil
	}
	reading, refused, err := misreadAsWritten(text, before, nil, previous)
	if err != nil {
		return known, err
	}
	if refused != nil {
		rest, _, _, err := setAside(text, before, anyRefusedPart)
		if err != nil || len(rest.Children) == 0 {
			return known, err
		}
		markdown, err := text.Write(rest)
		if err != nil {
			return known, err
		}
		if reading, refused, err = misreadAsWritten(text, rest, nil, markdown); err != nil || refused != nil {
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
	if !found.spread || !m.spreads[found.id] {
		return false
	}
	if m.before == nil {
		m.before, m.after = derivedByID(before), derivedByID(after)
	}
	previous, held := m.before[found.id]
	return held && previous.Equal(m.after[found.id])
}
