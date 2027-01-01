package pmdoc

import (
	"fmt"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

var browserSpreadAttr = []byte("pmdoc-browser-spread")

func browserListSpacing(root ast.Node, source []byte) error {
	var lines sourceLines
	var spread map[ast.Node]bool
	prepared := false
	prepare := func() {
		if !prepared {
			lines = newSourceLines(source)
			lines.held = heldCodeLines(root, lines)
			spread = readSpreads(root, lines)
			prepared = true
		}
	}
	return ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			return ast.WalkSkipChildren, nil
		case *ast.ListItem:
			prepare()
			node.SetAttribute(browserSpreadAttr, spread[node])
			if emptyItemEndsOuterItem(node, lines) {
				return ast.WalkStop, fmt.Errorf("%w: an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not", ErrSchema)
			}
		case *ast.List:
			prepare()
			node.SetAttribute(browserSpreadAttr, spread[node])
		}
		return ast.WalkContinue, nil
	})
}

func emptyItemEndsOuterItem(item *ast.ListItem, lines sourceLines) bool {
	if item.FirstChild() != nil {
		return false
	}
	next := nextBlock(item)
	if next == nil {
		return false
	}
	blanks := lines.blanksBefore(startOf(next), markersOrWhitespace)
	if blanks == 0 {
		return false
	}
	line := lines.lineOf(startOf(next))
	for outer, nested := ancestor[*ast.ListItem](item); nested && !isAncestor(outer, next); outer, nested = ancestor[*ast.ListItem](outer) {
		depth := quoteDepth(outer)
		carries := func(line []byte) bool { return leadingQuoteMarkers(line) >= depth }
		if lines.blanksBefore(startOf(next), func(line []byte) bool { return markersOrWhitespace(line) && carries(line) }) < blanks || !carries(lines.text(line)) {
			continue
		}
		if lines.textColumn(lines.pastQuoteMarkers(lines.starts[line], depth)) >= lines.itemContentColumn(outer) {
			return true
		}
	}
	return false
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
