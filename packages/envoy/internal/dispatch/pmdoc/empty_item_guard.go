package pmdoc

import (
	"bytes"
	"regexp"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type emptyItemGuard struct{ parser.BlockParser }

func (p emptyItemGuard) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	if !bareMarkerLine.Match(bytes.TrimRight(line, "\n")) && !orderedCannotInterrupt(line) {
		return p.BlockParser.Open(parent, reader, pc)
	}
	if last, paragraph := pc.LastOpenedBlock().Node.(*ast.Paragraph); paragraph && last.Parent() == parent {
		return nil, parser.NoChildren
	}
	if interruptsOpenBlock(parent, reader.Source(), lineStart(reader.Source(), segment.Start), pc) {
		return nil, parser.NoChildren
	}
	return p.BlockParser.Open(parent, reader, pc)
}

// Continue keeps the list open for a line holding its empty last item's content, as the browser
// editor's parser reads it: an item whose marker line holds nothing takes its content from the
// next line when that line, with no blank line between, reaches the item's content column, a list
// marker there included. Goldmark closes the list when that marker cannot continue it - another
// bullet character, or an ordered marker under a bullet - so `-\n  1.` read as two lists and
// `> 1.\n>    2) a` as two quoted lists.
func (p emptyItemGuard) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	state := p.BlockParser.Continue(node, reader, pc)
	item, ok := node.LastChild().(*ast.ListItem)
	if state != parser.Close || !ok || item.ChildCount() != 0 {
		return state
	}
	line, segment := reader.PeekLine()
	source := reader.Source()
	start := lineStart(source, segment.Start)
	if util.IsBlank(line) || start == 0 || markersOrWhitespace(source[lineStart(source, start-1):start]) {
		return state
	}
	if indent, _ := util.IndentWidth(line, reader.LineOffset()); indent < item.Offset {
		return state
	}
	return parser.Continue | parser.HasChildren
}

var orderedMarkerStart = regexp.MustCompile(`^ {0,3}([0-9]{1,9})[.)](?:[ \t]|\n|$)`)

func orderedCannotInterrupt(line []byte) bool {
	match := orderedMarkerStart.FindSubmatch(line)
	return match != nil && string(match[1]) != "1"
}

func interruptsOpenBlock(parent ast.Node, source []byte, start int, pc parser.Context) bool {
	previous := parent.LastChild()
	opensContainers := previous == nil
	for node := parent; previous == nil && node != nil && node.Kind() != ast.KindDocument; node = node.Parent() {
		previous = node.PreviousSibling()
	}
	switch previous := previous.(type) {
	case *ast.Paragraph:
		if !opensContainers || previous.Lines().Len() == 0 {
			return false
		}
		if table, _ := formsTable(previous, source, pc); table {
			return false
		}
		last := previous.Lines().At(previous.Lines().Len() - 1)
		return bytes.Count(source[last.Start:start], []byte("\n")) <= 1
	case *ast.CodeBlock:
		if heldOpenBy(previous) != nil {
			return false
		}
		if previous.Lines().Len() == 0 {
			return false
		}
		last := previous.Lines().At(previous.Lines().Len() - 1)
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
	return false
}
