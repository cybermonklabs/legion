package pmdoc

// Scratch for INFRA-7437's after-H timing (spec v8): what a write stores once it reaches the hold
// bound H. It is never merged.

import (
	"os"
	"strconv"
)

// ZZHoldRefusals is the planted refusals of ZZ_HOLD, -1 where the variable is unset: the write
// spells as the head does.
func ZZHoldRefusals() int {
	refusals, err := strconv.Atoi(os.Getenv("ZZ_HOLD"))
	if err != nil {
		return -1
	}
	return refusals
}

// ZZHoldSpelling is what a write stores at H, by bytes alone, with no ladder and no reading of a
// block: tree's first choice, each empty code block's form decided once on that rendering
// (writeDocument), read once (ParseRendering). Where the reader refuses it, or where refused plants
// a refusal, each candidate of the five writers takes its last rung, its removal (zzStripped), the
// document is written again and read again, at most twice: a pass that takes only the refused
// blocks' candidates writes no more than this one. Its tree is the parse of the stored bytes.
func ZZHoldSpelling(tree *Node, refused int) (DocumentSpelling, error) {
	r, err := writeDocument(tree, maxSpanCells, false, renderSpelled, &spellRungs{})
	if err != nil {
		return DocumentSpelling{}, err
	}
	markdown, offsets := r.b.String(), r.blockOffsets
	read, err := ParseRendering(markdown)
	passes := 0
	for passes < 2 && (err != nil || passes < refused) {
		passes++
		again, werr := writeDocument(zzStripped(tree), maxSpanCells, false, renderSpelled, &spellRungs{})
		if werr != nil {
			return DocumentSpelling{}, werr
		}
		markdown, offsets = again.b.String(), again.blockOffsets
		read, err = ParseRendering(markdown)
	}
	if err != nil {
		return DocumentSpelling{}, err
	}
	return DocumentSpelling{Tree: read, Rendered: true, Markdown: markdown, Offsets: offsets, Fits: len(markdown) <= MaxDocumentBytes,
		ReadBack: WrittenReadBack{Markdown: markdown, Tree: read}}, nil
}

// zzStripped is tree with each candidate of the five writers at its removal: titles and languages
// dropped, code spans written as their text, HTML values and front matter taken out.
func zzStripped(node *Node) *Node {
	if node.Type == "html" || node.Type == "frontmatter" {
		return nil
	}
	out := &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text}
	switch core := node.Attrs.Core.(type) {
	case CodeBlockAttrs:
		core.Language = Attr[string]{}
		out.Attrs.Core = core
	case ImageAttrs:
		core.Title, core.LinkTitle = Attr[string]{}, Attr[string]{}
		out.Attrs.Core = core
	}
	for _, mark := range node.Marks {
		switch mark.Type {
		case "inlineCode":
			continue
		case "link":
			if link, ok := mark.Attrs.Core.(LinkAttrs); ok {
				link.Title = Attr[string]{}
				mark.Attrs.Core = link
			}
		}
		out.Marks = append(out.Marks, mark)
	}
	for _, child := range node.Children {
		if stripped := zzStripped(child); stripped != nil {
			out.Children = append(out.Children, stripped)
		}
	}
	if len(node.Children) > 0 && len(out.Children) == 0 && node.Type == "paragraph" {
		out.Children = []*Node{{Type: "text", Text: " "}}
	}
	return out
}

// zzBlankEmptyCode is a blank empty code block: an empty code block in a typed block in a spread
// list item, which the renderer writes with a line between its fences and whose form a document
// decides once (writeDocument's empty-code decision).
func zzBlankEmptyCode() *Node {
	code := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{code}}
	item := &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "item"}}}, callout}}
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item}}
}
