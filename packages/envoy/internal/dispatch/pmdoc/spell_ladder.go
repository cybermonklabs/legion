package pmdoc

import (
	"slices"
	"strings"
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
	// bound reports that the document byte bound took the node to its fallback (documentSpeller.fit).
	bound bool
	// untried reports that each faithful rung of the node writes a line no paragraph keeps
	// (holdsUnkeptLine): it starts at its first lossy rung, and no restore tries a faithful one.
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
	keys := func(n *ladderNode) []string {
		var keys []string
		switch {
		case n.untried:
		case n.kind == ladderLinkTitle || n.kind == ladderImageTitle:
			for _, title := range n.titles() {
				if title != "" {
					keys = append(keys, `"`+title)
				}
			}
		case n.kind == ladderCode:
			keys = append(keys, "`"+n.codeKey(false))
		}
		return keys
	}
	starts := map[string]rung{}
	shared := map[string]bool{}
	for _, n := range nodes {
		for _, key := range keys(n) {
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
		if n.first > 0 && slices.ContainsFunc(keys(n), func(key string) bool { return shared[key] }) {
			n.at, n.first = 0, 0
		}
	}
}

// startUntried sets the node at its first lossy rung where no faithful rung of its reads back in
// any place (untried): where its text holds a later line that no faithful rung keeps in its
// paragraph (holdsUnkeptLine).
func (n *ladderNode) startUntried(text string, onBreakLine bool, context blockContext) {
	if n.untried = holdsUnkeptLine(text, n.kind == ladderCode, onBreakLine, context); n.untried {
		n.at = slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest })
	}
}

// holdsUnkeptLine reports whether text, a code span's (code) or an HTML value's, holds a later line
// that no faithful rung of its writer keeps in its paragraph, whatever that paragraph holds. A code
// span's rungs, and an HTML value's off the line a hard break opens, write each later line as it
// stands behind its containers' prefix, so such a line is one codeLineReadsOn refuses in the node's
// containers (context) both after a line of one table cell and after a line of two, since only a
// table's delimiter row reads otherwise for another line before it: each line between two line
// feeds, and a code span's last line too, before the backtick every rung closes it with. An HTML
// value on the line a hard break opens (onBreakLine) has each later line written four columns in
// where that keeps it (writeInlineHTML), so there a line is unkept only where no indentation keeps
// it: spaces and tabs alone, which end the paragraph, a typed block's opening, and, where no quote's
// marker opens the line, any line the browser editor's parser refuses as a directive
// (paragraphDirectiveReason).
func holdsUnkeptLine(text string, code, onBreakLine bool, context blockContext) bool {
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
	for _, line := range later {
		if code || !onBreakLine {
			if !codeLineReadsOn(func() string { return "x" }, line, context) && !codeLineReadsOn(func() string { return "x|x" }, line, context) {
				return true
			}
			continue
		}
		trimmed := strings.Trim(line, " \t")
		if _, refused := browserLineReason(trimmed); trimmed == "" || paragraphTypedOpening.MatchString(trimmed) || refused && !context.inQuote {
			return true
		}
	}
	return false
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

func (n *ladderNode) cause() string {
	if n.bound {
		return CauseBound
	}
	return CauseNearestSpelling
}

// toFallback takes the node to its fallback, or to its removal where it has none, and reports
// whether that moved it.
func (n *ladderNode) toFallback() bool {
	target, moves := n.fallbackMove()
	if moves {
		n.at = target
	}
	return moves
}

// fallbackMove is the rung toFallback takes the node to, and whether that moves it.
func (n *ladderNode) fallbackMove() (int, bool) {
	target := slices.Index(n.ladder, rungFallback)
	if target < 0 {
		target = slices.Index(n.ladder, rungRemoval)
	}
	return target, target >= 0 && n.at < target
}

// pastFallback takes a node that stands at its fallback or its removal, below its last rung, one
// byte rung on, and reports whether that moved it.
func (n *ladderNode) pastFallback() bool {
	moves := n.movesPastFallback()
	if moves {
		n.at++
	}
	return moves
}

func (n *ladderNode) movesPastFallback() bool {
	fallback := slices.Index(n.ladder, rungFallback)
	if fallback < 0 {
		fallback = slices.Index(n.ladder, rungRemoval)
	}
	return fallback >= 0 && n.at >= fallback && n.at < len(n.ladder)-1
}

// removes reports whether the node writes nothing at its rung: its removal, or an HTML value whose
// text holds nothing a paragraph keeps at its fallback, which takes out what its removal takes out.
func (n *ladderNode) removes() bool {
	return n.rung() == rungRemoval || n.kind == ladderHTML && n.rung() == rungFallback && plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value()) == ""
}

// bytesAt is the markdown an inline node writes at the at-th rung of its ladder, as far as a line's
// conditions (spell_lines.go) and the bound's savings (savedBy) read it: its delimiters, the text
// it writes as it stands and its line breaks, with no escape of a text it holds.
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
		spellCopyWork.Add(uint64(text.Len()))
		delimiter := strings.Repeat("`", longestRun(text.String(), '`')+1)
		if len(delimiter) > 1 {
			spellCopyWork.Add(uint64(len(delimiter)))
		}
		if r == rungDelimiter {
			delimiter = n.delimiter
		}
		spellCopyWork.Add(uint64(2*len(delimiter) + text.Len()))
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
		if len(n.texts) > 1 {
			spellCopyWork.Add(uint64(len(text)))
		}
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
			context.inQuote = true
		case "list_item":
			prefix += len("999999999. ")
			context.inList = true
		case "footnote_definition":
			prefix += len(definitionIndent)
			context.inFootnote = true
		case "table_cell", "table_header":
			context.inTable = true
		default:
			context.inTyped = context.inTyped || IsTypedBlock(node.Type)
		}
		for index, child := range node.Children {
			visit(child, append(at, index), blockID, prefix, context)
		}
	}
	visit(spelled, nil, "", 0, blockContext{})
	return nodes
}

func frontmatterLadder(written, spelled *Node, path []int, blockID string, w *spellWalk) *ladderNode {
	text := literalText(written)
	n := &ladderNode{kind: ladderFrontmatter, blockID: blockID, path: path, from: -1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(text), nearest: w.shapes[written], upper: len(text) + len("```\n\n```")}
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
// the line a hard break opens where htmlOnBreakLines finds it so: after a hard break that is no
// soft break, with no line ending between the two, in a paragraph outside a table cell or in a
// heading of level one or two.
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
	breakLines := !context.inTable && (textblock.Type == "paragraph" || HeadingLevel(textblock) <= 2)
	open := false
	for index, node := range children {
		onBreakLine := breakLines && open
		written := writtenOf(node)
		switch {
		case node.Type == "hardbreak":
			open = !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value()
		case written.Type == "html":
			open = open && !strings.Contains(attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value(), "\n")
		case node.Type == "text":
			open = open && !strings.Contains(node.Text, "\n")
		}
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
			add(htmlLadder(written, node, index, prefix, onBreakLine, context, w), true)
		case "text":
			if written != node && written.Type == "html" {
				add(htmlLadder(written, node, index, prefix, onBreakLine, context, w), true)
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

func htmlLadder(written, spelled *Node, index, prefix int, onBreakLine bool, context blockContext, w *spellWalk) *ladderNode {
	value := attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value()
	spellScanWork.Add(uint64(len(value)))
	n := &ladderNode{kind: ladderHTML, from: index, to: index + 1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(value), nearest: w.shapes[written], upper: 5*len(value) + (prefix+2)*strings.Count(value, "\n")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	n.startUntried(value, onBreakLine, context)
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
	breaks := 0
	for _, node := range children[index:end] {
		original := writtenOf(node)
		written = append(written, original)
		breaks += strings.Count(original.Text, "\n") + strings.Count(original.Text, "\r")
		spellScanWork.Add(2 * uint64(len(original.Text)))
	}
	span := codeSpans(written)[0]
	text := strings.Join(span.texts, "")
	if len(span.texts) > 1 {
		spellCopyWork.Add(uint64(len(text)))
	}
	if breaks == 0 && longestRun(text, '`') < 2 {
		return nil
	}
	n := &ladderNode{kind: ladderCode, from: index, to: end, written: written, spelled: children[index:end:end], texts: span.texts,
		returns: span.returns, nearest: w.shapes[written[0]], upper: (prefix+1)*breaks + len("\n===")}
	n.ladder = []rung{rungAsWritten}
	if n.delimiter = shortDelimiter(text); n.delimiter != "" {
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
	n.startUntried(text, false, context)
	return n
}

// codeSourceRung is the rung codeLadder starts a code span holding text at, read from the fence
// backticks its markdown opens and closes it with: rungDelimiter behind shortDelimiter's,
// rungHeadingForm behind the first choice's in a heading written setext, and its first choice
// otherwise.
func codeSourceRung(text string, fence int, setext bool) rung {
	switch {
	case fence == longestRun(text, '`')+1:
		if setext {
			return rungHeadingForm
		}
	case fence == 1 || fence == 2:
		if fence == len(shortDelimiter(text)) {
			return rungDelimiter
		}
	}
	return rungAsWritten
}

// shortDelimiter is rungDelimiter's delimiter for a code span holding text, or "" where the first
// choice's, one backtick more than the longest run, is one or two backticks already, or where text
// holds a run of one and a run of two.
func shortDelimiter(text string) string {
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
	for _, size := range []int{1, 2} {
		if !runs[size] {
			if size > 1 {
				spellCopyWork.Add(uint64(size))
			}
			return strings.Repeat("`", size)
		}
	}
	return ""
}

// titledLinkBreak is the link mark of text node whose title holds a line break, and whether it has
// one.
func titledLinkBreak(node *Node) (Mark, bool) {
	for _, mark := range node.Marks {
		if mark.Type == "link" && holdsLineBreak(attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()) {
			return mark, true
		}
	}
	return Mark{}, false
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
