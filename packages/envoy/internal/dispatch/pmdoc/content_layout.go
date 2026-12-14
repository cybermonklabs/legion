package pmdoc

import "strings"

// P's own child selection and layout (ContentDigest). Neither runs a Markdown reader or renderer
// over the document, and the read-back helper writtenChildren is never called.

// contentChildren is the children P keeps of n: all of them, but for a list item that opens with
// one paragraph holding no content (holdsNoContent) right before a paragraph that holds some, whose
// opener goes. That is the one shape a writer writes as the item without the opener and every
// reader reads back so; a longer run of empty paragraphs, a paragraph of breaks alone, a sole empty
// paragraph and an empty opener before any other block stay, since no writer drops them alike.
// The checkbox is the item's and stays whatever its children are.
func contentChildren(n *Node) []*Node {
	children := n.Children
	if n.Type == "list_item" && len(children) > 1 && holdsNoContent(children[0]) &&
		children[1].Type == "paragraph" && !holdsNoContent(children[1]) {
		return children[1:]
	}
	return children
}

// holdsNoContent reports whether block is a paragraph that P reads as holding nothing: each of its
// children an empty text under no mark the rendering writes. An id, a carried attribute or an anchor
// mark is no content, so it leaves the paragraph empty; a break, an image, any other inline node,
// text, or a written mark on empty text is content.
func holdsNoContent(block *Node) bool {
	if block.Type != "paragraph" {
		return false
	}
	for _, child := range block.Children {
		if child.Type != "text" || child.Text != "" {
			return false
		}
		for _, mark := range child.Marks {
			if renderedMarkTypes[mark.Type] {
				return false
			}
		}
	}
	return true
}

// contentSpreads is the effective spread of each list and list item of doc, in document order:
// the spread the browser editor's parser reads for it from the lines the writer writes doc in.
//
// layoutWriter writes those lines' skeleton: each line's container prefixes and markers as the
// writer writes them, an `x` where the writer writes a block's text and nothing where it writes a
// blank line, with the writer's own rules deciding where each blank line goes (blanksBetweenItems,
// itemBlockBlanks, blanksBetweenBlocks, quotedListEndBlanks and the typed block's). The parser's
// line machine then reads the skeleton with each container opening at the source node the writer
// opened it for, and its reduction (moveContainerExits, prepareLists) gives each list and item its
// spread, so a blank line spreads the same list or item here as in a reading of the markdown.
// Text never moves a blank line, so the skeleton needs none of it.
func contentSpreads(doc *Node) []bool {
	written := asWritten(doc)
	if holdsOnlyAnEmptyParagraph(written) {
		return nil
	}
	w := layoutWriter{r: &renderer{}, openings: map[int][]opening{}, held: map[int]bool{}, closing: map[int]any{}}
	w.blocks(written.Children, "")
	machine := newMachine(newSourceLines(w.b))
	machine.openings, machine.flowHeld, machine.fenceClosing = w.openings, w.held, w.closing
	found := machine.spreads()
	var out []bool
	Walk(written, func(node *Node) bool {
		if isList(node) || node.Type == "list_item" {
			out = append(out, found[node])
		}
		return true
	})
	return out
}

// layoutWriter writes a document's line skeleton (contentSpreads) as renderer.blocks writes its
// lines, keeping the renderer's container frames in r, whose spacing rules read nothing else.
type layoutWriter struct {
	r     *renderer
	b     []byte
	line  int
	depth int
	// openings, held and closing are, by line, the containers that open on it, whether a code
	// block holds it, and the typed block whose closing fence it is (lineMachine).
	openings map[int][]opening
	held     map[int]bool
	closing  map[int]any
	// otherListMarker and listAfterTable are the renderer's fields of those names; opened is a
	// quote whose lone marker line itemBlocks wrote, so the quote opened there.
	otherListMarker, listAfterTable bool
	opened                          *Node
}

func (w *layoutWriter) write(text string) {
	w.b = append(w.b, text...)
	w.line += strings.Count(text, "\n")
}

func (w *layoutWriter) open(entry opening) {
	w.openings[w.line] = append(w.openings[w.line], entry)
}

func blankLines(prefix string, blanks int) string {
	return strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks)
}

func (w *layoutWriter) blocks(nodes []*Node, prefix string) {
	otherMarkers := otherListMarkers(nodes)
	for index, n := range nodes {
		if index > 0 {
			w.write("\n" + blankLines(prefix, 1))
		}
		w.otherListMarker = otherMarkers[index]
		w.block(n, prefix)
	}
	if len(nodes) > 0 {
		w.write("\n")
	}
}

func (w *layoutWriter) blocksNoTrailing(nodes []*Node, prefix string) {
	otherMarkers := otherListMarkers(nodes)
	for index, n := range nodes {
		if index > 0 {
			w.write("\n" + blankLines(prefix, w.r.blanksBetweenBlocks(nodes[index-1], n)) + prefix)
		}
		w.otherListMarker = otherMarkers[index]
		w.block(n, prefix)
	}
}

func (w *layoutWriter) itemBlocks(blocks []*Node, spread bool, prefix, indent string) {
	otherMarkers := otherListMarkers(blocks)
	for index, child := range blocks {
		afterTable := false
		if index > 0 {
			blanks, quoteLine := w.r.itemBlockBlanks(blocks, index, spread)
			w.write("\n" + blankLines(prefix, blanks) + indent)
			if quoteLine {
				w.open(opening{kind: kindQuote, node: child, depth: w.depth})
				w.opened = child
				w.write(">\n" + indent)
			}
			afterTable = blanks == 0 && blocks[index-1].Type == "table"
		}
		w.otherListMarker = otherMarkers[index]
		w.listAfterTable = afterTable && isList(child)
		w.block(child, indent)
	}
}

// quotedListEnd writes the blank lines that end a quote or a typed block inside one.
func (w *layoutWriter) quotedListEnd(blocks []*Node, prefix string, atFence bool) {
	if blanks := w.r.quotedListEndBlanks(blocks, atFence); blanks > 0 {
		w.write(strings.Repeat("\n"+strings.TrimRight(prefix, " "), blanks))
	}
}

func (w *layoutWriter) block(n *Node, prefix string) {
	switch n.Type {
	case "paragraph":
		if len(n.Children) > 0 {
			w.write("x")
		}
	case "heading", "hr", "table", "frontmatter":
		w.write("x")
	case "code_block":
		w.code(n, prefix)
	case "blockquote":
		if w.opened != n {
			w.open(opening{kind: kindQuote, node: n, depth: w.depth})
		}
		w.write("> ")
		w.r.enter(n, prefix+"> ")
		w.depth++
		w.blocksNoTrailing(n.Children, prefix+"> ")
		w.quotedListEnd(n.Children, prefix+"> ", w.r.quoteEndsAtFence())
		w.depth--
		w.r.leave()
	case "bullet_list", "ordered_list":
		w.list(n, prefix)
	case "footnote_definition":
		w.open(opening{kind: kindDefinition, node: n, depth: w.depth})
		if w.r.definitionOpensOnALaterLine() {
			w.write("[^x]:\n" + prefix + definitionIndent)
		} else {
			w.write("[^x]: ")
		}
		tightAround := w.r.inTightItemBelowQuotes()
		w.r.enter(n, prefix+definitionIndent)
		w.depth++
		if tightAround {
			w.itemBlocks(n.Children, false, prefix, prefix+definitionIndent)
		} else {
			w.blocksNoTrailing(n.Children, prefix+definitionIndent)
		}
		w.depth--
		w.r.leave()
	default:
		if _, typed := typedBlock(n.Type); typed {
			w.typed(n, prefix)
		}
	}
}

func (w *layoutWriter) list(n *Node, prefix string) {
	other, afterTable := w.otherListMarker, w.listAfterTable
	w.listAfterTable = false
	start := 1
	if n.Type == "ordered_list" {
		start = IntOr(attrsOf[OrderedListAttrs](n.Attrs.Core).Order, 1)
	}
	readsLoose := loosenessReadsSpread(n)
	depth := w.depth
	w.depth++
	for index, item := range n.Children {
		if index > 0 {
			w.write("\n" + blankLines(prefix, w.r.blanksBetweenItems(n, index)) + prefix)
		}
		marker := listItemMarker(n.Type == "ordered_list", orderedListNumber(start, index), other)
		w.open(opening{kind: kindList, node: n, item: item, newList: index == 0, depth: depth})
		w.write(marker)
		if _, ok := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); ok && !opensWithEmptyParagraph(item) {
			w.write("[ ] ")
		}
		indent := prefix + strings.Repeat(" ", len(marker))
		children := item.Children
		skipped, bare := itemOpening(item, index == 0 && afterTable)
		if skipped {
			children = children[1:]
		}
		w.r.enterItem(item, indent, readsLoose)
		if bare {
			w.write("\n" + indent)
		}
		w.itemBlocks(children, listSpread(item).Value(), prefix, indent)
		w.r.leave()
	}
	w.depth--
}

// code writes a code block's fences and lines, each line between the fences the code's, however
// blank, for the reader (lineMachine.flowHeld).
func (w *layoutWriter) code(n *Node, prefix string) {
	if emptyCode(n) && w.r.emptyCodeWrittenBare() {
		w.write("```\n" + prefix + "```")
		return
	}
	w.write("```\n")
	var text strings.Builder
	for _, child := range n.Children {
		text.WriteString(child.Text)
	}
	for index, line := range strings.Split(text.String(), "\n") {
		if index > 0 {
			w.write("\n")
		}
		w.held[w.line] = true
		if strings.Trim(line, " \t") == "" {
			w.write(strings.TrimRight(prefix, " "))
		} else {
			w.write(prefix + "x")
		}
	}
	w.write("\n" + prefix + "```")
}

func (w *layoutWriter) typed(n *Node, prefix string) {
	w.open(opening{kind: kindDirective, node: n, depth: w.depth})
	if w.r.typedWrittenAsFences(n) {
		w.write(":::\n" + prefix)
		w.closing[w.line] = n
		w.write(":::")
		return
	}
	w.write(":::\n" + prefix)
	tight := w.r.inTightItemBelowQuotes()
	children := typedWrittenChildren(n)
	w.r.enterTyped(n, prefix, typedFence(n, len(prefix)))
	w.depth++
	if tight {
		w.itemBlocks(children, false, prefix, prefix)
	} else {
		w.blocksNoTrailing(children, prefix)
	}
	w.quotedListEnd(n.Children, prefix, true)
	if w.r.typedSpreadsItsItem(n) {
		w.write("\n" + strings.TrimRight(prefix, " "))
	}
	w.depth--
	w.r.leave()
	w.write("\n" + prefix)
	w.closing[w.line] = n
	w.write(":::")
}
