package pmdoc

import (
	"slices"
	"strings"
)

// A formula's source can leave an apparent `\text{` group open, even inside a valid verb.
// The parsers' scan for a formula's closing dollar holds a `\text{` group to the brace that
// balances it anywhere later on its line (heldTextGroups, closingDollar), so a `}` written after
// the formula on that line would close the group around the closing dollar and merge the formula
// with what follows it. formulaBoundaries reads a textblock's lines as that scan reads them and
// keeps each such group open. A `}` that would close one is written `\}` where the writer can
// escape it without changing its value: in prose, in an image's alt text, and in a link's or an
// image's destination or title (its resource), where both readers decode `\}` as `}`, in a
// destination between angle brackets and in each title form too.
//
// A `}` in bytes the writer cannot escape without changing their node (another formula's source,
// a code span, raw HTML, or text written as its own link) is kept off the formula's line where
// the writer can end that line without changing the tree a reader reads, at a line slot. The
// first slot is the last prose space between the formula and the brace, away from a mark's
// opening or closing edge, written as a line ending that both readers read back as that space.
// The second slot is the start of the code span the brace stands in: its value is written after
// a line ending and before a space, the padding both readers take off a code span's two ends.
// The formula and every node after it keep their bytes. A paragraph outside a table cell has such
// lines, and so has a heading of level 1 or 2, which is then written setext (textblockBoundaries).
//
// Where the line has no slot, the group's `\text{` is written apart (writtenApart). A `\text{`
// outside every verb is written `\text {`, which neither scan holds and KaTeX reads as the same
// command. A `\text{` in the content of a `\verb` is literal text, which a space would change:
// only the verb content is split before the brace, with safe delimiters for both parts. After a
// control word, `^` or `_`, the pieces stay in one brace group, so the consumer still takes one
// argument and an operator's following limits remain attached. Argument splits may change the
// drawing, but never to an error. Read, tree writes and read-back all use that stored source;
// Update keeps the person's live source as typed.
//
// Prose closers stay escaped while any held group lies beneath the top opener. If an unescapable
// brace forces that top group apart, the earlier closers still stay escaped while another held
// group remains below it; otherwise they pair again as written. This is its own fixed point.
// A line feed or a hard break written as one ends the scan's line; a soft break,
// and any break in a table cell or in a heading that writes its breaks as spaces, does not. Each
// brace is read once and each list of kept braces is joined in constant time. A line ended at a
// prose slot is read again from that slot to the brace that ended it, and no later slot lies
// before that brace, so each byte is read twice at most and the scan is linear in the line.

// boundaryBlock is how a textblock's inline nodes are written, as the writer (inlineContext) and
// the line scan (formulaBoundaries) both take it: cell is whether they stand in a table cell,
// heading whether they are an ATX heading's, and lineBreaks whether a hard break or a line feed
// among them ends the written line, which it does but in a cell and in a heading of a level that
// writes its breaks as spaces. Where lineBreaks holds, the writer can also end a line at a slot.
type boundaryBlock struct{ cell, heading, lineBreaks bool }

// textblockBoundaries is the boundaryBlock of textblock, a paragraph or heading whose inline nodes
// are children; cell is whether it stands in a table cell. It decides a heading's form, as the
// writer writes it (heading): an ATX heading is one line, so a heading holding a hard break is
// written setext, its lines as a paragraph's, as the browser editor writes it, and so is one in
// which the line scan ends a line at a slot (endsLineAtSlot). Only levels one and two have that
// form; past them each break is written as a space, as the browser editor also writes it.
func textblockBoundaries(textblock *Node, children []*Node, cell bool) boundaryBlock {
	if textblock.Type != "heading" {
		return boundaryBlock{cell: cell, lineBreaks: !cell}
	}
	spaces := HeadingLevel(textblock) >= 3
	block := boundaryBlock{cell: cell, heading: spaces || !holdsHardBreak(children), lineBreaks: !cell && !spaces}
	if block.heading && block.lineBreaks && endsLineAtSlot(children, block) {
		block.heading = false
	}
	return block
}

// endsLineAtSlot reports whether the line scan of nodes, written as block says, ends a line at a
// slot: a line ending no node of theirs holds.
func endsLineAtSlot(nodes []*Node, block boundaryBlock) bool {
	s := scanFormulaBoundaries(nodes, block, boundaryWWWNodes(nodes, block), false)
	return len(s.lines) > 0 || len(s.padded) > 0
}

// textBrace is a `}` the writer can escape: the one at offset in a text node's text or an image
// node's written alt text, or, where resource holds, in the resource written after node, a link's
// last node or an image (linkResource, imageResource). It also names a prose slot the scan ends a
// line at: the space at offset in a text node's text (formulaWriting.lines).
type textBrace struct {
	node     *Node
	offset   int
	resource bool
}

// formulaWriting is what formulaBoundaries decides for a textblock's inline nodes: apart holds,
// by a formula's index among them, the offsets in its source of each `{` whose `\text{` is
// written apart (writtenApart), escaped is each text `}` written `\}`, in the order they are
// written, lines is each text space written as a line ending, in that order too, padded is each
// code span whose value is written after a line ending and before a space, fences holds the
// boundary-only fences chosen for code spans using slots, and explicitWWW is each www link
// written as an explicit link (boundaryWWWNodes).
type formulaWriting struct {
	apart       map[int][]int
	escaped     []textBrace
	lines       []textBrace
	padded      []*Node
	fences      map[*Node]string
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

// boundarySlot is the last prose slot the scan read on its line: the space at offset at of the
// text nodes[node], or the soft break nodes[node], which is written as a space, where at is -1.
// node is -1 where the line holds no slot yet. braces is how many braces the scan had kept when
// it reached that node.
type boundarySlot struct{ node, at, braces int }

type boundaryScan struct {
	block  boundaryBlock
	nodes  []*Node
	stack  []boundaryOpener
	braces []boundaryBrace
	apart  map[int][]int
	// held is the offsets in the source of the formula just read of the `{`s it holds
	// (unclosedTextGroups), a slice the next formula reads into again.
	held []int
	// heldCount counts held openers in stack, including below ordinary prose braces. An
	// escapable closer must close none of those intervening braces while any held opener remains.
	heldCount int
	// selecting is whether the scan selects the www links written as explicit links
	// (boundaryWWWNodes): www is each brace-bearing bare www link read since the line's first
	// formula, and selected each of them that a `}` read against a held group follows on its line.
	// Such a scan ends no line at a slot, so the links it selects are those a line without slots
	// needs written so.
	selecting bool
	www       []*Node
	selected  map[*Node]bool
	// reading is whether a formula stands before the scan's place on its line. Both parsers start
	// the held-group scan at a line's first formula, so braces before it pair with none of a
	// formula's.
	reading bool
	// index is the node the scan reads. slot is the last prose slot of its line, and code the code
	// span it reads where a line ending can stand before that span's value (padsWithLine), nil
	// elsewhere. lines and padded are the slots the scan ended a line at, each in writing order.
	index int
	slot  boundarySlot
	code  *Node
	// Probe a code line only when a closer actually needs padding, once per code span.
	codeChecked, codeAllowed bool
	lines                    []textBrace
	padded                   []*Node
	fences                   map[*Node]string
	// restarting is whether the scan has just ended a line at a prose slot and reads on from the
	// byte after it: offset resumeFrom of nodes[resumeNode].
	restarting             bool
	resumeNode, resumeFrom int
}

// formulaBoundaries is how the line scan writes nodes, a textblock's inline nodes whose formulas
// hold their canonical sources and whose empty formulas are left out, as block says they are
// written. bounded is each bare URL the writer writes with an explicit boundary (writeInlineRun):
// a www link among them is written as an explicit link, so the scan reads its label and
// destination as such, beside the www links boundaryWWWNodes selects. A protocol URL among them
// is written between angle brackets, which hold the same braces as its bare text.
func formulaBoundaries(nodes []*Node, block boundaryBlock, bounded map[*Node]bool) formulaWriting {
	explicit := boundaryWWWNodes(nodes, block)
	for node := range bounded {
		if !isBareWWWLink(node, node.Marks, block.cell) {
			continue
		}
		if explicit == nil {
			explicit = make(map[*Node]bool)
		}
		explicit[node] = true
	}
	s := scanFormulaBoundaries(nodes, block, explicit, false)
	writing := formulaWriting{apart: s.apart, lines: s.lines, padded: s.padded, fences: s.fences, explicitWWW: explicit}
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
// A `\text{` written apart is considered in its whole comparison form (heldSpelling) for this
// spelling decision only, keeping the link's spelling stable after a read. The parser's held-group
// test and the scan that rewrites source still use only the exact `\text{` form.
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
		whole := heldSpelling(source)
		if whole == source {
			continue
		}
		if !copied {
			comparison, copied = slices.Clone(nodes), true
		}
		comparison[index] = &Node{Type: node.Type, Attrs: node.Attrs, Marks: node.Marks, Children: mathText(whole)}
	}
	return scanFormulaBoundaries(comparison, block, nil, true).selected
}

// heldSpelling is source with each `\text{` that writtenApart wrote apart written whole again:
// `\text {` as `\text{`, and the seam of a verb split right after a `\text` and right before a
// `{` left out. It serves boundaryWWWNodes's comparison alone, where joining a split a person
// typed changes only a link's spelling.
func heldSpelling(source string) string {
	source = strings.ReplaceAll(source, `\text {`, `\text{`)
	var out strings.Builder
	written := 0
	previous := verbToken{end: -1}
	eachVerb(source, func(verb verbToken) {
		if previous.end == verb.start && verb.end >= 0 &&
			strings.HasSuffix(previous.content(source), `\text`) && strings.HasPrefix(verb.content(source), "{") {
			out.WriteString(source[written : previous.end-previous.width])
			written = verb.at + verb.width
		}
		previous = verb
	})
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// scanFormulaBoundaries is the line scan of nodes, written as block says and with each www link in
// explicitWWW written as an explicit link. selecting is whether it also selects the www links to
// write so (boundaryScan.selected), which only boundaryWWWNodes asks of it.
func scanFormulaBoundaries(nodes []*Node, block boundaryBlock, explicitWWW map[*Node]bool, selecting bool) boundaryScan {
	if !opensTextGroupIn(nodes) {
		return boundaryScan{}
	}
	s := boundaryScan{block: block, nodes: nodes, selecting: selecting, slot: boundarySlot{node: -1}}
	// escaped is whether the text just read ends in a backslash run that takes the next code
	// point, which the next text reads on with only where no syntax is written between them.
	escaped := false
	// from is the offset nodes[index] is read from: past a prose slot the scan ended a line at.
	for index, from := 0, 0; index < len(nodes); {
		node := nodes[index]
		s.index = index
		after := escaped && from == 0 && index > 0 && writtenMarksEqual(nodes[index-1], node)
		escaped = false
		switch node.Type {
		case "text":
			if !explicitWWW[node] && writtenAsIs(node, block.cell) {
				if s.selecting && s.reading && strings.ContainsAny(node.Text, "{}") && isBareWWWLink(node, node.Marks, block.cell) {
					s.www = append(s.www, node)
				}
				if s.padsWithLine(index) {
					s.code, s.codeChecked = node, false
				}
				s.verbatim(node.Text)
				s.code = nil
			} else {
				escaped = s.text(node, node.Text, from, false, after)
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
				s.text(node, imageAlt(image.Alt.Value(), context), 0, false, false)
				s.text(node, imageResource(image, block.cell, true), 0, true, false)
			}
		case "footnote_reference":
			if s.reading {
				label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
				s.verbatim(escapeFootnoteLabel(label, true))
			}
		case "hardbreak":
			switch {
			case !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value():
				if block.lineBreaks {
					s.endLine()
				}
			case s.reading && s.endsLines() && !s.opensBlockAfter(index, nil):
				// A soft break is written as a space under no mark (writtenLineBreaks).
				s.slot = boundarySlot{node: index, at: -1, braces: len(s.braces)}
			}
		}
		if link, ok := writtenDestination(node, block.cell, explicitWWW[node]); ok && s.reading && (index+1 == len(nodes) || !containsSameMark(nodes[index+1].Marks, link)) {
			s.text(node, linkResource(link, block.cell, true), 0, true, false)
		}
		if s.restarting {
			s.restarting = false
			index, from = s.resumeNode, s.resumeFrom
			continue
		}
		index, from = index+1, 0
	}
	s.endLine()
	return s
}

// withFormulaBoundaries is nodes, as formulaBoundaries takes them, with each formula's `\text{`
// groups that formulaBoundaries writes apart written so (writtenApart), and whether any is; nodes
// itself where none is.
func withFormulaBoundaries(nodes []*Node, block boundaryBlock) ([]*Node, bool) {
	apart := formulaBoundaries(nodes, block, nil).apart
	if len(apart) == 0 {
		return nodes, false
	}
	out := slices.Clone(nodes)
	for index, offsets := range apart {
		out[index] = apartFormula(nodes[index], offsets, block.cell)
	}
	return out, true
}

// apartFormula is formula with each `\text{` whose `{` stands in its source at one of offsets
// written apart (writtenApart). closeHeld records the offsets from the top of the scan's stack
// down, the last first.
func apartFormula(formula *Node, offsets []int, cell bool) *Node {
	slices.Reverse(offsets)
	return &Node{Type: formula.Type, Attrs: formula.Attrs, Marks: formula.Marks, Children: mathText(writtenApart(MathSource(formula), offsets, cell))}
}

// writtenApart writes each held opener at offsets, in source order, apart. A brace in a closed
// verb splits only that verb's literal content before the brace. Each part goes through the same
// delimiter choice, cell-pipe and delimiter-exhaustion splits as every canonical verb
// (verbSpelling), reserving the delimiters of earlier unclosed verbs. Copying the raw delimiter
// would be wrong for a `}` delimiter: it would add a counted closer to the dollar scan.
// Outside verbs the refused open text group is written `\text {`.
func writtenApart(source string, offsets []int, cell bool) string {
	if len(offsets) == 0 {
		return source
	}
	var out strings.Builder
	written, next := 0, 0
	taken := verbTaken{}
	eachVerb(source, func(verb verbToken) {
		for next < len(offsets) && offsets[next] < verb.start {
			at := offsets[next]
			out.WriteString(source[written:at])
			out.WriteByte(' ')
			written, next = at, next+1
		}
		if verb.end < 0 {
			taken.add(verbUnit(verb.delimiter))
			return
		}
		start, end := verb.at+verb.width, verb.end-verb.width
		if next == len(offsets) || offsets[next] < start || offsets[next] >= end {
			return
		}
		out.WriteString(source[written:verb.start])
		argument := boundaryVerbArgument(source, verb.start)
		if argument {
			out.WriteByte('{')
		}
		opener := source[verb.start:verb.at]
		for next < len(offsets) && offsets[next] < end {
			at := offsets[next]
			out.WriteString(verbSpelling(opener, verb.delimiter, source[start:at], cell, &taken))
			start, next = at, next+1
		}
		out.WriteString(verbSpelling(opener, verb.delimiter, source[start:end], cell, &taken))
		if argument {
			out.WriteByte('}')
		}
		written = verb.end
	})
	for _, at := range offsets[next:] {
		out.WriteString(source[written:at])
		out.WriteByte(' ')
		written = at
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// boundaryVerbArgument reports whether a split verb stands after a control word or a script
// marker, where its pieces must remain one argument. Only the preceding token is inspected;
// whitespace is the ASCII whitespace KaTeX's lexer takes after a control word.
func boundaryVerbArgument(source string, start int) bool {
	at := start
	for at > 0 && strings.IndexByte(" \t\r\n", source[at-1]) >= 0 {
		at--
	}
	if at > 0 && (source[at-1] == '^' || source[at-1] == '_') {
		return !oddBackslashesBefore(source, at-1)
	}
	end := at
	for at > 0 && controlWordLetter(source[at-1]) {
		at--
	}
	return at < end && at > 0 && source[at-1] == '\\' && !oddBackslashesBefore(source, at-1)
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
// bare URL (writtenAsAddress, in the document holding a formula this scan writes), with no
// destination after it.
func writtenAsLink(node *Node, cell bool) bool {
	return node.Type == "text" && (writtenAsAddress(node, node.Marks, cell, true) || isBareWWWLink(node, node.Marks, cell))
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

// endsLines reports whether the scan may end a line at a slot: where the textblock's lines end
// at line endings, and not while it selects www links.
func (s *boundaryScan) endsLines() bool {
	return s.block.lineBreaks && !s.selecting
}

// lineSlot is the last prose space the writer can spell as a soft line ending. At an edge of
// marked text, every written mark must continue across the edge: a line ending beside an opening
// or closing emphasis delimiter would change its flanking. Internal spaces and unmarked spaces
// need no such check. A slot must not put an unescapable block opener on the next line.
func (s *boundaryScan) lineSlot() int {
	node := s.nodes[s.index]
	for at := strings.LastIndexByte(node.Text, ' '); at >= 0; at = strings.LastIndexByte(node.Text[:at], ' ') {
		if at == len(node.Text)-1 && s.opensBlockAfter(s.index, node.Marks) {
			continue
		}
		allowed := true
		for _, mark := range node.Marks {
			if !renderedMarkTypes[mark.Type] {
				continue
			}
			if at == 0 && (s.index == 0 || !containsSameMark(s.nodes[s.index-1].Marks, mark)) ||
				at == len(node.Text)-1 && (s.index+1 == len(s.nodes) || !containsSameMark(s.nodes[s.index+1].Marks, mark)) {
				allowed = false
				break
			}
		}
		if allowed {
			return at
		}
	}
	return -1
}

// opensBlockAfter reports whether the node after nodes[index], whose slot is written under marks,
// could open a block where it starts a written line: a footnote reference, which a colon after it
// makes a definition's label, or a multiline code span for which neither a one- nor two-backtick
// fence is free and whose first line holds no backtick. The boundary writer uses such a short
// fence where one is free (boundaryCodeFence), so only a longer fence can open a code block. A
// fence starts the line only where every other mark of the code continues across the slot.
func (s *boundaryScan) opensBlockAfter(index int, marks []Mark) bool {
	if index+1 == len(s.nodes) {
		return false
	}
	next := s.nodes[index+1]
	if next.Type == "footnote_reference" {
		if index+2 >= len(s.nodes) || s.nodes[index+2].Type != "text" {
			return false
		}
		after := s.nodes[index+2]
		afterMarks, _ := renderedMarks(after.Marks)
		return len(afterMarks) == 0 && strings.HasPrefix(after.Text, ":")
	}
	if next.Type != "text" || !HasMark(next, "inlineCode") {
		return false
	}
	for _, mark := range next.Marks {
		if mark.Type != "inlineCode" && renderedMarkTypes[mark.Type] && !containsSameMark(marks, mark) {
			return false
		}
	}
	first, _, multiline := strings.Cut(next.Text, "\n")
	return multiline && len(boundaryCodeFence(next.Text)) >= 3 && !strings.Contains(first, "`")
}

// padsWithLine reports whether the current node opens a code span that can offer padding. All
// written value lines, including the last line with its padding and closing fence, are judged
// only if a closer needs padding (endsLine, codeStartsLine), once for each code span.
// Both readers take one line ending off the start of a code span's value and one space off its
// end, as its padding, where the value holds anything else, as a value holding a `}` does.
func (s *boundaryScan) padsWithLine(index int) bool {
	node := s.nodes[index]
	return s.reading && s.heldCount > 0 && s.endsLines() && HasMark(node, "inlineCode") &&
		(index == 0 || s.nodes[index-1].Type != "text" || !HasMark(s.nodes[index-1], "inlineCode"))
}

// codeStartsLine reports whether padding can put value on its own lines without changing the
// paragraph. Both engines judge every written value line, including the last line followed by
// the padding space and boundaryCodeFence. No line ending or byte of the value is changed.
func codeStartsLine(value string) bool {
	if strings.Trim(value, " \n") == "" {
		return false
	}
	fence := boundaryCodeFence(value)
	for {
		end := strings.IndexAny(value, "\r\n")
		if end < 0 {
			return codeLineKeeps(value + " " + fence)
		}
		if !codeLineKeeps(value[:end]) {
			return false
		}
		width := 1
		if value[end] == '\r' && end+1 < len(value) && value[end+1] == '\n' {
			width++
		}
		value = value[end+width:]
	}
}

// codeLineKeeps is the common line-start judgement for a code value written after a line ending.
// htmlBlockStart reads the line with its indentation, so four columns open no block; the
// browser's reading refuses on the trimmed line.
func codeLineKeeps(line string) bool {
	if _, refused := browserLineReason(strings.TrimSpace(line)); refused || htmlBlockStart(line, true) {
		return false
	}
	return lineReadsAsText("|\nx`\n", line, "x"+line, "", "")
}

// keepCodeFence commits the short-fence spelling when a code span uses a boundary slot.
func (s *boundaryScan) keepCodeFence() {
	if s.code == nil {
		return
	}
	if s.fences == nil {
		s.fences = make(map[*Node]string)
	}
	s.fences[s.code] = boundaryCodeFence(s.code.Text)
}

// text reads bytes the writer can escape without changing their value, from offset from on: prose
// or an image's written alt text, or, where resource holds, the resource written after node.
// escaped says whether the bytes before it take its first code point. Prose may hold the line's
// last slot where it is away from a mark's opening or closing edge (lineSlot).
func (s *boundaryScan) text(node *Node, value string, from int, resource, escaped bool) bool {
	if s.reading && !resource && node.Type == "text" && s.endsLines() {
		if at := s.lineSlot(); at >= 0 {
			s.slot = boundarySlot{node: s.index, at: at, braces: len(s.braces)}
		}
	}
	for start := from; ; {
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

// verbatim reads bytes the writer writes as they are. A brace that ends the scan's line at a slot
// leaves the rest of that line unread: no formula stands before it on its new line.
func (s *boundaryScan) verbatim(value string) {
	for start := 0; s.reading; {
		end := len(value)
		if s.block.lineBreaks {
			if at := strings.IndexByte(value[start:], '\n'); at >= 0 {
				end = start + at
			}
		}
		textGroupBraces(value[start:end], false, func(_ int, char byte) {
			switch {
			case !s.reading:
			case char == '{':
				s.open()
			default:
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
// in canonical form (plainFormula). A brace of it that ends the scan's line at a prose slot leaves
// the rest of it for the scan to read again on its new line.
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
		case s.restarting:
		case char == '{':
			opener := boundaryOpener{formula: index, at: at, first: -1, last: -1}
			if len(held) > 0 && held[0] == at {
				opener.held, held = true, held[1:]
				s.heldCount++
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
	case brace.node != nil && s.heldCount > 0:
		s.braces = append(s.braces, boundaryBrace{textBrace: brace, next: -1})
		opener := &s.stack[top]
		opener.first, opener.last = s.join(opener.first, opener.last, len(s.braces)-1, len(s.braces)-1)
	case !s.stack[top].held:
		// A kept closer stays escaped while a held group remains below this ordinary opener.
		for kept := s.stack[top].first; kept >= 0; kept = s.braces[kept].next {
			s.braces[kept].escaped = true
		}
		s.stack = s.stack[:top]
	default:
		s.closeHeld()
	}
}

// closeHeld first tries a source-preserving line slot. Without one, it writes the top held opener
// apart. Its kept closers stay escaped if another held group remains below it, so only the
// trigger closes the rewritten group. Otherwise its first kept closer (or the trigger) closes
// it, and the remaining closers are read against the ordinary openers below.
func (s *boundaryScan) closeHeld() {
	first, last := -1, -1
	for top := len(s.stack) - 1; top >= 0; top-- {
		opener := &s.stack[top]
		if opener.held {
			if s.endsLine(opener) {
				return
			}
			first, last = s.join(opener.first, opener.last, first, last)
			if s.apart == nil {
				s.apart = make(map[int][]int)
			}
			s.apart[opener.formula] = append(s.apart[opener.formula], opener.at)
			s.heldCount--
			if s.heldCount > 0 {
				// The trigger closes this written-apart group. Its earlier text closers still
				// cannot close anything without exposing the held group underneath.
				for kept := first; kept >= 0; kept = s.braces[kept].next {
					s.braces[kept].escaped = true
				}
				s.stack = s.stack[:top]
				return
			}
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

// endsLine ends the scan's line at a slot between the formula of opener, a held opener, and the
// brace being read, which the writer cannot escape, and reports whether it did: at the line's
// last prose slot where that stands after the formula, which keeps each formula before it as it
// is, and else before the value of the code span the brace stands in.
func (s *boundaryScan) endsLine(opener *boundaryOpener) bool {
	if s.slot.node > opener.formula {
		s.keepCodeFence()
		s.endLineAtSlot()
		return true
	}
	if s.code != nil && !s.codeChecked {
		s.codeChecked, s.codeAllowed = true, codeStartsLine(s.code.Text)
	}
	if s.code != nil && s.codeAllowed {
		s.keepCodeFence()
		s.padded = append(s.padded, s.code)
		s.endLine()
		return true
	}
	return false
}

// endLineAtSlot ends the scan's line at its last prose slot, which stands before the node being
// read: each text brace kept before the slot is written `\}`, as at any line's end, and what the
// scan decided after it is dropped, the braces it kept there and the groups it wrote apart, for
// the scan to decide again as it reads on from the slot. Every opener it wrote apart there
// belongs to a formula after the slot: an opener before the slot ends the line here instead.
func (s *boundaryScan) endLineAtSlot() {
	slot := s.slot
	node := s.nodes[slot.node]
	cut := slot.braces
	for cut < len(s.braces) && s.braces[cut].node == node && !s.braces[cut].resource && s.braces[cut].offset < slot.at {
		cut++
	}
	for _, opener := range s.stack {
		for brace := opener.first; brace >= 0; brace = s.braces[brace].next {
			if brace < cut {
				s.braces[brace].escaped = true
			}
		}
	}
	s.braces = s.braces[:cut]
	for index := slot.node + 1; index <= s.index; index++ {
		delete(s.apart, index)
	}
	s.stack, s.reading, s.slot = s.stack[:0], false, boundarySlot{node: -1}
	s.heldCount = 0
	s.lines = append(s.lines, textBrace{node: node, offset: max(slot.at, 0)})
	s.restarting, s.resumeNode, s.resumeFrom = true, slot.node, slot.at+1
	if slot.at < 0 {
		s.resumeNode, s.resumeFrom = slot.node+1, 0
	}
}

// endLine ends the scan's line: each text brace still kept is written `\}`.
func (s *boundaryScan) endLine() {
	for _, opener := range s.stack {
		for brace := opener.first; brace >= 0; brace = s.braces[brace].next {
			s.braces[brace].escaped = true
		}
	}
	s.stack, s.reading, s.slot = s.stack[:0], false, boundarySlot{node: -1}
	s.heldCount = 0
	s.www = s.www[:0]
}

// comparableInlineSource gives a canonical source a context-independent comparison spelling: each
// `\text{` group it leaves open (unclosedTextGroups), the only groups formulaBoundaries writes
// apart, written apart (writtenApart). Comparing both sides this way keeps a source still being
// typed when a concurrent edit adds or removes the later completing brace. Complete held groups
// and every other source byte still compare exactly.
func comparableInlineSource(source string, cell bool) string {
	return writtenApart(source, unclosedTextGroups(source, nil), cell)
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
