package pmdoc

import (
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// Spell proves its spelling by reading it back. Each node of the five writers' shapes is written
// down a fixed ladder of spellings (ladderNode), and each top-level block that holds one is read
// back on its own (blockSpeller.check): its bytes, after a paragraph where the block does not open
// the document and before one where it does not end it, so that a block running past its own
// bytes (a crossing) shows, in both parses a stored text is read with (ParseRendering's and
// ParseForWrite's). A block that reads back otherwise steps the nodes the misread names one rung
// down, and is rendered and read again: each block's rung is a function of that block alone, so
// a block spliced in place (Layout.Splice) is written as the whole render writes it.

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
	// rungNearest is the nearest spelling spelledTree writes where it predicts that the node as
	// written misreads.
	rungNearest
	rungFallback
	// rungRemoval takes the node out, with the whitespace its removal exposes (removeEntry).
	rungRemoval
	// rungSpace is one space in the place of a node between two texts, which no removal there
	// joins into a delimiter run or a construct.
	rungSpace
)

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
// holding an inline node, whose children from to it is in the block spelledTree wrote, or the
// block itself (from -1).
type ladderNode struct {
	kind     ladderKind
	blockID  string
	path     []int
	from, to int
	// written is the node as written, a run of inline nodes or the block, and spelled spelledTree's
	// nearest spelling of it (written itself where it predicts no loss).
	written, spelled []*Node
	// texts is a code span's texts as written, each carriage return as the line feed it reads as
	// (codeSpans), and returns whether the node holds a carriage return no spelling keeps.
	texts   []string
	returns bool
	// nearest is the shapes spelledTree's nearest spelling loses, and delimiter rungDelimiter's.
	nearest   []string
	delimiter string
	ladder    []rung
	at        int
	// bound reports that the document byte bound took the node to its fallback (documentSpeller.fit).
	bound bool
	// upper is the most bytes the node's fallback can save.
	upper int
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

// shapes is what the node loses at its rung.
func (n *ladderNode) shapes() []string {
	switch n.rung() {
	case rungRemoval, rungSpace:
		return []string{"removed"}
	case rungFallback:
		return []string{n.kind.fallbackShape()}
	case rungNearest:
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
	target := slices.Index(n.ladder, rungFallback)
	if target < 0 {
		target = slices.Index(n.ladder, rungRemoval)
	}
	if target < 0 || n.at >= target {
		return false
	}
	n.at = target
	return true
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
		return strings.Join(n.texts, "")
	}
	var text strings.Builder
	for _, node := range n.written {
		text.WriteString(node.Text)
	}
	return text.String()
}

// ladderNodes is each node of block, written by spelledTree as spelled, that holds one of the
// five writers' shapes, in document order, with its ladder. w is the walk that spelled it.
func ladderNodes(spelled *Node, w *spellWalk) []*ladderNode {
	var nodes []*ladderNode
	writtenOf := func(node *Node) *Node {
		if written := w.origin[node]; written != nil {
			return written
		}
		return node
	}
	var visit func(node *Node, path []int, blockID string, prefix int)
	visit = func(node *Node, path []int, blockID string, prefix int) {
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
			nodes = append(nodes, inlineLadders(node, at, blockID, prefix, writtenOf, w)...)
			return
		case "blockquote":
			prefix += len("> ")
		case "list_item":
			prefix += len("999999999. ")
		case "footnote_definition":
			prefix += len(definitionIndent)
		}
		for index, child := range node.Children {
			visit(child, append(at, index), blockID, prefix)
		}
	}
	visit(spelled, nil, "", 0)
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
// later line written behind it adds.
func inlineLadders(textblock *Node, path []int, blockID string, prefix int, writtenOf func(*Node) *Node, w *spellWalk) []*ladderNode {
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
	for index, node := range children {
		switch node.Type {
		case "image":
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			title, linkTitle := image.Title.Value(), image.LinkTitle.Value()
			switch {
			case holdsLineBreak(title) || holdsLineBreak(linkTitle):
				add(&ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title) + titleUpper(linkTitle)}, false)
			case unlinkedTitle(image):
				add(&ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten}, upper: len(linkTitle) + len(` ""`)}, false)
			}
		case "html":
			add(htmlLadder(writtenOf(node), node, index, prefix, w), true)
		case "text":
			if written := writtenOf(node); written != node && written.Type == "html" {
				add(htmlLadder(written, node, index, prefix, w), true)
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
			add(&ladderNode{kind: ladderLinkTitle, from: index, to: end, written: children[index:end:end], spelled: children[index:end:end],
				ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title)}, false)
		}
		if isCodeText(node) && (index == 0 || !isCodeText(children[index-1])) {
			if n := codeLadder(textblock, index, prefix, writtenOf, w); n != nil {
				add(n, true)
			}
		}
	}
	slices.SortStableFunc(nodes, func(left, right *ladderNode) int { return left.from - right.from })
	return nodes
}

func htmlLadder(written, spelled *Node, index, prefix int, w *spellWalk) *ladderNode {
	value := attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value()
	n := &ladderNode{kind: ladderHTML, from: index, to: index + 1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(value), nearest: w.shapes[written], upper: 5*len(value) + (prefix+2)*strings.Count(value, "\n")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	return n
}

// codeLadder is the ladder node of the code span of textblock's run of code text nodes from index,
// or nil where the span holds no line break and no run of two backticks, which every render writes
// as it is.
func codeLadder(textblock *Node, index, prefix int, writtenOf func(*Node) *Node, w *spellWalk) *ladderNode {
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
	}
	span := codeSpans(written)[0]
	text := strings.Join(span.texts, "")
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
	return n
}

// shortDelimiter is rungDelimiter's delimiter for a code span holding text, or "" where the first
// choice's, one backtick more than the longest run, is one or two backticks already, or where text
// holds a run of one and a run of two.
func shortDelimiter(text string) string {
	if longestRun(text, '`') < 2 {
		return ""
	}
	runs := map[int]bool{}
	for index := 0; index < len(text); {
		if text[index] != '`' {
			index++
			continue
		}
		end := index
		for end < len(text) && text[end] == '`' {
			end++
		}
		runs[end-index] = true
		index = end
	}
	for _, size := range []int{1, 2} {
		if !runs[size] {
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
	return text.String()
}

// blockSpeller is one top-level block holding a ladder node, as Spell writes and reads it back:
// the block as written, spelledTree's spelling of it, where it opens the document, its ladder
// nodes, and the block as its nodes' rungs write it (tree, built by build).
type blockSpeller struct {
	written, spelled *Node
	first            bool
	nodes            []*ladderNode
	// deleted is the losses of the HTML values spelledTree wrote as nothing.
	deleted []Loss
	tree    *Node
	// spans is each textblock's ladder nodes' places in its flattened text (misreadText), by the
	// textblock's path, which narrow a misread to the nodes at or after where it starts.
	spans map[string][]nodeSpan
	// rounds is how many times the block was read back; done that it reads back (readsBack) or
	// takes no more rung; parsed that it takes its last rung, the block the parse gives; crossing
	// that its last reading ran past its bytes; removed that its front matter is taken out, or it
	// is left an empty paragraph.
	rounds                                     int
	done, readsBack, parsed, crossing, removed bool
	// restoring is the node read again at its lower rungs (restoreNext), -1 for none, restoreFrom
	// the rung it took, and restored how many nodes have been.
	restoring, restoreFrom, restored int
}

// nodeSpan is where a ladder node stands in its textblock's flattened text (misreadText).
type nodeSpan struct {
	node       int
	start, end int
}

// spellRounds is the reading at which a block that still reads back otherwise takes every node to
// its removal; the reading after that takes its last rung.
const spellRounds = 8

func newBlockSpeller(block *Node, first bool) *blockSpeller {
	w := spellWalk{origin: map[*Node]*Node{}, shapes: map[*Node][]string{}}
	spelled := w.block(block, blockContext{topLevel: true, first: first})
	b := &blockSpeller{written: block, spelled: spelled, first: first, deleted: w.deleted, nodes: ladderNodes(spelled, &w), restoring: -1}
	b.build()
	return b
}

// unchanged reports whether every node stands at a rung that writes it as written.
func (b *blockSpeller) unchanged() bool {
	for _, n := range b.nodes {
		if !n.faithful() || n.returns {
			return false
		}
	}
	return true
}

// build writes tree: the block spelledTree wrote, each ladder node at its rung. A block that is
// taken out (front matter's removal) or left an empty paragraph, which the render writes as
// nothing and no parse reads, is removed.
func (b *blockSpeller) build() {
	tree := b.spelled
	b.removed = false
	b.spans = make(map[string][]nodeSpan)
	var order []string
	inline := make(map[string][]int)
	paths := make(map[string][]int)
	for index, n := range b.nodes {
		if n.from >= 0 {
			key := pathKey(n.path)
			if _, held := inline[key]; !held {
				order = append(order, key)
				paths[key] = n.path
			}
			inline[key] = append(inline[key], index)
			continue
		}
		replacement := n.block()
		if replacement == nil {
			b.removed, b.tree = true, nil
			return
		}
		if replacement != n.spelled[0] {
			tree = replacedAt(tree, n.path, func(*Node) *Node { return replacement })
		}
	}
	for _, key := range order {
		tree = replacedAt(tree, paths[key], func(textblock *Node) *Node {
			children, spans := b.inline(textblock, inline[key])
			b.spans[key] = spans
			return withChildren(textblock, children)
		})
	}
	b.tree = tree
	if tree.Type == "paragraph" && len(tree.Children) == 0 {
		b.removed, b.tree = true, nil
	}
}

func pathKey(path []int) string {
	var key strings.Builder
	for _, index := range path {
		key.WriteString(strconv.Itoa(index))
		key.WriteByte('/')
	}
	return key.String()
}

// block is a block node at its rung, nil for front matter taken out.
func (n *ladderNode) block() *Node {
	switch r := n.rung(); {
	case n.kind == ladderLanguage && r == rungFallback:
		return languageFallback(n.spelled[0])
	case n.kind == ladderLanguage && r == rungRemoval:
		attrs := cloneAttrs(n.spelled[0].Attrs)
		attrs.Core = CodeBlockAttrs{Language: Null[string]()}
		block := *n.spelled[0]
		block.Attrs = attrs
		return &block
	case n.kind == ladderLanguage:
		return n.spelled[0]
	case r == rungNearest:
		return n.spelled[0]
	case r == rungFallback:
		return frontmatterFallback(n.written[0])
	case r == rungRemoval:
		return nil
	}
	return n.asRead(n.written[0])
}

// asRead is node, front matter or an HTML value as written, as its spelling reads it back: each
// lone carriage return of its text a line feed, which every reader of stored text reads it as.
func (n *ladderNode) asRead(node *Node) *Node {
	if !n.returns {
		return node
	}
	copied := *node
	if node.Type == "html" {
		copied.Attrs = cloneAttrs(node.Attrs)
		copied.Attrs.Core = HTMLAttrs{Value: Some(LoneCRLineFeeds(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()))}
		return &copied
	}
	copied.Children = []*Node{{Type: "text", Text: LoneCRLineFeeds(literalText(node))}}
	return &copied
}

// spellEntry is one of a textblock's inline nodes as build writes it, with the ladder nodes it
// writes; a nil node is the place of a node taken out.
type spellEntry struct {
	node  *Node
	nodes []int
}

// inline is textblock's children, spelledTree's, with each ladder node of indexes at its rung, and
// where each stands in the flattened text they write. A title changes no node's count, so titles
// are written first; then each code span and HTML value, from the textblock's end, so each index
// before it still names its node.
func (b *blockSpeller) inline(textblock *Node, indexes []int) ([]*Node, []nodeSpan) {
	entries := make([]spellEntry, len(textblock.Children))
	for at, child := range textblock.Children {
		entries[at].node = child
	}
	for _, index := range indexes {
		n := b.nodes[index]
		for at := n.from; at < n.to; at++ {
			entries[at].nodes = append(entries[at].nodes, index)
		}
		if n.kind != ladderLinkTitle && n.kind != ladderImageTitle || n.rung() < rungFallback {
			continue
		}
		for at := n.from; at < n.to; at++ {
			entries[at].node = n.titleAtRung(entries[at].node)
		}
	}
	for at := len(indexes) - 1; at >= 0; at-- {
		n := b.nodes[indexes[at]]
		if n.kind == ladderLinkTitle || n.kind == ladderImageTitle {
			continue
		}
		replaced := entries[n.from:n.to]
		var tags []int
		for _, entry := range replaced {
			tags = append(tags, entry.nodes...)
		}
		var written []spellEntry
		// An HTML value whose text holds nothing a paragraph keeps writes nothing as its fallback,
		// which takes out what its removal takes out.
		removes := n.rung() == rungRemoval || n.kind == ladderHTML && n.rung() == rungFallback && plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value()) == ""
		switch r := n.rung(); {
		case removes:
			written = []spellEntry{{nodes: tags}}
		case r == rungSpace:
			written = []spellEntry{{node: &Node{Type: "text", Text: " "}, nodes: tags}}
		case n.kind == ladderHTML:
			node := n.asRead(n.written[0])
			switch r {
			case rungNearest:
				node = n.spelled[0]
			case rungFallback:
				node = &Node{Type: "text", Text: plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value())}
			}
			written = []spellEntry{{node: node, nodes: tags}}
		default:
			written = slices.Clone(replaced)
			for offset := range written {
				var text string
				switch r {
				case rungNearest:
					continue
				case rungFallback:
					text = lineBreaksAsSpaces(n.texts[offset])
				default:
					text = n.texts[offset]
				}
				copied := *written[offset].node
				copied.Text = text
				written[offset].node = &copied
			}
		}
		entries = slices.Concat(entries[:n.from], written, entries[n.to:])
		if removes {
			removeEntry(entries, n.from)
		}
	}
	children := make([]*Node, 0, len(entries))
	spans := make([]nodeSpan, 0, len(indexes))
	starts := make(map[int]int, len(indexes))
	offset := 0
	for _, entry := range entries {
		for _, index := range entry.nodes {
			if _, held := starts[index]; !held {
				starts[index] = len(spans)
				spans = append(spans, nodeSpan{node: index, start: offset, end: offset})
			}
		}
		if entry.node == nil {
			continue
		}
		offset += len(misreadText([]*Node{entry.node}))
		for _, index := range entry.nodes {
			spans[starts[index]].end = offset
		}
		children = append(children, entry.node)
	}
	return children, spans
}

// removeEntry takes out the whitespace a node's removal at index of entries exposes: at its
// textblock's end or before a hard break the text before it ends with, at its start or after a
// hard break the text after it starts with, and at a join of two texts the second space. Only a
// text no ladder node writes is changed.
func removeEntry(entries []spellEntry, index int) {
	before, after := -1, -1
	for at := index - 1; at >= 0; at-- {
		if entries[at].node != nil {
			before = at
			break
		}
	}
	for at := index + 1; at < len(entries); at++ {
		if entries[at].node != nil {
			after = at
			break
		}
	}
	lineEnd := func(at int) bool { return at < 0 || entries[at].node.Type == "hardbreak" }
	trimmable := func(at int) bool {
		node := entries[at].node
		return node.Type == "text" && !isCodeText(node) && len(entries[at].nodes) == 0
	}
	trim := func(at int, cut func(string) string) {
		copied := *entries[at].node
		copied.Text = cut(copied.Text)
		if copied.Text == "" {
			entries[at].node = nil
			return
		}
		entries[at].node = &copied
	}
	switch {
	case before >= 0 && lineEnd(after) && trimmable(before):
		trim(before, func(text string) string { return strings.TrimRight(text, " \t") })
	case after >= 0 && lineEnd(before) && trimmable(after):
		trim(after, func(text string) string { return strings.TrimLeft(text, " \t") })
	case before >= 0 && after >= 0 && trimmable(after) && entries[before].node.Type == "text" &&
		strings.HasSuffix(entries[before].node.Text, " ") && strings.HasPrefix(entries[after].node.Text, " "):
		trim(after, func(text string) string { return strings.TrimLeft(text, " ") })
	}
}

// titleAtRung is node, of a title ladder node at its fallback or its removal, with that title so.
func (n *ladderNode) titleAtRung(node *Node) *Node {
	spell := func(title string) Attr[string] {
		if n.rung() == rungFallback {
			return Some(lineBreaksAsSpaces(title))
		}
		return Null[string]()
	}
	copied := *node
	if n.kind == ladderLinkTitle {
		copied.Marks = cloneMarks(node.Marks)
		for at, mark := range copied.Marks {
			if link := attrsOf[LinkAttrs](mark.Attrs.Core); mark.Type == "link" && holdsLineBreak(link.Title.Value()) {
				link.Title = spell(link.Title.Value())
				copied.Marks[at].Attrs.Core = link
			}
		}
		return &copied
	}
	attrs := cloneAttrs(node.Attrs)
	image := attrsOf[ImageAttrs](attrs.Core)
	if title := image.Title.Value(); holdsLineBreak(title) {
		image.Title = spell(title)
	}
	if title := image.LinkTitle.Value(); holdsLineBreak(title) || n.rung() == rungRemoval && unlinkedTitle(image) {
		image.LinkTitle = spell(title)
	}
	attrs.Core = image
	copied.Attrs = attrs
	return &copied
}

// htmlValues is the value of each HTML node among inline nodes, in order.
func htmlValues(nodes []*Node) []string {
	var values []string
	for _, node := range nodes {
		if node.Type == "html" {
			values = append(values, LineFeeds(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()))
		}
	}
	return values
}

// misreadText is inline nodes' text as a comparison of a misread reads it: each text's, each hard
// break a line feed (a pasted one a space), an HTML value's value, and any other node one U+FFFC.
func misreadText(nodes []*Node) string {
	var text strings.Builder
	for _, node := range nodes {
		switch node.Type {
		case "text":
			text.WriteString(nulAsReplacement(node.Text))
		case "hardbreak":
			if attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
				text.WriteByte(' ')
			} else {
				text.WriteByte('\n')
			}
		case "html":
			text.WriteString(LineFeeds(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()))
		default:
			text.WriteString("\ufffc")
		}
	}
	return text.String()
}

// addRungs records in rungs what the block's nodes write otherwise than their first choice, the
// block being the index-th written. asGiven names a code span by its text as written, for a render
// of the tree as given, which also writes setext the heading of each code span holding a line feed
// that stands at a faithful rung.
func (b *blockSpeller) addRungs(rungs *spellRungs, index int, asGiven bool) {
	for _, n := range b.nodes {
		switch n.rung() {
		case rungReferences:
			for _, title := range n.titles() {
				if title != "" {
					rungs.add(&rungs.titles, index, title)
				}
			}
		case rungDelimiter:
			if rungs.codes == nil {
				rungs.codes = make(map[rungKey]string)
			}
			rungs.codes[rungKey{index, n.codeKey(asGiven)}] = n.delimiter
		case rungHeadingForm:
			rungs.add(&rungs.headings, index, n.codeKey(asGiven))
		}
		if asGiven && n.kind == ladderCode && n.faithful() && !n.returns && strings.IndexByte(n.codeKey(false), '\n') >= 0 {
			rungs.add(&rungs.setext, index, n.codeKey(true))
		}
	}
}

// blockVerdict is how a block reads back on its own: as written, or otherwise and where (misread,
// nil for the whole block), whether its reading ran past its bytes, whether a parse refused it,
// so that no parse gives a block for it, and the blocks its bytes parse to (ParseRendering's).
type blockVerdict struct {
	readsBack, crossing, refused bool
	misread                      []misreadAt
	parsed                       []*Node
}

type misreadAt struct {
	path []int
	got  *Node
}

// footnoteContext is the document's footnote labels as a block's own reading needs them: the
// labels its definitions carry (defined) and the labels its references name (referenced), by
// FootnoteLabelKey.
type footnoteContext struct {
	defined    footnoteLabelSet
	referenced map[string]bool
}

func documentFootnotes(doc *Node) footnoteContext {
	notes := footnoteContext{defined: definedFootnoteLabels(doc), referenced: make(map[string]bool)}
	Walk(doc, func(node *Node) bool {
		if node.Type == "footnote_reference" {
			notes.referenced[FootnoteLabelKey(attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())] = true
		}
		return true
	})
	return notes
}

// readAround is the labels block's own reading needs written around it: each label it refers to
// that another block defines, defined after it, and each label it defines that another block
// refers to, referred to before it, since the parser reads a definition only where something
// refers to it.
func (notes footnoteContext) readAround(block *Node) (definitions, references []string) {
	own := documentFootnotes(block)
	Walk(block, func(node *Node) bool {
		label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
		switch {
		case node.Type == "footnote_reference" && notes.defined.refersTo(label) && !own.defined.refersTo(label):
			definitions = append(definitions, label)
		case node.Type == "footnote_definition" && notes.referenced[FootnoteLabelKey(label)]:
			references = append(references, label)
		}
		return true
	})
	return definitions, references
}

// blockSource is a block's bytes as its own reading reads them (blockSpeller.check). A block that
// does not open the document stands after the definitions its references need and a paragraph
// holding the references its definitions need; one that opens it stands first, so front matter
// and a rule there read as they do, with those definitions after it. A paragraph y stands after a
// block that does not end the document, or before definitions after it, at sentinel, which a block
// running past its bytes takes. from and to are where its bytes stand.
func blockSource(markdown string, first, last bool, definitions, references []string) (source string, from, to, sentinel int) {
	var s strings.Builder
	opens := first && len(references) == 0
	if !opens {
		for _, label := range definitions {
			s.WriteString("[^" + escapeFootnoteLabel(label) + "]: x\n\n")
		}
		s.WriteString("x")
		for _, label := range references {
			s.WriteString("[^" + escapeFootnoteLabel(label) + "]")
		}
		s.WriteString("\n\n")
	}
	from = s.Len()
	s.WriteString(markdown)
	to = s.Len()
	sentinel = -1
	if !last || opens && len(definitions) > 0 {
		s.WriteString("\n\n")
		sentinel = s.Len()
		s.WriteString("y")
	}
	s.WriteString("\n")
	if opens {
		for _, label := range definitions {
			s.WriteString("\n[^" + escapeFootnoteLabel(label) + "]: x\n")
		}
	}
	return s.String(), from, to, sentinel
}

// readBlockSource parses source with reader, and each top-level block's start in it.
func readBlockSource(reader markdownReader, source string, budget *WriteBudget) (*Node, []int, error) {
	var starts []int
	doc, err := parseMarkdown(reader, source, fromStart, dropLeadingMark, true, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
	})
	return doc, starts, err
}

// check reads markdown, the block's bytes in a render of its document, back on its own, in both
// parses: ParseRendering's, and ParseForWrite's reading of an upload of the stored text, whose
// checks of ids and of elements this build cannot create judge the tree, not its spelling. A
// refusal by either reads the whole block otherwise.
func (b *blockSpeller) check(markdown string, first, last bool, notes footnoteContext) (blockVerdict, error) {
	want := asWritten(&Node{Type: "doc", Children: []*Node{b.tree}}).Children[0]
	definitions, references := notes.readAround(b.tree)
	source, from, to, sentinel := blockSource(markdown, first, last, definitions, references)
	var verdict blockVerdict
	for pass, reader := range []markdownReader{renderingReader, writtenReader} {
		budget := readBackBudget()
		read, readTo, readSentinel := source, to, sentinel
		if pass == 1 {
			budget = NewWriteBudget()
			if strings.IndexByte(markdown, '\r') >= 0 {
				read = LineFeeds(source)
				readTo = from + len(LineFeeds(markdown))
				if sentinel >= 0 {
					readSentinel = readTo + len("\n\n")
				}
			}
		}
		doc, starts, err := readBlockSource(reader, read, budget)
		if err != nil {
			if !errors.Is(err, ErrSchema) {
				return blockVerdict{}, err
			}
			return blockVerdict{refused: true}, nil
		}
		reading := judgeReading(want, doc, starts, from, readTo, readSentinel)
		if pass == 0 {
			verdict = reading
			continue
		}
		verdict.crossing = verdict.crossing || reading.crossing
		if verdict.readsBack && !reading.readsBack {
			verdict.readsBack, verdict.misread = false, reading.misread
		}
	}
	return verdict, nil
}

// judgeReading is how want, a block as written whose bytes stand from to in what doc was parsed
// from, reads back in doc, whose top-level blocks start at starts; sentinel is where the paragraph
// after it stands, -1 for none.
func judgeReading(want, doc *Node, starts []int, from, to, sentinel int) blockVerdict {
	var verdict blockVerdict
	sentinelRead := sentinel < 0
	for index, start := range starts {
		switch {
		case start >= from && start < to:
			verdict.parsed = append(verdict.parsed, doc.Children[index])
		case start == sentinel:
			block := doc.Children[index]
			sentinelRead = block.Type == "paragraph" && TextContent(block) == "y"
		}
	}
	verdict.crossing = !sentinelRead
	if want.Type == "paragraph" && len(want.Children) == 0 {
		verdict.readsBack = len(verdict.parsed) == 0 && !verdict.crossing
		return verdict
	}
	if len(verdict.parsed) == 0 {
		return verdict
	}
	misreadPaths(want, verdict.parsed[0], nil, func(path []int, got *Node) {
		verdict.misread = append(verdict.misread, misreadAt{path: path, got: got})
	})
	// The read-back's comparison reads no front matter's text, which a carriage return in it changes.
	if got := verdict.parsed[0]; len(verdict.misread) == 0 && want.Type == "frontmatter" && got.Type == "frontmatter" && literalText(want) != literalText(got) {
		verdict.misread = []misreadAt{{got: got}}
	}
	verdict.readsBack = len(verdict.parsed) == 1 && len(verdict.misread) == 0 && !verdict.crossing
	return verdict
}

// step takes the block's next rungs after a reading, and reports whether it changed them. Where
// the block reads otherwise, the nodes the misread names step one rung, until the block's eighth
// reading, after which every node steps to its removal; a block whose nodes all stand at their
// removal and that still reads back otherwise takes its last rung, the block the parse gives,
// only where a parse gives one and its reading runs past none of its bytes. Where the block reads
// back, each node that stepped is read again at its lower rungs (restoreNext).
func (b *blockSpeller) step(verdict blockVerdict) bool {
	b.crossing = verdict.crossing
	if b.restoring >= 0 {
		return b.stepRestore(verdict)
	}
	b.rounds++
	switch {
	case verdict.readsBack:
		b.readsBack = true
		return b.restoreNext()
	case b.innocent(verdict):
		b.done = true
		return false
	case b.rounds < spellRounds && b.stepNodes(b.culprits(verdict)):
	case !b.allRemoved():
		for _, n := range b.nodes {
			n.at = max(n.at, n.removal())
		}
	default:
		b.done, b.parsed = true, !verdict.crossing && !verdict.refused
		return false
	}
	b.build()
	return true
}

// innocent reports whether the block reads back otherwise only where none of its nodes stands:
// each misread holds no node, or is a textblock read back as one of its kind whose text differs
// only outside each node's place in it (spans) - such as a hard break in a heading past level two,
// which every render writes as a space. That misread is the base renderer's, which no rung of the
// five writers mends, and the block keeps its rungs, judged as the release before judges it.
func (b *blockSpeller) innocent(verdict blockVerdict) bool {
	if verdict.crossing || verdict.refused || len(verdict.parsed) != 1 || len(verdict.misread) == 0 {
		return false
	}
	want := asWritten(&Node{Type: "doc", Children: []*Node{b.tree}}).Children[0]
	for _, misread := range verdict.misread {
		var under []int
		for index, n := range b.nodes {
			if len(n.path) >= len(misread.path) && slices.Equal(n.path[:len(misread.path)], misread.path) {
				under = append(under, index)
			}
		}
		if len(under) == 0 {
			continue
		}
		written := nodeAt(want, misread.path)
		if written == nil || misread.got == nil || misread.got.Type != written.Type {
			return false
		}
		// A container read back with another attribute of its own is the base's misread: what its
		// nodes misread shows in the blocks under it, each a misread of its own.
		if !isTextblock(written.Type) {
			if own := selfDifference(written, misread.got, skip{}); own.kind != "" || own.attribute == "" {
				return false
			}
			continue
		}
		// A code block whose nodes are its language alone reads back for them where its language
		// does.
		if written.Type == "code_block" && !slices.ContainsFunc(under, func(index int) bool { return b.nodes[index].kind != ladderLanguage }) {
			if attrsOf[CodeBlockAttrs](written.Attrs.Core).Language.Value() != attrsOf[CodeBlockAttrs](misread.got.Attrs.Core).Language.Value() {
				return false
			}
			continue
		}
		// An HTML value can run past its own text, into what stands after it, and still read as one
		// HTML node: its value read back is what it is judged by, not its place in the text.
		if !slices.Equal(htmlValues(written.Children), htmlValues(misread.got.Children)) {
			return false
		}
		text, read := misreadText(written.Children), misreadText(misread.got.Children)
		if text == read {
			return false
		}
		prefix := 0
		for prefix < len(text) && prefix < len(read) && text[prefix] == read[prefix] {
			prefix++
		}
		suffix := 0
		for suffix < len(text)-prefix && suffix < len(read)-prefix && text[len(text)-1-suffix] == read[len(read)-1-suffix] {
			suffix++
		}
		from, to := prefix, len(text)-suffix
		spans := b.spans[pathKey(misread.path)]
		for _, index := range under {
			at := slices.IndexFunc(spans, func(span nodeSpan) bool { return span.node == index })
			if at < 0 {
				return false
			}
			span := spans[at]
			if span.start < span.end && (span.start < to && from < span.end || from == to && span.start < from && from < span.end) {
				return false
			}
		}
	}
	return true
}

// restoreNext, in a block of more than one node that reads back, sets the next node that stepped
// down, not for the bound, at its first rung, to read it at each rung below the one it took: a
// node can step for a misread another node made. It reports whether it changed a rung; where no
// node is left, the block is done.
func (b *blockSpeller) restoreNext() bool {
	if len(b.nodes) > 1 {
		for ; b.restored < len(b.nodes); b.restored++ {
			if n := b.nodes[b.restored]; n.at > 0 && !n.bound {
				b.restoring, b.restoreFrom = b.restored, n.at
				n.at = 0
				b.build()
				return true
			}
		}
	}
	b.done = true
	return false
}

// stepRestore takes the node being restored at the first of its lower rungs that reads back, and
// at the rung it took where none does, then goes on to the next (restoreNext).
func (b *blockSpeller) stepRestore(verdict blockVerdict) bool {
	n := b.nodes[b.restoring]
	if !verdict.readsBack && n.at+1 < b.restoreFrom {
		n.at++
		b.build()
		return true
	}
	reverted := !verdict.readsBack
	if reverted {
		n.at = b.restoreFrom
		b.build()
	}
	b.restoring = -1
	b.restored++
	return b.restoreNext() || reverted
}

// stepNodes steps each node of indexes one rung, and where none of them has a rung left, every
// other node; it reports whether a node stepped.
func (b *blockSpeller) stepNodes(indexes []int) bool {
	stepped := false
	for _, index := range indexes {
		if n := b.nodes[index]; n.at < len(n.ladder)-1 {
			n.at++
			stepped = true
		}
	}
	if stepped {
		return true
	}
	for _, n := range b.nodes {
		if n.at < len(n.ladder)-1 {
			n.at++
			stepped = true
		}
	}
	return stepped
}

func (b *blockSpeller) allRemoved() bool {
	for _, n := range b.nodes {
		if n.at < n.removal() {
			return false
		}
	}
	return true
}

// culprits is the nodes a misread names: those under each block that reads back otherwise and,
// in a textblock read back as a textblock of its kind, only those at or after where the two
// texts first differ, since the text before reads back as written. A misread of the whole block
// names every node.
func (b *blockSpeller) culprits(verdict blockVerdict) []int {
	if len(verdict.misread) == 0 {
		return b.every()
	}
	want := asWritten(&Node{Type: "doc", Children: []*Node{b.tree}}).Children[0]
	named := map[int]bool{}
	for _, misread := range verdict.misread {
		var under []int
		for index, n := range b.nodes {
			if len(n.path) >= len(misread.path) && slices.Equal(n.path[:len(misread.path)], misread.path) {
				under = append(under, index)
			}
		}
		written := nodeAt(want, misread.path)
		if written != nil && misread.got != nil && isTextblock(written.Type) && misread.got.Type == written.Type {
			if narrowed := b.after(misread.path, misreadText(written.Children), misreadText(misread.got.Children)); len(narrowed) > 0 {
				under = narrowed
			}
		}
		for _, index := range under {
			named[index] = true
		}
	}
	if len(named) == 0 {
		return b.every()
	}
	indexes := make([]int, 0, len(named))
	for index := range named {
		indexes = append(indexes, index)
	}
	slices.Sort(indexes)
	return indexes
}

func (b *blockSpeller) every() []int {
	indexes := make([]int, len(b.nodes))
	for index := range indexes {
		indexes[index] = index
	}
	return indexes
}

// after is the nodes of the textblock at path that stand at or after where written, its flattened
// text, and read, its reading's, first differ.
func (b *blockSpeller) after(path []int, written, read string) []int {
	if written == read {
		return nil
	}
	differs := 0
	for differs < len(written) && differs < len(read) && written[differs] == read[differs] {
		differs++
	}
	var indexes []int
	for _, span := range b.spans[pathKey(path)] {
		if span.end > differs || span.start == span.end && span.start >= differs {
			indexes = append(indexes, span.node)
		}
	}
	return indexes
}

func nodeAt(node *Node, path []int) *Node {
	for _, index := range path {
		if index < 0 || index >= len(node.Children) {
			return nil
		}
		node = node.Children[index]
	}
	return node
}

// documentSpeller is one Spell of a document under way: the document as written, a blockSpeller
// for each top-level block holding a ladder node (nil for the others), the last render and each
// block's index among the blocks it wrote (-1 for one taken out).
type documentSpeller struct {
	doc          *Node
	spanCells    int
	recordLayout bool
	notes        footnoteContext
	blocks       []*blockSpeller
	rendered     []int
	r            *renderer
	// rounds is how many times the document was rendered.
	rounds int
}

func newDocumentSpeller(doc *Node, spanCells int, recordLayout bool) *documentSpeller {
	s := &documentSpeller{doc: doc, spanCells: spanCells, recordLayout: recordLayout, notes: documentFootnotes(doc),
		blocks: make([]*blockSpeller, len(doc.Children)), rendered: make([]int, len(doc.Children))}
	for index, block := range doc.Children {
		if holdsCandidate(block) {
			s.blocks[index] = newBlockSpeller(block, index == 0)
		}
	}
	return s
}

// spellDocument is a documentSpeller of doc whose blocks each read back or take no more rung.
func spellDocument(doc *Node, spanCells int, recordLayout bool) (s *documentSpeller, err error) {
	defer recoverPanic(&s, &err, "spelling a document")
	s = newDocumentSpeller(doc, spanCells, recordLayout)
	if err := s.settle(); err != nil {
		return nil, err
	}
	return s, nil
}

// render renders the document, each block as its nodes' rungs write it.
func (s *documentSpeller) render() error {
	rungs := &spellRungs{}
	children := make([]*Node, 0, len(s.doc.Children))
	for index, block := range s.doc.Children {
		b := s.blocks[index]
		switch {
		case b == nil:
			s.rendered[index] = len(children)
			children = append(children, block)
		case b.removed:
			s.rendered[index] = -1
		default:
			s.rendered[index] = len(children)
			b.addRungs(rungs, len(children), false)
			children = append(children, b.tree)
		}
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	r, err := writeDocument(&Node{Type: "doc", Attrs: s.doc.Attrs, Children: children}, s.spanCells, s.recordLayout, renderSpelled, rungs)
	if err != nil {
		return err
	}
	s.r = r
	s.rounds++
	return nil
}

// settle renders and reads back each block not done, and steps it, until no block changes its
// rungs; the last render writes them.
func (s *documentSpeller) settle() error {
	for {
		if err := s.render(); err != nil {
			return err
		}
		markdown := s.r.b.String()
		stepped := false
		for index, b := range s.blocks {
			if b == nil || b.done {
				continue
			}
			at := s.rendered[index]
			if at < 0 {
				b.done = true
				continue
			}
			top := s.r.tops[at]
			verdict, err := b.check(markdown[top.from:top.to], at == 0, at == len(s.r.tops)-1, s.notes)
			if err != nil {
				return err
			}
			if b.step(verdict) {
				stepped = true
			}
		}
		if !stepped {
			return nil
		}
	}
}

// losses is every node the spelling stores otherwise than written, in document order.
func (s *documentSpeller) losses() []Loss {
	var losses []Loss
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		losses = append(losses, b.deleted...)
		for _, n := range b.nodes {
			for _, shape := range n.shapes() {
				losses = append(losses, Loss{BlockID: n.blockID, Writer: n.kind.writer(), Shape: shape, Cause: n.cause()})
			}
		}
	}
	return losses
}

// spellerState is the rungs of a documentSpeller's nodes and its blocks' readings (save).
type spellerState struct {
	nodes  [][2]int
	blocks [][5]int
}

func (s *documentSpeller) save() spellerState {
	var state spellerState
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		state.blocks = append(state.blocks, [5]int{b.rounds, boolInt(b.done), boolInt(b.readsBack), boolInt(b.parsed), boolInt(b.crossing)})
		for _, n := range b.nodes {
			state.nodes = append(state.nodes, [2]int{n.at, boolInt(n.bound)})
		}
	}
	return state
}

func (s *documentSpeller) restore(state spellerState) {
	block, node := 0, 0
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		saved := state.blocks[block]
		block++
		b.rounds, b.done, b.readsBack, b.parsed, b.crossing = saved[0], saved[1] == 1, saved[2] == 1, saved[3] == 1, saved[4] == 1
		b.restoring, b.restored = -1, 0
		for _, n := range b.nodes {
			n.at, n.bound = state.nodes[node][0], state.nodes[node][1] == 1
			node++
		}
		b.build()
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// fit brings the rendering within room, as the document byte bound takes it: from the document's
// end, the nodes take each its own fallback, as many at a time as their savings (upper) can cover
// what is over, and where every node stands at its fallback already (a misread took it there),
// the next byte rung after it (pastFallback); each block that took one and is longer than main's
// bytes for it steps its nodes, from its end, down to their removal and, between two texts, one
// space, keeping its shortest rung; and each block that changed is read back again. It reports
// whether the rendering fits.
func (s *documentSpeller) fit(room int) (bool, error) {
	var main map[int]int
	for s.r.b.Len() > room {
		excess := s.r.b.Len() - room
		touched := map[int]bool{}
		for _, take := range []func(*ladderNode) bool{(*ladderNode).toFallback, (*ladderNode).pastFallback} {
			saved := 0
			for index := len(s.blocks) - 1; index >= 0 && saved < excess; index-- {
				b := s.blocks[index]
				if b == nil {
					continue
				}
				for at := len(b.nodes) - 1; at >= 0 && saved < excess; at-- {
					if n := b.nodes[at]; take(n) {
						n.bound = true
						saved += max(n.upper, 1)
						touched[index] = true
					}
				}
			}
			if len(touched) > 0 {
				break
			}
		}
		if len(touched) == 0 {
			return false, nil
		}
		for index := range touched {
			s.blocks[index].build()
		}
		if err := s.render(); err != nil {
			return false, err
		}
		if main == nil {
			var err error
			if main, err = s.mainBytes(); err != nil {
				return false, err
			}
		}
		if err := s.shorten(touched, main); err != nil {
			return false, err
		}
		for index := range touched {
			b := s.blocks[index]
			b.done, b.readsBack, b.parsed = false, false, false
			b.restoring, b.restored = -1, 0
		}
		if err := s.settle(); err != nil {
			return false, err
		}
	}
	return true, nil
}

// pastFallback takes a node that stands at its fallback or its removal, below its last rung, one
// byte rung on, and reports whether that moved it.
func (n *ladderNode) pastFallback() bool {
	fallback := slices.Index(n.ladder, rungFallback)
	if fallback < 0 {
		fallback = slices.Index(n.ladder, rungRemoval)
	}
	if fallback < 0 || n.at < fallback || n.at >= len(n.ladder)-1 {
		return false
	}
	n.at++
	return true
}

// blockBytes is how many bytes the index-th block takes in the last render.
func (s *documentSpeller) blockBytes(index int) int {
	at := s.rendered[index]
	if at < 0 {
		return 0
	}
	return s.r.tops[at].to - s.r.tops[at].from
}

// shorten steps each block of touched longer than main's bytes for it (main, by the block's index)
// one node one byte rung at a time (stepBound), rendered after each, and leaves each that stays
// longer at its shortest.
func (s *documentSpeller) shorten(touched map[int]bool, main map[int]int) error {
	type shortest struct {
		bytes int
		at    []int
	}
	best := map[int]*shortest{}
	for {
		stepped := false
		for index := range touched {
			span, measured := main[index]
			if !measured {
				continue
			}
			b, length := s.blocks[index], s.blockBytes(index)
			if held := best[index]; held == nil || length < held.bytes {
				at := make([]int, len(b.nodes))
				for node, n := range b.nodes {
					at[node] = n.at
				}
				best[index] = &shortest{bytes: length, at: at}
			}
			if length > span && b.stepBound() {
				b.build()
				stepped = true
			}
		}
		if !stepped {
			break
		}
		if err := s.render(); err != nil {
			return err
		}
	}
	restored := false
	for index, held := range best {
		if s.blockBytes(index) <= held.bytes {
			continue
		}
		b := s.blocks[index]
		for node, n := range b.nodes {
			n.at = held.at[node]
		}
		b.build()
		restored = true
	}
	if restored {
		return s.render()
	}
	return nil
}

// stepBound steps one of the block's nodes the bound took one byte rung, from the block's end:
// each down to its removal first, then each between two texts to one space. It reports whether one
// stepped.
func (b *blockSpeller) stepBound() bool {
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < n.removal() {
			n.at++
			return true
		}
	}
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < len(n.ladder)-1 && n.ladder[len(n.ladder)-1] == rungSpace {
			n.at++
			return true
		}
	}
	return false
}

// mainBytes is the bytes main writes for each top-level block of the document as written, by its
// index (BaseBytesWithOffsets): a block's offsets are its id's, and a block with none but a typed
// block's, whose id its opening line writes, is weighed under one only this reading gives it.
func (s *documentSpeller) mainBytes() (map[int]int, error) {
	children := slices.Clone(s.doc.Children)
	ids := make([]string, len(children))
	for index, block := range children {
		ids[index] = block.ID()
		if ids[index] != "" || IsTypedBlock(block.Type) {
			continue
		}
		ids[index] = "spell-measured-" + strconv.Itoa(index)
		copied := *block
		copied.Attrs = cloneAttrs(block.Attrs)
		copied.Attrs.BlockID = Some(ids[index])
		children[index] = &copied
	}
	_, offsets, err := BaseBytesWithOffsets(&Node{Type: "doc", Attrs: s.doc.Attrs, Children: children})
	if err != nil {
		return nil, err
	}
	spans := make(map[string]int, len(offsets))
	for _, offset := range offsets {
		if _, held := spans[offset.ID]; !held {
			spans[offset.ID] = offset.To - offset.From
		}
	}
	main := make(map[int]int, len(ids))
	for index, id := range ids {
		if span, held := spans[id]; held && id != "" {
			main[index] = span
		}
	}
	return main, nil
}

// spelling is the document as the speller stores it. With readBack, both parses read the whole
// rendering: ParseRendering's reading is the WrittenReadBack, and each block whose reading there
// runs past none of its bytes and that takes its last rung, or that read back on its own but not
// there (a case its own reading missed, logged at Error), is the block that parse gives.
func (s *documentSpeller) spelling(readBack bool) (DocumentSpelling, error) {
	markdown := s.r.b.String()
	spelling := DocumentSpelling{Losses: s.losses(), Rendered: true, Markdown: markdown, Offsets: s.r.blockOffsets, Layout: s.r.layout, rounds: s.rounds}
	taken := map[int][]*Node{}
	if readBack {
		reading, err := s.readWhole(markdown)
		if err != nil {
			return DocumentSpelling{}, err
		}
		spelling.ReadBack = WrittenReadBack{Markdown: markdown, Tree: reading.tree}
		for index, b := range s.blocks {
			at := s.rendered[index]
			if b == nil || at < 0 || !b.done {
				continue
			}
			readsBack, parsed, crossing := reading.block(at)
			missed := b.readsBack && !readsBack
			if missed {
				spelling.missed = append(spelling.missed, index)
				slog.Error("pmdoc: a block that read back on its own reads back otherwise in its document", "block", b.written.ID())
			}
			if (missed || b.parsed) && !crossing && reading.tree != nil {
				taken[index] = parsed
			}
		}
	}
	spelling.Tree = s.storedTree(taken)
	return spelling, nil
}

// storedTree is the tree whose rendering the speller stores: each block holding no ladder node as
// written, each whose nodes all stand as written as written too, with its id, each taken from the
// parse in taken as the parse gives it, its first block with the block's id, and each other block
// as its nodes' rungs write it. It is the document itself where every block is.
func (s *documentSpeller) storedTree(taken map[int][]*Node) *Node {
	children := make([]*Node, 0, len(s.doc.Children))
	changed := false
	for index, block := range s.doc.Children {
		b := s.blocks[index]
		switch parsed, take := taken[index]; {
		case b == nil:
			children = append(children, block)
		case b.removed:
			changed = true
		case take:
			for at, node := range parsed {
				copied := *node
				if id := block.ID(); at == 0 && id != "" {
					copied.Attrs = cloneAttrs(node.Attrs)
					copied.Attrs.BlockID = Some(id)
				}
				children = append(children, &copied)
			}
			changed = true
		case b.unchanged():
			children = append(children, block)
		default:
			children = append(children, b.tree)
			changed = true
		}
	}
	if !changed {
		return s.doc
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	return &Node{Type: "doc", Attrs: s.doc.Attrs, Text: s.doc.Text, Marks: s.doc.Marks, Children: children}
}

// wholeReading is a rendering read back whole in both parses, with each top-level block's start,
// and the blocks it rendered, as written, with their places.
type wholeReading struct {
	tree, written     *Node
	starts, lineFeeds []int
	read              *Node
	tops              []topRange
	lineFeedTops      []topRange
}

func (s *documentSpeller) readWhole(markdown string) (*wholeReading, error) {
	reading := &wholeReading{tops: s.r.tops, lineFeedTops: s.r.tops}
	var children []*Node
	for index, block := range s.doc.Children {
		if s.rendered[index] < 0 {
			continue
		}
		if b := s.blocks[index]; b != nil {
			block = b.tree
		}
		children = append(children, block)
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	reading.written = asWritten(&Node{Type: "doc", Children: children})
	tree, starts, err := readBlockSource(renderingReader, markdown, readBackBudget())
	switch {
	case errors.Is(err, ErrSchema):
		return reading, nil
	case err != nil:
		return nil, err
	}
	ensureBlockIDs(tree, mintBlockID)
	reading.tree, reading.starts = tree, starts
	lineFed := markdown
	if strings.IndexByte(markdown, '\r') >= 0 {
		lineFed = LineFeeds(markdown)
		reading.lineFeedTops = make([]topRange, len(s.r.tops))
		for index, top := range s.r.tops {
			reading.lineFeedTops[index] = topRange{len(LineFeeds(markdown[:top.from])), len(LineFeeds(markdown[:top.to]))}
		}
	}
	read, lineFeeds, err := readBlockSource(writtenReader, lineFed, NewWriteBudget())
	switch {
	case errors.Is(err, ErrSchema):
		reading.tree = nil
		return reading, nil
	case err != nil:
		return nil, err
	}
	reading.read, reading.lineFeeds = read, lineFeeds
	return reading, nil
}

// block reports whether the at-th block rendered reads back as written in both whole readings,
// the blocks ParseRendering's gives for its bytes, and whether a reading runs past them into a
// later block.
func (reading *wholeReading) block(at int) (readsBack bool, parsed []*Node, crossing bool) {
	if reading.tree == nil {
		return false, nil, true
	}
	want := reading.written.Children[at]
	next := func(tops []topRange) int {
		for later := at + 1; later < len(tops); later++ {
			if tops[later].to > tops[later].from {
				return tops[later].from
			}
		}
		return -1
	}
	readsBack = true
	for pass, doc := range []*Node{reading.tree, reading.read} {
		starts, tops := reading.starts, reading.tops
		if pass == 1 {
			starts, tops = reading.lineFeeds, reading.lineFeedTops
		}
		sentinel := next(tops)
		verdict := judgeReading(want, doc, starts, tops[at].from, tops[at].to, -1)
		if sentinel >= 0 && !slices.Contains(starts, sentinel) {
			verdict.crossing, verdict.readsBack = true, false
		}
		readsBack = readsBack && verdict.readsBack
		crossing = crossing || verdict.crossing
		if pass == 0 {
			parsed = verdict.parsed
		}
	}
	return readsBack, parsed, crossing
}
