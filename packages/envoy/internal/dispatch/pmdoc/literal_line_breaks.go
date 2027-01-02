package pmdoc

import (
	"regexp"
	"slices"
	"strings"
)

var (
	lineStartsWithMarker = regexp.MustCompile("^[\t ]*(?:$|[-#*_=`~<|[+>:0-9])")
	lineMayOpenBlock     = regexp.MustCompile("(?i)^(?:$|#{1,6}(?:[\t ]|$)|[-*+](?:[\t ]|$)|[-*_=|][-*_=:|\t ]*$|`{3}|~{3}|>|:|\\[\\^|0*1[.)](?:[\t ]|$)|</?meta)")
	literalBreaks        = strings.NewReplacer("\r\n", " ", "\n", " ")
)

func breaksAsSpaces(nodes []*Node) []*Node {
	out := make([]*Node, len(nodes))
	for index, n := range nodes {
		switch n.Type {
		case "hardbreak":
			n = &Node{Type: "text", Text: " "}
		case "text":
			if strings.Contains(n.Text, "\n") {
				n = withText(n, literalBreaks.Replace(n.Text))
			}
		case "html":
			if value := attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value(); strings.Contains(value, "\n") {
				n = withHTML(n, literalBreaks.Replace(value))
			}
		}
		out[index] = n
	}
	return out
}

func withText(node *Node, text string) *Node {
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: text, Marks: node.Marks, Children: node.Children}
}

func withHTML(node *Node, value string) *Node {
	attrs := node.Attrs
	attrs.Core = HTMLAttrs{Value: Some(value)}
	return &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Marks: node.Marks, Children: node.Children}
}

func (r *renderer) paragraph(nodes []*Node, prefix string) {
	opensLine := r.opensLine()
	context := inlineContext{startsLine: true, paragraph: true, spaceFirst: opensLine && opensWithHTMLBlock(nodes) && holdsMoreThanItsFirst(nodes)}
	r.keepingLiterals("paragraph", nodes, prefix, opensLine, func(nodes []*Node) {
		r.inlineWithEscapes(nodes, prefix, context)
	})
}

func (r *renderer) setextHeading(nodes []*Node, prefix, underline string) {
	r.keepingLiterals("heading", nodes, prefix, r.opensLine(), func(nodes []*Node) {
		r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true})
		r.writeSyntax("\n" + prefix + underline)
	})
}

func (r *renderer) opensLine() bool {
	return r.b.Len() == 0 || r.b.Len() != r.checkboxEnd
}

func opensWithHTMLBlock(nodes []*Node) bool {
	return len(nodes) > 0 && nodes[0].Type == "html" && htmlBlockStart(attrsOf[HTMLAttrs](nodes[0].Attrs.Core).Value.Value(), true)
}

func holdsMoreThanItsFirst(nodes []*Node) bool {
	for len(nodes) > 0 && nodes[len(nodes)-1].Type == "hardbreak" {
		nodes = nodes[:len(nodes)-1]
	}
	return len(nodes) > 1
}

func (r *renderer) keepingLiterals(textblock string, nodes []*Node, prefix string, opensLine bool, write func(nodes []*Node)) {
	if !slices.ContainsFunc(nodes, holdsLiteralLineBreak) {
		write(nodes)
		return
	}
	from := r.b.Len()
	nodes = codeOpeningNoFence(nodes, opensLine)
	write(nodes)
	_, doubtful := r.literalLines(nodes, prefix, opensLine, func(string) bool { return true })
	if r.err != nil || !doubtful || r.literalsReadBack(textblock, nodes, from, opensLine) {
		return
	}
	for _, keeps := range []func(line string) bool{lineOpensNoBlock, func(string) bool { return false }} {
		r.b.Truncate(from)
		written, _ := r.literalLines(nodes, prefix, opensLine, keeps)
		write(written)
		if r.err != nil || r.literalsReadBack(textblock, nodes, from, opensLine) {
			return
		}
	}
}

func holdsLiteralLineBreak(node *Node) bool {
	if node.Type == "html" {
		return strings.Contains(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n")
	}
	return strings.Contains(node.Text, "\n") && isCodeText(node)
}

func lineOpensNoBlock(line string) bool {
	bare := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(line, pastAnyBlock) {
		return bare != "" && bare[0] != ':'
	}
	return !lineMayOpenBlock.MatchString(bare) && !htmlBlockStart(bare, true)
}

func codeRunEnd(nodes []*Node, index int) int {
	for index < len(nodes) && isCodeText(nodes[index]) {
		index++
	}
	return index
}

func codeOpeningNoFence(nodes []*Node, opensLine bool) []*Node {
	out := nodes
	for index := range nodes {
		if !isCodeText(nodes[index]) || len(visibleMarks(nodes[index].Marks)) > 1 || index == 0 && !opensLine || index > 0 && nodes[index-1].Type != "hardbreak" {
			continue
		}
		end := codeRunEnd(nodes, index)
		value := inlineCodeText(nodes[:end], index)
		held := strings.IndexByte(value, '`')
		if held < 0 || !strings.Contains(value[:held], "\n") || len(shortestCodeFence(value)) < 3 {
			continue
		}
		out = slices.Clone(out)
		for at := index; at < end && held > 0; at++ {
			text := nodes[at].Text
			before := min(held, len(text))
			out[at] = withText(nodes[at], literalBreaks.Replace(text[:before])+text[before:])
			held -= before
		}
	}
	return out
}

func (r *renderer) literalLines(nodes []*Node, prefix string, opensLine bool, keeps func(line string) bool) (out []*Node, doubtful bool) {
	out = slices.Clone(nodes)
	keepsLine := func(line string) bool {
		if !lineStartsWithMarker.MatchString(line) {
			return true
		}
		doubtful = true
		return keeps(line)
	}
	for index := 0; index < len(nodes); index++ {
		node := nodes[index]
		switch {
		case isCodeText(node):
			end := codeRunEnd(nodes, index)
			value := inlineCodeText(nodes[:end], index)
			if strings.Contains(value, "\n") {
				closing := shortestCodeFence(value)
				if inlineCodePadding(value) {
					closing = " " + closing
				}
				later := strings.Split(value+closing, "\n")[1:]
				for ; index < end; index++ {
					var written strings.Builder
					for at, part := range strings.Split(nodes[index].Text, "\n") {
						switch {
						case at == 0:
						case keepsLine(later[0]):
							written.WriteByte('\n')
							later = later[1:]
						default:
							written.WriteByte(' ')
							later = later[1:]
						}
						written.WriteString(part)
					}
					out[index] = withText(nodes[index], written.String())
				}
			}
			index = end - 1
		case node.Type == "html":
			value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			if !strings.Contains(value, "\n") || index == 0 && opensLine && opensWithHTMLBlock(nodes) && !holdsMoreThanItsFirst(nodes) {
				continue
			}
			out[index] = withHTML(node, r.htmlLines(value, prefix, r.breakLineHTML[node], keepsLine))
			if r.breakLineHTML[node] {
				r.breakLineHTML[out[index]] = true
			}
		}
	}
	return out, doubtful
}

func (r *renderer) htmlLines(value, prefix string, onBreakLine bool, keepsLine func(line string) bool) string {
	joined := ":"
	if r.scope().quotes > 0 {
		joined = ":::"
	}
	lines := strings.Split(value, "\n")
	var written strings.Builder
	written.WriteString(lines[0])
	for _, line := range lines[1:] {
		bare := strings.TrimLeft(line, " \t")
		switch {
		case keepsLine(line):
			written.WriteString("\n" + line)
		case bare == "" || strings.HasPrefix(bare, joined):
			written.WriteString(" " + bare)
		case onBreakLine:
			written.WriteString("\n" + bare)
		default:
			written.WriteString("\n" + prefix + pastAnyBlock + bare)
		}
	}
	return written.String()
}

func (r *renderer) literalsReadBack(textblock string, nodes []*Node, from int, opensLine bool) bool {
	written := string(r.b.Bytes()[from:])
	if r.scope().typed != nil {
		for _, line := range strings.Split(written, "\n")[1:] {
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), ":::") {
				return false
			}
		}
	}
	opening := strings.TrimSuffix(r.htmlProbeHead(), "|")
	if !opensLine {
		opening += "x "
	}
	read, err := parseMarkdown(blockReader, opening+written, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		return false
	}
	for !isTextblock(read.Type) {
		if len(read.Children) != 1 {
			return false
		}
		read = read.Children[0]
	}
	return read.Type == textblock && slices.Equal(literalsOf(read.Children), literalsOf(nodes))
}

func literalsOf(nodes []*Node) []string {
	var literals []string
	for index := 0; index < len(nodes); index++ {
		switch node := nodes[index]; {
		case isCodeText(node):
			end := codeRunEnd(nodes, index)
			literals = append(literals, literalBreaks.Replace(inlineCodeText(nodes[:end], index)))
			index = end - 1
		case node.Type == "html":
			literals = append(literals, strings.Join(strings.Fields(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()), " "))
		}
	}
	return literals
}
