package pmdoc

import (
	"errors"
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

// blockSpeller is one top-level block holding a ladder node, as Spell writes and reads it back:
// the block as written, its nearest spelling, where it opens the document, its ladder nodes, and
// the block as its nodes' rungs write it (tree, built by build) and as a reading reads it (want,
// its asWritten).
type blockSpeller struct {
	written, spelled *Node
	first            bool
	nodes            []*ladderNode
	// deleted is the losses of HTML values whose nearest spelling writes nothing.
	deleted    []Loss
	tree, want *Node
	// spans is each textblock's ladder nodes' places in its flattened text (misreadText), by the
	// textblock's path, which narrow a misread to the nodes at or after where it starts.
	spans map[string][]nodeSpan
	// removed reports that its front matter is taken out, or it is left an empty paragraph.
	removed bool
	reading blockReading
	// misreads is each set of rungs (rungsKey) a reading in the place being spelled read otherwise,
	// with the textblocks it misread where that reading was local (localMisreads), nil otherwise:
	// the same rungs write the same bytes there, so no later reading there renders them again.
	misreads map[string]map[string]bool
	// confirmed is the rung the last reading the block took, before the step after it, read each
	// node back at, by its place in nodes: where it stood then, -1 for one that reading named
	// (culprits), which it read otherwise.
	confirmed []int
	// budget is the search the block is spelled in (spellBudget), nil for a block a test reads
	// alone. stopping is whether the work bound stopped the block as it was read (stop), and cut
	// whether the bound cut its spelling short, its step, its restore or its first reading, so that
	// each node it leaves lossy is lost with CauseWorkBound.
	budget        *spellBudget
	stopping, cut bool
}

// blockReading is where a block's reading of itself stands: how many forward rounds it read; done,
// that it reads back (readsBack) or takes no more rung; and parsed, that it takes its last rung, the
// block the parse gives.
type blockReading struct {
	rounds                  int
	done, readsBack, parsed bool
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
	return newBlockSpellerIn(block, first, nil)
}

// newBlockSpellerIn is the blockSpeller of block spelled in budget, which counts what its walk and
// its ladders judge as it is built and every render and reading of it after. They judge nothing
// past the budget's work bound or its place's deadline (spellBudget.judges): a block whose
// judgements alone pass the bound stops there, not after them at its first check (spellAt).
func newBlockSpellerIn(block *Node, first bool, budget *spellBudget) *blockSpeller {
	w := spellWalk{origin: map[*Node]*Node{}, shapes: map[*Node][]string{}, spelling: budget}
	spelled := w.block(block, blockContext{topLevel: true, first: first, spelling: budget})
	b := &blockSpeller{written: block, spelled: spelled, first: first, deleted: w.deleted, nodes: ladderNodes(spelled, &w), budget: budget}
	startShared(b.nodes)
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

// build writes tree from the block's nearest spelling, each ladder node at its rung. A block that
// is taken out (front matter's removal) or left an empty paragraph, which the render writes as
// nothing and no parse reads, is removed.
func (b *blockSpeller) build() {
	b.removed = false
	b.spans = make(map[string][]nodeSpan)
	var order []string
	inline := make(map[string][]int)
	paths := make(map[string][]int)
	var replace replacements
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
			b.removed, b.tree, b.want = true, nil, nil
			return
		}
		if replacement != n.spelled[0] {
			replace.add(n.path, func(*Node) *Node { return replacement })
		}
	}
	for _, key := range order {
		replace.add(paths[key], func(textblock *Node) *Node {
			children, spans := b.inline(textblock.Children, inline[key])
			b.spans[key] = spans
			return withChildren(textblock, children)
		})
	}
	tree := replace.apply(b.spelled)
	b.tree, b.want = tree, asWritten(&Node{Type: "doc", Children: []*Node{tree}}).Children[0]
	if tree.Type == "paragraph" && len(tree.Children) == 0 {
		b.removed, b.tree, b.want = true, nil, nil
	}
}

func pathKey(path []int) string {
	var key strings.Builder
	for _, index := range path {
		key.WriteString(strconv.Itoa(index))
		key.WriteByte('/')
	}
	spellCopyWork.Add(uint64(key.Len()))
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

// inline is children, a textblock's children, with each ladder node of indexes at its rung, and
// where each stands in the flattened text they write, by the node's place in indexes, which are a
// run of the block's nodes in order. A title changes no node's count, so titles are written first;
// then each code span and HTML value, which children holds whole, from the end. A node writes no
// more entries than it replaces, so each is written in place, the entries it leaves over emptied,
// and every index still names its node.
func (b *blockSpeller) inline(children []*Node, indexes []int) ([]*Node, []nodeSpan) {
	entries := make([]spellEntry, len(children))
	for at, child := range children {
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
	var live liveEntries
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
		removes := n.removes()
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
		start, end := n.from, n.to
		copy(entries[start:end], written)
		clear(entries[start+len(written) : end])
		switch {
		case removes && live == nil:
			live = newLiveEntries(entries)
		case live != nil:
			live.emptied(entries, start, end)
		}
		n.trimmed = removes && removeEntry(entries, start, live)
	}
	written := make([]*Node, 0, len(entries))
	spans := make([]nodeSpan, len(indexes))
	for at, index := range indexes {
		spans[at] = nodeSpan{node: index, start: -1}
	}
	offset := 0
	for _, entry := range entries {
		for _, index := range entry.nodes {
			if span := &spans[index-indexes[0]]; span.start < 0 {
				span.start, span.end = offset, offset
			}
		}
		if entry.node == nil {
			continue
		}
		offset += len(misreadText([]*Node{entry.node}))
		for _, index := range entry.nodes {
			spans[index-indexes[0]].end = offset
		}
		written = append(written, entry.node)
	}
	return written, spans
}

// liveEntries finds the next of a textblock's entries that writes a node, past each a removal or
// a trim emptied: an emptied entry points on toward the next, and each find halves the chain it
// walks, so a run of removals costs about as many steps as the entries it passes.
type liveEntries []int

func newLiveEntries(entries []spellEntry) liveEntries {
	next := make(liveEntries, len(entries)+1)
	for at := range next {
		next[at] = at
		if at < len(entries) && entries[at].node == nil {
			next[at] = at + 1
		}
	}
	return next
}

// emptied records each entry from start to end that writes no node.
func (l liveEntries) emptied(entries []spellEntry, start, end int) {
	for at := start; at < end; at++ {
		if entries[at].node == nil {
			l[at] = at + 1
		}
	}
}

// from is the first entry at or after at that writes a node, the number of entries for none.
func (l liveEntries) from(at int) int {
	for l[at] != at {
		l[at] = l[l[at]]
		at = l[at]
	}
	return at
}

// removeEntry takes out the whitespace a node's removal at index of entries exposes: at its
// textblock's end or before a hard break the text before it ends with, at its start or after a
// hard break the text after it starts with, and at a join of two texts the second space. At the
// textblock's end or start that whitespace includes line feeds, which a text writes as hard breaks
// that no reader keeps there. Only a text no ladder node writes is changed. It reports whether it
// took any out.
func removeEntry(entries []spellEntry, index int, live liveEntries) bool {
	before, after := -1, live.from(index+1)
	for at := index - 1; at >= 0; at-- {
		if entries[at].node != nil {
			before = at
			break
		}
	}
	if after == len(entries) {
		after = -1
	}
	lineEnd := func(at int) bool { return at < 0 || entries[at].node.Type == "hardbreak" }
	trimmable := func(at int) bool {
		node := entries[at].node
		return node.Type == "text" && !isCodeText(node) && len(entries[at].nodes) == 0
	}
	trim := func(at int, cut func(string) string) bool {
		text := entries[at].node.Text
		spellScanWork.Add(uint64(len(text)))
		switch kept := cut(text); kept {
		case text:
			return false
		case "":
			entries[at].node = nil
			live[at] = at + 1
		default:
			copied := *entries[at].node
			copied.Text = kept
			entries[at].node = &copied
		}
		return true
	}
	edge := func(at int) string {
		if at < 0 {
			return " \t\n"
		}
		return " \t"
	}
	switch {
	case before >= 0 && lineEnd(after) && trimmable(before):
		return trim(before, func(text string) string { return strings.TrimRight(text, edge(after)) })
	case after >= 0 && lineEnd(before) && trimmable(after):
		return trim(after, func(text string) string { return strings.TrimLeft(text, edge(before)) })
	case before >= 0 && after >= 0 && trimmable(after) && entries[before].node.Type == "text" &&
		strings.HasSuffix(entries[before].node.Text, " ") && strings.HasPrefix(entries[after].node.Text, " "):
		return trim(after, func(text string) string { return strings.TrimLeft(text, " ") })
	}
	return false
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
	spellCopyWork.Add(uint64(text.Len()))
	return text.String()
}

// addRungs records in rungs what the block's nodes write otherwise than their first choice, the
// block being the index-th written (ladderNode.addRung).
func (b *blockSpeller) addRungs(rungs *spellRungs, index int, asGiven bool) {
	for _, n := range b.nodes {
		n.addRung(rungs, index, asGiven)
	}
}

// addRung records in rungs what the node writes otherwise than its first choice, in the index-th
// block written. asGiven names a code span by its text as written, for a render of the tree as
// given, which also writes setext the heading of each code span holding a line feed that stands at
// a faithful rung.
func (n *ladderNode) addRung(rungs *spellRungs, index int, asGiven bool) {
	switch n.rung() {
	case rungReferences:
		for title := range n.keyedTitles() {
			rungs.add(&rungs.titles, index, title)
		}
	case rungDelimiter:
		if rungs.codes == nil {
			rungs.codes = make(map[rungKey]string)
		}
		rungs.codes[rungKey{index, n.codeKey(asGiven)}] = n.delimiter
	case rungHeadingForm:
		rungs.add(&rungs.headings, index, n.codeKey(asGiven))
	}
	if asGiven && n.kind == ladderCode && n.faithful() && !n.returns && spellIndexByte(n.codeKey(false), '\n') >= 0 {
		rungs.add(&rungs.setext, index, n.codeKey(true))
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
func blockSource(markdown []byte, first, last bool, definitions, references []string) (source string, from, to, sentinel int) {
	var s strings.Builder
	opens := first && len(references) == 0
	if !opens {
		for _, label := range definitions {
			definition := "[^" + escapeFootnoteLabel(label) + "]: x\n\n"
			spellCopyWork.Add(uint64(len(definition)))
			s.WriteString(definition)
		}
		s.WriteString("x")
		for _, label := range references {
			reference := "[^" + escapeFootnoteLabel(label) + "]"
			spellCopyWork.Add(uint64(len(reference)))
			s.WriteString(reference)
		}
		s.WriteString("\n\n")
	}
	from = s.Len()
	s.Write(markdown)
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
			definition := "\n[^" + escapeFootnoteLabel(label) + "]: x\n"
			spellCopyWork.Add(uint64(len(definition)))
			s.WriteString(definition)
		}
	}
	spellCopyWork.Add(uint64(s.Len()))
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
// refusal by either reads the whole block otherwise, a write's element bound among them: a misread
// that opens a block on every line of its text makes more elements than the block it misreads.
// The parses read a copy of markdown (blockSource), so markdown may be a render's buffer, which
// that render writes over after.
func (b *blockSpeller) check(markdown []byte, first, last bool, notes footnoteContext) (blockVerdict, error) {
	want := b.want
	definitions, references := notes.readAround(b.tree)
	source, from, to, sentinel := blockSource(markdown, first, last, definitions, references)
	block := source[from:to]
	var verdict blockVerdict
	for pass, reader := range []markdownReader{renderingReader, writtenReader} {
		budget := readBackBudget()
		read, readTo, readSentinel := source, to, sentinel
		if pass == 1 {
			budget = NewWriteBudget()
			if spellIndexByte(block, '\r') >= 0 {
				read = LineFeeds(source)
				readTo = from + len(LineFeeds(block))
				spellScanWork.Add(uint64(len(source) + len(block)))
				spellCopyWork.Add(uint64(len(read) + readTo - from))
				if sentinel >= 0 {
					readSentinel = readTo + len("\n\n")
				}
			}
		}
		doc, starts, err := readBlockSource(reader, read, b.budget.reading(budget))
		if err != nil {
			if !errors.Is(err, ErrSchema) && !errors.Is(err, ErrTooManyElements) {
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

// blockPlace is where a spelled block stands in the render writing it: its index among the
// top-level blocks written, whether it opens the document or may end it, the document's footnotes
// its own reading needs (check), and where its bytes start (renderer.mark).
type blockPlace struct {
	index int
	// block is the block's place among its tree's top-level blocks, which its budget counts its
	// first write by (firstSeen).
	block       int
	first, last bool
	notes       footnoteContext
	start       renderMark
}

// spellAt writes the block at the end of r, as the top-level block at names, reads it back on its
// own and steps it down its ladders until it reads back or takes no more rung, restores its nodes
// where it reads back (restore), and leaves its last rendering in r. A block done already is
// written at its rungs and read nothing back, and so is every block of a budget that reads none. A
// block the work bound reaches before its first reading is left unread (leaveUnread). A block that
// is taken out is left for the caller to write as nothing. Its first write and first reading are
// no part of its budget's unit.
func (b *blockSpeller) spellAt(r *renderer, at blockPlace) error {
	b.misreads, b.confirmed = nil, nil
	if !b.reading.done && b.budget.isUnread() {
		b.reading.done = true
	}
	if !b.reading.done && !b.stopping && b.budget.over() {
		b.leaveUnread()
	}
	for {
		first := b.budget.firstSeen(at.block)
		asFirstChoice := first && b.atFirstChoice()
		mark := b.budget.mark()
		b.writeAt(r, at.index)
		if first {
			b.budget.firstWrite(r.b.Len()-at.start.length, asFirstChoice)
		}
		if r.err != nil || b.reading.done {
			if first {
				b.budget.exclude(mark)
			}
			return r.err
		}
		verdict, err := b.readAt(r, at, first)
		if first {
			b.budget.exclude(mark)
		}
		if err != nil {
			return err
		}
		if !b.step(verdict) {
			break
		}
		r.reset(at.start)
		if b.removed {
			return nil
		}
	}
	if !b.reading.readsBack {
		return nil
	}
	return b.restore(r, at)
}

// writeAt writes the block at its rungs at r's end, as the index-th top-level block.
func (b *blockSpeller) writeAt(r *renderer, index int) {
	r.rungs = &spellRungs{}
	b.addRungs(r.rungs, index, false)
	r.topBlock = index
	r.topLevel(b.tree, b.want)
}

// atFirstChoice reports whether every node of the block stands at its first choice and writes it
// as written there, a carriage return in none, where the block writes as the first choice its bound
// is measured on writes it (firstChoice).
func (b *blockSpeller) atFirstChoice() bool {
	for _, n := range b.nodes {
		if n.at != 0 {
			return false
		}
	}
	return b.unchanged()
}

// readAt reads the block back on its own (check) from the bytes r wrote for it: its first reading
// where first says, and otherwise a search.
func (b *blockSpeller) readAt(r *renderer, at blockPlace, first bool) (blockVerdict, error) {
	var err error
	if first {
		err = b.budget.firstReading()
	} else {
		err = b.budget.searching()
	}
	if err != nil {
		return blockVerdict{}, err
	}
	verdict, err := b.check(r.b.Bytes()[at.start.length:], at.first, at.last, at.notes)
	if err == nil && !verdict.readsBack {
		if b.misreads == nil {
			b.misreads = make(map[string]map[string]bool)
		}
		b.misreads[b.rungsKey()] = b.localMisreads(verdict)
	}
	return verdict, err
}

// rungsKey is the rung each of the block's nodes stands at, which decides the bytes it writes.
func (b *blockSpeller) rungsKey() string {
	key := make([]byte, len(b.nodes))
	for index, n := range b.nodes {
		key[index] = byte(n.at)
	}
	return string(key)
}

// renderMark is where a render stands before a block is written, which reset takes it back to: its
// length, its block offsets and its span budget.
type renderMark struct{ length, offsets, spans int }

func (r *renderer) mark() renderMark {
	return renderMark{length: r.b.Len(), offsets: len(r.blockOffsets), spans: r.spanBudget}
}

func (r *renderer) reset(m renderMark) {
	r.b.Truncate(m.length)
	r.blockOffsets, r.spanBudget = r.blockOffsets[:m.offsets], m.spans
}

// topLevel writes block as one of the document's top-level blocks, as writeDocument writes it:
// as written, the caller's asWritten(block), with the HTML on its break lines (htmlOnBreakLines).
func (r *renderer) topLevel(block, written *Node) {
	r.breakLineHTML = htmlOnBreakLines(block, written)
	r.block(written, "")
}

// judgeReading is how want, a block as written whose bytes stand from to in what doc was parsed
// from, reads back in doc, whose top-level blocks start at starts; sentinel is where the paragraph
// after it stands, -1 for none.
func judgeReading(want, doc *Node, starts []int, from, to, sentinel int) blockVerdict {
	var verdict blockVerdict
	sentinelRead := sentinel < 0
	if sentinel >= 0 {
		if index, found := slices.BinarySearch(starts, sentinel); found {
			block := doc.Children[index]
			sentinelRead = block.Type == "paragraph" && TextContent(block) == "y"
		}
	}
	first, _ := slices.BinarySearch(starts, from)
	for index := first; index < len(starts) && starts[index] < to; index++ {
		verdict.parsed = append(verdict.parsed, doc.Children[index])
	}
	verdict.crossing = !sentinelRead
	if want.Type == "paragraph" && len(want.Children) == 0 {
		verdict.readsBack = len(verdict.parsed) == 0 && !verdict.crossing
		return verdict
	}
	if len(verdict.parsed) == 0 {
		return verdict
	}
	walkMisreads(want, verdict.parsed[0], skip{}, func(path []int, _, got *Node, _ ownDifference, _ string) {
		verdict.misread = append(verdict.misread, misreadAt{path: slices.Clone(path), got: got})
	})
	// The read-back's comparison reads no front matter's text, which a carriage return in it changes.
	if got := verdict.parsed[0]; len(verdict.misread) == 0 && want.Type == "frontmatter" && got.Type == "frontmatter" && literalText(want) != literalText(got) {
		verdict.misread = []misreadAt{{got: got}}
	}
	verdict.readsBack = len(verdict.parsed) == 1 && len(verdict.misread) == 0 && !verdict.crossing
	return verdict
}

// step takes the block's next rungs after a reading, and reports whether it changed them. The work
// bound is checked before the reading is taken: where the work passed it, the block stops (stop),
// even where the reading reads back. Otherwise, where the block reads otherwise, the nodes the
// misread names step one rung, until the block's eighth reading, after which every node steps to
// its removal; a block whose nodes all stand at their removal and that still reads back otherwise
// takes its last rung, the block the parse gives, only where a parse gives one and its reading runs
// past none of its bytes.
func (b *blockSpeller) step(verdict blockVerdict) bool {
	b.reading.rounds++
	if !b.stopping && b.budget.over() && b.stop() {
		b.build()
		return true
	}
	switch {
	case verdict.readsBack:
		b.reading.readsBack, b.reading.done = true, true
		return false
	case b.innocent(verdict):
		b.reading.done = true
		return false
	case b.stopping:
		if !b.stepOn(b.culprits(verdict)) {
			b.reading.done, b.reading.parsed = true, !verdict.crossing && !verdict.refused
			return false
		}
	default:
		early, removed := b.reading.rounds < spellRounds, b.allRemoved()
		var culprits []int
		if early || !removed {
			culprits = b.culprits(verdict)
			b.confirm(culprits)
		}
		switch {
		case early && b.stepNodes(culprits):
		case !removed:
			for _, n := range b.nodes {
				n.at = max(n.at, n.removal())
			}
		default:
			b.reading.done, b.reading.parsed = true, !verdict.crossing && !verdict.refused
			return false
		}
	}
	b.build()
	return true
}

// confirm records the rung a reading the block took read each node back at (confirmed): where it
// stands, and -1 for each of culprits, the nodes it names.
func (b *blockSpeller) confirm(culprits []int) {
	if b.confirmed == nil {
		b.confirmed = make([]int, len(b.nodes))
	}
	for index, n := range b.nodes {
		b.confirmed[index] = n.at
	}
	for _, index := range culprits {
		b.confirmed[index] = -1
	}
}

// stop is the first step of a block the work bound stopped at a reading, which it does not take,
// and which reads as no other block: each node stands as the last reading the block took left it,
// one that reading read back at the rung it read it at (confirmed), though the step after it moved
// the node on, and one that reading named, not read back, at its nearest spelling (nearestLossy),
// down from a rung past it as well as up; a node the byte bound took (bound) keeps its rung. It
// reports whether a node moved; where none did, the reading stands as it read (step), and while the
// block still reads otherwise its nodes step on (stepOn).
func (b *blockSpeller) stop() bool {
	b.cut, b.stopping = true, true
	moved := false
	for index, n := range b.nodes {
		if n.bound {
			continue
		}
		to := n.nearestLossy()
		if b.confirmed != nil && b.confirmed[index] >= 0 {
			to = b.confirmed[index]
		}
		if n.at != to {
			n.at, moved = to, true
		}
	}
	return moved
}

// stepOn steps each of culprits one rung, as a block the work bound stopped steps while it reads
// otherwise: never all of them straight to their removal and never another node. It reports whether
// a node moved; one that moves none leaves the block the parse gives (step).
func (b *blockSpeller) stepOn(culprits []int) bool {
	moved := false
	for _, index := range culprits {
		if n := b.nodes[index]; n.at < len(n.ladder)-1 {
			n.at++
			moved = true
		}
	}
	return moved
}

// leaveUnread is a block the work bound reached before its first reading: each node takes its
// nearest spelling (nearestLossy) and the block is read nothing back, the parse of its bytes being
// the block stored (spelling).
func (b *blockSpeller) leaveUnread() {
	b.cut = true
	for _, n := range b.nodes {
		n.at = max(n.at, n.nearestLossy())
	}
	b.build()
	b.reading.done, b.reading.parsed = true, true
}

// cause is the cause of node n of the block standing lossy (Loss).
func (b *blockSpeller) cause(n *ladderNode) string {
	switch {
	case n.bound:
		return CauseBound
	case b.stoppedShort():
		return CauseWorkBound
	}
	return CauseNearestSpelling
}

// stoppedShort reports whether the block is the stop's, one a stop at the work bound or the
// deadline cut (cut) or, in a search that stop cut short, one holding a node at its nearest spelling
// that the fit did not take: a stopped search does not tell that loss from one a stop left, since
// another search of the same block that stops elsewhere, as the read-back of the document before a
// write can, spells it otherwise, so it is named with the stop's and judged no more than a cut block.
func (b *blockSpeller) stoppedShort() bool {
	if b.cut {
		return true
	}
	if b.budget == nil || !b.budget.stopped {
		return false
	}
	for _, n := range b.nodes {
		if !n.bound && !n.faithful() {
			return true
		}
	}
	return false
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
	want := b.want
	for _, misread := range verdict.misread {
		lo, hi := b.under(misread.path)
		if lo == hi {
			continue
		}
		written := nodeAtPath(want, misread.path)
		if misread.got == nil || misread.got.Type != written.Type {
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
		if written.Type == "code_block" && !slices.ContainsFunc(b.nodes[lo:hi], func(n *ladderNode) bool { return n.kind != ladderLanguage }) {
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
		spellScanWork.Add(2 * uint64(min(prefix+1, len(text), len(read))))
		suffix := 0
		for suffix < len(text)-prefix && suffix < len(read)-prefix && text[len(text)-1-suffix] == read[len(read)-1-suffix] {
			suffix++
		}
		spellScanWork.Add(2 * uint64(min(suffix+1, len(text)-prefix, len(read)-prefix)))
		from, to := prefix, len(text)-suffix
		spans := b.spans[pathKey(misread.path)]
		if len(spans) != hi-lo {
			return false
		}
		for _, span := range spans {
			if span.start < span.end && (span.start < to && from < span.end || from == to && span.start < from && from < span.end) {
				return false
			}
		}
	}
	return true
}

// under is the run of the block's nodes, lo to hi, whose paths start with path: the nodes stand in
// document order, so their paths ascend, and those under one path stand together.
func (b *blockSpeller) under(path []int) (lo, hi int) {
	compare := func(n *ladderNode, path []int) int { return slices.Compare(n.path[:min(len(n.path), len(path))], path) }
	lo, _ = slices.BinarySearchFunc(b.nodes, path, compare)
	past, _ := slices.BinarySearchFunc(b.nodes[lo:], path, func(n *ladderNode, path []int) int {
		if compare(n, path) <= 0 {
			return -1
		}
		return 1
	})
	return lo, lo + past
}

// stepNodes steps each node of indexes one rung, and where none of them has a rung left, every
// other node; it reports whether a node stepped. A node a parse started at its own spelling
// (startAt) that misreads there is read at its first choice next, and then steps on from it.
func (b *blockSpeller) stepNodes(indexes []int) bool {
	stepped := false
	for _, index := range indexes {
		switch n := b.nodes[index]; {
		case n.first > 0 && n.at == n.first:
			n.at, n.first = 0, 0
			stepped = true
		case n.at < len(n.ladder)-1:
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
	want := b.want
	named := map[int]bool{}
	for _, misread := range verdict.misread {
		lo, hi := b.under(misread.path)
		written := nodeAtPath(want, misread.path)
		if misread.got != nil && isTextblock(written.Type) && misread.got.Type == written.Type {
			if narrowed := b.after(misread.path, misreadText(written.Children), misreadText(misread.got.Children)); len(narrowed) > 0 {
				for _, index := range narrowed {
					named[index] = true
				}
				continue
			}
		}
		for index := lo; index < hi; index++ {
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
	spellScanWork.Add(2 * uint64(min(differs+1, len(written), len(read))))
	var indexes []int
	for _, span := range b.spans[pathKey(path)] {
		if span.end > differs || span.start == span.end && span.start >= differs {
			indexes = append(indexes, span.node)
		}
	}
	return indexes
}
