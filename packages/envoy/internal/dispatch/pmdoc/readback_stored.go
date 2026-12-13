package pmdoc

import (
	"errors"
	"slices"
)

// storedReading records both the whole-document difference and its identified blocks.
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

// storedMisread compares the exact stored text with the tree it was written from.
// Uploads and edits use this same comparison, including text, marks and attributes.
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
// read from before with its refused parts set aside (storedMisreadsOf). A textblock the write path
// stores as its third tier stores a text (R1 of INFRA-4848), which the rule reads back otherwise in
// its links alone and the base reader reads back as after holds it, is no misread, as it is none to
// an upload's judge of that tier (baseStoredTextblocks); any other difference in it is still one.
// Where the parser refuses markdown, only the parts of after refused alone under the same id and
// class before are excused, and every other part, inside the block that holds them included, is
// judged (refusedStoredVerdict). before's block ids are those after holds the same blocks under,
// so a caller that stamped ids on the blocks it found without one passes the tree it stamped. A
// nil before excuses nothing, and non-schema errors remain errors.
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
	baseStored, err := baseStoredTextblocks(after, reading.read.Tree, markdown)
	if err != nil {
		return StoredVerdict{}, err
	}
	var verdict StoredVerdict
	for _, found := range reading.found {
		if found.id != "" && baseStored[found.id] == found.kind {
			continue
		}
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

// baseStoredTextblocks is each textblock of after that markdown, after's rendering, holds as the
// write path's third tier stores a text (baseStoredTier): back, the rule's reading of markdown,
// reads it otherwise than after holds it, in its links alone, and the base reader's reading of the
// same markdown (parseRenderingAsBase) reads it as after holds it, which is how the upload's judge
// of that tier reads it (readBackEither). Each is named by its block id, with the kind of the
// misread misreads finds it as, so that misread alone is not refused; a textblock with no id is
// none of them. It is nil where the base reader refuses markdown or its blocks do not pair with
// after's, and any error but a refusal is the error.
func baseStoredTextblocks(after, back *Node, markdown string) (map[string]string, error) {
	base, err := parseRenderingAsBase(markdown)
	if err != nil {
		return nil, notRefusal(err)
	}
	var triples []textblockReadings
	if !pairTextblocks(after, back, base, &triples) {
		return nil, nil
	}
	var kinds map[string]string
	for _, triple := range triples {
		written := asWritten(triple.tree).Children
		if triple.tree.ID() == "" || inlineEqual(written, triple.back.Children) || !inlineEqual(written, triple.base.Children) ||
			!inlineEqual(withoutLinks(written), withoutLinks(triple.back.Children)) {
			continue
		}
		if kinds == nil {
			kinds = map[string]string{}
		}
		kinds[triple.tree.ID()] = triple.tree.Type + " text"
	}
	return kinds, nil
}

// refusedStoredVerdict is RefuseMisreadStored's verdict on a stored text the parser refuses
// (refused). The refusal is excused only where previous was refused too, every part of after the
// parser refuses alone was refused alone under the same id and class before (setAside,
// refusedBefore), and one of those parts explains the whole refusal. The parser then reads
// nothing of the text, so the rest is judged as a stored text of its own: after with those parts
// set aside, rendered, against before and previous, whose refused parts storedMisreadsOf sets
// aside the same way.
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

// setAsideText is the content a set-aside textblock is written with (setAside): plain words, which
// every reader reads back as written.
const setAsideText = "Set aside."

// setAside is doc with each part the parser refuses alone set aside, and those parts, each by its
// block id and refusal class (storedRefusalClass). Inside a refused document-level container,
// textblocks and table cells are checked by setAsideTextblocks; cells keep their table context.
// An excused textblock keeps its type, block id and safe heading level, but no refused content or
// code language. An excused cell keeps its place with a safe paragraph. The remaining container is
// read again, so its other parts are judged. A document-level textblock, or a container still
// refused after narrowing, is taken out whole only if excusable permits it. blocking is the block
// id of the first part that may not be excused; then rest and parts say nothing.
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

// setAsideTextblocks replaces excusable, refused textblocks at any depth inside node with safe
// placeholders. A table cell is checked as one cell in a table, not as its paragraph at document
// level: inline HTML is valid in a cell. No other cell is hidden by setting that cell aside, and
// the enclosing table and container are read again. node is shared where nothing changes;
// blocking is as setAside's.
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

// refusedAlone is the parser's refusal of node read back on its own (ReadBackBlock), nil where it
// reads; any error other than a refusal (ErrSchema) is the error. A table cell is read in a
// one-column table, retaining whether it is a header or a body cell. Its paragraph cannot stand
// alone here: refuseBlocks reads a table cell as inline content, not a document-level paragraph.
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

// refusedBefore is setAside's excusable for a write over before: a part of what the write leaves
// may be set aside only where before holds a block under its id, at any depth, that the parser
// refused alone with the same refusal class. A part with no id is no part before held.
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

// anyRefusedPart is setAside's excusable for a text read only for the differences it held before
// a write (storedMisreadsOf): every part the parser refuses alone is set aside.
func anyRefusedPart(*Node, error) (bool, error) { return true, nil }

// storedRefusalClass distinguishes parser refusals for refusedStoredVerdict.
// Its result is fixed package wording, not text supplied by a document.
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

// storedMisreadsOf is what before, stored as previous, already read back otherwise: each
// difference by block id, and the lists and list items whose spread its markdown did not carry.
// Where the parser refuses previous, they are read from before with every part the parser refuses
// alone set aside (setAside), rendered; where that is refused as well, or before is nil, nothing
// is known.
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
