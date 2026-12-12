package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The seed writes each document it uploads as a tree of the editor's document, written as Markdown
// by pmdoc's writer (writeDocument), so what it sends is what Dispatch writes for that tree: no
// Markdown is put together here by hand.

// textNode is a text of the editor's document.
func textNode(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: text}
}

// paragraphNode is a paragraph holding text.
func paragraphNode(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{textNode(text)}}
}

// headingNode is a heading of level holding text.
func headingNode(level int, text string) *pmdoc.Node {
	return &pmdoc.Node{
		Type:     "heading",
		Attrs:    pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(float64(level))}},
		Children: []*pmdoc.Node{textNode(text)},
	}
}

// tableNode is a table whose header row holds header and whose rows hold rows, each cell a
// paragraph of its text.
func tableNode(header []string, rows [][]string) *pmdoc.Node {
	row := func(rowType, cellType string, cells []string) *pmdoc.Node {
		node := &pmdoc.Node{Type: rowType}
		for _, cell := range cells {
			node.Children = append(node.Children, &pmdoc.Node{Type: cellType, Children: []*pmdoc.Node{paragraphNode(cell)}})
		}
		return node
	}
	table := &pmdoc.Node{Type: "table", Children: []*pmdoc.Node{row("table_header_row", "table_header", header)}}
	for _, cells := range rows {
		table.Children = append(table.Children, row("table_row", "table_cell", cells))
	}
	return table
}

// askNode is a typed ask block with id blockID asking question, of medium urgency and taking one
// option.
func askNode(blockID, question string) *pmdoc.Node {
	return &pmdoc.Node{
		Type:     "ask",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some(blockID), Block: pmdoc.BlockValues{"urgency": "med", "multiple": false}},
		Children: []*pmdoc.Node{paragraphNode(question)},
	}
}

// writeDocument is the Markdown pmdoc's writer writes for a document of blocks.
func writeDocument(blocks ...*pmdoc.Node) (string, error) {
	written, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: blocks})
	if err != nil {
		return "", fmt.Errorf("write a seeded document: %w", err)
	}
	return written, nil
}
