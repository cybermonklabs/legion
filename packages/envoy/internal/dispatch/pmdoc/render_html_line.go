package pmdoc

import (
	"bytes"
	"errors"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// htmlProbeHead opens the list items, quotes and footnote definitions the textblock being written
// stands in, each with a marker of its kind, and a paragraph in them of a lone `|`, a line no table
// heads: a line after it, written behind its prefix or lazily, reads as a later line of that
// paragraph would in the textblock. A typed block adds nothing to its lines' prefix, so the probe
// opens none, and a line is read there as it would be outside the typed block.
func (r *renderer) htmlProbeHead() string {
	var opener strings.Builder
	previous := ""
	for _, frame := range r.scopes {
		part := strings.TrimPrefix(frame.prefix, previous)
		switch frame.node.Type {
		case "list_item":
			opener.WriteString("- " + part[2:])
		case "footnote_definition":
			opener.WriteString("[^html]: ")
		default:
			opener.WriteString(part)
		}
		previous = frame.prefix
	}
	opener.WriteString("|")
	return opener.String()
}

// writeInlineHTML writes an inline HTML value. A value on the line a hard break opens
// (onBreakLine, htmlOnBreakLines) that holds a line feed has each later line judged after the real
// line above it, as Go's reader reads the two in their containers: the line the value starts on,
// as the run wrote it, the text and the marks before the value included (indentHTMLLine indents it
// where the value stands right after the break), then each later line as written. A later line
// loses its leading whitespace and is written bare where Go reads that as the paragraph's line,
// else behind the container prefix where that is, else four columns past the paragraph's content,
// where no reader opens a block, ends the paragraph or makes a heading or a table of the lines
// above. A line no text holds as the paragraph's, and every line after it, is written as the value
// holds it, behind the prefix: a line of whitespace alone ends the paragraph however it is
// indented, and where even four columns in do not keep the line in the paragraph - a typed block's
// opening, and, where no quote's marker opens the line, any directive, each of which Go's reader
// refuses in a paragraph however it is indented (paragraphDirectiveReason) - no other indentation
// does. Each probe reads the containers' openers, a lone `|`, which is a paragraph line no table
// heads, the line above and the candidate: one line of the value besides the candidate, so the
// probes and the writing are linear in the value's size. A value alone in paragraph whose first
// line opens a block of HTML (renderer.blockOfHTML, which a render in the release before's bytes
// never takes) is that block: it ends where a line does not continue its containers, which a lazy
// line cannot do, so each later line is written behind the containers' prefix, which both readers
// take off the block's lines. Every other value is written as it is; paragraph is nil for a value
// in any other textblock.
func (r *renderer) writeInlineHTML(value, prefix string, onBreakLine bool, paragraph *Node) {
	first, rest, multiline := strings.Cut(value, "\n")
	if multiline && prefix != "" {
		if _, alone := r.blockOfHTML(paragraph); alone && htmlBlockStart(first, false) {
			r.writeSyntax(first)
			for line := range strings.SplitSeq(rest, "\n") {
				r.writeSyntax("\n" + prefix + line)
			}
			return
		}
	}
	if !multiline || !onBreakLine {
		r.writeSyntax(value)
		return
	}
	aboveFrom := markdownLineStart(r.b.Bytes(), r.b.Len())
	r.writeSyntax(first)
	r.indentHTMLLine()
	head := r.htmlProbeHead()
	kinds := blockKindsIn(head, r.budget)
	indented := prefix + pastAnyBlock
	var probe []byte
	// continues reports whether line, written at form after above, reads as the last line of the
	// paragraph above it in its containers. goldmark takes the spaces and tabs off the end of a
	// paragraph's last line, so the line is compared without them.
	continues := func(above []byte, form, line string) bool {
		probe = append(append(append(append(append(append(probe[:0], head...), '\n'), above...), '\n'), form...), line...)
		root, err := blockReader.parse(probe, false, r.budget.reading(readBackBudget()), fromStart)
		if err != nil || refuseBlocks(root, probe, fromStart.line) != nil {
			return false
		}
		count := 0
		var last ast.Node
		_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if entering && node.Type() == ast.TypeBlock {
				if count == len(kinds) || kinds[count] != node.Kind() {
					count = -1
					return ast.WalkStop, nil
				}
				count++
				if node.Kind() == ast.KindParagraph || node.Kind() == ast.KindTextBlock {
					last = node
				}
			}
			return ast.WalkContinue, nil
		})
		if count != len(kinds) || last == nil || last.Lines().Len() < 3 {
			return false
		}
		segment := last.Lines().At(last.Lines().Len() - 1)
		return strings.Trim(string(segment.Value(probe)), " \t") == strings.TrimRight(line, " \t")
	}
	held := false
	for {
		line, after, more := strings.Cut(rest, "\n")
		aboveTo := r.b.Len()
		r.writeSyntax("\n")
		r.htmlLine = r.b.Len()
		above := r.heldEscaped(aboveFrom, aboveTo)
		bare := strings.TrimLeft(line, " \t")
		switch {
		case held || bare == "":
			held = true
			r.writeSyntax(prefix)
			r.writeSyntax(line)
		case continues(above, "", bare):
			r.writeSyntax(bare)
		case prefix != "" && continues(above, prefix, bare):
			r.writeSyntax(prefix)
			r.writeSyntax(bare)
		case continues(above, indented, bare):
			r.writeSyntax(indented)
			r.writeSyntax(bare)
		default:
			held = true
			r.writeSyntax(prefix)
			r.writeSyntax(line)
		}
		aboveFrom = r.htmlLine
		if !more {
			break
		}
		rest = after
	}
}

// htmlOnBreakLines is each html node of written, which asWritten wrote from doc, that stands in
// doc on the line a hard break node opens in a paragraph outside a table cell or in a heading of
// level 1 or 2: after a hard break that is no soft break, with no other line ending between the
// two - no soft break, no line feed in text, code included, and no HTML value holding a line feed.
// It reads doc's own nodes, since asWritten writes a soft break as a space and a line feed in text
// as a hard break. asWritten keeps doc's blocks, and each textblock's html nodes in their order, so
// the two trees are walked together. It is nil where no html node stands so. A heading of level 1
// or 2 that holds a hard break is written setext, its lines as a paragraph's (heading), so its HTML
// is found as a paragraph's is. A heading of level 3 to 6, written ATX on one line, and a table
// cell hold none, so no line a hard break opens there is judged, nor any later line of its HTML:
// the HTML is written as it is. The browser editor's writer reads the same set (htmlOnBreakLines
// in packages/proof-editor/src/hard-break-before-html.ts).
func htmlOnBreakLines(doc, written *Node) map[*Node]bool {
	var found map[*Node]bool
	var walk func(node, written *Node)
	walk = func(node, written *Node) {
		switch node.Type {
		case "table_cell", "table_header":
		case "paragraph", "heading":
			if node.Type == "heading" && HeadingLevel(node) > 2 {
				return
			}
			next := 0
			walkBreakLines(node.Children, writtenLineEnd, func(index int, open bool) {
				if node.Children[index].Type != "html" {
					return
				}
				for written.Children[next].Type != "html" {
					next++
				}
				if open {
					if found == nil {
						found = map[*Node]bool{}
					}
					found[written.Children[next]] = true
				}
				next++
			})
		default:
			for index, child := range node.Children {
				if !isInlineNodeType(child.Type) {
					walk(child, written.Children[index])
				}
			}
		}
	}
	walk(doc, written)
	return found
}

// walkBreakLines calls on with each of a textblock's inline nodes and whether it stands on the line
// a hard break opens: after a hard break that is no soft break, with no line ending between the
// two, where ends reports whether a node other than a hard break ends that line.
func walkBreakLines(children []*Node, ends func(*Node) bool, on func(index int, open bool)) {
	open := false
	for index, child := range children {
		on(index, open)
		if child.Type == "hardbreak" {
			open = !attrsOf[HardbreakAttrs](child.Attrs.Core).IsInline.Value()
		} else if open {
			open = !ends(child)
		}
	}
}

// writtenLineEnd reports whether node, as a render writes it, ends the line it stands on: a text,
// code included, or an HTML value holding a line feed.
func writtenLineEnd(node *Node) bool {
	switch node.Type {
	case "text":
		return strings.Contains(node.Text, "\n")
	case "html":
		return strings.Contains(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n")
	}
	return false
}

// pastAnyBlock is four columns of indentation: CommonMark opens no block on a line indented so far
// past its container's content, and the indented code such a line would be cannot interrupt a
// paragraph.
const pastAnyBlock = "    "

// indentHTMLLine ends the line inline HTML opens after a hard break (htmlLineAt), which runs from
// there to the end of the markdown written: where Parse refuses the HTML's line, as written
// and unindented, as a paragraph's later line (refusesBlockHTML), four spaces are written before
// it, and each offset recorded on it (shiftOffsets) moves with them. The line is asked about after
// the line `x\`, with no container around it: it stands past its containers' prefix, which both
// readers take off before they decide whether a block opens on it. A value holding a line feed
// ends its first line here before writeInlineHTML writes its later lines. No text character starts
// the line, so nothing is held on it (heldLineStart). The line after it is read after it (htmlLine).
func (r *renderer) indentHTMLLine() {
	at := r.htmlLineAt
	if at == 0 {
		return
	}
	r.htmlLineAt = 0
	line := r.b.Bytes()[at:]
	if end := bytes.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	const before = "x\\\n"
	probe := make([]byte, 0, len(before)+len(line))
	if !refusesBlockHTML(append(append(probe, before...), line...), r.budget) {
		return
	}
	r.writeSyntax(pastAnyBlock)
	written := r.b.Bytes()
	copy(written[at+len(pastAnyBlock):], written[at:len(written)-len(pastAnyBlock)])
	copy(written[at:], pastAnyBlock)
	// The offsets on the line are the last ones recorded.
	r.shiftOffsets(at-1, len(pastAnyBlock))
	r.htmlLine = markdownLineStart(written, at)
}

// refusesBlockHTML reports whether Parse refuses source for a block of HTML (ErrBlockHTML): one
// that goldmark's block parser, which the reader keeps, opens, or one that the browser editor's
// parser opens on a line goldmark gives a paragraph (htmlFlowRefusal). Either ends the paragraph
// above it, which a document's read of the first (blocksOfHTMLRead) does too. It reads source with
// the reader Parse reads with and refuses its blocks as Parse does (refuseBlocks). The spelling u
// counts what it reads.
func refusesBlockHTML(source []byte, u *spellBudget) bool {
	root, err := blockReader.parse(source, false, u.reading(readBackBudget()), fromStart)
	if err == nil {
		err = refuseBlocks(root, source, fromStart.line)
	}
	return errors.Is(err, ErrBlockHTML)
}
