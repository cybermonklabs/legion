package pmdoc

import (
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// inlineParsers is goldmark's default inline parsers, each found by its type as blockParsers finds
// the block parsers it wraps: its emphasis parser replaced by emphasisParser, its link parser
// measuring the images it makes and pairing their labels' runs (imageNesting), and its raw HTML
// parser wrapped by the package's own (inlineRawHTMLParser), where that parser stands (400), so
// every kind of inline raw HTML is read by one parser and every declaration by the one rule
// (opensDeclaration), which opens one at any ASCII letter where goldmark's parser opens one only
// after an uppercase letter. tildeParser is added at the priority goldmark's strikethrough
// extension gives its own (500), and every delimiter run is read by rules.
func inlineParsers(rules delimiterRules) []util.PrioritizedValue {
	parsers := parser.DefaultInlineParsers()
	emphasisType := reflect.TypeOf(parser.NewEmphasisParser())
	linkType := reflect.TypeOf(parser.NewLinkParser())
	rawHTMLType := reflect.TypeOf(parser.NewRawHTMLParser())
	for index, prioritized := range parsers {
		switch reflect.TypeOf(prioritized.Value) {
		case emphasisType:
			parsers[index].Value = emphasisParser{rules: rules}
		case linkType:
			parsers[index].Value = imageNesting{prioritized.Value.(goldmarkLinkParser)}
		case rawHTMLType:
			parsers[index].Value = inlineRawHTMLParser{prioritized.Value.(parser.InlineParser)}
		}
	}
	return append(parsers, util.Prioritized(tildeParser{rules: rules}, 500))
}

type delimiterRules uint8

const (
	// editorRules reads them as the browser editor's parser (micromark) does: a `*` or `_` run can
	// also open or close beside a `*`, `_` or `~` (emphasisParser), a `~` run pairs only with one of
	// its length and is refused after a `~` no backslash escapes (tildeParser), and the `~` runs
	// pair apart from the others, in micromark's order (delimiterList). Every document is read by
	// these rules.
	editorRules delimiterRules = iota
	// storedRules reads them as Parse did before it read as the browser editor does: a `*` or `_`
	// run can also open or close beside a `*` or `_` but not a `~`, a `~` run is read by goldmark's
	// strikethrough, which pairs runs of either length and refuses one after any `~`, and every run
	// is paired in goldmark's one loop over them in order.
	storedRules
	// flankingRules reads them as goldmark does, and as Parse did before it read a `*` or `_` run
	// beside another as the browser editor does (LEGION-290): as storedRules, except that a `*` or
	// `_` run is judged by CommonMark's flanking rules alone.
	flankingRules
)

// emphasisParser reads `*` and `_` delimiter runs as the browser editor's parser (micromark) does:
// it judges whether a run can open or close by CommonMark's flanking rules, except that a run can
// also open where another `*`, `_` or `~` follows it and close where one precedes it (micromark's
// attentionMarkers, which GFM's strikethrough extends with `~`), which goldmark's ScanDelimiter
// does not allow. In `b_*a**` the `*` can therefore both open and close, so the rule of three keeps
// it from pairing with the `**`, and the engine reads the line as text where goldmark read italic
// `a`. It pairs the runs as the browser editor's parser does (emphasisDelimiters), apart from the
// `~` runs and in micromark's order (delimiterList).
//
// Counting `~` as a marker changes only whether a `*` or `_` run beside it can open or close, never
// what it pairs with: the `~` runs pair in a pass of their own, apart from the `*` and `_` runs, as
// micromark's strikethrough pairs them apart from attention (delimiterList), so a run that opens
// toward a `~` never takes a `~` run as its partner. In `*~~**b~~*` the outer `*` runs open and
// close toward the `~~` and pair around the struck `**b`, as the engine reads it.
//
// That is its editorRules. Under storedRules a run opens or closes beside a `*` or `_` alone, and
// under flankingRules by the flanking rules alone; under both every run is paired in goldmark's one
// loop over them in order (delimiterList.advance). The renderer keeps first a spelling that reads
// back under all three (inlineWithEscapes), so the bytes it wrote while Dispatch read by the stored
// rules stay where they still read back.
//
// storedRules and flankingRules differ only in that widening by a `*` or `_` beside a run: the `~`
// runs, their pairing and every other parser read both alike. So a parse under storedRules or
// editorRules in which every `*` and `_` run can open and close exactly as it could under
// flankingRules is, step for step, the parse flankingRules makes of the same source. Under either
// of those rules the parser sets flankingDivergenceKey in its parse's context at any run whose
// pair under storedRules (no `~` widening, even under editorRules) differs from its pair under
// flankingRules, so the renderer reads a run back under flankingMarkdown only where that read can
// differ (parseInlineWithDefinitions).
//
// With engine set it judges a run's flanking by the browser editor's engine's classes
// (engineFlanks, engineNeutral) rather than goldmark's (engineMarkdown).
type emphasisParser struct {
	rules  delimiterRules
	engine bool
}

var flankingDivergenceKey = parser.NewContextKey()

func (emphasisParser) Trigger() []byte {
	return []byte{'*', '_'}
}

func (p emphasisParser) Parse(_ ast.Node, block text.Reader, pc parser.Context) ast.Node {
	// micromark tokenizes every `*` and `_` run as attention, one that pairs with nothing too, and
	// the first run tokenized decides which group pairs first (delimiterList.tokenized).
	delimiters := delimitersOf(pc)
	delimiters.tokenized(emphasisRuns)
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	char := line[0]
	length := 1
	for length < len(line) && line[length] == char {
		length++
	}
	after := ' '
	if length < len(line) {
		after = util.ToRune(line, length)
	}
	beforeIsNeutral, afterIsNeutral := flankingNeutral(before), flankingNeutral(after)
	canOpen, canClose := flanks(before, after)
	if p.engine {
		// A `_` names the plain flanking rules, which the widening below then extends.
		beforeIsNeutral, afterIsNeutral = engineNeutral(before), engineNeutral(after)
		canOpen, canClose = engineFlanks('_', before, after)
	}
	if p.rules != flankingRules {
		flankingOpen, flankingClose := underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral)
		canOpen = canOpen || after == '*' || after == '_'
		canClose = canClose || before == '*' || before == '_'
		if storedOpen, storedClose := underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral); storedOpen != flankingOpen || storedClose != flankingClose {
			pc.Set(flankingDivergenceKey, true)
		}
	}
	if p.rules == editorRules {
		canOpen = canOpen || after == '~'
		canClose = canClose || before == '~'
	}
	canOpen, canClose = underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral)
	if !canOpen && !canClose {
		// A run that can neither open nor close pairs with nothing. goldmark's ProcessDelimiters
		// walked every delimiter still on its list when a closer looked for its opener and never
		// took such a run off it, so a paragraph of `a_b*a_b*…` cost time quadratic in its length
		// (LEGION-465). It is read as the text it would have become, so it costs the delimiter list
		// nothing; cmark pushes no such run.
		text := ast.NewTextSegment(segment.WithStop(segment.Start + length))
		block.Advance(length)
		return text
	}
	node := parser.NewDelimiter(canOpen, canClose, length, char, emphasisDelimiters{count: countedElements(pc)})
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	delimiters.push(node, p.rules)
	return node
}

// flanks is whether a delimiter run between before and after can open and close by CommonMark's
// flanking rules alone: it opens where it is left-flanking, with no whitespace after it and either
// no punctuation after it or whitespace or punctuation before it, and closes where it is
// right-flanking, the same rule the other way round. The start and end of the input read as
// whitespace, which a caller passes as a space.
func flanks(before, after rune) (canOpen, canClose bool) {
	canOpen = !util.IsSpaceRune(after) && (!util.IsPunctRune(after) || flankingNeutral(before))
	canClose = !util.IsSpaceRune(before) && (!util.IsPunctRune(before) || flankingNeutral(after))
	return canOpen, canClose
}

// underscoreRule is whether a run of char that its flanking leaves able to open and close as
// canOpen and canClose can: an `_` run opens only where whitespace or punctuation precedes it or it
// cannot close, and closes only where one follows it or it cannot open, so `_` inside a word pairs
// with nothing; a `*` run as its flanking leaves it.
func underscoreRule(char byte, canOpen, canClose, beforeIsNeutral, afterIsNeutral bool) (bool, bool) {
	if char != '_' {
		return canOpen, canClose
	}
	return canOpen && (beforeIsNeutral || !canClose), canClose && (afterIsNeutral || !canOpen)
}

// flankingNeutral reports whether char is whitespace or punctuation to the flanking rules, as the
// parser classifies it: a delimiter run beside it inside needs another such character outside.
func flankingNeutral(char rune) bool {
	return util.IsPunctRune(char) || util.IsSpaceRune(char)
}

// outsideNeutral reports whether char, written as it is right outside a delimiter run, is
// whitespace or punctuation to both readers: to goldmark (flankingNeutral) and to the browser
// editor's engine (engineNeutral).
func outsideNeutral(char rune) bool {
	return flankingNeutral(char) && engineNeutral(char)
}

// engineNeutral reports whether char is whitespace or punctuation to the browser editor's engine
// (literalEnd, literalPunctuation). The engine classifies UTF-16 code units, so a character
// outside the Basic Multilingual Plane is a surrogate half to it, a letter whatever the
// character's category, where goldmark takes a symbol such as U+1F600 for punctuation.
func engineNeutral(char rune) bool {
	return literalEnd(char) || literalPunctuation(char)
}

// classifiedApart reports whether goldmark (util.IsSpaceRune, util.IsPunctRune) and the browser
// editor's engine (literalEnd, literalPunctuation) put char in different classes of the flanking
// rules, whitespace, punctuation or neither: a symbol outside the Basic Multilingual Plane is
// punctuation to goldmark and a letter to the engine, a byte-order mark a letter to goldmark and
// whitespace to the engine, and U+0085 whitespace to goldmark and a letter to the engine.
func classifiedApart(char rune) bool {
	return util.IsSpaceRune(char) != literalEnd(char) || util.IsPunctRune(char) != literalPunctuation(char)
}

// referenceDecodesBack reports whether both readers decode char's numeric reference back to char
// (numericReferenceCharacter), rather than to U+FFFD.
func referenceDecodesBack(char rune) bool {
	return numericReferenceCharacter(int(char)) == char
}

// apartAsIs reports whether the readers put char in different classes (classifiedApart) and the
// writer writes it as it is, since both decode its reference as U+FFFD (referenceDecodesBack):
// U+0085, whitespace to goldmark and a letter to the browser editor's engine. A delimiter run
// closes right before it, or opens right after it, for the engine only where the character on the
// run's other side is no punctuation, and for goldmark wherever that character is no whitespace,
// so the writer writes that character as it is there, never as a reference (writeInlineNodes'
// flankFirst and flankLast, flanksJoinedRun, asIsBeyondRuns): a reference would cost the engine
// the run, and gains goldmark nothing.
func apartAsIs(char rune) bool {
	return classifiedApart(char) && !referenceDecodesBack(char)
}

// asIsBeyondRuns reports whether, in a spelling that writes every letter beside a delimiter run as
// a reference (flankingAll), the text nodes[index], written under next before the text after it,
// written under following, holds one character alone and U+0085 (apartAsIs) stands on the far side
// of a run right beside it: right before the runs the markdown written so far ends in
// (beforeEndingRun), or right after the runs written after the text (delimiterRunAfter,
// firstAfterDelimiters). Such a spelling writes no reference beside a run with U+0085 beyond it,
// and a text of one character stands beside the run on each side of it: its reference, written
// for the one run, costs the engine the other where that one has U+0085 beyond it. So such a
// spelling writes that character as it is wherever this holds, except with lossEngine, where the
// engine may lose the mark of the run beside U+0085 and the reference keeps the other run for
// both readers (engineRefuses). Every other spelling writes such a reference only where the
// flanking rules ask for it on that one side (flanksOutside, flanksJoinedRun), whose run, with no
// U+0085 beyond it, needs it to open or close: there the reference keeps that run and costs the
// engine the one beside U+0085.
func (r *renderer) asIsBeyondRuns(nodes []*Node, index int, next, following []Mark, flankingAll bool, loss asIsLoss) bool {
	if !flankingAll || loss == lossEngine || utf8.RuneLen(firstRune(nodes[index].Text)) != len(nodes[index].Text) {
		return false
	}
	if before, ends := r.beforeEndingRun(); ends && apartAsIs(before) {
		return true
	}
	return delimiterRunAfter(nodes, index, next, following) && apartAsIs(firstAfterDelimiters(nodes, index, next, following))
}

// asIsAround reports whether a character no reference both readers decode stands for
// (referenceDecodesBack), such as U+000B or U+0085, which the writer writes as it is, stands
// at a far edge of the texts nodes[left] and nodes[right] that a run between them joins: the
// first character of the left text or the last one before it, or the last character of the right
// text or the first one after it.
func asIsAround(nodes []*Node, left, right int) bool {
	asIs := func(index int, edge func(string) rune) bool {
		if index < 0 || index >= len(nodes) || nodes[index].Type != "text" || nodes[index].Text == "" {
			return false
		}
		return !referenceDecodesBack(edge(nodes[index].Text))
	}
	return asIs(left-1, lastRune) || asIs(left, firstRune) || asIs(right, lastRune) || asIs(right+1, firstRune)
}

// textblockInline writes one textblock's inline nodes (inlineWithEscapes). A textblock with
// U+000B or U+0085 at a text's edge (endsAsIs) is written as the first tree that reads back,
// trying the groups of trees withoutRunsBesideAsIs gives in order: nodes and other, held, kept and
// other, dropped, beside, each group's trees keeping the same marks. Each tree is written with its
// marks kept open across such a joint (asIsKeptAcross), then, where a link holds a text, with
// every link inside the delimiter marks as well (asIsOutsideLinks), so that a link closes and
// opens again where a delimiter run would otherwise stand beside its text's edge, crossing marks
// included. A writing reads back where Parse reads it as the tree and the browser editor's engine
// does too, as far as the writer can read it (engineMarkdown); where no writing of a group's
// trees does, they are written again where the engine may instead lose marks whose delimiter run
// stands right beside U+000B or U+0085, with their delimiters read as text where their runs stand,
// and no other change (losesOnlyBesideAsIs), the readers' one exception for such text, while Parse
// still reads the tree (lossEngine). So every writing kept reads back in Parse as its tree, a tree
// written in other runs (asIsTrees.others) among them, and Render of Parse's reading of such a
// writing writes the same bytes. A tree that drops a mark is written only where no writing of a
// tree with more marks reads back in either way. Where no writing of any tree does, the last one
// tried stands. A textblock with neither character at a text's edge is written once, as it is,
// after that one look at each node.
func (r *renderer) textblockInline(nodes []*Node, prefix string, context inlineContext) {
	if !slices.ContainsFunc(nodes, endsAsIs) {
		r.inlineWithEscapes(nodes, prefix, context)
		return
	}
	trees := withoutRunsBesideAsIs(nodes)
	context.otherRuns = trees.others
	from := r.b.Len()
	for _, group := range trees.groups {
		for _, loss := range [...]asIsLoss{lossNone, lossEngine} {
			for _, tree := range group {
				for _, order := range [...]asIsOrder{asIsKeptAcross, asIsOutsideLinks} {
					if tree == nil || order == asIsOutsideLinks && !slices.ContainsFunc(tree, textHasLink) {
						continue
					}
					r.b.Truncate(from)
					context.asIs, context.loss = order, loss
					if r.inlineWithEscapes(tree, prefix, context) || r.err != nil {
						return
					}
				}
			}
		}
	}
}

// asIsOrder is how orderMarks orders a run's marks where a text of it starts or ends with U+000B
// or U+0085 (endsAsIs): asIsNone where none does.
type asIsOrder uint8

const (
	asIsNone asIsOrder = iota
	// asIsKeptAcross keeps a mark open across such a character at the joint of two texts
	// (keptAcrossAsIs).
	asIsKeptAcross
	// asIsOutsideLinks does that, then writes every link inside the delimiter marks
	// (runsOutsideLinks).
	asIsOutsideLinks
)

// asIsLoss is what a writing of a textblock with U+000B or U+0085 at a text's edge may lose
// (textblockInline).
type asIsLoss uint8

const (
	// lossNone: both readers read the writing as the tree.
	lossNone asIsLoss = iota
	// lossEngine: Parse reads the writing as the tree, and the browser editor's engine may read it
	// less marks whose delimiter run stands right beside such a character (engineRefuses).
	lossEngine
)

// asIsTrees is the trees textblockInline writes a textblock with U+000B or U+0085 at a text's
// edge as, in groups of trees that keep the same marks (withoutRunsBesideAsIs), and the marks of
// each text of those trees that the writer writes in their other run (otherRun), a bit for each
// mark type (asIsBit).
type asIsTrees struct {
	groups [5][2][]*Node
	others map[*Node]uint8
}

// withoutRunsBesideAsIs is the trees textblockInline writes nodes, a textblock's inline nodes with
// U+000B or U+0085 at a text's edge, as: nodes itself, then held, kept, dropped and beside, each
// nil where it takes off no mark beyond the tree before it or none is called for, and the other
// of nodes and of kept, each grouped with the tree whose marks it keeps. Each takes strong,
// emphasis or strikethrough marks off the texts they cover, on copies, so the caller's document
// keeps them, and joins the texts
// left under the same marks into one text, as the editor holds them, whose escapes are judged
// across the joint; texts side by side under marks of one type are one mark, as the writer writes
// them (spelledMark), and a node that is not text, before which the writer closes every mark,
// ends one.
//
// No reference both readers decode stands for either character, so the writer writes each as it
// is: goldmark takes both for whitespace, and the browser editor's engine takes U+000B for
// whitespace and U+0085 for a letter. kept takes off each mark whose run cannot open or close
// beside one for goldmark (goldmarkHoldsRun), which Parse can then never read, and dropped then
// each whose run cannot for the engine (engineHoldsRun), which then counts only the runs the writer
// still writes: written, such a mark's delimiters read as text or pair with another mark's run,
// and written as no mark its text stays and every other mark with it. Each other is its tree with
// the marks dropped takes off written in their other run instead (otherRuns), on copies of its
// texts. held, where a
// link holds a text of nodes, takes off only the marks goldmark cannot read whose run is at the
// edge of a text no link holds (linkMayHoldRun): a spelling may write any other run outside the
// link, between its syntax and the text beside it, where both readers read it, which only reading
// the writing back decides. beside, last, takes off dropped's marks whose run stands right beside
// either character (clearOfAsIs), the marks the readers' check excuses.
func withoutRunsBesideAsIs(nodes []*Node) asIsTrees {
	strict, strictDropped := withoutRunsFailing(nodes, goldmarkHoldsRun)
	kept := joinedAsIsTexts(nodes, strict, strictDropped)
	engine, engineDropped := withoutRunsFailing(kept, engineHoldsRun)
	trees := asIsTrees{others: map[*Node]uint8{}}
	trees.groups[0][0] = nodes
	if strictDropped == 0 {
		trees.groups[0][1] = trees.otherRuns(kept, engine)
	} else {
		if slices.ContainsFunc(nodes, textHasLink) {
			if lenient, lenientDropped := withoutRunsFailing(nodes, linkMayHoldRun); lenientDropped > 0 && lenientDropped < strictDropped {
				trees.groups[1][0] = joinedAsIsTexts(nodes, lenient, lenientDropped)
			}
		}
		trees.groups[2] = [2][]*Node{kept, trees.otherRuns(kept, engine)}
	}
	dropped := joinedAsIsTexts(kept, engine, engineDropped)
	if engineDropped > 0 {
		trees.groups[3][0] = dropped
	}
	if cleared, besideDropped := withoutRunsFailing(dropped, clearOfAsIs); besideDropped > 0 {
		trees.groups[4][0] = joinedAsIsTexts(dropped, cleared, besideDropped)
	}
	return trees
}

// otherRuns is tree, on copies of its texts, with each mark that without, tree with the marks
// withoutRunsFailing took off, lacks written in its other run (runSyntax), recorded in others;
// nil where without lacks none. without holds tree's nodes in their places, before any joining.
func (trees asIsTrees) otherRuns(tree, without []*Node) []*Node {
	var other []*Node
	for index, node := range tree {
		var others uint8
		for _, mark := range node.Marks {
			if !HasMark(without[index], mark.Type) {
				others |= asIsBit(mark.Type)
			}
		}
		if others != 0 {
			if other == nil {
				other = slices.Clone(tree)
			}
			text := *node
			other[index], trees.others[&text] = &text, others
		}
	}
	return other
}

// asIsBit is markType's bit in asIsTrees.others, by its place in delimitedMarks; 0 for a mark
// written with no delimiter run.
func asIsBit(markType string) uint8 {
	if index := slices.Index(delimitedMarks, markType); index >= 0 {
		return 1 << index
	}
	return 0
}

// runSyntax is the syntax that opens (opening) or closes mark, any mark but a code span's:
// openMark's or closeMark's, or, for a strong, emphasis or strikethrough mark others, the text's
// asIsTrees.others, holds, its other run: a strong or an emphasis as the same mark held with `_`
// inside one held with `*` (`**__`, `*_`), which both readers read as the one mark, and a
// strikethrough with a single `~`. A run of `*` can open right before a `_` and close right after
// one in both readers (emphasisParser's editorRules), whatever stands on its other side, and the
// `_` run between it and the text stands beside `*`, punctuation to both, so the mark can read
// back in both where its run of `*` alone stands beside U+0085 and cannot open or close for the
// engine. A single `~` pairs with no `~~`, so where the engine cannot close it beside U+0085 it
// reads as text rather than taking another strikethrough's run, and goldmark, which takes U+0085
// for whitespace, closes it there.
func runSyntax(mark Mark, others uint8, escapePipes, opening bool) string {
	run := openMark(mark)
	switch {
	case others&asIsBit(mark.Type) == 0 && opening:
		return run
	case others&asIsBit(mark.Type) == 0:
		return closeMark(mark, escapePipes)
	case mark.Type == "strike_through":
		return "~"
	case opening:
		return run + strings.Repeat("_", len(run))
	}
	return strings.Repeat("_", len(run)) + run
}

// othersAt is the asIsTrees.others bits of nodes[index], none before the first.
func othersAt(others map[*Node]uint8, nodes []*Node, index int) uint8 {
	if index < 0 {
		return 0
	}
	return others[nodes[index]]
}

// joinedAsIsTexts is kept, nodes with dropped marks taken off on copies (withoutRunsFailing), with
// each two texts side by side under the same marks joined into one, in kept's own array; nodes
// itself where none was taken off.
func joinedAsIsTexts(nodes, kept []*Node, dropped int) []*Node {
	if dropped == 0 {
		return nodes
	}
	joined := kept[:1]
	for _, node := range kept[1:] {
		previous := joined[len(joined)-1]
		if previous.Type == "text" && node.Type == "text" && (marksEqual(previous.Marks, node.Marks) || sameWrittenMarks(previous.Marks, node.Marks)) {
			joined[len(joined)-1] = &Node{Type: "text", Attrs: previous.Attrs, Text: previous.Text + node.Text, Marks: previous.Marks, Children: previous.Children}
			continue
		}
		joined = append(joined, node)
	}
	return joined
}

// textHasLink reports whether node is a text under a link mark.
func textHasLink(node *Node) bool {
	return node.Type == "text" && HasMark(node, "link")
}

// acrossAsIs is orderMarks' next and following, the marks of the text nodes[index] and of the text
// after it, in a run with U+000B or U+0085 at a text's edge: each ordered as spelling orders it,
// next first, then kept open across such a joint (keptAcrossAsIs), and, in asIsOutsideLinks, with
// every link inside the delimiter marks (runsOutsideLinks); following is ordered with next so
// ordered as the marks written open before it. following comes in as the next text's marks as
// written.
func acrossAsIs(active, next, following []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling, order asIsOrder) ([]Mark, []Mark) {
	next, _ = orderMarks(active, next, nodes, index, escapePipes, wwwBare, spelling, asIsNone)
	next = runsOutsideLinks(keptAcrossAsIs(active, next, nodes, index, escapePipes, wwwBare, spelling), order)
	if index+1 >= len(nodes) {
		return next, nil
	}
	following, _ = orderMarks(next, following, nodes, index+1, escapePipes, wwwBare, spelling, asIsNone)
	return next, runsOutsideLinks(keptAcrossAsIs(next, following, nodes, index+1, escapePipes, wwwBare, spelling), order)
}

// runsOutsideLinks is marks, in asIsOutsideLinks, with a link written before any strong, emphasis
// or strikethrough mark moved inside them all, and a code span's mark still innermost
// (codeInnermost); marks itself in any other order. Every text's marks so ordered, the writer
// closes a link and opens it again wherever a delimiter mark opens or closes among the texts it
// holds, and writes that mark's run outside it, between its syntax and the text beyond it, rather
// than right beside the edge of its own text, which may be U+000B or U+0085: a strong over `Zed`
// and U+000B in a link that holds `A` before it, with an emphasis over both, is written with the
// link closed after `A` and opened again inside both marks. The links side by side point to one
// address, so both readers read them as the one link.
func runsOutsideLinks(marks []Mark, order asIsOrder) []Mark {
	if order != asIsOutsideLinks {
		return marks
	}
	for index, mark := range marks {
		if mark.Type == "link" && hasDelimiterMark(marks[index+1:]) {
			ordered := append(make([]Mark, 0, len(marks)), marks[:index]...)
			ordered = append(ordered, marks[index+1:]...)
			return codeInnermost(append(ordered, mark))
		}
	}
	return marks
}

// keptAcrossAsIs is marks, the marks the text nodes[index] is written under as its spelling orders
// them after active, the marks written open before it, ordered so that no strong, emphasis or
// strikethrough mark is closed and opened again where U+000B or U+0085 stands at the joint of two
// texts (asIsJoint). The writer writes either character as it is, so each run it closes and opens
// again there that stands right beside it opens or closes nothing for goldmark, which takes both
// for whitespace: it reads those runs as text and splits a mark that withoutRunsBesideAsIs keeps
// as one mark written whole. So at such a joint before this text, the longest run of active from
// the outermost whose every mark it carries stays open, as far as its last mark written with a
// delimiter run, since a link or code span closed and opened again there writes its syntax and no
// run (goldmarkHoldsRun); and at such a joint after it, the marks the text after it carries come
// first, where one of them is written with a delimiter run, so that each stays open around the
// marks that close there, each group in its order and a code span's mark innermost
// (codeInnermost). A strong over `b` and a strikethrough, then U+0085 struck, then both over `c`,
// is so written `~~**b**` U+0085 `**c**~~`, not `**~~b~~**~~` U+0085 `~~**~~c~~**`. Each joint is
// judged by the characters at the two texts' edges alone, so a run with neither character there
// is ordered as its spelling orders it.
func keptAcrossAsIs(active, marks []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	before, after := asIsJoint(nodes, index-1), asIsJoint(nodes, index)
	if !before && !after {
		return marks
	}
	kept := 0
	if before {
		kept = sharedOpenMarks(active, marks)
		for kept > 0 && markDelimiter(active[kept-1]) == 0 {
			kept--
		}
	}
	var later []Mark
	if after {
		later = spelledMarks(nodes[index+1], escapePipes, wwwBare, spelling)
	}
	if !slices.ContainsFunc(marks, func(mark Mark) bool { return markDelimiter(mark) != 0 && containsSameMark(later, mark) }) {
		if kept == 0 {
			return marks
		}
		later = nil
	}
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	for _, carried := range []bool{true, false} {
		for _, mark := range marks {
			if !containsSameMark(active[:kept], mark) && containsSameMark(later, mark) == carried {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

// asIsJoint reports whether U+000B or U+0085 (whitespaceAsIs) stands at the joint of the texts
// nodes[left] and nodes[left+1], as the last character of the one or the first of the other outside
// a code span (runSideChar), where the delimiter runs the writer writes between them stand beside
// it. The writer closes every mark before any other node, and past either end.
func asIsJoint(nodes []*Node, left int) bool {
	return left >= 0 && left+1 < len(nodes) && nodes[left].Type == "text" && nodes[left+1].Type == "text" &&
		(whitespaceAsIs(runSideChar(nodes, left, lastRune)) || whitespaceAsIs(runSideChar(nodes, left+1, firstRune)))
}

// delimitedMarks are the marks written with a delimiter run.
var delimitedMarks = []string{"strong", "emphasis", "strike_through"}

// withoutRunsFailing is nodes with each mark of delimitedMarks taken off the texts it covers where
// holds refuses the run it opens at its first text or the one it closes at its last, the texts
// beside them being outside it, on copies; nodes itself where none fails. The second result
// counts the contiguous mark ranges removed.
func withoutRunsFailing(nodes []*Node, holds func(nodes []*Node, outer, inner int, markType string, opening bool) bool) ([]*Node, int) {
	var kept []*Node
	dropped := 0
	for _, markType := range delimitedMarks {
		for first := 0; first < len(nodes); first++ {
			if !markedText(nodes, first, markType) {
				continue
			}
			last := first
			for markedText(nodes, last+1, markType) {
				last++
			}
			if !holds(nodes, first-1, first, markType, true) || !holds(nodes, last+1, last, markType, false) {
				dropped++
				if kept == nil {
					kept = slices.Clone(nodes)
				}
				for index := first; index <= last; index++ {
					text := *kept[index]
					text.Marks = withoutMark(slices.Clone(text.Marks), markType)
					kept[index] = &text
				}
			}
			first = last
		}
	}
	if kept == nil {
		return nodes, 0
	}
	return kept, dropped
}

// goldmarkHoldsRun reports whether the text at a mark's edge can flank its run without a
// link's syntax between them. U+000B and U+0085 are whitespace to goldmark and must be written
// as themselves. A link's possible placements are judged separately by the spelling search.
func goldmarkHoldsRun(nodes []*Node, _, inner int, _ string, opening bool) bool {
	_, insideEdge := runEdges(opening)
	return !whitespaceAsIs(runSideChar(nodes, inner, insideEdge))
}

// linkMayHoldRun leaves a linked edge to readback: a link's brackets may separate its text
// from the delimiter run, but crossing marks can prevent that placement.
func linkMayHoldRun(nodes []*Node, outer, inner int, markType string, opening bool) bool {
	return goldmarkHoldsRun(nodes, outer, inner, markType, opening) || linked(nodes, inner)
}

// clearOfAsIs reports whether neither side of this mark's edge touches U+000B or U+0085.
// Only such edge marks may be removed when no spelling keeps a fused run in both readers.
func clearOfAsIs(nodes []*Node, outer, inner int, _ string, opening bool) bool {
	outside, inside := runEdges(opening)
	return !whitespaceAsIs(runSideChar(nodes, outer, outside)) && !whitespaceAsIs(runSideChar(nodes, inner, inside))
}

// engineHoldsRun reports whether a run of a mark of markType that opens (opening) or closes at the
// edge of the text nodes[inner] next to nodes[outer] can do so for the browser editor's engine as
// far as U+0085, a letter to it (apartAsIs), decides it: where U+0085 stands outside the run, by
// the engine's flanking rules (engineFlanks) with the mark's character inside, so not where that
// is whitespace or punctuation, but for a run of `*` next to a `*`, `_` or `~` as written: the
// writer escapes a `*` or `_` there, so a run opening before one stands before the backslash, and
// one closing after one stands after the character the escape writes, as it does after a `~`,
// which the writer escapes there as `\~` (tildeBeforeAsIs). It holds wherever the writer writes
// something else between the run and U+0085: a link's syntax (linkSyntaxBetween), or the run of a
// mark written with the other delimiter character that starts or ends at that edge (otherRunAt),
// which the writer writes outside a run of `~`, and inside a run of `*` as the `~` the engine
// opens and closes it beside. U+000B outside the run is whitespace to both readers, as a space is,
// and holds it.
func engineHoldsRun(nodes []*Node, outer, inner int, markType string, opening bool) bool {
	delimiter := markDelimiter(Mark{Type: markType})
	outsideEdge, insideEdge := runEdges(opening)
	outside, inside := runSideChar(nodes, outer, outsideEdge), runSideChar(nodes, inner, insideEdge)
	left, right := outer, inner
	if !opening {
		left, right = inner, outer
	}
	if !apartAsIs(outside) || linkSyntaxBetween(nodes, left, right) || otherRunAt(nodes, outer, inner, delimiter) {
		return true
	}
	if opening {
		if inside == '*' || inside == '_' {
			inside = '\\'
		}
		canOpen, _ := engineFlanks(delimiter, outside, inside)
		return canOpen
	}
	_, canClose := engineFlanks(delimiter, inside, outside)
	return canClose
}

// linkSyntaxBetween reports whether a link holds one of two neighboring texts alone.
// It is used after the strict edge pass; link placements that may save a removed mark are
// tried separately, without relying on this static verdict.
func linkSyntaxBetween(nodes []*Node, left, right int) bool {
	return linked(nodes, left) != linked(nodes, right)
}

// tildeBeforeAsIs reports whether the text nodes[index], written under next before the text after
// it, written under following, ends in a `~` right before a delimiter run of `*` alone with U+0085
// (apartAsIs) right after it. The browser editor's engine, which takes U+0085 for a letter, closes
// that run only beside a `~` (engineFlanks), as engineHoldsRun judges it, so the writer writes that
// `~`, where it escapes it, as `\~`, never as its reference, whose `;` would cost the engine the
// run and its mark; goldmark takes the run beside either for one beside punctuation, which closes
// before U+0085, whitespace to it.
func tildeBeforeAsIs(nodes []*Node, index int, next, following []Mark) bool {
	if lastRune(nodes[index].Text) != '~' {
		return false
	}
	shared := sharedMarks(next, following)
	return shared < len(next) && writtenWith(next[shared:], '*') && writtenWith(following[shared:], '*') &&
		apartAsIs(firstAfterDelimiters(nodes, index, next, following))
}

// runEdges is how a run that opens (opening) or closes reads the text outside it and the text
// inside it: the last and the first character for an opening run, the other way round for a
// closing one.
func runEdges(opening bool) (outside, inside func(string) rune) {
	if opening {
		return lastRune, firstRune
	}
	return firstRune, lastRune
}

// otherRunAt reports whether a mark of delimitedMarks written with a delimiter character other
// than delimiter starts or ends between nodes[outer] and nodes[inner]: holds a text of one and not
// of the other.
func otherRunAt(nodes []*Node, outer, inner int, delimiter byte) bool {
	for _, markType := range delimitedMarks {
		if markDelimiter(Mark{Type: markType}) != delimiter && markedText(nodes, outer, markType) != markedText(nodes, inner, markType) {
			return true
		}
	}
	return false
}

// runSideChar is the character of nodes[index], read at its edge by edge, that a delimiter run
// right beside it stands beside: whitespace for a hard break, a line ending, and past either end
// of the textblock; syntaxEdge, punctuation, for a text under a code mark, which stands in its
// backticks, and for any other node that is not text, which stands in its syntax.
func runSideChar(nodes []*Node, index int, edge func(string) rune) rune {
	switch {
	case index < 0 || index >= len(nodes) || nodes[index].Type == "hardbreak":
		return ' '
	case nodes[index].Type != "text" || HasMark(nodes[index], "inlineCode"):
		return syntaxEdge
	}
	return edge(nodes[index].Text)
}

// markedText reports whether nodes[index] is a text under a mark of markType; none is past either
// end.
func markedText(nodes []*Node, index int, markType string) bool {
	return index >= 0 && index < len(nodes) && nodes[index].Type == "text" && HasMark(nodes[index], markType)
}

// linked reports whether nodes[index] is a text under a link mark (markedText).
func linked(nodes []*Node, index int) bool {
	return markedText(nodes, index, "link")
}

// endsAsIs reports whether node is a text whose first or last character is U+000B or U+0085
// (whitespaceAsIs), read without decoding it, since every Render looks at every inline node so.
func endsAsIs(node *Node) bool {
	return node.Type == "text" && (strings.HasPrefix(node.Text, "\v") || strings.HasPrefix(node.Text, "\u0085") ||
		strings.HasSuffix(node.Text, "\v") || strings.HasSuffix(node.Text, "\u0085"))
}

// whitespaceAsIs reports whether char is U+000B or U+0085: whitespace to goldmark
// (util.IsSpaceRune) that the writer writes as it is, since both readers decode its reference as
// U+FFFD (referenceDecodesBack), and the only such characters.
func whitespaceAsIs(char rune) bool {
	return char == '\v' || char == '\u0085'
}

// engineFlanks is whether a run of delimiter between before and after can open and close for the
// browser editor's engine: by the flanking rules with its classes (literalEnd, literalPunctuation),
// and for a run of `*` also where a `*`, `_` or `~` follows it or precedes it (emphasisParser's
// editorRules).
func engineFlanks(delimiter byte, before, after rune) (canOpen, canClose bool) {
	canOpen = !literalEnd(after) && (!literalPunctuation(after) || engineNeutral(before))
	canClose = !literalEnd(before) && (!literalPunctuation(before) || engineNeutral(after))
	if delimiter == '*' {
		canOpen = canOpen || after == '*' || after == '_' || after == '~'
		canClose = canClose || before == '*' || before == '_' || before == '~'
	}
	return canOpen, canClose
}

// flankingClass is a character's class to the flanking rules.
type flankingClass uint8

const (
	flankingLetter flankingClass = iota
	flankingPunctuation
	flankingWhitespace
)

// goldmarkClassInside is the class goldmark (util.IsPunctRune, util.IsSpaceRune) takes char for,
// written right inside a delimiter run, where whitespace the writer writes as a reference there
// (escapedAsReference) is punctuation.
func goldmarkClassInside(char rune) flankingClass {
	switch {
	case escapedAsReference(char) || util.IsPunctRune(char):
		return flankingPunctuation
	case util.IsSpaceRune(char):
		return flankingWhitespace
	}
	return flankingLetter
}

// engineClassInside is goldmarkClassInside for the browser editor's engine (literalPunctuation,
// literalEnd).
func engineClassInside(char rune) flankingClass {
	switch {
	case escapedAsReference(char) || literalPunctuation(char):
		return flankingPunctuation
	case literalEnd(char):
		return flankingWhitespace
	}
	return flankingLetter
}

// turnsBetween reports whether a fused delimiter run between characters of the classes one and
// other can both close and open: between two letters or two punctuation characters.
func turnsBetween(one, other flankingClass) bool {
	return one == other && one != flankingWhitespace
}

// flanksAsReference reports whether char, written right beside a delimiter run, may be written as
// its numeric reference, punctuation to both readers, for the run to open or close: where either
// reader takes char for a letter as it is (outsideNeutral) and both decode its reference back to
// it (referenceDecodesBack). Both decode a reference to a control character other than a tab,
// a line feed, a form feed and a carriage return, such as U+0085, or to a noncharacter as U+FFFD,
// so such a character is written as it is, and the run beside it may stay literal delimiters.
func flanksAsReference(char rune) bool {
	return !outsideNeutral(char) && referenceDecodesBack(char)
}

// edgeNeutral reports whether char, the first or last character of a text written right inside a
// delimiter run, is whitespace or punctuation to the flanking rules as the writer writes it there:
// whitespace outside ASCII stands there as its numeric reference (markEdgeSpace), punctuation to
// both readers, though goldmark reads a raw byte-order mark as a letter. Outside the run such a
// character is written as it is, so a run beside it there takes flankingNeutral.
func edgeNeutral(char rune) bool {
	return flankingNeutral(char) || markEdgeSpace(char)
}

// CloseBlock pairs the runs a textblock leaves once its inline markdown is all read, where
// goldmark's parser pairs its own list (parser/parser.go:1275-1278 at v1.8.6), and drops the list
// so the next textblock starts its own. Goldmark calls every inline parser's CloseBlock as each
// block closes; the link parser's, which turns the labels a block leaves open into text, may run
// before or after it, and neither changes how a run pairs.
func (emphasisParser) CloseBlock(_ ast.Node, _ text.Reader, pc parser.Context) {
	if delimiters, _ := pc.Get(delimitersKey).(*delimiterList); delimiters != nil {
		delimiters.pairTextblock()
		pc.Set(delimitersKey, nil)
	}
}

// tildeParser reads a `~` delimiter run as the browser editor's strikethrough
// (micromark-extension-gfm-strikethrough) does: a run of three or more is text, and so is a run
// directly after a `~`, unless a backslash escapes that `~` (escapedTilde), since micromark refuses
// a run after a `~` only where the event before is no character escape. Its runs pair only with a
// run of their own length (tildeDelimiters).
//
// Under storedRules and flankingRules it reads a run as goldmark's strikethrough does: a run
// directly after any `~`, escaped or not, is text, and runs of either length pair.
//
// Goldmark scans a run after a `~` before it refuses it, so a run of n tildes cost n scans of the
// rest of it; returning before the scan keeps that result and makes the run linear (LEGION-465). A
// run after an escaped `~` is scanned once, and the run after it is refused again before its scan.
//
// With engine set it judges a run's flanking by the browser editor's engine's classes
// (engineFlanks), as micromark's strikethrough does, rather than goldmark's (engineMarkdown).
type tildeParser struct {
	rules  delimiterRules
	engine bool
}

func (tildeParser) Trigger() []byte {
	return []byte{'~'}
}

func (p tildeParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	if before == '~' && (p.rules != editorRules || !escapedTilde(parent, block.Source(), segment.Start-1)) {
		return nil
	}
	node := parser.ScanDelimiter(line, before, 1, tildeDelimiters{rules: p.rules})
	if node == nil {
		return nil
	}
	// Coverage counts no statements inside Goldmark's loop over the run.
	scanWork.Add(uint64(node.OriginalLength))
	if node.OriginalLength > 2 {
		return nil
	}
	if p.engine {
		after := ' '
		if node.OriginalLength < len(line) {
			after = util.ToRune(line, node.OriginalLength)
		}
		node.CanOpen, node.CanClose = engineFlanks('~', before, after)
	}
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	delimitersOf(pc).push(node, p.rules)
	return node
}

// escapedTilde reports whether a backslash escapes the `~` at index of source: an odd run of
// backslashes stands before it (escapedByBackslashes) in the text goldmark's inline loop read up to
// it. The loop appends the text it read since the last inline node as parent's last child before it
// offers a parser the next character (parser/parser.go:1218-1221 at v1.8.6), so a backslash an
// inline node took is not counted: in `www.a.com/~x\~~~`, the `\` ends the bare URL, and micromark,
// which reads it as the URL's, refuses the runs after the `~` it does not escape.
func escapedTilde(parent ast.Node, source []byte, index int) bool {
	read, ok := parent.LastChild().(*ast.Text)
	if !ok || read.Segment.Stop != index+1 || read.Segment.Start > index {
		return false
	}
	return escapedByBackslashes(source[read.Segment.Start:index+1], index-read.Segment.Start)
}

// tildeDelimiters pairs an opener and a closer of `~`: under editorRules only runs of one length,
// which a pair then uses up whole, and under storedRules and flankingRules, as goldmark's
// strikethrough, any two. A pair is a strikethrough mark, which charges the parse's element count
// nothing, as goldmark's strikethrough charged none.
type tildeDelimiters struct{ rules delimiterRules }

func (tildeDelimiters) IsDelimiter(b byte) bool {
	return b == '~'
}

func (t tildeDelimiters) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	return opener.Char == closer.Char && (t.rules != editorRules || opener.Length == closer.Length)
}

func (tildeDelimiters) OnMatch(int) ast.Node {
	return extensionast.NewStrikethrough()
}

// emphasisDelimiters pairs an opener and a closer of one character. CommonMark's rule of three
// keeps a run that can both open and close from pairing where the two runs' lengths sum to a
// multiple of three and the closer's is not one. The browser editor's parser (micromark) judges
// the lengths the runs have left after the pairs already made from them, where goldmark judges
// the lengths they were written with (Delimiter.CalcComsumption): in `***a.****&#32;b*`, once
// the strong pair is made, the engine leaves as text the `**` the closer has left, where goldmark
// pairs one of them with the opener's last `*`. The pairing asks this before it measures a pair, as
// goldmark's does (delimiterList.advance), and the rule is the only reader of OriginalLength after
// a run is scanned, so CanOpenCloser gives both runs their remaining length as that. Each pair it
// makes is a mark, which count, the parse's share of its write's element count when the parse
// counts them, is charged for. Pairing runs once a textblock's runs are all read, so the pairs it
// makes after the guard has passed are only those of the runs pushed before it, at most the
// guard's count: refusing a mebibyte line of `a_b*` or `*a*` allocates about 30 MiB.
type emphasisDelimiters struct{ count *parseCount }

func (emphasisDelimiters) IsDelimiter(b byte) bool {
	return b == '*' || b == '_'
}

func (emphasisDelimiters) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	if opener.Char != closer.Char {
		return false
	}
	opener.OriginalLength, closer.OriginalLength = opener.Length, closer.Length
	return true
}

func (d emphasisDelimiters) OnMatch(consumes int) ast.Node {
	if d.count != nil {
		d.count.charge(1, d.count.last)
	}
	return ast.NewEmphasis(consumes)
}
