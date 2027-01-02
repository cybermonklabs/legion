package pmdoc

import (
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	lineOpensBlock = regexp.MustCompile("^(?:#{1,6}(?:[\t ]|$)|>|[-*+][\t ]+[^\t ]|1[.)][\t ]+[^\t ]|`{3,}[^`]*$|~{3}|" +
		"(?:(?:-[\t ]*){3,}|(?:\\*[\t ]*){3,}|(?:_[\t ]*){3,})$|\\[\\^(?:\\\\.|[^\t \\\\\\[\\]])+\\]:)")
	lineOpensItem  = regexp.MustCompile("^(?:[-*+]|[0-9]{1,9}[.)])(?:[\t ]|$)")
	lineUnderlines = regexp.MustCompile("^(?:=+|-+)[\t ]*$")
	delimiterRow   = regexp.MustCompile("^\\|?[\t ]*:?-+:?[\t ]*(?:\\|[\t ]*:?-+:?[\t ]*)*\\|?[\t ]*$")
	escapedInCell  = regexp.MustCompile(`\\[\\|]`)
	goldmarkBlock  = regexp.MustCompile("(?i)^<(?:(?:pre|script|style|textarea)/>|/?meta(?:[ >]|/>|$))")
	tabbedMeta     = regexp.MustCompile("(?i)^<meta\t")
	literalBreaks  = strings.NewReplacer("\r\n", " ", "\n", " ")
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
			if value := htmlValue(n); strings.Contains(value, "\n") {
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

func htmlValue(node *Node) string { return attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() }

func (r *renderer) paragraph(nodes []*Node, prefix string) {
	opensLine := r.opensLine()
	r.keepingLiterals(nodes, prefix, false, func(nodes []*Node) {
		from, context := r.b.Len(), inlineContext{startsLine: true, paragraph: true}
		r.inlineWithEscapes(nodes, prefix, context)
		if opensLine && holdsMoreThanItsFirst(nodes) && r.wroteHTMLBlock(nodes, from) {
			r.b.Truncate(from)
			r.inlineWithEscapes(slices.Insert(slices.Clone(nodes), 0, &Node{Type: "text", Text: " "}), prefix, context)
		}
	})
}

func (r *renderer) setextHeading(nodes []*Node, prefix, underline string) {
	r.keepingLiterals(nodes, prefix, true, func(nodes []*Node) {
		r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true})
	})
	r.writeSyntax("\n" + prefix + underline)
}

func (r *renderer) opensLine() bool {
	return r.b.Len() == 0 || r.b.Len() != r.checkboxEnd
}

func (r *renderer) wroteHTMLBlock(nodes []*Node, from int) bool {
	if r.err != nil || len(nodes) == 0 || nodes[0].Type != "html" {
		return false
	}
	line, _, _ := strings.Cut(string(r.b.Bytes()[from:]), "\n")
	return opensHTMLBlock(line, false)
}

func opensHTMLBlock(line string, interrupt bool) bool {
	line, _, _ = strings.Cut(line, "\n")
	return htmlBlockStart(line, interrupt && !tabbedMeta.MatchString(line)) || goldmarkBlock.MatchString(line)
}

func opensWithHTMLBlock(nodes []*Node) bool {
	return len(nodes) > 0 && nodes[0].Type == "html" && opensHTMLBlock(htmlValue(nodes[0]), true)
}

func holdsMoreThanItsFirst(nodes []*Node) bool {
	for len(nodes) > 0 && nodes[len(nodes)-1].Type == "hardbreak" {
		nodes = nodes[:len(nodes)-1]
	}
	return len(nodes) > 1
}

func (r *renderer) keepingLiterals(nodes []*Node, prefix string, heading bool, write func(nodes []*Node)) {
	if !slices.ContainsFunc(nodes, holdsLiteralLineBreak) {
		write(nodes)
		return
	}
	from, opensLine := r.b.Len(), r.opensLine()
	nodes = r.withoutIndentsAfterBreaks(codeOpeningNoFence(nodes, opensLine))
	write(nodes)
	if r.err != nil || opensLine && opensWithHTMLBlock(nodes) && !holdsMoreThanItsFirst(nodes) {
		return
	}
	lines := strings.Split(string(r.b.Bytes()[from:]), "\n")
	if !opensLine {
		lines[0] = "[x] " + lines[0]
	}
	forms := r.literalLineForms(nodes, lines, prefix, heading)
	if forms == nil {
		return
	}
	r.b.Truncate(from)
	nodes, r.prefixedLines = r.inLineForms(nodes, forms)
	write(nodes)
	r.prefixedLines = nil
}

func (r *renderer) withoutIndentsAfterBreaks(nodes []*Node) []*Node {
	out := nodes
	for index, node := range nodes {
		if !r.breakLineHTML[node] || !strings.Contains(htmlValue(node), "\n") {
			continue
		}
		if index == 0 || &out[0] == &nodes[0] {
			out = slices.Clone(nodes)
		}
		lines := strings.Split(htmlValue(node), "\n")
		for at, line := range lines[1:] {
			lines[at+1] = strings.TrimLeft(line, " \t")
		}
		out[index] = withHTML(node, strings.Join(lines, "\n"))
		r.breakLineHTML[out[index]] = true
	}
	return out
}

func holdsLiteralLineBreak(node *Node) bool {
	return node.Type == "html" && strings.Contains(htmlValue(node), "\n") || isCodeText(node) && strings.Contains(node.Text, "\n")
}

func codeRunEnd(nodes []*Node, index int) int {
	for index < len(nodes) && isCodeText(nodes[index]) {
		index++
	}
	return index
}

func codeOpeningNoFence(nodes []*Node, opensLine bool) []*Node {
	out, copied := nodes, false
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
		if !copied {
			out, copied = slices.Clone(out), true
		}
		for at := index; at < end && held > 0; at++ {
			text := nodes[at].Text
			before := min(held, len(text))
			out[at] = withText(nodes[at], literalBreaks.Replace(text[:before])+text[before:])
			held -= before
		}
	}
	return out
}

type lineForm int

const (
	lineAsWritten lineForm = iota
	linePrefixed
	lineIndented
	lineJoined
)

type literalLine struct {
	node *Node
	rest string
}

func literalLines(nodes []*Node) []literalLine {
	lines := make([]literalLine, 1)
	for _, node := range nodes {
		text, literal := node.Text, literalLine{}
		switch {
		case node.Type == "hardbreak":
			text = "\n"
		case node.Type == "html":
			text, literal.node = htmlValue(node), node
		case isCodeText(node):
			literal.node = node
		}
		for {
			_, rest, more := strings.Cut(text, "\n")
			if !more {
				break
			}
			text, literal.rest = rest, rest
			lines = append(lines, literal)
		}
	}
	return lines
}

type placedLine struct {
	bare        string
	column      int
	indent      int
	lazy        bool
	leavesTyped bool
}

func (r *renderer) inPlace(line, prefix string) placedLine {
	bare := strings.TrimLeft(line, " \t")
	column := textColumn(line[:len(line)-len(bare)], len(prefix))
	return placedLine{bare: bare, column: column, indent: column - len(prefix)}
}

func (r *renderer) withoutPrefix(line string) placedLine {
	bare := strings.TrimLeft(line, " \t")
	column := textColumn(line[:len(line)-len(bare)], 0)
	taken, whole := r.containersReached(column)
	typed := r.scope().typed
	return placedLine{
		bare: bare, column: column, indent: column - taken, lazy: !whole,
		leavesTyped: typed != nil && taken < len(typed.prefix),
	}
}

func (r *renderer) containersReached(columns int) (taken int, whole bool) {
	from := 0
	for _, container := range r.scopes {
		width := len(container.prefix) - from
		from = len(container.prefix)
		switch container.node.Type {
		case "blockquote":
			return taken, false
		case "list_item", "footnote_definition":
			if columns-taken < width {
				return taken, false
			}
			taken += width
		}
	}
	return taken, true
}

func (r *renderer) takesPrefix(rest string, html bool) bool {
	if html {
		return false
	}
	taken, _ := r.containersReached(textColumn(rest, 0))
	return taken > 0 || codeLineOpensHTML(rest)
}

func (r *renderer) literalLineTakesPrefix(rest string, html bool) bool {
	if r.prefixedLines == nil {
		return r.takesPrefix(rest, html)
	}
	takes := r.prefixedLines[r.literalLine]
	r.literalLine++
	return takes
}

func (r *renderer) literalLineForms(nodes []*Node, written []string, prefix string, heading bool) []lineForm {
	literals := literalLines(nodes)
	if len(literals) != len(written) {
		return nil
	}
	lines, starts := strings.Join(written, " "), make([]int, len(written))
	for index := range written[1:] {
		starts[index+1] = starts[index] + len(written[index]) + 1
	}
	forms, changed := make([]lineForm, len(written)), false
	first := r.inPlace(written[0], prefix)
	above := &first
	for index := 1; index < len(written); index++ {
		forms[index], above = r.literalLineForm(literals[index], above, written[index], prefix, heading)
		changed = changed || forms[index] != lineAsWritten
	}
	if !changed {
		return nil
	}
	end := len(lines)
	for index := len(written) - 1; index > 0; index-- {
		if line := lines[starts[index]:end]; len(line) > len(written[index]) {
			forms[index], _ = r.literalLineForm(literals[index], nil, line, prefix, heading)
		}
		if forms[index] != lineJoined {
			end = starts[index] - 1
		}
	}
	return forms
}

func (r *renderer) literalLineForm(literal literalLine, above *placedLine, line, prefix string, heading bool) (lineForm, *placedLine) {
	if literal.node == nil {
		placed := r.inPlace(strings.TrimPrefix(line, prefix), prefix)
		return lineAsWritten, &placed
	}
	html := literal.node.Type == "html"
	hasPrefix := prefix == "" || r.takesPrefix(literal.rest, html)
	if hasPrefix {
		line = line[len(prefix):]
	} else if placed := r.withoutPrefix(line); r.continuesParagraph(above, placed, heading) {
		return lineAsWritten, &placed
	}
	placed := r.inPlace(line, prefix)
	if r.continuesParagraph(above, placed, heading) {
		if hasPrefix {
			return lineAsWritten, &placed
		}
		return linePrefixed, &placed
	}
	if html {
		if placed = r.inPlace(pastAnyBlock+placed.bare, prefix); r.continuesParagraph(above, placed, heading) {
			return lineIndented, &placed
		}
	}
	return lineJoined, nil
}

func (r *renderer) continuesParagraph(above *placedLine, line placedLine, heading bool) bool {
	scope := r.scope()
	pastBlocks, quoted := line.indent >= len(pastAnyBlock), scope.quotes > 0 && !line.lazy
	if line.bare == "" || line.leavesTyped || !(pastBlocks && heading) && paragraphTypedOpening.MatchString(strings.TrimRight(line.bare, " \t")) {
		return false
	}
	if _, refused := unsupportedDirectiveReason(line.bare); refused && !(pastBlocks && (heading || quoted)) {
		return false
	}
	if pastBlocks {
		return true
	}
	if typed := scope.typed; typed != nil && (line.lazy || typed.quotes == scope.quotes) &&
		line.column-len(typed.prefix) < len(pastAnyBlock) && text.ClosingColons(line.bare) >= typed.colons {
		return false
	}
	if lineOpensBlock.MatchString(line.bare) || opensHTMLBlock(line.bare, true) {
		return false
	}
	if line.lazy {
		return !lineOpensItem.MatchString(line.bare)
	}
	return !lineUnderlines.MatchString(line.bare) && !makesTable(above, line.bare)
}

func makesTable(above *placedLine, line string) bool {
	if !strings.ContainsAny(line, "|:") || !delimiterRow.MatchString(line) {
		return false
	}
	return above == nil || above.indent < len(pastAnyBlock) && cellsOf(above.bare) == cellsOf(line)
}

func cellsOf(row string) int {
	row = escapedInCell.ReplaceAllString(strings.TrimPrefix(strings.Trim(row, " \t"), "|"), "")
	cells := strings.Count(row, "|") + 1
	if last := row[strings.LastIndexByte(row, '|')+1:]; strings.Trim(last, " \t") == "" {
		cells--
	}
	return cells
}

func (r *renderer) inLineForms(nodes []*Node, forms []lineForm) ([]*Node, []bool) {
	out, prefixed, line := slices.Clone(nodes), []bool{}, 0
	for index, node := range nodes {
		html := node.Type == "html"
		if !html && !isCodeText(node) {
			line += strings.Count(node.Text, "\n")
			if node.Type == "hardbreak" {
				line++
			}
			continue
		}
		rest := node.Text
		if html {
			rest = htmlValue(node)
		}
		var text strings.Builder
		for {
			held, later, more := strings.Cut(rest, "\n")
			text.WriteString(held)
			if !more {
				break
			}
			line++
			rest = later
			if html && (forms[line] == lineJoined || forms[line] == lineIndented) {
				rest = strings.TrimLeft(rest, " \t")
			}
			if forms[line] == lineJoined {
				text.WriteByte(' ')
				continue
			}
			text.WriteByte('\n')
			if forms[line] == lineIndented {
				text.WriteString(pastAnyBlock)
			}
			prefixed = append(prefixed, forms[line] != lineAsWritten || r.takesPrefix(later, html))
		}
		if !html {
			out[index] = withText(node, text.String())
			continue
		}
		out[index] = withHTML(node, text.String())
		if r.breakLineHTML[node] {
			r.breakLineHTML[out[index]] = true
		}
	}
	return out, prefixed
}
