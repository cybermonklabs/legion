package pmdoc

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"
)

func fencedCodeText(code *ast.FencedCodeBlock, source []byte) []*Node {
	return fencedCodeTextPieces(code, source, nil)
}

func fencedCodeTextPieces(code *ast.FencedCodeBlock, source []byte, pieces *[]sourcePiece) []*Node {
	value := strings.TrimSuffix(segmentsTextPieces(code.Lines(), source, pieces), "\n")
	_, endsEmpty := code.Attribute(fenceEndsEmptyAttr)
	if endsEmpty || losesItsLastLine(code, source) {
		value = strings.TrimSuffix(value, "\n")
	}
	if pieces != nil {
		*pieces = piecesWithin(*pieces, 0, len(value))
	}
	if value == "" {
		return nil
	}
	return []*Node{{Type: "text", Text: value}}
}

func settleOpenFences(root ast.Node, source []byte) {
	for node := root; node != nil; node = nextInTree(root, node) {
		if code, ok := node.(*ast.FencedCodeBlock); ok && losesItsLastLine(code, source) {
			code.SetAttribute(fenceEndsEmptyAttr, true)
		}
	}
}

func losesItsLastLine(code *ast.FencedCodeBlock, source []byte) bool {
	_, closed := code.Attribute(fenceClosedAttr)
	return !closed && blankTaker(code, source) != nil
}

func blankTaker(code ast.Node, source []byte) ast.Node {
	for container := code.Parent(); container != nil; container = container.Parent() {
		switch container := container.(type) {
		case *ast.Blockquote:
			lines := code.Lines()
			if next := nextBlock(container); next != nil && lines.Len() > 0 && startsContainer(next) &&
				bytes.Count(source[lines.At(lines.Len()-1).Start:startOf(next)], []byte("\n")) == 1 {
				return nil
			}
			if droppedQuoteLine(code, container, source) {
				return nil
			}
			return container
		case *ast.ListItem:
			if container.NextSibling() != nil {
				return nil
			}
			if next := nextBlock(container.Parent()); next != nil && enclosingFlow(next) == enclosingFlow(container) {
				if startsContainer(next) {
					return nil
				}
				return container
			}
		case *extensionast.Footnote:
			if next := container.NextSibling(); next != nil {
				if startsContainer(next) {
					return nil
				}
				return container
			}
		case *typedDirective:
			if container.Closed {
				return nil
			}
		}
	}
	return nil
}

func droppedQuoteLine(code ast.Node, quote *ast.Blockquote, source []byte) bool {
	lines := code.Lines()
	if lines.Len() == 0 || nextBlock(code) != nil {
		return false
	}
	tail := source[lines.At(lines.Len()-1).Stop:]
	if len(tail) == 0 || bytes.IndexByte(tail, '\n') >= 0 {
		return false
	}
	depth := 0
	for node := ast.Node(quote); node != nil; node = node.Parent() {
		if _, isQuote := node.(*ast.Blockquote); isQuote {
			depth++
		}
	}
	return bytes.Count(tail, []byte(">")) >= depth
}

func enclosingFlow(node ast.Node) ast.Node {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.(type) {
		case *ast.Blockquote, *typedDirective:
			return parent
		}
	}
	return nil
}

func codeBlockText(lines *gmtext.Segments, source []byte) []*Node {
	return codeBlockTextPieces(lines, source, nil)
}

func codeBlockTextPieces(lines *gmtext.Segments, source []byte, pieces *[]sourcePiece) []*Node {
	value := segmentsTextPieces(lines, source, pieces)
	if lines.Len() > 0 {
		last := lines.At(lines.Len() - 1)
		if last.ForceNewline || (last.Stop > last.Start && source[last.Stop-1] == '\n') {
			value = strings.TrimSuffix(value, "\n")
		}
	}
	value = strings.TrimSuffix(value, "\n")
	if pieces != nil {
		*pieces = piecesWithin(*pieces, 0, len(value))
	}
	if value == "" {
		return nil
	}
	return []*Node{{Type: "text", Text: value}}
}
