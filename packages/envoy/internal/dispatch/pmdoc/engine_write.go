package pmdoc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// engineRendered is one writing of a document by the editor's serializer, with what pmdoc's
// callers read of it: each identified block's offsets, and the layout when one was asked for.
type engineRendered struct {
	mdengine.WriteResult
	offsets []BlockOffset
	layout  *Layout
	// placed reports whether the serializer placed every top-level block (engineLayout).
	placed bool
	// left is the span budget the write left (tableSpans), charges what each top-level block's
	// tables charged of it, and padding the cells each table's rows are padded to (tableSpans).
	left    int
	charges []int
	padding []tablePadding
}

// engineWriting says what a writing is for: a whole document (Render and its variants), or a
// window of a document's top-level blocks that Splice writes. A document holding only an empty
// paragraph is written as nothing and lists no block, which holds for a whole document alone.
type engineWriting struct {
	validate, layout, window bool
}

// renderViaEngine writes doc through the editor's serializer. Go keeps the steps on the tree that
// pmdoc's writer took before any Markdown is written (asWritten: the anchor marks stripped, the
// line breaks the editor draws and the characters no Markdown carries written as their readings)
// and spends the table-span budget, cells, on the tree (engineTables); the serializer writes
// every byte. A typed block without an id is refused, as the serializer refuses it.
func renderViaEngine(doc *Node, cells int, writing engineWriting) (rendered *engineRendered, err error) {
	defer recoverPanic(&rendered, &err, "rendering a document")
	if doc == nil || doc.Type != "doc" {
		if doc == nil {
			return nil, fmt.Errorf("%w: Render wants a doc, got nil", ErrSchema)
		}
		return nil, fmt.Errorf("%w: Render wants a doc, got %q", ErrSchema, doc.Type)
	}
	if writing.validate {
		if err := doc.Validate(); err != nil {
			return nil, err
		}
	}
	// Comparison can ignore a delimiter's marker (asWritten), but the writer must see it: two
	// touching marks held with different markers remain two runs for the serializer to write.
	written := charactersWrittenTree(writtenTree(doc, true, false))
	spans := &tableSpans{budget: cells}
	children := written.Children
	var expanded []*Node
	charges := make([]int, len(children))
	for index, child := range children {
		before := spans.budget
		prepared := engineTables(child, spans)
		if prepared != child && expanded == nil {
			expanded = slices.Clone(children)
		}
		if expanded != nil {
			expanded[index] = prepared
		}
		charges[index] = before - spans.budget
	}
	if expanded != nil {
		written = &Node{Type: written.Type, Attrs: written.Attrs, Children: expanded}
	}
	result, err := engineWrite(written)
	if err != nil {
		var thrown *mdengine.ScriptError
		if errors.As(err, &thrown) && missingTypedBlockID.MatchString(thrown.Message) {
			return nil, fmt.Errorf("%w: %s", ErrSchema, thrown.Message)
		}
		return nil, err
	}
	rendered = &engineRendered{WriteResult: result, left: spans.budget, charges: charges, padding: spans.padding}
	if writing.window || !holdsOnlyAnEmptyParagraph(written) {
		if rendered.offsets, err = engineBlockOffsets(written, result); err != nil {
			return nil, err
		}
	}
	if writing.layout {
		rendered.layout, rendered.placed = engineLayout(written, result, charges, cells-spans.budget)
	}
	return rendered, nil
}

// missingTypedBlockID is the serializer's refusal of a typed block without an id
// (packages/proof-editor/src/block-schema.ts, markdownAttrs), which pmdoc answers as ErrSchema.
var missingTypedBlockID = regexp.MustCompile(`^typed block "[^"]*" is missing blockId$`)

// writtenAttribute is an attribute a typed block's opening line writes (mdengine.WrittenAttribute).
type writtenAttribute = mdengine.WrittenAttribute

// engineWriteAttributes is attributes, in their order, as the editor's serializer writes them
// between the braces of a typed block opener named name: raw, with no default added and no
// attribute left out (mdengine.Engine.WriteAttributes).
func engineWriteAttributes(name string, attributes []writtenAttribute) (string, error) {
	e, err := engine()
	if err != nil {
		return "", err
	}
	return e.WriteAttributes(context.Background(), name, attributes)
}

// writtenFootnoteLabels is each of labels as the editor's serializer writes it in a footnote call,
// `[^`, the label, `]`: one paragraph holding one reference for each label, written at once, and
// each paragraph's text between `[^` and `]` cut out at the place the serializer gives it. A label
// it writes otherwise, or one it cannot write, stands as it is.
func writtenFootnoteLabels(labels []string) []string {
	spelled := slices.Clone(labels)
	calls := make([]*Node, len(labels))
	for index, label := range labels {
		reference := &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
		calls[index] = &Node{Type: "paragraph", Children: []*Node{reference}}
	}
	written, err := engineWrite(&Node{Type: "doc", Children: calls})
	if err != nil {
		return spelled
	}
	for _, span := range written.Blocks {
		if len(span.Path) != 1 || span.From < 0 || span.To > len(written.Markdown) || span.From > span.To {
			continue
		}
		call := written.Markdown[span.From:span.To]
		if label, ok := strings.CutPrefix(call, "[^"); ok && strings.HasSuffix(label, "]") {
			spelled[span.Path[0]] = strings.TrimSuffix(label, "]")
		}
	}
	return spelled
}

// engineTables is node with each table it holds laid out on spans, the document's budget of the
// empty cells spans add, as tableSpans.grid lays it out: each cell a span covers written empty, the
// header as wide as the widest row, and every cell spanning one column and one row, so the
// serializer writes the grid as it stands and adds no cell of its own. A `|` a cell's code holds
// after an odd run of backslashes, which no cell's Markdown writes as code, is taken out of the
// code as text (codePipesOutOfCode). Subtrees holding no table are node's own.
func engineTables(node *Node, spans *tableSpans) *Node {
	if node.Type == "table" && len(node.Children) > 0 {
		grid, _ := spans.grid(node)
		var padding tablePadding
		for _, row := range grid {
			padding.written += min(len(row), len(grid[0]))
			padding.implied += len(grid[0])
		}
		spans.padding = append(spans.padding, padding)
		rows := make([]*Node, len(node.Children))
		for index, row := range node.Children {
			cells := make([]*Node, len(grid[index]))
			for at, cell := range grid[index] {
				attrs := cell.Attrs
				core := attrsOf[TableCellAttrs](attrs.Core)
				children := cell.Children
				changed := core.Colspan != Some(1.0) || core.Rowspan != Some(1.0)
				if changed {
					core.Colspan, core.Rowspan = Some(1.0), Some(1.0)
					attrs.Core = core
				}
				if len(children) == 1 {
					if inline, held := codePipesOutOfCode(children[0].Children); held != nil {
						children = []*Node{{Type: children[0].Type, Attrs: children[0].Attrs, Children: inline}}
						changed = true
					}
				}
				if changed {
					cells[at] = &Node{Type: cell.Type, Attrs: attrs, Marks: cell.Marks, Children: children}
				} else {
					cells[at] = cell
				}
			}
			rows[index] = &Node{Type: row.Type, Attrs: row.Attrs, Marks: row.Marks, Children: cells}
		}
		return &Node{Type: node.Type, Attrs: node.Attrs, Marks: node.Marks, Children: rows}
	}
	children := node.Children
	var out []*Node
	for index, child := range children {
		written := engineTables(child, spans)
		if written != child && out == nil {
			out = slices.Clone(children)
		}
		if out != nil {
			out[index] = written
		}
	}
	if out == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: out}
}

// engineBlockOffsets keeps the block listing's vocabulary: list items and table rows, cells and
// their paragraphs have never been separately listed. The serializer places every other block,
// nested blocks included, and supplies the opening-line attributes it wrote.
func engineBlockOffsets(doc *Node, result mdengine.WriteResult) ([]BlockOffset, error) {
	var out []BlockOffset
	for _, span := range result.Blocks {
		node := doc
		var parent, item *Node
		listed := true
		for depth, index := range span.Path {
			if index < 0 || index >= len(node.Children) {
				return nil, fmt.Errorf("pmdoc: writer placed a block outside its tree at %v", span.Path)
			}
			parent, node = node, node.Children[index]
			if parent.Type == "table" {
				listed = false
			}
			if parent.Type == "blockquote" {
				item = nil
			} else if parent.Type == "list_item" {
				item = parent
			}
			if depth == len(span.Path)-1 && index == 0 && node.Type == "paragraph" && len(node.Children) == 0 {
				if parent.Type == "list_item" && len(parent.Children) > 1 ||
					IsTypedBlock(parent.Type) && (len(parent.Children) > 1 && opensWithAParagraph(parent.Type) ||
						len(parent.Children) == 1 && item != nil && !itemWritesOnly(item, parent)) {
					listed = false
				}
			}
		}
		if !listed || node.Type == "list_item" || node.ID() == "" {
			continue
		}
		if span.From < 0 || span.To < span.From || span.To > len(result.Markdown) {
			return nil, fmt.Errorf("pmdoc: writer placed block %q outside its Markdown", node.ID())
		}
		offset := BlockOffset{ID: node.ID(), Type: node.Type, From: span.From, To: span.To}
		if typ, typed := typedBlock(node.Type); typed {
			for _, attr := range span.Attributes {
				if attr.Name == "id" {
					continue
				}
				definition, ok := typ.Attributes.Lookup(attr.Name)
				if !ok {
					return nil, fmt.Errorf("pmdoc: writer wrote undeclared %s attribute %q", node.Type, attr.Name)
				}
				offset.Attributes = append(offset.Attributes, model.BlockAttributeValue{Name: attr.Name, Value: attr.Value, Kind: string(definition.Kind)})
			}
		}
		out = append(out, offset)
	}
	return out, nil
}

// escapedByBackslashes reports whether the byte at index of value follows an odd run of
// backslashes, so a reader takes it for an escaped character.
func escapedByBackslashes[T string | []byte](value T, index int) bool {
	run := 0
	for run < index && value[index-1-run] == '\\' {
		run++
	}
	return run%2 == 1
}
