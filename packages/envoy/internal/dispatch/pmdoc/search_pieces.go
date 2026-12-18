package pmdoc

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SearchPieceRead is how a search snippet draws the bytes it holds of one authored piece of its
// hit's text (SearchSource.Pieces).
type SearchPieceRead struct {
	// Grammar is the grammar the piece's bytes read in, or Native's where Native is set.
	Grammar DisplayGrammar
	// Native, where it is not empty, is a rendering the piece draws from in place of its bytes:
	// Markdown whose display read is paragraphs whose plain text (TextContent), joined by a blank
	// line, is the piece. A run of the cut is cut from it on that plain text, and a node the run
	// holds part of draws as the plain text of that part, so no formula is drawn from part of its
	// source. A rendering whose display read is not the piece's plain text is not drawn: the
	// piece's bytes are, in the grammar the whole cut reads in.
	Native string
	// Literal draws the piece as the characters it holds: a separator between two fields.
	Literal bool
}

// DisplaySearchPiecesJSON is DisplaySearchSnippetJSON for a cut of a text made of authored pieces
// (source.Pieces) that need not all read as one text in grammar, the grammar the whole cut is read
// in by DisplaySnippetJSON. A run of the cut that one piece's bytes make is read alone where that
// piece reads otherwise than grammar reads its bytes: a rendering cut on its plain text, or
// Markdown read in the piece's own grammar as a cut is (DisplayGrammar.Cut). The runs between two
// such runs - separators, and Markdown that grammar reads as the piece's own grammar does - are
// read together in grammar, as the one read of the cut reads them, but for the separators they
// end with, which are drawn as their characters. The runs are joined in the order the cut holds
// them, the first paragraph of each read continuing the paragraph the one before it ended in, and
// a read that continues a paragraph reads its first line as a line that one starts (lineContinued),
// so a separator's space and a label such as `1. First` read on that line as the one read of the
// cut reads them. A read that starts the snippet, or follows a block that is no paragraph, reads
// as a piece of its text where it starts past its piece's first byte (PieceMarkdown). Every
// sentinel the cut holds stands where it stood, so a match is marked in each run it reaches, and
// is split where it crosses from one piece into the next.
//
// It answers false, with no tree, where no run is read alone: the one read of the whole cut draws
// every piece as its own read does. It answers an error where the cut has no place in its source
// (a headline read alone), or where window, the text the statement read, is not source.Text from
// source.WindowStart, as when the pieces were read after the text changed.
func DisplaySearchPiecesJSON(cut SearchCut, window, start, stop string, mode DisplayMode, grammar DisplayGrammar, source SearchSource, reads []SearchPieceRead) (json.RawMessage, []int, bool, error) {
	if len(reads) != len(source.Pieces) {
		return nil, nil, false, fmt.Errorf("search snippet pieces: %d reads for %d pieces", len(reads), len(source.Pieces))
	}
	placed := cut.sourcePieces()
	if len(placed) == 0 {
		return nil, nil, false, fmt.Errorf("search snippet pieces: the cut has no place in its source")
	}
	origins, err := newSearchOrigins(window, source, grammar)
	if err != nil {
		return nil, nil, false, err
	}
	origins.grammars = make([]DisplayGrammar, len(reads))
	for index, read := range reads {
		origins.grammars[index] = read.Grammar
	}
	runs := origins.runs(cut.Markdown, placed, start)
	natives := make(map[int]*nativePiece)
	alone := make([]bool, len(runs))
	composes := false
	for index, run := range runs {
		read := reads[run.piece]
		switch {
		case read.Literal:
		case read.Native != "":
			if native := readNativePiece(read, mode, source.Pieces[run.piece]); native != nil {
				natives[run.piece] = native
				alone[index], composes = true, true
			} else {
				origins.grammars[run.piece] = grammar
			}
		case !readsAlike(cut.Markdown[run.from:run.to], read.Grammar, grammar):
			alone[index], composes = true, true
		}
	}
	if !composes {
		return nil, nil, false, nil
	}

	group := searchGroupRead{cut: cut, placed: placed, window: window, mode: mode, origins: origins,
		trace: mode != DisplayBody && strings.Contains(cut.Markdown, TaskFormComment), eligible: make(map[*Node]bool)}
	composed := searchComposer{doc: &Node{Type: "doc"}}
	for index := 0; index < len(runs); {
		run := runs[index]
		if alone[index] {
			text := cut.Markdown[run.from:run.to]
			if native := natives[run.piece]; native != nil {
				from, to := run.pieceRange()
				composed.lines(native.cut(from, to, run.sentinels(text, start, stop)))
			} else {
				blocks, err := group.read(run.from, run.to, run.segments[0].at, origins.grammars[run.piece], composed.open != nil)
				if err != nil {
					return nil, nil, false, err
				}
				composed.blocks(blocks)
			}
			index++
			continue
		}
		end := index
		for end < len(runs) && !alone[end] {
			end++
		}
		read := end
		for read > index && reads[runs[read-1].piece].Literal {
			read--
		}
		if read > index {
			blocks, err := group.read(run.from, runs[read-1].to, run.segments[0].at, grammar, composed.open != nil)
			if err != nil {
				return nil, nil, false, err
			}
			composed.blocks(blocks)
		}
		for _, separator := range runs[read:end] {
			composed.literal(cut.Markdown[separator.from:separator.to], start, stop)
		}
		index = end
	}
	highlightSnippet(composed.doc, start, stop, false)
	var ordinals []int
	ordinal := 0
	Walk(composed.doc, func(node *Node) bool {
		if node.Type == "html" && attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() == TaskFormComment {
			if group.eligible[node] {
				ordinals = append(ordinals, ordinal)
			}
			ordinal++
		}
		return true
	})
	encoded, err := json.Marshal(composed.doc.toDisplayJSON())
	if err != nil {
		return nil, nil, false, fmt.Errorf("encode search snippet pieces tree: %w", err)
	}
	return encoded, ordinals, true, nil
}

// readsAlike reports whether markdown reads as one tree in g and in other: the two grammars read
// math alike, or markdown holds no `$` and no math-language fence either reads apart.
func readsAlike(markdown string, g, other DisplayGrammar) bool {
	if g.math == other.math && g.keepMathCode == other.keepMathCode {
		return true
	}
	return ReadsAlikeInEitherGrammar(markdown) && (!mayHoldMathFence(markdown) || g.fenceFormula() == other.fenceFormula())
}

// searchSegment is bytes [from, to) of a cut that stand at at in one authored piece.
type searchSegment struct{ from, to, at int }

// searchRun is the bytes [from, to) of a cut that one authored piece's bytes make, piece being its
// index: its segments, and the cut's bytes that stand in no piece among and beside them (a
// sentinel, a space search_text wrote, the line feed that spells a piece), each given to the run
// it stands in or, between two runs, to the run before it, but for the start sentinels it ends
// with, which open a match of the run after it.
type searchRun struct {
	piece    int
	from, to int
	segments []searchSegment
}

// pieceRange is the range of its piece the run's segments stand in.
func (run searchRun) pieceRange() (int, int) {
	last := run.segments[len(run.segments)-1]
	return run.segments[0].at, last.at + last.to - last.from
}

// sentinels is each start and stop sentinel of text, the run's bytes, that stands in no segment,
// at the place in the piece of the segment after it, or of the run's end after the last.
func (run searchRun) sentinels(text, start, stop string) []sentinelInsert {
	var inserts []sentinelInsert
	at := run.from
	gap := func(from, to, place int) {
		for at := from; at < to; {
			switch rest := text[at-run.from : to-run.from]; {
			case start != "" && strings.HasPrefix(rest, start):
				inserts = append(inserts, sentinelInsert{at: place, text: start, opens: true})
				at += len(start)
			case stop != "" && strings.HasPrefix(rest, stop):
				inserts = append(inserts, sentinelInsert{at: place, text: stop})
				at += len(stop)
			default:
				at++
			}
		}
	}
	for _, segment := range run.segments {
		gap(at, segment.from, segment.at)
		at = segment.to
	}
	_, end := run.pieceRange()
	gap(at, run.to, end)
	return inserts
}

// runs is the cut's runs, in its order: markdown's bytes placed in the window (placed), each
// mapped through the window's alignment to the statement's source and grouped by the authored
// piece it stands in.
func (origins *searchOrigins) runs(markdown string, placed []sourcePiece, start string) []searchRun {
	type pieceSegment struct {
		searchSegment
		piece int
	}
	var segments []pieceSegment
	for _, cut := range placed {
		for _, aligned := range origins.alignment {
			from, to := max(cut.at, aligned.from), min(cut.at+cut.to-cut.from, aligned.to)
			if from >= to {
				continue
			}
			raw := origins.windowStart + aligned.at + from - aligned.from
			cutAt := cut.from + from - cut.at
			for index, piece := range origins.pieces {
				lo, hi := max(raw, piece.from), min(raw+to-from, piece.to)
				if lo < hi {
					segments = append(segments, pieceSegment{searchSegment{cutAt + lo - raw, cutAt + hi - raw, lo - piece.from}, index})
				}
			}
		}
	}
	var runs []searchRun
	for _, segment := range segments {
		if last := len(runs) - 1; last >= 0 && runs[last].piece == segment.piece {
			runs[last].to = segment.to
			runs[last].segments = append(runs[last].segments, segment.searchSegment)
			continue
		}
		from := segment.from
		if last := len(runs) - 1; last >= 0 {
			split := segment.from
			for start != "" && split-len(start) >= runs[last].to && markdown[split-len(start):split] == start {
				split -= len(start)
			}
			runs[last].to, from = split, split
		}
		runs = append(runs, searchRun{piece: segment.piece, from: from, to: segment.to, segments: []searchSegment{segment.searchSegment}})
	}
	if len(runs) > 0 {
		runs[0].from = 0
		runs[len(runs)-1].to = len(markdown)
	}
	return runs
}

// searchGroupRead reads the runs of a cut that are read together (DisplaySearchPiecesJSON), and
// marks in eligible each task-form comment of what it reads that is the sole content of a boolean
// task's first paragraph in its piece, as DisplaySearchSnippetJSON decides one, where trace is set.
type searchGroupRead struct {
	cut      SearchCut
	placed   []sourcePiece
	window   string
	mode     DisplayMode
	origins  *searchOrigins
	trace    bool
	eligible map[*Node]bool
}

// read is the blocks of the cut's bytes [from, to), whose first byte stands at at in its piece,
// read in g as a cut (DisplayGrammar.Cut). Where continues is set they continue a paragraph, and
// their first line is read as a line that paragraph starts (lineContinued); otherwise they are a
// piece of their text where at is past its first byte (PieceMarkdown).
func (group searchGroupRead) read(from, to, at int, g DisplayGrammar, continues bool) ([]*Node, error) {
	markdown := group.cut.Markdown[from:to]
	prefix := ""
	switch {
	case continues:
		prefix = lineContinuation(group.cut.Markdown)
	case at > 0:
		prefix = strings.TrimSuffix(PieceMarkdown(markdown), markdown)
	}
	read := htmlSourceRead{}
	var visit displayVisitor = unvisitedDisplay{}
	if group.trace {
		visit = &read
	}
	doc, lineFed := readForDisplay(prefix+markdown, group.mode, g.Cut(), visit)
	tree := displayModeSteps(doc, group.mode)
	if continues && !lineContinued(tree, prefix) {
		return group.read(from, to, at, g, false)
	}
	if !group.trace || read.noTree {
		return tree.Children, nil
	}
	spans, err := htmlNodeSpans(tree, read.comments)
	if err != nil {
		return nil, err
	}
	back, mark := offsetsBack(prefix+markdown, lineFed)
	for node, span := range spans {
		if span.start < 0 {
			continue
		}
		start, stop := span.start+mark, span.stop+mark
		if back != nil {
			start, stop = back[span.start], back[span.stop]
		}
		windowAt, ok := contiguousSource(group.placed, from+start-len(prefix), from+stop-len(prefix))
		if !ok {
			continue
		}
		if windowAt < 0 || windowAt+len(TaskFormComment) > len(group.window) || group.window[windowAt:windowAt+len(TaskFormComment)] != TaskFormComment {
			return nil, fmt.Errorf("search snippet origin: placed comment does not reconstruct the SQL window")
		}
		form, err := group.origins.form(windowAt)
		if err != nil {
			return nil, err
		}
		if form {
			group.eligible[node] = true
		}
	}
	return tree.Children, nil
}

// lineContinuation is the text a read that continues a paragraph is read after: a private-use
// character markdown does not hold and a space. Read first, it makes the read's first line text of
// a paragraph whatever that line starts with, as the one read of the cut reads it in the middle of
// its line, and the space before the read's own first byte is the separator before it there.
func lineContinuation(markdown string) string {
	mark := '\uF8FF'
	for strings.ContainsRune(markdown, mark) {
		mark--
	}
	return string(mark) + " "
}

// lineContinued takes prefix, the line continuation a read was read after, out of tree, the read,
// and reports whether it stood where it was put: at the start of the first text of the read's
// first block, a paragraph.
func lineContinued(tree *Node, prefix string) bool {
	if len(tree.Children) == 0 || tree.Children[0].Type != "paragraph" || len(tree.Children[0].Children) == 0 {
		return false
	}
	paragraph := tree.Children[0]
	first := paragraph.Children[0]
	if first.Type != "text" || !strings.HasPrefix(first.Text, prefix) {
		return false
	}
	if first.Text = first.Text[len(prefix):]; first.Text == "" {
		paragraph.Children = paragraph.Children[1:]
	}
	return true
}

// searchComposer joins the runs of a cut into one document: open is the paragraph the next
// inline content continues, nil where the document holds no block yet or ends in another.
type searchComposer struct {
	doc  *Node
	open *Node
}

// inline continues the open paragraph with nodes, or opens one.
func (c *searchComposer) inline(nodes []*Node) {
	if len(nodes) == 0 {
		return
	}
	if c.open == nil {
		c.open = &Node{Type: "paragraph"}
		c.doc.Children = append(c.doc.Children, c.open)
	}
	c.open.Children = append(c.open.Children, nodes...)
}

// blocks adds a run's blocks: the first, where it is a paragraph, continues the open paragraph.
func (c *searchComposer) blocks(blocks []*Node) {
	for index, block := range blocks {
		if index == 0 && block.Type == "paragraph" && c.open != nil {
			c.open.Children = append(c.open.Children, block.Children...)
			continue
		}
		c.doc.Children = append(c.doc.Children, block)
		c.open = nil
		if block.Type == "paragraph" {
			c.open = block
		}
	}
}

// lines adds a rendering's paragraphs, each a line of inline nodes: the first continues the open
// paragraph, and each after it opens one of its own.
func (c *searchComposer) lines(lines [][]*Node) {
	for index, line := range lines {
		if index > 0 {
			c.open = nil
		}
		c.inline(line)
	}
}

// literal adds a separator's characters to the open paragraph. A separator that would open a
// paragraph leaves out its blanks, which no paragraph starts with, and keeps its sentinels.
func (c *searchComposer) literal(text, start, stop string) {
	if c.open == nil {
		var kept strings.Builder
		for rest := text; rest != ""; {
			switch {
			case start != "" && strings.HasPrefix(rest, start):
				kept.WriteString(start)
				rest = rest[len(start):]
			case stop != "" && strings.HasPrefix(rest, stop):
				kept.WriteString(stop)
				rest = rest[len(stop):]
			default:
				rest = rest[1:]
			}
		}
		text = kept.String()
	}
	if text != "" {
		c.inline([]*Node{{Type: "text", Text: text}})
	}
}

// sentinelInsert is a sentinel to put at at, a place in a piece's plain text; opens says whether
// it opens a match.
type sentinelInsert struct {
	at    int
	text  string
	opens bool
}

// nativePiece is the display read of a piece's rendering (SearchPieceRead.Native): its
// paragraphs, whose plain text joined by a blank line is the piece.
type nativePiece struct {
	paragraphs []*Node
}

// readNativePiece is the display read of read.Native in read.Grammar and mode, or nil where that
// read is not paragraphs whose plain text is text.
func readNativePiece(read SearchPieceRead, mode DisplayMode, text string) *nativePiece {
	tree := read.Grammar.ReadForDisplay(read.Native, mode)
	var plain strings.Builder
	for index, block := range tree.Children {
		if block.Type != "paragraph" {
			return nil
		}
		if index > 0 {
			plain.WriteString("\n\n")
		}
		plain.WriteString(TextContent(block))
	}
	if plain.String() != text {
		return nil
	}
	return &nativePiece{paragraphs: tree.Children}
}

// cut is the lines of the piece's plain text [from, to), one line of inline nodes for each
// paragraph it reaches, with each insert's sentinel at its place. A node the range holds whole
// stands as it is, and one it holds part of is a text node of that part's plain text, with that
// node's marks. A node of no plain text, such as an image, stands in the range that holds the
// byte after it, or in the range that ends the piece. A sentinel whose place is inside a node
// other than text stands before that node where it opens a match and after it where it closes
// one, so the match takes the whole node.
func (piece *nativePiece) cut(from, to int, inserts []sentinelInsert) [][]*Node {
	plains := make([]string, len(piece.paragraphs))
	total := 0
	for index, paragraph := range piece.paragraphs {
		plains[index] = TextContent(paragraph)
		if index > 0 {
			total += len("\n\n")
		}
		total += len(plains[index])
	}
	holds := func(at int) bool { return from <= at && (at < to || at == to && to == total) }
	var lines [][]*Node
	var line []*Node
	reached := false
	next := 0
	put := func(upTo int) {
		for ; next < len(inserts) && inserts[next].at <= upTo; next++ {
			line = append(line, &Node{Type: "text", Text: inserts[next].text})
		}
	}
	at := 0
	for index, paragraph := range piece.paragraphs {
		if index > 0 {
			at += len("\n\n")
		}
		end := at + len(plains[index])
		if max(at, from) >= min(end, to) && !(at == end && holds(at)) {
			at = end
			continue
		}
		if reached {
			lines, line = append(lines, line), nil
		}
		reached = true
		for _, node := range paragraph.Children {
			plain := TextContent(node)
			nodeAt, nodeEnd := at, at+len(plain)
			at = nodeEnd
			if nodeAt == nodeEnd {
				if holds(nodeAt) {
					put(nodeAt)
					line = append(line, node)
				}
				continue
			}
			lo, hi := max(nodeAt, from), min(nodeEnd, to)
			if lo >= hi {
				continue
			}
			if node.Type != "text" && lo == nodeAt && hi == nodeEnd {
				put(lo)
				var closes []*Node
				for ; next < len(inserts) && inserts[next].at < nodeEnd; next++ {
					sentinel := &Node{Type: "text", Text: inserts[next].text}
					if inserts[next].opens {
						line = append(line, sentinel)
					} else {
						closes = append(closes, sentinel)
					}
				}
				line = append(append(line, node), closes...)
				continue
			}
			for lo < hi {
				put(lo)
				part := hi
				if next < len(inserts) && inserts[next].at < hi {
					part = inserts[next].at
				}
				if node.Type == "text" && lo == nodeAt && part == nodeEnd {
					line = append(line, node)
				} else {
					line = append(line, &Node{Type: "text", Text: plain[lo-nodeAt : part-nodeAt], Marks: node.Marks})
				}
				lo = part
			}
		}
	}
	put(to)
	if reached || len(line) > 0 {
		lines = append(lines, line)
	}
	return lines
}
