package pmdoc

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/yuin/goldmark/ast"
)

type blockMeasure struct {
	weight, nodes, padding int
	read                  error
	paddingRefused        bool
	counted               bool
}

func blockReadingBudget() *WriteBudget {
	budget := &WriteBudget{limit: maxSpanCells, scope: "this read-back", elements: newElementCount(MaxDocumentElements)}
	budget.elements.measuring = true
	return budget
}

func readRenderingBlock(markdown string, first bool, standIns string) ([]*Node, blockMeasure) {
	if markdown == "" {
		return nil, blockMeasure{counted: true}
	}
	if first {
		markdown, _ = text.WithoutLeadingMark(markdown)
	}
	source := nulAsReplacement(markdown)
	full := source
	budget := blockReadingBudget()
	if standIns != "" {
		rest := 0
		if first {
			_, rest, _ = parseFrontmatterBlock([]byte(source + standIns))
		}
		if len(source) > rest {
			full = source + standIns
			budget.elements.standIn = len(source) - rest
		}
	}
	var starts []int
	noBlock := false
	doc, err := parseMarkdown(blockReader, full, fromStart, keepLeadingMark, first, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, _ markdownOffsets) {
		starts = sourceStarts(doc, root, rest)
		noBlock = root.FirstChild() == nil && rest == 0
	})
	measure := blockMeasure{nodes: budget.elements.nodes, padding: budget.cells, read: err, paddingRefused: errors.Is(err, ErrTablePadding)}
	if err != nil {
		return nil, measure
	}
	measure.weight = budget.elements.made
	measure.counted = budget.elements.nodes <= nodeGuard*budget.elements.limit
	if noBlock {
		return nil, measure
	}
	return nodesBefore(doc.Children, starts, len(source)), measure
}

func blockPaddingCounts(block *Node) (spanless, written int) {
	if !tablePads(block) {
		return 0, 0
	}
	doc := &Node{Type: "doc", Children: []*Node{block}}
	return renderedPadding(doc, 0), renderedPadding(doc, maxSpanCells)
}

func renderedPadding(doc *Node, spanCells int) int {
	r, err := render(doc, spanCells)
	if err != nil {
		return -1
	}
	budget := readBackBudget()
	_, _ = parseMarkdown(blockReader, r.b.String(), fromStart, dropLeadingMark, true, "", budget, nil)
	return budget.cells
}

func tablePads(block *Node) bool {
	pads := false
	Walk(block, func(node *Node) bool {
		if node.Type != "table" || pads {
			return !pads
		}
		width := -1
		for _, row := range node.Children {
			if width >= 0 && len(row.Children) != width {
				pads = true
				return false
			}
			width = len(row.Children)
			for _, cell := range row.Children {
				spans := attrsOf[TableCellAttrs](cell.Attrs.Core)
				if IntOr(spans.Colspan, 1) > 1 || IntOr(spans.Rowspan, 1) > 1 {
					pads = true
					return false
				}
			}
		}
		return true
	})
	return pads
}

type blockReadBack struct {
	asWritten bool
	read      error
	padding   int
	nodes     []*Node
}

func readBackBlock(block *Node, index, spanCells int, labels FootnoteLabelKeys) blockReadBack {
	doc := &Node{Type: "doc", Children: []*Node{block}}
	r, err := render(doc, spanCells)
	if err != nil {
		return blockReadBack{read: err}
	}
	rendered := r.b.String()
	nodes, measure := readRenderingBlock(rendered, index == 0, blockStandIns(rendered, labels))
	if measure.read != nil {
		return blockReadBack{read: measure.read, padding: measure.padding}
	}
	return blockReadBack{
		asWritten: readDifference(asWritten(doc), &Node{Type: "doc", Children: nodes}, skip{}) == "",
		padding: measure.padding,
		nodes: nodes,
	}
}
