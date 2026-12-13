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
// the line holds it. Where the line above leaves the paragraph itself after a line ending of code,
// the line is read after the real line before that one too: as the third line after the two where
// they continue the paragraph together, and otherwise under the two run into one line, as the line
// ending between them then has to be a space.
//
// A line ending is decided once the run holding it is written, against the markdown written
// (codeLinesWritten), so the line above it holds the escapes and the markers written there and the
// line after it the closing fence and the text after the span. The run's line endings are decided
// from the last back, and the run is written again until none is to be a space; each one then
// written as a space is tried as it is again, in a writing of the whole run, and stays a line
// ending where that writing has none to be a space. So each space the run keeps is one its final
// bytes need: written as the line ending it was, it leaves a line ending of the run changing the
// paragraph. Text holding a blank line - two line endings with only spaces and tabs between - is
// written as it is: the blank line ends the paragraph before any reader reads the span.
//
// Joined continuations are kept as bounded stand-ins. They preserve block starts, whole-line
// delimiters, directive and fence characters, line endings and table cell counts even when another
// line is prepended, or, in joinOnward, more of the paragraph runs on after them. A counted
// placeholder holds repeated table columns; each probe materializes only enough columns to
// preserve equality with its other line.
//
// A rendering spends bounded budgets deciding line endings so: one of reads (codeLineReadBudget)
// and one of writings again (codeLineWritingBudget), which a try of a line ending as it is again
// spends as well. Past either, each later line ending is a space unless the next line begins with
// an ASCII letter and stands behind the whole prefix of the typed block around the paragraph, and
// a line-start span's fence still has its code's line endings before its first backtick written as
// spaces (codeLinesSafeJoined): a line feed before a line that changes nothing can then be a
// space, as the browser editor's writer writes it before such a line, and both readers read the
// paragraph back whole.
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

// holdsCodeLineEnding reports whether nodes hold a code span whose text holds a line ending.
func holdsCodeLineEnding(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "text" && HasMark(node, "inlineCode") && strings.ContainsAny(node.Text, "\r\n") {
			return true
		}
	}
	return false
}

// docHoldsCodeLineEnding reports whether a node of doc holds, among its children, a code span
// whose text holds a line ending (holdsCodeLineEnding).
func docHoldsCodeLineEnding(doc *Node) bool {
	held := false
	Walk(doc, func(node *Node) bool {
		held = holdsCodeLineEnding(node.Children)
		return !held
	})
	return held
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

// codeLinesWritten writes nodes, a paragraph's or a setext heading's children holding a code line
// ending, behind prefix, each writing of them in context. The caller (textblockInline) made the
// first writing starting at from with each code span's text as it is, and r.codeBreaks holds its
// line endings. Each line ending of its code is then decided against the markdown written
// (codeLinesJoined). Where one is to be a space, the run is written again from the start with
// those line endings spaces in its code's text, in the spellings its first writing kept for its
// text (writeAsFirst), and the line endings left are decided again against that writing, until
// none is to be a space (decide). A line ending is decided from the line after it, run on through
// the line endings after it that are spaces, and the line above it as the writing holds it, so a
// space decided later can leave one decided earlier needless: the line under that one changed the
// paragraph only until the later space ran it on. So each line ending written as a space is then
// tried as it is again, from the first, in a writing of the whole run that changes nothing else,
// and is kept so where no line ending of that writing is to be a space; the tries start again from
// the first while one is kept (restore). Every writing is built from nodes and the line endings of
// the run's first writing, so a code span all of whose line endings are written as they are is
// written as given. The render records each code span's text it wrote otherwise (codeJoins), from
// which writtenTree gives the tree it wrote.
//
// Each pass of decide replaces at least one code line ending with a space and introduces none, and
// each try restore keeps takes one back, so with k line endings, j of them spaces once decide
// ends, there are at most k+1 writings before restore and j(j+1)/2 tries in it. Each writing after
// a run's first, a try among them, with the decision pass after it, spends 1+floor(runBytes/Cw)
// units of the rendering's budget of writings (codeLineWritingBudget, codeLineWritingBytes),
// charged before it is written, and each read its units of the budget of reads
// (codeLineReadBudget). Where either would pass its budget, the rendering reads no more lines
// back: the run's current writing - in restore the last writing it kept, its bytes put back as
// they were - is decided whole by the safe rule (codeLinesSafeJoined), its decisions so far
// included, since a join the safe rule makes can change the line above one the probe kept, and
// the run is written once more and is final. restore runs only where decide ended within both
// budgets. Probes read adjacent lines, not the document; joined continuations have bounded
// stand-ins. joinOnward resolves an opening fence's chain of line endings in one pass rather than
// writing the whole run again for each line. A renderer with no budget (codeWork nil) refuses to
// decide any.
func (r *renderer) codeLinesWritten(nodes []*Node, prefix string, context inlineContext, from int) {
	if r.codeWork == nil {
		panic("pmdoc: a renderer with no code line budget writes a code span's line endings")
	}
	number := r.codeRuns
	r.codeRuns++
	r.codeWork.runs++
	// The probe reads the containers and prefix alone, which no writing of the run changes.
	run := &codeLineRun{r: r, nodes: nodes, written: nodes, prefix: prefix, context: context, from: from, probe: r.newCodeLineProbe(prefix), first: r.runWriting}
	run.breaks = slices.Clone(r.codeBreaks)
	run.joined = make([]bool, len(run.breaks))
	if !run.decide() {
		return
	}
	if !r.codeWork.spent && !run.restore() {
		return
	}
	for index, node := range run.written {
		if node != nodes[index] {
			r.codeJoins = append(r.codeJoins, codeJoin{run: number, child: index, node: nodes[index], joined: node})
		}
	}
}

// codeLineRun is a run codeLinesWritten writes: its nodes as given, its prefix and the context
// each writing of it is in, where its writing starts in the markdown (from), the probe its line
// endings are judged with, each code line ending its first writing wrote (breaks), which of those
// its writing now writes as spaces (joined), the nodes that writing wrote (written), and how
// inlineWithEscapes wrote the run first (first). The writing writes the others as line endings,
// in order, as r.codeBreaks records them.
type codeLineRun struct {
	r       *renderer
	nodes   []*Node
	written []*Node
	prefix  string
	context inlineContext
	from    int
	probe   *codeLineProbe
	breaks  []codeBreak
	joined  []bool
	first   runWriting
}

// decide writes the run again with each line ending codeLinesJoined finds changing the paragraph
// as a space, until it finds none, or, once a budget is spent, writes the run once more as the
// safe rule decides it. It reports false where a writing fails (r.err).
func (run *codeLineRun) decide() bool {
	r := run.r
	for !r.codeWork.spent {
		joins := r.codeLinesJoined(run.written, run.from, run.probe)
		if r.codeWork.spent {
			break
		}
		if joins == nil {
			return true
		}
		r.spendCodeLineWriting(r.b.Len() - run.from)
		if r.codeWork.spent {
			break
		}
		run.join(joins)
		if !run.write() {
			return false
		}
	}
	return run.safe()
}

// restore tries each line ending the run writes as a space as it is again, from the first, each
// try a writing of the whole run charged as decide charges one, and keeps a try where no line
// ending of its writing changes the paragraph (codeLinesJoined finds none) within the budgets. A
// try it does not keep has its bytes and line endings replaced by the writing kept before it, which
// is not written again. The tries start again from the first after any is kept, and end after a
// round that keeps none. Once a budget is spent, the writing kept is decided by the safe rule
// (safe). It reports false where a writing fails (r.err).
func (run *codeLineRun) restore() bool {
	r := run.r
	var kept []byte
	var keptBreaks []codeBreak
	for again := true; again; {
		again = false
		for index, joined := range run.joined {
			if !joined {
				continue
			}
			r.spendCodeLineWriting(r.b.Len() - run.from)
			if r.codeWork.spent {
				return run.safe()
			}
			kept = append(kept[:0], r.b.Bytes()[run.from:]...)
			keptBreaks = append(keptBreaks[:0], r.codeBreaks...)
			keptNodes := run.written
			run.joined[index] = false
			if !run.write() {
				return false
			}
			if r.codeLinesJoined(run.written, run.from, run.probe) == nil && !r.codeWork.spent {
				again = true
				continue
			}
			run.joined[index] = true
			run.written = keptNodes
			r.b.Truncate(run.from)
			r.b.Write(kept)
			r.codeBreaks = append(r.codeBreaks[:0], keptBreaks...)
			if r.codeWork.spent {
				return run.safe()
			}
		}
	}
	return true
}

// safe decides the run's writing by the safe rule (codeLinesSafeJoined), once a budget is spent,
// and writes the run once more where that rule writes a line ending of it as a space. It reports
// false where that writing fails (r.err).
func (run *codeLineRun) safe() bool {
	joins := run.r.codeLinesSafeJoined(run.written, run.from, run.probe)
	if joins == nil {
		return true
	}
	run.join(joins)
	return run.write()
}

// join marks as a space each line ending joins says is to be one: joins holds a decision for each
// line ending the run's writing writes as one, in order, which are the breaks joined does not mark.
func (run *codeLineRun) join(joins []bool) {
	next := 0
	for index, joined := range run.joined {
		if !joined {
			run.joined[index] = joins[next]
			next++
		}
	}
}

// write writes the run again from its start, with the line endings joined marks written as spaces
// (withCodeLinesJoined), from its nodes as given, in the spellings its first writing kept
// (writeAsFirst). It reports false where the writing fails (r.err).
func (run *codeLineRun) write() bool {
	r := run.r
	run.written = withCodeLinesJoined(run.nodes, run.breaks, run.joined)
	r.b.Truncate(run.from)
	run.writeAsFirst()
	if r.err == nil && rewriteAsFirstCheck != nil {
		run.checkAsFirst()
	}
	if r.err != nil {
		return false
	}
	kept := 0
	for _, joined := range run.joined {
		if !joined {
			kept++
		}
	}
	if len(r.codeBreaks) != kept {
		panic("pmdoc: a writing of a run wrote other code line endings than it keeps")
	}
	return true
}

// writeAsFirst writes the run's current nodes in the spellings its first writing kept (first),
// with no search (writeKept). A writing again changes only code text: each line ending it joins
// becomes a space, which the code's fence and padding count as they count a line ending, which the
// readers read inside the span, and beside which the run writes no delimiter run, address or `<`
// of its text. So the run's needs (runNeeds) and the cuts of its segments stay the first writing's,
// and each writing inlineWithEscapes' search makes of the nodes reads back as the same writing of
// the first nodes did, so the search would keep the same spellings, with two exceptions:
//   - A reader takes a container's prefix off a later code line that begins with it, which a join
//     removes. inlineWithEscapes searched the first writing with every such line ending joined,
//     and a writing that keeps one is never kept, since that line reads otherwise
//     (codeLinesReadShort).
//   - A CRLF joined to one space shortens the run, which can move the boundary of a group of its
//     segments (segmentGroups). There the writing keeps the spellings the first writing's groups
//     read back in, as a search again would not, but spends no read: a search's reads are not
//     counted in the budgets, so a writing again that searched could cost the render far more
//     than main's writing.
func (run *codeLineRun) writeAsFirst() {
	run.r.writeKept(run.written, run.prefix, run.context, run.first)
}

// rewriteAsFirstCheck, where a test sets it, is given each writing writeAsFirst makes, the writing
// inlineWithEscapes' whole search makes of the same nodes, the prefix the run's later lines stand
// behind, whether the search groups their segments as it grouped the first writing's, and whether
// the writing keeps a line ending whose next line reads short (codeLinesReadShort). The two
// writings must be equal where the groups are kept and no line reads short.
var rewriteAsFirstCheck func(asFirst, searched, prefix string, groupsKept, readShort bool)

// checkAsFirst gives rewriteAsFirstCheck the run's writing and the search's, and leaves the run's
// writing as it was.
func (run *codeLineRun) checkAsFirst() {
	r := run.r
	written, breaks := string(r.b.Bytes()[run.from:]), slices.Clone(r.codeBreaks)
	groupsKept := run.first.groups == nil || slices.Equal(segmentGroups(run.written, runCutsOf(run.written)), run.first.groups)
	readShort := codeLinesReadShort(r.b.Bytes(), breaks, run.prefix) != nil
	r.b.Truncate(run.from)
	r.inlineWithEscapes(run.written, run.prefix, run.context)
	searched := string(r.b.Bytes()[run.from:])
	r.b.Truncate(run.from)
	r.b.WriteString(written)
	r.codeBreaks = append(r.codeBreaks[:0], breaks...)
	rewriteAsFirstCheck(written, searched, run.prefix, groupsKept, readShort)
}

// codeLinesReadShort reports, for each code line ending a writing wrote (breaks, in written),
// whether a reader of the run's lines takes code text off the line after it: more than the prefix
// Go wrote there (codeBreak.form), as from a quote's code line that begins with `>`, which Go
// writes with no prefix. It is nil where it takes none off any.
func codeLinesReadShort(written []byte, breaks []codeBreak, prefix string) []bool {
	if prefix == "" {
		return nil
	}
	var short []bool
	for index, b := range breaks {
		if linePrefixAt(written, b.at+b.width, prefix) > b.form {
			if short == nil {
				short = make([]bool, len(breaks))
			}
			short[index] = true
		}
	}
	return short
}

// codeLinesJoined reports, for each code line ending the run's current writing writes as one
// (codeBreaks), in order, whether it changes the paragraph and is to be a space, or nil if none
// does. It decides from the last line ending back, using already-decided joins to construct each
// following line. Held stand-ins retain the facts a later probe reads, including a counted
// placeholder for table columns. Only the probe's copy is materialized.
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
// scans backward only to the preceding line feed.
func (r *renderer) codeLinesJoined(nodes []*Node, from int, probe *codeLineProbe) []bool {
	breaks := r.codeBreaks
	if len(breaks) == 0 {
		return nil
	}
	written := r.b.Bytes()
	prefix := probe.prefix
	probe.breaks, probe.from = breaks, from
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
			probe.index, probe.rawLine, probe.lineUnits = index, line, units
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
	return joins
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

// codeLinesSafeJoined decides the whole run without probes or held continuations, and reports its
// line endings as codeLinesJoined does. A nonblank code value has text before its next code break,
// or its closing fence before the next span's break, so joining onward cannot change that text's
// first non-space/tab byte. Blank code values stay excluded. An opening fence is the only state
// carried forward: each of its breaks joins until a fragment holding a backtick reaches its opening
// line. Ordinary line feeds reset it. Every fragment is scanned once and no joined prefix is copied
// or re-walked.
func (r *renderer) codeLinesSafeJoined(nodes []*Node, from int, p *codeLineProbe) []bool {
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
	return joins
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
	// breaks, index and from place the line ending codeLinesJoined has the probe judge in the
	// writing it reads, and rawLine is the line after it as tail holds it, before materialize
	// expands its lineUnits copies of -|: readChanges reads the line before above as it is written
	// (codeLineAbove) and that line under it.
	breaks    []codeBreak
	index     int
	from      int
	rawLine   []byte
	lineUnits int
	// prev, joined and probeUnder are readChanges's buffers.
	prev, joined, probeUnder []byte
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
// A line that a CRLF ends is read both with its CR, as Go's reader reads the stored bytes, and
// without it, as Go's write path (LineFeeds) and the browser editor's strict reader read them,
// each time with Go's refusals (refuseBlocks). A refusal that the CR ending the line defeats, as it
// defeats that of a typed block's opening, is made only in the reading without it.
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
	changes := p.readChanges(above, text, afterBreak, form, line, last, false)
	if aboveLF, lineLF := bytes.TrimSuffix(above, []byte{'\r'}), bytes.TrimSuffix(line, []byte{'\r'}); !changes && (len(aboveLF) < len(above) || len(lineLF) < len(line)) {
		changes = p.readChanges(aboveLF, min(text, len(aboveLF)), afterBreak, form, lineLF, last, true)
	}
	if p.render.codeWork.spent {
		return false
	}
	return changes
}

// readChanges reads line with each CR as it is written, or where lineFeeds is true without the CR
// of a CRLF that ends a line (changes). If above itself leaves the paragraph and a code
// break precedes it, that break is judged too, from the line before above as it is written
// (codeLineAbove), cells and all. Where that line and above continue the paragraph together, line
// is read as the third line after them. Where they do not, the break before above is to be a space,
// which codeLinesJoined decides next, so line is read under the line that space writes: the line
// before above, a space and above's text, with line's placeholder expanded for that line
// (materializeUnder).
//
// At a paragraph boundary or after an ordinary soft/hard break, no earlier code break can absorb
// above. It must be judged as emitted. In particular, a line-start span's fence of three or more
// backticks opens a code block unless its first line contains a backtick after the fence.
func (p *codeLineProbe) readChanges(above []byte, text int, afterBreak bool, form, line []byte, last, lineFeeds bool) bool {
	p.body = append(append(append(append(p.body[:0], above...), '\n'), form...), line...)
	if p.continues(p.body, 2, line, last) {
		return false
	}
	if !afterBreak || p.continues(above, 1, above[text:], false) {
		return true
	}
	prev, _, _ := p.render.codeLineAbove(p.prev[:0], p.breaks, p.index-1, p.from, p.prefix)
	p.prev = prev
	if lineFeeds {
		prev = bytes.TrimSuffix(prev, []byte{'\r'})
	}
	p.body = append(append(append(p.body[:0], prev...), '\n'), above...)
	if p.continues(p.body, 2, above[text:], false) {
		p.body = append(append(append(p.body, '\n'), form...), line...)
		return !p.continues(p.body, 3, line, last)
	}
	// A CRLF before above is written as one space.
	p.joined = append(append(append(p.joined[:0], bytes.TrimSuffix(prev, []byte{'\r'})...), ' '), above[text:]...)
	under := line
	if p.lineUnits > 0 {
		under = p.materializeUnder(p.joined, p.rawLine, p.lineUnits)
		if lineFeeds {
			under = bytes.TrimSuffix(under, []byte{'\r'})
		}
	}
	p.body = append(append(append(append(p.body[:0], p.joined...), '\n'), form...), under...)
	return !p.continues(p.body, 2, under, last)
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
	paragraph := probeParagraphLines(probe, p.kinds)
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
