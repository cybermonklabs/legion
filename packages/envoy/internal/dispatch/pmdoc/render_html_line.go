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

// writeInlineHTML writes n's inline HTML value. A value holding a line feed in a paragraph has its
// later lines written behind the prefix of the containers around the paragraph where, written as
// they are, they would leave those containers (writeHTMLLines): a whole block of HTML the paragraph
// holds alone (flowHTMLOf), and a value whose lines would take something written after the
// paragraph out of them (htmlLinesPlaced). Every other value off a hard break's line is written as
// it is. A value on the line a hard break opens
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
// probes and the writing are linear in the value's size.
func (r *renderer) writeInlineHTML(n *Node, value, prefix string, onBreakLine bool) {
	first, rest, multiline := strings.Cut(value, "\n")
	if multiline && !onBreakLine && r.paragraph.open {
		if n == r.paragraph.flow {
			r.writeHTMLLines(first, rest, prefix)
			return
		}
		if columns, placed := r.htmlLinesPlaced(n, value, prefix); placed {
			r.writeHTMLLines(first, rest, prefix+columns)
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
	kinds := blockKinds(head)
	indented := prefix + pastAnyBlock
	var probe []byte
	// continues reports whether line, written at form after above, reads as the last line of the
	// paragraph above it in its containers. goldmark takes the spaces and tabs off the end of a
	// paragraph's last line, so the line is compared without them.
	continues := func(above []byte, form, line string) bool {
		probe = append(append(append(append(append(append(probe[:0], head...), '\n'), above...), '\n'), form...), line...)
		root, err := blockReader.parse(probe, false, readBackBudget(), fromStart)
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
		above := r.b.Bytes()[aboveFrom:aboveTo]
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

// flowHTMLOf is the html node paragraph n holds alone where it is written as a whole block of HTML
// in the containers around n, and whether that block runs to a blank line, as kinds 6 and 7 do: a
// value the browser editor's parser reads as one block holding every line of it (htmlFlowWhole),
// in a list item, a quote or a footnote definition, or a typed block one of those holds, where
// those containers' prefix before each later line keeps the block in them. A value written so
// keeps its characters and its container in both readers. The paragraph opens the block only on
// its own first line, so not after a task item's checkbox, and no later line may close the typed
// block it stands right in (valueClosesTypedBlock). At the document's level and right in a
// top-level typed block no prefix is written, and a value is written as it is.
func (r *renderer) flowHTMLOf(n *Node) (*Node, bool) {
	if len(n.Children) != 1 || n.Children[0].Type != "html" || r.loneCRHTML[n.Children[0]] {
		return nil, false
	}
	frame := r.scope()
	if frame.items == 0 && frame.quotes == 0 && frame.footnote == nil || r.checkboxEnd == r.b.Len() {
		return nil, false
	}
	value := attrsOf[HTMLAttrs](n.Children[0].Attrs.Core).Value.Value()
	kind, whole := htmlFlowWhole(value)
	if !whole || r.valueClosesTypedBlock(value) {
		return nil, false
	}
	return n.Children[0], kind == ast.HTMLBlockType6 || kind == ast.HTMLBlockType7
}

// htmlLinesPlaced reports whether the later lines of n's value, which holds a line feed, are
// written behind prefix, and how many more columns past it: where, written as they are, they would
// leave the containers around the paragraph (htmlLinesLeave) and take something written after it
// out of them (escapedFollows). A line of more than spaces and tabs leaves every container that
// writes a prefix, and a line of spaces and tabs alone each quote. The first line of an item's
// first block, on the item's marker line, sets the item's content column: the spaces before a
// block of HTML opening there, three at most, are the item's, so its later lines stand that much
// further in. A value holding a lone carriage return, which no writing keeps (loneCRHTML), is
// written as it is, and so is one a later line of which would close the typed block around it.
func (r *renderer) htmlLinesPlaced(n *Node, value, prefix string) (string, bool) {
	if r.loneCRHTML[n] || r.valueClosesTypedBlock(value) {
		return "", false
	}
	first, _, _ := strings.Cut(value, "\n")
	flow := r.paragraph.from == r.b.Len() && r.checkboxEnd != r.b.Len() && htmlFlowKind(first, 0) != 0
	nonBlank, blank := htmlLinesLeave(value, flow)
	outer, outerQuote := -1, -1
	for index, frame := range r.scopes {
		switch frame.node.Type {
		case "blockquote":
			if outerQuote < 0 {
				outerQuote = index
			}
			fallthrough
		case "list_item", "footnote_definition":
			if outer < 0 {
				outer = index
			}
		}
	}
	if !(nonBlank && outer >= 0 && r.escapedFollows(outer) || blank && outerQuote >= 0 && r.escapedFollows(outerQuote)) {
		return "", false
	}
	line := r.b.Bytes()[markdownLineStart(r.b.Bytes(), r.b.Len()):]
	if !flow || r.scope().node.Type != "list_item" || string(line) == prefix {
		return "", true
	}
	return first[:len(first)-len(strings.TrimLeft(first, " "))], true
}

// htmlLinesLeave reports how the later lines of value, written as they are with no prefix, leave
// the containers around the paragraph holding it: nonBlank where a line of more than spaces and
// tabs stands where no container takes it lazily - after the first line opened a block of HTML
// (flow), whose lines no container takes so, or after a line of spaces and tabs alone ended the
// paragraph - and blank where a line of spaces and tabs alone stands, which ends every quote
// around it.
func htmlLinesLeave(value string, flow bool) (nonBlank, blank bool) {
	_, rest, _ := strings.Cut(value, "\n")
	ended := flow
	for {
		line, after, more := strings.Cut(rest, "\n")
		if strings.Trim(strings.TrimSuffix(line, "\r"), " \t") == "" {
			blank, ended = true, true
		} else if ended {
			nonBlank = true
		}
		if !more {
			return nonBlank, blank
		}
		rest = after
	}
}

// escapedFollows reports whether something written after the paragraph being written stands in
// the container of scopes[outer], so that a line that ends that container would take it out too: a
// block after the paragraph, or after a container between, the closing fence of a typed block
// between, an item after a list item, or a block after a list one of those items holds. An item
// after the outer container itself, a list item, stands in its list, which that line ends too;
// what follows a quote or a footnote definition stands outside it.
func (r *renderer) escapedFollows(outer int) bool {
	if r.paragraph.hasNext {
		return true
	}
	for index := len(r.scopes) - 1; index > outer; index-- {
		frame := r.scopes[index]
		if _, typed := typedBlock(frame.node.Type); typed || frame.hasNext || frame.listHasNext {
			return true
		}
	}
	return r.scopes[outer].node.Type == "list_item" && r.scopes[outer].hasNext
}

// valueClosesTypedBlock reports whether a later line of value, written behind the prefix of the
// typed block the paragraph stands right in, would close that block: colons alone, as many as its
// fence or more, under four columns in (closesTypedBlock).
func (r *renderer) valueClosesTypedBlock(value string) bool {
	frame := r.scope()
	if frame.typed == nil {
		return false
	}
	if _, typed := typedBlock(frame.node.Type); !typed {
		return false
	}
	_, rest, _ := strings.Cut(value, "\n")
	for {
		line, after, more := strings.Cut(rest, "\n")
		if fenceColons(line) >= frame.typed.colons && textColumn(line, 0) < 4 {
			return true
		}
		if !more {
			return false
		}
		rest = after
	}
}

// writeHTMLLines writes an HTML value, first and the lines after it in rest, each later line
// behind the prefix of the containers around it (htmlLinePrefix). A value's last line feed, with
// nothing after it, is written as the end of the line before it in a list item with no quote
// between, where a line holding only its prefix would be a blank line of the item, which the
// browser editor reads as spacing it, and no block of HTML holds that line feed in either reader.
func (r *renderer) writeHTMLLines(first, rest, prefix string) {
	r.writeSyntax(first)
	for {
		line, after, more := strings.Cut(rest, "\n")
		if !more && line == "" && r.itemBelowQuotes() != nil {
			return
		}
		r.writeSyntax("\n")
		r.writeSyntax(r.htmlLinePrefix(prefix, line))
		r.writeSyntax(line)
		if !more {
			return
		}
		rest = after
	}
}

// htmlLinePrefix is the prefix written before line, a later line of an HTML value: prefix, except
// on a line of spaces and tabs alone, which the container prefix takes nothing of. A footnote
// definition's continuation takes no columns of such a line, so a footnote definition with no quote
// between writes no indentation of its own there, where those columns would be the value's; an
// empty line takes the prefix without its trailing spaces, as a blank line between blocks does.
func (r *renderer) htmlLinePrefix(prefix, line string) string {
	if strings.Trim(strings.TrimSuffix(line, "\r"), " \t") != "" {
		return prefix
	}
	if frame := r.scope(); frame.footnote != nil && frame.quotes == frame.footnote.quotes {
		prefix = prefix[:frame.footnote.indentAt] + prefix[frame.footnote.indentAt+len(definitionIndent):]
	}
	if line == "" {
		return strings.TrimRight(prefix, " ")
	}
	return prefix
}

// loneCRHTML is each html node of written, which asWritten wrote from doc, whose value doc holds
// with a lone carriage return (HoldsALoneCR), in a paragraph, or nil where none is. asWritten keeps
// doc's blocks, and each textblock's html nodes in their order (htmlOnBreakLines), so the two
// trees are walked together.
func loneCRHTML(doc, written *Node) map[*Node]bool {
	var found map[*Node]bool
	var walk func(node, written *Node)
	walk = func(node, written *Node) {
		switch node.Type {
		case "paragraph":
			next := 0
			for _, child := range node.Children {
				if child.Type != "html" {
					continue
				}
				for written.Children[next].Type != "html" {
					next++
				}
				if HoldsALoneCR(attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()) {
					if found == nil {
						found = map[*Node]bool{}
					}
					found[written.Children[next]] = true
				}
				next++
			}
		case "heading", "table_cell", "table_header":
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

// htmlOnBreakLines is each html node of written, which asWritten wrote from doc, that stands in
// doc on the line a hard break node opens in a paragraph outside a table cell or in a heading of
// level 1 or 2: after a hard break that is no soft break, with no other line ending between the
// two - no soft break, no line feed in text, code included, and no HTML value holding a line feed.
// It reads doc's own nodes, since asWritten writes a soft break as a space and a line feed in text
// as a hard break. asWritten keeps doc's blocks, and each textblock's html nodes in their order, so
// the two trees are walked together. It is nil where no html node stands so. A heading of level 1
// or 2 that holds a hard break before another inline node is written setext, its lines as a
// paragraph's (heading), so its HTML is found as a paragraph's is. A heading of level 3 to 6,
// written ATX on one line, and a table cell hold none, so no line a hard break opens there is
// judged, nor any later line of its HTML: the HTML is written as it is. The browser editor's writer
// reads the same set (htmlOnBreakLines in packages/proof-editor/src/hard-break-before-html.ts).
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
			open, next := false, 0
			for _, child := range node.Children {
				switch child.Type {
				case "hardbreak":
					open = !attrsOf[HardbreakAttrs](child.Attrs.Core).IsInline.Value()
				case "text":
					open = open && !strings.Contains(child.Text, "\n")
				case "html":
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
					value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
					open = open && !strings.Contains(value, "\n")
				}
			}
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

// pastAnyBlock is four columns of indentation: CommonMark opens no block on a line indented so far
// past its container's content, and the indented code such a line would be cannot interrupt a
// paragraph.
const pastAnyBlock = "    "

// indentHTMLLine ends the line inline HTML opens after a hard break (htmlLineAt), which runs from
// there to the end of the markdown written: where Go's reader refuses the HTML's line, as written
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
	if !refusesBlockHTML(append(append(probe, before...), line...)) {
		return
	}
	r.b.WriteString(pastAnyBlock)
	written := r.b.Bytes()
	copy(written[at+len(pastAnyBlock):], written[at:len(written)-len(pastAnyBlock)])
	copy(written[at:], pastAnyBlock)
	// The offsets on the line are the last ones recorded.
	r.shiftOffsets(at-1, len(pastAnyBlock))
	r.htmlLine = markdownLineStart(written, at)
}

// refusesBlockHTML reports whether Go's reader refuses source for a block of HTML (ErrBlockHTML):
// one that goldmark's block parser, which the reader keeps, opens, or one that the browser
// editor's parser opens on a line goldmark gives a paragraph (htmlFlowRefusal). It reads source
// with the reader Parse reads with and refuses its blocks as Parse does (refuseBlocks).
func refusesBlockHTML(source []byte) bool {
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err == nil {
		err = refuseBlocks(root, source, fromStart.line)
	}
	return errors.Is(err, ErrBlockHTML)
}
