package pmdoc

import (
	"strings"

	"github.com/yuin/goldmark/ast"
)

// BrokenBlock is a typed block whose content breaks the rule of its type. Line is the line of the
// Markdown that the block opens on, from 1. Rule is what the type may hold, and Broke what stands
// there instead.
type BrokenBlock struct {
	Type, ID    string
	Line        int
	Rule, Broke string
}

func (text sourceText) brokenBlocks() []BrokenBlock {
	var broken []BrokenBlock
	_ = ast.Walk(text.root, func(block ast.Node, entering bool) (ast.WalkStatus, error) {
		if block.Type() == ast.TypeInline {
			return ast.WalkSkipChildren, nil
		}
		directive, typed := block.(*typedDirective)
		if !entering || !typed || directive.converted == nil {
			return ast.WalkContinue, nil
		}
		rule, broke := ContentBreak(directive.converted, directive.converted.Children)
		if broke != "" {
			line := 1 + strings.Count(LineFeeds(text.markdown[:text.stored(directive.opener)]), "\n")
			broken = append(broken, BrokenBlock{Type: directive.Name, ID: directive.converted.ID(), Line: line, Rule: string(rule), Broke: broke})
		}
		return ast.WalkContinue, nil
	})
	return broken
}
