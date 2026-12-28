package pmdoc

import (
	"strconv"
	"strings"
)

const savedBlockPrefix = "saved-block-"

// IsSavedBlockAddress reports whether id can name an address assigned by the saved-version renderer.
func IsSavedBlockAddress(id string) bool {
	digits, found := strings.CutPrefix(id, savedBlockPrefix)
	if !found || len(digits) == 0 || digits[0] == '0' {
		return false
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func savedBlockAddresses(tree *Node, visit func(*Node, string)) {
	used := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if id := node.ID(); id != "" {
			used[id] = struct{}{}
		}
		return true
	})

	serial := 0
	Walk(tree, func(node *Node) bool {
		if len(node.Children) == 0 || node.ID() != "" || !hasSavedBlockAddress(node.Type) {
			return true
		}
		for {
			serial++
			id := savedBlockPrefix + strconv.Itoa(serial)
			if _, held := used[id]; !held {
				visit(node, id)
				return true
			}
		}
	})
}

func hasSavedBlockAddress(typ string) bool {
	switch typ {
	case "code_block", "frontmatter", "paragraph", "heading", "blockquote", "bullet_list", "ordered_list",
		"list_item", "hr", "html", "table", "table_header_row", "table_row", "table_cell", "table_header", "footnote_definition":
		return true
	}
	return IsTypedBlock(typ)
}

// SavedVersionBlockText reads a synthetic address of the exact saved-version display tree.
// Stored IDs are left to the recorded block resolver, even when they have the same prefix.
func SavedVersionBlockText(markdown, id string) (string, bool) {
	tree := ReadForDisplay(markdown, DisplayVersion)
	var block *Node
	savedBlockAddresses(tree, func(node *Node, address string) {
		if address == id {
			block = node
		}
	})
	if block == nil {
		return "", false
	}

	doc := &Node{Type: "doc", Children: []*Node{block}}
	switch block.Type {
	case "list_item":
		doc.Children = []*Node{{Type: "bullet_list", Children: doc.Children}}
	case "table_header", "table_cell":
		doc.Children = block.Children
	case "table_header_row", "table_row":
		doc.Children = nil
		for _, cell := range block.Children {
			doc.Children = append(doc.Children, cell.Children...)
		}
	}
	written, err := Render(doc)
	if err != nil {
		return TextContent(block), true
	}
	return strings.TrimSuffix(written, "\n"), true
}
