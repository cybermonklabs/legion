package pmdoc

import (
	"slices"
	"strings"
)

// spelledTree is doc with each shape of the five writers that no markdown spells replaced by the
// tree its nearest spelling reads back as, and a Loss, CauseNearestSpelling, for each node so
// replaced. Every other node, and every block's id, is doc's own; only the nodes on
// the way to a replaced one are copied, and doc itself is returned where nothing is. The shapes:
//
//   - Front matter that is not the document's first block is a code block with no language and the
//     same text. The first block's front matter whose text the front-matter reader does not read
//     back (nearestFrontmatter) is written with each carriage return a line feed, its missing fence
//     added and each inner `---` line written ` ---`.
//   - An HTML value with a carriage return is written with line feeds, and one the parser does not
//     read back as that one node where it stands (htmlReadsBack) is written as its text.
//   - A code span's carriage return is a line feed, and a line feed is a space where the line it
//     opens would be blank or open a block (codeLineReadsOn), in a table cell, in a heading past
//     level two, and in a level-one or level-two heading holding no hard break unless every such
//     line reads on (where the heading is written setext).
//
// The render writes the replacement as it writes any tree, so the rendering reads back as the
// spelled tree, and the replacement is what a write stores in the room (Spell).
func spelledTree(doc *Node) (*Node, []Loss) {
	w := spellWalk{}
	children := w.blocks(doc.Children, blockContext{topLevel: true})
	if children == nil {
		return doc, w.losses
	}
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Text: doc.Text, Marks: doc.Marks, Children: children}, w.losses
}

// spelledBlock is spelledTree of one of a document's top-level blocks, first where it opens the
// document: a splice renders one block as the whole render renders it (Layout.splice).
func spelledBlock(block *Node, first bool) *Node {
	w := spellWalk{}
	return w.block(block, blockContext{topLevel: true, first: first})
}

type spellWalk struct {
	losses []Loss
	// html is each HTML value's verdict (htmlReadsBack), by htmlKey, so a document repeating one
	// tag parses it once.
	html map[htmlKey]bool
	// lossy, where it is not nil, records each front-matter and HTML node the walk wrote in its
	// nearest spelling, by the node as given: the nodes whose fallback a bound may take
	// (fallbackCandidates).
	lossy map[*Node]bool
	// containers are the blocks around the block being walked, outermost first, and indexes the
	// index in each of the child the walk stands in.
	containers []*Node
	indexes    []int
}

// htmlPlace is where an HTML value stands in its textblock, as htmlReadsBack judges it: at a
// line's start, on a later line, with text after it on its line, and on a line a hard break node
// opens.
type htmlPlace struct {
	lineStart, later, after, afterBreak bool
}

// htmlKey is an HTML value, its place, and the innermost container around its textblock with the
// index the walk stands at in it, which name the walk's whole path there.
type htmlKey struct {
	value     string
	place     htmlPlace
	container *Node
	index     int
}

// blockContext is where a block stands: among the document's blocks, the first of them, and inside
// which containers; blockID is the id of the nearest block around it that carries one. checkbox
// says the blocks are a task item's, whose checkbox the render writes ahead of the first one's
// first line (renderer.list), and afterCheckbox that the block is that first one.
type blockContext struct {
	topLevel, first                               bool
	blockID                                       string
	inList, inQuote, inTyped, inTable, inFootnote bool
	checkbox, afterCheckbox                       bool
}

func (w *spellWalk) lose(blockID, writer, shape string) {
	w.losses = append(w.losses, Loss{BlockID: blockID, Writer: writer, Shape: shape, Cause: CauseNearestSpelling})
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
	inner := context
	inner.topLevel = false
	switch {
	case node.Type == "list_item":
		inner.inList = true
		_, inner.checkbox = attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get()
	case node.Type == "blockquote":
		inner.inQuote = true
	case node.Type == "table_header" || node.Type == "table_cell":
		inner.inTable = true
	case node.Type == "footnote_definition":
		inner.inFootnote = true
	case IsTypedBlock(node.Type):
		inner.inTyped = true
	}
	w.containers, w.indexes = append(w.containers, node), append(w.indexes, 0)
	children := w.blocks(node.Children, inner)
	w.containers, w.indexes = w.containers[:len(w.containers)-1], w.indexes[:len(w.indexes)-1]
	if children == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

func (w *spellWalk) frontmatter(node *Node, context blockContext) *Node {
	var text strings.Builder
	for _, child := range node.Children {
		text.WriteString(child.Text)
	}
	if !context.topLevel || !context.first {
		attrs := Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}
		if id := node.ID(); id != "" {
			attrs.BlockID = Some(id)
		}
		code := &Node{Type: "code_block", Attrs: attrs}
		if text.Len() > 0 {
			code.Children = []*Node{{Type: "text", Text: text.String()}}
		}
		w.lose(context.blockID, WriterFrontmatter, "not-first")
		w.recordLossy(node)
		return code
	}
	spelled, shapes := nearestFrontmatter(text.String())
	if len(shapes) == 0 {
		return node
	}
	for _, shape := range shapes {
		w.lose(context.blockID, WriterFrontmatter, shape)
	}
	w.recordLossy(node)
	return &Node{Type: node.Type, Attrs: node.Attrs, Children: []*Node{{Type: "text", Text: spelled}}}
}

func (w *spellWalk) recordLossy(node *Node) {
	if w.lossy != nil {
		w.lossy[node] = true
	}
}

// canonicalFrontmatter reports whether front matter holding text reads back as text: the
// front-matter reader, which ends front matter at its first later `---` line and joins the lines
// between plain fences (parseFrontmatterBlock), reads text, as the render writes it, as that very
// text.
func canonicalFrontmatter(text string) bool {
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
	fence := func(line string) bool { return strings.TrimRight(line, " \t") == "---" }
	lines := strings.Split(written, "\n")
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
		children = w.htmlNodes(children, context, startsLines)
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
// feeds and each line feed that no line of markdown keeps written as a space, and whether the
// textblock's lines each start a markdown line (a paragraph, or a heading the render writes
// setext), which an HTML value at one is read at (htmlNodes).
func (w *spellWalk) codeLines(node *Node, children []*Node, context blockContext) ([]*Node, bool) {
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
			if strings.IndexByte(text, '\r') >= 0 {
				span.returns = true
				var written strings.Builder
				for offset := range len(text) {
					if text[offset] != '\r' {
						written.WriteByte(text[offset])
						continue
					}
					next := byte(0)
					if offset+1 < len(text) {
						next = text[offset+1]
					} else if at+1 < span.to && children[at+1].Text != "" {
						next = children[at+1].Text[0]
					}
					if next != '\n' {
						written.WriteByte('\n')
					}
				}
				text = written.String()
			}
			span.texts = append(span.texts, text)
		}
		spans = append(spans, span)
	}
	// keeps reads every line feed of a span: whether the line it opens reads on as the code's
	// (codeLineReadsOn), the line before it judged with it.
	keeps := func(children []*Node, span codeSpan) []bool {
		joined := strings.Join(span.texts, "")
		var kept []bool
		lineFrom := 0
		for offset := range len(joined) {
			if joined[offset] != '\n' {
				continue
			}
			before := joined[lineFrom:offset]
			if lineFrom == 0 {
				before = lineBefore(children, span.from) + "`" + before
			}
			end := strings.IndexByte(joined[offset+1:], '\n')
			line := ""
			if end < 0 {
				line = joined[offset+1:] + "`" + followingText(children, span.to)
			} else {
				line = joined[offset+1 : offset+1+end]
			}
			kept = append(kept, codeLineReadsOn(before, line, context))
			lineFrom = offset + 1
		}
		return kept
	}
	flat, allOrNone := context.inTable, false
	if node.Type == "heading" {
		switch {
		case HeadingLevel(node) > 2:
			flat = true
		case !holdsWrittenHardBreak(children):
			allOrNone = true
		}
	}
	verdicts := make([][]bool, len(spans))
	if !flat {
		every := true
		for index, span := range spans {
			verdicts[index] = keeps(children, span)
			every = every && !slices.Contains(verdicts[index], false)
		}
		if allOrNone && !every {
			flat = true
		}
	}
	keptAny := false
	out := children
	for index, span := range spans {
		lost := false
		feed := 0
		texts := make([]string, len(span.texts))
		for at, text := range span.texts {
			if strings.IndexByte(text, '\n') < 0 {
				texts[at] = text
				continue
			}
			written := []byte(text)
			for offset := range written {
				if written[offset] != '\n' {
					continue
				}
				if !flat && verdicts[index][feed] {
					keptAny = true
				} else {
					written[offset], lost = ' ', true
				}
				feed++
			}
			texts[at] = string(written)
		}
		for at, text := range texts {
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
		if span.returns {
			w.lose(context.blockID, WriterCode, "carriage-return")
		}
		if lost {
			w.lose(context.blockID, WriterCode, "line-feed")
		}
	}
	startsLines := !context.inTable && (node.Type == "paragraph" || HeadingLevel(node) <= 2 && (keptAny || holdsWrittenHardBreak(out)))
	return out, startsLines
}

// lineBefore is the text a textblock's inline nodes write on the line before index, back to the
// line break before it, at most 1,024 bytes of it: what a line opened after it is judged beside
// (codeLineReadsOn), which a table's delimiter row and a setext underline read.
func lineBefore(children []*Node, index int) string {
	var parts []string
	length := 0
	for at := index - 1; at >= 0 && length < 1024; at-- {
		node := children[at]
		if node.Type == "hardbreak" {
			break
		}
		if node.Type != "text" {
			parts = append(parts, "x")
			length++
			continue
		}
		text := node.Text
		if newline := strings.LastIndexByte(text, '\n'); newline >= 0 {
			parts = append(parts, text[newline+1:])
			break
		}
		parts = append(parts, text)
		length += len(text)
	}
	slices.Reverse(parts)
	return strings.Join(parts, "")
}

// followingText is the text the inline node at index writes on its own line, up to its first
// line feed: "" for no node there or one that is not text outside code.
func followingText(children []*Node, index int) string {
	if index >= len(children) || children[index].Type != "text" || isCodeText(children[index]) {
		return ""
	}
	text, _, _ := strings.Cut(children[index].Text, "\n")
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
		case node.Type == "html":
			line, _, ends = strings.Cut(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n")
		default:
			return true
		}
		if strings.TrimSpace(line) != "" {
			return true
		}
		if ends {
			return false
		}
	}
	return false
}

// htmlNodes is a textblock's inline nodes with each HTML value spelled (nearestHTML). In a
// textblock whose lines do not each start a line of markdown - a table cell, a heading written ATX -
// a value holding a line break has no spelling, since the line break ends the cell or the heading,
// and it is written as its text with each line break a space.
func (w *spellWalk) htmlNodes(children []*Node, context blockContext, startsLines bool) []*Node {
	out := children
	for index := len(children) - 1; index >= 0; index-- {
		node := children[index]
		if node.Type != "html" {
			continue
		}
		value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
		after := writesOnItsLine(out, index+1)
		start, later, afterBreak := lineStartAt(children, index)
		// A task item's checkbox stands ahead of its first paragraph's first line, so HTML there
		// opens no block.
		lineStart := startsLines && start && (later || !context.afterCheckbox)
		var written string
		var kept bool
		var shapes []string
		if !startsLines && holdsLineBreak(value) {
			written = lineBreaksAsSpaces(LineFeeds(value))
			if strings.Contains(value, "\r") {
				shapes = append(shapes, "carriage-return")
			}
			shapes = append(shapes, "line-break")
		} else {
			place := htmlPlace{lineStart: lineStart, later: later, after: after, afterBreak: startsLines && afterBreak}
			written, kept, shapes = w.nearestHTML(value, place)
		}
		if kept && written == value {
			continue
		}
		for _, shape := range shapes {
			w.lose(context.blockID, WriterHTML, shape)
		}
		w.recordLossy(node)
		if sameNodes(out, children) {
			out = slices.Clone(children)
		}
		switch {
		case kept:
			attrs := cloneAttrs(node.Attrs)
			attrs.Core = HTMLAttrs{Value: Some(written)}
			out[index] = &Node{Type: "html", Attrs: attrs}
		case written == "":
			out = slices.Delete(out, index, index+1)
		default:
			out[index] = &Node{Type: "text", Text: written}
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
			return strings.HasSuffix(node.Text, "\n"), true, false
		default:
			return false, false, false
		}
	}
	return true, false, false
}

// nearestHTML is an HTML value as its nearest spelling writes it: the value itself where it reads
// back (htmlReadsBack); with each carriage return a line feed, as an HTML value still, where that
// reads back; and otherwise that text written as text (kept false), with the shapes lost.
func (w *spellWalk) nearestHTML(value string, place htmlPlace) (written string, kept bool, shapes []string) {
	if !strings.Contains(value, "\r") && w.htmlReadsBack(value, place) {
		return value, true, nil
	}
	written = LineFeeds(value)
	if written != value {
		shapes = append(shapes, "carriage-return")
		if w.htmlReadsBack(written, place) {
			return written, true, shapes
		}
	}
	return written, false, append(shapes, "not-one-construct")
}

// htmlReadsBack reports whether an HTML value reads back as that one HTML node as the release
// before writes it (htmlProbeReadsBack), the base's bytes then standing, where place says: at a
// line's start (an HTML block opens only there), on a later line, opened by a hard break node
// (whose line the writer judges, indentHTMLLine and writeInlineHTML), with text after it on its
// line (a complete tag alone on its line opens a block), inside the quotes and list items around it
// (whose markers and laziness decide what its later lines open).
func (w *spellWalk) htmlReadsBack(value string, place htmlPlace) bool {
	key := htmlKey{value: value, place: place}
	if depth := len(w.containers); depth > 0 {
		key.container, key.index = w.containers[depth-1], w.indexes[depth-1]
	}
	if verdict, held := w.html[key]; held {
		return verdict
	}
	verdict := htmlProbeReadsBack(value, place, w.containers, w.indexes)
	if w.html == nil {
		w.html = make(map[htmlKey]bool)
	}
	w.html[key] = verdict
	return verdict
}

// htmlProbeReadsBack writes value as the release before writes it (a base render, which spells
// nothing) in a paragraph standing where place says, inside the quotes and list items of containers
// (htmlProbeBlock), and reports whether the rendering reads back as those blocks around one
// paragraph holding one HTML node of that value as a paragraph reads it: each later line without
// the spaces and tabs it opens with, which a paragraph's later line drops, as it does on every line
// of the release before's writing.
func htmlProbeReadsBack(value string, place htmlPlace, containers []*Node, indexes []int) bool {
	html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	var children []*Node
	switch {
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
	r, err := renderDocumentWith(probe, maxSpanCells, false, false, renderOptions{base: true})
	if err != nil {
		return false
	}
	read, err := parseMarkdown(renderingReader, r.b.String(), fromStart, dropLeadingMark, false, "", readBackBudget(), nil)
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
	want := paragraphLinesAsRead(value)
	count, verdict := 0, false
	for _, child := range read.Children {
		if child.Type == "html" {
			count++
			verdict = attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value() == want
		}
	}
	return verdict && count == 1
}

// htmlProbeBlock is paragraph inside the quotes and list items of containers, each holding the
// block at the walk's index in it (indexes): a quote as itself, and a list item alone in a list of
// its kind, numbered as it is, behind a fenced code block and with no checkbox where that block is
// not the item's first, since an item's checkbox stands only before its first block. The other
// containers write no prefix before a line of the blocks inside them, so the probe leaves them out.
func htmlProbeBlock(paragraph *Node, containers []*Node, indexes []int) *Node {
	block := paragraph
	for depth := len(containers) - 1; depth >= 0; depth-- {
		container, index := containers[depth], indexes[depth]
		attrs := container.Attrs
		children := []*Node{block}
		switch container.Type {
		case "blockquote", "bullet_list":
		case "ordered_list":
			list := attrsOf[OrderedListAttrs](attrs.Core)
			list.Order = Some(float64(IntOr(list.Order, 1) + index))
			attrs.Core = list
		case "list_item":
			if index > 0 {
				item := attrsOf[ListItemAttrs](attrs.Core)
				item.Checked = Null[bool]()
				attrs.Core = item
				filler := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "p"}}}
				children = []*Node{filler, block}
			}
		default:
			continue
		}
		block = &Node{Type: container.Type, Attrs: attrs, Children: children}
	}
	return block
}

// paragraphLinesAsRead is text with each line after its first without the spaces and tabs it opens
// with, as a paragraph's later line reads.
func paragraphLinesAsRead(text string) string {
	if strings.IndexByte(text, '\n') < 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	for index := 1; index < len(lines); index++ {
		lines[index] = strings.TrimLeft(lines[index], " \t")
	}
	return strings.Join(lines, "\n")
}

// codeLineReadsOn reports whether a code span's line, written raw after a line feed as the render
// writes it, reads on as the code's: it is not blank, it is indented four columns or more (indented
// code interrupts no paragraph), or it opens no block after before, the line ahead of it
// (paragraphLineOpens).
func codeLineReadsOn(before, line string, context blockContext) bool {
	trimmed := strings.TrimLeft(line, " \t")
	if trimmed == "" {
		return false
	}
	if columnOf([]byte(line[:len(line)-len(trimmed)])) >= 4 {
		return true
	}
	return !paragraphLineOpens(before, trimmed, context.inList || context.inQuote || context.inTyped || context.inFootnote)
}

// paragraphLineOpens reports whether line, a line of markdown written raw (lazily) after before, a
// line of a paragraph, opens something other than the paragraph's next line, to either reader: a
// quote marker (which a quote around the paragraph would take as its own), a list item inside a
// container (inContainer: a list item there ends the paragraph whatever its number, since the
// container's line is lazy), a typed block's fence, a block of HTML the browser editor's engine
// opens there (htmlBlockStart), or any block the parser reads after before - a heading, a fence, a
// rule, a setext underline, a table's delimiter row, a footnote definition. A parse that refuses
// either reading opens something too.
func paragraphLineOpens(before, line string, inContainer bool) bool {
	switch {
	case line == "":
		return true
	case line[0] == '>':
		return true
	case strings.HasPrefix(line, ":::"):
		return true
	case inContainer && opensListItem(line):
		return true
	case line[0] == '<' && htmlBlockStart(line, true):
		return true
	}
	want := blockKinds(before + "\nx")
	return want == nil || !slices.Equal(want, blockKinds(before+"\n"+line))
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
		}
		if marker == 0 || marker >= len(line) || line[marker] != '.' && line[marker] != ')' {
			return false
		}
		marker++
	}
	return marker == len(line) || line[marker] == ' ' || line[marker] == '\t'
}
