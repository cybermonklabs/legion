package pmdoc

import (
	"bytes"
	"errors"
	"strings"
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

func (r *renderer) writeInlineHTML(value, prefix string, onBreakLine bool) {
	line, rest, more := strings.Cut(value, "\n")
	r.writeSyntax(line)
	if more {
		r.indentHTMLLine()
	}
	for more {
		r.writeSyntax("\n")
		if onBreakLine {
			r.htmlLine = r.b.Len()
		}
		if r.literalLineTakesPrefix(rest, true) {
			r.writeSyntax(prefix)
		}
		line, rest, more = strings.Cut(rest, "\n")
		r.writeSyntax(line)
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
			open, next := false, 0
			for _, child := range node.Children {
				switch child.Type {
				case "hardbreak":
					open = !attrsOf[HardbreakAttrs](child.Attrs.Core).IsInline.Value()
				case "text":
					open = open && !strings.Contains(child.Text, "\n")
				case "html":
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
					value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
					open = open && !strings.Contains(value, "\n")
				}
			}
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
	if !refusesBlockHTML(append(append(probe, before...), line...)) {
		return
	}
	r.b.WriteString(pastAnyBlock)
	written := r.b.Bytes()
	copy(written[at+len(pastAnyBlock):], written[at:len(written)-len(pastAnyBlock)])
	copy(written[at:], pastAnyBlock)
	r.shiftOffsets(at-1, len(pastAnyBlock))
	r.htmlLine = markdownLineStart(written, at)
}

func refusesBlockHTML(source []byte) bool {
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err == nil {
		err = refuseBlocks(root, source, fromStart.line)
	}
	return errors.Is(err, ErrBlockHTML)
}
