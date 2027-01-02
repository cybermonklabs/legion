package pmdoc

import (
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

type displayDefinitions struct {
	document parser.Context
	spelled  map[int]bool
}

func readDisplayDefinitions(root ast.Node, source []byte, context parser.Context) displayDefinitions {
	if len(context.References()) == 0 || context.Get(longReferenceParagraphKey) != nil || context.Get(misplacedLineKey) != nil {
		return displayDefinitions{}
	}
	uses := definitionUsesIn(root, source)
	if len(uses.definitions) == 0 {
		return displayDefinitions{}
	}
	read := displayDefinitions{document: context, spelled: map[int]bool{}}
	for definition := range uses.spelledInline() {
		read.spelled[definition.Pos()] = true
	}
	return read
}

type documentReferences struct {
	parser.Context
	document parser.Context
}

func (c documentReferences) Reference(label string) (parser.Reference, bool) {
	if reference, ok := c.document.Reference(label); ok {
		return reference, true
	}
	return c.Context.Reference(label)
}

func (d displayDefinitions) settle(root ast.Node, source []byte, lines sourceLines, offset int, context parser.Context) error {
	if d.document == nil {
		return nil
	}
	spelled := func(definition *ast.LinkReferenceDefinition) bool { return d.spelled[offset+definition.Pos()] }
	count, definitions := countedElements(context), definitionUsesIn(root, source).definitions
	sent, settled := count.made(), readSettledItems(root, lines, spelled)
	for _, definition := range definitions {
		count.takeBack(definition, source)
	}
	written := settleDefinitions(definitions, source, spelled)
	for _, paragraph := range written {
		count.weigh(paragraph, source)
	}
	count.keepMost(sent)
	settled.space(root, false, false)
	return count.refusal(source, 1)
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
		follows := spacesList(next)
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

func spacesList(next ast.Node) bool {
	switch next.(type) {
	case *ast.Blockquote, *ast.List, *extensionast.Footnote:
		return true
	}
	return false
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
