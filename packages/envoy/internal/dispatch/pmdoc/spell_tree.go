package pmdoc

import (
	"slices"
	"strings"
)

type spellWalk struct {
	html       map[htmlKey]bool
	origin     map[*Node]*Node
	shapes     map[*Node][]string
	deleted    []Loss
	containers []*Node
	indexes    []int
	spelling   *spellBudget
}

type htmlPlace struct {
	lineStart, later, after, afterBreak bool
}

type htmlKey struct {
	value     string
	place     htmlPlace
	container *Node
	index     int
	textblock *Node
	inline    int
}

type htmlLine struct {
	textblock *Node
	index     int
	before    []*Node
}

type blockContext struct {
	topLevel, first                               bool
	blockID                                       string
	inList, inQuote, inTyped, inTable, inFootnote bool
	checkbox, afterCheckbox                       bool
	spelling                                      *spellBudget
}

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

func (w *spellWalk) spelled(node, written *Node, shapes []string) {
	if w.origin == nil || written == node {
		return
	}
	w.origin[written] = node
	if len(shapes) > 0 {
		w.shapes[written] = shapes
	}
}

func canonicalFrontmatter(text string) bool {
	if spellIndexByte(text, '\r') >= 0 {
		return false
	}
	spellCopyWork.Add(2 * uint64(len(text)+1))
	front, rest, _ := parseFrontmatterBlock([]byte(text + "\n"))
	return front != nil && rest == len(text)+1 && len(front.Children) == 1 && front.Children[0].Text == text
}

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
	spellCopyWork.Add(uint64(3 * len(spelled)))
	if len(shapes) == 0 {
		shapes = append(shapes, "empty-text")
	}
	return spelled, shapes
}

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

type codeSpan struct {
	from, to int
	texts    []string
	returns  bool
}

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

const lineBeforeBytes = 1024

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

func followingText(children []*Node, index int) string {
	if index >= len(children) || children[index].Type != "text" || isCodeText(children[index]) {
		return ""
	}
	text, _, _ := strings.Cut(children[index].Text, "\n")
	spellScanWork.Add(uint64(len(children[index].Text)))
	return text
}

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

func probeFiller() *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "p"}}}
}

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
