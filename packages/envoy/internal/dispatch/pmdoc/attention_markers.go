package pmdoc

import "github.com/yuin/goldmark/util"

// A document holding a formula writes its attention boundaries so that both readers, Go's
// (Goldmark's character classes) and the browser editor's (micromark's), read every strong and
// emphasis mark back (mathAttentionFlanks). Where no closure of references does that with the
// writer's own markers, a component of boundaries tries the standard alternate markers, written
// spans of strong with `_` and emphasis with `*`, then strong with `*` and emphasis with `_`
// (mathPalettes), each with a closure of references of its own. These are spellings, never
// document attributes: a mark's stored marker stays out of the writing, and the choice lives in
// the writer's own copies of each text's marks (withAttentionMarkers). The browser's
// flankFusedRuns (packages/proof-editor/src/fused-delimiter-runs.ts) makes the same choices.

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

// mathRetry is which fallbacks mathAttentionFlanks tries for a component whose closure by both
// readers' letters fails: the alternate markers (mathPalettes), and after the preferred reader's
// closure, the other reader's.
type mathRetry uint8

const (
	mathRetryMarkers mathRetry = 1 << iota
	mathRetryOther
)

// mathAttentionPlan is how a document holding a formula writes one textblock's attention
// boundaries (mathAttentionFlanks): each node's edges written as references, each node's marks
// written with `_`, nil where every span keeps `*`, and whether a component keeps the closure by
// the reader that mathAttentionFlanks did not prefer, which no other reader needs and which only
// a read-back can show to hold.
type mathAttentionPlan struct {
	references []mathEdges
	markers    []mathMarkers
	fallback   bool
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

// retryMarkers tries mathPalettes on the component of boundaries lo through hi, whose closure by
// both readers' letters failed, and reports whether one holds (tryPalette).
func (c *mathAttentionClosure) retryMarkers(lo, hi int) bool {
	for kind, palette := range mathPalettes {
		if c.tryPalette(lo, hi, kind, palette) {
			return true
		}
	}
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
// both its ends at boundaries of the component or at the run's edges, then runs a closure of
// references over the component's junctions, and those of the run's edges such a span reaches,
// that keeps every delimiter run there able to open and close as its marks need in both readers
// and asks the browser's base writer for no reference of its own (junctionHolds). A junction that
// does not hold takes the first of its own text edges, its left, its right, or both, whose
// references make it hold (fixJunction); each such edge shows a letter, names its character
// (numericReferenceCharacter) and stands beside no other component's boundary. A reference only
// takes a letter away, and each one a junction takes is the one it needs, so the closure is the
// same in whatever order it meets the junctions. The markers and references stand together or
// not at all: where a junction cannot hold, both are taken back and the palette fails, as it does
// where it changes no span.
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
	start, end := false, false
	write := func(from, to int) {
		for index := from; index <= to; index++ {
			c.markers[index] |= palette
		}
		c.switched = append(c.switched, [2]int{from, to})
		start = start || from == 0
		end = end || to == len(c.nodes)-1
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
	c.queue = c.queue[:0]
	for j := lo; j <= hi; j++ {
		if c.owned(j, lo, hi) {
			c.queue = append(c.queue, j)
		}
	}
	if start {
		c.queue = append(c.queue, 0)
	}
	if end {
		c.queue = append(c.queue, len(c.nodes))
	}
	held := len(c.queue)
	for at := 0; at < len(c.queue); at++ {
		if j := c.queue[at]; !c.junctionHolds(j) && !c.fixJunction(j, lo, hi, start, end) {
			c.dropPalette(palette)
			return false
		}
	}
	// Every junction a reference changed was met again after it, so each one holds; read them once
	// more, the run's edges among them, before the palette stands.
	for _, j := range c.queue[:held] {
		if !c.junctionHolds(j) {
			c.dropPalette(palette)
			return false
		}
	}
	c.markersKept = true
	return true
}

// dropPalette takes back the references and the markers of a palette that failed.
func (c *mathAttentionClosure) dropPalette(palette mathMarkers) {
	for _, edge := range c.staged {
		c.references[edge.index] &^= edge.side
	}
	c.staged = c.staged[:0]
	for _, span := range c.switched {
		for index := span[0]; index <= span[1]; index++ {
			c.markers[index] &^= palette
		}
	}
}

// fixJunction gives the junction before nodes[j] the first of its fixable text edges, the left,
// the right, or both, whose references make it hold, queues the junctions of the component
// (start, end: and of the run's edges) beside each edge it references, and reports whether one
// did. The run's edges themselves take no reference.
func (c *mathAttentionClosure) fixJunction(j, lo, hi int, start, end bool) bool {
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
		queue := func(k int) {
			if c.owned(k, lo, hi) || k == 0 && start || k == len(c.nodes) && end {
				c.queue = append(c.queue, k)
			}
		}
		if choice[0] {
			c.staged = append(c.staged, mathStagedEdge{j - 1, mathReferenceLast})
			if mathOneCodePoint(c.nodes[j-1].Text) {
				queue(j - 1)
			}
		}
		if choice[1] {
			c.staged = append(c.staged, mathStagedEdge{j, mathReferenceFirst})
			if mathOneCodePoint(c.nodes[j].Text) {
				queue(j + 1)
			}
		}
		return true
	}
	return false
}

// fixable reports whether the palette's closure may write side of nodes[index], a text edge at the
// junction before nodes[j], as a reference: the junction shows it to the browser's scanner as
// well (exposes); it is unreferenced and shows some reader a letter, whose reference names it; and
// no boundary outside the component shows it, so no other component's choice changes. Both ends
// of a one-code-point text are its one character.
func (c *mathAttentionClosure) fixable(index int, side mathEdges, j, lo, hi int) bool {
	node := c.nodes[index]
	left := side == mathReferenceLast
	if node.Type != "text" || node.Text == "" || c.referenced(index, side) || !c.exposes(j, left) {
		return false
	}
	if !left && mathWrittenDigit(c.nodes, c.marks, index) != 0 {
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

// leafSide is what stands beside a run at side of nodes[index]: the line's start or end beyond
// the run, punctuation for a formula's `$` or a referenced edge (a digit right after a formula
// among them, mathWrittenDigit), a text's character, or nothing known.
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
	if c.referenced(index, side) || !last && mathWrittenDigit(c.nodes, c.marks, index) != 0 {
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

// delimiter is the delimiter mark writes for nodes[index] under the closure's markers.
func (c *mathAttentionClosure) delimiter(mark Mark, index int) byte {
	switch mark.Type {
	case "strong":
		if c.markers[index]&mathStrongUnderscore != 0 {
			return '_'
		}
		return '*'
	case "emphasis":
		if c.markers[index]&mathEmphasisUnderscore != 0 {
			return '_'
		}
		return '*'
	}
	return markDelimiter(mark)
}
