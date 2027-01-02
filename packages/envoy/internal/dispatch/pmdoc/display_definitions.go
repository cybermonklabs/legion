package pmdoc

import (
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

func settleDisplayDefinitions(root ast.Node, source []byte, context parser.Context) error {
	if len(context.References()) == 0 || context.Get(longReferenceParagraphKey) != nil || context.Get(misplacedLineKey) != nil {
		return nil
	}
	uses, held := definitionUsesIn(root, source), map[ast.Node]int{}
	for _, definition := range uses.definitions {
		held[definition.Parent()] = definition.Parent().ChildCount()
	}
	count := countedElements(context)
	_, written := uses.settle(source)
	for _, paragraph := range written {
		count.weigh(paragraph, source)
	}
	for node := root; node != nil; node = nextInTree(root, node) {
		item, ok := node.(*ast.ListItem)
		if !ok {
			continue
		}
		if holdsBlocksApart(item) {
			item.SetAttribute(browserSpreadAttr, true)
		} else if item.ChildCount() < held[item] && item.ChildCount() < 2 && !spacedWithItsItem(item.FirstChild()) {
			item.SetAttribute(browserSpreadAttr, false)
		}
	}
	return count.refusal(source, 1)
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
	if previous := block.PreviousSibling(); previous == nil || !isParagraph(previous) {
		return false
	}
	_, list := block.(*ast.List)
	return isParagraph(block) || list && !block.FirstChild().HasChildren()
}

func spacedWithItsItem(block ast.Node) bool {
	switch block.(type) {
	case *typedDirective, *extensionast.Footnote:
		return true
	}
	return false
}
