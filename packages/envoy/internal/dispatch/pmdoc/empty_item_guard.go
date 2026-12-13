package pmdoc

import (
	"bytes"
	"regexp"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// emptyItemGuard is a list parser that opens no list whose first item could not interrupt a
// paragraph - an empty item, a marker with nothing after it on its line, or an ordered item
// numbered anything but a lone `1` (orderedCannotInterrupt) - where it would, as the browser
// editor's parser reads it. Goldmark refuses one only while the paragraph is the block last opened,
// and there lets an item numbered `01.` interrupt it; that parser also refuses one opening a
// container on a line that already interrupted the paragraph, so `- a\n  - -` is an item holding
// the text `-`, `- a\n  > -` a quote holding it, and `a\n> 2. b` a quote holding the paragraph
// `2. b` (interruptsOpenBlock). Indented code holds none of these rules: it ends where the line's
// container opens (micromark's pull request 273), so `    code\n> 2. b` is a quote holding an
// ordered list, as CommonMark reads it.
type emptyItemGuard struct{ parser.BlockParser }

// pastCodeAttr marks a list the guard opens where indented code is the construct the browser
// editor's parser holds open (heldByIndentedCode): a list that the browser read as a paragraph
// before micromark's pull request 273. The mark changes no reading of its own; Continue reads it to
// keep the browser's reading of an empty item in such a list, and only there.
var pastCodeAttr = []byte("pmdoc-opened-past-code")

// emptyItemPastCodeKey holds, from the last blank line after an empty item, whether that item's
// list is one that pastCodeAttr marks or lies inside one. Goldmark records the same blank line in
// one flag of the whole parse (emptyListItemWithBlankLines), which this key qualifies.
var emptyItemPastCodeKey = parser.NewContextKey()

func (p emptyItemGuard) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	if !bareMarkerLine.Match(bytes.TrimRight(line, "\n")) && !orderedCannotInterrupt(line) {
		return p.BlockParser.Open(parent, reader, pc)
	}
	if last, paragraph := pc.LastOpenedBlock().Node.(*ast.Paragraph); paragraph && last.Parent() == parent {
		return nil, parser.NoChildren
	}
	start := lineStart(reader.Source(), segment.Start)
	if interruptsOpenBlock(parent, reader.Source(), start, pc) {
		return nil, parser.NoChildren
	}
	pastCode := heldByIndentedCode(parent, reader.Source(), start)
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil && pastCode {
		node.SetAttribute(pastCodeAttr, true)
	}
	return node, state
}

// Continue keeps the list open for a line holding its empty last item's content, as the browser
// editor's parser reads it: an item whose marker line holds nothing takes its content from the
// next line when that line, with no blank line between, reaches the item's content column, a list
// marker there included. Goldmark closes the list when that marker cannot continue it - another
// bullet character, or an ordered marker under a bullet - so `-\n  1.` read as two lists and
// `> 1.\n>    2) a` as two quoted lists.
//
// Goldmark's flag of an empty item followed by a blank line is one for the whole parse, so a list
// nested in an item that sets it closes the outer list at the next line too, which the browser
// editor's parser does not. Continue keeps the outer list open there only where the empty item's
// list is one pastCodeAttr marks, or lies inside one: a text no older build read as a list keeps
// every other reading, refusals included, as before.
func (p emptyItemGuard) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	line, segment := reader.PeekLine()
	item, ok := node.LastChild().(*ast.ListItem)
	if util.IsBlank(line) && ok && item.ChildCount() == 0 {
		pc.Set(emptyItemPastCodeKey, insidePastCodeList(node))
	}
	state := p.BlockParser.Continue(node, reader, pc)
	if state != parser.Close || !ok || util.IsBlank(line) {
		return state
	}
	indent, _ := util.IndentWidth(line, reader.LineOffset())
	if item.ChildCount() != 0 {
		// With content in its last item and the line as far in as that content, the one close
		// goldmark's list has left is the flag's.
		if indent >= item.Offset && pc.Get(emptyItemPastCodeKey) == true {
			return parser.Continue | parser.HasChildren
		}
		return state
	}
	source := reader.Source()
	start := lineStart(source, segment.Start)
	if start == 0 || markersOrWhitespace(source[lineStart(source, start-1):start]) || indent < item.Offset {
		return state
	}
	return parser.Continue | parser.HasChildren
}

// insidePastCodeList reports whether list is, or lies inside, a list pastCodeAttr marks.
func insidePastCodeList(list ast.Node) bool {
	for node := list; node != nil; node = node.Parent() {
		if _, ok := node.(*ast.List); ok {
			if marked, _ := node.Attribute(pastCodeAttr); marked == true {
				return true
			}
		}
	}
	return false
}

var orderedMarkerStart = regexp.MustCompile(`^ {0,3}([0-9]{1,9})[.)](?:[ \t]|\n|$)`)

// orderedCannotInterrupt reports whether line opens an ordered list item the browser editor's
// parser lets interrupt no paragraph: one numbered anything but a lone `1`, so `01.`, `001)` and
// `10.` as well as `2.`, where goldmark takes the number's value and lets `01.` interrupt one.
func orderedCannotInterrupt(line []byte) bool {
	match := orderedMarkerStart.FindSubmatch(line)
	return match != nil && string(match[1]) != "1"
}

// interruptsOpenBlock reports whether a list opening in parent on the line starting at start
// interrupts a paragraph the browser editor's parser holds open there, other than one parent holds,
// which goldmark names: a paragraph ending on the line before, reached across the containers the
// line opens first, that forms no table.
func interruptsOpenBlock(parent ast.Node, source []byte, start int, pc parser.Context) bool {
	previous := parent.LastChild()
	opensContainers := previous == nil
	for node := parent; previous == nil && node != nil && node.Kind() != ast.KindDocument; node = node.Parent() {
		previous = node.PreviousSibling()
	}
	switch previous := previous.(type) {
	case *ast.Paragraph:
		// A table goldmark makes of the paragraph is no paragraph to that parser, and holds
		// nothing open a line could interrupt.
		if !opensContainers || previous.Lines().Len() == 0 {
			return false
		}
		if table, _ := formsTable(previous, source, pc); table {
			return false
		}
		last := previous.Lines().At(previous.Lines().Len() - 1)
		return bytes.Count(source[last.Start:start], []byte("\n")) <= 1
	}
	return false
}

// heldByIndentedCode reports whether a list opening in parent on the line starting at start opens
// where indented code is the construct the browser editor's parser holds open. That parser decides
// once per line, before opening the containers the line starts with, from the construct it holds
// open, and keeps indented code open to the line - except code right after a list, or right after a
// quote with no blank line between them, which that parser has ended by the line. A container
// opened on a line after the code starts a flow of its own that holds nothing open: where the code
// is reached only by walking up out of the containers the line opens (opensContainers), it is the
// open construct only while no line between it and this one carries a container's marker. Where
// the code is parent's own last child, lines of markers and whitespace leave it open.
func heldByIndentedCode(parent ast.Node, source []byte, start int) bool {
	previous := parent.LastChild()
	opensContainers := previous == nil
	for node := parent; previous == nil && node != nil && node.Kind() != ast.KindDocument; node = node.Parent() {
		previous = node.PreviousSibling()
	}
	code, ok := previous.(*ast.CodeBlock)
	if !ok || heldOpenBy(code) != nil || code.Lines().Len() == 0 {
		return false
	}
	last := code.Lines().At(code.Lines().Len() - 1)
	between := source[last.Start:start]
	between = between[bytes.IndexByte(between, '\n')+1:]
	for _, line := range bytes.Split(bytes.TrimSuffix(between, []byte("\n")), []byte("\n")) {
		if util.IsBlank(line) {
			continue
		}
		if opensContainers || !markersOrWhitespace(line) {
			return false
		}
	}
	return true
}
