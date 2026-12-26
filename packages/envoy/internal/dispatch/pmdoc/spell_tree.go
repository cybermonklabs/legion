package pmdoc

import (
	"slices"
	"strings"
)

// spellWalk writes each shape of the five writers that no markdown spells in the tree its nearest
// spelling reads back as. Every other node, and every block's id, is the tree's own; only the nodes
// on the way to a replaced one are copied. The shapes:
//
//   - Front matter that is not the document's first block is a code block with no language and the
//     same text. The first block's front matter whose text the front-matter reader does not read
//     back (nearestFrontmatter) is written with each carriage return a line feed, its missing fence
//     added and each inner `---` line written ` ---`.
//   - An HTML value that does not read back as that one node where it stands (htmlReadsBack) is
//     written with each carriage return a line feed and each later line without the spaces and tabs
//     it opens with, where that reads back, in a table cell with each pipe `&#124;`, and as its text
//     otherwise.
//   - A code span's carriage return is a line feed, and a line feed is a space where the line it
//     opens would be blank or open a block after the line it ends, both as written
//     (codeFeedsKept), in a table cell, in a heading past level two, and in a level-one or level-two
//     heading holding no hard break unless every such line reads on (where the heading is written
//     setext).
//
// This is the line judgement's prediction, never the proof: Spell takes each replacement as a
// node's nearest spelling (rungNearest) only where the node as written misreads where it stands,
// and reads every spelling back (blockSpeller.check). Past the work bound or the place's deadline
// the walk renders and parses nothing more (spellBudget.judges): it writes each HTML value it has
// not probed as its text, and each code span's line feed it has not judged as a space, as it writes
// those a judgement refused.
type spellWalk struct {
	// html is each HTML value's verdict (htmlReadsBack), by htmlKey, so a document repeating one
	// tag parses it once.
	html map[htmlKey]bool
	// Replacement nodes distinguish occurrences even when the input shares pointers. A code
	// span's shapes belong to its first changed node, since its first node can stay unchanged.
	// Deleted HTML values have no replacement, so their losses are recorded directly.
	origin  map[*Node]*Node
	shapes  map[*Node][]string
	deleted []Loss
	// containers are the blocks around the block being walked, outermost first, and indexes the
	// index in each of the child the walk stands in.
	containers []*Node
	indexes    []int
	// spelling is the spelling the walk judges for, which counts what its probes render and read.
	spelling *spellBudget
}

// htmlPlace is where an HTML value stands in its textblock, as htmlReadsBack judges it: at a
// line's start, on a later line, with text after it on its line, and on a line a hard break node
// opens.
type htmlPlace struct {
	lineStart, later, after, afterBreak bool
}

// htmlKey is an HTML value, its place, and the innermost container around its textblock with the
// index the walk stands at in it, which name the walk's whole path there; and for a value the probe
// writes after the nodes before it on its line (htmlLine), its textblock and its index there.
type htmlKey struct {
	value     string
	place     htmlPlace
	container *Node
	index     int
	textblock *Node
	inline    int
}

// htmlLine is the line an HTML value holding a line break opens on where it does not open the line:
// its textblock, its index there, and the nodes before it on the line (lineNodesBefore), whose cells
// a delimiter row among its later lines would need. It is the zero htmlLine for any other value,
// which the probe writes after `x ` (htmlProbeReadsBack).
type htmlLine struct {
	textblock *Node
	index     int
	before    []*Node
}

// blockContext is where a block stands: among the document's blocks, the first of them, and inside
// which containers; blockID is the id of the nearest block around it that carries one. checkbox
// says the blocks are a task item's, whose checkbox the render writes ahead of the first one's
// first line (renderer.list), and afterCheckbox that the block is that first one. spelling is the
// spelling the block is judged for, which counts what its line judgements render and read.
type blockContext struct {
	topLevel, first                               bool
	blockID                                       string
	inList, inQuote, inTyped, inTable, inFootnote bool
	checkbox, afterCheckbox                       bool
	spelling                                      *spellBudget
}

// blocks is nodes spelled, or nil where none changed.
func (w *spellWalk) blocks(nodes []*Node, context blockContext) []*Node {
	var out []*Node
	for index, node := range nodes {
		inner := context
		inner.first = context.topLevel && index == 0
		inner.afterCheckbox = context.checkbox && index == 0
		inner.checkbox = false
		if depth := len(w.indexes); depth > 0 {
			w.indexes[depth-1] = index
		}
		spelled := w.block(node, inner)
		if spelled == node {
			continue
		}
		if out == nil {
			out = slices.Clone(nodes)
		}
		out[index] = spelled
	}
	return out
}

func (w *spellWalk) block(node *Node, context blockContext) *Node {
	if id := node.ID(); id != "" {
		context.blockID = id
	}
	switch node.Type {
	case "frontmatter":
		return w.frontmatter(node, context)
	case "paragraph", "heading":
		return w.textblock(node, context)
	case "code_block", "hr":
		return node
	}
	inner := context.within(node)
	inner.topLevel = false
	if node.Type == "list_item" {
		_, inner.checkbox = attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get()
	}
	w.containers, w.indexes = append(w.containers, node), append(w.indexes, 0)
	children := w.blocks(node.Children, inner)
	w.containers, w.indexes = w.containers[:len(w.containers)-1], w.indexes[:len(w.indexes)-1]
	if children == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

// within is context inside container node: a list item, a quote, a table cell, a footnote
// definition or a typed block.
func (context blockContext) within(node *Node) blockContext {
	switch {
	case node.Type == "list_item":
		context.inList = true
	case node.Type == "blockquote":
		context.inQuote = true
	case node.Type == "table_header" || node.Type == "table_cell":
		context.inTable = true
	case node.Type == "footnote_definition":
		context.inFootnote = true
	case IsTypedBlock(node.Type):
		context.inTyped = true
	}
	return context
}

func (w *spellWalk) frontmatter(node *Node, context blockContext) *Node {
	var text strings.Builder
	for _, child := range node.Children {
		text.WriteString(child.Text)
	}
	spellCopyWork.Add(uint64(text.Len()))
	if !context.topLevel || !context.first {
		attrs := Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}
		if id := node.ID(); id != "" {
			attrs.BlockID = Some(id)
		}
		code := &Node{Type: "code_block", Attrs: attrs}
		if text.Len() > 0 {
			code.Children = []*Node{{Type: "text", Text: text.String()}}
		}
		w.spelled(node, code, []string{"not-first"})
		return code
	}
	spelled, shapes := nearestFrontmatter(text.String())
	if len(shapes) == 0 {
		return node
	}
	written := &Node{Type: node.Type, Attrs: node.Attrs, Children: []*Node{{Type: "text", Text: spelled}}}
	w.spelled(node, written, shapes)
	return written
}

// Replacement identity keeps losses local to the occurrence that made them.
func (w *spellWalk) spelled(node, written *Node, shapes []string) {
	if w.origin == nil || written == node {
		return
	}
	w.origin[written] = node
	if len(shapes) > 0 {
		w.shapes[written] = shapes
	}
}

// canonicalFrontmatter reports whether front matter holding text reads back as text: it holds no
// carriage return, which every reader of stored text reads as a line ending and the render writes
// as a line feed, and the front-matter reader, which ends front matter at its first later `---`
// line and joins the lines between plain fences (parseFrontmatterBlock), reads text, as the render
// writes it, as that very text.
func canonicalFrontmatter(text string) bool {
	if spellIndexByte(text, '\r') >= 0 {
		return false
	}
	spellCopyWork.Add(2 * uint64(len(text)+1))
	front, rest, _ := parseFrontmatterBlock([]byte(text + "\n"))
	return front != nil && rest == len(text)+1 && len(front.Children) == 1 && front.Children[0].Text == text
}

// nearestFrontmatter is front matter's text as its nearest spelling writes it, and the shapes that
// spelling loses: each carriage return a line feed, a missing opening or closing `---` added, each
// inner `---` line written ` ---`, and empty text as the two fences alone.
func nearestFrontmatter(text string) (string, []string) {
	if canonicalFrontmatter(text) {
		return text, nil
	}
	var shapes []string
	written := LineFeeds(text)
	if written != text {
		shapes = append(shapes, "carriage-return")
	}
	fence := func(line string) bool {
		spellScanWork.Add(uint64(len(line)))
		return strings.TrimRight(line, " \t") == "---"
	}
	lines := strings.Split(written, "\n")
	spellScanWork.Add(2 * uint64(len(written)))
	start, end, missing := 0, len(lines), false
	if fence(lines[0]) {
		start = 1
	} else {
		missing = true
	}
	if end > start && fence(lines[end-1]) {
		end--
	} else {
		missing = true
	}
	if missing {
		shapes = append(shapes, "missing-fence")
	}
	body := slices.Clone(lines[start:end])
	inner := false
	for index, line := range body {
		if fence(line) {
			body[index], inner = " "+line, true
		}
	}
	if inner {
		shapes = append(shapes, "fence-line")
	}
	spelled := "---\n---"
	if joined := strings.Join(body, "\n"); joined != "" {
		spelled = "---\n" + joined + "\n---"
	}
	// The fence lines' spaces, the join and the delimiters each copy at most the spelling's bytes.
	spellCopyWork.Add(uint64(3 * len(spelled)))
	if len(shapes) == 0 {
		shapes = append(shapes, "empty-text")
	}
	return spelled, shapes
}

// textblock is a paragraph's or a heading's inline nodes with their code spans' line breaks
// (codeLines) and their HTML values (htmlNodes) spelled.
func (w *spellWalk) textblock(node *Node, context blockContext) *Node {
	codeBreaks, html := false, false
	for _, child := range node.Children {
		switch {
		case child.Type == "html":
			html = true
		case isCodeText(child) && holdsLineBreak(child.Text):
			codeBreaks = true
		}
	}
	if !codeBreaks && !html {
		return node
	}
	children := node.Children
	startsLines := !context.inTable && (node.Type == "paragraph" || HeadingLevel(node) <= 2 && holdsWrittenHardBreak(children))
	if codeBreaks {
		children, startsLines = w.codeLines(node, children, context)
	}
	if html {
		children = w.htmlNodes(node, children, context, startsLines)
	}
	if sameNodes(children, node.Children) {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

func sameNodes(left, right []*Node) bool {
	return len(left) == len(right) && (len(left) == 0 || &left[0] == &right[0])
}

func isCodeText(node *Node) bool {
	return node.Type == "text" && HasMark(node, "inlineCode")
}

// holdsWrittenHardBreak reports whether nodes, a textblock's, hold a hard break as the render
// writes them (asWritten): a hard break that is not a pasted soft break, or a line feed in text
// outside code that more than whitespace follows.
func holdsWrittenHardBreak(nodes []*Node) bool {
	if holdsLineBreakToWrite(nodes) {
		nodes = writtenLineBreaks(nodes)
	}
	for _, node := range nodes {
		if node.Type == "hardbreak" && !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
			return true
		}
	}
	return false
}

// codeSpan is a run of a textblock's code text nodes, from and to their indexes, and their text
// with each carriage return already written as the line feed it reads as.
type codeSpan struct {
	from, to int
	texts    []string
	returns  bool
}

// codeLines is a textblock's inline nodes with each code span's carriage returns written as line
// feeds and each line feed that no line of markdown keeps written as a space (codeFeedsKept), and
// whether the textblock's lines each start a markdown line (a paragraph, or a heading the render
// writes setext), which an HTML value at one is read at (htmlNodes). A table cell and a heading
// past level two keep no line feed, and a level-one or level-two heading holding no hard break
// keeps one only where it keeps every one, since it is written setext only then.
func (w *spellWalk) codeLines(node *Node, children []*Node, context blockContext) ([]*Node, bool) {
	spans := codeSpans(children)
	flat, allOrNone := context.inTable, false
	if node.Type == "heading" {
		switch {
		case HeadingLevel(node) > 2:
			flat = true
		case !holdsWrittenHardBreak(children):
			allOrNone = true
		}
	}
	out, keptAny, lost := writtenCodeSpans(children, spans, flat, context)
	if allOrNone && slices.Contains(lost, true) {
		out, keptAny, lost = writtenCodeSpans(children, spans, true, context)
	}
	for index, span := range spans {
		var shapes []string
		if span.returns {
			shapes = append(shapes, "carriage-return")
		}
		if lost[index] {
			shapes = append(shapes, "line-feed")
		}
		if len(shapes) > 0 {
			for at := span.from; at < span.to; at++ {
				if out[at] == children[at] {
					continue
				}
				w.spelled(children[at], out[at], shapes)
				shapes = nil
			}
		}
	}
	startsLines := !context.inTable && (node.Type == "paragraph" || HeadingLevel(node) <= 2 && (keptAny || holdsWrittenHardBreak(out)))
	return out, startsLines
}

// codeSpans is each run of a textblock's code text nodes, its carriage returns written as the line
// feeds they read as.
func codeSpans(children []*Node) []codeSpan {
	var spans []codeSpan
	for index := 0; index < len(children); {
		if !isCodeText(children[index]) {
			index++
			continue
		}
		span := codeSpan{from: index}
		for index < len(children) && isCodeText(children[index]) {
			index++
		}
		span.to = index
		for at := span.from; at < span.to; at++ {
			text := children[at].Text
			if spellIndexByte(text, '\r') >= 0 {
				span.returns = true
				var written strings.Builder
				scanned := len(text)
				for offset := range len(text) {
					if text[offset] != '\r' {
						written.WriteByte(text[offset])
						continue
					}
					next := byte(0)
					if offset+1 < len(text) {
						scanned++
						next = text[offset+1]
					} else if at+1 < span.to && children[at+1].Text != "" {
						scanned++
						next = children[at+1].Text[0]
					}
					if next != '\n' {
						written.WriteByte('\n')
					}
				}
				spellScanWork.Add(uint64(scanned))
				spellCopyWork.Add(uint64(written.Len()))
				text = written.String()
			}
			span.texts = append(span.texts, text)
		}
		spans = append(spans, span)
	}
	return spans
}

// writtenCodeSpans is children with spans written in order, each judged after the ones before it
// as written: a carriage return as the line feed it reads as, and a line feed kept where
// codeFeedsKept keeps it and flat does not keep none, a space otherwise. It reports whether any
// line feed is kept, and for each span whether one is not.
func writtenCodeSpans(children []*Node, spans []codeSpan, flat bool, context blockContext) ([]*Node, bool, []bool) {
	out, keptAny := children, false
	lost := make([]bool, len(spans))
	for index, span := range spans {
		var kept []bool
		if !flat {
			kept = codeFeedsKept(out, span, context)
		}
		feed := 0
		for at, text := range span.texts {
			if spellIndexByte(text, '\n') >= 0 {
				written := []byte(text)
				spellCopyWork.Add(uint64(len(written)))
				spellScanWork.Add(uint64(len(written)))
				for offset := range written {
					if written[offset] != '\n' {
						continue
					}
					if kept != nil && kept[feed] {
						keptAny = true
					} else {
						written[offset], lost[index] = ' ', true
					}
					feed++
				}
				text = string(written)
				spellCopyWork.Add(uint64(len(written)))
			}
			if text == children[span.from+at].Text {
				continue
			}
			if sameNodes(out, children) {
				out = slices.Clone(children)
			}
			copied := *children[span.from+at]
			copied.Text = text
			out[span.from+at] = &copied
		}
	}
	return out, keptAny, lost
}

// codeFeedsKept reads each line feed of span, a code span of children, written raw: whether the
// line it opens reads on as the code's (codeLineReadsOn) after the line it ends, both as the render
// writes them. The line a line feed ends runs from the line the last kept line feed before it
// opened, or from the textblock's line up to the span as the render writes it (renderedLineBefore)
// and the span's fence, through each line a line feed written as a space joins to it; and the line
// a kept line feed opens runs to the next one kept, so a line feed not kept judges again the line
// the last kept one opened with the line it joins to that one (`**` and `*` make a rule).
func codeFeedsKept(children []*Node, span codeSpan, context blockContext) []bool {
	text := strings.Join(span.texts, "")
	lines := strings.Split(text, "\n")
	spellScanWork.Add(2 * uint64(len(text)))
	last := len(lines) - 1
	fence, padded := inlineCodeFence(children, span.from)
	closer := fence + followingText(children, span.to)
	spellCopyWork.Add(uint64(len(text) + len(closer)))
	if padded {
		fence, closer = fence+" ", " "+closer
		spellCopyWork.Add(uint64(len(fence) + len(closer)))
	}
	head, headWritten := "", false
	// join is lines from through to joined by spaces, at most lineBeforeBytes of them: behind the
	// textblock's line up to the span where from is the first, and with the span's closing fence and
	// the text after it where to is the last.
	join := func(from, to int) string {
		written := ""
		if from == 0 {
			if !headWritten {
				head, headWritten = appendToLine(renderedLineBefore(children, span.from, context.spelling), fence), true
			}
			written = head
		}
		for at := from; at <= to && len(written) < lineBeforeBytes; at++ {
			if at > from {
				written = appendToLine(written, " ")
			}
			written = appendToLine(written, lines[at])
			if at == last {
				written = appendToLine(written, closer)
			}
		}
		return written
	}
	// keptFeeds is each line feed kept so far, in order.
	var keptFeeds []int
	for feed := range last {
		from := 0
		if count := len(keptFeeds); count > 0 {
			from = keptFeeds[count-1] + 1
		}
		if codeLineReadsOn(func() string { return join(from, feed) }, join(feed+1, feed+1), context) {
			keptFeeds = append(keptFeeds, feed)
			continue
		}
		for count := len(keptFeeds); count > 0; count-- {
			opener, from := keptFeeds[count-1], 0
			if count > 1 {
				from = keptFeeds[count-2] + 1
			}
			if codeLineReadsOn(func() string { return join(from, opener) }, join(opener+1, feed+1), context) {
				break
			}
			keptFeeds = keptFeeds[:count-1]
		}
	}
	kept := make([]bool, last)
	for _, feed := range keptFeeds {
		kept[feed] = true
	}
	return kept
}

// lineBeforeBytes bounds the line a line feed is judged after (paragraphLineOpens): its first bytes
// decide whether it reads as a paragraph's, and every line feed judged after a longer one would
// parse all of it.
const lineBeforeBytes = 1024

// appendToLine is line with each of more written after it, cut to lineBeforeBytes.
func appendToLine(line string, more ...string) string {
	for _, part := range more {
		if len(line) >= lineBeforeBytes {
			break
		}
		line += part
		if len(line) > len(part) && len(part) > 0 {
			spellCopyWork.Add(uint64(len(line)))
		}
	}
	return line[:min(len(line), lineBeforeBytes)]
}

// lineNodesBefore is the inline nodes a textblock's children write on the line before index, back
// to the line break before it, at most 1,024 bytes of their text, behind what opens that line: a
// hard break node behind the text `x`, on whose line the render judges an HTML value's later lines
// (htmlOnBreakLines), or a text's last line feed, of whose text `x`, that line feed and the text
// after it are kept. A pasted hard break, which the render writes as a space, opens none. An HTML
// value is its text with each line break a line feed, as the render writes it whether it keeps the
// value or writes its nearest spelling's text.
func lineNodesBefore(children []*Node, index int) []*Node {
	var nodes []*Node
	length := 0
	for at := index - 1; at >= 0 && length < lineBeforeBytes; at-- {
		node := children[at]
		switch node.Type {
		case "hardbreak":
			if !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
				nodes = append(nodes, node, &Node{Type: "text", Text: "x"})
				slices.Reverse(nodes)
				return nodes
			}
		case "html":
			node = &Node{Type: "text", Text: LineFeeds(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())}
		}
		if node.Type != "text" {
			nodes = append(nodes, node)
			length++
			continue
		}
		newline := strings.LastIndexByte(node.Text, '\n')
		spellScanWork.Add(uint64(len(node.Text)))
		if newline >= 0 {
			nodes = append(nodes, &Node{Type: "text", Text: "x" + node.Text[newline:], Marks: node.Marks})
			spellCopyWork.Add(uint64(1 + len(node.Text) - newline))
			break
		}
		nodes = append(nodes, node)
		length += len(node.Text)
	}
	slices.Reverse(nodes)
	return nodes
}

// renderedLineBefore is the line the render writes before the code span at index of a textblock's
// children: lineNodesBefore rendered in a paragraph of their own ahead of a code span. Written so, it
// reads as a paragraph's line whatever its source (`# ` is written `\# `), with the pipes of a
// link's address, an image and an HTML value, which the source's text does not hold. The spelling
// u counts what the render writes and reads.
func renderedLineBefore(children []*Node, index int, u *spellBudget) string {
	marker := &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "inlineCode"}}}
	probe := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: append(lineNodesBefore(children, index), marker)}}}
	r, err := renderDocumentWith(probe, maxSpanCells, false, false, renderSpelled, u)
	if err != nil {
		return ""
	}
	written := strings.TrimSuffix(r.b.String(), "`x`\n")
	newline := strings.LastIndexByte(written, '\n')
	spellCopyWork.Add(uint64(r.b.Len()))
	spellScanWork.Add(uint64(len(written)))
	return written[newline+1:]
}

// followingText is the text the inline node at index writes on its own line, up to its first
// line feed: "" for no node there or one that is not text outside code.
func followingText(children []*Node, index int) string {
	if index >= len(children) || children[index].Type != "text" || isCodeText(children[index]) {
		return ""
	}
	text, _, _ := strings.Cut(children[index].Text, "\n")
	spellScanWork.Add(uint64(len(children[index].Text)))
	return text
}

// writesOnItsLine reports whether the inline nodes from index write anything but whitespace before
// the line they start on ends: text or an HTML value up to its first line feed, a code span, whose
// delimiter is written whatever it holds, or any other inline node but a hard break. A complete
// tag at a line's start opens an HTML block only where nothing follows it on that line, and the
// node after it can be another tag or a code span as well as text.
func writesOnItsLine(children []*Node, index int) bool {
	for _, node := range children[index:] {
		var line string
		var ends bool
		switch {
		case node.Type == "hardbreak":
			return false
		case node.Type == "text" && isCodeText(node):
			return true
		case node.Type == "text":
			line, _, ends = strings.Cut(node.Text, "\n")
			spellScanWork.Add(uint64(len(node.Text)))
		case node.Type == "html":
			line, _, ends = strings.Cut(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n")
			spellScanWork.Add(uint64(len(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())))
		default:
			return true
		}
		spellScanWork.Add(uint64(len(line)))
		if strings.TrimSpace(line) != "" {
			return true
		}
		if ends {
			return false
		}
	}
	return false
}

// htmlNodes is a textblock's inline nodes, node's or what codeLines made of them, with each HTML
// value spelled (nearestHTML). In a textblock whose lines do not each start a line of markdown - a
// table cell, a heading written ATX - a value holding a line break has no spelling, since the line
// break ends the cell or the heading, and it is written as its text with each line break a space.
// A table cell writes each pipe of a value `&#124;` (escapeTableHTMLPipes), which raw HTML keeps as
// written, so a value holding one has no spelling there either, and its nearest is the value with
// each pipe so.
func (w *spellWalk) htmlNodes(node *Node, children []*Node, context blockContext, startsLines bool) []*Node {
	out := children
	for index := len(children) - 1; index >= 0; index-- {
		html := children[index]
		if html.Type != "html" {
			continue
		}
		value := attrsOf[HTMLAttrs](html.Attrs.Core).Value.Value()
		after := writesOnItsLine(out, index+1)
		start, later, afterBreak := lineStartAt(children, index)
		// A task item's checkbox stands ahead of its first paragraph's first line, so HTML there
		// opens no block.
		lineStart := startsLines && start && (later || !context.afterCheckbox)
		place := htmlPlace{lineStart: lineStart, later: later, after: after, afterBreak: startsLines && afterBreak}
		var written string
		var kept bool
		var shapes []string
		switch {
		case !startsLines && holdsLineBreak(value):
			written = lineBreaksAsSpaces(LineFeeds(value))
			if spellContains(value, "\r") {
				shapes = append(shapes, "carriage-return")
			}
			shapes = append(shapes, "line-break")
		case context.inTable && spellIndexByte(value, '|') >= 0:
			written, kept, shapes = w.nearestHTML(escapeTableHTMLPipes(value, true), place, htmlLine{})
			if kept {
				shapes = append([]string{"table-pipe"}, shapes...)
			} else {
				written = value
			}
		default:
			var line htmlLine
			if !lineStart && holdsLineBreak(value) {
				line = htmlLine{textblock: node, index: index, before: lineNodesBefore(children, index)}
			}
			written, kept, shapes = w.nearestHTML(value, place, line)
		}
		if kept && written == value {
			continue
		}
		if sameNodes(out, children) {
			out = slices.Clone(children)
		}
		switch {
		case kept:
			attrs := cloneAttrs(html.Attrs)
			attrs.Core = HTMLAttrs{Value: Some(written)}
			out[index] = &Node{Type: "html", Attrs: attrs}
			w.spelled(html, out[index], shapes)
		case written == "":
			out = slices.Delete(out, index, index+1)
			if w.origin != nil {
				for _, shape := range shapes {
					w.deleted = append(w.deleted, Loss{BlockID: context.blockID, Writer: WriterHTML, Shape: shape, Cause: CauseNearestSpelling})
				}
			}
		default:
			out[index] = &Node{Type: "text", Text: written}
			w.spelled(html, out[index], shapes)
		}
	}
	return out
}

// lineStartAt reports whether the inline node at index starts a line of its textblock as written -
// nothing written before it, or a hard break or a line feed in text ending right before it -
// whether that line is a later one, after a line of the textblock, and whether a hard break node
// opens it.
func lineStartAt(children []*Node, index int) (start, later, afterBreak bool) {
	for at := index - 1; at >= 0; at-- {
		node := children[at]
		switch {
		case node.Type == "text" && node.Text == "":
			continue
		case node.Type == "hardbreak":
			opens := !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value()
			return opens, true, opens
		case node.Type == "text" && !isCodeText(node):
			spellScanWork.Add(uint64(min(len(node.Text), 1)))
			return strings.HasSuffix(node.Text, "\n"), true, false
		default:
			return false, false, false
		}
	}
	return true, false, false
}

// nearestHTML is an HTML value as its nearest spelling writes it: the value itself where it reads
// back (htmlReadsBack); else, as an HTML value still where that reads back, with each carriage
// return a line feed and each later line without the spaces and tabs it opens with, which a
// paragraph's later line drops (paragraphLinesAsRead); and otherwise its text with each carriage
// return a line feed, written as text (kept false). It names the shapes lost.
func (w *spellWalk) nearestHTML(value string, place htmlPlace, line htmlLine) (written string, kept bool, shapes []string) {
	if !spellContains(value, "\r") && w.htmlReadsBack(value, place, line) {
		return value, true, nil
	}
	written = LineFeeds(value)
	if written != value {
		shapes = append(shapes, "carriage-return")
	}
	if read := paragraphLinesAsRead(written); read != value && w.htmlReadsBack(read, place, line) {
		if read != written {
			shapes = append(shapes, "line-indent")
		}
		return read, true, shapes
	}
	return written, false, append(shapes, "not-one-construct")
}

// htmlReadsBack reports whether an HTML value reads back as that one HTML node as the release
// before writes it (htmlProbeReadsBack), the base's bytes then standing, where place says: at a
// line's start (an HTML block opens only there), on a later line, opened by a hard break node
// (whose line the writer judges, indentHTMLLine and writeInlineHTML), with text after it on its
// line (a complete tag alone on its line opens a block), after the nodes before it on its line
// (line), inside the containers around it (whose markers, laziness and fences decide what its
// later lines open). A value it has not probed by the time the walk stops judging
// (spellBudget.judges) reads back nowhere: each probe writes and reads every container around the
// value, which a room's tree can nest so deep that its probes pass the work bound before any
// reading does.
func (w *spellWalk) htmlReadsBack(value string, place htmlPlace, line htmlLine) bool {
	key := htmlKey{value: value, place: place}
	if depth := len(w.containers); depth > 0 {
		key.container, key.index = w.containers[depth-1], w.indexes[depth-1]
	}
	if line.before != nil {
		key.textblock, key.inline = line.textblock, line.index
	}
	if verdict, held := w.html[key]; held {
		return verdict
	}
	if !w.spelling.judges() {
		return false
	}
	verdict := htmlProbeReadsBack(value, place, line.before, w.containers, w.indexes, w.spelling)
	if w.html == nil {
		w.html = make(map[htmlKey]bool)
	}
	w.html[key] = verdict
	return verdict
}

// htmlProbeReadsBack writes value as the release before writes it, as it stands (a render that
// spells nothing of the probe's tree), in a paragraph standing where place says - not at a line's
// start after before, the nodes before it on its line, or `x ` where before is empty - inside the
// containers around it (htmlProbeBlock), and reports whether the rendering reads back as those
// blocks around one paragraph holding one HTML node of that very value. The spelling u counts what
// the probe renders and reads.
func htmlProbeReadsBack(value string, place htmlPlace, before []*Node, containers []*Node, indexes []int, u *spellBudget) bool {
	html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	var children []*Node
	switch {
	case !place.lineStart && len(before) > 0:
		children = append(slices.Clone(before), html)
	case !place.lineStart:
		children = []*Node{{Type: "text", Text: "x "}, html}
	case place.later && place.afterBreak:
		children = []*Node{{Type: "text", Text: "x"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, html}
	case place.later:
		children = []*Node{{Type: "text", Text: "x\n"}, html}
	default:
		children = []*Node{html}
	}
	if place.after {
		children = append(children, &Node{Type: "text", Text: " y"})
	}
	probe := &Node{Type: "doc", Children: []*Node{htmlProbeBlock(&Node{Type: "paragraph", Children: children}, containers, indexes)}}
	r, err := renderDocumentWith(probe, maxSpanCells, false, false, renderSpelled, u)
	if err != nil {
		return false
	}
	spellCopyWork.Add(uint64(r.b.Len()))
	read, err := parseMarkdown(renderingReader, r.b.String(), fromStart, dropLeadingMark, false, "", u.reading(readBackBudget()), nil)
	if err != nil {
		return false
	}
	for probe.Type != "paragraph" {
		children := read.Children
		// A list item opening with a block other than a paragraph reads with an empty one first.
		if probe.Type == "list_item" && len(children) == len(probe.Children)+1 && children[0].Type == "paragraph" && len(children[0].Children) == 0 {
			children = children[1:]
		}
		if read.Type != probe.Type || len(children) != len(probe.Children) {
			return false
		}
		read, probe = children[len(children)-1], probe.Children[len(probe.Children)-1]
	}
	if read.Type != "paragraph" {
		return false
	}
	count, verdict := 0, false
	for _, child := range read.Children {
		if child.Type == "html" {
			count++
			verdict = attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value() == value
		}
	}
	return verdict && count == 1
}

// htmlProbeBlock is paragraph inside the containers of containers whose lines can open or close
// something about its later lines, each holding the block at the walk's index in it (indexes): a
// quote as itself; a list item alone in a list of its kind, numbered as it is, and a footnote
// definition, each behind a fenced code block where that block is not its first, since an item's
// checkbox and a definition's label stand only before the first, and an item then with no
// checkbox; and a typed block as a callout, which holds a lone paragraph as written and which a
// `:::` line closes as it closes every typed block. The other containers write no prefix or fence
// about a line of the blocks inside them, so the probe leaves them out.
func htmlProbeBlock(paragraph *Node, containers []*Node, indexes []int) *Node {
	block := paragraph
	for depth := len(containers) - 1; depth >= 0; depth-- {
		container, index := containers[depth], indexes[depth]
		kind, attrs := container.Type, container.Attrs
		children := []*Node{block}
		switch {
		case kind == "blockquote" || kind == "bullet_list":
		case kind == "ordered_list":
			list := attrsOf[OrderedListAttrs](attrs.Core)
			list.Order = Some(float64(IntOr(list.Order, 1) + index))
			attrs.Core = list
		case kind == "list_item":
			if index > 0 {
				item := attrsOf[ListItemAttrs](attrs.Core)
				item.Checked = Null[bool]()
				attrs.Core = item
				children = []*Node{probeFiller(), block}
			}
		case kind == "footnote_definition":
			if index > 0 {
				children = []*Node{probeFiller(), block}
			}
		case IsTypedBlock(kind):
			kind, attrs = "callout", Attrs{BlockID: Some("p"), Block: BlockValues{"kind": "note", "title": ""}}
		default:
			continue
		}
		block = &Node{Type: kind, Attrs: attrs, Children: children}
	}
	return block
}

// probeFiller is the block a probe's container holds ahead of the one it judges where that one is
// not the container's first (htmlProbeBlock).
func probeFiller() *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "p"}}}
}

// paragraphLinesAsRead is text with each line after its first without the spaces and tabs it opens
// with, as a paragraph's later line reads.
func paragraphLinesAsRead(text string) string {
	if spellIndexByte(text, '\n') < 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	spellScanWork.Add(2 * uint64(len(text)))
	for index := 1; index < len(lines); index++ {
		lines[index] = strings.TrimLeft(lines[index], " \t")
	}
	written := strings.Join(lines, "\n")
	spellCopyWork.Add(uint64(len(written)))
	return written
}

// codeLineReadsOn reports whether a code span's line, written raw after a line feed as the render
// writes it, reads on as the code's: it is not blank, it is indented four columns or more (indented
// code interrupts no paragraph), or it opens no block after before, the line ahead of it
// (paragraphLineOpens). Once the walk stops judging (spellBudget.judges), a line its columns do not
// decide reads on nowhere: before can be a thousand bytes for a line of two, each parsed twice.
func codeLineReadsOn(before func() string, line string, context blockContext) bool {
	trimmed := strings.TrimLeft(line, " \t")
	spellScanWork.Add(uint64(len(line)))
	if trimmed == "" {
		return false
	}
	spellCopyWork.Add(uint64(len(line) - len(trimmed)))
	if columnOf([]byte(line[:len(line)-len(trimmed)])) >= 4 {
		return true
	}
	if !context.spelling.judges() {
		return false
	}
	return !paragraphLineOpens(before, trimmed, context.inList || context.inQuote || context.inTyped || context.inFootnote, context.spelling)
}

// paragraphLineOpens reports whether line, a line of markdown written raw (lazily) after before, a
// line of a paragraph as written, opens something other than the paragraph's next line, to either
// reader: a quote marker (which a quote around the paragraph would take as its own), a list item
// inside a container (inContainer: a list item there ends the paragraph whatever its number, since
// the container's line is lazy), a typed block's fence, a block of HTML the browser editor's engine
// opens there (htmlBlockStart), or any block the parser reads after before - a heading, a fence, a
// rule, a setext underline, a table's delimiter row of before's cells, a footnote definition. A
// parse that refuses either reading opens something too. A line opening with a letter opens
// nothing, so before is read only for a line that may. The spelling u counts what it reads.
func paragraphLineOpens(before func() string, line string, inContainer bool, u *spellBudget) bool {
	switch {
	case line == "":
		return true
	case isASCIILetter(line[0]):
		return false
	case line[0] == '>':
		return true
	}
	spellScanWork.Add(uint64(min(len(line), len(":::"))))
	switch {
	case strings.HasPrefix(line, ":::"):
		return true
	case inContainer && opensListItem(line):
		return true
	case line[0] == '<' && htmlBlockStart(line, true):
		return true
	}
	written := before()
	spellCopyWork.Add(uint64(len(written) + len("\nx")))
	want := blockKindsIn(written+"\nx", u)
	if want == nil {
		return true
	}
	spellCopyWork.Add(uint64(len(written) + 1 + len(line)))
	return !slices.Equal(want, blockKindsIn(written+"\n"+line, u))
}

// opensListItem reports whether line opens with a list item's marker: a bullet, or one to nine
// digits and a `.` or `)`, followed by whitespace or the line's end.
func opensListItem(line string) bool {
	marker := 0
	switch line[0] {
	case '-', '+', '*':
		marker = 1
	default:
		for marker < len(line) && marker < 9 && line[marker] >= '0' && line[marker] <= '9' {
			marker++
			spellScanWork.Add(1)
		}
		if marker < len(line) && marker < 9 {
			spellScanWork.Add(1)
		}
		if marker == 0 || marker >= len(line) || line[marker] != '.' && line[marker] != ')' {
			return false
		}
		marker++
	}
	return marker == len(line) || line[marker] == ' ' || line[marker] == '\t'
}
