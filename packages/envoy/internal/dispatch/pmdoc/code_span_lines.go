package pmdoc

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/util"
)

// A code span's text is written as it is, but for a line ending before a line that changes the
// paragraph, which is written as a space, a CRLF as one space. A reader shows a code span's line
// ending as a space, but the tree keeps the line feed, so a line ending is a space only where a line
// feed would lose the paragraph.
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
// line endings with only spaces and tabs between - is written as it is: the blank line ends the
// paragraph before any reader reads the span.
//
// Joined continuations are kept as bounded stand-ins. They preserve block starts, whole-line
// delimiters, directive and fence characters, line endings and table cell counts even when another
// line is prepended, or, in joinOnward, more of the paragraph runs on after them. A counted
// placeholder holds repeated table columns; each probe materializes only enough columns to
// preserve equality with its other line.
//
// A rendering spends bounded budgets deciding line endings so: one of reads (codeLineReadBudget)
// and one of writings again (codeLineWritingBudget). Past either, each later line ending is a
// space unless the next line begins with an ASCII letter and stands behind the whole prefix of the
// typed block around the paragraph, and a line-start span's fence still has its code's line
// endings before its first backtick written as spaces (codeLinesSafeJoined): a line feed before a
// line that changes nothing can then be a space, as the browser editor's writer writes it before
// such a line, and both readers read the paragraph back whole.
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

// codeLineReach is the length past which a held continuation becomes a bounded stand-in. Reading
// each joined continuation whole would read a run of joined lines again at each line ending.
// Tests raise it to compare the stand-ins with whole-line probes.
var codeLineReach = 256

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
// ending, behind prefix. The run is first written with its code's text as it is, and each line
// ending of its code is then decided against the markdown written (codeLinesJoined). Where one is
// to be a space, the run is written again from the start with those line endings spaces in its
// code's text, so it is read back (inlineWithEscapes) as the text it writes, and the line endings
// left are decided again against that writing, until none is to be a space. The render records
// each code span's text it wrote so (codeJoins), from which writtenTree gives the tree it wrote.
//
// Each nonfinal pass replaces at least one code line ending with a space and introduces none.
// With k line endings there are at most k+1 writings. Each writing after a run's first, with the
// decision pass after it, spends 1+floor(runBytes/Cw) units of the rendering's budget of writings
// (codeLineWritingBudget, codeLineWritingBytes), charged before it is written, and each read its
// units of the budget of reads (codeLineReadBudget). Where either would pass its budget, the
// rendering reads no more lines back: the run's current writing is decided whole by the safe
// rule (codeLinesSafeJoined), its decisions so far included, since a join the safe rule makes
// can change the line above one the probe kept, and the run is written once more and is final.
// Probes read adjacent lines, not the document; joined continuations have bounded stand-ins.
// joinOnward resolves an opening fence's chain of line endings in one pass rather than writing
// the whole run again for each line. A renderer with no budget (codeWork nil) refuses to decide
// any.
func (r *renderer) codeLinesWritten(nodes []*Node, prefix string) {
	if r.codeWork == nil {
		panic("pmdoc: a renderer with no code line budget writes a code span's line endings")
	}
	run := r.codeRuns
	r.codeRuns++
	r.codeWork.runs++
	from := r.b.Len()
	written := nodes
	// The probe reads the containers and prefix alone, which no writing of the run changes.
	probe := r.newCodeLineProbe(prefix)
	for {
		r.inlineWithEscapes(written, prefix, inlineContext{startsLine: true})
		if r.err != nil {
			return
		}
		safe := r.codeWork.spent
		joined := r.codeLinesJoined(written, from, probe)
		if joined != nil && !r.codeWork.spent {
			r.spendCodeLineWriting(r.b.Len() - from)
		}
		if !safe && r.codeWork.spent {
			joined = r.codeLinesJoined(written, from, probe)
		}
		if joined == nil {
			break
		}
		r.b.Truncate(from)
		written = joined
		if r.codeWork.spent {
			r.inlineWithEscapes(written, prefix, inlineContext{startsLine: true})
			if r.err != nil {
				return
			}
			break
		}
	}
	for index, node := range written {
		if node != nodes[index] {
			r.codeJoins = append(r.codeJoins, codeJoin{run: run, child: index, node: nodes[index], joined: node})
		}
	}
}

// codeLinesJoined returns nodes with the code line endings that change the paragraph replaced by
// spaces, or nil if none change. It decides from the last line ending back, using already-decided
// joins to construct each following line. Held stand-ins retain the facts a later probe reads,
// including a counted placeholder for table columns. Only the probe's copy is materialized.
//
// The line after a line ending, run on into the line after it where that line ending is joined, is
// built in tail, right to left: a joined line ending puts its fragment and a space in front of the
// stand-in of the line after it, and the stand-in (codeLineStandIn) is taken again once the line
// passes the reach. A line written behind less than the prefix of the typed block around the
// paragraph changes it whatever it holds (changes), so its line ending is joined unread. Only a line
// ending kept keeps its stand-in in held, since only joinOnward reads one again.
//
// A join can also change the line above a later break. At a paragraph boundary, where no earlier
// code break can absorb that line, joinOnward checks those later breaks against the joined line
// immediately. The caller renders again to check the remaining breaks against the new spelling.
//
// Apart from the budgeted reads, a pass is linear in its run's bytes. Each fragment between code
// breaks is scanned and copied a fixed number of times: tail takes a stand-in of at most the reach
// and a fragment for each line ending, and its stand-in is taken again only once it passes the
// reach, so its bytes are summarized a fixed number of times; held keeps a stand-in of at most the
// reach and a fragment for each line ending kept. Ordinary line feeds partition joinOnward's
// chains: only the first break in such a group can have !afterBreak, and runsOn stops its walk at
// the next ordinary line feed, so boundary joins cannot walk the same chain twice. codeLineAbove
// scans backward only to the preceding line feed; where several code breaks share that line, its
// first branch reads only the preceding fragment.
func (r *renderer) codeLinesJoined(nodes []*Node, from int, probe *codeLineProbe) []*Node {
	breaks := r.codeBreaks
	if len(breaks) == 0 {
		return nil
	}
	if r.codeWork.spent {
		return r.codeLinesSafeJoined(nodes, from, probe)
	}
	written := r.b.Bytes()
	prefix := probe.prefix
	joins := make([]bool, len(breaks))
	reads := make([]codeLineRead, len(breaks))
	joined := false
	var above, held, standin []byte
	var tail codeLineTail
	tailUnits, tailLast := 0, false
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
		units := 0
		switch {
		case runsOn && joins[index+1]:
			tail.prepend(written[at.end():stop])
			units, last = tailUnits, tailLast
		case runsOn:
			last = false
			// Go's reader reads a CRLF's CR as its line's last character.
			tail.set(written[at.end():stop], breaks[index+1].width == 2)
		default:
			tail.set(written[at.end():stop], false)
		}
		line := tail.bytes()
		var text int
		var afterBreak bool
		above, text, afterBreak = r.codeLineAbove(above[:0], breaks, index, from, prefix)
		if at.form < probe.typedPrefix {
			joins[index] = true
		} else {
			probe.position = codeLinePosition{run: r.codeWork.runs - 1, lineBreak: index, offset: at.at}
			probeAbove, probeLine := probe.materialize(above, 0, line, units)
			joins[index] = probe.changes(probeAbove, text, afterBreak, written[at.at+at.width:at.end()], probeLine, last)
			if r.codeWork.spent {
				return nil // The caller discards every answer of this pass and decides it safely.
			}
		}
		if len(line) > codeLineReach {
			standin, units = codeLineStandIn(standin[:0], line, 0, units)
			tail.set(standin, false)
		}
		tailUnits, tailLast = units, last
		reads[index] = codeLineRead{runsOn: runsOn, last: last}
		if !joins[index] {
			lineFrom := len(held)
			held = append(held, tail.bytes()...)
			reads[index].from, reads[index].to, reads[index].units = lineFrom, len(held), units
		}
		if joins[index] && !afterBreak {
			probe.joinOnward(written, breaks, reads, held, joins, index, above, text)
			if r.codeWork.spent {
				return nil
			}
		}
		joined = joined || joins[index]
	}
	if !joined {
		return nil
	}
	return withCodeLinesJoined(nodes, breaks, joins)
}

// codeLineTail is a line built right to left, its bytes buf[start:], so that a fragment is put in
// front of it in the time the fragment takes, and the buffer grows only when its front runs out.
type codeLineTail struct {
	buf   []byte
	start int
}

func (t *codeLineTail) bytes() []byte { return t.buf[t.start:] }

// prepend puts fragment and a space in front of the line.
func (t *codeLineTail) prepend(fragment []byte) {
	if need := len(fragment) + 1; t.start < need {
		size := len(t.buf) - t.start
		grown := make([]byte, max(2*len(t.buf), size+need))
		copy(grown[len(grown)-size:], t.bytes())
		t.buf, t.start = grown, len(grown)-size
	}
	t.start--
	t.buf[t.start] = ' '
	t.start -= len(fragment)
	copy(t.buf[t.start:], fragment)
}

// set makes the line line, and a CR after it where cr says so.
func (t *codeLineTail) set(line []byte, cr bool) {
	size := len(line)
	if cr {
		size++
	}
	if len(t.buf) < size {
		t.buf = make([]byte, max(2*len(t.buf), size))
	}
	t.start = len(t.buf) - size
	copy(t.buf[t.start:], line)
	if cr {
		t.buf[len(t.buf)-1] = '\r'
	}
}

// codeLinesSafeJoined decides the whole run without probes or held continuations. A nonblank
// code value has text before its next code break, or its closing fence before the next span's
// break, so joining onward cannot change that text's first non-space/tab byte. Blank code values
// stay excluded. An opening fence is the only state carried forward: each of its breaks joins
// until a fragment holding a backtick reaches its opening line. Ordinary line feeds reset it.
// Every fragment is scanned once and no joined prefix is copied or re-walked.
func (r *renderer) codeLinesSafeJoined(nodes []*Node, from int, p *codeLineProbe) []*Node {
	written, breaks := r.b.Bytes(), r.codeBreaks
	joins := make([]bool, len(breaks))
	joined, fence := false, false
	blankNode, blank := -1, false
	var above []byte
	for index, at := range breaks {
		if at.node != blankNode {
			blankNode, blank = at.node, codeHoldsBlankLine(nodes[at.node].Text)
		}
		if blank {
			fence = false
			continue
		}
		var text int
		var afterBreak bool
		above, text, afterBreak = r.codeLineAbove(above[:0], breaks, index, from, p.prefix)
		if !afterBreak {
			fence = opensBacktickFence(above[text:])
		}
		limit, runsOn := len(written), index+1 < len(breaks)
		if runsOn {
			limit = breaks[index+1].at
		}
		if next := bytes.IndexByte(written[at.end():limit], '\n'); next >= 0 {
			limit, runsOn = at.end()+next, false
		}
		line := written[at.end():limit]
		content := bytes.TrimLeft(line, " \t")
		joins[index] = at.form < p.typedPrefix || fence || len(content) == 0 || !isASCIILetter(content[0])
		joined = joined || joins[index]
		if !runsOn || fence && bytes.IndexByte(line, '`') >= 0 {
			fence = false
		}
	}
	if !joined {
		return nil
	}
	return withCodeLinesJoined(nodes, breaks, joins)
}

// codeLineRead records the following line that a probe judged. For a line ending kept, from:to
// indexes the line's raw stand-in in codeLinesJoined's held buffer, and units counts the -| pairs at
// its placeholder; a joined line ending keeps none, since no probe reads its line again. runsOn
// means the line reaches the next code break; last means no further markdown line follows. blank
// excludes code values with a blank line.
type codeLineRead struct {
	blank, runsOn, last bool
	from, to            int
	units               int
}

// joinOnward propagates a boundary-line join forward. Each following break must be judged after
// the joined line, not just the fragment that originally preceded it. Stop at the first break
// kept as a line ending. This resolves all line endings before a line-start span's first backtick
// in one pass: until that backtick reaches its opening line, the span's fence can open a code block.
// The merged line has a stand-in of its text after the container prefix, with a column count
// independent of each following line's. Both are materialized together for the probe.
func (p *codeLineProbe) joinOnward(written []byte, breaks []codeBreak, reads []codeLineRead, held []byte, joins []bool, index int, above []byte, text int) {
	merged := append(p.merged[:0], above...)
	units := 0
	for next := index + 1; next < len(breaks) && reads[next-1].runsOn && !reads[next].blank; next++ {
		before, at := breaks[next-1], breaks[next]
		if before.width == 2 {
			merged = bytes.TrimSuffix(merged, []byte{'\r'})
		}
		merged = append(append(merged, ' '), written[before.end():at.at]...)
		if len(merged) > text+codeLineReach {
			var nextUnits int
			p.standin, nextUnits = codeLineStandIn(p.standin[:0], merged, text, units)
			units = nextUnits
			merged = append(merged[:0], p.standin...)
		}
		if at.width == 2 {
			merged = append(merged, '\r')
		}
		if !joins[next] {
			read := reads[next]
			p.position.lineBreak, p.position.offset = next, at.at
			probeAbove, probeLine := p.materialize(merged, units, held[read.from:read.to], read.units)
			changes := p.changes(probeAbove, text, false, written[at.at+at.width:at.end()], probeLine, read.last)
			if p.render.codeWork.spent || !changes {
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

// codeLineStandIn appends a line whose block readings are the same after any prefix. keep bytes
// of container prefix stay verbatim. The content keeps a short opening and summaries of the
// whole-line syntax, significant middle characters and ending. A NUL, refused in documents,
// stands for units copies of -|; it is expanded only in a probe, never in written markdown.
//
// As a table header, the line holds a cell before its first pipe unless it opens with one, and a
// cell after each pipe no odd run of backslashes escapes but for a pipe that ends it
// (headerCells). The stand-in keeps the opening, the count of such pipes and whether one ends the
// line: a cell follows every placeholder unless the line ends with a pipe right after it, and a
// pipe ending the line keeps its escape, which decides it once joinOnward runs the line on.
func codeLineStandIn(dst, line []byte, keep, units int) ([]byte, int) {
	if len(line) <= keep+codeLineReach {
		return append(dst, line...), units
	}
	dst = append(dst, line[:keep]...)
	content := line[keep:]
	indent := 0
	for indent < len(content) && (content[indent] == ' ' || content[indent] == '\t') {
		indent++
	}
	dst = append(dst, content[:min(indent, 4)]...)
	content = content[indent:]
	// The two directive readings trim different whitespace. Keep the first non-ASCII-space
	// rune and any JavaScript line terminator that prevents a typed opening from matching.
	spaceEnd, first, separator := 0, rune(0), false
	for spaceEnd < len(content) {
		char, width := utf8.DecodeRune(content[spaceEnd:])
		// A final CR stays the line's last byte (changes reads a CRLF both ways).
		if char == '\r' || !jsWhitespace(char) {
			break
		}
		if first == 0 {
			first = char
		}
		separator = separator || char == '\u2028' || char == '\u2029'
		spaceEnd += width
	}
	if first != 0 {
		dst = utf8.AppendRune(dst, first)
		if separator && first != '\u2028' && first != '\u2029' {
			dst = utf8.AppendRune(dst, '\u2028')
		}
		content = content[spaceEnd:]
	}
	syntax := true
	for _, char := range content {
		switch char {
		case ' ', '\t', '\r', '-', '=', '*', '_', ':', '|', 0:
		default:
			syntax = false
		}
		if !syntax {
			break
		}
	}
	if syntax {
		window := codeLineWindow(content)
		dst = append(dst, content[:window]...)
		return codeLineSyntaxTail(dst, content[window:], units)
	}

	// Canonicalize openings whose deciding character can be arbitrarily far from the start.
	// Facts consumed here also belong to the middle summary when this line becomes a header.
	var consumed []byte
	switch {
	case len(content) >= 3 && (content[0] == '`' || content[0] == '~'):
		run := 1
		for run < len(content) && content[run] == content[0] {
			run++
		}
		if run >= 3 {
			dst = append(dst, content[:3]...)
			content = content[run:]
		}
	case content[0] == '#':
		run := 1
		for run < len(content) && content[run] == '#' {
			run++
		}
		dst = append(dst, content[:min(run, 7)]...)
		content = content[run:]
	case bytes.HasPrefix(content, []byte("[^")):
		closure := util.FindClosure(content[2:], '[', ']', false, false) //nolint:staticcheck
		if closure >= 0 {
			label := content[2 : 2+closure]
			dst = append(dst, '[', '^')
			if util.IsBlank(label) {
				dst = append(dst, ' ')
			} else {
				dst = append(dst, 'a')
			}
			dst = append(dst, ']')
			consumed = label
			content = content[3+closure:]
		} else {
			dst = append(dst, '[', '^', '(')
			content = content[2:]
		}
	case bytes.HasPrefix(content, []byte(":::")):
		run := 3
		for run < len(content) && directiveNameByte(content[run]) {
			run++
		}
		if run > 3 {
			dst = append(dst, ":::x"...)
			content = content[run:]
		}
	}
	end := len(content)
	cr := end > 0 && content[end-1] == '\r'
	if cr {
		end--
	}
	suffix := byte(0)
	trimmed := bytes.TrimRight(content[:end], " \t\r")
	if len(trimmed) > 0 && trimmed[len(trimmed)-1] == '|' {
		suffix = '|'
		end = len(trimmed) - 1
	} else if end > 0 && content[end-1] == '}' {
		suffix = '}'
		end--
	}
	window := codeLineWindow(content[:end])
	dst = append(dst, content[:window]...)
	middle := content[window:end]
	dst = append(dst, 'x')
	// An earlier fragment can supply [^, making this middle part of its label. FindClosure
	// stops at the first unescaped bracket; a closing bracket opens a definition only with
	// a colon immediately after it. Keep that decision even when it falls past the window.
	for at := 0; at < len(middle); at++ {
		char := middle[at]
		if char == '\\' && at+1 < len(middle) && util.IsPunct(middle[at+1]) {
			at++
			continue
		}
		if char == '[' || char == ']' {
			dst = append(dst, char)
			if char == ']' && at+1 < len(middle) && middle[at+1] == ':' {
				dst = append(dst, ':')
			}
			break
		}
	}
	for _, char := range []byte{'`', '{'} {
		if bytes.IndexByte(consumed, char) >= 0 || bytes.IndexByte(middle, char) >= 0 {
			dst = append(dst, char)
		}
	}
	if bytes.ContainsAny(consumed, "\u2028\u2029") || bytes.ContainsAny(middle, "\u2028\u2029") {
		dst = utf8.AppendRune(dst, '\u2028')
	}
	units += codeLinePipes(consumed) + codeLinePipes(middle)
	if units > 0 {
		dst = append(dst, 0)
		// A held stand-in's placeholder ends this line where nothing but spaces follows it, and
		// its last pipe ends the line, as the line's own does.
		if len(trimmed) == 0 || trimmed[len(trimmed)-1] != 0 {
			dst = append(dst, '-')
		}
	}
	if suffix == '|' && escapedByBackslashes(trimmed, len(trimmed)-1) {
		dst = append(dst, '\\')
	}
	if suffix != 0 {
		dst = append(dst, suffix)
	}
	if cr {
		dst = append(dst, '\r')
	}
	return dst, units
}

// codeLineWindow keeps at most 64 bytes, ending at a rune boundary and before any placeholder.
func codeLineWindow(line []byte) int {
	end := min(len(line), 64)
	if at := bytes.IndexByte(line[:end], 0); at >= 0 {
		end = at
	}
	for end > 0 && end < len(line) && !utf8.RuneStart(line[end]) {
		end--
	}
	// Keep an escape with its punctuation, and a footnote's closing bracket with its colon.
	if end > 0 && end < len(line) && (line[end-1] == '\\' || line[end-1] == ']' && line[end] == ':') {
		end--
		for end > 0 && line[end-1] == '\\' {
			end--
		}
	}
	return end
}

// codeLineTokens compresses runs while retaining their order and the first three marks of
// each. More than five runs cannot be a table column's optional space, colon, dash, colon, space.
func codeLineTokens(line []byte) (out [15]byte, size, tokens int, only byte) {
	for at := 0; at < len(line); {
		char := line[at]
		space := char == ' ' || char == '\t'
		end := at + 1
		for end < len(line) && (line[end] == char || space && (line[end] == ' ' || line[end] == '\t')) {
			end++
		}
		tokens++
		count := min(end-at, 3)
		if space {
			char, count = ' ', 1
		} else if only == 0 {
			only = char
		} else if only != char {
			only = 255
		}
		if tokens <= 5 {
			for range count {
				out[size] = char
				size++
			}
		}
		at = end
	}
	return
}

// codeLineSyntaxTail retains thematic/setext endings and table-column validity after any
// prefix. Invalid delimiter rows still retain their pipe count for use as a later header.
func codeLineSyntaxTail(dst, tail []byte, units int) ([]byte, int) {
	cr := len(tail) > 0 && tail[len(tail)-1] == '\r'
	if cr {
		tail = tail[:len(tail)-1]
	}
	first, last := -1, -1
	pipes := 0
	invalid := false
	for at, char := range tail {
		switch char {
		case '|', 0:
			if first < 0 {
				first = at
			}
			last = at
			if char == '|' {
				pipes++
			} else {
				pipes += units
			}
		case '=', '*', '_':
			invalid = true
		}
	}
	if first < 0 {
		compressed, size, tokens, only := codeLineTokens(tail)
		switch {
		case tokens <= 5:
			dst = append(dst, compressed[:size]...)
		case only != 255 && only != 0:
			dst = append(dst, only, ' ', only, ' ', only)
		default:
			dst = append(dst, '=', '-')
		}
		units = 0
	} else {
		// A placeholder expands to -|, so its first dash belongs to the first piece.
		left := tail[:first]
		leftTokens, leftSize, leftRuns, _ := codeLineTokens(left)
		if tail[first] == 0 && leftRuns <= 5 {
			var firstPiece [16]byte
			copy(firstPiece[:], leftTokens[:leftSize])
			firstPiece[leftSize] = '-'
			leftTokens, leftSize, leftRuns, _ = codeLineTokens(firstPiece[:leftSize+1])
		}
		rightTokens, rightSize, rightRuns, _ := codeLineTokens(tail[last+1:])
		invalid = invalid || leftRuns > 5 || rightRuns > 5
		for start := first + 1; start <= last; {
			end := start
			for end < last && tail[end] != '|' && tail[end] != 0 {
				end++
			}
			// A placeholder starts with a dash and ends with a pipe. Its additional
			// units are valid middle columns without any scan or materialization.
			var column [16]byte
			compressed, size, runs, _ := codeLineTokens(tail[start:end])
			copy(column[:], compressed[:size])
			if tail[end] == 0 {
				column[size] = '-'
				size++
			}
			col := bytes.Trim(column[:size], " \t\r")
			col = bytes.TrimPrefix(col, []byte{':'})
			col = bytes.TrimSuffix(col, []byte{':'})
			if runs > 5 || len(col) == 0 || bytes.Count(col, []byte{'-'}) != len(col) {
				invalid = true
			}
			start = end + 1
		}
		if invalid {
			// `=` makes the line no delimiter row. As a header it keeps its pipes, and a cell after
			// the last of them where the line has one.
			dst = append(dst, '=', '|')
			units = pipes - 1
			if units > 0 {
				dst = append(dst, 0)
			}
			if !util.IsBlank(tail[last+1:]) {
				dst = append(dst, '=')
			}
		} else {
			dst = append(dst, leftTokens[:leftSize]...)
			dst = append(dst, '|')
			units = pipes - 1
			if units > 0 {
				dst = append(dst, 0)
			}
			dst = append(dst, rightTokens[:rightSize]...)
		}
	}
	if cr {
		dst = append(dst, '\r')
	}
	return dst, units
}

// codeLinePipes counts the pipes outside a placeholder that a table header ends a cell at: each
// `|` that no odd run of backslashes escapes (headerCells).
func codeLinePipes(line []byte) int {
	count := 0
	for at, char := range line {
		if char == '|' && !escapedByBackslashes(line, at) {
			count++
		}
	}
	return count
}

// materialize replaces counted placeholders for one probe. Removing equal counts from both
// sides, then capping a surplus at three, preserves equal and unequal table widths without
// expanding a joined continuation's accumulated columns at every line ending.
func (p *codeLineProbe) materialize(above []byte, aboveUnits int, line []byte, lineUnits int) ([]byte, []byte) {
	if aboveUnits == 0 && lineUnits == 0 {
		return above, line
	}
	aboveAt, lineAt := bytes.IndexByte(above, 0), bytes.IndexByte(line, 0)
	common := max(0, min(aboveUnits, lineUnits)-2)
	aboveUnits -= common
	lineUnits -= common
	abovePipes, linePipes := codeLinePipes(above)+aboveUnits, codeLinePipes(line)+lineUnits
	if abovePipes > linePipes+3 {
		aboveUnits -= min(aboveUnits, abovePipes-linePipes-3)
	} else if linePipes > abovePipes+3 {
		lineUnits -= min(lineUnits, linePipes-abovePipes-3)
	}
	if aboveAt >= 0 {
		p.probeAbove = codeLineMaterialized(p.probeAbove[:0], above, aboveAt, aboveUnits)
		above = p.probeAbove
	}
	if lineAt >= 0 {
		p.probeLine = codeLineMaterialized(p.probeLine[:0], line, lineAt, lineUnits)
		line = p.probeLine
	}
	return above, line
}

func codeLineMaterialized(dst, line []byte, at, units int) []byte {
	dst = append(dst, line[:at]...)
	for range units {
		dst = append(dst, '-', '|')
	}
	return append(dst, line[at+1:]...)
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
	// paragraph, which the head opens nothing for (closesTypedAt).
	closesTyped  bool
	body, source []byte
	// merged and standin hold joinOnward's raw line. Probe buffers hold materialized copies.
	merged, standin, probeAbove, probeLine []byte
	// render is the rendering whose reads the probe spends (codeLineReadBudget). kinds is read
	// with the probe's first read, so a run past the budget reads not even the head.
	render    *renderer
	kindsRead bool
	position  codeLinePosition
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
		prefix:      prefix,
		typedPrefix: typedPrefix,
		closesTyped: r.closesTypedAt(prefix),
		render:      r,
	}
}

// codeLineReadBudget bounds the work spent reading code span lines back in one render. Each
// parse, including the paragraph head and both CRLF readings, costs 1+floor(sourceBytes/C) units,
// with C=codeLineReadBytes. Long lines therefore spend more of the budget than short ones. Past
// the limit the safe rule replaces the probe; no clock or cache moves that boundary.
//
// Calibration in a 2-CPU gVisor pod at GOMAXPROCS=2 recorded 1,525,847 reads over the generated
// procedures and long-line documents, then repeated 627 distinct slow inputs 2,000 times each.
// With C=1 the largest mean per unit was 2.67486375 us, for a three-byte list head taking
// 10.699455 us per read. floor(0.5 s / 2.67486375 us) is 186,925. These are finite calibration
// figures, not a timing bound for every input or machine.
var codeLineReadBudget = 186_925

// codeLineReadBytes is C in the read budget's 1+floor(bytes/C) units. C=1 directly bounds both
// calls and parsed bytes: total units equal reads+bytes, so even one very long line cannot hide
// arbitrarily much parsing behind a single charged read.
const codeLineReadBytes = 1

// codeLineWritingBudget bounds the writings of runs again across the render, with the decision
// pass after each, in units: each costs 1+floor(runBytes/Cw), with Cw=codeLineWritingBytes and
// runBytes the bytes of the run's writing before it. Reads are charged separately. The final safe
// writing is outside this count and happens at most once for each run.
//
// Calibration in a 2-CPU gVisor pod at GOMAXPROCS=2 timed each writing of a run with the decision
// pass after it, less the time inside Go's reader there, which the read budget counts: 529,652
// passes of the generated procedures and of the long-line spans once, then the slowest of them and
// a seeded sample of 2,000 more inputs again, 2,000 times for each short run and 3 and 10 times
// for each 1 MiB span. With Cw=1024 the largest mean per unit was 48.231 us, for a 1,048,094-byte
// run of `- ` lines of 1 KB with CRLF in a footnote, 49.4 ms in 1,024 units; the largest for a
// short run was 26.236 us in one unit. floor(0.25 s / 48.231 us) is 5,183. These are finite
// calibration figures, not a timing bound for every input or machine.
var codeLineWritingBudget = 5_183

// codeLineWritingBytes is Cw in the writing budget's 1+floor(runBytes/Cw) units: a short run's
// writing and decision pass cost about what 1 KB of a long run's do.
const codeLineWritingBytes = 1024

// codeLinePosition locates a decision in the render. run counts runs across both writings of a
// browser-only empty code block and all bodies of an exchange; lineBreak is -1 for a whole run.
type codeLinePosition struct {
	run, lineBreak, offset int
}

type codeLineLimit struct {
	kind string
	at   codeLinePosition
}

// codeLineWork records all reads and rewritings of this render, and the first operation that
// would exceed a limit. All runs share it; a stopped rendering makes no further probe reads.
type codeLineWork struct {
	readUnits, reads, bytes, writingUnits, writings, runs int
	spent                                                 bool
	limit                                                 codeLineLimit
}

// spendCodeLineWork charges before work. A failed charge changes no count, records where it
// stopped, and warns once; every later decision in this render uses the safe rule.
func (r *renderer) spendCodeLineWork(spent *int, units, budget int, what string, at codeLinePosition) bool {
	work := r.codeWork
	if !work.spent && units <= budget-*spent {
		*spent += units
		return true
	}
	if !work.spent {
		work.spent = true
		work.limit = codeLineLimit{kind: what, at: at}
		slog.Warn("pmdoc: code span decision budget reached; using the safe line-ending rule",
			"bound", what, "read_units", work.readUnits, "read_budget", codeLineReadBudget,
			"reads", work.reads, "bytes", work.bytes, "writing_units", work.writingUnits,
			"writings", work.writings, "writing_budget", codeLineWritingBudget,
			"run", at.run, "break", at.lineBreak, "offset", at.offset)
	}
	return false
}

// spendCodeLineWriting spends the units of a writing again of a run whose writing before it holds
// runBytes bytes, with the decision pass after it, before it is written.
func (r *renderer) spendCodeLineWriting(runBytes int) {
	at := codeLinePosition{run: r.codeWork.runs - 1, lineBreak: -1, offset: r.b.Len() - runBytes}
	if r.spendCodeLineWork(&r.codeWork.writingUnits, 1+runBytes/codeLineWritingBytes, codeLineWritingBudget, "writings", at) {
		r.codeWork.writings++
	}
}

// read spends the units of a read of source bytes, or reports false once too few are left.
func (p *codeLineProbe) read(source int) bool {
	if !p.render.spendCodeLineWork(&p.render.codeWork.readUnits, 1+source/codeLineReadBytes, codeLineReadBudget, "reads", p.position) {
		return false
	}
	p.render.codeWork.reads++
	p.render.codeWork.bytes += source
	return true
}

// opensBacktickFence reports whether line opens a fenced code block of backticks: at most three
// spaces, three backticks or more, and no backtick after them, which an info string may not hold.
func opensBacktickFence(line []byte) bool {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	run := indent
	for run < len(line) && line[run] == '`' {
		run++
	}
	return indent <= 3 && run-indent >= 3 && bytes.IndexByte(line[run:], '`') < 0
}

// paragraphProbeHead is the head of the containers the paragraph being written stands in
// (containerProbeHead), each wider item opened with a number, so that its marker is as wide as
// its columns, and each footnote definition as `[^code]: `.
func (r *renderer) paragraphProbeHead() []byte {
	return r.containerProbeHead("[^code]: ", true)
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
//
// Once the rendering's read budget is spent it reads nothing and answers false: its caller
// discards the whole pass and decides the run by the safe rule (codeLinesSafeJoined).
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
	if p.render.codeWork.spent {
		return false
	}
	changes := p.readChanges(above, text, afterBreak, form, line, last, goReading)
	if aboveLF, lineLF := bytes.TrimSuffix(above, []byte{'\r'}), bytes.TrimSuffix(line, []byte{'\r'}); !changes && (len(aboveLF) < len(above) || len(lineLF) < len(line)) {
		changes = p.readChanges(aboveLF, min(text, len(aboveLF)), afterBreak, form, lineLF, last, browserReading)
	}
	if p.render.codeWork.spent {
		return false
	}
	return changes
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
	if !p.kindsRead {
		if !p.read(len(p.head)) {
			return false
		}
		p.kinds, p.kindsRead = probeBlockKinds(p.head), true
	}
	size := len(p.head) + 1 + len(body)
	if !last {
		size += 1 + len(codeLineFiller)
	}
	if !p.read(size) {
		return false
	}
	probe := append(append(append(p.source[:0], p.head...), '\n'), body...)
	after := 0
	if !last {
		probe = append(append(probe, '\n'), codeLineFiller...)
		after = 1
	}
	p.source = probe
	paragraph := probeParagraphLines(probe, p.kinds, reading)
	if paragraph == nil || paragraph.Len() < lines+1+after {
		return false
	}
	total := paragraph.Len()
	if after > 0 {
		filler := paragraph.At(total - 1)
		if !bytes.Equal(bytes.Trim(filler.Value(probe), " \t\r\n"), []byte(codeLineFiller)) {
			return false
		}
	}
	segment := paragraph.At(total - 1 - after)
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
