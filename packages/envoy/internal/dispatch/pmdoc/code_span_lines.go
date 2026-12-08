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
// paragraph from outside a container around the block. The line above a line ending changes the
// paragraph too where it leaves the paragraph itself and no line ending of code stands before it:
// a code span that opens its line - the paragraph's first, where no task item's checkbox stands
// before it on that line, or one after a hard break or a line ending of text - with a fence of
// three backticks or more opens a fenced code block there unless the line holds a backtick after
// the fence, so each line ending of its code before its first backtick is written as a space, and
// the line holds it.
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
// it, the child the run was given, and the child it wrote in that child's place.
type codeJoin struct {
	run, child   int
	node, joined *Node
}

// codeLineReach is how much of a line made of more than one line of code a probe reads past the
// first: a line ending decided as a space makes the line after it run on into the line after that,
// and reading each such line whole would read a run of such lines again at each of its line
// endings.
const codeLineReach = 256

// holdsCodeLineEnding reports whether nodes hold a code span whose text holds a line ending.
func holdsCodeLineEnding(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "text" && HasMark(node, "inlineCode") && strings.ContainsAny(node.Text, "\r\n") {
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
	if first := strings.IndexByte(text, '\r'); record && first >= 0 {
		for at := first; at < len(text); at++ {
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
//
// Each nonfinal pass replaces at least one code line ending with a space and introduces none.
// With k line endings there are at most k+1 writings. Probes read adjacent lines, not the document;
// joined tails are clipped to codeLineReach. joinOnward resolves an opening fence's chain of
// line endings in one pass rather than writing the whole run again for each line.
func (r *renderer) codeLinesWritten(nodes []*Node, prefix string) {
	run := r.codeRuns
	r.codeRuns++
	from := r.b.Len()
	written := nodes
	// The probe reads the containers and prefix alone, which no writing of the run changes.
	probe := r.newCodeLineProbe(prefix)
	for {
		r.inlineWithEscapes(written, prefix, inlineContext{startsLine: true})
		if r.err != nil {
			return
		}
		joined := r.codeLinesJoined(written, from, probe)
		if joined == nil {
			break
		}
		r.b.Truncate(from)
		written = joined
	}
	for index, node := range written {
		if node != nodes[index] {
			r.codeJoins = append(r.codeJoins, codeJoin{run: run, child: index, node: nodes[index], joined: node})
		}
	}
}

// codeLinesJoined returns nodes with the code line endings that change the paragraph replaced by
// spaces, or nil if none change. It decides from the last line ending back, using already-decided
// joins to construct each following line. Joined tails are clipped to codeLineReach.
//
// A join can also change the line above a later break. At a paragraph boundary, where no earlier
// code break can absorb that line, joinOnward checks those later breaks against the joined line
// immediately. The caller renders again to check the remaining breaks against the new spelling.
func (r *renderer) codeLinesJoined(nodes []*Node, from int, probe *codeLineProbe) []*Node {
	breaks := r.codeBreaks
	if len(breaks) == 0 {
		return nil
	}
	written := r.b.Bytes()
	prefix := probe.prefix
	joins := make([]bool, len(breaks))
	reads := make([]codeLineRead, len(breaks))
	joined := false
	var line, above, held []byte
	blankNode, blank := -1, false
	for index := len(breaks) - 1; index >= 0; index-- {
		at := breaks[index]
		if at.node != blankNode {
			blankNode, blank = at.node, codeHoldsBlankLine(nodes[at.node].Text)
		}
		if blank {
			reads[index].blank = true
			continue
		}
		// The text after the line ending runs on to the next line ending of code unless a line feed
		// ends its markdown line first, so the scan for one stops there.
		limit := len(written)
		if index+1 < len(breaks) {
			limit = breaks[index+1].at
		}
		stop, runsOn := limit, index+1 < len(breaks)
		if next := bytes.IndexByte(written[at.end():limit], '\n'); next >= 0 {
			stop, runsOn = at.end()+next, false
		}
		last := stop == len(written)
		line = append(line[:0], written[at.end():stop]...)
		switch {
		case runsOn && joins[index+1]:
			following := reads[index+1]
			line = append(append(line, ' '), held[following.from:following.to]...)
			last = following.last
		case runsOn:
			last = false
			if breaks[index+1].width == 2 {
				// Go's reader reads a CRLF's CR as its line's last character.
				line = append(line, '\r')
			}
		}
		var text int
		var afterBreak bool
		above, text, afterBreak = r.codeLineAbove(above[:0], breaks, index, from, prefix)
		joins[index] = probe.changes(above, text, afterBreak, written[at.at+at.width:at.end()], line, last)
		lineFrom := len(held)
		held = clippedTo(held, line, codeLineReach)
		reads[index] = codeLineRead{runsOn: runsOn, last: last, from: lineFrom, to: len(held)}
		if joins[index] && !afterBreak {
			probe.joinOnward(written, breaks, reads, held, joins, index, above, text)
		}
		joined = joined || joins[index]
	}
	if !joined {
		return nil
	}
	return withCodeLinesJoined(nodes, breaks, joins)
}

// codeLineRead records the following line that a probe judged. from:to indexes its clipped bytes
// in codeLinesJoined's held buffer. runsOn means the line reaches the next code break; last means
// no further markdown line follows. blank excludes code values with a blank line.
type codeLineRead struct {
	blank, runsOn, last bool
	from, to            int
}

// joinOnward propagates a boundary-line join forward. Each following break must be judged after
// the joined line, not just the fragment that originally preceded it. Stop at the first break
// kept as a line ending. This resolves all line endings before a line-start span's first backtick
// in one pass: until that backtick reaches its opening line, the span's fence can open a code block.
func (p *codeLineProbe) joinOnward(written []byte, breaks []codeBreak, reads []codeLineRead, held []byte, joins []bool, index int, above []byte, text int) {
	merged := append(p.merged[:0], above...)
	for next := index + 1; next < len(breaks) && reads[next-1].runsOn && !reads[next].blank; next++ {
		before, at := breaks[next-1], breaks[next]
		if before.width == 2 {
			merged = bytes.TrimSuffix(merged, []byte{'\r'})
		}
		merged = append(append(merged, ' '), written[before.end():at.at]...)
		if len(merged) > text+codeLineReach {
			p.clipped = clippedTo(p.clipped[:0], merged, text+codeLineReach)
			merged = append(merged[:0], p.clipped...)
		}
		if at.width == 2 {
			merged = append(merged, '\r')
		}
		if !joins[next] {
			read := reads[next]
			if !p.changes(merged, text, false, written[at.at+at.width:at.end()], held[read.from:read.to], read.last) {
				break
			}
			joins[next] = true
		}
	}
	p.merged = merged
}

// codeLineAbove appends the preceding line, including a CRLF's CR, and returns its text offset and
// whether a code break immediately precedes it (afterBreak). Without that earlier code break, the
// line begins at the paragraph boundary or after an ordinary soft/hard break. The paragraph's first
// line uses the continuation prefix instead of the container openers (paragraphProbeHead), then
// the checkbox a task item writes before the run on that line: the readers read it as the line's
// text, so a code span after it does not open the line.
func (r *renderer) codeLineAbove(dst []byte, breaks []codeBreak, index, from int, prefix string) (line []byte, text int, afterBreak bool) {
	written := r.b.Bytes()
	at := breaks[index].at
	end := at + breaks[index].width - 1
	// The line ending before it is on the same markdown line unless a line feed stands between.
	if index > 0 && bytes.IndexByte(written[breaks[index-1].at:at], '\n') < 0 {
		return append(dst, written[breaks[index-1].at+breaks[index-1].width:end]...), 0, true
	}
	start := markdownLineStart(written, at)
	text = len(prefix)
	afterBreak = index > 0 && breaks[index-1].at+breaks[index-1].width == start
	if afterBreak {
		text = breaks[index-1].form
	}
	if start < from {
		dst = append(dst, prefix...)
		// A checkbox that starts on this line and ends before the run is read on the line.
		if checkbox := r.checkboxEnd - len("[ ] "); start <= checkbox && r.checkboxEnd <= from {
			start = checkbox
		} else {
			start = from
		}
	}
	return append(dst, written[start:end]...), text, afterBreak
}

// clippedTo appends line to dst as a probe reads it after the line ending before it is written as
// a space: whole up to reach bytes (codeLineReach, or past a joined line's text in joinOnward), and
// past them that much of it, then a backtick and an opening brace where the rest holds one, which
// decide whether a fence's line opens one and whether Go's reader refuses a text directive's.
func clippedTo(dst, line []byte, reach int) []byte {
	if len(line) <= reach {
		return append(dst, line...)
	}
	dst = append(dst, line[:reach]...)
	rest := line[reach:]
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
	// merged and clipped hold the line joinOnward runs on.
	merged, clipped []byte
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

// changes reports whether line, emitted behind form after above, changes the paragraph. last
// means no further markdown line follows; afterBreak means a code break immediately precedes
// above, so the caller can still join above to its preceding line (codeLineAbove).
//
// After such a break, an ASCII-letter-led line opens no block or directive, and needs no parse.
// A CRLF pair is read both with its CR (Go) and without it (the browser's block parsing).
// The latter must not apply Go's paragraph-only typed-opener refusal (browserReading).
//
// A line written behind less than the prefix of the lines of the typed block around the
// paragraph, which only a list item, a quote or a footnote definition around that typed block
// makes longer than none, never reads as written in the paragraph: it ends the paragraph, the
// container takes the markers it opens with, or Go's reader reads it as continuing the typed
// block's paragraph from outside the container and refuses it (lazyTypedParagraphAttr). So it
// changes the paragraph whatever it holds, an ASCII letter included, and is not read.
func (p *codeLineProbe) changes(above []byte, text int, afterBreak bool, form, line []byte, last bool) bool {
	if len(form) < p.typedPrefix {
		return true
	}
	if content := bytes.TrimLeft(line, " \t"); afterBreak && len(content) > 0 && isASCIILetter(content[0]) {
		return false
	}
	if p.closesTyped && closesTypedBlock(string(form)+string(line), p.prefix) {
		return true
	}
	if p.readChanges(above, text, afterBreak, form, line, last, goReading) {
		return true
	}
	aboveLF, lineLF := bytes.TrimSuffix(above, []byte{'\r'}), bytes.TrimSuffix(line, []byte{'\r'})
	if len(aboveLF) == len(above) && len(lineLF) == len(line) {
		return false
	}
	return p.readChanges(aboveLF, min(text, len(aboveLF)), afterBreak, form, lineLF, last, browserReading)
}

// readChanges checks one reader's interpretation. If above itself leaves the paragraph and a code
// break precedes it, that earlier break will be joined too. A backslash at above's text offset
// models the paragraph text after that join.
//
// At a paragraph boundary or after an ordinary soft/hard break, no earlier code break can absorb
// above. It must be judged as emitted. In particular, a line-start span's fence of three or more
// backticks opens a code block unless its first line contains a backtick after the fence.
func (p *codeLineProbe) readChanges(above []byte, text int, afterBreak bool, form, line []byte, last bool, reading refusalReading) bool {
	p.body = append(append(append(append(p.body[:0], above...), '\n'), form...), line...)
	if p.continues(p.body, 2, line, last, reading) {
		return false
	}
	if !afterBreak || p.continues(above, 1, above[text:], false, reading) {
		return true
	}
	p.body = append(append(append(p.body[:0], above[:text]...), '\\'), above[text:]...)
	p.body = append(append(append(p.body, '\n'), form...), line...)
	return !p.continues(p.body, 2, line, last, reading)
}

// codeLineFiller is a line read after a probe's line that another line follows, which continues
// any paragraph and changes nothing: goldmark takes the spaces, tabs and CR off the end of a
// paragraph's last line before Go's reader refuses what it holds (paragraphDirectiveReason), so a
// line read last would be read without what the line after it leaves on it.
const codeLineFiller = "x"

// continues reports whether lines, the count of them in body, read after the head as later lines of
// its paragraph, the last of them as line reads, then the filler where last is false: Go's reader,
// which refuses what the browser editor's reader reads otherwise (refuseBlocks, holding reading's
// refusals), reads the same blocks as the head alone, and line as the paragraph's line, the filler
// as the paragraph's last. It takes the spaces and tabs off each end of a paragraph's line, so the
// two are compared without them, and without the CR of a CRLF that ends the line.
func (p *codeLineProbe) continues(body []byte, lines int, line []byte, last bool, reading refusalReading) bool {
	probe := append(append(append(p.source[:0], p.head...), '\n'), body...)
	after := 0
	if !last {
		probe = append(append(probe, '\n'), codeLineFiller...)
		after = 1
	}
	p.source = probe
	root, err := blockReader.parse(probe, false, readBackBudget(), fromStart)
	if err != nil || refuseBlocks(root, probe, fromStart.line, reading) != nil {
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
			children[join.child] = join.joined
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
