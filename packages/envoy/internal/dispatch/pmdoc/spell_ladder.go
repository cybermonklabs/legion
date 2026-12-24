package pmdoc

import (
	"iter"
	"slices"
	"strings"

	"github.com/yuin/goldmark/parser"
)

// rung is a spelling of a node of the five writers, in the order a ladder tries them. The rungs
// before rungNearest are faithful; from rungNearest on, each loses the node (a Loss).
type rung uint8

const (
	// rungAsWritten is the node as written, in the renderer's first choice: the shortest faithful
	// spelling the line judgement predicts (writeTitle, spelledLanguage, the heading's form).
	rungAsWritten rung = iota
	// rungReferences is a title with each line feed `&#10;` and each carriage return `&#13;`.
	rungReferences
	// rungDelimiter is a code span behind a delimiter of one or two backticks, the shorter that
	// equals no run of backticks in its text, which opens no fence at a line start.
	rungDelimiter
	// rungHeadingForm is a code span in a level-one or level-two heading, the heading setext where
	// its first choice is ATX.
	rungHeadingForm
	// rungNearest is the nearest spelling where spellWalk predicts that the node as written
	// misreads.
	rungNearest
	rungFallback
	// rungRemoval takes the node out, with the whitespace its removal exposes (removeEntry).
	rungRemoval
	// rungSpace is one space in the place of a node between two texts, which no removal there
	// joins into a delimiter run or a construct.
	rungSpace
)

// sourceRungs is the rung the markdown a parse read writes a node at, where the node's bytes there
// are exactly that rung's, for each ladder the node can stand on: a code span's (code), and a
// link's or an image's titles' (title). Spell starts the node there (ladderNode.startAt), so an
// upload of a document's stored bytes spells each node as those bytes stand and its read-back
// judges that spelling. Its zero value is every ladder's first choice, where a node no markdown
// wrote, or one whose bytes no rung writes, starts: a room's edit's, a JSON write's.
type sourceRungs struct {
	code, title rung
}

// ladderKind is the writer a ladderNode's node is of.
type ladderKind uint8

const (
	ladderLinkTitle ladderKind = iota
	ladderImageTitle
	ladderCode
	ladderHTML
	ladderLanguage
	ladderFrontmatter
)

func (k ladderKind) writer() string {
	switch k {
	case ladderLinkTitle, ladderImageTitle:
		return WriterTitle
	case ladderCode:
		return WriterCode
	case ladderHTML:
		return WriterHTML
	case ladderLanguage:
		return WriterLanguage
	}
	return WriterFrontmatter
}

// fallbackShape is the shape a Loss names for a node of the kind in its fallback.
func (k ladderKind) fallbackShape() string {
	switch k {
	case ladderLinkTitle, ladderImageTitle, ladderCode:
		return "line-break"
	case ladderLanguage:
		return "escaped-character"
	}
	return "paragraph-text"
}

// ladderNode is one node of a top-level block holding one of the five writers' shapes, with its
// ladder of rungs and the rung it stands at. path is its place under the block: the textblock
// holding an inline node, whose children from to it is in the block's nearest spelling, or the
// block itself (from -1).
type ladderNode struct {
	kind     ladderKind
	blockID  string
	path     []int
	from, to int
	// written is the node as written, a run of inline nodes or the block, and spelled its nearest
	// spelling (written itself where spellWalk predicts no loss).
	written, spelled []*Node
	// texts is a code span's texts as written, each carriage return as the line feed it reads as
	// (codeSpans), and returns whether the node holds a carriage return no spelling keeps.
	texts   []string
	returns bool
	// nearest is the shapes the nearest spelling loses, and delimiter rungDelimiter's.
	nearest   []string
	delimiter string
	ladder    []rung
	at        int
	// first is the rung the node starts at (startAt): a faithful node is never restored past it,
	// so a node a parse read keeps the spelling its markdown wrote wherever that reads back.
	first int
	// bound reports that the document byte bound took the node to its fallback (documentSpeller.fit),
	// and cutWhenBound that it stood lossy in a block the work bound stopped (stoppedShort) when the
	// bound first took it, so it stays a node the stop cut (Loss.Cut).
	bound, cutWhenBound bool
	// untried reports that each faithful rung of the node writes a line no paragraph keeps
	// (holdsUnkeptLine), or that the walk stopped judging before it judged them (spellBudget.judges):
	// it starts at its first lossy rung, and no restore tries a faithful one.
	untried bool
	// trimmed reports that the node's removal took out the whitespace it exposed (removeEntry),
	// which its loss names.
	trimmed bool
	// upper is the most bytes the node's fallback can save.
	upper int
}

// startAt starts the node at r, the rung the markdown it was parsed from writes it at
// (sourceRungs), where r is on its ladder, and at its first choice otherwise.
func (n *ladderNode) startAt(r rung) {
	if at := slices.Index(n.ladder, r); at > 0 {
		n.at, n.first = at, at
	}
}

// startShared starts at its first choice each node a parse started past it (startAt) whose title
// or code span's text another node of its block starts at another rung: a render reads one rung for
// each such text of a block (spellRungs), so neither keeps the spelling its markdown wrote.
func startShared(nodes []*ladderNode) {
	starts := map[string]rung{}
	shared := map[string]bool{}
	for _, n := range nodes {
		for _, key := range n.rungKeys() {
			if at, seen := starts[key]; seen && at != n.rung() {
				shared[key] = true
			}
			starts[key] = n.rung()
		}
	}
	if len(shared) == 0 {
		return
	}
	for _, n := range nodes {
		if n.first > 0 && slices.ContainsFunc(n.rungKeys(), func(key string) bool { return shared[key] }) {
			n.at, n.first = 0, 0
		}
	}
}

// rungKeys is each text a render keys the node's rung by in its block (addRung): a title node's
// titles and a code span's text, apart by kind, and none for a node untried, which no render reads
// at a faithful rung.
func (n *ladderNode) rungKeys() []string {
	var keys []string
	switch {
	case n.untried:
	case n.kind == ladderLinkTitle || n.kind == ladderImageTitle:
		for title := range n.keyedTitles() {
			keys = append(keys, `"`+title)
		}
	case n.kind == ladderCode:
		keys = append(keys, "`"+n.codeKey(false))
	}
	return keys
}

// keyedTitles is each of a title node's titles that a render keys its rung by: every one that is
// not empty.
func (n *ladderNode) keyedTitles() iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, title := range n.titles() {
			if title != "" && !yield(title) {
				return
			}
		}
	}
}

// startUntried sets the node at its first lossy rung where no faithful rung of its reads back in
// any place (untried).
func (n *ladderNode) startUntried(untried bool) {
	if n.untried = untried; untried {
		n.at = slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest })
	}
}

// oneHTMLConstruct reports whether value, read as inline content after a text, is exactly one
// HTML node of that value. No faithful rung of an HTML value changes its bytes, and text written
// after it cannot make it one node of the same value, so a value that is not reads back as other
// nodes wherever a line holds it with other content; alone on its line it can still read back as
// a block of HTML, which htmlLadder leaves to the walk's judgement. A value holding a carriage
// return or a U+0000, which a read changes, and one whose read is refused, such as a later line a
// directive's syntax opens, are not judged here: holdsUnkeptLine judges their lines. The spelling u
// counts what it reads; once u stops judging (spellBudget.judges), no value is one.
func oneHTMLConstruct(value string, u *spellBudget) bool {
	if !u.judges() {
		return false
	}
	spellScanWork.Add(2 * uint64(len(value)))
	if strings.ContainsAny(value, "\r\x00") {
		return true
	}
	source := "x " + value
	spellCopyWork.Add(uint64(len(source)))
	nodes, err := readInline(source, inlineMarkdown.run, withSpelling(parser.NewContext(), u), nil)
	return err != nil || len(nodes) == 2 && nodes[1].Type == "html" && attrsOf[HTMLAttrs](nodes[1].Attrs.Core).Value.Value() == value
}

// breakLinePlace is where an HTML value stands as to the line a hard break opens: off it, on it, or
// either, where only a code span's or an HTML value's line feed stands between the two, which ends
// that line at that node's faithful rungs alone, so the other nodes' rungs decide.
type breakLinePlace int

const (
	offBreakLine breakLinePlace = iota
	onBreakLine
	eitherBreakLine
)

// holdsUnkeptLine reports whether text, a code span's (code) or an HTML value's at place, holds a
// later line that no faithful rung of its writer keeps in its paragraph, whatever that paragraph
// holds: each line between two line feeds, and a code span's last line too, before the backtick
// every rung closes it with. A code span's rungs, and an HTML value's off the line a hard break
// opens, write each later line raw, so such a line is unkept where codeLineReadsOn refuses it in the
// node's containers (context) both after a line of one table cell and after a line of two, since
// only a table's delimiter row reads otherwise for another line before it. In a list, a quote or a
// footnote that line is lazy, which reads no setext underline, so there it is unkept only where it
// is refused after such a line inside a quote as well. An HTML value on the line a hard break opens
// has each later line written four columns in where that keeps it (writeInlineHTML), so there a
// line is unkept only where no indentation keeps it: spaces and tabs alone, which end the paragraph,
// a typed block's opening, and, where no quote's marker opens the line, any line the browser
// editor's parser refuses as a directive (paragraphDirectiveReason). An HTML value either place may
// hold is untried only where each holds an unkept line.
func holdsUnkeptLine(text string, code bool, place breakLinePlace, context blockContext) bool {
	lines := strings.Split(LineFeeds(text), "\n")
	spellScanWork.Add(uint64(2 * len(text)))
	if len(lines) < 2 {
		return false
	}
	later := lines[1 : len(lines)-1 : len(lines)-1]
	if code {
		closer := "`"
		if inlineCodePadding(text) {
			closer = " `"
		}
		later = append(later, lines[len(lines)-1]+closer)
	}
	lazy := context.inList || context.inQuote || context.inFootnote
	unkeptOff := func(line string) bool {
		for _, before := range []string{"x", "x|x"} {
			if codeLineReadsOn(func() string { return before }, line, context) ||
				lazy && codeLineReadsOn(func() string { return "> " + before }, line, context) {
				return false
			}
		}
		return true
	}
	unkeptOn := func(line string) bool {
		trimmed := strings.Trim(line, " \t")
		_, refused := browserLineReason(trimmed)
		return trimmed == "" || paragraphTypedOpening.MatchString(trimmed) || refused && !context.inQuote
	}
	switch {
	case code || place == offBreakLine:
		return slices.ContainsFunc(later, unkeptOff)
	case place == onBreakLine:
		return slices.ContainsFunc(later, unkeptOn)
	}
	return slices.ContainsFunc(later, unkeptOn) && slices.ContainsFunc(later, unkeptOff)
}

func (n *ladderNode) rung() rung { return n.ladder[n.at] }

func (n *ladderNode) faithful() bool { return n.rung() < rungNearest }

// removal is the index of the node's removal on its ladder: its last rung where it has none (front
// matter inside a block).
func (n *ladderNode) removal() int {
	if index := slices.Index(n.ladder, rungRemoval); index >= 0 {
		return index
	}
	return len(n.ladder) - 1
}

// shapes is what the node loses at its rung: at its removal, or at a fallback that writes nothing
// (removes), the node, and the whitespace its removal took out where it took any (trimmed).
func (n *ladderNode) shapes() []string {
	switch {
	case n.removes() && n.trimmed:
		return []string{"removed", "whitespace"}
	case n.removes() || n.rung() == rungSpace:
		return []string{"removed"}
	case n.rung() == rungFallback:
		return []string{n.kind.fallbackShape()}
	case n.rung() == rungNearest:
		return n.nearest
	}
	if n.returns {
		return []string{"carriage-return"}
	}
	return nil
}

// nearestLossy is the place in the node's ladder of its nearest spelling that loses it, its first
// rung from rungNearest on, which every ladder holds: the spelling the work bound leaves it at.
func (n *ladderNode) nearestLossy() int {
	return slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest })
}

// fallback is the place in the node's ladder of its fallback, or of its removal where it has none,
// -1 for neither.
func (n *ladderNode) fallback() int {
	if index := slices.Index(n.ladder, rungFallback); index >= 0 {
		return index
	}
	return slices.Index(n.ladder, rungRemoval)
}

// movesToFallback reports whether the node stands before its fallback, which toFallback takes it to.
func (n *ladderNode) movesToFallback() bool { return n.at < n.fallback() }

// toFallback takes the node to its fallback, and reports whether that moved it.
func (n *ladderNode) toFallback() bool {
	moves := n.movesToFallback()
	if moves {
		n.at = n.fallback()
	}
	return moves
}

// movesPastFallback reports whether the node stands at its fallback or past it, below its last
// rung, where a step past its fallback takes it one byte rung on.
func (n *ladderNode) movesPastFallback() bool {
	fallback := n.fallback()
	return fallback >= 0 && n.at >= fallback && n.at < len(n.ladder)-1
}

// removes reports whether the node writes nothing at its rung: its removal, or an HTML value whose
// text holds nothing a paragraph keeps at its fallback, which takes out what its removal takes out.
func (n *ladderNode) removes() bool {
	return n.rung() == rungRemoval || n.kind == ladderHTML && n.rung() == rungFallback && plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value()) == ""
}

// bytesAt is the markdown an inline node writes at the at-th rung of its ladder, as far as the
// bound's savings (savedBy) read it: its delimiters, the text it writes as it stands and its line
// breaks, with no escape of a text it holds.
func (n *ladderNode) bytesAt(at int) string {
	held := n.at
	n.at = at
	defer func() { n.at = held }()
	if n.removes() {
		return ""
	}
	switch r := n.rung(); {
	case r == rungSpace:
		return " "
	case n.kind == ladderHTML:
		switch r {
		case rungNearest:
			if node := n.spelled[0]; node.Type != "html" {
				return node.Text
			}
			return attrsOf[HTMLAttrs](n.spelled[0].Attrs.Core).Value.Value()
		case rungFallback:
			return plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value())
		}
		return attrsOf[HTMLAttrs](n.asRead(n.written[0]).Attrs.Core).Value.Value()
	case n.kind == ladderCode:
		var text strings.Builder
		for offset, node := range n.spelled {
			switch r {
			case rungNearest:
				text.WriteString(node.Text)
			case rungFallback:
				text.WriteString(lineBreaksAsSpaces(n.texts[offset]))
			default:
				text.WriteString(n.texts[offset])
			}
		}
		delimiter := n.delimiter
		if r != rungDelimiter {
			delimiter = strings.Repeat("`", longestRun(text.String(), '`')+1)
			spellScanWork.Add(uint64(text.Len()))
			spellCopyWork.Add(uint64(len(delimiter)))
		}
		spellCopyWork.Add(uint64(2*len(delimiter) + 2*text.Len()))
		return delimiter + text.String() + delimiter
	case n.kind == ladderLinkTitle:
		link, _ := titledLinkBreak(n.written[0])
		attrs := attrsOf[LinkAttrs](link.Attrs.Core)
		var label strings.Builder
		for _, node := range n.written {
			label.WriteString(node.Text)
		}
		spellCopyWork.Add(uint64(label.Len()))
		written := "[" + label.String() + "](" + attrs.Href.Value() + n.titleAt(attrs.Title.Value()) + ")"
		spellCopyWork.Add(uint64(len(written)))
		return written
	case n.kind == ladderImageTitle:
		image := attrsOf[ImageAttrs](n.written[0].Attrs.Core)
		written := "![" + image.Alt.Value() + "](" + image.Src.Value() + n.titleAt(image.Title.Value()) + ")"
		spellCopyWork.Add(uint64(len(written)))
		if image.Link.Value() != "" {
			written = "[" + written + "](" + image.Link.Value() + n.titleAt(image.LinkTitle.Value()) + ")"
			spellCopyWork.Add(uint64(len(written)))
		}
		return written
	}
	return ""
}

// titleAt is a title as the node's rung writes it after a destination: none where it is empty or
// taken out, each line break as its reference at rungReferences and as a space at its fallback.
func (n *ladderNode) titleAt(title string) string {
	switch r := n.rung(); {
	case title == "" || r >= rungRemoval:
		return ""
	case r == rungReferences:
		spellScanWork.Add(uint64(len(title)))
		title = strings.NewReplacer("\n", "&#10;", "\r", "&#13;").Replace(title)
		spellCopyWork.Add(uint64(len(title)))
	case r >= rungFallback:
		title = lineBreaksAsSpaces(title)
	}
	spellCopyWork.Add(uint64(len(title) + len(` ""`)))
	return ` "` + title + `"`
}

// savedBy is how many bytes the node's step to the at-th rung of its ladder saves (bytesAt).
func (n *ladderNode) savedBy(at int) int {
	return len(n.bytesAt(n.at)) - len(n.bytesAt(at))
}

// titles is each title a title node writes: a link's, or an image's title and link title.
func (n *ladderNode) titles() []string {
	if n.kind == ladderLinkTitle {
		link, _ := titledLinkBreak(n.written[0])
		return []string{attrsOf[LinkAttrs](link.Attrs.Core).Title.Value()}
	}
	image := attrsOf[ImageAttrs](n.written[0].Attrs.Core)
	return []string{image.Title.Value(), image.LinkTitle.Value()}
}

// codeKey is a code span's text as a render writes it: as written in a render of the tree as
// given, and with each carriage return as its line feed in Spell's own.
func (n *ladderNode) codeKey(asGiven bool) string {
	if !asGiven {
		text := strings.Join(n.texts, "")
		spellCopyWork.Add(uint64(len(text)))
		return text
	}
	var text strings.Builder
	for _, node := range n.written {
		text.WriteString(node.Text)
	}
	spellCopyWork.Add(uint64(text.Len()))
	return text.String()
}

// ladderNodes is each node of block, written in its nearest spelling as spelled, that holds one
// of the five writers' shapes, in document order, with its ladder. w is the walk that spelled it.
func ladderNodes(spelled *Node, w *spellWalk) []*ladderNode {
	var nodes []*ladderNode
	writtenOf := func(node *Node) *Node {
		if written := w.origin[node]; written != nil {
			return written
		}
		return node
	}
	var visit func(node *Node, path []int, blockID string, prefix int, context blockContext)
	visit = func(node *Node, path []int, blockID string, prefix int, context blockContext) {
		if id := node.ID(); id != "" {
			blockID = id
		}
		at := slices.Clone(path)
		switch node.Type {
		case "frontmatter":
			nodes = append(nodes, frontmatterLadder(writtenOf(node), node, at, blockID, w))
			return
		case "code_block":
			if written := writtenOf(node); written.Type == "frontmatter" {
				nodes = append(nodes, frontmatterLadder(written, node, at, blockID, w))
			} else if languageCandidate(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()) {
				nodes = append(nodes, languageLadder(node, at, blockID))
			}
			return
		case "paragraph", "heading":
			nodes = append(nodes, inlineLadders(node, at, blockID, prefix, context, writtenOf, w)...)
			return
		case "blockquote":
			prefix += len("> ")
		case "list_item":
			prefix += len("999999999. ")
		case "footnote_definition":
			prefix += len(definitionIndent)
		}
		context = context.within(node)
		for index, child := range node.Children {
			visit(child, append(at, index), blockID, prefix, context)
		}
	}
	visit(spelled, nil, "", 0, blockContext{spelling: w.spelling})
	return nodes
}

func frontmatterLadder(written, spelled *Node, path []int, blockID string, w *spellWalk) *ladderNode {
	text := literalText(written)
	n := &ladderNode{kind: ladderFrontmatter, blockID: blockID, path: path, from: -1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(text), nearest: w.shapes[spelled], upper: len(text) + len("```\n\n```")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	if len(path) == 0 {
		n.ladder = append(n.ladder, rungRemoval)
	}
	return n
}

func languageLadder(block *Node, path []int, blockID string) *ladderNode {
	language := attrsOf[CodeBlockAttrs](block.Attrs.Core).Language.Value()
	n := &ladderNode{kind: ladderLanguage, blockID: blockID, path: path, from: -1, written: []*Node{block}, spelled: []*Node{block},
		upper: 5*len(language) + 2*len(codeBlockFence(block))}
	n.ladder = []rung{rungAsWritten}
	if attrsOf[CodeBlockAttrs](languageFallback(block).Attrs.Core).Language.Value() != language {
		n.ladder = append(n.ladder, rungFallback)
	}
	n.ladder = append(n.ladder, rungRemoval)
	return n
}

// inlineLadders is the ladder nodes among textblock's inline nodes, by where each starts. prefix
// is the most bytes its containers write ahead of a line, which a code span's or an HTML value's
// later line written behind it adds, and context names those containers. An HTML value stands on
// the line a hard break opens as htmlOnBreakLines finds it (walkBreakLines), in a paragraph outside
// a table cell or in a heading of level one or two: on it where no line ending stands between the
// two at the faithful rungs of the nodes between, and on either where only a code span's or an HTML
// value's line feed does (breakLinePlace).
func inlineLadders(textblock *Node, path []int, blockID string, prefix int, context blockContext, writtenOf func(*Node) *Node, w *spellWalk) []*ladderNode {
	children := textblock.Children
	var nodes []*ladderNode
	plain := func(index int) bool {
		return index >= 0 && index < len(children) && children[index].Type == "text" && !isCodeText(children[index])
	}
	add := func(n *ladderNode, join bool) {
		n.blockID, n.path = blockID, path
		n.ladder = append(n.ladder, rungRemoval)
		if join && plain(n.from-1) && plain(n.to) {
			n.ladder = append(n.ladder, rungSpace)
		}
		nodes = append(nodes, n)
	}
	places := make([]breakLinePlace, len(children))
	if !context.inTable && (textblock.Type == "paragraph" || HeadingLevel(textblock) <= 2) {
		plainLineEnd := func(node *Node) bool {
			return node.Type == "text" && !isCodeText(node) && writtenOf(node).Type == "text" && writtenLineEnd(node)
		}
		walkBreakLines(children, plainLineEnd, func(index int, open bool) {
			if open {
				places[index] = eitherBreakLine
			}
		})
		walkBreakLines(children, func(node *Node) bool { return writtenLineEnd(writtenOf(node)) }, func(index int, open bool) {
			if open {
				places[index] = onBreakLine
			}
		})
	}
	for index, node := range children {
		written := writtenOf(node)
		switch node.Type {
		case "image":
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			title, linkTitle := image.Title.Value(), image.LinkTitle.Value()
			switch {
			case holdsLineBreak(title) || holdsLineBreak(linkTitle):
				n := &ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title) + titleUpper(linkTitle)}
				n.startAt(node.source.title)
				add(n, false)
			case unlinkedTitle(image):
				add(&ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten}, upper: len(linkTitle) + len(` ""`)}, false)
			}
		case "html":
			add(htmlLadder(written, node, index, prefix, places[index], context, w), true)
		case "text":
			if written != node && written.Type == "html" {
				add(htmlLadder(written, node, index, prefix, places[index], context, w), true)
			}
		}
		if node.Type != "text" {
			continue
		}
		if link, titled := titledLinkBreak(node); titled && (index == 0 || !sameLinkTitle(children[index-1], link)) {
			end := index + 1
			for end < len(children) && sameLinkTitle(children[end], link) {
				end++
			}
			title := attrsOf[LinkAttrs](link.Attrs.Core).Title.Value()
			n := &ladderNode{kind: ladderLinkTitle, from: index, to: end, written: children[index:end:end], spelled: children[index:end:end],
				ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title)}
			n.startAt(node.source.title)
			add(n, false)
		}
		if isCodeText(node) && (index == 0 || !isCodeText(children[index-1])) {
			if n := codeLadder(textblock, index, prefix, context, writtenOf, w); n != nil {
				add(n, true)
			}
		}
	}
	slices.SortStableFunc(nodes, func(left, right *ladderNode) int { return left.from - right.from })
	return nodes
}

func htmlLadder(written, spelled *Node, index, prefix int, place breakLinePlace, context blockContext, w *spellWalk) *ladderNode {
	value := attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value()
	spellScanWork.Add(uint64(len(value)))
	n := &ladderNode{kind: ladderHTML, from: index, to: index + 1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(value), nearest: w.shapes[spelled], upper: 5*len(value) + (prefix+2)*strings.Count(value, "\n")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	// A value the walk keeps where it stands (nearestHTML) reads back there, a block of HTML alone on
	// its line among them, which is no one inline construct and whose later lines no paragraph holds.
	// Once the walk stops judging, one it did not keep starts untried with no parse, at the spelling
	// the stop leaves it at (leaveUnread).
	n.startUntried(spelled != written && (holdsUnkeptLine(value, false, place, context) || !oneHTMLConstruct(value, context.spelling)))
	return n
}

// codeLadder is the ladder node of the code span of textblock's run of code text nodes from index,
// or nil where the span holds no line break and no run of two backticks, which every render writes
// as it is.
func codeLadder(textblock *Node, index, prefix int, context blockContext, writtenOf func(*Node) *Node, w *spellWalk) *ladderNode {
	children := textblock.Children
	end := index
	for end < len(children) && isCodeText(children[end]) {
		end++
	}
	written := make([]*Node, 0, end-index)
	var nearest []string
	breaks := 0
	for _, node := range children[index:end] {
		original := writtenOf(node)
		if original != node && nearest == nil {
			nearest = w.shapes[node]
		}
		written = append(written, original)
		breaks += strings.Count(original.Text, "\n") + strings.Count(original.Text, "\r")
		spellScanWork.Add(2 * uint64(len(original.Text)))
	}
	span := codeSpans(written)[0]
	text := strings.Join(span.texts, "")
	spellCopyWork.Add(uint64(len(text)))
	if breaks == 0 && longestRun(text, '`') < 2 {
		return nil
	}
	n := &ladderNode{kind: ladderCode, from: index, to: end, written: written, spelled: children[index:end:end], texts: span.texts,
		returns: span.returns, nearest: nearest, upper: (prefix+1)*breaks + len("\n===")}
	n.ladder = []rung{rungAsWritten}
	if n.delimiter = shortDelimiter(text, nil); n.delimiter != "" {
		n.ladder = append(n.ladder, rungDelimiter)
	}
	if textblock.Type == "heading" && HeadingLevel(textblock) <= 2 && !holdsHardBreak(children) && !holdsTitleLineBreak(children) {
		feeds := false
		for _, node := range children {
			feeds = feeds || isCodeText(node) && holdsLineBreak(writtenOf(node).Text)
		}
		if !feeds {
			n.ladder = append(n.ladder, rungHeadingForm)
		}
	}
	for at, node := range children[index:end] {
		if node.Text != span.texts[at] {
			n.ladder = append(n.ladder, rungNearest)
			break
		}
	}
	if breaks > 0 {
		n.ladder = append(n.ladder, rungFallback)
	}
	// A run of several code nodes was not read from one span, so no one fence stands for it.
	if len(written) == 1 {
		n.startAt(written[0].source.code)
	}
	n.startUntried(holdsUnkeptLine(text, true, offBreakLine, context))
	return n
}

// codeSourceRung is the rung codeLadder starts a code span holding text at, read from the fence
// backticks its markdown opens and closes it with: rungDelimiter behind shortDelimiter's,
// rungHeadingForm behind the first choice's in a heading written setext, and its first choice
// otherwise. tally is the record of the parse's counts, nil for none (tallyKey).
func codeSourceRung(text string, fence int, setext bool, tally *parseTally) rung {
	switch {
	case fence == longestRun(text, '`')+1:
		if setext {
			return rungHeadingForm
		}
	case fence == 1 || fence == 2:
		if fence == len(shortDelimiter(text, tally)) {
			return rungDelimiter
		}
	}
	return rungAsWritten
}

// shortDelimiter is rungDelimiter's delimiter for a code span holding text, or "" where the first
// choice's, one backtick more than the longest run, is one or two backticks already, or where text
// holds a run of one and a run of two. Where a parse asks, tally is the record of its counts
// (tallyKey), nil for none.
func shortDelimiter(text string, tally *parseTally) string {
	if longestRun(text, '`') < 2 {
		return ""
	}
	runs := map[int]bool{}
	scanned := len(text)
	for index := 0; index < len(text); {
		if text[index] != '`' {
			index++
			continue
		}
		end := index
		for end < len(text) && text[end] == '`' {
			end++
		}
		scanned += min(end+1, len(text)) - index
		runs[end-index] = true
		index = end
	}
	spellScanWork.Add(uint64(scanned))
	tally.spellScan(uint64(scanned))
	for _, size := range []int{1, 2} {
		if !runs[size] {
			spellCopyWork.Add(uint64(size))
			tally.spellCopy(uint64(size))
			return strings.Repeat("`", size)
		}
	}
	return ""
}

// titledLinkBreak is the link mark of text node whose title holds a line break, and whether it has
// one.
func titledLinkBreak(node *Node) (Mark, bool) {
	mark, _, titled := linkTitled(node, holdsLineBreak)
	return mark, titled
}

// linkTitled is the first link mark of text node for whose title holds reports true, the bytes of
// the titles it read, and whether it has one.
func linkTitled(node *Node, holds func(title string) bool) (Mark, int, bool) {
	read := 0
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			title := attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()
			if read += len(title); holds(title) {
				return mark, read, true
			}
		}
	}
	return Mark{}, read, false
}

// literalText is the text of a block holding text nodes alone: front matter, a code block.
func literalText(block *Node) string {
	var text strings.Builder
	for _, child := range block.Children {
		text.WriteString(child.Text)
	}
	spellCopyWork.Add(uint64(text.Len()))
	return text.String()
}
