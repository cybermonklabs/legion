package pmdoc

import "github.com/yuin/goldmark/util"

// A document holding a formula writes its attention boundaries so that both readers, Go's
// (Goldmark's character classes) and the browser editor's (micromark's), read every strong and
// emphasis mark back (mathAttentionFlanks). Each component of boundaries is one transaction. Its
// closure of references by both readers' letters, with the writer's own markers, stands only once
// every junction the component owns, and each edge of the run its spans reach, holds in both
// readers' own classes (closeBoth, settle). Where it does not, the component tries the standard
// alternate markers, written spans of strong with `_` and emphasis with `*`, then strong with `*`
// and emphasis with `_` (mathPalettes), each with a closure of references of its own that the
// same check settles. These are spellings, never document attributes: a mark's stored marker stays
// out of the writing, and the choice lives in the writer's own copies of each text's marks
// (withAttentionMarkers). The browser's flankFusedRuns
// (packages/proof-editor/src/fused-delimiter-runs.ts) makes the same choices in the same order.

// mathMarkers is which attention marks of one node of a run a document holding a formula writes
// with `_`: the whole of each such mark's written span.
type mathMarkers uint8

const (
	mathStrongUnderscore mathMarkers = 1 << iota
	mathEmphasisUnderscore
)

// mathPalettes is the order a component tries the alternate markers in after the writer's own,
// `*` for both: strong with `_` and emphasis with `*`, then strong with `*` and emphasis with `_`.
// A palette changes only the spans of its own kind, the mark type of mathMarkerTypes at the same
// index.
var mathPalettes = [...]mathMarkers{mathStrongUnderscore, mathEmphasisUnderscore}

// mathMarkerTypes is the mark type each palette of mathPalettes writes with `_`.
var mathMarkerTypes = [len(mathPalettes)]string{"strong", "emphasis"}

// mathRetry is which fallbacks mathAttentionFlanks tries, beside the closure by Goldmark's letters
// alone, for a component whose transaction by both readers' letters fails (closeBoth): the
// alternate markers (mathPalettes) before that closure, and the closure by micromark's letters
// alone after it.
type mathRetry uint8

const (
	mathRetryMarkers mathRetry = 1 << iota
	mathRetryMicromark
)

// mathAttentionPlan is how a document holding a formula writes one textblock's attention
// boundaries (mathAttentionFlanks): each node's edges written as references, each node's marks
// written with `_`, nil where every span keeps `*`, whether a component keeps a reference of the
// closure by Goldmark's letters alone, which no browser writes and which only a read-back can
// show to hold, and whether the textblock holds strong or emphasis at all, so that a run with no
// boundary between two nodes to plan is still read back whole.
type mathAttentionPlan struct {
	references []mathEdges
	markers    []mathMarkers
	fallback   bool
	attention  bool
}

// underscoreMarker is the attributes of a strong or emphasis mark that the writer writes with `_`
// (withAttentionMarkers): the mark's own attributes, compared as they compare, so that a written
// span stays one span and two spans stay two. It stands only in the writer's own copies of a
// text's marks, never in a node.
type underscoreMarker struct{ core CoreMarkAttrs }

func (m underscoreMarker) equalMark(other CoreMarkAttrs) bool {
	written, ok := other.(underscoreMarker)
	if !ok {
		return false
	}
	a, b := m.core, written.core
	if a == nil {
		a, b = b, a
	}
	return a == nil || a.equalMark(b)
}

// withAttentionMarkers is marks, the writer's own fresh copy of a text's written marks, with each
// strong and emphasis mark that markers names written with `_`.
func withAttentionMarkers(marks []Mark, markers mathMarkers) []Mark {
	if markers == 0 {
		return marks
	}
	for index, mark := range marks {
		if mark.Type == "strong" && markers&mathStrongUnderscore != 0 || mark.Type == "emphasis" && markers&mathEmphasisUnderscore != 0 {
			marks[index].Attrs.Core = underscoreMarker{mark.Attrs.Core}
		}
	}
	return marks
}

// writtenWithUnderscore reports whether mark is written with `_` (withAttentionMarkers).
func writtenWithUnderscore(mark Mark) bool {
	_, underscore := mark.Attrs.Core.(underscoreMarker)
	return underscore
}

// attentionClass is how a reader's attention flanking classifies a character beside a delimiter
// run: a letter, whitespace, or punctuation or a symbol.
type attentionClass uint8

const (
	attentionLetter attentionClass = iota
	attentionSpace
	attentionPunct
)

// attentionClasses is which reader's classes an emphasisParser judges a run's flanking by:
// Goldmark's, by the whole code point, which every reader of Parse's uses, or micromark's, by one
// UTF-16 unit, which only the writer's read-back of alternate markers uses
// (browserAttentionMarkdown).
type attentionClasses uint8

const (
	goldmarkClasses attentionClasses = iota
	micromarkClasses
)

// goldmarkClass is the class Goldmark gives char (util.IsSpaceRune, util.IsPunctRune): the whole
// code point.
func goldmarkClass(char rune) attentionClass {
	switch {
	case util.IsSpaceRune(char):
		return attentionSpace
	case util.IsPunctRune(char):
		return attentionPunct
	}
	return attentionLetter
}

// micromarkClass is the class micromark's classifyCharacter gives the UTF-16 unit of char beside
// a run: whitespace as JavaScript's `\s` (literalEnd), punctuation or a symbol inside the Basic
// Multilingual Plane (literalPunctuation), and a letter otherwise, as each surrogate of a
// character outside it is.
func micromarkClass(char rune) attentionClass {
	switch {
	case literalEnd(char):
		return attentionSpace
	case literalPunctuation(char):
		return attentionPunct
	}
	return attentionLetter
}

// flanksByClass is flanks by classes: whether a run between before and after is left-flanking,
// so it can open, and right-flanking, so it can close.
func flanksByClass(before, after attentionClass) (canOpen, canClose bool) {
	canOpen = after != attentionSpace && (after != attentionPunct || before != attentionLetter)
	canClose = before != attentionSpace && (before != attentionPunct || after != attentionLetter)
	return canOpen, canClose
}

// attentionRunHolds reports whether a run of char, `*` or `_`, between characters of the classes
// before and after can open where opens and close where closes, as editorRules and micromark
// judge it: by its flanking, widened by a `*`, `_` or `~` of mark syntax on either side
// (beforeMarker, afterMarker), and for `_` by underscoreRule.
func attentionRunHolds(char byte, opens, closes bool, before, after attentionClass, beforeMarker, afterMarker bool) bool {
	canOpen, canClose := flanksByClass(before, after)
	canOpen, canClose = underscoreRule(char, canOpen || afterMarker, canClose || beforeMarker, before != attentionLetter, after != attentionLetter)
	return (!opens || canOpen) && (!closes || canClose)
}

// attentionEncodes reports whether the browser's base writer, mdast-util-to-markdown's encodeInfo,
// would write a character beside a strong or emphasis marker as a reference of its own: the
// character outside the marker and the one inside it, in micromark's classes, where a letter
// outside stands beside whitespace or punctuation inside, or beside a letter inside `_`, or
// whitespace stands inside. Go writes no such reference, so an alternate marker is kept only
// where none of its neighbours asks for one.
func attentionEncodes(outside, inside attentionClass, marker byte) bool {
	if outside == attentionLetter {
		return inside != attentionLetter || marker == '_'
	}
	return inside == attentionSpace
}

// mathSpans is, for each node of a run and each of strong and emphasis (mathMarkerTypes) it is
// written under as written (marksAsWritten), the first and last node of that mark's written span,
// or -1 where the node carries no such mark. A mark at a position of a node's written marks goes
// on from the node before it while the two share every mark to that position (sharedMarks).
type mathSpans struct {
	first, last [len(mathMarkerTypes)][]int
}

func newMathSpans(marks [][]Mark) *mathSpans {
	spans := &mathSpans{}
	shared := make([]int, len(marks))
	for index := 1; index < len(marks); index++ {
		shared[index] = sharedMarks(marks[index-1], marks[index])
	}
	position := func(index int, markType string) int {
		for at, mark := range marks[index] {
			if mark.Type == markType {
				return at
			}
		}
		return -1
	}
	for kind, markType := range mathMarkerTypes {
		first, last := make([]int, len(marks)), make([]int, len(marks))
		for index := range marks {
			switch at := position(index, markType); {
			case at < 0:
				first[index] = -1
			case index > 0 && at < shared[index]:
				first[index] = first[index-1]
			default:
				first[index] = index
			}
		}
		for index := len(marks) - 1; index >= 0; index-- {
			switch at := position(index, markType); {
			case at < 0:
				last[index] = -1
			case index+1 < len(marks) && at < shared[index+1]:
				last[index] = last[index+1]
			default:
				last[index] = index
			}
		}
		spans.first[kind], spans.last[kind] = first, last
	}
	return spans
}

// mathSide is what stands beside a delimiter run at a junction: its class to Goldmark and to
// micromark, whether it is a `*`, `_` or `~` of mark syntax, which widens the run (marker),
// whether it is known at all, and the character of a text standing there unreferenced.
type mathSide struct {
	goldmark, micromark attentionClass
	marker, known       bool
	char                rune
}

var (
	mathLineEdge = mathSide{goldmark: attentionSpace, micromark: attentionSpace, known: true}
	mathSyntax   = mathSide{goldmark: attentionPunct, micromark: attentionPunct, known: true}
)

// mathToken is one mark's syntax at a junction: the delimiter it writes, `*`, `_` or `~`, or 0
// for a link's or a code span's, and whether it opens the mark.
type mathToken struct {
	char  byte
	opens bool
}

// closeBoth is the transaction of the component of boundaries lo through hi by both readers'
// letters. That closure (run) proves only that each fused run shows the same letters on both its
// sides and that no unfused mark's outside shows a letter its inside lacks: whitespace and
// punctuation are alike to it, and it never references an unfused mark's inside edge. Its
// references stand only once settle completes them, with the writer's own markers and the choices
// a palette's closure makes, so that every junction the component owns, and each edge of the run
// its spans reach, holds in both readers' own classes. Where the closure or settle fails, every
// reference of the transaction is taken back, the closure's own among them, and the component goes
// on to its fallbacks.
func (c *mathAttentionClosure) closeBoth(lo, hi int) bool {
	if !c.run(lo, hi, mathGoldmarkLetter|mathMicromarkLetter) {
		return false
	}
	c.checkStart, c.checkEnd = false, false
	if c.settle(lo, hi) {
		return true
	}
	c.unstage()
	return false
}

// owned reports whether the junction before nodes[j] is a boundary of the component lo through hi
// that the browser's scanner reads as one too: every boundary of it but one whose text side is a
// formula, which the browser's scanner pairs with nothing and which picks no reference either.
func (c *mathAttentionClosure) owned(j, lo, hi int) bool {
	return lo <= j && j <= hi && c.scanned(j)
}

// scanned reports whether the boundary before nodes[j] is one the browser's scanner records: a
// fused run, or a run that closes before a text or opens after one.
func (c *mathAttentionClosure) scanned(j int) bool {
	if j <= 0 || j >= len(c.nodes) {
		return false
	}
	boundary := c.boundaries[j]
	switch {
	case boundary.closes && boundary.opens:
		return true
	case boundary.closes:
		return c.nodes[j].Type == "text"
	case boundary.opens:
		return c.nodes[j-1].Type == "text"
	}
	return false
}

// exposes reports whether the boundary before nodes[j] shows the browser's scanner the text edge
// on its left, nodes[j-1]'s last, or on its right, nodes[j]'s first: it is scanned, and only
// strong and emphasis marks stand between it and that text.
func (c *mathAttentionClosure) exposes(j int, left bool) bool {
	if !c.scanned(j) {
		return false
	}
	shared := sharedMarks(c.marks[j-1], c.marks[j])
	marks := c.marks[j][shared:]
	if left {
		marks = c.marks[j-1][shared:]
	}
	for _, mark := range marks {
		if mark.Type != "strong" && mark.Type != "emphasis" {
			return false
		}
	}
	return true
}

// tryPalette writes with `_` each span of palette's kind that the component lo through hi owns,
// both its ends at boundaries of the component or at the run's edges, then settles the
// transaction (settle): every junction the component owns, and each edge of the run that a span
// with an end at one of them reaches, must let every delimiter run there open and close as its
// marks need in both readers and ask the browser's base writer for no reference of its own
// (junctionHolds); a junction that does not hold takes references to its own text edges
// (fixJunction). The markers and references stand together or not at all: where a junction cannot
// hold, both are taken back and the palette fails, as it does where it changes no span.
func (c *mathAttentionClosure) tryPalette(lo, hi, kind int, palette mathMarkers) bool {
	if c.spans == nil {
		c.spans = newMathSpans(c.marks)
	}
	if c.markers == nil {
		c.markers = make([]mathMarkers, len(c.nodes))
	}
	first, last := c.spans.first[kind], c.spans.last[kind]
	c.staged = c.staged[:0]
	c.switched = c.switched[:0]
	c.checkStart, c.checkEnd = false, false
	write := func(from, to int) {
		for index := from; index <= to; index++ {
			c.markers[index] |= palette
		}
		c.switched = append(c.switched, [2]int{from, to})
	}
	for j := lo; j <= hi; j++ {
		if !c.owned(j, lo, hi) {
			continue
		}
		// A span that opens at j and closes at a boundary of the component or at the run's end.
		if first[j] == j && (last[j]+1 == len(c.nodes) || c.owned(last[j]+1, lo, hi)) {
			write(j, last[j])
		}
		// A span that opens at the run's start and closes at j.
		if last[j-1] == j-1 && first[j-1] == 0 {
			write(0, j-1)
		}
	}
	if len(c.switched) == 0 {
		return false
	}
	if !c.settle(lo, hi) {
		c.dropPalette(palette)
		return false
	}
	return true
}

// settle completes the transaction the closure has staged for the component of boundaries lo
// through hi, its markers and the references staged so far, and reports whether it holds. The
// junctions the component owns are met in the run's order, as the browser's settle meets them,
// each owned junction beside an edge a reference changes again after the junctions queued before
// it; one that does not hold (junctionHolds) takes the first of its own text edges whose
// references make it hold (fixJunction). The run's edges take no reference, so they are read only
// once every owned junction holds, never before a reference still queued could make them hold:
// the start where a written span of strong or emphasis that closes at an owned junction opens
// there, or where a reference changed the first node's one code point (checkStart), and the end
// alike (checkEnd). A span keeps its marker where the transaction does not change it, and its
// other end is read all the same. A junction another component owns is that component's to read:
// no reference or marker of this transaction changes it, and its own transaction decides it.
// Where the end is the one read that fails, and a later component may still reference the
// character beside it (endWaits), the transaction holds for now and waits (waiting) for every
// component to settle (mathAttentionClosure.decide), while the main pass lets it (deferring).
//
// Each reference takes an edge no reference had and queues at most one junction, so the queue
// holds fewer junctions than the component's owned junctions and edges together, read once.
func (c *mathAttentionClosure) settle(lo, hi int) bool {
	c.queue = c.queue[:0]
	for j := lo; j <= hi; j++ {
		if !c.owned(j, lo, hi) {
			continue
		}
		if c.spans == nil {
			c.spans = newMathSpans(c.marks)
		}
		c.queue = append(c.queue, j)
		for kind := range mathMarkerTypes {
			first, last := c.spans.first[kind], c.spans.last[kind]
			c.checkStart = c.checkStart || last[j-1] == j-1 && first[j-1] == 0
			c.checkEnd = c.checkEnd || first[j] == j && last[j]+1 == len(c.nodes)
		}
	}
	for _, edge := range c.staged {
		c.readsRunEdge(c.otherEnd(edge.index, edge.side))
	}
	held := len(c.queue)
	for at := 0; at < len(c.queue); at++ {
		if j := c.queue[at]; !c.junctionHolds(j) && !c.fixJunction(j, lo, hi) {
			return false
		}
	}
	// Every junction a reference changed was met again after it, so each one holds; read them once
	// more before the run's edges and the transaction stand.
	for _, j := range c.queue[:held] {
		if !c.junctionHolds(j) {
			return false
		}
	}
	if c.checkStart && !c.junctionHolds(0) {
		return false
	}
	if !c.checkEnd || c.junctionHolds(len(c.nodes)) {
		return true
	}
	c.waiting = c.deferring && c.endWaits(hi)
	return c.waiting
}

// otherEnd is the junction at the other end of nodes[index] from its side edge, where the text is
// one code point, whose two ends are one character that a reference changes for both, or -1.
func (c *mathAttentionClosure) otherEnd(index int, side mathEdges) int {
	if !mathOneCodePoint(c.nodes[index].Text) {
		return -1
	}
	if side == mathReferenceLast {
		return index
	}
	return index + 1
}

// readsRunEdge has settle read junction k once the component's own junctions hold, where it is
// the run's start or end, which takes no reference.
func (c *mathAttentionClosure) readsRunEdge(k int) {
	c.checkStart = c.checkStart || k == 0
	c.checkEnd = c.checkEnd || k == len(c.nodes)
}

// endWaits reports whether the run's end, read and failing, may still hold once the later
// components have settled: the last node is a text of one code point, unreferenced and not a digit
// written as a reference, that shows some reader a letter its reference names, and the junction
// before it, which shows it, belongs to a component after the one whose boundaries end at hi,
// which may reference it there. Only that component can change the end's character. The run's
// start never waits: only the run's first component can change the start's character, and no
// component comes before it.
func (c *mathAttentionClosure) endWaits(hi int) bool {
	k := len(c.nodes) - 1
	node := c.nodes[k]
	if k <= hi || node.Type != "text" || !mathOneCodePoint(node.Text) || c.referenced(k, mathReferenceFirst) ||
		c.writesDigit(k, true) || !c.exposes(k, false) {
		return false
	}
	char := firstRune(node.Text)
	return (goldmarkClass(char) == attentionLetter || micromarkClass(char) == attentionLetter) && numericReferenceCharacter(int(char)) == char
}

// dropPalette takes back the references and the markers of a palette that failed.
func (c *mathAttentionClosure) dropPalette(palette mathMarkers) {
	c.unstage()
	for _, span := range c.switched {
		for index := span[0]; index <= span[1]; index++ {
			c.markers[index] &^= palette
		}
	}
}

// fixJunction gives the junction before nodes[j] the first of its fixable text edges, the left,
// the right, or both, whose references make it hold, and reports whether one did. A referenced
// text of one code point changes at its other end too: settle meets the junction there again
// where the component owns it, and reads it once the owned ones hold where it is the run's start
// or end. The run's edges themselves take no reference.
func (c *mathAttentionClosure) fixJunction(j, lo, hi int) bool {
	if j <= 0 || j >= len(c.nodes) {
		return false
	}
	leftFixable := c.fixable(j-1, mathReferenceLast, j, lo, hi)
	rightFixable := c.fixable(j, mathReferenceFirst, j, lo, hi)
	if c.references == nil && (leftFixable || rightFixable) {
		c.references = make([]mathEdges, len(c.nodes))
	}
	for _, choice := range [...][2]bool{{true, false}, {false, true}, {true, true}} {
		if choice[0] && !leftFixable || choice[1] && !rightFixable {
			continue
		}
		if choice[0] {
			c.references[j-1] |= mathReferenceLast
		}
		if choice[1] {
			c.references[j] |= mathReferenceFirst
		}
		if !c.junctionHolds(j) {
			if choice[0] {
				c.references[j-1] &^= mathReferenceLast
			}
			if choice[1] {
				c.references[j] &^= mathReferenceFirst
			}
			continue
		}
		follow := func(k int) {
			if c.owned(k, lo, hi) {
				c.queue = append(c.queue, k)
			} else {
				c.readsRunEdge(k)
			}
		}
		if choice[0] {
			c.staged = append(c.staged, mathStagedEdge{j - 1, mathReferenceLast})
			follow(c.otherEnd(j-1, mathReferenceLast))
		}
		if choice[1] {
			c.staged = append(c.staged, mathStagedEdge{j, mathReferenceFirst})
			follow(c.otherEnd(j, mathReferenceFirst))
		}
		return true
	}
	return false
}

// fixable reports whether the transaction may write side of nodes[index], a text edge at the
// junction before nodes[j], as a reference: the junction shows it to the browser's scanner as
// well (exposes); it is unreferenced, not a digit written as a reference right after a formula
// (writesDigit), and shows some reader a letter, whose reference names it; and no boundary
// outside the component shows it, so no other component's choice changes. Both ends of a
// one-code-point text are its one character.
func (c *mathAttentionClosure) fixable(index int, side mathEdges, j, lo, hi int) bool {
	node := c.nodes[index]
	left := side == mathReferenceLast
	if node.Type != "text" || node.Text == "" || c.referenced(index, side) || !c.exposes(j, left) {
		return false
	}
	if c.writesDigit(index, left) {
		return false
	}
	char := firstRune(node.Text)
	if left {
		char = lastRune(node.Text)
	}
	if goldmarkClass(char) != attentionLetter && micromarkClass(char) != attentionLetter || numericReferenceCharacter(int(char)) != char {
		return false
	}
	if mathOneCodePoint(node.Text) {
		other, otherLeft := index, false
		if !left {
			other, otherLeft = index+1, true
		}
		if c.exposes(other, otherLeft) && !c.owned(other, lo, hi) {
			return false
		}
	}
	return true
}

// writesDigit reports whether writeInlineText writes the first edge of nodes[index], or its last
// edge where last says so, as a reference right after a formula (mathWrittenDigit): the first
// edge of such a text, and its last too where the text is that one digit. The browser writes that
// digit as a reference node before it flanks attention runs (writeDigitsAfterFormulas), so to its
// scanner both edges are punctuation.
func (c *mathAttentionClosure) writesDigit(index int, last bool) bool {
	return mathWrittenDigit(c.nodes, c.marks, index) != 0 && (!last || mathOneCodePoint(c.nodes[index].Text))
}

// leafSide is what stands beside a run at side of nodes[index]: the line's start or end beyond
// the run, punctuation for a formula's `$` or a referenced edge (a digit right after a formula
// among them, writesDigit), a text's character, or nothing known.
func (c *mathAttentionClosure) leafSide(index int, last bool) mathSide {
	if index < 0 || index >= len(c.nodes) {
		return mathLineEdge
	}
	node := c.nodes[index]
	switch {
	case node.Type == "math_inline":
		return mathSyntax
	case node.Type != "text" || node.Text == "":
		return mathSide{}
	}
	side := mathReferenceFirst
	if last {
		side = mathReferenceLast
	}
	if c.referenced(index, side) || c.writesDigit(index, last) {
		return mathSyntax
	}
	char := firstRune(node.Text)
	if last {
		char = lastRune(node.Text)
	}
	return mathSide{goldmark: goldmarkClass(char), micromark: micromarkClass(char), known: true, char: char}
}

// junctionHolds reports whether the junction before nodes[j], the run's start for j 0 and its end
// for j len(nodes), holds under the markers and references the closure has now: every `*` or `_`
// run its marks write there can open and close as they need in both readers (attentionRunHolds),
// beside known characters; no run touches a text's own `*` or `_`, which Go's escapes do not keep
// apart from every run, as the browser's do, and which can pair with a run of its own character;
// and no marker there asks the browser's base writer for a reference of its own
// (attentionEncodes). A run's marks close innermost first, then open outermost first.
func (c *mathAttentionClosure) junctionHolds(j int) bool {
	var before, after []Mark
	shared := 0
	if j > 0 && j < len(c.nodes) {
		shared = sharedMarks(c.marks[j-1], c.marks[j])
	}
	if j > 0 {
		before = c.marks[j-1][shared:]
	}
	if j < len(c.nodes) {
		after = c.marks[j][shared:]
	}
	tokens := c.tokens[:0]
	for index := len(before) - 1; index >= 0; index-- {
		tokens = append(tokens, mathToken{char: c.delimiter(before[index], j-1)})
	}
	for _, mark := range after {
		tokens = append(tokens, mathToken{char: c.delimiter(mark, j), opens: true})
	}
	c.tokens = tokens
	count := len(tokens)
	left, right := c.leafSide(j-1, true), c.leafSide(j, false)
	beside := func(at int) mathSide {
		switch {
		case at < 0:
			return left
		case at >= count:
			return right
		}
		syntax := mathSyntax
		syntax.marker = tokens[at].char != 0
		return syntax
	}
	for from := 0; from < count; {
		to := from
		for to+1 < count && tokens[to+1].char == tokens[from].char {
			to++
		}
		if char := tokens[from].char; char == '*' || char == '_' {
			opens, closes := false, false
			for _, token := range tokens[from : to+1] {
				opens, closes = opens || token.opens, closes || !token.opens
			}
			l, r := beside(from-1), beside(to+1)
			if !l.known || !r.known || l.char == '*' || l.char == '_' || r.char == '*' || r.char == '_' ||
				!attentionRunHolds(char, opens, closes, l.goldmark, r.goldmark, l.marker, r.marker) ||
				!attentionRunHolds(char, opens, closes, l.micromark, r.micromark, l.marker, r.marker) {
				return false
			}
		}
		from = to + 1
	}
	for at := range count {
		if char := tokens[at].char; char == '*' || char == '_' {
			outside, inside := beside(at-1), beside(at+1)
			if !tokens[at].opens {
				outside, inside = inside, outside
			}
			if attentionEncodes(outside.micromark, inside.micromark, char) {
				return false
			}
		}
	}
	return true
}

// delimiter is the delimiter mark writes for nodes[index] under the closure's markers: the
// writer's own `*` for strong and emphasis where no palette has made the markers yet, so the
// transaction by both readers' letters reads its junctions without them.
func (c *mathAttentionClosure) delimiter(mark Mark, index int) byte {
	var markers mathMarkers
	if c.markers != nil {
		markers = c.markers[index]
	}
	switch mark.Type {
	case "strong":
		if markers&mathStrongUnderscore != 0 {
			return '_'
		}
		return '*'
	case "emphasis":
		if markers&mathEmphasisUnderscore != 0 {
			return '_'
		}
		return '*'
	}
	return markDelimiter(mark)
}
