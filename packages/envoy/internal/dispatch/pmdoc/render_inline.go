package pmdoc

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// mathEdges is which code-point edges of a text the writer writes as character references.
type mathEdges uint8

const (
	mathReferenceFirst mathEdges = 1 << iota
	mathReferenceLast
)

// mathReaders is which readers see a letter at an attention edge, not whitespace or punctuation.
type mathReaders uint8

const (
	mathGoldmarkLetter mathReaders = 1 << iota
	mathMicromarkLetter
)

type inlineContext struct {
	// startsLine reports whether the run begins a markdown line of its own, so that a marker at
	// the start of its text would open a block.
	startsLine bool
	// math reports whether the rendering's read-back reads math (renderer.math), so an image
	// label's dollar cannot pair with a later formula's (imageAlt).
	math bool
	// boundaries is how the run's textblock writes its lines (textblockBoundaries): the one model
	// of them by which the writer, Read and asWritten each write its formulas (formulaBoundaries).
	// Its cell says whether the run is a table cell's, whose pipes are syntax, and its heading
	// whether the run is an ATX heading's, whose trailing run of `#` would read as the heading's
	// closing sequence.
	boundaries boundaryBlock
	// paragraph reports whether the run is a paragraph's text, each line of which the browser
	// editor's reading refuses where it reads as a directive (paragraphDirectiveReason).
	paragraph bool
	// mathFlanks is each node's edges, in nodes' order, that a document holding a formula writes
	// as references beside its attention runs (mathAttentionFlanks).
	mathFlanks []mathEdges
	// mathMarkers is each node's strong and emphasis marks, in nodes' order, that a document
	// holding a formula writes with `_`, their whole written spans (mathAttentionFlanks); nil where
	// every one is written with `*`. Only a spelling that opens marks as written writes them so.
	mathMarkers []mathMarkers
	// formulaAttention reports whether the run is a textblock of a document holding a formula that
	// holds strong, emphasis or strikethrough (inlineWithEscapes): each of its writings is read back
	// whole, escapes every `*`, `_` and `~` of its text as the browser editor's writer does, and
	// tries no spelling that writes a flanking reference beyond the plan's or orders marks otherwise
	// than as written, which that writer has no counterpart of, so that both writers try the same
	// candidates (formulaSpellings).
	formulaAttention bool
}

// setextInline writes a setext heading's inline nodes on a markdown line of their own, each line
// of which may open a block.
func (r *renderer) setextInline(nodes []*Node, prefix string, boundaries boundaryBlock) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true, math: r.math, boundaries: boundaries})
}

// paragraphInline writes a paragraph's inline nodes on a markdown line of their own.
func (r *renderer) paragraphInline(nodes []*Node, prefix string, boundaries boundaryBlock) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true, math: r.math, boundaries: boundaries, paragraph: true})
}

// inlineAfterSyntax writes an ATX heading's or a table cell's inline nodes. The heading's `## ` or
// the row's `| ` is already on the line, so nothing in the text can open a block of its own.
func (r *renderer) inlineAfterSyntax(nodes []*Node, prefix string, boundaries boundaryBlock) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{math: r.math, boundaries: boundaries})
}

type inlinePosition struct {
	// atLineStart reports whether the next text character is the first on a markdown line of its
	// own, after any mark's marker, so that the line may read as a block. A heading's or a table
	// cell's text does not begin one.
	atLineStart bool
	// atTextStart reports whether the next character starts an inline run's text or a new line in
	// it, where the writer has always escaped a list, heading, quote or ordered-list marker - in a
	// heading, a cell and inside a mark too. Those escapes read back, and dropping them would
	// rewrite every stored document that carries one, so they stay exactly where they were.
	atTextStart bool
	// afterLine reports whether any line precedes this one in the textblock. A setext underline
	// needs a line to underline, and it may have ended at a newline in an earlier text node or at
	// a hard break, neither of which the current node's own offsets can show.
	afterLine bool
	// afterMarker reports whether a mark's marker is written on this line before its text.
	afterMarker bool
}

// lineCandidate is a line's first text character, when it is one that can begin a block form
// only the whole line decides: the writer writes it unescaped, finishes the line, and then asks
// the parser (endLine).
type lineCandidate struct {
	at int
	// char is the character.
	char rune
	// afterLine reports whether the line continues its textblock, so the line before is read
	// with it.
	afterLine bool
	// firstOnLine reports whether the character is the first the line writes after its prefix, no
	// mark's marker, escaped indentation or task item's checkbox before it, where the engine opens
	// an HTML block at a `<` it starts (htmlBlockStart). Both parsers read the checkbox inside the
	// item's paragraph, after its blocks are decided, so no HTML block opens after it on its line.
	firstOnLine bool
	// closesTyped reports whether a lone `:::` line of the textblock is escaped as one that could
	// close the typed block around it: the textblock is written at the typed block's own prefix, or,
	// in a block fenced with three colons, less than four columns past it with no quote marker
	// between (typedFenceReach).
	closesTyped bool
	// prefix is the prefix the textblock's lines are written at.
	prefix string
	// paragraph reports whether the line is a paragraph's, which the browser editor's reading
	// refuses where it reads as a directive (refusedByTheBrowserReading).
	paragraph bool
}

// markRun is a delimiter run the marks of an inline run wrote beside a text: where it stands in the
// markdown, and whether it closes marks, opens them, or both, a fused run.
type markRun struct {
	start, end    int
	opens, closes bool
}

// recordMarkRuns records the delimiter runs that the marks written from from to the markdown's end,
// their closers ending at closed, wrote beside a text: the run they begin with and the run they end
// with, where each is a run of `*`, `~` or, in a document holding a formula, `_` (markRunByte). A
// run between two of their links' or code spans' syntax has punctuation on both sides, which lets
// it open and close alike.
func (r *renderer) recordMarkRuns(from, closed int) {
	if from == r.b.Len() {
		return
	}
	written := r.b.Bytes()
	to := len(written)
	if char := written[from]; r.markRunByte(char) {
		end := from
		for end < to && written[end] == char {
			end++
		}
		r.markRuns = append(r.markRuns, markRun{start: from, end: end, closes: from < closed, opens: end > closed})
		if end == to {
			return
		}
	}
	if char := written[to-1]; r.markRunByte(char) {
		start := to - 1
		for start > from && written[start-1] == char {
			start--
		}
		r.markRuns = append(r.markRuns, markRun{start: start, end: to, closes: start < closed, opens: to > closed})
	}
}

// misflanked reports whether a delimiter run the marks of the inline run written from from wrote
// beside a text (markRun) cannot open or close where it must: CommonMark and GFM let a run open
// only where it is left-flanking and close only where it is right-flanking (flanks), which the
// characters on its two sides decide, the start and end of a line counting as whitespace. A run
// whose first writing holds one is read back, so finalResorts can write it again where it reads
// back otherwise.
func (r *renderer) misflanked(from int) bool {
	written := r.b.Bytes()
	for _, run := range r.markRuns {
		before, after := ' ', ' '
		if run.start > from {
			before, _ = utf8.DecodeLastRune(written[:run.start])
		}
		if run.end < len(written) {
			after, _ = utf8.DecodeRune(written[run.end:])
		}
		left, right := flanks(before, after)
		if run.opens && !left || run.closes && !right {
			return true
		}
	}
	return false
}

// markRunByte reports whether char is a delimiter a mark writes whose run the writer judges as a
// mark's (recordMarkRuns, closesAfterPunctuation, flankingAll): `*` or `~`, and `_` in a document
// holding a formula, where only a mark the writer spells with `_` writes one (mathMarkers). Outside
// one, `_` is the delimiter of a strong or emphasis mark of spaces or tabs alone (chooseDelimiters),
// whose closing run the writer flanks on its own (closeActive in writeInlineNodes).
func (r *renderer) markRunByte(char byte) bool {
	return char == '*' || char == '~' || char == '_' && r.holdsFormula
}

// closesAfterPunctuation reports whether the markdown written so far ends in a delimiter run with
// whitespace or punctuation before it, or nothing: a run that closes only before one of them. A
// run of `_`, which only a mark written with `_` (mathMarkers) ends the markdown in here in a
// document holding a formula, is a run of that character alone.
func (r *renderer) closesAfterPunctuation() bool {
	written := r.b.Bytes()
	start := len(written)
	if start > 0 && written[start-1] == '_' && r.markRunByte('_') {
		for start > 0 && written[start-1] == '_' {
			start--
		}
	} else {
		for start > 0 && (written[start-1] == '*' || written[start-1] == '~') {
			start--
		}
	}
	if start == len(written) {
		return false
	}
	before, _ := utf8.DecodeLastRune(written[:start])
	return start == 0 || flankingNeutral(before)
}

// inlineMarks is the marks a text is written under, outermost first, with the delimiter each is
// written with (delimiter): `*`, `~`, or `_` for a mark a formula attention writing spells so, as
// markDelimiter gives it (withAttentionMarkers), `_` for a strong or emphasis mark chooseDelimiters
// writes with underscores, or 0 for a mark written with no delimiter run. The
// schema lets a text carry one mark of each of the five rendered types, so written holds the
// delimiters of the first five; a mark past those, which only a text holding one type twice
// reaches, is written with its markDelimiter.
type inlineMarks struct {
	marks   []Mark
	written [5]byte
}

func inlineMarksOf(marks []Mark) inlineMarks {
	out := inlineMarks{marks: marks}
	for depth := range min(len(marks), len(out.written)) {
		out.written[depth] = markDelimiter(marks[depth])
	}
	return out
}

// delimiter is the delimiter the mark at depth of marks is written with.
func (marks inlineMarks) delimiter(depth int) byte {
	if depth < len(marks.written) {
		return marks.written[depth]
	}
	return markDelimiter(marks.marks[depth])
}

// chooseDelimiters sets the delimiter each mark of marks opens with past those it shares with
// active, the marks written open before it, which keep the delimiter they were opened with: common
// of them from the outermost (sharedMarks), as the caller has already counted. A strong or emphasis
// mark whose whole span holds spaces or tabs alone (spaceOnlyMark) is written with `__` or `_` where
// a `*` run stands beside it: the one the outermost mark active closes before it writes, or the one
// the outermost mark of following, the marks not yet opened after it, opens, so that the two runs do
// not fuse into one. Where underscores is false (runSpelling.starredSpaces, and a formula attention
// writing, spaceRules in writeInlineNodes) every such mark keeps `*`, and where marks opens no mark
// of its own there is none to choose.
func (spaces *inlineSpaceAnswers) chooseDelimiters(marks *inlineMarks, active inlineMarks, common, index int, following []Mark, underscores bool) {
	copy(marks.written[:min(common, len(marks.written))], active.written[:])
	if !underscores || common >= min(len(marks.marks), len(marks.written)) {
		return
	}
	after := sharedMarks(marks.marks, following)
	besideStars := common < len(active.marks) && active.delimiter(common) == '*' ||
		after < len(marks.marks) && after < len(following) && markDelimiter(following[after]) == '*'
	for depth := common; depth < min(len(marks.marks), len(marks.written)); depth++ {
		if marks.written[depth] == '*' && besideStars && spaces.spaceOnlyMark(index, marks.marks[depth]) {
			marks.written[depth] = '_'
		}
	}
}

// opensBeforePunctuation reports whether the text after nodes[index], written under next, opens a
// delimiter run with nothing closed before it and whitespace or punctuation after it - the text's
// own first character, or a link's or code span's syntax opened inside the run: a run that opens
// only after one of them.
func opensBeforePunctuation(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" || sharedMarks(next.marks, following.marks) != len(next.marks) || len(following.marks) == len(next.marks) || following.delimiter(len(next.marks)) == 0 {
		return false
	}
	for depth := len(next.marks) + 1; depth < len(following.marks); depth++ {
		if following.delimiter(depth) == 0 {
			return true
		}
	}
	return flankingNeutral(firstRune(nodes[index+1].Text))
}

// fusesRuns reports whether a text written under after, right after one written under before, is
// written behind one fused delimiter run: the marks of before past shared close and those of after
// past shared open, and the outermost of each, the last closed and the first opened, are written
// with the same delimiter character, which the parser reads as one run.
func fusesRuns(before, after inlineMarks, shared int) bool {
	return shared < len(before.marks) && shared < len(after.marks) && before.delimiter(shared) != 0 && before.delimiter(shared) == after.delimiter(shared)
}

// writtenWith reports whether every one of marks is written with the delimiter run of delimiter,
// so that the marks write one run of that character and nothing else.
func writtenWith(marks inlineMarks, from int, delimiter byte) bool {
	for depth := from; depth < len(marks.marks); depth++ {
		if marks.delimiter(depth) != delimiter {
			return false
		}
	}
	return true
}

// fusesBeforePunctuation reports whether the text nodes[index], written under next, ends right
// before a fused delimiter run (fusesRuns) that the text after it, written under following, opens
// with whitespace or punctuation after it: the next text's own first character, or the syntax of
// another mark opened inside the run. Such a run closes and opens only after whitespace or
// punctuation too (flankingFused).
func fusesBeforePunctuation(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return false
	}
	shared := sharedMarks(next.marks, following.marks)
	if !fusesRuns(next, following, shared) || !writtenWith(next, shared, next.delimiter(shared)) {
		return false
	}
	return !writtenWith(following, shared, next.delimiter(shared)) || flankingNeutral(firstRune(nodes[index+1].Text))
}

// mathAttentionFlanks is the formula-document spelling of the attention boundaries of one
// textblock's inline run, its strong, emphasis and strikethrough runs alike: a strikethrough's `~~`
// is judged by the same flanking as a `*` run, in each reader's own classes, without the widening
// a `*` run takes beside mark syntax, and never fuses with a `*` or `_` run. A fused run needs
// equal letter masks in Goldmark and micromark; an unfused mark's edge is referenced on the outside
// where some reader sees a letter outside and whitespace or punctuation inside. References supply
// punctuation to both readers, propagating through a one-code-point text and outside its mark. A
// junction inside a link label is no boundary: the label takes no reference, and a run there that
// does not hold as written is written outside the label instead (inlineWithEscapes).
//
// A reference changes only its own edge, so the boundaries fall into components, joined only by an
// edge a reference can change: a text's own code point that some reader sees as a letter. A
// text's edge stands beside one boundary, except that a one-code-point text's two ends are one
// character, beside the boundaries on both its sides. Syntax, whitespace, punctuation and a
// reference already written never change, and a longer text's two ends are apart, so none of them
// joins two components.
//
// Each component is one transaction. It keeps the first of these that holds: the closure over all
// of its boundaries by both readers' letters, completed and checked
// (mathAttentionClosure.closeBoth); then the first palette of the alternate markers that holds
// (mathAttentionClosure.tryPalette), its markers and references together. Each stands only where
// every junction the component owns, and each edge of the run its spans reach, holds in both
// readers' own classes, whitespace apart from punctuation; a junction that does not hold takes
// references to its own text edges, and where one cannot hold the whole try is taken back. The
// browser's flankFusedRuns makes the same tries in the same order. Where every try fails the
// component keeps none, and its characters stay raw: a reference that reads back as U+FFFD loses
// its character. A transaction stages each reference it makes and clears every one of them where
// it fails, so a component never keeps part of a closure, whose other references could break a run
// the raw writing reads. A closure references only an edge that shows a reader a letter, and such
// an edge joins every boundary at which it shows one, so no closure sets or clears a reference
// another component kept; a palette changes only spans whose ends are the component's own
// boundaries or the run's edges, and a transaction reads no junction another component owns, which
// that component decides. The components are met in the run's order, as the browser meets them.
//
// A transaction whose one failing read is the run's end, while a later component may still
// reference the character beside that end (mathAttentionClosure.endWaits), holds for now and waits.
// Once every component has settled, each waiting component, in the run's order, reads the end
// again: where it holds the transaction stands, and otherwise exactly that transaction is taken
// back and the component makes its later tries, every other component's choice standing
// (mathAttentionClosure.resume). Only the main pass lets a transaction wait, so no component waits
// twice and none is met a third time.
//
// Each edge changes at most once in a transaction, and each component makes each of its tries at
// most once, those after a wait included; the closure's backtracking of one boundary per change
// keeps its walk linear, and settle meets each junction a bounded number of times.
func mathAttentionFlanks(nodes []*Node, escapePipes bool) mathAttentionPlan {
	attention := false
	for _, node := range nodes {
		if slices.ContainsFunc(node.Marks, attentionMark) {
			attention = true
			break
		}
	}
	if !attention {
		return mathAttentionPlan{}
	}
	plan := mathAttentionPlan{attention: true}
	if len(nodes) < 2 {
		return plan
	}
	marks := make([][]Mark, len(nodes))
	for index, node := range nodes {
		if len(node.Marks) > 0 {
			var active []Mark
			if index > 0 {
				active = marks[index-1]
			}
			marks[index] = continuingMarks(active, writtenMarks(node, escapePipes, true, true))
		}
	}
	written := make([]mathEdges, len(nodes))
	bare := make([]bool, len(nodes))
	for index := range nodes {
		written[index] = mathWrittenEdges(nodes, marks, index, escapePipes)
		bare[index] = mathBareLink(nodes, marks, index)
	}
	closure := mathAttentionClosure{nodes: nodes, marks: marks, written: written, bare: bare, boundaries: make([]mathBoundary, len(nodes)), deferring: true}
	for index := 1; index < len(nodes); index++ {
		closure.boundaries[index] = mathBoundaryAt(nodes, marks, written, bare, index)
	}
	for lo := 1; lo < len(nodes); {
		hi := closure.extent(lo)
		closure.decide(lo, hi, mathTryBoth)
		lo = hi + 1
	}
	closure.deferring = false
	for _, wait := range closure.waits {
		closure.resume(wait)
	}
	if slices.ContainsFunc(closure.references, func(edges mathEdges) bool { return edges != 0 }) {
		plan.references = closure.references
	}
	if slices.ContainsFunc(closure.markers, func(markers mathMarkers) bool { return markers != 0 }) {
		plan.markers = closure.markers
	}
	return plan
}

// The tries a component makes, in order (mathAttentionFlanks): its closure by both readers'
// letters (closeBoth), then each palette of mathPalettes (tryPalette).
const (
	mathTryBoth    = 0
	mathTryPalette = 1
	mathTries      = mathTryPalette + len(mathPalettes)
)

// mathWait is a component whose transaction holds but for the run's end, which a later
// component may still make hold (mathAttentionClosure.endWaits): its boundaries lo through hi,
// its try, and the references and spans that transaction staged, which resume takes back where
// the end fails once every component has settled.
type mathWait struct {
	lo, hi, try int
	staged      []mathStagedEdge
	switched    [][2]int
}

// decide makes the tries of the component of boundaries lo through hi from try from on, in
// order, until one holds. A transaction that holds but waits for the run's end (settle) stands for
// now, and the closure keeps what resume needs to take it back.
func (c *mathAttentionClosure) decide(lo, hi, from int) {
	for try := from; try < mathTries; try++ {
		c.waiting = false
		var holds bool
		if try == mathTryBoth {
			holds = c.closeBoth(lo, hi)
		} else {
			kind := try - mathTryPalette
			holds = c.tryPalette(lo, hi, kind, mathPalettes[kind])
		}
		if !holds {
			continue
		}
		if c.waiting {
			wait := mathWait{lo: lo, hi: hi, try: try, staged: slices.Clone(c.staged)}
			if try != mathTryBoth {
				wait.switched = slices.Clone(c.switched)
			}
			c.waits = append(c.waits, wait)
		}
		return
	}
}

// resume decides, once every component has settled, the component of a transaction that waited
// for the run's end: where the end now holds, the transaction stands; otherwise exactly its
// references and spans are taken back, and the component makes its later tries, which wait no
// more, every other component's choice standing.
func (c *mathAttentionClosure) resume(wait mathWait) {
	if c.junctionHolds(len(c.nodes)) {
		return
	}
	for _, edge := range wait.staged {
		c.references[edge.index] &^= edge.side
	}
	if wait.try != mathTryBoth {
		palette := mathPalettes[wait.try-mathTryPalette]
		for _, span := range wait.switched {
			for index := span[0]; index <= span[1]; index++ {
				c.markers[index] &^= palette
			}
		}
	}
	c.decide(wait.lo, wait.hi, wait.try+1)
}

// mathBoundary is the attention boundary between two nodes of a run as mathAttentionFlanks reads
// it before its own references: whether a delimiter run of `*` or `~` there closes or opens a
// mark, and the readers that see a letter at each written edge (mathAttentionEdge). It is the zero
// mathBoundary where no such run stands, a closing and an opening run there are of two characters,
// the junction is inside a link label, or a side is unknown. Only a text's own code point shows a
// letter, so an edge that shows one is an edge a reference can change.
type mathBoundary struct {
	closes, opens bool
	left, right   mathReaders
}

// mathBoundaryAt is the mathBoundary between nodes[index-1] and nodes[index], each written under
// its marks. An edge the text writer writes as a reference is already punctuation (written,
// mathWrittenEdges), and so is a link the writer writes as its address (bare, mathBareLink).
func mathBoundaryAt(nodes []*Node, marks [][]Mark, written []mathEdges, bare []bool, index int) mathBoundary {
	before, after := marks[index-1], marks[index]
	shared := sharedMarks(before, after)
	if containsMark(before[:shared], "link") {
		return mathBoundary{}
	}
	before, after = before[shared:], after[shared:]
	closing, opening := attentionRunOf(before), attentionRunOf(after)
	fused := closing != 0 && closing == opening
	closes := closing != 0 && (fused || len(after) == 0)
	opens := opening != 0 && (fused || len(before) == 0)
	if !closes && !opens {
		return mathBoundary{}
	}
	left, leftKnown := mathAttentionEdge(nodes[index-1], before, true, written[index-1], bare[index-1])
	right, rightKnown := mathAttentionEdge(nodes[index], after, false, written[index], bare[index])
	if !leftKnown || !rightKnown {
		return mathBoundary{}
	}
	return mathBoundary{closes: closes, opens: opens, left: left, right: right}
}

// attentionRunOf is the delimiter of the run that marks, a side of a junction from the junction
// inward, write at the junction: `*` or `~`, or 0 where the mark there writes no such run.
func attentionRunOf(marks []Mark) byte {
	if len(marks) == 0 {
		return 0
	}
	if delimiter := markDelimiter(marks[0]); delimiter == '*' || delimiter == '~' {
		return delimiter
	}
	return 0
}

// mathAttentionClosure is mathAttentionFlanks's reference closure over one run: each node's
// written marks, edges referenced before any plan and whether it is a bare link, each boundary,
// the references and markers kept so far, the edges the transaction running now has referenced,
// staged until it ends, the run's edges it reads once its own junctions hold (settle), whether the
// main pass lets a transaction wait for the run's end, whether the one running now waits, and the
// waiting components (decide), and a palette's working state (tryPalette): the spans it writes with
// `_`, the junctions it still meets, each span's ends, made at the run's first transaction that
// reads them, and one junction's syntax.
type mathAttentionClosure struct {
	nodes                []*Node
	marks                [][]Mark
	written              []mathEdges
	bare                 []bool
	boundaries           []mathBoundary
	references           []mathEdges
	staged               []mathStagedEdge
	checkStart, checkEnd bool
	deferring, waiting   bool
	waits                []mathWait
	markers              []mathMarkers
	switched             [][2]int
	queue                []int
	spans                *mathSpans
	tokens               []mathToken
}

// mathStagedEdge is the side of nodes[index] that a component's transaction referenced.
type mathStagedEdge struct {
	index int
	side  mathEdges
}

// extent is the last boundary of the component that begins at boundary lo: the next boundary
// joins it while the text between them is one code point that some reader sees as a letter beside
// both, the one edge a reference there changes for both.
func (c *mathAttentionClosure) extent(lo int) int {
	hi := lo
	for hi < len(c.boundaries)-1 && c.boundaries[hi].right != 0 && c.boundaries[hi+1].left != 0 && mathOneCodePoint(c.nodes[hi].Text) {
		hi++
	}
	return hi
}

// run references the edges that the boundaries lo through hi, one component, need by both readers'
// letters, and reports whether every one names its character. At the first that does not, it
// clears every reference it staged and stops: a reference only takes letters away, so the closure
// selects that edge in whatever order it meets the boundaries. Each staged reference was unset
// before the run, since pick selects only an edge that shows a letter, never a referenced one, and
// such an edge belongs to this component alone, so clearing them leaves every reference another
// component kept.
func (c *mathAttentionClosure) run(lo, hi int) bool {
	c.staged = c.staged[:0]
	for index := lo; index <= hi; {
		target, side := c.pick(index)
		if target < 0 {
			index++
			continue
		}
		char := firstRune(c.nodes[target].Text)
		if side == mathReferenceLast {
			char = lastRune(c.nodes[target].Text)
		}
		if numericReferenceCharacter(int(char)) != char {
			c.unstage()
			return false
		}
		if c.references == nil {
			c.references = make([]mathEdges, len(c.nodes))
		}
		c.references[target] |= side
		c.staged = append(c.staged, mathStagedEdge{target, side})
		index = max(lo, index-1)
	}
	return true
}

// unstage takes back every reference the transaction running now staged.
func (c *mathAttentionClosure) unstage() {
	for _, edge := range c.staged {
		c.references[edge.index] &^= edge.side
	}
	c.staged = c.staged[:0]
}

// pick is the node and side that the boundary between nodes[index-1] and nodes[index] needs
// referenced by both readers' letters, or -1. A fused run needs the same letters on both sides,
// and an unfused mark's inner edge needs every letter outside it, so a side that shows a letter the
// other lacks is referenced, though never inside an unfused mark. A referenced edge shows no
// letter.
func (c *mathAttentionClosure) pick(index int) (int, mathEdges) {
	boundary := c.boundaries[index]
	left, right := boundary.left, boundary.right
	if left != 0 && c.referenced(index-1, mathReferenceLast) {
		left = 0
	}
	if right != 0 && c.referenced(index, mathReferenceFirst) {
		right = 0
	}
	if boundary.opens && left&^right != 0 {
		return index - 1, mathReferenceLast
	}
	if boundary.closes && right&^left != 0 {
		return index, mathReferenceFirst
	}
	return -1, 0
}

// referenced reports whether the closure writes side of nodes[index] as a reference: that side,
// or either side of a one-code-point text.
func (c *mathAttentionClosure) referenced(index int, side mathEdges) bool {
	if c.references == nil {
		return false
	}
	edges := c.references[index]
	return edges&side != 0 || edges != 0 && mathOneCodePoint(c.nodes[index].Text)
}

// mathOneCodePoint reports whether text is one code point, whose two edges are one character.
func mathOneCodePoint(text string) bool {
	return text != "" && utf8.RuneLen(firstRune(text)) == len(text)
}

// mathWrittenDigit is mathReferenceFirst for a text whose first character writeInlineText writes
// as a reference right after a formula (escapeContext's afterFormula): an ASCII digit, which the
// formula's closing `$` would not close before, where the formula's written marks are the text's
// own, so no mark syntax stands between them. The browser writes that reference before it flanks
// attention runs (writeDigitsAfterFormulas), so the edge is punctuation to both readers.
func mathWrittenDigit(nodes []*Node, marks [][]Mark, index int) mathEdges {
	node := nodes[index]
	if index == 0 || node.Type != "text" || node.Text == "" || node.Text[0] < '0' || node.Text[0] > '9' || nodes[index-1].Type != "math_inline" {
		return 0
	}
	if shared := sharedMarks(marks[index-1], marks[index]); shared != len(marks[index-1]) || shared != len(marks[index]) {
		return 0
	}
	return mathReferenceFirst
}

// mathWrittenEdges is the edges of nodes[index] that writeInlineText writes as references before
// any plan: a digit right after a formula (mathWrittenDigit); a space or a tab just inside a
// delimiter run the text opens or closes there (needsInlineEscape's opener and closer); and, in a
// table cell (cell), a space or a tab that opens the cell's first node or ends its last, where that
// node is a text under no mark (needsInlineEscape's line start and unfollowed end). The browser
// writes each as a reference node before it flanks attention runs (writeCellEdgeWhitespace in
// math.ts for the cell's), so to both readers each is punctuation.
func mathWrittenEdges(nodes []*Node, marks [][]Mark, index int, cell bool) mathEdges {
	edges := mathWrittenDigit(nodes, marks, index)
	node := nodes[index]
	if node.Type != "text" || node.Text == "" {
		return edges
	}
	bare := len(marks[index]) == 0 && !HasMark(node, "link")
	if first := node.Text[0]; first == ' ' || first == '\t' {
		shared := 0
		if index > 0 {
			shared = sharedMarks(marks[index-1], marks[index])
		}
		if adjacentDelimiter(marks[index][shared:]) != 0 || cell && bare && index == 0 {
			edges |= mathReferenceFirst
		}
	}
	if last := node.Text[len(node.Text)-1]; last == ' ' || last == '\t' {
		shared := 0
		if index+1 < len(nodes) {
			shared = sharedMarks(marks[index], marks[index+1])
		}
		if adjacentDelimiter(marks[index][shared:]) != 0 || cell && bare && index+1 == len(nodes) {
			edges |= mathReferenceLast
		}
	}
	return edges
}

// mathBareLink reports whether nodes[index] is a link's text that the writer writes as its address
// (writtenMarks), which the browser's writer holds as a link of its own: syntax to both readers'
// scanners, never a text edge a reference can change.
func mathBareLink(nodes []*Node, marks [][]Mark, index int) bool {
	return nodes[index].Type == "text" && HasMark(nodes[index], "link") && !containsMark(marks[index], "link")
}

// mathAttentionEdge classifies the written edge through the run of `*` or `~` that marks begin
// with at the junction: the readers that see a letter there, Goldmark judging the rune and
// micromark one UTF-16 unit, which it classifies as the browser's autolink transform does
// (transformBoundary). A mark of another delimiter, a link or a code span supplies punctuation,
// except a tilde inside a `*` run, which is unknown because micromark lets an asterisk beside it
// flank both ways. A formula, a link written as its address (bare), references and escaped syntax
// are punctuation to both, never the character they stand for. References keep their whole code
// point when writeInlineText writes them.
func mathAttentionEdge(node *Node, marks []Mark, last bool, references mathEdges, bare bool) (letters mathReaders, known bool) {
	if len(marks) > 0 {
		run := markDelimiter(marks[0])
		for _, mark := range marks[1:] {
			switch delimiter := markDelimiter(mark); {
			case delimiter == run:
				continue
			case delimiter == '~':
				return 0, false
			default:
				return 0, true
			}
		}
	}
	if node.Type == "math_inline" || bare {
		return 0, true
	}
	if node.Type != "text" || node.Text == "" {
		return 0, false
	}
	char, side := firstRune(node.Text), mathReferenceFirst
	if last {
		char, side = lastRune(node.Text), mathReferenceLast
	}
	if references&side != 0 || references != 0 && utf8.RuneLen(char) == len(node.Text) {
		return 0, true
	}
	if !flankingNeutral(char) {
		letters |= mathGoldmarkLetter
	}
	if !transformBoundary(char) {
		letters |= mathMicromarkLetter
	}
	return letters, true
}

// delimiterRunAfter reports whether the markdown written right after the text nodes[index],
// written under next, begins with a delimiter run: the innermost mark the text closes there, or,
// where it closes none, the first mark the text after it, written under following, opens.
func delimiterRunAfter(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return adjacentDelimiter(next.marks) != 0
	}
	shared := sharedMarks(next.marks, following.marks)
	if shared < len(next.marks) {
		return adjacentDelimiter(next.marks) != 0
	}
	return shared < len(following.marks) && following.delimiter(shared) != 0
}

// opensLabel reports whether a `[` is written right after a text written under marks, the node
// after it, after, written under following, the two sharing shared marks from the outermost
// (sharedMarks): a footnote reference's after a text no mark closes after, or a link's opened
// before any other mark of following with none of marks closed.
func opensLabel(marks, following []Mark, shared int, after *Node) bool {
	if after.Type == "footnote_reference" {
		return len(marks) == 0
	}
	return shared == len(marks) && shared < len(following) && following[shared].Type == "link"
}

// separatorAfter reports whether the first syntax written after a text, its innermost closing
// mark or else its first opening one, is a separator's `[`: only a strong, emphasis or
// strikethrough delimiter takes one, and none inside a link label (writeAttentionDelimiter).
func separatorAfter(next, following []Mark, common int) bool {
	marks, index := following, common
	if common < len(next) {
		marks, index = next, len(next)-1
	}
	if index >= len(marks) || containsMark(marks, "link") {
		return false
	}
	return attentionMark(marks[index])
}

// attentionMark reports whether mark is one of the attention kinds a document holding a formula
// plans (mathAttentionFlanks): strong, emphasis or strikethrough.
func attentionMark(mark Mark) bool {
	return markDelimiter(mark) != 0
}

// wwwMayFollow reports whether the markdown written so far ends where the browser editor's engine,
// and Go with it, reads a www URL from bare text: at a line's head or after whitespace,
// punctuation or a symbol, where its tokenizer begins one (literalURLFollows) or its transform finds
// one in the decoded text (transformBoundary). After a letter or a digit neither reads one, so a www
// link is written as an explicit link there.
func (r *renderer) wwwMayFollow() bool {
	written := r.b.Bytes()
	if len(written) == 0 {
		return true
	}
	char, _ := utf8.DecodeLastRune(written)
	return transformBoundary(char)
}

// writeInlineRun writes nodes in spelling, reporting whether it fused two delimiter runs: closed a
// mark and at once opened one written with the same delimiter character, which the parser reads as
// one run.
//
// A text `<` the escape rules leave as it is (angleConstruct judges it within its own node) can
// still open an autolink or inline raw HTML with what the run writes after it, out to a `>` in a
// later node: the text after an address, which the readers split off from the text before it, or
// a link's syntax (`&lt;javascript:void(a@b.cc)>` written `<javascript:void([a@b.cc](mailto:a@b.cc))>`
// reads as one autolink to a `javascript:` address, `x &lt;!-- a@b.cc --> y` written
// `x <!-- [a@b.cc](mailto:a@b.cc) --> y` as one HTML comment). So the run is written, and where
// the markdown it wrote opens an autolink (autolinkAt) or raw HTML (rawHTMLScan) at such a `<`, it
// is written again with each of those escaped. That markdown reads back as no run that holds the
// `<` as text, so a run that reads back keeps its bytes; and escaping a `<` changes neither at
// another: an autolink stops at any `<`, and the backslash comes before a `<`, which no closer of
// raw HTML holds and a tag holds only inside a quoted value.
//
// In a math rendering a bare URL's boundary is checked against that writing too: a text dollar
// after a link is written `\$`, whose backslash the GFM tokenizer reads on into the URL, even
// where the unescaped dollar could start a formula. Such URLs are written with their boundary
// explicit (an angle autolink for a protocol URL, a full link for www).
//
// A spelling that orders marks otherwise than as written is never kept once it fuses a delimiter
// run (runSpelling.discardsFused), so its writing is thrown away here and in the search
// (inlineWithEscapes) - except where the run's segments are recorded (runSegments), whose search
// reads each segment the writing fused nothing in back on its own, and except a spelling of
// finalResorts (flankingFused), which is kept fused, so the writing is finished.
func (r *renderer) writeInlineRun(nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	from := r.b.Len()
	r.textFrom = from
	r.openers = r.openers[:0]
	r.markRuns = r.markRuns[:0]
	r.segments.reset(from)
	fused = r.writeInlineNodes(nodes, prefix, context, spelling, nil)
	if r.err != nil || fused && spelling.discardsFused() && r.segments == nil {
		return fused
	}
	var bounded map[*Node]bool
	for index, link := range r.bareLinks {
		// Include the first byte of the next URL, which is not trailing punctuation, so this
		// scan decides the boundary without reading the same suffix for every adjacent link.
		stop := r.b.Len()
		if index+1 < len(r.bareLinks) {
			stop = r.bareLinks[index+1].from + 1
		}
		length, _ := literalURL(r.b.Bytes()[link.from:stop], &literalDomains{from: -1, end: -1})
		if length == link.to-link.from {
			continue
		}
		if bounded == nil {
			bounded = make(map[*Node]bool)
		}
		bounded[link.node] = true
	}
	if len(bounded) > 0 {
		r.b.Truncate(from)
		r.openers = r.openers[:0]
		r.markRuns = r.markRuns[:0]
		r.segments.reset(from)
		fused = r.writeInlineNodes(nodes, prefix, context, spelling, bounded)
		if r.err != nil || fused && spelling.discardsFused() && r.segments == nil {
			return fused
		}
	}
	written := r.b.Bytes()
	var escaped []angleOpener
	html := rawHTMLScan{written: written, from: from, prefix: prefix}
	for _, opener := range r.openers {
		if written[opener.at] == '<' && (autolinkAt(written[opener.at+1:]) || html.opensAt(opener.at)) {
			escaped = append(escaped, opener)
		}
	}
	if len(escaped) == 0 {
		return fused
	}
	r.b.Truncate(from)
	r.escapedOpeners = escaped
	r.markRuns = r.markRuns[:0]
	r.segments.reset(from)
	fused = r.writeInlineNodes(nodes, prefix, context, spelling, bounded)
	r.escapedOpeners = nil
	return fused
}

// angleOpener is a text `<` written as it is: where it stands in the markdown, and the node and
// offset in its text it is written from.
type angleOpener struct {
	at     int
	node   *Node
	offset int
}

// bareLinkSpan is a URL written bare in a math rendering, before the following markdown is known.
type bareLinkSpan struct {
	from, to int
	node     *Node
}

// autolinkAt reports whether markdown written after a `<` closes it into an autolink, as goldmark
// reads one and CommonMark defines it: an email address or a scheme and its URL, then the `>`.
// Neither holds whitespace, a control character, `<` or `>`, so only the bytes before the first of
// those are read, which a `<` after this one bounds.
func autolinkAt(after []byte) bool {
	end := 0
	for end < len(after) && after[end] > ' ' && after[end] != '<' && after[end] != '>' && after[end] != 0x7f {
		end++
	}
	if end == 0 || end == len(after) || after[end] != '>' {
		return false
	}
	address := after[:end]
	return util.FindURLIndex(address) == end || util.FindEmailIndex(address) == end
}

// rawHTMLParser is the package's inline raw HTML parser (inlineRawHTMLParser), which every reader
// of Parse's reads raw HTML with (inlineParsers), so the writer's scan and the readers read a
// comment, a processing instruction, a declaration, a CDATA section and a closing tag by the one
// parser; an open tag the scan matches against openTagPattern instead.
var rawHTMLParser = inlineRawHTMLParser{parser.NewRawHTMLParser()}

// openTagPattern is an open tag as CommonMark 0.31 and the browser editor's engine (micromark's
// html-text) read one, which is goldmark's pattern with CommonMark's unquoted attribute value: one
// that holds no space, tab, line ending, `"`, `'`, `=`, `<`, `>` or backtick, though it may hold a
// control character goldmark's does not. Every tag goldmark reads matches it.
var openTagPattern = regexp.MustCompile("^<[A-Za-z][A-Za-z0-9-]*" +
	`(?:[\r\n \t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\r\n \t]*=[\r\n \t]*(?:[^"'=<>` + "`" + `\t\n\r ]+|'[^']*'|"[^"]*"))?)*` +
	`(?:[ \t]|(?:\r\n|\n){0,1})*/?>`)

// htmlEndUnasked and htmlEndNone are what a kind's entry in rawHTMLScan.ends holds beside the end
// of a construct: before any ask of that kind, and where the last ask found no closer. The end of
// a construct is never 0.
const (
	htmlEndUnasked = 0
	htmlEndNone    = -1
)

// rawHTMLScan reports whether the markdown a run wrote, from its start at from to the end of
// written, opens inline raw HTML at each text `<` (opensAt), in the order they are written, as
// either goldmark (rawHTMLParser) or the browser editor's engine would read it: an escaped `<`
// reads as text in both, so one that only one of them reads as raw HTML is escaped too. goldmark
// reads less as raw HTML than CommonMark 0.31 and the engine do, so it is asked only for a closing
// tag, a comment, a processing instruction and a CDATA section, which it reads as they do or
// more; an open tag is matched against CommonMark's (openTagPattern), and a declaration, `<!` and
// any ASCII letter where goldmark reads one only after an uppercase letter, is read by the parser
// the readers read one with. It reads the run's lines as the readers do, each later line without
// the prefix written after the line feed (as readsBackUnder takes it off), so a `>` of a quote
// marker closes nothing.
//
// An open or closing tag reads past a `<` only inside a quoted attribute value, which ends at the
// next quote of its kind, so no more than one asked tag is read at any byte per kind of quote, and
// one outside both. A comment, processing instruction, declaration or CDATA section ends at the
// first of its closer (`-->`, `?>`, `>`, `]]>`) after its `<`, which is searched for out to the
// run's end, so one is asked only where the last of its kind asked does not answer for it: a
// later `<` of that kind before the end of the construct that one found ends at the same closer,
// and none after one that found no closer finds one. The scan passes its own counted reader to
// parseWalk so the parser does not have to allocate one for each ask. Each byte is read for at
// most one of each kind, and the run's scan is linear.
type rawHTMLScan struct {
	written []byte
	from    int
	prefix  string
	// lines are the run's lines the reader reads, made at the first ask, the run's lines being
	// one block to the parser; line is the one the last `<` asked about is on.
	lines  text.Segments
	reader walkedLines
	line   int
	// ends is, for each kind rawHTMLCloser tells apart, where the construct its last ask found
	// ends, htmlEndNone where that ask found none, and htmlEndUnasked before any ask.
	ends [htmlCloserKinds]int
}

// opensAt reports whether the markdown written from the `<` at at reads as inline raw HTML to
// goldmark or to the engine; at is after the `<` asked about before.
func (s *rawHTMLScan) opensAt(at int) bool {
	if at+1 >= len(s.written) || !opensAngleConstruct(s.written[at+1]) {
		return false
	}
	if s.reader.Reader == nil {
		s.readLines()
	}
	for s.lines.At(s.line).Stop <= at {
		s.line++
	}
	s.reader.SetPosition(s.line, text.NewSegment(at, s.lines.At(s.line).Stop))
	line, _ := s.reader.Reader.PeekLine()
	kind := rawHTMLCloser(line)
	if kind != htmlNoCloser {
		switch end := s.ends[kind]; {
		case end == htmlEndNone:
			return false
		case end != htmlEndUnasked && at < end:
			// The `<` is before that construct's closer, which holds no `<`.
			return true
		}
	}
	if isASCIILetter(s.written[at+1]) {
		return s.reader.Match(openTagPattern)
	}
	html := rawHTMLParser.parseWalk(nil, &s.reader, nil, kind)
	if kind != htmlNoCloser {
		s.ends[kind] = htmlEndNone
		if html != nil {
			segments := html.(*ast.RawHTML).Segments
			s.ends[kind] = segments.At(segments.Len() - 1).Stop
		}
	}
	return html != nil
}

// readLines makes the run's lines and a reader over them.
func (s *rawHTMLScan) readLines() {
	for start := s.from; start < len(s.written); {
		stop, next := blockLine(s.written, start, s.prefix)
		s.lines.Append(text.NewSegment(start, stop))
		start = next
	}
	s.reader.Reader = text.NewBlockReader(s.written, &s.lines)
}

// blockLine is the line of written that starts at start: where it stops, after its line feed or
// at the end of written, and where the next line's own content begins, past the prefix the
// textblock's later lines are written behind, or past that prefix with its trailing spaces trimmed,
// which the line a trailing line feed opens is written behind (writeInlineText). Both readers of a
// run's lines take that prefix off this way, since the readers read the run without it
// (readsBackUnder, rawHTMLScan).
func blockLine(written []byte, start int, prefix string) (stop, next int) {
	end := bytes.IndexByte(written[start:], '\n')
	if end < 0 {
		return len(written), len(written)
	}
	stop = start + end + 1
	next = stop
	if len(written)-next >= len(prefix) && string(written[next:next+len(prefix)]) == prefix {
		next += len(prefix)
	} else if markers := strings.TrimRight(prefix, " "); len(written)-next >= len(markers) &&
		string(written[next:next+len(markers)]) == markers {
		next += len(markers)
	}
	return stop, next
}

// escapesOpener reports whether the text `<` at offset in node is the next of the openers the run's
// writing escapes (writeInlineRun), which the writing reaches in the order it recorded them.
func (r *renderer) escapesOpener(node *Node, offset int) bool {
	if len(r.escapedOpeners) == 0 || r.escapedOpeners[0].node != node || r.escapedOpeners[0].offset != offset {
		return false
	}
	r.escapedOpeners = r.escapedOpeners[1:]
	return true
}

// escapesBrace reports whether the text `}` at offset in node is the next of the braces the run
// writes `\}` (escapedBraces), which the writing reaches in order.
func (r *renderer) escapesBrace(node *Node, offset int) bool {
	if len(r.escapedBraces) == 0 || r.escapedBraces[0] != (textBrace{node: node, offset: offset}) {
		return false
	}
	r.escapedBraces = r.escapedBraces[1:]
	return true
}

// withEscapedBraces is written, the image node's written alt text or, where resource holds, the
// resource written after node, with a backslash before each of the run's next braces in it
// (escapedBraces). It keeps the writer's spelling and adds only the protective escapes the line
// scan requires, which preserve the value, as they preserve prose text.
func (r *renderer) withEscapedBraces(node *Node, resource bool, written string) string {
	next := func() bool {
		return len(r.escapedBraces) > 0 && r.escapedBraces[0].node == node && r.escapedBraces[0].resource == resource
	}
	if !next() {
		return written
	}
	var out strings.Builder
	out.Grow(len(written) + 1)
	from := 0
	for next() {
		at := r.escapedBraces[0].offset
		out.WriteString(written[from:at])
		out.WriteByte('\\')
		from = at
		r.escapedBraces = r.escapedBraces[1:]
	}
	out.WriteString(written[from:])
	return out.String()
}

// writeInlineNodes writes nodes in spelling for writeInlineRun, recording each text `<` it writes
// as it is (angleOpener).
func (r *renderer) writeInlineNodes(nodes []*Node, prefix string, context inlineContext, spelling runSpelling, bounded map[*Node]bool) (fused bool) {
	escapePipes := context.boundaries.cell
	r.bareLinks = r.bareLinks[:0]
	r.htmlLine = 0
	writing := formulaBoundaries(nodes, context.boundaries, bounded)
	r.escapedBraces, r.explicitWWW = writing.escaped, writing.explicitWWW
	r.lineSlots, r.lineCode, r.slotLineAt = writing.lines, writing.padded, 0
	r.codeFences = writing.fences
	var active inlineMarks
	// base is the marks written open before a text in the order a links-inside writing orders them
	// before it moves a link inside (orderMarks), which can differ from active.
	var base []Mark
	// All space predicates share answers within this writing, including lookahead, lookbehind
	// and the bareHere loop. A retry by writeInlineRun starts a fresh set of answers.
	spaces := inlineSpaceAnswers{nodes: nodes, ends: r.runEnds}
	// spaceRules is whether a mark of spaces or tabs alone takes its own delimiter and flanking
	// references (chooseDelimiters, hasSpaceOnlyDelimiter, closesBeforeAstralPunctuation): not in a
	// formula attention writing, whose attention runs the plan spells as the browser editor's
	// formula writer does (mathAttentionFlanks). That writer replaces its base writer's choices for
	// such a mark (packages/proof-editor/src/formula-writing-setup.ts): writeEdgeWhitespace writes
	// each space or tab at a mark's inner edge as a decimal reference before it plans, so no mark of
	// spaces alone is left, and writeAttentionUnencoded writes strong and emphasis with neither the
	// base handlers' delimiter nor their references. Its stand-ins (serializeKeepingMarkEdgeSpaces in
	// math.ts) keep the base writer's delimiter pass, which runs before both, from reading a mark of
	// spaces or tabs alone at all.
	spaceRules := !context.formulaAttention
	// closeActive closes the marks of active from depth from on, innermost first, after
	// nodes[end-1], the node written under them, and reports whether it closed a mark of spaces or
	// tabs alone written with `_` (chooseDelimiters).
	closeActive := func(from, end int) (underscore bool) {
		separate := spelling.separateAttention && !containsMark(active.marks, "link")
		for depth := len(active.marks) - 1; depth >= from; depth-- {
			mark := active.marks[depth]
			if active.delimiter(depth) == '_' && !writtenWithUnderscore(mark) {
				underscore = true
				r.writeSyntax(underscoreMark(mark))
			} else {
				r.closeInlineMark(mark, nodes[end-1], escapePipes, separate)
			}
		}
		return underscore
	}
	// Text transitions record the closing and opening syntax together; other nodes close it all.
	// With no mark open it writes nothing and records no run.
	closeAll := func(end int) {
		if len(active.marks) == 0 {
			return
		}
		from := r.b.Len()
		closeActive(0, end)
		r.recordMarkRuns(from, r.b.Len())
	}
	position := inlinePosition{atLineStart: context.startsLine, atTextStart: true}
	segment := 0
	for index, n := range nodes {
		if r.err != nil {
			return fused
		}
		switch n.Type {
		case "text", "math_inline":
			var cuts []runCut
			first, textSegment := spelling, segment
			if r.segments != nil {
				cuts = r.segments.cutsIn(index, segment)
				first = r.segments.spellingOf(segment, spelling)
				spelling = r.segments.spellingOf(segment+len(cuts), spelling)
				segment += len(cuts)
			}
			wwwBare := !spelling.angleURLs
			// A www link is written bare only where the character written before it is one a www
			// URL may follow (wwwMayFollow); elsewhere its marks are written again with the link.
			// Every delimiter a mark closes or opens with ends in punctuation, a symbol or a space,
			// which a www URL may follow, so the link is written again only where no mark closed or
			// opened before it: the first writing wrote nothing and changed no state to take back.
			// A bounded www link is among explicitWWW (formulaBoundaries).
			bareHere := wwwBare && !r.explicitWWW[n]
			marks := visibleMarks(n.Marks)
			var next, following inlineMarks
			var nextBase []Mark
			var common, after int
			var flankFirst bool
			for {
				orderedNext, orderedFollowing, orderedBase := r.orderMarks(active.marks, base, r.spelledMarks(n, escapePipes, bareHere, spelling), nodes, index, escapePipes, wwwBare, spelling, context.formulaAttention)
				if spelling.order == marksAsWritten && context.mathMarkers != nil {
					// Both lists are the writer's own copies (spelledMarks), and every later
					// analysis of the run's delimiters reads them, so each written span's opener,
					// closer and the escapes beside them all see its marker.
					orderedNext = withAttentionMarkers(orderedNext, context.mathMarkers[index])
					if index+1 < len(nodes) {
						orderedFollowing = withAttentionMarkers(orderedFollowing, context.mathMarkers[index+1])
					}
				}
				nextBase = orderedBase
				next, following = inlineMarksOf(orderedNext), inlineMarks{marks: orderedFollowing}
				common = sharedMarks(active.marks, next.marks)
				spaces.chooseDelimiters(&next, active, common, index, following.marks, spaceRules && !spelling.starredSpaces)
				after = sharedMarks(next.marks, following.marks)
				// The marks the next text shares with this one keep their delimiters, and a mark
				// it opens is chosen as that text will choose it, for the flanking checks of the run
				// between the two (opensBeforePunctuation, fusesBeforePunctuation, delimiterRunAfter),
				// which only a spelling with flanking, flankingFused or flankingAll makes, never a
				// formula attention writing's (unsharedSpelling). Those checks alone read following's
				// delimiters, so they are set here alone.
				if spelling.flanking || spelling.flankingFused || spelling.flankingAll {
					following = inlineMarksOf(orderedFollowing)
					spaced := !spelling.starredSpaces && index+1 < len(nodes) && after < len(following.marks) && spaces.hasSpaceOnlyDelimiter(index+1)
					var afterFollowing []Mark
					if spaced {
						_, afterFollowing, _ = r.orderMarks(next.marks, nextBase, orderedFollowing, nodes, index+1, escapePipes, wwwBare, spelling, context.formulaAttention)
					}
					spaces.chooseDelimiters(&following, next, after, index+1, afterFollowing, spaced)
				}
				marksFrom := r.b.Len()
				closedUnderscore := closeActive(common, index)
				closed := r.b.Len()
				if fusesRuns(active, next, common) {
					fused = true
					r.segments.fuse(textSegment)
				}
				// A delimiter run the marks just closed, with nothing opened after it, stands
				// before this text's first character.
				afterRun := len(active.marks) != common && len(next.marks) == common && first.flanking ||
					fusesRuns(active, next, common) && writtenWith(next, common, next.delimiter(common)) && first.flankingFused
				// The last two cases write a first character past U+FFFF as a reference
				// (hasSpaceOnlyDelimiter, closesBeforeAstralPunctuation), so only such a character
				// asks them.
				flankFirst = (len(next.marks) == common && closedUnderscore || afterRun && r.closesAfterPunctuation()) && !flankingNeutral(firstRune(n.Text)) ||
					spaceRules && firstRune(n.Text) > 0xffff && (index > 0 && spaces.hasSpaceOnlyDelimiter(index-1) || r.closesBeforeAstralPunctuation(index, active, next, common, &spaces))
				separate := spelling.separateAttention && !containsMark(next.marks, "link")
				for depth := common; depth < len(next.marks); depth++ {
					mark := next.marks[depth]
					if next.delimiter(depth) == '_' && !writtenWithUnderscore(mark) {
						r.writeSyntax(underscoreMark(mark))
					} else {
						r.openInlineMark(mark, nodes, index, spelling.codeAlone, separate)
					}
				}
				r.recordMarkRuns(marksFrom, closed)
				wroteRun := r.b.Len() > marksFrom && r.markRunByte(r.b.Bytes()[r.b.Len()-1])
				flankFirst = flankFirst || first.flankingAll && wroteRun && !flankingNeutral(firstRune(n.Text))
				if first.order == marksAsWritten && context.mathFlanks != nil {
					flankFirst = flankFirst || context.mathFlanks[index]&mathReferenceFirst != 0
				}
				if position.atLineStart && (len(active.marks) != common || len(next.marks) != common) {
					position.afterMarker = true
				}
				if !bareHere || !isBareWWWLink(n, marks, escapePipes) || r.wwwMayFollow() {
					break
				}
				bareHere = false
			}
			// An email link the spelling writes as its address is text outside a link to the escapes.
			hasLink := containsMark(marks, "link") && !(spelling.bareEmails && isBareEmailLink(n, marks))
			active, base = next, nextBase
			if n.Type == "math_inline" {
				// In a table cell each `|` of the source is written `\|`, as GFM writes one in a code
				// span, and the cell's reader takes that backslash out again (unescapeTablePipes).
				r.writeSyntax("$" + escapeTablePipes(MathSource(n), escapePipes) + "$")
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			address := writtenAsAddress(n, marks, escapePipes, r.holdsFormula)
			if address && (isAngleURLLink(n, marks, escapePipes) || spelling.angleURLs || bounded[n] || r.holdsFormula) {
				// An autolink's text is literal to both parsers, so it takes no escape. A document
				// holding a formula writes each address it writes in brackets, as the browser editor
				// does, and one the brackets cannot hold as an explicit link (writtenAsAddress).
				r.writeSyntax("<" + n.Text + ">")
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			// bareURL reports whether this text is a URL the tokenizer reads whole, which is
			// written as its bytes unless the spelling writes it as text with its scheme colon
			// escaped (bareURLColons): the tokenizer then reads no URL there, so a delimiter run
			// written after it stays a delimiter run rather than being read on into the URL, and
			// the transform, which reads the decoded text, links the URL again. An address the
			// branch above leaves is a bare URL (writtenAsAddress, isBareURLLink).
			bareURL := address && literalLength(n.Text) != 0
			if bareURL && !spelling.bareURLColons || bareHere && isBareWWWLink(n, marks, escapePipes) {
				// The tokenizer reads a bare URL's bytes as they are written, a backslash among
				// them, so its text takes no escape either. A www URL begins only after some
				// characters; where its run does not read back, the angleURLs spelling writes it as
				// an explicit link.
				from := r.b.Len()
				r.writeSyntax(n.Text)
				if r.math {
					r.bareLinks = append(r.bareLinks, bareLinkSpan{from: from, to: r.b.Len(), node: n})
				}
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			beforeRun := spelling.flanking && opensBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingFused && fusesBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingAll && delimiterRunAfter(nodes, index, next, following)
			flankLast := beforeRun && !flankingNeutral(lastRune(n.Text)) ||
				spaceRules && index+1 < len(nodes) && lastRune(n.Text) > 0xffff && spaces.hasSpaceOnlyDelimiter(index+1)
			if spelling.order == marksAsWritten && context.mathFlanks != nil {
				flankLast = flankLast || context.mathFlanks[index]&mathReferenceLast != 0
			}
			// The brackets rule follows the marks actually written, not hasLink: an autolink's
			// link mark is stripped above. The verdict itself was taken when the link opened.
			label := labelBracketsNone
			if containsMark(next.marks, "link") {
				label = r.labelBrackets
			}
			// The browser's parser drops a U+FEFF that opens the markdown as a byte-order mark, so a
			// document holding a formula writes one there as its reference, as the browser does.
			flankFirst = flankFirst || r.holdsFormula && r.b.Len() == 0 && prefix == "" && !escapePipes && firstRune(n.Text) == '\uFEFF'
			text := escapeContext{
				footnoteLabels: r.footnoteLabels,
				math:           r.math,
				tableCell:      escapePipes,
				label:          label,
				followed:       index+1 < len(nodes) || len(next.marks) > 0,
				beforeLabel: index+1 < len(nodes) && opensLabel(next.marks, following.marks, after, nodes[index+1]) ||
					spelling.separateAttention && separatorAfter(next.marks, following.marks, after),
				afterFormula: r.math && index > 0 && nodes[index-1].Type == "math_inline",
				heading:      context.boundaries.heading,
				paragraph:    context.paragraph,
				marked:       len(next.marks) > 0,
				opener:       adjacentDelimiter(next.marks[common:]),
				closer:       adjacentDelimiter(next.marks[after:]),
				flankFirst:   flankFirst,
				flankLast:    flankLast,
				cuts:         cuts,
				segment:      textSegment,
			}
			text.spell(first, hasLink, bareURL)
			r.writeInlineText(n, &position, prefix, text)
		case "hardbreak":
			closeAll(index)
			active, base = inlineMarks{}, nil
			// A hard break is a backslash or two spaces before the newline. After text that
			// already ends in a backslash the first form reads as one escaped backslash and a
			// soft break, losing the line break, so the break is written as two spaces there.
			if r.endsWith('\\') {
				r.writeSyntax("  ")
			} else {
				r.writeSyntax("\\")
			}
			r.endLine(true)
			r.writeSyntax("\n" + prefix)
			// Inline HTML right after the break stands at the start of the next line, where HTML
			// on which a reader opens a block of HTML ends the paragraph: the browser editor's
			// parser where micromark opens one, and Go's reader, which keeps goldmark's block
			// parser, where goldmark does as well, and Go's reader refuses either block
			// (ErrBlockHTML). Whether one opens can turn on the whole line, the text after the HTML
			// included: goldmark opens one on `<meta\ta="b">` alone on its line and none on it
			// before more text. So the line is written as it is and judged once it ends
			// (indentHTMLLine): where Go's reader refuses it, it is written four columns past the
			// paragraph's content, where no block opens and the indented code the line would be
			// cannot interrupt a paragraph, so the line stays the paragraph's and both readers take
			// the spaces off it. HTML on which neither reader opens a block, such as `<i>`, stands
			// at the line's start. The browser editor's writer spells the break so too
			// (packages/proof-editor/src/hard-break-before-html.ts). The line is judged only where
			// breakLineHTML holds the HTML: in a paragraph outside a table cell or in a heading of
			// level 1 or 2, which is written setext, its lines as a paragraph's, after a hard break
			// node, which a line feed in text the tree holds is not (writtenLineBreaks).
			if index+1 < len(nodes) && nodes[index+1].Type == "html" && r.breakLineHTML[nodes[index+1]] {
				r.htmlLineAt = r.b.Len()
			}
			position = inlinePosition{atLineStart: true, atTextStart: true, afterLine: true}
		case "image":
			closeAll(index)
			active, base = inlineMarks{}, nil
			image := attrsOf[ImageAttrs](n.Attrs.Core)
			alt := r.withEscapedBraces(n, false, imageAlt(image.Alt.Value(), context))
			r.writeSyntax("![" + alt + "](" + r.withEscapedBraces(n, true, imageResource(image, escapePipes, r.holdsFormula)) + ")")
			position.atLineStart, position.atTextStart = false, false
		case "html":
			closeAll(index)
			active, base = inlineMarks{}, nil
			// HTML right after a text space written as a line ending (writeInlineText) stands at the
			// start of that line, as HTML right after a hard break does, and its line is judged as
			// that one is. Only an HTML node pays for the check, so text and breaks cost no more.
			afterSlot := r.slotLineAt > 0 && r.slotLineAt == r.b.Len()
			if afterSlot {
				r.htmlLineAt = r.slotLineAt
			}
			value := attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value()
			r.writeInlineHTML(escapeTableHTMLPipes(value, escapePipes), prefix, r.breakLineHTML[n] || afterSlot)
			position.atLineStart, position.atTextStart = false, false
		case "footnote_reference":
			closeAll(index)
			active, base = inlineMarks{}, nil
			label := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value()
			r.writeSyntax("[^" + escapeFootnoteLabel(label, r.math) + "]")
			position.atLineStart, position.atTextStart = false, false
		default:
			r.err = fmt.Errorf("%w: cannot render inline %q", ErrSchema, n.Type)
		}
	}
	closeAll(len(nodes))
	r.endLine(false)
	return fused
}

// underscoreMark is the alternate attention spelling, with no string allocation.
func underscoreMark(mark Mark) string {
	if mark.Type == "strong" {
		return "__"
	}
	return "_"
}

// inlineSpaceAnswers belongs to one writeInlineNodes call. The touching interval avoids a scan
// per emoji; the walk memo avoids a span walk per whitespace text for all three spaceOnlyMark callers.
// Nodes and runEnds stay unchanged during that writing.
type inlineSpaceAnswers struct {
	nodes    []*Node
	ends     runEnds
	touching touchingRun
	// A node's slots are its own marks followed by its runEnds marks. Offsets and walks are
	// allocated on the first walk through whitespace, never for a nonblank-only walk.
	offsets []int
	walks   []spaceOnlyWalks
}

type spaceOnlyWalkAnswer uint8

const (
	spaceWalkUnasked spaceOnlyWalkAnswer = iota
	spaceWalkBlank
	spaceWalkOther
)

type spaceOnlyWalks struct {
	before, after spaceOnlyWalkAnswer
}

// prepareWalks allocates one flat memo for this writing, with no allocation per node or query.
func (spaces *inlineSpaceAnswers) prepareWalks() {
	if spaces.offsets != nil {
		return
	}
	spaces.offsets = make([]int, len(spaces.nodes))
	slots := 0
	for index, node := range spaces.nodes {
		spaces.offsets[index] = slots
		slots += len(node.Marks) + len(spaces.ends[node])
	}
	spaces.walks = make([]spaceOnlyWalks, slots)
}

// markSlot uses the same identity as containsSameMark, including attributes, not just mark type.
// Only a backward walk accepts runEnds. Duplicate equal marks always select the first slot.
func (spaces *inlineSpaceAnswers) markSlot(index int, mark Mark, backward bool) int {
	node := spaces.nodes[index]
	for slot, held := range node.Marks {
		if sameMark(held, mark) {
			return slot
		}
	}
	if backward {
		for slot, held := range spaces.ends[node] {
			if sameMark(held, mark) {
				return len(node.Marks) + slot
			}
		}
	}
	return -1
}

func (spaces *inlineSpaceAnswers) walkAnswer(index, slot, direction int) *spaceOnlyWalkAnswer {
	walk := &spaces.walks[spaces.offsets[index]+slot]
	if direction < 0 {
		return &walk.before
	}
	return &walk.after
}

// spaceOnlyWalk is spaceOnlyMark's walk in one direction: -1 accepts own marks or runEnds, and +1
// accepts own marks alone. It stops at a missing mark, a nonblank node or an answer already known
// in that direction. Every blank slot passed has that same answer, which the fill loop after the
// walk writes into each. Each slot is filled once per direction, regardless of query order; later
// lookups, including a touching-run scan before or after lookahead, stop at the memo.
func (spaces *inlineSpaceAnswers) spaceOnlyWalk(index int, mark Mark, direction int) bool {
	at := index
	answer := spaceWalkBlank
	for at >= 0 && at < len(spaces.nodes) {
		slot := spaces.markSlot(at, mark, direction < 0)
		if slot < 0 {
			break
		}
		if spaces.offsets != nil {
			if known := *spaces.walkAnswer(at, slot, direction); known != spaceWalkUnasked {
				answer = known
				break
			}
		}
		node := spaces.nodes[at]
		if node.Type != "text" || node.Text == "" || !blankText(node.Text) {
			answer = spaceWalkOther
			break
		}
		spaces.prepareWalks()
		at += direction
	}
	for fill := index; fill != at; fill += direction {
		slot := spaces.markSlot(fill, mark, direction < 0)
		*spaces.walkAnswer(fill, slot, direction) = answer
	}
	return answer == spaceWalkBlank
}

// spaceOnlyMark reports whether the whole contiguous span of mark around nodes[index] holds
// only spaces or tabs, including texts carrying other marks inside it. It stops at the first
// node of the span that holds anything else, on either side of nodes[index]. A text before
// nodes[index] that asWritten merged from runs whose markers differ carries the first run's
// marks, and its end, which touches the text after it, the last run's (runEnds): mark continues
// into it where either holds mark, as where the stored tree's last run holds the mark it carries
// on into a space.
func (spaces *inlineSpaceAnswers) spaceOnlyMark(index int, mark Mark) bool {
	return spaces.spaceOnlyWalk(index-1, mark, -1) && spaces.spaceOnlyWalk(index, mark, 1)
}

// hasSpaceOnlyDelimiter identifies the neighbour whose encoded whitespace requires punctuation
// outside its delimiter too. An astral neighbour is encoded whole because the browser's flanking
// check otherwise classifies just one UTF-16 unit, unlike Go's rune-based check.
func (spaces *inlineSpaceAnswers) hasSpaceOnlyDelimiter(index int) bool {
	for _, mark := range spaces.nodes[index].Marks {
		if markDelimiter(mark) != 0 && spaces.spaceOnlyMark(index, mark) {
			return true
		}
	}
	return false
}

// touchingRun keeps the last interval and spaceOnlyText answer that writeInlineNodes asked for.
// first is inclusive and end exclusive; the zero value holds no node. Nodes and runEnds do not
// change during a writing, so every index in the interval has the same answer.
type touchingRun struct {
	first, end int
	holds      bool
}

// touchingMarksHoldSpaceOnlyText reports whether the run of touching marked texts around
// nodes[index] holds a text of spaces or tabs alone (spaceOnlyText): the adjacent texts each under
// a strong, emphasis or strikethrough mark, nodes[index] among them, with no unmarked text and no
// other node between them. spaces belongs to this writeInlineNodes call. An index inside its
// touching bounds reuses that answer; an index outside them classifies the next interval.
// Lookups advance through the node slice; a repeat at the same index in the bareHere loop reads
// the same interval. A writeInlineRun retry is a new writing, with fresh interval and span answers.
func (spaces *inlineSpaceAnswers) touchingMarksHoldSpaceOnlyText(index int) bool {
	nodes, touching := spaces.nodes, &spaces.touching
	if touching.first <= index && index < touching.end {
		return touching.holds
	}
	marked := func(at int) bool {
		return nodes[at].Type == "text" && hasDelimiterMark(nodes[at].Marks)
	}
	if !marked(index) {
		return false
	}
	first, end := index, index+1
	for first > 0 && marked(first-1) {
		first--
	}
	for end < len(nodes) && marked(end) {
		end++
	}
	holds := false
	for at := first; at < end && !holds; at++ {
		holds = spaces.spaceOnlyText(at)
	}
	*touching = touchingRun{first: first, end: end, holds: holds}
	return holds
}

// spaceOnlyText reports whether nodes[index] is a text of spaces or tabs alone that one of its
// marks holds alone (spaceOnlyMark), or that stands first or last in the run of one of its marks
// beside a node that carries a mark it lacks. These are the whole-mark and beside-another-mark
// tests of the space-only-text shape that gen/compare-writers.ts takes out of a block
// (neutralizeSpaces), so a space between words inside all its marks' runs is not one. The node
// before nodes[index] touches it with its end, which carries the last run's marks where asWritten
// merged it from runs whose markers differ (runEnds).
func (spaces *inlineSpaceAnswers) spaceOnlyText(index int) bool {
	nodes := spaces.nodes
	node := nodes[index]
	if node.Type != "text" || node.Text == "" || !blankText(node.Text) {
		return false
	}
	var before, after []Mark
	if index > 0 {
		before = nodes[index-1].Marks
		if end, merged := spaces.ends[nodes[index-1]]; merged {
			before = end
		}
	}
	if index+1 < len(nodes) {
		after = nodes[index+1].Marks
	}
	beside := carriesOtherMark(before, node.Marks) || carriesOtherMark(after, node.Marks)
	for _, mark := range node.Marks {
		if spaces.spaceOnlyMark(index, mark) || beside && (!containsSameMark(before, mark) || !containsSameMark(after, mark)) {
			return true
		}
	}
	return false
}

// carriesOtherMark reports whether marks holds a mark that held does not.
func carriesOtherMark(marks, held []Mark) bool {
	for _, mark := range marks {
		if !containsSameMark(held, mark) {
			return true
		}
	}
	return false
}

// closesBeforeAstralPunctuation reports whether the text nodes[index] begins with a character past
// U+FFFF that Go's reader counts as punctuation, such as an emoji or a flag, right after a
// delimiter run that closes marks of active past common with whitespace or punctuation before it
// (closesAfterPunctuation), where no mark of next past common opens with another delimiter between
// the run and the character, inside a run of touching marked texts that holds a text of spaces or
// tabs alone (touchingMarksHoldSpaceOnlyText). Go's reader lets the run close before the
// character. The browser reads one UTF-16 unit of it, which its flanking check counts as neither
// whitespace nor punctuation, so the run cannot close there unless a `*`, `_` or `~` stands before
// it, beside which micromark lets a run close. Written as one character reference, the character
// is punctuation to both readers. An italic over a space and the bold text after it is one such
// run: it is closed after the space and opened again inside the bold, and though the italic's
// whole span holds more than spaces (spaceOnlyMark), the space begins the italic's run beside the
// bold text, which carries a mark it lacks (spaceOnlyText). The rule reaches only a run that holds
// such a text, as gen/compare-writers.ts's space-only-text shape counts one: in a run of marks
// that all hold words, such as bold `!` and an italic emoji, or one whose only space stands
// between words inside all its marks' runs, the character is written as itself. spaces keeps the
// interval and mark-span answers for this writing (inlineSpaceAnswers).
func (r *renderer) closesBeforeAstralPunctuation(index int, active, next inlineMarks, common int, spaces *inlineSpaceAnswers) bool {
	first := firstRune(spaces.nodes[index].Text)
	if first <= 0xffff || !flankingNeutral(first) || common == len(active.marks) || !r.closesAfterPunctuation() {
		return false
	}
	written := r.b.Bytes()
	run := written[len(written)-1]
	start := len(written) - 1
	for start > 0 && written[start-1] == run {
		start--
	}
	if start > 0 && (written[start-1] == '*' || written[start-1] == '_' || written[start-1] == '~') {
		return false
	}
	return writtenWith(next, common, run) && spaces.touchingMarksHoldSpaceOnlyText(index)
}

// endLine judges the line just written when its text began with a lineCandidate: the character is
// escaped when the parser reads the line, markers and hard break included, as something other than
// it reads with the character escaped (lineReadsAsText), or when it is a `<` the engine opens an
// HTML block at (htmlBlockStart), as written out to the line's end across the run's later nodes,
// which goldmark can read as a paragraph. A lone `:::` at the prefix of the typed block around it
// closes that block, which the line read on its own cannot show. A line the textblock goes on past,
// at a line ending in its text or a hard break (continues), is judged with a line of text after
// it: a task marker opens a list item only where the paragraph goes on. A paragraph's colon is
// escaped, too, where the browser editor's reading refuses its line (refusedByTheBrowserReading).
// A line inline HTML opens after a hard break is judged first, as a whole (indentHTMLLine). A line
// right after a line of inline HTML that needs the paragraph above it (htmlLine) is read after that
// line as written, in its containers, behind a paragraph line no table heads (htmlProbeHead): that
// line may stand four columns in or continue its containers lazily, which no reading of the lines
// without their containers' prefix keeps.
func (r *renderer) endLine(continues bool) {
	r.indentHTMLLine()
	candidate := r.heldLineStart
	if candidate == nil {
		return
	}
	r.heldLineStart = nil
	written := r.b.Bytes()
	lineFrom := markdownLineStart(written, candidate.at)
	line := string(written[lineFrom:])
	width := utf8.RuneLen(candidate.char)
	escape := escaped(candidate.char)
	refused := candidate.paragraph && candidate.char == ':' && r.refusedByTheBrowserReading(written, lineFrom, candidate)
	if !refused && (!candidate.closesTyped || !closesTypedBlock(line, candidate.prefix)) {
		readFrom, before := lineFrom, ""
		if candidate.afterLine && lineFrom > 0 {
			readFrom = markdownLineStart(written, lineFrom-1)
			before = string(written[readFrom:lineFrom])
		}
		offset := candidate.at - lineFrom
		judged, rewritten := line, line[:offset]+escape+line[offset+width:]
		if continues {
			judged, rewritten = judged+"\nx", rewritten+"\nx"
		}
		htmlBlock := candidate.char == '<' && candidate.firstOnLine && htmlBlockStart(line[offset:], candidate.afterLine)
		var reads bool
		switch {
		case htmlBlock:
		case readFrom != lineFrom && readFrom == r.htmlLine && r.htmlLine > 0:
			head := r.htmlProbeHead() + "\n" + before
			reads = slices.Equal(blockKinds(head+judged), blockKinds(head+rewritten))
		default:
			var footnote string
			if readFrom == r.footnoteLineAt && r.footnoteLabel != "" {
				footnote = r.footnoteLabel
			}
			reads = lineReadsAsText(before, judged, rewritten, candidate.prefix, footnote)
		}
		if reads {
			return
		}
	}
	tail := line[candidate.at-lineFrom+width:]
	r.b.Truncate(candidate.at)
	r.b.WriteString(escape)
	r.b.WriteString(tail)
	r.shiftOffsets(candidate.at, len(escape)-width)
}

// shiftOffsets moves by bytes each offset the inline run being written recorded past after - a
// text `<` (openers), a bare URL span (bareLinks), a mark's delimiter run (markRuns), and recorded
// cuts (runSegments.shift) - where the writer wrote by more bytes at after. Each is recorded in
// writing order, so those past after are the last ones recorded.
func (r *renderer) shiftOffsets(after, by int) {
	for index := len(r.openers) - 1; index >= 0 && r.openers[index].at > after; index-- {
		r.openers[index].at += by
	}
	for index := len(r.bareLinks) - 1; index >= 0 && r.bareLinks[index].from > after; index-- {
		r.bareLinks[index].from += by
		r.bareLinks[index].to += by
	}
	for index := len(r.markRuns) - 1; index >= 0 && r.markRuns[index].start > after; index-- {
		r.markRuns[index].start += by
		r.markRuns[index].end += by
	}
	r.segments.shift(after, by)
}

// refusedByTheBrowserReading reports whether Go's reading of a paragraph line as the browser
// editor's parser reads it refuses the line just written, whose text the held colon at
// candidate.at opens past the whitespace before it (paragraphDirectiveReason, browserLineReason).
// That reading reads a paragraph's first line from where the paragraph's text starts, and a later
// line from its start, a quote's marker included. To that reading a task item's paragraph's text
// starts with the item's checkbox, which opens no directive, so a candidate on the first line, the
// one the checkbox stands on, is never refused.
func (r *renderer) refusedByTheBrowserReading(written []byte, lineFrom int, candidate *lineCandidate) bool {
	readFrom := lineFrom
	if !candidate.afterLine {
		if r.checkboxEnd > lineFrom {
			return false
		}
		readFrom = r.textFrom
	}
	opening := bytes.TrimLeftFunc(written[readFrom:], jsWhitespace)
	if len(written)-len(opening) != candidate.at {
		return false
	}
	_, refused := browserLineReason(string(opening))
	return refused
}

// Link labels suppress padding because nested empty links would become literal text.
func (r *renderer) writeAttentionDelimiter(mark Mark, separate bool) {
	separate = separate && attentionMark(mark)
	if separate {
		r.writeSyntax("[]()")
	}
	r.writeSyntax(openMark(mark))
	if separate {
		r.writeSyntax("[]()")
	}
}

func (r *renderer) openInlineMark(mark Mark, nodes []*Node, index int, alone, separate bool) {
	if mark.Type == "link" {
		r.labelBrackets = linkLabelBrackets(linkLabel(nodes, index, mark))
	}
	if mark.Type != "inlineCode" {
		r.writeAttentionDelimiter(mark, separate)
		return
	}
	if alone {
		nodes, index = nodes[index:index+1], 0
	}
	r.inlineCodeFence, r.inlineCodePadded = inlineCodeFence(nodes, index)
	if fence := r.codeFences[nodes[index]]; fence != "" {
		r.inlineCodeFence = fence
	}
	r.writeSyntax(r.inlineCodeFence)
	if len(r.lineCode) > 0 && r.lineCode[0] == nodes[index] {
		// The span's value stands after a line ending, which the text writer writes, and before a
		// space: the two are the padding both readers take off it (lineCode).
		r.inlineCodePadded = true
	} else if r.inlineCodePadded {
		r.writeSyntax(" ")
	}
}

// closeInlineMark writes what closes mark after last, the node written under it: a link's resource
// (linkResource), with a backslash before each brace in it the line scan keeps from closing a
// held group (formulaBoundaries), a code span's fence, or the delimiter that opened another mark.
func (r *renderer) closeInlineMark(mark Mark, last *Node, escapePipes, separate bool) {
	switch mark.Type {
	case "link":
		r.writeSyntax("](" + r.withEscapedBraces(last, true, linkResource(mark, escapePipes, r.holdsFormula)) + ")")
	case "inlineCode":
		if r.inlineCodePadded {
			r.writeSyntax(" ")
		}
		r.writeSyntax(r.inlineCodeFence)
		r.inlineCodeFence = ""
		r.inlineCodePadded = false
	default:
		r.writeAttentionDelimiter(mark, separate)
	}
}

func inlineCodeFence(nodes []*Node, index int) (string, bool) {
	var content strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" || !HasMark(node, "inlineCode") {
			break
		}
		content.WriteString(node.Text)
	}
	value := content.String()
	return codeSpanFence(value), inlineCodePadding(value)
}

// codeSpanFence is the fence the writer writes around a code span whose text is value: one
// backtick more than its longest run of them, so no run inside closes it.
func codeSpanFence(value string) string {
	return strings.Repeat("`", longestRun(value, '`')+1)
}

// boundaryCodeFence prefers a free one- or two-backtick run, neither of which can open a fenced
// code block when a boundary slot starts the span's line. If neither is free, use the ordinary
// fence. Only code spans using a boundary slot take this spelling; base grammar stays unchanged.
func boundaryCodeFence(value string) string {
	longest, short := 0, uint8(0)
	for at := 0; at < len(value); {
		if value[at] != '`' {
			at++
			continue
		}
		start := at
		for at < len(value) && value[at] == '`' {
			at++
		}
		width := at - start
		longest = max(longest, width)
		if width <= 2 {
			short |= 1 << (width - 1)
		}
	}
	if short&1 == 0 {
		return "`"
	}
	if short&2 == 0 {
		return "``"
	}
	return strings.Repeat("`", longest+1)
}

// inlineCodePadding reports whether a code span's text is written with a space inside each
// backtick fence: text that begins or ends with a backtick, and text the parser would take a
// space or a line ending off each end of (codeSpanPadded).
func inlineCodePadding(value string) bool {
	if strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") {
		return true
	}
	return codeSpanPadded(value)
}

// takesCodeLineIndent reports whether the containers around a code span would take columns off the
// whitespace its later line, the first of rest, opens with, were the line written as it is, without
// their prefix, as it is everywhere else: outermost first, each list item and footnote definition
// takes its own columns while that whitespace reaches them, until a quote, which the line does not
// continue, so the rest of the line is the paragraph's, whitespace and all. Where one would, the
// line is written behind the prefix, which the containers take instead.
func (r *renderer) takesCodeLineIndent(rest string) bool {
	whitespace := len(rest) - len(strings.TrimLeft(rest, " \t"))
	columns, taken, from := columnOf([]byte(rest[:whitespace])), 0, 0
	for _, container := range r.scopes {
		width := len(container.prefix) - from
		from = len(container.prefix)
		switch container.node.Type {
		case "blockquote":
			return taken > 0
		case "list_item", "footnote_definition":
			if columns-taken < width {
				return taken > 0
			}
			taken += width
		}
	}
	return taken > 0
}

// codeLineOpensHTML reports whether a code span's later line, the first of rest, holds one
// complete HTML tag and nothing else, which written without its containers' prefix would be a
// lazy continuation line holding a block of HTML of kind 7 (htmlFlowKind). CommonMark lets no
// block of that kind interrupt a paragraph, and goldmark and the browser editor's copy of the
// construct both obey that on a lazy line as on any other
// (packages/proof-editor/src/html-flow.ts), so either reader reads the line as the paragraph's
// and the code's with the prefix or without it. Upstream micromark opens a block there, as the
// browser's engine did before this change, and such a reader ends the paragraph, the containers
// around it and the code with it: writing the prefix makes the stored bytes read the same there
// too, at no cost here, since the containers take the prefix off the code's text again. A line
// the span's closing backticks end holds them after the tag, which opens no block.
func codeLineOpensHTML(rest string) bool {
	line, _, whole := strings.Cut(rest, "\n")
	if !whole || !strings.HasPrefix(strings.TrimLeft(line, " \t"), "<") {
		return false
	}
	return htmlFlowKind(line, 0) == ast.HTMLBlockType7
}

func (r *renderer) writeSyntax(value string) {
	r.b.WriteString(value)
}

func (r *renderer) endsWith(char byte) bool {
	rendered := r.b.Bytes()
	return len(rendered) > 0 && rendered[len(rendered)-1] == char
}

func (r *renderer) writeText(value string) {
	r.b.WriteString(value)
}

// withLineSlots is node's text with the run's next line slots, the first of which stands in it,
// written as line endings. Their offsets do not move: a space and a line feed are each one byte.
// The text writer's usual escapes protect neighbouring whitespace and a backslash that would make
// the break hard.
func (r *renderer) withLineSlots(node *Node) string {
	var value strings.Builder
	value.Grow(len(node.Text))
	written := 0
	for len(r.lineSlots) > 0 && r.lineSlots[0].node == node {
		at := r.lineSlots[0].offset
		value.WriteString(node.Text[written:at])
		value.WriteByte('\n')
		written = at + 1
		r.lineSlots = r.lineSlots[1:]
	}
	value.WriteString(node.Text[written:])
	return value.String()
}

// leadingMarkReference is what the renderer writes for a U+FEFF of a text where it would be the
// rendering's first character (writeInlineText): a character reference, which a whole text's
// reader reads as the character, where it drops a U+FEFF written as itself.
const leadingMarkReference = "&#xFEFF;"

// leadingMarkReferences are each reference the renderer writes for a U+FEFF of a text where it
// would be the rendering's first character: leadingMarkReference, and, in a document holding a
// formula, the decimal reference its flanking writes (flankFirst).
var leadingMarkReferences = []string{leadingMarkReference, numericEntity('\uFEFF')}

func (r *renderer) writeInlineText(node *Node, position *inlinePosition, prefix string, context escapeContext) {
	// One switch decides a text's kind, so a text that holds no line slot pays nothing for them.
	value := node.Text
	switch {
	case HasMark(node, "inlineCode"):
		// A code span's text is written as it is; a line feed in it still ends a line. In a table
		// cell each pipe is written `\|`, which both parsers read back as the code's pipe. Code
		// holding an odd run of backslashes before a pipe has no spelling there, and tableRow takes
		// each such pipe out of the code before it reaches here (codePipesOutOfCode).
		value = escapeTablePipes(node.Text, context.tableCell)
		// A span whose value stands after a line ending (lineCode) writes that line ending first,
		// and the textblock's prefix after it, as a hard break's next line stands behind it: the
		// value opens with no whitespace for a container to take in the prefix's place
		// (codeStartsLine).
		padLine := len(r.lineCode) > 0 && r.lineCode[0] == node
		if padLine {
			value = "\n" + value
			r.lineCode = r.lineCode[1:]
		}
		endsLine := false
		for {
			lineEnd := strings.IndexByte(value, '\n')
			if lineEnd < 0 {
				break
			}
			r.writeText(value[:lineEnd])
			r.endLine(true)
			r.writeText(value[lineEnd : lineEnd+1])
			value = value[lineEnd+1:]
			if padLine || r.takesCodeLineIndent(value) || codeLineOpensHTML(value) {
				r.writeSyntax(prefix)
			}
			padLine = false
			endsLine, position.afterLine = value == "", true
		}
		r.writeText(value)
		position.atLineStart = endsLine
		position.atTextStart = position.atLineStart
		return
	case len(r.lineSlots) > 0 && r.lineSlots[0].node == node:
		value = r.withLineSlots(node)
	}
	context.scan = newForwardScan(value)
	segmentStart := 0
	lineStart, textLineStart := -1, -1
	if position.atLineStart {
		lineStart = 0
	}
	if position.atTextStart {
		textLineStart = 0
	}
	for byteOffset, char := range value {
		if len(context.cuts) > 0 && context.cuts[0].offset == byteOffset {
			context.segment++
			r.segments.cutAt(r.b.Len()+byteOffset-segmentStart, context.segment, &context)
			context.cuts = context.cuts[1:]
		}
		width := utf8.RuneLen(char)
		context.textLineStart = textLineStart
		context.afterMarker = position.afterMarker
		escape := needsInlineEscape(value, byteOffset, char, context) || char == '<' && r.escapesOpener(node, byteOffset) || char == '}' && r.escapesBrace(node, byteOffset)
		if lineStart >= 0 && r.heldLineStart == nil {
			switch lineStartOf(value, lineStart, byteOffset, char, escape, context.paragraph) {
			case lineStartEscaped:
				escape = true
				lineStart = -1
			case lineStartHeld:
				r.holdLineStart(value[segmentStart:byteOffset], char, position, prefix, byteOffset == lineStart, context.paragraph)
				segmentStart = byteOffset
				lineStart = -1
			case lineStartAsIs:
				lineStart = -1
			}
		}
		// A formula's closing `$` followed by a digit does not close it, so a text written right
		// after a formula's closing `$`, no mark syntax between, writes its first digit as a
		// reference. A text dollar right before a formula's opener is escaped as any other is
		// (`\$$x$`): a dollar written as an escape keeps no following `$` from opening a formula.
		flank := byteOffset == 0 && (context.flankFirst || context.afterFormula && r.endsWith('$') && char >= '0' && char <= '9') ||
			byteOffset+width == len(value) && context.flankLast
		if flank {
			// A character reference is punctuation to the flanking rules, where the letter or
			// digit it stands for keeps the delimiter run beside it from opening or closing. A
			// literal backslash written right before it escapes its `&`, so that the writing never
			// reads back, unless the spelling writes that backslash `\\` (pairBackslash).
			r.writeText(value[segmentStart:byteOffset])
			if context.pairBackslash && escapedByBackslashes(r.b.Bytes(), r.b.Len()) {
				r.writeSyntax(`\`)
			}
			r.writeSyntax(numericEntity(char))
			segmentStart = byteOffset + width
		} else if escape {
			r.writeText(value[segmentStart:byteOffset])
			r.writeSyntax(textEscape(char, context.tildeBackslash))
			segmentStart = byteOffset + width
		} else {
			// One switch for the two characters left, so a character that is neither costs the one
			// comparison it cost before either was read here.
			switch char {
			case '\ufeff':
				if r.b.Len()+byteOffset-segmentStart == 0 {
					// A whole text's reader drops the U+FEFF it starts with as a byte order mark
					// (text.WithoutLeadingMark), as the browser editor's parser does, so a U+FEFF of
					// the text that would be the markdown's first byte is written as the reference
					// `&#xFEFF;`, which that reader reads back as the character. Every spelling of the
					// run writes it from the same byte (inlineWithEscapes), so each writes it so, and
					// the run's read-back, which drops no U+FEFF (readsBackUnder), reads the character
					// too. A U+FEFF anywhere else is written as it is: no reader drops it there.
					r.writeSyntax(leadingMarkReference)
					segmentStart = byteOffset + width
				}
			case '<':
				r.openers = append(r.openers, angleOpener{at: r.b.Len() + byteOffset - segmentStart, node: node, offset: byteOffset})
			}
		}
		lineEnd := char == '\n'
		if lineEnd {
			r.writeText(value[segmentStart:byteOffset])
			r.endLine(true)
			if node.Text[byteOffset] == ' ' {
				// A space written as a line ending (withLineSlots): the next line stands behind the
				// textblock's prefix, as a hard break's next line does.
				r.writeSyntax("\n" + prefix)
				r.slotLineAt = r.b.Len()
			} else {
				r.writeText("\n")
				// A line feed in a paragraph's or a heading's text reaches here only where nothing but
				// whitespace follows it to the textblock's end (asWritten), so the line it opens holds
				// no text. Written without its containers' prefix, that line is empty, which ends a
				// quote around it: the next line the quote writes then opens a second quote, or code.
				// So it is written behind the prefix with its trailing spaces trimmed, as every blank
				// line between blocks is (blocks, itemBlocks), which is nothing outside a quote and the
				// quote's markers inside one, as the browser editor's writer writes that line. A table
				// cell's text is one row and takes no prefix.
				if !context.tableCell {
					r.writeSyntax(strings.TrimRight(prefix, " "))
				}
			}
			segmentStart = byteOffset + width
			lineStart, textLineStart = byteOffset+width, byteOffset+width
			position.afterLine = true
		}
		position.atLineStart = lineEnd
		position.atTextStart = lineEnd
		position.afterMarker = false
	}
	r.writeText(value[segmentStart:])
}

func markdownLineStart(written []byte, offset int) int {
	for index := offset - 1; index >= 0; index-- {
		if written[index] == '\n' {
			return index + 1
		}
	}
	return 0
}

func (r *renderer) holdLineStart(before string, char rune, position *inlinePosition, prefix string, first, paragraph bool) {
	r.writeText(before)
	typed := r.scope().typed
	r.heldLineStart = &lineCandidate{
		at:          r.b.Len(),
		char:        char,
		afterLine:   position.afterLine,
		firstOnLine: first && !position.afterMarker && r.checkboxEnd <= markdownLineStart(r.b.Bytes(), r.b.Len()),
		closesTyped: typed != nil && (typed.prefix == prefix || typed.colons == 3 && typedFenceReach(typed.prefix, prefix)),
		prefix:      prefix,
		paragraph:   paragraph,
	}
}
