package pmdoc

import (
	"fmt"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

var browserSpreadAttr = []byte("pmdoc-browser-spread")

func browserListSpacing(root ast.Node, source []byte) error {
	return refuseEndedOuterItem(root, spaceLists(root, source))
}

func spaceLists(root ast.Node, source []byte) sourceLines {
	lines := newSourceLines(source)
	lines.held = heldCodeLines(root, lines)
	spread := readSpreads(root, lines)
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			return ast.WalkSkipChildren, nil
		case *ast.List, *ast.ListItem:
			node.SetAttribute(browserSpreadAttr, spread[node])
		}
		return ast.WalkContinue, nil
	})
	return lines
}

var errEndedOuterItem = fmt.Errorf("%w: an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not", ErrSchema)

func refuseListEndedByDefinition(root ast.Node, source []byte, spelled map[*ast.LinkReferenceDefinition]bool) error {
	removed := func(block ast.Node) bool {
		definition, ok := block.(*ast.LinkReferenceDefinition)
		return ok && spelled[definition]
	}
	lines := newSourceLines(source)
	lines.held = heldCodeLines(root, lines)
	for node := root; node != nil; node = nextInTree(root, node) {
		item, ok := node.(*ast.ListItem)
		if !ok || item.FirstChild() != nil {
			continue
		}
		next := nextBlock(item)
		if !removed(next) {
			continue
		}
		outer := itemEndedByEmptyItem(item, lines)
		if outer == nil {
			continue
		}
		parent := next.Parent()
		for removed(next) {
			next = nextBlock(next)
		}
		if next == nil || next.Parent() != parent {
			continue
		}
		if lines.opensItemOf(next, outer.Parent().(*ast.List)) || lines.reachesContent(next, outer) {
			return errEndedOuterItem
		}
	}
	return nil
}

func (l sourceLines) opensItemOf(block ast.Node, list *ast.List) bool {
	if other, ok := block.(*ast.List); ok {
		return other.Marker == list.Marker
	}
	opening := l.source[startOf(block):]
	marker := listMarker.Find(opening)
	return isParagraph(block) && listMarkerStart.Match(opening) && marker[len(marker)-1] == list.Marker
}

func (l sourceLines) reachesContent(block ast.Node, item *ast.ListItem) bool {
	start := l.starts[l.lineOf(startOf(block))]
	return l.textColumn(l.pastQuoteMarkers(start, quoteDepth(item))) >= l.itemContentColumn(item)
}

func refuseEndedOuterItem(root ast.Node, lines sourceLines) error {
	return ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			return ast.WalkSkipChildren, nil
		case *ast.ListItem:
			if itemEndedByEmptyItem(node, lines) != nil {
				return ast.WalkStop, errEndedOuterItem
			}
		}
		return ast.WalkContinue, nil
	})
}

func itemEndedByEmptyItem(item *ast.ListItem, lines sourceLines) *ast.ListItem {
	if item.FirstChild() != nil {
		return nil
	}
	next := nextBlock(item)
	if next == nil {
		return nil
	}
	blanks := lines.blanksBefore(startOf(next), markersOrWhitespace)
	if blanks == 0 {
		return nil
	}
	line := lines.lineOf(startOf(next))
	for outer, nested := ancestor[*ast.ListItem](item); nested && !isAncestor(outer, next); outer, nested = ancestor[*ast.ListItem](outer) {
		depth := quoteDepth(outer)
		carries := func(line []byte) bool { return leadingQuoteMarkers(line) >= depth }
		if lines.blanksBefore(startOf(next), func(line []byte) bool { return markersOrWhitespace(line) && carries(line) }) < blanks || !carries(lines.text(line)) {
			continue
		}
		if lines.reachesContent(next, outer) {
			return outer
		}
	}
	return nil
}

func browserOnlyShape(root ast.Node) string {
	var shape string
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			return ast.WalkSkipChildren, nil
		case *ast.ListItem:
			if first := node.FirstChild(); first == nil {
				shape = "an empty list item"
			} else if !isParagraph(first) {
				shape = "a list item that opens with a block other than a paragraph"
			}
		case *ast.Blockquote:
			if node.FirstChild() == nil {
				shape = "an empty quote"
			}
		case *typedDirective:
			if node.FirstChild() == nil {
				shape = "an empty typed block"
			}
		case *extensionast.Footnote:
			if last := node.LastChild(); last != nil && !isParagraph(last) {
				shape = "a footnote definition that ends in a block other than a paragraph"
			}
		case *extensionast.Table:
			if _, ok := node.LastChild().(*extensionast.TableRow); !ok {
				shape = "a table with no body row"
			}
		}
		if shape != "" {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return shape
}

func heldCodeLines(root ast.Node, lines sourceLines) map[int]bool {
	var held map[int]bool
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			from, ok := node.Attribute(codeHeldAttr)
			if !ok {
				return ast.WalkContinue, nil
			}
			if held == nil {
				held = map[int]bool{}
			}
			segments := node.Lines()
			for index := from.(int); index < segments.Len(); index++ {
				held[lines.lineOf(segments.At(index).Start)] = true
			}
		}
		return ast.WalkContinue, nil
	})
	return held
}

func startsContainer(block ast.Node) bool {
	switch block.(type) {
	case *ast.Blockquote, *ast.List, *ast.ListItem, *extensionast.Footnote:
		return true
	}
	return false
}

func isParagraph(block ast.Node) bool {
	switch block.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		return true
	}
	return false
}

func ancestor[T ast.Node](node ast.Node) (T, bool) {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		if found, ok := parent.(T); ok {
			return found, true
		}
	}
	var none T
	return none, false
}

func isAncestor(ancestor, node ast.Node) bool {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		if parent == ancestor {
			return true
		}
	}
	return false
}

func nextBlock(node ast.Node) ast.Node {
	for ; node != nil; node = node.Parent() {
		if next := node.NextSibling(); next != nil {
			return next
		}
	}
	return nil
}

func startOf(block ast.Node) int {
	if isParagraph(block) || block.Pos() < 0 {
		return block.Lines().At(0).Start
	}
	return block.Pos()
}

type settledItems struct {
	held, lost map[ast.Node]bool
}

func readSettledItems(root ast.Node, lines sourceLines, spelled func(*ast.LinkReferenceDefinition) bool) settledItems {
	items := settledItems{held: map[ast.Node]bool{}, lost: map[ast.Node]bool{}}
	for node := root; node != nil; node = nextInTree(root, node) {
		switch node := node.(type) {
		case *ast.LinkReferenceDefinition:
			items.hold(node.Parent(), spelled(node))
		case *ast.ListItem:
			if next, ok := nextBlock(node).(*ast.LinkReferenceDefinition); ok && spelled(next) {
				if outer := itemEndedByEmptyItem(node, lines); outer != nil {
					items.hold(outer, true)
				}
			}
		}
	}
	return items
}

func (s settledItems) hold(container ast.Node, spelled bool) {
	if spelled {
		s.lost[container] = true
	}
	for ; container != nil && !s.held[container]; container = container.Parent() {
		s.held[container] = true
	}
}

func (s settledItems) space(node ast.Node, inFootnote, followed bool) {
	_, list := node.(*ast.List)
	_, footnote := node.(*extensionast.Footnote)
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if child.Type() != ast.TypeBlock {
			continue
		}
		next := child.NextSibling()
		follows := startsContainer(next)
		if list {
			follows = followed || next != nil
		}
		s.space(child, inFootnote || footnote, follows)
	}
	item, ok := node.(*ast.ListItem)
	if !ok || !s.held[item] {
		return
	}
	first := item.FirstChild()
	switch {
	case holdsBlocksApart(item):
		item.SetAttribute(browserSpreadAttr, true)
	case s.lost[item] && first == item.LastChild() && !spacedWithItsItem(first) && !(inFootnote && followed):
		item.SetAttribute(browserSpreadAttr, false)
	}
}

func holdsBlocksApart(container ast.Node) bool {
	for block := container.FirstChild(); block != nil; block = block.NextSibling() {
		if standsApart(block) || spacedWithItsItem(block) && holdsBlocksApart(block) {
			return true
		}
	}
	return false
}

func standsApart(block ast.Node) bool {
	if previous := block.PreviousSibling(); previous == nil || !shownAsParagraph(previous) {
		return false
	}
	_, list := block.(*ast.List)
	return shownAsParagraph(block) || list && !block.FirstChild().HasChildren()
}

func shownAsParagraph(block ast.Node) bool {
	_, html := block.(*ast.HTMLBlock)
	return html || isParagraph(block)
}

func spacedWithItsItem(block ast.Node) bool {
	switch block.(type) {
	case *typedDirective, *extensionast.Footnote:
		return true
	}
	return false
}
