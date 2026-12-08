package pmdoc

import (
	"bytes"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// A code span's text is written as it is, but for a line ending before a line that changes the
// paragraph, which is written as a space, a CRLF as one space. A reader shows a code span's line
// ending as a space, but the tree keeps the line feed, so a line ending is a space only where a line
// feed would lose the paragraph, and every other code span is written with the bytes it always had.
//
// A line changes the paragraph where a reader, reading it as this writer writes it after the real
// line above it, ends the paragraph there, makes a heading or a table of the lines above, or, for
// Go's reader, refuses it there (codeLineProbe). The line is the text after the line ending up to
// the next one as it is written: the code's, the span's closing fence, and the text after the span,
// behind the containers' prefix where this writer writes one there (takesCodeLineIndent,
// codeLineOpensHTML) and with none elsewhere, where a container's reader reads it as a lazy
// continuation line or not at all. So `# c`, `- c`, a footnote definition, a directive Go's reader
// refuses and a closing fence of three backticks or more after a last line of spaces and tabs
// change the paragraph at the top level and in every container; a lone `-` or `=` and a delimiter
// row under a line of as many cells change it at the top level or behind the prefix, since no
// reader makes a heading or a table of a lazy line; and `#not-a-heading`, a line holding one HTML
// tag behind the prefix and a closing fence of one backtick change nothing, except in a typed
// block that a list item, a quote or a footnote definition stands around, where every line written
// with no prefix changes the paragraph: Go's reader refuses a line continuing a typed block's
// paragraph from outside a container around the block.
//
// A line ending is decided once the run holding it is written, against the markdown written
// (codeLinesWritten), so the line above it holds the escapes and the markers written there and the
// line after it the closing fence and the text after the span. Text holding a blank line - two
// line endings with only spaces and tabs between - is written as it is, as this writer always wrote
// it: the blank line ends the paragraph before any reader reads the span.
//
// The browser editor's writer keeps its own rule, a space before each line one of its `atBreak`
// patterns matches and before a line opening a directive Go's reader refuses
// (patches/mdast-util-to-markdown@2.1.2.patch), so the two writers write a line ending otherwise
// where that rule matches a line that changes nothing, and each reads the other's bytes back as the
// same code.

// codeBreak is a line ending in a code span's text that the inline run being written wrote as one
// (writeInlineText): where its first byte stands in the markdown and how many bytes it has (two for
// a CRLF), how long the prefix written after a line feed is (form), and the run's node and the
// offset in that node's text it was written from.
type codeBreak struct {
	at, width, form int
	node, offset    int
}

// end is where the text of the line after b starts in the markdown.
func (b codeBreak) end() int { return b.at + b.width + b.form }

// codeJoin is a code span's text that an inline run wrote with a line ending of it as a space: the
// run's number among those of the render holding a code line ending (codeRuns), the child's index in
// it, the child the run was given, and its text as written.
type codeJoin struct {
	run, child int
	node       *Node
	text       string
}

// codeLineReach is how much of a line made of more than one line of code a probe reads past the
// first: a line ending decided as a space makes the line after it run on into the line after that,
// and reading each such line whole would read a run of such lines again at each of its line
// endings.
const codeLineReach = 256

// holdsCodeLineEnding reports whether nodes hold a code span whose text holds a line ending.
func holdsCodeLineEnding(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "text" && strings.ContainsAny(node.Text, "\r\n") && HasMark(node, "inlineCode") {
			return true
		}
	}
	return false
}

// codeHoldsBlankLine reports whether text holds two line endings with only spaces and tabs
// between them.
func codeHoldsBlankLine(text string) bool {
	for at := 0; at < len(text); at++ {
		if text[at] != '\n' && text[at] != '\r' {
			continue
		}
		if text[at] == '\r' && at+1 < len(text) && text[at+1] == '\n' {
			at++
		}
		rest := strings.TrimLeft(text[at+1:], " \t")
		if rest != "" && (rest[0] == '\n' || rest[0] == '\r') {
			return true
		}
	}
	return false
}

// writeCodeSpanText writes text, a part of a code span's text that starts at offset in the text of the
// run's node index, recording each CR in it that ends a line alone (codeBreak) where record says
// so: the CR at its end is a CRLF's where crlf says a line feed follows it.
func (r *renderer) writeCodeSpanText(text string, index, offset int, crlf, record bool) {
	if record {
		for at := range len(text) {
			if text[at] == '\r' && (at+1 < len(text) || !crlf) {
				r.codeBreaks = append(r.codeBreaks, codeBreak{at: r.b.Len() + at, width: 1, node: index, offset: offset + at})
			}
		}
	}
	r.writeText(text)
}

// codeLinesWritten writes nodes, a paragraph's or a setext heading's children holding a code line
// ending, behind prefix. The run is written as it always was, and each line ending of its code is
// then decided against the markdown written (codeLinesJoined). Where one is to be a space, the run
// is written again from the start with those line endings spaces in its code's text, so it is read
// back (inlineWithEscapes) as the text it writes, and the line endings left are decided again
// against that writing, until none is to be a space. The render records each code span's text it
// wrote so (codeJoins), from which writtenTree gives the tree it wrote.
func (r *renderer) codeLinesWritten(nodes []*Node, prefix string) {
	run := r.codeRuns
	r.codeRuns++
	from := r.b.Len()
	written := nodes
	for {
		r.inlineWithEscapes(written, prefix, inlineContext{startsLine: true})
		if r.err != nil {
			return
		}
		joined := r.codeLinesJoined(written, from, prefix)
		if joined == nil {
			break
		}
		r.b.Truncate(from)
		written = joined
	}
	for index, node := range written {
		if node != nodes[index] {
			r.codeJoins = append(r.codeJoins, codeJoin{run: run, child: index, node: nodes[index], text: node.Text})
		}
	}
}

// codeLinesJoined is nodes, which the inline run just written from from behind prefix wrote, with
// each line ending in their code's text (codeBreaks) a space where the line after it changes the
// paragraph (codeLineProbe), or nil where no line ending changes. The line endings are decided from
// the last back, so the line after each is the one that will be written: where the line ending
// that ends it is to be a space, the line runs on past it into the next, of which a probe reads
// codeLineReach bytes (clippedCodeLine). The line above each is read as written now, which the
// spaces decided here can make longer: the caller decides the line endings left again against the
// writing that holds those spaces.
func (r *renderer) codeLinesJoined(nodes []*Node, from int, prefix string) []*Node {
	breaks := r.codeBreaks
	if len(breaks) == 0 {
		return nil
	}
	written := r.b.Bytes()
	probe := r.newCodeLineProbe(prefix)
	joins := make([]bool, len(breaks))
	joined := false
	var line, following, above []byte
	followingLast := false
	blankNode, blank := -1, false
	for index := len(breaks) - 1; index >= 0; index-- {
		at := breaks[index]
		if at.node != blankNode {
			blankNode, blank = at.node, codeHoldsBlankLine(nodes[at.node].Text)
		}
		if blank {
			continue
		}
		stop := len(written)
		if next := bytes.IndexByte(written[at.end():], '\n'); next >= 0 {
			stop = at.end() + next
		}
		last := stop == len(written)
		runsOn := index+1 < len(breaks) && breaks[index+1].at <= stop
		if runsOn {
			stop = breaks[index+1].at
		}
		line = append(line[:0], written[at.end():stop]...)
		switch {
		case runsOn && joins[index+1]:
			line = append(append(line, ' '), following...)
			last = followingLast
		case runsOn:
			last = false
			if breaks[index+1].width == 2 {
				// Go's reader reads a CRLF's CR as its line's last character.
				line = append(line, '\r')
			}
		}
		var text int
		above, text = r.codeLineAbove(above[:0], breaks, index, from, prefix)
		joins[index] = probe.changes(above, text, written[at.at+at.width:at.end()], line, last)
		joined = joined || joins[index]
		following = clippedCodeLine(following[:0], line)
		followingLast = last
	}
	if !joined {
		return nil
	}
	return withCodeLinesJoined(nodes, breaks, joins)
}

// codeLineAbove appends to dst the line written above the line after breaks[index], up to that
// line ending, a CRLF's CR included, as Go's reader reads it, and answers where in it its text
// starts, past the prefix written before it: from the line ending before it, a CR alone being one,
// or else from the start of its markdown line. The paragraph's first line, which opens with the
// markers of the containers it opens, is read with the prefix of their later lines in their place,
// as a later line of the paragraph is (paragraphProbeHead).
func (r *renderer) codeLineAbove(dst []byte, breaks []codeBreak, index, from int, prefix string) ([]byte, int) {
	written := r.b.Bytes()
	at := breaks[index].at
	end := at + breaks[index].width - 1
	start := markdownLineStart(written, at)
	if index > 0 && breaks[index-1].at >= start {
		return append(dst, written[breaks[index-1].at+breaks[index-1].width:end]...), 0
	}
	text := len(prefix)
	if index > 0 && breaks[index-1].at+breaks[index-1].width == start {
		text = breaks[index-1].form
	}
	if start < from {
		dst = append(dst, prefix...)
		start = from
	}
	return append(dst, written[start:end]...), text
}

// clippedCodeLine appends line to dst as a probe reads it after the line ending before it is
// written as a space: whole up to codeLineReach bytes, and past them that much of it, then a
// backtick and an opening brace where the rest holds one, which decide whether a fence's line opens
// one and whether Go's reader refuses a text directive's.
func clippedCodeLine(dst, line []byte) []byte {
	if len(line) <= codeLineReach {
		return append(dst, line...)
	}
	dst = append(dst, line[:codeLineReach]...)
	rest := line[codeLineReach:]
	if bytes.IndexByte(rest, '`') >= 0 {
		dst = append(dst, '`')
	}
	if bytes.IndexByte(rest, '{') >= 0 {
		dst = append(dst, '{')
	}
	return dst
}

// withCodeLinesJoined is nodes with each line ending of breaks that joins says to join written as
// a space, a CRLF as one: each node holding one is a copy, sharing the node's attributes and marks.
func withCodeLinesJoined(nodes []*Node, breaks []codeBreak, joins []bool) []*Node {
	out := slices.Clone(nodes)
	for index := 0; index < len(breaks); {
		node := breaks[index].node
		text := nodes[node].Text
		var joined strings.Builder
		last := 0
		for ; index < len(breaks) && breaks[index].node == node; index++ {
			if joins[index] {
				joined.WriteString(text[last:breaks[index].offset])
				joined.WriteByte(' ')
				last = breaks[index].offset + breaks[index].width
			}
		}
		if last == 0 {
			continue
		}
		joined.WriteString(text[last:])
		original := nodes[node]
		out[node] = &Node{Type: original.Type, Attrs: original.Attrs, Text: joined.String(), Marks: original.Marks, Children: original.Children}
	}
	return out
}

// codeLineProbe reads a line written after a line ending in a code span's text, in the paragraph
// being written, as a later line of that paragraph is read: the containers' openers and a paragraph
// of a lone `|` in them (paragraphProbeHead), then the line above, then the line, behind the
// prefix written before it (continues). The line changes the paragraph unless Go's reader, which
// refuses what the browser editor's reader reads otherwise (refuseBlocks), reads the same blocks as
// the head alone, and the line as the paragraph's last.
type codeLineProbe struct {
	head   []byte
	kinds  []ast.NodeKind
	prefix string
	// typedPrefix is how long the prefix of the innermost typed block's lines around the
	// paragraph is (enterTyped): zero where no typed block stands around it, or no list item,
	// quote or footnote definition stands around that typed block.
	typedPrefix int
	// closesTyped reports whether a lone `:::` at prefix closes the typed block around the
	// paragraph, which the head opens nothing for (endLine's lineCandidate.closesTyped).
	closesTyped  bool
	body, source []byte
}

func (r *renderer) newCodeLineProbe(prefix string) *codeLineProbe {
	head := r.paragraphProbeHead()
	typed := r.scope().typed
	typedPrefix := 0
	if typed != nil {
		typedPrefix = len(typed.prefix)
	}
	return &codeLineProbe{
		head:        head,
		kinds:       probeBlockKinds(head),
		prefix:      prefix,
		typedPrefix: typedPrefix,
		closesTyped: typed != nil && (typed.prefix == prefix || typed.colons == 3 && typedFenceReach(typed.prefix, prefix)),
	}
}

// paragraphProbeHead opens the list items, quotes and footnote definitions the paragraph being
// written stands in, each with a marker of its kind as wide as its columns - a bullet for an item
// two columns wide, a number for a wider one - and a paragraph in them of a lone `|`, a line no table
// heads: a line after it, written behind its prefix or lazily, reads as a later line of that
// paragraph would. A wider item's number has as many digits as leave one space after its `.`, up
// to the nine CommonMark allows: five spaces or more after the marker would read as one space and
// indented code. A typed block adds nothing to its lines' prefix, so the head opens none.
func (r *renderer) paragraphProbeHead() []byte {
	var head []byte
	previous := ""
	for _, frame := range r.scopes {
		part := strings.TrimPrefix(frame.prefix, previous)
		switch frame.node.Type {
		case "list_item":
			if width := len(part); width > 2 {
				digits := min(width-2, 9)
				head = append(append(append(head, "100000000"[:digits]...), '.'), part[digits+1:]...)
			} else {
				head = append(head, "- "...)
			}
		case "footnote_definition":
			head = append(head, "[^code]: "...)
		default:
			head = append(head, part...)
		}
		previous = frame.prefix
	}
	return append(head, '|')
}

// probeBlockKinds is the kind of each block Go's reader reads source as, in document order, or nil
// where it reads none.
func probeBlockKinds(source []byte) []ast.NodeKind {
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	var kinds []ast.NodeKind
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && node.Type() == ast.TypeBlock {
			kinds = append(kinds, node.Kind())
		}
		return ast.WalkContinue, nil
	})
	return kinds
}

// changes reports whether line, written after above behind form, changes the paragraph; last
// reports whether it is the paragraph's last line, no other line following it. A line whose text
// opens with an ASCII letter, after its spaces and tabs, opens no block and is no directive, setext
// underline or delimiter row, so it is not read. A line or a line above that ends with a CRLF's CR
// is read twice: as Go's reader reads it, the CR its last character, which keeps `+` or `=` before
// a CRLF from opening a list item or underlining a heading and a typed block's opening from
// reading as one; and as the browser editor's reader reads it, the CRLF a line ending as a line
// feed is. It changes the paragraph where either reading says so.
//
// A line written behind less than the prefix of the lines of the typed block around the
// paragraph, which only a list item, a quote or a footnote definition around that typed block
// makes longer than none, never reads as written in the paragraph: it ends the paragraph, the
// container takes the markers it opens with, or Go's reader reads it as continuing the typed
// block's paragraph from outside the container and refuses it (lazyTypedParagraphAttr). So it
// changes the paragraph whatever it holds, an ASCII letter included, and is not read.
func (p *codeLineProbe) changes(above []byte, text int, form, line []byte, last bool) bool {
	if len(form) < p.typedPrefix {
		return true
	}
	if content := bytes.TrimLeft(line, " \t"); len(content) > 0 && isASCIILetter(content[0]) {
		return false
	}
	if p.closesTyped && closesTypedBlock(string(form)+string(line), p.prefix) {
		return true
	}
	if p.readChanges(above, text, form, line, last) {
		return true
	}
	aboveLF, lineLF := bytes.TrimSuffix(above, []byte{'\r'}), bytes.TrimSuffix(line, []byte{'\r'})
	if len(aboveLF) == len(above) && len(lineLF) == len(line) {
		return false
	}
	return p.readChanges(aboveLF, min(text, len(aboveLF)), form, lineLF, last)
}

// readChanges is changes of one reading of the two lines. A line above that leaves the paragraph
// itself, whose text starts at text, stands on a line of its own only where the line ending before
// it is written as one, and then makes every line after it leave the paragraph too: the line is
// read after it with a backslash opening its text, so that it is the paragraph's text as it is
// where the line ending before it is written as a space.
func (p *codeLineProbe) readChanges(above []byte, text int, form, line []byte, last bool) bool {
	p.body = append(append(append(append(p.body[:0], above...), '\n'), form...), line...)
	if p.continues(p.body, 2, line, last) {
		return false
	}
	if p.continues(above, 1, above[text:], false) {
		return true
	}
	p.body = append(append(append(p.body[:0], above[:text]...), '\\'), above[text:]...)
	p.body = append(append(append(p.body, '\n'), form...), line...)
	return !p.continues(p.body, 2, line, last)
}

// codeLineFiller is a line read after a probe's line that another line follows, which continues
// any paragraph and changes nothing: goldmark takes the spaces, tabs and CR off the end of a
// paragraph's last line before Go's reader refuses what it holds (paragraphDirectiveReason), so a
// line read last would be read without what the line after it leaves on it.
const codeLineFiller = "x"

// continues reports whether lines, the count of them in body, read after the head as later lines of
// its paragraph, the last of them as line reads, then the filler where last is false: Go's reader,
// which refuses what the browser editor's reader reads otherwise (refuseBlocks), reads the same
// blocks as the head alone, and line as the paragraph's line, the filler as the paragraph's last.
// It takes the spaces and tabs off each end of a paragraph's line, so the two are compared without
// them, and without the CR of a CRLF that ends the line.
func (p *codeLineProbe) continues(body []byte, lines int, line []byte, last bool) bool {
	probe := append(append(append(p.source[:0], p.head...), '\n'), body...)
	after := 0
	if !last {
		probe = append(append(probe, '\n'), codeLineFiller...)
		after = 1
	}
	p.source = probe
	root, err := blockReader.parse(probe, false, readBackBudget(), fromStart)
	if err != nil || refuseBlocks(root, probe, fromStart.line) != nil {
		return false
	}
	count := 0
	var paragraph ast.Node
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || node.Type() != ast.TypeBlock {
			return ast.WalkContinue, nil
		}
		if count == len(p.kinds) || p.kinds[count] != node.Kind() {
			count = -1
			return ast.WalkStop, nil
		}
		count++
		if node.Kind() == ast.KindParagraph || node.Kind() == ast.KindTextBlock {
			paragraph = node
		}
		return ast.WalkContinue, nil
	})
	if count != len(p.kinds) || paragraph == nil || paragraph.Lines().Len() < lines+1+after {
		return false
	}
	total := paragraph.Lines().Len()
	if after > 0 {
		filler := paragraph.Lines().At(total - 1)
		if !bytes.Equal(bytes.Trim(filler.Value(probe), " \t\r\n"), []byte(codeLineFiller)) {
			return false
		}
	}
	segment := paragraph.Lines().At(total - 1 - after)
	return bytes.Equal(bytes.Trim(segment.Value(probe), " \t\r\n"), bytes.Trim(line, " \t\r"))
}

// writtenTree is the tree the render wrote: the document it was given as asWritten gives it, with
// each code span's text as the render wrote it (codeJoins). It shares that tree wherever the render
// wrote it as it is, and is that tree where it wrote every code span's text as it is.
func (r *renderer) writtenTree() *Node {
	if len(r.codeJoins) == 0 {
		return r.tree
	}
	walk := codeJoinWalk{joins: r.codeJoins}
	return walk.node(r.tree, false)
}

// codeJoinWalk walks a tree in the order the renderer writes it, numbering each textblock the
// renderer writes through inline that holds a code line ending as the render numbered its runs
// (codeRuns): a paragraph outside a table cell, and a heading of level one or two holding a hard
// break, which is written setext. A node holds each node of a tree once, but one node can stand in
// two places, where the render may write it otherwise, so the walk counts places, not nodes.
type codeJoinWalk struct {
	joins []codeJoin
	run   int
}

func (w *codeJoinWalk) node(node *Node, inCell bool) *Node {
	if len(w.joins) == 0 {
		return node
	}
	if node.Type == "paragraph" && !inCell || node.Type == "heading" && HeadingLevel(node) <= 2 && holdsHardBreak(node.Children) {
		if !holdsCodeLineEnding(node.Children) {
			return node
		}
		run := w.run
		w.run++
		var children []*Node
		for len(w.joins) > 0 && w.joins[0].run == run {
			join := w.joins[0]
			w.joins = w.joins[1:]
			if join.child >= len(node.Children) || node.Children[join.child] != join.node {
				panic("pmdoc: the code spans a render wrote stand otherwise in the tree it wrote")
			}
			if children == nil {
				children = slices.Clone(node.Children)
			}
			children[join.child] = &Node{Type: join.node.Type, Attrs: join.node.Attrs, Text: join.text, Marks: join.node.Marks, Children: join.node.Children}
		}
		if children == nil {
			return node
		}
		return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
	}
	cell := inCell || node.Type == "table_cell" || node.Type == "table_header"
	var children []*Node
	for index, child := range node.Children {
		written := w.node(child, cell)
		if written == child {
			continue
		}
		if children == nil {
			children = slices.Clone(node.Children)
		}
		children[index] = written
	}
	if children == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}
