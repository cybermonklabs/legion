package pmdoc

import (
	"bytes"
	"errors"
	"strings"

	"github.com/yuin/goldmark/ast"
)

func (r *renderer) htmlProbeHead() string {
	var opener strings.Builder
	previous := ""
	for _, frame := range r.scopes {
		part := strings.TrimPrefix(frame.prefix, previous)
		switch frame.node.Type {
		case "list_item":
			opener.WriteString("- " + part[2:])
		case "footnote_definition":
			opener.WriteString("[^html]: ")
		default:
			opener.WriteString(part)
		}
		previous = frame.prefix
	}
	opener.WriteString("|")
	return opener.String()
}

func (r *renderer) writeInlineHTML(value, prefix string, onBreakLine, htmlBlock bool) {
	first, rest, multiline := strings.Cut(value, "\n")
	if multiline && prefix != "" {
		if htmlBlock {
			r.writeSyntax(first)
			for line := range strings.SplitSeq(rest, "\n") {
				r.writeSyntax("\n" + prefix + line)
			}
			return
		}
	}
	if !multiline || !onBreakLine {
		r.writeSyntax(value)
		return
	}
	aboveFrom := markdownLineStart(r.b.Bytes(), r.b.Len())
	r.writeSyntax(first)
	r.indentHTMLLine()
	head := r.htmlProbeHead()
	kinds := blockKindsIn(head, r.budget)
	indented := prefix + pastAnyBlock
	var probe []byte
	continues := func(above []byte, form, line string) bool {
		probe = append(append(append(append(append(append(probe[:0], head...), '\n'), above...), '\n'), form...), line...)
		root, err := blockReader.parse(probe, false, r.budget.reading(readBackBudget()), fromStart)
		if err != nil || refuseBlocks(root, probe, fromStart.line) != nil {
			return false
		}
		count := 0
		var last ast.Node
		_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if entering && node.Type() == ast.TypeBlock {
				if count == len(kinds) || kinds[count] != node.Kind() {
					count = -1
					return ast.WalkStop, nil
				}
				count++
				if node.Kind() == ast.KindParagraph || node.Kind() == ast.KindTextBlock {
					last = node
				}
			}
			return ast.WalkContinue, nil
		})
		if count != len(kinds) || last == nil || last.Lines().Len() < 3 {
			return false
		}
		segment := last.Lines().At(last.Lines().Len() - 1)
		return strings.Trim(string(segment.Value(probe)), " \t") == strings.TrimRight(line, " \t")
	}
	held := false
	for {
		line, after, more := strings.Cut(rest, "\n")
		aboveTo := r.b.Len()
		r.writeSyntax("\n")
		r.htmlLine = r.b.Len()
		above := r.heldEscaped(aboveFrom, aboveTo)
		bare := strings.TrimLeft(line, " \t")
		switch {
		case held || bare == "":
			held = true
			r.writeSyntax(prefix)
			r.writeSyntax(line)
		case continues(above, "", bare):
			r.writeSyntax(bare)
		case prefix != "" && continues(above, prefix, bare):
			r.writeSyntax(prefix)
			r.writeSyntax(bare)
		case continues(above, indented, bare):
			r.writeSyntax(indented)
			r.writeSyntax(bare)
		default:
			held = true
			r.writeSyntax(prefix)
			r.writeSyntax(line)
		}
		aboveFrom = r.htmlLine
		if !more {
			break
		}
		rest = after
	}
}

func htmlOnBreakLines(doc, written *Node) map[*Node]bool {
	var found map[*Node]bool
	var walk func(node, written *Node)
	walk = func(node, written *Node) {
		switch node.Type {
		case "table_cell", "table_header":
		case "paragraph", "heading":
			if node.Type == "heading" && HeadingLevel(node) > 2 {
				return
			}
			next := 0
			walkBreakLines(node.Children, writtenLineEnd, func(index int, open bool) {
				if node.Children[index].Type != "html" {
					return
				}
				for written.Children[next].Type != "html" {
					next++
				}
				if open {
					if found == nil {
						found = map[*Node]bool{}
					}
					found[written.Children[next]] = true
				}
				next++
			})
		default:
			for index, child := range node.Children {
				if !isInlineNodeType(child.Type) {
					walk(child, written.Children[index])
				}
			}
		}
	}
	walk(doc, written)
	return found
}

func walkBreakLines(children []*Node, ends func(*Node) bool, on func(index int, open bool)) {
	open := false
	for index, child := range children {
		on(index, open)
		if child.Type == "hardbreak" {
			open = !attrsOf[HardbreakAttrs](child.Attrs.Core).IsInline.Value()
		} else if open {
			open = !ends(child)
		}
	}
}

func writtenLineEnd(node *Node) bool {
	switch node.Type {
	case "text":
		return strings.Contains(node.Text, "\n")
	case "html":
		return strings.Contains(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n")
	}
	return false
}

const pastAnyBlock = "    "

func (r *renderer) indentHTMLLine() {
	at := r.htmlLineAt
	if at == 0 {
		return
	}
	r.htmlLineAt = 0
	line := r.b.Bytes()[at:]
	if end := bytes.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	const before = "x\\\n"
	probe := make([]byte, 0, len(before)+len(line))
	if !refusesBlockHTML(append(append(probe, before...), line...), r.budget) {
		return
	}
	r.writeSyntax(pastAnyBlock)
	written := r.b.Bytes()
	copy(written[at+len(pastAnyBlock):], written[at:len(written)-len(pastAnyBlock)])
	copy(written[at:], pastAnyBlock)
	r.shiftOffsets(at-1, len(pastAnyBlock))
	r.htmlLine = markdownLineStart(written, at)
}

func refusesBlockHTML(source []byte, u *spellBudget) bool {
	root, err := blockReader.parse(source, false, u.reading(readBackBudget()), fromStart)
	if err == nil {
		err = refuseBlocks(root, source, fromStart.line)
	}
	return errors.Is(err, ErrBlockHTML)
}
