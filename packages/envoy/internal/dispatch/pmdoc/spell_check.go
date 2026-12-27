package pmdoc

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
)

type blockSpeller struct {
	written, spelled *Node
	first            bool
	nodes            []*ladderNode
	deleted          []Loss
	tree, want       *Node
	spans            map[string][]nodeSpan
	removed          bool
	reading          blockReading
	misreads         map[string]map[string]bool
	confirmed        []int
	budget           *spellBudget
	stopping, cut    bool
}

type blockReading struct {
	rounds                  int
	done, readsBack, parsed bool
}

type nodeSpan struct {
	node       int
	start, end int
}

const spellRounds = 8

func newBlockSpeller(block *Node, first bool) *blockSpeller {
	return newBlockSpellerIn(block, first, nil)
}

func newBlockSpellerIn(block *Node, first bool, budget *spellBudget) *blockSpeller {
	w := spellWalk{origin: map[*Node]*Node{}, shapes: map[*Node][]string{}, spelling: budget}
	spelled := w.block(block, blockContext{topLevel: true, first: first, spelling: budget})
	b := &blockSpeller{written: block, spelled: spelled, first: first, deleted: w.deleted, nodes: ladderNodes(spelled, &w), budget: budget}
	startShared(b.nodes)
	b.build()
	return b
}

func (b *blockSpeller) unchanged() bool {
	for _, n := range b.nodes {
		if !n.faithful() || n.returns {
			return false
		}
	}
	return true
}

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

type spellEntry struct {
	node  *Node
	nodes []int
}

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

func (l liveEntries) emptied(entries []spellEntry, start, end int) {
	for at := start; at < end; at++ {
		if entries[at].node == nil {
			l[at] = at + 1
		}
	}
}

func (l liveEntries) from(at int) int {
	for l[at] != at {
		l[at] = l[l[at]]
		at = l[at]
	}
	return at
}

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

func htmlValues(nodes []*Node) []string {
	var values []string
	for _, node := range nodes {
		if node.Type == "html" {
			values = append(values, LineFeeds(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()))
		}
	}
	return values
}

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

func (b *blockSpeller) addRungs(rungs *spellRungs, index int, asGiven bool) {
	for _, n := range b.nodes {
		n.addRung(rungs, index, asGiven)
	}
}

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

type blockVerdict struct {
	readsBack, crossing, refused bool
	misread                      []misreadAt
	parsed                       []*Node
}

type misreadAt struct {
	path []int
	got  *Node
}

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

func readBlockSource(reader markdownReader, source string, budget *WriteBudget) (*Node, []int, error) {
	var starts []int
	doc, err := parseMarkdown(reader, source, fromStart, dropLeadingMark, true, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
	})
	return doc, starts, err
}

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

type blockPlace struct {
	index       int
	block       int
	first, last bool
	notes       footnoteContext
	start       renderMark
}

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

func (b *blockSpeller) writeAt(r *renderer, index int) {
	r.rungs = &spellRungs{}
	b.addRungs(r.rungs, index, false)
	r.topBlock = index
	r.topLevel(b.tree, b.want)
}

func (b *blockSpeller) atFirstChoice() bool {
	for _, n := range b.nodes {
		if n.at != 0 {
			return false
		}
	}
	return b.unchanged()
}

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

func (b *blockSpeller) rungsKey() string {
	key := make([]byte, len(b.nodes))
	for index, n := range b.nodes {
		key[index] = byte(n.at)
	}
	return string(key)
}

type renderMark struct{ length, offsets, spans int }

func (r *renderer) mark() renderMark {
	return renderMark{length: r.b.Len(), offsets: len(r.blockOffsets), spans: r.spanBudget}
}

func (r *renderer) reset(m renderMark) {
	r.b.Truncate(m.length)
	r.blockOffsets, r.spanBudget = r.blockOffsets[:m.offsets], m.spans
}

func (r *renderer) topLevel(block, written *Node) {
	r.breakLineHTML = htmlOnBreakLines(block, written)
	r.block(written, "")
}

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
	if got := verdict.parsed[0]; len(verdict.misread) == 0 && want.Type == "frontmatter" && got.Type == "frontmatter" && literalText(want) != literalText(got) {
		verdict.misread = []misreadAt{{got: got}}
	}
	verdict.readsBack = len(verdict.parsed) == 1 && len(verdict.misread) == 0 && !verdict.crossing
	return verdict
}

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

func (b *blockSpeller) leaveUnread() {
	b.cut = true
	for _, n := range b.nodes {
		n.at = max(n.at, n.nearestLossy())
	}
	b.build()
	b.reading.done, b.reading.parsed = true, true
}

func (b *blockSpeller) cause(n *ladderNode) string {
	switch {
	case n.bound:
		return CauseBound
	case b.stoppedShort():
		return CauseWorkBound
	}
	return CauseNearestSpelling
}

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
		if !isTextblock(written.Type) {
			if own := selfDifference(written, misread.got, skip{}); own.kind != "" || own.attribute == "" {
				return false
			}
			continue
		}
		if written.Type == "code_block" && !slices.ContainsFunc(b.nodes[lo:hi], func(n *ladderNode) bool { return n.kind != ladderLanguage }) {
			if attrsOf[CodeBlockAttrs](written.Attrs.Core).Language.Value() != attrsOf[CodeBlockAttrs](misread.got.Attrs.Core).Language.Value() {
				return false
			}
			continue
		}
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
