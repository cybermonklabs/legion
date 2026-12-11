package pmdoc

import (
	"slices"
	"strings"
)

// A formula's source can leave a `\text{` group open, which KaTeX refuses as an unclosed group.
// The parsers' scan for a formula's closing dollar holds a `\text{` group to the brace that
// balances it anywhere later on its line (heldTextGroups, closingDollar), so a `}` written after
// the formula on that line would close the group around the closing dollar and merge the formula
// with what follows it. formulaBoundaries reads a textblock's lines as that scan reads them and
// keeps each such group open. A `}` that would close one is written `\}` where the writer can
// escape it without changing its value: in prose, in an image's alt text, and in a link's or an
// image's destination or title (its resource), where both readers decode `\}` as `}`, in a
// destination between angle brackets and in each title form too. A `}` in bytes the writer cannot
// escape without changing their node (another formula's source, a code span, raw HTML, or text
// written as its own link) writes the group's `\text{` as `\text {`, which neither scan holds and
// KaTeX reads as the same command, and the later node keeps its bytes. That source is the one Go's
// read of a room, its tree write and the read-back of its rendering all give the formula: no other
// source changes, and none changes on a line that needs neither.
//
// An escapable brace kept from closing a group that a later brace then writes apart is written as
// it is, since it closes that group as written, and the braces after it are read on against the
// groups below. That is what a scan of the line written so decides again, so the decision is its
// own fixed point. A line feed or a hard break written as one ends the scan's line; a soft break,
// and any break in a table cell or in a heading that writes its breaks as spaces, does not. Each
// brace is read once and each list of kept braces is joined in constant time, so the scan is
// linear in the line.

// boundaryBlock is how a textblock's inline nodes are written, as the writer (inlineContext) and
// the line scan (formulaBoundaries) both take it: cell is whether they stand in a table cell,
// heading whether they are an ATX heading's, and lineBreaks whether a hard break or a line feed
// among them ends the written line, which it does but in a cell and in a heading of a level that
// writes its breaks as spaces.
type boundaryBlock struct{ cell, heading, lineBreaks bool }

// textblockBoundaries is the boundaryBlock of textblock, a paragraph or heading whose inline nodes
// are children; cell is whether it stands in a table cell. It decides a heading's form, as the
// writer writes it (heading): an ATX heading is one line, so a heading holding a hard break is
// written setext, its lines as a paragraph's, as the browser editor writes it. Only levels one and
// two have that form; past them each break is written as a space, as the browser editor also
// writes it.
func textblockBoundaries(textblock *Node, children []*Node, cell bool) boundaryBlock {
	if textblock.Type != "heading" {
		return boundaryBlock{cell: cell, lineBreaks: !cell}
	}
	spaces := HeadingLevel(textblock) >= 3
	return boundaryBlock{cell: cell, heading: spaces || !holdsHardBreak(children), lineBreaks: !cell && !spaces}
}

// textBrace is a `}` the writer can escape: the one at offset in a text node's text or an image
// node's written alt text, or, where resource holds, in the resource written after node, a link's
// last node or an image (linkResource, imageResource).
type textBrace struct {
	node     *Node
	offset   int
	resource bool
}

// formulaWriting is what formulaBoundaries decides for a textblock's inline nodes: spaced holds,
// by a formula's index among them, the offsets in its source of each `{` whose `\text` is written
// `\text `, escaped is each text `}` written `\}`, in the order they are written, and explicitWWW
// is each www link written as an explicit link (boundaryWWWNodes).
type formulaWriting struct {
	spaced      map[int][]int
	escaped     []textBrace
	explicitWWW map[*Node]bool
}

// boundaryOpener is a `{` the scan of a line holds open, at offset at in the source of
// nodes[formula], or of no formula where formula is -1. held is whether it opens a `\text{` group
// its formula leaves open at a backslash the dollar scan reads as the start of a pair. first and
// last are the list, in boundaryScan.braces, of the text braces kept from closing it, -1 when none.
type boundaryOpener struct {
	formula, at int
	held        bool
	first, last int
}

// boundaryBrace is a text `}` kept from closing a held group, next the brace after it in its
// opener's list, and escaped whether its line ended with it still kept.
type boundaryBrace struct {
	textBrace
	next    int
	escaped bool
}

type boundaryScan struct {
	block  boundaryBlock
	stack  []boundaryOpener
	braces []boundaryBrace
	spaced map[int][]int
	// held is the offsets in the source of the formula just read of the `{`s it holds
	// (unclosedTextGroups), a slice the next formula reads into again.
	held []int
	// selecting is whether the scan selects the www links written as explicit links
	// (boundaryWWWNodes): www is each brace-bearing bare www link read since the line's first
	// formula, and selected each of them that a `}` read against a held group follows on its line.
	selecting bool
	www       []*Node
	selected  map[*Node]bool
	// reading is whether a formula stands before the scan's place on its line. Both parsers start
	// the held-group scan at a line's first formula, so braces before it pair with none of a
	// formula's.
	reading bool
}

// formulaBoundaries is how the line scan writes nodes, a textblock's inline nodes whose formulas
// hold their canonical sources and whose empty formulas are left out, as block says they are
// written.
func formulaBoundaries(nodes []*Node, block boundaryBlock) formulaWriting {
	explicit := boundaryWWWNodes(nodes, block)
	s := scanFormulaBoundaries(nodes, block, explicit, false)
	writing := formulaWriting{spaced: s.spaced, explicitWWW: explicit}
	for _, brace := range s.braces {
		if brace.escaped {
			writing.escaped = append(writing.escaped, brace.textBrace)
		}
	}
	return writing
}

// boundaryWWWNodes selects only brace-bearing www links in a line where those braces interact
// with an incomplete formula group. Such a link uses the existing explicit-link spelling, as
// the browser writes it, so its label and destination contribute the same braces to both scans.
// A contextual `\text {` is considered in its unspaced comparison form for this spelling
// decision only, keeping the link's spelling stable after a read. The parser's held-group test
// and the scan that rewrites source still use only the exact `\text{` form.
func boundaryWWWNodes(nodes []*Node, block boundaryBlock) map[*Node]bool {
	candidate, formula := false, false
	for _, node := range nodes {
		candidate = candidate || node.Type == "text" && strings.ContainsAny(node.Text, "{}") && isBareWWWLink(node, node.Marks, block.cell)
		formula = formula || node.Type == "math_inline" && strings.Contains(MathSource(node), `\text`)
	}
	if !candidate || !formula {
		return nil
	}
	comparison := nodes
	copied := false
	for index, node := range nodes {
		if node.Type != "math_inline" {
			continue
		}
		source := MathSource(node)
		if !strings.Contains(source, `\text {`) {
			continue
		}
		if !copied {
			comparison, copied = slices.Clone(nodes), true
		}
		comparison[index] = &Node{Type: node.Type, Attrs: node.Attrs, Marks: node.Marks, Children: mathText(strings.ReplaceAll(source, `\text {`, `\text{`))}
	}
	return scanFormulaBoundaries(comparison, block, nil, true).selected
}

// scanFormulaBoundaries is the line scan of nodes, written as block says and with each www link in
// explicitWWW written as an explicit link. selecting is whether it also selects the www links to
// write so (boundaryScan.selected), which only boundaryWWWNodes asks of it.
func scanFormulaBoundaries(nodes []*Node, block boundaryBlock, explicitWWW map[*Node]bool, selecting bool) boundaryScan {
	if !opensTextGroupIn(nodes) {
		return boundaryScan{}
	}
	s := boundaryScan{block: block, selecting: selecting}
	// escaped is whether the text just read ends in a backslash run that takes the next code
	// point, which the next text reads on with only where no syntax is written between them.
	escaped := false
	for index, node := range nodes {
		after := escaped && index > 0 && writtenMarksEqual(nodes[index-1], node)
		escaped = false
		switch node.Type {
		case "text":
			if !explicitWWW[node] && writtenAsIs(node, block.cell) {
				if s.selecting && s.reading && strings.ContainsAny(node.Text, "{}") && isBareWWWLink(node, node.Marks, block.cell) {
					s.www = append(s.www, node)
				}
				s.verbatim(node.Text)
			} else {
				escaped = s.text(node, node.Text, false, after)
			}
		case "math_inline":
			s.formula(index, node)
		case "html":
			value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			s.verbatim(value)
		case "image":
			if s.reading {
				image := attrsOf[ImageAttrs](node.Attrs.Core)
				context := inlineContext{math: true, boundaries: block}
				s.text(node, imageAlt(image.Alt.Value(), context), false, false)
				s.text(node, imageResource(image, block.cell), true, false)
			}
		case "footnote_reference":
			if s.reading {
				label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
				s.verbatim(escapeFootnoteLabel(label))
			}
		case "hardbreak":
			if block.lineBreaks && !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
				s.endLine()
			}
		}
		if link, ok := writtenDestination(node, block.cell, explicitWWW[node]); ok && s.reading && (index+1 == len(nodes) || !containsSameMark(nodes[index+1].Marks, link)) {
			s.text(node, linkResource(link, block.cell), true, false)
		}
	}
	s.endLine()
	return s
}

// withFormulaBoundaries is nodes, as formulaBoundaries takes them, with each formula's `\text{`
// groups that formulaBoundaries writes apart written `\text {`, and whether any is; nodes itself
// where none is.
func withFormulaBoundaries(nodes []*Node, block boundaryBlock) ([]*Node, bool) {
	spaced := formulaBoundaries(nodes, block).spaced
	if len(spaced) == 0 {
		return nodes, false
	}
	out := slices.Clone(nodes)
	for index, offsets := range spaced {
		out[index] = spacedFormula(nodes[index], offsets)
	}
	return out, true
}

// spacedFormula is formula with a space written before each `{` of its source at offsets, which
// closeHeld records from the top of the scan's stack down, the last first.
func spacedFormula(formula *Node, offsets []int) *Node {
	slices.Reverse(offsets)
	return &Node{Type: formula.Type, Attrs: formula.Attrs, Marks: formula.Marks, Children: mathText(spacedAt(MathSource(formula), offsets))}
}

// spacedAt is source with a space written before the byte at each of offsets, which are in
// ascending order; source itself where offsets is empty.
func spacedAt(source string, offsets []int) string {
	if len(offsets) == 0 {
		return source
	}
	var out strings.Builder
	out.Grow(len(source) + len(offsets))
	written := 0
	for _, at := range offsets {
		out.WriteString(source[written:at])
		out.WriteByte(' ')
		written = at
	}
	out.WriteString(source[written:])
	return out.String()
}

// opensTextGroupIn reports whether a formula among nodes holds a `\text{`, which only a line
// holding one can leave open.
func opensTextGroupIn(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "math_inline" && strings.Contains(MathSource(node), `\text{`) {
			return true
		}
	}
	return false
}

// writtenAsIs reports whether a text node is written as its bytes are, which no escape can be
// added to: a code span's text, or a link written as its own text (writtenAsLink).
func writtenAsIs(node *Node, cell bool) bool {
	return HasMark(node, "inlineCode") || writtenAsLink(node, cell)
}

// writtenAsLink reports whether a text node is a link written as its own text, an autolink or a
// bare URL, with no destination after it.
func writtenAsLink(node *Node, cell bool) bool {
	return node.Type == "text" && (isAngleURLLink(node, node.Marks, cell) || isBareURLLink(node, node.Marks, cell) || isBareWWWLink(node, node.Marks, cell))
}

// writtenDestination is the link mark node carries whose destination and title are written after
// it, where node is no text written as its own link.
func writtenDestination(node *Node, cell, explicitWWW bool) (Mark, bool) {
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			return mark, explicitWWW || !writtenAsLink(node, cell)
		}
	}
	return Mark{}, false
}

// writtenMarksEqual reports whether the writer writes no syntax between two adjacent nodes'
// texts: both are texts whose written marks are equal.
func writtenMarksEqual(left, right *Node) bool {
	if left.Type != "text" || right.Type != "text" {
		return false
	}
	leftMarks, _ := renderedMarks(left.Marks)
	rightMarks, _ := renderedMarks(right.Marks)
	return marksEqual(leftMarks, rightMarks)
}

// text reads bytes the writer can escape without changing their value: prose or an image's written
// alt text, or, where resource holds, the resource written after node. escaped says whether the
// bytes before it take its first code point.
func (s *boundaryScan) text(node *Node, value string, resource, escaped bool) bool {
	for start := 0; ; {
		end := len(value)
		if s.block.lineBreaks {
			if at := strings.IndexByte(value[start:], '\n'); at >= 0 {
				end = start + at
			}
		}
		if s.reading {
			escaped = textGroupBraces(value[start:end], escaped, func(at int, char byte) {
				if char == '{' {
					s.open()
				} else {
					s.close(textBrace{node, start + at, resource})
				}
			})
		}
		if end == len(value) {
			return s.reading && escaped
		}
		s.endLine()
		escaped, start = false, end+1
	}
}

// verbatim reads bytes the writer writes as they are.
func (s *boundaryScan) verbatim(value string) {
	for start := 0; s.reading; {
		end := len(value)
		if s.block.lineBreaks {
			if at := strings.IndexByte(value[start:], '\n'); at >= 0 {
				end = start + at
			}
		}
		textGroupBraces(value[start:end], false, func(_ int, char byte) {
			if char == '{' {
				s.open()
			} else {
				s.close(textBrace{})
			}
		})
		if end == len(value) {
			return
		}
		s.endLine()
		start = end + 1
	}
}

// formula reads the source of formula, nodes[index]: its own braces pair among themselves first,
// and each `\text{` group it leaves open (unclosedTextGroups) is held where Read puts the source
// in canonical form (plainFormula).
func (s *boundaryScan) formula(index int, formula *Node) {
	source := MathSource(formula)
	if source == "" {
		return
	}
	s.reading = true
	s.held = s.held[:0]
	if plainFormula(formula) {
		s.held = unclosedTextGroups(source, s.held)
	}
	held, own := s.held, 0
	textGroupBraces(source, false, func(at int, char byte) {
		switch {
		case char == '{':
			opener := boundaryOpener{formula: index, at: at, first: -1, last: -1}
			if len(held) > 0 && held[0] == at {
				opener.held, held = true, held[1:]
			}
			s.stack = append(s.stack, opener)
			own++
		case own > 0:
			s.stack = s.stack[:len(s.stack)-1]
			own--
		default:
			s.close(textBrace{})
		}
	})
}

// open reads a `{` of no formula's source.
func (s *boundaryScan) open() {
	s.stack = append(s.stack, boundaryOpener{formula: -1, first: -1, last: -1})
}

// close reads a `}`: brace where the writer can escape it (textBrace), and the zero textBrace where
// it cannot.
func (s *boundaryScan) close(brace textBrace) {
	top := len(s.stack) - 1
	if top >= 0 && s.stack[top].held {
		for _, link := range s.www {
			if s.selected == nil {
				s.selected = make(map[*Node]bool)
			}
			s.selected[link] = true
		}
		s.www = s.www[:0]
	}
	switch {
	case top < 0:
	case !s.stack[top].held:
		s.stack = s.stack[:top]
	case brace.node != nil:
		s.braces = append(s.braces, boundaryBrace{textBrace: brace, next: -1})
		opener := &s.stack[top]
		opener.first, opener.last = s.join(opener.first, opener.last, len(s.braces)-1, len(s.braces)-1)
	default:
		s.closeHeld(-1, -1)
	}
}

// closeHeld closes the held opener on top of the stack with a brace the writer cannot escape, read
// after the kept text braces first..last. That opener's `\text` is written apart, so the first
// brace it kept, or else this one, closes it as written, and each brace after that is read on
// against the openers below, which each is kept from or closes in turn.
func (s *boundaryScan) closeHeld(first, last int) {
	for top := len(s.stack) - 1; top >= 0; top-- {
		opener := &s.stack[top]
		if opener.held {
			first, last = s.join(opener.first, opener.last, first, last)
			if s.spaced == nil {
				s.spaced = make(map[int][]int)
			}
			s.spaced[opener.formula] = append(s.spaced[opener.formula], opener.at)
		}
		s.stack = s.stack[:top]
		if first < 0 {
			return
		}
		if first = s.braces[first].next; first < 0 {
			last = -1
		}
	}
}

// join is the list first..last followed by the list after..afterLast.
func (s *boundaryScan) join(first, last, after, afterLast int) (int, int) {
	if first < 0 {
		return after, afterLast
	}
	if after >= 0 {
		s.braces[last].next = after
		last = afterLast
	}
	return first, last
}

// endLine ends the scan's line: each text brace still kept is written `\}`.
func (s *boundaryScan) endLine() {
	for _, opener := range s.stack {
		for brace := opener.first; brace >= 0; brace = s.braces[brace].next {
			s.braces[brace].escaped = true
		}
	}
	s.stack, s.reading = s.stack[:0], false
	s.www = s.www[:0]
}

// comparableInlineSource gives a canonical source a context-independent comparison spelling: each
// `\text{` group it leaves open (unclosedTextGroups), the only groups formulaBoundaries writes
// apart, written `\text {`. Comparing both sides this way keeps a source still being typed when a
// concurrent edit adds or removes the later completing brace. Complete held groups and every
// other source byte still compare exactly.
func comparableInlineSource(source string) string {
	return spacedAt(source, unclosedTextGroups(source, nil))
}

// unclosedTextGroups is offsets followed by the offset in source of each `{` that opens a `\text{`
// group source leaves open, in ascending order: a `{` no later `}` of source closes, as
// textGroupBraces pairs them, after a `\text` no odd run of backslashes before it makes text. The
// dollar scan holds each such group past the formula's closing dollar to a `}` later on its line
// (heldTextGroups, closingDollar). It reads into the capacity of offsets, so a caller that reuses
// offsets allocates nothing for it.
func unclosedTextGroups(source string, offsets []int) []int {
	if !strings.Contains(source, `\text{`) {
		return offsets
	}
	from := len(offsets)
	textGroupBraces(source, false, func(at int, char byte) {
		switch {
		case char == '{':
			offsets = append(offsets, at)
		case len(offsets) > from:
			offsets = offsets[:len(offsets)-1]
		}
	})
	kept := from
	for _, at := range offsets[from:] {
		if opensTextGroup(source, at) && !oddBackslashesBefore(source, at-len(`\text`)) {
			offsets[kept] = at
			kept++
		}
	}
	return offsets[:kept]
}
